package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// fakeDesktop is a user's desktop settings for desktopProxy: gsettings and KDE's tools over maps, each command it
// ran in order.
type fakeDesktop struct {
	// tools are the commands on PATH
	tools map[string]bool
	// gnome: "schema key" to its GVariant text; kde: kioslaverc's [Proxy Settings], a key absent for none
	gnome map[string]string
	kde   map[string]string
	// memory: gsettings without a session (its memory backend)
	memory bool
	ran    []string
}

func newFakeDesktop(tools ...string) *fakeDesktop {
	f := &fakeDesktop{tools: map[string]bool{}, kde: map[string]string{}, gnome: map[string]string{
		"org.gnome.system.proxy mode":       "'auto'",
		"org.gnome.system.proxy.http host":  "'proxy.example'",
		"org.gnome.system.proxy.http port":  "3128",
		"org.gnome.system.proxy.https host": "''",
		"org.gnome.system.proxy.https port": "0",
	}}
	for _, tool := range tools {
		f.tools[tool] = true
	}
	return f
}

func (f *fakeDesktop) proxy() *desktopProxy {
	return &desktopProxy{
		lookPath: func(name string) (string, error) {
			if f.tools[name] {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		},
		run: func(name string, args ...string) (string, string, error) {
			f.ran = append(f.ran, name+" "+strings.Join(args, " "))
			if !f.tools[name] {
				return "", "", errors.New(name + ": not found")
			}
			switch {
			case name == "gsettings" && args[0] == "get":
				stderr := ""
				if f.memory {
					stderr = "GLib-GIO-Message: Using the 'memory' GSettings backend.  Your settings will not be saved"
				}
				return f.gnome[args[1]+" "+args[2]] + "\n", stderr, nil
			case name == "gsettings" && args[0] == "set":
				f.gnome[args[1]+" "+args[2]] = args[3]
				return "", "", nil
			case strings.HasPrefix(name, "kreadconfig"):
				return f.kde[args[5]] + "\n", "", nil
			case strings.HasPrefix(name, "kwriteconfig"):
				if args[6] == "--delete" {
					delete(f.kde, args[5])
				} else {
					f.kde[args[5]] = args[6]
				}
				return "", "", nil
			}
			return "", "", nil
		},
	}
}

// writes are the commands that changed something.
func (f *fakeDesktop) writes() []string {
	var out []string
	for _, command := range f.ran {
		if strings.HasPrefix(command, "gsettings set") || strings.HasPrefix(command, "kwriteconfig") {
			out = append(out, command)
		}
	}
	return out
}

func copyMap(m map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

func TestGNOMEProxy(t *testing.T) {
	f := newFakeDesktop("gsettings")
	before := copyMap(f.gnome)
	p := f.proxy()
	saved, err := p.Save()
	if err != nil || saved.KDE != nil || len(saved.GNOME) != 5 {
		t.Fatalf("save: %+v %v", saved, err)
	}
	planProxy(saved, "127.0.0.1", 2080)
	f.ran = nil
	if err = p.Set(saved); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"gsettings set org.gnome.system.proxy.http host '127.0.0.1'",
		"gsettings set org.gnome.system.proxy.http port 2080",
		"gsettings set org.gnome.system.proxy.https host '127.0.0.1'",
		"gsettings set org.gnome.system.proxy.https port 2080",
		"gsettings set org.gnome.system.proxy mode 'manual'",
	}
	if !reflect.DeepEqual(f.ran, want) {
		t.Fatalf("set:\n%s", strings.Join(f.ran, "\n"))
	}
	// back as it was: each value as gsettings printed it, the mode last
	f.ran = nil
	left, err := p.Restore(saved)
	if err != nil || len(left) != 0 {
		t.Fatalf("restore: %v %v", left, err)
	}
	if !reflect.DeepEqual(f.gnome, before) {
		t.Fatalf("restored %v, was %v", f.gnome, before)
	}
	if writes := f.writes(); writes[len(writes)-1] != "gsettings set org.gnome.system.proxy mode 'auto'" {
		t.Fatalf("the mode not last: %v", writes)
	}
}

// What the user changed after nikoctl's proxy went on stays: only what is still nikoctl's goes back.
func TestRestoreLeavesTheUsersChanges(t *testing.T) {
	f := newFakeDesktop("gsettings", "kreadconfig6", "kwriteconfig6")
	f.kde["ProxyType"] = "0"
	f.gnome["org.gnome.system.proxy mode"] = "'none'"
	p := f.proxy()
	saved, err := p.Save()
	if err != nil {
		t.Fatal(err)
	}
	planProxy(saved, "127.0.0.1", 2080)
	if err = p.Set(saved); err != nil {
		t.Fatal(err)
	}
	// the user's own choices since: automatic configuration, another HTTPS proxy, another KDE proxy
	f.gnome["org.gnome.system.proxy mode"] = "'auto'"
	f.gnome["org.gnome.system.proxy.https host"] = "'corp.example'"
	f.kde["httpProxy"] = "http://corp.example:8080"
	left, err := p.Restore(saved)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"GNOME org.gnome.system.proxy.https host", "GNOME org.gnome.system.proxy mode", "KDE httpProxy"}
	if !reflect.DeepEqual(left, want) {
		t.Fatalf("left %v", left)
	}
	if f.gnome["org.gnome.system.proxy mode"] != "'auto'" || f.gnome["org.gnome.system.proxy.https host"] != "'corp.example'" ||
		f.gnome["org.gnome.system.proxy.http host"] != "'proxy.example'" || f.kde["httpProxy"] != "http://corp.example:8080" ||
		f.kde["ProxyType"] != "0" {
		t.Fatalf("restored %v %v", f.gnome, f.kde)
	}
}

func TestKDEProxy(t *testing.T) {
	f := newFakeDesktop("kreadconfig6", "kwriteconfig6", "kreadconfig5", "kwriteconfig5", "dbus-send")
	f.kde["ProxyType"] = "0"
	f.kde["httpProxy"] = "http://proxy.example 3128"
	p := f.proxy()
	saved, err := p.Save()
	if err != nil || saved.GNOME != nil || saved.KDE == nil || saved.KDE.Plasma != 6 {
		t.Fatalf("save: %+v %v", saved, err)
	}
	planProxy(saved, "127.0.0.1", 2080)
	f.ran = nil
	if err = p.Set(saved); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"kwriteconfig6 --file kioslaverc --group Proxy Settings --key httpProxy http://127.0.0.1:2080",
		"kwriteconfig6 --file kioslaverc --group Proxy Settings --key httpsProxy http://127.0.0.1:2080",
		"kwriteconfig6 --file kioslaverc --group Proxy Settings --key ProxyType 1",
		"dbus-send --type=signal /KIO/Scheduler org.kde.KIO.Scheduler.reparseSlaveConfiguration string:",
	}
	if !reflect.DeepEqual(f.ran, want) {
		t.Fatalf("set:\n%s", strings.Join(f.ran, "\n"))
	}
	// back: the values there were, the one that was not there taken away
	if _, err = p.Restore(saved); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.kde, map[string]string{"ProxyType": "0", "httpProxy": "http://proxy.example 3128"}) {
		t.Fatalf("restored: %v", f.kde)
	}
	// Plasma 5's tools where 6's are not there
	saved, err = newFakeDesktop("kreadconfig5", "kwriteconfig5").proxy().Save()
	if err != nil || saved.KDE.Plasma != 5 {
		t.Fatalf("Plasma 5: %+v %v", saved, err)
	}
}

func TestNoDesktopProxy(t *testing.T) {
	// gsettings without a session forgets what is set: no desktop, as without any tool
	f := newFakeDesktop("gsettings")
	f.memory = true
	for _, p := range []*desktopProxy{f.proxy(), newFakeDesktop().proxy()} {
		_, err := p.Save()
		var none *noDesktopError
		if !errors.As(err, &none) {
			t.Fatalf("save: %v", err)
		}
	}
	// the command says how to set it for a shell's programs instead
	d := newFakeDaemon()
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	c.proxy = f.proxy()
	stderr := c.fails(exitError, "proxy", "on")
	if !strings.Contains(stderr, "no desktop proxy settings") ||
		!strings.Contains(stderr, "http_proxy=http://127.0.0.1:2080") ||
		!strings.Contains(stderr, "all_proxy=socks5h://127.0.0.1:2080") {
		t.Fatalf("proxy on: %s", stderr)
	}
	if saved, err := c.app().savedProxy(); err != nil || saved != nil {
		t.Fatalf("kept: %v %v", saved, err)
	}
}

func (c *cli) app() *app {
	return newApp(strings.NewReader(""), os.Stdout, os.Stderr, func(name string) string { return c.env[name] })
}

func (c *cli) proxyFile() string {
	dir, err := c.app().stateDir()
	if err != nil {
		c.t.Fatal(err)
	}
	return filepath.Join(dir, proxyFileName)
}

// proxy on keeps the user's settings before its first change and points them at the settings' mixed port; on again
// (another port) keeps the first ones; off, and disconnect, put them back and forget them.
func TestProxyCommand(t *testing.T) {
	f := newFakeDesktop("gsettings", "kreadconfig6", "kwriteconfig6")
	f.kde["ProxyType"] = "0"
	gnome, kde := copyMap(f.gnome), copyMap(f.kde)
	d := newFakeDaemon()
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	c.proxy = f.proxy()

	if out := c.ok("proxy", "off"); !strings.Contains(out, "not set by nikoctl") {
		t.Fatalf("off before on: %s", out)
	}
	code, out, stderr := c.run("proxy", "on")
	if code != exitOK || !strings.Contains(out, "System proxy on: 127.0.0.1:2080 (GNOME, KDE)") ||
		!strings.Contains(stderr, "not connected") {
		t.Fatalf("proxy on: %d\n%s%s", code, out, stderr)
	}
	if f.gnome["org.gnome.system.proxy mode"] != "'manual'" || f.kde["httpProxy"] != "http://127.0.0.1:2080" {
		t.Fatalf("set: %v %v", f.gnome, f.kde)
	}
	path := c.proxyFile()
	if info, err := os.Lstat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("the kept settings' file: %v %v", info, err)
	}
	if filepath.Dir(path) != filepath.Join(c.env["XDG_STATE_HOME"], "niko") {
		t.Fatalf("kept at %s", path)
	}
	if out := c.ok("status"); !strings.Contains(out, "on, 127.0.0.1:2080 (nikoctl's)") {
		t.Fatalf("status: %s", out)
	}
	var report statusReport
	if err := json.Unmarshal([]byte(c.ok("status", "--json")), &report); err != nil ||
		report.SystemProxy != (systemProxyReport{On: true, Server: "127.0.0.1:2080", Owner: "nikoctl"}) {
		t.Fatalf("status --json: %v %+v", err, report.SystemProxy)
	}
	// on again, at another port: the user's own settings stay the kept ones
	c.ok("proxy", "on", "--port", "3080")
	if f.gnome["org.gnome.system.proxy.http port"] != "3080" {
		t.Fatalf("the port: %v", f.gnome)
	}
	saved, err := c.app().savedProxy()
	if err != nil || saved.Server != "127.0.0.1:3080" || saved.GNOME[4].Value != "'auto'" || saved.GNOME[1].Wrote != "3080" {
		t.Fatalf("kept: %+v %v", saved, err)
	}
	if out := c.ok("proxy", "off"); !strings.Contains(out, "back as it was") {
		t.Fatalf("off: %s", out)
	}
	if !reflect.DeepEqual(f.gnome, gnome) || !reflect.DeepEqual(f.kde, kde) {
		t.Fatalf("restored %v %v, was %v %v", f.gnome, f.kde, gnome, kde)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the kept settings stay: %v", err)
	}
	// disconnect puts them back too: the core they led to is gone
	c.ok("connect")
	c.ok("proxy", "on")
	if out := c.ok("disconnect"); !strings.Contains(out, "Disconnected") || !strings.Contains(out, "back as it was") {
		t.Fatalf("disconnect: %s", out)
	}
	if !reflect.DeepEqual(f.gnome, gnome) {
		t.Fatalf("after disconnect %v, was %v", f.gnome, gnome)
	}
	c.fails(exitUsage, "proxy")
	c.fails(exitUsage, "proxy", "maybe")
}

// Settings at the local proxy already (the daemon's own, or the user's) are not kept as the user's: nikoctl would put
// the proxy back on a port nothing listens on once the core stops.
func TestProxyAlreadyAtTheLocalProxy(t *testing.T) {
	f := newFakeDesktop("gsettings")
	f.gnome = map[string]string{
		"org.gnome.system.proxy mode":       "'manual'",
		"org.gnome.system.proxy.http host":  "'127.0.0.1'",
		"org.gnome.system.proxy.http port":  "2080",
		"org.gnome.system.proxy.https host": "'127.0.0.1'",
		"org.gnome.system.proxy.https port": "2080",
	}
	d := newFakeDaemon()
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	c.proxy = f.proxy()
	if stderr := c.fails(exitError, "proxy", "on"); !strings.Contains(stderr, "points at 127.0.0.1:2080 already") {
		t.Fatalf("proxy on: %s", stderr)
	}
	if writes := f.writes(); len(writes) != 0 {
		t.Fatalf("written: %v", writes)
	}
	if _, err := os.Lstat(c.proxyFile()); !os.IsNotExist(err) {
		t.Fatalf("kept: %v", err)
	}
}

// Where the running core has the daemon's system proxy (boxdd's platform, the setting system_proxy), it is the
// daemon's to turn: nikoctl touches no desktop setting.
func TestDaemonProxy(t *testing.T) {
	f := newFakeDesktop("gsettings")
	d := newFakeDaemon()
	d.proxyAvailable, d.proxyEnabled = true, false
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	c.proxy = f.proxy()
	if out := c.ok("proxy", "on"); !strings.Contains(out, "System proxy on (the daemon's)") || !d.proxyEnabled ||
		!d.settings.SystemProxy {
		t.Fatalf("proxy on: %s, enabled %v, setting %v", out, d.proxyEnabled, d.settings.SystemProxy)
	}
	if out := c.ok("proxy", "off"); !strings.Contains(out, "System proxy off (the daemon's)") || d.proxyEnabled ||
		d.settings.SystemProxy {
		t.Fatalf("proxy off: %s", out)
	}
	if len(f.ran) != 0 {
		t.Fatalf("the desktop touched: %v", f.ran)
	}
	if _, err := os.Lstat(c.proxyFile()); !os.IsNotExist(err) {
		t.Fatalf("kept: %v", err)
	}
}

// The daemon's system proxy (the setting system_proxy, on Windows on by default) is the status's too: connect gives no
// hint to turn it on, status says it is on and the daemon's.
func TestStatusDaemonProxy(t *testing.T) {
	d := newFakeDaemon()
	d.proxyAvailable, d.proxyEnabled = true, true
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	c.proxy = newFakeDesktop("gsettings").proxy()
	code, out, stderr := c.run("connect", "--mode", "proxy")
	if code != exitOK || strings.Contains(stderr, "system proxy is off") {
		t.Fatalf("connect: %d\n%s%s", code, out, stderr)
	}
	if out := c.ok("status"); !strings.Contains(out, "on, 127.0.0.1:2080 (the daemon's)") {
		t.Fatalf("status: %s", out)
	}
	var report statusReport
	if err := json.Unmarshal([]byte(c.ok("status", "--json")), &report); err != nil ||
		report.SystemProxy != (systemProxyReport{On: true, Server: "127.0.0.1:2080", Owner: "daemon"}) {
		t.Fatalf("status --json: %v %+v", err, report.SystemProxy)
	}
	// with access from the LAN and no password the daemon's system proxy is a port of its own, which the settings do
	// not say: the status gives none rather than the local proxy's
	d.mu.Lock()
	d.settings.AllowAccess, d.settings.MixedPassword = true, ""
	d.mu.Unlock()
	if out := c.ok("status"); !strings.Contains(out, "(the daemon's)") || strings.Contains(out, "127.0.0.1:2080") {
		t.Fatalf("status with access from the LAN: %s", out)
	}
	d.mu.Lock()
	d.settings.AllowAccess = false
	d.mu.Unlock()
	// available but off, and nikoctl's none: off, and connect says how to turn it on
	d.mu.Lock()
	d.proxyEnabled = false
	d.mu.Unlock()
	if _, _, stderr := c.run("connect"); !strings.Contains(stderr, "system proxy is off") {
		t.Fatalf("connect: %s", stderr)
	}
	if err := json.Unmarshal([]byte(c.ok("status", "--json")), &report); err != nil || report.SystemProxy.On {
		t.Fatalf("status --json: %v %+v", err, report.SystemProxy)
	}
}

// nikoctl's own proxy on, then the daemon's over it with the same values (the window turned system_proxy on): proxy on
// puts nikoctl's back first and has the daemon write its own again (off, then on), so that the proxy stays on; proxy
// off has the daemon's go (its 'none') and still puts the user's own mode back.
func TestDaemonProxyOverNikoctls(t *testing.T) {
	f := newFakeDesktop("gsettings")
	original := copyMap(f.gnome)
	d := newFakeDaemon()
	// the daemon's platform as boxdd's LinuxSystemProxy: Enable writes the local proxy, Disable the mode 'none'
	d.platformProxy = func(enable bool) {
		if !enable {
			f.gnome["org.gnome.system.proxy mode"] = "'none'"
			return
		}
		for _, k := range []string{"http", "https"} {
			f.gnome["org.gnome.system.proxy."+k+" host"] = "'127.0.0.1'"
			f.gnome["org.gnome.system.proxy."+k+" port"] = "2080"
		}
		f.gnome["org.gnome.system.proxy mode"] = "'manual'"
	}
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	c.proxy = f.proxy()

	for _, last := range []string{"on", "off"} {
		// nikoctl's own first, the daemon's then over it, writing the same values
		d.mu.Lock()
		d.proxyAvailable, d.proxyEnabled, d.platformSet = false, false, false
		d.mu.Unlock()
		c.ok("proxy", "on")
		d.mu.Lock()
		d.proxyAvailable, d.proxyEnabled, d.platformSet = true, true, true
		d.mu.Unlock()
		if last == "on" {
			out := c.ok("proxy", "on")
			if !strings.Contains(out, "System proxy on (the daemon's)") || f.gnome["org.gnome.system.proxy mode"] != "'manual'" ||
				f.gnome["org.gnome.system.proxy.http port"] != "2080" || !d.proxyEnabled {
				t.Fatalf("proxy on over nikoctl's: %s, %v", out, f.gnome)
			}
			if _, err := os.Lstat(c.proxyFile()); !os.IsNotExist(err) {
				t.Fatalf("nikoctl's kept: %v", err)
			}
			// and off: the daemon's 'none'; nikoctl keeps nothing
			c.ok("proxy", "off")
			if f.gnome["org.gnome.system.proxy mode"] != "'none'" {
				t.Fatalf("proxy off: %v", f.gnome)
			}
			f.gnome = copyMap(original)
			continue
		}
		// off: the daemon's Disable writes 'none', which is no user's choice: the user's own mode comes back
		code, out, stderr := c.run("proxy", "off")
		if code != exitOK || !strings.Contains(out, "System proxy off (the daemon's)") ||
			!strings.Contains(out, "back as it was") || strings.Contains(stderr, "Changed since") {
			t.Fatalf("proxy off: %d\n%s%s", code, out, stderr)
		}
		if !reflect.DeepEqual(f.gnome, original) {
			t.Fatalf("restored %v, was %v", f.gnome, original)
		}
	}
}

// The kept file's values go to commands: what nikoctl never writes (another tool, another key) is refused, and so is
// a directory another user may write to, or a link.
func TestKeptFileChecked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("nikoctl keeps nothing on Windows")
	}
	f := newFakeDesktop("gsettings", "kreadconfig6", "kwriteconfig6")
	c := newCLI(t)
	c.proxy = f.proxy()
	path := c.proxyFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, kept := range []string{
		`{"server":"127.0.0.1:2080","kde":{"plasma":7,"values":[]}}`,
		`{"server":"127.0.0.1:2080","kde":{"plasma":6,"write":"sh","values":[{"key":"evil","value":"x","wrote":"y"},` +
			`{"key":"httpsProxy"},{"key":"ProxyType"}]}}`,
		`{"server":"127.0.0.1:2080","gnome":[{"schema":"org.evil","key":"mode","value":"x","wrote":"y"}]}`,
		// GNOME's keys with values they never have: a port out of range, a mode GNOME has not, an option
		gnomeKept("70000", "'auto'"),
		gnomeKept("2080", "'evil'"),
		gnomeKept("-1", "'auto'"),
		`{"server":"127.0.0.1:2080","kde":{"plasma":6,"values":[{"key":"httpProxy","value":"--help","wrote":"x"},` +
			`{"key":"httpsProxy"},{"key":"ProxyType"}]}}`,
	} {
		if err := os.WriteFile(path, []byte(kept), 0o600); err != nil {
			t.Fatal(err)
		}
		if stderr := c.fails(exitError, "proxy", "off"); !strings.Contains(stderr, "proxy.json") {
			t.Fatalf("%s: %s", kept, stderr)
		}
		if len(f.ran) != 0 {
			t.Fatalf("ran %v", f.ran)
		}
	}
	os.Remove(path)
	// a directory others may write to
	if err := os.Chmod(filepath.Dir(path), 0o777); err != nil {
		t.Fatal(err)
	}
	if stderr := c.fails(exitError, "proxy", "off"); !strings.Contains(stderr, "not a directory of yours") {
		t.Fatalf("group-writable: %s", stderr)
	}
	// a link
	os.Remove(filepath.Dir(path))
	if err := os.Symlink(t.TempDir(), filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	if stderr := c.fails(exitError, "proxy", "off"); !strings.Contains(stderr, "not a directory of yours") {
		t.Fatalf("a link: %s", stderr)
	}
	// a relative XDG_STATE_HOME is no base directory: HOME's
	home := t.TempDir()
	c.env["XDG_STATE_HOME"], c.env["HOME"] = "relative/state", home
	if dir, _ := c.app().stateDir(); dir != filepath.Join(home, ".local", "state", "niko") {
		t.Fatalf("state directory %s", dir)
	}
}

// gnomeKept is a kept file of GNOME's keys, its port and mode the values given.
func gnomeKept(port, mode string) string {
	return `{"server":"127.0.0.1:2080","gnome":[` +
		`{"schema":"org.gnome.system.proxy.http","key":"host","value":"''","wrote":"'127.0.0.1'"},` +
		`{"schema":"org.gnome.system.proxy.http","key":"port","value":"` + port + `","wrote":"2080"},` +
		`{"schema":"org.gnome.system.proxy.https","key":"host","value":"''","wrote":"'127.0.0.1'"},` +
		`{"schema":"org.gnome.system.proxy.https","key":"port","value":"0","wrote":"2080"},` +
		`{"schema":"org.gnome.system.proxy","key":"mode","value":"` + mode + `","wrote":"'manual'"}]}`
}

// As root nikoctl sees root's settings: disconnect leaves the user's proxy to the user, and says so.
func TestRootDisconnect(t *testing.T) {
	previous := runningAsRoot
	runningAsRoot = func() bool { return true }
	t.Cleanup(func() { runningAsRoot = previous })
	d := newFakeDaemon()
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t), "SUDO_USER", "alice")
	code, out, stderr := c.run("disconnect")
	if code != exitOK || !strings.Contains(out, "Disconnected") ||
		!strings.Contains(stderr, "run nikoctl proxy off as alice") {
		t.Fatalf("disconnect: %d\n%s%s", code, out, stderr)
	}
	if runtime.GOOS == "linux" {
		c.proxy = nil
		if stderr := c.fails(exitError, "proxy", "on"); !strings.Contains(stderr, "run nikoctl proxy as alice") {
			t.Fatalf("proxy as root: %s", stderr)
		}
	}
}
