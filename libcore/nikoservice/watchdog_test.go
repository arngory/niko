package nikoservice

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"libcore/nikopb"
	"libcore/rayapi"
	"libcore/raysub"

	"github.com/sagernet/sing-box/log"
)

// watched is a connected Hysteria2 row of a node in a rotation (its next link from an hour after the start), a core
// whose context ends with it, and the watchdog's clock.
type watched struct {
	t      *testing.T
	s      *server
	f      *fakeBoxdd
	node   *fakeNode
	client nikopb.NikoServiceClient
	w      *watchdog
	at     atomic.Int64
	u      *user
	id     string

	works   bool
	probes  int
	network string
}

func newWatched(t *testing.T) *watched {
	start := time.Unix(1_800_000_000, 0)
	payload := strings.ReplaceAll(golden(t, "payloads/rotation-due/payload.json"), "1799999940", "1800003600")
	w := &watched{t: t, w: &watchdog{}, works: true, network: "eth0",
		node: &fakeNode{bundle: golden(t, "invites/rcdev1-user.txt"), role: "user", payload: payload}}
	w.at.Store(start.Unix())
	w.s, w.f, w.client = connectedServer(t, t.TempDir())
	w.s.registerAt, w.s.fetch = w.node.register, w.node.fetch
	w.s.newIdentity = func() (rayapi.Identity, error) {
		return rayapi.Identity{Cert: "cert", Key: "KKKKKKKKa", Pin: "pin"}, nil
	}
	w.s.now = w.now
	w.s.network = func() string { return w.network }
	w.s.probe = func() bool { w.probes++; return w.works }
	w.s.slip.say = func(_ log.Level, line string) { t.Log(w.now().Sub(start), line) }
	var mu sync.Mutex
	var core context.Context
	var end context.CancelFunc
	of := ""
	w.s.core = func() (context.Context, func()) {
		mu.Lock()
		defer mu.Unlock()
		w.f.mu.Lock()
		runs := w.f.running
		w.f.mu.Unlock()
		if runs != of {
			if end != nil {
				end()
			}
			core, end, of = nil, nil, runs
			if runs != "" {
				core, end = context.WithCancel(context.Background())
			}
		}
		return core, func() {}
	}
	alice := asUser("1000")
	stream, err := w.client.Import(alice, &nikopb.ImportRequest{
		Input: &nikopb.ImportInput{Text: golden(t, "invites/rcinv1-pin.txt")}, Pin: "222222"})
	imported := lastOf(t, stream, err)
	w.u, w.id = w.s.users.opened()[0], imported.NodeId
	profiles, err := w.client.ListProfiles(alice, &nikopb.ListProfilesRequest{GroupId: imported.GroupId})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.client.Connect(alice, &nikopb.ConnectRequest{ProfileId: profiles.Profiles[0].Id}); err != nil {
		t.Fatal(err)
	}
	w.expect("password1", 1)
	return w
}

func (w *watched) now() time.Time { return time.Unix(w.at.Load(), 0) }

func (w *watched) run(d time.Duration) {
	for end := w.now().Add(d); w.now().Before(end); {
		w.at.Add(int64(watchEvery / time.Second))
		w.s.watchStep(w.w, w.now())
	}
}

// expect: the core runs a config with that password, after so many starts.
func (w *watched) expect(password string, starts int) {
	w.t.Helper()
	runs := w.f.runs()
	for _, p := range []string{"password1", "password2"} {
		if strings.Contains(runs, p) != (p == password) {
			w.t.Fatalf("%s in the running config: %v, want %q", p, strings.Contains(runs, p), password)
		}
	}
	w.f.mu.Lock()
	defer w.f.mu.Unlock()
	if w.f.starts != starts {
		w.t.Fatalf("%d starts, want %d", w.f.starts, starts)
	}
}

func (w *watched) asked() int {
	w.node.mu.Lock()
	defer w.node.mu.Unlock()
	return len(w.node.requests)
}

func (w *watched) refuse(err error) {
	w.node.mu.Lock()
	defer w.node.mu.Unlock()
	w.node.fetchErr = err
}

// A rotation whose scheduled fetch failed: the row takes next at its time, the running core keeps the old credential
// while that works, and is started again with the new one at the first test it fails.
func TestWatchdogRotation(t *testing.T) {
	w := newWatched(t)
	w.s.applyDue(w.u, w.id)
	w.run(50 * time.Minute)
	if node, _ := w.u.store.Node(w.id); node.Links["5"].NextActive {
		t.Fatal("next before its time")
	}
	if w.probes < 5 || w.probes > 6 {
		t.Fatalf("%d tests in 50 minutes", w.probes)
	}
	// the scheduled fetch is within 15 minutes after the rotation
	w.run(27 * time.Minute)
	w.refuse(errors.New("no route"))
	w.s.autoNodes(w.now())
	rulesBy(t, "next in the row", func() bool {
		node, err := w.u.store.Node(w.id)
		return err == nil && node.Links["5"].NextActive
	})
	w.run(30 * time.Minute)
	w.expect("password1", 1)
	w.s.probe = func() bool { return strings.Contains(w.f.runs(), "password2") }
	w.run(10*time.Minute + watchEvery)
	w.expect("password2", 2)
	w.run(time.Hour)
	w.expect("password2", 2)
}

// The next credential does not work yet when its time comes and the node does not answer: the core goes back to the one
// that works, and the timed step does not take the row over again.
func TestWatchdogNextNotYet(t *testing.T) {
	w := newWatched(t)
	w.run(55 * time.Minute)
	w.refuse(errors.New("no route"))
	w.s.probe = func() bool { return strings.Contains(w.f.runs(), "password1") }
	w.run(6 * time.Minute)
	w.s.applyDue(w.u, w.id)
	if node, _ := w.u.store.Node(w.id); !node.Links["5"].NextActive {
		t.Fatal("next is not in the row at its time")
	}
	// the watchdog takes the row back
	if !w.s.useAlternative(w.u, w.id, "5") {
		t.Fatal("no other credential")
	}
	for range 180 {
		w.run(time.Minute)
		w.s.applyDue(w.u, w.id)
	}
	if node, _ := w.u.store.Node(w.id); node.Links["5"].NextActive {
		t.Fatal("next again, which does not work")
	}
	w.expect("password1", 1)
}

// A row's other credential is told of in the core's log to the daemon's owner alone, who reads it: another user's node
// goes to the daemon's own log.
func TestWatchdogLogsAnothersNodeAlone(t *testing.T) {
	for _, own := range []bool{true, false} {
		w := newWatched(t)
		if !own {
			w.s.daemonOwner = func() string { return "2000" }
		}
		var mu sync.Mutex
		var core, alone []string
		w.s.slip.say = func(_ log.Level, line string) {
			mu.Lock()
			defer mu.Unlock()
			core = append(core, line)
		}
		w.s.logAlone = func(_ log.Level, line string) {
			mu.Lock()
			defer mu.Unlock()
			alone = append(alone, line)
		}
		w.at.Add(int64((61 * time.Minute).Seconds()))
		w.s.applyDue(w.u, w.id)
		if node, err := w.u.store.Node(w.id); err != nil || !node.Links["5"].NextActive {
			t.Fatal("next is not in the row", err)
		}
		said, silent := core, alone
		if !own {
			said, silent = alone, core
		}
		if len(said) != 1 || !strings.Contains(said[0], "uses its other credential now") || len(silent) != 0 {
			t.Fatalf("the owner's %v: the core's log %q, the daemon's own %q", own, core, alone)
		}
	}
}

// The old credential works on: the core takes the new one within 12 hours all the same.
func TestWatchdogStaleAtMost(t *testing.T) {
	w := newWatched(t)
	w.run(61 * time.Minute)
	w.s.applyDue(w.u, w.id)
	w.run(staleMost - 10*time.Minute)
	w.expect("password1", 1)
	w.run(30 * time.Minute)
	w.expect("password2", 2)
}

// A profile that fails with the credentials the store has: the subscription is fetched after the second failure; what
// it brings is in the core at once; where it fails too, the other credential; and the fetches back off over the
// watchdog's own starts.
func TestWatchdogRecovers(t *testing.T) {
	w := newWatched(t)
	w.run(5 * time.Minute)
	before := w.asked()
	w.works = false
	w.run(testEvery - 4*time.Minute)
	if w.asked() != before+1 {
		t.Fatalf("%d fetches after the failures", w.asked()-before)
	}
	// the same credentials: nothing to start again for
	w.expect("password1", 1)

	// before next's time there is no other credential
	w.refuse(errors.New("no route"))
	w.run(20 * time.Minute)
	w.expect("password1", 1)
	// from its time there is: whatever the schedule did
	w.run(80 * time.Minute)
	w.f.mu.Lock()
	starts := w.f.starts
	w.f.mu.Unlock()
	if starts < 2 {
		t.Fatal("the other credential was not tried")
	}
	// it goes on failing: an hour between the fetches at the end
	w.run(2 * time.Hour)
	before = w.asked()
	w.run(5 * time.Hour)
	if n := w.asked() - before; n < 3 || n > 6 {
		t.Fatalf("%d fetches in 5 hours", n)
	}
	// another network starts the backoff over
	before = w.asked()
	w.network = "wlan0"
	w.run(2 * time.Minute)
	if w.asked() != before+1 {
		t.Fatalf("%d fetches on another network", w.asked()-before)
	}
}

// A changed subscription is in the core as soon as it is fetched for a failing profile.
func TestWatchdogTakesNewCredentials(t *testing.T) {
	w := newWatched(t)
	w.run(5 * time.Minute)
	w.node.mu.Lock()
	w.node.payload = strings.ReplaceAll(strings.Replace(w.node.payload, `"seq": 7`, `"seq": 8`, 1), "password1", "password2")
	w.node.mu.Unlock()
	w.works = false
	w.run(testEvery + time.Minute)
	w.expect("password2", 2)
}

// Nothing is tested without a network; a node busy for the first time is waited for; a stop of the user's stands; a
// daemon that knows no caller of the user's starts nothing.
func TestWatchdogLeavesAlone(t *testing.T) {
	w := newWatched(t)
	w.run(65 * time.Minute)
	w.works, w.network = false, ""
	probes, asked := w.probes, w.asked()
	w.run(time.Hour)
	if w.probes != probes || w.asked() != asked {
		t.Fatal("tested without a network")
	}

	w.network = "eth0"
	w.refuse(&raysub.BusyError{RetryAfter: 10 * time.Minute})
	w.run(3 * time.Minute)
	if node, _ := w.u.store.Node(w.id); node.Links["5"].NextActive || w.asked() != asked+1 {
		t.Fatalf("a busy node: %d fetches, next %v", w.asked()-asked, node.Links["5"].NextActive)
	}
	w.expect("password1", 1)

	w.s.applyDue(w.u, w.id)
	w.u.rules.mu.Lock()
	caller := w.u.rules.caller
	w.u.rules.caller = nil
	w.u.rules.mu.Unlock()
	w.run(12 * time.Minute)
	w.expect("password1", 1)
	w.u.rules.remember(caller)
	w.f.stop("1000")
	w.run(time.Hour)
	w.expect("", 1)
}
