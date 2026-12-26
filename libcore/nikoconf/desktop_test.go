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
// told anything; <platform>-system-proxy.json the system proxy it gave for the daemon to set, where it gave one;
// <platform>-slipstream.json the slipstream clients it gave for the daemon to run, where it gave any (their arguments
// and ports, whose key each signs with: no key). NIKO_GOLDEN_UPDATE=1 writes them, as the app's golden tests do;
// without it each must be there and the same by meaning. Each is also a config the core reads, with the registries its
// daemon has.
var desktopCases = []string{"dns-tunnel-dnstt-noauth", "dns-tunnel-masterdns-noauth", "group-selector", "honest-connect-enforced",
	"lan-access-bypass-domain", "lan-access-proxy-no-password", "rules-enforce-all", "rules-enforce-apps", "rules-enforce-switches-none",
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
				for _, name := range []string{p + ".json", p + "-warnings.json", p + "-system-proxy.json",
					p + "-slipstream.json"} {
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
			// the slipstream clients the daemon runs beside the core, where the build gives any
			var clients []byte
			if len(result.Slipstream) > 0 {
				if clients, err = json.MarshalIndent(result.Slipstream, "", "  "); err != nil {
					t.Fatal(err)
				}
			}
			checkSnapshot(t, filepath.Join(dir, platform+"-slipstream.json"), clients, update)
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

// Access from the LAN: the port open to the network always asks for a login (with no password set the app's own
// alone), and what another device sends to this computer's own 127.0.0.1 through it is refused above every rule that
// routes; on 127.0.0.1 alone, as before. ConfigInputTest's lanAccessAlwaysAsksForALogin and lanAccessKeepsOffThisDevice.
func TestLanAccess(t *testing.T) {
	ss := goldenInput(t, []byte(`{"profile": 1, "profiles": [{"id": 1, "group": 1, "order": 1, "link": "ss-sip002"}],
		"groups": [{"id": 1, "order": 1, "name": "main"}],
		"rules": [{"id": 1, "name": "lan", "enabled": true, "ip": "127.0.0.0/8", "outbound": -1}]}`))
	for _, c := range []struct {
		name            string
		mode            string
		lan, noAuth     bool
		password        string
		listen          string
		users           []string
		guard, resolved bool
	}{
		{"proxy, local", ModeProxy, false, false, "", "127.0.0.1", nil, false, false},
		{"VPN without a password, local", ModeVPN, false, true, "", "127.0.0.1", nil, false, false},
		{"proxy, LAN", ModeProxy, true, false, "", "0.0.0.0", []string{localProxyUser}, true, true},
		{"proxy, LAN, a password", ModeProxy, true, false, "my-pass", "0.0.0.0", []string{localProxyUser, "user"},
			true, false},
		{"VPN without a password, LAN", ModeVPN, true, true, "", "0.0.0.0", []string{localProxyUser}, true, false},
		{"VPN, LAN, a password", ModeVPN, true, false, "my-pass", "0.0.0.0", []string{localProxyUser, "user"}, true,
			false},
		// VPN mode with nothing set up for the port: it stays closed, and no rule names it
		{"VPN, LAN, no port", ModeVPN, true, false, "", "", nil, false, false},
	} {
		in := ss
		in.Platform = PlatformWindows
		in.Settings.ServiceMode, in.Settings.AllowAccess = c.mode, c.lan
		in.Settings.LocalProxyNoAuthInVpn, in.Settings.Secrets.MixedPassword = c.noAuth, c.password
		in.Settings.Secrets.LocalProxyPassword = "app-pass"
		in.Settings.ResolveDestination, in.Settings.BypassLanInCore = c.resolved, true
		result, err := Build(in)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var config struct {
			Inbounds []map[string]any `json:"inbounds"`
			Route    struct {
				Rules []map[string]any `json:"rules"`
			} `json:"route"`
		}
		if err := json.Unmarshal(result.Config, &config); err != nil {
			t.Fatal(err)
		}
		listen, users := "", []string(nil)
		for _, inbound := range config.Inbounds {
			if inbound["tag"] != tagMixed {
				continue
			}
			listen, _ = inbound["listen"].(string)
			list, _ := inbound["users"].([]any)
			for _, u := range list {
				users = append(users, u.(map[string]any)["username"].(string))
			}
		}
		if listen != c.listen || !reflect.DeepEqual(users, c.users) {
			t.Errorf("%s: listens on %q with the users %q, want %q with %q", c.name, listen, users, c.listen, c.users)
		}
		rules := config.Route.Rules
		if !c.guard {
			for _, rule := range rules {
				if rule["type"] == "logical" {
					t.Errorf("%s: %v, want no guard", c.name, rule)
				}
			}
			continue
		}
		// above every rule: an address of this device, localhost's names
		guard := asJSON(t, lanLoopbackGuard())
		if !reflect.DeepEqual(rules[0], guard) {
			t.Errorf("%s: %v first, want the guard", c.name, rules[0])
		}
		resolves, direct := 0, 0
		for i, rule := range rules {
			// a name has its addresses: the guard again
			if rule["action"] == "resolve" && rule["type"] != "logical" {
				resolves++
				if !reflect.DeepEqual(rules[i+1], guard) {
					t.Errorf("%s: %v after a resolve, want the guard", c.name, rules[i+1])
				}
			}
			// sent directly: what the rule matches is resolved as a direct connection resolves, checked, and its
			// UDP kept to the one destination
			if rule["outbound"] != tagBypass && rule["outbound"] != tagDirect {
				continue
			}
			direct++
			match := map[string]any{}
			for name, value := range rule {
				if name != "outbound" {
					match[name] = value
				}
			}
			from := map[string]any{"source_ip_cidr": []any{"127.0.0.0/8", "::1/128"}, "invert": true}
			want := []map[string]any{
				{"type": "logical", "mode": "and", "action": "resolve", "server": "dns-direct", "strategy": "ipv4_only",
					"rules": []any{match,
						map[string]any{"inbound": []any{tagMixed}}, from}},
				guard,
				{"type": "logical", "mode": "and", "action": "route-options", "udp_connect": true, "rules": []any{match,
					map[string]any{"inbound": []any{tagMixed}, "network": []any{"udp"}}, from}},
			}
			if i < 3 || !reflect.DeepEqual(rules[i-3:i], want) {
				t.Errorf("%s: above %v:\n%v\nwant\n%v", c.name, rule, rules[max(i-3, 0):i], want)
			}
		}
		if wantResolves := map[bool]int{true: 1}[c.resolved]; resolves != wantResolves || direct != 2 {
			t.Errorf("%s: %d resolves and %d rules that send directly, want %d and the LAN's and the user's", c.name,
				resolves, direct, wantResolves)
		}
	}
}

// asJSON is v as the config's JSON reads back.
func asJSON(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err = json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// guardLanDirect on a finished config: which rules send directly, and what of a rule is its match.
func TestGuardLanDirect(t *testing.T) {
	parse := func(text string) object {
		var o object
		if err := json.Unmarshal([]byte(text), &o); err != nil {
			t.Fatal(err)
		}
		return o
	}
	config := parse(`{
		"outbounds": [
			{"type": "selector", "tag": "proxy", "outbounds": ["a", "b"]},
			{"type": "vless", "tag": "a"}, {"type": "vless", "tag": "b"},
			{"type": "direct", "tag": "direct"}, {"type": "direct", "tag": "bypass"},
			{"type": "selector", "tag": "either", "outbounds": ["a", "bypass"]},
			{"type": "urltest", "tag": "nested", "outbounds": ["either"]}
		],
		"route": {
			"default_domain_resolver": {"server": "dns-direct", "strategy": "ipv4_only"},
			"rules": [
				{"inbound": ["mixed-in"], "action": "sniff"},
				{"inbound": "mixed-in", "network": ["udp"], "action": "resolve", "strategy": "prefer_ipv4"},
				{"domain_suffix": [".example.org"], "outbound": "a"},
				{"domain_suffix": [".example.ru"], "outbound": "bypass", "tls_fragment": true, "udp_timeout": "1m"},
				{"inbound": ["tun-in"], "ip_is_private": true, "outbound": "bypass"},
				{"inbound": ["tun-in"], "invert": true, "port": [22], "action": "route", "outbound": "direct"},
				{"type": "logical", "mode": "or", "rules": [{"port": [993]}, {"domain_regex": ["^mail\\."]}],
					"outbound": "nested", "override_port": 993},
				{"domain": ["blocked.example"], "action": "reject"},
				{"domain": ["options.example"], "action": "route-options", "outbound": "bypass"}
			],
			"final": "either"
		}
	}`)
	guardLanDirect(config)
	from := `{"source_ip_cidr": ["127.0.0.0/8", "::1/128"], "invert": true}`
	guard := `{"type": "logical", "mode": "and", "action": "reject", "rules": [{"inbound": ["mixed-in"],
		"ip_cidr": ["127.0.0.0/8", "::1/128", "0.0.0.0/32", "::/128", "::ffff:127.0.0.0/104", "::ffff:0.0.0.0/128"],
		"domain": ["localhost"], "domain_suffix": [".localhost"]}, ` + from + `]}`
	triple := func(match string) string {
		return `{"type": "logical", "mode": "and", "action": "resolve", "server": "dns-direct", "strategy": "ipv4_only",
			"rules": [` + match + `{"inbound": ["mixed-in"]}, ` + from + `]}, ` + guard + `,
			{"type": "logical", "mode": "and", "action": "route-options", "udp_connect": true,
			"rules": [` + match + `{"inbound": ["mixed-in"], "network": ["udp"]}, ` + from + `]}`
	}
	want := parse(`{"rules": [` + guard + `,
		{"inbound": ["mixed-in"], "action": "sniff"},
		{"inbound": "mixed-in", "network": ["udp"], "action": "resolve", "strategy": "prefer_ipv4"}, ` + guard + `,
		{"domain_suffix": [".example.org"], "outbound": "a"}, ` +
		triple(`{"domain_suffix": [".example.ru"]}, `) + `,
		{"domain_suffix": [".example.ru"], "outbound": "bypass", "tls_fragment": true, "udp_timeout": "1m"},
		{"inbound": ["tun-in"], "ip_is_private": true, "outbound": "bypass"}, ` +
		triple(`{"inbound": ["tun-in"], "invert": true, "port": [22]}, `) + `,
		{"inbound": ["tun-in"], "invert": true, "port": [22], "action": "route", "outbound": "direct"}, ` +
		triple(`{"type": "logical", "mode": "or", "rules": [{"port": [993]}, {"domain_regex": ["^mail\\."]}]}, `) + `,
		{"type": "logical", "mode": "or", "rules": [{"port": [993]}, {"domain_regex": ["^mail\\."]}],
			"outbound": "nested", "override_port": 993},
		{"domain": ["blocked.example"], "action": "reject"},
		{"domain": ["options.example"], "action": "route-options", "outbound": "bypass"}, ` +
		triple(``) + `]}`)["rules"]
	if got := asJSON(t, config["route"])["rules"]; !reflect.DeepEqual(got, want) {
		gotText, _ := json.MarshalIndent(got, "", " ")
		wantText, _ := json.MarshalIndent(want, "", " ")
		t.Errorf("the rules:\n%s\nwant\n%s", gotText, wantText)
	}

	// to the proxy alone: the guard above the rules, and nothing more; the first outbound is the final one
	config = parse(`{"outbounds": [{"type": "vless", "tag": "proxy"}, {"type": "direct", "tag": "bypass"}],
		"route": {"rules": [{"domain": ["example.org"], "outbound": "proxy"}]}}`)
	guardLanDirect(config)
	want = parse(`{"rules": [` + guard + `, {"domain": ["example.org"], "outbound": "proxy"}]}`)["rules"]
	if got := asJSON(t, config["route"])["rules"]; !reflect.DeepEqual(got, want) {
		t.Errorf("to the proxy alone: %v", got)
	}
	config = parse(`{"outbounds": [{"type": "direct", "tag": "only"}], "route": {}}`)
	guardLanDirect(config)
	if got := asJSON(t, config["route"])["rules"].([]any); len(got) != 4 {
		t.Errorf("a direct outbound first: %v", got)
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
		if got := programMatch(c.programs, false); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: %v, want %v", c.programs, got, c.want)
		}
	}
	// on Windows without the ".exe", and in any case
	if got, want := programMatch([]string{"chrome", "Edge.EXE", "chrome.exe"}, true), (object{"process_name": []any{
		"chrome.exe", "Edge.EXE"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("Windows: %v, want %v", got, want)
	}
	either := programMatch([]string{"chrome", `C:\Tools\Curl.exe`}, true)["process_path_regex"].([]any)
	for i, path := range []string{`C:\Program Files\Chrome.exe`, `c:\tools\curl.exe`} {
		if !regexp.MustCompile(either[i].(string)).MatchString(path) {
			t.Errorf("Windows: %v does not match %s", either[i], path)
		}
	}
	re := regexp.MustCompile(programMatch([]string{"curl", "/opt/x"}, false)["process_path_regex"].([]any)[0].(string))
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
		// exact addresses only, three at most
		{[]string{"0.0.0.0/0", "192.0.2.0/24", "2001:db8::/32", "192.0.2.1:53", "[2001:db8::1]:53", "192.0.2.9"},
			[]string{"192.0.2.9"}},
		{[]string{"192.0.2.1", "192.0.2.2", "192.0.2.3", "192.0.2.4", "192.0.2.5"},
			[]string{"192.0.2.1", "192.0.2.2", "192.0.2.3"}},
		{[]string{"127.0.0.53", "::1", "fe80::1", "fe80::1%eth0", "172.19.0.2", "fdfe:dcba:9876::2", "0.0.0.0", "dns.example"},
			[]string{"77.88.8.8", "77.88.8.1"}},
		{nil, []string{"77.88.8.8", "77.88.8.1"}},
	} {
		if got := masterDNSResolvers(c.system, nil); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: %q, want %q", c.system, got, c.want)
		}
	}
}

// masterdns on a computer in VPN mode, Linux and Windows alike: built, its resolvers "auto" the system's own (exact,
// three at most) for the profile run alone and a group's member as well, the profile's kept though one is the
// system's; none leaves the TUN's routes (the core binds the tunnel's sockets to the uplink), behind a local cache
// too. Proxy mode and a latency test: the same resolvers, no TUN.
func TestMasterDNSVPN(t *testing.T) {
	system := []string{"10.0.0.1", "10.0.0.0/8", "10.0.0.2", "77.88.8.8", "10.0.0.3", "10.0.0.4", "198.51.100.53"}
	build := func(edit func(in *Input)) (tunnel map[string]any, tun map[string]any) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(goldenConfigs, "desktop-node-masterdns-auto", "input.json"))
		if err != nil {
			t.Fatal(err)
		}
		in := goldenInput(t, raw)
		in.Resolvers = system
		in.Settings.ServiceMode = ModeVPN
		edit(&in)
		result, err := Build(in)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Warnings) > 0 {
			t.Errorf("warnings %q", result.Warnings)
		}
		var config struct {
			Inbounds  []map[string]any `json:"inbounds"`
			Outbounds []map[string]any `json:"outbounds"`
		}
		if err = json.Unmarshal(result.Config, &config); err != nil {
			t.Fatal(err)
		}
		for _, o := range config.Outbounds {
			if o["type"] == "masterdnsvpn" {
				tunnel = o
			}
		}
		for _, i := range config.Inbounds {
			if i["type"] == "tun" {
				tun = i
			}
		}
		return tunnel, tun
	}
	explicit := func(in *Input) {
		nikofmt.Base(in.Profiles[0].Bean).DnsTunnelResolver = ptrTo("198.51.100.53\n203.0.113.53")
	}
	systems := []any{"10.0.0.1", "10.0.0.2", "10.0.0.3"}
	for _, platform := range []string{PlatformLinux, PlatformWindows} {
		for _, c := range []struct {
			name      string
			edit      func(in *Input)
			resolvers []any
			vpn       bool
		}{
			{"auto", func(in *Input) {}, systems, true},
			{"a group's member", func(in *Input) { in.Groups[0].IsSelector = true }, systems, true},
			{"in urltest", func(in *Input) { in.Groups[0].AutoSelect = true }, systems, true},
			{"the profile's", explicit, []any{"198.51.100.53", "203.0.113.53"}, true},
			{"a local cache", func(in *Input) { in.Resolvers = []string{"127.0.0.1", "127.0.0.53"} },
				[]any{"77.88.8.8", "77.88.8.1"}, true},
			{"proxy mode", func(in *Input) { in.Settings.ServiceMode = ModeProxy }, systems, false},
			{"a latency test", func(in *Input) { explicit(in); in.ForTest = true },
				[]any{"198.51.100.53", "203.0.113.53"}, false},
		} {
			tunnel, tun := build(func(in *Input) { in.Platform = platform; c.edit(in) })
			if tunnel == nil || !reflect.DeepEqual(tunnel["resolvers"], c.resolvers) {
				t.Errorf("%s, %s: the tunnel %v, want resolvers %v", platform, c.name, tunnel, c.resolvers)
			}
			if (tun != nil) != c.vpn {
				t.Errorf("%s, %s: the TUN %v", platform, c.name, tun)
			}
			for key := range tun {
				if strings.Contains(key, "route_exclude") {
					t.Errorf("%s, %s: the TUN's %s %v", platform, c.name, key, tun[key])
				}
			}
		}
	}
}

// masterdns in VPN mode beside other profiles, Linux and Windows: a selector's or urltest's member through masterdns
// in the group, the profile selected through it built, a rule whose profile goes through it routed to that profile;
// no warnings.
func TestMasterDNSVPNGroupsAndRules(t *testing.T) {
	build := func(platform string, edit func(in map[string]any)) (Result, map[string]any, []map[string]any) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(goldenConfigs, "desktop-node-masterdns-auto", "input.json"))
		if err != nil {
			t.Fatal(err)
		}
		var in map[string]any
		if err = json.Unmarshal(raw, &in); err != nil {
			t.Fatal(err)
		}
		in["platform"] = platform
		in["settings"] = map[string]any{"serviceMode": ModeVPN}
		in["profiles"] = append(in["profiles"].([]any),
			map[string]any{"id": 2, "group": 1, "order": 2, "link": "trojan-ws-tls"})
		edit(in)
		if raw, err = json.Marshal(in); err != nil {
			t.Fatal(err)
		}
		result, err := Build(goldenInput(t, raw))
		if err != nil {
			t.Fatalf("%s: %v", platform, err)
		}
		if len(result.Warnings) > 0 {
			t.Errorf("%s: warnings %q", platform, result.Warnings)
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
		// the outbounds by tag
		tags := map[string]any{}
		for _, o := range config.Outbounds {
			tags[o["tag"].(string)] = o
		}
		return result, tags, config.Route.Rules
	}
	// the masterdns hop's outbound: the one whose detour is a masterdnsvpn
	throughMasterDNS := func(tags map[string]any, tag any) bool {
		o, _ := tags[tag.(string)].(map[string]any)
		detour, _ := o["detour"].(string)
		inner, _ := tags[detour].(map[string]any)
		return inner != nil && inner["type"] == "masterdnsvpn"
	}
	group := func(kind string, selected int) func(in map[string]any) {
		return func(in map[string]any) {
			in["profile"] = selected
			in["groups"].([]any)[0].(map[string]any)[kind] = true
		}
	}
	for _, platform := range []string{PlatformLinux, PlatformWindows} {
		for _, kind := range []string{"isSelector", "autoSelect"} {
			for _, selected := range []int{1, 2} {
				_, tags, _ := build(platform, group(kind, selected))
				members, _ := tags[tagProxy].(map[string]any)["outbounds"].([]any)
				if len(members) != 2 || !slices.ContainsFunc(members, func(m any) bool { return throughMasterDNS(tags, m) }) {
					t.Errorf("%s, %s, profile %d selected: the group %v", platform, kind, selected, members)
				}
			}
		}
		// the profile alone
		if _, tags, _ := build(platform, func(in map[string]any) {}); !slices.ContainsFunc(mapKeys(tags),
			func(tag string) bool { return throughMasterDNS(tags, tag) }) {
			t.Errorf("%s, alone: no hop through masterdns in %v", platform, mapKeys(tags))
		}
		// a rule through masterdns, with programs only as well (the route's final direct): its profile's outbound
		for name, settings := range map[string]map[string]any{
			"all programs":  {"serviceMode": ModeVPN},
			"programs only": {"serviceMode": ModeVPN, "programsMode": ProgramsOnly, "programs": "/usr/bin/firefox"},
		} {
			_, tags, rules := build(platform, func(in map[string]any) {
				in["profile"] = 2
				in["settings"] = settings
				in["rules"] = []any{map[string]any{"id": 1, "name": "curl via mdns", "enabled": true, "userOrder": 1,
					"programs": []any{"/usr/bin/curl"}, "outbound": 1}}
			})
			var curl map[string]any
			for _, r := range rules {
				if paths, _ := r["process_path"].([]any); slices.Contains(paths, any("/usr/bin/curl")) {
					curl = r
				}
			}
			if curl == nil || curl["action"] == "reject" || curl["outbound"] == nil || !throughMasterDNS(tags, curl["outbound"]) {
				t.Errorf("%s, a rule, %s: its route rule %v", platform, name, curl)
			}
		}
	}
}

func mapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// ConfigInputTest's ruleSetDownloadsToTheLanDirectlyWithBypassLan: with the phone's «Local network directly» the app's
// rule-set downloads (RuleSetsInbound) go to a LAN address directly, above the user's rules, as an app's connection to
// it goes around the VPN. Not in proxy mode, not without the setting, not in an export, not on a computer (its LAN
// direct is BypassLanInCore's rule, which takes the service's downloads as the rest).
func TestRuleSetDownloadsToTheLanWithBypassLan(t *testing.T) {
	ss := goldenInput(t, []byte(`{"profile": 1, "profiles": [{"id": 1, "group": 1, "order": 1, "link": "ss-sip002"}],
		"groups": [{"id": 1, "order": 1, "name": "main"}],
		"rules": [{"id": 1, "enabled": true, "userOrder": 1, "ip": "192.168.1.0/24", "outbound": 0}]}`))
	for _, c := range []struct {
		name     string
		change   func(*Input)
		expected bool
	}{
		{"VPN", func(in *Input) { in.Settings.BypassLan = true }, true},
		{"off", func(*Input) {}, false},
		{"proxy mode", func(in *Input) { in.Settings.BypassLan, in.Settings.ServiceMode = true, ModeProxy }, false},
		{"export", func(in *Input) { in.Settings.BypassLan, in.ForExport = true, true }, false},
		{"a computer", func(in *Input) { in.Settings.BypassLan, in.Platform = true, PlatformWindows }, false},
	} {
		in := ss
		c.change(&in)
		result, err := Build(in)
		if err != nil {
			t.Fatal(err)
		}
		var config struct {
			Route struct {
				Rules []object `json:"rules"`
			} `json:"route"`
		}
		if err := json.Unmarshal(result.Config, &config); err != nil {
			t.Fatal(err)
		}
		at, users := -1, -1
		for i, r := range config.Route.Rules {
			if inbound, _ := json.Marshal(r["inbound"]); string(inbound) == `["rule-sets-in"]` {
				if r["ip_is_private"] != true || r["outbound"] != "bypass" || at != -1 {
					t.Fatalf("%s: %v", c.name, r)
				}
				at = i
			}
			if cidr, _ := json.Marshal(r["ip_cidr"]); string(cidr) == `["192.168.1.0/24"]` {
				users = i
			}
		}
		if (at != -1) != c.expected || at != -1 && (users == -1 || at > users) {
			t.Fatalf("%s: the rule at %d, the user's at %d", c.name, at, users)
		}
	}
}

// The signed lists' resolvers follow the computer's own, each once, a port kept where it is not 53, Yandex's never among
// them; Yandex's alone stand in where there is neither; slipstream takes the first four.
func TestMasterDNSResolversBehindTheSystemsFromTheLists(t *testing.T) {
	for _, c := range []struct {
		name           string
		system, public []string
		want           []string
	}{
		{"behind", []string{"192.0.2.1"}, []string{"198.51.100.1", "198.51.100.2:5353", "[2001:db8::7]:5353", "2001:db8::8"},
			[]string{"192.0.2.1", "198.51.100.1", "198.51.100.2:5353", "[2001:db8::7]:5353", "2001:db8::8"}},
		{"once", []string{"192.0.2.1", "198.51.100.1"}, []string{"198.51.100.1", "192.0.2.1", "198.51.100.1:53"},
			[]string{"192.0.2.1", "198.51.100.1"}},
		{"none of the system's", nil, []string{"198.51.100.1"}, []string{"198.51.100.1"}},
		{"yandex's never among them", []string{"192.0.2.1"}, []string{"77.88.8.8", "198.51.100.1"}, []string{"192.0.2.1", "198.51.100.1"}},
		{"yandex's where nothing else", nil, []string{"77.88.8.8", "77.88.8.1"}, []string{"77.88.8.8", "77.88.8.1"}},
		{"what the tunnel cannot use is left out", nil, []string{"127.0.0.1", "fe80::1", "172.19.0.2", "198.51.100.5/24", "name", "198.51.100.1"},
			[]string{"198.51.100.1"}},
		{"a port is the lists' alone", []string{"192.0.2.1:5353"}, nil, []string{"77.88.8.8", "77.88.8.1"}},
		{"eight at most", nil, []string{"198.51.100.1", "198.51.100.2", "198.51.100.3", "198.51.100.4", "198.51.100.5", "198.51.100.6",
			"198.51.100.7", "198.51.100.8", "198.51.100.9"},
			[]string{"198.51.100.1", "198.51.100.2", "198.51.100.3", "198.51.100.4", "198.51.100.5", "198.51.100.6", "198.51.100.7", "198.51.100.8"}},
	} {
		if got := masterDNSResolvers(c.system, c.public); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	// slipstream: the first four, a path each; its own pick joins the computer's
	got := slipstreamResolvers([]string{"192.0.2.1", "192.0.2.2", "192.0.2.3"}, []string{"198.51.100.1", "198.51.100.2"})
	if want := []string{"192.0.2.1", "192.0.2.2", "192.0.2.3", "198.51.100.1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
	// and every one is a resolver the tunnels take
	for _, r := range masterDNSResolvers(nil, []string{"198.51.100.2:5353", "[2001:db8::7]:5353", "2001:db8::8"}) {
		if !masterDNSResolver.MatchString(r) || !slipResolver.MatchString(r) {
			t.Errorf("%q is not taken", r)
		}
	}
}

// TestDesktopEnforcedNamesOff: on a computer a rule a subscription enforces by a set of names keeps the sniff of every
// connection (HonestSystemDNS), the system's own encrypted DNS not being the build's to tell; the phone's config of
// the same input keeps honest connect, and so does a computer's without a plan or with one by addresses alone.
func TestDesktopEnforcedNamesOff(t *testing.T) {
	if got := desktopEnforcedNamesOff(""); got != HonestSystemDNS {
		t.Errorf("nothing else: %q", got)
	}
	if got := desktopEnforcedNamesOff(HonestProxyMode); got != HonestProxyMode {
		t.Errorf("the proxy mode: %q", got)
	}
	read := func(name string) []byte {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(goldenConfigs, name, "input.json"))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	buildRaw := func(raw []byte, platform string) Result {
		t.Helper()
		in := goldenInput(t, raw)
		in.Platform = platform
		in.ForTest = false
		result, err := Build(in)
		if err != nil {
			t.Fatalf("for %q: %v", platform, err)
		}
		return result
	}
	build := func(name, platform string) Result { t.Helper(); return buildRaw(read(name), platform) }
	// the plan of honest-connect-enforced with its set of addresses alone (own:office, no names)
	var addresses map[string]any
	if err := json.Unmarshal(read("honest-connect-enforced"), &addresses); err != nil {
		t.Fatal(err)
	}
	enforce := addresses["enforce"].(map[string]any)
	var kept []any
	for _, rule := range enforce["rules"].([]any) {
		if rule.(map[string]any)["set"] == "own:office" {
			kept = append(kept, rule)
		}
	}
	if len(kept) != 1 {
		t.Fatalf("own:office: %d rules", len(kept))
	}
	enforce["rules"] = kept
	addressesRaw, err := json.Marshal(addresses)
	if err != nil {
		t.Fatal(err)
	}
	for _, platform := range []string{PlatformWindows, PlatformLinux} {
		if got := build("honest-connect-enforced", platform).HonestOff; got != HonestSystemDNS {
			t.Errorf("%s, the node's rules by names: %q", platform, got)
		}
		if got := build("honest-connect-names-by-fakedns", platform).HonestOff; got != "" {
			t.Errorf("%s, no plan: %q", platform, got)
		}
		if got := buildRaw(addressesRaw, platform).HonestOff; got != "" {
			t.Errorf("%s, the node's rules by addresses alone: %q", platform, got)
		}
	}
	if got := build("honest-connect-enforced", "").HonestOff; got != "" {
		t.Errorf("the phone's: %q", got)
	}
}

// The user's own resolvers for the tunnels whose link leaves them to the client: before the build's pick, a profile's
// kept, slipstream's exact and four at most.
func TestOwnTunnelResolvers(t *testing.T) {
	own := DesktopSettings()
	own.DnsttResolver = "tcp://192.0.2.7"
	own.MasterDNSResolvers = "# mine\n198.51.100.0/30\n192.0.2.1:5353\n[2001:db8::1]\n192.0.2.2\n192.0.2.3\n192.0.2.4"
	networks := own
	networks.MasterDNSResolvers = "198.51.100.0/30"
	for _, c := range []struct {
		name, engine, resolver, want string
		settings                     Settings
	}{
		{"dnstt", dnsTunnelDNSTT, "auto", "tcp://192.0.2.7", own},
		{"dnstt's profile", dnsTunnelDNSTT, "udp://192.0.2.9", "udp://192.0.2.9", own},
		{"dnstt, auto", dnsTunnelDNSTT, "auto", dnsttDefaultResolver, DesktopSettings()},
		{"dnstt, none", dnsTunnelDNSTT, "auto", dnsttDefaultResolver, DefaultSettings()},
		{"masterdns", dnsTunnelMasterDNS, "auto",
			"198.51.100.0/30\n192.0.2.1:5353\n2001:db8::1\n192.0.2.2\n192.0.2.3\n192.0.2.4", own},
		{"masterdns, auto", dnsTunnelMasterDNS, "auto", "10.0.0.1", DesktopSettings()},
		{"slipstream", dnsTunnelSlipstream, "auto", "192.0.2.1:5353\n2001:db8::1\n192.0.2.2\n192.0.2.3", own},
		{"slipstream, networks alone", dnsTunnelSlipstream, "auto", "10.0.0.1", networks},
	} {
		b := &builder{desktop: true, in: Input{Settings: c.settings, Resolvers: []string{"10.0.0.1"}}}
		got := b.clientResolvers(dnsTunnel{engine: c.engine, resolver: c.resolver, domain: "t.example"})
		if got.resolver != c.want {
			t.Errorf("%s: %q, want %q", c.name, got.resolver, c.want)
		}
	}
}

// A profile that is a config of its own is built as it is: honest connect changes nothing in it, and says so.
func TestHonestOffOfAConfig(t *testing.T) {
	kind, text := 0, `{"outbounds":[]}`
	in := Input{Settings: DesktopSettings(), Platform: PlatformLinux, Profile: 1, Groups: []Group{{ID: 1}},
		Profiles: []Profile{{ID: 1, Group: 1, Bean: &nikofmt.ConfigBean{Type: &kind, Config: &text}}}}
	for _, c := range []struct {
		on, test bool
		want     HonestOff
	}{{true, false, HonestCustomJSON}, {false, false, ""}, {true, true, ""}} {
		in.Settings.HonestConnect, in.ForTest = c.on, c.test
		result, err := Build(in)
		if err != nil || string(result.Config) != text || result.HonestOff != c.want {
			t.Errorf("%+v: %q %s %v", c, result.HonestOff, result.Config, err)
		}
	}
}
