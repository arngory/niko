package nikoconf

import (
	"encoding/json"
	"reflect"
	"testing"
)

// TestNarrowSniff is the app's SniffingTest: with honest connect TCP is sniffed on ports 80 and 443 alone, to an
// address, for the inbounds that wait for the dial, unless a rule of the finished config would stop matching; and the
// reason it does not hold.
func TestNarrowSniff(t *testing.T) {
	both := []any{tagTun, tagMixed}
	narrow := func(inbound ...any) []any {
		return []any{
			object{"inbound": inbound, "network": []any{"udp"}, "action": "sniff"},
			object{"inbound": inbound, "network": []any{"tcp"}, "port": []any{int64(80), int64(443)},
				"ip_cidr": []any{"0.0.0.0/0", "::/0"}, "action": "sniff"},
		}
	}
	// the build's own rules around the user's: the LAN zone refused, the sniff, the DNS hijacks
	builtIn := func(sniff object, rules ...any) []any {
		return append([]any{
			object{"domain_suffix": []any{lanZone}, "action": "reject"},
			sniff,
			object{"port": []any{int64(53)}, "action": "hijack-dns"},
			object{"protocol": []any{"dns"}, "action": "hijack-dns"},
		}, rules...)
	}
	parse := func(text string) object {
		var rule object
		if err := json.Unmarshal([]byte(text), &rule); err != nil {
			t.Fatal(err)
		}
		return rule
	}
	vpn := sniffNarrowing{inbounds: both, deferring: both, isVPN: true, awaitsDial: true}
	off := func(reason HonestOff) sniffNarrowing { n := vpn; n.namesOff = reason; return n }
	direct := object{"domain_suffix": []any{"example.org"}, "outbound": tagBypass}
	enforced := object{"rule_set": []any{"rules:ru-inside-only"}, "action": "reject"}
	privateDNS := off(HonestPrivateDNS)
	privateDNS.enforcedNamesOff = HonestPrivateDNS
	toProxy := object{"domain_suffix": []any{"example.org"}, "outbound": tagProxy}
	byAddress := object{"ip_cidr": []any{"203.0.113.0/24"}, "outbound": tagBypass}
	proxyMode := sniffNarrowing{inbounds: []any{tagMixed}, deferring: []any{tagMixed}, awaitsDial: true,
		namesOff: HonestProxyMode}
	type testCase struct {
		name string
		n    sniffNarrowing
		rule any
		want []any
		off  HonestOff
	}
	cases := []testCase{
		{"no rules of the user's", vpn, nil, narrow(tagTun, tagMixed), ""},
		{"by an address, direct", vpn, byAddress, narrow(tagTun, tagMixed), ""},
		{"by an IP rule-set, direct", vpn, object{"rule_set": []any{"geoip:ru", "rule-set:https://lists.example/geoip-ru.srs"},
			"outbound": tagBypass}, narrow(tagTun, tagMixed), ""},
		// a FakeDNS address names the connection: a name rule to the proxy, a block, another profile
		{"by a name, to the proxy", vpn, toProxy, narrow(tagTun, tagMixed), ""},
		{"by a name, refused", vpn, object{"domain": []any{"ads.example"}, "action": "reject"}, narrow(tagTun, tagMixed), ""},
		// a direct rule's names get FakeDNS addresses too where honest connect holds (variant A, honestDirectNames)
		{"by a name, direct", vpn, direct, narrow(tagTun, tagMixed), ""},
		{"by a rule-set of names, direct", vpn, object{"rule_set": []any{"geosite:ru"}, "outbound": tagBypass},
			narrow(tagTun, tagMixed), ""},
		{"by a keyword, direct", vpn, object{"domain_keyword": []any{"cdn"}, "outbound": tagBypass}, narrow(tagTun, tagMixed), ""},
		{"by a name in a logical rule, direct", vpn, parse(`{"type": "logical", "mode": "and", "outbound": "bypass",
			"rules": [{"port": [993]}, {"domain_regex": ["^mail\\."]}]}`), narrow(tagTun, tagMixed), ""},
		// a rule a subscription enforces: FakeDNS gives its names whatever the user's FakeDNS and JSON say; an app with a
		// resolver of its own is told by the sniff of 80 and 443
		{"by an enforced set, refused", vpn, enforced, narrow(tagTun, tagMixed), ""},
		{"by an enforced set in a logical rule", vpn, parse(`{"type": "logical", "mode": "and", "outbound": "proxy",
			"rules": [{"port": [443]}, {"rule_set": ["rules:own:acme"]}]}`), narrow(tagTun, tagMixed), ""},
		{"by an enforced set, FakeDNS off", off(HonestFakeDNSOff), enforced, narrow(tagTun, tagMixed), ""},
		{"by an enforced set, the user's JSON", off(HonestCustomJSON), enforced, narrow(tagTun, tagMixed), ""},
		{"by an enforced set, strict Private DNS", privateDNS, enforced, nil, HonestPrivateDNS},
		{"by a set of the user's, to the proxy", vpn, object{"rule_set": []any{"srs:acme"}, "outbound": tagProxy},
			narrow(tagTun, tagMixed), ""},
		// what only a sniff of TCP tells
		{"by tls", vpn, object{"protocol": []any{"tls"}, "outbound": tagProxy}, nil, HonestProtocolRule},
		{"by bittorrent among UDP's", vpn, object{"protocol": []any{"quic", "bittorrent"}, "action": "reject"}, nil,
			HonestProtocolRule},
		{"by a protocol as one string", vpn, parse(`{"protocol": "ssh", "outbound": "proxy"}`), nil, HonestProtocolRule},
		{"by a client", vpn, parse(`{"client": ["OpenSSH"], "action": "reject"}`), nil, HonestProtocolRule},
		{"by a protocol in a logical rule", vpn, parse(`{"type": "logical", "mode": "or", "action": "reject",
			"rules": [{"port": [22]}, {"protocol": ["rdp"]}]}`), nil, HonestProtocolRule},
		// UDP's protocols are sniffed either way
		{"by UDP's protocols", vpn, object{"protocol": []any{"quic", "stun", "dtls", "ntp"}, "action": "reject"},
			narrow(tagTun, tagMixed), ""},
		// the system and mixed stacks accept the app's SYN at once: nothing to gain there
		{"a TUN that does not wait", sniffNarrowing{inbounds: both, deferring: []any{tagMixed}, isVPN: true, awaitsDial: true},
			nil, append([]any{object{"inbound": []any{tagTun}, "action": "sniff"}}, narrow(tagMixed)...), HonestStack},
		{"the local proxy alone", proxyMode, nil, narrow(tagMixed), ""},
		{"the local proxy alone, a rule by a name", proxyMode, toProxy, nil, HonestProxyMode},
		// no outbound waits for the node's answer to its dial: every connection sniffed
		{"no niko-ack", sniffNarrowing{inbounds: both, deferring: both, isVPN: true}, nil, nil, HonestNode},
	}
	// no FakeDNS: every connection comes by a real address, and a rule by a name needs the sniff of them all
	for _, reason := range []HonestOff{HonestFakeDNSOff, HonestPrivateDNS, HonestCustomJSON} {
		cases = append(cases,
			testCase{"by a name, to the proxy, " + string(reason), off(reason), toProxy, nil, reason},
			testCase{"by a name, direct, " + string(reason), off(reason), direct, nil, reason},
			testCase{"by an address, " + string(reason), off(reason), byAddress, narrow(tagTun, tagMixed), ""})
	}
	for _, c := range cases {
		var user []any
		if c.rule != nil {
			user = []any{c.rule}
		}
		config := object{"route": object{"rules": builtIn(object{"inbound": c.n.inbounds, "action": "sniff"}, user...)}}
		if got := narrowSniff(config, c.n); got != c.off {
			t.Errorf("%s: the reason %q, want %q", c.name, got, c.off)
		}
		want := builtIn(object{"inbound": c.n.inbounds, "action": "sniff"}, user...)
		if c.want != nil {
			want = append(append(append([]any{}, want[:1]...), c.want...), want[2:]...)
		}
		if got := config["route"].(object)["rules"]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n%v\nwant\n%v", c.name, got, want)
		}
	}
	// a sniff rule the user's JSON changed is left as it is
	changed := object{"route": object{"rules": []any{object{"inbound": both, "action": "sniff", "timeout": "100ms"}}}}
	if got := narrowSniff(changed, vpn); got != HonestCustomJSON {
		t.Errorf("a sniff rule not the build's: the reason %q", got)
	}
	if rules := changed["route"].(object)["rules"].([]any); len(rules) != 1 {
		t.Errorf("a sniff rule not the build's: %v", rules)
	}
	if got := narrowSniff(object{}, vpn); got != HonestCustomJSON {
		t.Errorf("no rules: the reason %q", got)
	}
}

// TestNamesOff is the app's SniffingTest.whyNamesDoNotComeByFakeDns.
func TestNamesOff(t *testing.T) {
	for _, c := range []struct {
		vpn, fake, private, custom bool
		want                       HonestOff
	}{
		{true, true, false, false, ""},
		{false, false, true, true, HonestProxyMode},
		{true, false, true, true, HonestFakeDNSOff},
		{true, true, true, true, HonestPrivateDNS},
		{true, true, false, true, HonestCustomJSON},
	} {
		if got := namesOff(c.vpn, c.fake, c.private, c.custom); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

// TestHonestDirectNames is the app's SniffingTest.directNamesResolvedBeforeTheirRule.
func TestHonestDirectNames(t *testing.T) {
	both := []any{tagTun, tagMixed}
	sniff := object{"inbound": both, "action": "sniff"}
	// a set of addresses by any name: the user's srs: by its URL
	blocked := object{"domain_suffix": []any{"blocked.example"}, "rule_set": []any{"srs:https://lists.example/blocked.srs"},
		"outbound": tagProxy}
	refused := object{"ip_cidr": []any{"198.51.100.0/24"}, "action": "reject"}
	resolveAll := object{"inbound": both, "action": "resolve", "strategy": "prefer_ipv4"}
	direct := object{"domain_suffix": []any{"example.ru"}, "rule_set": []any{"geoip-ru"}, "outbound": tagBypass,
		"tcp_desync": object{"split": []any{"1"}}}
	directByAddress := object{"ip_cidr": []any{"192.0.2.0/24"}, "outbound": tagBypass}
	inverted := object{"domain": []any{"a.example"}, "invert": true, "outbound": tagBypass}
	var logical object
	if err := json.Unmarshal([]byte(`{"type": "logical", "mode": "and", "outbound": "bypass",
		"rules": [{"port": [993]}, {"domain": ["m.example"]}]}`), &logical); err != nil {
		t.Fatal(err)
	}
	second := object{"domain": []any{"b.example"}, "outbound": tagBypass}
	config := object{"route": object{"rules": []any{sniff, blocked, refused, resolveAll, direct, directByAddress, inverted,
		logical, second}}}
	honestDirectNames(config, "ipv4_only")
	resolveDirect := object{"domain_suffix": []any{"example.ru"}, "rule_set": []any{"geoip-ru"}, "action": "resolve",
		"server": "dns-direct", "strategy": "ipv4_only"}
	resolveSecond := object{"domain": []any{"b.example"}, "action": "resolve", "server": "dns-direct", "strategy": "ipv4_only"}
	want := []any{
		sniff, blocked, refused, resolveAll,
		// the copies: the rules above that route by an address, the resolve and the sniff left out
		resolveDirect, blocked, refused, direct,
		directByAddress, inverted, logical,
		resolveSecond, blocked, refused, direct, directByAddress, second,
	}
	if got := config["route"].(object)["rules"]; !reflect.DeepEqual(got, want) {
		t.Errorf("got\n%v\nwant\n%v", got, want)
	}
	// the direct DNS's own strategy where it has none of its own
	one := object{"route": object{"rules": []any{second}}}
	honestDirectNames(one, "")
	noStrategy := object{"domain": []any{"b.example"}, "action": "resolve", "server": "dns-direct"}
	if got := one["route"].(object)["rules"]; !reflect.DeepEqual(got, []any{noStrategy, second}) {
		t.Errorf("no strategy: %v", got)
	}
}

// TestChangesDNSAnswers is the app's SniffingTest.dnsRulesOfTheUsersJson.
func TestChangesDNSAnswers(t *testing.T) {
	for text, changes := range map[string]bool{
		"": false,
		`{"route": {"rules+": [{"domain": ["example.org"], "outbound": "bypass"}]}}`: false,
		`{"dns": {"independent_cache": true}}`:                                       false,
		// refused, or answered by FakeDNS: no real address for a name
		`{"dns": {"+rules": [{"domain_suffix": ["ads.example"], "action": "reject"}]}}`:                                           false,
		`{"dns": {"rules+": [{"domain_suffix": ["example.org"], "server": "dns-fake"}]}}`:                                         false,
		`{"dns": {"+rules": [{"domain_suffix": ["example.org"], "server": "dns-direct"}]}}`:                                       true,
		`{"dns": {"rules+": [{"domain": ["a.example"], "action": "reject"}, {"domain": ["b.example"], "server": "dns-remote"}]}}`: true,
		`{"dns": {"+rules": [{"domain": ["example.org"], "action": "predefined", "answer": ["example.org. IN A 192.0.2.1"]}]}}`:   true,
		// the build's rules replaced: what answers a name is the user's to say
		`{"dns": {"rules": []}}`: true,
	} {
		if got := changesDNSAnswers(text); got != changes {
			t.Errorf("%s: %v, want %v", text, got, changes)
		}
	}
}

// TestReplacesFakeDNS is the app's SniffingTest.fakeDnsOfTheUsersJson.
func TestReplacesFakeDNS(t *testing.T) {
	for text, replaces := range map[string]bool{
		"":                       false,
		`{"dns": {"rules": []}}`: false,
		`{"dns": {"servers+": [{"tag": "dns-my", "type": "local"}]}}`:                                 false,
		`{"dns": {"servers": [{"tag": "dns-fake", "type": "local"}]}}`:                                true,
		`{"dns": {"+servers": [{"tag": "dns-fake", "type": "fakeip", "inet4_range": "10.0.0.0/8"}]}}`: true,
	} {
		if got := replacesFakeDNS(text); got != replaces {
			t.Errorf("%s: %v, want %v", text, got, replaces)
		}
	}
}
