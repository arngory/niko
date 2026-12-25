package nikoservice

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"libcore/nikoconf"
	"libcore/nikopb"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
)

// takenByCore refuses a config the core does not make itself of, as the daemon's start does.
func takenByCore(s *server) func(string) error {
	return func(config string) error {
		return s.coreTakes(context.Background(), nikoconf.Result{Config: []byte(config)})
	}
}

// One member with a cipher the core has not: the group is connected without it, and the profile asked for alone where it
// is the one.
func TestGroupChoiceUnfit(t *testing.T) {
	s, f, client := connectedServer(t, t.TempDir())
	alice := asUser("1000")
	stream, err := client.Import(alice, &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: "socks5://192.0.2.1:1080#one\n" +
		"ss://YmFkLWNpcGhlcjpwYXNz@192.0.2.9:8388#bad\nsocks5://192.0.2.2:1080#two"}})
	ids := lastOf(t, stream, err).Ids
	if len(ids) != 3 {
		t.Fatal(ids)
	}
	f.set(nil, takenByCore(s))
	on := true
	if _, err = client.SaveGroup(alice, &nikopb.Group{Id: 1, AutoSelect: &on}); err != nil {
		t.Fatal(err)
	}
	if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: ids[0]}); err != nil {
		t.Fatal(err)
	}
	if got := members(t, f.runs()); !slices.Equal(got, []int64{ids[0], ids[2]}) {
		t.Fatal(got, ids)
	}
	// no core is made for a caller the start would refuse: another's daemon, an owner not known, another directory
	u, owner, own := s.users.opened()[0], s.daemonOwner, s.inOwnDirectory
	in, err := connectInput(u.store, ids[0], nikoconf.DesktopSettings(), false)
	if err != nil {
		t.Fatal(err)
	}
	built, err := nikoconf.Build(in)
	if err != nil {
		t.Fatal(err)
	}
	// alice as the daemon's side sees her
	md, _ := metadata.FromOutgoingContext(alice)
	caller := metadata.NewIncomingContext(context.Background(), md)
	made := 0
	s.takesConfig = func(string) error { made++; return errors.New("no") }
	s.daemonOwner = func() string { return "1001" }
	s.unfitMembers(caller, u, in, built)
	s.daemonOwner = nil
	ownerFile := filepath.Join(s.users.root, "owner.json")
	if err = os.WriteFile(ownerFile, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.unfitMembers(caller, u, in, built)
	_ = os.Remove(ownerFile)
	s.daemonOwner, s.inOwnDirectory = owner, func(string) bool { return false }
	s.unfitMembers(caller, u, in, built)
	if made != 0 {
		t.Fatal("cores made for a caller who may start none", made)
	}
	if s.inOwnDirectory = own; len(s.unfitMembers(caller, u, in, built)) != 0 || made == 0 {
		t.Fatal("not asked for the owner", made)
	}
	s.takesConfig = nil
	// asked for by itself it is refused, and not left out for the others to stand in
	if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: ids[1]}); err == nil {
		t.Fatal("connected through others than the one asked for")
	}
	// nor where a rule sends its traffic to it
	if _, err = client.SaveRule(alice, &nikopb.Rule{Name: "to it", Enabled: true, Domains: "example.org", Outbound: ids[1]}); err != nil {
		t.Fatal(err)
	}
	if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: ids[0]}); err == nil {
		t.Fatal("connected without the rule's profile")
	}
}

// What the user picks while the daemon's own move starts is what is selected and connected.
func TestFailoverPickedDuringStart(t *testing.T) {
	w := newWatched(t)
	alice := asUser("1000")
	if err := w.u.store.Select(w.connectedTo().ProfileId); err != nil {
		t.Fatal(err)
	}
	others := w.others()
	best, pick := others[0], others[1]
	w.tests(map[int64]int32{best: 50})
	connected := make(chan error, 1)
	asked := false
	w.f.set(nil, func(string) error {
		if !asked {
			asked = true
			// the window: Select, then Connect of the selected one, which waits for the start under way
			if _, err := w.client.Select(alice, &nikopb.ProfileId{Id: pick}); err != nil {
				t.Error(err)
			}
			go func() {
				_, err := w.client.Connect(alice, &nikopb.ConnectRequest{})
				connected <- err
			}()
			time.Sleep(100 * time.Millisecond)
		}
		return nil
	})
	w.works = false
	w.run(2 * time.Minute)
	select {
	case err := <-connected:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no move, or its start holds the user's Connect")
	}
	if now := w.connectedTo().ProfileId; now != pick || w.u.store.Selected() != pick {
		t.Fatalf("connected %d, selected %d, the user picked %d", now, w.u.store.Selected(), pick)
	}
}

// The setting turned off, and the row given another credential, while the others are tested: nothing is moved.
func TestFailoverChangedDuringSearch(t *testing.T) {
	for name, change := range map[string]func(w *watched){
		"off": func(w *watched) {
			if _, err := w.client.UpdateSettings(asUser("1000"), &nikopb.SettingsUpdate{
				Settings: &nikopb.Settings{}, Fields: []string{"raycontrol_auto_switch"}}); err != nil {
				w.t.Error(err)
			}
		},
		"another credential runs": func(w *watched) {
			c := lastConnection(w.u.store.Dir())
			c.Links = "another"
			data, _ := json.Marshal(c)
			if err := replaceFile(w.u.store.Dir()+"/"+connectedFile, data); err != nil {
				w.t.Error(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWatched(t)
			failed := w.connectedTo().ProfileId
			var once sync.Once
			tested := false
			w.s.testRow = func(context.Context, *user, nikoconf.Settings, int64) *nikopb.ProfileTest {
				// the others wait for it: the change is made before the first answer
				once.Do(func() {
					tested = true
					change(w)
				})
				return &nikopb.ProfileTest{Status: nikopb.ProfileTest_AVAILABLE, PingMs: 50}
			}
			core, release := w.s.core()
			release()
			moved := w.s.switchProfile(w.u, core, w.s.runningOf(w.u), w.w, w.now())
			if now := w.connectedTo().ProfileId; !tested || moved || now != failed {
				t.Fatal(tested, moved, now)
			}
		})
	}
}

// A move whose start fails twice and succeeds in the background selects the profile too.
func TestFailoverSelectsAfterRetry(t *testing.T) {
	w := newWatched(t)
	w.s.rulesRetry = 5 * time.Millisecond
	if err := w.u.store.Select(w.connectedTo().ProfileId); err != nil {
		t.Fatal(err)
	}
	best := w.others()[0]
	w.tests(map[int64]int32{best: 50})
	starts := 0
	w.f.set(nil, func(string) error {
		if starts++; starts <= 2 {
			return errors.New("port taken")
		}
		return nil
	})
	w.works = false
	w.run(80 * time.Second)
	rulesBy(t, "the best selected", func() bool { return w.u.store.Selected() == best })
	if now := w.connectedTo().ProfileId; now != best {
		t.Fatalf("connected %d, want %d", now, best)
	}
}

// What did not work is held for ten minutes, but not over a start that is not the watchdog's: another user's profiles
// have the same numbers.
func TestFailoverHold(t *testing.T) {
	w := newWatched(t)
	others := w.others()
	asked := w.tests(nil)
	core, release := w.s.core()
	release()
	search := func(at time.Time) []int64 {
		*asked = nil
		w.s.switchProfile(w.u, core, w.s.runningOf(w.u), w.w, at)
		return slices.Sorted(slices.Values(*asked))
	}
	now := w.now()
	if got := search(now); !slices.Equal(got, others) {
		t.Fatal(got, others)
	}
	if got := search(now.Add(failedHold - time.Second)); len(got) != 0 {
		t.Fatal("tried again at once", got)
	}
	w.w.core, w.w.own = nil, true
	w.run(watchEvery)
	if got := search(now.Add(time.Minute)); len(got) != 0 {
		t.Fatal("forgotten with the watchdog's own start", got)
	}
	w.w.core, w.w.own = nil, false
	w.run(watchEvery)
	if got := search(now.Add(time.Minute)); !slices.Equal(got, others) {
		t.Fatal("held over the user's start", got)
	}
}

// ruledNode is a user with a node of three rows that enforces a rule.
func ruledNode(t *testing.T, do string) (*server, *fakeBoxdd, nikopb.NikoServiceClient, *rulesNode, *nikopb.TaskProgress, []*nikopb.Profile) {
	t.Helper()
	node := newRulesNode(t)
	node.base = golden(t, "payloads/rotation-due/payload.json")
	node.serve(t, ownRule{"own:acme", "suffix:acme.example\n", do})
	s, f, client := rulesServer(t, t.TempDir(), node)
	s.takesConfig = func(string) error { return nil }
	alice := asUser("1000")
	stream, err := client.Import(alice, &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: golden(t, "invites/rcinv1-pin.txt")}, Pin: "222222"})
	imported := lastOf(t, stream, err)
	rulesBy(t, "the node's rules", func() bool {
		rules, err := client.GetNodeRules(alice, &nikopb.NodeId{Id: imported.NodeId})
		return err == nil && rules.News != nil
	})
	profiles, err := client.ListProfiles(alice, &nikopb.ListProfilesRequest{GroupId: imported.GroupId})
	if err != nil || len(profiles.Profiles) < 3 {
		t.Fatal(profiles, err)
	}
	return s, f, client, node, imported, profiles.Profiles
}

// The daemon's own move keeps what the node enforces, and a row of the node does not leave its group.
func TestFailoverKeepsRules(t *testing.T) {
	s, f, client, _, imported, rows := ruledNode(t, "block")
	alice := asUser("1000")
	if _, err := client.MoveProfiles(alice, &nikopb.MoveRequest{Ids: []int64{rows[1].Id}, GroupId: 1}); code(err) != codes.FailedPrecondition {
		t.Fatal("a node's row left its group", err)
	}
	if _, err := client.Connect(alice, &nikopb.ConnectRequest{ProfileId: rows[0].Id}); err != nil {
		t.Fatal(err)
	}
	before, _ := enforcedIn(t, f.runs())
	s.testRow = func(context.Context, *user, nikoconf.Settings, int64) *nikopb.ProfileTest {
		return &nikopb.ProfileTest{Status: nikopb.ProfileTest_AVAILABLE, PingMs: 50}
	}
	core, release := s.core()
	release()
	u := s.users.opened()[0]
	if !s.switchProfile(u, core, s.runningOf(u), &watchdog{}, time.Now()) {
		t.Fatal("not moved")
	}
	if after, _ := enforcedIn(t, f.runs()); len(before) != 1 || !slices.Equal(before, after) {
		t.Fatal(before, after)
	}
	// a row an older version let out of the group has its node's rules still
	in, err := connectInput(u.store, rows[1].Id, nikoconf.DesktopSettings(), true)
	if err != nil {
		t.Fatal(err)
	}
	_, held, err := s.holdRules(u, rows[1].Id, 1, in.Nodes)
	if err != nil || held.node != imported.NodeId || held.text == "" {
		t.Fatal(held, err)
	}
	s.dropHeld(u, held.slot)
}

// The connected row of a group's choice leaves the subscription while the core goes on through the others: the node's
// new rules come into force, by another of its rows, and the watchdog looks after the node still.
func TestGroupChoiceRowGone(t *testing.T) {
	s, f, client, node, imported, rows := ruledNode(t, "node")
	alice := asUser("1000")
	on := true
	if _, err := client.SaveGroup(alice, &nikopb.Group{Id: imported.GroupId, Name: "n", AutoSelect: &on}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Connect(alice, &nikopb.ConnectRequest{ProfileId: rows[0].Id}); err != nil {
		t.Fatal(err)
	}
	var payload map[string]json.RawMessage
	var served []json.RawMessage
	if json.Unmarshal([]byte(node.base), &payload) != nil || json.Unmarshal(payload["profiles"], &served) != nil {
		t.Fatal(node.base)
	}
	payload["profiles"], _ = json.Marshal(served[len(served)-1:])
	left, _ := json.Marshal(payload)
	node.base = string(left)
	node.serve(t, ownRule{"own:acme", "suffix:acme.example\n", "block"})
	stream, err := client.Refresh(alice, &nikopb.RefreshRequest{NodeId: imported.NodeId})
	lastOf(t, stream, err)
	if _, err = client.ListProfiles(alice, &nikopb.ListProfilesRequest{GroupId: imported.GroupId}); err != nil {
		t.Fatal(err)
	}
	rulesBy(t, "the new rule in force", func() bool {
		actions, _ := enforcedIn(t, f.runs())
		return len(actions) == 1 && strings.HasSuffix(actions[0], "reject")
	})
	rulesBy(t, "the node watched", func() bool {
		u, c, watched, _ := s.watchedRow()
		return u != nil && c.Profile != rows[0].Id && watched.ID() == imported.NodeId
	})
}
