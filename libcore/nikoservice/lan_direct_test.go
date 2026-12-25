package nikoservice

import (
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/sagernet/sing-box/option"

	"libcore/nikonet"
	"libcore/nikopb"
)

// fakeMesh is a mesh node of the running core: where it looks for the user's devices, by its tag.
type fakeMesh struct {
	mu    sync.Mutex
	looks map[string]string
	calls int
	err   error
}

type meshTag struct {
	*fakeMesh
	tag string
}

func (m meshTag) SetMulticast(entries []option.YggdrasilMulticastOptions) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	if m.err != nil {
		return m.err
	}
	delete(m.looks, m.tag)
	for _, e := range entries {
		if !e.Beacon || !e.Listen {
			return errors.New("half an entry")
		}
		m.looks[m.tag] = e.Interface + " " + e.Password[:1]
	}
	return nil
}

func (m *fakeMesh) now() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var all []string
	for _, look := range m.looks {
		all = append(all, look)
	}
	return strings.Join(all, ",")
}

// In a trusted network the running core is told where to look, with the password of the moment, and nowhere once the
// network, the trust or the setting is gone; the core is started again for none of it.
func TestHomeNetworkLink(t *testing.T) {
	n := shownOnLAN(t)
	mesh := &fakeMesh{looks: map[string]string{}}
	var mu sync.Mutex
	home := nikonet.Network{Interface: "Ethernet (2)", Gateway: netip.MustParseAddr("192.168.1.1"), Key: "g1:home"}
	at := home
	enter := func(to nikonet.Network) {
		mu.Lock()
		at = to
		mu.Unlock()
		n.s.networkChanged()
	}
	n.s.homeNow = func() nikonet.Network {
		mu.Lock()
		defer mu.Unlock()
		return at
	}
	n.s.meshOf = func(tag string) localPeers { return meshTag{mesh, tag} }
	get := func() *nikopb.HomeNetworks {
		t.Helper()
		got, err := n.client.GetHomeNetworks(n.as, &nikopb.Empty{})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	set := func(on bool) {
		t.Helper()
		if _, err := n.client.UpdateSettings(n.as, &nikopb.SettingsUpdate{Settings: &nikopb.Settings{LanDirect: on},
			Fields: []string{"lan_direct"}}); err != nil {
			t.Fatal(err)
		}
		n.settled()
	}
	starts := n.f.starts
	is := func(what, want string) {
		t.Helper()
		if got := mesh.now(); got != want {
			t.Fatalf("%s: %q, not %q", what, got, want)
		}
		if active := get().Active; active != (want != "") {
			t.Fatalf("%s: active %v", what, active)
		}
	}
	const there = `^Ethernet \(2\)$ `

	set(true)
	is("a network nobody trusts", "")
	if got := get(); got.Interface != home.Interface || got.Router != "192.168.1.1" || got.Key != home.Key || len(got.Networks) != 0 {
		t.Fatal(got)
	}
	if _, err := n.client.TrustHomeNetwork(n.as, &nikopb.HomeNetwork{Key: "g1:other", Name: "x"}); code(err) != codes.FailedPrecondition {
		t.Fatal(err)
	}
	if _, err := n.client.TrustHomeNetwork(n.as, &nikopb.HomeNetwork{Key: home.Key, Name: "Home"}); err != nil {
		t.Fatal(err)
	}
	n.settled()
	is("trusted", there+"P")
	set(false)
	is("switched off", "")
	set(true)
	is("switched on", there+"P")

	// elsewhere, then nowhere, then home again by another interface
	enter(nikonet.Network{Interface: "Ethernet (2)", Gateway: netip.MustParseAddr("192.168.1.1"), Key: "g1:cafe"})
	is("another network with the same address", "")
	enter(home)
	is("back", there+"P")
	enter(nikonet.Network{})
	is("no network", "")
	enter(nikonet.Network{Interface: "wlan0", Gateway: home.Gateway, Key: home.Key})
	is("home by another interface", "^wlan0$ P")
	enter(home)

	// gone at once at the first sign, while a Connect holds the core, and on again once the network has settled the same
	connecting.Lock()
	mu.Lock()
	at = nikonet.Network{Interface: home.Interface, Gateway: home.Gateway}
	mu.Unlock()
	n.s.giveUpLink()
	is("left while a connect is on its way", "")
	n.s.autoLink(n.user(t))
	connecting.Unlock()
	enter(home)
	is("the same network after a break", there+"P")
	n.s.giveUpLink()
	is("a change that leaves the network the same", there+"P")

	// the node's next password from its moment on, by the clock alone
	from := n.s.now().Unix() + 3600
	lan := lanOffered(n.self, n.phone)
	lan["next"] = map[string]any{"password": strings.Repeat("Q", 43), "from": from}
	n.serveLAN(t, lan)
	stream, err := n.client.Refresh(n.as, &nikopb.RefreshRequest{NodeId: n.id})
	lastOf(t, stream, err)
	n.settled()
	is("before its moment", there+"P")
	later := time.Unix(from+60, 0)
	n.s.now = func() time.Time { return later }
	n.s.linkDevices(n.user(t))
	is("from its moment", there+"Q")

	// a core that refuses it is told of, and no link is claimed
	mesh.mu.Lock()
	mesh.err = errors.New("no group here")
	mesh.looks = map[string]string{}
	mesh.mu.Unlock()
	n.s.linkDevices(n.user(t))
	is("refused by the core", "")
	mesh.mu.Lock()
	mesh.err = nil
	mesh.mu.Unlock()

	if _, err = n.client.ForgetHomeNetwork(n.as, &nikopb.HomeNetworkKey{Key: "g1:none"}); code(err) != codes.NotFound {
		t.Fatal(err)
	}
	if got, err := n.client.ForgetHomeNetwork(n.as, &nikopb.HomeNetworkKey{Key: home.Key}); err != nil || len(got.Networks) != 0 {
		t.Fatal(got, err)
	}
	n.settled()
	is("forgotten", "")
	n.f.mu.Lock()
	defer n.f.mu.Unlock()
	if n.f.starts != starts {
		t.Fatalf("the core was started again %d times", n.f.starts-starts)
	}
	if strings.Contains(n.f.running, "multicast") || strings.Contains(n.f.running, strings.Repeat("P", 43)) {
		t.Fatal("the password is in the config")
	}
}
