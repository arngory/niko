package nikoservice

import (
	"strings"
	"testing"
	"time"

	"libcore/nikoredact"
	"libcore/nikostore"
)

// The log leaves out a node's names once it is imported, and a subscription's token once its group is kept; a
// line of neither stays as it was.
func TestLogRedactsNodesAndSubscriptions(t *testing.T) {
	defer nikoredact.SetLiterals("")
	node := &fakeNode{bundle: golden(t, "invites/rcdev1-user.txt"), role: "user", payload: golden(t, "payloads/rules-unknown-keys/payload.json")}
	s, client := nodeServer(t, node)
	r := importWith(t, client, golden(t, "invites/rcinv1-pin.txt"), "222222")
	if r.Code != 0 || r.NodeId == "" {
		t.Fatalf("the import: %v", r)
	}
	store := s.users.opened()[0].store
	host := store.Nodes()[0].Node.Host
	if host == "" {
		t.Fatal("a node without a host")
	}
	const token = "qwhzkrtmbvplxnae"
	if _, err := store.SaveSubscriptionGroup(0, "panel", nikostore.SubscriptionSettings{Link: "https://panel.example/sub/" + token}); err != nil {
		t.Fatal(err)
	}
	line := "dial " + host + ": refused; GET https://panel.example/sub/" + token + "; 192.0.2.99 stays"
	deadline := time.Now().Add(5 * time.Second)
	for {
		out := nikoredact.Log(line)
		if !strings.Contains(out, host) && !strings.Contains(out, token) {
			if !strings.Contains(out, "192.0.2.99 stays") {
				t.Fatalf("too much went: %q", out)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("still in the log: %q", out)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
