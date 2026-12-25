package nikoservice

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"libcore/nikopb"

	"google.golang.org/grpc/codes"
)

// ways are a config's outbounds: tag → server and the outbound it is dialled through.
func ways(t *testing.T, config string) map[string][2]string {
	t.Helper()
	var c struct {
		Outbounds []struct{ Tag, Server, Detour string }
	}
	if err := json.Unmarshal([]byte(config), &c); err != nil {
		t.Fatal(err)
	}
	out := map[string][2]string{}
	for _, o := range c.Outbounds {
		if o.Server != "" {
			out[o.Tag] = [2]string{o.Server, o.Detour}
		}
	}
	return out
}

func chainBean(name string, ids ...int64) string {
	data, _ := json.Marshal(map[string]any{"name": name, "proxies": ids})
	return string(data)
}

func TestChains(t *testing.T) {
	s, f, client := connectedServer(t, t.TempDir())
	alice := asUser("1000")
	stream, err := client.Import(alice, &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: "socks5://192.0.2.1:1080#one\n" +
		"socks5://192.0.2.2:1080#two\nsocks5://192.0.2.3:1080#three\nss://YmFkLWNpcGhlcjpwYXNz@192.0.2.9:8388#bad"}})
	ids := lastOf(t, stream, err).Ids
	if len(ids) != 4 {
		t.Fatal(ids)
	}
	one, two, three, bad := ids[0], ids[1], ids[2], ids[3]
	save := func(id int64, bean string) (*nikopb.Profile, error) {
		return client.SaveProfile(alice, &nikopb.Profile{Id: id, Type: "chain", BeanJson: bean})
	}
	saved := func(id int64, bean string) int64 {
		t.Helper()
		p, err := save(id, bean)
		if err != nil {
			t.Fatal(err)
		}
		return p.Id
	}
	connect := func(id int64) map[string][2]string {
		t.Helper()
		if _, err := client.Connect(alice, &nikopb.ConnectRequest{ProfileId: id}); err != nil {
			t.Fatal(err)
		}
		return ways(t, f.runs())
	}

	for what, bean := range map[string]string{
		"one hop":     chainBean("x", one),
		"none":        chainBean("x"),
		"not there":   chainBean("x", one, 999),
		"twice":       chainBean("x", one, two, one),
		"not a field": `{"name":"x","proxy":[1,2]}`,
	} {
		if _, err := save(0, bean); code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v", what, err)
		}
	}
	pair := saved(0, chainBean("pair", one, two))
	if got, err := client.GetProfile(alice, &nikopb.ProfileId{Id: pair}); err != nil || got.Name != "pair" || got.Address != "" {
		t.Fatal(got, err)
	}
	// the first is dialled, the traffic leaves from the last
	if got := connect(pair); got["proxy"] != [2]string{"192.0.2.2", fmt.Sprintf("g-%d", one)} || got[fmt.Sprintf("g-%d", one)] != [2]string{"192.0.2.1", ""} {
		t.Fatal(got)
	}
	outer := saved(0, chainBean("outer", three, pair))
	if got := connect(outer); len(got) != 3 {
		t.Fatal(got)
	}
	if _, err = save(pair, chainBean("pair", one, outer)); code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "itself") {
		t.Error("a loop: ", err)
	}

	// a chain has no server to ping
	tests, err := client.TestProfiles(alice, &nikopb.TestRequest{Ids: []int64{pair}})
	if r := lastTest(t, tests, err); r.Status != nikopb.ProfileTest_UNTESTED || r.Error != errChainPing {
		t.Error(r)
	}

	// a rule's traffic through a chain
	rule, err := client.SaveRule(alice, &nikopb.Rule{Name: "r", Enabled: true, Domains: "domain:example.org", Outbound: pair})
	if err != nil {
		t.Fatal(err)
	}
	if got := connect(three); got[fmt.Sprintf("c-%d-%d", pair, two)][0] != "192.0.2.2" {
		t.Error(got)
	}

	// a hop the core does not take keeps its chain out of a group's choice, and never makes it shorter
	broken := saved(0, chainBean("broken", one, bad))
	f.set(nil, takenByCore(s))
	on := true
	if _, err = client.SaveGroup(alice, &nikopb.Group{Id: 1, AutoSelect: &on}); err != nil {
		t.Fatal(err)
	}
	connect(three)
	got := members(t, f.runs())
	slices.Sort(got)
	if want := []int64{one, two, three, pair, outer}; !slices.Equal(got, want) {
		t.Error("the choice: ", got, want)
	}
	if strings.Contains(f.runs(), fmt.Sprintf("c-%d-", broken)) {
		t.Error("the broken chain")
	}
	f.set(nil, nil)

	// a hop deleted: the chain does not connect without it, is not among the choice, and its rule is left out
	if _, err = client.DeleteProfiles(alice, &nikopb.ProfileIds{Ids: []int64{one, bad}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{pair, outer} {
		if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: id}); code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "«pair»") {
			t.Error(err)
		}
	}
	if _, err = client.ExportConfig(alice, &nikopb.ProfileId{Id: pair}); code(err) != codes.FailedPrecondition {
		t.Error(err)
	}
	connect(three)
	if got = members(t, f.runs()); !slices.Equal(got, []int64{two, three}) {
		t.Error("the choice: ", got)
	}
	rule.Enabled = false
	if _, err = client.SaveRule(alice, rule); err != nil {
		t.Fatal(err)
	}
	saved(pair, chainBean("pair", two, three))
	connect(outer2(t, client, alice, outer, two, three))
}

// outer2 mends the outer chain by naming its profiles anew.
func outer2(t *testing.T, client nikopb.NikoServiceClient, ctx context.Context, id int64, hops ...int64) int64 {
	t.Helper()
	p, err := client.SaveProfile(ctx, &nikopb.Profile{Id: id, Type: "chain", BeanJson: chainBean("outer", hops...)})
	if err != nil {
		t.Fatal(err)
	}
	return p.Id
}

// A rule's traffic goes through the hops of its own profile's group, whatever group is connected, in the export too; with
// the hop gone nothing connects past it. A chain that starts with the connected profile is dialled through it.
func TestRuleThroughAnotherGroup(t *testing.T) {
	s, f, client := connectedServer(t, t.TempDir())
	alice := asUser("1000")
	stream, err := client.Import(alice, &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: "socks5://192.0.2.1:1080#one\n" +
		"socks5://192.0.2.2:1080#other\nsocks5://192.0.2.3:1080#front\nsocks5://192.0.2.4:1080#landing"}})
	ids := lastOf(t, stream, err).Ids
	one, other, front, landing := ids[0], ids[1], ids[2], ids[3]
	hopped, err := client.SaveGroup(alice, &nikopb.Group{Name: "hopped", FrontProxy: &front, LandingProxy: &landing})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.MoveProfiles(alice, &nikopb.MoveRequest{GroupId: hopped.Id, Ids: []int64{other}}); err != nil {
		t.Fatal(err)
	}
	rule, err := client.SaveRule(alice, &nikopb.Rule{Name: "r", Enabled: true, Domains: "domain:example.org", Outbound: other})
	if err != nil {
		t.Fatal(err)
	}
	f.set(nil, takenByCore(s))
	want := map[string][2]string{
		"proxy":                                {"192.0.2.1", ""},
		fmt.Sprintf("c-%d-%d", other, landing): {"192.0.2.4", fmt.Sprintf("c-%d-%d", other, other)},
		fmt.Sprintf("c-%d-%d", other, other):   {"192.0.2.2", fmt.Sprintf("g-%d", front)},
		fmt.Sprintf("g-%d", front):             {"192.0.2.3", ""},
	}
	connect := func() (map[string][2]string, error) {
		if _, err := client.Connect(alice, &nikopb.ConnectRequest{ProfileId: one}); err != nil {
			return nil, err
		}
		return ways(t, f.runs()), nil
	}
	if got, err := connect(); err != nil || !maps.Equal(got, want) {
		t.Fatal(got, err)
	}
	if exported, err := client.ExportConfig(alice, &nikopb.ProfileId{Id: one}); err != nil || !maps.Equal(ways(t, exported.Config), want) {
		t.Fatal(exported, err)
	}
	// its server is not to see this address: no ping past the front one
	tests, err := client.TestProfiles(alice, &nikopb.TestRequest{Ids: []int64{other}})
	if r := lastTest(t, tests, err); r.Status != nikopb.ProfileTest_UNTESTED || r.Error != errHopPing {
		t.Error(r)
	}

	pair, err := client.SaveProfile(alice, &nikopb.Profile{Type: "chain", BeanJson: chainBean("pair", one, landing)})
	if err != nil {
		t.Fatal(err)
	}
	rule.Outbound = pair.Id
	if rule, err = client.SaveRule(alice, rule); err != nil {
		t.Fatal(err)
	}
	if got, err := connect(); err != nil || got[fmt.Sprintf("c-%d-%d", pair.Id, landing)] != [2]string{"192.0.2.4", "proxy"} {
		t.Fatal(got, err)
	}

	rule.Outbound = other
	if _, err = client.SaveRule(alice, rule); err != nil {
		t.Fatal(err)
	}
	if _, err = client.DeleteProfiles(alice, &nikopb.ProfileIds{Ids: []int64{front}}); err != nil {
		t.Fatal(err)
	}
	if _, err = connect(); code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "«hopped»") {
		t.Error(err)
	}
}

// The best profile of a group whose hops are among its profiles: each of them goes through the other alone.
func TestBestAmongHops(t *testing.T) {
	s, f, client := connectedServer(t, t.TempDir())
	alice := asUser("1000")
	stream, err := client.Import(alice, &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: "socks5://192.0.2.1:1080#one\n" +
		"socks5://192.0.2.2:1080#front\nsocks5://192.0.2.3:1080#landing"}})
	ids := lastOf(t, stream, err).Ids
	on := true
	if _, err = client.SaveGroup(alice, &nikopb.Group{Id: 1, AutoSelect: &on, FrontProxy: &ids[1], LandingProxy: &ids[2]}); err != nil {
		t.Fatal(err)
	}
	f.set(nil, takenByCore(s))
	if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: ids[0]}); err != nil {
		t.Fatal(err)
	}
	got := ways(t, f.runs())
	if want := fmt.Sprintf("g-%d", ids[1]); got[fmt.Sprintf("c-%d-%d", ids[2], ids[2])][1] != want {
		t.Error(got)
	}
}

func TestGroupHops(t *testing.T) {
	w := newWatched(t)
	alice := asUser("1000")
	stream, err := w.client.Import(alice, &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: "socks5://192.0.2.1:1080#one\n" +
		"socks5://192.0.2.2:1080#front\nsocks5://192.0.2.3:1080#landing"}})
	ids := lastOf(t, stream, err).Ids
	one, front, landing, none := ids[0], ids[1], ids[2], int64(0)
	hops, err := w.client.SaveGroup(alice, &nikopb.Group{Name: "hops"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.client.MoveProfiles(alice, &nikopb.MoveRequest{GroupId: hops.Id, Ids: []int64{front, landing}}); err != nil {
		t.Fatal(err)
	}
	pair, err := w.client.SaveProfile(alice, &nikopb.Profile{GroupId: hops.Id, Type: "chain", BeanJson: chainBean("pair", front, landing)})
	if err != nil {
		t.Fatal(err)
	}
	missing := int64(999)
	for what, g := range map[string]*nikopb.Group{
		"not there": {Id: 1, FrontProxy: &missing},
		"a chain":   {Id: 1, LandingProxy: &pair.Id},
		"the same":  {Id: 1, FrontProxy: &front, LandingProxy: &front},
	} {
		if _, err = w.client.SaveGroup(alice, g); code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v", what, err)
		}
	}
	if _, err = w.client.SaveGroup(alice, &nikopb.Group{Id: 1, FrontProxy: &front, LandingProxy: &landing}); err != nil {
		t.Fatal(err)
	}
	connect := func() map[string][2]string {
		t.Helper()
		if _, err := w.client.Connect(alice, &nikopb.ConnectRequest{ProfileId: one}); err != nil {
			t.Fatal(err)
		}
		return ways(t, w.f.runs())
	}
	through := func(got map[string][2]string) []string {
		var servers []string
		for tag := "proxy"; tag != ""; tag = got[tag][1] {
			servers = append(servers, got[tag][0])
		}
		return servers
	}
	if got := through(connect()); !slices.Equal(got, []string{"192.0.2.3", "192.0.2.1", "192.0.2.2"}) {
		t.Fatal(got)
	}
	// a window of an older API renames the group and leaves the rest; the store opened again has it
	if g, err := w.client.SaveGroup(alice, &nikopb.Group{Id: 1, Name: "named"}); err != nil || g.GetFrontProxy() != front || g.GetLandingProxy() != landing {
		t.Fatal(g, err)
	}

	// one deleted: refused until the group says otherwise; its name may be changed meanwhile
	if _, err = w.client.DeleteProfiles(alice, &nikopb.ProfileIds{Ids: []int64{front}}); err != nil {
		t.Fatal(err)
	}
	if _, err = w.client.Connect(alice, &nikopb.ConnectRequest{ProfileId: one}); code(err) != codes.FailedPrecondition {
		t.Error("the front one gone: ", err)
	}
	if _, err = w.client.SaveGroup(alice, &nikopb.Group{Id: 1, Name: "again"}); err != nil {
		t.Error(err)
	}
	if _, err = w.client.SaveGroup(alice, &nikopb.Group{Id: 1, FrontProxy: &none}); err != nil {
		t.Fatal(err)
	}
	if got := through(connect()); !slices.Equal(got, []string{"192.0.2.3", "192.0.2.1"}) {
		t.Fatal(got)
	}

	// a node's row as a hop: connects, and is in no exported config
	row := w.others()[0]
	if _, err = w.client.SaveGroup(alice, &nikopb.Group{Id: 1, LandingProxy: &none, FrontProxy: &row}); err != nil {
		t.Fatal(err)
	}
	connect()
	if _, err = w.client.ExportConfig(alice, &nikopb.ProfileId{Id: one}); code(err) != codes.FailedPrecondition {
		t.Error("a node's row before the group: ", err)
	}
	if _, err = w.client.SaveGroup(alice, &nikopb.Group{Id: 1, FrontProxy: &none}); err != nil {
		t.Fatal(err)
	}
	over, err := w.client.SaveProfile(alice, &nikopb.Profile{Type: "chain", BeanJson: chainBean("over the node", row, one)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.client.Connect(alice, &nikopb.ConnectRequest{ProfileId: over.Id}); err != nil {
		t.Error(err)
	}
	if _, err = w.client.ExportConfig(alice, &nikopb.ProfileId{Id: over.Id}); code(err) != codes.FailedPrecondition {
		t.Error("a node's row in a chain: ", err)
	}
	if _, err = w.client.ShareProfile(alice, &nikopb.ProfileId{Id: over.Id}); code(err) != codes.Unimplemented {
		t.Error("a chain has no link: ", err)
	}
}

func lastTest(t *testing.T, stream nikopb.NikoService_TestProfilesClient, err error) *nikopb.ProfileTest {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	var last *nikopb.ProfileTest
	for {
		p, err := stream.Recv()
		if err != nil {
			return last
		}
		if p.Test != nil {
			last = p.Test
		}
	}
}

// The choice of the best is the connected profile's group's own, whatever groups the rules' profiles are of: with a rule to
// a profile of an earlier group, one member the core does not take is left out as without it, and that group's setting is
// not the connection's.
func TestChoiceBesideARulesGroup(t *testing.T) {
	s, f, client := connectedServer(t, t.TempDir())
	alice := asUser("1000")
	stream, err := client.Import(alice, &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: "socks5://192.0.2.7:1080#ruled\n" +
		"socks5://192.0.2.1:1080#one\nss://YmFkLWNpcGhlcjpwYXNz@192.0.2.9:8388#bad\nsocks5://192.0.2.2:1080#two"}})
	ids := lastOf(t, stream, err).Ids
	on, off := true, false
	group, err := client.SaveGroup(alice, &nikopb.Group{Name: "best", AutoSelect: &on})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.MoveProfiles(alice, &nikopb.MoveRequest{GroupId: group.Id, Ids: ids[1:]}); err != nil {
		t.Fatal(err)
	}
	if _, err = client.SaveRule(alice, &nikopb.Rule{Name: "r", Enabled: true, Domains: "domain:example.org", Outbound: ids[0]}); err != nil {
		t.Fatal(err)
	}
	f.set(nil, takenByCore(s))
	connect := func() *nikopb.Connection {
		t.Helper()
		if _, err := client.Connect(alice, &nikopb.ConnectRequest{ProfileId: ids[1]}); err != nil {
			t.Fatal(err)
		}
		info, err := client.GetInfo(alice, &nikopb.GetInfoRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return info.Connection
	}
	if c := connect(); !c.AutoSelect {
		t.Error("the group's choice is not said", c)
	}
	if got := members(t, f.runs()); !slices.Equal(got, []int64{ids[1], ids[3]}) {
		t.Error(got, ids)
	}
	group.AutoSelect = &off
	if _, err = client.SaveGroup(alice, group); err != nil {
		t.Fatal(err)
	}
	if _, err = client.SaveGroup(alice, &nikopb.Group{Id: 1, AutoSelect: &on}); err != nil {
		t.Fatal(err)
	}
	if c := connect(); c.AutoSelect {
		t.Error("the choice of a rule's group is taken for the connection's", c)
	}
}
