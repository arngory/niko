package nikoservice

import (
	"context"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/service"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"libcore/nikonet"
	"libcore/nikopb"
	"libcore/nikostore"
)

// The direct link of the user's devices in a home network they trust (raycontrol docs/spec/lan-v1.md §3; the phone's
// RayLanDirect): the mesh nodes the LANs run on find each other there by multicast with the password the node gives the
// user's devices alone. The config says nothing of it: the running core is told (the fork's SetMulticast of a Yggdrasil
// endpoint), so another network, another password or the user's switch starts nothing again, and the password is
// neither in the config nor in the daemon's record of it.
//
// A network is known by its router's address and hardware address (nikonet). Its own words alone: whoever makes a network
// with both the same hears this computer announce itself there, and links with it no more than any stranger without the
// password.

// localPeers is a Yggdrasil endpoint of the core.
type localPeers interface {
	SetMulticast(entries []option.YggdrasilMulticastOptions) error
}

// homeLink is the server's part: the network the computer is in, watched from the first time it matters, and what the
// running core was told last.
type homeLink struct {
	once    sync.Once
	watcher *nikonet.Watcher

	mu   sync.Mutex
	seen nikonet.Network

	// telling orders what the core is told: whoever holds it looks at the network and the user's choice anew, so the
	// last one to tell has the last word of them. Never waits for a Connect.
	telling sync.Mutex
	// told is under mu, and changed under telling as well: whose core looks for the devices now, in what network, with
	// what mesh nodes; no user: none
	told   toldLink
	failed string
}

type toldLink struct {
	user   *user
	home   nikonet.Network
	meshes []localPeers
}

// homeNetwork is the network the computer is in now.
func (s *server) homeNetwork() nikonet.Network {
	if s.homeNow != nil {
		return s.homeNow()
	}
	s.home.once.Do(func() {
		watcher, err := nikonet.Watch(s.giveUpLink, s.networkChanged)
		if err != nil {
			if s.logAlone != nil {
				s.logAlone(log.LevelWarn, "the home network: "+err.Error())
			}
			return
		}
		s.home.watcher = watcher
		go func() {
			<-s.users.done
			watcher.Close()
		}()
	})
	if s.home.watcher == nil {
		return nikonet.Network{}
	}
	return s.home.watcher.Now()
}

// A router's hardware address is known once something was sent to it: a network just entered is looked at again.
const (
	homeLooks    = 5
	homeLookNext = 2 * time.Second
)

func (s *server) networkChanged() {
	for range homeLooks {
		n := s.homeNetwork()
		s.home.mu.Lock()
		changed := n != s.home.seen
		s.home.seen = n
		s.home.mu.Unlock()
		if changed {
			for _, u := range s.users.opened() {
				s.linkDevices(u)
				u.feed.publish(&nikopb.Change{Kind: nikopb.Change_SETTINGS})
			}
		}
		if n.Key != "" || !n.Gateway.IsValid() {
			return
		}
		select {
		case <-s.users.done:
			return
		case <-time.After(homeLookNext):
		}
	}
}

// giveUpLink turns the link off at once where it does not hold any more: another network, or none; the trust or the
// setting gone. It waits for no Connect. What turns it on again is linkDevices, once the network has settled.
func (s *server) giveUpLink() {
	s.home.mu.Lock()
	idle := s.home.told.user == nil
	s.home.mu.Unlock()
	if idle {
		return
	}
	s.home.telling.Lock()
	defer s.home.telling.Unlock()
	s.home.mu.Lock()
	told := s.home.told
	s.home.mu.Unlock()
	if told.user == nil {
		return
	}
	if home := s.homeNetwork(); home == told.home && linksIn(told.user, home) {
		return
	}
	for _, mesh := range told.meshes {
		// a core that has stopped refuses it, and looks for nobody
		_ = mesh.SetMulticast(nil)
	}
	s.home.mu.Lock()
	// the same network again is news too
	s.home.seen = nikonet.Network{}
	s.home.mu.Unlock()
	s.setTold(told.user, toldLink{})
}

// linksIn: the user's setting is on and they trust the network.
func linksIn(u *user, home nikonet.Network) bool {
	settings, err := u.store.Settings()
	return err == nil && settings.LanDirect && trusts(u, home)
}

// linkActive: the user's core looks for the devices, as it was told last.
func (s *server) linkActive(u *user) bool {
	s.home.mu.Lock()
	defer s.home.mu.Unlock()
	return s.home.told.user == u
}

// setTold keeps what u's core was told, under telling, and says a change of it.
func (s *server) setTold(u *user, told toldLink) {
	s.home.mu.Lock()
	before := s.home.told.user == u
	if before || told.user != nil {
		s.home.told = told
	}
	s.home.mu.Unlock()
	if now := told.user == u; now != before {
		line := "the devices' network: the direct link is off"
		if now {
			line = "the devices' network: the direct link is on in this home network"
		}
		s.sayOf(u, log.LevelInfo, line)
		u.feed.publish(&nikopb.Change{Kind: nikopb.Change_SETTINGS})
	}
}

// linkDevicesSoon is after the user's own choice: what it ends ends now, though a Connect is on its way.
func (s *server) linkDevicesSoon(u *user) {
	s.background.Go(func() {
		s.giveUpLink()
		s.linkDevices(u)
	})
}

// autoLink is the timed part, which holds no other timed work up: a Connect on its way does it itself at its end.
func (s *server) autoLink(u *user) {
	s.giveUpLink()
	if c := s.runningOf(u); !s.linkActive(u) && (c == nil || len(c.LANTags) == 0) {
		return
	}
	if connecting.TryLock() {
		defer connecting.Unlock()
		s.linkDevicesLocked(u)
	}
}

// linkDevices tells the user's running core where to look for their other devices: on the network the computer is in, where
// they trust it and the setting is on, with each node's password of this moment; nowhere otherwise.
func (s *server) linkDevices(u *user) {
	// a core that starts meanwhile is another one, with other mesh nodes
	connecting.Lock()
	defer connecting.Unlock()
	s.linkDevicesLocked(u)
}

func (s *server) linkDevicesLocked(u *user) {
	s.home.telling.Lock()
	defer s.home.telling.Unlock()
	c := s.runningOf(u)
	if c == nil || len(c.LANTags) == 0 {
		s.setTold(u, toldLink{})
		return
	}
	core, release, err := s.ruleSetCore(u)
	if err != nil {
		s.setTold(u, toldLink{})
		return
	}
	defer release()
	want := map[string][]option.YggdrasilMulticastOptions{}
	for _, tag := range c.LANTags {
		want[tag] = nil
	}
	home := s.homeNetwork()
	if linksIn(u, home) {
		now := s.clock().Unix()
		for _, node := range nodesOf(u) {
			tag, lan := c.LANTags[node.ID()], node.ActiveLAN()
			if tag == "" || lan == nil || want[tag] != nil {
				continue
			}
			want[tag] = []option.YggdrasilMulticastOptions{{Interface: "^" + regexp.QuoteMeta(home.Interface) + "$",
				Beacon: true, Listen: true, Password: lan.PasswordAt(now + node.ClockSkew)}}
		}
	}
	told := toldLink{}
	if meshes := s.tellCore(u, core, want); len(meshes) > 0 {
		told = toldLink{user: u, home: home, meshes: meshes}
	}
	s.setTold(u, told)
}

// tellCore hands the entries to the core's mesh nodes, by their tags: those that look for the devices now. What fails is
// said once, not every minute.
func (s *server) tellCore(u *user, core context.Context, want map[string][]option.YggdrasilMulticastOptions) (looking []localPeers) {
	failed := ""
	defer func() {
		if failed != "" && failed != s.home.failed {
			s.sayOf(u, log.LevelWarn, "the devices' network: the direct link: "+failed)
		}
		s.home.failed = failed
	}()
	endpoint := s.meshOf
	if endpoint == nil {
		manager := service.FromContext[adapter.EndpointManager](core)
		if manager == nil {
			return nil
		}
		endpoint = func(tag string) localPeers {
			e, found := manager.Get(tag)
			mesh, _ := e.(localPeers)
			if found && mesh == nil {
				failed = "the core's " + e.Type() + " endpoint cannot be told of it"
			}
			return mesh
		}
	}
	for tag, entries := range want {
		// the user's own JSON may have taken it out
		mesh := endpoint(tag)
		if mesh == nil {
			continue
		}
		if err := mesh.SetMulticast(entries); err != nil {
			failed = errorText(err.Error())
			continue
		}
		if len(entries) > 0 {
			looking = append(looking, mesh)
		}
	}
	return looking
}

func trusts(u *user, n nikonet.Network) bool {
	return n.Key != "" && slices.ContainsFunc(u.store.HomeNetworks(), func(h nikostore.HomeNetwork) bool { return h.Key == n.Key })
}

func (s *server) GetHomeNetworks(ctx context.Context, _ *nikopb.Empty) (*nikopb.HomeNetworks, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	return s.homeNetworks(u), nil
}

func (s *server) homeNetworks(u *user) *nikopb.HomeNetworks {
	home := s.homeNetwork()
	running := s.runningOf(u) != nil
	reply := &nikopb.HomeNetworks{Interface: home.Interface, Key: home.Key, Active: running && s.linkActive(u)}
	if home.Gateway.IsValid() {
		reply.Router = home.Gateway.String()
	}
	for _, h := range u.store.HomeNetworks() {
		reply.Networks = append(reply.Networks, &nikopb.HomeNetwork{Key: h.Key, Name: h.Name})
	}
	return reply
}

func (s *server) TrustHomeNetwork(ctx context.Context, request *nikopb.HomeNetwork) (*nikopb.HomeNetworks, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	// only what this computer sees itself: the window's key may be of a network it was in a moment ago
	if home := (nikonet.Network{Key: request.Key}); request.Key == "" || !trusts(u, home) && s.homeNetwork().Key != request.Key {
		return nil, status.Error(codes.FailedPrecondition, "this computer is not in that network now")
	}
	if err = u.store.TrustNetwork(nikostore.HomeNetwork{Key: request.Key, Name: request.Name}); err != nil {
		return nil, storeError(err)
	}
	s.linkDevicesSoon(u)
	return s.homeNetworks(u), nil
}

func (s *server) ForgetHomeNetwork(ctx context.Context, request *nikopb.HomeNetworkKey) (*nikopb.HomeNetworks, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	if err = u.store.ForgetNetwork(request.Key); err != nil {
		return nil, storeError(err)
	}
	s.linkDevicesSoon(u)
	return s.homeNetworks(u), nil
}
