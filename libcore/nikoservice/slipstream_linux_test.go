package nikoservice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"libcore/nikoconf"
	"libcore/nikopb"
	"libcore/nikoray"

	"github.com/sagernet/sing-box/experimental/boxdd"
	"github.com/sagernet/sing-box/log"
	dnsttTransport "github.com/sagernet/sing-box/transport/dnstt"

	"golang.org/x/sys/unix"
	"google.golang.org/grpc/codes"
)

// The slipstream clients beside the core (slipstream.go), with a client of the tests' own: a shell script that
// writes what it was started with (its arguments and its environment as the kernel has them, /proc/<pid>/cmdline and
// environ) and then does as the test says.

// a key as dnsauth's: 64 hex digits, no real one
var slipTestKey = strings.Repeat("5a", 32)

// The tests as root (a container's build): the daemon they make is taken for an ordinary user's, whose client is its
// own process. What a daemon that is root does is asked for by the tests of that (daemonIs).
func init() {
	if os.Geteuid() == 0 {
		slipstreamEuid = func() int { return 1 }
	}
}

// daemonIs makes this test's daemon one of that user's (slipstreamEuid), whoever runs the tests.
func daemonIs(t *testing.T, euid func() int) {
	t.Helper()
	before := slipstreamEuid
	slipstreamEuid = euid
	t.Cleanup(func() { slipstreamEuid = before })
}

// clientListensWith is how a fake client ends that listens on 127.0.0.1 where it is told to (--tcp-listen-port), as the real
// one does at once: the tests' program again (binary; TestSlipstreamHelperListen). how (sh): "1" for good; "die"
// for a moment, and then it ends as a client that is started again does; "pin" for a moment, and then as one that
// is not (status 3); "reuse" and "reusedie" with SO_REUSEPORT, which lets a second program listen there; "query"
// for good, sending to its resolvers as it runs (queryResolvers).
func clientListensWith(binary, how string) string {
	return fmt.Sprintf(`NIKO_TEST_SLIPSTREAM_LISTEN="%s" exec '%s' -test.run='^TestSlipstreamHelperListen$' -- "$@"`, how, binary)
}

func clientListens(how string) string { return clientListensWith(os.Args[0], how) }

// TestSlipstreamHelperListen is the fake client that listens (clientListens).
func TestSlipstreamHelperListen(t *testing.T) {
	how := os.Getenv("NIKO_TEST_SLIPSTREAM_LISTEN")
	if how == "" {
		t.Skip("a fake client's own")
	}
	port := ""
	for _, arg := range os.Args {
		if value, found := strings.CutPrefix(arg, "--tcp-listen-port="); found {
			port = value
		}
	}
	var config net.ListenConfig
	if strings.HasPrefix(how, "reuse") {
		config.Control = reusePort
	}
	listener, err := config.Listen(context.Background(), "tcp4", "127.0.0.1:"+port)
	if err != nil {
		fmt.Fprintln(os.Stderr, "bind() failed:", err)
		os.Exit(1)
	}
	if how == "query" {
		go queryResolvers()
	}
	switch how {
	case "die", "reusedie":
		time.AfterFunc(500*time.Millisecond, func() { os.Exit(2) })
	case "pin":
		time.AfterFunc(300*time.Millisecond, func() {
			fmt.Fprintln(os.Stderr, "the certificate is not the pinned one")
			os.Exit(3)
		})
	}
	for {
		conn, err := listener.Accept()
		if err != nil {
			os.Exit(4)
		}
		conn.Close()
	}
}

// queryResolvers is the fake client "query" (clientListens): as the real one, it sends to its resolvers at once and
// on (its handshake, in DNS queries), each given in any form the client reads; it names each resolver it reached in
// the file NIKO_TEST_SLIPSTREAM_SENT of its environment, and says what the real one says on its output and its
// error, a stream's lines among them.
func queryResolvers() {
	var resolvers []string
	args := os.Args
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case (arg == "--resolver" || arg == "-r") && i+1 < len(args):
			i++
			resolvers = append(resolvers, args[i])
		case strings.HasPrefix(arg, "--resolver="):
			resolvers = append(resolvers, strings.TrimPrefix(arg, "--resolver="))
		case strings.HasPrefix(arg, "-r") && len(arg) > 2:
			resolvers = append(resolvers, strings.TrimPrefix(strings.TrimPrefix(arg, "-r"), "="))
		}
	}
	fmt.Println("Listening on 127.0.0.1 port 1...")
	fmt.Println("Starting connection to 127.0.0.1")
	fmt.Println("Accepted connection from 127.0.0.1:40000 on socket 7")
	fmt.Println("[0:7] accept: connection")
	fmt.Println("[0:7] wakeup")
	fmt.Fprintln(os.Stderr, "a warning of the client's")
	sent := map[string]bool{}
	for {
		for _, resolver := range resolvers {
			conn, err := net.Dial("udp4", resolver)
			if err != nil {
				continue
			}
			if _, err = conn.Write([]byte("a query")); err == nil && !sent[resolver] {
				sent[resolver] = true
				if f, err := os.OpenFile(os.Getenv("NIKO_TEST_SLIPSTREAM_SENT"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
					fmt.Fprintln(f, resolver)
					f.Close()
				}
			}
			conn.Close()
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// reusePort sets SO_REUSEPORT on a socket before it is bound.
func reusePort(_, _ string, raw syscall.RawConn) error {
	var failed error
	err := raw.Control(func(fd uintptr) {
		failed = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, 1)
	})
	if err != nil {
		return err
	}
	return failed
}

// sharedBinary is the tests' program where every user runs it (the tests' own may be in a directory of one user).
func sharedBinary(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(openDir(t), "tests")
	if err = os.WriteFile(path, data, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// clientFiles are the files a fake client had open when it started, by number (the fake's "fds": ls -l of its
// /proc/<pid>/fd).
func clientFiles(t *testing.T, dir string) map[int]string {
	t.Helper()
	files := map[int]string{}
	for _, line := range readLines(t, filepath.Join(dir, "fds")) {
		left, target, found := strings.Cut(line, " -> ")
		if !found {
			continue
		}
		fields := strings.Fields(left)
		fd, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil {
			t.Fatalf("the client's files: %q", line)
		}
		files[fd] = target
	}
	if len(files) < 3 {
		t.Fatalf("the client's files: %v", files)
	}
	return files
}

// fakeSlipstream is a client that does `behaviour` (sh) after it wrote its start: where it writes (dir), and its
// file.
func fakeSlipstream(t *testing.T, behaviour string) (dir, path string) {
	t.Helper()
	dir = t.TempDir()
	if os.Geteuid() == 0 {
		// the tests as root: the client is not root (slipstreamCredential), and a test's own directory is root's alone
		dir = openDir(t)
	}
	return dir, fakeSlipstreamIn(t, dir, behaviour)
}

// openDir is a directory every user reaches and writes in: where a client that is another user than the tests'
// writes what it saw.
func openDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "niko-slipstream-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err = os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	return dir
}

// fakeSlipstreamIn is fakeSlipstream in a directory given.
func fakeSlipstreamIn(t *testing.T, dir, behaviour string) (path string) {
	t.Helper()
	path = filepath.Join(dir, slipstreamClientName)
	script := `#!/bin/sh
here='` + dir + `'
n=$(($(cat "$here/runs" 2>/dev/null || echo 0) + 1))
echo "$n" > "$here/runs"
tr '\0' '\n' < /proc/$$/environ > "$here/environ"
tr '\0' '\n' < /proc/$$/cmdline > "$here/cmdline"
grep -E '^(Uid|Gid|Groups|CapInh|CapPrm|CapEff|CapAmb|NoNewPrivs):' /proc/$$/status > "$here/status"
ls -l /proc/$$/fd > "$here/fds"
echo "the client listens"
echo "its key is $SLIPSTREAM_DNSAUTH_KEY" >&2
echo $$ > "$here/pid.new" && cp "$here/pid.new" "$here/pid.$n.new" && mv "$here/pid.$n.new" "$here/pid.$n" &&
	mv "$here/pid.new" "$here/pid"
` + behaviour + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// slipLog collects what the clients' keeper says.
type slipLog struct {
	mu    sync.Mutex
	lines []string
	// warned are the lines said as warnings
	warned []string
}

func (l *slipLog) say(level log.Level, line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, line)
	if level == log.LevelWarn {
		l.warned = append(l.warned, line)
	}
}

func (l *slipLog) warnings() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.warned, "\n")
}

func (l *slipLog) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// testSlipstream is a keeper of the fake client at path, its lines into the log returned.
func testSlipstream(path string) (*slipstream, *slipLog) {
	l := &slipLog{}
	return &slipstream{client: func() (string, error) { return path, nil }, say: l.say}, l
}

// eventually waits until ok, 10 s at most.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not in 10 s: %s", what)
		}
	}
}

// clientPid is the pid the fake client wrote, once it wrote one other than not.
func clientPid(t *testing.T, dir string, not int) int {
	t.Helper()
	pid := 0
	eventually(t, "the client's start", func() bool {
		data, err := os.ReadFile(filepath.Join(dir, "pid"))
		if err != nil {
			return false
		}
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		return pid != 0 && pid != not
	})
	return pid
}

// runPid is the pid of the fake client's n-th start, once it wrote it: Connect tries a client (a start) and then
// runs it (the next one).
func runPid(t *testing.T, dir string, n int) int {
	t.Helper()
	pid := 0
	eventually(t, fmt.Sprintf("the client's start %d", n), func() bool {
		data, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("pid.%d", n)))
		if err != nil {
			return false
		}
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		return pid != 0
	})
	return pid
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if text := strings.TrimRight(string(data), "\n"); text != "" {
		return strings.Split(text, "\n")
	}
	return nil
}

// processGone: no process pid runs (one that ended and waits for its parent's wait does not run).
func processGone(pid int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	// "pid (name) state ...": the name may hold spaces and brackets
	text := string(data)
	after := strings.LastIndex(text, ") ")
	return after >= 0 && after+2 < len(text) && text[after+2] == 'Z'
}

// A client runs with its arguments as a vector and an environment of its own: dnsauth's key and nothing of the
// daemon's. The key is in its environment alone: not among its arguments, which any user of the machine reads, and
// not in a line of the log, which names the variable and hides the value where the client itself prints it. It leads
// a process group of its own, lives through the ends of the daemon's other threads, and its stop ends the group.
func TestSlipstreamClientProcess(t *testing.T) {
	t.Setenv("NIKO_TEST_DAEMONS_OWN", "not-for-the-client")
	dir, path := fakeSlipstream(t, `sleep 600 &
echo $! > "$here/child"
wait`)
	sl, said := testSlipstream(path)
	args := []string{"--quiet", "--tcp-listen-host=127.0.0.1", "--tcp-listen-port=20001", "--pin=-a pin with a space",
		"--dnsauth", "--clock-offset=-4"}
	set, err := sl.run([]slipLaunch{{args: args, env: []string{nikoconf.SlipstreamKeyEnv + "=" + slipTestKey}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(set.stop)
	pid := clientPid(t, dir, 0)

	if got := readLines(t, filepath.Join(dir, "environ")); !reflect.DeepEqual(got, []string{"SLIPSTREAM_DNSAUTH_KEY=" + slipTestKey}) {
		t.Errorf("the client's environment: %q", got)
	}
	// "/bin/sh", the script, then the arguments as they were given, each one whole
	cmdline := readLines(t, filepath.Join(dir, "cmdline"))
	if len(cmdline) < 2 || !reflect.DeepEqual(cmdline[2:], args) {
		t.Errorf("the client's arguments: %q", cmdline)
	}
	if strings.Contains(strings.Join(cmdline, "\n"), slipTestKey) {
		t.Errorf("the key among the arguments: %q", cmdline)
	}
	eventually(t, "the client's lines in the log", func() bool {
		text := said.text()
		return strings.Contains(text, "[slipstream] the client listens") &&
			strings.Contains(text, "[slipstream] its key is <hidden>")
	})
	if text := said.text(); strings.Contains(text, slipTestKey) || !strings.Contains(text, "(environment: SLIPSTREAM_DNSAUTH_KEY)") ||
		!strings.Contains(text, "slipstream: starting "+path+" --quiet --tcp-listen-host=127.0.0.1 --tcp-listen-port=20001 --pin=<secret> --dnsauth") ||
		strings.Contains(text, "a pin with a space") {
		t.Errorf("the log:\n%s", text)
	}
	// it can gain no privileges by running a program (no sudo for a client that was taken over); a daemon that is
	// not root runs it as itself
	state := strings.Join(readLines(t, filepath.Join(dir, "status")), "\n")
	if !strings.Contains(state, "NoNewPrivs:\t1") || !strings.Contains(state, fmt.Sprintf("Uid:\t%d\t", os.Getuid())) {
		t.Errorf("the client's state:\n%s", state)
	}
	if pgid, err := syscall.Getpgid(pid); err != nil || pgid != pid || pgid == syscall.Getpgrp() {
		t.Errorf("the client's process group: %d %v (its pid %d, the test's group %d)", pgid, err, pid, syscall.Getpgrp())
	}

	// threads of the daemon's that end (a goroutine that ends on a locked thread takes it along) are not the
	// client's parent's end
	var threads sync.WaitGroup
	for range 32 {
		threads.Add(1)
		go func() {
			defer threads.Done()
			runtime.LockOSThread()
		}()
	}
	threads.Wait()
	time.Sleep(100 * time.Millisecond)
	if processGone(pid) {
		t.Fatal("the client ended with another thread of the daemon's")
	}

	var child int
	eventually(t, "the client's own child", func() bool {
		data, _ := os.ReadFile(filepath.Join(dir, "child"))
		child, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		return child != 0
	})
	set.stop()
	eventually(t, "the client and its child gone after the stop", func() bool { return processGone(pid) && processGone(child) })
	set.stop()
	// the thread the client was started from is gone with it: none of the daemon's that runs anything is left
	// unable to gain privileges. (The process's first thread is the one the runtime cannot end: where the client's
	// goroutine ran on it, it is parked for good.)
	first := filepath.Join("/proc/self/task", strconv.Itoa(os.Getpid()), "status")
	eventually(t, "no thread of the daemon's without new privileges", func() bool {
		tasks, _ := filepath.Glob("/proc/self/task/*/status")
		for _, task := range tasks {
			if data, err := os.ReadFile(task); err == nil && task != first && strings.Contains(string(data), "NoNewPrivs:\t1") {
				return false
			}
		}
		return len(tasks) > 0
	})
	if runs := readLines(t, filepath.Join(dir, "runs")); !reflect.DeepEqual(runs, []string{"1"}) {
		t.Errorf("started %v times", runs)
	}
}

// A client without dnsauth gets an empty environment, not the daemon's.
func TestSlipstreamClientEmptyEnvironment(t *testing.T) {
	t.Setenv("NIKO_TEST_DAEMONS_OWN", "not-for-the-client")
	dir, path := fakeSlipstream(t, "exec sleep 600")
	sl, said := testSlipstream(path)
	set, err := sl.run([]slipLaunch{{args: []string{"--quiet"}, env: []string{}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(set.stop)
	pid := clientPid(t, dir, 0)
	if got := readLines(t, filepath.Join(dir, "environ")); got != nil {
		t.Errorf("the client's environment: %q", got)
	}
	if !strings.Contains(said.text(), "(environment: )") {
		t.Errorf("the log:\n%s", said.text())
	}
	set.stop()
	if !processGone(pid) {
		t.Error("the client runs after the stop")
	}
}

// A client that cannot run is the start's error, in words that tell which: no client in the build, a file that is
// no program, arguments the client refuses (its own last line with them); and no client of the same start is left.
func TestSlipstreamStartFails(t *testing.T) {
	launch := slipLaunch{args: []string{"--frob"}, env: []string{}}

	// the client's file: beside the daemon's executable (the tests' has none), or where the daemon's environment says
	t.Setenv(slipstreamClientEnv, "")
	if _, err := (&slipstream{}).run([]slipLaunch{launch}); err == nil ||
		!strings.Contains(err.Error(), "slipstream: the client is not in this build (") {
		t.Errorf("no client beside the daemon: %v", err)
	}
	dir := t.TempDir()
	for name, c := range map[string]struct{ path, want string }{
		"a missing file":    {filepath.Join(dir, "none"), "slipstream: the client is not in this build ("},
		"a directory":       {dir, "slipstream: the client is not in this build ("},
		"a relative path":   {"slipstream-client", "is not an absolute path"},
		"a file not to run": {filepath.Join(dir, "data"), "slipstream: the client is not in this build ("},
		"not a program":     {filepath.Join(dir, "noise"), "slipstream: the client did not start ("},
	} {
		os.WriteFile(filepath.Join(dir, "data"), []byte("#!/bin/sh\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "noise"), []byte{0x7f, 'E', 'L', 'F', 0, 1, 2, 3}, 0o755)
		t.Setenv(slipstreamClientEnv, c.path)
		if set, err := (&slipstream{grace: time.Minute}).run([]slipLaunch{launch}); err == nil || !strings.Contains(err.Error(), c.want) {
			set.stop()
			t.Errorf("%s: %v", name, err)
		}
	}
	// under a daemon that is root the client is run by another user, who does not reach a file in root's directory:
	// said so
	if os.Geteuid() == 0 {
		t.Run("root", func(t *testing.T) {
			daemonIs(t, os.Geteuid)
			path := fakeSlipstreamIn(t, t.TempDir(), "exec sleep 600")
			sl, _ := testSlipstream(path)
			if set, err := sl.run([]slipLaunch{{args: []string{"--quiet"}, env: []string{}, user: "12345"}}); err == nil ||
				!strings.Contains(err.Error(), "permission denied: the client runs as user 12345, not as root, and that user must") {
				set.stop()
				t.Errorf("a client the user does not reach: %v", err)
			}
		})
	}
	// no launches: no client asked for, none missed
	if set, err := (&slipstream{}).run(nil); set != nil || err != nil {
		t.Errorf("no launches: %v %v", set, err)
	}

	// the client refuses its arguments (exit 1): its words
	refusing, path := fakeSlipstream(t, `echo "unknown option --frob" >&2
exit 1`)
	sl, said := testSlipstream(path)
	// the wait ends with the client: as long as a slow machine needs
	sl.grace = time.Minute
	if _, err := sl.run([]slipLaunch{launch}); err == nil ||
		err.Error() != "slipstream: the client refused its arguments: unknown option --frob" {
		t.Errorf("refused arguments: %v", err)
	}
	if runs := readLines(t, filepath.Join(refusing, "runs")); !reflect.DeepEqual(runs, []string{"1"}) {
		t.Errorf("a client that refused its arguments started %v times", runs)
	}
	if !strings.Contains(said.text(), "[slipstream] unknown option --frob") {
		t.Errorf("the log:\n%s", said.text())
	}

	// a client that ends in the middle of a line, its key in it, in pieces as a pipe gives them: the line is in the
	// log and in the error when the client is gone, the key in neither
	_, path = fakeSlipstream(t, `printf 'bad key %s' "$(printf %s "$SLIPSTREAM_DNSAUTH_KEY" | cut -c1-40)" >&2
sleep 0.2
printf '%s, no newline' "$(printf %s "$SLIPSTREAM_DNSAUTH_KEY" | cut -c41-)" >&2
exit 1`)
	sl, said = testSlipstream(path)
	sl.grace = time.Minute
	keyed := slipLaunch{args: []string{"--frob"}, env: []string{nikoconf.SlipstreamKeyEnv + "=" + outputValue}}
	if _, err := sl.run([]slipLaunch{keyed}); err == nil ||
		err.Error() != "slipstream: the client refused its arguments: bad key <hidden>, no newline" {
		t.Errorf("a last line without its end: %v", err)
	}
	if text := said.text(); !strings.Contains(text, "[slipstream] bad key <hidden>, no newline") ||
		strings.Contains(text, outputValue[:8]) || strings.Contains(text, outputValue[40:48]) {
		t.Errorf("the log:\n%s", text)
	}

	// two clients, the second one's start fails: the first does not stay
	dir, path = fakeSlipstream(t, `case "$*" in *second*) exit 1 ;; esac
exec sleep 600`)
	sl, _ = testSlipstream(path)
	sl.grace = time.Minute
	if _, err := sl.run([]slipLaunch{{args: []string{"first"}, env: []string{}}, {args: []string{"second"}, env: []string{}}}); err == nil {
		t.Fatal("the second client's refusal is no error")
	}
	// the first one's pid, unless the stop came before it wrote one
	if data, err := os.ReadFile(filepath.Join(dir, "pid")); err == nil {
		pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
		eventually(t, "the first client gone", func() bool { return processGone(pid) })
	}
}

// A try sends nothing to the network (matrix 1.69.3: the node's server saw a handshake from the try at every Connect):
// its client's resolvers are sockets of the daemon's own, and the resolvers it was given get not one datagram from
// it, whatever the form they are given in; the run sends to them. What the client said in a try that went well is not
// in the log (the answer to its stop); what a run's says is, but its streams' lines, its error as warnings.
func TestSlipstreamTrySendsNothing(t *testing.T) {
	var resolvers []string
	var counts []*atomic.Int64
	for range 4 {
		conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		count := &atomic.Int64{}
		go func() {
			buffer := make([]byte, 2048)
			for {
				if _, _, err := conn.ReadFrom(buffer); err != nil {
					return
				}
				count.Add(1)
			}
		}()
		resolvers = append(resolvers, conn.LocalAddr().String())
		counts = append(counts, count)
	}
	dir, path := fakeSlipstream(t, clientListens("query"))
	sent := filepath.Join(dir, "sent")
	sl, said := testSlipstream(path)
	launch, _ := portLaunch(t)
	launch.args = append(launch.args, "--domain=s.example.com", "--resolver="+resolvers[0], "--resolver", resolvers[1],
		"-r", resolvers[2], "-r"+resolvers[3], "--pin=exampleSlipPinAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
	launch.env = []string{"NIKO_TEST_SLIPSTREAM_SENT=" + sent}

	// as long as a slow machine needs for the client to have sent to each of its resolvers
	sl.grace = 3 * time.Second
	if err := sl.try([]slipLaunch{launch}); err != nil {
		t.Fatal(err)
	}
	reached := readLines(t, sent)
	if len(reached) != 4 {
		t.Fatalf("the tried client reached %q, not 4 resolvers", reached)
	}
	for _, address := range reached {
		if !strings.HasPrefix(address, "127.0.0.1:") || slices.Contains(resolvers, address) {
			t.Errorf("the tried client sent to %s (the resolvers: %q)", address, resolvers)
		}
	}
	// the try is over and its client gone: what it sent has arrived
	time.Sleep(100 * time.Millisecond)
	for i, count := range counts {
		if n := count.Load(); n != 0 {
			t.Errorf("resolver %s got %d datagrams from the try", resolvers[i], n)
		}
	}
	if text := said.text(); !strings.Contains(text, "slipstream: trying "+path) || strings.Contains(text, "[slipstream]") {
		t.Errorf("the try's log:\n%s", text)
	}

	// the run: the resolvers it was given
	if err := os.Remove(sent); err != nil {
		t.Fatal(err)
	}
	sl.grace = 0
	set, err := sl.run([]slipLaunch{launch})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(set.stop)
	eventually(t, "each resolver's datagrams from the run", func() bool {
		for _, count := range counts {
			if count.Load() == 0 {
				return false
			}
		}
		return true
	})
	eventually(t, "the run's lines in the log", func() bool {
		return strings.Contains(said.text(), "[slipstream] a warning of the client's")
	})
	text := said.text()
	for _, want := range []string{"[slipstream] Listening on 127.0.0.1 port 1...", "[slipstream] Starting connection to 127.0.0.1"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q not in the log:\n%s", want, text)
		}
	}
	for _, chatter := range []string{"Accepted connection", "[0:7]"} {
		if strings.Contains(text, chatter) {
			t.Errorf("a stream's line %q in the log:\n%s", chatter, text)
		}
	}
	if warnings := said.warnings(); !strings.Contains(warnings, "[slipstream] a warning of the client's") ||
		strings.Contains(warnings, "Starting connection") {
		t.Errorf("the warnings: %q", warnings)
	}
}

// What a client said in a try goes to the log where the try failed: the client ended by itself, in its own words.
func TestSlipstreamTryFails(t *testing.T) {
	_, path := fakeSlipstream(t, `echo "Listening on 127.0.0.1 port 1..."
echo "Client error: --tcp-listen-host is not an IPv4 address" >&2
exit 1`)
	sl, said := testSlipstream(path)
	sl.grace = time.Minute
	err := sl.try([]slipLaunch{{args: []string{"--resolver=192.0.2.1"}, env: []string{}}})
	if err == nil || err.Error() != "slipstream: the client refused its arguments: Client error: --tcp-listen-host is not an IPv4 address" {
		t.Errorf("the try: %v", err)
	}
	text := said.text()
	if !strings.Contains(text, "[slipstream] Listening on 127.0.0.1 port 1...") ||
		!strings.Contains(said.warnings(), "[slipstream] Client error: --tcp-listen-host is not an IPv4 address") ||
		strings.Contains(text, "192.0.2.1") {
		t.Errorf("the log:\n%s", text)
	}
}

// A client that ends by itself is started again (its server went silent, its handshake failed: exit 2), with what it
// said in the log; one whose server shows another key than the pinned one (exit 3) is not, and the log says why.
func TestSlipstreamRestart(t *testing.T) {
	dir, path := fakeSlipstream(t, `[ "$n" = 1 ] && { sleep 0.3; echo "the handshake failed" >&2; exit 2; }
exec sleep 600`)
	sl, said := testSlipstream(path)
	sl.grace = 50 * time.Millisecond
	set, err := sl.run([]slipLaunch{{args: []string{"--quiet"}, env: []string{}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(set.stop)
	first := clientPid(t, dir, 0)
	second := clientPid(t, dir, first)
	if !strings.Contains(said.text(), "slipstream: the client ended (exit status 2): the handshake failed; started again in 1s") {
		t.Errorf("the log:\n%s", said.text())
	}
	set.stop()
	if !processGone(second) {
		t.Error("the client runs after the stop")
	}

	dir, path = fakeSlipstream(t, `sleep 0.3
echo "the server's key differs" >&2
exit 3`)
	sl, said = testSlipstream(path)
	sl.grace = 50 * time.Millisecond
	if set, err = sl.run([]slipLaunch{{args: []string{"--quiet"}, env: []string{}}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(set.stop)
	select {
	case <-set.procs[0].done:
	case <-time.After(10 * time.Second):
		t.Fatal("a client whose server's key is not the pinned one is kept")
	}
	if want := "slipstream: the server's key is not the pinned one: the server's key differs; not started again"; !strings.Contains(said.text(), want) {
		t.Errorf("the log:\n%s", said.text())
	}
	if runs := readLines(t, filepath.Join(dir, "runs")); !reflect.DeepEqual(runs, []string{"1"}) {
		t.Errorf("started %v times", runs)
	}
}

// A client that does not end when asked is killed, with what it started.
func TestSlipstreamStubbornClient(t *testing.T) {
	dir, path := fakeSlipstream(t, `trap '' TERM
sleep 600 &
echo $! > "$here/child"
wait`)
	sl, _ := testSlipstream(path)
	set, err := sl.run([]slipLaunch{{args: []string{"--quiet"}, env: []string{}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(set.stop)
	pid := clientPid(t, dir, 0)
	var child int
	eventually(t, "the client's own child", func() bool {
		data, _ := os.ReadFile(filepath.Join(dir, "child"))
		child, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		return child != 0
	})
	began := time.Now()
	set.stop()
	if took := time.Since(began); took < slipstreamPatience || took > slipstreamPatience+5*time.Second {
		t.Errorf("the stop took %v", took)
	}
	eventually(t, "the client and its child gone", func() bool { return processGone(pid) && processGone(child) })
}

// A daemon that is killed leaves no client: the kernel ends it with the daemon (no stop of the daemon's runs then).
// The daemon is this test's program started again as TestSlipstreamHelperDaemon.
func TestSlipstreamDiesWithDaemon(t *testing.T) {
	dir, path := fakeSlipstream(t, "exec sleep 600")
	daemon := exec.Command(os.Args[0], "-test.run=^TestSlipstreamHelperDaemon$")
	daemon.Env = append(os.Environ(), "NIKO_TEST_SLIPSTREAM_DAEMON="+path)
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		daemon.Process.Kill()
		daemon.Wait()
	})
	pid := clientPid(t, dir, 0)
	time.Sleep(100 * time.Millisecond)
	if processGone(pid) {
		t.Fatal("the client ended under a daemon that lives")
	}
	if err := daemon.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	daemon.Wait()
	eventually(t, "the client gone with the daemon", func() bool { return processGone(pid) })
}

// TestSlipstreamHelperDaemon is TestSlipstreamDiesWithDaemon's daemon: it runs the client and waits to be killed.
func TestSlipstreamHelperDaemon(t *testing.T) {
	path := os.Getenv("NIKO_TEST_SLIPSTREAM_DAEMON")
	if path == "" {
		t.Skip("TestSlipstreamDiesWithDaemon's own")
	}
	sl, _ := testSlipstream(path)
	launch := slipLaunch{args: []string{"--quiet"}, env: []string{nikoconf.SlipstreamKeyEnv + "=" + slipTestKey},
		user: os.Getenv("NIKO_TEST_SLIPSTREAM_USER")}
	if launch.user != "" {
		// a daemon that is root, as it is
		slipstreamEuid = os.Geteuid
	}
	if state := os.Getenv("NIKO_TEST_SLIPSTREAM_STATE"); state != "" {
		// what this daemon is, for the test to see
		data, _ := os.ReadFile("/proc/self/status")
		if err := os.WriteFile(state, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sl.run([]slipLaunch{launch}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Minute)
}

// Whose process a client is: under a daemon that is not root, the daemon's; under one that is root, the user's it
// runs for, with the group of no one and no other groups, and never root's nor nobody's: for root's own rows, for a
// caller the daemon names no uid of and for the overflow uid there is no start at all, and the error says what to do.
func TestSlipstreamIdentity(t *testing.T) {
	daemonIs(t, func() int { return 1000 })
	for _, user := range []string{"1000", "0", "local", "", "65534"} {
		if uid, err := slipstreamIdentity(user); uid != -1 || err != nil {
			t.Errorf("a daemon that is not root, for %q: %d %v", user, uid, err)
		}
	}
	if attr := slipstreamProcAttr(-1); !attr.Setpgid || attr.Pdeathsig != syscall.SIGKILL || attr.Credential != nil {
		t.Errorf("the client's process as the daemon's user: %+v", attr)
	}
	daemonIs(t, func() int { return 0 })
	for user, want := range map[string]int64{"1000": 1000, "1": 1, "65533": 65533, "65535": 65535, "4294967294": 4294967294} {
		if uid, err := slipstreamIdentity(user); uid != want || err != nil {
			t.Errorf("a daemon that is root, for %q: %d %v", user, uid, err)
		}
	}
	for _, user := range []string{"0", "local", "", "-1", "65534", "4294967295", "4294967296", "1000 ", "+7", "0x10", "S-1-5-21-1"} {
		if uid, err := slipstreamIdentity(user); err == nil || !strings.Contains(err.Error(), "the service runs as root") ||
			!strings.Contains(err.Error(), "as an ordinary user") {
			t.Errorf("a daemon that is root, for %q: %d %v", user, uid, err)
		}
	}
	attr := slipstreamProcAttr(1000)
	if cred := attr.Credential; !attr.Setpgid || attr.Pdeathsig != syscall.SIGKILL || cred == nil || cred.Uid != 1000 ||
		cred.Gid != 65534 || cred.Groups == nil || len(cred.Groups) != 0 || cred.NoSetGroups {
		t.Errorf("the client's process as a user's: %+v %+v", attr, cred)
	}

	// refused before any process: a client's start, and Connect, whose caller here is development mode's "local"
	dir, path := fakeSlipstream(t, "exec sleep 600")
	sl, _ := testSlipstream(path)
	for _, user := range []string{"0", "local", "65534"} {
		if set, err := sl.run([]slipLaunch{{args: []string{"--quiet"}, env: []string{}, user: user}}); err == nil ||
			!strings.Contains(err.Error(), "as an ordinary user") {
			set.stop()
			t.Errorf("a client for %q under a daemon that is root: %v", user, err)
		}
	}
	s := storeServer(t.TempDir())
	s.slip.client = func() (string, error) { return path, nil }
	t.Cleanup(s.slip.close)
	starts := 0
	s.start = func(context.Context, string, *boxdd.SystemProxy, func() error) error {
		starts++
		return nil
	}
	client := serve(t, s)
	runImport(t, client, slipLink, 0)
	_, err := client.Connect(context.Background(), &nikopb.ConnectRequest{ProfileId: 1})
	if code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), `does not know who that is ("local")`) ||
		!strings.Contains(err.Error(), "connect through the service's socket as an ordinary user") {
		t.Errorf("Connect under a daemon that is root, in development mode: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if _, err = os.Stat(filepath.Join(dir, "runs")); !os.IsNotExist(err) || starts != 0 {
		t.Errorf("a refused user's client started (%v), the core's start asked %d times", err, starts)
	}
}

// clientState is a fake client's own state as the kernel had it (the fake's "status"), each line's fields.
func clientState(t *testing.T, dir string) [][]string {
	t.Helper()
	var state [][]string
	for _, line := range readLines(t, filepath.Join(dir, "status")) {
		state = append(state, strings.Fields(line))
	}
	return state
}

// Under a daemon that is root (this test as root: desktop.yml runs it so) the client is the user's process, not
// root's: that user's id, the group of no one, no other groups, no capability of any set, no privileges to gain, the
// key in its environment all the same; the kernel still ends it with a daemon that is killed, across the change of
// user; its port is its own by its user too, and a port root listens on is not; and for root's own rows, and for no
// one's, nothing is started.
func TestSlipstreamAsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("for a daemon that is root")
	}
	daemonIs(t, os.Geteuid)
	none := "0000000000000000"
	dir, path := fakeSlipstream(t, "exec sleep 600")
	daemon := exec.Command(os.Args[0], "-test.run=^TestSlipstreamHelperDaemon$")
	daemon.Env = append(os.Environ(), "NIKO_TEST_SLIPSTREAM_DAEMON="+path, "NIKO_TEST_SLIPSTREAM_USER=12345")
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		daemon.Process.Kill()
		daemon.Wait()
	})
	pid := clientPid(t, dir, 0)
	if state, want := clientState(t, dir), [][]string{{"Uid:", "12345", "12345", "12345", "12345"},
		{"Gid:", "65534", "65534", "65534", "65534"}, {"Groups:"}, {"CapInh:", none}, {"CapPrm:", none}, {"CapEff:", none},
		{"CapAmb:", none}, {"NoNewPrivs:", "1"}}; !reflect.DeepEqual(state, want) {
		t.Errorf("the client's state: %q, want %q", state, want)
	}
	if got := readLines(t, filepath.Join(dir, "environ")); !reflect.DeepEqual(got, []string{"SLIPSTREAM_DNSAUTH_KEY=" + slipTestKey}) {
		t.Errorf("the client's environment: %d variables", len(got))
	}
	if processGone(pid) {
		t.Fatal("the client ended under a daemon that lives")
	}
	daemon.Process.Kill()
	daemon.Wait()
	eventually(t, "the client gone with the daemon", func() bool { return processGone(pid) })

	// root's own rows, a caller of no uid, no one's uid: no process
	dir, path = fakeSlipstream(t, "exec sleep 600")
	sl, _ := testSlipstream(path)
	for _, user := range []string{"0", "local", "65534", ""} {
		if set, err := sl.run([]slipLaunch{{args: []string{"--quiet"}, env: []string{}, user: user}}); err == nil ||
			!strings.Contains(err.Error(), "as an ordinary user") {
			set.stop()
			t.Errorf("a client for %q: %v", user, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "runs")); !os.IsNotExist(err) {
		t.Errorf("a client was started for a user it is not run as: %v", err)
	}

	// the user's client listens on its port: up, the socket that user's
	binary := sharedBinary(t)
	port := closedPort(t)
	launch := slipLaunch{args: []string{"--tcp-listen-port=" + strconv.Itoa(port)}, env: []string{}, port: port, user: "12345"}
	dir, path = fakeSlipstream(t, clientListensWith(binary, "1"))
	sl, _ = testSlipstream(path)
	set, err := sl.run([]slipLaunch{launch})
	if err != nil {
		t.Fatal(err)
	}
	if listeners, err := slipstreamListeners(port); err != nil || len(listeners) != 1 || listeners[0].uid != 12345 {
		t.Errorf("who listens on the client's port: %+v %v", listeners, err)
	}
	if listens, err := slipstreamListens(clientPid(t, dir, 0), 0, port); listens || err == nil {
		t.Errorf("the user's socket taken for root's: %v", err)
	}
	set.stop()
	// a port another user listens on (root here) is not the client's
	stranger, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer stranger.Close()
	_, path = fakeSlipstream(t, "exec sleep 600")
	sl, _ = testSlipstream(path)
	if set, err = sl.run([]slipLaunch{launch}); err == nil ||
		!strings.Contains(err.Error(), fmt.Sprintf("another program (user 0) listens on the client's port %d", port)) {
		set.stop()
		t.Errorf("a port of root's: %v", err)
	}
}

// A daemon that is not root and has capabilities of its own (a unit with a User and AmbientCapabilities) gives its
// client none of them: a program run by an ordinary user would keep the ambient ones as its own. As root, to make
// such a daemon.
func TestSlipstreamAmbientCapabilities(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("as root: it makes a daemon with capabilities")
	}
	dir, path := fakeSlipstream(t, "exec sleep 600")
	daemon := exec.Command(sharedBinary(t), "-test.run=^TestSlipstreamHelperDaemon$")
	daemon.Dir = dir
	daemon.Env = append(os.Environ(), "NIKO_TEST_SLIPSTREAM_DAEMON="+path, "NIKO_TEST_SLIPSTREAM_STATE="+filepath.Join(dir, "daemon"))
	daemon.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 12345, Gid: 65534, Groups: []uint32{}},
		AmbientCaps: []uintptr{unix.CAP_NET_ADMIN, unix.CAP_NET_RAW}}
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		daemon.Process.Kill()
		daemon.Wait()
	})
	clientPid(t, dir, 0)
	// the daemon has them, in every set that counts
	had := fmt.Sprintf("%016x", 1<<unix.CAP_NET_ADMIN|1<<unix.CAP_NET_RAW)
	for _, line := range readLines(t, filepath.Join(dir, "daemon")) {
		fields := strings.Fields(line)
		switch fields[0] {
		case "CapInh:", "CapPrm:", "CapEff:", "CapAmb:":
			if fields[1] != had {
				t.Fatalf("the daemon's %s %s, want %s: no daemon with capabilities", fields[0], fields[1], had)
			}
		case "Uid:":
			if fields[1] != "12345" {
				t.Fatalf("the daemon's user: %q", fields)
			}
		}
	}
	none := "0000000000000000"
	if state, want := clientState(t, dir), [][]string{{"Uid:", "12345", "12345", "12345", "12345"},
		{"Gid:", "65534", "65534", "65534", "65534"}, {"Groups:"}, {"CapInh:", none}, {"CapPrm:", none}, {"CapEff:", none},
		{"CapAmb:", none}, {"NoNewPrivs:", "1"}}; !reflect.DeepEqual(state, want) {
		t.Errorf("the client's state: %q, want %q", state, want)
	}
}

// dnsauth's key of a node's device for a service, as the app derives it (DnsAuthKeyTest.kt: dnsauth-v1 §2's vector
// and the core's own second one), and what has no key.
func TestSlipstreamKey(t *testing.T) {
	deviceKey := make([]byte, 32)
	for i := range deviceKey {
		deviceKey[i] = byte(i)
	}
	node := func(id, key string) nikoray.Node {
		n := nikoray.Node{Host: "node.example.com", DeviceKey: key}
		n.SPA.NodeID = id
		return n
	}
	nodes := []nikoray.Node{node("a0a1a2a3a4a5a6a7a8a9aaabacadaeaf", hex.EncodeToString(deviceKey)),
		node(strings.Repeat("33", 16), strings.Repeat("11", 32)), node(strings.Repeat("44", 16), "abcd")}
	for _, c := range []struct {
		node, want string
	}{
		{"a0a1a2a3a4a5a6a7a8a9aaabacadaeaf", "0b485b425e8b19e0ec7c0362d55fdc34338147f984b87ee005455c8f5fc68b1c"},
		{strings.Repeat("33", 16), "2f9bd5e6fc2ef3f56206998eee87f2d4b798a66c3c846ef34eff2f2647599bd5"},
	} {
		launches, err := slipstreamLaunches("1000", nodes, []nikoconf.SlipstreamLaunch{{Args: []string{"--dnsauth"}, LocalPort: 7001,
			DNSAuth: &nikoconf.SlipstreamAuth{NodeID: c.node, ServiceID: 3}}})
		if err != nil || len(launches) != 1 {
			t.Fatalf("%s: %v", c.node, err)
		}
		if got := launches[0]; !reflect.DeepEqual(got.env, []string{"SLIPSTREAM_DNSAUTH_KEY=" + c.want}) ||
			!reflect.DeepEqual(got.args, []string{"--dnsauth"}) || got.port != 7001 || got.user != "1000" {
			t.Errorf("%s: %q %q", c.node, got.args, got.env)
		} else if text := got.String(); strings.Contains(text, c.want) || text != "--dnsauth (environment: SLIPSTREAM_DNSAUTH_KEY)" {
			t.Errorf("%s: the launch in words: %s", c.node, text)
		}
	}
	// unsigned: an environment that is empty, and not nil (the daemon's own)
	launches, err := slipstreamLaunches("1000", nil, []nikoconf.SlipstreamLaunch{{Args: []string{"--quiet"}}})
	if err != nil || len(launches) != 1 || launches[0].env == nil || len(launches[0].env) != 0 {
		t.Errorf("unsigned: %v %v", launches, err)
	}
	// the build's --quiet is not the daemon's: it reads the client's output itself (slipChatter), and the build's
	// arguments stay as they were
	built := []nikoconf.SlipstreamLaunch{{Args: []string{"--quiet", "--tcp-listen-port=7001", "--domain=s.example.com"}}}
	launches, err = slipstreamLaunches("1000", nil, built)
	if err != nil || !reflect.DeepEqual(launches[0].args, []string{"--tcp-listen-port=7001", "--domain=s.example.com"}) ||
		built[0].Args[0] != "--quiet" {
		t.Errorf("--quiet: %q %v, the build's %q", launches[0].args, err, built[0].Args)
	}
	// the node's values go into the client's environment, in a fixed order and only those four: a kept launch is a
	// file, and LD_PRELOAD is not the client's to be given
	withEnv := []nikoconf.SlipstreamLaunch{{Args: []string{"--tcp-listen-port=7001"}, Env: map[string]string{
		"SLIPSTREAM_SNI": "cdn.example.net", "SLIPSTREAM_DOMAIN": "s.example.com", "SLIPSTREAM_PIN": "p", "SLIPSTREAM_ALPN": "a"}}}
	launches, err = slipstreamLaunches("1000", nil, withEnv)
	if err != nil || !reflect.DeepEqual(launches[0].env, []string{"SLIPSTREAM_DOMAIN=s.example.com", "SLIPSTREAM_PIN=p",
		"SLIPSTREAM_ALPN=a", "SLIPSTREAM_SNI=cdn.example.net"}) {
		t.Errorf("the node's values: %q %v", launches[0].env, err)
	}
	if text := launches[0].String(); strings.Contains(text, "s.example.com") || strings.Contains(text, "cdn.example.net") {
		t.Errorf("the log's line holds the node's values: %s", text)
	}
	if _, err = slipstreamLaunches("1000", nil, []nikoconf.SlipstreamLaunch{{Env: map[string]string{"LD_PRELOAD": "/x"}}}); err == nil {
		t.Errorf("LD_PRELOAD taken into the client's environment")
	}
	for name, auth := range map[string]nikoconf.SlipstreamAuth{
		"a node not imported":          {NodeID: strings.Repeat("55", 16), ServiceID: 3},
		"a device key that is not one": {NodeID: strings.Repeat("44", 16), ServiceID: 3},
		"a service id past 16 bits":    {NodeID: strings.Repeat("33", 16), ServiceID: 0x10000},
	} {
		if _, err = slipstreamLaunches("1000", nodes, []nikoconf.SlipstreamLaunch{{DNSAuth: &auth}}); err == nil {
			t.Errorf("%s: a key", name)
		}
	}
}

// an unsigned slipstream row: a VLESS server behind the tunnel, one resolver
const slipLink = "vless://00000000-0000-4000-8000-000000000008@vless.example.org:443?encryption=none&security=none&type=tcp" +
	"&niko-dns=slipstream%3B198.51.100.53%3Bs.example.com%3B1" +
	"&niko-slip=v1%3BexampleSlipPinAAAAAAAAAAAAAAAAAAAAAAAAAAAAA%3Bk3v9q2xw%3Bexample.com#slip"

// slipConfig are the parts of a built config a slipstream row shows in: the port its outbound dials on 127.0.0.1, and
// the core's mapping port with the resolver it carries the client's queries to.
func slipConfig(t *testing.T, config string) (dial, mapping int, resolver string) {
	t.Helper()
	built := parseConfig(t, config)
	if out := built.Outbounds[0]; out["server"] == "127.0.0.1" {
		port, _ := out["server_port"].(float64)
		dial = int(port)
	}
	for _, in := range built.Inbounds {
		if in["type"] == "direct" {
			port, _ := in["listen_port"].(float64)
			mapping = int(port)
			resolver, _ = in["override_address"].(string)
		}
	}
	if dial == 0 || mapping == 0 {
		t.Fatalf("no slipstream in the config: %s", config)
	}
	return dial, mapping, resolver
}

// Connect to a slipstream row tries its client, starts the core, and then runs the client beside it, with the
// arguments of the config's ports; a client that cannot run is Connect's error and the core is not asked to start; a
// core that does not start leaves no client; the next Connect's clients take the place of the last one's.
func TestConnectSlipstream(t *testing.T) {
	dir, path := fakeSlipstream(t, `[ -e "$here/refuse" ] && { echo "unknown option" >&2; exit 1; }
[ -e "$here/core" ] || echo "$n" >> "$here/before-the-core"
`+clientListens("1"))
	root := t.TempDir()
	s := storeServer(root)
	var missing error
	s.slip.client = func() (string, error) { return path, missing }
	said := &slipLog{}
	s.slip.say = said.say
	t.Cleanup(s.slip.close)
	var started []string
	var refusal error
	// the core's start, and whether it is over (the file "core", which the fake client looks for)
	s.start = func(_ context.Context, config string, _ *boxdd.SystemProxy, _ func() error) error {
		started = append(started, config)
		if refusal == nil {
			os.WriteFile(filepath.Join(dir, "core"), nil, 0o600)
		}
		return refusal
	}
	client := serve(t, s)
	ctx := context.Background()
	if ids := runImport(t, client, slipLink+"\n"+socksLink, 0).Ids; len(ids) != 2 {
		t.Fatalf("imported %v", ids)
	}
	connect := func(id int64) error {
		t.Helper()
		os.Remove(filepath.Join(dir, "core"))
		_, err := client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: id})
		return err
	}

	// no client in this build: said, and the core that runs is left alone
	missing = fmt.Errorf("slipstream: the client is not in this build (%s)", path)
	if err := connect(1); code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "the client is not in this build") {
		t.Fatalf("without a client: %v", err)
	}
	missing = nil
	// a client that refuses what it is started with: its words, and the core as it was
	if err := os.WriteFile(filepath.Join(dir, "refuse"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.slip.grace = time.Minute
	if err := connect(1); code(err) != codes.FailedPrecondition ||
		!strings.Contains(err.Error(), "slipstream: the client refused its arguments: unknown option") {
		t.Fatalf("a client that refuses its arguments: %v", err)
	}
	// a try that failed: what the client said is in the log
	if !strings.Contains(said.warnings(), "[slipstream] unknown option") {
		t.Errorf("the log of a try that failed:\n%s", said.text())
	}
	if len(started) != 0 {
		t.Fatalf("the core started without its client: %d", len(started))
	}
	os.Remove(filepath.Join(dir, "refuse"))
	s.slip.grace = 0

	// tried before the core (the client's second start here: the refusal was the first), run after it
	if err := connect(1); err != nil {
		t.Fatal(err)
	}
	tried := runPid(t, dir, 2)
	first := runPid(t, dir, 3)
	if !processGone(tried) {
		t.Error("the client that was tried runs on")
	}
	if early := readLines(t, filepath.Join(dir, "before-the-core")); !reflect.DeepEqual(early, []string{"2"}) {
		t.Errorf("the client's starts before the core's: %v, want the try alone", early)
	}
	dial, mapping, resolver := slipConfig(t, started[0])
	if resolver != "198.51.100.53" {
		t.Errorf("the mapping port's resolver: %s", resolver)
	}
	// the build's arguments but --quiet: the daemon reads the client's output itself
	want := []string{"--tcp-listen-host=127.0.0.1", fmt.Sprintf("--tcp-listen-port=%d", dial),
		fmt.Sprintf("--resolver=127.0.0.1:%d", mapping)}
	if cmdline := readLines(t, filepath.Join(dir, "cmdline")); len(cmdline) < 2 || !reflect.DeepEqual(cmdline[2:], want) {
		t.Errorf("the client's arguments: %q, want %q", cmdline, want)
	}
	// the log names neither the node nor its zone (matrix 1.69.3): the start's line has the rest, the try's its own
	// resolver, not the core's mapping port
	starting := fmt.Sprintf("slipstream: starting %s --tcp-listen-host=127.0.0.1 --tcp-listen-port=%d "+
		"--resolver=127.0.0.1:%d (environment: SLIPSTREAM_DOMAIN SLIPSTREAM_PIN SLIPSTREAM_ALPN SLIPSTREAM_SNI)", path, dial, mapping)
	text := said.text()
	if !strings.Contains(text, starting) {
		t.Errorf("no %q in the log:\n%s", starting, text)
	}
	for _, value := range []string{"s.example.com", "exampleSlipPin", "k3v9q2xw", "example.com"} {
		if strings.Contains(text, value) {
			t.Errorf("%q in the log:\n%s", value, text)
		}
	}
	trying := fmt.Sprintf("slipstream: trying %s --tcp-listen-host=127.0.0.1 --tcp-listen-port=%d --resolver=127.0.0.1:", path, dial)
	if !strings.Contains(text, trying) {
		t.Errorf("no %q in the log:\n%s", trying, text)
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "slipstream: trying ") && strings.Contains(line, fmt.Sprintf("--resolver=127.0.0.1:%d ", mapping)) {
			t.Errorf("the try's resolver is the core's mapping port: %s", line)
		}
	}
	// the node's values are in the client's environment, in none of its arguments (/proc/<pid>/cmdline), and no key
	wantEnviron := []string{"SLIPSTREAM_DOMAIN=s.example.com", "SLIPSTREAM_PIN=exampleSlipPinAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"SLIPSTREAM_ALPN=k3v9q2xw", "SLIPSTREAM_SNI=example.com"}
	if environ := readLines(t, filepath.Join(dir, "environ")); !reflect.DeepEqual(environ, wantEnviron) {
		t.Errorf("the client's environment: %q, want %q", environ, wantEnviron)
	}
	for _, arg := range readLines(t, filepath.Join(dir, "cmdline")) {
		for _, value := range []string{"s.example.com", "exampleSlipPin", "k3v9q2xw", "example.com"} {
			if strings.Contains(arg, value) {
				t.Errorf("the client's argument %q holds %q", arg, value)
			}
		}
	}
	coreReads(t, started[0])
	// kept for the daemon's own next start of this config
	u, err := s.users.openDir(s.users.dirOf("local"))
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(u.store.Dir(), slipstreamRecordName)
	if info, err := os.Stat(record); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the kept clients: %v %v", info, err)
	}

	// again: the new core's client, the last one's gone
	if err := connect(1); err != nil {
		t.Fatal(err)
	}
	second := runPid(t, dir, 5)
	eventually(t, "the first Connect's client gone", func() bool { return processGone(first) })
	if processGone(second) {
		t.Fatal("the second Connect's client does not run")
	}

	// the core does not start: its client does not stay
	refusal = errors.New("the core does not start")
	if err := connect(1); err == nil {
		t.Fatal("a core that did not start, and no error")
	}
	third := runPid(t, dir, 6)
	eventually(t, "the client tried for a core that did not start gone", func() bool { return processGone(third) })
	if runs := readLines(t, filepath.Join(dir, "runs")); !reflect.DeepEqual(runs, []string{"6"}) {
		t.Errorf("the client's starts: %v, a client beside a core that did not start", runs)
	}
	refusal = nil

	// a row without slipstream: no client, none kept
	if err := connect(2); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the slipstream row's client gone", func() bool { return processGone(second) })
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Errorf("the kept clients after a Connect without slipstream: %v", err)
	}
}

// A caller the daemon's start would refuse (another user owns the daemon) gets no process of the daemon's started
// for a slipstream row: refused in the daemon's words before the client is tried, and the core's start not asked.
// With no owner yet, or the caller its owner, Connect goes on.
func TestConnectSlipstreamNotTheOwner(t *testing.T) {
	dir, path := fakeSlipstream(t, clientListens("1"))
	s := storeServer(t.TempDir())
	s.slip.client = func() (string, error) { return path, nil }
	t.Cleanup(s.slip.close)
	starts := 0
	s.start = func(context.Context, string, *boxdd.SystemProxy, func() error) error {
		starts++
		return nil
	}
	owner := "1000"
	s.daemonOwner = func() string { return owner }
	client := serve(t, s)
	ctx := context.Background()
	if ids := runImport(t, client, slipLink+"\n"+socksLink, 0).Ids; len(ids) != 2 {
		t.Fatalf("imported %v", ids)
	}
	_, err := client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: 1})
	if code(err) != codes.PermissionDenied || !strings.Contains(err.Error(), "the service is owned by another user") {
		t.Fatalf("another user's Connect: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if _, err = os.Stat(filepath.Join(dir, "runs")); !os.IsNotExist(err) || starts != 0 {
		t.Fatalf("another user's Connect: the client started (%v), the core's start asked %d times", err, starts)
	}
	// nor does their URL test, which is the owner's alone
	if tests, _, err := runTest(t, ctx, client, &nikopb.TestRequest{Mode: nikopb.TestRequest_URL_TEST}); err == nil &&
		tests[1].GetStatus() == nikopb.ProfileTest_AVAILABLE {
		t.Fatalf("another user's URL test: %v", tests[1])
	}
	if _, err = os.Stat(filepath.Join(dir, "runs")); !os.IsNotExist(err) {
		t.Fatalf("another user's URL test: the client started (%v)", err)
	}
	// a row without slipstream is the daemon's own to refuse or take, as before
	if _, err = client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: 2}); err != nil || starts != 1 {
		t.Fatalf("a row without slipstream: %v, %d starts", err, starts)
	}
	// what a Connect leaves to be done asks for the owner too
	s.background.Wait()
	for _, owner = range []string{"", "local"} {
		if _, err = client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: 1}); err != nil {
			t.Fatalf("owner %q: %v", owner, err)
		}
		s.background.Wait()
	}
	if runs := readLines(t, filepath.Join(dir, "runs")); !reflect.DeepEqual(runs, []string{"4"}) {
		t.Errorf("the client's starts: %v", runs)
	}
	// the owner as the daemon keeps it (owner.json): another user's, and one that does not read, start nothing
	s.daemonOwner = nil
	file := filepath.Join(s.users.root, "owner.json")
	for content, want := range map[string]codes.Code{`{"user_id":"1000","session_id":1}`: codes.PermissionDenied,
		`{"user_id":`: codes.FailedPrecondition, `[]`: codes.FailedPrecondition} {
		if err = os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err = client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: 1}); code(err) != want {
			t.Errorf("owner.json %s: %v", content, err)
		}
	}
	time.Sleep(200 * time.Millisecond)
	if runs := readLines(t, filepath.Join(dir, "runs")); !reflect.DeepEqual(runs, []string{"4"}) || starts != 3 {
		t.Errorf("after the refusals the client's starts: %v, the core's %d", runs, starts)
	}
	for _, content := range []string{`{"user_id":"local","session_id":0}`, ""} {
		if content == "" {
			err = os.Remove(file)
		} else {
			err = os.WriteFile(file, []byte(content), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err = client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: 1}); err != nil {
			t.Errorf("owner.json %q: %v", content, err)
		}
	}
}

// slipPayload is the every-kind subscription with one row: a slipstream tunnel under dnsauth, as raycontrol's sub.go
// writes it (niko-dns=slipstream;;zone;svc, niko-slip=v1;pin;ALPN;SNI), its resolvers left to the client.
func slipPayload(t *testing.T) string {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal([]byte(golden(t, "payloads/every-kind/payload.json")), &payload); err != nil {
		t.Fatal(err)
	}
	payload["profiles"] = []any{map[string]any{"svc": 11, "name": "slip", "link": "vless://00000000-0000-4000-8000-000000000008@inner:1" +
		"?type=raw&encryption=mlkem768x25519plus.native.0rtt.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" +
		"&niko-node=11111111111111111111111111111111&niko-svc=11&niko-dnsauth=v1" +
		"&niko-dns=slipstream%3B%3Bs.node.example.com%3B11" +
		"&niko-slip=v1%3BexampleSlipPinAAAAAAAAAAAAAAAAAAAAAAAAAAAAA%3Bk3v9q2xw%3Bexample.com#slip"}}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// A node's slipstream row signs its queries (dnsauth-v2): Connect derives the key of the node's device for the row's
// service and gives it to the client in its environment, and nowhere else: not among the client's arguments, not in
// the config, not in what is kept on the disk, not in the log. The node's clock goes with it; the computer's own
// resolvers carry the queries, the stub's and the link-local ones left out.
func TestConnectSlipstreamNode(t *testing.T) {
	dir, path := fakeSlipstream(t, clientListens("1"))
	node := &fakeNode{payload: slipPayload(t), clockSkew: -7}
	s, client := nodeServer(t, node)
	said := &slipLog{}
	s.slip.client = func() (string, error) { return path, nil }
	s.slip.say = said.say
	t.Cleanup(s.slip.close)
	s.resolvers = func() []string { return []string{"127.0.0.53", "192.0.2.1", "fe80::1%eth0", "2001:db8::53"} }
	var config string
	s.start = func(_ context.Context, c string, _ *boxdd.SystemProxy, _ func() error) error {
		config = c
		return nil
	}
	ctx := context.Background()
	r := importWith(t, client, golden(t, "invites/rcdev1-user.txt"), "")
	if r.Code != 0 {
		t.Fatalf("the import: %v", r)
	}
	rows, err := client.ListProfiles(ctx, &nikopb.ListProfilesRequest{GroupId: r.GroupId})
	if err != nil || len(rows.Profiles) != 1 {
		t.Fatalf("the node's rows: %v %v", rows, err)
	}
	if _, err = client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: rows.Profiles[0].Id}); err != nil {
		t.Fatal(err)
	}
	pid := runPid(t, dir, 2)

	u, err := s.users.openDir(s.users.dirOf("local"))
	if err != nil {
		t.Fatal(err)
	}
	kept := u.store.Nodes()
	if len(kept) != 1 {
		t.Fatalf("%d nodes", len(kept))
	}
	deviceKey, err := hex.DecodeString(kept[0].Node.DeviceKey)
	if err != nil {
		t.Fatal(err)
	}
	derived, err := dnsttTransport.AuthKey(deviceKey, "11111111111111111111111111111111", 11)
	if err != nil {
		t.Fatal(err)
	}
	key := hex.EncodeToString(derived)
	if environ := readLines(t, filepath.Join(dir, "environ")); !reflect.DeepEqual(environ, []string{"SLIPSTREAM_DOMAIN=s.node.example.com", "SLIPSTREAM_PIN=exampleSlipPinAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"SLIPSTREAM_ALPN=k3v9q2xw", "SLIPSTREAM_SNI=example.com", "SLIPSTREAM_DNSAUTH_KEY=" + key}) {
		t.Errorf("the client's environment is not the node's values and the key (%d variables)", len(environ))
	}
	cmdline := strings.Join(readLines(t, filepath.Join(dir, "cmdline")), "\n")
	built := parseConfig(t, config)
	var mapped []string
	for _, in := range built.Inbounds {
		if in["type"] == "direct" {
			mapped = append(mapped, in["override_address"].(string))
		}
	}
	if !reflect.DeepEqual(mapped, []string{"192.0.2.1", "2001:db8::53"}) {
		t.Errorf("the resolvers: %q", mapped)
	}
	if !strings.Contains(cmdline, "\n--dnsauth\n--clock-offset=-7") || strings.Contains(cmdline, "s.node.example.com") {
		t.Errorf("the client's arguments: %q", cmdline)
	}
	record, err := os.ReadFile(filepath.Join(u.store.Dir(), slipstreamRecordName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(record), `"node_id":"11111111111111111111111111111111"`) {
		t.Errorf("the kept clients: %s", record)
	}
	eventually(t, "the client's line in the log", func() bool { return strings.Contains(said.text(), "its key is <hidden>") })
	for where, text := range map[string]string{"the client's arguments": cmdline, "the config": config,
		"the kept clients": string(record), "the log": said.text()} {
		if strings.Contains(text, key) || strings.Contains(text, kept[0].Node.DeviceKey) {
			t.Errorf("a key in %s", where)
		}
	}
	s.slip.close()
	if !processGone(pid) {
		t.Error("the client runs after the daemon's end")
	}
}

// A core the daemon starts by itself with the config the owner's last Connect kept (at its own start, at a reload)
// gets that Connect's clients again; a core of another config gets none; and a client goes with its core, whoever
// stops it.
func TestSlipstreamFollowsCore(t *testing.T) {
	// (a client that, told to, changes the file named in "swap" as it starts: the daemon writing its config then)
	dir, path := fakeSlipstream(t, `if [ -f "$here/swap" ]; then printf ' ' >> "$(cat "$here/swap")"; rm "$here/swap"; fi
`+clientListens("1"))
	root := t.TempDir()
	s := storeServer(root)
	s.slip.client = func() (string, error) { return path, nil }
	said := &slipLog{}
	s.slip.say = said.say
	t.Cleanup(s.slip.close)
	// the daemon: its core's context and generation, the config kept in the owner's directory
	var mu sync.Mutex
	var core context.Context
	var stopCore context.CancelFunc
	var generation uint64
	newCore := func() {
		mu.Lock()
		defer mu.Unlock()
		if stopCore != nil {
			stopCore()
		}
		core, stopCore = context.WithCancel(context.Background())
		generation++
	}
	endCore := func() {
		mu.Lock()
		defer mu.Unlock()
		stopCore()
		core, stopCore = nil, nil
		generation++
	}
	s.slip.core = func() (context.Context, uint64) {
		mu.Lock()
		defer mu.Unlock()
		return core, generation
	}
	home := s.users.home("local")
	kept := filepath.Join(home, daemonConfigName)
	s.start = func(_ context.Context, config string, _ *boxdd.SystemProxy, _ func() error) error {
		if err := os.MkdirAll(home, 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(kept, []byte(config), 0o600); err != nil {
			return err
		}
		newCore()
		return nil
	}
	if err := os.WriteFile(filepath.Join(root, "owner.json"), []byte(`{"user_id":"local"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	client := serve(t, s)
	ctx := context.Background()
	if ids := runImport(t, client, slipLink+"\n"+socksLink, 0).Ids; len(ids) != 2 {
		t.Fatalf("imported %v", ids)
	}
	if _, err := client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: 1}); err != nil {
		t.Fatal(err)
	}
	// Connect's try, then its client
	first := runPid(t, dir, 2)
	args := readLines(t, filepath.Join(dir, "cmdline"))
	// the same core: nothing more
	s.followCore()
	time.Sleep(50 * time.Millisecond)
	if runs := readLines(t, filepath.Join(dir, "runs")); !reflect.DeepEqual(runs, []string{"2"}) {
		t.Fatalf("started %v times beside one core", runs)
	}

	// the core stops (ManagedService's stop, the window's): its client with it
	endCore()
	eventually(t, "the client gone with its core", func() bool { return processGone(first) })
	s.followCore()

	// the daemon starts the kept config again by itself: the same client again
	newCore()
	s.followCore()
	second := runPid(t, dir, 3)
	if again := readLines(t, filepath.Join(dir, "cmdline")); !reflect.DeepEqual(again, args) {
		t.Errorf("the client's arguments: %q, were %q", again, args)
	}
	if text := said.text(); !strings.Contains(text, "slipstream: the client runs: --tcp-listen-host=127.0.0.1 ") ||
		strings.Contains(text, "s.example.com") {
		t.Errorf("the log:\n%s", text)
	}

	// the daemon writes the config it keeps after the core of a start is up: a look in between took the config
	// before it for this core's. The file is looked at again while the clients run: not this core's, and they go
	config, err := os.ReadFile(kept)
	if err != nil {
		t.Fatal(err)
	}
	s.followCore()
	if processGone(second) {
		t.Fatal("the client of the core's own config was stopped")
	}
	if err = os.WriteFile(kept, append(config, ' '), 0o600); err != nil {
		t.Fatal(err)
	}
	s.followCore()
	eventually(t, "the clients of a config the core does not run gone", func() bool { return processGone(second) })
	if !strings.Contains(said.text(), "the core runs another config than the one its clients were kept for") {
		t.Errorf("the log:\n%s", said.text())
	}
	s.followCore()
	time.Sleep(50 * time.Millisecond)
	if runs := readLines(t, filepath.Join(dir, "runs")); !reflect.DeepEqual(runs, []string{"3"}) {
		t.Fatalf("started %v times: a client beside another config's core", runs)
	}
	// the kept config again, in a new core: its clients again
	if err = os.WriteFile(kept, config, 0o600); err != nil {
		t.Fatal(err)
	}
	newCore()
	s.followCore()
	second = runPid(t, dir, 4)

	// the config is written while the kept clients start: they are not kept beside that core, without a later look
	if err = os.WriteFile(filepath.Join(dir, "swap"), []byte(kept), 0o600); err != nil {
		t.Fatal(err)
	}
	newCore()
	eventually(t, "the client gone with its core", func() bool { return processGone(second) })
	s.followCore()
	third := runPid(t, dir, 5)
	eventually(t, "the clients started for a config that changed meanwhile gone", func() bool { return processGone(third) })
	if !strings.Contains(said.text(), "the core's config changed while its kept clients were started") {
		t.Errorf("the log:\n%s", said.text())
	}
	s.slip.mu.Lock()
	current := s.slip.current
	s.slip.mu.Unlock()
	if current != nil {
		t.Error("clients of a config that changed while they started are the core's")
	}
	if err = os.WriteFile(kept, config, 0o600); err != nil {
		t.Fatal(err)
	}
	newCore()
	s.followCore()
	second = runPid(t, dir, 6)

	// a core of another config (the window's own start, DesktopService's): not this client's
	if err = os.WriteFile(kept, append(config, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	newCore()
	eventually(t, "the client gone with its core", func() bool { return processGone(second) })
	s.followCore()
	time.Sleep(50 * time.Millisecond)
	if runs := readLines(t, filepath.Join(dir, "runs")); !reflect.DeepEqual(runs, []string{"6"}) {
		t.Fatalf("started %v times: a client beside another config's core", runs)
	}
	// the kept clients name their config by its digest
	u, err := s.users.openDir(s.users.dirOf("local"))
	if err != nil {
		t.Fatal(err)
	}
	var record slipstreamRecord
	data, err := os.ReadFile(filepath.Join(u.store.Dir(), slipstreamRecordName))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if digest := sha256.Sum256(config); record.Config != hex.EncodeToString(digest[:]) || len(record.Clients) != 1 {
		t.Errorf("the kept clients: %s", data)
	}

	// no owner: no one's clients
	if err = os.WriteFile(kept, config, 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(root, "owner.json")); err != nil {
		t.Fatal(err)
	}
	newCore()
	s.followCore()
	time.Sleep(50 * time.Millisecond)
	if runs := readLines(t, filepath.Join(dir, "runs")); !reflect.DeepEqual(runs, []string{"6"}) {
		t.Fatalf("started %v times: a client without the daemon's owner", runs)
	}
}

// No file of the daemon's goes to the client: the core runs inside the daemon and opens files that a program run by
// the daemon would get (the TUN device), and the client would hold them. A client has its input and output and no
// more, whatever the daemon left open; and one that came out with a file the daemon opened in between is killed.
func TestSlipstreamNoFilesOfTheDaemon(t *testing.T) {
	own := filepath.Join(t.TempDir(), "the-daemons-own")
	if err := os.WriteFile(own, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// as sing-tun opens /dev/net/tun: no close-on-exec
	left := func() int {
		fd, err := unix.Open(own, unix.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { unix.Close(fd) })
		return fd
	}
	file := left()
	socket, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(socket) })
	for _, fd := range []int{file, socket} {
		if flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC != 0 {
			t.Fatalf("the daemon's file %d is not one a child gets: %v %v", fd, flags, err)
		}
	}
	dir, path := fakeSlipstream(t, "exec sleep 600")
	sl, _ := testSlipstream(path)
	launch := slipLaunch{args: []string{"--quiet"}, env: []string{}}
	set, err := sl.run([]slipLaunch{launch})
	if err != nil {
		t.Fatal(err)
	}
	clientPid(t, dir, 0)
	files := clientFiles(t, dir)
	// its input, its output and its error (a pipe each, the daemon reads them apart), and what the shell that is the
	// fake holds for itself: the script it reads, and its output kept aside while the list is written into a file
	output, errs := files[1], files[2]
	listing := filepath.Join(dir, "fds")
	for fd, target := range files {
		if fd > 2 && output == listing && strings.HasPrefix(target, "pipe:") && target != errs {
			output = target
			continue
		}
		if fd > 2 && target != path && target != errs {
			t.Errorf("the client has the daemon's file %d open: %s", fd, target)
		}
		if target == own || strings.HasPrefix(target, "socket:") {
			t.Errorf("the client has the daemon's file %d open: %s", fd, target)
		}
	}
	if files[0] != "/dev/null" || !strings.HasPrefix(errs, "pipe:") || !strings.HasPrefix(output, "pipe:") || output == errs {
		t.Errorf("the client's input and output: %v", files)
	}
	set.stop()
	for _, fd := range []int{file, socket} {
		if flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
			t.Errorf("the daemon's file %d after a client's start: %v %v", fd, flags, err)
		}
	}

	// a file the daemon opened between the marking and the start (here: no marking): the client that has it is
	// killed, another is started, and after three the start fails; none is left
	left()
	dir, path = fakeSlipstream(t, "exec sleep 600")
	sl, _ = testSlipstream(path)
	sl.seal = func() {}
	set, err = sl.run([]slipLaunch{launch})
	if err == nil || !strings.Contains(err.Error(), "came out with a file of the daemon's open ("+own+") 3 times in a row") {
		set.stop()
		t.Fatalf("a client with a file of the daemon's: %v", err)
	}
	for n := 1; n <= 3; n++ {
		if data, err := os.ReadFile(filepath.Join(dir, "pid."+strconv.Itoa(n))); err == nil {
			pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
			eventually(t, "the client with the daemon's file gone", func() bool { return processGone(pid) })
		}
	}
	// the marking itself, and the look for a file that went with a process
	slipstreamSeal()
	fd := left()
	if leaked := slipstreamLeaked(os.Getpid()); leaked != own {
		t.Errorf("a file of the daemon's that a process has under the same number: %q", leaked)
	}
	slipstreamSeal()
	if flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Errorf("the daemon's file after the marking: %v %v", flags, err)
	}
	if leaked := slipstreamLeaked(os.Getpid()); leaked != "" {
		t.Errorf("a marked file taken for one a child got: %q", leaked)
	}
}

// portLaunch is a client told to listen on a port that is free now.
func portLaunch(t *testing.T) (launch slipLaunch, address string) {
	t.Helper()
	port := closedPort(t)
	return slipLaunch{args: []string{"--quiet", "--tcp-listen-port=" + strconv.Itoa(port)}, env: []string{}, port: port},
		"127.0.0.1:" + strconv.Itoa(port)
}

// The port the core dials is the client's and no one else's. The daemon holds it until the client takes it: no
// other program listens there meanwhile, and a connection made then is answered by no one. A client is up when the
// one socket listening there is its own.
func TestSlipstreamPortHeldAndTaken(t *testing.T) {
	launch, address := portLaunch(t)
	dir, path := fakeSlipstream(t, clientListens("1"))
	sl, _ := testSlipstream(path)
	held, err := sl.hold([]slipLaunch{launch})
	if err != nil {
		t.Fatal(err)
	}
	// the daemon's: a stranger does not listen there, in no way
	if stranger, err := net.Listen("tcp4", address); err == nil {
		stranger.Close()
		t.Fatal("another program listens on a port the daemon holds")
	}
	for _, everywhere := range []string{"0.0.0.0", "[::]"} {
		if stranger, err := net.Listen("tcp", everywhere+":"+strconv.Itoa(launch.port)); err == nil {
			stranger.Close()
			t.Fatalf("another program listens on %s at a port the daemon holds", everywhere)
		}
	}
	config := net.ListenConfig{Control: reusePort}
	if stranger, err := config.Listen(context.Background(), "tcp4", address); err == nil {
		stranger.Close()
		t.Fatal("another program listens beside the daemon (SO_REUSEPORT)")
	}
	if _, err = sl.hold([]slipLaunch{launch}); err == nil || !strings.Contains(err.Error(), "was taken by another program meanwhile") {
		t.Fatalf("a port that is taken, held: %v", err)
	}
	if listeners, err := slipstreamListeners(launch.port); err != nil || len(listeners) != 1 ||
		!slipstreamOwnsSocket(os.Getpid(), listeners[0].inode) || listeners[0].uid != uint32(os.Geteuid()) {
		t.Fatalf("who listens on the held port: %+v %v", listeners, err)
	}
	// a connection the core makes meanwhile: no one answers, and it is reset when the port goes to the client
	waiting, err := net.DialTimeout("tcp4", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer waiting.Close()
	waiting.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if _, err = waiting.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("a connection to the held port: %v, want no answer", err)
	}
	set, err := sl.runHeld([]slipLaunch{launch}, held)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(set.stop)
	pid := clientPid(t, dir, 0)
	waiting.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err = waiting.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, io.EOF) {
		t.Errorf("the connection made while the daemon held the port: %v, want a reset", err)
	}
	if listens, err := slipstreamListens(pid, -1, launch.port); !listens || err != nil {
		t.Errorf("the client's port: %v %v", listens, err)
	}
	// not the daemon's own process, nor another user's
	if listens, err := slipstreamListens(os.Getpid(), -1, launch.port); listens || err == nil {
		t.Errorf("the client's socket taken for another process's: %v", err)
	}
	if listens, err := slipstreamListens(pid, int64(os.Geteuid())+1, launch.port); listens || err == nil ||
		!strings.Contains(err.Error(), fmt.Sprintf("another program (user %d) listens on the client's port", os.Geteuid())) {
		t.Errorf("the client's socket taken for another user's: %v", err)
	}
	// and it is the client that answers
	answered, err := net.DialTimeout("tcp4", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer answered.Close()
	answered.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err = answered.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("a connection to the client: %v", err)
	}
}

// A port another program listens on is not the client's, whatever the client does: one that does not listen is
// not up (the listener is not its socket), one that would listen there too (SO_REUSEPORT) is not the only one, and
// those listening on every address count. No client is left, and another start does not mend it.
func TestSlipstreamPortOfAStranger(t *testing.T) {
	launch, address := portLaunch(t)
	stranger, err := net.Listen("tcp4", address)
	if err != nil {
		t.Fatal(err)
	}
	dir, path := fakeSlipstream(t, "exec sleep 600")
	sl, said := testSlipstream(path)
	set, err := sl.run([]slipLaunch{launch})
	if err == nil || !strings.Contains(err.Error(),
		fmt.Sprintf("slipstream: another program (user %d) listens on the client's port %d", os.Geteuid(), launch.port)) {
		set.stop()
		t.Fatalf("a client whose port is a stranger's: %v", err)
	}
	// killed, perhaps before it wrote who it was; and not started again
	time.Sleep(200 * time.Millisecond)
	if data, err := os.ReadFile(filepath.Join(dir, "pid.1")); err == nil {
		pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
		eventually(t, "the client of a stranger's port gone", func() bool { return processGone(pid) })
	}
	if _, err = os.Stat(filepath.Join(dir, "pid.2")); err == nil || !strings.Contains(said.text(), "not started again") {
		t.Errorf("a client on a stranger's port started again (%v):\n%s", err, said.text())
	}
	// the real client's way: its bind fails, it ends
	_, path = fakeSlipstream(t, clientListens("1"))
	sl, _ = testSlipstream(path)
	// (its end, or the look at the port, whichever is first)
	if set, err = sl.run([]slipLaunch{launch}); err == nil ||
		(!strings.Contains(err.Error(), "bind() failed") && !strings.Contains(err.Error(), "listens on the client's port")) {
		set.stop()
		t.Fatalf("a client that cannot bind its port: %v", err)
	}
	stranger.Close()

	// on every address, IPv4's and IPv6's (which takes IPv4's connections)
	for _, everywhere := range []string{"0.0.0.0", "[::]"} {
		launch, _ = portLaunch(t)
		stranger, err = net.Listen("tcp", everywhere+":"+strconv.Itoa(launch.port))
		if err != nil {
			if everywhere == "[::]" {
				t.Log("no IPv6 here:", err)
				continue
			}
			t.Fatal(err)
		}
		if listeners, err := slipstreamListeners(launch.port); err != nil || len(listeners) != 1 {
			t.Errorf("who listens on %s: %+v %v", everywhere, listeners, err)
		}
		if set, err = sl.run([]slipLaunch{launch}); err == nil {
			set.stop()
			t.Errorf("a client whose port a stranger listens on at %s", everywhere)
		}
		stranger.Close()
	}
	// an address that is not the client's does not count
	launch, _ = portLaunch(t)
	for _, other := range []string{"127.0.0.2", "[::1]"} {
		if elsewhere, err := net.Listen("tcp", other+":"+strconv.Itoa(launch.port)); err == nil {
			defer elsewhere.Close()
		}
	}
	if listeners, err := slipstreamListeners(launch.port); err != nil || len(listeners) != 0 {
		t.Errorf("listeners at other addresses counted: %+v %v", listeners, err)
	}

	// two on the port (SO_REUSEPORT, which the same user's programs may): not the client's alone
	launch, address = portLaunch(t)
	config := net.ListenConfig{Control: reusePort}
	beside, err := config.Listen(context.Background(), "tcp4", address)
	if err != nil {
		t.Fatal(err)
	}
	defer beside.Close()
	_, path = fakeSlipstream(t, clientListens("reuse"))
	sl, _ = testSlipstream(path)
	// (the look sees the two, or the first of them before the client's)
	if set, err = sl.run([]slipLaunch{launch}); err == nil ||
		(!strings.Contains(err.Error(), fmt.Sprintf("2 programs listen on the client's port %d", launch.port)) &&
			!strings.Contains(err.Error(), "another program")) {
		set.stop()
		t.Fatalf("two listeners on the client's port: %v", err)
	}

	// the judgement itself
	mine := func(inode uint64) bool { return inode == 7 }
	for name, c := range map[string]struct {
		listeners []slipListener
		up        bool
		refusal   string
	}{
		"no one yet":                  {nil, false, ""},
		"the client's":                {[]slipListener{{uid: 1000, inode: 7}}, true, ""},
		"another user's":              {[]slipListener{{uid: 1001, inode: 7}}, false, "another program (user 1001) listens on the client's port 4000"},
		"root's":                      {[]slipListener{{uid: 0, inode: 7}}, false, "another program (user 0) listens"},
		"another process's":           {[]slipListener{{uid: 1000, inode: 8}}, false, "another program (user 1000) listens"},
		"the client's and one beside": {[]slipListener{{uid: 1000, inode: 7}, {uid: 1000, inode: 8}}, false, "2 programs listen on the client's port 4000"},
		"two of the client's own":     {[]slipListener{{uid: 1000, inode: 7}, {uid: 1000, inode: 7}}, false, "2 programs listen"},
	} {
		up, err := slipstreamJudge(c.listeners, 4000, 1000, mine)
		if up != c.up || (err == nil) != (c.refusal == "") || (err != nil && !strings.Contains(err.Error(), c.refusal)) {
			t.Errorf("%s: %v %v", name, up, err)
		}
	}
}

// halts collects the stops of a core that a keeper of clients asked for.
type halts struct {
	reasons chan error
}

func haltsOf(sl *slipstream) *halts {
	h := &halts{reasons: make(chan error, 8)}
	sl.halt = func(_ context.Context, reason error) { h.reasons <- reason }
	return h
}

func (h *halts) next(t *testing.T) error {
	t.Helper()
	select {
	case reason := <-h.reasons:
		return reason
	case <-time.After(10 * time.Second):
		t.Fatal("the core was not stopped")
		return nil
	}
}

func (h *halts) none(t *testing.T) {
	t.Helper()
	select {
	case reason := <-h.reasons:
		t.Fatalf("the core was stopped: %v", reason)
	case <-time.After(200 * time.Millisecond):
	}
}

// While a client is not running (the pause before it is started again) its port is the daemon's: no other program
// listens where the core still connects. A program that has the port all the same when the client ended is where
// the core's connections would go: the core is stopped, and the client not started again.
func TestSlipstreamPortInThePause(t *testing.T) {
	launch, address := portLaunch(t)
	dir, path := fakeSlipstream(t, `[ "$n" = 1 ] && how=die || how=1
`+clientListens("$how"))
	sl, said := testSlipstream(path)
	stops := haltsOf(sl)
	set, err := sl.run([]slipLaunch{launch})
	if err != nil {
		t.Fatal(err)
	}
	sl.mu.Lock()
	sl.adopt(set)
	sl.mu.Unlock()
	t.Cleanup(sl.close)
	first := runPid(t, dir, 1)
	eventually(t, "the first client ended", func() bool { return processGone(first) })
	// the pause (a second): the daemon's port
	eventually(t, "the daemon holds the port of a client that is not running", func() bool {
		listeners, err := slipstreamListeners(launch.port)
		return err == nil && len(listeners) == 1 && slipstreamOwnsSocket(os.Getpid(), listeners[0].inode)
	})
	if stranger, err := net.Listen("tcp4", address); err == nil {
		stranger.Close()
		t.Error("another program listens on the port in the pause")
	}
	if _, err = os.Stat(filepath.Join(dir, "pid.2")); err == nil {
		t.Fatal("the client was started again before the pause was looked at")
	}
	second := runPid(t, dir, 2)
	eventually(t, "the second client listens on the port", func() bool {
		listens, err := slipstreamListens(second, -1, launch.port)
		return listens && err == nil
	})
	stops.none(t)
	sl.close()

	// a program that listens there beside the client (SO_REUSEPORT, after the client was up) and stays when it ends
	launch, address = portLaunch(t)
	dir, path = fakeSlipstream(t, clientListens("reusedie"))
	sl, said = testSlipstream(path)
	stops = haltsOf(sl)
	if set, err = sl.run([]slipLaunch{launch}); err != nil {
		t.Fatal(err)
	}
	sl.mu.Lock()
	sl.adopt(set)
	sl.mu.Unlock()
	t.Cleanup(sl.close)
	config := net.ListenConfig{Control: reusePort}
	stranger, err := config.Listen(context.Background(), "tcp4", address)
	if err != nil {
		t.Fatal(err)
	}
	defer stranger.Close()
	reason := stops.next(t)
	if want := fmt.Sprintf("slipstream: another program (user %d) took the client's port %d while the client did not run",
		os.Geteuid(), launch.port); !strings.Contains(reason.Error(), want) || !strings.Contains(said.text(), want) {
		t.Errorf("the core's stop: %v\n%s", reason, said.text())
	}
	time.Sleep(1500 * time.Millisecond)
	if runs := readLines(t, filepath.Join(dir, "runs")); !reflect.DeepEqual(runs, []string{"1"}) {
		t.Errorf("the client was started %v times: again, on a port that is a stranger's", runs)
	}
	sl.mu.Lock()
	if sl.current != nil {
		t.Error("the clients of a stopped core are kept")
	}
	sl.mu.Unlock()
}

// A core whose slipstream client is not there is stopped: one whose client did not come up after the core's start
// (Connect's error says so), and one whose client went for good later (the server's key is not the pinned one).
// Left running, its tunnel would dial a port anyone may listen on.
func TestConnectSlipstreamStopsTheCore(t *testing.T) {
	dir, path := fakeSlipstream(t, `how=1
[ -e "$here/core" ] && [ -e "$here/refuse" ] && { echo "refused after the core" >&2; exit 1; }
[ -e "$here/core" ] && [ -e "$here/pin" ] && how=pin
`+clientListens("$how"))
	s := storeServer(t.TempDir())
	s.slip.client = func() (string, error) { return path, nil }
	said := &slipLog{}
	s.slip.say = said.say
	stops := haltsOf(&s.slip)
	t.Cleanup(s.slip.close)
	starts := 0
	s.start = func(context.Context, string, *boxdd.SystemProxy, func() error) error {
		starts++
		return os.WriteFile(filepath.Join(dir, "core"), nil, 0o600)
	}
	client := serve(t, s)
	ctx := context.Background()
	runImport(t, client, slipLink, 0)
	connect := func() error {
		os.Remove(filepath.Join(dir, "core"))
		_, err := client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: 1})
		return err
	}
	// a client that runs: the core stays
	if err := connect(); err != nil {
		t.Fatal(err)
	}
	stops.none(t)

	// tried well, and not up after the core's start
	if err := os.WriteFile(filepath.Join(dir, "refuse"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := connect()
	if code(err) != codes.Aborted ||
		!strings.Contains(err.Error(), "slipstream: the client refused its arguments: refused after the core: the core was stopped") {
		t.Fatalf("a client that did not come up beside the core: %v", err)
	}
	if reason := stops.next(t); !strings.Contains(reason.Error(), "refused after the core") || starts != 2 {
		t.Errorf("the core's stop: %v, %d starts", reason, starts)
	}
	os.Remove(filepath.Join(dir, "refuse"))

	// up, and gone for good a moment later
	if err = os.WriteFile(filepath.Join(dir, "pin"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err = connect(); err != nil {
		t.Fatal(err)
	}
	if reason := stops.next(t); !strings.Contains(reason.Error(),
		"slipstream: the server's key is not the pinned one: the certificate is not the pinned one") {
		t.Errorf("the core's stop: %v", reason)
	}
	if !strings.Contains(said.text(), "the core is stopped: slipstream: the server's key is not the pinned one") {
		t.Errorf("the log:\n%s", said.text())
	}
	s.slip.mu.Lock()
	if s.slip.current != nil {
		t.Error("the clients of a stopped core are kept")
	}
	s.slip.mu.Unlock()
	stops.none(t)
}

// The URL test of a slipstream row runs the row's client beside the test's own core, after it, and ends it with the
// test. The client here is one that carries: this test's program again (TestSlipstreamHelperForward), which listens
// where the client is told to and passes each connection on to the profile's real server, as the slipstream server
// passes each stream to its one target.
func TestTestProfilesURLSlipstream(t *testing.T) {
	s := storeServer(t.TempDir())
	s.daemonOwner = func() string { return "local" }
	link, requests := answering(t)
	s.testLink = link
	socks, carried := socksServer(t)
	dir, path := fakeSlipstream(t, fmt.Sprintf(`NIKO_TEST_SLIPSTREAM_FORWARD=127.0.0.1:%d exec '%s' -test.run='^TestSlipstreamHelperForward$' -- "$@"`,
		socks, os.Args[0]))
	said := &slipLog{}
	s.slip.client = func() (string, error) { return path, nil }
	s.slip.say = said.say
	t.Cleanup(s.slip.close)
	client := serve(t, s)
	ctx := context.Background()
	// the server's address in the row is one nothing answers at: only through the client does the test arrive
	runImport(t, client, localSocks(closedPort(t), "slip"), 0)
	row, err := client.GetProfile(ctx, &nikopb.ProfileId{Id: profileIDs(t, ctx, client)["slip"].Id})
	if err != nil {
		t.Fatal(err)
	}
	var bean map[string]any
	if err = json.Unmarshal([]byte(row.BeanJson), &bean); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]any{"dnsTunnel": "slipstream", "dnsTunnelResolver": "198.51.100.53",
		"dnsTunnelDomain": "s.example.com", "dnsTunnelKey": "exampleSlipPinAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"dnsTunnelTls": "k3v9q2xw;example.com"} {
		bean[k] = v
	}
	data, _ := json.Marshal(bean)
	row.BeanJson = string(data)
	if _, err = client.SaveProfile(ctx, row); err != nil {
		t.Fatal(err)
	}

	tests, done, err := runTest(t, ctx, client, &nikopb.TestRequest{Mode: nikopb.TestRequest_URL_TEST})
	if err != nil || done == nil || done.Code != 0 || len(tests) != 1 {
		t.Fatalf("%v %v %v", tests, done, err)
	}
	if r := tests[row.Id]; r.Status != nikopb.ProfileTest_AVAILABLE {
		t.Fatalf("the row's test: %v\n%s", r, said.text())
	}
	if carried.Load() != 1 || requests.Load() != 2 {
		t.Errorf("SOCKS5 carried %d connections, the server answered %d requests", carried.Load(), requests.Load())
	}
	// one client, for the test alone
	pid := runPid(t, dir, 1)
	eventually(t, "the test's client gone", func() bool { return processGone(pid) })
	if runs := readLines(t, filepath.Join(dir, "runs")); !reflect.DeepEqual(runs, []string{"1"}) {
		t.Errorf("the client's starts: %v", runs)
	}

	// no client in this build: the row's test fails in those words, and no core is left
	s.slip.client = func() (string, error) { return "", errors.New("slipstream: the client is not in this build (none)") }
	tests, _, err = runTest(t, ctx, client, &nikopb.TestRequest{Mode: nikopb.TestRequest_URL_TEST})
	if r := tests[row.Id]; err != nil || r == nil || r.Status != nikopb.ProfileTest_FAILED ||
		!strings.Contains(r.Error, "the client is not in this build") {
		t.Errorf("without a client: %v %v", r, err)
	}
}

// TestSlipstreamHelperForward is TestTestProfilesURLSlipstream's client: it listens on 127.0.0.1 at the port of its
// --tcp-listen-port and passes each connection on to NIKO_TEST_SLIPSTREAM_FORWARD.
func TestSlipstreamHelperForward(t *testing.T) {
	target := os.Getenv("NIKO_TEST_SLIPSTREAM_FORWARD")
	if target == "" {
		t.Skip("TestTestProfilesURLSlipstream's own")
	}
	port := ""
	for _, arg := range os.Args {
		if value, found := strings.CutPrefix(arg, "--tcp-listen-port="); found {
			port = value
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		t.Fatal(err)
	}
	for {
		conn, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			defer conn.Close()
			out, err := net.Dial("tcp", target)
			if err != nil {
				return
			}
			defer out.Close()
			go io.Copy(out, conn)
			io.Copy(conn, out)
		}()
	}
}
