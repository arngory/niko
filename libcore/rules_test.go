package libcore

import (
	"encoding/json"
	"testing"

	"libcore/nikorules"
)

// The binding while rules-v1 is off: the store opens, a sync and a hold answer no rules, the status is JSON.
func TestRulesBindingInert(t *testing.T) {
	if err := RulesOpen(t.TempDir(), "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := RulesSync("n1", `{"enforce":[]}`, `[{"id":"r1"}]`, ""); err != nil {
		t.Fatal(err)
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
