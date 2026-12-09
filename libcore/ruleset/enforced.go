package ruleset

import (
	"bytes"
	"context"
	"io"
	"os"
	"reflect"

	"github.com/sagernet/sing-box/common/srs"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/route/rule"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/json/badoption"
)

// The rule-sets of rules-v1: the sets of the signed lists (niko-routes docs/FORMAT.md §6, ".srs") and those the
// client builds from a node's own set, for libcore/nikorules's store (nikorules.Core), which imports no core.
//
// "It holds one rule with domain_suffix = the text's suffixes and ip_cidr = its prefixes (no rule for an empty set)
// and nothing else" (FORMAT.md §6). The config generators rely on that shape: a set takes part in DNS where it holds
// names, and a rule of subnets alone beside one of names would take every name in a DNS rule; a query_type in it
// makes the core refuse the config. So such a set is read more strictly than Check reads the user's.

// EnforcedVersion is the rule-set format the client writes a node's own set in: the lists' (FORMAT.md §6, "format
// version 5"), named so that a newer core does not move it unseen.
const EnforcedVersion = C.RuleSetVersion5

// CheckEnforced reads a rule-set file of rules-v1 as the core loads a local binary one, and answers what it holds
// (HasDomain, HasIP): no rule (an empty set, which matches nothing), or exactly one default rule of names
// (domain, domain_suffix) and/or subnets (ip_cidr) with nothing else in it (no query_type, no package, no invert) that
// the core builds. Anything else is refused, as are a file over MaxSize and one whose rules unpack to more than
// maxInflated.
func CheckEnforced(path string) (int, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	if info.Size() > MaxSize {
		return 0, E.New("a rule-set of ", info.Size(), " bytes")
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	if err = boundedInflate(content); err != nil {
		return 0, err
	}
	compat, err := srs.Read(bytes.NewReader(content), false)
	if err != nil {
		return 0, err
	}
	plain, err := compat.Upgrade()
	if err != nil {
		return 0, err
	}
	switch len(plain.Rules) {
	case 0:
		return 0, nil
	case 1:
	default:
		return 0, E.New("a set of ", len(plain.Rules), " rules; one rule of names and subnets is a set's")
	}
	options := plain.Rules[0]
	if options.Type != C.RuleTypeDefault || !reflect.ValueOf(options.LogicalOptions).IsZero() {
		return 0, E.New("a set's rule of the type ", options.Type, "; a default rule is a set's")
	}
	rest := options.DefaultOptions
	var kinds int32
	if rest.DomainMatcher != nil {
		kinds |= HasDomain
	}
	if rest.IPSet != nil {
		kinds |= HasIP
	}
	if kinds == 0 {
		return 0, E.New("a set's rule of neither names nor subnets")
	}
	if len(rest.QueryType) > 0 {
		// named: the core refuses a config whose DNS rule has a set of a query type in it
		return 0, E.New("a set's rule with query_type")
	}
	rest.DomainMatcher, rest.IPSet = nil, nil
	if !reflect.ValueOf(rest).IsZero() {
		return 0, E.New("a set's rule holds more than names and subnets")
	}
	if _, err = rule.NewHeadlessRule(context.Background(), options); err != nil {
		return 0, E.Cause(err, "rules[0]")
	}
	return int(kinds), nil
}

// WriteEnforced writes the rule-set of a node's own set to w, as the lists' builder writes a set (niko-routes
// internal/routes WriteSRS): one default rule of the suffixes (domain_suffix) and the prefixes (ip_cidr), no rule
// for an empty set, format EnforcedVersion. CheckEnforced takes what it writes.
func WriteEnforced(w io.Writer, suffixes, cidrs []string) error {
	var set option.PlainRuleSet
	if len(suffixes)+len(cidrs) > 0 {
		set.Rules = []option.HeadlessRule{{Type: C.RuleTypeDefault, DefaultOptions: option.DefaultHeadlessRule{
			DomainSuffix: badoption.Listable[string](suffixes),
			IPCIDR:       badoption.Listable[string](cidrs),
		}}}
	}
	return srs.Write(w, set, EnforcedVersion)
}
