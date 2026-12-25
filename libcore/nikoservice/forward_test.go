package nikoservice

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"libcore/nikoconf"
	"libcore/nikofmt"
	"libcore/nikopb"

	"github.com/miekg/dns"
	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/experimental/boxdd"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/option"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The setting forwards through the service: kept as given, refused where a line is no forward, and where a listener
// and the local proxy would share a port, whichever of the two settings changes.
func TestForwardSettings(t *testing.T) {
	client := serve(t, storeServer(t.TempDir()))
	ctx := context.Background()
	set := func(settings *nikopb.Settings, fields ...string) (*nikopb.Settings, error) {
		return client.UpdateSettings(ctx, &nikopb.SettingsUpdate{Settings: settings, Fields: fields})
	}
	lines := "udp:5353=192.0.2.53:53\ntcp:2222=host.example:22"
	got, err := set(&nikopb.Settings{Forwards: lines}, "forwards")
	if err != nil || got.Forwards != lines {
		t.Fatalf("%v %v", got, err)
	}
	for name, c := range map[string]struct {
		settings *nikopb.Settings
		fields   []string
		why      string
	}{
		"no forward":             {&nikopb.Settings{Forwards: "udp:5353"}, []string{"forwards"}, "forwards: line 1"},
		"another address":        {&nikopb.Settings{Forwards: "udp:0.0.0.0:5353=192.0.2.53:53"}, []string{"forwards"}, "127.0.0.1 and ::1 alone"},
		"this computer":          {&nikopb.Settings{Forwards: "tcp:2222=localhost:2080"}, []string{"forwards"}, "forwards: line 1: target \"localhost\": this computer itself"},
		"a port twice":           {&nikopb.Settings{Forwards: lines + "\nboth:5353=192.0.2.1:53"}, []string{"forwards"}, "already forwarded"},
		"the local proxy's port": {&nikopb.Settings{Forwards: "tcp:2080=192.0.2.53:53"}, []string{"forwards"}, "port 2080 is the local proxy's"},
		"the port to a forward's": {&nikopb.Settings{MixedPort: 5353}, []string{"mixed_port"},
			"udp:5353=192.0.2.53:53: port 5353 is the local proxy's"},
		"both, onto each other": {&nikopb.Settings{MixedPort: 2081, Forwards: "tcp:2081=192.0.2.53:53"},
			[]string{"mixed_port", "forwards"}, "port 2081 is the local proxy's"},
	} {
		if _, err = set(c.settings, c.fields...); code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// both changed, apart: the forward takes the port the local proxy leaves
	got, err = set(&nikopb.Settings{MixedPort: 2081, Forwards: "tcp:2080=192.0.2.53:53"}, "mixed_port", "forwards")
	if err != nil || got.MixedPort != 2081 || got.Forwards != "tcp:2080=192.0.2.53:53" {
		t.Fatalf("%v %v", got, err)
	}
	if got, err = set(&nikopb.Settings{}, "forwards"); err != nil || got.Forwards != "" {
		t.Fatalf("none: %v %v", got, err)
	}

	// a TCP forward nothing keeps to its owner (not Linux) is every local user's, and beside a password of the local
	// proxy's it has to say so, whichever is set second; where the core keeps it to its owner both are set, and the
	// word is not
	const tcp, udp = "tcp:2222=host.example:22", "udp:5353=192.0.2.53:53"
	const anyUser = " can be used by any program of any user of this computer"
	owned := forwardsOwned
	t.Cleanup(func() { forwardsOwned = owned })
	forwardsOwned = func(*users, context.Context) bool { return false }
	if _, err = set(&nikopb.Settings{MixedPassword: "aaaa1111"}, "mixed_password"); err != nil {
		t.Fatal(err)
	}
	if _, err = set(&nikopb.Settings{Forwards: tcp}, "forwards"); code(err) != codes.InvalidArgument ||
		!strings.Contains(err.Error(), "forwards: "+tcp+": a TCP forward on this system"+anyUser+", and the local proxy has a password") {
		t.Fatalf("a TCP forward beside a password: %v", err)
	}
	if got, err = set(&nikopb.Settings{Forwards: tcp + " any-local-user"}, "forwards"); err != nil || got.Forwards != tcp+" any-local-user" {
		t.Fatalf("a TCP forward that says so, beside a password: %v %v", got, err)
	}
	if _, err = set(&nikopb.Settings{Forwards: tcp}, "forwards", "mixed_password"); err != nil {
		t.Fatalf("a TCP forward, the password gone: %v", err)
	}
	if _, err = set(&nikopb.Settings{MixedPassword: "aaaa1111"}, "mixed_password"); code(err) != codes.InvalidArgument ||
		!strings.Contains(err.Error(), tcp+": a TCP forward on this system"+anyUser) {
		t.Fatalf("a password beside a TCP forward: %v", err)
	}
	// another setting is not the forwards' to refuse
	if _, err = set(&nikopb.Settings{LogLevel: 3}, "log_level"); err != nil {
		t.Fatal(err)
	}
	forwardsOwned = func(*users, context.Context) bool { return true }
	if got, err = set(&nikopb.Settings{MixedPassword: "aaaa1111"}, "mixed_password"); err != nil || got.Forwards != tcp {
		t.Fatalf("a password beside a TCP forward kept to its owner: %v %v", got, err)
	}
	if _, err = set(&nikopb.Settings{Forwards: tcp + " any-local-user"}, "forwards"); code(err) != codes.InvalidArgument ||
		!strings.Contains(err.Error(), "any-local-user is not for a TCP forward here: it is its owner's alone") {
		t.Fatalf("the word on a TCP forward kept to its owner: %v", err)
	}

	// a UDP forward is every local user's wherever it is, and beside a password it has to say so, whichever is set
	// second
	for _, lines := range []string{udp, tcp + "\n" + udp, "both:5354=192.0.2.53:53"} {
		if _, err = set(&nikopb.Settings{Forwards: lines}, "forwards"); code(err) != codes.InvalidArgument ||
			!strings.Contains(err.Error(), "a UDP forward"+anyUser+", and the local proxy has a password") ||
			!strings.Contains(err.Error(), "--any-local-user") {
			t.Fatalf("%q beside a password: %v", lines, err)
		}
	}
	said := tcp + "\n" + udp + " any-local-user\nboth:5354=192.0.2.53:53 any-local-user"
	if got, err = set(&nikopb.Settings{Forwards: said}, "forwards"); err != nil || got.Forwards != said {
		t.Fatalf("UDP forwards that say so, beside a password: %v %v", got, err)
	}
	if got, err = set(&nikopb.Settings{Forwards: udp}, "forwards", "mixed_password"); err != nil || got.Forwards != udp {
		t.Fatalf("a UDP forward, the password gone: %v %v", got, err)
	}
	if _, err = set(&nikopb.Settings{MixedPassword: "aaaa1111"}, "mixed_password"); code(err) != codes.InvalidArgument ||
		!strings.Contains(err.Error(), udp+": a UDP forward can be used by any program of any user of this computer") {
		t.Fatalf("a password beside a UDP forward: %v", err)
	}
	if _, err = set(&nikopb.Settings{}, "forwards", "mixed_password"); err != nil {
		t.Fatal(err)
	}
	if got, err = client.GetSettings(ctx, &nikopb.Empty{}); err != nil || got.Forwards != "" || got.MixedPort != 2081 {
		t.Fatalf("read again: %v %v", got, err)
	}
}

// The forwards and the password are checked beside each other where they are written, under the store's lock: of two
// changes at once, a TCP forward nothing keeps to its owner and a password of the local proxy's, one is refused,
// whichever comes second, and never are both set.
func TestForwardSettingsAtOnce(t *testing.T) {
	owned := forwardsOwned
	t.Cleanup(func() { forwardsOwned = owned })
	forwardsOwned = func(*users, context.Context) bool { return false }
	client := serve(t, storeServer(t.TempDir()))
	ctx := context.Background()
	set := func(settings *nikopb.Settings, fields ...string) error {
		_, err := client.UpdateSettings(ctx, &nikopb.SettingsUpdate{Settings: settings, Fields: fields})
		return err
	}
	for round := 0; round < 60; round++ {
		if err := set(&nikopb.Settings{}, "forwards", "mixed_password"); err != nil {
			t.Fatal(err)
		}
		var wait sync.WaitGroup
		var errs [2]error
		wait.Add(2)
		go func() {
			defer wait.Done()
			errs[0] = set(&nikopb.Settings{Forwards: "tcp:2222=host.example:22"}, "forwards")
		}()
		go func() {
			defer wait.Done()
			errs[1] = set(&nikopb.Settings{MixedPassword: "aaaa1111"}, "mixed_password")
		}()
		wait.Wait()
		got, err := client.GetSettings(ctx, &nikopb.Empty{})
		if err != nil {
			t.Fatal(err)
		}
		if (errs[0] == nil) == (errs[1] == nil) || (got.Forwards != "") == (got.MixedPassword != "") {
			t.Fatalf("round %d: the forward %v, the password %v; set: %q, a password %v", round, errs[0], errs[1],
				got.Forwards, got.MixedPassword != "")
		}
		if failed := errors.Join(errs[0], errs[1]); code(failed) != codes.InvalidArgument {
			t.Fatalf("round %d: %v", round, failed)
		}
	}
}

// A daemon that serves other users than its own: a system service that verifies who calls, root's daemon. There a UDP
// forward, which those users can all use, is not set without its any-local-user; nor is a TCP forward where the
// daemon cannot keep it to the caller (the system service of Windows: its caller is no uid). In the user's own daemon
// they are.
func TestForwardSharedDaemon(t *testing.T) {
	for _, c := range []struct {
		system, caller string
		euid           int
		shared         bool
	}{
		{"linux", "local", 1000, false},
		{"linux", "1000", 1000, false},
		{"linux", "1001", 1000, true},
		{"linux", "local", 0, true},
		{"linux", "0", 0, true},
		{"linux", "1000", 0, true},
		{"linux", "", 1000, true},
		{"darwin", "501", 501, false},
		{"windows", "local", -1, false},
		{"windows", "S-1-5-21-1-2-3-1001", -1, true},
	} {
		if got := sharedDaemon(c.system, c.caller, c.euid); got != c.shared {
			t.Errorf("%s, the caller %q, the daemon's user %d: %v", c.system, c.caller, c.euid, got)
		}
	}
	// the service: its callers are another user's here, then the daemon's own
	root := t.TempDir()
	another := newUsers(root, daemonHome(root), verifiedCaller(func(context.Context) (boxdd.Caller, error) {
		return boxdd.Caller{UserID: "S-1-5-21-1-2-3-1001"}, nil
	}), nil)
	client := serve(t, &server{users: another})
	ctx := context.Background()
	const udp = "udp:5353=192.0.2.53:53"
	_, err := client.UpdateSettings(ctx, &nikopb.SettingsUpdate{Settings: &nikopb.Settings{Forwards: udp}, Fields: []string{"forwards"}})
	if code(err) != codes.InvalidArgument ||
		!strings.Contains(err.Error(), udp+": a UDP forward can be used by any program of any user of this computer, and this daemon serves every user of the computer") {
		t.Fatalf("a UDP forward in a shared daemon: %v", err)
	}
	// the caller is a Windows user: no TCP forward is theirs alone, and one that does not say it is everyone's is
	// not set
	const tcp = "tcp:2222=host.example:22"
	_, err = client.UpdateSettings(ctx, &nikopb.SettingsUpdate{Settings: &nikopb.Settings{Forwards: tcp}, Fields: []string{"forwards"}})
	if code(err) != codes.InvalidArgument ||
		!strings.Contains(err.Error(), tcp+": a TCP forward on this system can be used by any program of any user of this computer, and this daemon serves every user of the computer: add it with --any-local-user") {
		t.Fatalf("a TCP forward in a shared daemon that cannot keep it to its owner: %v", err)
	}
	for _, lines := range []string{udp + " any-local-user", tcp + " any-local-user", "both:5354=192.0.2.53:53 any-local-user"} {
		got, err := client.UpdateSettings(ctx, &nikopb.SettingsUpdate{Settings: &nikopb.Settings{Forwards: lines}, Fields: []string{"forwards"}})
		if err != nil || got.Forwards != lines {
			t.Fatalf("%q in a shared daemon: %v %v", lines, got, err)
		}
	}
	// root's daemon on Linux, the caller a uid: the TCP forward is that user's alone, with no word, and with the
	// word it is refused
	if runtime.GOOS == "linux" {
		linux := serve(t, &server{users: newUsers(root, daemonHome(root), verifiedCaller(func(context.Context) (boxdd.Caller, error) {
			return boxdd.Caller{UserID: strconv.Itoa(os.Getuid() + 1)}, nil
		}), nil)})
		if got, err := linux.UpdateSettings(ctx, &nikopb.SettingsUpdate{Settings: &nikopb.Settings{Forwards: tcp}, Fields: []string{"forwards"}}); err != nil ||
			got.Forwards != tcp {
			t.Fatalf("a TCP forward of a user of a shared daemon: %v %v", got, err)
		}
		_, err = linux.UpdateSettings(ctx, &nikopb.SettingsUpdate{Settings: &nikopb.Settings{Forwards: tcp + " any-local-user"}, Fields: []string{"forwards"}})
		if code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "it is its owner's alone") {
			t.Fatalf("the word on a TCP forward of a user of a shared daemon: %v", err)
		}
	}
	own := serve(t, storeServer(t.TempDir()))
	if os.Geteuid() == 0 {
		return
	}
	if got, err := own.UpdateSettings(ctx, &nikopb.SettingsUpdate{Settings: &nikopb.Settings{Forwards: udp}, Fields: []string{"forwards"}}); err != nil ||
		got.Forwards != udp {
		t.Fatalf("a UDP forward in the user's own daemon: %v %v", got, err)
	}
}

// freePorts are ports of 127.0.0.1 free for TCP and UDP now.
func freePorts(t *testing.T, count int) []int {
	t.Helper()
	var ports []int
	for len(ports) < count {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := listener.Addr().(*net.TCPAddr).Port
		packets, err := net.ListenPacket("udp", fmt.Sprintf("127.0.0.1:%d", port))
		listener.Close()
		if err != nil {
			continue
		}
		// the system may give a port again as soon as it is let go
		if slices.Contains(ports, port) {
			packets.Close()
			continue
		}
		packets.Close()
		ports = append(ports, port)
	}
	return ports
}

// onFreePorts starts what start starts on count ports of 127.0.0.1 that were free a moment ago, and again on others
// where a listener found its port taken meanwhile: the system may give it to an outgoing connection of this very
// process.
func onFreePorts(t *testing.T, count int, start func(ports []int) error) []int {
	t.Helper()
	for attempt := 0; ; attempt++ {
		ports := freePorts(t, count)
		err := start(ports)
		if err == nil {
			return ports
		}
		if attempt == 4 || !strings.Contains(err.Error(), "address already in use") &&
			!strings.Contains(err.Error(), "Only one usage of each socket address") {
			t.Fatal(err)
		}
	}
}

// forwardBox is a core of the config, stopped with the test.
func forwardBox(t *testing.T, config []byte) (context.Context, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(include.Context(context.Background()))
	var options option.Options
	if err := options.UnmarshalJSONContext(ctx, config); err != nil {
		cancel()
		return nil, err
	}
	instance, err := box.New(box.Options{Context: ctx, Options: options})
	if err == nil {
		if err = instance.Start(); err != nil {
			instance.Close()
		}
	}
	if err != nil {
		cancel()
		return nil, err
	}
	t.Cleanup(func() { instance.Close(); cancel() })
	return ctx, nil
}

// forwardUser is the user the forwards of a test's core are kept to, where the core keeps them to one: this
// process's, whose sockets the test's are.
func forwardUser() *int {
	if !nikoconf.ForwardsOwned(connectPlatform()) {
		return nil
	}
	uid := os.Getuid()
	return &uid
}

// forwardCore is a core with the config a computer's Connect builds of a profile's link in proxy mode, with the
// forwards, for the owner (nil: none known).
func forwardCore(t *testing.T, link string, mixed int, forwards string, owner *int) (context.Context, error) {
	t.Helper()
	bean, err := nikofmt.ParseLink(link, nikofmt.DefaultSettings)
	if err != nil {
		t.Fatal(err)
	}
	settings := nikoconf.DesktopSettings()
	settings.MixedPort, settings.Forwards, settings.LogLevel = mixed, forwards, 1
	// the test's servers have certificates of their own making
	settings.GlobalAllowInsecure = true
	off := false
	settings.SystemProxy = &off
	result, err := nikoconf.Build(nikoconf.Input{Profile: 1, Profiles: []nikoconf.Profile{{ID: 1, Group: 1, Order: 1, Bean: bean}},
		Groups: []nikoconf.Group{{ID: 1, FrontProxy: -1, LandingProxy: -1}}, Settings: settings,
		Platform: connectPlatform(), OwnerUID: owner, NoLoopback6: noLoopback6(settings)})
	if err != nil {
		t.Fatal(err)
	}
	// the core's cache file (cache.db in the daemon's working directory) in the test's own
	var config map[string]any
	if err = json.Unmarshal(result.Config, &config); err != nil {
		t.Fatal(err)
	}
	if cache, _ := config["experimental"].(map[string]any)["cache_file"].(map[string]any); cache != nil {
		cache["path"] = filepath.Join(t.TempDir(), "cache.db")
	}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	return forwardBox(t, data)
}

func forwardSocks(port int) string { return fmt.Sprintf("socks5://127.0.0.1:%d#socks", port) }

// forwardPair is a profile's server (SOCKS, whose route sends 192.0.2.53 to the echo) and a core built for the owner
// with a TCP and UDP forward to 192.0.2.53:9: the forward's port.
func forwardPair(t *testing.T, echo *echoes, owner *int) (context.Context, int) {
	t.Helper()
	var core context.Context
	ports := onFreePorts(t, 3, func(ports []int) error {
		_, err := forwardBox(t, []byte(fmt.Sprintf(`{"log": {"level": "error"},
			"inbounds": [{"type": "socks", "tag": "socks-in", "listen": "127.0.0.1", "listen_port": %d}],
			"outbounds": [{"type": "direct", "tag": "direct"}],
			"route": {"rules": [{"ip_cidr": ["192.0.2.53/32"], "action": "route", "outbound": "direct",
				"override_address": "127.0.0.1", "override_port": %d}], "final": "direct"}}`, ports[0], echo.port)))
		if err != nil {
			return err
		}
		core, err = forwardCore(t, forwardSocks(ports[0]), ports[1], fmt.Sprintf("both:%d=192.0.2.53:9", ports[2]), owner)
		return err
	})
	return core, ports[2]
}

// A forward holds its port on both addresses of the loopback, 127.0.0.1 and ::1: what connects to localhost by
// either reaches the forward, and nobody else can stand on the other. Where the computer has no ::1 (the daemon asks
// before it builds) the core starts all the same, on 127.0.0.1 alone.
func TestForwardLoopbacks(t *testing.T) {
	payload := []byte("by either address of the loopback")
	exchange := func(network, address string) ([]byte, error) {
		conn, err := net.DialTimeout(network, address, 3*time.Second)
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err = conn.Write(payload); err != nil {
			return nil, err
		}
		back := make([]byte, len(payload))
		_, err = io.ReadFull(conn, back)
		return back, err
	}
	probe := loopback6
	t.Cleanup(func() { loopback6 = probe })
	if !probe() {
		t.Log("no ::1 here: 127.0.0.1 alone")
	} else {
		echo := startEchoes(t)
		_, port := forwardPair(t, echo, forwardUser())
		for _, network := range []string{"tcp", "udp"} {
			for _, host := range []string{"127.0.0.1", "[::1]"} {
				if back, err := exchange(network, fmt.Sprintf("%s:%d", host, port)); err != nil || !bytes.Equal(back, payload) {
					t.Errorf("%s by %s: %q %v", network, host, back, err)
				}
			}
		}
		if datagrams, connections := echo.seen(); datagrams != 2 || connections != 2 {
			t.Errorf("the echo saw %d datagrams and %d connections", datagrams, connections)
		}
	}
	// a computer without ::1, as the daemon finds it: nothing of the config listens there, and the core starts
	loopback6 = func() bool { return false }
	if settings := nikoconf.DesktopSettings(); noLoopback6(settings) {
		t.Fatal("asked without a forward to build")
	}
	echo := startEchoes(t)
	_, port := forwardPair(t, echo, forwardUser())
	for _, network := range []string{"tcp", "udp"} {
		if back, err := exchange(network, fmt.Sprintf("127.0.0.1:%d", port)); err != nil || !bytes.Equal(back, payload) {
			t.Errorf("no ::1, %s by 127.0.0.1: %q %v", network, back, err)
		}
	}
	if probe() {
		if conn, err := net.DialTimeout("tcp", fmt.Sprintf("[::1]:%d", port), 3*time.Second); err == nil {
			conn.Close()
			t.Errorf("no ::1, and the forward listens on it")
		}
	}
}

// A forward's port that another program holds fails the core's start, and the connect with it; the error says which
// port of which forward, on which address, where the core's names an inbound's tag and a system call.
func TestForwardTaken(t *testing.T) {
	hold := func(network, host string, port int) (io.Closer, error) {
		if network == "udp" {
			return net.ListenPacket("udp", fmt.Sprintf("%s:%d", host, port))
		}
		return net.Listen("tcp", fmt.Sprintf("%s:%d", host, port))
	}
	hosts := []string{"127.0.0.1"}
	if loopback6() {
		hosts = append(hosts, "[::1]")
	}
	for _, network := range []string{"tcp", "udp"} {
		for _, host := range hosts {
			ports := freePorts(t, 3)
			forwards := fmt.Sprintf("tcp:%d=192.0.2.53:9\nboth:%d=192.0.2.53:9 any-local-user", ports[1], ports[2])
			held, err := hold(network, host, ports[2])
			if err != nil {
				t.Fatal(err)
			}
			_, err = forwardCore(t, forwardSocks(ports[0]), 0, forwards, forwardUser())
			held.Close()
			if err == nil {
				t.Fatalf("%s %s: the core started on a port that was held", network, host)
			}
			taken := forwardTaken(err, forwards)
			want := fmt.Sprintf("port %d of the forward both:%d=192.0.2.53:9 any-local-user is taken by another program (%s:%d, %s): not connected; "+
				"free the port, or remove the forward (nikoctl forward remove both:%d)", ports[2], ports[2], host, ports[2],
				strings.ToUpper(network), ports[2])
			if code(taken) != codes.FailedPrecondition || !strings.Contains(taken.Error(), want) {
				t.Errorf("%s %s: %v, of the core's %v", network, host, taken, err)
			}
		}
	}
	const forwards = "tcp:2222=host.example:22\nudp:2222=192.0.2.53:53"
	for text, want := range map[string]string{
		// Windows' words
		"start inbound/direct[forward-udp-2222]: listen udp 127.0.0.1:2222: bind: Only one usage of each socket address (protocol/network address/port) is normally permitted.": "port 2222 of the forward udp:2222=192.0.2.53:53 is taken by another program (127.0.0.1:2222, UDP)",
		"start inbound/direct[forward-tcp6-2222]: listen tcp [::1]:2222: bind: address already in use":                                                                          "port 2222 of the forward tcp:2222=host.example:22 is taken by another program ([::1]:2222, TCP)",
		// not a forward's, not a port that is held, not a forward of the settings: the core's own words
		"start inbound/mixed[mixed-in]: listen tcp 127.0.0.1:2080: bind: address already in use":            "",
		"start inbound/direct[forward-tcp-2222]: listen tcp 127.0.0.1:2222: bind: permission denied":        "",
		"start inbound/direct[forward-tcp-2223]: listen tcp 127.0.0.1:2223: bind: address already in use":   "",
		"start inbound/direct[forward-tcp-22220]: listen tcp 127.0.0.1:22220: bind: address already in use": "",
	} {
		core := errors.New(text)
		taken := forwardTaken(core, forwards)
		if want == "" && taken != core || want != "" && !strings.Contains(taken.Error(), want) {
			t.Errorf("%q: %v", text, taken)
		}
	}
	if forwardTaken(nil, forwards) != nil {
		t.Error("an error of none")
	}
	// the connect: the daemon's failure to start on the port is the answer in these words, with its code where it
	// has one
	s := storeServer(t.TempDir())
	s.start = func(context.Context, string, *boxdd.SystemProxy, func() error) error {
		return status.Error(codes.Internal, "start inbound/direct[forward-tcp-2222]: listen tcp 127.0.0.1:2222: bind: address already in use")
	}
	client := serve(t, s)
	ctx := context.Background()
	if ids := runImport(t, client, socksLink, 0).Ids; len(ids) != 1 {
		t.Fatalf("imported %v", ids)
	}
	if _, err := client.UpdateSettings(ctx, &nikopb.SettingsUpdate{Settings: &nikopb.Settings{Forwards: "tcp:2222=host.example:22"}, Fields: []string{"forwards"}}); err != nil {
		t.Fatal(err)
	}
	_, err := client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: 1})
	if code(err) != codes.Internal || !strings.Contains(err.Error(), "port 2222 of the forward tcp:2222=host.example:22 is taken by another program (127.0.0.1:2222, TCP): not connected") {
		t.Fatalf("the connect: %v", err)
	}
}

// The route tester on a core built with forwards: a connection and a datagram to a DNS server's port that come in by
// a forward's inbound are not hijacked and go to the profile's outbound, where the local proxy's are the core's DNS's
// (hijack-dns).
func TestForwardNotHijacked(t *testing.T) {
	var core context.Context
	ports := onFreePorts(t, 4, func(ports []int) (err error) {
		core, err = forwardCore(t, forwardSocks(ports[0]), ports[1], fmt.Sprintf(
			"udp:%d=192.0.2.53:53\ntcp:%d=192.0.2.53:53\nboth:%d=dns.example:53", ports[2], ports[2], ports[3]), nil)
		return err
	})
	s := &server{core: func() (context.Context, func()) { return core, func() {} }}
	ask := func(network, host, inbound string) *nikopb.RouteTestResult {
		t.Helper()
		answer, err := s.RouteTest(context.Background(), &nikopb.RouteTestRequest{Network: network, Host: host, Port: 53,
			Inbound: inbound})
		if err != nil {
			t.Fatalf("%s %s by %s: %v", network, host, inbound, err)
		}
		return answer
	}
	for _, c := range []struct{ network, host, inbound string }{
		{"udp", "192.0.2.53", fmt.Sprintf("forward-udp-%d", ports[2])},
		{"tcp", "192.0.2.53", fmt.Sprintf("forward-tcp-%d", ports[2])},
		{"udp", "dns.example", fmt.Sprintf("forward-udp-%d", ports[3])},
		{"tcp", "dns.example", fmt.Sprintf("forward-tcp-%d", ports[3])},
	} {
		r := ask(c.network, c.host, c.inbound)
		if r.Action == "hijack-dns" || r.Outbound != "proxy" || r.Error != "" {
			t.Errorf("%s to %s:53 by %s: %+v", c.network, c.host, c.inbound, r)
		}
		for _, step := range r.Steps {
			if step.Action == "hijack-dns" || strings.HasPrefix(step.Action, "sniff") {
				t.Errorf("%s to %s:53 by %s: took the step %+v", c.network, c.host, c.inbound, step)
			}
		}
		// the same by the local proxy: the core's DNS answers it
		if r = ask(c.network, c.host, "mixed-in"); r.Action != "hijack-dns" {
			t.Errorf("%s to %s:53 by the local proxy: %+v", c.network, c.host, r)
		}
	}
	// a forward's connection that would go to this computer itself (no target is written so; a name can resolve so)
	// is rejected by the forwards' own rule
	for _, host := range []string{"127.0.0.1", "127.9.9.9", "::1", "0.0.0.0", "::ffff:127.0.0.1"} {
		for _, network := range []string{"tcp", "udp"} {
			if r := ask(network, host, fmt.Sprintf("forward-%s-%d", network, ports[3])); r.Action != "reject" {
				t.Errorf("%s to %s by a forward: %+v", network, host, r)
			}
		}
	}
}

// echoes are a TCP and a UDP echo on one port of 127.0.0.1, counting what came.
type echoes struct {
	port int
	mu   sync.Mutex
	udp  int
	tcp  int
}

func startEchoes(t *testing.T) *echoes {
	t.Helper()
	var (
		e        = &echoes{}
		listener net.Listener
		packets  net.PacketConn
	)
	for attempt := 0; packets == nil; attempt++ {
		var err error
		if listener, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			t.Fatal(err)
		}
		e.port = listener.Addr().(*net.TCPAddr).Port
		if packets, err = net.ListenPacket("udp", fmt.Sprintf("127.0.0.1:%d", e.port)); err != nil {
			listener.Close()
			if attempt == 4 {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(func() { packets.Close(); listener.Close() })
	go func() {
		buffer := make([]byte, 1<<16)
		for {
			n, from, err := packets.ReadFrom(buffer)
			if err != nil {
				return
			}
			e.mu.Lock()
			e.udp++
			e.mu.Unlock()
			packets.WriteTo(buffer[:n], from)
		}
	}()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			e.mu.Lock()
			e.tcp++
			e.mu.Unlock()
			go func() { defer conn.Close(); io.Copy(conn, conn) }()
		}
	}()
	return e
}

func (e *echoes) seen() (udp, tcp int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.udp, e.tcp
}

// Forwards carry: a datagram and a connection to a DNS server's address and port, sent to a forward's listener, come
// out of the profile's server (a SOCKS server here, whose route sends that address to an echo), and the answer comes
// back; the core's own DNS, which would answer a DNS query hijacked, does not. UDP datagrams around and above 1500
// bytes pass a forward whole, up to what the inbound reads at once (16 KiB less the core's headroom): what a
// profile's protocol does to them further is its own (docs/design/desktop-stage3.md).
func TestForwardCarries(t *testing.T) {
	echo := startEchoes(t)
	// the profile's server: SOCKS, and 192.0.2.53 from it is the echo
	ports := onFreePorts(t, 4, func(ports []int) error {
		_, err := forwardBox(t, []byte(fmt.Sprintf(`{"log": {"level": "error"},
			"inbounds": [{"type": "socks", "tag": "socks-in", "listen": "127.0.0.1", "listen_port": %d}],
			"outbounds": [{"type": "direct", "tag": "direct"}],
			"route": {"rules": [{"ip_cidr": ["192.0.2.53/32"], "action": "route", "outbound": "direct",
				"override_address": "127.0.0.1", "override_port": %d}], "final": "direct"}}`, ports[0], echo.port)))
		if err != nil {
			return err
		}
		_, err = forwardCore(t, forwardSocks(ports[0]), ports[1], fmt.Sprintf("both:%d=192.0.2.53:53\nudp:%d=192.0.2.53:9",
			ports[2], ports[3]), forwardUser())
		return err
	})

	// a DNS query over UDP to the forward: the echo gives the query back as it is (a DNS server of the core's would
	// answer it, with the response bit)
	query := new(dns.Msg)
	query.SetQuestion("forwarded.example.", dns.TypeA)
	packed, err := query.Pack()
	if err != nil {
		t.Fatal(err)
	}
	exchange := func(port int, payload []byte, wait time.Duration) ([]byte, error) {
		conn, err := net.Dial("udp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		if _, err = conn.Write(payload); err != nil {
			return nil, err
		}
		conn.SetReadDeadline(time.Now().Add(wait))
		buffer := make([]byte, 1<<16)
		n, err := conn.Read(buffer)
		return buffer[:n], err
	}
	answer, err := exchange(ports[2], packed, 10*time.Second)
	if err != nil || !bytes.Equal(answer, packed) {
		t.Fatalf("a DNS query by the UDP forward: %x %v", answer, err)
	}
	if udp, _ := echo.seen(); udp != 1 {
		t.Fatalf("the echo saw %d datagrams", udp)
	}
	// and over TCP: the same port, the forward's other network
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", ports[2]))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	framed := append([]byte{byte(len(packed) >> 8), byte(len(packed))}, packed...)
	if _, err = conn.Write(framed); err != nil {
		t.Fatal(err)
	}
	back := make([]byte, len(framed))
	if _, err = io.ReadFull(conn, back); err != nil || !bytes.Equal(back, framed) {
		t.Fatalf("a DNS query by the TCP forward: %x %v", back, err)
	}
	if _, tcp := echo.seen(); tcp != 1 {
		t.Fatalf("the echo saw %d connections", tcp)
	}

	// datagrams by their size. Over what the inbound reads at once (the core's 16 KiB packet buffer, for every UDP
	// inbound of its) a datagram is cut to that or lost: said in the log here, the core's to change
	largest := 0
	for _, size := range []int{1, 512, 1200, 1472, 1473, 1500, 2000, 4096, 9000, 12000, 16000, 16122, 16123, 16384, 20000, 65000} {
		payload := make([]byte, size)
		rand.Read(payload)
		wait := 5 * time.Second
		if size > 16000 {
			wait = time.Second
		}
		answer, err = exchange(ports[3], payload, wait)
		switch {
		case err == nil && bytes.Equal(answer, payload):
			largest = size
		case size <= 16000:
			t.Errorf("%d bytes: %d came back, %v", size, len(answer), err)
		default:
			t.Logf("%d bytes: %d came back, %v", size, len(answer), err)
		}
	}
	t.Logf("the largest datagram a forward carried whole: %d bytes", largest)
}
