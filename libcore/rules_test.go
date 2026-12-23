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
	if _, err := RulesSync("n1", "", `[{"id":"r1","country":"ru"}]`, ""); err != nil {
		t.Fatal(err)
	}
	// the ways to the node are an array: the direct one, then the relays; one request alone is not
	if _, err := RulesSync("n1", "", "", `[{"host":"node.example"},{"host":"relay.example"}]`); err != nil {
		t.Errorf("the ways: %v", err)
	}
	if _, err := RulesSync("n1", "", "", `{"host":"node.example"}`); err == nil {
		t.Error("one request was taken for the ways")
	}
	// a field of another v, or none, or not an object is skipped whole (rules-v1 §5): no field, so no rules of the
	// node stay in force from before
	for _, field := range []string{`{"v":2,"enforce":[{"set":"own:x","action":"direct"}]}`, `{"enforce":[]}`, `[1]`} {
		status, err := RulesSync("n1", field, "", "")
		if err != nil {
			t.Errorf("%s: %v", field, err)
			continue
		}
		var st struct {
			Nodes map[string]json.RawMessage `json:"nodes"`
		}
		if err := json.Unmarshal([]byte(status), &st); err != nil || st.Nodes["n1"] != nil {
			t.Errorf("%s: the node's rules after it: %s %v", field, status, err)
		}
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
