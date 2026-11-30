package main

import (
	"bytes"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// desktopProxy is a Linux desktop's proxy settings of the user, as the core's own LinuxSystemProxy writes them
// (the fork's common/settings/proxy_linux.go): GNOME's through gsettings (org.gnome.system.proxy), KDE's through
// kwriteconfig6 or kwriteconfig5 (kioslaverc) and the signal that makes KIO read them again; each desktop whose
// settings are there. What they were is read first (gsettings get, kreadconfig), so that it can be put back exactly.
// Without either, an error that says how to set the proxy for programs started from a shell.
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
var kdeTools = [][2]string{{"kreadconfig6", "kwriteconfig6"}, {"kreadconfig5", "kwriteconfig5"}}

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

// readGNOME reads GNOME's proxy: none where gsettings is not there, has no such schema, or has no session to keep
// a change in (its memory backend, which forgets it).
func (d *desktopProxy) readGNOME() ([]savedValue, error) {
	if _, err := d.lookPath("gsettings"); err != nil {
		return nil, fmt.Errorf("GNOME: no gsettings")
	}
	var values []savedValue
	for _, k := range gnomeKeys {
		value, stderr, err := d.run("gsettings", "get", k.schema, k.key)
		if err != nil {
			return nil, fmt.Errorf("GNOME: %v", err)
		}
		if strings.Contains(stderr, "memory") {
			return nil, fmt.Errorf("GNOME: gsettings has no session (its memory backend)")
		}
		values = append(values, savedValue{Schema: k.schema, Key: k.key, Value: strings.TrimSpace(value)})
	}
	return values, nil
}

// readKDE reads KDE's proxy: none where neither Plasma's tools are there.
func (d *desktopProxy) readKDE() (*savedKDE, error) {
	for _, tools := range kdeTools {
		if _, err := d.lookPath(tools[1]); err != nil {
			continue
		}
		if _, err := d.lookPath(tools[0]); err != nil {
			continue
		}
		kde := &savedKDE{Read: tools[0], Write: tools[1]}
		for _, key := range kdeKeys {
			value, _, err := d.run(tools[0], "--file", "kioslaverc", "--group", kdeGroup, "--key", key)
			if err != nil {
				return nil, fmt.Errorf("KDE: %v", err)
			}
			kde.Values = append(kde.Values, savedValue{Key: key, Value: strings.TrimSpace(value)})
		}
		return kde, nil
	}
	return nil, fmt.Errorf("KDE: no kwriteconfig6 or kwriteconfig5")
}

func (d *desktopProxy) Set(saved *savedProxy, host string, port int) error {
	if saved.GNOME != nil {
		for _, k := range gnomeKeys {
			var value string
			switch k.key {
			case "host":
				value = "'" + host + "'"
			case "port":
				value = strconv.Itoa(port)
			case "mode":
				value = "'manual'"
			}
			if _, _, err := d.run("gsettings", "set", k.schema, k.key, value); err != nil {
				return err
			}
		}
	}
	if saved.KDE != nil {
		server := fmt.Sprintf("http://%s:%d", host, port)
		for _, key := range kdeKeys {
			value := server
			if key == "ProxyType" {
				value = "1"
			}
			if _, _, err := d.run(saved.KDE.Write, "--file", "kioslaverc", "--group", kdeGroup, "--key", key,
				value); err != nil {
				return err
			}
		}
		d.notifyKDE()
	}
	return nil
}

func (d *desktopProxy) Restore(saved *savedProxy) error {
	var failed []string
	for _, v := range saved.GNOME {
		if _, _, err := d.run("gsettings", "set", v.Schema, v.Key, v.Value); err != nil {
			failed = append(failed, err.Error())
		}
	}
	if saved.KDE != nil {
		for _, v := range saved.KDE.Values {
			args := []string{"--file", "kioslaverc", "--group", kdeGroup, "--key", v.Key}
			// a value that was not there is taken away again (kreadconfig says "" for it)
			if v.Value == "" {
				args = append(args, "--delete")
			} else {
				args = append(args, v.Value)
			}
			if _, _, err := d.run(saved.KDE.Write, args...); err != nil {
				failed = append(failed, err.Error())
			}
		}
		d.notifyKDE()
	}
	if len(failed) > 0 {
		return fmt.Errorf("%s", strings.Join(failed, "; "))
	}
	return nil
}

// notifyKDE has KIO read its settings again; without a session bus the next program reads them anyway.
func (d *desktopProxy) notifyKDE() {
	_, _, _ = d.run("dbus-send", "--type=signal", "/KIO/Scheduler", "org.kde.KIO.Scheduler.reparseSlaveConfiguration",
		"string:")
}
