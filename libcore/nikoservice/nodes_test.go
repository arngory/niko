package nikoservice

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"libcore/nikopb"
	"libcore/rayapi"
	"libcore/raysub"

	"github.com/sagernet/sing-box/experimental/boxdd"
	"github.com/sagernet/sing-box/protocol/knock"
	dnsttTransport "github.com/sagernet/sing-box/transport/dnstt"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const goldenRaycontrol = "../../shared/golden/raycontrol"

func golden(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(goldenRaycontrol, path))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

// fakeNode is a node as rayapi and raysub reach it: the registration's answers in turn, the subscription's payload
// or error, and what was asked of it.
type fakeNode struct {
	mu        sync.Mutex
	answers   []error
	bundle    string
	role      string
	identity  []rayapi.Identity
	invites   []rayapi.Invite
	payload   string
	fetchErr  error
	requests  []raysub.Request
	clockSkew int64
}

func (f *fakeNode) register(_ context.Context, invite rayapi.Invite, _ func(string, string, syscall.RawConn) error) (*rayapi.Registered, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.invites = append(f.invites, invite)
	f.identity = append(f.identity, *invite.Identity)
	if len(f.answers) > 0 {
		err := f.answers[0]
		f.answers = f.answers[1:]
		if err != nil {
			return nil, err
		}
	}
	return &rayapi.Registered{Bundle: f.bundle, DeviceID: "3333333333333333", Role: f.role, Identity: *invite.Identity}, nil
}

func (f *fakeNode) fetch(_ context.Context, request raysub.Request) (*raysub.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, request)
	if f.fetchErr != nil {
		return nil, f.fetchErr
	}
	payload, err := raysub.PayloadOf([]byte(f.payload))
	if err != nil {
		return nil, err
	}
	return &raysub.Result{Payload: payload, ClockSkew: f.clockSkew}, nil
}

func nodeServer(t *testing.T, node *fakeNode) (*server, nikopb.NikoServiceClient) {
	t.Helper()
	s := storeServer(t.TempDir())
	// the daemon's owner: the core takes the keys of its nodes (another user's: keys_test.go)
	s.daemonOwner = func() string { return "local" }
	s.registerAt, s.fetch = node.register, node.fetch
	made := 0
	s.newIdentity = func() (rayapi.Identity, error) {
		made++
		return rayapi.Identity{Cert: "cert", Key: strings.Repeat("K", 8) + string(rune('a'+made)), Pin: "pin"}, nil
	}
	at := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return at }
	return s, serve(t, s)
}

func importWith(t *testing.T, client nikopb.NikoServiceClient, text, pin string) *nikopb.TaskProgress {
	t.Helper()
	stream, err := client.Import(context.Background(), &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: text}, Pin: pin})
	if err != nil {
		t.Fatal(err)
	}
	var last *nikopb.TaskProgress
	for {
		p, err := stream.Recv()
		if err == io.EOF {
			return last
		}
		if err != nil {
			t.Fatal(err)
		}
		last = p
	}
}

// An invite with a PIN: asked for before any try, refused for one not of 6 digits, asked again after a wrong one
// with the tries left, then registered with the same client key every try; the node's package kept, its
// subscription fetched into a group of the node's (its name, its rows, the node in ListNodes with what its card
// shows); updated again by Refresh of the node; its rows built with the node's knock, the device key by reference
// alone; removed with its group.
func TestNodeByInvite(t *testing.T) {
	node := &fakeNode{bundle: golden(t, "invites/rcdev1-user.txt"), role: "user",
		payload: golden(t, "payloads/every-kind/payload.json"), clockSkew: 3}
	left := 2
	node.answers = []error{&rayapi.Error{Code: "permission_denied", PinLeft: &left}, nil}
	s, client := nodeServer(t, node)
	ctx := context.Background()
	invite := golden(t, "invites/rcinv1-pin.txt")

	preview, err := client.Recognize(ctx, &nikopb.ImportInput{Text: invite})
	if err != nil || preview.Kind != nikopb.ImportPreview_NODE || !preview.Node.Invite || !preview.Node.PinRequired ||
		preview.Node.Host != "node.example.com" || preview.Node.Replaces {
		t.Fatalf("%v %v", preview, err)
	}
	if r := importWith(t, client, invite, ""); r.Pin == nil || r.Pin.Left != -1 || r.Pin.Wrong || len(node.invites) != 0 {
		t.Fatalf("no PIN: %v", r)
	}
	if r := importWith(t, client, invite, "12345"); codes.Code(r.Code) != codes.InvalidArgument || len(node.invites) != 0 {
		t.Fatalf("a PIN of 5 digits: %v", r)
	}
	if r := importWith(t, client, invite, "111111"); r.Pin == nil || r.Pin.Left != 2 || !r.Pin.Wrong {
		t.Fatalf("a wrong PIN: %v", r)
	}
	r := importWith(t, client, invite, "222222")
	if r.Code != 0 || r.NodeId != strings.Repeat("11", 16) || r.GroupId == 0 || len(r.Ids) != 6 ||
		!strings.Contains(r.Line, "registered at 203.0.113.7 as user") {
		t.Fatalf("the import: %v", r)
	}
	if len(node.identity) != 2 || node.identity[0] != node.identity[1] || node.invites[1].PinCode != "222222" ||
		node.invites[0].InviteID != strings.Repeat("77", 8) || node.invites[0].SPA.DeviceKey != strings.Repeat("88", 32) {
		t.Fatalf("the tries: %+v", node.invites)
	}
	// the key kept for the invite is forgotten once the node is
	if len(s.users.opened()[0].store.Nodes()) != 1 {
		t.Fatal("no node")
	}
	request := node.requests[0]
	if request.DeviceID != strings.Repeat("33", 8) || request.SPA.DeviceKey != strings.Repeat("44", 32) || request.Port != 8443 {
		t.Fatalf("the subscription's request: %+v", request)
	}

	nodes, err := client.ListNodes(ctx, &nikopb.Empty{})
	if err != nil || len(nodes.Nodes) != 1 {
		t.Fatalf("%v %v", nodes, err)
	}
	n := nodes.Nodes[0]
	if n.Name != "Home node one" || n.Note == "" || n.GroupId != r.GroupId || n.Profiles != 6 || !n.Subscription ||
		n.Updated != 1_800_000_000 || n.Expires != 1_800_000_000+3*86400-3 || n.NextUpdate <= n.Updated ||
		n.Traffic == nil || !n.Traffic.NearLimit || n.MinVersion != "1.60.0" || n.ClockSkew != 3 || n.Refused {
		t.Fatalf("the node: %v", n)
	}
	groups, _ := client.ListGroups(ctx, &nikopb.Empty{})
	if g := groups.Groups[len(groups.Groups)-1]; g.NodeId != n.Id || g.Name != "Home node one" {
		t.Fatalf("the group: %v", g)
	}
	rows, _ := client.ListProfiles(ctx, &nikopb.ListProfilesRequest{GroupId: r.GroupId})
	if len(rows.Profiles) != 6 || rows.Profiles[0].NodeId != n.Id || rows.Profiles[0].Name != "REALITY" {
		t.Fatalf("the rows: %v", rows.Profiles)
	}

	// Refresh of the node: the same rows
	stream, err := client.Refresh(ctx, &nikopb.RefreshRequest{NodeId: n.Id})
	if err != nil {
		t.Fatal(err)
	}
	var last *nikopb.TaskProgress
	for p, err := stream.Recv(); err == nil; p, err = stream.Recv() {
		last = p
	}
	if last == nil || last.Code != 0 || len(last.Ids) != 0 || last.GroupId != r.GroupId {
		t.Fatalf("the refresh: %v", last)
	}

	// connected through a row: the knock with SPA, the key by its reference in the core and nowhere in the config
	var config string
	s.start = func(_ context.Context, c string, _ *boxdd.SystemProxy, _ func() error) error {
		config = c
		return nil
	}
	if _, err = client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: rows.Profiles[0].Id}); err != nil {
		t.Fatal(err)
	}
	ref := "raycontrol:" + spaceOf("local") + ":" + n.Id + ":" + strings.Repeat("33", 8)
	if !strings.Contains(config, `"type": "knock"`) || !strings.Contains(config, ref) ||
		strings.Contains(config, strings.Repeat("44", 32)) {
		t.Fatalf("the config: %s", config)
	}
	if key, err := knock.DeviceKey(ref); err != nil || len(key) != 32 {
		t.Fatalf("the core's key: %v", err)
	}

	// the node refuses the device: no update planned, a new invite needed
	node.fetchErr = raysub.ErrNotFound
	stream, _ = client.Refresh(ctx, &nikopb.RefreshRequest{GroupId: r.GroupId})
	for p, err := stream.Recv(); err == nil; p, err = stream.Recv() {
		last = p
	}
	if codes.Code(last.Code) != codes.PermissionDenied {
		t.Fatalf("a refusal: %v", last)
	}
	if nodes, _ = client.ListNodes(ctx, &nikopb.Empty{}); !nodes.Nodes[0].Refused || nodes.Nodes[0].Failed != 1 ||
		nodes.Nodes[0].Error == "" {
		t.Fatalf("refused: %v", nodes.Nodes[0])
	}

	// removed: its group, rows and key go
	if _, err = client.DeleteNode(ctx, &nikopb.NodeId{Id: n.Id}); err != nil {
		t.Fatal(err)
	}
	if groups, _ = client.ListGroups(ctx, &nikopb.Empty{}); len(groups.Groups) != 1 {
		t.Fatalf("%v", groups)
	}
	if _, err = knock.DeviceKey(ref); err == nil {
		t.Fatal("the key is still in the core")
	}
}

// A device package is kept as it is, a bot's refused; an invite past its time, refused by the node or for a bot
// fails with its code, and never with the invite's key in its message.
func TestNodeImportRefusals(t *testing.T) {
	node := &fakeNode{bundle: golden(t, "invites/rcdev1-user.txt"), payload: golden(t, "payloads/used-up/payload.json")}
	_, client := nodeServer(t, node)
	r := importWith(t, client, golden(t, "invites/rcdev1-admin-names.txt"), "")
	if r.Code != 0 || len(node.invites) != 0 || len(node.requests) != 1 || !strings.Contains(r.Line, "requires Niko 9.0.0") {
		t.Fatalf("a device package: %v", r)
	}
	// names-v1: by the node's name, its addresses to fall back to
	if q := node.requests[0]; q.Host != "node.example.com" || len(q.Addrs) != 2 {
		t.Fatalf("%+v", q)
	}
	if r = importWith(t, client, golden(t, "invites/rcdev1-bot-role.txt"), ""); codes.Code(r.Code) != codes.FailedPrecondition {
		t.Fatalf("a bot's: %v", r)
	}

	invite := golden(t, "invites/rcinv1.txt")
	for name, c := range map[string]struct {
		err  error
		want codes.Code
	}{
		"refused":          {&rayapi.Error{Code: "not_found"}, codes.NotFound},
		"an integration's": {&rayapi.Error{Code: "failed_precondition", InviteRole: "billing"}, codes.FailedPrecondition},
		"lost":             {rayapi.ErrAnswerLost, codes.Unavailable},
		"no answer":        {rayapi.ErrNoAnswer, codes.Unavailable},
		"other":            {errors.New("dial: refused"), codes.Unavailable},
	} {
		node.answers = []error{c.err}
		r = importWith(t, client, invite, "")
		if codes.Code(r.Code) != c.want || strings.Contains(r.Error, strings.Repeat("88", 32)) || strings.Contains(r.Error, "rcinv1:") {
			t.Errorf("%s: %v", name, r)
		}
	}
	// the key kept across those tries
	for _, id := range node.identity[1:] {
		if id != node.identity[0] {
			t.Fatalf("a new key: %+v", node.identity)
		}
	}
	expired := &fakeNode{}
	s, client := nodeServer(t, expired)
	s.now = func() time.Time { return time.Unix(1_900_000_000, 0) }
	if r = importWith(t, client, invite, ""); codes.Code(r.Code) != codes.FailedPrecondition || len(expired.invites) != 0 {
		t.Fatalf("expired: %v", r)
	}
}

// A row of a node with a DNS tunnel under dnsauth (the every-kind payload's dnstt, niko-dnsauth=v1): its config names
// the device key by its reference alone, and the core resolves that reference to the node's key, as it does the
// knock's; the core makes the tunnel's outbound of the config. nikod imports libcore's subpackages only, not the root
// package that sets the core's resolver for the app (box_dnstt.go): without NikoService's own the core refused the
// outbound with "dnsauth: no resolver for device_key_ref".
func TestNodeDNSTunnelDeviceKey(t *testing.T) {
	node := &fakeNode{payload: golden(t, "payloads/every-kind/payload.json")}
	s, client := nodeServer(t, node)
	ctx := context.Background()
	r := importWith(t, client, golden(t, "invites/rcdev1-user.txt"), "")
	if r.Code != 0 || r.GroupId == 0 {
		t.Fatalf("the import: %v", r)
	}
	rows, err := client.ListProfiles(ctx, &nikopb.ListProfilesRequest{GroupId: r.GroupId})
	if err != nil {
		t.Fatal(err)
	}
	var tunnel *nikopb.Profile
	for _, row := range rows.Profiles {
		if row.Name == "DNS tunnel" {
			tunnel = row
		}
	}
	if tunnel == nil {
		t.Fatalf("no DNS tunnel row: %v", rows.Profiles)
	}
	var config string
	s.start = func(_ context.Context, c string, _ *boxdd.SystemProxy, _ func() error) error {
		config = c
		return nil
	}
	if _, err = client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: tunnel.Id}); err != nil {
		t.Fatal(err)
	}
	ref := "raycontrol:" + spaceOf("local") + ":" + r.NodeId + ":" + strings.Repeat("33", 8)
	var auth map[string]any
	for _, out := range parseConfig(t, config).Outbounds {
		if out["type"] == "dnstt" {
			auth, _ = out["auth"].(map[string]any)
		}
	}
	if auth == nil || auth["device_key_ref"] != ref || strings.Contains(config, strings.Repeat("44", 32)) {
		t.Fatalf("the tunnel's dnsauth: %v\n%s", auth, config)
	}
	key, err := dnsttTransport.ResolveDeviceKey("", ref)
	if err != nil || hex.EncodeToString(key) != strings.Repeat("44", 32) {
		t.Fatalf("the core's key for dnsauth: %x %v", key, err)
	}
	// the core makes the outbound of it (a build with the tunnel: with_dnstt, as nikod's)
	coreMakes(t, config, "dnstt")
}

// spaceOf is a user's space of key references: the name of its directory in the daemon.
func spaceOf(id string) string { return filepath.Base(daemonHome("")(id)) }

// Two users of this computer whose node gave them one device (a node of one of them can give any node and device id):
// each user's config names a reference of that user's own space, and the core holds the key of the daemon's owner
// alone. The Connect of the one who does not own the daemon is refused and leaves no key; once the daemon is that
// user's, the key is that user's and the first one's is gone. Each user's store sees its own node alone.
func TestNodeDeviceOfTwoUsers(t *testing.T) {
	node := &fakeNode{payload: golden(t, "payloads/every-kind/payload.json")}
	s, client := nodeServer(t, node)
	root := t.TempDir()
	host := &userHost{home: daemonHome(root)}
	s.users = newUsers(root, host.home, verifiedCaller(host.Caller), nil)
	as := func(who string) context.Context {
		return metadata.AppendToOutgoingContext(context.Background(), "test-transport-user", who)
	}
	bundle := golden(t, "invites/rcdev1-user.txt")
	rows := map[string]int64{}
	for _, who := range []string{"1000", "1001"} {
		stream, err := client.Import(as(who), &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: bundle}})
		if err != nil {
			t.Fatal(err)
		}
		var last *nikopb.TaskProgress
		for p, err := stream.Recv(); err == nil; p, err = stream.Recv() {
			last = p
		}
		if last == nil || last.Code != 0 {
			t.Fatalf("%s's import: %v", who, last)
		}
		list, err := client.ListProfiles(as(who), &nikopb.ListProfilesRequest{GroupId: last.GroupId})
		if err != nil || len(list.Profiles) == 0 {
			t.Fatalf("%s's rows: %v %v", who, list, err)
		}
		rows[who] = list.Profiles[0].Id
		if nodes, err := client.ListNodes(as(who), &nikopb.Empty{}); err != nil || len(nodes.Nodes) != 1 {
			t.Fatalf("%s's nodes: %v %v", who, nodes, err)
		}
	}
	t.Cleanup(func() { knock.RetainDeviceKeys(nil) })
	knock.RetainDeviceKeys(nil)
	// the daemon's start as boxdd's: another user's than the owner's refused, the caller the owner from then on, and
	// the keys asked for as the core is built
	var owner atomic.Value
	owner.Store("")
	// the imports' works ask whose the daemon is
	s.background.Wait()
	s.daemonOwner = func() string { return owner.Load().(string) }
	pair := strings.Repeat("11", 16) + ":" + strings.Repeat("33", 8)
	ref := func(who string) string { return "raycontrol:" + spaceOf(who) + ":" + pair }
	configs := map[string]string{}
	s.start = func(ctx context.Context, config string, _ *boxdd.SystemProxy, _ func() error) error {
		md, _ := metadata.FromIncomingContext(ctx)
		who := md.Get("test-transport-user")[0]
		if now := owner.Load().(string); now != "" && now != who {
			return status.Error(codes.PermissionDenied, "the service is owned by another user")
		}
		owner.Store(who)
		configs[who] = config
		return s.ownerKey(ref(who))
	}
	held := func(who string) bool {
		key, err := knock.DeviceKey(ref(who))
		return err == nil && len(key) == 32
	}
	// the first to connect owns the daemon: its key, and no one else's
	if _, err := client.Connect(as("1000"), &nikopb.ConnectRequest{ProfileId: rows["1000"]}); err != nil || !held("1000") || held("1001") {
		t.Fatalf("1000's Connect: %v; keys %v %v", err, held("1000"), held("1001"))
	}
	// the other's Connect, its store open beside the owner's: refused, and nothing of it in the core
	if _, err := client.Connect(as("1001"), &nikopb.ConnectRequest{ProfileId: rows["1001"]}); code(err) != codes.PermissionDenied ||
		held("1001") || !held("1000") {
		t.Fatalf("1001's Connect: %v; keys %v %v", err, held("1000"), held("1001"))
	}
	// the owner again, then the daemon without an owner and the other's: the key is the new owner's alone
	if _, err := client.Connect(as("1000"), &nikopb.ConnectRequest{ProfileId: rows["1000"]}); err != nil || !held("1000") || held("1001") {
		t.Fatalf("1000's Connect again: %v; keys %v %v", err, held("1000"), held("1001"))
	}
	owner.Store("")
	if _, err := client.Connect(as("1001"), &nikopb.ConnectRequest{ProfileId: rows["1001"]}); err != nil || !held("1001") || held("1000") {
		t.Fatalf("1001's Connect of a daemon without an owner: %v; keys %v %v", err, held("1000"), held("1001"))
	}
	for _, who := range []string{"1000", "1001"} {
		if !strings.Contains(configs[who], `"`+ref(who)+`"`) {
			t.Fatalf("%s's config has no %s", who, ref(who))
		}
	}
	if spaceOf("1000") == spaceOf("1001") || strings.Contains(configs["1000"], spaceOf("1001")) ||
		strings.Contains(configs["1001"], spaceOf("1000")) {
		t.Fatal("one user's references in the other's config")
	}
	// no reference of no space: the app's form is no user's here
	if _, err := knock.DeviceKey("raycontrol:" + pair); err == nil {
		t.Fatal("a key under a reference of no space")
	}
}

// A node that answers busy (429, raysub.BusyError) is not a failed one: RESOURCE_EXHAUSTED with the wait named, the
// failures in a row as they were, the next update planned by the node's Retry-After (15 minutes of it at most) or by
// a minute doubling for each busy answer in a row to an hour, whichever is longer, and up to half of that again, never
// sooner. Any other outcome, a failure or a success, ends the row. The timed update comes at the planned time, not
// minAutoRetry later. An answer that broke off is a failure, tried again as one the node did not answer.
func TestNodeBusy(t *testing.T) {
	node := &fakeNode{payload: golden(t, "payloads/every-kind/payload.json")}
	s, client := nodeServer(t, node)
	ctx := context.Background()
	const now = 1_800_000_000
	update := func() (*nikopb.TaskProgress, *nikopb.Node) {
		t.Helper()
		stream, err := client.Refresh(ctx, &nikopb.RefreshRequest{NodeId: strings.Repeat("11", 16)})
		if err != nil {
			t.Fatal(err)
		}
		var last *nikopb.TaskProgress
		for p, err := stream.Recv(); err == nil; p, err = stream.Recv() {
			last = p
		}
		nodes, err := client.ListNodes(ctx, &nikopb.Empty{})
		if err != nil || len(nodes.Nodes) != 1 {
			t.Fatalf("%v %v", nodes, err)
		}
		return last, nodes.Nodes[0]
	}
	// busy answers in a row, each with the node's word: the wait before the spread, and the failures as they were
	busy := func(failed int32, steps ...[2]int64) {
		t.Helper()
		for i, step := range steps {
			told, want := time.Duration(step[0])*time.Second, step[1]
			node.fetchErr = &raysub.BusyError{RetryAfter: told}
			last, n := update()
			if codes.Code(last.Code) != codes.ResourceExhausted || !strings.HasPrefix(last.Error, "the node is busy") ||
				!strings.HasSuffix(last.Error, "in about "+about(want)) {
				t.Fatalf("busy answer %d, for %v: %v", i+1, told, last)
			}
			if n.Failed != failed || n.Refused || n.NextUpdate < now+want || n.NextUpdate >= now+want+want/2 || n.Error != last.Error {
				t.Fatalf("busy answer %d, for %v: next in %d s, want %d and up to half again; %v", i+1, told,
					n.NextUpdate-now, want, n)
			}
		}
	}

	// one failure in a row before the node is busy: an answer that broke off, tried again in 15 minutes ±10%
	node.fetchErr = raysub.ErrBroken
	r := importWith(t, client, golden(t, "invites/rcdev1-user.txt"), "")
	if codes.Code(r.Code) != codes.Unavailable || !strings.Contains(r.Error, "broke off") || strings.Contains(r.Error, "clock") {
		t.Fatalf("a broken answer: %v", r)
	}
	nodes, _ := client.ListNodes(ctx, &nikopb.Empty{})
	if n := nodes.Nodes[0]; n.Failed != 1 || n.NextUpdate < now+810 || n.NextUpdate >= now+990 {
		t.Fatalf("after a broken answer: %v", n)
	}

	// the node's pace (1…30 s): a minute, doubling while it keeps saying busy, an hour at most
	busy(1, [2]int64{7, 60}, [2]int64{30, 120}, [2]int64{1, 240}, [2]int64{7, 480}, [2]int64{7, 960}, [2]int64{7, 1920},
		[2]int64{7, 3600}, [2]int64{7, 3600}, [2]int64{7, 3600})
	// a failure ends the row (and counts as one); so does a success
	node.fetchErr = raysub.ErrNoAnswer
	if last, n := update(); codes.Code(last.Code) != codes.Unavailable || n.Failed != 2 {
		t.Fatalf("no answer: %v %v", last, n)
	}
	// the node's word where it is longer than the ladder's step, 15 minutes of it at most: a node that says a day
	// (what raysub passes at most), or what no clock holds, parks nothing
	busy(2, [2]int64{600, 600}, [2]int64{90, 120}, [2]int64{86400, 900}, [2]int64{7200, 900}, [2]int64{900, 960})
	node.fetchErr = nil
	if last, n := update(); last.Code != 0 || n.Failed != 0 || n.Error != "" || n.Profiles != 6 {
		t.Fatalf("served: %v %v", last, n)
	}
	busy(0, [2]int64{899, 899}, [2]int64{-1, 120}, [2]int64{9_000_000_000, 900})
	node.fetchErr = nil
	update()
	// wrapped by names-v1's warning: busy all the same
	node.fetchErr = fmt.Errorf("names: no address; %w", &raysub.BusyError{RetryAfter: 7 * time.Second})
	last, n := update()
	if codes.Code(last.Code) != codes.ResourceExhausted || n.Failed != 0 || n.NextUpdate < now+60 || n.NextUpdate >= now+90 {
		t.Fatalf("busy with a warning: %v %v", last, n)
	}

	// the timed update: none before the planned time, one at it, though the last timed one was a moment ago
	asked := func() int {
		node.mu.Lock()
		defer node.mu.Unlock()
		return len(node.requests)
	}
	wait := func(want int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); asked() < want; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d requests, want %d", asked(), want)
			}
		}
		u := s.users.opened()[0]
		for running := true; running; time.Sleep(5 * time.Millisecond) {
			running, _ = u.nodes.state(strings.Repeat("11", 16))
		}
	}
	before := asked()
	s.autoNodes(time.Unix(n.NextUpdate-1, 0))
	time.Sleep(50 * time.Millisecond)
	if asked() != before {
		t.Fatal("asked before the node's time")
	}
	s.autoNodes(time.Unix(n.NextUpdate, 0))
	wait(before + 1)
	// the second busy answer in a row, the timed update's: two minutes and up to three
	nodes, _ = client.ListNodes(ctx, &nikopb.Empty{})
	next := nodes.Nodes[0].NextUpdate
	if nodes.Nodes[0].Failed != 0 || next < now+120 || next >= now+180 {
		t.Fatalf("busy again: next in %d s, %v", next-now, nodes.Nodes[0])
	}
	s.autoNodes(time.Unix(next, 0))
	wait(before + 2)
	nodes, _ = client.ListNodes(ctx, &nikopb.Empty{})
	if next = nodes.Nodes[0].NextUpdate; next < now+240 || next >= now+360 {
		t.Fatalf("busy a third time: next in %d s", next-now)
	}

	// served: the row ends, and the next busy answer is the first again
	node.fetchErr = nil
	if last, n = update(); last.Code != 0 || n.Failed != 0 || n.Error != "" || n.Profiles != 6 {
		t.Fatalf("served: %v %v", last, n)
	}
	busy(0, [2]int64{7, 60})
}

// busyWait by itself: the ladder's steps and the node's word, whatever the count and the word are.
func TestBusyWait(t *testing.T) {
	for row, want := range []int64{60, 60, 120, 240, 480, 960, 1920, 3600, 3600} {
		if got := busyWait(7*time.Second, row); got != want {
			t.Fatalf("busy answer %d in a row: %d s, want %d", row, got, want)
		}
	}
	for _, row := range []int{-3, 1 << 30} {
		if got := busyWait(time.Duration(1<<63-1), row); got < 60 || got > 3600 {
			t.Fatalf("busy answer %d in a row: %d s", row, got)
		}
	}
	if busyWait(24*time.Hour, 1) != 900 || busyWait(15*time.Minute+time.Second, 1) != 900 || busyWait(899*time.Second, 1) != 899 {
		t.Fatal("the node's word: 15 minutes of it at most")
	}
}

// TestNodeProvenOnly: a subscription's attest (app-attest-v1) is kept in the node, for the config's automatic choice,
// and told to the window; the next one without it takes it away.
func TestNodeProvenOnly(t *testing.T) {
	payload := golden(t, "payloads/every-kind/payload.json")
	with := func(attest string) string { return strings.Replace(payload, "{", `{"attest":`+attest+`,`, 1) }
	node := &fakeNode{bundle: golden(t, "invites/rcdev1-user.txt"), role: "user",
		payload: with(`{"v":1,"mode":"consider","unattested":"deny","until":0}`)}
	s, client := nodeServer(t, node)
	r := importWith(t, client, golden(t, "invites/rcinv1-pin.txt"), "222222")
	if r.Code != 0 {
		t.Fatalf("the import: %v", r)
	}
	told := func() bool {
		nodes, err := client.ListNodes(context.Background(), &nikopb.Empty{})
		if err != nil || len(nodes.Nodes) != 1 {
			t.Fatalf("%v %v", nodes, err)
		}
		return nodes.Nodes[0].ProvenOnly
	}
	if kept := s.users.opened()[0].store.Nodes()[0].Node.Attest; !told() || kept == nil || kept.Mode != "consider" {
		t.Fatalf("told %v, kept %+v", told(), kept)
	}
	for _, next := range []string{with(`{"v":1,"mode":"strict","unattested":"allow"}`), payload} {
		node.payload = next
		stream, err := client.Refresh(context.Background(), &nikopb.RefreshRequest{NodeId: r.NodeId})
		for err == nil {
			_, err = stream.Recv()
		}
		if err != io.EOF {
			t.Fatal(err)
		}
		if told() {
			t.Fatal("still told")
		}
	}
	if s.users.opened()[0].store.Nodes()[0].Node.Attest != nil {
		t.Fatal("still kept")
	}
}
