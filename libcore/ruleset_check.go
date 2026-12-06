package libcore

import "libcore/ruleset"

// What a rule-set holds, as CheckRuleSet reports it.
const (
	RuleSetHasDomain int32 = ruleset.HasDomain // domains
	RuleSetHasIP     int32 = ruleset.HasIP     // IP CIDRs
	// a DNS rule can not take it: a rule of IP CIDRs without domains, which the core's DNS takes for every name, or
	// a rule by query type, with which it does not start (ruleset.NotForDNS)
	RuleSetNotForDNS int32 = ruleset.NotForDNS
	// what a check that tells RuleSetNotForDNS found: every result of this one (ruleset.DNSChecked)
	RuleSetDNSChecked int32 = ruleset.DNSChecked
)

// CheckRuleSet reads a rule-set file as the core loads a local one ("binary" .srs, "source" JSON) and builds its
// rules, which kinds of items it holds and whether a DNS rule can take it (RuleSetHasDomain, RuleSetHasIP,
// RuleSetNotForDNS; RuleSetDNSChecked always), or why the core would not load it: the app
// checks a download before it replaces a file, since a file the core can not read fails every start (a newer format
// of the list, say). The check is libcore/ruleset's, which the desktop daemon's downloads take too.
func CheckRuleSet(path string, format string) (int32, error) {
	return ruleset.Check(path, format)
}
