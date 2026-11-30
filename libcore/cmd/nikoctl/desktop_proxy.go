package main

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

// desktopProxy is a Linux desktop's proxy settings of the user, as the core's own LinuxSystemProxy writes them
// (the fork's common/settings/proxy_linux.go): GNOME's through gsettings (org.gnome.system.proxy), KDE's through
// kwriteconfig6 or kwriteconfig5 (kioslaverc) and the signal that makes KIO read them again; each desktop whose
// settings are there. What they were is read first (gsettings get, kreadconfig), so that it can be put back exactly.
// Without either, noDesktopError, and nikoctl says how to set the proxy for programs started from a shell.
//
// The commands and the keys are this file's alone: what the kept file says only picks among them (validSaved).
type desktopProxy struct {
	// run runs a command as the user: its stdout and stderr; a test's own
	run func(name string, args ...string) (stdout, stderr string, err error)
	// lookPath finds a command (exec.LookPath); a test's own
	lookPath func(string) (string, error)
}

func newDesktopProxy() *desktopProxy {
	return &desktopProxy{run: runCommand, lookPath: exec.LookPath}
}

func runCommand(name string, args ...string) (string, string, error) {
	var stdout, stderr bytes.Buffer
	command := exec.Command(name, args...)
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	if err != nil {
		err = fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), stderr.String(), err
}

// gnomeKeys are what GNOME's proxy is: the HTTP and HTTPS proxies, then the mode, last, so that the proxy goes on
// (and back) once its servers are set.
var gnomeKeys = []struct{ schema, key string }{
	{"org.gnome.system.proxy.http", "host"},
	{"org.gnome.system.proxy.http", "port"},
	{"org.gnome.system.proxy.https", "host"},
	{"org.gnome.system.proxy.https", "port"},
	{"org.gnome.system.proxy", "mode"},
}

// kdeGroup and kdeKeys are KDE's: kioslaverc's proxies, then the type (1: manual), last.
const kdeGroup = "Proxy Settings"

var kdeKeys = []string{"httpProxy", "httpsProxy", "ProxyType"}

// kdeTools are KDE's tools to read and write its settings, Plasma 6's first.
var kdeTools = []struct {
	plasma      int
	read, write string
}{{6, "kreadconfig6", "kwriteconfig6"}, {5, "kreadconfig5", "kwriteconfig5"}}

// kdeTool is a Plasma's tools: "" for no such Plasma.
func kdeTool(plasma int) (read, write string) {
	for _, tools := range kdeTools {
		if tools.plasma == plasma {
			return tools.read, tools.write
		}
	}
	return "", ""
}

// validSaved: the kept file holds this file's keys, in their order, a Plasma whose tools it knows, and values these
// keys may have (no value a command could take for an option); anything else, which nikoctl never writes, is refused
// rather than given to a command.
func validSaved(saved *savedProxy) error {
	for _, v := range saved.GNOME {
		if !validGNOME(v.Key, v.Value) || !validGNOME(v.Key, v.Wrote) {
			return fmt.Errorf("not a value of GNOME's %s", v.Key)
		}
	}
	if saved.KDE != nil {
		for _, v := range saved.KDE.Values {
			if strings.HasPrefix(v.Value, "-") || strings.HasPrefix(v.Wrote, "-") ||
				strings.ContainsAny(v.Value+v.Wrote, "\x00\n") {
				return fmt.Errorf("not a value of KDE's %s", v.Key)
			}
		}
	}
	if saved.GNOME != nil {
		if len(saved.GNOME) != len(gnomeKeys) {
			return errors.New("not GNOME's proxy keys")
		}
		for i, k := range gnomeKeys {
			if saved.GNOME[i].Schema != k.schema || saved.GNOME[i].Key != k.key {
				return errors.New("not GNOME's proxy keys")
			}
		}
	}
	if saved.KDE != nil {
		if read, _ := kdeTool(saved.KDE.Plasma); read == "" {
			return fmt.Errorf("no Plasma %d", saved.KDE.Plasma)
		}
		if len(saved.KDE.Values) != len(kdeKeys) {
			return errors.New("not KDE's proxy keys")
		}
		for i, key := range kdeKeys {
			if saved.KDE.Values[i].Schema != "" || saved.KDE.Values[i].Key != key {
				return errors.New("not KDE's proxy keys")
			}
		}
	}
	return nil
}

// gnomeModes are the modes of org.gnome.system.proxy, as gsettings prints them.
var gnomeModes = []string{"'none'", "'manual'", "'auto'"}

// validGNOME: a value GNOME's key may have, as gsettings prints it: a port from 0 to 65535, a mode of gnomeModes, a
// host as a quoted string on one line.
func validGNOME(key, value string) bool {
	switch key {
	case "port":
		port, err := strconv.Atoi(value)
		return err == nil && port >= 0 && port <= 65535 && !strings.HasPrefix(value, "-")
	case "mode":
		return slices.Contains(gnomeModes, value)
	case "host":
		return len(value) >= 2 && strings.HasPrefix(value, "'") && strings.HasSuffix(value, "'") &&
			!strings.ContainsAny(value, "\x00\n")
	}
	return false
}

// ours: the value is still nikoctl's: what it wrote, or for the proxy's switch (GNOME's mode, KDE's ProxyType) the
// "none" the daemon's platform writes when its proxy goes off over nikoctl's (its Disable), which is no user's choice.
func ours(key, current, wrote string) bool {
	switch {
	case current == wrote:
		return true
	case key == "mode":
		return current == "'none'"
	case key == "ProxyType":
		return current == "0"
	}
	return false
}

// planProxy sets what nikoctl writes for the local proxy host:port, in the form the reading tools print it back:
// gsettings GVariant text, kioslaverc's plain values.
func planProxy(saved *savedProxy, host string, port int) {
	for i := range saved.GNOME {
		v := &saved.GNOME[i]
		switch v.Key {
		case "host":
			v.Wrote = "'" + host + "'"
		case "port":
			v.Wrote = strconv.Itoa(port)
		case "mode":
			v.Wrote = "'manual'"
		}
	}
	if saved.KDE != nil {
		for i := range saved.KDE.Values {
			v := &saved.KDE.Values[i]
			v.Wrote = fmt.Sprintf("http://%s:%d", host, port)
			if v.Key == "ProxyType" {
				v.Wrote = "1"
			}
		}
	}
}

// alreadyPlanned: a desktop whose settings are what nikoctl would write already (the daemon's proxy, or the user's
// own at the local proxy): its name, "" for none.
func alreadyPlanned(saved *savedProxy) string {
	same := func(values []savedValue) bool {
		for _, v := range values {
			if v.Value != v.Wrote {
				return false
			}
		}
		return len(values) > 0
	}
	if same(saved.GNOME) {
		return "GNOME"
	}
	if saved.KDE != nil && same(saved.KDE.Values) {
		return "KDE"
	}
	return ""
}

func (d *desktopProxy) Save() (*savedProxy, error) {
	saved := &savedProxy{}
	var problems []string
	if gnome, err := d.readGNOME(); err != nil {
		problems = append(problems, err.Error())
	} else {
		saved.GNOME = gnome
	}
	if kde, err := d.readKDE(); err != nil {
		problems = append(problems, err.Error())
	} else {
		saved.KDE = kde
	}
	if saved.GNOME == nil && saved.KDE == nil {
		return nil, &noDesktopError{problems}
	}
	return saved, nil
}

// noDesktopError: no desktop's proxy settings to change; programs started from a shell take the environment's.
type noDesktopError struct{ problems []string }

func (e *noDesktopError) Error() string {
	return "no desktop proxy settings to change: " + strings.Join(e.problems, "; ")
}

// gnomeGet is a GNOME value as gsettings prints it; an error where gsettings has no session to keep a change in (its
// memory backend, which forgets it).
func (d *desktopProxy) gnomeGet(schema, key string) (string, error) {
	value, stderr, err := d.run("gsettings", "get", schema, key)
	if err != nil {
		return "", fmt.Errorf("GNOME: %v", err)
	}
	if strings.Contains(stderr, "memory") {
		return "", fmt.Errorf("GNOME: gsettings has no session (its memory backend)")
	}
	return strings.TrimSpace(value), nil
}

// readGNOME reads GNOME's proxy: none where gsettings is not there, has no such schema, or has no session.
func (d *desktopProxy) readGNOME() ([]savedValue, error) {
	if _, err := d.lookPath("gsettings"); err != nil {
		return nil, fmt.Errorf("GNOME: no gsettings")
	}
	var values []savedValue
	for _, k := range gnomeKeys {
		value, err := d.gnomeGet(k.schema, k.key)
		if err != nil {
			return nil, err
		}
		values = append(values, savedValue{Schema: k.schema, Key: k.key, Value: value})
	}
	return values, nil
}

func (d *desktopProxy) kdeGet(read, key string) (string, error) {
	value, _, err := d.run(read, "--file", "kioslaverc", "--group", kdeGroup, "--key", key)
	if err != nil {
		return "", fmt.Errorf("KDE: %v", err)
	}
	return strings.TrimSpace(value), nil
}

// readKDE reads KDE's proxy: none where neither Plasma's tools are there.
func (d *desktopProxy) readKDE() (*savedKDE, error) {
	for _, tools := range kdeTools {
		if _, err := d.lookPath(tools.write); err != nil {
			continue
		}
		if _, err := d.lookPath(tools.read); err != nil {
			continue
		}
		kde := &savedKDE{Plasma: tools.plasma}
		for _, key := range kdeKeys {
			value, err := d.kdeGet(tools.read, key)
			if err != nil {
				return nil, err
			}
			kde.Values = append(kde.Values, savedValue{Key: key, Value: value})
		}
		return kde, nil
	}
	return nil, fmt.Errorf("KDE: no kwriteconfig6 or kwriteconfig5")
}

func (d *desktopProxy) Set(saved *savedProxy) error {
	if err := validSaved(saved); err != nil {
		return err
	}
	for i, v := range saved.GNOME {
		k := gnomeKeys[i]
		if _, _, err := d.run("gsettings", "set", k.schema, k.key, v.Wrote); err != nil {
			return err
		}
	}
	if saved.KDE != nil {
		_, write := kdeTool(saved.KDE.Plasma)
		for i, v := range saved.KDE.Values {
			if _, _, err := d.run(write, "--file", "kioslaverc", "--group", kdeGroup, "--key", kdeKeys[i],
				v.Wrote); err != nil {
				return err
			}
		}
		d.notifyKDE()
	}
	return nil
}

func (d *desktopProxy) Restore(saved *savedProxy) ([]string, error) {
	if err := validSaved(saved); err != nil {
		return nil, err
	}
	var left, failed []string
	for i, v := range saved.GNOME {
		k := gnomeKeys[i]
		current, err := d.gnomeGet(k.schema, k.key)
		if err != nil {
			failed = append(failed, err.Error())
			continue
		}
		// the user's change since nikoctl's stays
		if !ours(k.key, current, v.Wrote) {
			left = append(left, "GNOME "+k.schema+" "+k.key)
			continue
		}
		if _, _, err := d.run("gsettings", "set", k.schema, k.key, v.Value); err != nil {
			failed = append(failed, err.Error())
		}
	}
	if saved.KDE != nil {
		read, write := kdeTool(saved.KDE.Plasma)
		for i, v := range saved.KDE.Values {
			key := kdeKeys[i]
			current, err := d.kdeGet(read, key)
			if err != nil {
				failed = append(failed, err.Error())
				continue
			}
			if !ours(key, current, v.Wrote) {
				left = append(left, "KDE "+key)
				continue
			}
			args := []string{"--file", "kioslaverc", "--group", kdeGroup, "--key", key}
			// a value that was not there is taken away again (kreadconfig says "" for it)
			if v.Value == "" {
				args = append(args, "--delete")
			} else {
				args = append(args, v.Value)
			}
			if _, _, err := d.run(write, args...); err != nil {
				failed = append(failed, err.Error())
			}
		}
		d.notifyKDE()
	}
	if len(failed) > 0 {
		return left, fmt.Errorf("%s", strings.Join(failed, "; "))
	}
	return left, nil
}

// notifyKDE has KIO read its settings again; without a session bus the next program reads them anyway.
func (d *desktopProxy) notifyKDE() {
	_, _, _ = d.run("dbus-send", "--type=signal", "/KIO/Scheduler", "org.kde.KIO.Scheduler.reparseSlaveConfiguration",
		"string:")
}
