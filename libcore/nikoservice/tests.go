package nikoservice

import (
	"context"
	"encoding/json"
	"errors"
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

const (
	// testWorkers is how many profiles are tested at once: the app's connectionTestConcurrent by default, under its
	// UrlTest.inServiceAtOnce
	testWorkers = 5
	// tcpPingTimeout is the app's socket timeout of a TCP ping; tcpLookupTimeout bounds its lookup of a server's name,
	// which the app leaves to the system
	tcpPingTimeout   = 3 * time.Second
	tcpLookupTimeout = 5 * time.Second
	// urlTestTimeout is UrlTest's, ms: both its requests
	urlTestTimeout = 5000
)

// testTimeLimit is a whole test's: a group of thousands of servers that do not answer ends (a test's own shorter)
var testTimeLimit = 10 * time.Minute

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
	switch request.Mode {
	case nikopb.TestRequest_TCP_PING:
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
	// a ping goes around the TUN for the core's owner alone: another user's goes as that user's own sockets go
	aroundTUN := s.ownsDaemon(ctx) == nil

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
					result = s.tcpPingProfile(ctx, u, id, aroundTUN)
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
		kept[result.Id] = nikostore.TestResult{Status: int(result.Status), Ping: result.PingMs, Error: result.Error,
			Mode: int(result.Mode)}
		tested = append(tested, result.Id)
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

// coreRuns: the daemon's core runs.
func (s *server) coreRuns() bool {
	if s.core == nil {
		return false
	}
	ctx, release := s.core()
	if ctx == nil {
		return false
	}
	release()
	return true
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
	data, err := os.ReadFile(filepath.Join(s.users.root, "owner.json"))
	if err != nil {
		return ""
	}
	var owner struct {
		UserID string `json:"user_id"`
	}
	if json.Unmarshal(data, &owner) != nil {
		return ""
	}
	return owner.UserID
}

// tcpPingProfile is the app's TCP ping of a profile (ConfigsTest.tcpPing): its server's name looked up, the first
// address taken (an IPv4 one where there is one: the core's lookup gives them as they came, not in the system's
// order), and the time to connect to it. aroundTUN: around the TUN while the core runs (the app's underlying
// network), the core's owner's alone; another user's ping goes as that user's own connections go, through the TUN
// where the owner's VPN takes them, so the daemon does not dial past it for them.
func (s *server) tcpPingProfile(ctx context.Context, u *user, id int64, aroundTUN bool) *nikopb.ProfileTest {
	stored, err := u.store.Profile(id)
	if err != nil {
		return testFailed(status.Convert(storeError(err)).Message())
	}
	bean, err := nikofmt.DecodeBean(stored.Type, stored.Bean)
	if err != nil {
		return testFailed("the profile's bean: " + err.Error())
	}
	base := nikofmt.Base(bean)
	address, port := "", 0
	if base.ServerAddress != nil {
		address = *base.ServerAddress
	}
	if base.ServerPort != nil {
		port = *base.ServerPort
	}
	var control func(network, address string, conn syscall.RawConn) error
	lookup := func(ctx context.Context, name string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip", name)
	}
	if aroundTUN {
		control, lookup = s.bypass()
	}
	if !nikofmt.IsIPAddress(address) {
		lookupCtx, cancel := context.WithTimeout(ctx, tcpLookupTimeout)
		found, _ := lookup(lookupCtx, address)
		cancel()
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
	in, err := connectInput(u.store, id, settings)
	if err != nil {
		return testFailed(status.Convert(err).Message())
	}
	in.ForTest = true
	// a Yggdrasil profile's mesh node beside the running core's, with the device's key, would disturb it: refused
	// while a core runs (the app's YggKeyRunning)
	in.Device = testDevice{coreRuns: s.coreRuns()}
	for i := range in.Nodes {
		in.Nodes[i].KeySpace = u.keySpace
	}
	if s.resolvers != nil {
		in.Resolvers = s.resolvers()
	} else {
		in.Resolvers = systemResolvers()
	}
	built, err := nikoconf.Build(in)
	if errors.Is(err, nikoconf.ErrNeedsPlugin) {
		// the app's PluginNotFoundException: unreachable, and why
		return &nikopb.ProfileTest{Status: nikopb.ProfileTest_UNREACHABLE, Error: err.Error()}
	}
	if err != nil {
		return testFailed("the profile's config: " + err.Error())
	}
	// each core started by the daemon's owner, in the owner's directory, now as when the test began
	if err = s.mayStartCore(ctx); err != nil {
		return testFailed(status.Convert(err).Message())
	}
	// a node's knock takes its device key by reference, as Connect hands it
	s.deviceKeys(u, in.Nodes)
	core, closeCore, err := s.startTestCore(ctx, string(built.Config))
	if err != nil {
		return testFailed(err.Error())
	}
	defer closeCore()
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

// startTestCore makes and starts a core of a test config in the daemon's context (its protocols, platform and
// security policy, as the daemon's own core has them), apart from the core that runs: its own services, its own
// end. The core and how to close it.
func (s *server) startTestCore(ctx context.Context, config string) (*box.Box, func(), error) {
	base := context.Background()
	if s.coreBase != nil {
		base = s.coreBase()
	} else {
		base = include.Context(base)
	}
	coreCtx, cancel := context.WithCancel(service.ExtendContext(base))
	// the test's end ends the core's dials too
	stop := context.AfterFunc(ctx, cancel)
	var options option.Options
	if err := options.UnmarshalJSONContext(coreCtx, []byte(config)); err != nil {
		stop()
		cancel()
		return nil, nil, errors.New("the core does not read the config: " + err.Error())
	}
	s.testCores.Add(1)
	instance, err := box.New(box.Options{Context: coreCtx, Options: options})
	if err != nil {
		stop()
		cancel()
		return nil, nil, err
	}
	if err = instance.Start(); err != nil {
		instance.Close()
		stop()
		cancel()
		return nil, nil, err
	}
	return instance, func() {
		instance.Close()
		stop()
		cancel()
	}, nil
}
