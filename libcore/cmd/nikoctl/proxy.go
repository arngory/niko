package main

import (
	"context"
	"crypto/rand"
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

// The system proxy is the user's. Where the running core has the daemon's own (boxdd's platform sets it for the
// core's owner when the setting system_proxy is on: on Windows by default, on Linux through executeAsOwner), it is
// the daemon's to turn on and off (ManagedService.SetSystemProxyEnabled), as the window's switch does. Otherwise, on
// Linux, nikoctl sets it itself as the user who runs it, never as root (docs/roadmap.md, 1.69.0): off by default, on
// by `nikoctl proxy on`. As the daemon's on Windows (the fork's system_proxy_windows.go), the user's own settings are
// kept before the first change, in a file of the user's, with what nikoctl wrote; `proxy off` and `disconnect` put
// each back only where it is still nikoctl's, so that what the user changed since stays, and a crash between the two
// loses nothing. Settings that point at the local proxy already (the daemon's, or the user's own) are not kept as the
// user's: nikoctl would put the proxy back on a port nothing listens on.

// systemProxy is the user's system proxy on this computer as nikoctl sets it (desktopProxy: GNOME, KDE).
type systemProxy interface {
	// Save reads the user's settings as they are, before nikoctl changes them. An error where there are none it
	// knows (noDesktopError).
	Save() (*savedProxy, error)
	// Set writes what planProxy planned (each value's Wrote).
	Set(saved *savedProxy) error
	// Restore puts back each value that is still what nikoctl wrote; the others, changed since, it leaves: their
	// names.
	Restore(saved *savedProxy) (left []string, err error)
}

// errDaemonProxy: on this platform the daemon alone sets the system proxy, for the user who connected (Windows).
var errDaemonProxy = errors.New("the daemon sets the system proxy")

// savedProxy is the user's settings before nikoctl's, kept while its proxy is on, and what nikoctl wrote over them.
type savedProxy struct {
	// Server is the local proxy the settings point at now
	Server string `json:"server"`
	// GNOME: the gsettings values of gnomeKeys, in their order, as gsettings get prints them (GVariant text, which
	// gsettings set takes back)
	GNOME []savedValue `json:"gnome,omitempty"`
	// KDE: kioslaverc's values of kdeKeys, in their order, and which Plasma's tools (kdeTools) read and write them
	KDE *savedKDE `json:"kde,omitempty"`
}

type savedValue struct {
	Schema string `json:"schema,omitempty"`
	Key    string `json:"key"`
	// Value: the user's; Wrote: nikoctl's, in the form the reading tool prints it
	Value string `json:"value"`
	Wrote string `json:"wrote"`
}

type savedKDE struct {
	Plasma int          `json:"plasma"`
	Values []savedValue `json:"values"`
}

// stateDir is where the user's settings are kept while nikoctl's proxy is on: $XDG_STATE_HOME/niko, else
// ~/.local/state/niko. A relative XDG_STATE_HOME is no base directory (XDG Base Directory Specification): ignored.
func (a *app) stateDir() (string, error) {
	base := a.getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(base) {
		home := a.getenv("HOME")
		if !filepath.IsAbs(home) {
			var err error
			if home, err = os.UserHomeDir(); err != nil {
				return "", err
			}
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "niko"), nil
}

const proxyFileName = "nikoctl-system-proxy.json"

// openStateDir opens the directory as a root that its names cannot leave (os.Root): a directory of the user's, not a
// link (the directory opened is the one Lstat saw: os.SameFile), that no other user may write to. create: made where
// it is not (0700). Every name in it is then read, written and renamed through the root, never by its path again.
func (a *app) openStateDir(create bool) (*os.Root, error) {
	dir, err := a.stateDir()
	if err != nil {
		return nil, err
	}
	if create {
		if err = os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	seen, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !seen.IsDir() || !os.SameFile(seen, opened) || !ownDirectory(opened) {
		root.Close()
		return nil, a.fail("%s is not a directory of yours that others cannot write to: nikoctl keeps nothing there",
			"%s — не ваш каталог, закрытый для записи другим: nikoctl ничего там не хранит", dir)
	}
	return root, nil
}

// savedProxy is what nikoctl kept: nil where its proxy is not on. A file that is not a plain file of that
// directory, or holds what nikoctl does not write (another tool, another key, a value it never writes), is refused:
// its values go to commands.
func (a *app) savedProxy() (*savedProxy, error) {
	root, err := a.openStateDir(false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	path := filepath.Join(root.Name(), proxyFileName)
	info, err := root.Lstat(proxyFileName)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, a.fail("%s is not a plain file", "%s — не обычный файл", path)
	}
	data, err := root.ReadFile(proxyFileName)
	if err != nil {
		return nil, err
	}
	var saved savedProxy
	if err = json.Unmarshal(data, &saved); err == nil {
		err = validSaved(&saved)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &saved, nil
}

// keepProxy writes what is kept, the user's alone, whole or not at all: a new file of the directory (O_EXCL, 0600),
// renamed over.
func (a *app) keepProxy(saved *savedProxy) error {
	root, err := a.openStateDir(true)
	if err != nil {
		return err
	}
	defer root.Close()
	data, err := json.MarshalIndent(saved, "", "  ")
	if err != nil {
		return err
	}
	temporary := ".nikoctl-system-proxy-" + rand.Text()
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = root.Rename(temporary, proxyFileName)
	}
	if err != nil {
		_ = root.Remove(temporary)
	}
	return err
}

func (a *app) forgetProxy() error {
	root, err := a.openStateDir(false)
	if err != nil {
		return err
	}
	defer root.Close()
	if err = root.Remove(proxyFileName); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// proxy on|off: the daemon's system proxy where the running core has one, else nikoctl's own at the local proxy (the
// settings' mixed port, or --port), or back as it was.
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
		c, err := a.dial(flags)
		if err != nil {
			return err
		}
		defer c.Close()
		return a.daemonProxy(c, on, nil)
	}
	if err != nil {
		return err
	}
	saved, err := a.savedProxy()
	if err != nil {
		return err
	}
	// the daemon's own, where the running core has it: the daemon's to turn (nikoctl's own, kept, goes back too)
	c, dialErr := a.dial(flags)
	if dialErr == nil {
		defer c.Close()
		ctx, cancel := context.WithTimeout(context.Background(), shortCall)
		current, err := c.managed.GetSystemProxyStatus(ctx, &emptypb.Empty{})
		cancel()
		if err == nil && current.Available {
			// on: nikoctl's own goes back first (the daemon's may be the same values, which Restore would take for
			// nikoctl's), then the daemon's is turned on, off and on again where it was on, so that it writes them anew
			if on {
				if saved != nil {
					if err = a.restoreProxy(proxy, saved); err != nil {
						return err
					}
				}
				return a.daemonProxy(c, on, current)
			}
			// off: the daemon's first; Restore takes its 'none' for nikoctl's
			if err = a.daemonProxy(c, on, current); err != nil {
				return err
			}
			if saved != nil {
				return a.restoreProxy(proxy, saved)
			}
			return nil
		}
	}
	if !on {
		if saved == nil {
			a.say("The system proxy was not set by nikoctl: nothing to put back",
				"Системный прокси не ставился nikoctl: возвращать нечего")
			return nil
		}
		return a.restoreProxy(proxy, saved)
	}
	host := "127.0.0.1"
	if *port == 0 {
		// the settings' local proxy
		if dialErr != nil {
			return dialErr
		}
		ctx, cancel := context.WithTimeout(context.Background(), shortCall)
		settings, err := c.niko.GetSettings(ctx, &nikopb.Empty{})
		cancel()
		if storeRefused(err) {
			return fmt.Errorf("%w; %s", a.callError(err), a.t("or give the port: nikoctl proxy on --port PORT",
				"или укажите порт: nikoctl proxy on --port ПОРТ"))
		}
		if err != nil {
			return a.callError(err)
		}
		*port = int(settings.MixedPort)
		if settings.AllowAccess && settings.MixedPassword == "" {
			a.note("The local proxy is open to the LAN and asks for the app's own login, which the system's settings "+
				"do not carry: programs may fail; the daemon's system proxy (the setting) has a port of its own for this",
				"Локальный прокси открыт для сети и требует логин приложения, а системные настройки его не передают: "+
					"программы могут не подключиться; системный прокси демона (настройка) для этого берёт свой порт")
		}
		if settings.MixedPassword != "" {
			a.note("The local proxy asks for a login, which the system's settings do not carry: programs may fail",
				"Локальный прокси требует логин, а системные настройки его не передают: программы могут не подключиться")
		}
	}
	// a word where the core does not run, or runs in VPN mode
	if dialErr == nil {
		if s := a.status(c); s.State != stateConnected {
			a.note("The core is not connected: programs that take the system proxy have no network until nikoctl connect",
				"Ядро не подключено: программы, которые берут системный прокси, без сети до nikoctl connect")
		} else if s.Mode == "vpn" {
			a.note("VPN mode: the TUN carries everything already", "Режим VPN: весь трафик и так идёт через TUN")
		}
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
		planProxy(saved, host, *port)
		// what points at the local proxy already is not the user's own to put back later
		if desktop := alreadyPlanned(saved); desktop != "" {
			return a.fail("%s's system proxy points at %s already (the daemon's, or set by hand): nikoctl neither "+
				"changes it nor keeps it as yours; turn it off where it was turned on",
				"системный прокси %s уже указывает на %s (его поставил демон или вы сами): nikoctl его не меняет и не "+
					"сохраняет как ваш; выключите его там, где включали", desktop, server)
		}
	} else {
		planProxy(saved, host, *port)
	}
	saved.Server = server
	// kept with what is written before it is written: a crash between the two loses nothing
	if err = a.keepProxy(saved); err != nil {
		return err
	}
	if err = proxy.Set(saved); err != nil {
		if _, restoreErr := proxy.Restore(saved); restoreErr == nil {
			_ = a.forgetProxy()
		}
		return a.fail("the system proxy: %v", "системный прокси: %v", err)
	}
	a.say("System proxy on: %s (%s)", "Системный прокси включён: %s (%s)", saved.Server, saved.desktops())
	return nil
}

// restoreProxy puts the user's settings back where they are still nikoctl's, and forgets them.
func (a *app) restoreProxy(proxy systemProxy, saved *savedProxy) error {
	left, err := proxy.Restore(saved)
	if err != nil {
		return a.fail("the system proxy back as it was: %v", "возврат системного прокси: %v", err)
	}
	if err = a.forgetProxy(); err != nil {
		return err
	}
	if len(left) > 0 {
		a.note("Changed since nikoctl set them, so left as they are: %s",
			"Изменены после nikoctl, поэтому оставлены как есть: %s", strings.Join(left, ", "))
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

// rootProxyNote: as root, nikoctl sees root's settings, not those of the user who ran sudo: the proxy it set for that
// user is the user's to put back.
func (a *app) rootProxyNote() {
	user := a.getenv("SUDO_USER")
	if user == "" {
		user = a.t("your user", "своего пользователя")
	}
	a.note("Run as root, nikoctl does not see your system proxy: if nikoctl proxy on set it, run nikoctl proxy off "+
		"as %s, or programs keep a proxy nothing answers on",
		"От root nikoctl не видит ваш системный прокси: если его ставил nikoctl proxy on, выполните nikoctl proxy off "+
			"от имени %s, иначе программы останутся с прокси, на котором никто не отвечает", user)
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

// daemonProxy is the daemon's system proxy, which it sets for the core's owner (nikoconf's SystemProxyOn): the setting
// system_proxy, which the next connect takes, and the running core's at once where it has one
// (ManagedService.SetSystemProxyEnabled), as the window's switch is. current: the running core's, nil to ask.
func (a *app) daemonProxy(c *client, on bool, current *daemon.SystemProxyStatus) error {
	ctx, cancel := context.WithTimeout(context.Background(), shortCall)
	defer cancel()
	_, err := c.niko.UpdateSettings(ctx, &nikopb.SettingsUpdate{Settings: &nikopb.Settings{SystemProxy: on},
		Fields: []string{"system_proxy"}})
	if err != nil {
		return a.callError(err)
	}
	if current == nil {
		if current, err = c.managed.GetSystemProxyStatus(ctx, &emptypb.Empty{}); err != nil {
			return a.callError(err)
		}
	}
	if current.Available {
		// on where it is on already: off first, so that the daemon's platform writes the settings again (its Enable
		// does nothing while it takes them for set)
		if on && current.Enabled {
			if _, err = c.managed.SetSystemProxyEnabled(ctx, &daemon.SetSystemProxyEnabledRequest{}); err != nil {
				return a.callError(err)
			}
		}
		if _, err = c.managed.SetSystemProxyEnabled(ctx, &daemon.SetSystemProxyEnabledRequest{Enabled: on}); err != nil {
			return a.callError(err)
		}
	}
	switch {
	case on && !current.Available:
		a.say("System proxy on from the next connect", "Системный прокси включится при следующем подключении")
	case on:
		a.say("System proxy on (the daemon's)", "Системный прокси включён (демоном)")
	default:
		a.say("System proxy off (the daemon's)", "Системный прокси выключен (демоном)")
	}
	return nil
}
