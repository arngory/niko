package nikoservice

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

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
// is (the system's service) as the user it runs for, with the group of no one and no other groups, never as root
// (slipstreamCredential), and in either case it can gain no privileges by running a program (no_new_privs). It is in
// a process group of its own, ended as a group, and on Linux the kernel kills it when the daemon dies
// (slipstream_linux.go): none outlives a disconnect or a daemon that crashed.
//
// Whose process. The daemon starts a client only for a caller it takes as the core's owner: Connect checks that
// before the first process, the one that only tries the client (mayRunClients: the daemon's own check comes with the
// core's start, after it), and the URL test is the owner's alone (mayStartCore). Another user's Connect of a
// slipstream row starts nothing.
//
// Its life. Connect tries the clients of the config before it touches the core: each started with its own arguments
// and environment for a moment (slipstreamGrace) and ended, so that one that cannot run (no client beside the daemon,
// a file that is no program, arguments or a key the client refuses) fails the Connect in its own words with the
// running core as it was. Then the core, and only then the clients to stay, as the phone starts them after its core:
// a client's first packets must find the core's mapping ports open (a handshake that began against a closed port
// does not recover, and the client gives up 30 s later). They are bound to the core that started: its stop, by anyone
// (ManagedService's stop, another start, the daemon's end), ends them. A client that ends by itself is started
// again, as on the phone (it ends when its server goes silent for 120 s, or its handshake does not finish in 30 s),
// but one whose arguments are refused or whose server shows another key than the pinned one: those stay wrong, and
// the reason goes into the core's log (the daemon's Host has no stop of the core for a service; the phone stops its
// service there).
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

	// mu orders the starts of the daemon's core with their clients (Connect) and what follows a core the daemon
	// started itself (followCore)
	mu sync.Mutex
	// current are the clients beside the daemon's core
	current *slipSet
	// seen is the generation of the core the clients were last decided for
	seen uint64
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

// String is the launch for a log: the arguments, and the names of the environment's variables without their values
// (the app's SlipstreamLaunch.toString).
func (l slipLaunch) String() string {
	names := make([]string, 0, len(l.env))
	for _, entry := range l.env {
		name, _, _ := strings.Cut(entry, "=")
		names = append(names, name)
	}
	return fmt.Sprintf("%s (environment: %s)", strings.Join(l.args, " "), strings.Join(names, " "))
}

// secrets are the values of the environment, which no log line may hold.
func (l slipLaunch) secrets() []string {
	var out []string
	for _, entry := range l.env {
		if _, value, _ := strings.Cut(entry, "="); value != "" {
			out = append(out, value)
		}
	}
	return out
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

// try starts the clients as run does, for their first moments alone: the error of one that does not start or ends at
// once, and none left running either way. What their queries would reach is not there yet, and does not matter.
func (sl *slipstream) try(launches []slipLaunch) error {
	set, err := sl.start(launches, "trying")
	set.stop()
	return err
}

// run starts a client for each launch and waits out their first moments (grace): a client that does not start, or
// ends at once, is the error, in the client's words where it said any, and none of them is left running. The clients
// run until the set is stopped. Nil for no launches.
func (sl *slipstream) run(launches []slipLaunch) (*slipSet, error) {
	return sl.start(launches, "starting")
}

func (sl *slipstream) start(launches []slipLaunch, doing string) (*slipSet, error) {
	if len(launches) == 0 {
		return nil, nil
	}
	client := sl.client
	if client == nil {
		client = slipstreamClient
	}
	path, err := client()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	set := &slipSet{cancel: cancel}
	for _, launch := range launches {
		p := &slipProc{sl: sl, path: path, launch: launch, first: make(chan error, 1), done: make(chan struct{})}
		set.procs = append(set.procs, p)
		sl.log(log.LevelInfo, "slipstream: "+doing+" "+path+" "+launch.String())
		go p.run(ctx)
	}
	grace := sl.grace
	if grace == 0 {
		grace = slipstreamGrace
	}
	// the first of them that ends within the grace, or none
	over := time.NewTimer(grace)
	defer over.Stop()
	ended := make(chan error, len(set.procs))
	for _, p := range set.procs {
		go func() { ended <- <-p.first }()
	}
	select {
	case err = <-ended:
	case <-over.C:
		select {
		case err = <-ended:
		default:
		}
	}
	if err != nil {
		set.stop()
		return nil, err
	}
	return set, nil
}

// slipSet are the clients of one core.
type slipSet struct {
	cancel context.CancelFunc
	procs  []*slipProc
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
	path   string
	launch slipLaunch
	// first gets what the first process ended with, once it ended (or did not start)
	first chan error
	// done closes when the client is gone for good
	done chan struct{}

	mu sync.Mutex
	// last is the last line the process wrote
	last string
}

// run keeps the client's process running until ctx ends: started again after each end, later each time in a row,
// but after an end that another start does not mend.
//
// The whole of it holds one thread of the system's. Linux sends the parent-death signal (slipstream_linux.go) when
// the thread that started the child ends, not the process: a goroutine that ends on a locked thread takes the
// thread with it (the core's network namespaces do, and this one), and a child started from that thread would be
// killed under a daemon that lives. A thread locked here for the child's whole life is no other goroutine's to end.
func (p *slipProc) run(ctx context.Context) {
	defer close(p.done)
	// never unlocked: the thread ends with this goroutine, after the last child (the process's first thread, which
	// the runtime cannot end, it parks for good). It is no thread to go back among the daemon's: it can gain no
	// privileges any more (slipstreamConfine), and neither can what is started from it
	runtime.LockOSThread()
	slipstreamConfine()
	delay := slipstreamRestartMin
	for first := true; ; first = false {
		began := time.Now()
		err, final := p.once(ctx)
		if first {
			p.first <- err
		}
		if ctx.Err() != nil {
			return
		}
		if final {
			p.sl.log(log.LevelError, err.Error()+"; not started again: connect again once it is mended")
			return
		}
		if time.Since(began) >= slipstreamSettled {
			delay = slipstreamRestartMin
		}
		p.sl.log(log.LevelWarn, fmt.Sprintf("%v; started again in %v", err, delay))
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		if delay *= 2; delay > slipstreamRestartMax {
			delay = slipstreamRestartMax
		}
	}
}

// once runs the client's process to its end: what it ended with, and whether another start would end the same
// (final).
func (p *slipProc) once(ctx context.Context) (err error, final bool) {
	out := &slipOutput{p: p, secrets: p.launch.secrets()}
	cmd := exec.Command(p.path, p.launch.args...)
	// its own environment and no more: nil would be the daemon's whole one
	cmd.Env = append([]string{}, p.launch.env...)
	cmd.Dir = slipstreamDirectory
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = slipstreamProcAttr(p.launch.user)
	// a process of the client's that kept its output open does not hold the wait
	cmd.WaitDelay = slipstreamPatience
	if err = cmd.Start(); err != nil {
		return fmt.Errorf("slipstream: the client did not start (%s): %w%s", p.path, err, slipstreamStartHint(cmd.SysProcAttr, err)), false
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
	_ = cmd.Wait()
	close(exited)
	stopped()
	// what the client started and left behind goes with it
	slipstreamEnd(cmd.Process, true)
	out.flush()
	if ctx.Err() != nil {
		return errors.New("slipstream: the client was stopped"), false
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

// slipOutput is a client's output, standard and error, into the core's log a line at a time, the values of its
// environment (dnsauth's key) taken out of whatever it writes.
//
// The values are taken out of the stream before it is cut into lines, so that no cut falls inside one: raw holds
// what was written and is not yet looked through, never more after a Write than the start of a value that the next
// Write may complete; clean holds what was looked through and is not yet a whole line. A line longer than
// slipstreamLineMax goes out in pieces of that length, nothing dropped between them, however much one Write brings.
type slipOutput struct {
	p       *slipProc
	secrets []string
	raw     []byte
	clean   []byte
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

// line gives a line, its values hidden already, to the log: valid text without control characters (the client is a
// process of the user's, and what it prints goes into a log others read on their terminals).
func (o *slipOutput) line(line string) {
	line = strings.Map(func(r rune) rune {
		if r != '\t' && (r < 0x20 || r == 0x7f) {
			return '?'
		}
		return r
	}, strings.ToValidUTF8(strings.TrimRight(line, "\r"), "?"))
	if strings.TrimSpace(line) == "" {
		return
	}
	o.p.mu.Lock()
	o.p.last = line
	o.p.mu.Unlock()
	o.p.sl.log(log.LevelInfo, "[slipstream] "+line)
}

// slipstreamLaunches are a build's clients as they are run: where one signs its queries (dnsauth-v2), the key of the
// node's device for the service derived here from the device's key in the user's store, into the client's
// environment and nowhere else. user is whose clients they are (slipLaunch.user).
func slipstreamLaunches(user string, nodes []nikoray.Node, clients []nikoconf.SlipstreamLaunch) ([]slipLaunch, error) {
	var launches []slipLaunch
	for _, client := range clients {
		launch := slipLaunch{args: client.Args, env: []string{}, port: client.LocalPort, user: user}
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
// No process is started for a caller the daemon's start would refuse: the try comes before that start and its
// owner's check, so the same check is made here first (mayRunClients), and a refused caller's Connect starts nothing.
func (s *server) startCore(ctx context.Context, u *user, nodes []nikoray.Node, result nikoconf.Result) error {
	sl := &s.slip
	// one start at a time: the owner asked here is the one the daemon's start finds, whatever other callers ask
	sl.mu.Lock()
	defer sl.mu.Unlock()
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
	if err = s.start(ctx, string(result.Config), systemProxy(result.SystemProxy)); err != nil {
		return err
	}
	if err = keepSlipstream(u.store.Dir(), result); err != nil {
		sl.log(log.LevelWarn, "slipstream: the clients are not kept for the daemon's next start: "+err.Error())
	}
	set, err := sl.run(launches)
	if err != nil {
		// a client that ran a moment ago and does not now (its port taken meanwhile): the core runs, its tunnel
		// has no client, and Connect says so
		sl.adopt(nil)
		sl.log(log.LevelError, "the core runs a config with a slipstream tunnel, and its client does not: "+err.Error())
		return status.Error(codes.Unavailable, "the core started, but "+err.Error()+": connect again")
	}
	sl.adopt(set)
	return nil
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

// adopt makes set (nil: none) the clients of the core that runs now: the clients of the core before it go, and the
// core's end ends these. Under mu.
func (sl *slipstream) adopt(set *slipSet) {
	if old := sl.current; old != nil {
		go old.stop()
	}
	sl.current = set
	if sl.core == nil {
		return
	}
	coreCtx, generation := sl.core()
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
	for _, line := range set.describe() {
		sl.log(log.LevelInfo, line)
	}
}

// close ends the clients with the daemon.
func (sl *slipstream) close() {
	sl.mu.Lock()
	set := sl.current
	sl.current = nil
	sl.mu.Unlock()
	set.stop()
}

// slipstreamRecord is the kept clients of a user's last Connect: of which config (its SHA-256, hex), and the build's
// launches, which hold no key.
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

// keptSlipstream are the clients of the config the daemon's owner's last start kept (boxdd's config.json in the
// owner's directory): those of the owner's last Connect, where that very config is its build's; none for another
// config (a window's own start through DesktopService), no owner, no record. The keys are the owner's store's as it
// is now.
func (s *server) keptSlipstream() ([]slipLaunch, error) {
	owner := s.ownerOfDaemon()
	if owner == "" {
		return nil, nil
	}
	dir := s.users.dirOf(owner)
	data, err := os.ReadFile(filepath.Join(dir, slipstreamRecordName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var record slipstreamRecord
	if err = json.Unmarshal(data, &record); err != nil {
		return nil, fmt.Errorf("%s: %w", slipstreamRecordName, err)
	}
	config, err := os.ReadFile(filepath.Join(s.users.home(owner), daemonConfigName))
	if err != nil {
		return nil, err
	}
	if digest := sha256.Sum256(config); hex.EncodeToString(digest[:]) != record.Config || len(record.Clients) == 0 {
		return nil, nil
	}
	u, err := s.users.openDir(dir)
	if err != nil {
		return nil, err
	}
	var nodes []nikoray.Node
	for _, kept := range u.store.Nodes() {
		if !kept.Unreadable {
			nodes = append(nodes, *kept.Node)
		}
	}
	return slipstreamLaunches(owner, nodes, record.Clients)
}

// followCore gives a core the daemon started by itself its slipstream clients: one restored when the daemon
// started, or loaded again (ManagedService's reload), with the config the owner's last start kept, whose tunnels
// dial the ports of the clients that ended with the core before it. A core of Connect's has its clients already
// (startCore's generation).
func (s *server) followCore() {
	sl := &s.slip
	if sl.core == nil {
		return
	}
	sl.mu.Lock()
	defer sl.mu.Unlock()
	coreCtx, generation := sl.core()
	if coreCtx == nil || generation == sl.seen {
		return
	}
	sl.seen = generation
	if old := sl.current; old != nil {
		sl.current = nil
		go old.stop()
	}
	launches, err := s.keptSlipstream()
	if err == nil && len(launches) == 0 {
		return
	}
	var set *slipSet
	if err == nil {
		set, err = sl.run(launches)
	}
	if err != nil {
		sl.log(log.LevelError, "the core runs a config with a slipstream tunnel, and its client does not: "+err.Error())
		return
	}
	sl.current = set
	context.AfterFunc(coreCtx, set.stop)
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
