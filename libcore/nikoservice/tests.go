package nikoservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"libcore/latency"
	"libcore/nikoconf"
	"libcore/nikofmt"
	"libcore/nikopb"
	"libcore/nikostore"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/boxapi"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/service"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestProfiles (slice 12; D-MAIN-08, -12, D-PROFILE-06): a group's profiles, or some, tested without a connection as
// the app's group test does (ConfigsTest.kt): a TCP ping of each server, or a URL test through a core of each
// profile's own; the results kept with the profiles (nikostore's tests.go) and said in Watch (TESTS).
//
// The URL test is the daemon's owner's alone. Its core runs in the daemon, with root's or SYSTEM's rights, and its
// config is the profile's: a custom config (ConfigBean of type 0) is taken as it is, and a profile's custom JSON is
// merged over the test's config too (nikoconf's CustomConfigJson, CustomOutboundJson). Such a config names files and
// ports the core opens (log.output, a cache file, a key's path, a rule-set's path, an inbound under 1024): another
// user's would read and write as the daemon. The owner starts the core with a config of its own already
// (Host.StartService), so its tests give it nothing more. The TCP ping runs no core: a connection to the profile's
// server, which any user may make, for any caller the daemon verified, on that caller's own store.

// testWorkers is how many profiles are tested at once: the app's connectionTestConcurrent by default, under its
// UrlTest.inServiceAtOnce (a test's own fewer)
var testWorkers = 5

const (
	// tcpPingTimeout is the app's socket timeout of a TCP ping; tcpLookupTimeout bounds its lookup of a server's name,
	// which the app leaves to the system
	tcpPingTimeout   = 3 * time.Second
	tcpLookupTimeout = 5 * time.Second
	// urlTestTimeout is UrlTest's, ms: both its requests
	urlTestTimeout = 5000
)

// testTimeLimit is a whole test's: a group of thousands of servers that do not answer ends (a test's own shorter)
var testTimeLimit = 10 * time.Minute

// errOthersVPN: another user's TCP ping while the owner's core runs.
var errOthersVPN = status.Error(codes.FailedPrecondition, "the service's VPN is another user's: ping after it stops")

// Another user's ping is the daemon's connection, root's or SYSTEM's, to an address and port that user chose: what
// the system's policy by user (iptables' owner match, a firewall's rule by account) would not let that user do the
// daemon must not do for them. So another user than the core's owner pings global unicast addresses alone
// (pingable), and such a user's pings are paced (nonOwnerPings a minute). What stays: the daemon's socket is not
// that user's to the network's policy, for an address out there.
var (
	// nonOwnerPings is how many profiles another user than the core's owner pings a minute: a group of 500 in
	// about 4 minutes, within the test's 10
	nonOwnerPings = 120
	// IPv4 ranges global unicast in netip's sense that are no server out there: shared (CGNAT), this network, the
	// reserved 240/4 (the broadcast with it), IETF protocol assignments, benchmarking (a TUN's FakeIP)
	notGlobal4 = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("198.18.0.0/15")}
	// IPv6 prefixes that carry an IPv4 address: NAT64's well-known one (a /96 alone) and local-use one, 6to4
	nat64      = netip.MustParsePrefix("64:ff9b::/96")
	nat64Local = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFour  = netip.MustParsePrefix("2002::/16")
	// IPv6 prefixes global unicast in netip's sense that are no server out there: Teredo (an IPv4 address and a
	// port inside it, behind a relay), the IPv4-compatible addresses of old (::a.b.c.d) and the site-local ones (a
	// network's own; both long deprecated)
	notGlobal6 = []netip.Prefix{netip.MustParsePrefix("2001::/32"), netip.MustParsePrefix("::/96"),
		netip.MustParsePrefix("fec0::/10")}
)

// errLocalAddress: another user's ping to an address that is no global unicast one.
const errLocalAddress = "not tested for another user than the service's owner: a local address"

// pingable: an address another user than the core's owner may have pinged: global unicast, none of this computer
// or its networks (private, ULA, CGNAT, link-local, site-local), none reserved; an IPv4 one carried in IPv6
// (IPv4-mapped, the well-known NAT64 prefix, 6to4) as that IPv4 one; none of a local-use NAT64 prefix, of Teredo or
// of the IPv4-compatible addresses.
func pingable(a netip.Addr) bool {
	a = a.Unmap()
	if a.Is4() {
		if !a.IsGlobalUnicast() || a.IsPrivate() {
			return false
		}
		for _, p := range notGlobal4 {
			if p.Contains(a) {
				return false
			}
		}
		return true
	}
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.Zone() != "" {
		return false
	}
	for _, p := range notGlobal6 {
		if p.Contains(a) {
			return false
		}
	}
	b := a.As16()
	switch {
	case nat64.Contains(a):
		return pingable(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
	case nat64Local.Contains(a):
		// a network's own NAT64 prefix (RFC 8215), of any length RFC 6052 allows within it: where its IPv4 address
		// is cannot be told, and a server out there has no need of it
		return false
	case sixToFour.Contains(a):
		return pingable(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}))
	}
	return true
}

// coreStateNow is whether a core of the daemon's may hold its TUN (live) and the generation that grows with each
// change of that or of the core's status (the fork's StartedService.CoreState); none with no daemon.
func (s *server) coreStateNow() (live bool, generation uint64) {
	if s.coreState == nil {
		return false, 0
	}
	return s.coreState()
}

// pingLimit paces a user's pings: count of them in the minute from start.
type pingLimit struct {
	mu    sync.Mutex
	start time.Time
	count int
}

// wait waits for a ping's turn: per a minute.
func (l *pingLimit) wait(ctx context.Context, per int) error {
	for {
		l.mu.Lock()
		now := time.Now()
		if now.Sub(l.start) >= time.Minute {
			l.start, l.count = now, 0
		}
		if l.count < per {
			l.count++
			l.mu.Unlock()
			return nil
		}
		next := l.start.Add(time.Minute).Sub(now)
		l.mu.Unlock()
		timer := time.NewTimer(next)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
}

// errURLTestOwner: a URL test asked by a caller who does not own the daemon.
var errURLTestOwner = status.Error(codes.PermissionDenied, "URL test needs the service's owner; TCP ping works")

// noTCPPing are the types whose servers the app does not TCP ping (canTCPing false): QUIC's and WireGuard's are UDP,
// a custom config has no server of its own.
var noTCPPing = map[string]bool{"hysteria": true, "tuic": true, "wg": true, "config": true}

func (s *server) TestProfiles(request *nikopb.TestRequest, stream grpc.ServerStreamingServer[nikopb.TaskProgress]) error {
	ctx := stream.Context()
	u, err := s.users.user(ctx)
	if err != nil {
		return err
	}
	owner := s.ownsDaemon(ctx) == nil
	switch request.Mode {
	case nikopb.TestRequest_TCP_PING:
		// another user's ping while the owner's core runs would go into the owner's TUN: through the owner's proxy,
		// or answered by the TUN's own stack in no time. Nothing measured, nothing kept
		if !owner && s.coreRuns() {
			return errOthersVPN
		}
	case nikopb.TestRequest_URL_TEST:
		// before anything of the profiles is read or built
		if err = s.ownsDaemon(ctx); err != nil {
			return err
		}
	default:
		return status.Errorf(codes.InvalidArgument, "no mode %d", request.Mode)
	}
	ids, err := testedProfiles(u.store, request)
	if err != nil {
		return err
	}
	if !u.testing.CompareAndSwap(false, true) {
		return status.Error(codes.Aborted, "a test runs already")
	}
	defer u.testing.Store(false)
	var settings nikoconf.Settings
	if request.Mode == nikopb.TestRequest_URL_TEST {
		if settings, err = u.store.Settings(); err != nil {
			return storeError(err)
		}
		settings = connectSettings(settings)
	}
	task := "test-" + strconv.FormatUint(s.users.tasks.Add(1), 10)

	// the test ends with its stream, its time limit or the daemon
	ctx, cancel := context.WithTimeout(ctx, testTimeLimit)
	defer cancel()
	stopWithDaemon := context.AfterFunc(s.users.context(), cancel)
	defer stopWithDaemon()

	queue := make(chan int64)
	results := make(chan *nikopb.ProfileTest)
	go func() {
		defer close(queue)
		for _, id := range ids {
			select {
			case queue <- id:
			case <-ctx.Done():
				return
			}
		}
	}()
	var workers sync.WaitGroup
	for range min(testWorkers, len(ids)) {
		workers.Go(func() {
			for id := range queue {
				// stopped: no more profiles, nor a core started for one
				if ctx.Err() != nil {
					return
				}
				var result *nikopb.ProfileTest
				if request.Mode == nikopb.TestRequest_URL_TEST {
					result = s.urlTestProfile(ctx, u, settings, id)
				} else {
					result = s.tcpPingProfile(ctx, u, id)
				}
				// stopped meanwhile: no result, as the app shows none after its stop
				if ctx.Err() != nil {
					return
				}
				result.Id, result.Mode = id, request.Mode
				select {
				case results <- result:
				case <-ctx.Done():
					return
				}
			}
		})
	}
	go func() {
		workers.Wait()
		close(results)
	}()

	kept := map[int64]nikostore.TestResult{}
	var tested []int64
	var sendErr error
	for result := range results {
		// a profile not tested (another user's ping to a local address, or while the owner's VPN runs) is said, not
		// kept: its last result stays
		if result.Status != nikopb.ProfileTest_UNTESTED {
			kept[result.Id] = nikostore.TestResult{Status: int(result.Status), Ping: result.PingMs, Error: result.Error,
				Mode: int(result.Mode)}
			tested = append(tested, result.Id)
		}
		if sendErr == nil {
			if sendErr = stream.Send(&nikopb.TaskProgress{TaskId: task, Test: result}); sendErr != nil {
				cancel()
			}
		}
	}
	// what was tested is kept, also where the test stopped before its end
	keepErr := u.store.SetTests(kept)
	switch {
	case sendErr != nil:
		return sendErr
	case stream.Context().Err() != nil:
		return status.FromContextError(stream.Context().Err()).Err()
	case s.users.context().Err() != nil:
		return status.Error(codes.Unavailable, "the daemon stops")
	}
	done := &nikopb.TaskProgress{TaskId: task, Done: true, Ids: tested,
		Line: "tested " + strconv.Itoa(len(tested)) + " of " + strconv.Itoa(len(ids))}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		done.Code, done.Error = int32(codes.DeadlineExceeded), "the test's time ran out: "+done.Line
	} else if keepErr != nil {
		done.Code, done.Error = int32(codes.Internal), "the results were not kept: "+keepErr.Error()
	}
	return stream.Send(done)
}

// testedProfiles are the ids a test takes, in the list's order: those asked that are there, else the group's (0:
// every group's); a TCP ping leaves out the profiles of no TCP server.
func testedProfiles(store *nikostore.Store, request *nikopb.TestRequest) ([]int64, error) {
	group := request.GroupId
	if len(request.Ids) > 0 {
		group = 0
	}
	rows, err := store.Profiles(group)
	if err != nil {
		return nil, storeError(err)
	}
	asked := map[int64]bool{}
	for _, id := range request.Ids {
		asked[id] = true
	}
	var ids []int64
	for _, row := range rows {
		if len(asked) > 0 && !asked[row.ID] {
			continue
		}
		if request.Mode == nikopb.TestRequest_TCP_PING && noTCPPing[row.Type] {
			continue
		}
		ids = append(ids, row.ID)
	}
	return ids, nil
}

// ownsDaemon: the caller is the daemon's owner, as boxdd's own check of its owner takes it (authorizeOwnerLocked):
// the user of owner.json in its working directory, the user of the last start; none there, no owner.
func (s *server) ownsDaemon(ctx context.Context) error {
	id, err := s.users.caller(ctx)
	if err != nil {
		return err
	}
	owner := s.daemonOwner
	if owner == nil {
		owner = s.ownerOfDaemon
	}
	if who := owner(); who == "" || who != id {
		return errURLTestOwner
	}
	return nil
}

// mayStartCore: a URL test's core may start now. The caller owns the daemon still, and the daemon's working
// directory is the caller's own (boxdd changes into its owner's at each start): the core's files, which boxdd's file
// manager keeps within that directory, are the owner's, not the daemon's root with every user's stores.
func (s *server) mayStartCore(ctx context.Context) error {
	if err := s.ownsDaemon(ctx); err != nil {
		return err
	}
	if s.inOwnDirectory == nil {
		return nil
	}
	id, err := s.users.caller(ctx)
	if err != nil {
		return err
	}
	if !s.inOwnDirectory(id) {
		return status.Error(codes.FailedPrecondition, "URL test: the service works in another directory than its owner's now; connect once")
	}
	return nil
}

// coreRuns: a core of the daemon's may hold its TUN (CoreState's live): from its instance's setting, before its
// start, until it has closed, after STOPPING or a failed start. Not the status: RunningInstance gives a core while
// STARTED alone, and FATAL stays with no core after a failed start.
func (s *server) coreRuns() bool {
	live, _ := s.coreStateNow()
	return live
}

// testDevice is the computer as a URL test's build asks it: as Connect's, and a device key of Yggdrasil in use while
// the core runs, which may run with it.
type testDevice struct {
	desktopDevice
	coreRuns bool
}

func (d testDevice) YggKeyRunning(string) bool { return d.coreRuns }

// ownerOfDaemon is the user of the daemon's owner.json (boxdd's loadOwner); "" for none, or a file that does not read.
func (s *server) ownerOfDaemon() string {
	owner, _ := s.readOwnerOfDaemon()
	return owner
}

// readOwnerOfDaemon is ownerOfDaemon that tells no owner (no file: "", nil) from an owner that is not known (a file
// that does not read, as the daemon reads it: an error).
func (s *server) readOwnerOfDaemon() (string, error) {
	data, err := os.ReadFile(filepath.Join(s.users.root, "owner.json"))
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var owner struct {
		UserID string `json:"user_id"`
	}
	if err = json.Unmarshal(data, &owner); err != nil {
		return "", errors.New("owner.json: " + err.Error())
	}
	return owner.UserID, nil
}

const errChainPing = "a chain has no server of its own to ping: the URL test goes through all of it"

// errHopPing: a ping goes to the server itself, which the group's front proxy is there to keep from seeing this address
const errHopPing = "the group's profiles go through another one first: the URL test goes through both"

// tcpPingProfile is the app's TCP ping of a profile (ConfigsTest.tcpPing): its server's name looked up, the first
// address taken (an IPv4 one where there is one: the core's lookup gives them as they came, not in the system's
// order), and the time to connect to it. The core's owner's ping goes around the TUN while the core runs (the app's
// underlying network). Another user's is not made while the core runs (its socket would go into the owner's TUN;
// UNTESTED, not kept), nor to a local address, and is paced (nonOwnerPings). Who owns the core is asked for each
// profile: a test runs up to 10 minutes, and another user's Connect makes the caller one of the others meanwhile.
func (s *server) tcpPingProfile(ctx context.Context, u *user, id int64) (result *nikopb.ProfileTest) {
	stored, err := u.store.Profile(id)
	if err != nil {
		return testFailed(status.Convert(storeError(err)).Message())
	}
	bean, err := nikofmt.DecodeBean(stored.Type, stored.Bean)
	if err != nil {
		return testFailed("the profile's bean: " + err.Error())
	}
	if _, ok := bean.(*nikofmt.ChainBean); ok {
		return &nikopb.ProfileTest{Status: nikopb.ProfileTest_UNTESTED, Error: errChainPing}
	}
	for _, g := range u.store.Groups() {
		if g.ID == stored.Group && g.FrontProxy > 0 && g.FrontProxy != id {
			return &nikopb.ProfileTest{Status: nikopb.ProfileTest_UNTESTED, Error: errHopPing}
		}
	}
	base := nikofmt.Base(bean)
	address, port := "", 0
	if base.ServerAddress != nil {
		address = *base.ServerAddress
	}
	if base.ServerPort != nil {
		port = *base.ServerPort
	}
	owner := s.ownsDaemon(ctx) == nil
	var control func(network, address string, conn syscall.RawConn) error
	lookup := func(ctx context.Context, name string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip", name)
	}
	othersVPN := &nikopb.ProfileTest{Status: nikopb.ProfileTest_UNTESTED, Error: status.Convert(errOthersVPN).Message()}
	if owner {
		control, lookup = s.bypass()
	} else {
		if err := u.pings.wait(ctx, nonOwnerPings); err != nil {
			return nil
		}
		// the owner's core started meanwhile
		live, generation := s.coreStateNow()
		if live {
			return othersVPN
		}
		// and from here to the connection's end no core may start or stop: under a core's TUN the lookup answers
		// FakeIP, and the TUN's own stack answers the SYN in no time. The same generation, no core live, after the
		// connection: none was set or closed between
		defer func() {
			if live, now := s.coreStateNow(); result != nil && (live || now != generation) {
				result = othersVPN
			}
		}()
	}
	if !nikofmt.IsIPAddress(address) {
		lookupCtx, cancel := context.WithTimeout(ctx, tcpLookupTimeout)
		found, _ := lookup(lookupCtx, address)
		cancel()
		// every address of the name: another one may be dialled next time
		for _, a := range found {
			if !owner && !pingable(a) {
				return &nikopb.ProfileTest{Status: nikopb.ProfileTest_UNTESTED, Error: errLocalAddress}
			}
		}
		if len(found) > 0 {
			address = found[0].Unmap().String()
		}
		for _, a := range found {
			if a.Unmap().Is4() {
				address = a.Unmap().String()
				break
			}
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	if !nikofmt.IsIPAddress(address) {
		return &nikopb.ProfileTest{Status: nikopb.ProfileTest_UNREACHABLE, Error: "domain not found"}
	}
	// the address dialled, as the dial reads it
	if a, err := netip.ParseAddr(address); !owner && (err != nil || !pingable(a)) {
		return &nikopb.ProfileTest{Status: nikopb.ProfileTest_UNTESTED, Error: errLocalAddress}
	}
	dial := s.dialTCP
	if dial == nil {
		dial = func(ctx context.Context, address string) (net.Conn, error) {
			dialer := net.Dialer{Timeout: tcpPingTimeout, Control: control}
			return dialer.DialContext(ctx, "tcp", address)
		}
	}
	dialCtx, cancel := context.WithTimeout(ctx, tcpPingTimeout)
	defer cancel()
	start := time.Now()
	conn, err := dial(dialCtx, net.JoinHostPort(address, strconv.Itoa(port)))
	elapsed := time.Since(start)
	if ctx.Err() != nil {
		if conn != nil {
			conn.Close()
		}
		return nil
	}
	if err == nil {
		conn.Close()
		return &nikopb.ProfileTest{Status: nikopb.ProfileTest_AVAILABLE, PingMs: int32(elapsed.Milliseconds())}
	}
	if why := tcpFailure(err); why != "" {
		return &nikopb.ProfileTest{Status: nikopb.ProfileTest_UNREACHABLE, Error: why}
	}
	return testFailed(err.Error())
}

// Windows' own numbers of a refused connection and of no route, which its syscall package does not give
// ECONNREFUSED's and ENETUNREACH's names (WSAECONNREFUSED, WSAENETUNREACH, WSAEHOSTUNREACH).
const (
	wsaRefused         = syscall.Errno(10061)
	wsaNetUnreachable  = syscall.Errno(10051)
	wsaHostUnreachable = syscall.Errno(10065)
)

// tcpFailure is why a connection failed as the app tells it (ConfigsTest.tcpFailure): a timeout, refused, no route;
// "" for another error, which the app shows in its own words.
func tcpFailure(err error) string {
	var netErr net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	case errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, wsaRefused):
		return "refused"
	case errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, wsaNetUnreachable) || errors.Is(err, wsaHostUnreachable):
		return "unreachable"
	}
	return ""
}

func testFailed(why string) *nikopb.ProfileTest {
	return &nikopb.ProfileTest{Status: nikopb.ProfileTest_FAILED, Error: why}
}

// urlTestProfile is the app's URL test of a profile (UrlTest, TestInstance): the profile's test config built as the
// app builds it (forTest: no inbounds, no rules, its group's hops), a core of it started here, and a request through
// it timed (latency.URL, Libcore.urlTest's). The daemon's owner's alone (ownsDaemon).
func (s *server) urlTestProfile(ctx context.Context, u *user, settings nikoconf.Settings, id int64) *nikopb.ProfileTest {
	core, end, err := s.profileCore(ctx, u, settings, id)
	if errors.Is(err, nikoconf.ErrNeedsPlugin) {
		// the app's PluginNotFoundException: unreachable, and why
		return &nikopb.ProfileTest{Status: nikopb.ProfileTest_UNREACHABLE, Error: err.Error()}
	}
	if err != nil {
		return testFailed(status.Convert(err).Message())
	}
	defer end()
	link := s.testLink
	if link == "" {
		link = settings.ConnectionTestURL
	}
	ms, err := latency.URL(ctx, boxapi.CreateProxyHttpClient(core, nil), link, urlTestTimeout)
	if err != nil {
		return testFailed(err.Error())
	}
	return &nikopb.ProfileTest{Status: nikopb.ProfileTest_AVAILABLE, PingMs: ms}
}

// profileCore is a core of a profile's test config, started beside the one that runs, with the clients it needs; end
// ends them. The daemon's owner's alone (mayStartCore).
func (s *server) profileCore(ctx context.Context, u *user, settings nikoconf.Settings, id int64) (core *box.Box, end func(), err error) {
	in, err := connectInput(u.store, id, settings, true)
	if err != nil {
		return nil, nil, err
	}
	in.ForTest = true
	// a Yggdrasil profile's mesh node beside the running core's, with the device's key, would disturb it: refused
	// while a core runs (the app's YggKeyRunning)
	in.Device = testDevice{coreRuns: s.coreRuns()}
	for i := range in.Nodes {
		in.Nodes[i].KeySpace = u.keySpace
	}
	s.inputResolvers(&in)
	built, err := nikoconf.Build(in)
	if errors.Is(err, nikoconf.ErrNeedsPlugin) {
		return nil, nil, err
	}
	if err != nil {
		return nil, nil, fmt.Errorf("the profile's config: %w", err)
	}
	// each core started by the daemon's owner, in the owner's directory, now as when the test began
	if err = s.mayStartCore(ctx); err != nil {
		return nil, nil, err
	}
	// a node's knock takes its device key by reference, as Connect hands it
	s.deviceKeys(u, in.Nodes)
	// a slipstream tunnel's client beside the test's core, for the test alone (slipstream.go)
	caller, err := s.users.caller(ctx)
	if err != nil {
		return nil, nil, err
	}
	launches, err := slipstreamLaunches(caller, in.Nodes, built.Slipstream)
	if err != nil {
		return nil, nil, err
	}
	// the client's port is the daemon's until the client takes it (slipstream.hold)
	held, err := s.slip.hold(launches)
	if err != nil {
		return nil, nil, err
	}
	core, closeCore, err := s.startTestCore(ctx, string(built.Config))
	if err != nil {
		slipRelease(held)
		return nil, nil, err
	}
	// after the core: the client's first packets must find its mapping ports open
	clients, err := s.slip.runHeld(launches, held)
	if err != nil {
		closeCore()
		return nil, nil, err
	}
	return core, func() {
		clients.stop()
		closeCore()
	}, nil
}

// startTestCore makes and starts a core of a test config in the daemon's context (its protocols, platform and
// security policy, as the daemon's own core has them), apart from the core that runs: its own services, its own
// end. The core and how to close it.
func (s *server) startTestCore(ctx context.Context, config string) (*box.Box, func(), error) {
	s.testCores.Add(1)
	instance, end, err := s.makeCore(ctx, config)
	if err != nil {
		return nil, nil, err
	}
	if err = instance.Start(); err != nil {
		instance.Close()
		end()
		return nil, nil, err
	}
	return instance, func() {
		instance.Close()
		end()
	}, nil
}

// makeCore makes a core of a config as startTestCore does, not started; end ends its context, once it is closed.
func (s *server) makeCore(ctx context.Context, config string) (instance *box.Box, end func(), err error) {
	base := context.Background()
	if s.coreBase != nil {
		base = s.coreBase()
	} else {
		base = include.Context(base)
	}
	coreCtx, cancel := context.WithCancel(service.ExtendContext(base))
	// the test's end ends the core's dials too
	stop := context.AfterFunc(ctx, cancel)
	end = func() {
		stop()
		cancel()
	}
	var options option.Options
	if err = options.UnmarshalJSONContext(coreCtx, []byte(config)); err != nil {
		end()
		return nil, nil, errors.New("the core does not read the config: " + err.Error())
	}
	if instance, err = box.New(box.Options{Context: coreCtx, Options: options}); err != nil {
		end()
		return nil, nil, err
	}
	return instance, end, nil
}
