package libcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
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
type nodeRules struct {
	// the node directly, then through each of its relays (the subscription's ways, RaySubscription.directOrViaRelay)
	requests []raysub.Request
	// the way that brought the last file: the next ones go there first
	at int
	// raysub.RulesFile; another in a test
	fetch func(ctx context.Context, r raysub.Request, path, out, etag string, max int64) (time.Time, error)
}

// Get takes the file the way the last one came, then each other way in turn (the direct one again after the last
// relay), while the node does not answer: its port stays closed, the answer broke off, or a key other than the pinned
// one answered (a middlebox on that path). A relay reaches the same node, so its answer (not held, too large, busy, a
// refusal) is not asked again elsewhere.
func (n *nodeRules) Get(ctx context.Context, path string, max int64, out string) (time.Time, error) {
	fetch := n.fetch
	if fetch == nil {
		fetch = raysub.RulesFile
	}
	var first error
	for k := range n.requests {
		i := (n.at + k) % len(n.requests)
		_, err := fetch(ctx, n.requests[i], path, out, "", max)
		if err == nil {
			n.at = i
			return time.Time{}, nil
		}
		if first == nil {
			first = err
		}
		if errors.Is(err, raysub.ErrRulesNotHeld) {
			return time.Time{}, fmt.Errorf("%w: %w", nikorules.ErrNotHeld, err)
		}
		if ctx.Err() != nil || !(errors.Is(err, raysub.ErrNoAnswer) || errors.Is(err, raysub.ErrBroken) ||
			errors.Is(err, raysub.ErrPin)) {
			return time.Time{}, err
		}
	}
	if first == nil {
		first = errors.New("rules: no way to the node")
	}
	return time.Time{}, first
}

// RulesRetain forgets in the store every node not among nodeIDsJSON (a JSON array of the nodes this device has):
// nikorules.Store.Retain. It answers the status.
func RulesRetain(nodeIDsJSON string) (string, error) {
	s, err := rules()
	if err != nil {
		return "", err
	}
	var keep []string
	if err := json.Unmarshal([]byte(nodeIDsJSON), &keep); err != nil {
		return "", err
	}
	return marshal(s.Retain(context.Background(), keep))
}

// RulesSync brings the store in step with a node's rules field (the subscription's, as RayNodes keeps it; empty for
// a subscription without one), fetching from the node by the subscription's requests (raysub.Request as a JSON array:
// the node directly first, then through each of its relays, as RaySubscription.directOrViaRelay asks them):
// nikorules.Store.Sync. relaysJSON is the node's relays as [{"id","country"}]. Its sockets are protected from the
// app's own VPN when the service runs. It answers the status (nikorules.Status as JSON).
func RulesSync(nodeID, fieldJSON, relaysJSON, requestsJSON string) (string, error) {
	s, err := rules()
	if err != nil {
		return "", err
	}
	var field *nikorules.Field
	if fieldJSON != "" {
		// a field of another v, not an object or too large is skipped whole (rules-v1 §5: "Неизвестную v клиент
		// пропускает целиком"): no field, so the node's earlier rules stop with it and do not stay in force unseen
		// until the app is updated; the subscription cuts a field too large to none the same way
		var warnings []nikorules.Warning
		if field, warnings = nikorules.ParseField([]byte(fieldJSON)); field == nil && len(warnings) > 0 {
			log.Printf("rules: the node's rules field is skipped: %s %s", warnings[0].Code, warnings[0].Detail)
		}
	}
	var relays []nikorules.RelayInfo
	if relaysJSON != "" {
		if err := json.Unmarshal([]byte(relaysJSON), &relays); err != nil {
			return "", err
		}
	}
	var sources []nikorules.Source
	if requestsJSON != "" {
		var requests []raysub.Request
		if err := json.Unmarshal([]byte(requestsJSON), &requests); err != nil {
			return "", err
		}
		if len(requests) > 0 {
			for i := range requests {
				requests[i].Control = protectControl()
				requests[i].Lookup = nodeLookup
			}
			sources = append(sources, &nodeRules{requests: requests})
		}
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
