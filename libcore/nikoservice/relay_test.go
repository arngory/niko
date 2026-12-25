package nikoservice

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"libcore/nikopb"
	"libcore/nikoray"
	"libcore/nikoredact"
	"libcore/raysub"

	"google.golang.org/grpc/codes"
)

// relayedNode is a node in front of which the payload's relays are, imported; answer says how each request's host
// answers, nil the subscription.
func relayedNode(t *testing.T, answer func(host string) error) (*fakeNode, *server, *user, nikopb.NikoServiceClient) {
	t.Helper()
	// but for the one that is no object, which raysub refuses the whole payload for
	// (a Windows checkout has other line ends)
	payload := regexp.MustCompile(`"nonsense",\s*\{`).ReplaceAllLiteralString(golden(t, "payloads/relays/payload.json"), "{")
	node := &fakeNode{bundle: golden(t, "invites/rcdev1-user.txt"), role: "user", payload: payload}
	s, client := nodeServer(t, node)
	if r := importWith(t, client, golden(t, "invites/rcinv1-pin.txt"), "222222"); r.Code != 0 {
		t.Fatal(r)
	}
	node.requests = nil
	s.fetch = func(ctx context.Context, request raysub.Request) (*raysub.Result, error) {
		result, err := node.fetch(ctx, request)
		if refusal := answer(request.Host); refusal != nil {
			return nil, refusal
		}
		return result, err
	}
	return node, s, s.users.opened()[0], client
}

// The subscription of a node that does not answer comes through its relays in turn, each knocked at with its own
// parameters; the node's own answer, a refusal or busy, is not asked for again through them.
func TestSubscriptionThroughRelay(t *testing.T) {
	direct, first := error(nil), error(nil)
	node, s, u, _ := relayedNode(t, func(host string) error {
		switch host {
		case "198.51.100.4":
			return first
		case "2001:db8::4", "198.51.100.5", "198.51.100.8":
			return nil
		}
		return direct
	})
	id := strings.Repeat("11", 16)
	update := func() ([]string, error) {
		node.requests = nil
		_, _, _, err := s.updateNode(context.Background(), u, id)
		var hosts []string
		for _, r := range node.requests {
			hosts = append(hosts, r.Host)
		}
		return hosts, err
	}
	if hosts, err := update(); err != nil || len(hosts) != 1 {
		t.Fatal("it answers: ", hosts, err)
	}
	direct = raysub.ErrNoAnswer
	if hosts, err := update(); err != nil || len(hosts) != 2 || hosts[1] != "198.51.100.4" {
		t.Fatal("through the first: ", hosts, err)
	}
	through := node.requests[1]
	if through.Addrs != nil || through.Port != 8443 || through.NodeID != id || through.SPA.NodeID != strings.Repeat("22", 16) ||
		through.SPA.Relay == nil || through.SPA.Relay.ID != "ru-1" || through.SPA.Relay.ExitNodeID != id ||
		through.SPA.DeviceKey != strings.Repeat("44", 32) || len(through.SPA.Carriers) != 0 {
		t.Errorf("the request: %+v", through)
	}
	if n, err := u.store.Node(id); err != nil || n.FailedFetches != 0 || len(n.Relays) != 4 {
		t.Fatal(n, err)
	}
	first = raysub.ErrBroken
	if hosts, err := update(); err != nil || len(hosts) != 3 || hosts[2] != "2001:db8::4" {
		t.Fatal("through the second: ", hosts, err)
	}
	first = raysub.ErrNotFound
	if hosts, err := update(); code(err) != codes.PermissionDenied || len(hosts) != 2 {
		t.Fatal("refused through the first: ", hosts, err)
	}
	for _, answer := range []error{raysub.ErrNotFound, &raysub.BusyError{RetryAfter: time.Minute}} {
		direct, first = answer, nil
		if hosts, err := update(); err == nil || len(hosts) != 1 {
			t.Error("the node's own answer: ", hosts, err)
		}
	}
}

// The relays' addresses and their entries' passwords stay out of the log.
func TestLogRedactsRelays(t *testing.T) {
	defer nikoredact.SetLiterals("")
	_, s, _, _ := relayedNode(t, func(string) error { return nil })
	s.users.setRedactions()
	out := nikoredact.Log("dial 198.51.100.4:443 and [2001:db8::4]:443 with relaypass1, relaypass2, relaypass3; 192.0.2.99 stays")
	for _, gone := range []string{"198.51.100.4", "2001:db8::4", "relaypass"} {
		if strings.Contains(out, gone) {
			t.Errorf("%q still in the log: %q", gone, out)
		}
	}
	if !strings.Contains(out, "192.0.2.99 stays") {
		t.Errorf("too much went: %q", out)
	}
}

// A profile's row and its rows through the relays change to the next credential together; a relay's new parameters make
// its row another connection, and no other row.
func TestRelayRowsMoveTogether(t *testing.T) {
	_, s, u, _ := relayedNode(t, func(string) error { return nil })
	id := strings.Repeat("11", 16)
	active := func() (rows []string) {
		n, err := u.store.Node(id)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"5", "5#via-ru-1", "5#via-six"} {
			if l := n.Links[key]; l.NextActive {
				rows = append(rows, key)
			}
		}
		return rows
	}
	// the next one is 2 hours ahead; at its time a row through a relay moves all three
	if s.useAlternative(u, id, "5#via-six") {
		t.Fatal("too early")
	}
	s.now = func() time.Time { return time.Unix(1_800_007_200, 0) }
	if !s.useAlternative(u, id, "5#via-six") || len(active()) != 3 {
		t.Fatal(active())
	}
	if !s.useAlternative(u, id, "5") || len(active()) != 0 {
		t.Fatal(active())
	}

	n, err := u.store.Node(id)
	if err != nil {
		t.Fatal(err)
	}
	straight, through, other := linksSum(n, "3"), linksSum(n, "3#via-ru-1"), linksSum(n, "3#via-six")
	n.Relay("ru-1").SPA.PortBase++
	if linksSum(n, "3") != straight || linksSum(n, "3#via-six") != other || linksSum(n, "3#via-ru-1") == through {
		t.Error("the relay's parameters")
	}
	if nikoray.RelayOfKey("3#2") != "" || nikoray.ProfileKey("3#2#via-ru-1") != "3#2" {
		t.Error("the keys")
	}
}
