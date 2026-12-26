package nikoservice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"libcore/nikopb"
	"libcore/nikorules"
	"libcore/rayapi"
	"libcore/raysub"

	"github.com/sagernet/sing-box/log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// rulesNode is a node with rules: its subscription's rules field and the texts of its own sets, which need no
// signature of the lists' (the subscription's is theirs).
type rulesNode struct {
	*fakeNode
	mu    sync.Mutex
	texts map[string]string
	asked []string
	seq   int
	base  string
}

type ownRule struct{ tag, text, action string }

// serve makes rules the node's next subscription's; none: no rules field.
func (n *rulesNode) serve(t *testing.T, rules ...ownRule) {
	t.Helper()
	n.mu.Lock()
	defer n.mu.Unlock()
	var payload map[string]json.RawMessage
	if err := json.Unmarshal([]byte(n.base), &payload); err != nil {
		t.Fatal(err)
	}
	n.seq++
	payload["seq"], _ = json.Marshal(1000 + n.seq)
	delete(payload, "rules")
	if len(rules) > 0 {
		var sets, enforce []map[string]any
		for _, r := range rules {
			sum := sha256.Sum256([]byte(r.text))
			path := "/rules/v1/" + hex.EncodeToString(sum[:]) + ".txt"
			n.texts[path] = r.text
			sets = append(sets, map[string]any{"tag": r.tag, "sha256": hex.EncodeToString(sum[:]), "size": len(r.text),
				"path": path, "own": true})
			enforce = append(enforce, map[string]any{"set": r.tag, "action": r.action})
		}
		payload["rules"], _ = json.Marshal(map[string]any{"v": 1, "sets": sets, "enforce": enforce})
	}
	next, _ := json.Marshal(payload)
	n.fakeNode.mu.Lock()
	n.fakeNode.payload = string(next)
	n.fakeNode.mu.Unlock()
}

func (n *rulesNode) file(_ context.Context, _ raysub.Request, path, out, _ string, _ int64) (time.Time, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.asked = append(n.asked, path)
	text, ok := n.texts[path]
	if !ok {
		return time.Time{}, raysub.ErrRulesNotHeld
	}
	return time.Time{}, os.WriteFile(out, []byte(text), 0o600)
}

// rulesServer is NikoService of a daemon like boxdd on root, with a node that has rules; its core's context ends with
// the core.
func rulesServer(t *testing.T, root string, node *rulesNode) (*server, *fakeBoxdd, nikopb.NikoServiceClient) {
	t.Helper()
	s, f, client := connectedServer(t, root)
	s.registerAt, s.fetch, s.fetchRules = node.register, node.fetch, node.file
	s.newIdentity = func() (rayapi.Identity, error) {
		return rayapi.Identity{Cert: "cert", Key: "KKKKKKKKa", Pin: "pin"}, nil
	}
	s.now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	s.rulesRetry = 2 * time.Millisecond
	var ended atomic.Bool
	t.Cleanup(func() { ended.Store(true) })
	s.slip.say = func(_ log.Level, line string) {
		if !ended.Load() {
			t.Log(line)
		}
	}
	return s, f, client
}

func newRulesNode(t *testing.T) *rulesNode {
	return &rulesNode{fakeNode: &fakeNode{bundle: golden(t, "invites/rcdev1-user.txt"), role: "user"},
		texts: map[string]string{}, base: golden(t, "payloads/rules-unknown-keys/payload.json")}
}

func asUser(who string) context.Context {
	return metadata.AppendToOutgoingContext(context.Background(), "test-transport-user", who)
}

func rulesBy(t *testing.T, what string, is func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !is(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not in time: %s", what)
		}
	}
}

func lastOf(t *testing.T, stream interface {
	Recv() (*nikopb.TaskProgress, error)
}, err error) *nikopb.TaskProgress {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	var last *nikopb.TaskProgress
	for p, err := stream.Recv(); err == nil; p, err = stream.Recv() {
		last = p
	}
	if last == nil || last.Code != 0 {
		t.Fatalf("the task: %v", last)
	}
	return last
}

// enforcedIn are the actions of a config's rules on enforced sets, in their order, and those sets' files.
func enforcedIn(t *testing.T, config string) (actions, paths []string) {
	t.Helper()
	var c struct {
		Route struct {
			Rules    []map[string]any `json:"rules"`
			RuleSets []map[string]any `json:"rule_set"`
		} `json:"route"`
	}
	if err := json.Unmarshal([]byte(config), &c); err != nil {
		t.Fatal(err)
	}
	for _, r := range c.Route.Rules {
		for _, tag := range anyList(r["rule_set"]) {
			if !strings.Contains(tag.(string), "own:") {
				continue
			}
			action, _ := r["action"].(string)
			if out, _ := r["outbound"].(string); out != "" {
				action = out
			}
			actions = append(actions, tag.(string)+" "+action)
		}
	}
	for _, set := range c.Route.RuleSets {
		if path, _ := set["path"].(string); strings.Contains(path, nodeRulesDir) {
			paths = append(paths, path)
		}
	}
	return actions, paths
}

// A node's rules from its subscription to the core: fetched after the update, said once as news, written into
// Connect's config; changed under the running core, it is started again with them, not after the user stopped it; a
// start that fails is made once more; without rules the core runs without; a removed node is forgotten.
func TestNodeRulesInForce(t *testing.T) {
	root, node := t.TempDir(), newRulesNode(t)
	node.serve(t, ownRule{"own:acme", "suffix:acme.example\n", "block"})
	s, f, client := rulesServer(t, root, node)
	alice := asUser("1000")
	stream, err := client.Import(alice, &nikopb.ImportRequest{
		Input: &nikopb.ImportInput{Text: golden(t, "invites/rcinv1-pin.txt")}, Pin: "222222"})
	imported := lastOf(t, stream, err)
	id := imported.NodeId
	rules := func() *nikopb.NodeRules {
		t.Helper()
		r, err := client.GetNodeRules(alice, &nikopb.NodeId{Id: id})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	refresh := func() {
		t.Helper()
		stream, err := client.Refresh(alice, &nikopb.RefreshRequest{NodeId: id})
		lastOf(t, stream, err)
	}
	rulesBy(t, "the first rules", func() bool { return rules().News != nil })
	first := rules()
	if len(first.Rules) != 1 || first.Rules[0].Set != "own:acme" || first.Rules[0].State != "ok" ||
		first.Rules[0].Does != "reject" || first.Rules[0].Own.GetNames() != 1 || first.News.Direct ||
		len(first.News.Rules) != 1 || first.RestartNeeded || !first.Lists.Waiting {
		t.Fatalf("the rules: %v", first)
	}

	profiles, err := client.ListProfiles(alice, &nikopb.ListProfilesRequest{GroupId: imported.GroupId})
	if err != nil || len(profiles.Profiles) == 0 {
		t.Fatalf("the node's profiles: %v %v", profiles, err)
	}
	if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: profiles.Profiles[0].Id}); err != nil {
		t.Fatal(err)
	}
	runs := func(want ...string) bool {
		t.Helper()
		config := f.runs()
		if config == "" {
			return false
		}
		actions, paths := enforcedIn(t, config)
		for _, path := range paths {
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("a file the running config names: %v", err)
			}
		}
		return slices.Equal(actions, want)
	}
	if !runs("rules:own:acme reject") {
		t.Fatalf("the config connected: %s", f.runs())
	}
	if r := rules(); r.RestartNeeded || r.Lists.Waiting {
		t.Fatalf("connected: %v", r)
	}

	starts := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.starts
	}
	// changed: the core is started again with them
	node.serve(t, ownRule{"own:acme", "suffix:acme.example\n", "node"}, ownRule{"own:shop", "suffix:shop.example\n", "direct"})
	refresh()
	rulesBy(t, "the core with the changed rules", func() bool { return starts() == 2 && f.runs() != "" })
	if !runs("rules:own:acme proxy", "rules:own:shop bypass") {
		got, _ := enforcedIn(t, f.runs())
		t.Fatalf("the changed rules: %v", got)
	}
	rulesBy(t, "the restart's end", func() bool { return !rules().RestartNeeded })
	changed := rules()
	if changed.News.Id <= first.News.Id || !changed.News.Direct || len(changed.News.Rules) != 2 ||
		changed.News.Rules[0].Set != "own:shop" {
		t.Fatalf("the news: %v", changed.News)
	}
	if starts() != 2 {
		t.Fatalf("starts: %d", starts())
	}
	// the same rules again: no news, no start
	refresh()
	s.users.opened()[0].rules.syncing.Lock()
	s.users.opened()[0].rules.syncing.Unlock()
	rulesBy(t, "the second sync", func() bool { return rules().News.Id == changed.News.Id })
	if starts() != 2 {
		t.Fatalf("starts after the same rules: %d", starts())
	}

	// a start that fails once is made again
	var failed sync.Once
	f.set(nil, func(string) (err error) {
		// the code of a slipstream client's failure, and of a stop
		failed.Do(func() { err = status.Error(codes.Aborted, "the core refused") })
		return err
	})
	node.serve(t, ownRule{"own:acme", "suffix:acme.example\n", "block"})
	refresh()
	rulesBy(t, "the core after a failed start", func() bool { return runs("rules:own:acme reject") })
	rulesBy(t, "that restart's end", func() bool { return !rules().RestartNeeded })

	// stopped by the user: new rules start nothing, and the next Connect has them
	f.stop("1000")
	before := starts()
	node.serve(t, ownRule{"own:acme", "suffix:acme.example\n", "direct"})
	refresh()
	rulesBy(t, "the rules after the stop", func() bool { return rules().Rules[0].Action == "direct" })
	time.Sleep(50 * time.Millisecond)
	if starts() != before || f.runs() != "" {
		t.Fatal("new rules started a core the user stopped")
	}
	if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: profiles.Profiles[0].Id}); err != nil ||
		!runs("rules:own:acme bypass") {
		t.Fatalf("connected again: %v %s", err, f.runs())
	}

	// the daemon started again with its core: no caller to start for until a window watches
	s2, _, client2 := rulesServer(t, root, node)
	s2.start, s2.daemonOwner, s2.core = s.start, s.daemonOwner, s.core
	node.serve(t)
	stream2, err := client2.Refresh(alice, &nikopb.RefreshRequest{NodeId: id})
	lastOf(t, stream2, err)
	rulesBy(t, "a restart needed", func() bool {
		r, err := client2.GetNodeRules(alice, &nikopb.NodeId{Id: id})
		return err == nil && len(r.Rules) == 0 && r.RestartNeeded
	})
	if !runs("rules:own:acme bypass") {
		t.Fatal("started with no caller")
	}
	watch, stop := context.WithCancel(alice)
	defer stop()
	w, err := client2.Watch(watch, &nikopb.WatchRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Recv(); err != nil {
		t.Fatal(err)
	}
	rulesBy(t, "the core without rules", func() bool { return f.runs() != "" && runs() })

	if _, err = client2.DeleteNode(alice, &nikopb.NodeId{Id: id}); err != nil {
		t.Fatal(err)
	}
	if _, err = client2.GetNodeRules(alice, &nikopb.NodeId{Id: id}); code(err) != codes.NotFound {
		t.Fatalf("a removed node's rules: %v", err)
	}
	rulesBy(t, "the news of a removed node gone", func() bool {
		data, _ := os.ReadFile(filepath.Join(daemonHome(root)("1000"), "niko", nodeRulesNewsFile))
		return !strings.Contains(string(data), id)
	})
}

// A core stopped for the node's changed rules that does not start again is tried until it runs, and no more once the
// user stopped it; a stop that had the daemon's lock first is seen by the start that follows it.
func TestNodeRulesCoreStartedUntilItRuns(t *testing.T) {
	root, node := t.TempDir(), newRulesNode(t)
	node.serve(t, ownRule{"own:acme", "suffix:acme.example\n", "block"})
	s, f, client := rulesServer(t, root, node)
	alice := asUser("1000")
	stream, err := client.Import(alice, &nikopb.ImportRequest{
		Input: &nikopb.ImportInput{Text: golden(t, "invites/rcinv1-pin.txt")}, Pin: "222222"})
	imported := lastOf(t, stream, err)
	profiles, err := client.ListProfiles(alice, &nikopb.ListProfilesRequest{GroupId: imported.GroupId})
	if err != nil || len(profiles.Profiles) == 0 {
		t.Fatalf("the node's profiles: %v %v", profiles, err)
	}
	refresh := func() {
		t.Helper()
		stream, err := client.Refresh(alice, &nikopb.RefreshRequest{NodeId: imported.NodeId})
		lastOf(t, stream, err)
	}
	starts := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.starts
	}
	connect := func() {
		t.Helper()
		if _, err := client.Connect(alice, &nikopb.ConnectRequest{ProfileId: profiles.Profiles[0].Id}); err != nil {
			t.Fatal(err)
		}
	}
	enforced := func() string {
		if f.runs() == "" {
			return ""
		}
		actions, _ := enforcedIn(t, f.runs())
		return strings.Join(actions, ", ")
	}
	connect()

	failures := 5
	f.set(nil, func(string) error {
		if failures--; failures >= 0 {
			return errors.New("the port is taken")
		}
		return nil
	})
	node.serve(t, ownRule{"own:acme", "suffix:acme.example\n", "node"})
	refresh()
	rulesBy(t, "the core at the sixth try", func() bool { return enforced() == "rules:own:acme proxy" })
	s.background.Wait()
	if starts() != 7 {
		t.Fatalf("starts: %d", starts())
	}

	// never starts now, and the user stops it
	f.set(nil, func(string) error { return errors.New("the port is taken") })
	node.serve(t, ownRule{"own:acme", "suffix:acme.example\n", "block"})
	refresh()
	rulesBy(t, "some tries", func() bool { return starts() >= 10 })
	f.stop("1000")
	s.background.Wait()
	f.set(nil, nil)
	before := starts()
	time.Sleep(50 * time.Millisecond)
	if starts() != before || f.runs() != "" {
		t.Fatal("started after the user's stop")
	}

	// a stop that waited for a start that fails has the lock right after it: the second start's, then a later one's
	for _, stopAfter := range []int{2, 5} {
		connect()
		before, failures = starts(), 0
		f.set(nil, func(string) error { failures++; return errors.New("the port is taken") })
		f.mu.Lock()
		f.failed = func() {
			if failures == stopAfter {
				f.steps.Add(1)
			}
		}
		f.mu.Unlock()
		node.serve(t, ownRule{"own:acme", fmt.Sprintf("suffix:acme%d.example\n", stopAfter), "node"})
		refresh()
		rulesBy(t, "the tries before the stop", func() bool { return starts() >= before+stopAfter })
		s.background.Wait()
		if starts() != before+stopAfter || f.runs() != "" {
			t.Fatalf("%d starts, stopped after %d", starts()-before, stopAfter)
		}
		f.mu.Lock()
		f.failed = nil
		f.mu.Unlock()
		f.set(nil, nil)
	}

	// a stop that had the daemon's lock before the start, after the look that let the start go on
	core, end := context.WithCancel(context.Background())
	defer end()
	s.core = func() (context.Context, func()) {
		if f.runs() == "" {
			return nil, nil
		}
		return core, func() {}
	}
	connect()
	before = starts()
	f.mu.Lock()
	f.stopping = func() { f.running = ""; f.steps.Add(1); end() }
	f.mu.Unlock()
	node.serve(t, ownRule{"own:acme", "suffix:acme.example\n", "direct"})
	refresh()
	rulesBy(t, "the stop", func() bool { return f.runs() == "" })
	s.background.Wait()
	if f.runs() != "" || starts() != before {
		t.Fatalf("a start over the user's stop: %d starts, %d before", starts(), before)
	}
}

// A setting the core does not start with, which the user was told the connection goes on without, does not end it when
// the node's rules change: the config that ran goes on, and the new rules wait.
func TestNodeRulesBesideASettingThatDoesNotStart(t *testing.T) {
	root, node := t.TempDir(), newRulesNode(t)
	node.serve(t, ownRule{"own:acme", "suffix:acme.example\n", "block"})
	s, f, client := rulesServer(t, root, node)
	alice := asUser("1000")
	stream, err := client.Import(alice, &nikopb.ImportRequest{
		Input: &nikopb.ImportInput{Text: golden(t, "invites/rcinv1-pin.txt")}, Pin: "222222"})
	imported := lastOf(t, stream, err)
	profiles, err := client.ListProfiles(alice, &nikopb.ListProfilesRequest{GroupId: imported.GroupId})
	if err != nil || len(profiles.Profiles) == 0 {
		t.Fatalf("the node's profiles: %v %v", profiles, err)
	}
	asked := &nikopb.ConnectRequest{ProfileId: profiles.Profiles[0].Id}
	if _, err = client.Connect(alice, asked); err != nil {
		t.Fatal(err)
	}
	was := f.runs()
	if _, err = client.UpdateSettings(alice, &nikopb.SettingsUpdate{Settings: &nikopb.Settings{MixedPort: 2099}, Fields: []string{"mixed_port"}}); err != nil {
		t.Fatal(err)
	}
	f.set(nil, func(config string) error {
		if strings.Contains(config, "2099") {
			return errors.New("address already in use")
		}
		return nil
	})
	if _, err = client.Connect(alice, asked); err == nil || f.runs() != was {
		t.Fatalf("the connection goes on: %v", err)
	}
	f.mu.Lock()
	before := f.starts
	f.mu.Unlock()
	node.serve(t, ownRule{"own:acme", "suffix:acme.example\n", "node"})
	stream, err = client.Refresh(alice, &nikopb.RefreshRequest{NodeId: imported.NodeId})
	lastOf(t, stream, err)
	rulesBy(t, "the two tries and the config that ran", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.starts == before+3
	})
	s.background.Wait()
	if f.runs() != was {
		t.Fatalf("runs: %q", f.runs())
	}
	// the same is not tried at every look: each try takes the connection away for a while
	u := s.users.opened()[0]
	starts := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.starts
	}
	s.applyRules(u)
	s.applyRules(u)
	if starts() != before+3 {
		t.Fatalf("tried again at once: %d starts", starts()-before)
	}
	if r, err := client.GetNodeRules(alice, &nikopb.NodeId{Id: imported.NodeId}); err != nil || !r.RestartNeeded {
		t.Fatalf("the rules wait, and it is not told: %v %v", r, err)
	}
	// a setting mended is another core: tried at once
	if _, err = client.UpdateSettings(alice, &nikopb.SettingsUpdate{Settings: &nikopb.Settings{MixedPort: 2098}, Fields: []string{"mixed_port"}}); err != nil {
		t.Fatal(err)
	}
	s.background.Wait()
	s.applyRules(u)
	if starts() != before+4 || !strings.Contains(f.runs(), "2098") {
		t.Fatalf("not started with the setting mended: %d starts, runs %q", starts()-before, f.runs())
	}
	if u.rules.back.of != "" {
		t.Fatalf("still remembered: %+v", u.rules.back)
	}
}

// The files of a config that runs, or that the daemon keeps, stay held through a Connect that fails.
func TestNodeRulesHeldThroughAFailure(t *testing.T) {
	node := newRulesNode(t)
	node.serve(t, ownRule{"own:acme", "suffix:acme.example\n", "block"})
	s, f, client := rulesServer(t, t.TempDir(), node)
	alice := asUser("1000")
	stream, err := client.Import(alice, &nikopb.ImportRequest{
		Input: &nikopb.ImportInput{Text: golden(t, "invites/rcinv1-pin.txt")}, Pin: "222222"})
	imported := lastOf(t, stream, err)
	u := s.users.opened()[0]
	held := func() string {
		data, _ := os.ReadFile(filepath.Join(u.store.Dir(), nodeRulesDir, "state.json"))
		var state struct {
			Held map[string][]string `json:"held"`
		}
		_ = json.Unmarshal(data, &state)
		var slots []string
		for slot := range state.Held {
			slots = append(slots, slot)
		}
		slices.Sort(slots)
		return strings.Join(slots, " ")
	}
	rulesBy(t, "the rules", func() bool {
		r, err := client.GetNodeRules(alice, &nikopb.NodeId{Id: imported.NodeId})
		return err == nil && len(r.Rules) == 1 && r.Rules[0].State == "ok"
	})
	profiles, err := client.ListProfiles(alice, &nikopb.ListProfilesRequest{GroupId: imported.GroupId})
	if err != nil {
		t.Fatal(err)
	}
	request := &nikopb.ConnectRequest{ProfileId: profiles.Profiles[0].Id}
	for _, want := range []string{"daemon-a", "daemon-b", "daemon-a"} {
		if _, err = client.Connect(alice, request); err != nil || held() != want {
			t.Fatalf("held %q, want %q: %v", held(), want, err)
		}
	}
	// a store that cannot be read: no config without the rules, and what runs stays
	runs, state := f.runs(), filepath.Join(u.store.Dir(), nodeRulesDir)
	u.rules.mu.Lock()
	u.rules.store = nil
	u.rules.mu.Unlock()
	if err = os.Rename(state, state+".away"); err == nil {
		err = os.WriteFile(state, nil, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.Connect(alice, request); code(err) != codes.Internal || f.runs() != runs {
		t.Fatalf("with no readable rules: %v", err)
	}
	if err = os.Remove(state); err == nil {
		err = os.Rename(state+".away", state)
	}
	if err != nil {
		t.Fatal(err)
	}
	f.set(errors.New("the daemon's refusal"), nil)
	if _, err = client.Connect(alice, request); err == nil || held() != "daemon-a" {
		t.Fatalf("after a refusal: held %q, %v", held(), err)
	}
	f.set(nil, func(string) error { return errors.New("the core's refusal") })
	if _, err = client.Connect(alice, request); err == nil || held() != "daemon-a" {
		t.Fatalf("after the core's failure: held %q, %v", held(), err)
	}
}

// The check against GitHub goes through the caller's own running core alone, one at a time, and ends with it.
func TestNodeRulesCheck(t *testing.T) {
	node := newRulesNode(t)
	node.serve(t, ownRule{"own:acme", "suffix:acme.example\n", "block"})
	s, f, client := rulesServer(t, t.TempDir(), node)
	core, stop := context.WithCancel(context.Background())
	s.core = func() (context.Context, func()) {
		if f.runs() == "" || core.Err() != nil {
			return nil, nil
		}
		return core, func() {}
	}
	var mu sync.Mutex
	var dialled []string
	s.coreDial = func(ctx, through context.Context, network, address string) (net.Conn, error) {
		if through != core {
			return nil, errors.New("another core")
		}
		mu.Lock()
		dialled = append(dialled, address)
		mu.Unlock()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	alice, bob := asUser("1000"), asUser("1001")
	if _, err := client.CheckNodeRules(alice, &nikopb.Empty{}); code(err) != codes.FailedPrecondition {
		t.Fatalf("with no core: %v", err)
	}
	stream, err := client.Import(alice, &nikopb.ImportRequest{
		Input: &nikopb.ImportInput{Text: golden(t, "invites/rcinv1-pin.txt")}, Pin: "222222"})
	imported := lastOf(t, stream, err)
	profiles, err := client.ListProfiles(alice, &nikopb.ListProfilesRequest{GroupId: imported.GroupId})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.Connect(alice, &nikopb.ConnectRequest{ProfileId: profiles.Profiles[0].Id}); err != nil {
		t.Fatal(err)
	}
	if _, err = client.CheckNodeRules(bob, &nikopb.Empty{}); code(err) != codes.FailedPrecondition {
		t.Fatalf("through another's core: %v", err)
	}
	// a timed look before the proxy has settled asks nothing
	s.autoNodeRules(time.Now())
	lists := func() *nikopb.RuleLists {
		t.Helper()
		r, err := client.GetNodeRules(alice, &nikopb.NodeId{Id: imported.NodeId})
		if err != nil {
			t.Fatal(err)
		}
		return r.Lists
	}
	if lists().Checking {
		t.Fatal("checked as the core started")
	}
	if _, err = client.CheckNodeRules(alice, &nikopb.Empty{}); err != nil {
		t.Fatal(err)
	}
	rulesBy(t, "a connection to GitHub", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(dialled) > 0
	})
	if _, err = client.CheckNodeRules(alice, &nikopb.Empty{}); code(err) != codes.Aborted || !lists().Checking {
		t.Fatalf("a second check: %v", err)
	}
	stop()
	rulesBy(t, "the check's end with the core", func() bool { return !lists().Checking })
	if l := lists(); l.LastTry != 0 || l.Failures != 0 || !l.Waiting {
		t.Fatalf("a stopped check counted as a try: %v", l)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, address := range dialled {
		if host, _, _ := net.SplitHostPort(address); !strings.HasSuffix(host, "github.com") && !strings.HasSuffix(host, "githubusercontent.com") {
			t.Errorf("dialled %s", address)
		}
	}
}

func TestNewRules(t *testing.T) {
	rule := func(set, action string) nikorules.PlanRule {
		return nikorules.PlanRule{Set: set, Action: action, State: nikorules.StateOK}
	}
	a, b, c := rule("a", "block"), rule("b", "node"), rule("c", "direct")
	dropped := rule("d", "direct")
	dropped.State = nikorules.StateDropped
	waiting := rule("e", "block")
	waiting.State = nikorules.StateWaiting
	for name, tt := range map[string]struct {
		before, after []nikorules.PlanRule
		want          string
	}{
		"the first":           {nil, []nikorules.PlanRule{a, b, c}, "c a b"},
		"the same":            {[]nikorules.PlanRule{a, b, c}, []nikorules.PlanRule{a, b, c}, ""},
		"one gone":            {[]nikorules.PlanRule{a, b, c}, []nikorules.PlanRule{a, c}, ""},
		"another action":      {[]nikorules.PlanRule{a, b}, []nikorules.PlanRule{a, rule("b", "direct")}, "b"},
		"moved":               {[]nikorules.PlanRule{a, b, c}, []nikorules.PlanRule{a, c, b}, "c b"},
		"one that never acts": {nil, []nikorules.PlanRule{dropped, waiting, rule("f", "later")}, "e"},
	} {
		var got []string
		for _, r := range newRules(tt.before, tt.after) {
			got = append(got, r.Set)
		}
		if strings.Join(got, " ") != tt.want {
			t.Errorf("%s: %v, want %q", name, got, tt.want)
		}
	}
}
