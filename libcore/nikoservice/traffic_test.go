package nikoservice

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"libcore/nikopb"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/trafficcontrol"
	"github.com/sagernet/sing/service"

	"google.golang.org/grpc/codes"
)

type taggedOutbound struct {
	adapter.Outbound
	tag string
}

func (o taggedOutbound) Tag() string  { return o.tag }
func (o taggedOutbound) Type() string { return "test" }

// carry opens a connection through the outbounds and sends up and down over it; its end closes it.
func carry(t *testing.T, m *trafficcontrol.Manager, up, down int, tags ...string) net.Conn {
	t.Helper()
	near, far := net.Pipe()
	var chain []adapter.Outbound
	for _, tag := range tags {
		chain = append(chain, taggedOutbound{tag: tag})
	}
	conn := m.RoutedConnection(context.Background(), near, adapter.InboundContext{OutboundChain: chain}, nil, chain[0])
	send(t, conn, far, up, down)
	return conn
}

func send(t *testing.T, conn, far net.Conn, up, down int) {
	t.Helper()
	ended := make(chan error, 1)
	go func() {
		_, err := far.Write(make([]byte, up))
		if err == nil {
			_, err = io.CopyN(io.Discard, far, int64(down))
		}
		ended <- err
	}()
	if _, err := io.ReadFull(conn, make([]byte, up)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(make([]byte, down)); err != nil {
		t.Fatal(err)
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}

func TestTraffic(t *testing.T) {
	w := newWatched(t)
	alice := asUser("1000")
	profile := w.connectedTo().ProfileId
	// the first of the others has the same config, which is the same core here
	other := w.others()[1]
	managers := map[context.Context]context.Context{}
	core := w.s.core
	w.s.core = func() (context.Context, func()) {
		ctx, release := core()
		if ctx == nil {
			return nil, nil
		}
		if managers[ctx] == nil {
			with := service.ContextWithDefaultRegistry(ctx)
			service.MustRegisterPtr(with, trafficcontrol.NewManager())
			managers[ctx] = with
		}
		return managers[ctx], release
	}
	manager := func() *trafficcontrol.Manager {
		return service.PtrFromContext[trafficcontrol.Manager](w.s.watchedCore())
	}
	counter := &trafficCounter{}
	now := time.Unix(1_800_000_000, 0)
	step := func(after time.Duration) {
		now = now.Add(after)
		w.s.trafficStep(counter, now)
	}
	expect := func(what string, id, up, down int64) {
		t.Helper()
		list, err := w.client.ListProfiles(alice, &nikopb.ListProfilesRequest{})
		if err != nil {
			t.Fatal(err)
		}
		one, err := w.client.GetProfile(alice, &nikopb.ProfileId{Id: id})
		if err != nil || one.Up != up || one.Down != down {
			t.Fatalf("%s: %d up, %d down, %v", what, one.GetUp(), one.GetDown(), err)
		}
		for _, p := range list.Profiles {
			if p.Id == id && (p.Up != up || p.Down != down) {
				t.Fatalf("%s: %d up, %d down in the list", what, p.Up, p.Down)
			}
		}
	}
	stored := func(id int64) int64 {
		p, err := w.u.store.Profile(id)
		if err != nil {
			t.Fatal(err)
		}
		return p.Traffic.Up
	}

	m := manager()
	open := carry(t, m, 100, 1000, "proxy")
	// what went before the counter saw the core is counted too; a rule's profile has its own, direct is nobody's
	carry(t, m, 10, 20, "proxy").Close()
	carry(t, m, 3, 4, "g-"+number(other)).Close()
	carry(t, m, 500, 500, "direct")
	step(0)
	step(countEvery)
	expect("connected", profile, 110, 1020)
	expect("a rule's", other, 3, 4)
	if stored(profile) != 0 {
		t.Fatal("written at each step")
	}
	open.Close()
	step(trafficSaveEvery)
	step(countEvery)
	expect("its end counts nothing again", profile, 110, 1020)
	if stored(profile) != 110 {
		t.Fatal("not saved", stored(profile))
	}

	// off: what goes then is not counted later either
	set := func(on bool) {
		t.Helper()
		if _, err := w.client.UpdateSettings(alice, &nikopb.SettingsUpdate{Settings: &nikopb.Settings{ProfileTrafficStatistics: on},
			Fields: []string{"profile_traffic_statistics"}}); err != nil {
			t.Fatal(err)
		}
	}
	set(false)
	carry(t, m, 1, 1, "proxy")
	step(countEvery)
	set(true)
	step(countEvery)
	expect("off", profile, 110, 1020)

	// the core ends between two steps, and another one starts: the first one's last bytes are counted, and saved
	carry(t, m, 7, 7, "proxy").Close()
	if _, err := w.client.Connect(alice, &nikopb.ConnectRequest{ProfileId: other}); err != nil {
		t.Fatal(err)
	}
	if manager() == m {
		t.Fatal("the same core")
	}
	carry(t, manager(), 40, 50, "proxy")
	step(countEvery)
	expect("the core that ended", profile, 117, 1027)
	expect("the one after it", other, 43, 54)
	if stored(profile) != 117 {
		t.Fatal("not saved at the core's end")
	}

	// a group's choice: the member it took, not the one asked for
	counter.auto = true
	carry(t, manager(), 5, 6, "proxy", "c-"+number(profile)+"-0")
	carry(t, manager(), 9, 9, "proxy")
	step(countEvery)
	expect("the choice's", profile, 122, 1033)
	expect("not the asked one's", other, 43, 54)

	// forgotten, saved or not, for its group alone
	p, err := w.client.GetProfile(alice, &nikopb.ProfileId{Id: profile})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.client.ClearTraffic(alice, &nikopb.GroupId{Id: 1}); err != nil {
		t.Fatal(err)
	}
	expect("another group's", profile, 122, 1033)
	if _, err = w.client.ClearTraffic(alice, &nikopb.GroupId{Id: p.GroupId}); err != nil {
		t.Fatal(err)
	}
	expect("cleared", profile, 0, 0)
	step(countEvery)
	expect("nothing comes back", profile, 0, 0)
	if _, err = w.client.ClearTraffic(alice, &nikopb.GroupId{Id: 999}); code(err) != codes.NotFound {
		t.Fatal(err)
	}
}
