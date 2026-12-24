package nikoservice

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"libcore/nikoconf"
	"libcore/nikopb"
	"libcore/nikostore"

	"github.com/sagernet/sing-box/common/trafficcontrol"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing/service"

	"github.com/gofrs/uuid/v5"
)

// The traffic of each profile, as the app's TrafficLooper counts it (the setting profileTrafficStatistics). The app asks
// the core's counters of an outbound; here the core's own list of connections is read, which the window's Connections
// are of too: it knows the outbound a group's choice took.

const (
	countEvery = 5 * time.Second
	// told to the windows no more often; kept on the disk no more often, and when the core ends
	trafficTellEvery = 10 * time.Second
	trafficSaveEvery = 2 * time.Minute
)

// countedTraffic is what is counted and not in the store yet.
type countedTraffic struct {
	mu sync.Mutex
	of map[int64]nikostore.Traffic
}

// with reads profiles from the store and adds what it has not yet. Held meanwhile, as save does: a save between the two
// would have the same bytes counted twice or not at all.
func (c *countedTraffic) with(read func() ([]nikostore.Profile, error)) ([]nikostore.Profile, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rows, err := read()
	for i := range rows {
		more := c.of[rows[i].ID]
		rows[i].Traffic.Up += more.Up
		rows[i].Traffic.Down += more.Down
	}
	return rows, err
}

func (c *countedTraffic) add(more map[int64]nikostore.Traffic) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.of == nil {
		c.of = map[int64]nikostore.Traffic{}
	}
	for id, t := range more {
		was := c.of[id]
		c.of[id] = nikostore.Traffic{Up: was.Up + t.Up, Down: was.Down + t.Down}
	}
}

// save puts it into the store.
func (c *countedTraffic) save(store *nikostore.Store) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := store.AddTraffic(c.of); err != nil {
		return err
	}
	c.of = nil
	return nil
}

// trafficCounter is countTraffic's alone: no lock.
type trafficCounter struct {
	core    context.Context
	manager *trafficcontrol.Manager
	user    *user
	// profile is the one connected; auto: the core chooses among its group
	profile int64
	auto    bool
	// seen is what of each connection is counted
	seen         map[uuid.UUID]nikostore.Traffic
	untold       map[int64]bool
	told, stored time.Time
}

func (s *server) countTraffic(done <-chan struct{}) {
	ticker := time.NewTicker(countEvery)
	defer ticker.Stop()
	t := &trafficCounter{}
	for {
		select {
		case <-done:
			s.trafficEnds(t)
			return
		case now := <-ticker.C:
			s.trafficStep(t, now)
		}
	}
}

func (s *server) trafficStep(t *trafficCounter, now time.Time) {
	core := s.watchedCore()
	if core != t.core {
		s.trafficEnds(t)
		*t = trafficCounter{core: core, told: t.told, stored: now}
	}
	if core == nil {
		return
	}
	if t.user == nil {
		// the record of the connection is written once the core has started
		for _, u := range s.users.opened() {
			if c := s.runningOf(u); c != nil {
				t.user, t.profile, t.auto = u, c.Profile, c.Auto
				t.manager = service.PtrFromContext[trafficcontrol.Manager](core)
				break
			}
		}
	}
	t.count()
	if len(t.untold) > 0 && now.Sub(t.told) >= trafficTellEvery {
		t.tell()
		t.told = now
	}
	if t.user != nil && now.Sub(t.stored) >= trafficSaveEvery {
		s.saveTraffic(t.user)
		t.stored = now
	}
}

// trafficEnds counts what the core's connections carried until its end.
func (s *server) trafficEnds(t *trafficCounter) {
	if t.user == nil {
		return
	}
	t.count()
	s.saveTraffic(t.user)
	t.tell()
}

func (s *server) saveTraffic(u *user) {
	if err := u.traffic.save(u.store); err != nil {
		s.sayOf(u, log.LevelWarn, "the profiles' traffic was not saved: "+errorText(err.Error()))
	}
}

func (t *trafficCounter) tell() {
	if len(t.untold) == 0 {
		return
	}
	t.user.feed.publish(&nikopb.Change{Kind: nikopb.Change_TRAFFIC, Ids: slices.Sorted(maps.Keys(t.untold))})
	t.untold = nil
}

// count takes what the connections carried since the last time. The core remembers the last thousand that ended.
func (t *trafficCounter) count() {
	if t.user == nil || t.manager == nil {
		return
	}
	// those that are open first: one that ends between the two is then in both, not in neither
	connections := append(t.manager.Connections(), t.manager.ClosedConnections()...)
	settings, err := t.user.store.Settings()
	counts := err == nil && settings.ProfileTraffic
	seen := make(map[uuid.UUID]nikostore.Traffic, len(connections))
	more := map[int64]nikostore.Traffic{}
	for _, c := range connections {
		was, ok := seen[c.ID]
		if !ok {
			was = t.seen[c.ID]
		}
		now := nikostore.Traffic{Up: c.Upload.Load(), Down: c.Download.Load()}
		seen[c.ID] = now
		id := nikoconf.AutoMember(c.Outbound)
		if c.Outbound == nikoconf.AutoGroupTag && !t.auto {
			id = t.profile
		}
		if !counts || id == 0 || now == was {
			continue
		}
		sum := more[id]
		more[id] = nikostore.Traffic{Up: sum.Up + now.Up - was.Up, Down: sum.Down + now.Down - was.Down}
	}
	t.seen = seen
	if len(more) == 0 {
		return
	}
	t.user.traffic.add(more)
	if t.untold == nil {
		t.untold = map[int64]bool{}
	}
	for id := range more {
		t.untold[id] = true
	}
}

func (s *server) ClearTraffic(ctx context.Context, request *nikopb.GroupId) (*nikopb.Empty, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	// what is not in the store yet is forgotten with the rest
	if err = u.traffic.save(u.store); err != nil {
		return nil, storeError(err)
	}
	if err = u.store.ClearTraffic(request.Id); err != nil {
		return nil, storeError(err)
	}
	return &nikopb.Empty{}, nil
}
