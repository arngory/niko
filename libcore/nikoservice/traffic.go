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

// trafficCounter is the server's one, of the core that runs.
type trafficCounter struct {
	mu sync.Mutex
	// ended: the daemon closes, and nothing is counted any more
	ended bool
	trafficOfCore
}

type trafficOfCore struct {
	core context.Context
	// known: the core was seen by a step before this one
	known   bool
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
	// the core the daemon brings back at its own start has no Connect to say whose it is: looked for every second, for
	// what it carried until it is known is lost with it
	began := time.Now()
	wait := time.NewTimer(time.Second)
	defer wait.Stop()
	for {
		select {
		case <-done:
			return
		case now := <-wait.C:
			if owned := s.trafficStep(now); owned || now.Sub(began) >= time.Minute {
				wait.Reset(countEvery)
			} else {
				wait.Reset(time.Second)
			}
		}
	}
}

// trafficStarts is a Connect's core just started and recorded (keepConnection, under connecting): whose traffic it is
// is known here for certain, and the shortest connection is counted.
func (s *server) trafficStarts(now time.Time) {
	t := &s.traffic
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ended || !s.trafficCore(now) {
		return
	}
	t.count()
	s.trafficOwner()
}

// trafficStops is the daemon's end (Host.OnClose): what was counted since the last save is kept.
func (s *server) trafficStops() {
	t := &s.traffic
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.ended {
		s.trafficEnds()
	}
	t.ended = true
}

// trafficCore turns the counter to the core that runs now, the one before it counted to its end. Whether one runs.
func (s *server) trafficCore(now time.Time) bool {
	t := &s.traffic
	if core := s.watchedCore(); core != t.core {
		s.trafficEnds()
		t.trafficOfCore = trafficOfCore{core: core, told: t.told, stored: now}
	}
	return t.core != nil
}

// trafficOwner reads whose core it is, and which profile's, from the record of the connection.
func (s *server) trafficOwner() {
	t := &s.traffic
	for _, u := range s.users.opened() {
		if c := s.runningOf(u); c != nil {
			t.user, t.profile, t.auto = u, c.Profile, c.Auto
			t.manager = service.PtrFromContext[trafficcontrol.Manager](t.core)
			return
		}
	}
}

// trafficStep is whether a core runs whose owner is known.
func (s *server) trafficStep(now time.Time) bool {
	t := &s.traffic
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ended || !s.trafficCore(now) {
		return false
	}
	// a core no Connect of this daemon started: the one it brought back at its own start. A core that starts runs a
	// moment before the daemon keeps its config, and the record there is of the one before it: so not while a Connect
	// goes on, and not in the first step that sees the core
	if t.user == nil && t.known && connecting.TryLock() {
		s.trafficOwner()
		connecting.Unlock()
	}
	t.known = true
	t.count()
	if len(t.untold) > 0 && now.Sub(t.told) >= trafficTellEvery {
		t.tell()
		t.told = now
	}
	if t.user != nil && now.Sub(t.stored) >= trafficSaveEvery {
		s.saveTraffic(t.user)
		t.stored = now
	}
	return t.user != nil
}

// trafficEnds counts what the core's connections carried until its end.
func (s *server) trafficEnds() {
	t := &s.traffic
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

func (t *trafficOfCore) tell() {
	if len(t.untold) == 0 {
		return
	}
	t.user.feed.publish(&nikopb.Change{Kind: nikopb.Change_TRAFFIC, Ids: slices.Sorted(maps.Keys(t.untold))})
	t.untold = nil
}

// count takes what the connections carried since the last time. The core remembers the last thousand that ended.
func (t *trafficOfCore) count() {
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
