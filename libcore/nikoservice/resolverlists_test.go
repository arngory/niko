package nikoservice

import (
	"context"
	"encoding/json"
	"net"
	"net/url"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"libcore/gittags/gittagstest"
	"libcore/nikoconf"
	"libcore/nikopb"
	"libcore/resolverlists"
	"libcore/resolverlists/resolverstest"
)

// The computer's locale is no country: with no explicit one the lists give nothing, whatever LANG says.
func TestTheComputerHasNoCountryOfItsOwn(t *testing.T) {
	t.Setenv("LANG", "ru_RU.UTF-8")
	t.Setenv("LC_ALL", "ru_RU.UTF-8")
	snapshot, err := resolverlists.ReadSnapshot(resolverstest.Release(3, ruList(t)).Snapshot(), resolverstest.Keys)
	if err != nil {
		t.Fatal(err)
	}
	s := storeServer(t.TempDir())
	s.lists = resolverlists.New(t.TempDir(), resolverstest.Keys, snapshot)
	if got := s.publicResolvers(); got != nil {
		t.Fatalf("%v", got)
	}
}

// ruList is a list with masterdns and slipstream entries for ru, and the global list's, none for de.
func ruList(t *testing.T) []byte {
	entry := func(country, id string, tier string, v4 ...string) map[string]any {
		return map[string]any{
			"asn": []any{64500}, "country": country, "id": id, "operator": id, "filtering": "none", "tier": tier,
			"endpoints": []any{map[string]any{"transport": "udp", "port": 53, "v4": v4, "v6": []string{}}},
			"measurements": []any{map[string]any{"date": "2026-12-05", "masterdns": true, "slipstream": true, "edns": 1232,
				"vantage": map[string]any{"country": country, "kind": "hosting"}}},
		}
	}
	list, err := json.Marshal(map[string]any{"v": 1, "also": map[string]any{}, "resolvers": []any{
		entry("ru", "alpha", "isp", "198.51.100.1"), entry("ru", "beta", "national", "198.51.100.2", "198.51.100.3"),
		entry("global", "gamma", "global", "203.0.113.9"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// The lists' resolvers go to the build for the computer's country, behind its own: masterdns and slipstream; none for a
// country the release has no entries for (the hardcoded fallback stays), none with no release.
func TestPublicResolversOfTheLists(t *testing.T) {
	s := storeServer(t.TempDir())
	s.listsDir = t.TempDir()
	s.country = func() string { return "ru" }
	s.families = func() (bool, bool) { return true, false }
	// no release: nothing
	if got := s.publicResolvers(); got != nil {
		t.Fatalf("%v", got)
	}
	// a snapshot in the build, the way a pinned one is read
	keys := resolverstest.Keys
	snapshot, err := resolverlists.ReadSnapshot(resolverstest.Release(3, ruList(t)).Snapshot(), keys)
	if err != nil {
		t.Fatal(err)
	}
	s = storeServer(t.TempDir())
	s.lists = resolverlists.New(t.TempDir(), keys, snapshot)
	s.country = func() string { return "ru" }
	s.families = func() (bool, bool) { return true, false }
	got := s.publicResolvers()
	want := map[string][]string{
		// the country's entries (a round across them), then the global list's
		"masterdns":  {"198.51.100.1", "198.51.100.2", "203.0.113.9", "198.51.100.3"},
		"slipstream": {"198.51.100.1", "198.51.100.2", "203.0.113.9", "198.51.100.3"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
	s.country = func() string { return "de" }
	if got := s.publicResolvers(); got != nil {
		t.Fatalf("a country the release has no entries for: %v", got)
	}
	// no country known (a service with no locale): nothing, Yandex stays as it was
	for _, country := range []string{"", "C", "POSIX"} {
		s.country = func() string { return country }
		if got := s.publicResolvers(); got != nil {
			t.Fatalf("%q: %v", country, got)
		}
	}
	// the build's input takes them behind the computer's own
	s.country = func() string { return "ru" }
	s.resolvers = func() []string { return []string{"192.0.2.1"} }
	var in nikoconf.Input
	s.inputResolvers(&in)
	if !reflect.DeepEqual(in.Resolvers, []string{"192.0.2.1"}) || !reflect.DeepEqual(in.PublicResolvers, want) {
		t.Fatalf("%v %v", in.Resolvers, in.PublicResolvers)
	}
}

// The check goes through the running core of the user who owns it, once a day, and asks no server otherwise.
func TestResolverListsAreCheckedThroughTheOwnersCoreAlone(t *testing.T) {
	gh := gittagstest.New(t)
	resolverstest.Release(1, ruList(t)).Publish(gh)
	ghURL, _ := url.Parse(gh.URL)

	s := storeServer(t.TempDir())
	var owner atomic.Value
	owner.Store("1000")
	s.daemonOwner = func() string { return owner.Load().(string) }
	var running atomic.Bool
	core := t.Context()
	s.core = func() (context.Context, func()) {
		if !running.Load() {
			return nil, nil
		}
		return core, func() {}
	}
	var dials atomic.Int32
	s.coreDial = func(ctx, through context.Context, network, address string) (net.Conn, error) {
		if through != core || address != ghURL.Host {
			return nil, errCoreStopped
		}
		dials.Add(1)
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	m := resolverlists.New(t.TempDir(), resolverstest.Keys, nil)
	m.Point(gh.Repository, gh.URL, gh.URL)
	s.lists = m
	s.listsDir = "unused"
	s.country = func() string { return "ru" }
	s.families = func() (bool, bool) { return true, true }
	client := serve(t, s)
	// a store of the user "local" (development mode's caller)
	if _, err := client.SaveRule(context.Background(), &nikopb.Rule{Name: "a", Enabled: true, Domains: "example.com", Outbound: -1}); err != nil {
		t.Fatal(err)
	}
	u := s.users.opened()[0]
	asked := func() int {
		v2, v0, raw := gh.Hits()
		return v2 + v0 + raw
	}
	settle := func() { time.Sleep(200 * time.Millisecond) }

	// no core
	s.checkResolverListsSoon(u)
	settle()
	if asked() != 0 || dials.Load() != 0 || !m.Due() {
		t.Fatalf("no core: %d asked, %d dials", asked(), dials.Load())
	}
	// a core, another user's
	running.Store(true)
	s.checkResolverListsSoon(u)
	settle()
	if asked() != 0 || dials.Load() != 0 || !m.Due() {
		t.Fatalf("another user's core: %d asked, %d dials", asked(), dials.Load())
	}
	// the owner's
	owner.Store("local")
	s.checkResolverListsSoon(u)
	deadline := time.Now().Add(20 * time.Second)
	for m.Due() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if m.Due() || dials.Load() == 0 || asked() == 0 {
		t.Fatalf("the owner's core: %d asked, %d dials", asked(), dials.Load())
	}
	// installed, and the next config takes it
	if got := s.publicResolvers(); len(got["masterdns"]) != 4 {
		t.Fatalf("%v", got)
	}
	// once a day: nothing is asked again
	before := asked()
	s.checkResolverListsSoon(u)
	settle()
	if asked() != before {
		t.Fatal("a second check within the day")
	}
}
