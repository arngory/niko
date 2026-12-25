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

	mu     sync.Mutex
	seen   nikonet.Network
	active bool
}

// homeNetwork is the network the computer is in now.
func (s *server) homeNetwork() nikonet.Network {
	if s.homeNow != nil {
		return s.homeNow()
	}
	s.home.once.Do(func() {
		watcher, err := nikonet.Watch(s.networkChanged)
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

func (s *server) linkDevicesSoon(u *user) {
	s.background.Go(func() { s.linkDevices(u) })
}

// linkDevices tells the user's running core where to look for their other devices: on the network the computer is in, where
// they trust it and the setting is on, with each node's password of this moment; nowhere otherwise.
func (s *server) linkDevices(u *user) {
	// a core that starts meanwhile is another one, with other mesh nodes
	connecting.Lock()
	defer connecting.Unlock()
	c := s.runningOf(u)
	if c == nil || len(c.LANTags) == 0 {
		return
	}
	settings, err := u.store.Settings()
	if err != nil {
		return
	}
	core, release, err := s.ruleSetCore(u)
	if err != nil {
		return
	}
	defer release()
	want := map[string][]option.YggdrasilMulticastOptions{}
	for _, tag := range c.LANTags {
		want[tag] = nil
	}
	if home := s.homeNetwork(); settings.LanDirect && trusts(u, home) {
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
	active := s.tellCore(u, core, want)
	s.home.mu.Lock()
	changed := s.home.active != active
	s.home.active = active
	s.home.mu.Unlock()
	if changed {
		line := "the devices' network: the direct link is off"
		if active {
			line = "the devices' network: the direct link is on in this home network"
		}
		s.sayOf(u, log.LevelInfo, line)
		u.feed.publish(&nikopb.Change{Kind: nikopb.Change_SETTINGS})
	}
}

// tellCore hands the entries to the core's mesh nodes, by their tags: whether one looks for the devices now.
func (s *server) tellCore(u *user, core context.Context, want map[string][]option.YggdrasilMulticastOptions) (active bool) {
	endpoint := s.meshOf
	if endpoint == nil {
		manager := service.FromContext[adapter.EndpointManager](core)
		if manager == nil {
			return false
		}
		endpoint = func(tag string) localPeers {
			e, _ := manager.Get(tag)
			mesh, _ := e.(localPeers)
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
			s.sayOf(u, log.LevelWarn, "the devices' network: the direct link: "+errorText(err.Error()))
			continue
		}
		active = active || len(entries) > 0
	}
	return active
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
	s.home.mu.Lock()
	reply := &nikopb.HomeNetworks{Interface: home.Interface, Key: home.Key, Active: running && s.home.active}
	s.home.mu.Unlock()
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
