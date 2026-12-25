package nikoservice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"libcore/nikofmt"
	"libcore/nikopb"
	"libcore/raysub"

	"github.com/sagernet/sing-box/daemon"
	"github.com/sagernet/sing-box/experimental/boxdd"
	"github.com/sagernet/sing-box/log"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

const (
	naiveLink = "naive+https://niko:examplepass0000000000000@203.0.113.7:443?sni=naive.example.com#naive"
	socksLink = "socks5://user:fake-pass@198.51.100.40:1080#SOCKS5"
	subLink   = "https://sub.example/s/0123456789abcdef0123"
)

// serve is NikoService on an in-memory connection, its client, and the server.
func serve(t *testing.T, s *server) nikopb.NikoServiceClient {
	t.Helper()
	// no test's node is asked for its lists over the network, and no work outlives its test's directory
	if s.fetchRules == nil {
		s.fetchRules = func(context.Context, raysub.Request, string, string, string, int64) (time.Time, error) {
			return time.Time{}, raysub.ErrRulesNotHeld
		}
	}
	t.Cleanup(s.background.Wait)
	listener := bufconn.Listen(1 << 20)
	g := grpc.NewServer()
	nikopb.RegisterNikoServiceServer(g, s)
	go g.Serve(listener)
	t.Cleanup(g.Stop)
	conn, err := grpc.NewClient("passthrough:///nikod", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return nikopb.NewNikoServiceClient(conn)
}

func storeServer(root string) *server {
	return &server{users: localUsers(root, nil)}
}

// daemonHome is a user's directory as boxdd gives it (Host.UserDirectory, its userWorkingDirectory): <root>/users/<sha256
// of the user's id>.
func daemonHome(root string) func(string) string {
	return func(id string) string {
		digest := sha256.Sum256([]byte(id))
		return filepath.Join(root, "users", hex.EncodeToString(digest[:]))
	}
}

// developmentCaller is development mode's caller as boxdd names it (Host.Caller): "local", no one verified.
func developmentCaller(context.Context) (boxdd.Caller, error) {
	return boxdd.Caller{UserID: "local", Development: true}, nil
}

// localUsers are the stores of a daemon in development mode, its working directory root: its caller "local" from
// this machine (the tests' in-memory connection).
func localUsers(root string, done <-chan struct{}) *users {
	return newUsers(root, daemonHome(root), verifiedCaller(developmentCaller), done)
}

func code(err error) codes.Code { return status.Code(err) }

// changes reads a Watch stream into a channel.
func changes(t *testing.T, client nikopb.NikoServiceClient) <-chan *nikopb.Change {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	stream, err := client.Watch(ctx, &nikopb.WatchRequest{})
	if err != nil {
		t.Fatal(err)
	}
	out := make(chan *nikopb.Change, 64)
	go func() {
		defer close(out)
		for {
			c, err := stream.Recv()
			if err != nil {
				return
			}
			out <- c
		}
	}()
	return out
}

func next(t *testing.T, ch <-chan *nikopb.Change) *nikopb.Change {
	t.Helper()
	select {
	case c, ok := <-ch:
		if !ok {
			t.Fatal("Watch ended")
		}
		return c
	case <-time.After(10 * time.Second):
		t.Fatal("no change from Watch")
	}
	return nil
}

func expectChange(t *testing.T, ch <-chan *nikopb.Change, revision uint64, kind nikopb.Change_Kind, ids ...int64) *nikopb.Change {
	t.Helper()
	c := next(t, ch)
	if c.Revision != revision || c.Kind != kind || c.Reset_ || !reflect.DeepEqual(c.Ids, ids) {
		t.Fatalf("change %v, want revision %d %v %v", c, revision, kind, ids)
	}
	return c
}

func runImport(t *testing.T, client nikopb.NikoServiceClient, text string, group int64) *nikopb.TaskProgress {
	t.Helper()
	stream, err := client.Import(context.Background(), &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: text}, GroupId: group})
	if err != nil {
		t.Fatal(err)
	}
	var last *nikopb.TaskProgress
	for {
		p, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		last = p
	}
	if last == nil || !last.Done {
		t.Fatalf("no result: %v", last)
	}
	return last
}

// An imported link is seen through Watch, then read, saved, moved and deleted; what the store holds is the parser's
// bean, and it is there again for a daemon started anew.
func TestImportWatch(t *testing.T) {
	root := t.TempDir()
	client := serve(t, storeServer(root))
	ctx := context.Background()
	watch := changes(t, client)
	if first := next(t, watch); !first.Reset_ || first.Revision != 0 {
		t.Fatalf("the first change: %v", first)
	}

	// recognized, nothing written
	preview, err := client.Recognize(ctx, &nikopb.ImportInput{Text: naiveLink + "\n" + socksLink})
	if err != nil || preview.Kind != nikopb.ImportPreview_PROFILES || len(preview.Profiles) != 2 {
		t.Fatalf("%v %v", preview, err)
	}
	if p := preview.Profiles[1]; p.Type != "socks" || p.Name != "SOCKS5" || p.Address != "198.51.100.40:1080" || p.Id != 0 || p.BeanJson != "" {
		t.Fatalf("a recognized row: %v", p)
	}
	if list, _ := client.ListProfiles(ctx, &nikopb.ListProfilesRequest{}); len(list.Profiles) != 0 {
		t.Fatalf("written: %v", list)
	}
	// from a file's content as well
	if preview, err = client.Recognize(ctx, &nikopb.ImportInput{File: []byte(socksLink + "\r\n"), FileName: "links.txt"}); err != nil ||
		len(preview.Profiles) != 1 {
		t.Fatalf("a file: %v %v", preview, err)
	}

	// imported: the profiles, then the task's result
	result := runImport(t, client, naiveLink+"\n"+socksLink, 0)
	if result.Code != 0 || !reflect.DeepEqual(result.Ids, []int64{1, 2}) || result.TaskId == "" {
		t.Fatalf("the result: %v", result)
	}
	expectChange(t, watch, 1, nikopb.Change_PROFILES, 1, 2)
	if task := expectChange(t, watch, 2, nikopb.Change_TASK); task.Task.TaskId != result.TaskId || !reflect.DeepEqual(task.Task.Ids, result.Ids) {
		t.Fatalf("the task in Watch: %v", task)
	}

	list, err := client.ListProfiles(ctx, &nikopb.ListProfilesRequest{})
	if err != nil || len(list.Profiles) != 2 || list.Profiles[0].Name != "naive" || list.Profiles[0].Type != "naive" ||
		list.Profiles[0].GroupId != 1 || list.Profiles[1].Order != 2 || list.Profiles[0].BeanJson != "" {
		t.Fatalf("%v %v", list, err)
	}
	p, err := client.GetProfile(ctx, &nikopb.ProfileId{Id: 2})
	if err != nil {
		t.Fatal(err)
	}
	bean, _ := nikofmt.ParseLink(socksLink, nikofmt.DefaultSettings)
	want, _ := json.Marshal(bean)
	if !sameJSON(t, []byte(p.BeanJson), want) {
		t.Fatalf("the bean: %s, want %s", p.BeanJson, want)
	}

	// a group of the user's, the profile edited, moved into it, the other deleted
	groups, err := client.ListGroups(ctx, &nikopb.Empty{})
	if err != nil || len(groups.Groups) != 1 || !groups.Groups[0].Ungrouped || groups.Groups[0].Profiles != 2 {
		t.Fatalf("%v %v", groups, err)
	}
	work, err := client.SaveGroup(ctx, &nikopb.Group{Name: "work"})
	if err != nil || work.Id != 2 {
		t.Fatalf("%v %v", work, err)
	}
	expectChange(t, watch, 3, nikopb.Change_GROUPS, 2)
	edited := strings.Replace(p.BeanJson, `"name":"SOCKS5"`, `"name":"edited"`, 1)
	saved, err := client.SaveProfile(ctx, &nikopb.Profile{Id: 2, Type: "socks", BeanJson: edited})
	if err != nil || saved.Name != "edited" || !strings.Contains(saved.BeanJson, `"edited"`) {
		t.Fatalf("%v %v", saved, err)
	}
	expectChange(t, watch, 4, nikopb.Change_PROFILES, 2)
	if _, err = client.MoveProfiles(ctx, &nikopb.MoveRequest{Ids: []int64{2}, GroupId: work.Id}); err != nil {
		t.Fatal(err)
	}
	expectChange(t, watch, 5, nikopb.Change_PROFILES, 2)
	if _, err = client.DeleteProfiles(ctx, &nikopb.ProfileIds{Ids: []int64{1, 7}}); err != nil {
		t.Fatal(err)
	}
	expectChange(t, watch, 6, nikopb.Change_PROFILES, 1)
	if list, _ = client.ListProfiles(ctx, &nikopb.ListProfilesRequest{GroupId: work.Id}); len(list.Profiles) != 1 || list.Profiles[0].Id != 2 {
		t.Fatalf("work: %v", list)
	}

	// what is refused, and how
	for name, err := range map[string]error{
		"no profile":              second(client.GetProfile(ctx, &nikopb.ProfileId{Id: 1})),
		"no group's list":         second(client.ListProfiles(ctx, &nikopb.ListProfilesRequest{GroupId: 9})),
		"a bean of another type":  second(client.SaveProfile(ctx, &nikopb.Profile{Id: 2, Type: "naive", BeanJson: edited})),
		"not a bean":              second(client.SaveProfile(ctx, &nikopb.Profile{Type: "socks", BeanJson: `{"port": 1}`})),
		"a subscription's group":  second(client.SaveGroup(ctx, &nikopb.Group{Name: "s", Type: nikopb.Group_SUBSCRIPTION})),
		"the ungrouped group":     second(client.DeleteGroup(ctx, &nikopb.GroupId{Id: 1})),
		"a move into no group":    second(client.MoveProfiles(ctx, &nikopb.MoveRequest{Ids: []int64{2}, GroupId: 9})),
		"an import into no group": taskError(runImport(t, client, socksLink, 9)),
		"an import of nothing":    taskError(runImport(t, client, "hello", 0)),
		"a node's broken invite":  taskError(runImport(t, client, "the invite: rcinv1:eyJ0ZXN0IjoxfQ", 0)),
	} {
		want := map[string]codes.Code{
			"no profile": codes.NotFound, "no group's list": codes.NotFound, "a bean of another type": codes.InvalidArgument,
			"not a bean": codes.InvalidArgument, "a subscription's group": codes.InvalidArgument,
			"the ungrouped group": codes.FailedPrecondition, "a move into no group": codes.NotFound,
			"an import into no group": codes.NotFound,
			"an import of nothing":    codes.InvalidArgument, "a node's broken invite": codes.InvalidArgument,
		}[name]
		if code(err) != want {
			t.Errorf("%s: %v, want %v", name, err, want)
		}
	}
	// the failed tasks' results in Watch too, nothing else changed
	for revision := uint64(7); revision <= 9; revision++ {
		if c := expectChange(t, watch, revision, nikopb.Change_TASK); c.Task.Code == 0 || len(c.Task.Ids) != 0 {
			t.Fatalf("a failed task: %v", c)
		}
	}
	// an input over its limit (the daemon's gRPC limit is the same: here, past it)
	if _, err = (&server{}).Recognize(ctx, &nikopb.ImportInput{Text: strings.Repeat("x", maxInput+1)}); code(err) != codes.InvalidArgument {
		t.Errorf("an input over its limit: %v", err)
	}
	// more profiles than one import adds: refused already in the preview, not first by the import
	over := strings.Repeat(socksLink+"\n", maxImport+1)
	if _, err = (&server{}).Recognize(ctx, &nikopb.ImportInput{Text: over}); code(err) != codes.InvalidArgument {
		t.Errorf("a preview over the import's limit: %v", err)
	}
	// a subscription's link recognized as one
	preview, err = client.Recognize(ctx, &nikopb.ImportInput{Text: socksLink + "\n" + subLink})
	if err != nil || preview.Kind != nikopb.ImportPreview_SUBSCRIPTION || preview.Subscription != subLink || len(preview.Profiles) != 0 {
		t.Fatalf("%v %v", preview, err)
	}
	if preview, err = client.Recognize(ctx, &nikopb.ImportInput{Text: "hello"}); err != nil || preview.Kind != nikopb.ImportPreview_NOTHING {
		t.Fatalf("%v %v", preview, err)
	}

	// the group deleted with its profile
	if _, err = client.DeleteGroup(ctx, &nikopb.GroupId{Id: work.Id}); err != nil {
		t.Fatal(err)
	}
	expectChange(t, watch, 10, nikopb.Change_GROUPS, work.Id)
	expectChange(t, watch, 11, nikopb.Change_PROFILES, 2)

	// a daemon started again: the store as it was, the revisions from 0
	result = runImport(t, client, socksLink, 0)
	again := serve(t, storeServer(root))
	if first := next(t, changes(t, again)); !first.Reset_ || first.Revision != 0 {
		t.Fatalf("the first change again: %v", first)
	}
	if list, err = again.ListProfiles(ctx, &nikopb.ListProfilesRequest{}); err != nil || len(list.Profiles) != 1 ||
		list.Profiles[0].Id != result.Ids[0] || list.Profiles[0].Name != "SOCKS5" {
		t.Fatalf("again: %v %v", list, err)
	}
	// in development mode's user's directory, beside boxdd's own files of that user
	digest := sha256.Sum256([]byte("local"))
	if _, err = os.Stat(filepath.Join(root, "users", hex.EncodeToString(digest[:]), "niko", "store.json")); err != nil {
		t.Fatal(err)
	}
}

func second[T any](_ T, err error) error { return err }

func taskError(p *nikopb.TaskProgress) error {
	if p.Code == 0 {
		return nil
	}
	return status.Error(codes.Code(p.Code), p.Error)
}

func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(x, y)
}

// Each user has a store of its own, where the daemon says (Host.UserDirectory), as the daemon names the caller
// (Host.Caller); a caller the daemon does not name has none.
func TestUsers(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	host := &userHost{ctx: ctx, home: daemonHome(t.TempDir())}
	client := serve(t, newServer(host, root))
	as := func(who string) context.Context {
		return metadata.AppendToOutgoingContext(context.Background(), "test-transport-user", who)
	}
	alice, bob := "1000", "S-1-5-21-0-0-0-1001"
	stream, err := client.Import(as(alice), &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: socksLink}})
	if err != nil {
		t.Fatal(err)
	}
	if p, err := stream.Recv(); err != nil || p.Code != 0 {
		t.Fatalf("%v %v", p, err)
	}
	list, err := client.ListProfiles(as(alice), &nikopb.ListProfilesRequest{})
	if err != nil || len(list.Profiles) != 1 {
		t.Fatalf("alice: %v %v", list, err)
	}
	if _, err = client.Select(as(alice), &nikopb.ProfileId{Id: list.Profiles[0].Id}); err != nil {
		t.Fatal(err)
	}
	if _, err = client.UpdateSettings(as(alice), &nikopb.SettingsUpdate{Settings: &nikopb.Settings{MixedPort: 3080},
		Fields: []string{"mixed_port"}}); err != nil {
		t.Fatal(err)
	}
	// bob: none of alice's profiles, choice or settings
	if list, err := client.ListProfiles(as(bob), &nikopb.ListProfilesRequest{}); err != nil || len(list.Profiles) != 0 {
		t.Fatalf("bob sees: %v %v", list, err)
	}
	if selected, err := client.GetSelected(as(bob), &nikopb.Empty{}); err != nil || selected.Id != 0 {
		t.Fatalf("bob's selection: %v %v", selected, err)
	}
	if settings, err := client.GetSettings(as(bob), &nikopb.Empty{}); err != nil || settings.MixedPort == 3080 {
		t.Fatalf("bob's settings: %v %v", settings, err)
	}
	if settings, err := client.GetSettings(as(alice), &nikopb.Empty{}); err != nil || settings.MixedPort != 3080 {
		t.Fatalf("alice's settings: %v %v", settings, err)
	}
	// each store in its user's directory the daemon gave, none in the working directory
	for who, profiles := range map[string]int{alice: 1, bob: 0} {
		data, err := os.ReadFile(filepath.Join(host.home(who), "niko", "store.json"))
		if err != nil {
			t.Fatalf("%s: %v", who, err)
		}
		if got := strings.Count(string(data), "198.51.100.40"); got != profiles {
			t.Fatalf("%s's store.json: %d of alice's profile", who, got)
		}
	}
	if _, err = os.Stat(filepath.Join(root, "users")); !os.IsNotExist(err) {
		t.Fatalf("a store beside the daemon's directories: %v", err)
	}

	// no caller named: no store, and the info says so
	for name, call := range map[string]func(context.Context) error{
		"ListProfiles": func(ctx context.Context) error {
			_, err := client.ListProfiles(ctx, &nikopb.ListProfilesRequest{})
			return err
		},
		"GetSettings": func(ctx context.Context) error { _, err := client.GetSettings(ctx, &nikopb.Empty{}); return err },
		"Connect":     func(ctx context.Context) error { _, err := client.Connect(ctx, &nikopb.ConnectRequest{}); return err },
	} {
		if err = call(context.Background()); code(err) != codes.Unauthenticated {
			t.Errorf("%s without a caller: %v", name, err)
		}
	}
	if info, err := client.GetInfo(context.Background(), &nikopb.GetInfoRequest{}); err != nil || info.StoreSchema != 0 {
		t.Fatalf("the info without a caller: %v %v", info, err)
	}
	if info, err := client.GetInfo(as(bob), &nikopb.GetInfoRequest{}); err != nil || info.StoreSchema == 0 {
		t.Fatalf("the info to bob: %v %v", info, err)
	}
	if _, err = (&server{}).ListGroups(context.Background(), &nikopb.Empty{}); code(err) != codes.Unimplemented {
		t.Fatalf("no store: %v", err)
	}
}

// userHost is the daemon as NikoService sees it, its transport's word on the caller played by a test's metadata (the
// fork's own tests check that the real one takes the transport's, not the metadata's).
type userHost struct {
	ctx  context.Context
	home func(string) string
}

func (h *userHost) Context() context.Context               { return h.ctx }
func (h *userHost) StartedService() *daemon.StartedService { return nil }
func (h *userHost) Logger() log.ContextLogger              { return log.NewNOPFactory().Logger() }
func (h *userHost) StartService(context.Context, string, *boxdd.SystemProxy, func() error) error {
	return status.Error(codes.PermissionDenied, "not here")
}
func (h *userHost) UserDirectory(id string) string { return h.home(id) }
func (h *userHost) Private() bool                  { return false }
func (h *userHost) Lifecycle() uint64              { return 0 }
func (h *userHost) OnClose(func())                 {}
func (h *userHost) Caller(ctx context.Context) (boxdd.Caller, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	if who := md.Get("test-transport-user"); len(who) == 1 {
		return boxdd.Caller{UserID: who[0], Directory: h.home(who[0])}, nil
	}
	return boxdd.Caller{}, status.Error(codes.Unauthenticated, "missing Linux peer authentication")
}

// The daemon's word on the caller as the store takes it: the user it names; no one, or an empty user, no store
// (UNAUTHENTICATED); development mode's "local" from this machine only, a caller no one verified from elsewhere refused.
func TestVerifiedCaller(t *testing.T) {
	named := func(c boxdd.Caller, err error) func(context.Context) (string, error) {
		return verifiedCaller(func(context.Context) (boxdd.Caller, error) { return c, err })
	}
	at := func(addr net.Addr) context.Context {
		return peer.NewContext(context.Background(), &peer.Peer{Addr: addr})
	}
	loopback := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 50000}
	elsewhere := &net.TCPAddr{IP: net.ParseIP("192.0.2.7"), Port: 50000}
	unix := &net.UnixAddr{Name: "@", Net: "unix"}

	if id, err := named(boxdd.Caller{UserID: "1000"}, nil)(at(unix)); err != nil || id != "1000" {
		t.Fatalf("a verified caller: %q %v", id, err)
	}
	if _, err := named(boxdd.Caller{}, errors.New("missing Linux peer authentication"))(at(unix)); code(err) != codes.Unauthenticated {
		t.Fatalf("no caller: %v", err)
	}
	if _, err := named(boxdd.Caller{}, nil)(at(unix)); code(err) != codes.Unauthenticated {
		t.Fatalf("an empty user: %v", err)
	}
	if id, err := verifiedCaller(developmentCaller)(at(loopback)); err != nil || id != "local" {
		t.Fatalf("development mode's: %q %v", id, err)
	}
	for _, ctx := range []context.Context{at(elsewhere), at(nil), context.Background()} {
		if _, err := verifiedCaller(developmentCaller)(ctx); code(err) != codes.PermissionDenied {
			t.Fatalf("development mode's caller from elsewhere: %v", err)
		}
	}
}

// A watcher that fell behind gets a reset with the revision now instead of what it missed, then the changes again;
// Watch ends with the daemon.
func TestWatchGap(t *testing.T) {
	f := newFeed()
	w, revision := f.subscribe()
	if revision != 0 {
		t.Fatal(revision)
	}
	for i := 0; i < watchBuffer+5; i++ {
		f.publish(&nikopb.Change{Kind: nikopb.Change_PROFILES, Ids: []int64{int64(i)}})
	}
	if c := f.next(w, <-w.changes); !c.Reset_ || c.Revision != watchBuffer+5 {
		t.Fatalf("after the gap: %v", c)
	}
	if len(w.changes) != 0 {
		t.Fatalf("%d left", len(w.changes))
	}
	f.publish(&nikopb.Change{Kind: nikopb.Change_GROUPS})
	if c := f.next(w, <-w.changes); c.Reset_ || c.Revision != watchBuffer+6 || c.Kind != nikopb.Change_GROUPS {
		t.Fatalf("after the reset: %v", c)
	}
	f.unsubscribe(w)
	f.publish(&nikopb.Change{Kind: nikopb.Change_GROUPS})
	if len(w.changes) != 0 {
		t.Fatal("published to a watcher gone")
	}

	done := make(chan struct{})
	client := serve(t, &server{users: localUsers(t.TempDir(), done)})
	stream, err := client.Watch(context.Background(), &nikopb.WatchRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if c, err := stream.Recv(); err != nil || !c.Reset_ {
		t.Fatalf("%v %v", c, err)
	}
	close(done)
	if _, err = stream.Recv(); code(err) != codes.Unavailable {
		t.Fatalf("the daemon stopped: %v", err)
	}
}

// Select and GetSelected: the choice said in Watch, kept by the store, gone with its profile.
func TestSelect(t *testing.T) {
	client := serve(t, storeServer(t.TempDir()))
	ctx := context.Background()
	watch := changes(t, client)
	next(t, watch)
	if got, err := client.GetSelected(ctx, &nikopb.Empty{}); err != nil || got.Id != 0 {
		t.Fatalf("a new store: %v %v", got, err)
	}
	runImport(t, client, naiveLink+"\n"+socksLink, 0)
	expectChange(t, watch, 1, nikopb.Change_PROFILES, 1, 2)
	expectChange(t, watch, 2, nikopb.Change_TASK)

	if _, err := client.Select(ctx, &nikopb.ProfileId{Id: 2}); err != nil {
		t.Fatal(err)
	}
	expectChange(t, watch, 3, nikopb.Change_SELECTED, 2)
	if got, err := client.GetSelected(ctx, &nikopb.Empty{}); err != nil || got.Id != 2 {
		t.Fatalf("selected: %v %v", got, err)
	}
	if _, err := client.Select(ctx, &nikopb.ProfileId{Id: 7}); code(err) != codes.NotFound {
		t.Fatalf("no such profile: %v", err)
	}

	if _, err := client.DeleteProfiles(ctx, &nikopb.ProfileIds{Ids: []int64{2}}); err != nil {
		t.Fatal(err)
	}
	expectChange(t, watch, 4, nikopb.Change_PROFILES, 2)
	expectChange(t, watch, 5, nikopb.Change_SELECTED)
	if got, err := client.GetSelected(ctx, &nikopb.Empty{}); err != nil || got.Id != 0 {
		t.Fatalf("after the deletion: %v %v", got, err)
	}
}

func TestShareProfile(t *testing.T) {
	client := serve(t, storeServer(t.TempDir()))
	ctx := context.Background()
	runImport(t, client, naiveLink+"\n"+socksLink, 0)
	for id, want := range map[int64]string{
		1: "naive+https://niko:examplepass0000000000000@203.0.113.7/?sni=naive.example.com#naive",
		2: "socks5://user:fake-pass@198.51.100.40:1080/#SOCKS5",
	} {
		got, err := client.ShareProfile(ctx, &nikopb.ProfileId{Id: id})
		if err != nil || got.Link != want {
			t.Fatalf("profile %d: %v %v, want %s", id, got, err, want)
		}
	}
	if _, err := client.ShareProfile(ctx, &nikopb.ProfileId{Id: 7}); code(err) != codes.NotFound {
		t.Fatalf("no such profile: %v", err)
	}
}

// A working directory reached through a link: the daemon's paths keep the link (Host.UserDirectory), os.Getwd does
// not. A user's store opened by a call and the stores the timed updates open (openAll) are one store, not two on the
// same files.
func TestUsersThroughLink(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "daemon")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	u := newUsers(real, daemonHome(link), verifiedCaller(developmentCaller), nil)
	if _, err := u.openDir(u.dirOf("local")); err != nil {
		t.Fatal(err)
	}
	u.openAll()
	if n := len(u.opened()); n != 1 {
		t.Fatalf("%d stores open for one user", n)
	}
}
