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
// named by its address and by a name of it): no socket opened to it, the refusal said as such by the update and in
// each list's state; none at all while the owner's core runs, by an update that user asks for and by the timed one;
// and of an answer that user is told its status alone. The owner's are asked as before.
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
	core := &fakeCore{}
	s.coreState = core.state
	// the timed round's "connected"
	s.core = func() (context.Context, func()) { return context.Background(), func() {} }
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

	r := runRuleSets(t, client, &nikopb.RuleSetRequest{Force: true})
	if codes.Code(r.Code) != codes.PermissionDenied || r.Error != errOthersAddress.Error() || conns.Load() != 0 {
		t.Fatalf("another user's lists on this computer: %v, %d connections", r, conns.Load())
	}
	for _, item := range []string{byAddress, byName} {
		if set := ruleSetStatus(t, client, item); set.Error != errOthersAddress.Error() || set.Downloaded {
			t.Errorf("%s: %v", item, set)
		}
	}
	if !s.ruleSetClient(u).StatusOnly {
		t.Error("another user is told what an answer held")
	}

	// the owner's core runs: before anything, and the timed round leaves that user's lists alone
	core.set("STARTING", "live", "STARTED")
	stream, err := client.UpdateRuleSets(ctx, &nikopb.RuleSetRequest{Force: true})
	if err == nil {
		_, err = stream.Recv()
	}
	if code(err) != codes.FailedPrecondition || status.Convert(err).Message() != errOthersCore.Error() || conns.Load() != 0 {
		t.Fatalf("while the owner's core runs: %v, %d connections", err, conns.Load())
	}
	s.autoRuleSets(time.Now())
	if tried() != 0 || conns.Load() != 0 {
		t.Fatalf("another user's timed update while the owner's core runs: %d lists tried, %d connections", tried(), conns.Load())
	}

	// the owner: each list's server asked (its certificate is no authority's: the failure is the connection's own)
	owner.Store("local")
	if s.ruleSetClient(u).StatusOnly {
		t.Error("the owner is not told what an answer held")
	}
	if r = runRuleSets(t, client, &nikopb.RuleSetRequest{Force: true}); codes.Code(r.Code) != codes.Unavailable || conns.Load() == 0 {
		t.Fatalf("the owner's lists: %v, %d connections", r, conns.Load())
	}
	watch := changes(t, client)
	next(t, watch) // the reset
	before := conns.Load()
	s.autoRuleSets(time.Now())
	if task, _ := until(t, watch); tried() != 2 || codes.Code(task.Code) != codes.Unavailable || conns.Load() == before {
		t.Fatalf("the owner's timed update: %v, %d lists tried, %d connections", task, tried(), conns.Load()-before)
	}
}
