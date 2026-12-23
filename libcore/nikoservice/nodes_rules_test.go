package nikoservice

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"libcore/nikopb"
)

// rules-v1 §5: the node record keeps the subscription's rules as the node signed it, through the store, and drops it
// when a later subscription has none (what reads it: noderules_test.go).
func TestNodeKeepsTheSubscriptionsRules(t *testing.T) {
	payload := golden(t, "payloads/rules-unknown-keys/payload.json")
	node := &fakeNode{bundle: golden(t, "invites/rcdev1-user.txt"), role: "user", payload: payload}
	s, client := nodeServer(t, node)
	r := importWith(t, client, golden(t, "invites/rcinv1-pin.txt"), "222222")
	if r.Code != 0 || r.NodeId == "" {
		t.Fatalf("the import: %v", r)
	}
	// the result the app's parser wrote for the same payload: the same text here
	var result struct {
		Rules string `json:"rules"`
	}
	if err := json.Unmarshal([]byte(golden(t, "payloads/rules-unknown-keys/result.json")), &result); err != nil {
		t.Fatal(err)
	}
	kept := func() string {
		t.Helper()
		// the store's copy: the record as its JSON and back
		n, err := s.users.opened()[0].store.Node(r.NodeId)
		if err != nil {
			t.Fatal(err)
		}
		return n.Rules
	}
	if got := kept(); got == "" || got != result.Rules || !strings.Contains(got, `"version":9007199254740992`) ||
		!strings.Contains(got, `"past_a_double":9007199254740993`) {
		t.Fatalf("the rules kept: %s", got)
	}

	// the next subscription has none
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &members); err != nil {
		t.Fatal(err)
	}
	delete(members, "rules")
	members["seq"] = json.RawMessage("15")
	next, _ := json.Marshal(members)
	node.mu.Lock()
	node.payload = string(next)
	node.mu.Unlock()
	stream, err := client.Refresh(context.Background(), &nikopb.RefreshRequest{NodeId: r.NodeId})
	if err != nil {
		t.Fatal(err)
	}
	var last *nikopb.TaskProgress
	for p, err := stream.Recv(); err == nil; p, err = stream.Recv() {
		last = p
	}
	if last == nil || last.Code != 0 {
		t.Fatalf("the refresh: %v", last)
	}
	if got := kept(); got != "" {
		t.Fatalf("the rules after a subscription without them: %s", got)
	}
}
