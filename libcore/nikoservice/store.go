package nikoservice

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"libcore/nikofmt"
	"libcore/nikopb"
	"libcore/nikoray"
	"libcore/nikostore"
	"libcore/nikosub"

	"github.com/sagernet/sing-box/experimental/boxdd"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// The store's calls: each on the store of the user who called (docs/design/desktop-stage3.md §4, decision 5), at
// <the user's directory in the daemon>/niko (boxdd's Host.UserDirectory: <its working directory>/users/<sha256 of the
// user's id>), beside boxdd's own files of that user. Who called is the daemon's word, from the call's transport
// (boxdd's Host.Caller, verifiedCaller): no word, no store.

// users are the daemon's users' stores, each opened at its first call and kept.
type users struct {
	// root is the daemon's working directory: its owner.json (restoreKeys)
	root string
	// home is a user's directory in the daemon (boxdd's Host.UserDirectory), the store's under it
	home func(userID string) string
	// caller is who called: the user whose store it is (verifiedCaller)
	caller func(context.Context) (string, error)
	// sealer: nil, the platform's
	sealer nikostore.Sealer
	// done ends the watchers with the daemon; nil: never
	done <-chan struct{}
	// ctx ends with done, cancel ends it
	ctx    context.Context
	cancel context.CancelFunc

	mu sync.Mutex
	// open are the stores opened, by their directory
	open  map[string]*user
	tasks atomic.Uint64
	// redact: the log's literals are to be set again (redact.go); redactMu: one setRedactions at a time
	redact   chan struct{}
	redactMu sync.Mutex
}

type user struct {
	store *nikostore.Store
	feed  *feed
	// updates are its subscriptions' (subscriptions.go)
	updates *updates
	// ruleSets are its rule-sets' downloads (rules.go)
	ruleSets *ruleSetUpdates
	// nodes are its raycontrol nodes' updates (nodes.go)
	nodes *nodeUpdates
	// rules are what its nodes' subscriptions enforce (noderules.go)
	rules nodeRules
	// testing: a test of its profiles runs (tests.go), one at a time as the app's
	testing atomic.Bool
	// importing and refreshing: an import (Import) or an update (Refresh) it asked for runs (runUserTask), one of each
	// at a time: a Refresh of hundreds of providers that do not answer goes on for hours, and no invite is refused
	// meanwhile
	importing, refreshing atomic.Bool
	// updating: a file of the window's update is being fetched for it (updates.go)
	updating atomic.Bool
	// traffic is what its profiles carried and the store has not yet (traffic.go)
	traffic countedTraffic
	// pings pace its TCP pings while it does not own the core (tests.go)
	pings pingLimit
	// keySpace sets its nodes' key references in the core apart from other users' (nodes.go's deviceKeys): the name
	// of its user's directory in the daemon, the sha256 of the user's id
	keySpace string
}

func newUsers(root string, home func(string) string, caller func(context.Context) (string, error), done <-chan struct{}) *users {
	u := &users{root: root, home: home, caller: caller, done: done, open: map[string]*user{}, redact: make(chan struct{}, 1)}
	u.ctx, u.cancel = context.WithCancel(context.Background())
	// the log's literals follow the stores' changes while the daemon runs (redact.go); a daemon without an end (the
	// tests') sets them only where it is told to
	if done != nil {
		go u.redactLoop()
	}
	if done != nil {
		go func() {
			<-done
			u.cancel()
		}()
	}
	return u
}

// context is the daemon's lifetime as a context: what a task runs in, which goes on without the call that asked.
func (u *users) context() context.Context { return u.ctx }

// opened are the stores open now.
func (u *users) opened() []*user {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []*user
	for _, opened := range u.open {
		out = append(out, opened)
	}
	return out
}

// verifiedCaller is the caller as the daemon verified it from the call's transport (boxdd's Host.Caller), the user it
// checks its owner by: on Linux the uid of the socket's peer (SO_PEERCRED), on Windows the SID of the window's token
// the pipe verified, "local" in development mode; never the request's or its metadata. A call the daemon names no one
// for has no store (UNAUTHENTICATED), not a store shared. Development mode's caller, whom no one verified (TCP without
// transport credentials, which boxdd takes for "local"), is taken from this machine alone: development mode listens on
// 127.0.0.1, but a store of secrets does not lean on that.
func verifiedCaller(caller func(context.Context) (boxdd.Caller, error)) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		c, err := caller(ctx)
		if err != nil {
			return "", status.Error(codes.Unauthenticated, status.Convert(err).Message())
		}
		if c.UserID == "" {
			return "", status.Error(codes.Unauthenticated, "the daemon named no caller")
		}
		if c.Development {
			if p, ok := peer.FromContext(ctx); !ok || !onThisMachine(p.Addr) {
				return "", status.Error(codes.PermissionDenied, "development mode's store is this machine's alone")
			}
		}
		return c.UserID, nil
	}
}

// onThisMachine: a caller on this machine, TCP from a loopback address (development mode listens on 127.0.0.1 alone,
// but a store of secrets does not lean on that), or a test's connection within the process (bufconn).
func onThisMachine(addr net.Addr) bool {
	if tcp, ok := addr.(*net.TCPAddr); ok {
		return tcp.IP.IsLoopback()
	}
	return addr != nil && addr.Network() == "bufconn"
}

// ownerUID is the caller's uid, for a config that keeps something to its owner (nikoconf.Input.OwnerUID): on Linux
// the uid the daemon verified (the caller's name there, in decimal); in development mode, where no one is verified
// and the caller is "local", the daemon's own user, who started it. nil elsewhere.
func (u *users) ownerUID(ctx context.Context) *int {
	if u == nil || runtime.GOOS != "linux" {
		return nil
	}
	id, err := u.caller(ctx)
	if err != nil {
		return nil
	}
	uid, err := strconv.Atoi(id)
	if err != nil || uid < 0 || strconv.Itoa(uid) != id {
		if id != developmentUser {
			return nil
		}
		uid = os.Getuid()
	}
	return &uid
}

// developmentUser is boxdd's name for the caller of development mode.
const developmentUser = "local"

// sharedDaemon: the daemon serves other users than the one who runs it, as far as the caller shows (nikoconf's
// Input.SharedDaemon). A daemon a user runs for themselves is development mode's, or one whose verified caller is
// the daemon's own user; root's daemon, and a system service that verifies who calls (Windows), serve the computer.
// A caller not known is not the daemon's own.
func (u *users) sharedDaemon(ctx context.Context) bool {
	if u == nil {
		return true
	}
	id, err := u.caller(ctx)
	if err != nil {
		return true
	}
	return sharedDaemon(runtime.GOOS, id, os.Geteuid())
}

func sharedDaemon(system, caller string, euid int) bool {
	if system == "windows" {
		return caller != developmentUser
	}
	if euid == 0 {
		return true
	}
	return caller != developmentUser && caller != strconv.Itoa(euid)
}

// serves: whether the caller has a store here, without opening it.
func (u *users) serves(ctx context.Context) bool {
	if u == nil {
		return false
	}
	_, err := u.caller(ctx)
	return err == nil
}

// user is the caller's store, opened if it is not yet.
func (u *users) user(ctx context.Context) (*user, error) {
	if u == nil {
		return nil, status.Error(codes.Unimplemented, "no store")
	}
	id, err := u.caller(ctx)
	if err != nil {
		return nil, err
	}
	return u.openDir(u.dirOf(id))
}

// dirOf is the directory of a user's store: in the user's directory in the daemon, beside boxdd's own files of that
// user.
func (u *users) dirOf(id string) string {
	return filepath.Join(u.home(id), "niko")
}

// openDir is the store of a user's directory, opened if it is not yet.
func (u *users) openDir(dir string) (*user, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if opened := u.open[dir]; opened != nil {
		return opened, nil
	}
	f := newFeed()
	store, err := nikostore.Open(dir, nikostore.Options{
		Sealer: u.sealer,
		OnChange: func(c nikostore.Change) {
			f.publish(&nikopb.Change{Kind: changeKind(c.Kind), Ids: c.IDs})
			if c.Kind == nikostore.KindNodes || c.Kind == nikostore.KindGroups {
				u.redactionsChanged()
			}
		},
	})
	if errors.Is(err, nikostore.ErrNewerSchema) {
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "the store: "+err.Error())
	}
	opened := &user{store: store, feed: f, updates: newUpdates(), ruleSets: newRuleSetUpdates(), nodes: newNodeUpdates(),
		keySpace: filepath.Base(filepath.Dir(dir))}
	u.open[dir] = opened
	u.redactionsChanged()
	return opened, nil
}

func changeKind(kind nikostore.Kind) nikopb.Change_Kind {
	switch kind {
	case nikostore.KindProfiles:
		return nikopb.Change_PROFILES
	case nikostore.KindGroups:
		return nikopb.Change_GROUPS
	case nikostore.KindSelected:
		return nikopb.Change_SELECTED
	case nikostore.KindSettings:
		return nikopb.Change_SETTINGS
	case nikostore.KindRules:
		return nikopb.Change_RULES
	case nikostore.KindNodes:
		return nikopb.Change_NODES
	case nikostore.KindTests:
		return nikopb.Change_TESTS
	case nikostore.KindTraffic:
		return nikopb.Change_TRAFFIC
	}
	return nikopb.Change_KIND_UNSPECIFIED
}

// storeError is a store's error as its gRPC status.
func storeError(err error) error {
	switch {
	case errors.Is(err, nikostore.ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, nikostore.ErrInvalid):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, nikostore.ErrRefused):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, nikostore.ErrUnsupported):
		return status.Error(codes.Unimplemented, err.Error())
	case errors.Is(err, nikostore.ErrFull):
		return status.Error(codes.ResourceExhausted, err.Error())
	}
	return status.Error(codes.Internal, err.Error())
}

func profileProto(p nikostore.Profile) *nikopb.Profile {
	profile := &nikopb.Profile{Id: p.ID, GroupId: p.Group, Order: p.Order, Type: p.Type, Name: p.Name,
		Address: p.Address, BeanJson: string(p.Bean), Up: p.Traffic.Up, Down: p.Traffic.Down}
	if t := p.Test; t != nil {
		profile.Test = &nikopb.ProfileTest{Id: p.ID, Status: nikopb.ProfileTest_Status(t.Status), PingMs: t.Ping,
			Error: t.Error, Mode: nikopb.TestRequest_Mode(t.Mode)}
	}
	return profile
}

func (s *server) groupProto(u *user, g nikostore.Group) *nikopb.Group {
	kind := nikopb.Group_BASIC
	if g.Type == nikostore.GroupSubscription {
		kind = nikopb.Group_SUBSCRIPTION
	}
	return &nikopb.Group{Id: g.ID, Order: g.Order, Name: g.Name, Ungrouped: g.Ungrouped, Type: kind,
		Profiles: int32(g.Profiles), Subscription: subscriptionProto(g.Subscription, u.updates.isRunning(g.ID)),
		NodeId: g.Node, AutoSelect: &g.AutoSelect, FrontProxy: &g.FrontProxy, LandingProxy: &g.LandingProxy}
}

// withNode is a profile as NikoService gives it, the node whose row it is named: the node of its group.
func withNode(u *user, p *nikopb.Profile) *nikopb.Profile {
	p.NodeId = nodeOfGroup(u, p.GroupId)
	return p
}

func (s *server) Watch(_ *nikopb.WatchRequest, stream grpc.ServerStreamingServer[nikopb.Change]) error {
	u, err := s.users.user(stream.Context())
	if err != nil {
		return err
	}
	// a window: rules that came while the daemon knew no caller to start the core for are in force from now
	// (noderules.go)
	u.rules.remember(stream.Context())
	s.background.Go(func() {
		s.applyRules(u)
		s.applyLAN(u, true)
	})
	w, revision := u.feed.subscribe()
	defer u.feed.unsubscribe(w)
	if err = stream.Send(&nikopb.Change{Revision: revision, Reset_: true}); err != nil {
		return err
	}
	for {
		select {
		case <-stream.Context().Done():
			return status.FromContextError(stream.Context().Err()).Err()
		case <-s.users.done:
			return status.Error(codes.Unavailable, "the daemon stops")
		case change := <-w.changes:
			if err = stream.Send(u.feed.next(w, change)); err != nil {
				return err
			}
		}
	}
}

func (s *server) ListGroups(ctx context.Context, _ *nikopb.Empty) (*nikopb.GroupList, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	list := &nikopb.GroupList{}
	for _, g := range u.store.Groups() {
		list.Groups = append(list.Groups, s.groupProto(u, g))
	}
	return list, nil
}

func (s *server) ListProfiles(ctx context.Context, request *nikopb.ListProfilesRequest) (*nikopb.ProfileList, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := u.traffic.with(func() ([]nikostore.Profile, error) { return u.store.Profiles(request.GroupId) })
	if err != nil {
		return nil, storeError(err)
	}
	nodes := map[int64]string{}
	for _, g := range u.store.Groups() {
		nodes[g.ID] = g.Node
	}
	list := &nikopb.ProfileList{}
	for _, row := range rows {
		p := profileProto(row)
		p.NodeId = nodes[p.GroupId]
		list.Profiles = append(list.Profiles, p)
	}
	return list, nil
}

func (s *server) GetProfile(ctx context.Context, request *nikopb.ProfileId) (*nikopb.Profile, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := u.traffic.with(func() ([]nikostore.Profile, error) {
		p, err := u.store.Profile(request.Id)
		return []nikostore.Profile{p}, err
	})
	if err != nil {
		return nil, storeError(err)
	}
	return withNode(u, profileProto(rows[0])), nil
}

func (s *server) SaveProfile(ctx context.Context, request *nikopb.Profile) (*nikopb.Profile, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	saved, err := u.store.SaveProfile(nikostore.Profile{ID: request.Id, Group: request.GroupId, Type: request.Type,
		Bean: []byte(request.BeanJson)})
	if err != nil {
		return nil, storeError(err)
	}
	return withNode(u, profileProto(saved)), nil
}

func (s *server) DeleteProfiles(ctx context.Context, request *nikopb.ProfileIds) (*nikopb.Empty, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	if _, err = u.store.DeleteProfiles(request.Ids); err != nil {
		return nil, storeError(err)
	}
	return &nikopb.Empty{}, nil
}

func (s *server) Select(ctx context.Context, request *nikopb.ProfileId) (*nikopb.Empty, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	if err = u.store.Select(request.Id); err != nil {
		return nil, storeError(err)
	}
	return &nikopb.Empty{}, nil
}

func (s *server) GetSelected(ctx context.Context, _ *nikopb.Empty) (*nikopb.ProfileId, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	return &nikopb.ProfileId{Id: u.store.Selected()}, nil
}

func (s *server) ShareProfile(ctx context.Context, request *nikopb.ProfileId) (*nikopb.ShareLink, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	p, err := u.store.ProfileToShare(request.Id)
	if err != nil {
		return nil, storeError(err)
	}
	bean, err := nikofmt.DecodeBean(p.Type, p.Bean)
	if err != nil {
		return nil, status.Error(codes.Internal, "the profile's bean: "+err.Error())
	}
	link, err := nikofmt.ShareLink(bean)
	if err != nil {
		return nil, status.Error(codes.Unimplemented, "no link for this profile: "+err.Error())
	}
	return &nikopb.ShareLink{Link: link}, nil
}

func (s *server) MoveProfiles(ctx context.Context, request *nikopb.MoveRequest) (*nikopb.Empty, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	if err = u.store.MoveProfiles(request.Ids, request.GroupId, request.Before); err != nil {
		return nil, storeError(err)
	}
	return &nikopb.Empty{}, nil
}

func (s *server) SaveGroup(ctx context.Context, request *nikopb.Group) (*nikopb.Group, error) {
	switch request.Type {
	case nikopb.Group_SUBSCRIPTION:
		return s.saveSubscriptionGroup(ctx, request)
	case nikopb.Group_BASIC:
	default:
		return nil, status.Error(codes.InvalidArgument, "no such type of group")
	}
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	auto, front, landing := groupChoices(u, request)
	saved, err := u.store.SaveGroup(nikostore.Group{ID: request.Id, Name: request.Name, AutoSelect: auto,
		FrontProxy: front, LandingProxy: landing})
	if err != nil {
		return nil, storeError(err)
	}
	return s.groupProto(u, saved), nil
}

// groupChoices are the group's best profile's choice, and its front and landing proxies, as SaveGroup leaves them: what
// the request says, else (a window of an older API) the group's own.
func groupChoices(u *user, request *nikopb.Group) (auto bool, front, landing int64) {
	for _, g := range u.store.Groups() {
		if g.ID == request.Id {
			auto, front, landing = g.AutoSelect, g.FrontProxy, g.LandingProxy
		}
	}
	if request.AutoSelect != nil {
		auto = *request.AutoSelect
	}
	if request.FrontProxy != nil {
		front = *request.FrontProxy
	}
	if request.LandingProxy != nil {
		landing = *request.LandingProxy
	}
	return auto, front, landing
}

func (s *server) DeleteGroup(ctx context.Context, request *nikopb.GroupId) (*nikopb.Empty, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	if err = u.store.DeleteGroup(request.Id); err != nil {
		return nil, storeError(err)
	}
	return &nikopb.Empty{}, nil
}

// The import (D-ADD-03, -04, -09): what the app's import reads of a text (nikofmt.ParseText), its parsers' settings
// the app's defaults until the desktop has settings of its own; a subscription's link imports the subscription
// (subscriptions.go).

const (
	// maxInput is the most an input may be: the gRPC message's own limit
	maxInput = 4 << 20
	// maxImport is the most profiles one import adds
	maxImport = 10000
)

// errOverImport: an input of more profiles than one import adds, refused by Recognize as by Import
var errOverImport = status.Error(codes.InvalidArgument, "over "+strconv.Itoa(maxImport)+" profiles in one import")

// inputText is the text of an input: its text, else its file's content.
func inputText(input *nikopb.ImportInput) (string, error) {
	if input == nil {
		return "", nil
	}
	if len(input.Text)+len(input.File) > maxInput {
		return "", status.Error(codes.InvalidArgument, "the input is over "+strconv.Itoa(maxInput>>20)+" MiB")
	}
	if input.Text != "" {
		return input.Text, nil
	}
	// an archive is no text: its entries are read each (parseInput)
	if zipInput(input) {
		return "", nil
	}
	return nikofmt.DecodeUTF8(input.File), nil
}

func (s *server) Recognize(ctx context.Context, input *nikopb.ImportInput) (*nikopb.ImportPreview, error) {
	text, err := inputText(input)
	if err != nil {
		return nil, err
	}
	if nikoray.Matches(text) {
		node, err := s.nodePreview(ctx, text)
		if err != nil {
			return nil, err
		}
		return &nikopb.ImportPreview{Kind: nikopb.ImportPreview_NODE, Node: node}, nil
	}
	if link := nikofmt.KtTrim(text); !strings.ContainsAny(link, "\n\r") {
		if _, ok := nikosub.ParseDeepLink(link); ok {
			return &nikopb.ImportPreview{Kind: nikopb.ImportPreview_SUBSCRIPTION, Subscription: link}, nil
		}
	}
	beans, err := parseInput(input, text)
	var found *nikofmt.SubscriptionFound
	if errors.As(err, &found) {
		return &nikopb.ImportPreview{Kind: nikopb.ImportPreview_SUBSCRIPTION, Subscription: found.Link}, nil
	}
	if _, ok := status.FromError(err); ok && err != nil {
		return nil, err
	}
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	if len(beans) > maxImport {
		return nil, errOverImport
	}
	preview := &nikopb.ImportPreview{}
	for _, bean := range beans {
		preview.Kind = nikopb.ImportPreview_PROFILES
		preview.Profiles = append(preview.Profiles, &nikopb.Profile{Type: nikofmt.TypeName(bean),
			Name: nikofmt.DisplayName(bean), Address: nikofmt.DisplayAddress(bean)})
	}
	return preview, nil
}

func (s *server) Import(request *nikopb.ImportRequest, stream grpc.ServerStreamingServer[nikopb.TaskProgress]) error {
	u, err := s.users.user(stream.Context())
	if err != nil {
		return err
	}
	text, err := inputText(request.Input)
	if err != nil {
		return err
	}
	task := "import-" + strconv.FormatUint(s.users.tasks.Add(1), 10)
	// the task goes on without the stream: its result comes in Watch too
	return runUserTask(&u.importing, errImportRuns, stream, func(progress func(*nikopb.TaskProgress)) *nikopb.TaskProgress {
		return s.importText(u, task, request.Input, text, request.GroupId, request.Pin, progress)
	})
}

// importText runs an import to its end and tells its result to the user's watchers; a subscription's link is the
// import of that subscription (importSubscription).
func (s *server) importText(u *user, task string, input *nikopb.ImportInput, text string, group int64, pin string,
	progress func(*nikopb.TaskProgress)) *nikopb.TaskProgress {
	result := &nikopb.TaskProgress{TaskId: task, Done: true}
	fail := func(err error) {
		st := status.Convert(err)
		result.Code, result.Error = int32(st.Code()), st.Message()
	}
	// a raycontrol node's invite or device package (nodes.go)
	if nikoray.Matches(text) {
		return s.importNode(u, task, text, pin, progress)
	}
	if link := nikofmt.KtTrim(text); !strings.ContainsAny(link, "\n\r") {
		if deep, ok := nikosub.ParseDeepLink(link); ok {
			return s.importSubscription(u, task, deep, progress)
		}
	}
	beans, err := parseInput(input, text)
	var found *nikofmt.SubscriptionFound
	_, refused := status.FromError(err)
	switch {
	case errors.As(err, &found):
		if link, ok := subscriptionOfLink(found.Link); ok {
			return s.importSubscription(u, task, link, progress)
		}
		fail(status.Error(codes.Unimplemented, "a whole group shared as sn://subscription: not read by this daemon"))
	case err != nil && refused:
		fail(err)
	case err != nil:
		fail(status.Error(codes.Internal, err.Error()))
	case len(beans) == 0:
		fail(status.Error(codes.InvalidArgument, "no link this daemon reads"))
	case len(beans) > maxImport:
		fail(errOverImport)
	default:
		added, err := u.store.AddProfiles(group, beans)
		if err != nil {
			fail(storeError(err))
			break
		}
		for _, p := range added {
			result.Ids = append(result.Ids, p.ID)
		}
		result.Line = "profiles added: " + strconv.Itoa(len(added))
	}
	u.feed.publish(&nikopb.Change{Kind: nikopb.Change_TASK, Task: proto.Clone(result).(*nikopb.TaskProgress)})
	return result
}
