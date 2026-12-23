package nikoservice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"libcore/nikoconf"
	"libcore/nikopb"

	"github.com/sagernet/sing-box/common/srs"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/experimental/boxdd"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json/badoption"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
)

// lists is a server of rule-sets on a local HTTPS server: the answer of each path, which the test changes; one of
// "redirect:<path>" sends there.
type lists struct {
	mu      sync.Mutex
	answers map[string][]byte
	hits    map[string]int
}

func (l *lists) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	body, ok := l.answers[r.URL.Path]
	l.hits[r.URL.Path]++
	l.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	if to, moved := strings.CutPrefix(string(body), "redirect:"); moved {
		http.Redirect(w, r, to, http.StatusFound)
		return
	}
	_, _ = w.Write(body)
}

// count is how many times a path was asked.
func (l *lists) count(path string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.hits[path]
}

func (l *lists) set(path string, body []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.answers[path] = body
}

// listsCore is a running core of the test's for the rule-sets' downloads, the daemon's owner's ("local" unless the test
// says): each connection the daemon makes through it is counted and goes to the test's server alone; stopped, the
// daemon has no core. stopOnDial stops it as a connection begins, which then fails as the core's would.
type listsCore struct {
	ctx        context.Context
	host       string
	running    atomic.Bool
	stopOnDial atomic.Bool
	dials      atomic.Int64
	// onDial: what a dial does first, a test's
	onDial atomic.Pointer[func()]
}

func runListsCore(t *testing.T, s *server, web *httptest.Server) *listsCore {
	t.Helper()
	host, _ := url.Parse(web.URL)
	c := &listsCore{ctx: t.Context(), host: host.Host}
	c.running.Store(true)
	s.core = func() (context.Context, func()) {
		if !c.running.Load() {
			return nil, nil
		}
		return c.ctx, func() {}
	}
	s.coreDial = func(ctx, core context.Context, network, address string) (net.Conn, error) {
		if core != c.ctx {
			return nil, errors.New("not the running core")
		}
		if address != c.host {
			return nil, errors.New("not the test's server")
		}
		if c.stopOnDial.Load() {
			c.running.Store(false)
			return nil, errCoreStopped
		}
		if f := c.onDial.Load(); f != nil {
			(*f)()
		}
		c.dials.Add(1)
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	s.ruleSetRoots = web.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	s.daemonOwner = func() string { return "local" }
	return c
}

// waitRuleSets waits for the user's update of its rule-sets to end.
func waitRuleSets(t *testing.T, u *user) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		u.ruleSets.mu.Lock()
		running := u.ruleSets.running
		u.ruleSets.mu.Unlock()
		if !running {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the update of the rule-sets did not end")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func ruleSetOf(t *testing.T, rules ...option.DefaultHeadlessRule) []byte {
	t.Helper()
	var buf bytes.Buffer
	var set option.PlainRuleSet
	for _, rule := range rules {
		set.Rules = append(set.Rules, option.HeadlessRule{Type: C.RuleTypeDefault, DefaultOptions: rule})
	}
	if err := srs.Write(&buf, set, C.RuleSetVersionCurrent); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func runRuleSets(t *testing.T, client nikopb.NikoServiceClient, request *nikopb.RuleSetRequest) *nikopb.TaskProgress {
	t.Helper()
	stream, err := client.UpdateRuleSets(context.Background(), request)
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

func ruleSetStatus(t *testing.T, client nikopb.NikoServiceClient, item string) *nikopb.RuleSet {
	t.Helper()
	return ruleSetStatusOf(t, client, context.Background(), item)
}

func ruleSetStatusOf(t *testing.T, client nikopb.NikoServiceClient, ctx context.Context, item string) *nikopb.RuleSet {
	t.Helper()
	list, err := client.ListRuleSets(ctx, &nikopb.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	for _, set := range list.RuleSets {
		if set.Item == item {
			return set
		}
	}
	t.Fatalf("no rule-set %s: %v", item, list)
	return nil
}

// The rules through NikoService: saved, moved, deleted, each in Watch; the Russian preset; a rule-set downloaded
// from a local server through the running core, checked as the core reads it (CheckRuleSet), its status; a failed
// download kept apart from the file there was; Connect's config with the rules and the list's file, the preset's
// direct rule waiting for its lists.
func TestRulesAndRuleSets(t *testing.T) {
	l := &lists{answers: map[string][]byte{}, hits: map[string]int{}}
	web := httptest.NewTLSServer(l)
	defer web.Close()
	var started []string
	s := storeServer(t.TempDir())
	core := runListsCore(t, s, web)
	s.start = func(_ context.Context, config string, _ *boxdd.SystemProxy, _ func() error) error {
		started = append(started, config)
		return nil
	}
	client := serve(t, s)
	ctx := context.Background()
	watch := changes(t, client)
	if c := next(t, watch); !c.Reset_ {
		t.Fatalf("%v", c)
	}
	if ids := runImport(t, client, socksLink, 0).Ids; len(ids) != 1 {
		t.Fatalf("imported %v", ids)
	}
	for c := next(t, watch); c.Kind != nikopb.Change_TASK; c = next(t, watch) {
	}

	item := "srs:" + web.URL + "/geosite-example.srs?token=fake-token"
	mine, err := client.SaveRule(ctx, &nikopb.Rule{Name: "listed sites directly", Enabled: true,
		Domains: item + "\nfull:direct.example", Outbound: -1, DpiBypass: true})
	if err != nil || mine.Id != 1 || mine.Order != 1 {
		t.Fatalf("%v %v", mine, err)
	}
	expectChange(t, watch, 3, nikopb.Change_RULES, 1)
	via, err := client.SaveRule(ctx, &nikopb.Rule{Name: "via the profile", Enabled: true, Domains: "via.example",
		Outbound: 1, Programs: []string{"browser.exe"}})
	if err != nil || via.Id != 2 {
		t.Fatalf("%v %v", via, err)
	}
	expectChange(t, watch, 4, nikopb.Change_RULES, 2)
	if _, err = client.SaveRule(ctx, &nikopb.Rule{Name: "bad", Network: "icmp"}); code(err) != codes.InvalidArgument {
		t.Fatalf("a bad network: %v", err)
	}
	preset, err := client.ApplyPreset(ctx, &nikopb.PresetRequest{Preset: nikopb.PresetRequest_RUSSIA})
	if err != nil || len(preset.Rules) != 2 || preset.Rules[0].Name != russiaBlockedName || len(preset.RuleSets) != 4 {
		t.Fatalf("%v %v", preset, err)
	}
	expectChange(t, watch, 5, nikopb.Change_RULES, 3, 4)
	expectChange(t, watch, 6, nikopb.Change_RULE_SETS)
	if _, err = client.MoveRules(ctx, &nikopb.MoveRulesRequest{Ids: []int64{2}, Before: 1}); err != nil {
		t.Fatal(err)
	}
	expectChange(t, watch, 7, nikopb.Change_RULES, 1, 2)
	rules, err := client.ListRules(ctx, &nikopb.Empty{})
	if err != nil || len(rules.Rules) != 4 || rules.Rules[0].Id != 2 || rules.Rules[1].Id != 1 || !rules.Rules[1].DpiBypass {
		t.Fatalf("%v %v", rules, err)
	}

	// not here yet, and not waiting: the core runs; an address no rule names is not fetched
	if set := ruleSetStatus(t, client, item); set.Downloaded || !set.Enabled || !set.Fetchable || set.Updated != 0 ||
		set.Waiting {
		t.Fatalf("%v", set)
	}
	stream, err := client.UpdateRuleSets(ctx, &nikopb.RuleSetRequest{Items: []string{"srs:" + web.URL + "/other.srs"}})
	if err == nil {
		_, err = stream.Recv()
	}
	if code(err) != codes.InvalidArgument {
		t.Fatalf("a list no rule names: %v", err)
	}

	// downloaded and checked: its kinds, its time
	l.set("/geosite-example.srs", ruleSetOf(t, option.DefaultHeadlessRule{DomainSuffix: badoption.Listable[string]{"example.org"}}))
	if result := runRuleSets(t, client, &nikopb.RuleSetRequest{Items: []string{item}}); result.Code != 0 ||
		!strings.Contains(result.Line, "1 fetched") {
		t.Fatalf("%v", result)
	}
	set := ruleSetStatus(t, client, item)
	if !set.Downloaded || set.Kinds != 1 || set.Updated == 0 || set.Error != "" || set.Size == 0 {
		t.Fatalf("%v", set)
	}
	// fresh: not fetched again unless forced; the one download went through the core
	runRuleSets(t, client, &nikopb.RuleSetRequest{Items: []string{item}})
	if l.count("/geosite-example.srs") != 1 || core.dials.Load() != 1 {
		t.Fatalf("fetched %d times, %d connections through the core", l.count("/geosite-example.srs"), core.dials.Load())
	}

	// what the core would not load is refused (CheckRuleSet), the file there was kept; the error names no address
	file := filepath.Join(ruleSetsDir(s.users.opened()[0].store), nikoconf.RuleSetFileName(item))
	before, _ := os.ReadFile(file)
	l.set("/geosite-example.srs", append([]byte("SRS\x01"), bytes.Repeat([]byte{0xff}, 64)...))
	result := runRuleSets(t, client, &nikopb.RuleSetRequest{Items: []string{item}, Force: true})
	if codes.Code(result.Code) != codes.InvalidArgument || strings.Contains(result.Error, "fake-token") {
		t.Fatalf("%v", result)
	}
	if after, _ := os.ReadFile(file); !bytes.Equal(after, before) {
		t.Fatal("the file replaced")
	}
	if set = ruleSetStatus(t, client, item); !set.Downloaded || set.Error == "" {
		t.Fatalf("%v", set)
	}
	// a server that does not answer with the list: UNAVAILABLE
	l.mu.Lock()
	delete(l.answers, "/geosite-example.srs")
	l.mu.Unlock()
	if result = runRuleSets(t, client, &nikopb.RuleSetRequest{Items: []string{item}, Force: true}); codes.Code(result.Code) != codes.Unavailable ||
		strings.Contains(result.Error, "fake-token") || strings.Contains(result.Line, "fake-token") {
		t.Fatalf("%v", result)
	}

	// Connect: the rules in their order, the list by its file, the preset's direct rule waiting for its blocked lists
	if _, err = client.Select(ctx, &nikopb.ProfileId{Id: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err = client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: 1}); err != nil {
		t.Fatal(err)
	}
	// the lists Connect fetches behind it (none here: the preset's are not this server's, ours is gone) end with the
	// test, which removes their directory
	waitRuleSets(t, s.users.opened()[0])
	config := started[len(started)-1]
	coreReads(t, config)
	built := parseConfig(t, config)
	var listed, viaRule, blocked map[string]any
	for _, r := range built.Route["rules"].([]any) {
		r := r.(map[string]any)
		if d, _ := r["domain"].([]any); len(d) > 0 && d[0] == "direct.example" {
			listed = r
		}
		if d, _ := r["domain_suffix"].([]any); len(d) > 0 && d[0] == "via.example" {
			viaRule = r
		}
		if r["outbound"] == "bypass" && r["domain_suffix"] != nil && strings.Contains(config, "xn--p1ai") {
			blocked = r
		}
	}
	if listed == nil || listed["outbound"] != "bypass" || listed["rule_set"].([]any)[0] != item || listed["tcp_desync"] != nil {
		t.Fatalf("the listed rule: %v", listed)
	}
	if viaRule == nil || viaRule["outbound"] != "proxy" || viaRule["process_name"] == nil {
		t.Fatalf("the program's rule: %v", viaRule)
	}
	if blocked != nil || strings.Contains(config, "xn--p1ai") {
		t.Fatal("the preset's direct rule did not wait for its lists")
	}
	var local map[string]any
	for _, rs := range built.Route["rule_set"].([]any) {
		if rs := rs.(map[string]any); rs["tag"] == item {
			local = rs
		}
	}
	if local == nil || local["type"] != "local" || local["path"] != file {
		t.Fatalf("the rule-set: %v", local)
	}
}

// A remote rule-set ("rule-set:https://…") is the daemon's to download as an "srs:" one: ListRuleSets shows it with
// its state, UpdateRuleSets fetches and checks it into the same directory. Connect's config takes it by its file once
// it is here, and its DNS rule by what the check found; before, it is the core's own remote one, in no DNS rule. One
// over http is not listed: the core fetches it itself, as before.
func TestRemoteRuleSets(t *testing.T) {
	l := &lists{answers: map[string][]byte{}, hits: map[string]int{}}
	web := httptest.NewTLSServer(l)
	defer web.Close()
	var started []string
	s := storeServer(t.TempDir())
	runListsCore(t, s, web)
	s.start = func(_ context.Context, config string, _ *boxdd.SystemProxy, _ func() error) error {
		started = append(started, config)
		return nil
	}
	client := serve(t, s)
	ctx := context.Background()
	if ids := runImport(t, client, socksLink, 0).Ids; len(ids) != 1 {
		t.Fatalf("imported %v", ids)
	}
	if _, err := client.Select(ctx, &nikopb.ProfileId{Id: 1}); err != nil {
		t.Fatal(err)
	}
	remote := "rule-set:" + web.URL + "/apart.srs?token=fake-token"
	together := "rule-set:" + web.URL + "/together.srs"
	plain := "rule-set:http://lists.example.com/plain.srs"
	for _, rule := range []*nikopb.Rule{
		{Name: "a remote list directly", Enabled: true, Domains: remote + "\n" + plain, Outbound: -1},
		{Name: "another directly", Enabled: true, Domains: together, Outbound: -1},
	} {
		if _, err := client.SaveRule(ctx, rule); err != nil {
			t.Fatal(err)
		}
	}
	list, err := client.ListRuleSets(ctx, &nikopb.Empty{})
	if err != nil || len(list.RuleSets) != 2 {
		t.Fatalf("%v %v", list, err)
	}
	if set := ruleSetStatus(t, client, remote); set.Downloaded || !set.Enabled || !set.Fetchable ||
		set.Url != web.URL+"/apart.srs?token=fake-token" {
		t.Fatalf("%v", set)
	}
	// a config before the lists are here: the core's own remote ones, in no DNS rule
	connect := func() builtConfig {
		t.Helper()
		if _, err := client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: 1}); err != nil {
			t.Fatal(err)
		}
		waitRuleSets(t, s.users.opened()[0])
		coreReads(t, started[len(started)-1])
		return parseConfig(t, started[len(started)-1])
	}
	inDNS := func(c builtConfig) []string {
		var tags []string
		for _, r := range c.DNS["rules"].([]any) {
			for _, tag := range anyList(r.(map[string]any)["rule_set"]) {
				tags = append(tags, tag.(string))
			}
		}
		return tags
	}
	setTypes := func(c builtConfig) map[string]string {
		types := map[string]string{}
		for _, rs := range c.Route["rule_set"].([]any) {
			rs := rs.(map[string]any)
			types[rs["tag"].(string)] = rs["type"].(string) + " " + fmt.Sprint(rs["path"])
		}
		return types
	}
	built := connect()
	if got := inDNS(built); len(got) != 0 {
		t.Fatalf("not downloaded yet, in the DNS rules: %v", got)
	}
	if types := setTypes(built); types[remote] != "remote <nil>" || types[together] != "remote <nil>" ||
		types[plain] != "remote <nil>" {
		t.Fatalf("not downloaded yet: %v", types)
	}

	// downloaded: one with its IP CIDRs in a rule of their own, one with both in one rule
	l.set("/apart.srs", ruleSetOf(t, option.DefaultHeadlessRule{DomainSuffix: badoption.Listable[string]{"apart.example"}},
		option.DefaultHeadlessRule{IPCIDR: badoption.Listable[string]{"192.0.2.0/25"}}))
	l.set("/together.srs", ruleSetOf(t, option.DefaultHeadlessRule{DomainSuffix: badoption.Listable[string]{"together.example"},
		IPCIDR: badoption.Listable[string]{"192.0.2.128/25"}}))
	if result := runRuleSets(t, client, &nikopb.RuleSetRequest{}); result.Code != 0 || !strings.Contains(result.Line, "2 fetched") {
		t.Fatalf("%v", result)
	}
	set := ruleSetStatus(t, client, remote)
	if !set.Downloaded || set.Kinds != 3 || set.Updated == 0 || set.Size == 0 || set.Error != "" {
		t.Fatalf("%v", set)
	}
	dir := ruleSetsDir(s.users.opened()[0].store)
	built = connect()
	if got := inDNS(built); len(got) != 1 || got[0] != together {
		t.Fatalf("the DNS rules' sets: %v", got)
	}
	types := setTypes(built)
	if types[remote] != "local "+filepath.Join(dir, nikoconf.RuleSetFileName(remote)) ||
		types[together] != "local "+filepath.Join(dir, nikoconf.RuleSetFileName(together)) || types[plain] != "remote <nil>" {
		t.Fatalf("downloaded: %v", types)
	}
}

// A user's lists go through that user's own running core alone. With no core nothing is asked: the lists wait for a
// connection (ListRuleSets' waiting), UpdateRuleSets is FAILED_PRECONDITION, Connect's and the timed round mark none
// tried. While the owner's core runs, another user's UpdateRuleSets is refused before anything is asked and the timed
// round leaves that user's lists alone; the owner's go through the core. A core that stops under an update leaves the
// list it was on waiting, not failed, and due at the next round.
func TestRuleSetsWaitForTheCore(t *testing.T) {
	l := &lists{answers: map[string][]byte{}, hits: map[string]int{}}
	web := httptest.NewTLSServer(l)
	defer web.Close()
	root := t.TempDir()
	host := &userHost{ctx: t.Context(), home: daemonHome(root)}
	s := &server{users: newUsers(root, host.home, verifiedCaller(host.Caller), nil)}
	core := runListsCore(t, s, web)
	core.running.Store(false)
	alice, bob := "1000", "1001"
	s.daemonOwner = func() string { return alice }
	client := serve(t, s)
	as := func(who string) context.Context {
		return metadata.AppendToOutgoingContext(context.Background(), "test-transport-user", who)
	}
	mine, theirs := "srs:"+web.URL+"/alice.srs", "rule-set:"+web.URL+"/bob.srs"
	for who, item := range map[string]string{alice: mine, bob: theirs} {
		rule := &nikopb.Rule{Name: "listed", Enabled: true, Domains: item, Outbound: -1}
		if _, err := client.SaveRule(as(who), rule); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"alice", "bob", "late"} {
		l.set("/"+name+".srs", ruleSetOf(t, option.DefaultHeadlessRule{
			DomainSuffix: badoption.Listable[string]{name + ".example"}}))
	}
	userOf := func(id string) *user {
		for _, u := range s.users.opened() {
			if u.keySpace == filepath.Base(host.home(id)) {
				return u
			}
		}
		t.Fatalf("no store of %s", id)
		return nil
	}
	status := func(who, item string) *nikopb.RuleSet {
		t.Helper()
		list, err := client.ListRuleSets(as(who), &nikopb.Empty{})
		if err != nil || len(list.RuleSets) != 1 || list.RuleSets[0].Item != item {
			t.Fatalf("%v %v", list, err)
		}
		return list.RuleSets[0]
	}
	update := func(who string, request *nikopb.RuleSetRequest) (*nikopb.TaskProgress, error) {
		stream, err := client.UpdateRuleSets(as(who), request)
		if err != nil {
			return nil, err
		}
		var last *nikopb.TaskProgress
		for {
			p, err := stream.Recv()
			if err == io.EOF {
				return last, nil
			}
			if err != nil {
				return nil, err
			}
			last = p
		}
	}
	tried := func(u *user) int {
		u.ruleSets.mu.Lock()
		defer u.ruleSets.mu.Unlock()
		return len(u.ruleSets.tried)
	}
	asked := func() int { return l.count("/alice.srs") + l.count("/bob.srs") + l.count("/late.srs") }

	// no core: waiting, refused, nothing asked, nothing marked tried
	if set := status(alice, mine); !set.Waiting || set.Downloaded || set.Error != "" {
		t.Fatalf("no core: %v", set)
	}
	if _, err := update(alice, &nikopb.RuleSetRequest{}); code(err) != codes.FailedPrecondition ||
		!strings.Contains(err.Error(), errRuleSetsNoCore.Error()) {
		t.Fatalf("no core: %v", err)
	}
	s.updateRuleSetsSoon(userOf(alice), time.Now())
	s.autoRuleSets(time.Now())
	waitRuleSets(t, userOf(alice))
	if asked() != 0 || core.dials.Load() != 0 || tried(userOf(alice)) != 0 {
		t.Fatalf("no core: %d asked, %d through the core, %d tried", asked(), core.dials.Load(), tried(userOf(alice)))
	}

	// the owner's core runs: another user is refused before anything is asked, that user's list waits, the timed
	// round leaves it alone; the owner's goes through the core
	core.running.Store(true)
	if _, err := update(bob, &nikopb.RuleSetRequest{Force: true}); code(err) != codes.FailedPrecondition ||
		!strings.Contains(err.Error(), errRuleSetsOthersCore.Error()) {
		t.Fatalf("another user's: %v", err)
	}
	if set := status(bob, theirs); !set.Waiting {
		t.Fatalf("another user's: %v", set)
	}
	if set := status(alice, mine); set.Waiting {
		t.Fatalf("the owner's: %v", set)
	}
	s.autoRuleSets(time.Now())
	waitRuleSets(t, userOf(alice))
	waitRuleSets(t, userOf(bob))
	if set := status(alice, mine); !set.Downloaded || set.Waiting || set.Error != "" {
		t.Fatalf("the owner's after the round: %v", set)
	}
	if set := status(bob, theirs); set.Downloaded || !set.Waiting || tried(userOf(bob)) != 0 {
		t.Fatalf("another user's after the round: %v, %d tried", set, tried(userOf(bob)))
	}
	if l.count("/alice.srs") != 1 || l.count("/bob.srs") != 0 || core.dials.Load() != 1 {
		t.Fatalf("asked %d and %d times, %d through the core", l.count("/alice.srs"), l.count("/bob.srs"), core.dials.Load())
	}

	// a core that stops under an update: the list waits, no error, the rest not asked
	late := "srs:" + web.URL + "/late.srs"
	if _, err := client.SaveRule(as(alice), &nikopb.Rule{Name: "late", Enabled: true, Domains: late,
		Outbound: -1}); err != nil {
		t.Fatal(err)
	}
	core.stopOnDial.Store(true)
	result, err := update(alice, &nikopb.RuleSetRequest{Items: []string{late, mine}, Force: true})
	if err != nil || codes.Code(result.Code) != codes.FailedPrecondition || result.Error != errRuleSetsNoCore.Error() ||
		!strings.Contains(result.Line, "0 fetched, 2 wait for a connection") {
		t.Fatalf("stopped under it: %v %v", result, err)
	}
	list, err := client.ListRuleSets(as(alice), &nikopb.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	for _, set := range list.RuleSets {
		if set.Error != "" || set.Updating || set.Item == late && (!set.Waiting || set.Downloaded) {
			t.Fatalf("stopped under it: %v", set)
		}
	}
	// the round marks it tried; stopped under it, it is due again as the core starts, not held back by ruleSetRetry
	core.running.Store(true)
	s.updateRuleSetsSoon(userOf(alice), time.Now())
	waitRuleSets(t, userOf(alice))
	u := userOf(alice)
	u.ruleSets.mu.Lock()
	_, heldBack := u.ruleSets.tried[late]
	u.ruleSets.mu.Unlock()
	if core.running.Load() || heldBack {
		t.Fatalf("the round's list: the core runs %v, held back by ruleSetRetry %v", core.running.Load(), heldBack)
	}
	core.stopOnDial.Store(false)
	core.running.Store(true)
	s.updateRuleSetsSoon(userOf(alice), time.Now())
	waitRuleSets(t, userOf(alice))
	if set := ruleSetStatusOf(t, client, as(alice), late); !set.Downloaded || set.Waiting || set.Error != "" {
		t.Fatalf("as the core starts: %v", set)
	}
	if l.count("/late.srs") != 1 {
		t.Fatalf("asked %d times", l.count("/late.srs"))
	}

	// the owner changes under a download (another user's connection starts as the list is asked), whose server
	// sends it elsewhere: the redirect's dial asks the owner again, and goes through no core; the list waits
	moved := "srs:" + web.URL + "/moved.srs"
	if _, err := client.SaveRule(as(alice), &nikopb.Rule{Name: "moved", Enabled: true, Domains: moved,
		Outbound: -1}); err != nil {
		t.Fatal(err)
	}
	l.set("/moved.srs", []byte("redirect:/alice.srs"))
	var owner atomic.Value
	owner.Store(alice)
	s.daemonOwner = func() string { return owner.Load().(string) }
	switched := func() { owner.Store(bob) }
	core.onDial.Store(&switched)
	before, mineAsked := core.dials.Load(), l.count("/alice.srs")
	result, err = update(alice, &nikopb.RuleSetRequest{Items: []string{moved}, Force: true})
	core.onDial.Store(nil)
	if err != nil || !strings.Contains(result.Line, "0 fetched, 1 wait for a connection") ||
		core.dials.Load() != before+1 || l.count("/alice.srs") != mineAsked {
		t.Fatalf("the owner changed under it: %v %v, %d through the core", result, err, core.dials.Load()-before)
	}
}

// anyList is a JSON list, or one value where the config has a list of one written so.
func anyList(v any) []any {
	switch v := v.(type) {
	case nil:
		return nil
	case []any:
		return v
	default:
		return []any{v}
	}
}

// A list in a DNS rule of the running config, updated to one a DNS rule can not take (its subnets in a rule of their
// own): the running core would read the new file and keep its DNS rule, sending every name to the direct resolver.
// The update waits beside the file (ListRuleSets' pending, the file and its kinds as they were); a Connect whose core
// does not start leaves it so; the next one builds the set out of the DNS rule, from the file's path, and puts the
// newer version in place once its core runs.
func TestRuleSetPendingUntilConnect(t *testing.T) {
	l := &lists{answers: map[string][]byte{}, hits: map[string]int{}}
	web := httptest.NewTLSServer(l)
	defer web.Close()
	var started []string
	failStart := false
	s := storeServer(t.TempDir())
	runListsCore(t, s, web)
	s.start = func(_ context.Context, config string, _ *boxdd.SystemProxy, _ func() error) error {
		if failStart {
			return errors.New("the core did not start")
		}
		started = append(started, config)
		return nil
	}
	client := serve(t, s)
	ctx := context.Background()
	if ids := runImport(t, client, socksLink, 0).Ids; len(ids) != 1 {
		t.Fatalf("imported %v", ids)
	}
	if _, err := client.Select(ctx, &nikopb.ProfileId{Id: 1}); err != nil {
		t.Fatal(err)
	}
	item := "srs:" + web.URL + "/list.srs"
	if _, err := client.SaveRule(ctx, &nikopb.Rule{Name: "listed directly", Enabled: true, Domains: item,
		Outbound: -1}); err != nil {
		t.Fatal(err)
	}
	fit := ruleSetOf(t, option.DefaultHeadlessRule{DomainSuffix: badoption.Listable[string]{"example.org"}})
	apart := ruleSetOf(t, option.DefaultHeadlessRule{DomainSuffix: badoption.Listable[string]{"example.org"}},
		option.DefaultHeadlessRule{IPCIDR: badoption.Listable[string]{"192.0.2.0/24"}})
	file := filepath.Join(ruleSetsDir(s.users.opened()[0].store), nikoconf.RuleSetFileName(item))
	connect := func() (inDNS bool, path string) {
		t.Helper()
		_, err := client.Connect(ctx, &nikopb.ConnectRequest{ProfileId: 1})
		if failStart {
			if err == nil {
				t.Fatal("started")
			}
			return false, ""
		}
		if err != nil {
			t.Fatal(err)
		}
		u := s.users.opened()[0]
		deadline := time.Now().Add(20 * time.Second)
		for {
			u.ruleSets.mu.Lock()
			running := u.ruleSets.running
			u.ruleSets.mu.Unlock()
			if !running {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the update after Connect did not end")
			}
			time.Sleep(10 * time.Millisecond)
		}
		config := started[len(started)-1]
		coreReads(t, config)
		built := parseConfig(t, config)
		for _, r := range built.DNS["rules"].([]any) {
			switch tags := r.(map[string]any)["rule_set"].(type) {
			case string:
				inDNS = inDNS || tags == item
			case []any:
				for _, tag := range tags {
					inDNS = inDNS || tag == item
				}
			}
		}
		for _, rs := range built.Route["rule_set"].([]any) {
			if rs := rs.(map[string]any); rs["tag"] == item {
				path, _ = rs["path"].(string)
			}
		}
		return inDNS, path
	}
	holds := func(want []byte) {
		t.Helper()
		if got, _ := os.ReadFile(file); !bytes.Equal(got, want) {
			t.Fatal("not the file in use expected")
		}
	}

	l.set("/list.srs", fit)
	if result := runRuleSets(t, client, &nikopb.RuleSetRequest{}); result.Code != 0 {
		t.Fatalf("%v", result)
	}
	if inDNS, path := connect(); !inDNS || path != file {
		t.Fatalf("fit: in the DNS rule %v, %q", inDNS, path)
	}

	// updated to one a DNS rule can not take: it waits, the file and what the window sees of it as they were
	l.set("/list.srs", apart)
	if result := runRuleSets(t, client, &nikopb.RuleSetRequest{Force: true}); result.Code != 0 {
		t.Fatalf("%v", result)
	}
	holds(fit)
	if set := ruleSetStatus(t, client, item); !set.Pending || set.Kinds != 1 || set.Error != "" {
		t.Fatalf("pending: %v", set)
	}
	// a core that does not start takes nothing
	failStart = true
	connect()
	failStart = false
	holds(fit)
	// the next connection: out of the DNS rule, the newer version in place once its core runs
	if inDNS, path := connect(); inDNS || path != file {
		t.Fatalf("pending: in the DNS rule %v, %q", inDNS, path)
	}
	holds(apart)
	if set := ruleSetStatus(t, client, item); set.Pending || set.Kinds != 3 {
		t.Fatalf("in place: %v", set)
	}
	if inDNS, _ := connect(); inDNS {
		t.Fatal("in place: in the DNS rule")
	}
}

// errorText keeps what the user sees valid UTF-8 and short, cut at a rune's start.
func TestErrorText(t *testing.T) {
	long := strings.Repeat("ж", maxErrorText)
	got := errorText("\xff" + long)
	if !strings.HasPrefix(got, "�") || len(got) > maxErrorText+len("…") || !strings.HasSuffix(got, "…") {
		t.Fatalf("%q", got)
	}
	for _, r := range strings.TrimSuffix(got, "…") {
		if r == '�' && got[0] != 0xef {
			t.Fatalf("cut inside a rune: %q", got)
		}
	}
	if listName("srs:https://lists.example.com/a/../b.srs?token=fake-token") != "lists.example.com/b.srs" {
		t.Fatal(listName("srs:https://lists.example.com/a/../b.srs?token=fake-token"))
	}
	// a remote list's too, its user and password, query and fragment left out
	if got := listName("rule-set:https://user:secret@lists.example.com/b.srs?token=fake-token#part"); got != "lists.example.com/b.srs" {
		t.Fatal(got)
	}
	// of the path, the file alone: a token may be a segment of it
	if got := listName("srs:https://lists.example.com/sub/fake-token/b.srs"); got != "lists.example.com/…/b.srs" {
		t.Fatal(got)
	}
	if got := listName("srs:https://lists.example.com/"); got != "lists.example.com/" {
		t.Fatal(got)
	}
}
