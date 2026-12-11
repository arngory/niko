package nikoconf

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"libcore/nikofmt"
)

// portsDevice is the computer's device with the free ports it gives in this order (0: none, as a system that gives
// none); after the last one it gives none.
type portsDevice struct {
	*FixedDevice
	ports []int
}

func (d *portsDevice) Port() int {
	if len(d.ports) == 0 {
		return 0
	}
	port := d.ports[0]
	d.ports = d.ports[1:]
	return port
}

// builtConfig is the part of a config these tests read.
type builtConfig struct {
	Inbounds []map[string]any `json:"inbounds"`
	Route    struct {
		Rules []map[string]any `json:"rules"`
	} `json:"route"`
}

func (c builtConfig) inbound(tag string) map[string]any {
	for _, in := range c.Inbounds {
		if in["tag"] == tag {
			return in
		}
	}
	return nil
}

// tags are the inbounds' tags in their order.
func (c builtConfig) tags() []string {
	var tags []string
	for _, in := range c.Inbounds {
		tags = append(tags, in["tag"].(string))
	}
	return tags
}

// userless are the mixed inbounds with no login.
func (c builtConfig) userless() []string {
	var tags []string
	for _, in := range c.Inbounds {
		if users, _ := in["users"].([]any); in["type"] == "mixed" && len(users) == 0 {
			tags = append(tags, in["tag"].(string))
		}
	}
	return tags
}

// The system proxy of a computer in proxy mode points at the local proxy, which asks for no login of the system's:
// with access from the LAN and no password of the user's the local proxy asks for the app's own login alone, which no
// program knows, so the system proxy gets an inbound of its own, on 127.0.0.1, with no login, on the port the device
// gave. With a password of the user's there is none (the user chose that login, and the browser asks for it); with no
// login at all nothing changes.
func TestSystemProxyOwnPort(t *testing.T) {
	ss := goldenInput(t, []byte(`{"profile": 1, "profiles": [{"id": 1, "group": 1, "order": 1, "link": "ss-sip002"}],
		"groups": [{"id": 1, "order": 1, "name": "main"}]}`))
	const own = 43210
	local := func(port int) *SystemProxy { return &SystemProxy{Server: "127.0.0.1", Port: port} }
	for _, c := range []struct {
		name        string
		platform    string
		mode        string
		systemProxy *bool
		lan         bool
		password    string
		export      bool
		inbounds    []string
		userless    []string
		proxy       *SystemProxy
	}{
		// the bug: LAN access without a password, the system proxy on
		{"windows, proxy, system proxy, LAN, no password", PlatformWindows, ModeProxy, nil, true, "",
			false, []string{tagMixed, tagSystemProxy}, []string{tagSystemProxy}, local(own)},
		{"linux, proxy, system proxy on, LAN, no password", PlatformLinux, ModeProxy, ptrTo(true), true, "",
			false, []string{tagMixed, tagSystemProxy}, []string{tagSystemProxy}, local(own)},
		// a password of the user's, with or without LAN access: one inbound, which asks for it, and no port without
		{"windows, system proxy, LAN, a password", PlatformWindows, ModeProxy, nil, true, "my-pass",
			false, []string{tagMixed}, nil, local(2080)},
		{"windows, system proxy, local, a password", PlatformWindows, ModeProxy, nil, false, "my-pass",
			false, []string{tagMixed}, nil, local(2080)},
		{"linux, system proxy on, LAN, a password", PlatformLinux, ModeProxy, ptrTo(true), true, "my-pass",
			false, []string{tagMixed}, nil, local(2080)},
		// no login at all: the local proxy itself is the system's, as before
		{"windows, system proxy, local, no password", PlatformWindows, ModeProxy, nil, false, "",
			false, []string{tagMixed}, []string{tagMixed}, local(2080)},
		// no system proxy
		{"windows, system proxy off, LAN, no password", PlatformWindows, ModeProxy, ptrTo(false), true, "",
			false, []string{tagMixed}, nil, nil},
		{"linux, system proxy by default (off), LAN, no password", PlatformLinux, ModeProxy, nil, true, "",
			false, []string{tagMixed}, nil, nil},
		// VPN mode has no system proxy, and its port stays the user's
		{"windows, VPN, LAN, no password", PlatformWindows, ModeVPN, ptrTo(true), true, "",
			false, []string{tagTun}, nil, nil},
		// the phone has none
		{"android, proxy, LAN, no password", PlatformAndroid, ModeProxy, ptrTo(true), true, "",
			false, []string{tagMixed}, nil, nil},
		// an export is shared: no system proxy, no inbound for it
		{"windows, export, LAN, no password", PlatformWindows, ModeProxy, ptrTo(true), true, "",
			true, []string{tagMixed}, nil, nil},
	} {
		in := ss
		in.Platform, in.ForExport = c.platform, c.export
		in.Device = &portsDevice{FixedDevice: NewFixedDevice(nil, nil), ports: []int{own, own + 1}}
		in.Settings.ServiceMode, in.Settings.SystemProxy, in.Settings.AllowAccess = c.mode, c.systemProxy, c.lan
		in.Settings.Secrets.MixedPassword, in.Settings.Secrets.LocalProxyPassword = c.password, "app-pass"
		result, err := Build(in)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var config builtConfig
		if err = json.Unmarshal(result.Config, &config); err != nil {
			t.Fatal(err)
		}
		// VPN mode with no password has no local proxy at all; the TUN is its one inbound
		if got := config.tags(); !slices.Equal(got, c.inbounds) {
			t.Errorf("%s: the inbounds %q, want %q", c.name, got, c.inbounds)
		}
		if got := config.userless(); !slices.Equal(got, c.userless) {
			t.Errorf("%s: the inbounds with no login %q, want %q", c.name, got, c.userless)
		}
		if !reflect.DeepEqual(result.SystemProxy, c.proxy) {
			t.Errorf("%s: the system proxy %+v, want %+v", c.name, result.SystemProxy, c.proxy)
		}
		if c.password != "" && len(config.userless()) > 0 {
			t.Errorf("%s: a port without a login with a password set: %q", c.name, config.userless())
		}
		if c.proxy == nil || c.proxy.Port == 2080 {
			continue
		}
		// the one of its own: loopback alone (never 0.0.0.0, never ::), on the port the device gave, not the user's
		extra := config.inbound(tagSystemProxy)
		if extra["listen"] != "127.0.0.1" || extra["listen_port"] != float64(own) || extra["type"] != "mixed" ||
			extra["users"] != nil || extra["listen_port"] == float64(in.Settings.MixedPort) {
			t.Errorf("%s: the system proxy's inbound %v", c.name, extra)
		}
		// the user's port stays open to the LAN with the app's login alone
		lan := config.inbound(tagMixed)
		users, _ := lan["users"].([]any)
		if lan["listen"] != "0.0.0.0" || lan["listen_port"] != float64(2080) || len(users) != 1 ||
			users[0].(map[string]any)["username"] != localProxyUser {
			t.Errorf("%s: the local proxy %v", c.name, lan)
		}
	}
}

// The port of the system proxy is the device's to give, never the build's: with none the build fails, in words that
// say what to do, and no config that points the system at a port with a login nothing has is made. A port that is
// another one of the config's is not taken.
func TestSystemProxyOwnPortNeedsOne(t *testing.T) {
	ss := goldenInput(t, []byte(`{"profile": 1, "profiles": [{"id": 1, "group": 1, "order": 1, "link": "ss-sip002"}],
		"groups": [{"id": 1, "order": 1, "name": "main"}]}`))
	build := func(forwards string, ports ...int) (Result, error) {
		in := ss
		in.Platform = PlatformWindows
		in.Device = &portsDevice{FixedDevice: NewFixedDevice(nil, nil), ports: ports}
		in.Settings.ServiceMode, in.Settings.AllowAccess = ModeProxy, true
		in.Settings.Forwards, in.Settings.EnableClashAPI = forwards, true
		in.Settings.Secrets.LocalProxyPassword = "app-pass"
		return Build(in)
	}
	// none: a build error and no config; the user's own port is no reason to point the system at it
	for _, ports := range [][]int{nil, {0}, {-1}} {
		result, err := build("", ports...)
		if err == nil || !strings.Contains(err.Error(), "no free local port for the system proxy") ||
			result.Config != nil || result.SystemProxy != nil {
			t.Errorf("ports %v: %v, the config %q, the system proxy %+v", ports, err, result.Config, result.SystemProxy)
		}
	}
	// a port that is the local proxy's, the Clash API's or a forward's is let go, the next one taken
	result, err := build("tcp:2222=198.51.100.7:22", 2080, 9090, 2222, 40000)
	if err != nil || result.SystemProxy == nil || result.SystemProxy.Port != 40000 {
		t.Fatalf("a port that is another's: %v, %+v", err, result.SystemProxy)
	}
	// only ever those, a few times over: a device that gives the user's port each time has none
	if _, err = build("", 2080, 2080, 2080, 2080, 2080, 2080, 2080, 2080, 40000); err == nil {
		t.Error("a device that gives only the local proxy's port built")
	}
	// a forward on the port the device gave would clash: the forward's check names the system proxy
	in := ss
	in.Platform = PlatformWindows
	in.Settings.ServiceMode, in.Settings.AllowAccess = ModeProxy, true
	in.Settings.Secrets.LocalProxyPassword = "app-pass"
	in.Settings.Forwards = "tcp:20000=198.51.100.7:22"
	// the FixedDevice's first port is 20000: skipped for the forward's, the next one is the system proxy's
	if result, err = Build(in); err != nil || result.SystemProxy.Port != 20001 {
		t.Errorf("a forward on the device's first port: %v, %+v", err, result.SystemProxy)
	}
}

// The system proxy's inbound is the local proxy for each rule that names the local proxy: the same traffic, so the
// same sniffing, the same resolving of the destination, honest connect and the forwards' resolve rules; and for
// the guard of access from the LAN it is none, as only the local computer reaches it.
func TestSystemProxyOwnPortInTheRules(t *testing.T) {
	ss := goldenInput(t, []byte(`{"profile": 1, "profiles": [{"id": 1, "group": 1, "order": 1, "link": "ss-sip002"}],
		"groups": [{"id": 1, "order": 1, "name": "main"}],
		"rules": [{"id": 1, "name": "lan", "enabled": true, "ip": "127.0.0.0/8", "outbound": -1}]}`))
	for _, c := range []struct {
		name    string
		resolve bool
		honest  bool
		sniff   int
		forward string
	}{
		{"resolving the destination", true, false, 1, ""},
		{"honest connect", false, true, 1, ""},
		{"honest connect, resolving, a forward", true, true, 1, "tcp:2222=198.51.100.7:22"},
		{"no sniffing", true, false, 0, ""},
	} {
		in := ss
		in.Platform = PlatformWindows
		in.Device = NewFixedDevice(nil, nil)
		in.Settings.ServiceMode, in.Settings.AllowAccess, in.Settings.BypassLanInCore = ModeProxy, true, true
		in.Settings.ResolveDestination, in.Settings.HonestConnect = c.resolve, c.honest
		in.Settings.TrafficSniffing, in.Settings.Forwards = c.sniff, c.forward
		in.Settings.Secrets.LocalProxyPassword = "app-pass"
		result, err := Build(in)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var config builtConfig
		if err = json.Unmarshal(result.Config, &config); err != nil {
			t.Fatal(err)
		}
		if config.inbound(tagSystemProxy) == nil {
			t.Fatalf("%s: no inbound of the system proxy: %q", c.name, config.tags())
		}
		named, guards := 0, 0
		for _, rule := range config.Route.Rules {
			if rule["type"] == "logical" {
				// the guard of access from the LAN and its resolving: for the LAN's inbound alone, which another
				// device reaches; the system proxy's reaches nothing but this computer's own programs
				guards++
				if strings.Contains(string(mustJSON(t, rule)), tagSystemProxy) {
					t.Errorf("%s: the LAN's guard names the system proxy's inbound: %v", c.name, rule)
				}
				continue
			}
			inbound, _ := rule["inbound"].([]any)
			if slices.Contains(inbound, any(tagMixed)) {
				named++
				if !slices.Contains(inbound, any(tagSystemProxy)) {
					t.Errorf("%s: a rule of the local proxy leaves the system proxy's out: %v", c.name, rule)
				}
			} else if slices.Contains(inbound, any(tagSystemProxy)) {
				t.Errorf("%s: a rule of the system proxy's alone: %v", c.name, rule)
			}
		}
		if guards == 0 {
			t.Errorf("%s: no guard of access from the LAN", c.name)
		}
		// the sniffing: one rule. With honest connect too: the profile has no niko-ack, so no outbound waits for its
		// dial and the sniff stays whole (HonestNode)
		wantNamed := 1
		if c.sniff == 0 {
			wantNamed = 0
		}
		if c.resolve {
			wantNamed++
		}
		if named < wantNamed {
			t.Errorf("%s: %d rules name the local proxy, want %d at least", c.name, named, wantNamed)
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// guardLanDirect leaves the system proxy's inbound alone: another device cannot reach a port of 127.0.0.1, so the
// connection of a program of this computer is not kept off the computer itself, as it never was with no access from
// the LAN.
func TestGuardLanDirectLeavesTheSystemProxy(t *testing.T) {
	var config object
	if err := json.Unmarshal([]byte(`{
		"outbounds": [{"type": "vless", "tag": "proxy"}, {"type": "direct", "tag": "bypass"}],
		"route": {"rules": [
			{"inbound": ["mixed-in", "system-proxy-in"], "action": "sniff"},
			{"domain": ["example.org"], "outbound": "bypass"}]}}`), &config); err != nil {
		t.Fatal(err)
	}
	guardLanDirect(config)
	if text := string(mustJSON(t, config["route"])); strings.Count(text, tagSystemProxy) != 1 {
		t.Errorf("the guard names the system proxy's inbound: %s", text)
	}
}

// A test build, an export and a profile that is a config of the user's own have no system proxy, so no inbound for it
// (a custom config is the config as it is: the build adds nothing); the global custom JSON merges over the build, which
// keeps its inbound.
func TestSystemProxyOwnPortNotInATestOrACustomConfig(t *testing.T) {
	ss := goldenInput(t, []byte(`{"profile": 1, "profiles": [{"id": 1, "group": 1, "order": 1, "link": "ss-sip002"}],
		"groups": [{"id": 1, "order": 1, "name": "main"}]}`))
	// a profile that is a config of the user's own (a ConfigBean of type 0)
	custom := ss
	custom.Profiles = slices.Clone(ss.Profiles)
	custom.Profiles[0].Bean = &nikofmt.ConfigBean{Type: ptrTo(0), Config: ptrTo(`{"inbounds": []}`)}
	for _, c := range []struct {
		name           string
		in             Input
		test, export   bool
		global         string
		wantSystemPort bool
	}{
		{"a test", ss, true, false, "", false},
		{"an export", ss, false, true, "", false},
		{"a custom config", custom, false, false, "", false},
		{"the global custom JSON", ss, false, false, `{"log": {"level": "warn"}}`, true},
	} {
		in := c.in
		in.Platform, in.ForTest, in.ForExport = PlatformWindows, c.test, c.export
		in.Settings.ServiceMode, in.Settings.AllowAccess = ModeProxy, true
		in.Settings.GlobalCustomConfig = c.global
		in.Settings.Secrets.LocalProxyPassword = "app-pass"
		in.Device = &portsDevice{FixedDevice: NewFixedDevice(nil, nil), ports: []int{43210}}
		result, err := Build(in)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if has := strings.Contains(string(result.Config), tagSystemProxy); has != c.wantSystemPort ||
			(result.SystemProxy != nil) != c.wantSystemPort {
			t.Errorf("%s: the system proxy %+v, its inbound there %v", c.name, result.SystemProxy, has)
		}
	}
}
