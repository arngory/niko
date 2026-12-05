package nikorules

import (
	"slices"
	"strings"
)

// PlanTagPrefix starts a plan rule's Tag, the rule-set's tag in the config: "rules:" and the set's own tag
// ("rules:ru-inside-only", "rules:own:office").
const PlanTagPrefix = "rules:"

// Resolve is what the field's enforce rules come to on this device (rules-v1 §6, §7.4): each rule's set found by name
// in the client's own manifest m (its kind and country from there, never from the node), the files in have, the relays
// of the node. It is a pure function. While Active is false, and for no field, it answers the zero Plan: no rules.
//
// Each rule of enforce becomes one plan rule, in the field's order; none is left out. For a rule, the first of these
// that holds:
//
//  1. an action that is not block, node, relay or direct (one ParseField could not read is empty): dropped,
//     unknown-action (rules-v1 §6.1);
//  2. a node's own set (the tag starts with "own:"):
//     its name after the prefix is a tag of the manifest: dropped, own-tag (§5);
//     the action is relay: dropped, relay-own (§6.2);
//     it is not in the field's sets[]: not-found;
//  3. a set of the lists (any other tag), looked for in the client's manifest and nowhere else:
//     the manifest has it as kind cdn: dropped, cdn, whatever the action (§6.1);
//     the manifest has no <tag>.srs: not-found, whatever the action and whatever the field's sets[] say (§7.4 and
//     the spec's owner, 2026-12-05: "the rule matches NOTHING and is shown as «set not found»", relay too: no
//     fallback rule is built, and the node's file is never used for it; a tag missing from the client's manifest
//     was removed or renamed by the lists' maintainers);
//     the action is relay and the set's kind is not inside-only: dropped, relay-not-inside-only (§6.2);
//     the action is relay and the relay's country is known and is not the set's: dropped, relay-other-country
//     (§6.2);
//  4. the set's file is not in have: waiting, the rule matches nothing yet («downloading»);
//  5. else ok: block → reject, node → proxy, direct → direct, and relay → what its fallback says, reject for none
//     and proxy for node: in this release every relay rule behaves as «the entry does not answer» (§12, and the
//     spec's owner, 2026-12-05), the relay itself is not dialled, adaptive is carried for the user to see. A set
//     that holds nothing (no names, no subnets, no packages: an empty own set) is ok with nothing to do: none.
//
// Then the order of §7.5 ("Правило «напрямую» … ждёт, пока скачаются списки заблокированного … Тот же порядок нужен
// и с файлами с ноды"): a direct rule that would be ok waits, with the reason direct-waits, while a rule before it
// that is not a direct one is not ok. Without that rule's set, what it keeps in the tunnel would leave beside it.
//
// The packages of a plan rule are those of have alone: the caller puts there only the packages installed on this
// device whose signing certificate matched the set's records (the spec's owner, 2026-12-05: "cert_sha256 gates
// ROUTING too"). Resolve reads no records and adds no package of its own; a node's own set has none.
func Resolve(f *Field, m *Manifest, have Have, relays []RelayInfo) Plan {
	if !Active || f == nil {
		return Plan{}
	}
	return resolve(f, m, have, relays)
}

// resolve is Resolve whatever Active says: what the tests hold to the spec's tables.
func resolve(f *Field, m *Manifest, have Have, relays []RelayInfo) Plan {
	plan := Plan{V: SchemaVersion, Rules: []PlanRule{}}
	if m != nil {
		plan.Manifest = m.Version
	}
	own := map[string]bool{}
	for _, set := range f.Sets {
		if set.Own {
			own[set.Tag] = true
		}
	}
	// a rule before this one, not a direct one, is not applied
	held := false
	for _, e := range f.Enforce {
		rule := resolveRule(e, own, m, have, relays)
		switch {
		case e.Action != ActionDirect:
			// OPEN: rules-v1 §7.5 speaks of lists not downloaded yet (waiting). Read here as every state but ok: a
			// rule before a direct one whose set is not found (§7.4: "остальные действия ждут набор") or which was
			// dropped (an action this client does not know, a relay rule on a set that is not inside-only) does not
			// keep its traffic in the tunnel either, and a direct rule after it would take that traffic outside.
			held = held || rule.State != StateOK
		case held && rule.State == StateOK:
			rule.State, rule.Reason, rule.Do = StateWaiting, ReasonDirectWaits, DoNone
		}
		plan.Rules = append(plan.Rules, rule)
	}
	return plan
}

// resolveRule is one enforce rule against the manifest and the files, before the order of §7.5.
func resolveRule(e EnforceRule, own map[string]bool, m *Manifest, have Have, relays []RelayInfo) PlanRule {
	rule := PlanRule{Set: e.Set, Action: e.Action, State: StateDropped, Do: DoNone, Packages: []string{}}
	var do string
	switch e.Action {
	case ActionBlock:
		do = DoReject
	case ActionNode:
		do = DoProxy
	case ActionDirect:
		do = DoDirect
	case ActionRelay:
		rule.Relay, rule.Adaptive = e.Relay, e.Adaptive
		// "direct не бывает. Другое значение — клиент читает как none" (rules-v1 §6.2)
		rule.Fallback, do = FallbackNone, DoReject
		if e.Fallback == FallbackNode {
			rule.Fallback, do = FallbackNode, DoProxy
		}
	default:
		rule.Reason = ReasonUnknownAction
		return rule
	}

	if name, isOwn := strings.CutPrefix(e.Set, OwnPrefix); isOwn {
		switch {
		case manifestHasTag(m, name):
			rule.Reason = ReasonOwnTag
		case e.Action == ActionRelay:
			rule.Reason = ReasonRelayOwn
		case !own[e.Set]:
			rule.State = StateNotFound
		default:
			return resolveFile(rule, do, have, true)
		}
		return rule
	}

	var srs File
	found, cdn := false, false
	if m != nil {
		for _, file := range m.Files {
			if file.Tag != e.Set {
				continue
			}
			cdn = cdn || file.Kind == KindCDN
			if file.Form == FormSRS {
				srs, found = file, true
			}
		}
	}
	switch {
	case cdn:
		rule.Reason = ReasonCDN
	case !found:
		rule.State = StateNotFound
	case e.Action == ActionRelay && srs.Kind != KindInsideOnly:
		rule.Reason = ReasonRelayNotInsideOnly
	case e.Action == ActionRelay && otherCountry(relays, e.Relay, srs.Country):
		rule.Reason = ReasonRelayOtherCountry
	default:
		return resolveFile(rule, do, have, false)
	}
	return rule
}

// resolveFile is a rule whose set is known: ok with the set's file, waiting without it.
func resolveFile(rule PlanRule, do string, have Have, own bool) PlanRule {
	rule.Tag = PlanTagPrefix + rule.Set
	set, ok := have.Sets[rule.Set]
	if !ok || set.Path == "" {
		rule.State = StateWaiting
		return rule
	}
	rule.State, rule.Do, rule.Path, rule.Kinds = StateOK, do, set.Path, set.Kinds&3
	if !own {
		for _, name := range set.Packages {
			if name != "" {
				rule.Packages = append(rule.Packages, name)
			}
		}
		slices.Sort(rule.Packages)
		rule.Packages = slices.Compact(rule.Packages)
	}
	// a set that holds nothing (an empty own set: "valid, its rule matches nothing", the spec's owner, 2026-12-05) is
	// ok and has nothing to write: a rule without a name, a subnet or a package to match is not left to the
	// generators, where it could come out as a rule for everything
	if rule.Kinds == 0 && len(rule.Packages) == 0 {
		rule.Do = DoNone
	}
	return rule
}

// manifestHasTag: the manifest has a file of this tag, in any form.
func manifestHasTag(m *Manifest, tag string) bool {
	if m == nil {
		return false
	}
	for _, file := range m.Files {
		if file.Tag == tag {
			return true
		}
	}
	return false
}

// otherCountry: the relay with this id says its country, and it is not the set's ("той же страны, что relay",
// rules-v1 §6.2). A relay that is not listed or says no country is no ground to drop the rule: it falls back.
func otherCountry(relays []RelayInfo, id, country string) bool {
	for _, relay := range relays {
		if relay.ID == id && relay.Country != "" {
			return relay.Country != country
		}
	}
	return false
}
