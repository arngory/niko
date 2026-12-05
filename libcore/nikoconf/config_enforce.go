package nikoconf

import (
	"slices"

	"libcore/nikofmt"
)

// The rules a subscription enforces (raycontrol's rules-v1 §6, docs/research/routing-apps.md §5; the app's
// EnforceRules.kt): the node's administrator sets them, they stand above the user's own rules, in their order.
// libcore/nikorules checks the lists, finds each rule's set and decides what the rule does now; its plan is the
// answer for the node of the running profile, and the build only writes it down. The plan's types here are the
// build's own, the few fields it reads under the plan's JSON names: nikoconf does not import nikorules.

// EnforcePlan is the plan as the build reads it: its rules, in their order.
type EnforcePlan struct {
	Rules []EnforceRule `json:"rules"`
}

// EnforceRule is a rule of the plan, what the build reads of it; the rest (set, action, state, reason, …) is for
// the screens.
type EnforceRule struct {
	// Do is what the rule does now: EnforceReject, EnforceProxy, EnforceDirect, or EnforceNone
	Do string `json:"do"`
	// Tag names the rule's rule-set in the config, Path is the set's checked file (a binary .srs)
	Tag  string `json:"tag"`
	Path string `json:"path"`
	// Kinds is what the set holds (RuleSetHasDomain, RuleSetHasIP)
	Kinds int `json:"kinds"`
	// Packages are the Android apps of the set's entries that passed their check on this phone (installed, and
	// signed with the entries' certificate): the build trusts them as given. A computer's build reads none
	Packages []string `json:"packages"`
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
// A reject is shaped as the user's block rule (action reject), a proxy goes to the proxy tag (the profile, or its
// group's selector), a direct one to bypass. With refuseQuic a rule to the proxy gets the refusal of its QUIC ahead of
// it, as the user's rules to the proxy do (quicRefusalBefore).
//
// DNS follows the same path, as the user's rules have it (and only with their DNS routing on): the names of a
// refused set get an empty answer, those of a set through the proxy FakeDNS (where it is on) and the remote DNS,
// those of a direct set the direct DNS; the apps' rule the same for every name its apps ask. A set takes part only
// where it holds names (RuleSetHasDomain of its kinds): one of addresses alone would take every name in a DNS rule.
//
// None in a test config (as the user's rules: nothing is routed there) and none in an export: the sets are this
// device's checked files, which mean nothing elsewhere, and the plan names no address to fetch them by. A rule the
// config cannot name (no tag or no file in the plan) is left out: libcore/nikorules gives both for every rule that
// does something.
func (b *builder) enforceRules(refuseQuic bool) error {
	if b.in.Enforce == nil || b.forTest || b.forExport {
		return nil
	}
	for _, rule := range b.in.Enforce.Rules {
		do := rule.Do
		// none, or what a later libcore may say and this build does not know
		if do != EnforceReject && do != EnforceProxy && do != EnforceDirect {
			continue
		}
		if nikofmt.KtIsBlank(rule.Tag) || nikofmt.KtIsBlank(rule.Path) {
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
				}
			}
			b.routeRules = append(b.routeRules, routeRule)
			return nil
		}
		// match makes a new rule's match each time: a rule's lists are its own
		addDNS := func(match func() object) {
			switch do {
			case EnforceReject:
				r := match()
				r["action"] = "predefined"
				r["rcode"] = "NOERROR"
				b.userDNSRules = append(b.userDNSRules, r)
			case EnforceProxy:
				if b.useFakeDNS {
					r := match()
					r["server"] = "dns-fake"
					r["inbound"] = []any{tagTun}
					b.userDNSRules = append(b.userDNSRules, r)
				}
				r := match()
				r["server"] = "dns-remote"
				b.userDNSRules = append(b.userDNSRules, r)
			default:
				r := match()
				r["server"] = "dns-direct"
				b.userDNSRules = append(b.userDNSRules, r)
			}
		}

		b.ruleSets = append(b.ruleSets, object{"type": "local", "tag": rule.Tag, "format": "binary", "path": rule.Path})
		if uids := b.enforceUIDs(rule.Packages); len(uids) > 0 {
			byApps := func() object { return object{"user_id": slices.Clone(uids)} }
			if err := addRoute(byApps()); err != nil {
				return err
			}
			addDNS(byApps)
		}
		bySet := func() object { return object{"rule_set": []any{rule.Tag}} }
		if err := addRoute(bySet()); err != nil {
			return err
		}
		if rule.Kinds&RuleSetHasDomain != 0 {
			addDNS(bySet)
		}
	}
	return nil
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
