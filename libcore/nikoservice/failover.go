package nikoservice

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"time"

	"libcore/nikoconf"
	"libcore/nikopb"
	"libcore/nikoray"
	"libcore/nikostore"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/log"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"
)

// The move from a node's profile that stopped working here to another of the same node that works (the app's
// RayWatchdog.switchProfile and RayChannel.failover, the setting raycontrolAutoSwitch), and the choice of a group's best
// profile (Group.AutoSelect), which is the core's own urltest: here is only which of them it is at.
//
// The app measures a profile's speed and orders by what it knows of this network; a computer has its connection test
// alone, so every candidate is tested, each through a core of its own beside the one that runs (urlTestProfile), and the
// quickest is taken. None works: the network or the whole node is down, and nothing is moved.

const (
	// failedHold: a profile that did not work here is not tried again for so long (the app's FAILED_HOLD)
	failedHold = 10 * time.Minute
	// failoverLimit bounds a search, failoverAtOnce how many cores of tests run in it
	failoverLimit  = 45 * time.Second
	failoverAtOnce = 3
)

// switchProfile connects the best other profile of the running one's node, where the setting allows and one works.
// Whether a core of this start runs.
func (s *server) switchProfile(u *user, core context.Context, c *connection, w *watchdog, now time.Time) bool {
	settings, err := u.store.Settings()
	if err != nil || !settings.AutoSwitch || c.Auto {
		return false
	}
	u.rules.mu.Lock()
	caller := u.rules.caller
	u.rules.mu.Unlock()
	node, key := rowOf(u.store, c.Profile)
	// another credential than the core's: that one first
	if caller == nil || node == nil || c.Links != c.linksNow(node, key) {
		return false
	}
	if w.failed == nil {
		w.failed = map[int64]time.Time{}
	}
	w.failed[c.Profile] = now
	var candidates []int64
	for _, id := range node.ProfileIDs {
		// one moved out of the node's group is no more the node's to choose
		if row, err := u.store.Profile(id); err != nil || row.Group != node.GroupID {
			continue
		}
		if at, ok := w.failed[id]; !ok || now.Sub(at) >= failedHold {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		return false
	}
	slices.Sort(candidates)
	selected := u.store.Selected()
	s.watchNote(u, log.LevelInfo, node.DisplayName()+": the profile does not work here, testing the node's others")
	results := s.testCandidates(caller, core, u, connectSettings(settings), candidates)
	best := int64(0)
	// a row through a relay is for a network that does not let the node through: the quickest straight one first
	through := func(id int64) bool { return nikoray.RelayOfKey(node.OwnerOf(id)) != "" }
	for _, id := range candidates {
		switch r, ok := results[id]; {
		case !ok:
		case r.Status != int(nikopb.ProfileTest_AVAILABLE):
			w.failed[id] = now
		case best == 0 || through(best) && !through(id):
			best = id
		case through(best) == through(id) && r.Ping < results[best].Ping:
			best = id
		}
	}
	// what was tested is shown with the profiles, as a test the user asked for
	if err = u.store.SetTests(results); err != nil {
		s.watchNote(u, log.LevelWarn, "the tests' results were not kept: "+err.Error())
	}
	if best == 0 {
		s.watchNote(u, log.LevelWarn, node.DisplayName()+": no other profile of the node works here")
		return false
	}
	connecting.Lock()
	defer connecting.Unlock()
	if settings, err = u.store.Settings(); err != nil || !settings.AutoSwitch {
		return false
	}
	running := s.connectionOf(caller)
	// the user connected or picked another meanwhile: theirs stands
	if running == nil || core.Err() != nil || running.Profile != c.Profile || running.Links != c.Links ||
		u.store.Selected() != selected {
		return false
	}
	s.watchNote(u, log.LevelInfo, node.DisplayName()+": connecting its profile "+strconv.FormatInt(best, 10)+
		", which works here")
	request := running.request()
	request.ProfileId = best
	note := func(level log.Level, line string) { s.watchNote(u, level, line) }
	return s.startAgain(u, caller, core, request, note, func() {
		// what the user picked while it started stands: their Connect waits for this one
		if err := u.store.SelectInstead(c.Profile, best); err != nil {
			s.watchNote(u, log.LevelWarn, "the profile was not selected: "+err.Error())
		}
		u.feed.publish(&nikopb.Change{Kind: nikopb.Change_CONNECTION})
	})
}

// testCandidates are the connection tests of profiles, as the caller's own (TestProfiles), while core runs: those that
// ended in time.
func (s *server) testCandidates(caller, core context.Context, u *user, settings nikoconf.Settings,
	ids []int64) map[int64]nikostore.TestResult {
	ctx, cancel := context.WithTimeout(caller, failoverLimit)
	defer cancel()
	defer context.AfterFunc(core, cancel)()
	defer context.AfterFunc(s.users.context(), cancel)()
	test := s.testRow
	if test == nil {
		test = s.urlTestProfile
	}
	results := map[int64]nikostore.TestResult{}
	var mu sync.Mutex
	var tests sync.WaitGroup
	turns := make(chan struct{}, failoverAtOnce)
	for _, id := range ids {
		tests.Go(func() {
			select {
			case turns <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-turns }()
			result := test(ctx, u, settings, id)
			if ctx.Err() != nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			results[id] = nikostore.TestResult{Status: int(result.Status), Ping: result.PingMs, Error: result.Error,
				Mode: int(nikopb.TestRequest_URL_TEST)}
		})
	}
	tests.Wait()
	return results
}

// chosenTag is the member a core's choice of a group is at, its outbound's tag; "" for a core with none.
func chosenTag(core context.Context) string {
	if core == nil {
		return ""
	}
	outbounds := service.FromContext[adapter.OutboundManager](core)
	if outbounds == nil {
		return ""
	}
	outbound, ok := outbounds.Outbound(nikoconf.AutoGroupTag)
	if !ok {
		return ""
	}
	group, ok := outbound.(interface {
		Selected(network string) adapter.Outbound
	})
	if !ok {
		return ""
	}
	if member := group.Selected(N.NetworkTCP); member != nil {
		return member.Tag()
	}
	return ""
}

// watchChoice tells the windows of a choice that moved (Change CONNECTION), looked at with each step of the watchdog.
func (s *server) watchChoice(w *watchdog) {
	tag := chosenTag(s.watchedCore())
	if tag == w.chosen {
		return
	}
	w.chosen = tag
	if tag == "" {
		return
	}
	for _, u := range s.users.opened() {
		if c := s.runningOf(u); c != nil && c.Auto {
			u.feed.publish(&nikopb.Change{Kind: nikopb.Change_CONNECTION})
		}
	}
}
