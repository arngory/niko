package nikoconf

import (
	"encoding/json"
	"reflect"
	"testing"
)

// TestNarrowSniff is the app's SniffingTest: with honest connect TCP is sniffed on ports 80 and 443 alone for the
// inbounds that wait for the dial, unless a rule of the finished config would stop matching.
func TestNarrowSniff(t *testing.T) {
	both := []any{tagTun, tagMixed}
	narrow := func(inbound ...any) []any {
		return []any{
			object{"inbound": inbound, "network": []any{"udp"}, "action": "sniff"},
			object{"inbound": inbound, "network": []any{"tcp"}, "port": []any{int64(80), int64(443)}, "action": "sniff"},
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
	vpn := sniffNarrowing{inbounds: both, deferring: both, namesByFakeDNS: true, dnsRouting: true}
	direct := object{"domain_suffix": []any{"example.org"}, "outbound": tagBypass}
	for _, c := range []struct {
		name string
		n    sniffNarrowing
		rule any
		want []any
	}{
		{"no rules of the user's", vpn, nil, narrow(tagTun, tagMixed)},
		{"by an address, direct", vpn, object{"ip_cidr": []any{"203.0.113.0/24"}, "outbound": tagBypass}, narrow(tagTun, tagMixed)},
		{"by an IP rule-set, direct", vpn, object{"rule_set": []any{"geoip:ru", "rule-set:https://lists.example/geoip-ru.srs"},
			"outbound": tagBypass}, narrow(tagTun, tagMixed)},
		// a FakeDNS address names the connection: a name rule to the proxy, a block, another profile
		{"by a name, to the proxy", vpn, object{"domain_suffix": []any{"example.org"}, "outbound": tagProxy}, narrow(tagTun, tagMixed)},
		{"by a name, refused", vpn, object{"domain": []any{"ads.example"}, "action": "reject"}, narrow(tagTun, tagMixed)},
		// the direct resolver answers a direct rule's names with real addresses: only the sniff names those
		{"by a name, direct", vpn, direct, nil},
		{"by a rule-set of names, direct", vpn, object{"rule_set": []any{"geosite:ru"}, "outbound": tagBypass}, nil},
		{"by a keyword, direct", vpn, object{"domain_keyword": []any{"cdn"}, "outbound": tagBypass}, nil},
		{"by a name in a logical rule, direct", vpn, parse(`{"type": "logical", "mode": "and", "outbound": "bypass",
			"rules": [{"port": [993]}, {"domain_regex": ["^mail\\."]}]}`), nil},
		{"by a name, direct, DNS routing off", sniffNarrowing{inbounds: both, deferring: both, namesByFakeDNS: true}, direct,
			narrow(tagTun, tagMixed)},
		// no FakeDNS: every connection comes by a real address
		{"by a name, to the proxy, no FakeDNS", sniffNarrowing{inbounds: both, deferring: both, dnsRouting: true},
			object{"domain_suffix": []any{"example.org"}, "outbound": tagProxy}, nil},
		{"by an address, no FakeDNS", sniffNarrowing{inbounds: both, deferring: both, dnsRouting: true},
			object{"ip_cidr": []any{"203.0.113.0/24"}, "outbound": tagBypass}, narrow(tagTun, tagMixed)},
		// a rule a subscription enforces: FakeDNS gives the names, and an app with a resolver of its own still needs the sniff
		{"by an enforced set, refused", vpn, object{"rule_set": []any{"rules:ru-inside-only"}, "action": "reject"}, nil},
		{"by an enforced set in a logical rule", vpn, parse(`{"type": "logical", "mode": "and", "outbound": "proxy",
			"rules": [{"port": [443]}, {"rule_set": ["rules:own:acme"]}]}`), nil},
		{"by a set of the user's, to the proxy", vpn, object{"rule_set": []any{"srs:acme"}, "outbound": tagProxy},
			narrow(tagTun, tagMixed)},
		// what only a sniff of TCP tells
		{"by tls", vpn, object{"protocol": []any{"tls"}, "outbound": tagProxy}, nil},
		{"by bittorrent among UDP's", vpn, object{"protocol": []any{"quic", "bittorrent"}, "action": "reject"}, nil},
		{"by a protocol as one string", vpn, parse(`{"protocol": "ssh", "outbound": "proxy"}`), nil},
		{"by a client", vpn, parse(`{"client": ["OpenSSH"], "action": "reject"}`), nil},
		{"by a protocol in a logical rule", vpn, parse(`{"type": "logical", "mode": "or", "action": "reject",
			"rules": [{"port": [22]}, {"protocol": ["rdp"]}]}`), nil},
		// UDP's protocols are sniffed either way
		{"by UDP's protocols", vpn, object{"protocol": []any{"quic", "stun", "dtls", "ntp"}, "action": "reject"},
			narrow(tagTun, tagMixed)},
		// the system and mixed stacks accept the app's SYN at once: nothing to gain there
		{"a TUN that does not wait", sniffNarrowing{inbounds: both, deferring: []any{tagMixed}, namesByFakeDNS: true,
			dnsRouting: true}, nil, append([]any{object{"inbound": []any{tagTun}, "action": "sniff"}}, narrow(tagMixed)...)},
		{"the local proxy alone", sniffNarrowing{inbounds: []any{tagMixed}, deferring: []any{tagMixed}}, nil, narrow(tagMixed)},
	} {
		var user []any
		if c.rule != nil {
			user = []any{c.rule}
		}
		config := object{"route": object{"rules": builtIn(object{"inbound": c.n.inbounds, "action": "sniff"}, user...)}}
		narrowSniff(config, c.n)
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
	narrowSniff(changed, vpn)
	if rules := changed["route"].(object)["rules"].([]any); len(rules) != 1 {
		t.Errorf("a sniff rule not the build's: %v", rules)
	}
	narrowSniff(object{}, vpn)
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
