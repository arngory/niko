package nikoservice

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"libcore/nikopb"

	"github.com/sagernet/sing-box/include"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
)

// runTest runs TestProfiles to its end: each profile's result by id, and the task's result.
func runTest(t *testing.T, ctx context.Context, client nikopb.NikoServiceClient, request *nikopb.TestRequest) (map[int64]*nikopb.ProfileTest, *nikopb.TaskProgress, error) {
	t.Helper()
	stream, err := client.TestProfiles(ctx, request)
	if err != nil {
		return nil, nil, err
	}
	tests := map[int64]*nikopb.ProfileTest{}
	var done *nikopb.TaskProgress
	for {
		p, err := stream.Recv()
		if err == io.EOF {
			return tests, done, nil
		}
		if err != nil {
			return tests, done, err
		}
		if p.Done {
			done = p
		} else if p.Test != nil {
			if tests[p.Test.Id] != nil {
				t.Fatalf("profile %d tested twice", p.Test.Id)
			}
			tests[p.Test.Id] = p.Test
		}
	}
}

// listening is a TCP server on 127.0.0.1 that takes connections; closedPort a port no one listens on.
func listening(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

func closedPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	return port
}

func localSocks(port int, name string) string {
	return "socks5://127.0.0.1:" + strconv.Itoa(port) + "#" + name
}

// profileIDs are the ids of a store's profiles by their names.
func profileIDs(t *testing.T, ctx context.Context, client nikopb.NikoServiceClient) map[string]*nikopb.Profile {
	t.Helper()
	list, err := client.ListProfiles(ctx, &nikopb.ListProfilesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]*nikopb.Profile{}
	for _, p := range list.Profiles {
		byName[p.Name] = p
	}
	return byName
}

// A group's TCP ping: a server that answers in ms, one that refuses and a name that does not resolve unreachable, a
// profile of no TCP server left out; the results kept with the profiles, said in Watch, there again for a daemon
// started anew; some profiles alone by their ids.
func TestTestProfilesTCPPing(t *testing.T) {
	dir := t.TempDir()
	s := storeServer(dir)
	// the core's owner: its pings reach this computer's own servers
	s.daemonOwner = func() string { return "local" }
	client := serve(t, s)
	ctx := context.Background()
	open, closed := listening(t), closedPort(t)
	runImport(t, client, strings.Join([]string{localSocks(open, "open"), localSocks(closed, "closed"),
		"socks5://nowhere.invalid:1080#nowhere", pluginLink}, "\n"), 0)
	byName := profileIDs(t, ctx, client)
	watch := changes(t, client)
	reset := next(t, watch)

	tests, done, err := runTest(t, ctx, client, &nikopb.TestRequest{GroupId: byName["open"].GroupId})
	if err != nil || done == nil || done.Code != 0 || len(done.Ids) != 3 || len(tests) != 3 {
		t.Fatalf("%v %v %v", tests, done, err)
	}
	if r := tests[byName["open"].Id]; r.Status != nikopb.ProfileTest_AVAILABLE || r.PingMs < 0 || r.Error != "" ||
		r.Mode != nikopb.TestRequest_TCP_PING {
		t.Errorf("open: %v", r)
	}
	// Windows answers a closed port of its own with SYNs again for a while: refused, or out of the ping's time
	if r := tests[byName["closed"].Id]; r.Status != nikopb.ProfileTest_UNREACHABLE || r.Error != "refused" &&
		(runtime.GOOS != "windows" || r.Error != "timeout") {
		t.Errorf("closed: %v", r)
	}
	if r := tests[byName["nowhere"].Id]; r.Status != nikopb.ProfileTest_UNREACHABLE || r.Error != "domain not found" {
		t.Errorf("nowhere: %v", r)
	}
	if tests[byName["plugin"].Id] != nil {
		t.Errorf("a profile of no TCP server pinged: %v", tests[byName["plugin"].Id])
	}
	c := next(t, watch)
	if c.Kind != nikopb.Change_TESTS || c.Revision != reset.Revision+1 || len(c.Ids) != 3 {
		t.Fatalf("Watch: %v", c)
	}

	// the rows with their tests, now and for a daemon started anew (state.json)
	for _, c := range []nikopb.NikoServiceClient{client, serve(t, storeServer(dir))} {
		rows := profileIDs(t, ctx, c)
		if r := rows["open"].Test; r == nil || r.Status != nikopb.ProfileTest_AVAILABLE {
			t.Errorf("open's row: %v", r)
		}
		if r := rows["closed"].Test; r == nil || r.Status != nikopb.ProfileTest_UNREACHABLE || r.Error == "" {
			t.Errorf("closed's row: %v", r)
		}
		if rows["plugin"].Test != nil {
			t.Errorf("plugin's row: %v", rows["plugin"].Test)
		}
	}

	// some profiles by their ids, the others' results as they were; an id not there is left out
	tests, done, err = runTest(t, ctx, client, &nikopb.TestRequest{Ids: []int64{byName["closed"].Id, 424242}})
	if err != nil || len(tests) != 1 || tests[byName["closed"].Id] == nil || len(done.Ids) != 1 {
		t.Fatalf("by id: %v %v %v", tests, done, err)
	}
	if c := next(t, watch); c.Kind != nikopb.Change_TESTS || len(c.Ids) != 1 || c.Ids[0] != byName["closed"].Id {
		t.Fatalf("Watch: %v", c)
	}
	if profileIDs(t, ctx, client)["open"].Test == nil {
		t.Error("open's test gone")
	}

	// what is refused before the test
	if _, _, err = runTest(t, ctx, client, &nikopb.TestRequest{GroupId: 77}); code(err) != codes.NotFound {
		t.Errorf("no such group: %v", err)
	}
	if _, _, err = runTest(t, ctx, client, &nikopb.TestRequest{Mode: 9}); code(err) != codes.InvalidArgument {
		t.Errorf("no such mode: %v", err)
	}
	// a profile deleted takes its test with it
	if _, err = client.DeleteProfiles(ctx, &nikopb.ProfileIds{Ids: []int64{byName["open"].Id}}); err != nil {
		t.Fatal(err)
	}
	state := readStateJSON(t, dir)
	if _, kept := state.Tests[strconv.FormatInt(byName["open"].Id, 10)]; kept || len(state.Tests) != 2 {
		t.Errorf("state.json after the deletion: %+v", state)
	}
}

type stateJSON struct {
	Selected int64                      `json:"selected"`
	Tests    map[string]json.RawMessage `json:"tests"`
}

// readStateJSON is development mode's user's state.json, as the store wrote it last.
func readStateJSON(t *testing.T, root string) stateJSON {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(daemonHome(root)("local"), "niko", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var state stateJSON
	if err = json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	return state
}

// socksServer is a SOCKS5 server on 127.0.0.1 with no login, CONNECT alone: its port, and how many connections it
// carried.
func socksServer(t *testing.T) (int, *atomic.Int32) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	var carried atomic.Int32
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				head := make([]byte, 2)
				if _, err := io.ReadFull(c, head); err != nil || head[0] != 5 {
					return
				}
				if _, err := io.ReadFull(c, make([]byte, head[1])); err != nil {
					return
				}
				c.Write([]byte{5, 0})
				request := make([]byte, 4)
				if _, err := io.ReadFull(c, request); err != nil || request[1] != 1 {
					return
				}
				var host string
				switch request[3] {
				case 1:
					ip := make([]byte, 4)
					io.ReadFull(c, ip)
					host = net.IP(ip).String()
				case 4:
					ip := make([]byte, 16)
					io.ReadFull(c, ip)
					host = net.IP(ip).String()
				case 3:
					n := make([]byte, 1)
					io.ReadFull(c, n)
					name := make([]byte, n[0])
					io.ReadFull(c, name)
					host = string(name)
				default:
					return
				}
				port := make([]byte, 2)
				if _, err := io.ReadFull(c, port); err != nil {
					return
				}
				target, err := net.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(port)))))
				if err != nil {
					c.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
					return
				}
				defer target.Close()
				carried.Add(1)
				c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				go io.Copy(target, c)
				io.Copy(c, target)
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port, &carried
}

// answering is an HTTP server of the test's own, 204 to each request: its address and how many it answered.
func answering(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	return server.URL + "/generate_204", &requests
}

// The owner's URL test of a local server: a core of the profile's test config, its request through the profile's
// SOCKS5 server to the test's HTTP server, timed; a profile whose server is not there fails with why.
func TestTestProfilesURL(t *testing.T) {
	s := storeServer(t.TempDir())
	s.daemonOwner = func() string { return "local" }
	link, requests := answering(t)
	s.testLink = link
	client := serve(t, s)
	ctx := context.Background()
	socks, carried := socksServer(t)
	runImport(t, client, localSocks(socks, "local")+"\n"+localSocks(closedPort(t), "dead"), 0)
	byName := profileIDs(t, ctx, client)

	tests, done, err := runTest(t, ctx, client, &nikopb.TestRequest{Mode: nikopb.TestRequest_URL_TEST,
		GroupId: byName["local"].GroupId})
	if err != nil || done == nil || done.Code != 0 || len(tests) != 2 {
		t.Fatalf("%v %v %v", tests, done, err)
	}
	if r := tests[byName["local"].Id]; r.Status != nikopb.ProfileTest_AVAILABLE || r.Mode != nikopb.TestRequest_URL_TEST {
		t.Errorf("local: %v", r)
	}
	if r := tests[byName["dead"].Id]; r.Status != nikopb.ProfileTest_FAILED || r.Error == "" {
		t.Errorf("dead: %v", r)
	}
	// through the profile's server, the app's two requests on one connection
	if carried.Load() != 1 || requests.Load() != 2 {
		t.Errorf("SOCKS5 carried %d connections, the server answered %d requests", carried.Load(), requests.Load())
	}
	if s.testCores.Load() != 2 {
		t.Errorf("%d cores", s.testCores.Load())
	}
	if r := profileIDs(t, ctx, client)["local"].Test; r == nil || r.Mode != nikopb.TestRequest_URL_TEST {
		t.Errorf("local's row: %v", r)
	}

	// another user owns the daemon, or no one does: refused before anything, in words that say what works
	for _, owner := range []string{"1000", ""} {
		s.daemonOwner = func() string { return owner }
		_, _, err = runTest(t, ctx, client, &nikopb.TestRequest{Mode: nikopb.TestRequest_URL_TEST})
		if code(err) != codes.PermissionDenied || !strings.Contains(err.Error(), "URL test needs the service's owner; TCP ping works") {
			t.Errorf("owner %q: %v", owner, err)
		}
	}
	if s.testCores.Load() != 2 {
		t.Errorf("%d cores", s.testCores.Load())
	}
}

// The URL test runs a profile's own config in a core with the daemon's rights: another user's would write where the
// daemon writes (log.output here), so it is refused before its config is built, and no core is made. The owner's,
// whose own config the daemon runs anyway, writes there: the refusal is what keeps the file away. Another user's TCP
// ping goes on, and leaves out the custom config, which has no server.
func TestTestProfilesURLOwnerOnly(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	host := &userHost{ctx: include.Context(ctx), home: daemonHome(t.TempDir())}
	alice, bob := "1000", "1001"
	if err := os.WriteFile(filepath.Join(root, "owner.json"), []byte(`{"user_id":"`+alice+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newServer(host, root)
	// the daemon in alice's directory, as after her start
	s.inOwnDirectory = func(id string) bool { return id == alice }
	link, _ := answering(t)
	s.testLink = link
	client := serve(t, s)
	as := func(who string) context.Context {
		return metadata.AppendToOutgoingContext(context.Background(), "test-transport-user", who)
	}
	files := t.TempDir()
	customConfig := func(who string) string {
		config, _ := json.Marshal(map[string]any{
			"log":       map[string]any{"level": "info", "output": filepath.Join(files, who+".log")},
			"outbounds": []any{map[string]any{"type": "direct", "tag": "direct"}},
		})
		bean, _ := json.Marshal(map[string]any{"type": 0, "config": string(config), "name": "custom"})
		return string(bean)
	}
	for _, who := range []string{alice, bob} {
		if _, err := client.SaveProfile(as(who), &nikopb.Profile{Type: "config", BeanJson: customConfig(who)}); err != nil {
			t.Fatal(err)
		}
	}

	_, _, err := runTest(t, as(bob), client, &nikopb.TestRequest{Mode: nikopb.TestRequest_URL_TEST})
	if code(err) != codes.PermissionDenied || !strings.Contains(err.Error(), "URL test needs the service's owner") {
		t.Fatalf("bob's URL test: %v", err)
	}
	if _, err = os.Stat(filepath.Join(files, bob+".log")); !os.IsNotExist(err) {
		t.Fatalf("bob's log.output written by the daemon: %v", err)
	}
	if s.testCores.Load() != 0 {
		t.Fatalf("%d cores for bob's test", s.testCores.Load())
	}
	tests, done, err := runTest(t, as(bob), client, &nikopb.TestRequest{})
	if err != nil || len(tests) != 0 || done == nil || done.Code != 0 {
		t.Fatalf("bob's TCP ping: %v %v %v", tests, done, err)
	}

	// the daemon in its root, not in alice's directory (no start since it started): her core's files would be
	// every user's, so no core
	s.inOwnDirectory = func(string) bool { return false }
	tests, _, err = runTest(t, as(alice), client, &nikopb.TestRequest{Mode: nikopb.TestRequest_URL_TEST})
	if len(tests) != 1 {
		t.Fatalf("alice's test outside her directory: %v %v", tests, err)
	}
	for _, r := range tests {
		if err != nil || r.Status != nikopb.ProfileTest_FAILED || !strings.Contains(r.Error, "connect once") {
			t.Fatalf("alice's test outside her directory: %v %v", r, err)
		}
	}
	if s.testCores.Load() != 0 {
		t.Fatalf("%d cores outside the owner's directory", s.testCores.Load())
	}
	s.inOwnDirectory = func(id string) bool { return id == alice }

	tests, done, err = runTest(t, as(alice), client, &nikopb.TestRequest{Mode: nikopb.TestRequest_URL_TEST})
	if err != nil || len(tests) != 1 || done.Code != 0 {
		t.Fatalf("alice's URL test: %v %v %v", tests, done, err)
	}
	for _, r := range tests {
		if r.Status != nikopb.ProfileTest_AVAILABLE {
			t.Errorf("alice's custom config: %v", r)
		}
	}
	if _, err = os.Stat(filepath.Join(files, alice+".log")); err != nil {
		t.Fatalf("the owner's config not run: %v", err)
	}
	if s.testCores.Load() != 1 {
		t.Fatalf("%d cores", s.testCores.Load())
	}
}

// Each user's tests are on that user's store: bob's profile of the same id has none of alice's results, and bob's
// Watch says nothing of them.
func TestTestProfilesTwoUsers(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	host := &userHost{ctx: include.Context(ctx), home: daemonHome(t.TempDir())}
	alice, bob := "1000", "1001"
	// alice owns the core: her pings reach this computer's own servers
	if err := os.WriteFile(filepath.Join(root, "owner.json"), []byte(`{"user_id":"`+alice+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	client := serve(t, newServer(host, root))
	as := func(who string) context.Context {
		return metadata.AppendToOutgoingContext(context.Background(), "test-transport-user", who)
	}
	link := localSocks(listening(t), "open")
	for _, who := range []string{alice, bob} {
		stream, err := client.Import(as(who), &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: link}})
		if err != nil {
			t.Fatal(err)
		}
		if p, err := stream.Recv(); err != nil || p.Code != 0 {
			t.Fatalf("%v %v", p, err)
		}
	}
	watchCtx, stopWatch := context.WithCancel(as(bob))
	defer stopWatch()
	watch, err := client.Watch(watchCtx, &nikopb.WatchRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if c, err := watch.Recv(); err != nil || !c.Reset_ {
		t.Fatalf("%v %v", c, err)
	}
	bobsChanges := make(chan *nikopb.Change, 8)
	go func() {
		for {
			c, err := watch.Recv()
			if err != nil {
				return
			}
			bobsChanges <- c
		}
	}()

	tests, _, err := runTest(t, as(alice), client, &nikopb.TestRequest{})
	if err != nil || len(tests) != 1 {
		t.Fatalf("alice: %v %v", tests, err)
	}
	if rows := profileIDs(t, as(alice), client); rows["open"].Test == nil {
		t.Fatalf("alice's row: %v", rows["open"])
	}
	rows := profileIDs(t, as(bob), client)
	if rows["open"] == nil || rows["open"].Test != nil {
		t.Fatalf("bob's row: %v", rows["open"])
	}
	for id := range tests {
		if rows["open"].Id != id {
			t.Fatalf("the same id wanted: alice's %d, bob's %d", id, rows["open"].Id)
		}
	}
	select {
	case c := <-bobsChanges:
		t.Fatalf("bob's Watch: %v", c)
	case <-time.After(200 * time.Millisecond):
	}
}

// The test ends with its stream: a ping under way stopped, no result for it, and the next test may start. One test
// of a user's at a time; the time limit ends a test with DEADLINE_EXCEEDED, what was tested kept.
func TestTestProfilesStop(t *testing.T) {
	s := storeServer(t.TempDir())
	s.daemonOwner = func() string { return "local" }
	started := make(chan string, 8)
	var blocking atomic.Bool
	blocking.Store(true)
	s.dialTCP = func(ctx context.Context, address string) (net.Conn, error) {
		if !blocking.Load() {
			return net.Dial("tcp", address)
		}
		started <- address
		<-ctx.Done()
		return nil, ctx.Err()
	}
	client := serve(t, s)
	runImport(t, client, localSocks(listening(t), "a")+"\n"+localSocks(listening(t), "b"), 0)

	ctx, cancel := context.WithCancel(context.Background())
	stream, err := client.TestProfiles(ctx, &nikopb.TestRequest{})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	// a second test of the same user's while the first runs
	if _, _, err = runTest(t, context.Background(), client, &nikopb.TestRequest{}); code(err) != codes.Aborted {
		t.Errorf("a second test: %v", err)
	}
	cancel()
	if _, err = stream.Recv(); code(err) != codes.Canceled {
		t.Fatalf("the stream closed: %v", err)
	}
	// the server sees the stream's end a moment later: the next test starts once it has
	blocking.Store(false)
	deadline := time.Now().Add(5 * time.Second)
	for {
		tests, done, err := runTest(t, context.Background(), client, &nikopb.TestRequest{})
		if code(err) == codes.Aborted && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if err != nil || len(tests) != 2 || done.Code != 0 {
			t.Fatalf("after the stop: %v %v %v", tests, done, err)
		}
		break
	}

	// the time limit: the pings under way stopped, the task's result says so
	limit := testTimeLimit
	t.Cleanup(func() { testTimeLimit = limit })
	testTimeLimit = 200 * time.Millisecond
	blocking.Store(true)
	tests, done, err := runTest(t, context.Background(), client, &nikopb.TestRequest{})
	if err != nil || len(tests) != 0 || done == nil || done.Code != int32(codes.DeadlineExceeded) {
		t.Fatalf("the time limit: %v %v %v", tests, done, err)
	}
	// the earlier results stay
	for name, p := range profileIDs(t, context.Background(), client) {
		if p.Test == nil || p.Test.Status != nikopb.ProfileTest_AVAILABLE {
			t.Errorf("%s: %v", name, p.Test)
		}
	}
}

// Another user's TCP ping than the core's owner's: the daemon's connection, root's, to what that user chose. No
// local address (loopback, private, ULA, CGNAT, link-local, multicast, a name of them): said, not dialled, not kept;
// a public one is pinged. While the owner's core runs, none (its TUN would take the socket), and nothing is kept.
func TestTestProfilesNonOwner(t *testing.T) {
	dir := t.TempDir()
	s := storeServer(dir)
	s.daemonOwner = func() string { return "1000" }
	var dialled []string
	var mu sync.Mutex
	s.dialTCP = func(_ context.Context, address string) (net.Conn, error) {
		mu.Lock()
		dialled = append(dialled, address)
		mu.Unlock()
		c, other := net.Pipe()
		other.Close()
		return c, nil
	}
	client := serve(t, s)
	ctx := context.Background()
	local := []string{"socks5://127.0.0.1:1080#loopback", "socks5://192.168.1.5:1080#lan", "socks5://10.1.2.3:1080#ten",
		"socks5://[fd00::1]:1080#ula", "socks5://100.64.0.1:1080#cgnat", "socks5://169.254.1.1:1080#linklocal",
		"socks5://224.0.0.1:1080#multicast", "socks5://localhost:1080#name", "socks5://198.18.0.1:1080#fakeip",
		"socks5://[2002:c0a8:101::1]:1080#sixtofour"}
	runImport(t, client, strings.Join(append(local, "socks5://203.0.113.9:1080#public"), "\n"), 0)
	byName := profileIDs(t, ctx, client)

	tests, done, err := runTest(t, ctx, client, &nikopb.TestRequest{})
	if err != nil || done == nil || done.Code != 0 || len(tests) != len(local)+1 {
		t.Fatalf("%v %v %v", tests, done, err)
	}
	if r := tests[byName["public"].Id]; r.Status != nikopb.ProfileTest_AVAILABLE {
		t.Errorf("public: %v", r)
	}
	for name, p := range byName {
		if name == "public" {
			continue
		}
		if r := tests[p.Id]; r.Status != nikopb.ProfileTest_UNTESTED || r.Error != errLocalAddress {
			t.Errorf("%s: %v", name, r)
		}
	}
	if len(dialled) != 1 || dialled[0] != "203.0.113.9:1080" || len(done.Ids) != 1 || done.Ids[0] != byName["public"].Id {
		t.Fatalf("dialled %v, kept %v", dialled, done.Ids)
	}
	for name, p := range profileIDs(t, ctx, client) {
		if (p.Test != nil) != (name == "public") {
			t.Errorf("%s's row: %v", name, p.Test)
		}
	}

	// the owner's core runs: refused before anything, state.json as it was
	before := readStateFile(t, dir)
	core := &fakeCore{}
	core.set("STARTING", "live", "STARTED")
	s.coreState = core.state
	if _, _, err = runTest(t, ctx, client, &nikopb.TestRequest{}); code(err) != codes.FailedPrecondition ||
		!strings.Contains(err.Error(), "the service's VPN is another user's") {
		t.Fatalf("while the owner's core runs: %v", err)
	}
	if after := readStateFile(t, dir); after != before || len(dialled) != 1 {
		t.Fatalf("state.json %s, then %s; dialled %v", before, after, dialled)
	}
	// the owner pings as before
	s.daemonOwner = func() string { return "local" }
	if tests, _, err = runTest(t, ctx, client, &nikopb.TestRequest{Ids: []int64{byName["loopback"].Id}}); err != nil ||
		tests[byName["loopback"].Id].Status != nikopb.ProfileTest_AVAILABLE {
		t.Fatalf("the owner: %v %v", tests, err)
	}
}

// Another user's pings are paced: past nonOwnerPings a minute they wait, here past the test's time.
func TestTestProfilesNonOwnerPaced(t *testing.T) {
	s := storeServer(t.TempDir())
	s.daemonOwner = func() string { return "1000" }
	s.dialTCP = func(_ context.Context, address string) (net.Conn, error) {
		c, other := net.Pipe()
		other.Close()
		return c, nil
	}
	client := serve(t, s)
	runImport(t, client, "socks5://203.0.113.1:1080#a\nsocks5://203.0.113.2:1080#b\nsocks5://203.0.113.3:1080#c", 0)
	pings, limit := nonOwnerPings, testTimeLimit
	t.Cleanup(func() { nonOwnerPings, testTimeLimit = pings, limit })
	nonOwnerPings, testTimeLimit = 2, 300*time.Millisecond
	tests, done, err := runTest(t, context.Background(), client, &nikopb.TestRequest{})
	if err != nil || len(tests) != 2 || done == nil || done.Code != int32(codes.DeadlineExceeded) {
		t.Fatalf("%v %v %v", tests, done, err)
	}
}

// readStateFile is development mode's user's state.json as it is.
func readStateFile(t *testing.T, root string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(daemonHome(root)("local"), "niko", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Who owns the core is asked for each profile: the owner's test goes on as another user's once someone else
// connects meanwhile. Here one profile at a time: the first one's dial hands the core to another user; the next
// local address is not dialled then, and with the new owner's core running no profile is.
func TestTestProfilesOwnerChanges(t *testing.T) {
	workers := testWorkers
	t.Cleanup(func() { testWorkers = workers })
	testWorkers = 1
	for _, coreStarts := range []bool{false, true} {
		s := storeServer(t.TempDir())
		var owner atomic.Value
		owner.Store("local")
		s.daemonOwner = func() string { return owner.Load().(string) }
		core := &fakeCore{}
		s.coreState = core.state
		var dialled []string
		s.dialTCP = func(_ context.Context, address string) (net.Conn, error) {
			dialled = append(dialled, address)
			// another user connects
			owner.Store("1000")
			if coreStarts {
				core.set("STARTING", "live")
			}
			c, other := net.Pipe()
			other.Close()
			return c, nil
		}
		client := serve(t, s)
		runImport(t, client, "socks5://203.0.113.9:1080#public\nsocks5://127.0.0.1:1080#loopback", 0)
		byName := profileIDs(t, context.Background(), client)
		tests, done, err := runTest(t, context.Background(), client, &nikopb.TestRequest{})
		if err != nil || done == nil || len(tests) != 2 || len(dialled) != 1 || dialled[0] != "203.0.113.9:1080" {
			t.Fatalf("core starts %v: %v %v %v, dialled %v", coreStarts, tests, done, err, dialled)
		}
		if r := tests[byName["public"].Id]; r.Status != nikopb.ProfileTest_AVAILABLE {
			t.Errorf("core starts %v: public %v", coreStarts, r)
		}
		want := errLocalAddress
		if coreStarts {
			want = "the service's VPN is another user's: ping after it stops"
		}
		if r := tests[byName["loopback"].Id]; r.Status != nikopb.ProfileTest_UNTESTED || r.Error != want {
			t.Errorf("core starts %v: loopback %v", coreStarts, r)
		}
		if p := profileIDs(t, context.Background(), client)["loopback"]; p.Test != nil {
			t.Errorf("core starts %v: loopback kept %v", coreStarts, p.Test)
		}
	}
}

// What another user than the core's owner may have pinged: global unicast alone, an IPv4 address carried in IPv6
// taken as that one.
func TestPingable(t *testing.T) {
	for address, want := range map[string]bool{
		"203.0.113.9": true, "8.8.8.8": true, "2001:db8::1": true, "2a00:1450::1": true,
		"::ffff:203.0.113.9": true, "64:ff9b::cb00:7109": true, "2002:cb00:7109::1": true,
		// the local-use NAT64 prefix, whatever the length of the network's prefix in it: none, public or not (a /56
		// one with 10.0.0.1 at bytes 7-8 and 10-11, public bytes at the /96's place)
		"64:ff9b:1:cb00:71:900:cb00:7109": false, "64:ff9b:1:cb00:71:900::": false,
		"64:ff9b:1:0a:0000:0001:cb00:7109": false,

		"127.0.0.1": false, "::1": false, "0.0.0.0": false, "::": false, "0.1.2.3": false,
		"10.0.0.1": false, "172.16.0.1": false, "192.168.1.1": false, "100.64.0.1": false, "100.127.255.254": false,
		"169.254.1.1": false, "fe80::1": false, "fe80::1%eth0": false, "fd00::1": false, "fc00::1": false,
		"224.0.0.1": false, "239.255.255.250": false, "ff02::1": false, "255.255.255.255": false,
		"240.0.0.1": false, "192.0.0.8": false, "198.18.0.1": false, "198.19.255.254": false,
		"::ffff:127.0.0.1": false, "::ffff:10.0.0.1": false,
		"64:ff9b::a00:1": false, "64:ff9b::7f00:1": false, "64:ff9b::c612:1": false,
		"64:ff9b:1::a00:1": false, "64:ff9b:1:a00:0001::": false,
		"2002:c0a8:101::1": false, "2002:7f00:1::1": false, "2002:a00:1::1": false,
		// Teredo, whatever is inside it; IPv4-compatible, public or not; site-local
		"2001::1": false, "2001:0:cb00:7109::1": false, "2001:0:ffff:ffff:ffff:ffff:ffff:ffff": false,
		"::203.0.113.9": false, "::127.0.0.1": false, "::10.0.0.1": false, "::2": false,
		"fec0::1": false, "feff::1": false,
		// their neighbours stay
		"2001:1::1": true, "2001:db8:0:1::1": true, "0:0:0:0:0:1::1": true,
	} {
		if got := pingable(netip.MustParseAddr(address)); got != want {
			t.Errorf("%s: %v, want %v", address, got, want)
		}
	}
}

// fakeCore is the daemon's core as the fork's CoreState tells it: whether a core may hold its TUN (live), and the
// generation each change of that or of the status raises. RunningInstance (the server's core) stays nil, as it is in
// STARTING and STOPPING, while the TUN is up already or still.
type fakeCore struct {
	mu         sync.Mutex
	live       bool
	generation uint64
}

// set goes through these steps, one change each: "live" a core set, "closed" one closed, else a status of its name.
func (c *fakeCore) set(steps ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, step := range steps {
		switch step {
		case "live":
			c.live = true
		case "closed":
			c.live = false
		}
		c.generation++
	}
}

func (c *fakeCore) state() (bool, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.live, c.generation
}

// Another user's ping while the owner's core starts or stops: from before the lookup to the connection's end no core
// may be live and the generation may not change, whatever RunningInstance or the status give (RunningInstance is nil
// in STARTING and STOPPING, while the TUN answers; FATAL stays with no core). A core starting and staying so, one that
// started and failed, one started and stopped, a status alone changed: the profile UNTESTED, nothing kept.
func TestTestProfilesCoreStartsDuringPing(t *testing.T) {
	for name, during := range map[string][]string{
		"starting":         {"STARTING", "live"},
		"failed to start":  {"STARTING", "live", "FATAL", "closed"},
		"started, stopped": {"STARTING", "live", "STARTED", "STOPPING", "closed", "IDLE"},
		"a status alone":   {"FATAL"},
	} {
		s := storeServer(t.TempDir())
		s.daemonOwner = func() string { return "1000" }
		core := &fakeCore{}
		s.coreState = core.state
		s.dialTCP = func(_ context.Context, address string) (net.Conn, error) {
			// the owner connects, or disconnects: its TUN answers the SYN at once
			core.set(during...)
			c, other := net.Pipe()
			other.Close()
			return c, nil
		}
		client := serve(t, s)
		runImport(t, client, "socks5://203.0.113.9:1080#public", 0)
		tests, done, err := runTest(t, context.Background(), client, &nikopb.TestRequest{})
		if err != nil || done == nil || len(tests) != 1 || len(done.Ids) != 0 {
			t.Fatalf("%s: %v %v %v", name, tests, done, err)
		}
		for _, r := range tests {
			if r.Status != nikopb.ProfileTest_UNTESTED || !strings.Contains(r.Error, "the service's VPN is another user's") {
				t.Errorf("%s: %v", name, r)
			}
		}
		if p := profileIDs(t, context.Background(), client)["public"]; p.Test != nil {
			t.Errorf("%s: kept %v", name, p.Test)
		}
	}

	// asked while a core is live (starting, running, stopping, or closing after a failed start): refused before
	// anything. FATAL with no core (a start that failed and closed, or one that never made a core): pinged and kept
	for name, c := range map[string]struct {
		steps []string
		ok    bool
	}{
		"stopping":                    {[]string{"STARTING", "live", "STARTED", "STOPPING"}, false},
		"starting":                    {[]string{"STARTING", "live"}, false},
		"failed, closing":             {[]string{"STARTING", "live", "FATAL"}, false},
		"failed, closed":              {[]string{"STARTING", "live", "FATAL", "closed"}, true},
		"failed before making a core": {[]string{"STARTING", "FATAL"}, true},
	} {
		s := storeServer(t.TempDir())
		s.daemonOwner = func() string { return "1000" }
		core := &fakeCore{}
		core.set(c.steps...)
		s.coreState = core.state
		dialled := false
		s.dialTCP = func(context.Context, string) (net.Conn, error) {
			dialled = true
			conn, other := net.Pipe()
			other.Close()
			return conn, nil
		}
		client := serve(t, s)
		runImport(t, client, "socks5://203.0.113.9:1080#public", 0)
		tests, _, err := runTest(t, context.Background(), client, &nikopb.TestRequest{})
		if !c.ok {
			if code(err) != codes.FailedPrecondition || dialled {
				t.Errorf("%s: %v, dialled %v", name, err, dialled)
			}
			continue
		}
		if err != nil || !dialled || len(tests) != 1 {
			t.Fatalf("%s: %v %v, dialled %v", name, tests, err, dialled)
		}
		for _, r := range tests {
			if r.Status != nikopb.ProfileTest_AVAILABLE {
				t.Errorf("%s: %v", name, r)
			}
		}
		if p := profileIDs(t, context.Background(), client)["public"]; p.Test == nil {
			t.Errorf("%s: not kept", name)
		}
	}
}

// The URL test's Yggdrasil check takes a core as running while one is live, not by its status: FATAL after a failed
// start, its core closed, is none.
func TestCoreRunsByLive(t *testing.T) {
	s := storeServer(t.TempDir())
	if s.coreRuns() {
		t.Fatal("no daemon: a core runs")
	}
	core := &fakeCore{}
	s.coreState = core.state
	core.set("STARTING", "live", "FATAL")
	if !s.coreRuns() || !(testDevice{coreRuns: s.coreRuns()}).YggKeyRunning("") {
		t.Fatal("a failed core closing: none runs")
	}
	core.set("closed")
	if s.coreRuns() || (testDevice{coreRuns: s.coreRuns()}).YggKeyRunning("") {
		t.Fatal("FATAL with its core closed: one runs")
	}
}
