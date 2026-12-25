package nikoservice

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"libcore/nikopb"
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
