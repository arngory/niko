package libcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"libcore/nikorules"
	"libcore/raysub"
	"libcore/ruleset"

	"github.com/sagernet/sing-box/boxapi"
)

// The rules-v1 lists for the app (libcore/nikorules): one store per process, in the app's files, shared by the UI's
// process and the service's under the store's own file lock. The store trusts neither the node nor GitHub: every
// manifest is verified under the build's lists keys and every file against its manifest.

var (
	rulesMu    sync.Mutex
	rulesStore *nikorules.Store
)

// RulesPackages is the app's check of a set's records: of the records given, the Android packages installed on this
// device whose signing certificate is one a record lists (rules-v1: "cert_sha256 gates ROUTING too").
type RulesPackages interface {
	// Installed answers, for the records of the set tag (nikorules.Entry as a JSON array), the packages that passed,
	// as a JSON array of strings.
	Installed(tag string, entriesJSON string) string
}

// RulesOpen opens the lists' store in dir, once per process: the build's trust, the device's clocks (bootID as
// nikorules.SystemClock takes it: "boot_count:<Settings.Global.BOOT_COUNT>", or empty for the platform's own), the
// core's check of a rule-set and its builder of a node's own set, and the app's check of the records' packages.
func RulesOpen(dir, bootID string, packages RulesPackages) error {
	rulesMu.Lock()
	defer rulesMu.Unlock()
	if rulesStore != nil {
		return nil
	}
	trust, err := nikorules.BuildTrust()
	if err != nil {
		return err
	}
	s, err := nikorules.OpenCore(dir, trust, nikorules.SystemClock(bootID),
		nikorules.Core{Check: ruleset.CheckEnforced, Build: ruleset.WriteEnforced})
	if err != nil {
		return err
	}
	if packages != nil {
		s.SetPackages(func(tag string, entries []nikorules.Entry) []string {
			raw, err := json.Marshal(entries)
			if err != nil {
				return nil
			}
			var out []string
			if json.Unmarshal([]byte(packages.Installed(tag, string(raw))), &out) != nil {
				return nil
			}
			return out
		})
	}
	rulesStore = s
	return nil
}

// RulesActive says whether rules-v1 is on in this build (nikorules.Active): with it off every plan is empty.
func RulesActive() bool { return nikorules.Active }

// rulesCheckCancel stops the check that runs, if one does: the service stops, and its core with it.
var (
	rulesCheckMu     sync.Mutex
	rulesCheckCancel context.CancelCauseFunc
	rulesCheckRun    uint64 // the run rulesCheckCancel stops: a check that ends clears only its own
)

// RulesCheckStop stops the check against GitHub that runs, if one does: its core is closing. It counts as no try.
func RulesCheckStop() {
	rulesCheckMu.Lock()
	defer rulesCheckMu.Unlock()
	if rulesCheckCancel != nil {
		rulesCheckCancel(nikorules.ErrCheckStopped)
		rulesCheckCancel = nil
	}
}

func rules() (*nikorules.Store, error) {
	rulesMu.Lock()
	defer rulesMu.Unlock()
	if rulesStore == nil {
		return nil, errors.New("rules: the store is not open")
	}
	return rulesStore, nil
}

// nodeRules is a node's subscription port as a source of the lists: its /rules/v1/ files through the subscription's
// request (raysub.RulesFile). The node's Date is never given: the freshness is measured from github.com's alone.
type nodeRules struct{ request raysub.Request }

func (n nodeRules) Get(ctx context.Context, path string, max int64, out string) (time.Time, error) {
	_, err := raysub.RulesFile(ctx, n.request, path, out, "", max)
	return time.Time{}, err
}

// RulesSync brings the store in step with a node's rules field (the subscription's, as RayNodes keeps it; empty for
// a subscription without one), fetching from the node of the subscription request (raysub.Request as JSON, the
// subscription's): nikorules.Store.Sync. relaysJSON is the node's relays as [{"id","country"}]. Its sockets are
// protected from the app's own VPN when the service runs. It answers the status (nikorules.Status as JSON).
func RulesSync(nodeID, fieldJSON, relaysJSON, requestJSON string) (string, error) {
	s, err := rules()
	if err != nil {
		return "", err
	}
	var field *nikorules.Field
	if fieldJSON != "" {
		// a field that does not read is no "no field": the node's kept field and own sets stay
		var warnings []nikorules.Warning
		if field, warnings = nikorules.ParseField([]byte(fieldJSON)); field == nil && len(warnings) > 0 {
			return "", fmt.Errorf("rules: the node's rules field does not read: %s %s", warnings[0].Code, warnings[0].Detail)
		}
	}
	var relays []nikorules.RelayInfo
	if relaysJSON != "" {
		if err := json.Unmarshal([]byte(relaysJSON), &relays); err != nil {
			return "", err
		}
	}
	var sources []nikorules.Source
	if requestJSON != "" {
		var request raysub.Request
		if err := json.Unmarshal([]byte(requestJSON), &request); err != nil {
			return "", err
		}
		request.Control = protectControl()
		request.Lookup = nodeLookup
		sources = append(sources, nodeRules{request})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	return marshal(s.Sync(ctx, nodeID, field, relays, sources))
}

// RulesHold is the node's plan for the config the caller is about to start (nikorules.Plan as JSON), with its files
// held for slot until the next RulesHold of the slot or RulesRelease: the service's "bg".
func RulesHold(slot, nodeID string) (string, error) {
	s, err := rules()
	if err != nil {
		return "", err
	}
	p, err := s.Hold(slot, nodeID)
	if err != nil {
		return "", err
	}
	return marshal(p)
}

// RulesPlan is the node's plan as it is now, held for nobody: for a config that runs no core (a trial build, a
// test).
func RulesPlan(nodeID string) (string, error) {
	s, err := rules()
	if err != nil {
		return "", err
	}
	return marshal(s.Plan(nodeID))
}

// RulesRelease lets go the files slot held: its core stopped.
func RulesRelease(slot string) error {
	s, err := rules()
	if err != nil {
		return err
	}
	return s.Release(slot)
}

// RulesStatus is the lists' state for the screens (nikorules.Status as JSON).
func RulesStatus() (string, error) {
	s, err := rules()
	if err != nil {
		return "", err
	}
	return marshal(s.Status())
}

// RulesCheck is the check against GitHub (nikorules.Store.Check) through the core of instance, the running one:
// GitHub is asked through the tunnel, never past it. Only when it is due, or at once with force. Without a core it
// does nothing.
func RulesCheck(instance *BoxInstance, force bool) (string, error) {
	s, err := rules()
	if err != nil {
		return "", err
	}
	if instance == nil || instance.Box == nil {
		return marshal(s.Status())
	}
	gh := nikorules.NewGitHub(func(ctx context.Context, network, address string) (net.Conn, error) {
		return boxapi.DialContext(ctx, instance.Box, nil, network, address)
	})
	defer gh.CloseIdleConnections()
	// stopped from outside by RulesCheckStop (no try), or out of its time (a failed try)
	stoppable, stop := context.WithCancelCause(context.Background())
	ctx, cancel := context.WithTimeout(stoppable, 5*time.Minute)
	defer cancel()
	// the core closing (Close cancels its context first) stops the check as RulesCheckStop does: a check that came
	// into Go after that stop, through a core about to close, is no failed try either
	if instance.ctx != nil {
		defer context.AfterFunc(instance.ctx, func() { stop(nikorules.ErrCheckStopped) })()
	}
	rulesCheckMu.Lock()
	rulesCheckRun++
	run := rulesCheckRun
	rulesCheckCancel = stop
	rulesCheckMu.Unlock()
	defer func() {
		rulesCheckMu.Lock()
		if rulesCheckRun == run {
			rulesCheckCancel = nil
		}
		rulesCheckMu.Unlock()
		stop(nil)
	}()
	return marshal(s.Check(ctx, gh, force))
}

func marshal(v any) (string, error) {
	raw, err := json.Marshal(v)
	return string(raw), err
}
