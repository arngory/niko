// Package nikoservice is NikoService, Niko's own service in its desktop daemon nikod, beside the core's daemon's
// (docs/design/desktop-stage3.md): the daemon's info and the route tester (slice 1); each user's store of groups and
// profiles, its changes through Watch, the import of share links (slice 4, store.go); the connection to a stored
// profile, its config built here for this computer, in proxy or VPN mode (slices 7 and 8, connect.go), with the
// computer's settings (slice 13's part for a computer, settings.go); subscriptions, updated on demand and by their
// interval (slice 9, subscriptions.go); the route rules, the Russian preset and the rule-sets the daemon downloads
// through its user's running core (slice 10, rules.go; coreroute.go); raycontrol nodes by invite, their
// subscriptions and their rows in Connect (slice 11, nodes.go); the profiles' tests without a connection, a TCP ping
// for any user and a URL test for the daemon's owner (slice 12, tests.go); an ICMP echo through the connected profile
// with no TUN (ping.go).
package nikoservice

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"libcore/exitlookup"
	"libcore/nikoconf"
	"libcore/nikonet"
	"libcore/nikopb"
	"libcore/nikorules/raysource"
	"libcore/nikostore"
	"libcore/probe"
	"libcore/rayapi"
	"libcore/raysub"
	"libcore/resolverlists"
	"libcore/routetest"

	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/daemon"
	"github.com/sagernet/sing-box/experimental/boxdd"
	"github.com/sagernet/sing-box/log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Version is Niko's version, set by the build (-X libcore/nikoservice.Version=...).
var Version = "dev"

// API is the version of NikoService: what the window may ask of this daemon. 2: the store, Watch and the import; 3:
// Select and GetSelected; 4: ShareProfile; 5: Connect; 6: Connect's mode, the config a computer's; 7: the computer's
// settings (GetSettings, UpdateSettings), Connect with them; 8: the programs through Niko (programs_mode, programs); 9:
// subscriptions (Group.subscription, Refresh, their import); 10: the route rules, the Russian preset and the
// rule-sets (ListRules…UpdateRuleSets), their settings; 11: raycontrol nodes (their import by invite with its PIN,
// ListNodes, DeleteNode, Refresh of a node, their profiles in Connect); 12: the profiles' tests (TestProfiles,
// Profile.test); 13: Ping (ICMP echo through the connected profile) and the setting icmp_through_node; 14: Trace (the
// way beyond the node, hop by hop) and Ping's ttl; 15: the local forwards (the setting forwards); 16: TestConnection
// and ExitAddress (the running core's connection test and exit address, exit.go); 17: the rules a node's subscription enforces
// (GetNodeRules, CheckNodeRules, noderules.go), and the node's remote API for its admin (NodeAdminCall, nodeadmin.go);
// 18: the settings of the test's address, honest connect and the tunnels' resolvers, Connection.honest_off; 19: the choice
// of a group's best profile (Group.auto_select, Connection.auto_select), the setting raycontrol_auto_switch; 20: the window's
// updates (CheckUpdate, FetchUpdate, updates.go); 21: the channel's check (CheckNode, nodecheck.go); 22: the
// profiles' traffic (traffic.go); 23: ExportConfig; 24: chains, ShadowTLS and the groups' hops; 25: the relay of a node's
// rule (NodeRule.relay_way); 26: the user's devices on a node's LAN (lan.go); 27: the settings of
// the user's own mesh node (yggdrasil_enabled and on); 28: the direct link in a trusted network (lan_direct.go).
const API = 28

// Service is NikoService as the daemon serves it: GetInfo for any caller the daemon verified, RouteTest for its
// owner only (it reads the owner's core, as the daemon's own calls on the running core do). RouteTest is checked as
// the owner's under the daemon's lifecycle lock and runs outside it: its lookups take up to the tester's 20 s, which a
// stop, a start or the service's shutdown must not wait for. It holds the running core (daemon.Instance.Hold): a stop
// cancels the core's context, the test ends at once, and only then is the core closed; an answer from a core stopped
// meanwhile is refused (ABORTED), not given as the core's. The store's calls are any verified caller's, on its own
// user's store (store.go); so is Connect, whose start (Host.StartService) checks the daemon's owner itself, as
// DesktopService.StartService does, under the lifecycle lock that PolicyOwner would hold already. TestProfiles is any
// verified caller's for its TCP ping; its URL test, whose core runs a profile's own config with the daemon's rights,
// checks the daemon's owner itself (tests.go's ownsDaemon), with its own words to another user. Ping and Trace
// are the owner's as RouteTest is, and outside the lock for the same reason: they hold the running core for the
// whole run and end with the core's context (ping.go, trace.go); so are TestConnection and ExitAddress (exit.go).
func Service() boxdd.Service {
	return boxdd.Service{
		Desc: &nikopb.NikoService_ServiceDesc,
		New: func(host boxdd.Host) (any, error) {
			// the daemon's working directory, where boxdd keeps its owner.json: it changes into it before it builds
			// its services (prepareWorkingDirectory)
			root, err := os.Getwd()
			if err != nil {
				return nil, err
			}
			return newServer(host, root), nil
		},
		Policy: boxdd.PolicyCaller,
		Methods: map[string]boxdd.MethodPolicy{"RouteTest": boxdd.PolicyOwnerUnlocked,
			"Ping": boxdd.PolicyOwnerUnlocked, "Trace": boxdd.PolicyOwnerUnlocked,
			"TestConnection": boxdd.PolicyOwnerUnlocked, "ExitAddress": boxdd.PolicyOwnerUnlocked},
	}
}

// newServer is NikoService of a daemon whose working directory is root: each caller's store as the daemon names the
// caller (Host.Caller) in the user's directory it gives (Host.UserDirectory).
func newServer(host boxdd.Host, root string) *server {
	users := newUsers(root, host.UserDirectory, verifiedCaller(host.Caller), host.Context().Done())
	setRaycontrolClient()
	s := &server{users: users, listsDir: filepath.Join(root, resolverListsDir), listsDelay: checkListsDelay,
		rulesRetry: rulesRetry, private: host.Private(),
		start: host.StartService, daemonSteps: host.Lifecycle, registerAt: rayapi.Register, fetch: raysub.Fetch,
		newIdentity: rayapi.NewIdentity, coreBase: host.Context, coreState: func() (bool, uint64) {
			started := host.StartedService()
			if started == nil {
				return false, 0
			}
			_, live, generation := started.CoreState()
			return live, generation
		}, coreStarted: func() bool {
			started := host.StartedService()
			if started == nil {
				return false
			}
			state, _, _ := started.CoreState()
			return state == daemon.ServiceStatus_STARTED
		}, inOwnDirectory: func(id string) bool {
			wd, err := os.Getwd()
			return err == nil && filepath.Clean(wd) == filepath.Clean(host.UserDirectory(id))
		}, core: func() (context.Context, func()) {
			started := host.StartedService()
			if started == nil {
				return nil, nil
			}
			instance := started.RunningInstance()
			if instance == nil {
				return nil, nil
			}
			release, held := instance.Hold()
			if !held {
				return nil, nil
			}
			return instance.Context(), release
		}}
	// the core's device keys are the daemon's owner's alone, asked for when a core is built (keys.go)
	if !s.guardKeys(host.Context()) {
		host.Logger().Warn("NikoService: no registry of outbounds in the daemon's context: the knock is not guarded")
	}
	// the owner's device keys before the daemon restores the owner's core, which it does once its services are made
	// (restoreKeys)
	if err := s.restoreKeys(); err != nil {
		host.Logger().Warn("NikoService: the owner's device keys: ", err)
	}
	// the log's literals before the daemon restores its owner's core: every store opened now, not by scheduleUpdates
	// after the core may have written (redact.go)
	users.openAll()
	users.setRedactions()
	// the subscriptions' timed updates, without the window, and the rule-sets' while the core runs
	go s.scheduleUpdates()
	// the slipstream clients beside the core (slipstream.go): their lines into the core's log and the daemon's, and
	// those of a core the daemon starts by itself
	s.slip.core = func() (context.Context, uint64) {
		started := host.StartedService()
		if started == nil {
			return nil, 0
		}
		return daemonCore(started)()
	}
	s.slip.say = func(level log.Level, line string) {
		if started := host.StartedService(); started != nil {
			started.WriteMessage(level, line)
		}
		s.logAlone(level, line)
	}
	s.logAlone = func(level log.Level, line string) {
		switch level {
		case log.LevelError:
			host.Logger().Error(line)
		case log.LevelWarn:
			host.Logger().Warn(line)
		default:
			host.Logger().Info(line)
		}
	}
	// a core whose slipstream client is gone for good, or whose client's port is another program's, is stopped: that
	// core and no other, its error the reason. The daemon gives a service no stop of its own (Host), so this is the
	// started service's: the core ends, the owner's system proxy and stored state are left to the next start or stop
	s.slip.halt = func(core context.Context, reason error) {
		started := host.StartedService()
		if started == nil || core == nil {
			return
		}
		if instance := started.RunningInstance(); instance == nil || instance.Context() != core {
			return
		}
		_ = started.CloseService()
		started.SetError(reason)
	}
	go s.watchCore(host.Context().Done())
	go s.watchNodes(host.Context().Done())
	go s.countTraffic(host.Context().Done())
	host.OnClose(s.trafficStops)
	return s
}

type server struct {
	nikopb.UnimplementedNikoServiceServer
	// restored is the owner whose keys restoreKeys handed under the references of no space as well, for a config kept
	// before the users' key spaces, until its next Connect (keysMu)
	restored *user
	// traffic is what the running core's profiles carried (traffic.go)
	traffic trafficCounter
	// core holds the running core: its context and the release of the hold; nil when none runs
	core func() (context.Context, func())
	// users are the users' stores
	users *users
	// start starts the core with a config for the caller, as DesktopService.StartService, and the system proxy the
	// daemon sets for its owner while the core runs (nil: none); nil: no daemon
	start func(ctx context.Context, config string, systemProxy *boxdd.SystemProxy, guard func() error) error
	// transport carries the subscriptions' requests; nil: nikosub's own, direct
	transport http.RoundTripper
	// coreDial connects through the running core of a context (the rule-sets' downloads, rules.go); nil:
	// dialThroughCore, the core's router (a test's own)
	coreDial func(ctx, core context.Context, network, address string) (net.Conn, error)
	// ruleSetRoots are the authorities the lists' servers are checked against; nil: the system's (a test's own)
	ruleSetRoots *x509.CertPool
	// now is the clock of the subscriptions' updates; nil: time.Now
	now func() time.Time
	// registerAt, fetch and newIdentity are the raycontrol node's registration, subscription and client keys
	// (rayapi.Register, raysub.Fetch, rayapi.NewIdentity; a test's own)
	registerAt  func(ctx context.Context, invite rayapi.Invite, control func(network, address string, conn syscall.RawConn) error) (*rayapi.Registered, error)
	fetch       func(ctx context.Context, request raysub.Request) (*raysub.Result, error)
	newIdentity func() (rayapi.Identity, error)
	// fetchRules gets a file of a node's lists (noderules.go); nil: raysub.RulesFile. rulesRetry: the wait before the
	// core is started once more with a node's new rules
	fetchRules raysource.Fetch
	// callNode and rotateNode are a call of a node's remote API and its device's move to a new client key
	// (nodeadmin.go); nil: rayapi.Call and rayapi.RotateCertificate
	callNode   func(ctx context.Context, e rayapi.Endpoint, method string, body []byte) ([]byte, error)
	rotateNode func(ctx context.Context, e rayapi.Endpoint, next rayapi.Identity) error
	rulesRetry time.Duration
	// resolvers are the computer's DNS servers (Connect's nikoconf.Input.Resolvers); nil: systemResolvers
	resolvers func() []string

	// The signed resolver lists (resolverlists.go). listsDir is their directory in the daemon's working directory, ""
	// for none; lists are opened at the first use (listsOnce), a test's own where set; country is the computer's
	// country (nil: its locale's) and families the IP families it has (nil: its interfaces'); listsDelay is how long a
	// check waits after a connection
	listsDir   string
	lists      *resolverlists.Manager
	listsOnce  sync.Once
	country    func() string
	families   func() (v4, v6 bool)
	listsDelay time.Duration

	// The profiles' tests (tests.go). coreBase is the context a URL test's core is made in: the daemon's
	// (Host.Context), with its protocols, platform and security policy; nil: include.Context's
	coreBase func() context.Context
	// takesConfig stands in for the core that coreTakes makes; nil: a core of this build. A test's build has no naive
	takesConfig func(config string) error
	// daemonOwner is the daemon's owner, its user's id ("" for none); nil: ownerOfDaemon, boxdd's owner.json
	daemonOwner func() string
	// dialTCP is a TCP ping's connection; nil: a dial around the TUN (bypass)
	dialTCP func(ctx context.Context, address string) (net.Conn, error)
	// private: a daemon without a service (boxdd's Host.Private): it opens no TUN
	private bool
	// probe and network are the watchdog's connection test and the network it is on (watchdog.go); nil: the settings'
	// test through the running core, the core's default interface (a test's own)
	probe func() bool
	// updateChecker finds the window's updates (updates.go) in the tests; nil: GitHub's
	updateChecker updateReleases
	// testRow is one profile's connection test for the move to another (failover.go); nil: urlTestProfile
	testRow func(ctx context.Context, u *user, settings nikoconf.Settings, id int64) *nikopb.ProfileTest
	network func() string
	// home is the direct link of the user's devices in a trusted network (lan_direct.go); homeNow is the network the
	// computer is in and meshOf a mesh node of the running core (a test's own); nil: the system's, the core's
	home    homeLink
	homeNow func() nikonet.Network
	meshOf  func(tag string) localPeers
	// testLink is the URL test's address; "": the settings' (connectionTestURL)
	testLink string
	// exitLookup asks a lookup service through a client (ExitAddress); nil: exitlookup.Lookup
	exitLookup func(ctx context.Context, client *http.Client, id string) (exitlookup.Answer, error)
	// coreState is whether the daemon's core may hold its TUN and the generation of its state
	// (StartedService.CoreState); nil: no daemon, no core
	coreState func() (live bool, generation uint64)
	// coreStarted is whether the core's status is STARTED, which Info.connection reports only then (a core coming up
	// or going down is neither connected nor a profile's); nil: connected() alone
	coreStarted func() bool
	// daemonSteps counts the core's starts and stops (Host.Lifecycle; connected.go, lifecycle); nil: not counted
	daemonSteps func() uint64
	// connects counts the calls of Connect, under connecting
	connects uint64
	// inOwnDirectory: the daemon's working directory is this user's (boxdd's, Host.UserDirectory), where a URL
	// test's core keeps its files; nil: not asked
	inOwnDirectory func(userID string) bool
	// outsideProbe, where set, stands in for the services a check measures at (nodecheck.go)
	outsideProbe *probe.Options
	// testCores counts the URL tests' cores made
	testCores atomic.Int64
	// tracing: a trace runs (trace.go: one at a time)
	tracing atomic.Bool

	// logAlone writes a line to the daemon's own log, not to the core's, which the daemon's owner reads (sayOf); nil: nowhere
	logAlone func(level log.Level, line string)
	// slip are the slipstream clients beside the cores (slipstream.go)
	slip slipstream
	// background are the works on the nodes' rules and client keys no call waits for (noderules.go, nodeadmin.go); a
	// test waits for them before its directory goes
	background sync.WaitGroup
}

// GetInfo: the store's schema to a caller the store serves; to one it refuses (store.go's caller), 0, as from a daemon
// without one, so the window does not offer what each call of the store would refuse.
func (s *server) GetInfo(ctx context.Context, _ *nikopb.GetInfoRequest) (*nikopb.Info, error) {
	info := &nikopb.Info{NikoVersion: Version, CoreVersion: C.Version, Api: API, Connection: s.connectionNow(ctx),
		Private: s.private}
	if s.users.serves(ctx) {
		info.StoreSchema = int32(nikostore.Schema())
	}
	return info, nil
}

func (s *server) RouteTest(ctx context.Context, request *nikopb.RouteTestRequest) (*nikopb.RouteTestResult, error) {
	if request.Port > 65535 {
		return nil, status.Error(codes.InvalidArgument, "port over 65535")
	}
	core, release := s.core()
	if core == nil {
		return nil, status.Error(codes.FailedPrecondition, "the core does not run")
	}
	defer release()
	// the core's services from its context, the caller's cancellation from the request's
	coreCtx, cancel := context.WithCancel(core)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	result, err := routetest.Run(coreCtx, routetest.Query{
		Network: request.Network,
		Host:    request.Host,
		Port:    uint16(request.Port),
		Inbound: request.Inbound,
		Resolve: request.Resolve,
	})
	// what a stopped core or a gone caller left is no answer: the lookups failed for that, the rules were closing
	if core.Err() != nil {
		return nil, status.Error(codes.Aborted, "the core stopped during the test")
	}
	if ctx.Err() != nil {
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	if errors.Is(err, routetest.ErrTimeLimit) {
		return nil, status.Error(codes.DeadlineExceeded, err.Error())
	}
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return resultProto(result), nil
}

func resultProto(r *routetest.Result) *nikopb.RouteTestResult {
	answer := &nikopb.RouteTestResult{
		Index:       int32(r.Index),
		Rule:        r.Rule,
		Action:      r.Action,
		Outbound:    r.Outbound,
		Error:       r.Error,
		Destination: r.Destination,
		FakeIp:      r.FakeIP,
		Resolved:    r.Resolved,
		Notes:       r.Notes,
	}
	for _, step := range r.Steps {
		answer.Steps = append(answer.Steps, &nikopb.RouteTestStep{
			Index:    int32(step.Index),
			Rule:     step.Rule,
			Action:   step.Action,
			Resolved: step.Resolved,
			Note:     step.Note,
		})
	}
	return answer
}
