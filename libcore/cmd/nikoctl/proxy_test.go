package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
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
	f.ran = nil
	if err = p.Set(saved, "127.0.0.1", 2080); err != nil {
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
	if err = p.Restore(saved); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.gnome, before) {
		t.Fatalf("restored %v, was %v", f.gnome, before)
	}
	if last := f.ran[len(f.ran)-1]; last != "gsettings set org.gnome.system.proxy mode 'auto'" {
		t.Fatalf("the mode not last: %s", last)
	}
}

func TestKDEProxy(t *testing.T) {
	f := newFakeDesktop("kreadconfig6", "kwriteconfig6", "kreadconfig5", "kwriteconfig5", "dbus-send")
	f.kde["ProxyType"] = "0"
	f.kde["httpProxy"] = "http://proxy.example 3128"
	p := f.proxy()
	saved, err := p.Save()
	if err != nil || saved.GNOME != nil || saved.KDE == nil || saved.KDE.Write != "kwriteconfig6" {
		t.Fatalf("save: %+v %v", saved, err)
	}
	f.ran = nil
	if err = p.Set(saved, "127.0.0.1", 2080); err != nil {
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
	if err = p.Restore(saved); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.kde, map[string]string{"ProxyType": "0", "httpProxy": "http://proxy.example 3128"}) {
		t.Fatalf("restored: %v", f.kde)
	}
	// Plasma 5's tools where 6's are not there
	saved, err = newFakeDesktop("kreadconfig5", "kwriteconfig5").proxy().Save()
	if err != nil || saved.KDE.Read != "kreadconfig5" || saved.KDE.Write != "kwriteconfig5" {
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
	path, _ := c.app().proxyFile()
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 && os.PathSeparator == '/' {
		t.Fatalf("the kept settings' file: %v %v", info, err)
	}
	if filepath.Dir(path) != filepath.Join(c.env["XDG_STATE_HOME"], "niko") {
		t.Fatalf("kept at %s", path)
	}
	if out := c.ok("status"); !strings.Contains(out, "on, 127.0.0.1:2080") {
		t.Fatalf("status: %s", out)
	}
	// on again, at another port: the user's own settings stay the kept ones
	c.ok("proxy", "on", "--port", "3080")
	if f.gnome["org.gnome.system.proxy.http port"] != "3080" {
		t.Fatalf("the port: %v", f.gnome)
	}
	saved, err := c.app().savedProxy()
	if err != nil || saved.Server != "127.0.0.1:3080" || saved.GNOME[4].Value != "'auto'" {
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
