package libcore

import (
	"encoding/json"
	"slices"
	"sync"

	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
)

// The app sets a config may tag flows with (app-attest-v1 §5, route option niko_app_set): an attested naive sends
// the set, and a set like inside-only is what lets a flow in. So the set goes on no rule but the one of the set's
// checked apps the app's build made: a config comes from custom JSON, subscriptions and shared links too, and a rule
// of theirs would tag any app's flow (a browser's) as the bank's. The app names the sets and their apps here, apart
// from the config; libcore drops the set from every rule that is not of those apps alone (attestAppSetsOf).
var attestAppSets struct {
	sync.Mutex
	// set → the uids of its checked apps
	sets map[string][]int32
}

// SetAttestAppSets: the sets of the next config and their checked apps' uids, a JSON object {"<set>": [uid, …]};
// "" or {} for none. The app calls it before the core starts, with what its build of the config gave.
func SetAttestAppSets(setsJSON string) error {
	sets := map[string][]int32{}
	if setsJSON != "" {
		if err := json.Unmarshal([]byte(setsJSON), &sets); err != nil {
			return err
		}
	}
	attestAppSets.Lock()
	attestAppSets.sets = sets
	attestAppSets.Unlock()
	return nil
}

// attestAppSetsOf drops niko_app_set from every route rule but a default one, not inverted, whose user_id are all
// apps of that set; told in the log, the config still starts. A logical rule never carries one.
func attestAppSetsOf(options *option.Options) {
	if options.Route == nil {
		return
	}
	attestAppSets.Lock()
	sets := attestAppSets.sets
	attestAppSets.Unlock()
	for i := range options.Route.Rules {
		rule := &options.Route.Rules[i]
		var action *option.RuleAction
		allowed := false
		switch rule.Type {
		case "", "default":
			action = &rule.DefaultOptions.RuleAction
			d := rule.DefaultOptions.RawDefaultRule
			apps, ok := sets[attestSetOf(action)]
			allowed = ok && !d.Invert && len(d.UserID) > 0 && !slices.ContainsFunc(d.UserID, func(uid int32) bool {
				return !slices.Contains(apps, uid)
			})
		case "logical":
			action = &rule.LogicalOptions.RuleAction
		default:
			continue
		}
		if set := attestSetOf(action); set != "" && !allowed {
			log.Warn("app-attest: route rule ", i, ": niko_app_set left out (not of the set's checked apps)")
			action.RouteOptions.NikoAppSet = ""
			action.RouteOptionsOptions.NikoAppSet = ""
			action.BypassOptions.NikoAppSet = ""
		}
	}
}

func attestSetOf(action *option.RuleAction) string {
	for _, set := range []string{action.RouteOptions.NikoAppSet, action.RouteOptionsOptions.NikoAppSet, action.BypassOptions.NikoAppSet} {
		if set != "" {
			return set
		}
	}
	return ""
}
