package libcore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"libcore/nikoconf"
	"libcore/nikofmt"
	"libcore/routetest"
	"libcore/ruleset"

	"github.com/miekg/dns"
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

// Honest connect's narrower sniff (nikoconf's narrowSniff: UDP, and TCP on ports 80 and 443 alone) and the names it
// leaves a connection with. A FakeDNS address names the connection on any port, so a rule by a name still takes it.
// The names of a rule that goes direct are answered by the direct resolver, with real addresses: on a port not
// sniffed the rule does not take the connection, and it goes to the proxy. That is why the build keeps the sniff of
// everything where such a rule is there, and with it the rule takes the connection on every port.
func TestRouteTestHonestConnectSniff(t *testing.T) {
	config := func(sniff string) string {
		return `{
		"log": {"level": "error"},
		"dns": {
			"servers": [
				{"type": "hosts", "tag": "dns-direct", "path": [], "predefined": {"git.corp.example": ["203.0.113.9"]}},
				{"type": "fakeip", "tag": "dns-fake", "inet4_range": "198.18.0.0/15", "inet6_range": "fc00::/18"}
			],
			"rules": [
				{"domain_suffix": ["corp.example"], "server": "dns-direct"},
				{"inbound": ["tun-in"], "server": "dns-fake"}
			],
			"final": "dns-direct"
		},
		"outbounds": [
			{"type": "direct", "tag": "proxy"},
			{"type": "direct", "tag": "bypass"}
		],
		"route": {
			"rules": [
				` + sniff + `,
				{"port": [53], "action": "hijack-dns"},
				{"domain_suffix": ["corp.example"], "outbound": "bypass"},
				{"domain_suffix": ["ads.example"], "action": "reject"}
			],
			"final": "proxy"
		}
	}`
	}
	ask := func(instance *BoxInstance, host string, port uint16) routetest.Result {
		t.Helper()
		raw, _ := json.Marshal(routetest.Query{Host: host, Port: port, Inbound: "tun-in", Resolve: true})
		answer, err := RouteTest(instance, string(raw))
		if err != nil {
			t.Fatalf("%s:%d: %v", host, port, err)
		}
		var result routetest.Result
		if err = json.Unmarshal([]byte(answer), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	everything := `{"inbound": ["tun-in", "mixed-in"], "action": "sniff"}`
	narrowed := `{"inbound": ["tun-in", "mixed-in"], "network": ["udp"], "action": "sniff"},
				{"inbound": ["tun-in", "mixed-in"], "network": ["tcp"], "port": [80, 443], "action": "sniff"}`

	// as the build writes it with a rule by a name that goes direct: every connection sniffed
	instance := startTestBox(t, config(everything))
	for _, port := range []uint16{443, 8443, 853} {
		if r := ask(instance, "git.corp.example", port); r.Outbound != "bypass" || r.FakeIP {
			t.Errorf("git.corp.example:%d with every connection sniffed: %+v", port, r)
		}
	}
	instance.Close()

	// what the narrower sniff would do to that rule, and does not do to a name FakeDNS gave an address for
	instance = startTestBox(t, config(narrowed))
	defer instance.Close()
	if r := ask(instance, "git.corp.example", 443); r.Outbound != "bypass" {
		t.Errorf("git.corp.example:443, a port still sniffed: %+v", r)
	}
	if r := ask(instance, "git.corp.example", 8443); r.Index != -1 || r.Outbound != "proxy" {
		t.Errorf("git.corp.example:8443 by its real address, not sniffed: %+v", r)
	}
	if r := ask(instance, "ads.example", 8443); !r.FakeIP || r.Action != "reject" {
		t.Errorf("ads.example:8443 by its FakeDNS address: %+v", r)
	}
}

// earlierCheck is the downloaded rule-sets as a build saw them before the check told how a set is laid out: what a
// set holds alone, so one of domains and IP CIDRs went into a DNS rule whatever its rules.
type earlierCheck struct{ ruleset.Files }

func (e earlierCheck) Kinds(item string, check bool) (int, bool) {
	kinds, ok := e.Files.Kinds(item, check)
	return kinds & (nikoconf.RuleSetHasDomain | nikoconf.RuleSetHasIP), ok
}

// The sets of the rule-set tests below: one that keeps its domains in one rule and its IP CIDRs in another, one with
// both in one rule; the direct resolver's answers (one of another's name in the first set's subnets), the remote
// one's, and the user's rules' ways.
var (
	apartRules = []option.DefaultHeadlessRule{{DomainSuffix: []string{"apart.example"}},
		{IPCIDR: []string{"192.0.2.0/25"}}}
	togetherRules = []option.DefaultHeadlessRule{{DomainSuffix: []string{"together.example"},
		IPCIDR: []string{"192.0.2.128/25"}}}
	directAnswers = map[string]string{
		"www.apart.example.": "192.0.2.10", "www.together.example.": "192.0.2.140",
		"www.other.example.": "198.51.100.80", "cdn.other.example.": "192.0.2.77",
	}
	remoteAnswers = map[string]any{
		"www.apart.example": []any{"203.0.113.10"}, "www.together.example": []any{"203.0.113.20"},
		"www.other.example": []any{"203.0.113.80"}, "cdn.other.example": []any{"203.0.113.90"},
	}
	// the other names as the remote resolver has them
	otherNames = map[string]string{"www.other.example": "203.0.113.80", "cdn.other.example": "203.0.113.90"}
)

const ruleDirect, ruleBlock = int64(-1), int64(-2)

// ruleSetBytes is a binary rule-set of these rules.
func ruleSetBytes(t *testing.T, rules ...option.DefaultHeadlessRule) []byte {
	t.Helper()
	var set option.PlainRuleSet
	for _, rule := range rules {
		set.Rules = append(set.Rules, option.HeadlessRule{Type: C.RuleTypeDefault, DefaultOptions: rule})
	}
	var buf bytes.Buffer
	if err := srs.Write(&buf, set, C.RuleSetVersion2); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// directResolver is the test's direct resolver: it answers directAnswers, and asked is what it was asked since the
// last call, each name once, sorted.
func directResolver(t *testing.T) (port int, asked func() []string) {
	t.Helper()
	var mu sync.Mutex
	var names []string
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &dns.Server{PacketConn: pc, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		name := r.Question[0].Name
		mu.Lock()
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
		mu.Unlock()
		reply := new(dns.Msg)
		reply.SetReply(r)
		if address := directAnswers[name]; address != "" && r.Question[0].Qtype == dns.TypeA {
			reply.Answer = append(reply.Answer, &dns.A{Hdr: dns.RR_Header{Name: name, Rrtype: dns.TypeA,
				Class: dns.ClassINET, Ttl: 60}, A: net.ParseIP(address)})
		}
		w.WriteMsg(reply)
	})}
	go server.ActivateAndServe()
	t.Cleanup(func() { server.Shutdown() })
	return pc.LocalAddr().(*net.UDPAddr).Port, func() []string {
		mu.Lock()
		defer mu.Unlock()
		got := slices.Clone(names)
		names = nil
		slices.Sort(got)
		return got
	}
}

// ruleSetBuild is the build's config of these rules, one profile, no FakeDNS, the rule-sets downloaded in sets.
func ruleSetBuild(t *testing.T, sets nikoconf.RuleSets, rules ...nikoconf.Rule) nikoconf.Result {
	t.Helper()
	bean, err := nikofmt.ParseLink("ss://YWVzLTEyOC1nY206cGFzc3dvcmQ@198.51.100.10:8388#node", nikofmt.DefaultSettings)
	if err != nil {
		t.Fatal(err)
	}
	bean.InitializeDefaultValues()
	settings := nikoconf.DefaultSettings()
	settings.EnableFakeDNS = false
	built, err := nikoconf.Build(nikoconf.Input{
		Platform: nikoconf.PlatformAndroid,
		Profile:  1,
		Profiles: []nikoconf.Profile{{ID: 1, Group: 1, Order: 1, Bean: bean}},
		Groups:   []nikoconf.Group{{ID: 1, UserOrder: 1, FrontProxy: -1, LandingProxy: -1}},
		Settings: settings,
		RuleSets: sets,
		Rules:    rules,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(built.Warnings) != 0 {
		t.Fatalf("the build's warnings: %v", built.Warnings)
	}
	return built
}

// builtRules are the build's DNS and route rules and its rule-sets.
type builtRules struct {
	DNS struct {
		Rules []map[string]any `json:"rules"`
	} `json:"dns"`
	Route struct {
		Rules   []any            `json:"rules"`
		RuleSet []map[string]any `json:"rule_set"`
		Final   string           `json:"final"`
	} `json:"route"`
}

func rulesOf(t *testing.T, built nikoconf.Result) builtRules {
	t.Helper()
	var config builtRules
	if err := json.Unmarshal(built.Config, &config); err != nil {
		t.Fatal(err)
	}
	return config
}

// inDNS are the sets the DNS rules name, sorted.
func (c builtRules) inDNS() []string {
	var tags []string
	for _, rule := range c.DNS.Rules {
		for _, tag := range anyList(rule["rule_set"]) {
			tags = append(tags, tag.(string))
		}
	}
	slices.Sort(tags)
	return tags
}

// startRules starts the build's rules in a core the test can start: no TUN, the outbounds direct ones under the
// build's tags, the remote resolver fixed hosts (remoteAnswers) and the direct one the test's (directPort), under the
// build's tags.
func startRules(t *testing.T, config builtRules, directPort int) *BoxInstance {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"log": map[string]any{"level": "error"},
		"dns": map[string]any{"servers": []any{
			map[string]any{"type": "hosts", "tag": "dns-remote", "path": []any{}, "predefined": remoteAnswers},
			map[string]any{"type": "udp", "tag": "dns-direct", "server": "127.0.0.1", "server_port": directPort},
		}, "rules": config.DNS.Rules, "final": "dns-remote"},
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

// routeAsk is an app's connection to a name it asked the VPN's DNS for, or to an address.
func routeAsk(t *testing.T, instance *BoxInstance, host string) routetest.Result {
	t.Helper()
	raw, _ := json.Marshal(routetest.Query{Network: "tcp", Host: host, Port: 443, Resolve: true})
	answer, err := RouteTest(instance, string(raw))
	if err != nil {
		t.Fatalf("%s: %v", host, err)
	}
	var result routetest.Result
	if err = json.Unmarshal([]byte(answer), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func routeResolved(t *testing.T, instance *BoxInstance, host string) string {
	t.Helper()
	return strings.Join(routeAsk(t, instance, host).Resolved, " ")
}

// leaksEveryName: the set "apart" in the DNS rule of a rule direct sends every name to the direct resolver, whose
// answer is taken where it is in the set's subnets; in a block's, no name resolves.
func leaksEveryName(t *testing.T, direct, block *BoxInstance, asked func() []string) {
	t.Helper()
	if got := routeResolved(t, direct, "www.other.example"); got != "203.0.113.80" {
		t.Errorf("as before, direct: www.other.example is %q", got)
	}
	if got := routeResolved(t, direct, "cdn.other.example"); got != "192.0.2.77" {
		t.Errorf("as before, direct: cdn.other.example is %q, not the direct resolver's answer", got)
	}
	if got := asked(); !slices.Equal(got, []string{"cdn.other.example.", "www.other.example."}) {
		t.Errorf("as before, direct: the direct resolver was asked %v, not every name", got)
	}
	for _, name := range []string{"www.other.example", "cdn.other.example", "www.apart.example"} {
		if got := routeResolved(t, block, name); got != "" {
			t.Errorf("as before, a block: %s is %q", name, got)
		}
	}
	asked()
}

// apartInRouteAlone: the set "apart" in the route rule alone. Direct: the other names are the remote resolver's, the
// set's names and subnets go direct by the route rule, and the direct resolver is asked nothing; a block: the other
// names resolve, the set's names and subnets are refused by the route rule.
func apartInRouteAlone(t *testing.T, direct, block *BoxInstance, asked func() []string) {
	t.Helper()
	for name, address := range otherNames {
		if result := routeAsk(t, direct, name); strings.Join(result.Resolved, " ") != address || result.Outbound != "proxy" {
			t.Errorf("direct: %s is %v by %q", name, result.Resolved, result.Outbound)
		}
	}
	for _, host := range []string{"www.apart.example", "192.0.2.5"} {
		if result := routeAsk(t, direct, host); result.Outbound != "bypass" {
			t.Errorf("direct: %s by %q (%s)", host, result.Outbound, result.Rule)
		}
	}
	if got := asked(); len(got) != 0 {
		t.Errorf("direct: the direct resolver was asked %v", got)
	}
	for name, address := range otherNames {
		if result := routeAsk(t, block, name); strings.Join(result.Resolved, " ") != address || result.Outbound != "proxy" {
			t.Errorf("a block: %s is %v by %q", name, result.Resolved, result.Outbound)
		}
	}
	for _, host := range []string{"www.apart.example", "192.0.2.5"} {
		if result := routeAsk(t, block, host); result.Action != "reject" {
			t.Errorf("a block: %s is %s by %q (%s)", host, result.Action, result.Outbound, result.Rule)
		}
	}
	if got := asked(); len(got) != 0 {
		t.Errorf("a block: the direct resolver was asked %v", got)
	}
}

// A user's own rule-set that keeps its domains in one rule and its IP CIDRs in another, in a rule of the user's:
// the build's config in a core. In a DNS rule the core takes such a set for every name asked (its DNS keeps a
// rule's IP CIDRs for the answer, and a rule of IP CIDRs alone matches any name till then): with the user's rule
// direct every name the device asks goes to the direct resolver, and is answered by it where its answer is in the
// set's subnets; with the rule a block no name resolves. The build reads the file and leaves such a set out of the
// DNS rule: only the route rule has it, which takes the set's names and subnets and nothing else. A set with both in
// one rule stays in the DNS rule, and takes its own names alone.
func TestRouteTestRuleSetOfSubnetsApart(t *testing.T) {
	const (
		apart    = "srs:https://lists.example.com/apart.srs"
		together = "srs:https://lists.example.com/together.srs"
	)
	files := ruleset.Files{Dir: t.TempDir()}
	for item, rules := range map[string][]option.DefaultHeadlessRule{apart: apartRules, together: togetherRules} {
		if err := os.WriteFile(filepath.Join(files.Dir, nikoconf.RuleSetFileName(item)), ruleSetBytes(t, rules...), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	port, askedDirect := directResolver(t)
	// the build's rules in a core; which sets the build's DNS rules name comes with it
	start := func(sets nikoconf.RuleSets, outbound int64) (*BoxInstance, []string) {
		t.Helper()
		built := ruleSetBuild(t, sets,
			nikoconf.Rule{ID: 1, Name: "own list", Enabled: true, UserOrder: 1, Domains: apart, Outbound: outbound},
			nikoconf.Rule{ID: 2, Name: "a list in one rule", Enabled: true, UserOrder: 2, Domains: together, Outbound: -1})
		if len(built.MissingRuleSets) != 0 {
			t.Fatalf("sets left out: %v", built.MissingRuleSets)
		}
		config := rulesOf(t, built)
		return startRules(t, config, port), config.inDNS()
	}

	// As the build was: the set in the DNS rule. The user's rule direct: the direct resolver is asked every name,
	// and its answer is the one where it is in the set's subnets; a block: no name resolves
	direct, inDNS := start(earlierCheck{files}, ruleDirect)
	if !slices.Equal(inDNS, []string{apart, together}) {
		t.Fatalf("as before, the DNS rules' sets: %v", inDNS)
	}
	block, _ := start(earlierCheck{files}, ruleBlock)
	leaksEveryName(t, direct, block, askedDirect)
	direct.Close()
	block.Close()

	// As the build is: the set whose IP CIDRs stand apart is in the route rule alone
	direct, inDNS = start(files, ruleDirect)
	if !slices.Equal(inDNS, []string{together}) {
		t.Errorf("the DNS rules' sets: %v", inDNS)
	}
	block, _ = start(files, ruleBlock)
	apartInRouteAlone(t, direct, block, askedDirect)
	// a name of the set in one rule is the direct resolver's, as its DNS rule says
	if result := routeAsk(t, direct, "www.together.example"); strings.Join(result.Resolved, " ") != "192.0.2.140" ||
		result.Outbound != "bypass" {
		t.Errorf("direct: www.together.example is %v by %q", result.Resolved, result.Outbound)
	}
	if got := askedDirect(); !slices.Equal(got, []string{"www.together.example."}) {
		t.Errorf("direct: the direct resolver was asked %v", got)
	}
	direct.Close()
	block.Close()
}

// byName is what a build saw of a remote set before the app downloaded it: no file read, and a DNS rule took it by its name (one not
// named geoip-…, ip-… or ipcidr…, as the test's are).
type byName struct{}

func (byName) Path(string) string             { return "/not-read" }
func (byName) Kinds(string, bool) (int, bool) { return nikoconf.RuleSetHasDomain, true }

// The same sets as remote ones ("rule-set:https://…"), which the core used to fetch itself: no build read
// them, and a DNS rule took one by its name, so the set whose IP CIDRs stand apart sent every name to the direct
// resolver as an "srs:" one did. Now the app downloads and checks them as "srs:" ones: downloaded, each is a local
// set by its file and in a DNS rule by its check (the one apart in the route rule alone); not downloaded yet, each is
// the core's own remote one, as before, for the route rule, but in no DNS rule, and the config says so
// (MissingRuleSets) for the core to start again once they are here.
func TestRouteTestRemoteRuleSetOfSubnetsApart(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apart.srs":
			w.Write(ruleSetBytes(t, apartRules...))
		case "/together.srs":
			w.Write(ruleSetBytes(t, togetherRules...))
		default:
			http.NotFound(w, r)
		}
	})
	// the lists over https, as the app fetches them; what the core fetches itself comes from the same lists in the
	// clear (a test's certificate is not the core's to trust)
	secure, plain := httptest.NewTLSServer(handler), httptest.NewServer(handler)
	defer secure.Close()
	defer plain.Close()
	apart, together := "rule-set:"+secure.URL+"/apart.srs", "rule-set:"+secure.URL+"/together.srs"
	coreFetches := func(config builtRules) builtRules {
		for _, set := range config.Route.RuleSet {
			if set["type"] == "remote" {
				set["url"] = strings.Replace(set["url"].(string), secure.URL, plain.URL, 1)
			}
		}
		return config
	}
	port, askedDirect := directResolver(t)
	build := func(sets nikoconf.RuleSets, outbound int64) nikoconf.Result {
		t.Helper()
		return ruleSetBuild(t, sets,
			nikoconf.Rule{ID: 1, Name: "own list", Enabled: true, UserOrder: 1, Domains: apart, Outbound: outbound},
			nikoconf.Rule{ID: 2, Name: "a list in one rule", Enabled: true, UserOrder: 2, Domains: together, Outbound: -1})
	}
	types := func(config builtRules) map[string]string {
		got := map[string]string{}
		for _, set := range config.Route.RuleSet {
			got[set["tag"].(string)] = set["type"].(string)
		}
		return got
	}
	notHere := ruleset.Files{Dir: t.TempDir()}

	// As the build was: the core's own remote sets, both in the DNS rules by their names
	asBefore := func(outbound int64) *BoxInstance {
		t.Helper()
		config := coreFetches(rulesOf(t, build(notHere, outbound)))
		config.DNS.Rules = rulesOf(t, build(byName{}, outbound)).DNS.Rules
		if got := config.inDNS(); !slices.Equal(got, []string{apart, together}) {
			t.Fatalf("as before, the DNS rules' sets: %v", got)
		}
		return startRules(t, config, port)
	}
	direct, block := asBefore(ruleDirect), asBefore(ruleBlock)
	leaksEveryName(t, direct, block, askedDirect)
	direct.Close()
	block.Close()

	// As the build is, not downloaded yet: the core's own remote sets for the route rules, in no DNS rule; said to
	// be missing, for the core to start again with their files
	notYet := build(notHere, ruleDirect)
	if !slices.Equal(notYet.MissingRuleSets, []string{apart, together}) {
		t.Errorf("not downloaded, missing: %v", notYet.MissingRuleSets)
	}
	config := rulesOf(t, notYet)
	if got := config.inDNS(); len(got) != 0 {
		t.Errorf("not downloaded, the DNS rules' sets: %v", got)
	}
	if got := types(config); got[apart] != "remote" || got[together] != "remote" {
		t.Errorf("not downloaded: %v", got)
	}
	direct = startRules(t, coreFetches(config), port)
	block = startRules(t, coreFetches(rulesOf(t, build(notHere, ruleBlock))), port)
	apartInRouteAlone(t, direct, block, askedDirect)
	// the set in one rule: its names go direct by the route rule, resolved by the remote resolver meanwhile
	if result := routeAsk(t, direct, "www.together.example"); strings.Join(result.Resolved, " ") != "203.0.113.20" ||
		result.Outbound != "bypass" {
		t.Errorf("not downloaded, direct: www.together.example is %v by %q", result.Resolved, result.Outbound)
	}
	if got := askedDirect(); len(got) != 0 {
		t.Errorf("not downloaded: the direct resolver was asked %v", got)
	}
	direct.Close()
	block.Close()

	// As the build is, downloaded by the app (ruleset.Files, as the daemon's and the app's store): local sets by their
	// files, the one apart in the route rule alone, the other in its DNS rule
	files := ruleset.Files{Dir: t.TempDir()}
	client := &ruleset.Client{Transport: secure.Client().Transport}
	for _, item := range []string{apart, together} {
		if _, err := files.Download(context.Background(), client, item); err != nil {
			t.Fatal(err)
		}
	}
	downloaded := build(files, ruleDirect)
	if len(downloaded.MissingRuleSets) != 0 {
		t.Errorf("downloaded, missing: %v", downloaded.MissingRuleSets)
	}
	config = rulesOf(t, downloaded)
	if got := config.inDNS(); !slices.Equal(got, []string{together}) {
		t.Errorf("downloaded, the DNS rules' sets: %v", got)
	}
	if got := types(config); got[apart] != "local" || got[together] != "local" {
		t.Errorf("downloaded: %v", got)
	}
	// nothing is fetched now
	secure.Close()
	plain.Close()
	direct = startRules(t, config, port)
	block = startRules(t, rulesOf(t, build(files, ruleBlock)), port)
	apartInRouteAlone(t, direct, block, askedDirect)
	if result := routeAsk(t, direct, "www.together.example"); strings.Join(result.Resolved, " ") != "192.0.2.140" ||
		result.Outbound != "bypass" {
		t.Errorf("downloaded, direct: www.together.example is %v by %q", result.Resolved, result.Outbound)
	}
	if got := askedDirect(); !slices.Equal(got, []string{"www.together.example."}) {
		t.Errorf("downloaded, direct: the direct resolver was asked %v", got)
	}
	direct.Close()
	block.Close()
}

// anyList is a JSON list, or one value where the config has a list of one written so.
func anyList(v any) []any {
	switch v := v.(type) {
	case nil:
		return nil
	case []any:
		return v
	default:
		return []any{v}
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
