package nikoconf

import (
	"reflect"
	"slices"
	"strings"

	"libcore/nikofmt"
)

// The app's fmt/Sniffing.kt, which says why: with honest connect the config's sniff rule, of every connection, becomes
// one of UDP and one of TCP on ports 80 and 443 alone, to an address (variant D), in the finished config; and the
// names of the rules that go direct get FakeDNS addresses, resolved before their rule (variant A, honestDirectNames).

// HonestOff is why honest connect does not hold in a running config (HonestOff): the switch's sub-line. Empty where
// it holds.
type HonestOff string

const (
	// no outbound of the profile waits for the node's answer to its dial: no niko-ack in its link
	HonestNode HonestOff = "NODE"
	// the VPN's stack answers an app's SYN at once (system, mixed): only gVisor's waits for the dial
	HonestStack HonestOff = "STACK"
	// the local proxy alone: a name the proxy is asked for by address is told by the sniff alone
	HonestProxyMode HonestOff = "PROXY_MODE"
	// FakeDNS is off: the apps' connections come by real addresses, and only the sniff names them
	HonestFakeDNSOff HonestOff = "FAKE_DNS_OFF"
	// strict Private DNS takes the apps' DNS past the VPN's: no FakeDNS address names their connections
	HonestPrivateDNS HonestOff = "PRIVATE_DNS"
	// the user's JSON (the settings' or the profile's) changes the DNS answers or the sniff
	HonestCustomJSON HonestOff = "CUSTOM_JSON"
	// a rule matches by what only a sniff of every connection tells: a protocol or a client
	HonestProtocolRule HonestOff = "PROTOCOL_RULE"
	// a rule the node's subscription enforces: it must match whatever the switches say (rules-v1 §6)
	HonestNodeRules HonestOff = "NODE_RULES"
)

// namesOff is namesOff: why the apps' connections through the VPN do not come with their names, or "" where FakeDNS
// gives them.
func namesOff(isVPN, useFakeDNS, privateDNS, customDNS bool) HonestOff {
	switch {
	case !isVPN:
		return HonestProxyMode
	case !useFakeDNS:
		return HonestFakeDNSOff
	case privateDNS:
		return HonestPrivateDNS
	case customDNS:
		return HonestCustomJSON
	}
	return ""
}

// streamProtocols are what the core's sniff action can read off a TCP connection's first bytes (route.Router's stream
// sniffers); a rule's other protocols (quic, stun, dtls, ntp) are UDP's.
var streamProtocols = []string{"tls", "http", "dns", "bittorrent", "ssh", "rdp"}

// sniffedWebPorts are the TCP ports sniffed with honest connect: HTTP's and TLS's, where the client speaks first and
// names the site.
var sniffedWebPorts = []any{int64(80), int64(443)}

// sniffInbounds are the inbounds of the config's sniff rule.
func (b *builder) sniffInbounds() []any {
	if b.isVPN {
		return append([]any{tagTun}, b.mixedTags()...)
	}
	return b.mixedTags()
}

// sniffNarrowing is what the build knows for narrowSniff (SniffNarrowing).
type sniffNarrowing struct {
	// those of the config's sniff rule
	inbounds []any
	// those of them that open the app's connection only once the core says the destination is reached: the TUN on
	// the gVisor stack (the system and mixed stacks have the kernel accept the SYN at once) and the local proxy (a
	// SOCKS request is answered after the dial; an HTTP CONNECT before it, and no rule tells the two apart)
	deferring []any
	// the config is the VPN's (its TUN among the inbounds)
	isVPN bool
	// an outbound of the profile waits for the node's answer to its dial (await_dial)
	awaitsDial bool
	// why the apps' connections do not come with their names (namesOff), or "" where FakeDNS gives them, the names of
	// the rules that go direct among them (honestDirectNames)
	namesOff HonestOff
}

// ruleStrings are a rule field's values: a list's, or the one.
func ruleStrings(value any) []string {
	switch v := value.(type) {
	case nil:
		return nil
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if item != nil {
				out = append(out, javaToString(item))
			}
		}
		return out
	default:
		return []string{javaToString(v)}
	}
}

// changesDNSAnswers: the user's JSON (the settings' or the profile's, which the build has merged) has a say in which
// names FakeDNS answers: it replaces the build's DNS rules, or puts among them one that answers from another server
// or with answers of its own. A rule that refuses, or sends to FakeDNS, gives no app a real address.
func changesDNSAnswers(text string) bool {
	if nikofmt.KtIsBlank(text) {
		return false
	}
	custom, _ := nikofmt.GsonMap(text)
	dns, _ := custom["dns"].(object)
	if _, replaced := dns["rules"]; replaced {
		return true
	}
	for _, added := range []string{"+rules", "rules+"} {
		rules, _ := dns[added].([]any)
		for _, item := range rules {
			rule, _ := item.(object)
			if server, routed := rule["server"]; rule["action"] == "predefined" || routed && server != nil && server != "dns-fake" {
				return true
			}
		}
	}
	return false
}

func innerRules(rule object) []object {
	list, _ := rule["rules"].([]any)
	var out []object
	for _, item := range list {
		if m, ok := item.(object); ok {
			out = append(out, m)
		}
	}
	return out
}

// matchesBySniffedStream: the rule, as the core reads it, matches by what only a sniff of TCP tells: a protocol read
// off a stream, or a client. A logical rule does where a rule in it does; a DNS hijack by protocol does not count.
func matchesBySniffedStream(rule object) bool {
	if rule["action"] == "hijack-dns" {
		return false
	}
	if slices.ContainsFunc(ruleStrings(rule["protocol"]), func(p string) bool { return slices.Contains(streamProtocols, p) }) ||
		len(ruleStrings(rule["client"])) > 0 {
		return true
	}
	return slices.ContainsFunc(innerRules(rule), matchesBySniffedStream)
}

func underLanZone(name string) bool { return name == lanZone || strings.HasSuffix(name, "."+lanZone) }

// matchesByName: the rule matches by a name: a domain, or a rule-set that may hold domains (one not named as an IP
// one). Names under niko.internal do not count: the devices' addresses have rules of their own.
func matchesByName(rule object) bool {
	notLan := func(name string) bool { return !underLanZone(name) }
	if slices.ContainsFunc(ruleStrings(rule["domain"]), notLan) || slices.ContainsFunc(ruleStrings(rule["domain_suffix"]), notLan) {
		return true
	}
	for _, key := range []string{"domain_keyword", "domain_regex", "geosite"} {
		if len(ruleStrings(rule[key])) > 0 {
			return true
		}
	}
	if slices.ContainsFunc(ruleStrings(rule["rule_set"]), func(tag string) bool { return !isIPRuleSetName(tag) }) {
		return true
	}
	return slices.ContainsFunc(innerRules(rule), matchesByName)
}

// usesEnforcedSet: the rule (or one inside it) is by a set of a rule the subscription enforces (its tag under
// enforcedTagPrefix). Such a rule needs every connection sniffed whatever FakeDNS gives: an app that took its address
// from a resolver of its own (its DoH, a strict Private DNS) comes by the address, and the name in its first bytes is
// all that tells the set's rule it is the set's.
func usesEnforcedSet(rule object) bool {
	if slices.ContainsFunc(ruleStrings(rule["rule_set"]), func(tag string) bool { return strings.HasPrefix(tag, enforcedTagPrefix) }) {
		return true
	}
	return slices.ContainsFunc(innerRules(rule), usesEnforcedSet)
}

// everySniffNeeded is everySniffNeeded: why the rule needs every TCP connection sniffed to match as it did, or "": it
// matches by a sniffed protocol or client, by a set a subscription enforces, or by a name the connection would
// otherwise come without.
func everySniffNeeded(rule object, n sniffNarrowing) HonestOff {
	switch {
	case matchesBySniffedStream(rule):
		return HonestProtocolRule
	case usesEnforcedSet(rule):
		return HonestNodeRules
	case matchesByName(rule):
		return n.namesOff
	}
	return ""
}

// anyAddress: a connection by address, not by a name, what the sniff of the web ports is for (variant D).
var anyAddress = []any{"0.0.0.0/0", "::/0"}

// narrowSniff is the app's narrowSniff: only for the inbounds that defer the app's connection, the others keep the
// sniff of everything; and not at all where no outbound waits for its dial, where a rule of the finished config would
// stop matching, or where the sniff rule is no longer as the build wrote it. The reason it does not hold, or "".
func narrowSniff(config object, n sniffNarrowing) HonestOff {
	if !n.awaitsDial {
		return HonestNode
	}
	route, _ := config["route"].(object)
	rules, _ := route["rules"].([]any)
	everything := object{"inbound": n.inbounds, "action": "sniff"}
	at := slices.IndexFunc(rules, func(rule any) bool { return reflect.DeepEqual(rule, everything) })
	if at < 0 {
		return HonestCustomJSON
	}
	if len(n.deferring) == 0 {
		return HonestStack
	}
	for _, rule := range rules {
		if m, ok := rule.(object); ok {
			if off := everySniffNeeded(m, n); off != "" {
				return off
			}
		}
	}
	narrowed := []any{}
	var eager []any
	for _, inbound := range n.inbounds {
		if !slices.Contains(n.deferring, inbound) {
			eager = append(eager, inbound)
		}
	}
	if len(eager) > 0 {
		narrowed = append(narrowed, object{"inbound": eager, "action": "sniff"})
	}
	narrowed = append(narrowed,
		object{"inbound": n.deferring, "network": []any{"udp"}, "action": "sniff"},
		object{"inbound": n.deferring, "network": []any{"tcp"}, "port": sniffedWebPorts, "ip_cidr": anyAddress,
			"action": "sniff"})
	route["rules"] = slices.Concat(rules[:at], narrowed, rules[at+1:])
	// the TUN's apps are honest only on gVisor's stack; the local proxy's are on any
	if n.isVPN && !slices.Contains(n.deferring, any(tagTun)) {
		return HonestStack
	}
	return ""
}

// actionKeys are the keys of a rule's action (the core's option/rule_action.go, the fork's among them), not of what
// it matches.
var actionKeys = map[string]bool{
	"action": true, "outbound": true, "answer": true, "client_subnet": true, "disable_cache": true,
	"disable_optimistic_cache": true, "extra": true, "fallback_delay": true, "method": true, "network_strategy": true,
	"no_drop": true, "ns": true, "override_address": true, "override_port": true, "race": true, "rcode": true,
	"remove_client_subnet": true, "rewrite_ttl": true, "server": true, "sniffer": true, "speculative": true,
	"strategy": true, "tag": true, "tcp_desync": true, "timeout": true, "tls_fragment": true,
	"tls_fragment_fallback_delay": true, "tls_record_fragment": true, "tls_spoof": true, "tls_spoof_method": true,
	"udp_connect": true, "udp_disable_domain_unmapping": true, "udp_timeout": true,
}

// matchesByAddress is matchesByAddress: the rule may match by a destination address: an IP range, the private
// ranges, a country's addresses, or any rule-set, whatever its name says (a set of addresses may be named as
// anything). A copy of a rule by names alone is harmless: the name it missed, it misses again. A logical rule does
// where a rule in it does.
func matchesByAddress(rule object) bool {
	if len(ruleStrings(rule["ip_cidr"])) > 0 || len(ruleStrings(rule["geoip"])) > 0 || rule["ip_is_private"] == true {
		return true
	}
	if len(ruleStrings(rule["rule_set"])) > 0 {
		return true
	}
	return slices.ContainsFunc(innerRules(rule), matchesByAddress)
}

// routes: the rule decides where a connection goes (an outbound, a reject), not one that only reads or resolves it.
func routes(rule object) bool {
	return rule["outbound"] != nil || rule["action"] == "reject"
}

// honestDirectNames is honestDirectNames (variant A): before each rule of the finished config that goes direct by a
// name, a resolve of its names by the direct DNS (strategy: the direct one's, "" for none), then copies of the rules
// above it that route by an address. Not before an inverted or a logical rule, whose resolve would take other names
// than its own to the direct DNS.
func honestDirectNames(config object, strategy string) {
	route, _ := config["route"].(object)
	rules, ok := route["rules"].([]any)
	if !ok {
		return
	}
	var out []any
	for at, item := range rules {
		rule, ok := item.(object)
		if ok && rule["outbound"] == tagBypass && matchesByName(rule) && rule["invert"] != true &&
			(rule["type"] == nil || rule["type"] == "default") {
			resolve := object{}
			for key, value := range rule {
				if !actionKeys[key] {
					resolve[key] = value
				}
			}
			resolve["action"] = "resolve"
			resolve["server"] = "dns-direct"
			if strategy != "" {
				resolve["strategy"] = strategy
			}
			out = append(out, resolve)
			for _, above := range rules[:at] {
				if m, ok := above.(object); ok && routes(m) && matchesByAddress(m) {
					out = append(out, m)
				}
			}
		}
		out = append(out, item)
	}
	route["rules"] = out
}

// dropHonestDirectNames undoes variant A's DNS rules where honest connect does not hold in the finished config (a rule
// by protocol, the user's JSON): the FakeDNS rule of the TUN put before each direct rule's own (config_rules.go) goes,
// so the direct rules' names are the direct DNS's again, as without honest connect.
func dropHonestDirectNames(config object) {
	dns, _ := config["dns"].(object)
	rules, ok := dns["rules"].([]any)
	if !ok {
		return
	}
	out := make([]any, 0, len(rules))
	for at, item := range rules {
		if at+1 < len(rules) && honestFakeOf(item, rules[at+1]) {
			continue
		}
		out = append(out, item)
	}
	dns["rules"] = out
}

// honestFakeOf: item is the TUN's FakeDNS rule variant A put before next, a direct rule of the same names.
func honestFakeOf(item, next any) bool {
	fake, ok := item.(object)
	direct, ok2 := next.(object)
	if !ok || !ok2 || fake["server"] != "dns-fake" || direct["server"] != "dns-direct" || direct["inbound"] != nil ||
		!reflect.DeepEqual(fake["inbound"], []any{tagTun}) {
		return false
	}
	// the same names: what they match, not their actions (each server's strategy, FakeDNS's cache)
	matching := func(rule object) object {
		out := object{}
		for key, value := range rule {
			if !actionKeys[key] && key != "inbound" {
				out[key] = value
			}
		}
		return out
	}
	return reflect.DeepEqual(matching(fake), matching(direct))
}
