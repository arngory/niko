package nikoservice

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"libcore/nikopb"
	"libcore/nikoray"
	"libcore/raysub"
)

func goldenLink(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("../../shared/golden/links/" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// serveLAN makes lan (nil: none) the node's next subscription's, beside every kind of a profile.
func (n *rulesNode) serveLAN(t *testing.T, lan map[string]any) {
	t.Helper()
	n.serve(t)
	n.fakeNode.mu.Lock()
	defer n.fakeNode.mu.Unlock()
	var payload map[string]json.RawMessage
	if err := json.Unmarshal([]byte(n.payload), &payload); err != nil {
		t.Fatal(err)
	}
	if lan != nil {
		payload["lan"], _ = json.Marshal(lan)
	}
	// the node's Yggdrasil row, the service lan.svc names
	var profiles []map[string]any
	if err := json.Unmarshal(payload["profiles"], &profiles); err != nil {
		t.Fatal(err)
	}
	link := strings.NewReplacer("aaaaaaaabbbbbbbbccccccccdddddddd", strings.Repeat("1", 32), "niko-svc=8", "niko-svc=18").
		Replace(strings.TrimSpace(goldenLink(t, "vless-ygg-names")))
	payload["profiles"], _ = json.Marshal(append(profiles, map[string]any{"svc": 18, "link": link}))
	next, _ := json.Marshal(payload)
	n.payload = string(next)
}

// asked is the choice each request of the subscription carried since the last call.
func (n *rulesNode) lanAsked() []string {
	n.fakeNode.mu.Lock()
	defer n.fakeNode.mu.Unlock()
	var asked []string
	for _, r := range n.requests {
		asked = append(asked, r.LAN)
	}
	n.requests = nil
	return asked
}

func lanOffered(devices ...map[string]any) map[string]any {
	lan := map[string]any{"v": 1, "svc": 18, "relay": 20, "label": "ams"}
	if len(devices) > 0 {
		lan["password"] = strings.Repeat("P", 43)
		lan["devices"] = devices
	}
	return lan
}

func lanDevice(id, name, addr string) map[string]any {
	return map[string]any{"id": strings.Repeat(id, 16), "name": name, "label": name, "addr": addr}
}

// lanIn is what a config has of a LAN: whom the mesh nodes let in, and the ports opened to them.
func lanIn(t *testing.T, config string) (sources []string, ports []any) {
	t.Helper()
	var c struct {
		Endpoints []struct {
			Tag            string   `json:"tag"`
			InboundSources []string `json:"inbound_sources"`
		} `json:"endpoints"`
		Route struct {
			Rules []map[string]any `json:"rules"`
		} `json:"route"`
	}
	if config == "" {
		return nil, nil
	}
	if err := json.Unmarshal([]byte(config), &c); err != nil {
		t.Fatal(err)
	}
	for _, e := range c.Endpoints {
		sources = append(sources, e.InboundSources...)
		for _, r := range c.Route.Rules {
			if slices.Contains(anyList(r["inbound"]), any(e.Tag)) && r["outbound"] == "direct" {
				ports = append(ports, anyList(r["port"])...)
			}
		}
	}
	return sources, ports
}

// lanNode is a node with a LAN of this computer and a phone, another of its profiles connected and this one shown.
type lanNode struct {
	*rulesNode
	s      *server
	f      *fakeBoxdd
	client nikopb.NikoServiceClient
	as     context.Context
	id     string
	self   map[string]any
	phone  map[string]any
}

func shownOnLAN(t *testing.T) *lanNode {
	t.Helper()
	n := &lanNode{rulesNode: newRulesNode(t), as: asUser("1000"), self: lanDevice("3", "computer", "201:3333::3"),
		phone: lanDevice("4", "phone", "201:4444::4")}
	n.base = golden(t, "payloads/every-kind/payload.json")
	n.serveLAN(t, lanOffered(n.self, n.phone))
	n.s, n.f, n.client = rulesServer(t, t.TempDir(), n.rulesNode)
	stream, err := n.client.Import(n.as, &nikopb.ImportRequest{
		Input: &nikopb.ImportInput{Text: golden(t, "invites/rcinv1-pin.txt")}, Pin: "222222"})
	imported := lastOf(t, stream, err)
	n.id = imported.NodeId
	profiles, err := n.client.ListProfiles(n.as, &nikopb.ListProfilesRequest{GroupId: imported.GroupId})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = n.client.Connect(n.as, &nikopb.ConnectRequest{ProfileId: profiles.Profiles[0].Id}); err != nil {
		t.Fatal(err)
	}
	n.show(t, true)
	rulesBy(t, "the phone let in", func() bool { return n.letIn(t) == "201:4444::4/128" })
	n.settled()
	n.lanAsked()
	return n
}

func (n *lanNode) show(t *testing.T, on bool) {
	t.Helper()
	if _, err := n.client.ShowOnNodeLan(n.as, &nikopb.NodeLanRequest{NodeId: n.id, Show: on}); err != nil {
		t.Fatal(err)
	}
}

func (n *lanNode) letIn(t *testing.T) string {
	sources, _ := lanIn(t, n.f.runs())
	return strings.Join(sources, " ")
}

// settled waits for the works no call waits for.
func (n *lanNode) settled() { n.s.background.Wait() }

func (n *lanNode) row(t *testing.T) *nikopb.Node {
	t.Helper()
	list, err := n.client.ListNodes(n.as, &nikopb.Empty{})
	if err != nil || len(list.Nodes) != 1 {
		t.Fatal(list, err)
	}
	return list.Nodes[0]
}

func (n *lanNode) user(t *testing.T) *user {
	t.Helper()
	for _, u := range n.s.users.opened() {
		if _, err := u.store.Node(n.id); err == nil {
			return u
		}
	}
	t.Fatal("no user with the node")
	return nil
}

// Hidden while the daemon refuses a start: the window is told the core keeps the phone, the start is made again later,
// and at once for the user's next choice.
func TestNodeLanRefusedStart(t *testing.T) {
	n := shownOnLAN(t)
	n.f.set(status.Error(codes.FailedPrecondition, "not now"), nil)
	n.show(t, false)
	n.settled()
	if n.letIn(t) == "" || !n.row(t).Lan.RestartNeeded {
		t.Fatal("not told that the core still lets the phone in")
	}
	n.f.set(nil, nil)
	n.s.autoLAN()
	if n.letIn(t) == "" {
		t.Fatal("tried again within the minute")
	}
	at := n.s.now().Add(61 * time.Second)
	n.s.now = func() time.Time { return at }
	n.s.autoLAN()
	if n.letIn(t) != "" || n.row(t).Lan.RestartNeeded {
		t.Fatalf("after a minute: %q", n.letIn(t))
	}
}

// The flag of a change that waits is over with the change: the next one does not begin with it.
func TestNodeLanWaitsNoMore(t *testing.T) {
	n := shownOnLAN(t)
	u := n.user(t)
	n.f.set(status.Error(codes.FailedPrecondition, "not now"), nil)
	n.show(t, false)
	n.settled()
	if !u.lanWaits() {
		t.Fatal("does not wait")
	}
	n.f.set(nil, nil)
	profiles, err := n.client.ListProfiles(n.as, &nikopb.ListProfilesRequest{GroupId: n.row(t).GroupId})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = n.client.Connect(n.as, &nikopb.ConnectRequest{ProfileId: profiles.Profiles[0].Id}); err != nil {
		t.Fatal(err)
	}
	if u.lanWaits() || n.letIn(t) != "" {
		t.Fatal("still waits after a Connect")
	}
}

// Hidden while an update of the node runs, which then ends well or not: the node hears it at once after.
func TestNodeLanDuringUpdate(t *testing.T) {
	for _, fails := range []bool{false, true} {
		n := shownOnLAN(t)
		held, going := make(chan struct{}), make(chan struct{}, 1)
		fetch, first := n.s.fetch, true
		var mu sync.Mutex
		n.s.fetch = func(ctx context.Context, request raysub.Request) (*raysub.Result, error) {
			mu.Lock()
			wait := first
			first = false
			mu.Unlock()
			if wait {
				going <- struct{}{}
				<-held
				if fails {
					return nil, raysub.ErrNoAnswer
				}
			}
			return fetch(ctx, request)
		}
		n.s.background.Go(func() { n.s.nodeTask(n.user(t), "node-test", n.id, nil) })
		<-going
		n.show(t, false)
		rulesBy(t, "the core without the phone", func() bool { return n.letIn(t) == "" })
		if slices.Contains(n.lanAsked(), "off") {
			t.Fatal("asked beside the update")
		}
		close(held)
		rulesBy(t, "the node hears it", func() bool { return slices.Contains(n.lanAsked(), "off") })
		n.settled()
	}
}

// Chosen while another user's core runs: due as soon as it stops.
func TestNodeLanOfAnotherUsersCore(t *testing.T) {
	n := shownOnLAN(t)
	n.f.mu.Lock()
	n.f.owner = "1001"
	n.f.mu.Unlock()
	core := &fakeCore{}
	core.set("live")
	n.s.coreState = core.state
	u := n.user(t)
	if _, err := u.store.UpdateNode(n.id, func(node *nikoray.Node) bool { node.RefreshAt = n.s.now().Unix() + 7000; return true }); err != nil {
		t.Fatal(err)
	}
	n.show(t, false)
	node, err := u.store.Node(n.id)
	if err != nil || node.LANShow == nil || *node.LANShow {
		t.Fatal(node, err)
	}
	n.settled()
	if node, _ = u.store.Node(n.id); len(n.lanAsked()) != 0 || node.RefreshAt > n.s.now().Unix() {
		t.Fatalf("waits for the old plan: %d", node.RefreshAt-n.s.now().Unix())
	}
	n.s.autoNodes(n.s.now())
	if len(n.lanAsked()) != 0 {
		t.Fatal("asked while another user's core runs")
	}
	core.set("closed")
	n.s.autoNodes(n.s.now())
	rulesBy(t, "the node hears it once that core stopped", func() bool { return slices.Contains(n.lanAsked(), "off") })
}

// A rotation of this computer's own key with the same list: the core takes the new one.
func TestNodeLanOwnKey(t *testing.T) {
	n := shownOnLAN(t)
	starts := func() int {
		n.f.mu.Lock()
		defer n.f.mu.Unlock()
		return n.f.starts
	}
	before := starts()
	u := n.user(t)
	node, err := u.store.Node(n.id)
	if err != nil {
		t.Fatal(err)
	}
	row, ok := yggdrasilRow(u.store, node.LANRow(func(id int64) bool { _, ok := yggdrasilRow(u.store, id); return ok }))
	if !ok {
		t.Fatal("no row")
	}
	n.fakeNode.mu.Lock()
	key := meshOf(row).YggKey
	other := strings.Repeat("7", len(key))
	was := n.payload
	n.payload = strings.ReplaceAll(n.payload, key, other)
	same := n.payload == was
	n.fakeNode.mu.Unlock()
	if same {
		t.Skip("the link has its key in another form")
	}
	n.s.nodeTask(u, "node-test", n.id, nil)
	rulesBy(t, "the core with the new key", func() bool { return starts() > before && strings.Contains(n.f.runs(), other) })
}

// The user's devices on a node: offered, this computer shown, listed by the node; the running core takes them with
// another profile connected, follows the list and the ports opened, and drops them at once when the user hides.
func TestNodeLan(t *testing.T) {
	root, node := t.TempDir(), newRulesNode(t)
	node.base = golden(t, "payloads/every-kind/payload.json")
	node.serveLAN(t, lanOffered())
	s, f, client := rulesServer(t, root, node)
	alice := asUser("1000")
	stream, err := client.Import(alice, &nikopb.ImportRequest{
		Input: &nikopb.ImportInput{Text: golden(t, "invites/rcinv1-pin.txt")}, Pin: "222222"})
	imported := lastOf(t, stream, err)
	id := imported.NodeId
	lan := func() *nikopb.NodeLan {
		t.Helper()
		list, err := client.ListNodes(alice, &nikopb.Empty{})
		if err != nil || len(list.Nodes) != 1 {
			t.Fatal(list, err)
		}
		return list.Nodes[0].Lan
	}
	if l := lan(); l == nil || !l.Offered || l.Show || l.Listed || !l.Ready || l.RelayMbps != 20 {
		t.Fatalf("offered: %v", l)
	}
	if asked := node.lanAsked(); !slices.Equal(asked, []string{""}) {
		t.Fatalf("a choice the user never made: %q", asked)
	}
	profiles, err := client.ListProfiles(alice, &nikopb.ListProfilesRequest{GroupId: imported.GroupId})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: profiles.Profiles[0].Id}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.runs(), `"yggdrasil"`) {
		t.Fatal("a mesh node with no LAN")
	}
	starts := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.starts
	}
	runs := func(sources ...string) func() bool {
		return func() bool { got, _ := lanIn(t, f.runs()); return f.runs() != "" && slices.Equal(got, sources) }
	}
	show := func(on bool) {
		t.Helper()
		if _, err := client.ShowOnNodeLan(alice, &nikopb.NodeLanRequest{NodeId: id, Show: on}); err != nil {
			t.Fatal(err)
		}
	}

	// shown: the node is asked at once, lists this computer and the phone, and the core is started again with them
	self, phone := lanDevice("3", "computer", "201:3333::3"), lanDevice("4", "phone", "201:4444::4")
	node.serveLAN(t, lanOffered(self, phone))
	show(true)
	rulesBy(t, "the core with the phone", runs("201:4444::4/128"))
	if asked := node.lanAsked(); !slices.Equal(asked, []string{"on"}) {
		t.Fatalf("asked: %q", asked)
	}
	l := lan()
	if !l.Show || !l.Listed || len(l.Devices) != 1 || l.Devices[0].Host != "phone.ams.niko.internal" ||
		l.Devices[0].Address != "201:4444::4" || l.Devices[0].Name != "phone" {
		t.Fatalf("listed: %v", l)
	}
	if kept, err := client.ListNodes(alice, &nikopb.Empty{}); err != nil ||
		kept.Nodes[0].NextUpdate > s.now().Unix()+6*3600 {
		t.Fatalf("the next update: %v %v", kept, err)
	}

	// a port opened is taken by the running core, one that is none refused
	set := func(ports string) error {
		_, err := client.UpdateSettings(alice, &nikopb.SettingsUpdate{Settings: &nikopb.Settings{LanInboundPorts: ports},
			Fields: []string{"lan_inbound_ports"}})
		return err
	}
	if err = set("22, ssh"); code(err) != codes.InvalidArgument {
		t.Fatal(err)
	}
	if err = set("22"); err != nil {
		t.Fatal(err)
	}
	rulesBy(t, "the port opened", func() bool { _, ports := lanIn(t, f.runs()); return slices.Equal(ports, []any{22.0}) })
	if err = set(""); err != nil {
		t.Fatal(err)
	}
	rulesBy(t, "the port closed", func() bool { _, ports := lanIn(t, f.runs()); return f.runs() != "" && len(ports) == 0 })

	// the same list again starts nothing; a device that came does, one revoked too
	refresh := func() {
		t.Helper()
		stream, err := client.Refresh(alice, &nikopb.RefreshRequest{NodeId: id})
		lastOf(t, stream, err)
	}
	before := starts()
	node.serveLAN(t, lanOffered(self, phone))
	refresh()
	s.autoLAN()
	time.Sleep(30 * time.Millisecond)
	if starts() != before {
		t.Fatal("started again for the same list")
	}
	node.serveLAN(t, lanOffered(self, phone, lanDevice("5", "nas", "202:5555::5")))
	refresh()
	rulesBy(t, "the core with the NAS", runs("201:4444::4/128", "202:5555::5/128"))
	node.serveLAN(t, lanOffered(self, lanDevice("5", "nas", "202:5555::5")))
	refresh()
	rulesBy(t, "the core without the phone", runs("202:5555::5/128"))

	// hidden: dropped though the node does not answer, and the node hears it with the next request
	node.lanAsked()
	node.fakeNode.mu.Lock()
	node.fetchErr = raysub.ErrNoAnswer
	node.fakeNode.mu.Unlock()
	show(false)
	rulesBy(t, "the core without a LAN", runs())
	rulesBy(t, "the node asked", func() bool { return slices.Contains(node.lanAsked(), "off") })
	if l = lan(); l.Show || l.Listed || len(l.Devices) != 0 {
		t.Fatalf("hidden: %v", l)
	}
	if _, err = client.ShowOnNodeLan(alice, &nikopb.NodeLanRequest{NodeId: strings.Repeat("9", 32), Show: true}); code(err) != codes.NotFound {
		t.Fatal(err)
	}
}
