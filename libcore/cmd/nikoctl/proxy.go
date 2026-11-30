package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"libcore/nikopb"

	"github.com/sagernet/sing-box/daemon"
	"google.golang.org/protobuf/types/known/emptypb"
)

// The system proxy is the user's, set by nikoctl as the user who runs it, not by the daemon, which runs as root
// (docs/roadmap.md, 1.69.0): off by default, on by `nikoctl proxy on`. As the daemon's on Windows (the fork's
// system_proxy_windows.go), the user's own settings are kept before the first change, in a file of the user's, and
// put back exactly by `proxy off` (and by `disconnect`, as a stop of the core takes the daemon's away): a proxy the
// user had is not lost, and a crash between the two does not lose it either.

// systemProxy is the user's system proxy on this computer (desktopProxy: GNOME, KDE).
type systemProxy interface {
	// Save reads the user's settings as they are, before nikoctl changes them. An error where there are none it
	// knows (with what to do instead).
	Save() (*savedProxy, error)
	// Set points the settings Save read at the local proxy.
	Set(saved *savedProxy, host string, port int) error
	// Restore puts back what Save read.
	Restore(saved *savedProxy) error
}

// errDaemonProxy: on this platform the daemon sets the system proxy for the user who connected (Windows).
var errDaemonProxy = errors.New("the daemon sets the system proxy")

// savedProxy is the user's settings before nikoctl's, kept while its proxy is on.
type savedProxy struct {
	// Server is the local proxy the settings point at now
	Server string `json:"server"`
	// GNOME: the gsettings values, as gsettings get prints them (GVariant text, which gsettings set takes back)
	GNOME []savedValue `json:"gnome,omitempty"`
	// KDE: kioslaverc's values and the tools that read and write them
	KDE *savedKDE `json:"kde,omitempty"`
}

type savedValue struct {
	Schema string `json:"schema,omitempty"`
	Key    string `json:"key"`
	Value  string `json:"value"`
}

type savedKDE struct {
	Read   string       `json:"read"`
	Write  string       `json:"write"`
	Values []savedValue `json:"values"`
}

// proxyFile is where the user's settings are kept while nikoctl's proxy is on: $XDG_STATE_HOME/niko, else
// ~/.local/state/niko.
func (a *app) proxyFile() (string, error) {
	dir := a.getenv("XDG_STATE_HOME")
	if dir == "" {
		home := a.getenv("HOME")
		if home == "" {
			var err error
			if home, err = os.UserHomeDir(); err != nil {
				return "", err
			}
		}
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "niko", "nikoctl-system-proxy.json"), nil
}

// savedProxy is what nikoctl kept: nil where its proxy is not on.
func (a *app) savedProxy() (*savedProxy, error) {
	path, err := a.proxyFile()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var saved savedProxy
	if err = json.Unmarshal(data, &saved); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &saved, nil
}

// keepProxy writes what is kept, the user's alone, whole or not at all.
func (a *app) keepProxy(saved *savedProxy) error {
	path, err := a.proxyFile()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(saved, "", "  ")
	if err != nil {
		return err
	}
	temporary := path + ".new"
	if err = os.WriteFile(temporary, data, 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

func (a *app) forgetProxy() error {
	path, err := a.proxyFile()
	if err != nil {
		return err
	}
	if err = os.Remove(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// proxy on|off: the user's system proxy at the local proxy (the settings' mixed port, or --port), or back as it was.
func (a *app) proxyCommand(flags *endpointFlags, args []string) error {
	set := flag.NewFlagSet("proxy", flag.ContinueOnError)
	port := set.Int("port", 0, "")
	args, err := parse(set, flags, args)
	if err != nil {
		return err
	}
	if len(args) != 1 || (args[0] != "on" && args[0] != "off") {
		return usageError{a.t("proxy takes on or off", "proxy принимает on или off")}
	}
	on := args[0] == "on"
	if *port < 0 || *port > 65535 {
		return usageError{fmt.Sprintf(a.t("no port %d", "нет порта %d"), *port)}
	}
	proxy, err := a.systemProxy(a)
	if errors.Is(err, errDaemonProxy) {
		return a.daemonProxy(flags, on)
	}
	if err != nil {
		return err
	}
	if !on {
		saved, err := a.savedProxy()
		if err != nil {
			return err
		}
		if saved == nil {
			a.say("The system proxy was not set by nikoctl: nothing to put back",
				"Системный прокси не ставился nikoctl: возвращать нечего")
			return nil
		}
		return a.restoreProxy(proxy, saved)
	}
	host := "127.0.0.1"
	if *port == 0 {
		// the settings' local proxy; and a word where the core does not run, or runs in VPN mode
		c, err := a.dial(flags)
		if err != nil {
			return err
		}
		defer c.Close()
		ctx, cancel := context.WithTimeout(context.Background(), shortCall)
		settings, err := c.niko.GetSettings(ctx, &nikopb.Empty{})
		cancel()
		if unimplementedStore(err) {
			return fmt.Errorf("%w; %s", a.callError(err), a.t("or give the port: nikoctl proxy on --port PORT",
				"или укажите порт: nikoctl proxy on --port ПОРТ"))
		}
		if err != nil {
			return a.callError(err)
		}
		*port = int(settings.MixedPort)
		if settings.MixedPassword != "" {
			a.note("The local proxy asks for a login, which the system's settings do not carry: programs may fail",
				"Локальный прокси требует логин, а системные настройки его не передают: программы могут не подключиться")
		}
		if s := a.status(c); s.State != stateConnected {
			a.note("The core is not connected: programs that take the system proxy have no network until nikoctl connect",
				"Ядро не подключено: программы, которые берут системный прокси, без сети до nikoctl connect")
		} else if s.Mode == "vpn" {
			a.note("VPN mode: the TUN carries everything already", "Режим VPN: весь трафик и так идёт через TUN")
		}
	}
	saved, err := a.savedProxy()
	if err != nil {
		return err
	}
	server := net.JoinHostPort(host, strconv.Itoa(*port))
	if saved == nil {
		// the user's own settings, kept before the first change
		saved, err = proxy.Save()
		var none *noDesktopError
		if errors.As(err, &none) {
			return a.fail("no desktop proxy settings to change (%s); for programs started from a shell: export "+
				"http_proxy=http://%[2]s https_proxy=http://%[2]s all_proxy=socks5h://%[2]s",
				"нет настроек прокси рабочего стола (%s); для программ, запущенных из оболочки: export "+
					"http_proxy=http://%[2]s https_proxy=http://%[2]s all_proxy=socks5h://%[2]s",
				strings.Join(none.problems, "; "), server)
		}
		if err != nil {
			return err
		}
	}
	saved.Server = server
	if err = a.keepProxy(saved); err != nil {
		return err
	}
	if err = proxy.Set(saved, host, *port); err != nil {
		if restoreErr := proxy.Restore(saved); restoreErr == nil {
			_ = a.forgetProxy()
		}
		return a.fail("the system proxy: %v", "системный прокси: %v", err)
	}
	a.say("System proxy on: %s (%s)", "Системный прокси включён: %s (%s)", saved.Server, saved.desktops())
	return nil
}

// restoreProxy puts the user's settings back and forgets them.
func (a *app) restoreProxy(proxy systemProxy, saved *savedProxy) error {
	if err := proxy.Restore(saved); err != nil {
		return a.fail("the system proxy back as it was: %v", "возврат системного прокси: %v", err)
	}
	if err := a.forgetProxy(); err != nil {
		return err
	}
	a.say("System proxy back as it was", "Системный прокси возвращён как был")
	return nil
}

// proxyOffAfterStop puts back the user's settings where nikoctl's proxy is on: the core it led to is stopped.
func (a *app) proxyOffAfterStop() error {
	saved, err := a.savedProxy()
	if err != nil || saved == nil {
		return err
	}
	proxy, err := a.systemProxy(a)
	if err != nil {
		return err
	}
	return a.restoreProxy(proxy, saved)
}

func (s *savedProxy) desktops() string {
	switch {
	case s.GNOME != nil && s.KDE != nil:
		return "GNOME, KDE"
	case s.KDE != nil:
		return "KDE"
	}
	return "GNOME"
}

// daemonProxy is the system proxy where the daemon sets it for the user who connected (Windows, nikoconf's
// SystemProxyOn): the setting system_proxy, which the next connect takes, and the running core's at once where it
// has one (ManagedService.SetSystemProxyEnabled), as the window's switch is.
func (a *app) daemonProxy(flags *endpointFlags, on bool) error {
	c, err := a.dial(flags)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), shortCall)
	defer cancel()
	if _, err = c.niko.UpdateSettings(ctx, &nikopb.SettingsUpdate{Settings: &nikopb.Settings{SystemProxy: on},
		Fields: []string{"system_proxy"}}); err != nil {
		return a.callError(err)
	}
	current, err := c.managed.GetSystemProxyStatus(ctx, &emptypb.Empty{})
	if err == nil && current.Available {
		_, err = c.managed.SetSystemProxyEnabled(ctx, &daemon.SetSystemProxyEnabledRequest{Enabled: on})
	}
	if err != nil {
		return a.callError(err)
	}
	if on && (current == nil || !current.Available) {
		a.say("System proxy on from the next connect", "Системный прокси включится при следующем подключении")
	} else if on {
		a.say("System proxy on", "Системный прокси включён")
	} else {
		a.say("System proxy off", "Системный прокси выключен")
	}
	return nil
}
