package libcore

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"libcore/nikoconf"
	"libcore/nikofmt"
	"libcore/routetest"

	"github.com/sagernet/sing-box/common/srs"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
)

// The route tester against a core with rules as the app writes them (a sniff first, DNS hijacked on 53, then the
// user's), DNS answered from fixed hosts, a FakeDNS for one zone, a resolve action for the proxy's inbound.
func TestRouteTest(t *testing.T) {
	config := `{
		"log": {"level": "error"},
		"dns": {
			"servers": [
				{"type": "hosts", "tag": "dns-hosts", "path": [], "predefined": {
					"www.example.ru": ["203.0.113.5"], "resolve.example": ["10.9.8.7"], "mail.example": ["10.20.0.8"],
					"app.example": ["203.0.113.6"], "v6.example": ["2001:db8::6"]
				}},
				{"type": "fakeip", "tag": "dns-fake", "inet4_range": "198.18.0.0/15", "inet6_range": "fc00::/18"}
			],
			"rules": [
				{"domain": ["fail.example"], "action": "reject"},
				{"domain_suffix": ["fake.example"], "server": "dns-fake"}
			],
			"final": "dns-hosts"
		},
		"outbounds": [
			{"type": "direct", "tag": "proxy"},
			{"type": "direct", "tag": "bypass"},
			{"type": "block", "tag": "block"}
		],
		"route": {
			"rules": [
				{"inbound": ["tun-in", "mixed-in"], "action": "sniff"},
				{"protocol": ["quic"], "action": "reject"},
				{"port": [53], "action": "hijack-dns"},
				{"domain_suffix": ["example.ru"], "outbound": "bypass"},
				{"ip_cidr": ["10.0.0.0/8"], "port": [443], "outbound": "block"},
				{"package_name": ["org.example.app"], "outbound": "bypass"},
				{"domain": ["resolve.example", "fail.example"], "inbound": ["mixed-in"], "action": "resolve"},
				{"ip_cidr": ["10.9.8.0/24"], "outbound": "bypass"},
				{"ip_cidr": ["192.0.2.0/24"], "action": "reject"},
				{"ip_cidr": ["198.18.0.0/15"], "outbound": "block"},
				{"domain": ["mail.example"], "outbound": "bypass"},
				{"domain": ["override.example"], "action": "route-options", "override_port": 8443},
				{"port": [8443], "outbound": "block"},
				{"ip_version": 6, "action": "reject"}
			],
			"final": "proxy"
		}
	}`
	instance := startTestBox(t, config)
	defer instance.Close()
	ask := func(q routetest.Query) routetest.Result {
		t.Helper()
		raw, _ := json.Marshal(q)
		answer, err := RouteTest(instance, string(raw))
		if err != nil {
			t.Fatalf("%+v: %v", q, err)
		}
		var result routetest.Result
		if err = json.Unmarshal([]byte(answer), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	vpn := func(host string, port uint16) routetest.Query {
		return routetest.Query{Host: host, Port: port, Inbound: "tun-in", Resolve: true}
	}
	proxy := func(host string, port uint16) routetest.Query {
		return routetest.Query{Host: host, Port: port, Inbound: "mixed-in", Resolve: true}
	}

	// through the VPN: the app's own query gives the address, the sniff the name, the domain rule takes it
	r := ask(vpn("www.example.ru", 443))
	if r.Index != 3 || r.Outbound != "bypass" || r.Destination != "203.0.113.5:443" || len(r.Resolved) != 1 ||
		len(r.Steps) != 2 || !strings.Contains(r.Steps[0].Note, "tls") {
		t.Fatalf("a domain through the VPN: %+v", r)
	}
	// the address the app's query gave is matched by an address rule
	if r = ask(vpn("resolve.example", 443)); r.Index != 4 || r.Outbound != "block" {
		t.Fatalf("an address rule on a domain's address: %+v", r)
	}
	if r = ask(vpn("10.1.2.3", 443)); r.Index != 4 || r.Outbound != "block" {
		t.Fatalf("an address and a port: %+v", r)
	}
	if r = ask(vpn("10.1.2.3", 80)); r.Index != -1 || r.Outbound != "proxy" || r.Action != "final" {
		t.Fatalf("the address on another port: %+v", r)
	}
	q := vpn("app.example", 443)
	q.UID, q.Packages = 10123, []string{"org.example.app"}
	if r = ask(q); r.Index != 5 || r.Outbound != "bypass" {
		t.Fatalf("an app: %+v", r)
	}
	// QUIC by its port, DNS by its port
	if r = ask(routetest.Query{Host: "www.example.ru", Port: 443, Network: "udp", Inbound: "tun-in", Resolve: true}); r.Index != 1 {
		t.Fatalf("QUIC: %+v", r)
	}
	if r = ask(routetest.Query{Host: "192.0.2.7", Port: 53, Network: "udp", Inbound: "tun-in"}); r.Index != 2 || r.Action != "hijack-dns" {
		t.Fatalf("DNS: %+v", r)
	}
	if r = ask(vpn("192.0.2.7", 8080)); r.Index != 8 || r.Outbound != "" || !strings.Contains(r.Steps[0].Note, "not known") {
		t.Fatalf("a reject: %+v", r)
	}
	// an unknown TCP port: the name taken as a TLS or HTTP would carry it; an unknown UDP port: no name (not QUIC)
	if r = ask(vpn("www.example.ru", 8443)); r.Index != 3 || !strings.Contains(r.Steps[0].Note, "TLS or HTTP") {
		t.Fatalf("an unknown TCP port: %+v", r)
	}
	if r = ask(routetest.Query{Host: "www.example.ru", Port: 3478, Network: "udp", Inbound: "tun-in", Resolve: true}); r.Index != -1 ||
		r.Outbound != "proxy" || !strings.Contains(r.Steps[0].Note, "not QUIC") {
		t.Fatalf("an unknown UDP port: %+v", r)
	}
	// SMTP is not sniffed: through the VPN its name is never seen
	if r = ask(vpn("mail.example", 25)); r.Index != -1 || !strings.Contains(r.Steps[0].Note, "skipped") {
		t.Fatalf("SMTP: %+v", r)
	}
	// a fake address stands for its domain, and the address rule for the fake range does not see it
	if r = ask(vpn("www.fake.example", 443)); r.Index != -1 || !r.FakeIP || r.Destination != "www.fake.example:443" ||
		len(r.Resolved) == 0 || !strings.HasPrefix(r.Resolved[0], "198.18.") {
		t.Fatalf("FakeDNS: %+v", r)
	}
	// a fake address the core never gave
	if r = ask(vpn("198.19.255.1", 443)); r.Action != "fakeip" || r.Error == "" {
		t.Fatalf("an unknown fake address: %+v", r)
	}
	// the app's query refused: no connection
	if r = ask(vpn("fail.example", 443)); r.Index != -1 || r.Action != "dns" || r.Error == "" || len(r.Steps) != 0 {
		t.Fatalf("a refused query: %+v", r)
	}
	if r = ask(vpn("v6.example", 443)); r.Index != 13 || r.Destination != "[2001:db8::6]:443" {
		t.Fatalf("IPv6: %+v", r)
	}
	// no DNS asked: the domain as it is, and said so
	if r = ask(routetest.Query{Host: "www.example.ru", Port: 443}); r.Index != 3 || len(r.Notes) != 1 {
		t.Fatalf("a domain without DNS: %+v", r)
	}

	// through the local proxy: the domain reaches the rules, an address rule needs the resolve action
	if r = ask(proxy("resolve.example", 443)); r.Index != 7 || r.Outbound != "bypass" || len(r.Steps) != 3 ||
		len(r.Steps[1].Resolved) != 1 || r.Steps[1].Resolved[0] != "10.9.8.7" {
		t.Fatalf("a resolve action: %+v", r)
	}
	if r = ask(proxy("fail.example", 443)); r.Index != 6 || r.Error == "" {
		t.Fatalf("a failed resolve action: %+v", r)
	}
	if r = ask(routetest.Query{Host: "resolve.example", Port: 443, Inbound: "mixed-in"}); r.Index != -1 ||
		r.Steps[1].Note != "resolve: skipped, no DNS queries asked" {
		t.Fatalf("a resolve not asked for: %+v", r)
	}
	if r = ask(proxy("override.example", 443)); r.Index != 12 || r.Outbound != "block" || !strings.Contains(r.Steps[1].Note, "8443") {
		t.Fatalf("a port override: %+v", r)
	}

	for _, bad := range []string{`{"host": ""}`, `{"host": "x", "network": "icmp"}`, `{"host": "a b"}`,
		`{"host": "x", "inbound": "nope"}`, `not json`} {
		if _, err := RouteTest(instance, bad); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
	if _, err := RouteTest(nil, `{"host": "x"}`); err == nil {
		t.Error("no core: no error")
	}
}

// With dns.reverse_mapping the address the app's query gave names the connection, sniffed or not.
func TestRouteTestReverseMapping(t *testing.T) {
	instance := startTestBox(t, `{
		"log": {"level": "error"},
		"dns": {
			"servers": [{"type": "hosts", "tag": "dns-hosts", "path": [], "predefined": {"mail.example": ["10.9.8.8"]}}],
			"reverse_mapping": true
		},
		"outbounds": [{"type": "direct", "tag": "proxy"}, {"type": "direct", "tag": "bypass"}],
		"route": {"rules": [{"domain": ["mail.example"], "outbound": "bypass"}], "final": "proxy"}
	}`)
	defer instance.Close()
	answer, err := RouteTest(instance, `{"host": "mail.example", "port": 25, "resolve": true}`)
	if err != nil {
		t.Fatal(err)
	}
	var r routetest.Result
	if err = json.Unmarshal([]byte(answer), &r); err != nil || r.Index != 0 || r.Outbound != "bypass" {
		t.Fatalf("%s: %v", answer, err)
	}
}

// A sniff action of one kind of sniffers leaves the other network unsniffed, as the router's does.
func TestRouteTestSniffers(t *testing.T) {
	instance := startTestBox(t, `{
		"log": {"level": "error"},
		"dns": {"servers": [{"type": "hosts", "tag": "dns-hosts", "path": [], "predefined": {"www.example.ru": ["203.0.113.5"]}}]},
		"outbounds": [{"type": "direct", "tag": "proxy"}, {"type": "direct", "tag": "bypass"}],
		"route": {
			"rules": [{"action": "sniff", "sniffer": ["quic"]}, {"domain_suffix": ["example.ru"], "outbound": "bypass"}],
			"final": "proxy"
		}
	}`)
	defer instance.Close()
	ask := func(query string) routetest.Result {
		t.Helper()
		answer, err := RouteTest(instance, query)
		if err != nil {
			t.Fatal(err)
		}
		var r routetest.Result
		if err = json.Unmarshal([]byte(answer), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := ask(`{"host": "www.example.ru", "port": 443, "resolve": true}`); r.Index != -1 || !strings.Contains(r.Steps[0].Note, "TCP is not sniffed") {
		t.Fatalf("TCP under QUIC's sniffer: %+v", r)
	}
	if r := ask(`{"host": "www.example.ru", "port": 443, "network": "udp", "resolve": true}`); r.Index != 1 || r.Outbound != "bypass" {
		t.Fatalf("QUIC: %+v", r)
	}
}

// The rules a subscription enforces against the core, as the build writes them (nikoconf.Build: its DNS rules, route
// rules and rule-sets, the sets real binary files), in every setting of the user's «DNS routing», FakeDNS and
// sniffing: the spec's owner asks the same effect in all eight (2026-12-05). The DNS servers are fixed hosts, the
// remote one's answers in 203.0.113.0/25 and the direct one's in 192.0.2.0/24, so an answer tells its resolver.
//
// What holds in every setting, for an app that asks the VPN's DNS: a refused set's name has no address; a name of a
// set through the proxy or direct gets a FakeDNS address and its connection goes the rule's way on any port, also one
// where nothing can be sniffed (SMTP: the server speaks first) and over UDP that is no QUIC. For an app that has the
// address from elsewhere (its own DoH, strict Private DNS) the name is in the connection alone: found by the sniff,
// which the plan forces, in a TLS, HTTP or QUIC, and not where there is none to find. Those are the exceptions the
// last checks pin down.
func TestRouteTestEnforcedRules(t *testing.T) {
	dir := t.TempDir()
	// a set's file: one rule of its names and subnets together, as the lists' format has it (niko-routes FORMAT.md)
	writeSet := func(name string, rules ...option.DefaultHeadlessRule) string {
		t.Helper()
		path := filepath.Join(dir, name+".srs")
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		var set option.PlainRuleSet
		for _, rule := range rules {
			set.Rules = append(set.Rules, option.HeadlessRule{Type: C.RuleTypeDefault, DefaultOptions: rule})
		}
		if err = srs.Write(file, set, C.RuleSetVersion2); err != nil {
			t.Fatal(err)
		}
		return path
	}
	both := nikoconf.RuleSetHasDomain | nikoconf.RuleSetHasIP
	plan := &nikoconf.EnforcePlan{Rules: []nikoconf.EnforceRule{
		{Do: nikoconf.EnforceReject, Tag: "rules:ads", Kinds: both, Path: writeSet("ads", option.DefaultHeadlessRule{
			DomainSuffix: []string{"ads.example"}, IPCIDR: []string{"198.51.100.128/26"}})},
		{Do: nikoconf.EnforceProxy, Tag: "rules:video", Kinds: both, Path: writeSet("video", option.DefaultHeadlessRule{
			DomainSuffix: []string{"video.example"}, IPCIDR: []string{"198.51.100.192/27"}})},
		{Do: nikoconf.EnforceDirect, Tag: "own:office", Kinds: nikoconf.RuleSetHasDomain,
			Path: writeSet("office", option.DefaultHeadlessRule{DomainSuffix: []string{"office.example"}})},
		{Do: nikoconf.EnforceDirect, Tag: "rules:nets", Kinds: nikoconf.RuleSetHasIP,
			Path: writeSet("nets", option.DefaultHeadlessRule{IPCIDR: []string{"203.0.113.128/25"}})},
	}}
	bean, err := nikofmt.ParseLink("ss://YWVzLTI1Ni1nY206ZmFrZS1zcy1wYXNzd29yZA@198.51.100.10:8388#node", nikofmt.DefaultSettings)
	if err != nil {
		t.Fatal(err)
	}
	bean.InitializeDefaultValues()

	// the build's rules in a core the test can start: no TUN, the outbounds direct ones under the build's tags, the
	// DNS servers fixed hosts under the build's tags, FakeDNS as the build defines it (or not at all)
	start := func(settings nikoconf.Settings, plan *nikoconf.EnforcePlan) *BoxInstance {
		t.Helper()
		built, err := nikoconf.Build(nikoconf.Input{
			Platform: nikoconf.PlatformAndroid,
			Profile:  1,
			Profiles: []nikoconf.Profile{{ID: 1, Group: 1, Order: 1, Bean: bean}},
			Groups:   []nikoconf.Group{{ID: 1, UserOrder: 1, FrontProxy: -1, LandingProxy: -1}},
			Settings: settings,
			Rules: []nikoconf.Rule{{ID: 1, Name: "sites direct", Enabled: true, UserOrder: 1,
				Domains: "domain:direct.example", Outbound: -1}},
			Enforce: plan,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(built.Warnings) != 0 {
			t.Fatalf("the build's warnings: %v", built.Warnings)
		}
		var config struct {
			DNS struct {
				Servers []map[string]any `json:"servers"`
				Rules   []any            `json:"rules"`
			} `json:"dns"`
			Route struct {
				Rules                 []any          `json:"rules"`
				RuleSet               []any          `json:"rule_set"`
				Final                 string         `json:"final"`
				DefaultDomainResolver map[string]any `json:"default_domain_resolver"`
			} `json:"route"`
		}
		if err = json.Unmarshal(built.Config, &config); err != nil {
			t.Fatal(err)
		}
		// a name an outbound is given (a FakeDNS address stands for one) is looked up by the outbound: the direct
		// one's with the direct resolver, by name, past the DNS rules
		if config.Route.DefaultDomainResolver["server"] != "dns-direct" {
			t.Fatalf("the outbounds' resolver: %v", config.Route.DefaultDomainResolver)
		}
		servers := []any{
			map[string]any{"type": "hosts", "tag": "dns-remote", "path": []any{}, "predefined": map[string]any{
				"www.ads.example": []any{"203.0.113.50"}, "www.video.example": []any{"203.0.113.60"},
				"git.office.example": []any{"203.0.113.70"}, "www.other.example": []any{"203.0.113.80"},
				"www.direct.example": []any{"203.0.113.90"},
			}},
			map[string]any{"type": "hosts", "tag": "dns-direct", "path": []any{}, "predefined": map[string]any{
				"www.ads.example": []any{"192.0.2.50"}, "www.video.example": []any{"192.0.2.60"},
				"git.office.example": []any{"192.0.2.70"}, "www.other.example": []any{"192.0.2.80"},
				"www.direct.example": []any{"192.0.2.90"},
			}},
		}
		for _, server := range config.DNS.Servers {
			if server["tag"] == "dns-fake" {
				servers = append(servers, server)
			}
		}
		raw, err := json.Marshal(map[string]any{
			"log": map[string]any{"level": "error"},
			"dns": map[string]any{"servers": servers, "rules": config.DNS.Rules, "final": "dns-remote"},
			"outbounds": []any{
				map[string]any{"type": "direct", "tag": "proxy"},
				map[string]any{"type": "direct", "tag": "bypass"},
				map[string]any{"type": "direct", "tag": "direct"},
			},
			"route": map[string]any{"rules": config.Route.Rules, "rule_set": config.Route.RuleSet, "final": config.Route.Final},
		})
		if err != nil {
			t.Fatal(err)
		}
		return startTestBox(t, string(raw))
	}
	ask := func(instance *BoxInstance, q routetest.Query) routetest.Result {
		t.Helper()
		raw, _ := json.Marshal(q)
		answer, err := RouteTest(instance, string(raw))
		if err != nil {
			t.Fatalf("%+v: %v", q, err)
		}
		var result routetest.Result
		if err = json.Unmarshal([]byte(answer), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	// a connection as the test names it
	type connection struct {
		network string
		port    uint16
	}
	// TLS, a protocol where the server speaks first (no sniff reads it), a UDP that is no QUIC
	everyKind := []connection{{"tcp", 443}, {"tcp", 25}, {"udp", 9999}}

	for _, dnsRouting := range []bool{false, true} {
		for _, fakeDNS := range []bool{false, true} {
			for _, sniffing := range []int{0, 1} {
				at := fmt.Sprintf("DNS routing %v, FakeDNS %v, sniffing %d", dnsRouting, fakeDNS, sniffing)
				settings := nikoconf.DefaultSettings()
				settings.EnableDNSRouting, settings.EnableFakeDNS, settings.TrafficSniffing = dnsRouting, fakeDNS, sniffing
				instance := start(settings, plan)

				// an app that asks the VPN's DNS
				if r := ask(instance, routetest.Query{Host: "www.ads.example", Port: 443, Resolve: true}); r.Action != "dns" || r.Error == "" {
					t.Errorf("%s: a refused set's name resolves: %+v", at, r)
				}
				for _, c := range everyKind {
					q := routetest.Query{Network: c.network, Port: c.port, Resolve: true}
					q.Host = "www.video.example"
					if r := ask(instance, q); !r.FakeIP || r.Outbound != "proxy" || !strings.Contains(r.Rule, "rules:video") {
						t.Errorf("%s: %s/%d to a name of the set through the proxy: %+v", at, c.network, c.port, r)
					}
					q.Host = "git.office.example"
					if r := ask(instance, q); !r.FakeIP || r.Outbound != "bypass" || !strings.Contains(r.Rule, "rules:own:office") {
						t.Errorf("%s: %s/%d to a name of the direct set: %+v", at, c.network, c.port, r)
					}
					// by address, no name needed
					q.Host, q.Resolve = "203.0.113.200", false
					if r := ask(instance, q); r.Outbound != "bypass" || !strings.Contains(r.Rule, "rules:nets") {
						t.Errorf("%s: %s/%d to an address of the direct set: %+v", at, c.network, c.port, r)
					}
					q.Host = "198.51.100.130"
					if r := ask(instance, q); !strings.HasPrefix(r.Action, "reject") {
						t.Errorf("%s: %s/%d to an address of the refused set: %+v", at, c.network, c.port, r)
					}
					q.Host = "198.51.100.200"
					if r := ask(instance, q); r.Outbound != "proxy" || !strings.Contains(r.Rule, "rules:video") {
						t.Errorf("%s: %s/%d to an address of the set through the proxy: %+v", at, c.network, c.port, r)
					}
				}
				// the user's other traffic keeps the user's switches: a name of no set gets a fake address only
				// with the user's FakeDNS, a real one from the remote resolver without
				r := ask(instance, routetest.Query{Host: "www.other.example", Port: 443, Resolve: true})
				if r.FakeIP != fakeDNS || r.Action != "final" || r.Outbound != "proxy" || !fakeDNS && r.Resolved[0] != "203.0.113.80" {
					t.Errorf("%s: a name of no set: %+v", at, r)
				}
				// and the user's own rule its DNS rule only with «DNS routing»: the direct resolver's address then.
				// With the user's sniffing off the rule takes the connection all the same: the plan's sniff is of
				// every connection, and the user's rules by a name see what it finds, as with sniffing on
				r = ask(instance, routetest.Query{Host: "www.direct.example", Port: 443, Resolve: true})
				wantResolved := map[bool]string{true: "192.0.2.90", false: "203.0.113.90"}[dnsRouting]
				if realAddress := dnsRouting || !fakeDNS; r.Outbound != "bypass" || realAddress && r.Resolved[0] != wantResolved || r.FakeIP == realAddress {
					t.Errorf("%s: a name of the user's direct rule: %+v", at, r)
				}

				// an app that has the address from elsewhere: the name is what a sniff finds, forced by the plan
				for _, c := range []connection{{"tcp", 443}, {"tcp", 80}, {"tcp", 8443}, {"udp", 443}} {
					q := routetest.Query{Network: c.network, Port: c.port, Host: "198.51.100.50", Name: "www.ads.example"}
					if r := ask(instance, q); !strings.HasPrefix(r.Action, "reject") {
						t.Errorf("%s: %s/%d by address to a refused name: %+v", at, c.network, c.port, r)
					}
					q.Host, q.Name = "198.51.100.60", "www.video.example"
					if r := ask(instance, q); r.Outbound != "proxy" || !strings.Contains(r.Rule, "rules:video") {
						t.Errorf("%s: %s/%d by address to a name of the set through the proxy: %+v", at, c.network, c.port, r)
					}
					// direct, to the address the app has: nothing resolves the name again
					q.Host, q.Name = "198.51.100.70", "git.office.example"
					if r := ask(instance, q); r.Outbound != "bypass" || r.Destination != fmt.Sprintf("198.51.100.70:%d", c.port) {
						t.Errorf("%s: %s/%d by address to a name of the direct set: %+v", at, c.network, c.port, r)
					}
				}
				// the exceptions: no name in the first bytes, none to match
				for _, c := range []connection{{"tcp", 25}, {"udp", 9999}} {
					q := routetest.Query{Network: c.network, Port: c.port, Host: "198.51.100.50", Name: "www.ads.example"}
					if r := ask(instance, q); r.Action != "final" || r.Outbound != "proxy" {
						t.Errorf("%s: %s/%d by address to a refused name, nothing to sniff: %+v", at, c.network, c.port, r)
					}
				}
				instance.Close()
			}
		}
	}

	// proxy mode, every switch off: the request carries the name; a client that resolved it itself is sniffed
	settings := nikoconf.DefaultSettings()
	settings.ServiceMode = nikoconf.ModeProxy
	settings.EnableDNSRouting, settings.EnableFakeDNS, settings.TrafficSniffing = false, false, 0
	instance := start(settings, plan)
	defer instance.Close()
	for _, port := range []uint16{443, 25} {
		q := routetest.Query{Inbound: "mixed-in", Port: port, Resolve: true}
		q.Host = "www.ads.example"
		if r := ask(instance, q); !strings.HasPrefix(r.Action, "reject") {
			t.Errorf("proxy mode: a request for a refused name, port %d: %+v", port, r)
		}
		q.Host = "www.video.example"
		if r := ask(instance, q); r.FakeIP || r.Outbound != "proxy" || !strings.Contains(r.Rule, "rules:video") {
			t.Errorf("proxy mode: a request for a name of the set through the proxy, port %d: %+v", port, r)
		}
		q.Host = "git.office.example"
		if r := ask(instance, q); r.Outbound != "bypass" || !strings.Contains(r.Rule, "rules:own:office") {
			t.Errorf("proxy mode: a request for a name of the direct set, port %d: %+v", port, r)
		}
	}
	q := routetest.Query{Inbound: "mixed-in", Port: 443, Host: "198.51.100.50", Name: "www.ads.example"}
	if r := ask(instance, q); !strings.HasPrefix(r.Action, "reject") {
		t.Errorf("proxy mode: a request by address for a refused name: %+v", r)
	}

	// What the DNS rules rest on, and the build cannot see: a set of names and subnets has them in one rule. With
	// the subnets in a rule of their own the core's DNS takes that rule for every name asked (an address filter: it
	// would look at the answer's addresses, and an answer of the rule's own is never looked at): a refused set then
	// leaves no name with an address, in any app. The store must give no such file; if the core ever stops doing it,
	// this says so
	apart := &nikoconf.EnforcePlan{Rules: []nikoconf.EnforceRule{{Do: nikoconf.EnforceReject, Tag: "rules:ads", Kinds: both,
		Path: writeSet("ads-apart", option.DefaultHeadlessRule{DomainSuffix: []string{"ads.example"}},
			option.DefaultHeadlessRule{IPCIDR: []string{"198.51.100.128/26"}})}}}
	broken := start(nikoconf.DefaultSettings(), apart)
	defer broken.Close()
	if r := ask(broken, routetest.Query{Host: "www.other.example", Port: 443, Resolve: true}); r.Action != "dns" {
		t.Errorf("a refused set with its subnets in a rule of their own no longer takes every name: %+v", r)
	}
}
