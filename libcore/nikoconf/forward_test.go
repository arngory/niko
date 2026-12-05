package nikoconf

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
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
		"tcp:2222=localhost.example:22":     {ForwardTCP, 2222, "localhost.example", 22, false},
		"tcp:2222=notlocalhost:22":          {ForwardTCP, 2222, "notlocalhost", 22, false},
		// the word that a forward is every local user's: on any line here, and where it may stand is the guard's
		"tcp:2222=host.example:22 any-local-user":     {ForwardTCP, 2222, "host.example", 22, true},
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
		"tcp:0.0.0.0:2222=192.0.2.1:22":  "listens on 127.0.0.1 and ::1 alone",
		"tcp:[::]:2222=192.0.2.1:22":     "listens on 127.0.0.1 and ::1 alone",
		"tcp:127.0.0.1:2222=192.0.2.1:2": "listens on 127.0.0.1 and ::1 alone",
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
		// this computer is no target, however it is written
		"tcp:2222=127.0.0.1:22":          "this computer itself",
		"udp:5353=127.8.9.10:53":         "this computer itself",
		"both:5353=[::1]:53":             "this computer itself",
		"tcp:2222=[::ffff:127.0.0.1]:22": "this computer itself",
		"tcp:2222=[0:0:0:0:0:0:0:1]:22":  "this computer itself",
		"tcp:2222=localhost:22":          "this computer itself",
		"tcp:2222=LocalHost.:22":         "this computer itself",
		"tcp:2222=a.b.localhost:22":      "this computer itself",
		"tcp:2222=[::ffff:0.0.0.0]:22":   "no address to send to",
		"tcp:2222=127.1:22":              "no IPv4 address",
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

// The forwards' inbounds: direct ones on 127.0.0.1 and on ::1 with the destination overridden, after the local proxy
// (on 127.0.0.1 alone where the computer has no ::1); the route rules as they were but for the two DNS hijacks, which
// take anything but a forward, and the forwards' own rule. No forwards: the config as it was, byte for byte.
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
	// the same without forwards, with access from the LAN: its loopback guard (lanLoopbackGuard) is there before too
	lan, err := forwardBuild(t, forwardSocks(t), func(in *Input) { in.Settings.AllowAccess = true })
	if err != nil {
		t.Fatal(err)
	}
	config, before := forwardRead(t, result), forwardRead(t, lan)
	inbound := func(tag, listen, network, host string, listenPort, port float64) map[string]any {
		return map[string]any{"type": "direct", "tag": tag, "listen": listen, "listen_port": listenPort, "network": network,
			"override_address": host, "override_port": port}
	}
	// 127.0.0.1 and ::1 each; both networks: a pair each
	want := []map[string]any{
		inbound("forward-udp-5353", "127.0.0.1", "udp", "192.0.2.53", 5353, 53),
		inbound("forward-udp6-5353", "::1", "udp", "192.0.2.53", 5353, 53),
		inbound("forward-tcp-5353", "127.0.0.1", "tcp", "dns.example", 5353, 53),
		inbound("forward-tcp6-5353", "::1", "tcp", "dns.example", 5353, 53),
		inbound("forward-tcp-8443", "127.0.0.1", "tcp", "198.51.100.7", 8443, 443),
		inbound("forward-tcp6-8443", "::1", "tcp", "198.51.100.7", 8443, 443),
		inbound("forward-udp-8443", "127.0.0.1", "udp", "198.51.100.7", 8443, 443),
		inbound("forward-udp6-8443", "::1", "udp", "198.51.100.7", 8443, 443),
	}
	if len(config.Inbounds) != 9 || config.Inbounds[0]["type"] != "mixed" || config.Inbounds[0]["listen"] != "0.0.0.0" ||
		!reflect.DeepEqual(config.Inbounds[1:], want) {
		t.Fatalf("the inbounds: %v", config.Inbounds)
	}
	tags := []any{"forward-udp-5353", "forward-udp6-5353", "forward-tcp-5353", "forward-tcp6-5353", "forward-tcp-8443",
		"forward-tcp6-8443", "forward-udp-8443", "forward-udp6-8443"}
	// the forwards' own rule (nothing resolves here) before any rule that is not a rejection (the LAN's loopback
	// guard, lanLoopbackGuard, may come first: it names the local proxy's inbound alone): to this computer itself,
	// rejected
	self := map[string]any{"inbound": tags, "action": "reject", "ip_cidr": []any{"127.0.0.0/8", "0.0.0.0/32", "::1/128",
		"::/128", "::ffff:127.0.0.0/104", "::ffff:0.0.0.0/128"}}
	at := -1
	for i, rule := range config.Route.Rules {
		if reflect.DeepEqual(rule, self) {
			at = i
			break
		}
		if rule["action"] != "reject" {
			break
		}
	}
	if len(config.Route.Rules) != len(before.Route.Rules)+1 || at < 0 {
		t.Fatalf("%d rules, %d without forwards, no rule of the forwards' own before the first that is no rejection: %v",
			len(config.Route.Rules), len(before.Route.Rules), config.Route.Rules)
	}
	config.Route.Rules = slices.Delete(config.Route.Rules, at, at+1)
	// a computer with no ::1: on 127.0.0.1 alone, and nothing names an inbound that is not there
	result, err = forwardBuild(t, forwardSocks(t), func(in *Input) { in.Settings.Forwards, in.NoLoopback6 = forwardSet, true })
	if err != nil {
		t.Fatal(err)
	}
	single := forwardRead(t, result)
	if len(single.Inbounds) != 5 || !reflect.DeepEqual(single.Inbounds[1:], []map[string]any{want[0], want[2], want[4], want[6]}) ||
		bytes.Contains(result.Config, []byte(`6-`)) || bytes.Contains(result.Config, []byte(`"::1"`)) {
		t.Fatalf("no ::1: the inbounds %v", single.Inbounds)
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
	with := []any{tagMixed, "forward-udp-5353", "forward-udp6-5353", "forward-tcp-5353", "forward-tcp6-5353",
		"forward-tcp-8443", "forward-tcp6-8443", "forward-udp-8443", "forward-udp6-8443"}
	resolves := func(bean nikofmt.Bean, edit func(in *Input)) []map[string]any {
		t.Helper()
		result, err := forwardBuild(t, bean, edit)
		if err != nil {
			t.Fatal(err)
		}
		var found []map[string]any
		rules := forwardRead(t, result).Route.Rules
		selfAt, last := -1, 0
		for i, rule := range rules {
			if rule["action"] == "resolve" {
				found = append(found, rule)
				last = i + 1
			}
			if rule["action"] == "reject" && reflect.DeepEqual(rule["inbound"], with[1:]) && rule["ip_cidr"] != nil {
				selfAt = i
			}
		}
		// the forwards' own rule right after what resolves their names, where it sees the addresses: the first
		// rule where nothing does
		if in := (Input{}); true {
			edit(&in)
			if in.Settings.Forwards != "" && selfAt != last {
				t.Fatalf("the rule of this computer's addresses at %d, the resolve actions end at %d: %v", selfAt, last, rules)
			}
		}
		return found
	}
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
	if err != nil || forwards(result) != 8 {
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
		// a forward to the core's own listener would connect to itself without end; no target is this computer
		"a forward to itself": {func(in *Input) { in.Settings.Forwards = "tcp:5353=127.0.0.1:5353" },
			"the forwards: line 1: target \"127.0.0.1\": this computer itself"},
		"a forward to the local proxy": {func(in *Input) { in.Settings.Forwards = "tcp:5353=localhost:2080" },
			"this computer itself"},
		"a forward to another's listener": {func(in *Input) {
			in.Settings.Forwards = "udp:5353=192.0.2.53:53\ntcp:5354=[::1]:5353"
		}, "the forwards: line 2: target \"::1\": this computer itself"},
	} {
		if _, err := forwardBuild(t, forwardSocks(t), c.edit); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Whose the forwards are. A TCP forward's inbound takes the connections of the user the config is built for
// (owner_user_id), on Linux and where the daemon knows that user, the one on ::1 as the one on 127.0.0.1; a UDP
// forward's inbound never has an owner, the core would refuse one. Nothing else of the config tells the users apart: no rule does.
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
		if len(owned.Inbounds) != 7 || !reflect.DeepEqual(owned.Route.Rules, open.Route.Rules) {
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

// What is refused. A forward that any program of any user of the computer can use (a UDP one; a TCP one where nothing
// keeps it to its owner: Windows, an owner not known), beside a password of the local proxy's and in a daemon that
// serves other users than its own, unless its line says any-local-user: then it is built, with no owner as ever.
// And the word on a forward of TCP alone that is its owner's: it opens nothing, and is not taken as if it did. The
// build says why, and what to do.
func TestForwardGuard(t *testing.T) {
	uid := 1000
	const tcp, udp, both = "tcp:5353=dns.example:53", "udp:5353=192.0.2.53:53", "both:8443=198.51.100.7:443"
	const said = " any-local-user"
	const anyUser = " can be used by any program of any user of this computer"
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
		// TCP nothing keeps to its owner
		"TCP, a password, Windows": {set(tcp, PlatformWindows, nil, "aaaa1111", false), ErrForwardAnyUser,
			"the forward " + tcp + ": a TCP forward on this system" + anyUser + ", and the local proxy has a password: add it with --any-local-user if that is what you want (the word any-local-user after the line)"},
		"TCP, a password, Windows, an owner": {set(tcp, PlatformWindows, &uid, "aaaa1111", false), ErrForwardAnyUser, "a TCP forward on this system"},
		"TCP, a password, Linux, no owner":   {set(tcp, PlatformLinux, nil, "aaaa1111", false), ErrForwardAnyUser, "a TCP forward on this system"},
		"TCP, a password, an owner of none":  {set(tcp, PlatformLinux, ptrTo(-1), "aaaa1111", false), ErrForwardAnyUser, ""},
		// the system service of Windows: every user's, and nobody was asked
		"TCP, a shared daemon, Windows": {set(tcp, PlatformWindows, nil, "", true), ErrForwardAnyUser,
			tcp + ": a TCP forward on this system" + anyUser + ", and this daemon serves every user of the computer: add it with --any-local-user"},
		"TCP, a shared daemon, Linux, no owner": {set(tcp, PlatformLinux, nil, "", true), ErrForwardAnyUser, "this daemon serves every user"},
		"both, a shared daemon, Windows": {set(both, PlatformWindows, nil, "", true), ErrForwardAnyUser,
			both + ": a forward, TCP as UDP on this system," + anyUser},
		"UDP said, TCP not, Windows": {set(udp+said+"\n"+tcp, PlatformWindows, nil, "", true), ErrForwardAnyUser, tcp + ": a TCP forward"},
		// UDP, everywhere
		"UDP, a password": {set(udp, PlatformLinux, &uid, "aaaa1111", false), ErrForwardAnyUser,
			"the forward " + udp + ": a UDP forward" + anyUser + ", and the local proxy has a password: add it with --any-local-user if that is what you want (the word any-local-user after the line), or forward TCP alone"},
		"UDP, a password, Windows": {set(udp, PlatformWindows, nil, "aaaa1111", false), ErrForwardAnyUser, "the local proxy has a password"},
		"both, a password":         {set(both, PlatformLinux, &uid, "aaaa1111", false), ErrForwardAnyUser, both + ": a UDP forward"},
		"UDP, a shared daemon": {set(udp, PlatformLinux, &uid, "", true), ErrForwardAnyUser,
			"and this daemon serves every user of the computer: add it with --any-local-user"},
		"UDP, a shared daemon, Windows":     {set(udp, PlatformWindows, nil, "", true), ErrForwardAnyUser, "this daemon serves every user"},
		"both, a shared daemon":             {set(both, PlatformLinux, &uid, "", true), ErrForwardAnyUser, "this daemon serves every user"},
		"the second of two, the first said": {set(udp+said+"\n"+both, PlatformLinux, &uid, "aaaa1111", true), ErrForwardAnyUser, both + ": a UDP forward"},
		// the word where TCP is the owner's: it must not seem to open it
		"TCP said, an owner": {set(tcp+said, PlatformLinux, &uid, "", false), ErrForwardWord,
			"the forward " + tcp + said + ": any-local-user is not for a TCP forward here: it is its owner's alone"},
		"TCP said, an owner, a password, a shared daemon": {set(tcp+said, PlatformLinux, &uid, "aaaa1111", true), ErrForwardWord, ""},
	} {
		_, err := forwardBuild(t, forwardSocks(t), c.edit)
		if !errors.Is(err, c.is) || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %v", name, err)
		}
		// a Windows remedy does not send to TCP, which is no better there
		if strings.Contains(name, "Windows") && err != nil && strings.Contains(err.Error(), "or forward TCP alone") {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, edit := range map[string]func(in *Input){
		"TCP, a password, Linux, an owner":            set(tcp, PlatformLinux, &uid, "aaaa1111", false),
		"TCP, a shared daemon":                        set(tcp, PlatformLinux, &uid, "aaaa1111", true),
		"TCP, the user's own daemon, Windows":         set(tcp+"\n"+both, PlatformWindows, nil, "", false),
		"TCP said, a shared daemon, Windows":          set(tcp+said, PlatformWindows, nil, "", true),
		"TCP said, a password, Windows":               set(tcp+said+"\n"+both+said, PlatformWindows, nil, "aaaa1111", true),
		"TCP said, a password, Linux, no owner":       set(tcp+said, PlatformLinux, nil, "aaaa1111", true),
		"TCP said, where nobody asked, Windows":       set(tcp+said, PlatformWindows, nil, "", false),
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
		// said or not, a UDP forward's inbound has no owner, and a TCP one's has where there is one: the word of a
		// forward of both does not take the owner from its TCP half
		owned := !strings.Contains(name, "Windows") && !strings.Contains(name, "no owner")
		for _, in := range forwardRead(t, result).Inbounds {
			if _, has := in["owner_user_id"]; in["type"] == "direct" && has != (owned && in["network"] == "tcp") {
				t.Errorf("%s: the inbound %v", name, in)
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
		{ForwardGuard{}, tcp + said, nil},
		{ForwardGuard{Owned: true}, tcp + said, ErrForwardWord},
		{ForwardGuard{Owned: true}, both + said, nil},
		{ForwardGuard{Password: true, Owned: true}, tcp, nil},
		{ForwardGuard{Shared: true, Owned: true}, tcp, nil},
		{ForwardGuard{Password: true}, tcp, ErrForwardAnyUser},
		{ForwardGuard{Shared: true}, tcp, ErrForwardAnyUser},
		{ForwardGuard{Shared: true}, tcp + said, nil},
		{ForwardGuard{Password: true, Owned: true}, udp, ErrForwardAnyUser},
		{ForwardGuard{Shared: true, Owned: true}, both, ErrForwardAnyUser},
		{ForwardGuard{Shared: true}, both, ErrForwardAnyUser},
		{ForwardGuard{Password: true, Shared: true, Owned: true}, both + said, nil},
		{ForwardGuard{Password: true, Shared: true}, both + said, nil},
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
