package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"libcore/nikopb"

	"github.com/sagernet/sing-box/daemon"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

// fakeDaemon is a daemon for nikoctl's tests, as the window's test/fake_daemon_server.dart is for the window:
// NikoService, StartedService and ManagedService over gRPC, answering the calls nikoctl makes as nikod does.
type fakeDaemon struct {
	// forwardGuard: why this daemon refuses a forward every local user can use that does not say any-local-user, in
	// the daemon's words; forwardOpen: a TCP forward is such a one here (Windows), where else it is its user's alone
	// and the word on it is refused
	forwardGuard string
	forwardOpen  bool
	mu           sync.Mutex
	groups       []*nikopb.Group
	profiles     []*nikopb.Profile
	selected     int64
	settings     *nikopb.Settings
	phase        daemon.ServiceStatus_Type
	// refused: the store's calls are refused as for a caller the daemon does not name (store.go's verifiedCaller),
	// and the core's as a caller's who does not own it
	refused bool
	// what nikoctl asked
	recognized []*nikopb.ImportInput
	imports    []*nikopb.ImportRequest
	connects   []*nikopb.ConnectRequest
	// connectBudgets: the time each Connect had of its caller's deadline when it came
	connectBudgets []time.Duration
	tests          []*nikopb.TestRequest
	updates        []*nikopb.SettingsUpdate
	stops          int
	// the log the daemon keeps, and the lines it sends after it (to -f)
	log, later []string
	// pin: the PIN an invite's import needs
	pin string
	// startError: the core fails to start with these words
	startError string
	// connected and connectedMode: the profile the core runs and its mode, as the daemon tells them
	// (Info.connection); old: a daemon before it told; refusal: Connect is refused before the core is touched
	connected     int64
	connectedMode string
	old           bool
	refusal       string
	// proxyAvailable: the running core has the daemon's system proxy; proxyEnabled: it is on
	proxyAvailable, proxyEnabled bool
	// platformProxy: the daemon's platform writing the user's settings as boxdd's LinuxSystemProxy does (Enable
	// where it takes them for not set, Disable where it takes them for set); nil: nothing written
	platformProxy func(enable bool)
	platformSet   bool
}

func newFakeDaemon() *fakeDaemon {
	return &fakeDaemon{
		groups: []*nikopb.Group{
			{Id: 1, Ungrouped: true},
			{Id: 2, Name: "Provider", Type: nikopb.Group_SUBSCRIPTION,
				Subscription: &nikopb.Subscription{Link: "https://sub.example/list"}},
		},
		profiles: []*nikopb.Profile{
			{Id: 3, GroupId: 1, Name: "alpha", Type: "vmess", Address: "203.0.113.5:443"},
			{Id: 4, GroupId: 2, Name: "beta", Type: "shadowsocks", Address: "198.51.100.2:8388"},
			{Id: 5, GroupId: 2, Name: "Beta", Type: "trojan", Address: "198.51.100.3:443"},
		},
		selected: 3,
		settings: &nikopb.Settings{ServiceMode: "proxy", MixedPort: 2080},
		log:      []string{"\x1b[36mINFO\x1b[0m [1] inbound/mixed[mixed-in]: started", "WARN router: no rule-set"},
	}
}

// errRefused is the store's answer to a caller the daemon does not name (NikoService's verifiedCaller).
var errRefused = status.Error(codes.Unauthenticated, "missing Linux peer authentication")

type fakeNiko struct {
	nikopb.UnimplementedNikoServiceServer
	d *fakeDaemon
}

func (f fakeNiko) store() (*fakeDaemon, error) {
	if f.d.refused {
		return nil, errRefused
	}
	f.d.mu.Lock()
	return f.d, nil
}

func (f fakeNiko) GetInfo(context.Context, *nikopb.GetInfoRequest) (*nikopb.Info, error) {
	info := &nikopb.Info{NikoVersion: "1.69.0-test", CoreVersion: "1.13.0-test", Api: 11, StoreSchema: 3}
	if f.d.refused {
		info.StoreSchema = 0
	}
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	if !f.d.old {
		info.Connection = &nikopb.Connection{Running: f.d.phase == daemon.ServiceStatus_STARTED}
		if p := f.d.profile(f.d.connected); p != nil && info.Connection.Running && !f.d.refused {
			info.Connection.ProfileId, info.Connection.Name, info.Connection.Mode = p.Id, p.Name, f.d.connectedMode
		}
	}
	return info, nil
}

func (f fakeNiko) ListGroups(context.Context, *nikopb.Empty) (*nikopb.GroupList, error) {
	d, err := f.store()
	if err != nil {
		return nil, err
	}
	defer d.mu.Unlock()
	return &nikopb.GroupList{Groups: d.groups}, nil
}

func (f fakeNiko) ListProfiles(_ context.Context, request *nikopb.ListProfilesRequest) (*nikopb.ProfileList, error) {
	d, err := f.store()
	if err != nil {
		return nil, err
	}
	defer d.mu.Unlock()
	var list nikopb.ProfileList
	for _, p := range d.profiles {
		if request.GroupId == 0 || p.GroupId == request.GroupId {
			list.Profiles = append(list.Profiles, p)
		}
	}
	return &list, nil
}

func (f fakeNiko) GetProfile(_ context.Context, request *nikopb.ProfileId) (*nikopb.Profile, error) {
	d, err := f.store()
	if err != nil {
		return nil, err
	}
	defer d.mu.Unlock()
	for _, p := range d.profiles {
		if p.Id == request.Id {
			return p, nil
		}
	}
	return nil, status.Error(codes.NotFound, "no such profile")
}

func (f fakeNiko) Select(_ context.Context, request *nikopb.ProfileId) (*nikopb.Empty, error) {
	d, err := f.store()
	if err != nil {
		return nil, err
	}
	defer d.mu.Unlock()
	d.selected = request.Id
	return &nikopb.Empty{}, nil
}

func (f fakeNiko) GetSelected(context.Context, *nikopb.Empty) (*nikopb.ProfileId, error) {
	d, err := f.store()
	if err != nil {
		return nil, err
	}
	defer d.mu.Unlock()
	return &nikopb.ProfileId{Id: d.selected}, nil
}

func (f fakeNiko) GetSettings(context.Context, *nikopb.Empty) (*nikopb.Settings, error) {
	d, err := f.store()
	if err != nil {
		return nil, err
	}
	defer d.mu.Unlock()
	return d.settings, nil
}

func (f fakeNiko) UpdateSettings(_ context.Context, request *nikopb.SettingsUpdate) (*nikopb.Settings, error) {
	d, err := f.store()
	if err != nil {
		return nil, err
	}
	defer d.mu.Unlock()
	d.updates = append(d.updates, request)
	for _, field := range request.Fields {
		switch field {
		case "service_mode":
			d.settings.ServiceMode = request.Settings.ServiceMode
		case "system_proxy":
			d.settings.SystemProxy = request.Settings.SystemProxy
		case "forwards":
			// the daemon's check, as far as the tests need it
			if strings.Contains(request.Settings.Forwards, "0.0.0.0") {
				return nil, status.Error(codes.InvalidArgument, "invalid: forwards: line 1: a forward listens on 127.0.0.1 and ::1 alone")
			}
			// a daemon that takes a forward every local user can reach only where it says so, in the daemon's
			// words (nikoconf.ForwardGuard)
			for _, line := range strings.Split(request.Settings.Forwards, "\n") {
				bare, word, _ := strings.Cut(line, " ")
				network, _, _ := strings.Cut(strings.ToLower(bare), ":")
				const remedy = "add it with --any-local-user if that is what you want (the word any-local-user after the line)"
				switch {
				case line == "":
				case network == "tcp" && word != "" && !d.forwardOpen:
					return nil, status.Errorf(codes.InvalidArgument, "invalid: forwards: %s: any-local-user is not for a TCP "+
						"forward here: it is its owner's alone, and the word does not open it to other users; add it "+
						"without the word", line)
				case d.forwardGuard == "" || word != "":
				case network == "tcp" && d.forwardOpen:
					return nil, status.Errorf(codes.InvalidArgument, "invalid: forwards: %s: a TCP forward on this system can be "+
						"used by any program of any user of this computer, and %s: %s", bare, d.forwardGuard, remedy)
				case network == "both" && d.forwardOpen:
					return nil, status.Errorf(codes.InvalidArgument, "invalid: forwards: %s: a forward, TCP as UDP on this "+
						"system, can be used by any program of any user of this computer, and %s: %s", bare, d.forwardGuard, remedy)
				case network != "tcp" && d.forwardOpen:
					return nil, status.Errorf(codes.InvalidArgument, "invalid: forwards: %s: a UDP forward can be used by any "+
						"program of any user of this computer, and %s: %s", bare, d.forwardGuard, remedy)
				case network != "tcp":
					return nil, status.Errorf(codes.InvalidArgument, "invalid: forwards: %s: a UDP forward can be used by any "+
						"program of any user of this computer, and %s: %s, or forward TCP alone", bare, d.forwardGuard, remedy)
				}
			}
			d.settings.Forwards = request.Settings.Forwards
		default:
			return nil, status.Errorf(codes.InvalidArgument, "no setting %s", field)
		}
	}
	return d.settings, nil
}

func (f fakeNiko) Connect(ctx context.Context, request *nikopb.ConnectRequest) (*nikopb.Empty, error) {
	d, err := f.store()
	if err != nil {
		return nil, err
	}
	defer d.mu.Unlock()
	d.connects = append(d.connects, request)
	if deadline, ok := ctx.Deadline(); ok {
		d.connectBudgets = append(d.connectBudgets, time.Until(deadline))
	}
	// what runs now, as nikod ends a failed Connect's error (a daemon before 1.69.2 does not)
	now := func() string {
		switch p := d.profile(d.connected); {
		case d.old:
			return ""
		case d.phase == daemon.ServiceStatus_STARTED && p != nil:
			return "; still connected through " + p.Name + " (id " + strconv.FormatInt(p.Id, 10) + ")"
		}
		return "; not connected"
	}
	id := request.ProfileId
	if id == 0 {
		id = d.selected
	}
	if id == 0 {
		return nil, status.Error(codes.FailedPrecondition, "no profile is selected"+now())
	}
	if d.refusal != "" {
		return nil, status.Error(codes.InvalidArgument, d.refusal+now())
	}
	if d.startError != "" {
		d.phase, d.connected = daemon.ServiceStatus_FATAL, 0
		return nil, status.Error(codes.Unknown, d.startError+now())
	}
	d.phase, d.connected, d.connectedMode = daemon.ServiceStatus_STARTED, id, d.settings.ServiceMode
	if request.Mode != nil {
		d.connectedMode = map[nikopb.ConnectRequest_Mode]string{nikopb.ConnectRequest_PROXY: "proxy", nikopb.ConnectRequest_VPN: "vpn"}[*request.Mode]
	}
	return &nikopb.Empty{}, nil
}

// profile is the profile of an id; nil for none. Under d.mu.
func (d *fakeDaemon) profile(id int64) *nikopb.Profile {
	for _, p := range d.profiles {
		if p.Id == id {
			return p
		}
	}
	return nil
}

func (f fakeNiko) Recognize(_ context.Context, input *nikopb.ImportInput) (*nikopb.ImportPreview, error) {
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	f.d.recognized = append(f.d.recognized, input)
	text := input.Text
	if text == "" {
		text = string(input.File)
	}
	switch {
	case strings.HasPrefix(text, "rcinv3"):
		return &nikopb.ImportPreview{Kind: nikopb.ImportPreview_NODE, Node: &nikopb.NodePreview{Invite: true,
			Host: "203.0.113.2", PinRequired: true}}, nil
	case strings.HasPrefix(text, "https://"):
		return &nikopb.ImportPreview{Kind: nikopb.ImportPreview_SUBSCRIPTION, Subscription: text}, nil
	case strings.Contains(text, "://"):
		var preview nikopb.ImportPreview
		preview.Kind = nikopb.ImportPreview_PROFILES
		for _, line := range strings.Fields(text) {
			preview.Profiles = append(preview.Profiles, &nikopb.Profile{Name: line})
		}
		return &preview, nil
	}
	return &nikopb.ImportPreview{}, nil
}

func (f fakeNiko) Import(request *nikopb.ImportRequest, stream grpc.ServerStreamingServer[nikopb.TaskProgress]) error {
	d, err := f.store()
	if err != nil {
		return err
	}
	d.imports = append(d.imports, request)
	text := request.Input.Text
	if text == "" {
		text = string(request.Input.File)
	}
	result := &nikopb.TaskProgress{TaskId: "1", Done: true}
	switch {
	case strings.HasPrefix(text, "rcinv3"):
		if request.Pin != d.pin {
			result.Code, result.Error = int32(codes.FailedPrecondition), "the invite needs its PIN"
			result.Pin = &nikopb.PinNeeded{Host: "203.0.113.2", Left: 4, Wrong: request.Pin != ""}
		} else {
			result.NodeId, result.GroupId, result.Ids = "node-1", 7, []int64{20, 21}
		}
	case strings.HasPrefix(text, "https://"):
		result.GroupId, result.Ids = 8, []int64{30}
	default:
		for _, line := range strings.Fields(text) {
			id := int64(len(d.profiles) + 100)
			d.profiles = append(d.profiles, &nikopb.Profile{Id: id, GroupId: 1, Name: line, Type: "socks"})
			result.Ids = append(result.Ids, id)
		}
	}
	d.mu.Unlock()
	if err := stream.Send(&nikopb.TaskProgress{TaskId: "1", Line: "Importing…"}); err != nil {
		return err
	}
	return stream.Send(result)
}

// TestProfiles: each profile asked answers in 42 ms but beta, which refuses; a URL test is refused as for a user who
// does not own the daemon.
func (f fakeNiko) TestProfiles(request *nikopb.TestRequest, stream grpc.ServerStreamingServer[nikopb.TaskProgress]) error {
	d, err := f.store()
	if err != nil {
		return err
	}
	d.tests = append(d.tests, request)
	var tested []*nikopb.Profile
	for _, p := range d.profiles {
		asked := len(request.Ids) == 0 && (request.GroupId == 0 || p.GroupId == request.GroupId)
		for _, id := range request.Ids {
			asked = asked || id == p.Id
		}
		if asked {
			tested = append(tested, p)
		}
	}
	d.mu.Unlock()
	if request.Mode == nikopb.TestRequest_URL_TEST {
		return status.Error(codes.PermissionDenied, "URL test needs the service's owner; TCP ping works")
	}
	done := &nikopb.TaskProgress{TaskId: "2", Done: true}
	for _, p := range tested {
		test := &nikopb.ProfileTest{Id: p.Id, Status: nikopb.ProfileTest_AVAILABLE, PingMs: 42}
		if p.Name == "Beta" {
			test = &nikopb.ProfileTest{Id: p.Id, Error: "a local address"}
		}
		if p.Name == "beta" {
			test = &nikopb.ProfileTest{Id: p.Id, Status: nikopb.ProfileTest_UNREACHABLE, Error: "refused\x1b[2J"}
		}
		if err := stream.Send(&nikopb.TaskProgress{TaskId: "2", Test: test}); err != nil {
			return err
		}
		done.Ids = append(done.Ids, p.Id)
	}
	return stream.Send(done)
}

type fakeStarted struct {
	daemon.UnimplementedStartedServiceServer
	d *fakeDaemon
}

func (f fakeStarted) SubscribeServiceStatus(_ *emptypb.Empty, stream grpc.ServerStreamingServer[daemon.ServiceStatus]) error {
	if f.d.refused {
		return status.Error(codes.PermissionDenied, "the service has no owner")
	}
	f.d.mu.Lock()
	current := &daemon.ServiceStatus{Status: f.d.phase}
	if f.d.phase == daemon.ServiceStatus_FATAL {
		current.ErrorMessage = f.d.startError
	}
	f.d.mu.Unlock()
	if err := stream.Send(current); err != nil {
		return err
	}
	<-stream.Context().Done()
	return nil
}

func (f fakeStarted) SubscribeLog(_ *emptypb.Empty, stream grpc.ServerStreamingServer[daemon.Log]) error {
	f.d.mu.Lock()
	saved, later := f.d.log, f.d.later
	f.d.mu.Unlock()
	batch := &daemon.Log{Reset_: true}
	for _, line := range saved {
		batch.Messages = append(batch.Messages, &daemon.Log_Message{Level: daemon.LogLevel_INFO, Message: line})
	}
	if err := stream.Send(batch); err != nil {
		return err
	}
	for _, line := range later {
		if err := stream.Send(&daemon.Log{Messages: []*daemon.Log_Message{{Level: daemon.LogLevel_INFO,
			Message: line}}}); err != nil {
			return err
		}
	}
	// the stream ends as the daemon's does when it stops
	return nil
}

type fakeManaged struct {
	daemon.UnimplementedManagedServiceServer
	d *fakeDaemon
}

func (f fakeManaged) StopService(context.Context, *emptypb.Empty) (*emptypb.Empty, error) {
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	f.d.stops++
	f.d.phase = daemon.ServiceStatus_IDLE
	return &emptypb.Empty{}, nil
}

func (f fakeManaged) GetSystemProxyStatus(context.Context, *emptypb.Empty) (*daemon.SystemProxyStatus, error) {
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	return &daemon.SystemProxyStatus{Available: f.d.proxyAvailable, Enabled: f.d.proxyAvailable && f.d.proxyEnabled}, nil
}

func (f fakeManaged) SetSystemProxyEnabled(_ context.Context, request *daemon.SetSystemProxyEnabledRequest) (*emptypb.Empty, error) {
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	if !f.d.proxyAvailable {
		return nil, status.Error(codes.Unknown, "the system proxy is not available")
	}
	f.d.proxyEnabled = request.Enabled
	if f.d.platformProxy != nil && request.Enabled != f.d.platformSet {
		f.d.platformProxy(request.Enabled)
		f.d.platformSet = request.Enabled
	}
	return &emptypb.Empty{}, nil
}

// serve serves the fake on a listener until the test ends.
func (d *fakeDaemon) serve(t *testing.T, listener net.Listener) {
	t.Helper()
	server := grpc.NewServer()
	nikopb.RegisterNikoServiceServer(server, fakeNiko{d: d})
	daemon.RegisterStartedServiceServer(server, fakeStarted{d: d})
	daemon.RegisterManagedServiceServer(server, fakeManaged{d: d})
	go server.Serve(listener)
	t.Cleanup(server.Stop)
}

// serveTCP serves the fake in development mode's way: TCP on 127.0.0.1. Its address.
func (d *fakeDaemon) serveTCP(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d.serve(t, listener)
	return listener.Addr().String()
}

// cli is a run of nikoctl with its environment.
type cli struct {
	t     *testing.T
	env   map[string]string
	stdin string
	// proxy: the system proxy (nil: the platform's)
	proxy systemProxy
	// terminal: stdin is a terminal, which answers each PIN asked with the next of these (asked counts them)
	terminal bool
	pins     []string
	asked    int
}

func newCLI(t *testing.T, env ...string) *cli {
	c := &cli{t: t, env: map[string]string{"LANG": "C.UTF-8", "XDG_STATE_HOME": t.TempDir()}}
	for i := 0; i+1 < len(env); i += 2 {
		c.env[env[i]] = env[i+1]
	}
	return c
}

func (c *cli) run(args ...string) (int, string, string) {
	c.t.Helper()
	var stdout, stderr bytes.Buffer
	a := newApp(strings.NewReader(c.stdin), &stdout, &stderr, func(name string) string { return c.env[name] })
	if c.proxy != nil {
		a.systemProxy = func(*app) (systemProxy, error) { return c.proxy, nil }
	}
	if c.terminal {
		a.interactive = true
		a.readSecret = func() (string, error) {
			c.asked++
			if len(c.pins) == 0 {
				return "", nil
			}
			pin := c.pins[0]
			c.pins = c.pins[1:]
			return pin, nil
		}
	}
	code := a.run(args)
	return code, stdout.String(), stderr.String()
}

// ok runs a command that must succeed: its stdout.
func (c *cli) ok(args ...string) string {
	c.t.Helper()
	code, stdout, stderr := c.run(args...)
	if code != exitOK {
		c.t.Fatalf("nikoctl %s: %d\n%s%s", strings.Join(args, " "), code, stdout, stderr)
	}
	return stdout
}

// fails runs a command that must fail with code: its stderr.
func (c *cli) fails(code int, args ...string) string {
	c.t.Helper()
	got, stdout, stderr := c.run(args...)
	if got != code {
		c.t.Fatalf("nikoctl %s: %d, want %d\n%s%s", strings.Join(args, " "), got, code, stdout, stderr)
	}
	return stderr
}

func TestImport(t *testing.T) {
	d := newFakeDaemon()
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))

	// a link: recognized, imported, its step on stderr
	code, stdout, stderr := c.run("import", "socks://one.example:1080")
	if code != exitOK || !strings.Contains(stdout, "Imported profiles: 1 (id ") ||
		!strings.Contains(stderr, "Recognized profiles: 1") || !strings.Contains(stderr, "Importing…") {
		t.Fatalf("import: %d\n%s%s", code, stdout, stderr)
	}
	// a file: its content and name, which the daemon takes (it reads no path)
	file := filepath.Join(t.TempDir(), "links.txt")
	if err := os.WriteFile(file, []byte("socks://two.example:1080\nsocks://three.example:1080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := c.ok("import", file, "--group", "1"); !strings.Contains(out, "Imported profiles: 2") {
		t.Fatalf("import of a file: %s", out)
	}
	last := d.imports[len(d.imports)-1]
	if last.Input.FileName != "links.txt" || !bytes.Contains(last.Input.File, []byte("three.example")) || last.GroupId != 1 {
		t.Fatalf("the file's import: %v", last)
	}
	// stdin
	c.stdin = "socks://four.example:1080"
	if out := c.ok("import", "-"); !strings.Contains(out, "Imported profiles: 1") {
		t.Fatalf("import from stdin: %s", out)
	}
	if last := d.imports[len(d.imports)-1]; last.Input.Text != "socks://four.example:1080" {
		t.Fatalf("stdin's import: %v", last)
	}
	// a subscription makes a group
	if out := c.ok("import", "https://sub.example/other"); !strings.Contains(out, "subscription: group 8") {
		t.Fatalf("a subscription's import: %s", out)
	}
	// nothing recognized, a file that is not there, no argument
	if stderr := c.fails(exitError, "import", "hello"); !strings.Contains(stderr, "nothing to import") {
		t.Fatalf("nothing: %s", stderr)
	}
	if stderr := c.fails(exitError, "import", "./missing.txt"); !strings.Contains(stderr, "no file") {
		t.Fatalf("no file: %s", stderr)
	}
	c.fails(exitUsage, "import")
}

func TestImportInvitePIN(t *testing.T) {
	d := newFakeDaemon()
	d.pin = "123456"
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	c.stdin = "rcinv3:abc"
	// without a terminal and none given: how to give it
	if stderr := c.fails(exitError, "import", "-"); !strings.Contains(stderr, "needs its PIN") ||
		!strings.Contains(stderr, "--pin-file") || !strings.Contains(stderr, "raycontrol node 203.0.113.2, an invite") {
		t.Fatalf("no PIN: %s", stderr)
	}
	// never in the command line
	c.fails(exitUsage, "import", "-", "--pin", "123456")
	// the environment, a wrong one
	c.env["NIKOCTL_PIN"] = "654321"
	if stderr := c.fails(exitError, "import", "-"); !strings.Contains(stderr, "PIN is wrong (tries left: 4)") {
		t.Fatalf("a wrong PIN: %s", stderr)
	}
	// a file's first line
	delete(c.env, "NIKOCTL_PIN")
	file := filepath.Join(t.TempDir(), "pin")
	if err := os.WriteFile(file, []byte("123 456\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := c.ok("import", "-", "--pin-file", file); !strings.Contains(out,
		"Imported raycontrol node node-1: group 7, profiles: 2") {
		t.Fatalf("the invite: %s", out)
	}
	// a terminal: asked (without echo), a wrong one asked again
	invite := filepath.Join(t.TempDir(), "invite.txt")
	if err := os.WriteFile(invite, []byte("rcinv3:abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.terminal, c.pins = true, []string{"111111", "123456"}
	code, out, stderr := c.run("import", invite)
	if code != exitOK || c.asked != 2 || !strings.Contains(stderr, "The invite's PIN for 203.0.113.2") ||
		!strings.Contains(stderr, "PIN is wrong") || !strings.Contains(out, "Imported raycontrol node") {
		t.Fatalf("asked %d: %d\n%s%s", c.asked, code, out, stderr)
	}
	if strings.Contains(stderr+out, "123456") || strings.Contains(stderr+out, "111111") {
		t.Fatalf("a PIN shown:\n%s%s", out, stderr)
	}
}

// A link in the command line is any user's to read (/proc/PID/cmdline): a warning, and none for stdin or a file.
func TestImportSecretInArguments(t *testing.T) {
	d := newFakeDaemon()
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	if _, _, stderr := c.run("import", "socks://user:secret@one.example:1080"); !strings.Contains(stderr,
		"visible to other users") {
		t.Fatalf("no warning: %s", stderr)
	}
	c.stdin = "socks://user:secret@one.example:1080"
	if _, _, stderr := c.run("import", "-"); strings.Contains(stderr, "visible to other users") {
		t.Fatalf("a warning for stdin: %s", stderr)
	}
	for link, secret := range map[string]bool{
		"vless://0b5e6d1c@203.0.113.5:443?security=reality#x": true,
		"ss://YWVzLTEyOC1nY206cGFzc3dvcmQ@192.0.2.10:8388":    true,
		"https://sub.example/api/v1/client/subscribe/abcdef":  true,
		"https://sub.example/list?token=abcdef":               true,
		"rcinv3:abcdef":                                       true,
		"sn://subscription?abc":                               true,
		"https://sub.example/":                                false,
		"hello":                                               false,
	} {
		if secretLink(link) != secret {
			t.Errorf("secretLink(%q) = %v", link, !secret)
		}
	}
}

// What the daemon says is shown without the terminal's sequences and control characters: a name of a provider's
// with OSC 52 (the clipboard), CSI (the cursor, the screen) and a carriage return (a line printed over).
func TestControlCharacters(t *testing.T) {
	d := newFakeDaemon()
	evil := "\x1b]52;c;cm0gLXJmIH4=\x07alpha\x1b[2J\x1b[1;1H\rfake\tname\u009b31m\x1bP+q\x1b\\\x00!"
	d.profiles[0].Name = evil
	d.profiles[0].Address = "203.0.113.5:443\x1b[8m"
	d.log = []string{"INFO \x1b]0;title\x1b\\done\x1b[31m red\x1b[0m\r\x1b[Kover"}
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	for _, args := range [][]string{{"list"}, {"status"}, {"connect", "3"}, {"log"}} {
		out := c.ok(args...)
		if strings.ContainsAny(out, "\x1b\x07\r\x00\u009b") {
			t.Fatalf("nikoctl %s: %q", args[0], out)
		}
	}
	if out := c.ok("list"); !strings.Contains(out, "alpha fake name31m!") {
		t.Fatalf("list: %q", c.ok("list"))
	}
	if out := c.ok("log"); out != "INFO done red over\n" {
		t.Fatalf("log: %q", out)
	}
	// --json: the names as they are to whatever parses it, but no byte of C1 (CSI U+009B, OSC U+009D), a format
	// character (U+202E) or a control character for the terminal: JSON's \uXXXX for each
	bidi := "safe\u009d0;title\u0007\u202eexe.txt\u2066\u200b\ufeff\u007f\U000e0001"
	d.profiles[1].Name = bidi
	raw := c.ok("list", "--json")
	for _, r := range raw {
		if r != '\n' && (unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)) {
			t.Fatalf("list --json carries %U: %q", r, raw)
		}
	}
	if !strings.Contains(raw, `\u009b`) || !strings.Contains(raw, `\u202e`) || !strings.Contains(raw, `\udb40\udc01`) {
		t.Fatalf("list --json: %q", raw)
	}
	var listed struct {
		Groups []listedGroup `json:"groups"`
	}
	if err := json.Unmarshal([]byte(raw), &listed); err != nil || listed.Groups[0].Profiles[0].Name != evil ||
		listed.Groups[1].Profiles[0].Name != bidi {
		t.Fatalf("list --json: %v %+v", err, listed)
	}
	// C1, the format characters (bidirectional overrides and isolates, zero-width, the BOM) and the separators
	for in, want := range map[string]string{
		"a\u0085b":                              "ab",
		"evil\u202egnp.exe":                     "evilgnp.exe",
		"\u2066x\u2069\u202a\u202b\u202c\u202d": "x",
		"zero\u200bwidth\ufeff":                 "zerowidth",
		"line\u2028para\u2029end":               "lineparaend",
		"Привет, мир ✓":                         "Привет, мир ✓",
	} {
		if got := plain(in); got != want {
			t.Errorf("plain(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestList(t *testing.T) {
	d := newFakeDaemon()
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	out := c.ok("list")
	for _, want := range []string{"My profiles", "[group 1]", "* 3", "alpha", "203.0.113.5:443", "Provider",
		"[group 2, subscription]", "  4", "beta", "shadowsocks"} {
		if !strings.Contains(out, want) {
			t.Fatalf("list has no %q:\n%s", want, out)
		}
	}
	var listed struct {
		Selected int64         `json:"selected"`
		Groups   []listedGroup `json:"groups"`
	}
	if err := json.Unmarshal([]byte(c.ok("list", "--json")), &listed); err != nil {
		t.Fatal(err)
	}
	if listed.Selected != 3 || len(listed.Groups) != 2 || len(listed.Groups[1].Profiles) != 2 ||
		!listed.Groups[0].Profiles[0].Selected || listed.Groups[1].Subscription != "https://sub.example" {
		t.Fatalf("list --json: %+v", listed)
	}
	// the subscription's whole address, its token with it, only when asked
	if err := json.Unmarshal([]byte(c.ok("list", "--json", "--full-links")), &listed); err != nil ||
		listed.Groups[1].Subscription != "https://sub.example/list" {
		t.Fatalf("list --json --full-links: %v %+v", err, listed)
	}
}

// test: each profile's result on its line, the daemon's words as the terminal may show them; a group by its name,
// profiles by theirs; the URL test's refusal as the daemon words it.
func TestTestCommand(t *testing.T) {
	d := newFakeDaemon()
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	out := c.ok("test")
	for _, want := range []string{"3\talpha\t42 ms\n", "4\tbeta\tunreachable: refused\n", "5\tBeta\tnot tested: a local address\n"} {
		if !strings.Contains(out, want) {
			t.Fatalf("test has no %q:\n%s", want, out)
		}
	}
	c.ok("test", "--group", "provider")
	c.ok("test", "alpha", "5")
	if len(d.tests) != 3 || d.tests[1].GroupId != 2 || len(d.tests[1].Ids) != 0 ||
		len(d.tests[2].Ids) != 2 || d.tests[2].Ids[0] != 3 || d.tests[2].Ids[1] != 5 {
		t.Fatalf("asked: %v", d.tests)
	}
	if stderr := c.fails(exitError, "test", "--url"); !strings.Contains(stderr, "URL test needs the service's owner") ||
		d.tests[3].Mode != nikopb.TestRequest_URL_TEST {
		t.Fatalf("--url: %s", stderr)
	}
	c.fails(exitUsage, "test", "--group", "1", "alpha")
	c.fails(exitError, "test", "--group", "nothing")
	if out := newCLI(t, "NIKOD_ADDRESS", c.env["NIKOD_ADDRESS"], "LANG", "ru_RU.UTF-8").ok("test", "alpha"); !strings.Contains(out, "42 мс") {
		t.Fatalf("in Russian: %s", out)
	}
}

func TestConnectStatusDisconnect(t *testing.T) {
	d := newFakeDaemon()
	address := d.serveTCP(t)
	c := newCLI(t)

	// before: disconnected, the selected profile, the settings' mode and port, the service
	out := c.ok("status", "--address", address)
	for _, want := range []string{"State:", "disconnected", "alpha (id 3)", "proxy", "127.0.0.1:2080",
		"nikod 1.69.0-test", "API 11", address + " (development mode)", "System proxy:", "off"} {
		if !strings.Contains(out, want) {
			t.Fatalf("status has no %q:\n%s", want, out)
		}
	}
	c.env["NIKOD_ADDRESS"] = address
	// a profile by its name, selected and connected in the mode asked, which the settings keep
	out = c.ok("connect", "beta", "--mode", "proxy")
	if !strings.Contains(out, "Connected: beta, proxy mode") || !strings.Contains(out, "Local proxy: 127.0.0.1:2080") {
		t.Fatalf("connect: %s", out)
	}
	if d.selected != 4 || len(d.connects) != 1 || d.connects[0].ProfileId != 4 || d.connects[0].Mode == nil ||
		*d.connects[0].Mode != nikopb.ConnectRequest_PROXY {
		t.Fatalf("the connect: selected %d, %v", d.selected, d.connects)
	}
	if len(d.updates) != 1 || d.updates[0].Fields[0] != "service_mode" || d.updates[0].Settings.ServiceMode != "proxy" {
		t.Fatalf("the mode kept: %v", d.updates)
	}
	// by its id; without one, the selected
	c.ok("connect", "3")
	c.ok("connect")
	if d.selected != 3 || len(d.connects) != 3 {
		t.Fatalf("connect by id: selected %d, %d connects", d.selected, len(d.connects))
	}
	// two of one name but for case; none of a name
	if stderr := c.fails(exitError, "connect", "BETA"); !strings.Contains(stderr, `profiles named "BETA": 2; give the id (4, 5)`) {
		t.Fatalf("an ambiguous name: %s", stderr)
	}
	if stderr := c.fails(exitError, "connect", "gamma"); !strings.Contains(stderr, `no profile "gamma"`) {
		t.Fatalf("no such profile: %s", stderr)
	}
	c.fails(exitUsage, "connect", "--mode", "tun")

	var report statusReport
	if err := json.Unmarshal([]byte(c.ok("status", "--json")), &report); err != nil {
		t.Fatal(err)
	}
	if report.State != stateConnected || report.Profile == nil || report.Profile.ID != 3 || report.Mode != "proxy" ||
		report.Port != 2080 || report.Service.Niko != "1.69.0-test" || report.Service.API != 11 ||
		!report.Service.Development || !report.Tells || report.Connected == nil ||
		*report.Connected != (connectedProfile{ID: 3, Name: "alpha", Mode: "proxy"}) {
		t.Fatalf("status --json: %+v", report)
	}

	if out := c.ok("disconnect"); !strings.Contains(out, "Disconnected") || d.stops != 1 {
		t.Fatalf("disconnect: %s, %d stops", out, d.stops)
	}
	if out := c.ok("status"); !strings.Contains(out, "disconnected") {
		t.Fatalf("status after disconnect: %s", out)
	}

	// a core that fails to start: the core's words
	d.startError = "the profile's config: no such outbound"
	if stderr := c.fails(exitError, "connect"); !strings.Contains(stderr, "no such outbound") {
		t.Fatalf("a failed start: %s", stderr)
	}
}

// A connect that fails: nikoctl exits with an error that says what runs now, the daemon's words and its own; the
// selection and the settings' mode stay as they were, and status tells the profile connected apart from the one
// selected.
func TestConnectRefused(t *testing.T) {
	d := newFakeDaemon()
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	c.ok("connect", "alpha")

	// refused before the core is touched: alpha runs on, and is still the selected one
	d.refusal = "the profile's config: outbound 0: slipstream is not supported here"
	stderr := c.fails(exitError, "connect", "beta", "--mode", "vpn")
	for _, want := range []string{
		"nikoctl: the profile's config: outbound 0: slipstream is not supported here; still connected through alpha (id 3)\n",
		"Now: connected through alpha (id 3), proxy mode — not through beta (id 4), which was asked for\n",
	} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("a refused connect has no %q:\n%s", want, stderr)
		}
	}
	if d.selected != 3 || len(d.updates) != 0 || d.settings.ServiceMode != "proxy" {
		t.Fatalf("after a refused connect: selected %d, the settings' updates %v", d.selected, d.updates)
	}
	out := c.ok("status")
	for _, want := range []string{"connected", "Connected through:", "alpha (id 3), proxy mode", "Selected:"} {
		if !strings.Contains(out, want) {
			t.Fatalf("status has no %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "beta") || strings.Contains(out, "Profile:") {
		t.Fatalf("status names the profile that was refused:\n%s", out)
	}
	// the same profile again, refused: no "not through"
	if stderr = c.fails(exitError, "connect", "alpha"); !strings.Contains(stderr, "Now: connected through alpha (id 3), proxy mode\n") {
		t.Fatalf("the same profile refused: %s", stderr)
	}
	// in Russian
	ru := newCLI(t, "NIKOD_ADDRESS", c.env["NIKOD_ADDRESS"], "LANG", "ru_RU.UTF-8")
	if stderr = ru.fails(exitError, "connect", "beta"); !strings.Contains(stderr,
		"Сейчас: подключено через alpha (id 3), режим прокси — не через beta (id 4), который запрошен\n") {
		t.Fatalf("a refused connect in Russian: %s", stderr)
	}
	if out = ru.ok("status"); !strings.Contains(out, "Подключено через:") || !strings.Contains(out, "alpha (id 3), режим прокси") ||
		!strings.Contains(out, "Выбран:") {
		t.Fatalf("status in Russian:\n%s", out)
	}

	// the selection is not the connection: both are told, and a mode of the settings that is not the connected one
	d.refusal = ""
	d.mu.Lock()
	d.selected, d.settings.ServiceMode = 5, "vpn"
	d.mu.Unlock()
	out = c.ok("status")
	for _, want := range []string{"alpha (id 3), proxy mode", "Beta (id 5)", "VPN (the settings': the next connect's)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("status has no %q:\n%s", want, out)
		}
	}
	told := func() (report statusReport) {
		t.Helper()
		if err := json.Unmarshal([]byte(c.ok("status", "--json")), &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	if report := told(); report.Connected == nil || report.Connected.ID != 3 || report.Profile == nil || report.Profile.ID != 5 || !report.Tells {
		t.Fatalf("status --json: %+v", report)
	}

	// the core stopped what ran and did not start: not connected, and status does not name a profile as connected
	d.startError = "start inbound/mixed[mixed-in]: listen tcp 127.0.0.1:2080: bind: address already in use"
	stderr = c.fails(exitError, "connect", "beta")
	if !strings.Contains(stderr, "address already in use; not connected\n") || !strings.Contains(stderr, "Now: not connected\n") {
		t.Fatalf("a failed start: %s", stderr)
	}
	if out = c.ok("status"); strings.Contains(out, "Connected through") || !strings.Contains(out, "error") || d.selected != 5 {
		t.Fatalf("status after a failed start, selected %d:\n%s", d.selected, out)
	}
	if report := told(); report.Connected != nil || !report.Tells || report.State != stateError {
		t.Fatalf("status --json after a failed start: %+v", report)
	}

	// a core that runs a config no profile of the caller's started
	d.mu.Lock()
	d.startError, d.phase, d.connected = "", daemon.ServiceStatus_STARTED, 0
	d.refusal = "no such outbound"
	d.mu.Unlock()
	if stderr = c.fails(exitError, "connect", "beta"); !strings.Contains(stderr, "Now: connected, but not through a profile of yours") {
		t.Fatalf("refused beside a config without a profile: %s", stderr)
	}
	if out = c.ok("status"); !strings.Contains(out, "not a profile of yours that the service knows") {
		t.Fatalf("status beside a config without a profile:\n%s", out)
	}

	// a daemon before it told: nikoctl says that it cannot know
	d.mu.Lock()
	d.old, d.connected = true, 3
	d.mu.Unlock()
	if stderr = c.fails(exitError, "connect", "beta"); !strings.Contains(stderr, "nikoctl: no such outbound\n") ||
		!strings.Contains(stderr, "Now: connected; this service does not tell through which profile") {
		t.Fatalf("an older daemon's refusal: %s", stderr)
	}
	if out = c.ok("status"); strings.Contains(out, "Connected through") || !strings.Contains(out, "Selected:") {
		t.Fatalf("an older daemon's status:\n%s", out)
	}
	if report := told(); report.Tells || report.Connected != nil {
		t.Fatalf("an older daemon's status --json: %+v", report)
	}
}

func TestStatusRussian(t *testing.T) {
	d := newFakeDaemon()
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t), "LANG", "ru_RU.UTF-8")
	out := c.ok("status")
	for _, want := range []string{"Состояние:", "отключено", "Режим:", "прокси", "Служба:", "режим разработки"} {
		if !strings.Contains(out, want) {
			t.Fatalf("status has no %q:\n%s", want, out)
		}
	}
}

func TestLog(t *testing.T) {
	d := newFakeDaemon()
	d.later = []string{"INFO outbound/vless[proxy]: connected"}
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	// the lines kept, without the terminal's colours; without -f nothing after them
	out := c.ok("log")
	if out != "INFO [1] inbound/mixed[mixed-in]: started\nWARN router: no rule-set\n" {
		t.Fatalf("log: %q", out)
	}
	// -f: the new lines too, until the stream ends
	out = c.ok("log", "-f")
	if !strings.HasSuffix(out, "WARN router: no rule-set\nINFO outbound/vless[proxy]: connected\n") {
		t.Fatalf("log -f: %q", out)
	}
}

// Through the service's socket the store is the caller's, as the daemon names it: listed, connected, the status with
// the selected profile, not said as development mode.
func TestSocketStore(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the service's socket is Linux's")
	}
	d := newFakeDaemon()
	path := filepath.Join(t.TempDir(), "daemon.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	d.serve(t, listener)
	c := newCLI(t, "NIKOD_SOCKET", path)
	if out := c.ok("list"); !strings.Contains(out, "alpha") || !strings.Contains(out, "beta") {
		t.Fatalf("list:\n%s", out)
	}
	c.ok("connect", "beta")
	out := c.ok("status")
	for _, want := range []string{"beta (id 4)", "nikod 1.69.0-test", path} {
		if !strings.Contains(out, want) {
			t.Fatalf("status has no %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"development mode", "slice 14"} {
		if strings.Contains(out, unwanted) {
			t.Fatalf("status says %q:\n%s", unwanted, out)
		}
	}
	var report statusReport
	if err = json.Unmarshal([]byte(c.ok("status", "--json")), &report); err != nil {
		t.Fatal(err)
	}
	if report.Service.Development || report.Service.StoreSchema == 0 || report.Profile == nil || report.Profile.Name != "beta" {
		t.Fatalf("status --json: %+v", report)
	}
}

// A caller the daemon does not name has no store (UNAUTHENTICATED): nikoctl says so, status says what it can.
func TestStoreRefused(t *testing.T) {
	d := newFakeDaemon()
	d.refused = true
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	for _, args := range [][]string{{"list"}, {"connect", "alpha"}, {"import", "socks://one.example:1080"}} {
		stderr := c.fails(exitError, args...)
		if !strings.Contains(stderr, "did not verify who calls") || strings.Contains(stderr, "slice 14") {
			t.Fatalf("nikoctl %s: %s", args[0], stderr)
		}
	}
	out := c.ok("status")
	for _, want := range []string{"none for this caller", "nikod 1.69.0-test"} {
		if !strings.Contains(out, want) {
			t.Fatalf("status has no %q:\n%s", want, out)
		}
	}
	// the proxy's port: the settings' are refused, a port given does without them
	c.proxy = newFakeDesktop("gsettings").proxy()
	if stderr := c.fails(exitError, "proxy", "on"); !strings.Contains(stderr, "--port") {
		t.Fatalf("proxy on: %s", stderr)
	}
}

func TestServiceUnreachable(t *testing.T) {
	c := newCLI(t)
	if runtime.GOOS != "windows" {
		stderr := c.fails(exitError, "status", "--socket", filepath.Join(t.TempDir(), "none.sock"))
		if !strings.Contains(stderr, "the service does not run: no socket") {
			t.Fatalf("no socket: %s", stderr)
		}
		// the default socket, missing: and a daemon of a test build before Niko's names at its socket, said as such
		defer func(socket string, earlier []string) { defaultSocket, earlierSockets = socket, earlier }(defaultSocket,
			earlierSockets)
		defaultSocket = filepath.Join(t.TempDir(), "niko.sock")
		earlierSockets = []string{filepath.Join(t.TempDir(), "sing-box-daemon.sock")}
		if stderr := c.fails(exitError, "status"); !strings.Contains(stderr, "no socket "+defaultSocket) ||
			!strings.Contains(stderr, "sudo nikod run -D /var/lib/niko") {
			t.Fatalf("no default socket: %s", stderr)
		}
		if err := os.WriteFile(earlierSockets[0], nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if stderr := c.fails(exitError, "status"); !strings.Contains(stderr, "before Niko's names may at "+
			earlierSockets[0]) || !strings.Contains(stderr, "--socket "+earlierSockets[0]) {
			t.Fatalf("an earlier daemon: %s", stderr)
		}
		// given, the socket is the user's word: no word of an earlier daemon
		if stderr := c.fails(exitError, "status", "--socket", defaultSocket); strings.Contains(stderr, "before Niko") {
			t.Fatalf("an earlier daemon for a socket given: %s", stderr)
		}
		// a socket nobody may open
		dir := t.TempDir()
		path := filepath.Join(dir, "daemon.sock")
		listener, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		if os.Geteuid() != 0 {
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
			if stderr := c.fails(exitError, "status", "--socket", path); !strings.Contains(stderr, "no permission") {
				t.Fatalf("no permission: %s", stderr)
			}
		}
	}
	// a port nothing listens on
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	if stderr := c.fails(exitError, "list", "--address", address); !strings.Contains(stderr,
		"the service does not run at "+address) {
		t.Fatalf("nothing listens: %s", stderr)
	}
	// an address of another machine, and both at once
	c.fails(exitUsage, "status", "--address", "192.0.2.1:9090")
	// localhost is 127.0.0.1, never a name for the resolver
	if stderr := c.fails(exitError, "status", "--address", "localhost:"+strings.Split(address, ":")[1]); !strings.Contains(
		stderr, "the service does not run at "+address) {
		t.Fatalf("localhost: %s", stderr)
	}
	c.fails(exitUsage, "status", "--address", "127.0.0.1:9090", "--socket", "/run/x.sock")
	c.fails(exitUsage, "nothing")
	c.fails(exitUsage)
	if out := c.ok("help"); !strings.Contains(out, "Usage: nikoctl") {
		t.Fatalf("help: %s", out)
	}
}

// A connect that fails takes the daemon's start (nikoservice's startTime, 90 s) and then the start that brings the
// profile that ran back (restoreTime, 2 minutes): the call's deadline covers both, or nikoctl printed "not connected"
// and the daemon connected the old profile after it.
func TestConnectDeadlineCoversRestore(t *testing.T) {
	d := newFakeDaemon()
	address := d.serveTCP(t)
	c := newCLI(t)
	c.ok("connect", "3", "--address", address)
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.connectBudgets) != 1 || d.connectBudgets[0] < 90*time.Second+2*time.Minute {
		t.Fatalf("the connect's deadline: %v", d.connectBudgets)
	}
}

// A node that paces this device's requests is busy, not failed: the service's line as it is, in Russian with what it
// means; gRPC's own RESOURCE_EXHAUSTED is not a node's.
func TestBusyNode(t *testing.T) {
	line := "the node is busy: its subscription is asked for again in about 60 s"
	app := func(lang string) *app {
		return newApp(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, func(name string) string {
			if name == "LANG" {
				return lang
			}
			return ""
		})
	}
	if err := app("C.UTF-8").callError(status.Error(codes.ResourceExhausted, line)); err.Error() != line {
		t.Fatalf("%v", err)
	}
	if err := app("ru_RU.UTF-8").callError(status.Error(codes.ResourceExhausted, line)); !strings.HasPrefix(err.Error(), "узел занят") ||
		!strings.HasSuffix(err.Error(), line) {
		t.Fatalf("%v", err)
	}
	own := "grpc: received message larger than max (5 vs. 4)"
	if err := app("ru_RU.UTF-8").callError(status.Error(codes.ResourceExhausted, own)); err.Error() != own {
		t.Fatalf("%v", err)
	}
}
