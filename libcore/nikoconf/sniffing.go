package nikoconf

import (
	"reflect"
	"slices"
	"strings"

	"libcore/nikofmt"
)

// The app's fmt/Sniffing.kt, which says why: with honest connect the config's sniff rule, of every connection, becomes
// one of UDP and one of TCP on ports 80 and 443 alone, in the finished config.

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
	// the VPN's DNS answers apps with FakeDNS addresses, which name their connections: FakeDNS is on, no strict
	// Private DNS takes every app's DNS past it, and the user's JSON leaves the DNS rules as built (changesDNSAnswers)
	namesByFakeDNS bool
	// «DNS routing»: the domains of a rule that goes direct are answered by the direct resolver, with real addresses
	dnsRouting bool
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

// needsEverySniff: the rule needs every TCP connection sniffed to match as it did: it matches by a sniffed protocol or
// client, by a set a subscription enforces, or by a name the connection would otherwise come without (no FakeDNS; or, with «DNS routing», the names of
// a rule that goes direct, which the direct resolver answers with real addresses).
func needsEverySniff(rule object, n sniffNarrowing) bool {
	if matchesBySniffedStream(rule) || usesEnforcedSet(rule) {
		return true
	}
	if !matchesByName(rule) {
		return false
	}
	return !n.namesByFakeDNS || n.dnsRouting && rule["outbound"] == tagBypass
}

// narrowSniff is the app's narrowSniff: only for the inbounds that defer the app's connection, the others keep the
// sniff of everything; and not at all where a rule of the finished config would stop matching, or where the sniff
// rule is no longer as the build wrote it.
func narrowSniff(config object, n sniffNarrowing) {
	route, _ := config["route"].(object)
	rules, _ := route["rules"].([]any)
	everything := object{"inbound": n.inbounds, "action": "sniff"}
	at := slices.IndexFunc(rules, func(rule any) bool { return reflect.DeepEqual(rule, everything) })
	if at < 0 || len(n.deferring) == 0 {
		return
	}
	for _, rule := range rules {
		if m, ok := rule.(object); ok && needsEverySniff(m, n) {
			return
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
		object{"inbound": n.deferring, "network": []any{"tcp"}, "port": sniffedWebPorts, "action": "sniff"})
	route["rules"] = slices.Concat(rules[:at], narrowed, rules[at+1:])
}
