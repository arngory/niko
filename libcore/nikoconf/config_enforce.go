package nikoconf

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"libcore/nikofmt"
)

// The rules a subscription enforces (raycontrol's rules-v1 §6, docs/research/routing-apps.md §5; the app's
// EnforceRules.kt): the node's administrator sets them, they stand above the user's own rules, in their order.
// libcore/nikorules checks the lists, finds each rule's set and decides what the rule does now; its plan is the
// answer for the node of the running profile, and the build only writes it down. The plan's types here are the
// build's own, the few fields it reads under the plan's JSON names: nikoconf does not import nikorules.

// EnforcePlan is the plan as the build reads it: its rules, in their order.
type EnforcePlan struct {
	// Manifest is the version of the lists manifest the sets come from, 0 with none: naive's attest sends it beside
	// a flow's set (Niko-Lists-Version, app-attest-v1 §5)
	Manifest uint64        `json:"manifest"`
	Rules    []EnforceRule `json:"rules"`
}

// EnforceRule is a rule of the plan, what the build reads of it; the rest (set, action, state, reason, …) is for
// the screens.
type EnforceRule struct {
	// Do is what the rule does now: EnforceReject, EnforceProxy, EnforceDirect, or EnforceNone
	Do string `json:"do"`
	// Tag is the set's tag, which names the rule's rule-set in the config (enforcedTag), Path is the set's checked
	// file (a binary .srs)
	Tag  string `json:"tag"`
	Path string `json:"path"`
	// Kinds is what the set holds (RuleSetHasDomain, RuleSetHasIP)
	Kinds int `json:"kinds"`
	// Packages are the Android apps of the set's entries that passed their check on this phone (installed, and
	// signed with the entries' certificate): the build trusts them as given. A computer's build reads none
	Packages []string `json:"packages"`
	// Action, Relay, Adaptive, State are the rule as the subscription has it: of a relay rule in force (EnforceRule.relay)
	// Relay names the relay, Do its fallback, and Adaptive the administrator's adaptive mode (rules-v1 §6.2)
	Action   string `json:"action"`
	Relay    string `json:"relay"`
	Adaptive bool   `json:"adaptive"`
	State    string `json:"state"`
	// Inside: the lists have the set as inside-only, as a relay's always is (EnforceRule.inside)
	Inside bool `json:"inside"`
}

func (r *EnforceRule) inside() bool { return r.Inside || r.relay() != "" }

// relay is the id of the relay the rule leads to, "" for none: a relay rule in force, whose fallback is not direct.
func (r *EnforceRule) relay() string {
	if r.Action != "relay" || r.State != "ok" || r.Do == EnforceDirect {
		return ""
	}
	return r.Relay
}

// What a rule of the plan does.
const (
	// EnforceReject: block, and a relay whose entry does not answer and whose fallback is none
	EnforceReject = "reject"
	// EnforceProxy: node, and a relay falling back to the node: through the profile's proxy outbound
	EnforceProxy = "proxy"
	// EnforceDirect: direct, past the tunnel
	EnforceDirect = "direct"
	// EnforceNone: nothing for now (its set not found or not here yet, the rule dropped, a direct one waiting for
	// the sets of the rules above it): no rule, and its neighbours stay
	EnforceNone = "none"
)

// enforceRules puts the plan's rules into the build, at the end of what it has by now: build calls it just before
// the user's rules, so they stand above every rule of the user's (a computer's choice of programs among them, which
// is the first of those), the presets too, in the plan's order; without a plan, nothing. There they stay below all
// that the tunnel itself stands on:
//   - what is put ahead of the list after them (sniffing, the DNS hijack, the guard of the apps left out of the
//     VPN, the mesh's own rules, niko.internal) and what is in it already (the resolve actions, the mesh's 200::/7,
//     the DNS tunnels' mapping ports, which go by their inbound): a refused set cannot take the DNS, a hop of the
//     chain or the mesh;
//   - the node's own connection never comes to these rules: an outbound dials its server with the core's own
//     dialer, bound to the uplink past the TUN, and the daemon's requests to its node (the subscription, the node's
//     API) leave the same way. So a reject of a set that names the node's address refuses other programs'
//     connections there, not the tunnel and not the next subscription, and a direct one makes no loop;
//   - in DNS they go ahead of the user's rules and below the rule that keeps the servers' own names and the remote
//     DNS's on the direct DNS (directForce, always first), the strict Private DNS host's and niko.internal's: no set
//     gives the node's name an empty answer or sends it into the tunnel it opens. An outbound's own lookups name
//     their resolver and pass no DNS rule at all.
//
// For each rule that does something:
//   - its rule-set, a local binary one by the plan's file. The plan says what is on the disk: the build reads no
//     file;
//   - with packages, on the phone in VPN mode, a rule of those apps alone, by user_id as the user's own per-app
//     rules are (the uid the phone gives each; system uids below 1000 left out as there): the app goes one way
//     whole, whatever it reaches (rules-v1 §6.1). The packages are trusted as the plan gives them: they passed
//     their check on the phone (installed, signed with the entries' certificate) before they came into it, and the
//     build adds none. In proxy mode the local proxy names no app, so the apps are left out and the rule matches by
//     its set alone. On a computer nothing, in VPN mode or proxy mode: an enforced rule takes no program there until
//     a program can be checked as a package's certificate is (the spec's owner, 2026-12-05), so its rules are of
//     names and subnets only, and packages is not read;
//   - the rule of the set: what the set names goes the rule's way for everything else.
//
// A relay rule whose relay has an entry that takes a device without a proof (nikoray.Node.OpenEntry; relay-entry-v1 §7.1, class 2)
// leads there what the set names, TCP and UDP, whoever asks; the outbound goes over to the rule's fallback itself, UDP
// only together with TCP: with one here and one through the node the services would see two countries at once. The rule of
// the fallback stays below it. On a phone the set's apps go there too, with their TCP, and the entry refuses what is
// neither in the set nor in its country; their other UDP, which it would drop without a word, is refused. In the
// administrator's adaptive mode what the entry's policy refuses the apps goes through the node, unless an inside-only set
// of the plan names it, and so does that UDP. The names are looked up by the relay, in its own country.
//
// A reject is shaped as the user's block rule (action reject), a proxy goes to the proxy tag (the profile, or its
// group's selector), a direct one to bypass. With refuseQuic a rule to the proxy gets the refusal of its QUIC ahead of
// it, as the user's rules to the proxy do (quicRefusalBefore).
//
// DNS follows the same path. A set takes part only where it holds names (RuleSetHasDomain of its kinds): one of
// addresses alone would take every name in a DNS rule. So would a set of names and addresses whose file kept the
// addresses in a rule of their own: the lists' format has one rule of both (niko-routes FORMAT.md), and the store
// must give no other (the build reads no file and cannot tell).
//   - the names of a refused set get an empty answer: no address to connect to;
//   - those of a set through the proxy or direct get, in VPN mode, a FakeDNS address (whatever the user's FakeDNS
//     switch says: a fake address is the one thing that names a connection on every port and in every protocol, and
//     it is given to these names alone). The connection then comes with its name, the rule of the set takes it, and
//     the outbound does the lookup: the proxy's on the node, the direct one's with the direct resolver, so the
//     address fits the path the traffic takes. The rule is of the TUN's programs, and each has the rule of its real
//     resolver below it (the remote one, the direct one): for a resolve action (the core gives a lookup of its own no
//     fake address) and for proxy mode, where the local proxy's request carries the name;
//   - the apps' rule needs no name (the route goes by the app): every name its apps ask is answered where the app
//     goes, by the direct DNS, or as everything else through the proxy is (FakeDNS where the user's is on, the
//     remote DNS).
//
// None of this waits on a switch of the user's (the spec's owner, 2026-12-05): the DNS rules are in the config with
// «DNS routing» off too (that switch is for the user's own rules; enforcedDNSRules), the FakeDNS of the sets with
// FakeDNS off (enforcesByFakeDNS), and a plan with a rule on a set of names has every connection sniffed with
// sniffing off (enforcedByName).
//
// None in a test config (as the user's rules: nothing is routed there) and none in an export: the sets are this
// device's checked files, which mean nothing elsewhere, and the plan names no address to fetch them by.
//
// The build trusts the plan no further than it must. A rule's set is named under enforcedTagPrefix whatever the plan
// calls it (enforcedTag), and a rule the config cannot name (no tag, a tag that is not a set's name, no file) is left
// out and told in the build's warnings ("enforced rule left out: <its place in the plan> (<do>): <why>"):
// libcore/nikorules gives a tag and a file for every rule that does something, so one without is a fault there, and
// the config still starts without it rather than not at all.
func (b *builder) enforceRules(refuseQuic bool) error {
	if b.in.Enforce == nil || b.forTest || b.forExport {
		return nil
	}
	for i, rule := range b.in.Enforce.Rules {
		do := rule.Do
		// none, or what a later libcore may say and this build does not know
		if do != EnforceReject && do != EnforceProxy && do != EnforceDirect {
			continue
		}
		tag, ok := enforcedTag(rule.Tag)
		if !ok || nikofmt.KtIsBlank(rule.Path) {
			why := "no file"
			switch {
			case nikofmt.KtIsBlank(rule.Tag):
				why = "no tag"
			case !ok:
				why = "bad tag"
			}
			// its place in the plan, from 1, what it was to do, and why (the app's ConfigWarning.EnforcedRuleLeftOut)
			b.warnings = append(b.warnings, fmt.Sprintf("enforced rule left out: %d (%s): %s", i+1, do, why))
			continue
		}

		addRoute := func(match object) error {
			switch do {
			case EnforceReject:
				match["action"] = "reject"
			case EnforceProxy:
				match["outbound"] = tagProxy
			default:
				match["outbound"] = tagBypass
			}
			routeRule := newOption(match)
			if refuseQuic && do == EnforceProxy {
				refusal, err := quicRefusalBefore(routeRule, b.needSniff)
				if err != nil {
					return err
				}
				if refusal != nil {
					b.addRule(refusal)
					b.enforcedRoute = append(b.enforcedRoute, b.routeRules[len(b.routeRules)-1])
				}
			}
			b.routeRules = append(b.routeRules, routeRule)
			b.enforcedRoute = append(b.enforcedRoute, routeRule)
			return nil
		}
		// match makes a new rule's match each time: a rule's lists are its own. fake: the names get a FakeDNS address
		// through the VPN, the rule of the real resolver below it
		addDNS := func(fake bool, match func() object) {
			if do == EnforceReject {
				r := match()
				r["action"] = "predefined"
				r["rcode"] = "NOERROR"
				b.enforcedDNSRules = append(b.enforcedDNSRules, r)
				return
			}
			// no query_type on it, though FakeDNS answers A and AAAA alone and fails another query of the name (as the
			// FakeDNS of every name does): a DNS rule by query type takes the core out of the DNS mode the rules'
			// strategy needs, and it then refuses the config whole (libcore's TestRouteTestEnforcedRules starts it)
			if fake {
				r := match()
				r["server"] = "dns-fake"
				r["inbound"] = []any{tagTun}
				b.enforcedDNSRules = append(b.enforcedDNSRules, r)
				b.enforcesByFakeDNS = true
			}
			r := match()
			r["server"] = "dns-direct"
			if do == EnforceProxy {
				r["server"] = "dns-remote"
			}
			b.enforcedDNSRules = append(b.enforcedDNSRules, r)
		}

		set := object{"type": "local", "tag": tag, "format": "binary", "path": rule.Path}
		b.ruleSets = append(b.ruleSets, set)
		b.enforcedSets = append(b.enforcedSets, set)
		uids := b.enforceUIDs(rule.Packages)
		byApps := func() object { return object{"user_id": slices.Clone(uids)} }
		bySet := func() object { return object{"rule_set": []any{tag}} }
		add := func(match object, key string, value any) {
			match[key] = value
			o := newOption(match)
			b.routeRules = append(b.routeRules, o)
			b.enforcedRoute = append(b.enforcedRoute, o)
		}
		open := ""
		if relay := rule.relay(); relay != "" {
			var err error
			if open, err = b.relayOutbound(relay, do, false); err != nil {
				return err
			}
		}
		if open != "" {
			b.relaySets = append(b.relaySets, tag)
			match := bySet()
			match["network"] = []any{"tcp", "udp"}
			add(match, "outbound", open)
		}
		if open != "" && len(uids) > 0 {
			if err := b.relayApps(&rule, tag, open, uids, refuseQuic, add); err != nil {
				return err
			}
			r := byApps()
			r["server"], r["inbound"] = "dns-fake", []any{tagTun}
			b.enforcedDNSRules = append(b.enforcedDNSRules, r)
			b.enforcesByFakeDNS = true
			r = byApps()
			r["server"] = "dns-remote"
			b.enforcedDNSRules = append(b.enforcedDNSRules, r)
		} else if len(uids) > 0 {
			apps := byApps()
			// app-attest-v1 §5: the set's name on a flow of its checked apps through the proxy, which naive sends in
			// a proven connection (the fork's route option niko_app_set). Never on the rule of the set's names and
			// addresses: any app may go there, and a tag of inside-only lets it in
			if do == EnforceProxy {
				apps["niko_app_set"] = strings.TrimPrefix(tag, enforcedTagPrefix)
			}
			if err := addRoute(apps); err != nil {
				return err
			}
			addDNS(b.useFakeDNS && do == EnforceProxy, byApps)
		}
		if err := addRoute(bySet()); err != nil {
			return err
		}
		if rule.Kinds&RuleSetHasDomain != 0 {
			// a refused set's names get no answer, but not where they go to the relay by the name
			if open != "" && b.isVPN && do == EnforceReject {
				r := bySet()
				r["server"], r["inbound"] = "dns-fake", []any{tagTun}
				b.enforcedDNSRules = append(b.enforcedDNSRules, r)
				b.enforcesByFakeDNS = true
			}
			addDNS(b.isVPN, bySet)
		}
	}
	b.exceptRelayed()
	return nil
}

// relayApps are the rules of a set's apps on a phone that proves nothing to the relay's entry open.
func (b *builder) relayApps(rule *EnforceRule, tag, open string, uids []any, refuseQuic bool, add func(object, string, any)) error {
	b.relayUIDs = append(b.relayUIDs, uids...)
	slices.SortFunc(b.relayUIDs, func(x, y any) int { return int(x.(int64) - y.(int64)) })
	b.relayUIDs = slices.Compact(b.relayUIDs)
	apps := func(network string) object {
		match := object{"user_id": slices.Clone(uids)}
		if network != "" {
			match["network"] = []any{network}
		}
		return match
	}
	// discovery of the local network and broadcasts: the entry drops them, and each would keep a connection to it
	multicast := apps("")
	multicast["ip_cidr"] = []any{"224.0.0.0/3", "ff00::/8"}
	add(multicast, "action", "reject")
	to := open
	insideSets, all := b.insideSets()
	// with the node for its fallback, what the entry refuses goes there without the mode: only the UDP it does not take
	// is the mode's
	adapts := rule.Adaptive && all
	if adapts {
		if rule.Do == EnforceReject {
			adaptive, err := b.relayOutbound(rule.Relay, rule.Do, true)
			if err != nil {
				return err
			}
			to = adaptive
		}
		inside := []any{tag}
		for _, set := range insideSets {
			if set != tag {
				inside = append(inside, set)
			}
		}
		// UDP too: the entry takes it to what the sets name
		match := apps("tcp")
		match["network"] = []any{"tcp", "udp"}
		match["rule_set"] = inside
		add(match, "outbound", open)
	}
	add(apps("tcp"), "outbound", to)
	if adapts {
		// the resolve above the rules leaves these apps out (exceptRelayed): this is not the relay's any more
		if b.hasWireGuard() {
			resolve := apps("udp")
			resolve["strategy"] = b.genDomainStrategy()
			add(resolve, "action", "resolve")
		}
		udp := apps("udp")
		if refuseQuic {
			udp["outbound"] = tagProxy
			refusal, err := quicRefusalBefore(newOption(udp), b.needSniff)
			if err != nil {
				return err
			}
			if refusal != nil {
				b.addRule(refusal)
				b.enforcedRoute = append(b.enforcedRoute, b.routeRules[len(b.routeRules)-1])
			}
		}
		add(apps("udp"), "outbound", tagProxy)
	}
	add(apps(""), "action", "reject")
	return nil
}

// enforcedByName: the plan has a rule that does something on a set of names, one the config takes (enforceRules
// leaves out the same). The build then sniffs every connection whatever the user's sniffing switch says: a program
// that has the address from elsewhere (its own DoH, strict Private DNS, a lookup from before the plan) connects by
// it, and the name in its TLS, HTTP or QUIC is all that tells the rule it is the set's. Without the sniff that switch
// would be a way round a refused set for every browser with a resolver of its own.
func (b *builder) enforcedByName() bool {
	if b.in.Enforce == nil || b.forTest || b.forExport {
		return false
	}
	for _, rule := range b.in.Enforce.Rules {
		if rule.Do != EnforceReject && rule.Do != EnforceProxy && rule.Do != EnforceDirect {
			continue
		}
		if _, ok := enforcedTag(rule.Tag); ok && !nikofmt.KtIsBlank(rule.Path) && rule.Kinds&RuleSetHasDomain != 0 {
			return true
		}
	}
	return false
}

// enforcedTagPrefix is what every rule-set of the plan is named by in the config, and nothing of the user's is.
const enforcedTagPrefix = "rules:"

// enforcedTag is the rule-set's tag in the config for a plan's tag, false for one the build does not take. Always
// under enforcedTagPrefix, which the plan's tag may carry already (rules:ru-inside-only) or not (own:acme gives
// rules:own:acme): whatever the plan says, the name cannot be one of the user's sets (srs:, rule-set:, geosite:,
// geoip:), whose rule the first of two sets with one tag would otherwise take over. A set's name is of lower-case
// letters, digits, "-" and ":", with single dots inside (an app's own set, "ru.signal"), 128 bytes at most as
// libcore/nikorules reads it: one of other characters (a path, upper case, spaces) or longer is not a set's name at
// all.
func enforcedTag(tag string) (string, bool) {
	name := strings.TrimPrefix(tag, enforcedTagPrefix)
	if len(name) > 128 {
		return "", false
	}
	for label := range strings.SplitSeq(name, ".") {
		if label == "" || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789:-") != "" {
			return "", false
		}
	}
	return enforcedTagPrefix + name, true
}

// enforceUIDs are the uids of an enforced rule's apps, each once, in ascending order: the phone's in VPN mode, as
// the phone gives them, without the system's (below 1000); none in proxy mode, and none on a computer in any mode
// (enforceRules: no program in an enforced rule there).
func (b *builder) enforceUIDs(packages []string) []any {
	if b.desktop || !b.isVPN {
		return nil
	}
	var uids []int
	for _, pkg := range packages {
		if uid, ok := b.dev.UID(pkg); ok && uid >= 1000 && !slices.Contains(uids, uid) {
			uids = append(uids, uid)
		}
	}
	slices.Sort(uids)
	out := make([]any, 0, len(uids))
	for _, uid := range uids {
		out = append(out, int64(uid))
	}
	return out
}

// enforcedRouteMaps are the maps of the enforced route rules (their refusals of QUIC among them), in the build's
// order, from the finished list of the build's rules (b.routeRules; maps, its rules as optionMaps wrote them), and
// the build's own rules that stand before the first of them (sniff, the DNS hijack, the LAN's rejects, ...).
func (b *builder) enforcedRouteMaps(maps []any) (enforced, prefix []object) {
	first := -1
	for i, o := range b.routeRules {
		if slices.Contains(b.enforcedRoute, o) {
			if m, ok := maps[i].(object); ok {
				enforced = append(enforced, m)
				if first < 0 {
					first = i
				}
			}
		}
	}
	for i := 0; i < first; i++ {
		if m, ok := maps[i].(object); ok {
			prefix = append(prefix, m)
		}
	}
	return enforced, prefix
}

// rulesBefore are the rules of the list that stand before the first of the rules named (the same maps, not equal
// ones): none if none of them is in it.
func rulesBefore(list, named []object) []object {
	for i, r := range list {
		if slices.ContainsFunc(named, func(n object) bool { return reflect.ValueOf(n).Pointer() == reflect.ValueOf(r).Pointer() }) {
			return slices.Clone(list[:i])
		}
	}
	return nil
}

// reinsertOutbounds puts the outbounds the enforced rules name (the relays' entries) back into a finished config: an
// `outbounds` of the user's JSON replaces the list whole, and the core does not start with a rule to an outbound that is
// not there.
func reinsertOutbounds(config object, ours []any) {
	if len(ours) == 0 {
		return
	}
	list, _ := config["outbounds"].([]any)
	is := func(e any) bool {
		m, ok := e.(object)
		return ok && slices.ContainsFunc(ours, func(o any) bool { return o.(object)["tag"] == m["tag"] })
	}
	named := 0
	for _, e := range list {
		if is(e) {
			named++
		}
	}
	if named == len(ours) && !slices.ContainsFunc(ours, func(o any) bool {
		return !slices.ContainsFunc(list, func(e any) bool { return reflect.DeepEqual(e, o) })
	}) {
		return
	}
	config["outbounds"] = append(slices.DeleteFunc(slices.Clone(list), is), ours...)
}

// routeActionsAbove: a rule with one of these route actions decides nothing about where the connection goes (it
// reads its name, hijacks its DNS, resolves it), so it may stand above the enforced rules whoever wrote it.
var routeActionsAbove = []string{"sniff", "resolve", "hijack-dns", "route-options"}

// reinsertEnforced puts the rules a subscription enforces back into a finished config (the settings' and the
// profile's custom JSON merged in) where the user's JSON took them out or put a rule of its own above them: a
// route.rules or dns.rules of its own replaces the build's list whole (mergeMap), and a rule of the user's ahead of
// them would win (the spec's owner, 2026-12-05: the rules are inserted again on top, the JSON cannot get round them).
// Their rule-sets, and the DNS servers their DNS rules name, come back too where the JSON left them out.
//
// A rule may stand above the enforced ones if the build put it there (it is one of the prefix: the build's rules
// before the first enforced one, as the build wrote them) or it is a rule that routes nothing: a sniff, a resolve,
// a hijack of DNS, route-options (for DNS rules, route-options). The list is left as it is where all the enforced
// rules are there, in the plan's order, with nothing but such rules and enforced ones before the last of them: so
// a config without JSON is never touched. Otherwise the list is the rules that may stand above, in their order, up to
// the first that may not; then all the enforced rules, in the plan's order; then the rest, in its order, without
// copies of the enforced ones. No plan, no rules: no change. built are the DNS servers the build wrote, from which a
// server the JSON dropped is taken.
func reinsertEnforced(config object, sets, route, routePrefix, dnsRules, dnsPrefix, built []object) {
	if len(sets) == 0 && len(route) == 0 && len(dnsRules) == 0 {
		return
	}
	section := func(name string) object {
		m, ok := config[name].(object)
		if !ok {
			m = object{}
			config[name] = m
		}
		return m
	}
	same := func(a any, b object) bool { return reflect.DeepEqual(a, any(b)) }
	put := func(m object, key string, want, prefix []object, actions []string) {
		if len(want) == 0 {
			return
		}
		list, _ := m[key].([]any)
		inList := func(e any, of []object) bool {
			return slices.ContainsFunc(of, func(o object) bool { return same(e, o) })
		}
		may := func(e any) bool {
			if inList(e, prefix) {
				return true
			}
			rule, ok := e.(object)
			if !ok {
				return false
			}
			action, _ := rule["action"].(string)
			return slices.Contains(actions, action)
		}
		// all of want, in order, and nothing before the last of them but them and what may stand above
		at, last := 0, -1
		for _, w := range want {
			i := slices.IndexFunc(list[at:], func(e any) bool { return same(e, w) })
			if i < 0 {
				last = -1
				break
			}
			at += i + 1
			last = at - 1
		}
		if last >= 0 {
			ok := true
			for _, e := range list[:last] {
				ok = ok && (inList(e, want) || may(e))
			}
			if ok {
				return
			}
		}
		head := 0
		for head < len(list) && may(list[head]) && !inList(list[head], want) {
			head++
		}
		out := slices.Clone(list[:head])
		for _, w := range want {
			out = append(out, w)
		}
		for _, e := range list[head:] {
			if !inList(e, want) {
				out = append(out, e)
			}
		}
		m[key] = out
	}
	r := section("route")
	if len(sets) > 0 {
		list, _ := r["rule_set"].([]any)
		for _, set := range sets {
			at := slices.IndexFunc(list, func(e any) bool {
				m, ok := e.(object)
				return ok && m["tag"] == set["tag"]
			})
			switch {
			case at < 0:
				list = append(list, set)
			case !reflect.DeepEqual(list[at], any(set)):
				list[at] = set
			}
		}
		r["rule_set"] = list
	}
	put(r, "rules", route, routePrefix, routeActionsAbove)
	if len(dnsRules) == 0 {
		return
	}
	d := section("dns")
	put(d, "rules", dnsRules, dnsPrefix, []string{"route-options"})
	servers, _ := d["servers"].([]any)
	for _, rule := range dnsRules {
		tag, _ := rule["server"].(string)
		if tag == "" || slices.ContainsFunc(servers, func(e any) bool { m, ok := e.(object); return ok && m["tag"] == tag }) {
			continue
		}
		if i := slices.IndexFunc(built, func(m object) bool { return m["tag"] == tag }); i >= 0 {
			servers = append(servers, built[i])
		}
	}
	d["servers"] = servers
}
