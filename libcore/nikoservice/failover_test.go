package nikoservice

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"libcore/nikoconf"
	"libcore/nikopb"
	"libcore/nikoray"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/service"

	"google.golang.org/grpc/codes"
)

// row is a profile of the watched node by its key.
func (w *watched) row(key string) int64 {
	w.t.Helper()
	node, err := w.u.store.Node(w.id)
	if err != nil || node.ProfileIDs[key] == 0 {
		w.t.Fatal("no row", key, err)
	}
	return node.ProfileIDs[key]
}

func (w *watched) connectedTo() *nikopb.Connection {
	w.t.Helper()
	info, err := w.client.GetInfo(asUser("1000"), &nikopb.GetInfoRequest{})
	if err != nil {
		w.t.Fatal(err)
	}
	return info.Connection
}

// tests makes the profiles' tests answer: ms by profile, none: it does not work.
func (w *watched) tests(ms map[int64]int32) *[]int64 {
	var mu sync.Mutex
	asked := &[]int64{}
	w.s.testRow = func(_ context.Context, _ *user, _ nikoconf.Settings, id int64) *nikopb.ProfileTest {
		mu.Lock()
		defer mu.Unlock()
		*asked = append(*asked, id)
		if ms[id] == 0 {
			return testFailed("timeout")
		}
		return &nikopb.ProfileTest{Status: nikopb.ProfileTest_AVAILABLE, PingMs: ms[id]}
	}
	return asked
}

// others are the node's profiles but the connected one.
func (w *watched) others() []int64 {
	w.t.Helper()
	node, err := w.u.store.Node(w.id)
	if err != nil {
		w.t.Fatal(err)
	}
	var ids []int64
	for _, id := range node.ProfileIDs {
		if id != w.connectedTo().ProfileId {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	if len(ids) < 2 {
		w.t.Fatalf("%d other profiles of the node: the test needs two", len(ids))
	}
	return ids
}

// The profile fails with current credentials: the node's others are tested, the quickest that works is connected and,
// where the failed one was selected, selected. A profile that failed is not tried again at once.
func TestFailover(t *testing.T) {
	w := newWatched(t)
	failed := w.connectedTo().ProfileId
	if err := w.u.store.Select(failed); err != nil {
		t.Fatal(err)
	}
	others := w.others()
	slow, quick := others[0], others[1]
	asked := w.tests(map[int64]int32{slow: 300, quick: 80})
	w.run(5 * time.Minute)
	if len(*asked) != 0 {
		t.Fatal("tested while the profile works")
	}
	w.works = false
	w.run(testEvery - 4*time.Minute)
	if now := w.connectedTo(); now.ProfileId != quick || w.u.store.Selected() != quick {
		t.Fatalf("connected %d, selected %d, want %d", now.ProfileId, w.u.store.Selected(), quick)
	}
	if slices.Contains(*asked, failed) {
		t.Fatal("the failed profile was tested")
	}
	p, err := w.u.store.Profile(slow)
	if err != nil || p.Test == nil || p.Test.Ping != 300 {
		t.Fatal("the tests' results are not with the profiles", p.Test, err)
	}
	// the new one works no more either: back to none that failed in the last 10 minutes
	*asked = nil
	w.run(7 * time.Minute)
	if slices.Contains(*asked, failed) || slices.Contains(*asked, quick) {
		t.Fatalf("tested %v, of which %d and %d failed just now", *asked, failed, quick)
	}
}

// Where the node answers straight, a quicker way through a relay is not taken; where it does not, it is.
func TestFailoverStraightFirst(t *testing.T) {
	for _, straight := range []bool{true, false} {
		w := newWatched(t)
		var payload, relayed map[string]any
		if err := errors.Join(json.Unmarshal([]byte(w.node.payload), &payload),
			json.Unmarshal([]byte(golden(t, "payloads/relays/payload.json")), &relayed)); err != nil {
			t.Fatal(err)
		}
		payload["relays"] = relayed["relays"].([]any)[:1]
		first := payload["profiles"].([]any)[0].(map[string]any)
		first["via"] = []string{"ru-1"}
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		slow := w.others()[0]
		w.node.payload = string(data)
		if _, _, _, err = w.s.updateNode(context.Background(), w.u, w.id); err != nil {
			t.Fatal(err)
		}
		node, err := w.u.store.Node(w.id)
		if err != nil {
			t.Fatal(err)
		}
		through := node.ProfileIDs[nikoray.ViaKey(strconv.Itoa(int(first["svc"].(float64))), "ru-1")]
		if through == 0 {
			t.Fatal("no row through the relay: ", node.ProfileIDs)
		}
		ms, want := map[int64]int32{through: 80}, through
		if straight {
			ms[slow], want = 300, slow
		}
		w.tests(ms)
		w.works = false
		w.run(2 * time.Minute)
		if now := w.connectedTo(); now.ProfileId != want {
			t.Errorf("straight %v: connected %d, want %d", straight, now.ProfileId, want)
		}
	}
}

// Nothing is moved where no other works, where the setting is off, where the user picked another during the tests, and
// where the daemon knows no caller to start the core for.
func TestFailoverStays(t *testing.T) {
	for name, set := range map[string]func(w *watched, others []int64){
		"none works": func(w *watched, others []int64) { w.tests(nil) },
		"off": func(w *watched, others []int64) {
			w.tests(map[int64]int32{others[0]: 50})
			if _, err := w.client.UpdateSettings(asUser("1000"), &nikopb.SettingsUpdate{
				Settings: &nikopb.Settings{}, Fields: []string{"raycontrol_auto_switch"}}); err != nil {
				w.t.Fatal(err)
			}
		},
		"picked another": func(w *watched, others []int64) {
			w.s.testRow = func(context.Context, *user, nikoconf.Settings, int64) *nikopb.ProfileTest {
				_ = w.u.store.Select(others[1])
				return &nikopb.ProfileTest{Status: nikopb.ProfileTest_AVAILABLE, PingMs: 50}
			}
		},
		"no caller known": func(w *watched, others []int64) {
			w.tests(map[int64]int32{others[0]: 50})
			w.refuse(errors.New("no route"))
			w.u.rules.mu.Lock()
			w.u.rules.caller = nil
			w.u.rules.mu.Unlock()
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWatched(t)
			failed := w.connectedTo().ProfileId
			set(w, w.others())
			w.works = false
			w.run(4 * time.Minute)
			if now := w.connectedTo(); now.ProfileId != failed {
				t.Fatalf("moved to %d", now.ProfileId)
			}
			w.expect("password1", 1)
		})
	}
}

func number(id int64) string { return strconv.FormatInt(id, 10) }

// fakeOutbounds are a core's outbounds of which the first is a choice at chosen.
type fakeOutbounds struct {
	adapter.OutboundManager
	chosen string
}

type fakeChoice struct {
	adapter.Outbound
	tag string
	of  *fakeOutbounds
}

func (f *fakeOutbounds) Outbound(tag string) (adapter.Outbound, bool) {
	return &fakeChoice{tag: tag, of: f}, tag == nikoconf.AutoGroupTag
}
func (c *fakeChoice) Tag() string                      { return c.tag }
func (c *fakeChoice) Selected(string) adapter.Outbound { return &fakeChoice{tag: c.of.chosen} }

// members are the profiles of a config's choice.
func members(t *testing.T, config string) []int64 {
	t.Helper()
	var read struct {
		Outbounds []struct {
			Type, Tag string
			Outbounds []string
		}
	}
	if err := json.Unmarshal([]byte(config), &read); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, o := range read.Outbounds {
		if o.Type == "urltest" && o.Tag == nikoconf.AutoGroupTag {
			for _, tag := range o.Outbounds {
				ids = append(ids, nikoconf.AutoMember(tag))
			}
		}
	}
	slices.Sort(ids)
	return ids
}

// What a computer cannot use is not among the choice, and the rest is connected; it is refused only where it is the one
// asked for.
func TestGroupChoiceLeavesOut(t *testing.T) {
	s, f, client := connectedServer(t, t.TempDir())
	alice := asUser("1000")
	stream, err := client.Import(alice, &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: "socks5://192.0.2.1:1080#one\n" +
		pluginLink + "\nsocks5://192.0.2.2:1080#two"}})
	added := lastOf(t, stream, err).Ids
	if len(added) != 3 {
		t.Fatal(added)
	}
	on := true
	if _, err = client.SaveGroup(alice, &nikopb.Group{Id: 1, AutoSelect: &on}); err != nil {
		t.Fatal(err)
	}
	if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: added[0]}); err != nil {
		t.Fatal(err)
	}
	if got := members(t, f.runs()); !slices.Equal(got, []int64{added[0], added[2]}) {
		t.Fatal(got, added)
	}
	if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: added[1]}); code(err) != codes.Unimplemented {
		t.Fatal(err)
	}
	// one a rule sends its traffic to is not left out with its rule: refused
	rule, err := client.SaveRule(alice, &nikopb.Rule{Name: "to the plugin's", Enabled: true, Domains: "example.org", Outbound: added[1]})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: added[0]}); code(err) != codes.Unimplemented {
		t.Fatal("connected without the rule", err)
	}
	if _, err = client.DeleteRules(alice, &nikopb.RuleIds{Ids: []int64{rule.Id}}); err != nil {
		t.Fatal(err)
	}
	// a profile's own test takes it alone
	u := s.users.opened()[0]
	in, err := connectInput(u.store, added[0], nikoconf.DesktopSettings(), true)
	if err != nil || len(in.Profiles) != 1 {
		t.Fatal(len(in.Profiles), err)
	}
}

// A group whose best profile the core chooses: all its profiles in the config, the one it is at told, and the windows
// when it moves; the credentials of all its rows are watched; no move of the daemon's own.
func TestGroupChoice(t *testing.T) {
	w := newWatched(t)
	w.s.takesConfig = func(string) error { return nil }
	alice := asUser("1000")
	first := w.connectedTo().ProfileId
	others := w.others()
	groups, err := w.client.ListGroups(alice, &nikopb.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	var group *nikopb.Group
	for _, g := range groups.Groups {
		if g.NodeId == w.id {
			group = g
		}
	}
	if group == nil || group.AutoSelect == nil || *group.AutoSelect {
		t.Fatal("the node's group", group)
	}
	on := true
	group.AutoSelect = &on
	if group, err = w.client.SaveGroup(alice, group); err != nil || !*group.AutoSelect {
		t.Fatal(group, err)
	}
	// a window of an older API leaves it as it is
	group.AutoSelect = nil
	if group, err = w.client.SaveGroup(alice, group); err != nil || !*group.AutoSelect {
		t.Fatal(group, err)
	}
	if w.connectedTo().AutoSelect {
		t.Fatal("in force before the next Connect")
	}
	if _, err = w.client.Connect(alice, &nikopb.ConnectRequest{ProfileId: first}); err != nil {
		t.Fatal(err)
	}
	config := w.f.runs()
	if got := members(t, config); !slices.Equal(got, slices.Sorted(slices.Values(append([]int64{first}, others...)))) {
		t.Fatal("not the whole group in the config", got)
	}

	// another row's credential is the group's too, not the asked one's alone
	node, err := w.u.store.Node(w.id)
	if err != nil {
		t.Fatal(err)
	}
	c := w.s.runningOf(w.u)
	if _, key := rowOf(w.u.store, first); c.Links != linksSum(node, "") || c.Links == linksSum(node, key) {
		t.Fatal("the credentials of one row are watched, not the group's")
	}

	outbounds := &fakeOutbounds{chosen: "g-" + number(others[0])}
	core := w.s.core
	w.s.core = func() (context.Context, func()) {
		ctx, release := core()
		if ctx != nil {
			ctx = service.ContextWith[adapter.OutboundManager](ctx, outbounds)
		}
		return ctx, release
	}
	if now := w.connectedTo(); !now.AutoSelect || now.ProfileId != first || now.ThroughId != others[0] {
		t.Fatal(now)
	}
	watch, _ := w.u.feed.subscribe()
	defer w.u.feed.unsubscribe(watch)
	w.s.watchChoice(w.w)
	outbounds.chosen = "c-" + number(others[1]) + "-7"
	w.s.watchChoice(w.w)
	w.s.watchChoice(w.w)
	moved := 0
	for len(watch.changes) > 0 {
		if (<-watch.changes).Kind == nikopb.Change_CONNECTION {
			moved++
		}
	}
	if now := w.connectedTo(); moved != 2 || now.ThroughId != others[1] {
		t.Fatal(moved, now)
	}

	asked := w.tests(map[int64]int32{others[0]: 50})
	w.works = false
	w.run(8 * time.Minute)
	if len(*asked) != 0 || w.connectedTo().ProfileId != first {
		t.Fatal("the daemon moved a group the core chooses in")
	}
}

// The choice of a core that runs: the one whose test answered, not the first of the list.
func TestChosenTagOfACore(t *testing.T) {
	answers := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	defer answers.Close()
	ctx, stop := context.WithCancel(service.ExtendContext(include.Context(context.Background())))
	defer stop()
	var options option.Options
	if err := options.UnmarshalJSONContext(ctx, []byte(`{"log": {"disabled": true}, "outbounds": [
		{"type": "urltest", "tag": "proxy", "outbounds": ["g-4", "c-9-3"], "url": "`+answers.URL+`"},
		{"type": "socks", "tag": "g-4", "server": "127.0.0.1", "server_port": 1},
		{"type": "direct", "tag": "c-9-3"}]}`)); err != nil {
		t.Fatal(err)
	}
	core, err := box.New(box.Options{Context: ctx, Options: options})
	if err != nil {
		t.Fatal(err)
	}
	defer core.Close()
	if err = core.Start(); err != nil {
		t.Fatal(err)
	}
	rulesBy(t, "the one that answers", func() bool { return nikoconf.AutoMember(chosenTag(ctx)) == 9 })
}
