package nikoservice

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"libcore/nikopb"
	"libcore/nikoray"
	"libcore/rayapi"

	"google.golang.org/grpc/codes"
)

// adminNode is a node's remote API: the client key it knows, its answer or failure, and what was asked.
type adminNode struct {
	mu     sync.Mutex
	knows  string
	answer string
	err    error
	calls  []string
	last   rayapi.Endpoint
}

func (n *adminNode) call(_ context.Context, e rayapi.Endpoint, method string, body []byte) ([]byte, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.last = e
	n.calls = append(n.calls, e.Identity.Pin+" "+method+" "+string(body))
	if n.knows != e.Identity.Pin {
		return nil, &rayapi.Error{Code: "unauthenticated"}
	}
	return []byte(n.answer), n.err
}

func (n *adminNode) asked() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	calls := n.calls
	n.calls = nil
	return calls
}

func adminServer(t *testing.T) (*server, *adminNode, nikopb.NikoServiceClient, string) {
	t.Helper()
	node := &fakeNode{bundle: golden(t, "invites/rcdev1-user.txt"), role: "admin",
		payload: golden(t, "payloads/rules-unknown-keys/payload.json")}
	s, client := nodeServer(t, node)
	r := importWith(t, client, golden(t, "invites/rcinv1-pin.txt"), "222222")
	if r.Code != 0 {
		t.Fatalf("the import: %v", r)
	}
	// the import looks at the age of the client key in the background: not under the tests, which change the clock
	s.background.Wait()
	// the package of the golden invite is a user's: the API of an admin's beside it
	_, err := s.users.opened()[0].store.UpdateNode(r.NodeId, func(n *nikoray.Node) bool {
		n.API = &nikoray.APIInfo{Port: 9443, Pin: "node-pin"}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	api := &adminNode{knows: "pin", answer: `{"users":[]}`}
	s.callNode = api.call
	return s, api, client, r.NodeId
}

// A call of the admin mode: with the device's own keys, by the list alone, sent once; the node's refusal in the
// reply, a lost answer said as that and not asked again.
func TestNodeAdminCall(t *testing.T) {
	s, api, client, id := adminServer(t)
	ctx := context.Background()
	call := func(id, method, body string) (*nikopb.NodeAdminReply, error) {
		return client.NodeAdminCall(ctx, &nikopb.NodeAdminRequest{NodeId: id, Method: method, Body: body})
	}
	reply, err := call(id, "SetUserTraffic", `{"userId":"u1","limitBytes":"5"}`)
	if err != nil || reply.Body != `{"users":[]}` || reply.Code != "" || reply.Lost {
		t.Fatalf("a call: %v %v", reply, err)
	}
	if got := api.asked(); len(got) != 1 || got[0] != `pin raycontrol.node.v1.NodeService/SetUserTraffic {"userId":"u1","limitBytes":"5"}` {
		t.Fatalf("asked: %v", got)
	}
	if e := api.last; e.Port != 9443 || e.Pin != "node-pin" || e.Control == nil || e.Lookup == nil || len(e.SPA.DeviceKey) == 0 {
		t.Fatalf("the endpoint: %+v", e)
	}
	if _, err = call(id, "GetSelf", ""); err != nil || api.asked()[0] != "pin raycontrol.device.v1.DeviceService/GetSelf " {
		t.Fatalf("the device's own: %v", err)
	}
	// nothing of these reaches the node
	for name, tt := range map[string]struct {
		id, method, body string
		code             codes.Code
	}{
		"a user's links":        {id, "ExportUser", "", codes.PermissionDenied},
		"the node's own socket": {id, "SetConnLimit", "", codes.PermissionDenied},
		"a path":                {id, "raycontrol.node.v1.NodeService/ListUsers", "", codes.PermissionDenied},
		"no method":             {id, "", "", codes.PermissionDenied},
		"no JSON":               {id, "ListUsers", "{", codes.InvalidArgument},
		"no object":             {id, "ListUsers", "[]", codes.InvalidArgument},
		"null":                  {id, "ListUsers", "null", codes.InvalidArgument},
		"too large":             {id, "ListUsers", `{"a":"` + strings.Repeat("a", maxAdminBody) + `"}`, codes.InvalidArgument},
		"no such node":          {"0000", "ListUsers", "", codes.NotFound},
	} {
		if _, err := call(tt.id, tt.method, tt.body); code(err) != tt.code {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := api.asked(); len(got) != 0 {
		t.Fatalf("asked of the node: %v", got)
	}

	api.err = &rayapi.Error{Code: "failed_precondition", Message: "the last admin"}
	if reply, err = call(id, "RevokeDevice", "{}"); err != nil || reply.Code != "failed_precondition" || reply.Message != "the last admin" {
		t.Fatalf("the node's refusal: %v %v", reply, err)
	}
	api.asked()
	api.err = fmt.Errorf("%w: reset", rayapi.ErrAnswerLost)
	if reply, err = call(id, "RenewUser", "{}"); err != nil || !reply.Lost || len(api.asked()) != 1 {
		t.Fatalf("a lost answer: %v %v", reply, err)
	}
	api.err = fmt.Errorf("%w: closed", rayapi.ErrNoAnswer)
	if _, err = call(id, "ListUsers", ""); code(err) != codes.Unavailable {
		t.Fatalf("no answer: %v", err)
	}
	if _, err = s.users.opened()[0].store.UpdateNode(id, func(n *nikoray.Node) bool { n.API = nil; return true }); err != nil {
		t.Fatal(err)
	}
	if _, err = call(id, "ListUsers", ""); code(err) != codes.FailedPrecondition {
		t.Fatalf("no admin device: %v", err)
	}
}

// The client key renewed at its age, kept before the node hears of it; an answer lost on the way leaves two keys, and
// the next call finds the one the node knows.
func TestNodeAdminKeyRotation(t *testing.T) {
	s, api, client, id := adminServer(t)
	u := s.users.opened()[0]
	s.newIdentity = func() (rayapi.Identity, error) { return rayapi.Identity{Cert: "c2", Key: "k2", Pin: "pin2"}, nil }
	var rotated []string
	lost := errors.New("lost")
	s.rotateNode = func(_ context.Context, e rayapi.Endpoint, next rayapi.Identity) error {
		n, err := u.store.Node(id)
		if err != nil || n.IdentityNext == nil || n.IdentityNext.Pin != next.Pin {
			t.Errorf("the node heard of a key that is not kept: %v", err)
		}
		rotated = append(rotated, e.Identity.Pin+" "+next.Pin)
		if api.knows != e.Identity.Pin {
			return &rayapi.Error{Code: "unauthenticated"}
		}
		api.knows = next.Pin
		return lost
	}
	keys := func() string {
		t.Helper()
		n, err := u.store.Node(id)
		if err != nil {
			t.Fatal(err)
		}
		if n.IdentityNext != nil {
			return n.Identity.Pin + " " + n.IdentityNext.Pin
		}
		return n.Identity.Pin
	}
	ctx := context.Background()
	if err := s.rotateIfDue(ctx, u, id); err != nil || len(rotated) != 0 {
		t.Fatalf("a fresh key: %v %v", err, rotated)
	}
	later := s.now().Add(rotateAfter + time.Hour)
	s.now = func() time.Time { return later }
	if err := s.rotateIfDue(ctx, u, id); !errors.Is(err, lost) || keys() != "pin pin2" {
		t.Fatalf("the answer lost: %v, keys %s", err, keys())
	}
	// the window's next call: refused by the old key, done by the new one, which is the device's from now
	if reply, err := client.NodeAdminCall(ctx, &nikopb.NodeAdminRequest{NodeId: id, Method: "ListUsers"}); err != nil ||
		reply.Code != "" || keys() != "pin2" || len(api.asked()) != 2 {
		t.Fatalf("a call after it: %v %v, keys %s", reply, err, keys())
	}

	// the same found by the next rotation, with no call between
	if _, err := u.store.UpdateNode(id, func(n *nikoray.Node) bool {
		n.Identity.CreatedAt, n.Identity.Pin = 1, "old"
		n.IdentityNext = &nikoray.Identity{Cert: "c2", Key: "k2", Pin: "pin2", CreatedAt: later.Unix()}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.rotateIfDue(ctx, u, id); err != nil || keys() != "pin2" {
		t.Fatalf("a pending key the node knows: %v, keys %s", err, keys())
	}
	// a key the node knows neither of: its refusal, nothing changed
	api.knows = "another"
	if reply, err := client.NodeAdminCall(ctx, &nikopb.NodeAdminRequest{NodeId: id, Method: "ListUsers"}); err != nil ||
		reply.Code != "unauthenticated" || keys() != "pin2" {
		t.Fatalf("a revoked device: %v %v", reply, err)
	}
}
