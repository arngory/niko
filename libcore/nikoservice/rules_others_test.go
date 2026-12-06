package nikoservice

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"libcore/nikopb"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The rule-sets of another user than the daemon's owner, their lists on this computer (a real server on 127.0.0.1,
// named by its address and by a name of it): a list goes through no core but its user's own (ruleSetCore), so no
// socket is opened to it, with no core running and while the owner's runs, by an update that user asks for and by
// the timed one; each list waits for that user's connection, refused before anything is asked, and none is marked
// tried. The owner's are asked through the owner's core.
func TestRuleSetsOfAnotherUser(t *testing.T) {
	var conns atomic.Int32
	web := httptest.NewUnstartedServer(http.NotFoundHandler())
	web.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			conns.Add(1)
		}
	}
	// the owner's requests end at its certificate, which no authority signed
	web.Config.ErrorLog = log.New(io.Discard, "", 0)
	web.StartTLS()
	defer web.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(web.URL, "https://"))
	s := storeServer(t.TempDir())
	var owner atomic.Value
	owner.Store("1000")
	s.daemonOwner = func() string { return owner.Load().(string) }
	var running atomic.Bool
	s.core = func() (context.Context, func()) {
		if !running.Load() {
			return nil, nil
		}
		return context.Background(), func() {}
	}
	var dials atomic.Int32
	s.coreDial = func(ctx, _ context.Context, network, address string) (net.Conn, error) {
		dials.Add(1)
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	client := serve(t, s)
	ctx := context.Background()

	byAddress := "srs:" + web.URL + "/a.srs?token=fake-token"
	byName := "srs:https://localhost:" + port + "/b.srs"
	if _, err := client.SaveRule(ctx, &nikopb.Rule{Name: "lists of this computer", Enabled: true,
		Domains: byAddress + "\n" + byName, Outbound: -1}); err != nil {
		t.Fatal(err)
	}
	u := s.users.opened()[0]
	tried := func() int {
		u.ruleSets.mu.Lock()
		defer u.ruleSets.mu.Unlock()
		return len(u.ruleSets.tried)
	}
	refused := func(why error) {
		t.Helper()
		stream, err := client.UpdateRuleSets(ctx, &nikopb.RuleSetRequest{Force: true})
		if err == nil {
			_, err = stream.Recv()
		}
		if code(err) != codes.FailedPrecondition || status.Convert(err).Message() != why.Error() || conns.Load() != 0 ||
			dials.Load() != 0 {
			t.Fatalf("%v: %v, %d connections, %d through a core", why, err, conns.Load(), dials.Load())
		}
		for _, item := range []string{byAddress, byName} {
			if set := ruleSetStatus(t, client, item); !set.Waiting || set.Error != "" || set.Downloaded {
				t.Errorf("%v, %s: %v", why, item, set)
			}
		}
	}

	// no core runs: nothing is asked, the lists wait
	refused(errRuleSetsNoCore)

	// the owner's core runs: before anything, and the timed round leaves that user's lists alone
	running.Store(true)
	refused(errRuleSetsOthersCore)
	s.autoRuleSets(time.Now())
	waitRuleSets(t, u)
	if tried() != 0 || conns.Load() != 0 || dials.Load() != 0 {
		t.Fatalf("another user's timed update while the owner's core runs: %d lists tried, %d connections, %d through a core",
			tried(), conns.Load(), dials.Load())
	}

	// the owner: each list's server asked through the core (its certificate is no authority's: the failure is the
	// connection's own)
	owner.Store("local")
	if r := runRuleSets(t, client, &nikopb.RuleSetRequest{Force: true}); codes.Code(r.Code) != codes.Unavailable ||
		conns.Load() == 0 || dials.Load() == 0 {
		t.Fatalf("the owner's lists: %v, %d connections, %d through the core", r, conns.Load(), dials.Load())
	}
	watch := changes(t, client)
	next(t, watch) // the reset
	before := conns.Load()
	s.autoRuleSets(time.Now())
	if task, _ := until(t, watch); tried() != 2 || codes.Code(task.Code) != codes.Unavailable || conns.Load() == before {
		t.Fatalf("the owner's timed update: %v, %d lists tried, %d connections", task, tried(), conns.Load()-before)
	}
}
