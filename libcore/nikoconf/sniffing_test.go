package nikoconf

import (
	"reflect"
	"testing"
)

// TestSniffRules is the app's SniffingTest: with honest connect TCP is sniffed on ports 80 and 443 alone, unless a
// rule of the user's matches by a protocol of TCP.
func TestSniffRules(t *testing.T) {
	inbound := []any{tagTun, tagMixed}
	all := []object{{"inbound": inbound, "action": "sniff"}}
	narrow := []object{
		{"inbound": inbound, "network": []any{"udp"}, "action": "sniff"},
		{"inbound": inbound, "network": []any{"tcp"}, "port": []any{int64(80), int64(443)}, "action": "sniff"},
	}
	custom := func(json string) *option {
		rule := newOption(object{"outbound": tagProxy})
		rule.custom = json
		return rule
	}
	by := func(action string, protocols ...any) *option {
		return newOption(object{"protocol": protocols, "action": action})
	}
	byDomain := newOption(object{"domain_suffix": []any{"example.org"}, "outbound": tagBypass})
	logical := `{"type": "logical", "mode": "or", "rules": [{"port": 22}, {"protocol": ["rdp"]}]}`
	for _, c := range []struct {
		name          string
		honestConnect bool
		rules         []*option
		want          []object
	}{
		{"without honest connect", false, nil, all},
		{"honest connect", true, []*option{byDomain}, narrow},
		{"a rule by tls", true, []*option{byDomain, by("route", "tls")}, all},
		{"a rule by bittorrent", true, []*option{by("reject", "bittorrent")}, all},
		{"a rule by ssh among UDP's", true, []*option{by("reject", "quic", "ssh")}, all},
		// UDP's protocols are sniffed either way
		{"a rule by UDP's protocols", true, []*option{by("reject", "quic", "stun", "dtls", "ntp")}, narrow},
		// a rule's own JSON counts as the core reads it: its protocol, and a logical rule's rules
		{"a protocol of the rule's own JSON", true, []*option{custom(`{"protocol": "http"}`)}, all},
		{"a logical rule", true, []*option{custom(logical)}, all},
		{"a logical rule of UDP's", true, []*option{custom(`{"rules": [{"protocol": ["quic"]}]}`)}, narrow},
	} {
		got, err := sniffRules(inbound, c.honestConnect, c.rules)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	for _, protocol := range []string{"tls", "http", "dns", "bittorrent", "ssh", "rdp"} {
		if !matchesByStreamProtocol(object{"protocol": []any{protocol}}) {
			t.Errorf("%s is sniffed off TCP", protocol)
		}
	}
	if _, err := sniffRules(inbound, true, []*option{custom(`{"protocol": `)}); err == nil {
		t.Error("a rule whose own JSON does not parse: no error")
	}
}
