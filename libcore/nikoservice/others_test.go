package nikoservice

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"libcore/nikopb"
	"libcore/nikoray"
	"libcore/rayapi"
	"libcore/raysub"

	"google.golang.org/grpc/codes"
)

// ownAddresses plays this computer's interfaces: a loopback, a private and a global address of each family.
func ownAddresses(t *testing.T) {
	t.Helper()
	before := interfaceAddrs
	t.Cleanup(func() { interfaceAddrs = before })
	interfaceAddrs = func() ([]net.Addr, error) {
		var addrs []net.Addr
		for _, cidr := range []string{"127.0.0.1/8", "192.168.1.5/24", "198.51.100.7/24", "::1/128", "2001:db8:5::7/64"} {
			ip, network, err := net.ParseCIDR(cidr)
			if err != nil {
				return nil, err
			}
			addrs = append(addrs, &net.IPNet{IP: ip, Mask: network.Mask})
		}
		return addrs, nil
	}
}

// Each socket the daemon opens for another user than its owner: to an address out there alone, as the dial names it
// (an IPv4 address inside an IPv6 one as that one), none of this computer's own, global or not; none at all while
// the owner's core runs. The owner's are the owner's own.
func TestOthersSocket(t *testing.T) {
	ownAddresses(t)
	s := storeServer(t.TempDir())
	owner := "1000"
	s.daemonOwner = func() string { return owner }
	core := &fakeCore{}
	s.coreState = core.state
	u, err := s.users.openDir(s.users.dirOf("local"))
	if err != nil {
		t.Fatal(err)
	}
	control := s.subscriptionControl(u)
	node := s.nodeDial(u)
	for address, want := range map[string]error{
		"203.0.113.9:443": nil, "192.0.2.53:53": nil, "[2001:db8::1]:443": nil, "[::ffff:203.0.113.9]:443": nil,
		// this computer's neighbours on a network of global addresses are out there
		"198.51.100.8:443": nil, "[2001:db8:5::8]:443": nil,

		"127.0.0.1:80": errOthersAddress, "127.8.8.8:80": errOthersAddress, "[::1]:80": errOthersAddress,
		"0.0.0.0:80": errOthersAddress, "[::]:80": errOthersAddress,
		"10.0.0.1:80": errOthersAddress, "172.16.0.1:80": errOthersAddress, "192.168.1.1:80": errOthersAddress,
		"169.254.169.254:80": errOthersAddress, "[fe80::1%eth0]:80": errOthersAddress, "[fe80::1]:80": errOthersAddress,
		"100.64.0.1:80": errOthersAddress, "[fd00::1]:80": errOthersAddress, "[fc00::1]:80": errOthersAddress,
		"224.0.0.251:5353": errOthersAddress, "[ff02::fb]:5353": errOthersAddress, "255.255.255.255:67": errOthersAddress,
		"198.18.0.1:80": errOthersAddress, "240.0.0.1:80": errOthersAddress, "192.0.0.8:80": errOthersAddress,
		"[::ffff:127.0.0.1]:80": errOthersAddress, "[::ffff:169.254.169.254]:80": errOthersAddress,
		"[64:ff9b::7f00:1]:80": errOthersAddress, "[64:ff9b::a9fe:a9fe]:80": errOthersAddress,
		"[2002:7f00:1::1]:80": errOthersAddress, "[64:ff9b:1::cb00:7109]:80": errOthersAddress,
		"[2001:0:cb00:7109::1]:80": errOthersAddress, "[::203.0.113.9]:80": errOthersAddress,
		"[fec0::1]:80": errOthersAddress,
		// this computer's own global addresses
		"198.51.100.7:8080": errOthersAddress, "[2001:db8:5::7]:8080": errOthersAddress,
		"[::ffff:198.51.100.7]:8080": errOthersAddress,
		// what is no address and port is not connected to
		"router.example:80": errOthersAddress, "203.0.113.9": errOthersAddress, "": errOthersAddress,
	} {
		for name, ask := range map[string]func(string, string, syscall.RawConn) error{"subscription": control, "node": node.control} {
			for _, network := range []string{"tcp4", "udp6"} {
				if got := ask(network, address, nil); !errors.Is(got, want) || (want == nil) != (got == nil) {
					t.Errorf("%s, %s %q: %v, want %v", name, network, address, got, want)
				}
			}
		}
	}
	// what a node's dial refused is the request's end while no socket of it went out, not after
	if node.refusal() != nil {
		t.Errorf("a node's dial that let sockets through: %v", node.refusal())
	}
	node = s.nodeDial(u)
	if err = node.control("tcp4", "192.168.1.1:80", nil); !errors.Is(err, errOthersAddress) || code(node.refusal()) != codes.PermissionDenied {
		t.Errorf("what the node's dial refused: %v, %v", err, node.refusal())
	}
	if err = node.control("tcp4", "203.0.113.9:443", nil); err != nil || node.refusal() != nil {
		t.Errorf("a node's dial after a socket went out: %v, %v", err, node.refusal())
	}

	// this computer's addresses not known: none is out there
	known := interfaceAddrs
	interfaceAddrs = func() ([]net.Addr, error) { return nil, errors.New("no interfaces") }
	if err = control("tcp4", "203.0.113.9:443", nil); !errors.Is(err, errOthersAddress) {
		t.Errorf("without this computer's addresses: %v", err)
	}
	interfaceAddrs = known

	// the owner's core runs: no socket, wherever to; it stopped: again
	core.set("STARTING", "live")
	node = s.nodeDial(u)
	if code(node.refusal()) != codes.FailedPrecondition {
		t.Errorf("a node's request while the owner's core runs: %v", node.refusal())
	}
	for name, ask := range map[string]func(string, string, syscall.RawConn) error{"subscription": control, "node": node.control} {
		if err = ask("tcp4", "203.0.113.9:443", nil); !errors.Is(err, errOthersCore) {
			t.Errorf("%s while the owner's core runs: %v", name, err)
		}
	}
	if _, err = node.lookup(context.Background(), "node.example"); !errors.Is(err, errOthersCore) {
		t.Errorf("a lookup while the owner's core runs: %v", err)
	}
	core.set("closed")
	if err = control("tcp4", "203.0.113.9:443", nil); err != nil {
		t.Errorf("after the owner's core: %v", err)
	}

	// the owner: any address, with the core running too
	owner = "local"
	core.set("live")
	node = s.nodeDial(u)
	for name, ask := range map[string]func(string, string, syscall.RawConn) error{"subscription": control, "node": node.control} {
		for _, address := range []string{"127.0.0.1:80", "192.168.1.1:80", "198.51.100.7:8080", "203.0.113.9:443"} {
			if err = ask("tcp4", address, nil); err != nil {
				t.Errorf("the owner's %s, %s: %v", name, address, err)
			}
		}
	}
	if node.refusal() != nil {
		t.Errorf("the owner's node: %v", node.refusal())
	}
}

func TestOwnAddress(t *testing.T) {
	ownAddresses(t)
	for address, want := range map[string]bool{
		"198.51.100.7": true, "::ffff:198.51.100.7": true, "2001:db8:5::7": true, "192.168.1.5": true, "::1": true,
		"198.51.100.8": false, "2001:db8:5::8": false, "203.0.113.9": false,
	} {
		if got := ownAddress(netip.MustParseAddr(address)); got != want {
			t.Errorf("%s: %v, want %v", address, got, want)
		}
	}
	// the real interfaces: the loopback is this computer's
	interfaceAddrs = net.InterfaceAddrs
	if !ownAddress(netip.MustParseAddr("127.0.0.1")) {
		t.Error("127.0.0.1 is not this computer's")
	}
}

// A subscription of another user than the daemon's owner, its provider on this computer (a real server on
// 127.0.0.1, by its address and by a name of it): not asked, the refusal said as such; none at all while the owner's
// core runs; a refused answer's body is not that user's to read. The owner's is fetched as before.
func TestSubscriptionOfAnotherUser(t *testing.T) {
	p := &provider{}
	web := httptest.NewServer(p)
	defer web.Close()
	p.answer(http.StatusOK, links("socks5://192.0.2.1:1080#one"), nil)
	link := web.URL + "/sub/fake-token"
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(web.URL, "http://"))
	s := storeServer(t.TempDir())
	var owner atomic.Value
	owner.Store("1000")
	s.daemonOwner = func() string { return owner.Load().(string) }
	core := &fakeCore{}
	s.coreState = core.state
	client := serve(t, s)
	asked := func() int {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.agents)
	}

	r := runImport(t, client, link, 0)
	if codes.Code(r.Code) != codes.PermissionDenied || r.Error != errOthersAddress.Error() || r.GroupId == 0 || asked() != 0 {
		t.Fatalf("another user's subscription on this computer: %v, asked %d times", r, asked())
	}
	if strings.Contains(r.Line, "fake-token") {
		t.Errorf("the refusal names the address: %s", r.Line)
	}
	id := r.GroupId
	byName := runImport(t, client, "http://localhost:"+port+"/sub/fake-token", 0)
	if codes.Code(byName.Code) != codes.PermissionDenied || byName.Error != errOthersAddress.Error() || asked() != 0 {
		t.Fatalf("by a name of this computer: %v, asked %d times", byName, asked())
	}
	u := s.users.opened()[0]
	if !s.subscriptionOptions(u).Client.StatusOnly {
		t.Error("another user is told a refused answer's body")
	}

	// the owner's core runs: before anything
	core.set("STARTING", "live", "STARTED")
	if r = runRefresh(t, client, id); codes.Code(r.Code) != codes.FailedPrecondition || r.Error != errOthersCore.Error() || asked() != 0 {
		t.Fatalf("while the owner's core runs: %v, asked %d times", r, asked())
	}
	// its timed update waits for the core's stop, not for its next interval
	ctx := context.Background()
	if _, err := client.SaveGroup(ctx, &nikopb.Group{Id: id, Type: nikopb.Group_SUBSCRIPTION, Subscription: &nikopb.Subscription{
		Link: link, AutoUpdate: true, AutoUpdateDelay: 60}}); err != nil {
		t.Fatal(err)
	}
	tried := func() int {
		u.updates.mu.Lock()
		defer u.updates.mu.Unlock()
		return len(u.updates.tried)
	}
	s.autoUpdates(s.clock().AddDate(1, 0, 0))
	if tried() != 0 {
		t.Fatal("another user's timed update tried while the owner's core runs")
	}
	core.set("STOPPING", "closed")
	watch := changes(t, client)
	next(t, watch) // the reset
	s.autoUpdates(s.clock().AddDate(1, 0, 0))
	if task, _ := until(t, watch); tried() != 1 || codes.Code(task.Code) != codes.PermissionDenied || asked() != 0 {
		t.Fatalf("another user's timed update after the owner's core: %v", task)
	}

	// the owner: fetched, a refused answer with its body's start, with the core running too
	owner.Store("local")
	core.set("live")
	if r = runRefresh(t, client, id); r.Code != 0 || len(r.Ids) != 1 || asked() != 1 {
		t.Fatalf("the owner's: %v, asked %d times", r, asked())
	}
	p.answer(http.StatusForbidden, "the panel's words", nil)
	if r = runRefresh(t, client, id); codes.Code(r.Code) != codes.Unavailable || !strings.Contains(r.Error, "the panel's words") {
		t.Fatalf("the owner's refused answer: %v", r)
	}
	if s.subscriptionOptions(u).Client.StatusOnly {
		t.Error("the owner is not told a refused answer's body")
	}
}

// A node of another user than the daemon's owner: its registration and its subscription go by the system's own
// route, never around the owner's TUN (the bypass asks the running core of each socket: not asked here), each socket
// to an address out there alone, whatever the invite or a lookup names; a socket refused is said as such, and is no
// failure of the node's; none while the owner's core runs, the node not asked. The owner's go around the TUN, to
// this computer's addresses too.
func TestNodeOfAnotherUser(t *testing.T) {
	ownAddresses(t)
	node := &fakeNode{bundle: golden(t, "invites/rcdev1-user.txt"), role: "user",
		payload: golden(t, "payloads/every-kind/payload.json")}
	s, client := nodeServer(t, node)
	var owner atomic.Value
	owner.Store("1000")
	s.daemonOwner = func() string { return owner.Load().(string) }
	core := &fakeCore{}
	s.coreState = core.state
	var around atomic.Int32
	s.core = func() (context.Context, func()) {
		around.Add(1)
		return nil, nil
	}
	// the sockets a request opens, as rayapi and raysub open them: each asked of the request's control, a refusal
	// told as they tell it
	var sockets atomic.Value
	sockets.Store([]string{"203.0.113.7:8443"})
	var during func()
	open := func(control func(string, string, syscall.RawConn) error, noAnswer error) error {
		if during != nil {
			during()
		}
		for _, address := range sockets.Load().([]string) {
			for _, network := range []string{"udp4", "tcp4"} {
				if err := control(network, address, nil); err != nil {
					return fmt.Errorf("%w: %v", noAnswer, err)
				}
			}
		}
		return nil
	}
	s.registerAt = func(ctx context.Context, invite rayapi.Invite, control func(string, string, syscall.RawConn) error) (*rayapi.Registered, error) {
		if err := open(control, rayapi.ErrNoAnswer); err != nil {
			return nil, err
		}
		return node.register(ctx, invite, control)
	}
	s.fetch = func(ctx context.Context, request raysub.Request) (*raysub.Result, error) {
		if request.Control == nil || request.Lookup == nil {
			return nil, errors.New("no control of the request's sockets")
		}
		if err := open(request.Control, raysub.ErrNoAnswer); err != nil {
			return nil, err
		}
		return node.fetch(ctx, request)
	}
	ctx := context.Background()
	invite := golden(t, "invites/rcinv1-pin.txt")
	failed := func() int32 {
		t.Helper()
		nodes, err := client.ListNodes(ctx, &nikopb.Empty{})
		if err != nil || len(nodes.Nodes) != 1 {
			t.Fatalf("%v %v", nodes, err)
		}
		return nodes.Nodes[0].Failed
	}

	// an invite that leads to this computer: not registered
	sockets.Store([]string{"127.0.0.1:8443"})
	r := importWith(t, client, invite, "222222")
	if codes.Code(r.Code) != codes.PermissionDenied || r.Error != errOthersAddress.Error() || len(node.invites) != 0 {
		t.Fatalf("another user's registration at this computer: %v", r)
	}
	// out there: registered, its subscription fetched, nothing around the TUN
	sockets.Store([]string{"203.0.113.7:8443", "[2001:db8::7]:8443"})
	r = importWith(t, client, invite, "222222")
	if r.Code != 0 || r.NodeId == "" || len(r.Ids) == 0 || len(node.invites) != 1 || len(node.requests) != 1 {
		t.Fatalf("another user's node out there: %v", r)
	}
	if around.Load() != 0 {
		t.Fatalf("another user's node went around the TUN: the core asked %d times", around.Load())
	}
	// its name answers this computer's own address now, a global one: not fetched, and no failure of the node's
	for _, local := range []string{"198.51.100.7:8443", "169.254.169.254:8443", "192.168.1.1:8443"} {
		sockets.Store([]string{local})
		if r = runRefreshNode(t, client, r.NodeId); codes.Code(r.Code) != codes.PermissionDenied ||
			r.Error != errOthersAddress.Error() || len(node.requests) != 1 || failed() != 0 {
			t.Fatalf("another user's node at %s: %v, failed %d", local, r, failed())
		}
	}
	// the owner's core runs: the node is not asked; it starts during a request: that request's sockets are refused
	sockets.Store([]string{"203.0.113.7:8443"})
	core.set("STARTING", "live", "STARTED")
	asked := 0
	during = func() { asked++ }
	if r = runRefreshNode(t, client, r.NodeId); codes.Code(r.Code) != codes.FailedPrecondition ||
		r.Error != errOthersCore.Error() || asked != 0 || failed() != 0 {
		t.Fatalf("another user's node while the owner's core runs: %v, asked %d times", r, asked)
	}
	if again := importWith(t, client, invite, "222222"); codes.Code(again.Code) != codes.FailedPrecondition || asked != 0 {
		t.Fatalf("another user's registration while the owner's core runs: %v, asked %d times", again, asked)
	}
	core.set("STOPPING", "closed")
	during = func() { core.set("STARTING", "live") }
	if r = runRefreshNode(t, client, r.NodeId); codes.Code(r.Code) != codes.FailedPrecondition ||
		r.Error != errOthersCore.Error() || len(node.requests) != 1 || failed() != 0 {
		t.Fatalf("the owner's core started during another user's request: %v", r)
	}
	if around.Load() != 0 {
		t.Fatalf("another user's node went around the TUN: the core asked %d times", around.Load())
	}
	// its timed update waits for the core's stop
	u := s.users.opened()[0]
	if _, err := u.store.UpdateNode(r.NodeId, func(n *nikoray.Node) bool {
		n.RefreshAt = 1
		return true
	}); err != nil {
		t.Fatal(err)
	}
	during = nil
	s.autoNodes(s.clock())
	u.nodes.mu.Lock()
	timed := len(u.nodes.tried)
	u.nodes.mu.Unlock()
	if timed != 0 {
		t.Fatal("another user's node's timed update tried while the owner's core runs")
	}

	// the owner: around the TUN (the core asked of each socket), this computer's addresses too
	during = nil
	owner.Store("local")
	sockets.Store([]string{"127.0.0.1:8443", "192.168.1.1:8443"})
	if r = runRefreshNode(t, client, r.NodeId); r.Code != 0 || len(node.requests) != 2 {
		t.Fatalf("the owner's node: %v", r)
	}
	if around.Load() != 4 {
		t.Fatalf("the owner's node: the core asked %d times of 4 sockets", around.Load())
	}
}

// The review of the audit's fix: a node of another user's with an address of this network and one out there (its
// name answers both). The first is refused, the request goes out by the second, and from there its end is the node's
// own, told, counted and retried as any, not the refusal of the first address: that one counts no failure, plans no
// retry and stops no schedule, so the node was knocked at again by every timed round. With no address let through
// the refusal stays.
func TestNodeOfAnotherUserByAnotherAddress(t *testing.T) {
	ownAddresses(t)
	node := &fakeNode{bundle: golden(t, "invites/rcdev1-user.txt"), role: "user",
		payload: golden(t, "payloads/every-kind/payload.json")}
	s, client := nodeServer(t, node)
	s.daemonOwner = func() string { return "1000" }
	s.coreState = (&fakeCore{}).state
	// a request as rayapi and raysub make it: the node's addresses in turn, each socket asked of the request's
	// control, an address refused passed over; no answer where none carried it
	addresses := []string{"203.0.113.7:8443"}
	reach := func(control func(string, string, syscall.RawConn) error, noAnswer error) error {
		var last error
		for _, address := range addresses {
			if last = control("udp4", address, nil); last == nil {
				if last = control("tcp4", address, nil); last == nil {
					return nil
				}
			}
		}
		return fmt.Errorf("%w: %v", noAnswer, last)
	}
	s.registerAt = func(ctx context.Context, invite rayapi.Invite, control func(string, string, syscall.RawConn) error) (*rayapi.Registered, error) {
		if err := reach(control, rayapi.ErrNoAnswer); err != nil {
			return nil, err
		}
		return node.register(ctx, invite, control)
	}
	s.fetch = func(ctx context.Context, request raysub.Request) (*raysub.Result, error) {
		if err := reach(request.Control, raysub.ErrNoAnswer); err != nil {
			return nil, err
		}
		return node.fetch(ctx, request)
	}
	ctx := context.Background()
	invite := golden(t, "invites/rcinv1-pin.txt")
	listed := func() *nikopb.Node {
		t.Helper()
		nodes, err := client.ListNodes(ctx, &nikopb.Empty{})
		if err != nil || len(nodes.Nodes) != 1 {
			t.Fatalf("%v %v", nodes, err)
		}
		return nodes.Nodes[0]
	}
	answers := func(err error) {
		node.mu.Lock()
		defer node.mu.Unlock()
		node.fetchErr = err
	}
	asked := func() int {
		node.mu.Lock()
		defer node.mu.Unlock()
		return len(node.requests)
	}

	// a registration by the address out there that the node does not answer: the node's, not the first address's
	addresses = []string{"192.168.1.1:8443", "203.0.113.7:8443"}
	node.answers = []error{fmt.Errorf("%w: closed", rayapi.ErrNoAnswer)}
	r := importWith(t, client, invite, "222222")
	if codes.Code(r.Code) != codes.Unavailable || !strings.Contains(r.Error, "the node did not answer") || len(node.invites) != 1 {
		t.Fatalf("a registration that went out by another address: %v", r)
	}
	if r = importWith(t, client, invite, "222222"); r.Code != 0 || r.NodeId == "" || asked() != 1 {
		t.Fatalf("registered by the address out there: %v", r)
	}
	id, first := r.NodeId, listed().NextUpdate

	// the node does not answer by the address out there: a failure counted, a retry planned
	answers(fmt.Errorf("%w: closed", raysub.ErrNoAnswer))
	r = runRefreshNode(t, client, id)
	if n := listed(); codes.Code(r.Code) != codes.Unavailable || !strings.Contains(r.Error, "the node did not answer") ||
		asked() != 2 || n.Failed != 1 || n.Refused || n.NextUpdate == first || n.NextUpdate <= s.clock().Unix() {
		t.Fatalf("a node that did not answer by its address out there: %v, %v", r, n)
	}
	// the node does not know the device: the schedule stops
	answers(raysub.ErrNotFound)
	r = runRefreshNode(t, client, id)
	if n := listed(); codes.Code(r.Code) != codes.PermissionDenied || !strings.Contains(r.Error, "does not know this device") ||
		asked() != 3 || n.Failed != 2 || !n.Refused {
		t.Fatalf("a node that refused the device by its address out there: %v, %v", r, n)
	}
	// no address let through: the refusal, and nothing of the node's
	answers(nil)
	addresses = []string{"192.168.1.1:8443", "127.0.0.1:8443"}
	r = runRefreshNode(t, client, id)
	if n := listed(); codes.Code(r.Code) != codes.PermissionDenied || r.Error != errOthersAddress.Error() ||
		asked() != 3 || n.Failed != 2 {
		t.Fatalf("a node of this network alone: %v, %v", r, n)
	}
}

func runRefreshNode(t *testing.T, client nikopb.NikoServiceClient, node string) *nikopb.TaskProgress {
	t.Helper()
	stream, err := client.Refresh(context.Background(), &nikopb.RefreshRequest{NodeId: node})
	if err != nil {
		t.Fatal(err)
	}
	var last *nikopb.TaskProgress
	for {
		p, err := stream.Recv()
		if err != nil {
			break
		}
		last = p
	}
	if last == nil || !last.Done {
		t.Fatalf("no result: %v", last)
	}
	return last
}
