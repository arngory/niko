package nikoconf

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"libcore/nikofmt"
)

func TestParseForward(t *testing.T) {
	for text, want := range map[string]Forward{
		"tcp:2222=host.example:22":          {ForwardTCP, 2222, "host.example", 22, false},
		"udp:5353=192.0.2.53:53":            {ForwardUDP, 5353, "192.0.2.53", 53, false},
		"both:5354=[2001:db8::53]:53":       {ForwardBoth, 5354, "2001:db8::53", 53, false},
		" UDP:65535=Host_1.Example.:65535 ": {ForwardUDP, 65535, "host_1.example", 65535, false},
		"tcp:1024=[::ffff:192.0.2.1]:1":     {ForwardTCP, 1024, "192.0.2.1", 1, false},
		"tcp:8443=xn--e1afmkfd.example:443": {ForwardTCP, 8443, "xn--e1afmkfd.example", 443, false},
		"both:51820=198.51.100.7:51820":     {ForwardBoth, 51820, "198.51.100.7", 51820, false},
		// the word that a UDP forward is every local user's
		"udp:5353=192.0.2.53:53 any-local-user":       {ForwardUDP, 5353, "192.0.2.53", 53, true},
		" both:5354=192.0.2.53:53 \t Any-Local-User ": {ForwardBoth, 5354, "192.0.2.53", 53, true},
	} {
		got, err := ParseForward(text)
		if err != nil || got != want {
			t.Errorf("%q: %+v %v, want %+v", text, got, err, want)
			continue
		}
		// a forward's own line reads as the forward
		if again, err := ParseForward(got.String()); err != nil || again != got {
			t.Errorf("%q: its line %q reads as %+v %v", text, got, again, err)
		}
	}
	for text, why := range map[string]string{
		"":                               "not tcp|udp|both:PORT=HOST:PORT",
		"tcp:2222":                       "not tcp|udp|both:PORT=HOST:PORT",
		"2222=host.example:22":           "not tcp|udp|both:PORT=HOST:PORT",
		"sctp:2222=host.example:22":      "tcp, udp or both",
		"tcp:0.0.0.0:2222=192.0.2.1:22":  "listens on 127.0.0.1 alone",
		"tcp:[::]:2222=192.0.2.1:22":     "listens on 127.0.0.1 alone",
		"tcp:127.0.0.1:2222=192.0.2.1:2": "listens on 127.0.0.1 alone",
		"tcp:22=host.example:22":         "not from 1024 to 65535",
		"tcp:65536=host.example:22":      "not from 1024 to 65535",
		"tcp:+2222=host.example:22":      "is no port",
		"tcp:02222=host.example:22":      "is no port",
		"tcp:ssh=host.example:22":        "is no port",
		"tcp:2222=host.example":          "HOST:PORT",
		"tcp:2222=2001:db8::1:22":        "HOST:PORT",
		"tcp:2222=host.example:0":        "not from 1 to 65535",
		"tcp:2222=host.example:65536":    "not from 1 to 65535",
		"tcp:2222=:22":                   "an address or a domain name",
		"tcp:2222=host..example:22":      "an address or a domain name",
		"tcp:2222=ho st.example:22":      "HOST:PORT",
		"tcp:2222=host/example:22":       "an address or a domain name",
		"tcp:2222=[fe80::1%eth0]:22":     "without a zone",
		"tcp:2222=0.0.0.0:22":            "no address to send to",
		"tcp:2222=[::]:22":               "no address to send to",
		"tcp:2222=192.0.2.256:22":        "no IPv4 address",
		"tcp:2222=192.0.2:22":            "no IPv4 address",
		"tcp:2222=host.example:22=x":     "is no port",
		"   ":                            "not tcp|udp|both:PORT=HOST:PORT",
		"udp:5353=192.0.2.53:53 anyone":  "only the word any-local-user may stand",
		"udp:5353=192.0.2.53:53 any-local-user any-local-user": "only the word any-local-user may stand",
		"tcp:2222=host.example:22 any-local-user":              "any-local-user is a UDP forward's word",
	} {
		if got, err := ParseForward(text); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%q: %+v %v, want an error with %q", text, got, err, why)
		}
	}
}

func TestParseForwards(t *testing.T) {
	forwards, err := ParseForwards("\ntcp:2222=host.example:22\r\n\n  udp:2222=192.0.2.53:53\nboth:5353=192.0.2.53:53\n")
	if err != nil || !reflect.DeepEqual(forwards, []Forward{{ForwardTCP, 2222, "host.example", 22, false},
		{ForwardUDP, 2222, "192.0.2.53", 53, false}, {ForwardBoth, 5353, "192.0.2.53", 53, false}}) {
		t.Fatalf("%+v %v", forwards, err)
	}
	if forwards, err = ParseForwards(" \n"); err != nil || len(forwards) != 0 {
		t.Fatalf("none: %+v %v", forwards, err)
	}
	for text, why := range map[string]string{
		"tcp:2222=host.example:22\ntcp:2222=192.0.2.1:22":   "line 2: port 2222 is already forwarded (tcp:2222=host.example:22)",
		"both:2222=host.example:22\nudp:2222=192.0.2.1:22":  "line 2: port 2222 is already forwarded",
		"udp:2222=host.example:22\n\nboth:2222=192.0.2.1:2": "line 3: port 2222 is already forwarded",
		"tcp:2222=host.example:22\nudp:2223":                "line 2: not tcp|udp|both:PORT=HOST:PORT",
	} {
		if got, err := ParseForwards(text); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%q: %+v %v, want an error with %q", text, got, err, why)
		}
	}
	var many []string
	for port := 2000; port <= 2000+maxForwards; port++ {
		many = append(many, Forward{ForwardTCP, port, "192.0.2.1", 22, false}.String())
	}
	if _, err = ParseForwards(strings.Join(many[:maxForwards], "\n")); err != nil {
		t.Fatal(err)
	}
	if _, err = ParseForwards(strings.Join(many, "\n")); err == nil || !strings.Contains(err.Error(), "over 64 forwards") {
		t.Fatalf("too many: %v", err)
	}
	if err = CheckForwards("udp:5353=192.0.2.53:53", 2080); err != nil {
		t.Fatal(err)
	}
	if err = CheckForwards("udp:5353=192.0.2.53:53\nudp:2080=192.0.2.53:53", 2080); err == nil ||
		!strings.Contains(err.Error(), "port 2080 is the local proxy's") {
		t.Fatalf("the local proxy's port: %v", err)
	}
}

// forwardBuild builds a computer's config of a profile with the settings edited.
func forwardBuild(t *testing.T, bean nikofmt.Bean, edit func(in *Input)) (Result, error) {
	t.Helper()
	in := Input{Profile: 1, Profiles: []Profile{{ID: 1, Group: 1, Order: 1, Bean: bean}},
		Groups: []Group{{ID: 1, FrontProxy: -1, LandingProxy: -1}}, Settings: DesktopSettings(), Platform: PlatformLinux}
	if edit != nil {
		edit(&in)
	}
	return Build(in)
}

func forwardSocks(t *testing.T) nikofmt.Bean {
	t.Helper()
	bean, err := nikofmt.ParseLink("socks5://192.0.2.10:1080#socks", nikofmt.DefaultSettings)
	if err != nil {
		t.Fatal(err)
	}
	return bean
}

func forwardWireGuard() nikofmt.Bean {
	bean := &nikofmt.WireGuardBean{}
	bean.InitializeDefaultValues()
	key := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	bean.ServerAddress, bean.ServerPort = ptrTo("192.0.2.10"), ptrTo(51820)
	bean.LocalAddress, bean.PrivateKey, bean.PeerPublicKey = ptrTo("10.9.0.2/32"), &key, &key
	return bean
}

type forwardConfig struct {
	Inbounds []map[string]any `json:"inbounds"`
	Route    struct {
		Rules []map[string]any `json:"rules"`
	} `json:"route"`
}

func forwardRead(t *testing.T, result Result) forwardConfig {
	t.Helper()
	var config forwardConfig
	if err := json.Unmarshal(result.Config, &config); err != nil {
		t.Fatal(err)
	}
	if coreReads != nil {
		coreReads(t, result.Config)
	}
	return config
}

const forwardSet = "udp:5353=192.0.2.53:53\ntcp:5353=dns.example:53\nboth:8443=198.51.100.7:443"

// The forwards' inbounds: direct ones on 127.0.0.1 with the destination overridden, after the local proxy; the route
// rules as they were but for the two DNS hijacks, which take anything but a forward. No forwards: the config as it
// was, byte for byte.
func TestForwardInbounds(t *testing.T) {
	plain, err := forwardBuild(t, forwardSocks(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	empty, err := forwardBuild(t, forwardSocks(t), func(in *Input) { in.Settings.Forwards = " \n\n" })
	if err != nil || !bytes.Equal(plain.Config, empty.Config) {
		t.Fatalf("no forwards changed the config: %v", err)
	}
	result, err := forwardBuild(t, forwardSocks(t), func(in *Input) {
		in.Settings.Forwards = forwardSet
		// 0.0.0.0 for the local proxy, never for a forward
		in.Settings.AllowAccess = true
	})
	if err != nil {
		t.Fatal(err)
	}
	config, before := forwardRead(t, result), forwardRead(t, plain)
	want := []map[string]any{
		{"type": "direct", "tag": "forward-udp-5353", "listen": "127.0.0.1", "listen_port": 5353.0, "network": "udp",
			"override_address": "192.0.2.53", "override_port": 53.0},
		{"type": "direct", "tag": "forward-tcp-5353", "listen": "127.0.0.1", "listen_port": 5353.0, "network": "tcp",
			"override_address": "dns.example", "override_port": 53.0},
		// both networks: an inbound each
		{"type": "direct", "tag": "forward-tcp-8443", "listen": "127.0.0.1", "listen_port": 8443.0, "network": "tcp",
			"override_address": "198.51.100.7", "override_port": 443.0},
		{"type": "direct", "tag": "forward-udp-8443", "listen": "127.0.0.1", "listen_port": 8443.0, "network": "udp",
			"override_address": "198.51.100.7", "override_port": 443.0},
	}
	if len(config.Inbounds) != 5 || config.Inbounds[0]["type"] != "mixed" || config.Inbounds[0]["listen"] != "0.0.0.0" ||
		!reflect.DeepEqual(config.Inbounds[1:], want) {
		t.Fatalf("the inbounds: %v", config.Inbounds)
	}
	tags := []any{"forward-udp-5353", "forward-tcp-5353", "forward-tcp-8443", "forward-udp-8443"}
	if len(config.Route.Rules) != len(before.Route.Rules) {
		t.Fatalf("%d rules, %d without forwards", len(config.Route.Rules), len(before.Route.Rules))
	}
	hijacks := 0
	for i, rule := range config.Route.Rules {
		was := before.Route.Rules[i]
		if was["action"] != "hijack-dns" {
			// the sniff rule among them: its inbounds are the local proxy's alone
			if !reflect.DeepEqual(rule, was) {
				t.Errorf("rule %d: %v, without forwards %v", i, rule, was)
			}
			if rule["action"] == "sniff" && !reflect.DeepEqual(rule["inbound"], []any{tagMixed}) {
				t.Errorf("the sniff rule: %v", rule)
			}
			continue
		}
		hijacks++
		delete(was, "action")
		if !reflect.DeepEqual(rule, map[string]any{"type": "logical", "mode": "and", "action": "hijack-dns",
			"rules": []any{map[string]any{"inbound": tags, "invert": true}, was}}) {
			t.Errorf("rule %d: %v", i, rule)
		}
	}
	if hijacks != 2 {
		t.Fatalf("%d hijack rules", hijacks)
	}
}

// The resolve actions of the local proxy's inbound take the forwards' too: resolveDestination's, and WireGuard's for
// UDP (it needs an address).
func TestForwardResolve(t *testing.T) {
	resolves := func(bean nikofmt.Bean, edit func(in *Input)) []map[string]any {
		t.Helper()
		result, err := forwardBuild(t, bean, edit)
		if err != nil {
			t.Fatal(err)
		}
		var found []map[string]any
		for _, rule := range forwardRead(t, result).Route.Rules {
			if rule["action"] == "resolve" {
				found = append(found, rule)
			}
		}
		return found
	}
	with := []any{tagMixed, "forward-udp-5353", "forward-tcp-5353", "forward-tcp-8443", "forward-udp-8443"}
	got := resolves(forwardSocks(t), func(in *Input) {
		in.Settings.Forwards, in.Settings.ResolveDestination = forwardSet, true
	})
	if len(got) != 1 || !reflect.DeepEqual(got[0]["inbound"], with) || got[0]["network"] != nil {
		t.Fatalf("resolveDestination: %v", got)
	}
	if got = resolves(forwardSocks(t), func(in *Input) { in.Settings.Forwards = forwardSet }); len(got) != 0 {
		t.Fatalf("no resolveDestination: %v", got)
	}
	got = resolves(forwardWireGuard(), func(in *Input) { in.Settings.Forwards = forwardSet })
	if len(got) != 1 || !reflect.DeepEqual(got[0]["inbound"], with) || !reflect.DeepEqual(got[0]["network"], []any{"udp"}) {
		t.Fatalf("WireGuard: %v", got)
	}
	// VPN mode: the TUN's inbound first, as it was
	got = resolves(forwardSocks(t), func(in *Input) {
		in.Settings.Forwards, in.Settings.ResolveDestination, in.Settings.ServiceMode = forwardSet, true, ModeVPN
	})
	if len(got) != 1 || !reflect.DeepEqual(got[0]["inbound"], append([]any{tagTun}, with...)) {
		t.Fatalf("VPN mode: %v", got)
	}
}

// Where no forward is built, and what fails the build.
func TestForwardRefused(t *testing.T) {
	forwards := func(result Result) int {
		count := 0
		for _, in := range forwardRead(t, result).Inbounds {
			if in["type"] == "direct" {
				count++
			}
		}
		return count
	}
	for name, edit := range map[string]func(in *Input){
		"a profile's test": func(in *Input) { in.ForTest = true },
		"an export":        func(in *Input) { in.ForExport = true },
	} {
		result, err := forwardBuild(t, forwardSocks(t), func(in *Input) { in.Settings.Forwards = forwardSet; edit(in) })
		if err != nil || forwards(result) != 0 {
			t.Errorf("%s: %d forwards, %v", name, forwards(result), err)
		}
	}
	// VPN mode has them too, with the TUN
	result, err := forwardBuild(t, forwardSocks(t), func(in *Input) {
		in.Settings.Forwards, in.Settings.ServiceMode = forwardSet, ModeVPN
	})
	if err != nil || forwards(result) != 4 {
		t.Fatalf("VPN mode: %v", err)
	}
	for name, c := range map[string]struct {
		edit func(in *Input)
		why  string
	}{
		"the local proxy's port": {func(in *Input) { in.Settings.Forwards = "udp:2080=192.0.2.53:53" },
			"the forward udp:2080=192.0.2.53:53: port 2080 is the local proxy's"},
		"the Clash API's port": {func(in *Input) {
			in.Settings.Forwards, in.Settings.EnableClashAPI = "tcp:9090=192.0.2.53:53", true
		}, "port 9090 is the Clash API's"},
		"a line that is none": {func(in *Input) { in.Settings.Forwards = "tcp:0.0.0.0:5353=192.0.2.53:53" },
			"the forwards: line 1: listener"},
	} {
		if _, err := forwardBuild(t, forwardSocks(t), c.edit); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Whose the forwards are. A TCP forward's inbound takes the connections of the user the config is built for
// (owner_user_id), on Linux and where the daemon knows that user; a UDP forward's inbound never has an owner, the
// core would refuse one. Nothing else of the config tells the users apart: no rule does.
func TestForwardOwner(t *testing.T) {
	uid := 1000
	set := func(platform string, owner *int, password string) func(in *Input) {
		return func(in *Input) {
			in.Settings.Forwards, in.Platform, in.OwnerUID = "tcp:5353=dns.example:53\nboth:8443=198.51.100.7:443", platform, owner
			in.Settings.Secrets.MixedPassword = password
		}
	}
	read := func(name string, edit func(in *Input)) forwardConfig {
		t.Helper()
		result, err := forwardBuild(t, forwardSocks(t), edit)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return forwardRead(t, result)
	}
	open := read("Linux, no owner", set(PlatformLinux, nil, ""))
	for owner, want := range map[int]float64{1000: 1000, 0: 0} {
		owned := read("Linux, an owner", set(PlatformLinux, &owner, ""))
		if len(owned.Inbounds) != 4 || !reflect.DeepEqual(owned.Route.Rules, open.Route.Rules) {
			t.Fatalf("the owner %d: %d inbounds, the rules %v", owner, len(owned.Inbounds), owned.Route.Rules)
		}
		for i, in := range owned.Inbounds {
			has := any(nil)
			if in["type"] == "direct" && in["network"] == "tcp" {
				has = []any{want}
			}
			if !reflect.DeepEqual(in["owner_user_id"], has) {
				t.Errorf("the owner %d: the inbound %v", owner, in)
			}
			// and it is the open one's but for that
			delete(in, "owner_user_id")
			if !reflect.DeepEqual(in, open.Inbounds[i]) {
				t.Errorf("the owner %d: the inbound %v, with no owner %v", owner, in, open.Inbounds[i])
			}
		}
	}
	// no owner where the core tells none, or none is known: every local user's, as the local proxy with no
	// password is
	for name, edit := range map[string]func(in *Input){
		"Windows":                      set(PlatformWindows, nil, ""),
		"Windows, an owner given":      set(PlatformWindows, &uid, ""),
		"Linux, an owner that is none": set(PlatformLinux, ptrTo(-1), ""),
	} {
		config := read(name, edit)
		for _, in := range config.Inbounds {
			if _, has := in["owner_user_id"]; has {
				t.Errorf("%s: the inbound %v", name, in)
			}
		}
		for _, rule := range config.Route.Rules {
			if rule["action"] == "reject" && rule["type"] == "logical" {
				t.Errorf("%s: the rule %v", name, rule)
			}
		}
	}
}

// What is refused. A TCP forward nothing keeps to its owner, beside a password of the local proxy's: it would be the
// way around the password. A UDP forward, which any program of any user of the computer can use, beside a password
// and in a daemon that serves other users than its own, unless its line says any-local-user: then it is built, with
// no owner as ever. The build says why, and what to do.
func TestForwardGuard(t *testing.T) {
	uid := 1000
	const tcp, udp, both = "tcp:5353=dns.example:53", "udp:5353=192.0.2.53:53", "both:8443=198.51.100.7:443"
	const said = " any-local-user"
	set := func(forwards, platform string, owner *int, password string, shared bool) func(in *Input) {
		return func(in *Input) {
			in.Settings.Forwards, in.Platform, in.OwnerUID, in.SharedDaemon = forwards, platform, owner, shared
			in.Settings.Secrets.MixedPassword = password
		}
	}
	for name, c := range map[string]struct {
		edit func(in *Input)
		is   error
		why  string
	}{
		"TCP, a password, Windows":           {set(tcp, PlatformWindows, nil, "aaaa1111", false), ErrForwardsOpen, "every one of them could use the forward"},
		"TCP, a password, Windows, an owner": {set(tcp, PlatformWindows, &uid, "aaaa1111", false), ErrForwardsOpen, tcp + ": the local proxy has a password"},
		"TCP, a password, Linux, no owner":   {set(tcp, PlatformLinux, nil, "aaaa1111", false), ErrForwardsOpen, ""},
		"TCP, a password, an owner of none":  {set(tcp, PlatformLinux, ptrTo(-1), "aaaa1111", false), ErrForwardsOpen, ""},
		"both, a password, Windows, said":    {set(both+said, PlatformWindows, nil, "aaaa1111", false), ErrForwardsOpen, ""},
		"UDP, a password": {set(udp, PlatformLinux, &uid, "aaaa1111", false), ErrForwardAnyUser,
			"the forward " + udp + ": a UDP forward can be used by any program of any user of this computer, and the local proxy has a password: add it with --any-local-user"},
		"UDP, a password, Windows": {set(udp, PlatformWindows, nil, "aaaa1111", false), ErrForwardAnyUser, "the local proxy has a password"},
		"both, a password":         {set(both, PlatformLinux, &uid, "aaaa1111", false), ErrForwardAnyUser, both + ": a UDP forward"},
		"UDP, a shared daemon": {set(udp, PlatformLinux, &uid, "", true), ErrForwardAnyUser,
			"and this daemon serves every user of the computer: add it with --any-local-user"},
		"UDP, a shared daemon, Windows":     {set(udp, PlatformWindows, nil, "", true), ErrForwardAnyUser, "this daemon serves every user"},
		"both, a shared daemon":             {set(both, PlatformLinux, &uid, "", true), ErrForwardAnyUser, "this daemon serves every user"},
		"the second of two, the first said": {set(udp+said+"\n"+both, PlatformLinux, &uid, "aaaa1111", true), ErrForwardAnyUser, both + ": a UDP forward"},
	} {
		_, err := forwardBuild(t, forwardSocks(t), c.edit)
		if !errors.Is(err, c.is) || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, edit := range map[string]func(in *Input){
		"TCP, a password, Linux, an owner":            set(tcp, PlatformLinux, &uid, "aaaa1111", false),
		"TCP, a shared daemon":                        set(tcp, PlatformLinux, &uid, "aaaa1111", true),
		"TCP, a shared daemon, Windows":               set(tcp, PlatformWindows, nil, "", true),
		"UDP, the user's own daemon":                  set(udp+"\n"+both, PlatformLinux, &uid, "", false),
		"UDP, the user's own daemon, Windows":         set(udp+"\n"+both, PlatformWindows, nil, "", false),
		"UDP said, a password":                        set(udp+said, PlatformLinux, &uid, "aaaa1111", false),
		"UDP said, a password, Windows":               set(udp+said, PlatformWindows, nil, "aaaa1111", false),
		"UDP said, a password, a shared daemon":       set(udp+said+"\n"+both+said, PlatformLinux, &uid, "aaaa1111", true),
		"UDP said, where nobody asked":                set(udp+said, PlatformLinux, &uid, "", false),
		"a password and a shared daemon, no forwards": set("", PlatformWindows, nil, "aaaa1111", true),
	} {
		result, err := forwardBuild(t, forwardSocks(t), edit)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		// said or not, a UDP forward's inbound has no owner, and a TCP one's has where there is one
		for _, in := range forwardRead(t, result).Inbounds {
			_, has := in["owner_user_id"]
			if in["type"] == "direct" && has != (in["network"] == "tcp" && strings.Contains(name, "Linux") || in["network"] == "tcp" && !strings.Contains(name, "Windows")) {
				t.Errorf("%s: the inbound %v", name, in)
			}
			if in["network"] == "udp" && has {
				t.Errorf("%s: a UDP inbound with an owner: %v", name, in)
			}
		}
	}
	// the guard by itself, as the service asks it when the settings change
	for _, c := range []struct {
		guard ForwardGuard
		line  string
		is    error
	}{
		{ForwardGuard{}, both, nil},
		{ForwardGuard{Password: true, Owned: true}, tcp, nil},
		{ForwardGuard{Password: true}, tcp, ErrForwardsOpen},
		{ForwardGuard{Shared: true}, tcp, nil},
		{ForwardGuard{Password: true, Owned: true}, udp, ErrForwardAnyUser},
		{ForwardGuard{Shared: true, Owned: true}, both, ErrForwardAnyUser},
		{ForwardGuard{Password: true, Shared: true, Owned: true}, both + said, nil},
		{ForwardGuard{Password: true, Shared: true}, both + said, ErrForwardsOpen},
		{ForwardGuard{Password: true, Shared: true}, udp + said, nil},
	} {
		f, err := ParseForward(c.line)
		if err != nil {
			t.Fatal(err)
		}
		if err = c.guard.Check(f); !errors.Is(err, c.is) || (c.is == nil) != (err == nil) {
			t.Errorf("%+v, %s: %v", c.guard, c.line, err)
		}
	}
}
