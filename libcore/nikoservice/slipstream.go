package nikoservice

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"libcore/nikoconf"
	"libcore/nikoray"

	"github.com/sagernet/sing-box/daemon"
	"github.com/sagernet/sing-box/log"
	dnsttTransport "github.com/sagernet/sing-box/transport/dnstt"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The slipstream clients beside the core (raycontrol slipstream-v1), as the app's BoxInstance and GuardedProcessPool
// run them: a profile whose DNS tunnel is slipstream dials a client that is a process of its own (nikoconf's
// slipstream.go gives the clients of a config, Result.Slipstream), and the daemon starts, watches and ends it with the
// core.
//
// The process. No shell: the client's path and its arguments as a vector. Its environment is what it needs and no
// more, not the daemon's: dnsauth's key (SLIPSTREAM_DNSAUTH_KEY) where the row signs, nothing else. The key reaches
// the client that way alone, as on the phone: never an argument (every user of the machine reads /proc/<pid>/cmdline,
// and the daemon may be the system's service), never a file, never a log line (the lines name the variables, not
// their values, and the client's own output goes through a filter of the values, slipOutput). Nothing here asks for
// root, and nothing gives it: under a daemon that is not root the client runs as the daemon's user; under one that
// is (the system's service) as the user it runs for, with the group of no one and no other groups, never as root, and
// not at all where that user is not an ordinary one's own (root's rows, a caller with no user id, user 65534, which
// other programs of the machine run as and so could read the key: slipstreamIdentity). In either case it can gain no
// privileges by running a program (no_new_privs) and has none of the daemon's capabilities (slipstreamConfine). It
// is in a process group of its own, ended as a group, and on Linux the kernel kills it when the daemon dies
// (slipstream_linux.go): none outlives a disconnect or a daemon that crashed.
//
// The daemon's files. The core runs inside the daemon and opens files a child would get (the TUN device): every
// file of the daemon's is marked close-on-exec just before each start of a client, and a client that came out with
// one all the same is killed (slipProc.spawn).
//
// The client's port. The core sends the hop's traffic to 127.0.0.1:P, a port every user of the machine sees and may
// listen on while the client does not. So the daemon holds P itself whenever the client is not running (from before
// the core's start, and in the pause before a client's next start: slipstream.hold, slipProc.holdPort), a client is
// up only when the one socket that listens on P is its process's and its user's (slipProc.await,
// slipstreamListens), and a core whose client is not there, or whose port is another's, is stopped (stopCore).
//
// Whose process. The daemon starts a client only for a caller it takes as the core's owner: Connect checks that
// before the first process, the one that only tries the client (mayRunClients: the daemon's own check comes with the
// core's start, after it), and the URL test is the owner's alone (mayStartCore). Another user's Connect of a
// slipstream row starts nothing.
//
// Its life. Connect tries the clients of the config before it touches the core: each started with its own arguments and
// environment for a moment (slipstreamGrace) and ended, so that one that cannot run (no client beside the daemon, a
// file that is no program, arguments or a key the client refuses) fails the Connect in its own words with the running
// core as it was. A try's queries go to sockets of the daemon's own and to no one else (try). Then the core, and only
// then the clients to stay, as the phone starts them after its core: a client's first packets must find the core's
// mapping ports open (a handshake that began against a closed port does not recover, and the client gives up 30 s
// later). They are bound to the core that started: its stop, by anyone (ManagedService's stop, another start, the
// daemon's end), ends them. A client that ends by itself is started again, as on the phone (it ends when its server
// goes silent for 120 s, or its handshake does not finish in 30 s), but one whose arguments are refused or whose server
// shows another key than the pinned one: those stay wrong, the core is stopped with the reason as its error (the phone
// stops its service there), and the reason is in the log.
//
// A core the daemon starts by itself, with the config its owner's last start kept (boxdd's restore after the
// daemon's own start, ManagedService's reload), dials the same local ports: the clients of the last Connect are kept
// beside that config (slipstream.json in the owner's store directory: the arguments, the ports and whose key signs,
// no key), and started again for a core that runs that very config (followCore).

const (
	// slipstreamClientEnv is the variable of the daemon's own environment that names the client's file (an absolute
	// path), for a developer's nikod or a package that keeps the client elsewhere. The daemon's, set by who starts it:
	// no caller of NikoService names a program for the daemon to run
	slipstreamClientEnv = "NIKO_SLIPSTREAM_CLIENT"
	// slipstreamClientName is the client's file beside the daemon's executable
	slipstreamClientName = "slipstream-client"
	// slipstreamRecordName is the kept clients of a user's last Connect, in the store's directory
	slipstreamRecordName = "slipstream.json"
	// boxdd's file of the config its owner's last start kept, in the user's directory (its serviceConfigFileName)
	daemonConfigName = "config.json"

	// the client's exit codes (arngory/slipstream docs/usage.md); 2, a failed handshake, is started again
	slipstreamExitArguments = 1
	slipstreamExitPin       = 3

	// slipstreamGrace is how long a start waits for a client to end at once
	slipstreamGrace = 300 * time.Millisecond
	// slipstreamPatience is how long a client has to end after SIGTERM, and its output to close after it ended
	slipstreamPatience = 2 * time.Second
	// a client that ended is started again after slipstreamRestartMin, twice as long after each end in a row up to
	// slipstreamRestartMax; one that ran slipstreamSettled starts from the least again
	slipstreamRestartMin = time.Second
	slipstreamRestartMax = 30 * time.Second
	slipstreamSettled    = time.Minute
	// the longest line of a client's output taken whole
	slipstreamLineMax = 4096
	// slipstreamListenWait is how long a started client has to listen on its port, looked for every
	// slipstreamListenPoll
	slipstreamListenWait = 5 * time.Second
	slipstreamListenPoll = 20 * time.Millisecond
	// slipstreamSpawnTries is how many times in a row a client is started that came out with a file of the daemon's
	slipstreamSpawnTries = 3
)

// slipstream is the daemon's slipstream clients. The zero value runs clients with no log and no daemon's core to bind
// them to (a test's server).
type slipstream struct {
	// client is the client's file; nil: slipstreamClient
	client func() (string, error)
	// say writes a line into the core's log and the daemon's own; nil: nowhere
	say func(level log.Level, line string)
	// core is the core that runs now, its context, and the generation of the daemon's state it runs in
	// (StartedService.CoreState); a nil context: none runs. nil: no daemon
	core func() (context.Context, uint64)
	// grace: slipstreamGrace where 0
	grace time.Duration
	// halt stops the core that runs in that context, and no other, with the reason as its error: a core whose tunnel
	// dials a client that is not there, or a port that is not the client's, carries nothing and must not send what
	// it is given to whoever listens there. nil: no daemon
	halt func(core context.Context, reason error)
	// seal: slipstreamSeal where nil (a test's daemon that leaves its files open)
	seal func()

	// spawn orders the starts of the client's processes with the starts of the daemon's core that go through
	// Connect: the core opens its files (the TUN) while no client is being started, so that none is started between
	// the files' marking (slipstreamSeal) and the opening. A core the daemon starts by itself is not ordered so:
	// slipstreamLeaked looks for that
	spawn sync.Mutex
	// mu orders the starts of the daemon's core with their clients (Connect) and what follows a core the daemon
	// started itself (followCore)
	mu sync.Mutex
	// current are the clients beside the daemon's core
	current *slipSet
	// seen is the generation of the core the clients were last decided for
	seen uint64
	// followed: the clients are those of a core the daemon started by itself, taken for this config file with this
	// digest (followCore); looked at again while they run
	followed *slipFollowed
}

// slipFollowed is the config a daemon's own core was taken to run when its kept clients were started.
type slipFollowed struct {
	path, digest string
}

// slipLaunch is a client to run: its arguments, its whole environment (NAME=value), the port it listens on, and the
// user it runs for, as the daemon names its callers (Host.Caller): a daemon that is root runs the client as that
// user, not as itself (slipstream_linux.go).
type slipLaunch struct {
	args []string
	env  []string
	port int
	user string
}

// String is the launch for a log: the arguments, those that name the node or its zone as <secret>
// (nikoconf.SlipstreamArgsForLog: --domain, --pin, --alpn, --sni; the build gives none of them as arguments now,
// they are in the environment), and the names of the environment's variables
// without their values (the app's SlipstreamLaunch.toString). A journal is read by whoever reads the machine's, and
// what it holds is shown and passed on.
func (l slipLaunch) String() string {
	names := make([]string, 0, len(l.env))
	for _, entry := range l.env {
		name, _, _ := strings.Cut(entry, "=")
		names = append(names, name)
	}
	return fmt.Sprintf("%s (environment: %s)", strings.Join(nikoconf.SlipstreamArgsForLog(l.args), " "),
		strings.Join(names, " "))
}

// secrets are what no log line may hold of what the client writes: the values of its environment, and those of
// its arguments that name the node or its zone (the client prints none of them, and the filter holds if one does).
func (l slipLaunch) secrets() []string {
	var out []string
	for _, entry := range l.env {
		if _, value, _ := strings.Cut(entry, "="); value != "" {
			out = append(out, value)
		}
	}
	return append(out, nikoconf.SlipstreamNodeValues(l.args)...)
}

// slipstreamClient is the client's file: the one the daemon's own environment names (slipstreamClientEnv), else the
// one beside the daemon's executable, as naive's library is beside it.
func slipstreamClient() (string, error) {
	path := os.Getenv(slipstreamClientEnv)
	if path == "" {
		self, err := os.Executable()
		if err != nil {
			return "", fmt.Errorf("slipstream: where the daemon's executable is: %w", err)
		}
		path = filepath.Join(filepath.Dir(self), slipstreamClientName)
	} else if !filepath.IsAbs(path) {
		return "", fmt.Errorf("slipstream: %s is not an absolute path (%s)", slipstreamClientEnv, path)
	}
	if info, err := os.Stat(path); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return "", fmt.Errorf("slipstream: the client is not in this build (%s)", path)
	}
	return path, nil
}

func (sl *slipstream) log(level log.Level, line string) {
	if sl.say != nil {
		sl.say(level, line)
	}
}

// try starts the clients as run does, for their first moments alone (grace): the error of one that does not start or
// ends at once, and none left running either way. That is what a try is for: no client beside the daemon, a file
// that is no program, arguments or a key the client refuses, a port it cannot bind, in the client's own words and
// before the core is touched. Who listens on their ports does not matter: the core does not dial them yet.
//
// A try sends nothing to anyone but the daemon. A client starts its connection at once, a QUIC handshake in DNS
// queries under the zone, and the resolvers it is given are the mapping ports of a core that does not run yet:
// whoever listens on such a port meanwhile (a program of the machine's, a core that runs, which carries them to the
// node) gets a handshake that is given up 0.3 s later, at every Connect. So each resolver of a try is a socket of
// the daemon's own on 127.0.0.1 (slipTrialArgs) that no one reads or answers, closed when the try is over; the
// resolvers' addresses, which the build makes (127.0.0.1 and a port each), are tried by the run after the core.
// What a client says in a try goes to the log only where it ended by itself (slipProc.trial): one the try stopped
// answers its stop ("Handshake failed: local error 0xc", the 1.69.3 matrix's lines at every Connect), which tells
// nothing.
func (sl *slipstream) try(launches []slipLaunch) error {
	var sinks []net.PacketConn
	defer func() {
		for _, sink := range sinks {
			_ = sink.Close()
		}
	}()
	sink := func() (string, error) {
		conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			return "", fmt.Errorf("slipstream: a socket for the client's try: %w", err)
		}
		sinks = append(sinks, conn)
		return conn.LocalAddr().String(), nil
	}
	tried := make([]slipLaunch, len(launches))
	for i, launch := range launches {
		args, err := slipTrialArgs(launch.args, sink)
		if err != nil {
			return err
		}
		launch.args = args
		tried[i] = launch
	}
	set, err := sl.start(tried, nil, true)
	set.stop()
	return err
}

// slipTrialArgs are a launch's arguments for a try: each resolver, in each form the client reads (--resolver=A,
// --resolver A, -r A, -rA, -r=A), is an address that sink gives instead; the rest as they are.
func slipTrialArgs(args []string, sink func() (string, error)) ([]string, error) {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		var prefix string
		switch {
		case (arg == "--resolver" || arg == "-r") && i+1 < len(args):
			out = append(out, arg)
			i++
		case strings.HasPrefix(arg, "--resolver="):
			prefix = "--resolver="
		case strings.HasPrefix(arg, "-r="):
			prefix = "-r="
		case strings.HasPrefix(arg, "-r") && len(arg) > 2:
			prefix = "-r"
		default:
			out = append(out, arg)
			continue
		}
		address, err := sink()
		if err != nil {
			return nil, err
		}
		out = append(out, prefix+address)
	}
	return out, nil
}

// run starts a client for each launch and waits until each listens on its port, a socket of its own and no one
// else's (slipstreamListens): a client that does not start, ends first, or does not get its port is the error, in
// the client's words where it said any, and none of them is left running. The clients run until the set is stopped.
// Nil for no launches. A launch without a port (a test's) waits the grace out as try does.
func (sl *slipstream) run(launches []slipLaunch) (*slipSet, error) {
	return sl.start(launches, nil, false)
}

// hold takes the clients' ports for the daemon until the clients are started (runHeld): from before the core that
// dials them starts, so that between the core's start and a client's no other program listens where the core
// connects. The daemon accepts nothing there: a connection waits and is reset when the port goes to the client.
func (sl *slipstream) hold(launches []slipLaunch) ([]net.Listener, error) {
	held := make([]net.Listener, len(launches))
	for i, launch := range launches {
		if launch.port <= 0 {
			continue
		}
		listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(launch.port)))
		if err != nil {
			slipRelease(held)
			return nil, fmt.Errorf("slipstream: the client's port %d was taken by another program meanwhile: connect again (%w)",
				launch.port, err)
		}
		held[i] = listener
	}
	return held, nil
}

// slipRelease gives held ports up.
func slipRelease(held []net.Listener) {
	for _, listener := range held {
		if listener != nil {
			_ = listener.Close()
		}
	}
}

// runHeld is run with the clients' ports held by the daemon (hold): each is given up as its client is started.
func (sl *slipstream) runHeld(launches []slipLaunch, held []net.Listener) (*slipSet, error) {
	return sl.start(launches, held, false)
}

// start is try's (trial) and run's: a trial's client is up when it has run for the grace, a run's when it listens
// on its port (slipProc.verify).
func (sl *slipstream) start(launches []slipLaunch, held []net.Listener, trial bool) (*slipSet, error) {
	if len(launches) == 0 {
		return nil, nil
	}
	client := sl.client
	if client == nil {
		client = slipstreamClient
	}
	path, err := client()
	var users []int64
	for _, launch := range launches {
		if err != nil {
			break
		}
		var uid int64
		// whose process each would be, before any is started
		uid, err = slipstreamIdentity(launch.user)
		users = append(users, uid)
	}
	if err != nil {
		slipRelease(held)
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	set := &slipSet{cancel: cancel}
	for i, launch := range launches {
		p := &slipProc{sl: sl, set: set, path: path, launch: launch, uid: users[i], verify: !trial && launch.port > 0,
			trial: trial, up: make(chan error, 1), done: make(chan struct{})}
		if held != nil {
			p.held = held[i]
		}
		set.procs = append(set.procs, p)
		doing := "starting"
		if trial {
			doing = "trying"
		}
		sl.log(log.LevelInfo, "slipstream: "+doing+" "+path+" "+launch.String())
		go p.run(ctx)
	}
	// each client's first moments: up, or what it ended with
	ended := make(chan error, len(set.procs))
	for _, p := range set.procs {
		go func() { ended <- <-p.up }()
	}
	for range set.procs {
		if err = <-ended; err != nil {
			set.stop()
			return nil, err
		}
	}
	return set, nil
}

// slipSet are the clients of one core.
type slipSet struct {
	cancel context.CancelFunc
	procs  []*slipProc

	mu sync.Mutex
	// failure is what a client of the set ended with for good, and failed who is told (bind)
	failure error
	failed  func(error)
}

// stop ends the clients and returns when their processes are gone. Of a nil set, nothing; more than once, the same.
func (set *slipSet) stop() {
	if set == nil {
		return
	}
	set.cancel()
	for _, p := range set.procs {
		<-p.done
	}
}

// fail: a client of the set is gone for good (the first such counts).
func (set *slipSet) fail(err error) {
	set.mu.Lock()
	first := set.failure == nil
	if first {
		set.failure = err
	}
	failed := set.failed
	set.mu.Unlock()
	if first && failed != nil {
		go failed(err)
	}
}

// bind names who is told of a client gone for good: told at once of one that went before.
func (set *slipSet) bind(failed func(error)) {
	set.mu.Lock()
	set.failed = failed
	failure := set.failure
	set.mu.Unlock()
	if failure != nil {
		go failed(failure)
	}
}

// describe are the set's clients for the core's log.
func (set *slipSet) describe() []string {
	var lines []string
	for _, p := range set.procs {
		lines = append(lines, "slipstream: the client runs: "+p.launch.String())
	}
	return lines
}

// slipProc is one client: its process, started again when it ends.
type slipProc struct {
	sl     *slipstream
	set    *slipSet
	path   string
	launch slipLaunch
	// uid is whose process the client is (slipstreamIdentity)
	uid int64
	// verify: the client is up when it listens on its port, a socket of its own and the only one there; without
	// it (try, a launch with no port) when it has run for the grace
	verify bool
	// trial: the client is a try's (slipstream.try): its lines are kept (say) and given to the log after its
	// process, where that ended by itself (told)
	trial bool
	// up gets nil once the first process is up, or what it ended with before that
	up chan error
	// done closes when the client is gone for good
	done chan struct{}
	// held is the client's port in the daemon's hands while no process of the client runs. The run's own
	held net.Listener

	mu sync.Mutex
	// last is the last line the process wrote on its standard error: what it said when it ended
	last string
	// kept are a trial's lines, the last slipstreamTrialLines of them
	kept []slipLine
}

// slipLine is a line for the log.
type slipLine struct {
	level log.Level
	text  string
}

// slipstreamTrialLines is how many lines of a try's client are kept for the log, the last ones.
const slipstreamTrialLines = 32

// say gives a line of the client's to the log, or keeps it for the log where the client is a try's.
func (p *slipProc) say(level log.Level, line string) {
	if !p.trial {
		p.sl.log(level, line)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.kept) == slipstreamTrialLines {
		p.kept = append(p.kept[:0], p.kept[1:]...)
	}
	p.kept = append(p.kept, slipLine{level, line})
}

// told gives a try's process's kept lines to the log where the process ended by itself (stopped: no), and forgets
// them either way.
func (p *slipProc) told(stopped bool) {
	p.mu.Lock()
	kept := p.kept
	p.kept = nil
	p.mu.Unlock()
	if stopped {
		return
	}
	for _, line := range kept {
		p.sl.log(line.level, line.text)
	}
}

// errSlipstreamStopped is the end of a client that was stopped.
var errSlipstreamStopped = errors.New("slipstream: the client was stopped")

// run keeps the client's process running until ctx ends: started again after each end, later each time in a row,
// but after an end that another start does not mend, which is the set's failure (the core that dials the client is
// stopped: slipstream.failed). While no process runs the daemon holds the client's port (holdPort).
//
// The whole of it holds one thread of the system's. Linux sends the parent-death signal (slipstream_linux.go) when
// the thread that started the child ends, not the process: a goroutine that ends on a locked thread takes the
// thread with it (the core's network namespaces do, and this one), and a child started from that thread would be
// killed under a daemon that lives. A thread locked here for the child's whole life is no other goroutine's to end.
func (p *slipProc) run(ctx context.Context) {
	defer close(p.done)
	defer p.release()
	// never unlocked: the thread ends with this goroutine, after the last child (the process's first thread, which
	// the runtime cannot end, it parks for good). It is no thread to go back among the daemon's: it can gain no
	// privileges any more (slipstreamConfine), and neither can what is started from it
	runtime.LockOSThread()
	slipstreamConfine()
	delay := slipstreamRestartMin
	for first := true; ; first = false {
		began := time.Now()
		err, final := p.once(ctx, first)
		if first {
			// up already where the process was: no one reads a second word
			select {
			case p.up <- err:
			default:
			}
		}
		if ctx.Err() != nil {
			return
		}
		if !final {
			if stranger := p.holdPort(); stranger != nil {
				err, final = fmt.Errorf("%v; %v", err, stranger), true
			}
		}
		if final {
			p.sl.log(log.LevelError, err.Error()+"; not started again: connect again once it is mended")
			p.set.fail(err)
			return
		}
		if time.Since(began) >= slipstreamSettled {
			delay = slipstreamRestartMin
		}
		p.sl.log(log.LevelWarn, fmt.Sprintf("%v; started again in %v", err, delay))
		for wait := time.Now().Add(delay); time.Now().Before(wait); {
			select {
			case <-ctx.Done():
				return
			case <-time.After(min(time.Until(wait), 100*time.Millisecond)):
			}
			// a port that did not come back at once (the ended client's connections closing)
			if stranger := p.holdPort(); stranger != nil {
				p.sl.log(log.LevelError, stranger.Error()+"; not started again: connect again")
				p.set.fail(stranger)
				return
			}
		}
		if delay *= 2; delay > slipstreamRestartMax {
			delay = slipstreamRestartMax
		}
	}
}

// holdPort takes the client's port for the daemon while no process of the client runs (the pause before it is
// started again), so that no other program listens where the core still connects: a connection made meanwhile
// waits, and is reset when the port goes back to the client. An error: another program has the port already, and
// the core's connections are that program's. A port that only does not bind yet is tried again by the caller.
func (p *slipProc) holdPort() error {
	if !p.verify || p.held != nil {
		return nil
	}
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(p.launch.port))
	listener, err := net.Listen("tcp4", address)
	if err != nil {
		// once more, a moment later: what the ended client left may hold the port for that long
		time.Sleep(50 * time.Millisecond)
		if listener, err = net.Listen("tcp4", address); err != nil {
			return slipstreamStranger(p.launch.port)
		}
	}
	p.held = listener
	return nil
}

// release gives the client's port up, for the client to take.
func (p *slipProc) release() {
	if p.held != nil {
		_ = p.held.Close()
		p.held = nil
	}
}

// spawn starts the client's process, its standard output into out and its standard error into errs. No file of the
// daemon's goes with it but its output: the daemon's files are marked so just before (slipstreamSeal), no core of
// Connect's starts meanwhile (spawn's lock), and a process that came out with one all the same (the core opened it
// in between) is killed at once and another started. The port the daemon held is given up here, as late as it can
// be.
func (p *slipProc) spawn(ctx context.Context, out, errs *slipOutput) (*exec.Cmd, error) {
	sl := p.sl
	sl.spawn.Lock()
	defer sl.spawn.Unlock()
	seal := sl.seal
	if seal == nil {
		seal = slipstreamSeal
	}
	for try := 1; ; try++ {
		if ctx.Err() != nil {
			return nil, errSlipstreamStopped
		}
		cmd := exec.Command(p.path, p.launch.args...)
		// its own environment and no more: nil would be the daemon's whole one
		cmd.Env = append([]string{}, p.launch.env...)
		cmd.Dir = slipstreamDirectory
		cmd.Stdout, cmd.Stderr = out, errs
		cmd.SysProcAttr = slipstreamProcAttr(p.uid)
		// a process of the client's that kept its output open does not hold the wait
		cmd.WaitDelay = slipstreamPatience
		seal()
		p.release()
		if err := cmd.Start(); err != nil {
			return nil, fmt.Errorf("slipstream: the client did not start (%s): %w%s", p.path, err, slipstreamStartHint(cmd.SysProcAttr, err))
		}
		leaked := slipstreamLeaked(cmd.Process.Pid)
		if leaked == "" {
			return cmd, nil
		}
		slipstreamEnd(cmd.Process, true)
		_ = cmd.Wait()
		slipstreamEnd(cmd.Process, true)
		if try == slipstreamSpawnTries {
			return nil, fmt.Errorf("slipstream: the client came out with a file of the daemon's open (%s) %d times in a row, "+
				"and was stopped each time", leaked, try)
		}
	}
}

// await is a started process's first moments: until it listens on its port, the one socket there and its own
// (verify), or for the grace. up: it is. A fault: the port is not the client's (strange: another start does not
// mend that, and the core must not dial it), or the client does not listen in time. Neither where the process ended
// or was stopped meanwhile.
func (p *slipProc) await(ctx context.Context, pid int, exited <-chan struct{}) (up bool, fault error, strange bool) {
	if !p.verify {
		grace := p.sl.grace
		if grace == 0 {
			grace = slipstreamGrace
		}
		select {
		case <-exited:
		case <-ctx.Done():
		case <-time.After(grace):
			return true, nil, false
		}
		return false, nil, false
	}
	// a look that finds another's socket is taken at its word only when the next one finds it too: a socket the
	// daemon has just closed still listens for the instant a child that another start forked has not become its
	// program yet, and that is no stranger. One who took the port stays there
	doubted := false
	for deadline := time.Now().Add(slipstreamListenWait); ; {
		listens, err := slipstreamListens(pid, p.uid, p.launch.port)
		if err != nil && doubted {
			return false, err, true
		}
		doubted = err != nil
		if listens {
			return true, nil, false
		}
		if time.Now().After(deadline) {
			return false, fmt.Errorf("slipstream: the client does not listen on its port %d after %v", p.launch.port,
				slipstreamListenWait), false
		}
		select {
		case <-exited:
			return false, nil, false
		case <-ctx.Done():
			return false, nil, false
		case <-time.After(slipstreamListenPoll):
		}
	}
}

// once runs the client's process to its end: what it ended with, and whether another start would end the same
// (final). first: the client's first process, whose first moments are told to who started the client (up).
func (p *slipProc) once(ctx context.Context, first bool) (err error, final bool) {
	secrets := p.launch.secrets()
	out, errs := &slipOutput{p: p, secrets: secrets}, &slipOutput{p: p, secrets: secrets, errors: true}
	// what this process says when it ends is its own
	p.mu.Lock()
	p.last = ""
	p.mu.Unlock()
	cmd, err := p.spawn(ctx, out, errs)
	if err != nil {
		return err, false
	}
	exited := make(chan struct{})
	stopped := context.AfterFunc(ctx, func() {
		slipstreamEnd(cmd.Process, false)
		select {
		case <-exited:
		case <-time.After(slipstreamPatience):
			slipstreamEnd(cmd.Process, true)
		}
	})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	up, fault, strange := p.await(ctx, cmd.Process.Pid, exited)
	switch {
	case fault != nil:
		slipstreamEnd(cmd.Process, true)
	case up && first:
		p.up <- nil
	}
	<-exited
	stopped()
	// what the client started and left behind goes with it
	slipstreamEnd(cmd.Process, true)
	out.flush()
	errs.flush()
	if p.trial {
		p.told(ctx.Err() != nil)
	}
	if ctx.Err() != nil {
		return errSlipstreamStopped, false
	}
	if fault != nil {
		return fault, strange
	}
	said := ""
	if last := p.lastLine(); last != "" {
		said = ": " + last
	}
	state := "no exit status"
	if cmd.ProcessState != nil {
		state = cmd.ProcessState.String()
		switch cmd.ProcessState.ExitCode() {
		case slipstreamExitArguments:
			return errors.New("slipstream: the client refused its arguments" + said), true
		case slipstreamExitPin:
			return errors.New("slipstream: the server's key is not the pinned one" + said), true
		}
	}
	return fmt.Errorf("slipstream: the client ended (%s)%s", state, said), false
}

func (p *slipProc) lastLine() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.last
}

// slipOutput is a client's output, standard or error, into the core's log a line at a time, the values of its
// environment (dnsauth's key) and those of its arguments that name the node taken out of whatever it writes.
//
// What the client says goes to the log for its whole life, but its streams' events. Its standard error is its
// warnings and errors: each line, as a warning, and the last of them is what it said when it ended (slipProc.last).
// Its standard output is the connection's life (listening, the handshake's start, "Connection confirmed.",
// "Connection closed.", the client's exit), each line as information, and the events of each stream, a few lines for
// every connection the core makes through the tunnel, which are dropped (slipChatter).
//
// The values are taken out of the stream before it is cut into lines, so that no cut falls inside one: raw holds
// what was written and is not yet looked through, never more after a Write than the start of a value that the next
// Write may complete; clean holds what was looked through and is not yet a whole line. A line longer than
// slipstreamLineMax goes out in pieces of that length, nothing dropped between them, however much one Write brings.
type slipOutput struct {
	p *slipProc
	// errors: the client's standard error; else its standard output
	errors  bool
	secrets []string
	raw     []byte
	clean   []byte
}

// slipStreamLine is a line of the client's about one stream: "[<stream id>:<socket>] …" (src/slipstream_client.c).
var slipStreamLine = regexp.MustCompile(`^\[[0-9]+:-?[0-9]+\]`)

// slipChatter: a line of the client's standard output about one stream (slipStreamLine, and "Accepted connection
// from …", which becomes one), which the log does not take: the connection's lines are what tells a session.
func slipChatter(line string) bool {
	return slipStreamLine.MatchString(line) || strings.HasPrefix(line, "Accepted connection from ")
}

func (o *slipOutput) Write(data []byte) (int, error) {
	o.raw = append(o.raw, data...)
	o.hide(false)
	o.lines(false)
	return len(data), nil
}

// flush gives the rest out at the client's end: a last line without its newline, and no start of a value that was
// never finished (a client that died in the middle of one): that goes as a value does.
func (o *slipOutput) flush() {
	o.hide(true)
	o.lines(true)
}

// hide moves raw into clean with each value of the environment replaced, the leftmost first and of two that begin
// at one place the longer. It stops at an end that may be the start of a value (all of it is a value's beginning),
// which stays in raw for the next Write to finish: shorter than the longest value, so raw does not grow. At the
// end of the output (final) such an end is replaced as a value is.
func (o *slipOutput) hide(final bool) {
	const hidden = "<hidden>"
	at := 0
	for at < len(o.raw) {
		rest := o.raw[at:]
		whole, begun := 0, false
		for _, secret := range o.secrets {
			switch {
			case bytes.HasPrefix(rest, []byte(secret)):
				whole = max(whole, len(secret))
			case len(rest) < len(secret) && strings.HasPrefix(secret, string(rest)):
				begun = true
			}
		}
		if begun && !final {
			break
		}
		switch {
		case begun:
			o.clean = append(o.clean, hidden...)
			at = len(o.raw)
		case whole > 0:
			o.clean = append(o.clean, hidden...)
			at += whole
		default:
			o.clean = append(o.clean, o.raw[at])
			at++
		}
	}
	o.raw = append(o.raw[:0], o.raw[at:]...)
}

// lines gives out the whole lines of clean, and of a line longer than slipstreamLineMax its pieces of that length;
// all: what is left too.
func (o *slipOutput) lines(all bool) {
	for {
		end := bytes.IndexByte(o.clean, '\n')
		switch {
		case end >= 0 && end <= slipstreamLineMax:
			o.line(string(o.clean[:end]))
			o.clean = o.clean[end+1:]
		case len(o.clean) > slipstreamLineMax:
			o.line(string(o.clean[:slipstreamLineMax]))
			o.clean = o.clean[slipstreamLineMax:]
		default:
			if all && len(o.clean) > 0 {
				o.line(string(o.clean))
				o.clean = nil
			}
			return
		}
	}
}

// line gives a line, its values hidden already, to the log as text that is safe to show (nikoctl's rule for a
// server's text, plain): the client is a process of the user's that reads what a network sends, and what it prints
// goes into a journal others read on their terminals. A tab is a space; a control character (C0, DEL, C1: U+009B is
// a terminal's CSI), a format character (the bidirectional overrides and isolates, the zero-width ones, the BOM), a
// line or paragraph separator and a byte that is no UTF-8 are a question mark each.
func (o *slipOutput) line(line string) {
	line = strings.Map(func(r rune) rune {
		switch {
		case r == '\t':
			return ' '
		case unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp):
			return '?'
		}
		return r
	}, strings.ToValidUTF8(strings.TrimRight(line, "\r"), "?"))
	if strings.TrimSpace(line) == "" {
		return
	}
	level := log.LevelInfo
	switch {
	case o.errors:
		level = log.LevelWarn
		o.p.mu.Lock()
		o.p.last = line
		o.p.mu.Unlock()
	case slipChatter(line):
		return
	}
	o.p.say(level, "[slipstream] "+line)
}

// slipstreamLaunches are a build's clients as they are run: the node's values (zone, pin, ALPN, server name) in the
// client's environment, not its arguments, which every user of the machine reads (the client at
// arngory/slipstream from 4907355, branch niko, reads them there); where one signs its queries (dnsauth-v2), the key of the
// node's device for the service derived here from the device's key in the user's store, into the client's
// environment and nowhere else. user is whose clients they are (slipLaunch.user).
//
// The build's arguments are the app's, --quiet among them: the client's standard output, a line for each event of
// each stream, goes to /dev/null, and with it the connection's own lines (confirmed, closed, the client's exit),
// which tell a session's later failure. The daemon runs it without --quiet and reads that output itself, the streams'
// lines dropped (slipChatter).
func slipstreamLaunches(user string, nodes []nikoray.Node, clients []nikoconf.SlipstreamLaunch) ([]slipLaunch, error) {
	var launches []slipLaunch
	for _, client := range clients {
		args := slices.DeleteFunc(slices.Clone(client.Args), func(arg string) bool { return arg == "--quiet" })
		launch := slipLaunch{args: args, env: []string{}, port: client.LocalPort, user: user}
		// the node's values: only the four the client reads, in a fixed order (a kept launch is a file: whatever else
		// it names, LD_PRELOAD for one, is not the client's environment)
		for _, name := range nikoconf.SlipstreamNodeEnv {
			if value, ok := client.Env[name]; ok {
				launch.env = append(launch.env, name+"="+value)
			}
		}
		for name := range client.Env {
			if !slices.Contains(nikoconf.SlipstreamNodeEnv, name) {
				return nil, fmt.Errorf("slipstream: the kept launch names %s, which is not a node value of the client's", name)
			}
		}
		if client.DNSAuth != nil {
			key, err := slipstreamKey(nodes, *client.DNSAuth)
			if err != nil {
				return nil, err
			}
			launch.env = append(launch.env, nikoconf.SlipstreamKeyEnv+"="+key)
		}
		launches = append(launches, launch)
	}
	return launches, nil
}

// slipstreamKey is dnsauth's key (dnsauth-v1 §2) of a node's device for a service, as hex (RayNodes.dnsAuthKeyHex):
// the core derives the same for its own tunnels (transport/dnstt's AuthKey).
func slipstreamKey(nodes []nikoray.Node, auth nikoconf.SlipstreamAuth) (string, error) {
	for i := range nodes {
		node := &nodes[i]
		if node.ID() != auth.NodeID {
			continue
		}
		deviceKey, err := hex.DecodeString(node.DeviceKey)
		if err != nil || len(deviceKey) != 32 {
			return "", fmt.Errorf("slipstream: raycontrol node %s: the device key cannot be read (import the node again)",
				node.Host)
		}
		if auth.ServiceID < 0 || auth.ServiceID > 0xffff {
			return "", fmt.Errorf("slipstream: dnsauth: service id %d", auth.ServiceID)
		}
		key, err := dnsttTransport.AuthKey(deviceKey, auth.NodeID, uint16(auth.ServiceID))
		if err != nil {
			return "", fmt.Errorf("slipstream: %w", err)
		}
		return hex.EncodeToString(key), nil
	}
	return "", errors.New("slipstream: the raycontrol node of this tunnel is not imported (dnsauth)")
}

// startCore starts the daemon's core with a build's config (Host.StartService) and the slipstream clients its
// tunnels dial through: the clients tried first, so that one that cannot run fails the start with the running core
// untouched; then the core; then the clients, bound to it and kept for a core the daemon starts again by itself.
//
// The port a tunnel dials is the client's alone. Every user of the machine sees it (the client's arguments), and
// whoever listens on it gets what the core sends into the tunnel. So the daemon holds the port while no client does
// (hold, holdPort), a started client is up only when the one socket listening there is its own (slipstreamListens),
// and where the clients are not there, or the port is another program's, the core is stopped (stopCore, failed).
// What is left is the moment between the daemon's giving a port up and the client's taking it: a program that takes
// the port then is found by the look that follows, and the core is stopped; a connection the core made in that
// moment went to it.
//
// No process is started for a caller the daemon's start would refuse: the try comes before that start and its
// owner's check, so the same check is made here first (mayRunClients), and a refused caller's Connect starts nothing.
func (s *server) startCore(ctx context.Context, u *user, nodes []nikoray.Node, result nikoconf.Result, guard func() error) error {
	sl := &s.slip
	// one start at a time: the owner asked here is the one the daemon's start finds, whatever other callers ask
	sl.mu.Lock()
	defer sl.mu.Unlock()
	// the log's literals as they are now, before the core writes a line (redact.go)
	s.users.setRedactions()
	var launches []slipLaunch
	var err error
	if len(result.Slipstream) > 0 {
		var caller string
		if caller, err = s.users.caller(ctx); err != nil {
			return err
		}
		if err = s.mayRunClients(caller); err != nil {
			return err
		}
		if launches, err = slipstreamLaunches(caller, nodes, result.Slipstream); err != nil {
			return status.Error(codes.FailedPrecondition, err.Error())
		}
	}
	if err = sl.try(launches); err != nil {
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	// the clients' ports are the daemon's from before the core that dials them starts until each client takes its own
	held, err := sl.hold(launches)
	if err != nil {
		return status.Error(codes.Aborted, err.Error())
	}
	if guard != nil {
		if err = guard(); err != nil {
			slipRelease(held)
			return err
		}
	}
	// no client's process is started while the core opens its files (spawn)
	sl.spawn.Lock()
	err = s.start(ctx, string(result.Config), systemProxy(result.SystemProxy), guard)
	sl.spawn.Unlock()
	if err != nil {
		slipRelease(held)
		return err
	}
	if err = keepSlipstream(u.store.Dir(), result); err != nil {
		sl.log(log.LevelWarn, "slipstream: the clients are not kept for the daemon's next start: "+err.Error())
	}
	set, err := sl.runHeld(launches, held)
	if err != nil {
		// a client that ran a moment ago and does not now, or whose port is not its own: the core's tunnel dials a
		// port with no client behind it, and the core does not stay
		sl.adopt(nil)
		var core context.Context
		if sl.core != nil {
			core, _ = sl.core()
		}
		sl.stopCore(core, err)
		return status.Error(codes.Aborted, err.Error()+": the core was stopped")
	}
	sl.adopt(set)
	return nil
}

// stopCore stops the core that runs in that context (halt), the reason in the log and as the core's error.
func (sl *slipstream) stopCore(core context.Context, reason error) {
	sl.log(log.LevelError, "the core runs a config with a slipstream tunnel, and its client does not: the core is stopped: "+
		reason.Error())
	if sl.halt != nil {
		sl.halt(core, reason)
	}
}

// failed: a client of the clients beside the core is gone for good (it ended in a way another start does not mend,
// or its port is another program's). The core that dials it is stopped: left running it would give its tunnel's
// connections to whoever listens on the port next. Not for clients that are no longer the core's.
func (sl *slipstream) failed(set *slipSet, core context.Context, reason error) {
	sl.mu.Lock()
	defer sl.mu.Unlock()
	if sl.current != set {
		return
	}
	sl.current, sl.followed = nil, nil
	go set.stop()
	sl.stopCore(core, reason)
}

// mayRunClients: the daemon's start would take this caller as its owner, as boxdd's startServiceFor decides it: no
// one owns the daemon yet (no owner.json), or the caller does. Another user is refused in the daemon's own words,
// and so is anyone while the owner is not known (a file that does not read: the daemon's start refuses then too),
// before any process is started for them.
func (s *server) mayRunClients(caller string) error {
	var who string
	if s.daemonOwner != nil {
		who = s.daemonOwner()
	} else {
		var err error
		if who, err = s.readOwnerOfDaemon(); err != nil {
			return status.Error(codes.FailedPrecondition, "the service's owner is not known: "+err.Error())
		}
	}
	if who != "" && who != caller {
		return status.Error(codes.PermissionDenied, "the service is owned by another user")
	}
	return nil
}

// adopt makes set (nil: none) the clients of the core that runs now: the clients of the core before it go, the
// core's end ends these, and one of these gone for good stops the core (failed). Under mu.
func (sl *slipstream) adopt(set *slipSet) {
	if old := sl.current; old != nil {
		go old.stop()
	}
	sl.current, sl.followed = set, nil
	var coreCtx context.Context
	if sl.core != nil {
		var generation uint64
		coreCtx, generation = sl.core()
		sl.seen = generation
		if set == nil {
			return
		}
		if coreCtx == nil {
			// stopped since it started
			sl.current = nil
			go set.stop()
			return
		}
		context.AfterFunc(coreCtx, set.stop)
	}
	if set == nil {
		return
	}
	set.bind(func(reason error) { sl.failed(set, coreCtx, reason) })
	for _, line := range set.describe() {
		sl.log(log.LevelInfo, line)
	}
}

// close ends the clients with the daemon.
func (sl *slipstream) close() {
	sl.mu.Lock()
	set := sl.current
	sl.current, sl.followed = nil, nil
	sl.mu.Unlock()
	set.stop()
}

// slipstreamRecord is the kept clients of a user's last Connect: of which config (its SHA-256, hex), and the build's
// launches, which hold no key (the node's values are in them, as its arguments held them).
type slipstreamRecord struct {
	Config  string                      `json:"config"`
	Clients []nikoconf.SlipstreamLaunch `json:"clients"`
}

// keepSlipstream keeps a build's clients in the store's directory, beside the config the daemon keeps for its next
// start; a build without them takes the file away.
func keepSlipstream(dir string, result nikoconf.Result) error {
	path := filepath.Join(dir, slipstreamRecordName)
	if len(result.Slipstream) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	digest := sha256.Sum256(result.Config)
	data, err := json.Marshal(slipstreamRecord{Config: hex.EncodeToString(digest[:]), Clients: result.Slipstream})
	if err != nil {
		return err
	}
	// whole or not at all
	temporary, err := os.CreateTemp(dir, slipstreamRecordName+".*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err = temporary.Write(data); err == nil {
		err = temporary.Chmod(0o600)
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}

// changed: the config file is not the one the clients were taken for any more (or does not read).
func (f *slipFollowed) changed() bool {
	config, err := os.ReadFile(f.path)
	if err != nil {
		return true
	}
	digest := sha256.Sum256(config)
	return hex.EncodeToString(digest[:]) != f.digest
}

// keptSlipstream are the clients of the config the daemon's owner's last start kept (boxdd's config.json in the
// owner's directory): those of the owner's last Connect, where that very config is its build's; none for another
// config (a window's own start through DesktopService), no owner, no record. The keys are the owner's store's as it
// is now. followed is that config as it was read, once it is known to be the record's: an error after that is of a
// core that runs a slipstream config; one before it says nothing of the core.
func (s *server) keptSlipstream() (launches []slipLaunch, followed *slipFollowed, err error) {
	owner := s.ownerOfDaemon()
	if owner == "" {
		return nil, nil, nil
	}
	dir := s.users.dirOf(owner)
	data, err := os.ReadFile(filepath.Join(dir, slipstreamRecordName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var record slipstreamRecord
	if err = json.Unmarshal(data, &record); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", slipstreamRecordName, err)
	}
	path := filepath.Join(s.users.home(owner), daemonConfigName)
	config, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	digest := sha256.Sum256(config)
	if hex.EncodeToString(digest[:]) != record.Config || len(record.Clients) == 0 {
		return nil, nil, nil
	}
	followed = &slipFollowed{path: path, digest: record.Config}
	u, err := s.users.openDir(dir)
	if err != nil {
		return nil, followed, err
	}
	var nodes []nikoray.Node
	for _, kept := range u.store.Nodes() {
		if !kept.Unreadable {
			nodes = append(nodes, *kept.Node)
		}
	}
	launches, err = slipstreamLaunches(owner, nodes, record.Clients)
	return launches, followed, err
}

// followCore gives a core the daemon started by itself its slipstream clients: one restored when the daemon
// started, or loaded again (ManagedService's reload), with the config the owner's last start kept, whose tunnels
// dial the ports of the clients that ended with the core before it. A core of Connect's has its clients already
// (startCore's generation).
//
// Which config the core runs is read from the file the daemon keeps, and the daemon writes that file after the core
// of a start is up: a look in between sees the config before it. So the file is read again once the clients run, and
// at every look while they do (watchCore): clients taken for a config the core does not run are stopped, within a
// second at the latest. The ports of such a core were no one's between its start and the clients': a program that
// took one is found when the client is started (slipstreamListens), and the core is stopped.
func (s *server) followCore() {
	sl := &s.slip
	if sl.core == nil {
		return
	}
	sl.mu.Lock()
	defer sl.mu.Unlock()
	coreCtx, generation := sl.core()
	if coreCtx == nil || generation == sl.seen {
		if followed, set := sl.followed, sl.current; followed != nil && set != nil && followed.changed() {
			sl.current, sl.followed = nil, nil
			go set.stop()
			sl.log(log.LevelWarn, "slipstream: the core runs another config than the one its clients were kept for: "+
				"the clients are stopped")
		}
		return
	}
	sl.seen = generation
	if old := sl.current; old != nil {
		sl.current, sl.followed = nil, nil
		go old.stop()
	}
	launches, followed, err := s.keptSlipstream()
	if followed == nil {
		if err != nil {
			sl.log(log.LevelWarn, "slipstream: the clients kept for the daemon's own start: "+err.Error())
		}
		return
	}
	var set *slipSet
	if err == nil {
		set, err = sl.run(launches)
	}
	if followed.changed() {
		// not this core's config after all: the daemon wrote the one it runs after the look that took the old one
		go set.stop()
		sl.log(log.LevelWarn, "slipstream: the core's config changed while its kept clients were started: they are stopped")
		return
	}
	if err != nil {
		sl.stopCore(coreCtx, err)
		return
	}
	sl.current, sl.followed = set, followed
	context.AfterFunc(coreCtx, set.stop)
	set.bind(func(reason error) { sl.failed(set, coreCtx, reason) })
	for _, line := range set.describe() {
		sl.log(log.LevelInfo, line)
	}
}

// watchCore follows the daemon's core until done (followCore), a look a second: the daemon tells a service nothing
// of its own starts.
func (s *server) watchCore(done <-chan struct{}) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			s.slip.close()
			return
		case <-ticker.C:
			s.followCore()
		}
	}
}

// daemonCore is slipstream.core of a daemon: its core while it is started, and the generation of that state. A look
// across a change of the state sees no core; the next one does.
func daemonCore(started *daemon.StartedService) func() (context.Context, uint64) {
	return func() (context.Context, uint64) {
		_, _, before := started.CoreState()
		instance := started.RunningInstance()
		state, _, generation := started.CoreState()
		if instance == nil || before != generation || state != daemon.ServiceStatus_STARTED {
			return nil, generation
		}
		return instance.Context(), generation
	}
}
