package nikoconf

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"libcore/nikofmt"
)

// The snapshots of a computer's configs (docs/design/desktop-stage3.md §5): Go's alone, approved in review. Of the
// app's cases below, the same input built for Windows (windows.json); of a computer's own cases (an input with its
// platform), that platform's (windows.json, linux.json). <platform>-warnings.json is what the build told, where it
// told anything; <platform>-system-proxy.json the system proxy it gave for the daemon to set, where it gave one. NIKO_GOLDEN_UPDATE=1 writes them, as the app's golden tests do; without it each must be there and
// the same by meaning. Each is also a config the core reads, with the registries its daemon has.
var desktopCases = []string{"dns-tunnel-dnstt-noauth", "dns-tunnel-masterdns-noauth", "group-selector",
	"rules-russia-downloaded", "rules-russia-waits", "rules-vpn",
	"ss-proxy-mode-login", "ss-vpn-defaults", "yggdrasil"}

func TestDesktopSnapshots(t *testing.T) {
	update := os.Getenv("NIKO_GOLDEN_UPDATE") == "1"
	entries, err := os.ReadDir(goldenConfigs)
	if err != nil {
		t.Fatal(err)
	}
	listed, own := 0, 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(goldenConfigs, e.Name())
		raw, err := os.ReadFile(filepath.Join(dir, "input.json"))
		if err != nil {
			t.Fatalf("%s: a case without its input: %v", e.Name(), err)
		}
		platform := desktopPlatform(t, raw)
		switch {
		case platform != "":
			own++
			if _, err := os.Stat(filepath.Join(dir, "android.json")); err == nil {
				t.Errorf("%s: a computer's case with an android.json", e.Name())
			}
		case slices.Contains(desktopCases, e.Name()):
			listed++
			platform = PlatformWindows
		default:
			// a snapshot of a case no longer built for a computer
			for _, p := range []string{PlatformWindows, PlatformLinux} {
				for _, name := range []string{p + ".json", p + "-warnings.json", p + "-system-proxy.json"} {
					if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
						t.Errorf("%s/%s: a snapshot of a case not built for a computer", e.Name(), name)
					}
				}
			}
			continue
		}
		t.Run(e.Name(), func(t *testing.T) {
			in := goldenInput(t, raw)
			in.Platform = platform
			result, err := Build(in)
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			checkSnapshot(t, filepath.Join(dir, platform+".json"), result.Config, update)
			var warnings []byte
			if len(result.Warnings) > 0 {
				if warnings, err = json.MarshalIndent(result.Warnings, "", "  "); err != nil {
					t.Fatal(err)
				}
			}
			checkSnapshot(t, filepath.Join(dir, platform+"-warnings.json"), warnings, update)
			// the system proxy the daemon sets for its owner, where the build gives one
			var proxy []byte
			if result.SystemProxy != nil {
				if proxy, err = json.MarshalIndent(result.SystemProxy, "", "  "); err != nil {
					t.Fatal(err)
				}
			}
			checkSnapshot(t, filepath.Join(dir, platform+"-system-proxy.json"), proxy, update)
			if coreReads != nil {
				coreReads(t, result.Config)
			}
		})
	}
	if listed != len(desktopCases) {
		t.Errorf("%d of the %d cases listed for a computer are there", listed, len(desktopCases))
	}
	if own == 0 {
		t.Error("no case of a computer's own")
	}
}

// desktopPlatform is the platform of a computer's case, "" for Android's.
func desktopPlatform(t *testing.T, input []byte) string {
	t.Helper()
	var head struct {
		Platform string `json:"platform"`
	}
	if err := json.Unmarshal(input, &head); err != nil {
		t.Fatal(err)
	}
	switch head.Platform {
	case "", PlatformAndroid:
		return ""
	case PlatformWindows, PlatformLinux:
		return head.Platform
	}
	t.Fatalf("unknown platform %q", head.Platform)
	return ""
}

// checkSnapshot: the file holds what the build gave (by meaning), or is not there where it gave nothing (nil);
// with update, it is made so.
func checkSnapshot(t *testing.T, path string, got []byte, update bool) {
	t.Helper()
	want := readOptional(t, path)
	switch {
	case update && got == nil:
		if want != nil {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
	case update:
		if err := os.WriteFile(path, append(got, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	case got == nil && want != nil:
		t.Errorf("%s: the build gives none now", path)
	case got != nil && want == nil:
		t.Errorf("%s: no snapshot; NIKO_GOLDEN_UPDATE=1 writes it, to check and commit:\n%s", path, got)
	case got != nil:
		if diff := configDifferences(t, want, got); diff != "" {
			t.Errorf("%s:\n%s\nthe build's:\n%s", path, diff, got)
		}
	}
}

// coreReads: the core's own check of a snapshot, where the build has the core (desktop_core_test.go); nil without
// it (ci.yml's golden job has no checkout of the core fork)
var coreReads func(t *testing.T, config []byte)

// The desktop's own parts, field by field: what the snapshots show, said here once.
func TestDesktopParts(t *testing.T) {
	ss := goldenInput(t, []byte(`{"profile": 1, "profiles": [{"id": 1, "group": 1, "order": 1, "link": "ss-sip002"}],
		"groups": [{"id": 1, "order": 1, "name": "main"}]}`))
	var proxy *SystemProxy
	build := func(platform, mode string, systemProxy *bool) map[string]any {
		t.Helper()
		in := ss
		in.Platform = platform
		in.Settings.ServiceMode = mode
		in.Settings.SystemProxy = systemProxy
		result, err := Build(in)
		if err != nil {
			t.Fatal(err)
		}
		var config map[string]any
		if err := json.Unmarshal(result.Config, &config); err != nil {
			t.Fatal(err)
		}
		proxy = result.SystemProxy
		return config["inbounds"].([]any)[0].(map[string]any)
	}
	off := false
	// the system proxy is the daemon's to set for its owner (Result.SystemProxy), never the core's: on Windows by
	// default, elsewhere where set, in proxy mode alone
	local := &SystemProxy{Server: "127.0.0.1", Port: 2080}
	for _, c := range []struct {
		platform, mode string
		systemProxy    *bool
		want           map[string]any
		proxy          *SystemProxy
	}{
		{PlatformAndroid, ModeVPN, nil, map[string]any{"interface_name": nil, "auto_route": nil,
			"strict_route": nil}, nil},
		{PlatformWindows, ModeVPN, nil, map[string]any{"interface_name": "Niko", "auto_route": true,
			"strict_route": true}, nil},
		{PlatformWindows, ModeVPN, ptrTo(true), map[string]any{"interface_name": "Niko"}, nil},
		{PlatformLinux, ModeVPN, nil, map[string]any{"interface_name": "niko0", "auto_route": true,
			"strict_route": true}, nil},
		{PlatformAndroid, ModeProxy, nil, map[string]any{"set_system_proxy": nil}, nil},
		{PlatformAndroid, ModeProxy, ptrTo(true), map[string]any{"set_system_proxy": nil}, nil},
		{PlatformWindows, ModeProxy, nil, map[string]any{"set_system_proxy": nil}, local},
		{PlatformWindows, ModeProxy, &off, map[string]any{"set_system_proxy": nil}, nil},
		{PlatformWindows, ModeProxy, ptrTo(true), map[string]any{"set_system_proxy": nil}, local},
		{PlatformLinux, ModeProxy, nil, map[string]any{"set_system_proxy": nil}, nil},
		{PlatformLinux, ModeProxy, ptrTo(true), map[string]any{"set_system_proxy": nil}, local},
	} {
		inbound := build(c.platform, c.mode, c.systemProxy)
		for k, v := range c.want {
			if got := inbound[k]; !reflect.DeepEqual(got, v) {
				t.Errorf("%s, %s mode, system proxy %v: %s %v, want %v", c.platform, c.mode, c.systemProxy, k, got, v)
			}
		}
		if !reflect.DeepEqual(proxy, c.proxy) {
			t.Errorf("%s, %s mode, system proxy %v: the system proxy %+v, want %+v", c.platform, c.mode,
				c.systemProxy, proxy, c.proxy)
		}
	}
	if _, err := Build(Input{Platform: "darwin"}); err == nil {
		t.Error("an unknown platform built")
	}
}

// masterdnsvpn's resolver lines as the TUN leaves them out; one that is no address, not at all.
func TestResolverPrefix(t *testing.T) {
	for line, want := range map[string]string{
		"198.51.100.53": "198.51.100.53/32", "192.0.2.1/30": "192.0.2.0/30", "192.0.2.9:5353": "192.0.2.9/32",
		"192.0.2.9/30:53": "192.0.2.8/30", "2001:db8::1": "2001:db8::1/128", "2001:db8::1/64": "2001:db8::/64",
		"[2001:db8::2]:53": "2001:db8::2/128", "999.1.1.1": "", "[2001:db8::2": "",
	} {
		p, ok := resolverPrefix(line)
		if got := map[bool]string{true: p.String(), false: ""}[ok]; got != want {
			t.Errorf("%q: %q, want %q", line, got, want)
		}
	}
}

// A rule's programs: names, paths, or both as one list of regular expressions, which the core takes as either.
func TestProgramMatch(t *testing.T) {
	for _, c := range []struct {
		programs []string
		want     object
	}{
		{nil, nil},
		{[]string{" ", ""}, nil},
		{[]string{"firefox.exe", " firefox.exe ", "Telegram.exe"}, object{"process_name": []any{"firefox.exe",
			"Telegram.exe"}}},
		{[]string{"/usr/bin/curl", `C:\Tools\curl.exe`}, object{"process_path": []any{"/usr/bin/curl",
			`C:\Tools\curl.exe`}}},
		{[]string{`C:\Program Files\App (x86)\app.exe`, "curl"}, object{"process_path_regex": []any{
			`^C:\\Program Files\\App \(x86\)\\app\.exe$`, `(^|[/\\])curl$`}}},
	} {
		if got := programMatch(c.programs); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: %v, want %v", c.programs, got, c.want)
		}
	}
	re := regexp.MustCompile(programMatch([]string{"curl", "/opt/x"})["process_path_regex"].([]any)[0].(string))
	for path, want := range map[string]bool{"/usr/bin/curl": true, `C:\bin\curl`: true, "curl": true,
		"/usr/bin/xcurl": false, "/usr/bin/curl.exe": false} {
		if re.MatchString(path) != want {
			t.Errorf("curl and %s: %v", path, !want)
		}
	}
}

// The programs through Niko or not (D-RULES-06): a rule ahead of the user's, and with only those through Niko the rest
// direct, its DNS too; nothing for all programs, for none chosen, or on the phone, whose per-app proxy is VpnService's.
func TestProgramsRule(t *testing.T) {
	ss := goldenInput(t, []byte(`{"profile": 1, "profiles": [{"id": 1, "group": 1, "order": 1, "link": "ss-sip002"}],
		"groups": [{"id": 1, "order": 1, "name": "main"}],
		"rules": [{"id": 7, "enabled": true, "userOrder": 1, "domains": "domain:example.org", "outbound": -2}]}`))
	for _, c := range []struct {
		platform, programs string
		mode               int
		first              object
		final, dnsFinal    string
	}{
		{PlatformWindows, "curl.exe", ProgramsOnly, object{"process_name": []any{"curl.exe"}, "outbound": "proxy"},
			"bypass", "dns-direct"},
		{PlatformLinux, "/usr/bin/curl\n", ProgramsExcept, object{"process_path": []any{"/usr/bin/curl"},
			"outbound": "bypass"}, "proxy", "dns-remote"},
		{PlatformWindows, "curl.exe", ProgramsAll, nil, "proxy", "dns-remote"},
		{PlatformWindows, " \n", ProgramsOnly, nil, "proxy", "dns-remote"},
		{PlatformAndroid, "curl.exe", ProgramsOnly, nil, "proxy", "dns-remote"},
	} {
		in := ss
		in.Platform = c.platform
		in.Settings.ServiceMode = ModeProxy
		in.Settings.ProgramsMode, in.Settings.Programs = c.mode, c.programs
		result, err := Build(in)
		if err != nil {
			t.Fatal(err)
		}
		var config struct {
			Route struct {
				Rules []object `json:"rules"`
				Final string   `json:"final"`
			} `json:"route"`
			DNS struct {
				Final string `json:"final"`
			} `json:"dns"`
		}
		if err := json.Unmarshal(result.Config, &config); err != nil {
			t.Fatal(err)
		}
		// the user's first rule is the first after the built-in ones (niko.internal, sniff, the DNS hijacks)
		var first object
		for _, r := range config.Route.Rules {
			if _, ok := r["action"]; !ok {
				first = r
				break
			}
		}
		if c.first == nil {
			c.first = object{"outbound": nil}
		}
		for k, v := range c.first {
			if !reflect.DeepEqual(first[k], v) {
				t.Errorf("%s, %q in mode %d: the first rule's %s %v, want %v", c.platform, c.programs, c.mode, k,
					first[k], v)
			}
		}
		if config.Route.Final != c.final || config.DNS.Final != c.dnsFinal {
			t.Errorf("%s, %q in mode %d: final %s, DNS %s; want %s, %s", c.platform, c.programs, c.mode,
				config.Route.Final, config.DNS.Final, c.final, c.dnsFinal)
		}
	}
}

// CheckDNS takes what the build takes of a DNS setting and refuses what it would refuse.
func TestCheckDNS(t *testing.T) {
	for _, good := range []string{"local", "dhcp://auto", "https://dns.google/dns-query", "1.1.1.1", "2001:db8::1",
		"tls://dns.example:853", "quic://dns.example", "h3://dns.example/dns-query", "# mine\n\ntcp://9.9.9.9\n"} {
		if err := CheckDNS(good); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
	for _, bad := range []string{"", " \n# none", "ftp://dns.example", "udp://1.1.1.1:0", "tcp://dns.example/x",
		"https://user@dns.example/", "local\nsftp://x"} {
		if CheckDNS(bad) == nil {
			t.Errorf("%q taken", bad)
		}
	}
	if s := DesktopSettings(); s.ServiceMode != ModeProxy || s.SystemProxy != nil || s.MixedPort != 2080 {
		t.Errorf("a computer's defaults: %+v", s)
	}
}

// masterdns's "auto" on a computer: its own resolvers each once, bare, in their order, but those its tunnel's sockets
// cannot use; Yandex's only where none is left, as the app's masterdnsResolvers.
func TestMasterDNSResolvers(t *testing.T) {
	for _, c := range []struct {
		system, want []string
	}{
		{[]string{"192.0.2.1", "192.0.2.2", "198.51.100.3"}, []string{"192.0.2.1", "192.0.2.2", "198.51.100.3"}},
		{[]string{" [2001:db8::53] ", "::ffff:192.0.2.1", "192.0.2.1", "2001:db8::53"}, []string{"2001:db8::53", "192.0.2.1"}},
		{[]string{"77.88.8.8", "192.0.2.1"}, []string{"192.0.2.1"}},
		// exact addresses only, three at most: each leaves the TUN's routes
		{[]string{"0.0.0.0/0", "192.0.2.0/24", "2001:db8::/32", "192.0.2.1:53", "[2001:db8::1]:53", "192.0.2.9"},
			[]string{"192.0.2.9"}},
		{[]string{"192.0.2.1", "192.0.2.2", "192.0.2.3", "192.0.2.4", "192.0.2.5"},
			[]string{"192.0.2.1", "192.0.2.2", "192.0.2.3"}},
		{[]string{"127.0.0.53", "::1", "fe80::1", "fe80::1%eth0", "172.19.0.2", "fdfe:dcba:9876::2", "0.0.0.0", "dns.example"},
			[]string{"77.88.8.8", "77.88.8.1"}},
		{nil, []string{"77.88.8.8", "77.88.8.1"}},
	} {
		if got := masterDNSResolvers(c.system); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: %q, want %q", c.system, got, c.want)
		}
	}
}

// masterdns on a computer, what leaves the TUN's routes. Linux in VPN mode: refused, whatever its resolvers. Linux
// in proxy mode and a latency test: no TUN, nothing excluded, any resolvers (the system's own for "auto", the
// profile's even where they are the system's). Windows in VPN mode (strict_route blocks other programs' port 53 off
// the TUN): the system's own, exact, three at most, for the profile run alone; a group's member Yandex's. A config
// without masterdns excludes nothing.
func TestMasterDNSSystemResolversRouted(t *testing.T) {
	system := []string{"10.0.0.1", "10.0.0.0/8", "10.0.0.2", "77.88.8.8", "10.0.0.3", "10.0.0.4", "198.51.100.53"}
	build := func(c string, edit func(in *Input)) (tunnel map[string]any, excluded []any, err error) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(goldenConfigs, c, "input.json"))
		if err != nil {
			t.Fatal(err)
		}
		in := goldenInput(t, raw)
		in.Resolvers = system
		in.Settings.ServiceMode = ModeVPN
		if edit != nil {
			edit(&in)
		}
		result, err := Build(in)
		if err != nil {
			return nil, nil, err
		}
		var config struct {
			Inbounds  []map[string]any `json:"inbounds"`
			Outbounds []map[string]any `json:"outbounds"`
		}
		if err = json.Unmarshal(result.Config, &config); err != nil {
			t.Fatal(err)
		}
		for _, o := range config.Outbounds {
			if o["type"] == "masterdnsvpn" || o["type"] == "dnstt" {
				tunnel = o
			}
		}
		for _, i := range config.Inbounds {
			if i["type"] == "tun" {
				excluded, _ = i["route_exclude_address"].([]any)
			}
		}
		return tunnel, excluded, nil
	}
	check := func(what string, tunnel map[string]any, excluded []any, err error, resolvers, routes []any) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if !reflect.DeepEqual(tunnel["resolvers"], resolvers) || !reflect.DeepEqual(excluded, routes) {
			t.Errorf("%s: resolvers %v, excluded %v; want %v, %v", what, tunnel["resolvers"], excluded, resolvers, routes)
		}
	}
	const auto = "desktop-node-masterdns-auto"
	linux := func(in *Input) { in.Platform = PlatformLinux }
	windows := func(in *Input) { in.Platform = PlatformWindows }
	proxyMode := func(in *Input) { linux(in); in.Settings.ServiceMode = ModeProxy }
	explicit := func(in *Input) {
		nikofmt.Base(in.Profiles[0].Bean).DnsTunnelResolver = ptrTo("198.51.100.53\n203.0.113.53")
	}

	// Linux in VPN mode: refused, "auto", the profile's, behind a local cache or not
	for what, edit := range map[string]func(in *Input){
		"auto":          linux,
		"the profile's": func(in *Input) { linux(in); explicit(in) },
		"a local cache": func(in *Input) { linux(in); in.Resolvers = []string{"127.0.0.1"} },
		"none known":    func(in *Input) { linux(in); in.Resolvers = nil },
	} {
		if _, _, err := build(auto, edit); err == nil || !strings.Contains(err.Error(), "masterdns in VPN mode on Linux") ||
			!strings.Contains(err.Error(), "use proxy mode") {
			t.Errorf("Linux VPN, %s: %v", what, err)
		}
	}
	// Linux in proxy mode, a latency test: no TUN; "auto" the system's own, the profile's kept though one is the system's
	tunnel, excluded, err := build(auto, proxyMode)
	check("Linux proxy, auto", tunnel, excluded, err, []any{"10.0.0.1", "10.0.0.2", "10.0.0.3"}, nil)
	tunnel, excluded, err = build(auto, func(in *Input) { proxyMode(in); explicit(in) })
	check("Linux proxy, the profile's", tunnel, excluded, err, []any{"198.51.100.53", "203.0.113.53"}, nil)
	tunnel, excluded, err = build(auto, func(in *Input) { linux(in); explicit(in); in.ForTest = true })
	check("Linux, a latency test", tunnel, excluded, err, []any{"198.51.100.53", "203.0.113.53"}, nil)
	// Windows, run alone: the system's own, exact, three
	tunnel, excluded, err = build(auto, windows)
	check("Windows, alone", tunnel, excluded, err, []any{"10.0.0.1", "10.0.0.2", "10.0.0.3"},
		[]any{"10.0.0.1/32", "10.0.0.2/32", "10.0.0.3/32"})
	// Windows, a selector group's member: Yandex's, not the network's
	tunnel, excluded, err = build(auto, func(in *Input) { windows(in); in.Groups[0].IsSelector = true })
	check("Windows, a group's member", tunnel, excluded, err, []any{"77.88.8.8", "77.88.8.1"},
		[]any{"77.88.8.8/32", "77.88.8.1/32"})
	// no masterdns (dnstt) in VPN mode on either: nothing leaves the TUN
	for _, platform := range []string{PlatformLinux, PlatformWindows} {
		tunnel, excluded, err = build("desktop-node-dnstt-auto", func(in *Input) { in.Platform = platform })
		if err != nil || tunnel == nil || tunnel["type"] != "dnstt" || excluded != nil {
			t.Errorf("dnstt on %s: %v, excluded %v, %v", platform, tunnel, excluded, err)
		}
	}
}

// Linux in VPN mode, masterdns beside other profiles: a selector's or urltest's member through masterdns left out
// with a warning, the group built of the others; the profile selected through it refused; a rule whose profile goes
// through it left out with a warning (its traffic by the route's final).
func TestMasterDNSLinuxVPNLeftOut(t *testing.T) {
	build := func(edit func(in map[string]any)) (Result, map[string]bool, error) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(goldenConfigs, "desktop-node-masterdns-auto", "input.json"))
		if err != nil {
			t.Fatal(err)
		}
		var in map[string]any
		if err = json.Unmarshal(raw, &in); err != nil {
			t.Fatal(err)
		}
		in["settings"] = map[string]any{"serviceMode": ModeVPN}
		in["profiles"] = append(in["profiles"].([]any),
			map[string]any{"id": 2, "group": 1, "order": 2, "link": "trojan-ws-tls"})
		edit(in)
		if raw, err = json.Marshal(in); err != nil {
			t.Fatal(err)
		}
		result, err := Build(goldenInput(t, raw))
		if err != nil {
			return result, nil, err
		}
		var config struct {
			Outbounds []map[string]any `json:"outbounds"`
			Route     struct {
				Rules []map[string]any `json:"rules"`
			} `json:"route"`
		}
		if err = json.Unmarshal(result.Config, &config); err != nil {
			t.Fatal(err)
		}
		types := map[string]bool{}
		for _, o := range config.Outbounds {
			types[o["type"].(string)] = true
		}
		for _, r := range config.Route.Rules {
			if _, ok := r["process_path"]; ok {
				types["rule"] = true
			}
		}
		return result, types, nil
	}
	group := func(kind string) func(in map[string]any) {
		return func(in map[string]any) {
			in["profile"] = 2
			in["groups"].([]any)[0].(map[string]any)[kind] = true
		}
	}
	for _, kind := range []string{"isSelector", "autoSelect"} {
		result, types, err := build(group(kind))
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if types["masterdnsvpn"] || !types["trojan"] ||
			!slices.Contains(result.Warnings, "masterdns needs proxy mode on Linux: mdns-strict") {
			t.Errorf("%s: outbounds %v, warnings %q", kind, types, result.Warnings)
		}
	}
	// the profile selected goes through masterdns: refused, group or not
	for name, edit := range map[string]func(in map[string]any){
		"alone":      func(in map[string]any) {},
		"in a group": func(in map[string]any) { group("isSelector")(in); in["profile"] = 1 },
		"in urltest": func(in map[string]any) { group("autoSelect")(in); in["profile"] = 1 },
	} {
		if _, _, err := build(edit); err == nil || !strings.Contains(err.Error(), "use proxy mode") {
			t.Errorf("selected, %s: %v", name, err)
		}
	}
	// a rule through masterdns: blocked (fail closed), the rest built; with programs only (the route's final direct)
	// as well, never by the final
	rule := []any{map[string]any{"id": 1, "name": "curl via mdns", "enabled": true, "userOrder": 1,
		"programs": []any{"/usr/bin/curl"}, "outbound": 1}}
	for name, settings := range map[string]map[string]any{
		"all programs":  {"serviceMode": ModeVPN},
		"programs only": {"serviceMode": ModeVPN, "programsMode": ProgramsOnly, "programs": "/usr/bin/firefox"},
	} {
		result, types, err := build(func(in map[string]any) {
			in["profile"] = 2
			in["settings"] = settings
			in["rules"] = rule
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var config struct {
			Route struct {
				Rules []map[string]any `json:"rules"`
				Final string           `json:"final"`
			} `json:"route"`
		}
		if err = json.Unmarshal(result.Config, &config); err != nil {
			t.Fatal(err)
		}
		var curl map[string]any
		for _, r := range config.Route.Rules {
			if paths, _ := r["process_path"].([]any); slices.Contains(paths, any("/usr/bin/curl")) {
				curl = r
			}
		}
		if types["masterdnsvpn"] || !types["trojan"] || curl == nil || curl["action"] != "reject" || curl["outbound"] != nil ||
			!reflect.DeepEqual(result.Warnings, []string{"rule blocked until proxy mode on Linux (masterdns): curl via mdns"}) {
			t.Errorf("a rule, %s: outbounds %v, its route rule %v (final %s), warnings %q", name, types, curl,
				config.Route.Final, result.Warnings)
		}
	}
	// the same in proxy mode: the rule and its masterdns kept
	result, types, err := build(func(in map[string]any) {
		in["profile"] = 2
		in["settings"] = map[string]any{"serviceMode": ModeProxy}
		in["rules"] = []any{map[string]any{"id": 1, "name": "curl via mdns", "enabled": true, "userOrder": 1,
			"programs": []any{"/usr/bin/curl"}, "outbound": 1}}
	})
	if err != nil || !types["masterdnsvpn"] || !types["rule"] || len(result.Warnings) > 0 {
		t.Errorf("a rule in proxy mode: %v, outbounds %v, warnings %q", err, types, result.Warnings)
	}
}
