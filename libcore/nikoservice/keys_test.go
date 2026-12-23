package nikoservice

import (
	"context"
	"encoding/hex"
	"strings"
	"sync/atomic"
	"testing"

	"libcore/nikopb"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/experimental/boxdd"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/protocol/knock"
	dnsttTransport "github.com/sagernet/sing-box/transport/dnstt"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// guarded is a daemon's context whose cores take the keys of s's owner alone, as newServer makes the daemon's.
func guarded(t *testing.T, s *server) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(include.Context(context.Background()))
	t.Cleanup(cancel)
	if !s.guardKeys(ctx) {
		t.Fatal("no registry of outbounds in the core's context")
	}
	t.Cleanup(func() {
		keeper.CompareAndSwap(s, nil)
		knock.RetainDeviceKeys(nil)
	})
	knock.RetainDeviceKeys(nil)
	return ctx
}

// makeCore makes a core of a config in ctx as the daemon's start does before it starts it (box.New): its outbounds
// made, nothing dialled.
func makeCore(ctx context.Context, config string) error {
	var options option.Options
	if err := options.UnmarshalJSONContext(ctx, []byte(config)); err != nil {
		return err
	}
	instance, err := box.New(box.Options{Context: ctx, Options: options})
	if err != nil {
		return err
	}
	return instance.Close()
}

// nodeConfigs are the configs Connect builds for the rows of the node of the every-kind payload, imported by the
// test's user ("local"): one whose core is made with a knock, and the DNS tunnel's under dnsauth ("" in a build
// without it); the node's reference in that user's space and its key.
func nodeConfigs(t *testing.T, s *server, client nikopb.NikoServiceClient, ctx context.Context) (withKnock, tunnel, ref, key string) {
	t.Helper()
	r := importWith(t, client, golden(t, "invites/rcdev1-user.txt"), "")
	if r.Code != 0 || r.GroupId == 0 {
		t.Fatalf("the import: %v", r)
	}
	rows, err := client.ListProfiles(context.Background(), &nikopb.ListProfilesRequest{GroupId: r.GroupId})
	if err != nil {
		t.Fatal(err)
	}
	ref = "raycontrol:" + spaceOf("local") + ":" + r.NodeId + ":" + strings.Repeat("33", 8)
	key = strings.Repeat("44", 32)
	var config string
	start := s.start
	defer func() { s.start = start }()
	s.start = func(_ context.Context, c string, _ *boxdd.SystemProxy, _ func() error) error {
		config = c
		return nil
	}
	for _, row := range rows.Profiles {
		if _, err = client.Connect(context.Background(), &nikopb.ConnectRequest{ProfileId: row.Id}); err != nil {
			t.Fatalf("%s: %v", row.Name, err)
		}
		if strings.Contains(config, key) {
			t.Fatalf("%s: the key in the config", row.Name)
		}
		if !strings.Contains(config, `"`+ref+`"`) || makeCore(ctx, config) != nil {
			continue
		}
		knocks := false
		for _, out := range parseConfig(t, config).Outbounds {
			knocks = knocks || out["type"] == "knock"
		}
		if row.Name == "DNS tunnel" {
			tunnel = config
		} else if knocks && withKnock == "" {
			withKnock = config
		}
	}
	if withKnock == "" {
		t.Skip("no row of the node whose core this build makes with a knock")
	}
	return withKnock, tunnel, ref, key
}

// The knock of a core of the daemon's takes the key of the daemon's owner alone, asked for as the core is built. The
// owner's own config: made, though no key was in the core before (a first start makes its caller the owner, and the
// keys come then). Another user's config as the owner's raw one, naming that user's reference, with that user's key
// still in the core (as a refused Connect left it before): refused, and the key is gone. The same without an owner,
// and for the app's reference of no space, which only a restored owner's config may name.
func TestKnockKeyOfTheOwnerAlone(t *testing.T) {
	node := &fakeNode{payload: golden(t, "payloads/every-kind/payload.json")}
	s, client := nodeServer(t, node)
	var owner atomic.Value
	owner.Store("local")
	s.daemonOwner = func() string { return owner.Load().(string) }
	ctx := guarded(t, s)
	config, _, ref, key := nodeConfigs(t, s, client, ctx)
	held := func(ref string) bool {
		got, err := knock.DeviceKey(ref)
		return err == nil && hex.EncodeToString(got) == key
	}

	knock.RetainDeviceKeys(nil)
	if err := makeCore(ctx, config); err != nil || !held(ref) {
		t.Fatalf("the owner's own config: %v, the key held %v", err, held(ref))
	}
	// a first start: the daemon without an owner takes the caller for one, then builds the core
	owner.Store("")
	knock.RetainDeviceKeys(nil)
	s.start = func(_ context.Context, config string, _ *boxdd.SystemProxy, _ func() error) error {
		owner.Store("local")
		return makeCore(ctx, config)
	}
	rows, _ := client.ListProfiles(context.Background(), &nikopb.ListProfilesRequest{})
	connected := false
	for _, row := range rows.Profiles {
		if _, err := client.Connect(context.Background(), &nikopb.ConnectRequest{ProfileId: row.Id}); err == nil && held(ref) {
			connected = true
			break
		}
	}
	if !connected {
		t.Fatal("no row of the node connects at the daemon's first start")
	}

	for name, who := range map[string]string{"another user owns the daemon": "1000", "no one owns the daemon": ""} {
		owner.Store(who)
		knock.SetDeviceKey(ref, key)
		err := makeCore(ctx, config)
		if err == nil || !strings.Contains(err.Error(), "not a key of the service's owner") || held(ref) {
			t.Fatalf("%s: %v, the key held %v", name, err, held(ref))
		}
		if strings.Contains(err.Error(), key) {
			t.Fatalf("%s: the key in the error", name)
		}
	}
	// the app's reference, of no space: no user's here, but a restored owner's until its next Connect
	owner.Store("local")
	app := strings.ReplaceAll(ref, spaceOf("local")+":", "")
	old := strings.ReplaceAll(config, ref, app)
	if err := makeCore(ctx, old); err == nil || held(app) {
		t.Fatalf("a reference of no space: %v, the key held %v", err, held(app))
	}
	u := s.users.opened()[0]
	keysMu.Lock()
	s.restored = u
	keysMu.Unlock()
	if err := makeCore(ctx, old); err != nil || !held(app) || !held(ref) {
		t.Fatalf("a restored owner's reference of no space: %v", err)
	}
	s.dropRestoredRefs(u)
	if err := makeCore(ctx, old); err == nil || held(app) || !held(ref) {
		t.Fatalf("a reference of no space after the owner's Connect: %v", err)
	}
	// a key given in the config itself is the config's own: no reference, nothing asked
	owner.Store("1000")
	own := strings.ReplaceAll(config, `"device_key_ref":"`+ref+`"`, `"device_key":"`+key+`"`)
	if own == config {
		own = strings.ReplaceAll(config, `"device_key_ref": "`+ref+`"`, `"device_key": "`+key+`"`)
	}
	if err := makeCore(ctx, own); own == config || err != nil {
		t.Fatalf("a key in the config itself: %v", err)
	}
}

// dnsauth of a DNS tunnel takes its key through NikoService's resolver: the owner's reference to the owner's key,
// another user's refused though its key is in the core, which it leaves then; an owner there was before leaves none.
func TestDNSAuthKeyOfTheOwnerAlone(t *testing.T) {
	node := &fakeNode{payload: golden(t, "payloads/every-kind/payload.json")}
	s, client := nodeServer(t, node)
	var owner atomic.Value
	owner.Store("local")
	s.daemonOwner = func() string { return owner.Load().(string) }
	ctx := guarded(t, s)
	_, tunnel, ref, key := nodeConfigs(t, s, client, ctx)
	others := "raycontrol:" + spaceOf("1000") + strings.TrimPrefix(ref, "raycontrol:"+spaceOf("local"))

	knock.RetainDeviceKeys(nil)
	if got, err := dnsttTransport.ResolveDeviceKey("", ref); err != nil || hex.EncodeToString(got) != key {
		t.Fatalf("the owner's key: %x %v", got, err)
	}
	knock.SetDeviceKey(others, key)
	if _, err := dnsttTransport.ResolveDeviceKey("", others); err == nil || !strings.Contains(err.Error(), "not a key of the service's owner") {
		t.Fatalf("another user's reference: %v", err)
	}
	if _, err := knock.DeviceKey(others); err == nil {
		t.Fatal("another user's key stayed in the core")
	}
	for _, other := range []string{"raycontrol:" + strings.TrimPrefix(ref, "raycontrol:"+spaceOf("local")+":"), "raycontrol:", "elsewhere:" + ref, ""} {
		knock.SetDeviceKey(other, key)
		if _, err := dnsttTransport.ResolveDeviceKey("", other); err == nil {
			t.Fatalf("%q: resolved", other)
		}
	}
	// the daemon is another user's now: the first owner's key is not the core's any more
	owner.Store("1000")
	if _, err := dnsttTransport.ResolveDeviceKey("", ref); err == nil {
		t.Fatal("the key of an owner there was before")
	}
	if _, err := knock.DeviceKey(ref); err == nil {
		t.Fatal("the key of an owner there was before stayed in the core")
	}
	if tunnel != "" {
		if err := makeCore(ctx, tunnel); err == nil || !strings.Contains(err.Error(), "not a key of the service's owner") {
			t.Fatalf("the tunnel's core for another owner: %v", err)
		}
		owner.Store("local")
		if err := makeCore(ctx, tunnel); err != nil {
			t.Fatalf("the tunnel's core for the owner: %v", err)
		}
	}
}

// Connect of a user who does not own the daemon hands the core nothing, whatever the daemon's start answers, and
// takes nothing of the owner's away. The lookups go by the daemon's NikoService while it serves, and by none after.
func TestConnectOfAnotherUserHandsNoKey(t *testing.T) {
	node := &fakeNode{payload: golden(t, "payloads/every-kind/payload.json")}
	s, client := nodeServer(t, node)
	var owner atomic.Value
	owner.Store("local")
	s.daemonOwner = func() string { return owner.Load().(string) }
	knock.RetainDeviceKeys(nil)
	t.Cleanup(func() { knock.RetainDeviceKeys(nil) })
	r := importWith(t, client, golden(t, "invites/rcdev1-user.txt"), "")
	rows, err := client.ListProfiles(context.Background(), &nikopb.ListProfilesRequest{GroupId: r.GroupId})
	if err != nil || len(rows.Profiles) == 0 {
		t.Fatalf("%v %v", rows, err)
	}
	ref := "raycontrol:" + spaceOf("local") + ":" + r.NodeId + ":" + strings.Repeat("33", 8)
	started := 0
	refused := status.Error(codes.PermissionDenied, "the service is owned by another user")
	for _, start := range []error{refused, nil} {
		name := "started all the same"
		if start != nil {
			name = "refused"
		}
		owner.Store("1000")
		s.start = func(context.Context, string, *boxdd.SystemProxy, func() error) error {
			started++
			return start
		}
		_, err = client.Connect(context.Background(), &nikopb.ConnectRequest{ProfileId: rows.Profiles[0].Id})
		if (err == nil) != (start == nil) || (start != nil && code(err) != codes.PermissionDenied) {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err = knock.DeviceKey(ref); err == nil {
			t.Fatalf("%s: a key of a user who does not own the daemon", name)
		}
	}
	if started != 2 {
		t.Fatalf("the daemon's start asked %d times", started)
	}
	owner.Store("local")
	s.start = func(context.Context, string, *boxdd.SystemProxy, func() error) error { return nil }
	if _, err = client.Connect(context.Background(), &nikopb.ConnectRequest{ProfileId: rows.Profiles[0].Id}); err != nil {
		t.Fatal(err)
	}
	if _, err = knock.DeviceKey(ref); err != nil {
		t.Fatalf("the owner's key: %v", err)
	}

	// the keeper: the daemon's server while its context lasts
	done := make(chan struct{})
	daemon := &server{users: localUsers(t.TempDir(), done)}
	before := keeper.Swap(daemon)
	t.Cleanup(func() { keeper.Store(before) })
	if keeping() != daemon {
		t.Fatal("the daemon's server does not keep the keys")
	}
	close(done)
	if keeping() != nil {
		t.Fatal("a stopped daemon's server keeps the keys")
	}
}
