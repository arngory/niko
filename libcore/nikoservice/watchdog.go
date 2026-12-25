package nikoservice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"math/rand/v2"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"libcore/nikoconf"
	"libcore/nikopb"
	"libcore/nikoray"
	"libcore/nikostore"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing/service"

	"google.golang.org/grpc/status"
)

// The watchdog of the running node profile (the app's RayWatchdog, its part about credentials): the connection test
// through the running core, 20 s after its start, after the network changed or the computer slept, every 10 minutes,
// and every 30 s for 3 minutes after the profile's credentials changed under the core.
//
//   - A scheduled rotation changes the stored row and leaves the core with the old credential, which the node takes for
//     2 more days: the connections stay. The core is started again with the new one once the test fails, or after
//     staleMost at the latest.
//   - The test failed twice with the credentials the store has: the subscription is fetched (not through the profile: its
//     own port, knock and pinned key), and the core started again where the profile changed; where the fetch fails, the
//     profile takes its other credential, link or next, if it is in a rotation. Fetches back off from 5 minutes to an
//     hour, from the start again on another network and after a start that is not the watchdog's own.
//
//   - Still not working, its credentials current: another profile of the node that works here (failover.go).
//
// Unlike the app's: no question to the node's DoH (a changed token is a changed credential here, in force within
// staleMost), no measuring. Without a network nothing is tested.

const (
	watchEvery     = 5 * time.Second
	watchLookEvery = time.Minute
	testFirst      = 20 * time.Second
	testEvery      = 10 * time.Minute
	testSoon       = 15 * time.Second
	testFast       = 30 * time.Second
	fastFor        = 3 * time.Minute
	staleMost      = 12 * time.Hour
	firstBackoff   = 5 * time.Minute
	mostBackoff    = time.Hour
	// a network that comes and goes starts the backoff over this often at most
	resetEvery = 30 * time.Minute
)

// watchdog is watchNodes' alone: no lock.
type watchdog struct {
	core    context.Context
	network string
	// resets: when a network's arrival last started the backoff over
	resets map[string]time.Time

	stepped, lookAt, testAt time.Time
	// staleAt: since when the core is known to run another credential than the store's; zero: it does not
	staleAt   time.Time
	fastUntil time.Time
	failures  int
	recoverAt time.Time
	backoff   time.Duration
	// failed: the node's profiles that did not work on this network, and when (failover.go)
	failed map[int64]time.Time
	// chosen: the member the group's choice was at (watchChoice)
	chosen string
	// own: the core that starts next is the watchdog's: the backoff goes on
	own bool
}

func (s *server) watchNodes(done <-chan struct{}) {
	ticker := time.NewTicker(watchEvery)
	defer ticker.Stop()
	w := &watchdog{}
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			// the wall clock's: the ticker's own does not count a computer's sleep
			s.watchStep(w, time.Now().Round(0))
			s.watchChoice(w)
		}
	}
}

func upTo(d time.Duration) time.Duration { return rand.N(d) }

func (s *server) watchStep(w *watchdog, now time.Time) {
	slept := !w.stepped.IsZero() && now.Sub(w.stepped) > time.Minute
	defer func() { w.stepped = now }()
	core := s.watchedCore()
	if core == nil {
		w.core = nil
		return
	}
	network := s.networkOf(core)
	if core != w.core {
		w.core, w.failures, w.staleAt, w.fastUntil = core, 0, time.Time{}, time.Time{}
		w.network, w.lookAt, w.testAt = network, now, now.Add(testFirst)
		if !w.own {
			// the user's own start, or another user's, whose profiles have the same small numbers
			w.backoff, w.recoverAt, w.failed = firstBackoff, time.Time{}, nil
		}
		w.own = false
		return
	}
	if network == "" {
		// a failure without a network says nothing of the node
		w.network = ""
		return
	}
	if network != w.network {
		w.network, w.failed = network, nil
		if last, ok := w.resets[network]; !ok || now.Sub(last) >= resetEvery {
			if w.resets == nil || len(w.resets) > 64 {
				w.resets = map[string]time.Time{}
			}
			w.resets[network] = now
			w.failures, w.backoff, w.recoverAt = 0, firstBackoff, time.Time{}
		}
		w.testAt = now.Add(testSoon + upTo(testSoon))
	} else if slept {
		w.testAt = now.Add(testSoon + upTo(testSoon))
	}
	if now.Before(w.lookAt) && now.Before(w.testAt) {
		return
	}
	w.lookAt = now.Add(watchLookEvery)
	u, c, node, key := s.watchedRow()
	if u == nil {
		// not a node's profile, or its row is gone: nothing to test
		w.testAt = now.Add(watchLookEvery)
		return
	}
	switch stale := c.Links != "" && c.Links != c.linksNow(node, key); {
	case !stale:
		w.staleAt = time.Time{}
	case w.staleAt.IsZero():
		w.staleAt, w.fastUntil = now, now.Add(fastFor)
		w.testAt = now.Add(testSoon + upTo(testSoon))
	}
	if now.Before(w.testAt) {
		return
	}
	works := s.connectionWorks(u)
	if core.Err() != nil {
		// stopped meanwhile: the result is of a core that is no more
		return
	}
	w.testAt = now.Add(testEvery)
	if works {
		w.failures, w.backoff = 0, firstBackoff
		switch {
		case w.staleAt.IsZero():
		case now.Sub(w.staleAt) > staleMost:
			w.own = s.startWithStored(u, core, c, "the old credential expires soon")
		case now.Before(w.fastUntil):
			w.testAt = now.Add(testFast)
		}
		return
	}
	w.failures++
	if !w.staleAt.IsZero() {
		w.own = s.startWithStored(u, core, c, "the running credential fails")
		return
	}
	if w.failures < 2 {
		w.testAt = now.Add(testSoon)
		return
	}
	if now.Before(w.recoverAt) {
		if w.recoverAt.Before(w.testAt) {
			w.testAt = w.recoverAt
		}
		return
	}
	// each device at its own step: those behind one NAT do not fetch together
	w.recoverAt = now.Add(w.backoff - w.backoff/10 + upTo(w.backoff/5))
	w.backoff = min(w.backoff*2, mostBackoff)
	w.testAt = now.Add(time.Minute)
	s.watchNote(u, log.LevelInfo, node.DisplayName()+": the profile does not work, fetching the subscription")
	changed, settled := s.recoverRow(u, node.ID(), key, c.Auto)
	if changed {
		w.own = s.startWithStored(u, core, c, "the profile has another credential now")
	}
	if settled && !w.own && core.Err() == nil {
		w.own = s.switchProfile(u, core, c, w, now)
	}
}

func (s *server) watchNote(u *user, level log.Level, line string) {
	s.sayOf(u, level, "watchdog: "+errorText(line))
}

// watchedCore is the running core's context, nil while none is started.
func (s *server) watchedCore() context.Context {
	if s.core == nil || !s.started() {
		return nil
	}
	core, release := s.core()
	if core == nil {
		return nil
	}
	release()
	return core
}

// watchedRow is the node's row the running core was started with: its user, the record of the connection, the node as
// it is stored now and the row's key. A nil user: no node's profile runs.
func (s *server) watchedRow() (*user, *connection, *nikoray.Node, string) {
	for _, u := range s.users.opened() {
		c := s.runningOf(u)
		if c == nil {
			continue
		}
		if node, key := c.rowNow(u.store); node != nil {
			return u, c, node, key
		}
		return nil, nil, nil, ""
	}
	return nil, nil, nil, ""
}

// rowNow is the connection's node and row as they are stored now; nil for a profile of no node. A group's choice goes on
// through the others where its own row is gone from the subscription: its node then, and no key.
func (c *connection) rowNow(store *nikostore.Store) (*nikoray.Node, string) {
	node, key := rowOf(store, c.Profile)
	if node == nil && c.Auto && c.Node != "" {
		if kept, err := store.Node(c.Node); err == nil && len(kept.ProfileIDs) > 0 {
			return kept, ""
		}
	}
	return node, key
}

// requestAgain is the connection's own request; of a group's choice whose profile is gone, by another of the group: the
// one it is at, else the first the node has.
func (s *server) requestAgain(u *user, c *connection) *nikopb.ConnectRequest {
	request := c.request()
	if !c.Auto {
		return request
	}
	if _, err := u.store.Profile(c.Profile); !errors.Is(err, nikostore.ErrNotFound) {
		return request
	}
	node, _ := c.rowNow(u.store)
	if node == nil {
		return request
	}
	rows := slices.Sorted(maps.Values(node.ProfileIDs))
	request.ProfileId = rows[0]
	if at := nikoconf.AutoMember(chosenTag(s.watchedCore())); slices.Contains(rows, at) {
		request.ProfileId = at
	}
	return request
}

// rowOf is the node whose row a profile is, and the row's key; nil for none.
func rowOf(store *nikostore.Store, profile int64) (*nikoray.Node, string) {
	for _, kept := range store.Nodes() {
		if kept.Unreadable {
			continue
		}
		for key, id := range kept.Node.ProfileIDs {
			if id == profile {
				return kept.Node, key
			}
		}
	}
	return nil, ""
}

// linksSum tells one credential of a row from another: the link it holds now, and the node's DoH, which is in the
// config with it. "" for no node. No key: all the node's rows (a group's choice has them all).
func linksSum(node *nikoray.Node, key string) string {
	if node == nil {
		return ""
	}
	// a row through a relay is knocked at the relay: at another address or with other parameters it is another way
	active := func(key string) string {
		link := node.Links[key].ActiveLink()
		if relay := node.Relay(nikoray.RelayOfKey(key)); relay != nil {
			spa, _ := json.Marshal(relay.SPA)
			link += " " + relay.Host + " " + string(spa)
		}
		return link
	}
	links := active(key)
	if key == "" {
		var all []string
		for _, k := range slices.Sorted(maps.Keys(node.ProfileIDs)) {
			all = append(all, k+" "+active(k))
		}
		links = strings.Join(all, "\n")
	}
	sum := sha256.Sum256([]byte(links + "\n" + node.DoH + "\n" + node.DoHPins))
	return hex.EncodeToString(sum[:])
}

// linksNow is what c.Links would be of a config built now.
func (c *connection) linksNow(node *nikoray.Node, key string) string {
	if c.Auto {
		key = ""
	}
	return linksSum(node, key)
}

// networkOf names the network a core dials from: its default interface and that one's IPv4 addresses (IPv6's
// temporary ones change by themselves). "" for none, "?" where the core does not tell.
func (s *server) networkOf(core context.Context) string {
	if s.network != nil {
		return s.network()
	}
	manager := service.FromContext[adapter.NetworkManager](core)
	if manager == nil || manager.InterfaceMonitor() == nil {
		return "?"
	}
	iface := manager.InterfaceMonitor().DefaultInterface()
	if iface == nil {
		return ""
	}
	parts := []string{iface.Name, strconv.Itoa(iface.Index)}
	for _, prefix := range iface.Addresses {
		if prefix.Addr().Is4() {
			parts = append(parts, netip.PrefixFrom(prefix.Addr(), prefix.Bits()).String())
		}
	}
	return strings.Join(parts, " ")
}

// connectionWorks is the connection test of the user's settings through the running core.
func (s *server) connectionWorks(u *user) bool {
	if s.probe != nil {
		return s.probe()
	}
	link := s.testLink
	if link == "" {
		settings, err := u.store.Settings()
		if err != nil {
			return true
		}
		link = settings.ConnectionTestURL
	}
	_, err := s.testThroughCore(s.users.context(), link)
	return err == nil
}

// recoverRow fetches the node's subscription for a row that does not work, and where that fails gives the row its other
// credential (all: every row of the node). changed: the rows may have. settled: nothing more can be done for the row, so
// another profile may be tried. A node that refused this device is not asked, nor one that said it is
// busy before its time; at its first such answer in a row nothing else is tried: its subscription comes in a minute or
// two by the schedule.
func (s *server) recoverRow(u *user, id, key string, all bool) (changed, settled bool) {
	node, err := u.store.Node(id)
	if err != nil {
		return false, false
	}
	waits := u.nodes.busyRow(id) > 0 && s.clock().Unix() < node.RefreshAt
	if node.RefreshAt != nikoray.Stopped && !waits {
		if running, _ := u.nodes.state(id); running {
			return false, false
		}
		_, _, _, err = s.updateNode(s.users.context(), u, id)
		if err == nil {
			return true, true
		}
		s.watchNote(u, log.LevelWarn, node.DisplayName()+": subscription: "+status.Convert(err).Message())
	}
	if u.nodes.busyRow(id) == 1 {
		return false, false
	}
	if all {
		key = ""
	}
	return s.useAlternative(u, id, key), node.RefreshAt != nikoray.Stopped
}

// startWithStored starts the running core again with the credential the store has now, where that is another than the
// core's: the same profile in the same mode (startAgain). core and c are what was tested: a core started meanwhile, or
// stopped by the user, is left alone. Whether a core of this start runs.
func (s *server) startWithStored(u *user, core context.Context, c *connection, why string) bool {
	u.rules.mu.Lock()
	caller := u.rules.caller
	u.rules.mu.Unlock()
	if caller == nil {
		s.watchNote(u, log.LevelInfo, why+": in use once Niko's window opens or it is connected again")
		return false
	}
	connecting.Lock()
	defer connecting.Unlock()
	now := s.connectionOf(caller)
	if now == nil || core.Err() != nil || now.Profile != c.Profile || now.Links != c.Links {
		return false
	}
	node, key := c.rowNow(u.store)
	if node == nil || c.Links == c.linksNow(node, key) {
		return false
	}
	s.watchNote(u, log.LevelInfo, node.DisplayName()+": "+why+", the core is started again with the stored one")
	return s.startAgain(u, caller, core, s.requestAgain(u, now), func(level log.Level, line string) { s.watchNote(u, level, line) }, nil)
}

// applyDue gives the node's rows whose next credential is due by the node's clock that one, from what the last
// subscription carried (RaySubscription.applyDue): the scheduled fetch at the rotation did not succeed. Once for each
// rotation: a row the watchdog took back, as next does not work yet, stays with what works.
func (s *server) applyDue(u *user, id string) {
	s.switchLinks(u, id, func(node *nikoray.Node, key string, l nikoray.Links) (bool, bool) {
		return true, l.Next != "" && !l.NextActive && s.clock().Unix()+node.ClockSkew >= l.From && u.nodes.step(id, key, l.From)
	})
}

// useAlternative gives a row its other credential, link or next (RaySubscription.useAlternative); only a row in a
// rotation has one; no key: every row that has. A profile's own row and its rows through the relays move together
// (relay-names-v1 §8). next is not taken before its time by the node: from 2 minutes before it, for a clock behind.
func (s *server) useAlternative(u *user, id, key string) bool {
	node, err := u.store.Node(id)
	if err != nil {
		return false
	}
	was := node.Links[key].NextActive
	return s.switchLinks(u, id, func(node *nikoray.Node, k string, l nikoray.Links) (bool, bool) {
		if key != "" && (nikoray.ProfileKey(k) != nikoray.ProfileKey(key) || l.NextActive != was) || l.Next == "" || !l.NextActive && s.clock().Unix()+node.ClockSkew < l.From-120 {
			return false, false
		}
		u.nodes.step(id, k, l.From)
		return !l.NextActive, true
	})
}

func (s *server) switchLinks(u *user, id string, pick func(*nikoray.Node, string, nikoray.Links) (bool, bool)) bool {
	keys, err := u.store.SwitchLinks(id, pick)
	if err != nil {
		s.watchNote(u, log.LevelWarn, "the other credential: "+err.Error())
	}
	for _, key := range keys {
		s.watchNote(u, log.LevelInfo, "profile "+key+" uses its other credential now")
	}
	return len(keys) > 0
}
