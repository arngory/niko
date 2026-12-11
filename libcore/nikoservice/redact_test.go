package nikoservice

import (
	"strings"
	"testing"
	"time"

	"libcore/nikoredact"
	"libcore/nikostore"
)

// The literals are every open user's nodes' names and subscriptions' tokens: once set, the log leaves out a node's
// host, the names its rows' links give (the TLS name) and a subscription's token; a line of neither stays.
func TestLogRedactsNodesAndSubscriptions(t *testing.T) {
	defer nikoredact.SetLiterals("")
	node := &fakeNode{bundle: golden(t, "invites/rcdev1-user.txt"), role: "user", payload: golden(t, "payloads/rules-unknown-keys/payload.json")}
	s, client := nodeServer(t, node)
	r := importWith(t, client, golden(t, "invites/rcinv1-pin.txt"), "222222")
	if r.Code != 0 || r.NodeId == "" {
		t.Fatalf("the import: %v", r)
	}
	store := s.users.opened()[0].store
	stored := store.Nodes()[0].Node
	var links []string
	for _, row := range stored.Links {
		links = append(links, row.Link)
	}
	names := nikoredact.NodeHosts(stored.Host, stored.DoH, links)
	if len(names) < 2 {
		t.Fatalf("the node names too little to test: %v", names)
	}
	const token = "qwhzkrtmbvplxnae"
	if _, err := store.SaveSubscriptionGroup(0, "panel", nikostore.SubscriptionSettings{Link: "https://panel.example/sub/" + token}); err != nil {
		t.Fatal(err)
	}
	s.users.setRedactions()
	line := "GET https://panel.example/sub/" + token + "; 192.0.2.99 stays"
	for _, name := range names {
		line = "dial " + name + ":443; " + line
	}
	out := nikoredact.Log(line)
	for _, gone := range append(names, token) {
		if strings.Contains(out, gone) {
			t.Fatalf("%q still in the log: %q", gone, out)
		}
	}
	if !strings.Contains(out, "192.0.2.99 stays") {
		t.Fatalf("too much went: %q", out)
	}
}

// While the daemon runs, a store's change sets the literals again by itself.
func TestLogRedactionsFollowChanges(t *testing.T) {
	defer nikoredact.SetLiterals("")
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	root := t.TempDir()
	users := localUsers(root, done)
	u, err := users.openDir(users.dirOf("local"))
	if err != nil {
		t.Fatal(err)
	}
	const token = "zxcvbnmasdfghjkl"
	if _, err = u.store.SaveSubscriptionGroup(0, "panel", nikostore.SubscriptionSettings{Link: "https://panel.example/s/" + token}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for strings.Contains(nikoredact.Log(token), token) {
		if time.Now().After(deadline) {
			t.Fatal("the change did not reach the literals")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
