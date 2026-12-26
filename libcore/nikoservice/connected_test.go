package nikoservice

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"libcore/nikoconf"
	"libcore/nikopb"

	"github.com/sagernet/sing-box/experimental/boxdd"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// fakeBoxdd starts configs as the daemon does (boxdd's startServiceFor and the core's StartOrReloadService): another
// user than its owner refused before anything, then what it refuses itself before the core; the core stops what it
// runs before it takes the new config, and a config that started is kept in the caller's directory (config.json).
type fakeBoxdd struct {
	mu      sync.Mutex
	home    func(string) string
	owner   string
	running string
	// refuse: the daemon's own refusal before the core; bad: the core's failure for a config
	refuse error
	bad    func(config string) error
	starts int
	// steps is Host.Lifecycle's count
	steps atomic.Uint64
	// stopping is a stop of the user's that had the lifecycle lock before the next start
	stopping func()
	// failed is what takes that lock right after a start that failed
	failed func()
}

func (f *fakeBoxdd) start(ctx context.Context, config string, _ *boxdd.SystemProxy, guard func() error) error {
	md, _ := metadata.FromIncomingContext(ctx)
	who := md.Get("test-transport-user")[0]
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.owner != "" && f.owner != who {
		return status.Error(codes.PermissionDenied, "the service is owned by another user")
	}
	if f.refuse != nil {
		return f.refuse
	}
	if f.stopping != nil {
		f.stopping()
		f.stopping = nil
	}
	if guard != nil {
		if err := guard(); err != nil {
			return err
		}
	}
	f.steps.Add(1)
	f.owner = who
	f.starts++
	f.running = ""
	if f.bad != nil {
		if err := f.bad(config); err != nil {
			if f.failed != nil {
				f.failed()
			}
			return err
		}
	}
	f.running = config
	if err := os.MkdirAll(f.home(who), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(f.home(who), keptConfigFile), []byte(config), 0o600)
}

// stop is ManagedService.StopService.
func (f *fakeBoxdd) stop(string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running = ""
	f.steps.Add(1)
}

func (f *fakeBoxdd) lifecycle() uint64 { return f.steps.Load() }

// started: the daemon started a config NikoService did not build (DesktopService.StartService).
func (f *fakeBoxdd) started(t *testing.T, who, config string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.owner, f.running = who, config
	if err := os.WriteFile(filepath.Join(f.home(who), keptConfigFile), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeBoxdd) runs() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.running
}

func (f *fakeBoxdd) set(refuse error, bad func(string) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refuse, f.bad = refuse, bad
}

// connectedServer is NikoService of a daemon like boxdd on root.
func connectedServer(t *testing.T, root string) (*server, *fakeBoxdd, nikopb.NikoServiceClient) {
	t.Helper()
	host := &userHost{home: daemonHome(root)}
	f := &fakeBoxdd{home: host.home}
	s := storeServer(root)
	s.users = newUsers(root, host.home, verifiedCaller(host.Caller), nil)
	s.start, s.daemonSteps = f.start, f.lifecycle
	s.daemonOwner = func() string {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.owner
	}
	s.core = func() (context.Context, func()) {
		if f.runs() == "" {
			return nil, nil
		}
		return context.Background(), func() {}
	}
	return s, f, serve(t, s)
}

// What runs after a Connect that failed, row by row of the table in docs/design/desktop-stage3.md ("Что работает
// после неудачного Connect"): the error's last words, the core, Info.connection, the selection and the config the
// daemon kept for its next start.
func TestConnectFailures(t *testing.T) {
	root := t.TempDir()
	_, f, client := connectedServer(t, root)
	as := func(who string) context.Context {
		return metadata.AppendToOutgoingContext(context.Background(), "test-transport-user", who)
	}
	alice, bob := as("1000"), as("1001")
	stream, err := client.Import(alice, &nikopb.ImportRequest{Input: &nikopb.ImportInput{
		Text: "socks5://192.0.2.1:1080#A\nsocks5://192.0.2.2:1080#B\n" + pluginLink}})
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for p, err := stream.Recv(); err == nil; p, err = stream.Recv() {
		ids = p.Ids
	}
	if len(ids) != 3 {
		t.Fatalf("imported %v", ids)
	}
	a, b, plugin := ids[0], ids[1], ids[2]
	connect := func(ctx context.Context, id int64, mode *nikopb.ConnectRequest_Mode) error {
		_, err := client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: id, Mode: mode})
		return err
	}
	now := func(ctx context.Context) *nikopb.Connection {
		t.Helper()
		info, err := client.GetInfo(ctx, &nikopb.GetInfoRequest{})
		if err != nil || info.Connection == nil {
			t.Fatalf("Info.connection: %v %v", info, err)
		}
		return info.Connection
	}
	kept := func() string {
		data, _ := os.ReadFile(filepath.Join(daemonHome(root)("1000"), keptConfigFile))
		return string(data)
	}
	runsA := func() bool { return strings.Contains(f.runs(), "192.0.2.1") && f.runs() == kept() }
	ofB := func(config string) error {
		if strings.Contains(config, "192.0.2.2") {
			return errors.New("start inbound/mixed[mixed-in]: listen tcp 127.0.0.1:2080: bind: address already in use")
		}
		return nil
	}
	is := func(c *nikopb.Connection, running bool, id int64, name, mode string) bool {
		return c.Running == running && c.ProfileId == id && c.Name == name && c.Mode == mode
	}

	// nothing runs, nothing started: the error says so
	if c := now(alice); !is(c, false, 0, "", "") {
		t.Fatalf("before any Connect: %v", c)
	}
	if err = connect(alice, 0, nil); code(err) != codes.FailedPrecondition || !strings.HasSuffix(err.Error(), "no profile is selected; not connected") {
		t.Fatalf("none selected: %v", err)
	}
	f.set(nil, ofB)
	if err = connect(alice, b, nil); code(err) != codes.Unknown || !strings.HasSuffix(err.Error(), "address already in use; not connected") || f.runs() != "" {
		t.Fatalf("the core's failure with nothing before: %v", err)
	}
	f.set(nil, nil)

	// A connected and selected
	if _, err = client.Select(alice, &nikopb.ProfileId{Id: a}); err != nil {
		t.Fatal(err)
	}
	if err = connect(alice, 0, nil); err != nil || !runsA() {
		t.Fatalf("A: %v", err)
	}
	if c := now(alice); !is(c, true, a, "A", "proxy") {
		t.Fatalf("A connected: %v", c)
	}
	// another user sees that the core runs, not what: its Connect is refused and changes nothing
	if c := now(bob); !is(c, true, 0, "", "") {
		t.Fatalf("another user's view: %v", c)
	}
	if err = connect(bob, 0, nil); code(err) != codes.FailedPrecondition || !strings.HasSuffix(err.Error(), "; not connected: the service's core is another user's") {
		t.Fatalf("another user's Connect, none selected: %v", err)
	}

	// with a profile of its own, the daemon's own refusal (row 2): the owner's core is not touched
	if stream, err = client.Import(bob, &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: "socks5://192.0.2.9:1080#Bob's"}}); err != nil {
		t.Fatal(err)
	}
	var bobs []int64
	for p, err := stream.Recv(); err == nil; p, err = stream.Recv() {
		bobs = p.Ids
	}
	if len(bobs) != 1 {
		t.Fatalf("another user's import: %v", bobs)
	}
	if err = connect(bob, bobs[0], nil); code(err) != codes.PermissionDenied ||
		!strings.HasSuffix(err.Error(), "the service is owned by another user; not connected: the service's core is another user's") || !runsA() {
		t.Fatalf("another user's Connect: %v", err)
	}
	if c := now(alice); !is(c, true, a, "A", "proxy") {
		t.Fatalf("the owner's after another user's Connect: %v", c)
	}

	// row 1: refused by NikoService before the daemon is asked; row 2: by the daemon before the core. The core is
	// not touched: A still runs, and the daemon's next start would start A
	starts, running := f.starts, f.runs()
	for name, refused := range map[string]struct {
		err  func() error
		code codes.Code
	}{
		"no such profile":    {func() error { return connect(alice, 99, nil) }, codes.NotFound},
		"no such mode":       {func() error { return connect(alice, b, nikopb.ConnectRequest_Mode(7).Enum()) }, codes.InvalidArgument},
		"a plugin's profile": {func() error { return connect(alice, plugin, nil) }, codes.Unimplemented},
		"the daemon's refusal": {func() error {
			f.set(status.Error(codes.FailedPrecondition, "a system proxy beside a TUN that sets its own"), nil)
			defer f.set(nil, nil)
			return connect(alice, b, nil)
		}, codes.FailedPrecondition},
	} {
		err := refused.err()
		if code(err) != refused.code || !strings.HasSuffix(err.Error(), "; still connected through A (id 1)") {
			t.Errorf("%s: %v", name, err)
		}
		if f.starts != starts || f.runs() != running || !runsA() {
			t.Errorf("%s: the core was touched", name)
		}
		if c := now(alice); !is(c, true, a, "A", "proxy") {
			t.Errorf("%s: %v", name, c)
		}
	}
	if selected, _ := client.GetSelected(alice, &nikopb.Empty{}); selected.Id != a {
		t.Fatalf("the selection after refused Connects: %v", selected)
	}

	// row 3: the core stopped A for B's config and did not start it: A again, said so
	f.set(nil, ofB)
	starts = f.starts
	err = connect(alice, b, nil)
	if code(err) != codes.Unknown || !strings.Contains(err.Error(), "address already in use") ||
		!strings.HasSuffix(err.Error(), "; connected again through A (id 1)") {
		t.Fatalf("the core's failure: %v", err)
	}
	if f.starts != starts+2 || !runsA() {
		t.Fatalf("after the core's failure: %d starts, A runs %v", f.starts-starts, runsA())
	}
	if c := now(alice); !is(c, true, a, "A", "proxy") {
		t.Fatalf("A again: %v", c)
	}
	// in the mode it ran in, whatever the mode asked for the other
	if err = connect(alice, a, nikopb.ConnectRequest_VPN.Enum()); err != nil || !strings.Contains(f.runs(), `"tun"`) {
		t.Fatalf("A in VPN mode: %v", err)
	}
	if err = connect(alice, b, nikopb.ConnectRequest_PROXY.Enum()); !strings.HasSuffix(err.Error(), "; connected again through A (id 1)") ||
		!strings.Contains(f.runs(), `"tun"`) {
		t.Fatalf("A again in its mode: %v", err)
	}
	if c := now(alice); !is(c, true, a, "A", "vpn") {
		t.Fatalf("A in VPN mode again: %v", c)
	}

	// row 4: and where A does not start again either: not connected, nothing for the daemon's next start to run
	f.set(nil, func(string) error { return errors.New("open tun: operation not permitted") })
	err = connect(alice, b, nil)
	if !strings.Contains(err.Error(), "operation not permitted; not connected: A (id 1) was stopped and did not start again (open tun: operation not permitted)") ||
		f.runs() != "" {
		t.Fatalf("A does not start again: %v", err)
	}
	if c := now(alice); !is(c, false, 0, "", "") {
		t.Fatalf("not connected: %v", c)
	}
	if err = connect(alice, b, nil); !strings.HasSuffix(err.Error(), "operation not permitted; not connected") {
		t.Fatalf("a failure with nothing running: %v", err)
	}

	// row 5: the same profile in the same mode did not start with what was changed: the config it ran with again
	f.set(nil, nil)
	if err = connect(alice, a, nil); err != nil {
		t.Fatal(err)
	}
	was := f.runs()
	port := func(n int32) {
		t.Helper()
		if _, err := client.UpdateSettings(alice, &nikopb.SettingsUpdate{Settings: &nikopb.Settings{MixedPort: n}, Fields: []string{"mixed_port"}}); err != nil {
			t.Fatal(err)
		}
	}
	port(2099)
	f.set(nil, func(config string) error {
		if strings.Contains(config, "2099") {
			return errors.New("address already in use")
		}
		return nil
	})
	starts = f.starts
	if err = connect(alice, 0, nil); code(err) != codes.Unknown ||
		!strings.HasSuffix(err.Error(), "address already in use; connected again through A (id 1), with the settings it ran with before") ||
		f.starts != starts+2 || f.runs() != was || kept() != was {
		t.Fatalf("the same profile with a setting it does not start with: %v, %d starts", err, f.starts-starts)
	}
	if c := now(alice); !is(c, true, a, "A", "proxy") {
		t.Fatalf("A as it ran: %v", c)
	}
	port(2080)
	f.set(nil, func(string) error { return errors.New("the core's error") })
	starts = f.starts
	if err = connect(alice, 0, nil); !strings.HasSuffix(err.Error(), "the core's error; not connected: A (id 1) was stopped and did not start again (the core's error)") || f.starts != starts+2 {
		t.Fatalf("the same profile again: %v, %d starts", err, f.starts-starts)
	}

	// row 6: a config started without a profile (the window's own): refused before the core, it runs on; stopped by
	// the core, there is no profile to bring back
	f.set(nil, ofB)
	if err = connect(alice, a, nil); err != nil {
		t.Fatal(err)
	}
	f.started(t, "1000", `{"a config of the window's": true}`)
	if c := now(alice); !is(c, true, 0, "", "") {
		t.Fatalf("a config without a profile: %v", c)
	}
	if err = connect(alice, 99, nil); !strings.HasSuffix(err.Error(), "; still connected, by a config started without a profile") {
		t.Fatalf("refused beside a config without a profile: %v", err)
	}
	starts = f.starts
	if err = connect(alice, b, nil); !strings.HasSuffix(err.Error(), "; not connected: what the core ran was stopped") || f.starts != starts+1 {
		t.Fatalf("the core's failure after a config without a profile: %v", err)
	}

	// a Connect that succeeds: the profile, as it was named then, whatever became of it and of the selection
	f.set(nil, nil)
	if err = connect(alice, b, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = client.DeleteProfiles(alice, &nikopb.ProfileIds{Ids: []int64{b}}); err != nil {
		t.Fatal(err)
	}
	if c := now(alice); !is(c, true, b, "B", "proxy") {
		t.Fatalf("B connected and deleted: %v", c)
	}
	if selected, _ := client.GetSelected(alice, &nikopb.Empty{}); selected.Id != a {
		t.Fatalf("the selection: %v", selected)
	}
	// a long name is cut in the error
	long := strings.Repeat("я", 200)
	if p, err := client.GetProfile(alice, &nikopb.ProfileId{Id: a}); err != nil {
		t.Fatal(err)
	} else if _, err = client.SaveProfile(alice, &nikopb.Profile{Id: a, Type: p.Type, BeanJson: strings.Replace(p.BeanJson, `"name":"A"`, `"name":"`+long+`"`, 1)}); err != nil {
		t.Fatal(err)
	}
	if err = connect(alice, a, nil); err != nil {
		t.Fatal(err)
	}
	if err = connect(alice, 99, nil); !strings.HasSuffix(err.Error(), "; still connected through "+strings.Repeat("я", 64)+"… (id 1)") {
		t.Fatalf("a long name: %v", err)
	}

	// the daemon started anew: it starts the config it kept by itself, and NikoService still says whose it is
	running = f.runs()
	_, restarted, again := connectedServer(t, root)
	if c, err := again.GetInfo(alice, &nikopb.GetInfoRequest{}); err != nil || !is(c.Connection, false, 0, "", "") {
		t.Fatalf("a daemon started anew, before its core: %v %v", c, err)
	}
	restarted.started(t, "1000", running)
	if c, err := again.GetInfo(alice, &nikopb.GetInfoRequest{}); err != nil || !is(c.Connection, true, a, long, "proxy") {
		t.Fatalf("a daemon started anew: %v %v", c, err)
	}
	if c, err := again.GetInfo(bob, &nikopb.GetInfoRequest{}); err != nil || !is(c.Connection, true, 0, "", "") {
		t.Fatalf("a daemon started anew, another user: %v %v", c, err)
	}
}

// A Disconnect that waited for the daemon's lifecycle lock through a failing Connect gets it first, and the
// reconnect of the profile that ran comes after: the stop wins, nothing is started again (the finding: TUN and the
// system proxy back against an explicit stop).
func TestConnectStopDuringFailedStart(t *testing.T) {
	root := t.TempDir()
	s, f, client := connectedServer(t, root)
	alice := metadata.AppendToOutgoingContext(context.Background(), "test-transport-user", "1000")
	stream, err := client.Import(alice, &nikopb.ImportRequest{Input: &nikopb.ImportInput{
		Text: "socks5://192.0.2.1:1080#A\nsocks5://192.0.2.2:1080#B"}})
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for p, err := stream.Recv(); err == nil; p, err = stream.Recv() {
		ids = p.Ids
	}
	if len(ids) != 2 {
		t.Fatalf("imported %v", ids)
	}
	a, b := ids[0], ids[1]
	if err = func() error { _, err := client.Connect(alice, &nikopb.ConnectRequest{ProfileId: a}); return err }(); err != nil {
		t.Fatal(err)
	}
	f.set(nil, func(config string) error {
		if strings.Contains(config, "192.0.2.2") {
			return errors.New("start inbound/mixed[mixed-in]: listen tcp 127.0.0.1:2080: bind: address already in use")
		}
		return nil
	})
	// the config of each Connect is built with the computer's resolvers: the second build is the reconnect's, and the
	// stop (which was waiting for the lock) runs while it is built
	builds, stopMeanwhile := 0, true
	s.resolvers = func() []string {
		builds++
		if builds == 2 && stopMeanwhile {
			f.stop("1000")
		}
		return nil
	}
	starts := f.starts
	_, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: b})
	if err == nil || !strings.Contains(err.Error(), "address already in use") ||
		!strings.Contains(err.Error(), "not connected: A (id 1) was stopped and did not start again (the service was stopped meanwhile)") {
		t.Fatalf("a stop during the failed start: %v", err)
	}
	if f.starts != starts+1 || f.runs() != "" {
		t.Fatalf("the reconnect started against the stop: %d starts, runs %q", f.starts-starts, f.runs())
	}

	// no stop: the profile that ran is brought back as before
	if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: a}); err != nil {
		t.Fatal(err)
	}
	builds, stopMeanwhile, starts = 0, false, f.starts
	_, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: b})
	if err == nil || !strings.HasSuffix(err.Error(), "; connected again through A (id 1)") || f.starts != starts+2 {
		t.Fatalf("no stop: %v, %d starts", err, f.starts-starts)
	}
}

// Info.connection says the core runs and whose it is only with the core STARTED: not while it comes up or goes down.
func TestConnectionOnlyStarted(t *testing.T) {
	root := t.TempDir()
	s, _, client := connectedServer(t, root)
	alice := metadata.AppendToOutgoingContext(context.Background(), "test-transport-user", "1000")
	stream, err := client.Import(alice, &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: "socks5://192.0.2.1:1080#A"}})
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	for p, err := stream.Recv(); err == nil; p, err = stream.Recv() {
		id = p.Ids[0]
	}
	if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: id}); err != nil {
		t.Fatal(err)
	}
	started := false
	s.coreStarted = func() bool { return started }
	info, err := client.GetInfo(alice, &nikopb.GetInfoRequest{})
	if err != nil || info.Connection == nil || info.Connection.Running || info.Connection.ProfileId != 0 || info.Connection.Name != "" {
		t.Fatalf("the core not STARTED: %v %v", info, err)
	}
	started = true
	info, err = client.GetInfo(alice, &nikopb.GetInfoRequest{})
	if err != nil || !info.Connection.Running || info.Connection.Name != "A" || info.Connection.HonestOff != nil {
		t.Fatalf("the core STARTED: %v %v", info, err)
	}
	// honest connect, on with a node that does not say it: the config that runs has it off, and why
	if _, err = client.UpdateSettings(alice, &nikopb.SettingsUpdate{Settings: &nikopb.Settings{HonestConnect: true},
		Fields: []string{"honest_connect"}}); err != nil {
		t.Fatal(err)
	}
	if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: id}); err != nil {
		t.Fatal(err)
	}
	info, err = client.GetInfo(alice, &nikopb.GetInfoRequest{})
	if err != nil || info.Connection.HonestOff == nil || *info.Connection.HonestOff != string(nikoconf.HonestNode) {
		t.Fatalf("honest connect: %v %v", info, err)
	}
}
