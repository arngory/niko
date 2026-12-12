package libcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"libcore/nikorules"
	"libcore/raysub"
)

// The binding while rules-v1 is off: the store opens, a sync and a hold answer no rules, the status is JSON.
func TestRulesBindingInert(t *testing.T) {
	if err := RulesOpen(t.TempDir(), "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := RulesSync("n1", "", `[{"id":"r1","country":"ru"}]`, ""); err != nil {
		t.Fatal(err)
	}
	// a field that does not read is an error, not "no field"
	if _, err := RulesSync("n1", `{"enforce":[]}`, "", ""); err == nil {
		t.Error("a field without v was taken")
	}
	raw, err := RulesHold("bg", "n1")
	if err != nil {
		t.Fatal(err)
	}
	var p nikorules.Plan
	if err := json.Unmarshal([]byte(raw), &p); err != nil || len(p.Rules) != 0 {
		t.Errorf("plan %s: %v", raw, err)
	}
	if err := RulesRelease("bg"); err != nil {
		t.Fatal(err)
	}
	if status, err := RulesStatus(); err != nil || !json.Valid([]byte(status)) {
		t.Errorf("status %q: %v", status, err)
	}
	if status, err := RulesCheck(nil, true); err != nil || !json.Valid([]byte(status)) {
		t.Errorf("check without a core %q: %v", status, err)
	}
}

// The node's files directly, then through its relays while the node does not answer; a relay's way, once it brought
// a file, is the first for the next; the node's own answer is not asked again elsewhere.
func TestRulesSourceThroughRelays(t *testing.T) {
	var asked []string
	answers := map[string]error{}
	n := &nodeRules{
		requests: []raysub.Request{{Host: "node"}, {Host: "relay1"}, {Host: "relay2"}},
		fetch: func(_ context.Context, r raysub.Request, path, _, _ string, _ int64) (time.Time, error) {
			asked = append(asked, r.Host+" "+path)
			return time.Time{}, answers[r.Host]
		},
	}
	get := func(path string) error {
		_, err := n.Get(context.Background(), path, 1, "out")
		return err
	}
	answers["node"] = raysub.ErrNoAnswer
	answers["relay1"] = fmt.Errorf("%w: reset", raysub.ErrBroken)
	if err := get("a"); err != nil {
		t.Fatal(err)
	}
	if err := get("b"); err != nil {
		t.Fatal(err)
	}
	want := []string{"node a", "relay1 a", "relay2 a", "relay2 b"}
	if !slices.Equal(asked, want) {
		t.Errorf("asked %v, want %v", asked, want)
	}
	// the node's answer through a relay: not asked further
	asked = nil
	n.at = 0
	answers["node"] = raysub.ErrRulesNotHeld
	if err := get("c"); !errors.Is(err, raysub.ErrRulesNotHeld) || !slices.Equal(asked, []string{"node c"}) {
		t.Errorf("not held: %v, asked %v", err, asked)
	}
	// no way answers: the direct way's error
	asked = nil
	answers["node"], answers["relay2"] = raysub.ErrNoAnswer, raysub.ErrNoAnswer
	if err := get("d"); !errors.Is(err, raysub.ErrNoAnswer) || len(asked) != 3 {
		t.Errorf("no answer: %v, asked %v", err, asked)
	}
	// a cancelled sync asks no further way
	asked = nil
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := n.Get(ctx, "e", 1, "out"); err == nil || len(asked) != 1 {
		t.Errorf("cancelled: %v, asked %v", err, asked)
	}
}
