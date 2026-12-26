package nikoservice

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"libcore/nikoconf"
	"libcore/nikopb"
	"libcore/nikoray"
	"libcore/nikorules"
	"libcore/nikorules/raysource"
	"libcore/nikostore"
	"libcore/raysub"
	"libcore/ruleset"

	"github.com/sagernet/sing-box/log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The rules a node's subscription enforces (raycontrol's rules-v1, docs/design/desktop-1710.md part I), as the app's
// RayRules.kt has them: each user's store of the signed lists (libcore/nikorules) in noderules/ beside store.json,
// brought in step with a node's rules field after each update of its subscription, from the node by the
// subscription's own request; checked against GitHub through that user's own running core alone; the plan of the
// connected profile's node written above the user's rules by Connect (nikoconf's Enforce), and the core started
// again where the plan changes under it. On a computer a rule matches by its set's names and subnets: no program is
// given to the store (rules-v1 §7.4), so there is no SetPackages here.
//
// What a config names stays on the disk while the daemon may start that config: the core's files are held for a slot
// (nikorules.Store.Hold), and let go only once a later Connect has succeeded, not when the core stops, since the
// daemon starts the config it keeps again by itself (boxdd's restore and reload), with no build and no word to this
// service. Two slots take turns, so a Connect that fails leaves the files of the config that runs, or that the daemon
// keeps, where they are.

const (
	// nodeRulesDir is the lists' store, in the user's store directory
	nodeRulesDir = "noderules"
	// nodeRulesNewsFile is each node's last news (NodeRules.news), kept for a window opened later
	nodeRulesNewsFile = "noderules-news.json"
	// rulesSyncTime bounds a node's sync, rulesCheckTime a check against GitHub (the app's)
	rulesSyncTime  = 10 * time.Minute
	rulesCheckTime = 5 * time.Minute
	// rulesCheckDelay is how long after a connection the first check may ask (the proxy settles first), and
	// rulesCheckEvery how often after it the store is asked whether one is due: the store decides (a week, a day)
	rulesCheckDelay = 20 * time.Second
	rulesCheckEvery = time.Hour
	// rulesRetry is the wait before the core is started once more, after it refused to start with the new rules; ten times
	// that before the next one, then twice as long each time, up to ten minutes (keepStarting)
	rulesRetry = 3 * time.Second
)

// The slots the store holds a config's files for.
var nodeRulesSlots = [2]string{"daemon-a", "daemon-b"}

// nodeRules are a user's enforced rules: the lists' store, what runs on it, and who the daemon may start the core
// again for.
type nodeRules struct {
	// syncing: one sync or forgetting at a time
	syncing sync.Mutex

	mu       sync.Mutex
	store    *nikorules.Store
	news     map[string]keptNews
	checking bool
	// checkAt: no timed check before it
	checkAt time.Time
	// looked: the nodes stored with rules the lists' store does not have were looked for since the daemon started
	looked bool
	// caller is the user's last call that starts or watches the core, without its end: the daemon verified who it
	// is by its transport, which is what a start needs (boxdd.Host.StartService); nil: none since the daemon
	// started
	caller context.Context

	// lanWaits: the last look for the LANs' changes left the core with those before (mu)
	lanWaits bool
	// lan are the starts the daemon made by itself for the LANs' changes (lan.go, under connecting)
	lan lanTries
	// back is what the running core was last started again for and did not start with (startAgain, under connecting)
	back wentBack

	// held is what the last connect that succeeded wrote into the config, for keepConnection (under connecting)
	held heldRules
}

// wentBack is a start the daemon made by itself that ended with the config that ran before: of what the new one was to
// be, how many times by now, and when the next one may be at the soonest. Each costs the connection some seconds.
type wentBack struct {
	of   string
	n    int
	next time.Time
}

const (
	backTryAgain  = time.Hour
	backTryAtMost = 24 * time.Hour
)

// builtOf is what a core started now for the running profile would be built of, as far as the daemon starts one again
// for it: the rules, the LANs and the settings; "" where that cannot be told.
func (s *server) builtOf(u *user) string {
	c := s.runningOf(u)
	if c == nil {
		return ""
	}
	settings, err := u.store.Settings()
	if err != nil {
		return ""
	}
	_, rules, _ := s.rulesNow(u)
	lan, _ := s.lanDiffers(u)
	data, err := json.Marshal([]any{c.Profile, rules, lan, settings})
	if err != nil {
		return ""
	}
	return string(data)
}

// backAlready: a core of the same did not start, and it is not yet time to try again. Under connecting.
func (s *server) backAlready(u *user) bool {
	back := &u.rules.back
	return back.of != "" && s.clock().Before(back.next) && back.of == s.builtOf(u)
}

// heldRules are the enforced rules a config was built with: whose, in what slot their files are held, and what they
// do (heldText).
type heldRules struct {
	node, slot, text string
	// waiting: a rule of them has no set on this computer yet
	waiting bool
	// links is the credential of the node's row the config was built with (linksSum); "" for no node's profile
	links string
	// auto: the config has the whole group, the core choosing (Group.AutoSelect); links is then of all the node's rows
	auto bool
	// lan is what the config took of the nodes' LANs (lan.go)
	lan string
	// lanTags are the mesh nodes they run on in the config (nikoconf.Result.LANTags)
	lanTags map[string]string
	// honest: with honest connect on, why it does not hold in the config, "" where it does; nil where it is off
	honest *string
	// proxy is the system proxy it was started with, nil for none (nikoconf.Result.SystemProxy)
	proxy *nikoconf.SystemProxy
}

// keptNews is one node's news on the disk.
type keptNews struct {
	ID    int64                `json:"id"`
	At    int64                `json:"at"`
	Rules []nikorules.PlanRule `json:"rules"`
}

func (s *server) ruleNote(u *user, level log.Level, line string) {
	s.sayOf(u, level, "node rules: "+errorText(line))
}

// sayOf writes a line about the user's nodes: into the core's log too where the user is the daemon's owner, who reads
// that log; another user's nodes are not the owner's to read of.
func (s *server) sayOf(u *user, level log.Level, line string) {
	say := s.logAlone
	if s.owns(u) {
		say = s.slip.say
	}
	if say != nil {
		say(level, line)
	}
}

// remember keeps the user's verified call for a start of the daemon's own (applyRules).
func (r *nodeRules) remember(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.caller = context.WithoutCancel(ctx)
}

// rulesStore is the user's store of the lists, opened if it is not yet.
func (s *server) rulesStore(u *user) (*nikorules.Store, error) {
	r := &u.rules
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.store != nil {
		return r.store, nil
	}
	trust, err := nikorules.BuildTrust()
	if err != nil {
		return nil, err
	}
	store, err := nikorules.OpenCore(filepath.Join(u.store.Dir(), nodeRulesDir), trust, nikorules.SystemClock(""),
		nikorules.Core{Check: ruleset.CheckEnforced, Build: ruleset.WriteEnforced})
	if err != nil {
		return nil, err
	}
	r.store = store
	return store, nil
}

// hasRules: the user has a store of the lists, or a node with rules: without either none is made.
func (u *user) hasRules() bool {
	if _, err := os.Stat(filepath.Join(u.store.Dir(), nodeRulesDir)); err == nil {
		return true
	}
	return slices.ContainsFunc(u.store.Nodes(), func(n nikostore.StoredNode) bool { return n.Node.Rules != "" })
}

// syncRulesSoon brings the lists in step with a node's rules field as its last subscription left it, in the
// background: a download of the lists never holds the subscription, whose update stands without them.
func (s *server) syncRulesSoon(u *user, id string) {
	if !u.hasRules() {
		return
	}
	s.background.Go(func() {
		s.syncRules(u, id)
		s.applyRules(u)
	})
}

func (s *server) syncRules(u *user, id string) {
	u.rules.syncing.Lock()
	defer u.rules.syncing.Unlock()
	store, err := s.rulesStore(u)
	if err != nil {
		s.ruleNote(u, log.LevelWarn, "the lists' store: "+err.Error())
		return
	}
	defer u.feed.publish(&nikopb.Change{Kind: nikopb.Change_NODE_RULES})
	ctx, cancel := context.WithTimeout(s.users.context(), rulesSyncTime)
	defer cancel()
	// the node as stored now: one removed meanwhile is forgotten
	node, err := u.store.Node(id)
	if err != nil {
		s.retainRules(ctx, u, store)
		return
	}
	var field *nikorules.Field
	if node.Rules != "" {
		// a field of another v, not an object or too large is skipped whole (rules-v1 §5), and the node's earlier rules
		// stop with it, as the app's RulesSync
		var warnings []nikorules.Warning
		if field, warnings = nikorules.ParseField([]byte(node.Rules)); field == nil && len(warnings) > 0 {
			s.ruleNote(u, log.LevelWarn, "the node's rules field is skipped: "+warnings[0].Code+" "+warnings[0].Detail)
		}
	}
	var relays []nikorules.RelayInfo
	for i := range node.Relays {
		relays = append(relays, nikorules.RelayInfo{ID: node.Relays[i].ID, Country: node.Relays[i].Country()})
	}
	var sources []nikorules.Source
	if field != nil {
		request, _, err := s.nodeRequest(u, node)
		if err != nil {
			// the field is kept, its sets wait: those there already act
			s.ruleNote(u, log.LevelWarn, "the lists are not fetched: "+status.Convert(err).Message())
		} else {
			// the node directly, then through each relay while it does not answer: the subscription's ways
			through, err := relayRequests(node, request)
			if err != nil {
				s.ruleNote(u, log.LevelWarn, "the node's relays: "+err.Error())
			}
			sources = append(sources, raysource.New(append([]raysub.Request{request}, through...), s.fetchRules))
		}
	}
	before := store.Status().Nodes[id].Rules
	after := store.Sync(ctx, id, field, relays, sources)
	s.noteAlarms(u, after)
	s.keepNews(u, id, newRules(before, after.Nodes[id].Rules))
	// a node removed while this sync ran is forgotten again
	s.retainRules(ctx, u, store)
}

// forgetRulesSoon forgets a removed node's rules, its own sets and the sets only it needed.
func (s *server) forgetRulesSoon(u *user) {
	if !u.hasRules() {
		return
	}
	s.background.Go(func() {
		u.rules.syncing.Lock()
		defer u.rules.syncing.Unlock()
		store, err := s.rulesStore(u)
		if err != nil {
			s.ruleNote(u, log.LevelWarn, "the lists' store: "+err.Error())
			return
		}
		s.retainRules(s.users.context(), u, store)
		u.feed.publish(&nikopb.Change{Kind: nikopb.Change_NODE_RULES})
	})
}

// retainRules keeps in the lists' store the nodes this user has, an unreadable one too, and no other.
func (s *server) retainRules(ctx context.Context, u *user, store *nikorules.Store) {
	var keep []string
	for _, kept := range u.store.Nodes() {
		keep = append(keep, kept.Node.ID())
	}
	store.Retain(ctx, keep)
	r := &u.rules
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loadNews(u)
	dropped := false
	for id := range r.news {
		if !slices.Contains(keep, id) {
			delete(r.news, id)
			dropped = true
		}
	}
	if dropped {
		if err := r.writeNews(u); err != nil {
			s.ruleNote(u, log.LevelWarn, "the news: "+err.Error())
		}
	}
}

func (s *server) noteAlarms(u *user, lists nikorules.Status) {
	for _, a := range lists.Alarms {
		s.ruleNote(u, log.LevelWarn, "alarm "+a.Code+" "+a.Node+" "+a.Detail)
	}
}

// said is a rule as the news compares it: what the subscription says of it, not its state on this computer
// (RayRules.said).
func said(r nikorules.PlanRule) string {
	return strings.Join([]string{r.Set, r.Action, r.Relay, r.Fallback, strconv.FormatBool(r.Adaptive)}, "\x00")
}

// acts: the rule does something: a dropped one, one whose set is not found and one of an unknown action are not in
// force, and the node's card says so.
func acts(r nikorules.PlanRule) bool {
	switch r.State {
	case nikorules.StateDropped, nikorules.StateNotFound:
		return false
	}
	switch r.Action {
	case nikorules.ActionBlock, nikorules.ActionNode, nikorules.ActionDirect, nikorules.ActionRelay:
		return true
	}
	return false
}

// newRules are the rules of after that are new or changed (RayRules.notifyNew), the direct ones first: they show the
// set's services the user's own address. The order is the rules' too, since the first that matches acts: of the rules
// both have, those from the first whose place among them moved are changed.
func newRules(before, after []nikorules.PlanRule) []nikorules.PlanRule {
	known := map[string]bool{}
	for _, r := range before {
		known[said(r)] = true
	}
	var kept []string
	for _, r := range after {
		if known[said(r)] {
			kept = append(kept, said(r))
		}
	}
	var keptBefore []string
	for _, r := range before {
		if slices.Contains(kept, said(r)) {
			keptBefore = append(keptBefore, said(r))
		}
	}
	moved := map[string]bool{}
	for i := range kept {
		if i >= len(keptBefore) || kept[i] != keptBefore[i] {
			for _, k := range kept[i:] {
				moved[k] = true
			}
			break
		}
	}
	var direct, others []nikorules.PlanRule
	for _, r := range after {
		if known[said(r)] && !moved[said(r)] || !acts(r) {
			continue
		}
		if r.Action == nikorules.ActionDirect {
			direct = append(direct, r)
		} else {
			others = append(others, r)
		}
	}
	return append(direct, others...)
}

// loadNews reads the news kept, once; under mu.
func (r *nodeRules) loadNews(u *user) {
	if r.news != nil {
		return
	}
	r.news = map[string]keptNews{}
	if data, err := os.ReadFile(filepath.Join(u.store.Dir(), nodeRulesNewsFile)); err == nil {
		if json.Unmarshal(data, &r.news) != nil || r.news == nil {
			r.news = map[string]keptNews{}
		}
	}
}

// writeNews keeps the news; under mu.
func (r *nodeRules) writeNews(u *user) error {
	data, err := json.Marshal(r.news)
	if err != nil {
		return err
	}
	return replaceFile(filepath.Join(u.store.Dir(), nodeRulesNewsFile), data)
}

// keepNews makes rules the node's news, of a number above every one before; none: the news stays.
func (s *server) keepNews(u *user, node string, rules []nikorules.PlanRule) {
	if len(rules) == 0 {
		return
	}
	r := &u.rules
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loadNews(u)
	now := time.Now()
	id := now.UnixMilli()
	for _, n := range r.news {
		id = max(id, n.ID+1)
	}
	r.news[node] = keptNews{ID: id, At: now.Unix(), Rules: rules}
	if err := r.writeNews(u); err != nil {
		s.ruleNote(u, log.LevelWarn, "the news: "+err.Error())
	}
}

// replaceFile writes a file of the user's directory whole or not at all.
func replaceFile(path string, data []byte) error {
	temporary := path + ".tmp"
	err := os.WriteFile(temporary, data, 0o600)
	if err == nil {
		err = os.Rename(temporary, path)
	}
	if err != nil {
		_ = os.Remove(temporary)
	}
	return err
}

// heldText is a plan of node's as the build reads it: what a config with it differs by. A rule that does nothing now is
// not in it; one that leads to a relay's entry has what the config takes of the entry, as a hash.
func heldText(p nikorules.Plan, node *nikoray.Node, nodes []nikoray.Node) string {
	var lines []string
	for _, r := range p.Rules {
		if r.Do == nikorules.DoNone || r.Do == "" {
			continue
		}
		fields := []string{r.Do, r.Tag, r.Path, strconv.Itoa(r.Kinds)}
		if r.Action == nikorules.ActionRelay && r.State == nikorules.StateOK && node != nil {
			if relay := node.OpenEntry(r.Relay, nodes); relay != nil {
				fields = append(fields, relay.Entry().Mark(relay, time.Now().Unix()+node.ClockSkew), strconv.FormatBool(r.Adaptive))
			}
		}
		lines = append(lines, strings.Join(fields, "\t"))
	}
	return strings.Join(lines, "\n")
}

// holdRules is the plan of the node whose profile a config is about to be built for, as the build reads it, its
// files held for the slot the kept config's are not in; nil for a profile of no node, or a plan with nothing to do.
// A plan that cannot be read is an error, a status: no config is built without the rules it should have had, and what
// runs stays. The caller releases the slot where the config did not start (dropHeld).
func (s *server) holdRules(u *user, profile, group int64, nodes []nikoray.Node) (*nikoconf.EnforcePlan, heldRules, error) {
	held := heldRules{slot: nodeRulesSlots[0]}
	if last := lastConnection(u.store.Dir()); last != nil && last.Slot == held.slot {
		held.slot = nodeRulesSlots[1]
	}
	// by the row first: one an older version let out of its node's group has the node's rules still
	i := slices.IndexFunc(nodes, func(n nikoray.Node) bool {
		return slices.Contains(slices.Collect(maps.Values(n.ProfileIDs)), profile)
	})
	if i < 0 {
		i = slices.IndexFunc(nodes, func(n nikoray.Node) bool { return n.GroupID == group })
	}
	if i < 0 || !u.hasRules() {
		return nil, held, nil
	}
	held.node = nodes[i].ID()
	store, err := s.rulesStore(u)
	var plan nikorules.Plan
	if err == nil {
		plan, err = store.Hold(held.slot, held.node)
	}
	if err != nil {
		return nil, held, status.Error(codes.Internal, errorText("the rules of the profile's node cannot be read: "+err.Error()))
	}
	held.text = heldText(plan, &nodes[i], nodes)
	enforce := &nikoconf.EnforcePlan{Manifest: plan.Manifest}
	for _, r := range plan.Rules {
		held.waiting = held.waiting || r.State == nikorules.StateWaiting
		enforce.Rules = append(enforce.Rules, nikoconf.EnforceRule{Do: r.Do, Tag: r.Tag, Path: r.Path, Kinds: r.Kinds,
			Action: r.Action, Relay: r.Relay, Adaptive: r.Adaptive, State: r.State, Inside: r.Inside})
	}
	if len(enforce.Rules) == 0 {
		return nil, held, nil
	}
	return enforce, held, nil
}

// dropHeld lets go the files held for slot.
func (s *server) dropHeld(u *user, slot string) {
	if slot == "" || !u.hasRules() {
		return
	}
	store, err := s.rulesStore(u)
	if err == nil {
		err = store.Release(slot)
	}
	if err != nil {
		s.ruleNote(u, log.LevelWarn, "the files of a former config: "+err.Error())
	}
}

// rulesConnected: a core of the user's has started with these rules. Its first check waits until its proxy has
// settled, and a set that is not here yet is asked for again: the node may not have answered, or not been asked at
// all while another user's core ran (others.go).
func (s *server) rulesConnected(u *user, held heldRules) {
	u.rules.mu.Lock()
	u.rules.checkAt = time.Now().Add(rulesCheckDelay)
	u.rules.mu.Unlock()
	if held.waiting {
		s.syncRulesSoon(u, held.node)
	}
}

// runningOf is the user's connected profile's record; nil where no core runs, or another's, or one no Connect made.
func (s *server) runningOf(u *user) *connection {
	if !s.owns(u) {
		return nil
	}
	c := connectionIn(u.store.Dir())
	// the core is asked last: most looks end at the record
	if c == nil || !s.connected() || !s.started() {
		return nil
	}
	return c
}

// rulesDiffer: the running core was built with other rules than its node's plan is now.
func (s *server) rulesDiffer(u *user) (node string, differ bool) {
	node, _, differ = s.rulesNow(u)
	return node, differ
}

// rulesNow is rulesDiffer with the rules a new core would take.
func (s *server) rulesNow(u *user) (node, now string, differ bool) {
	c := s.runningOf(u)
	if c == nil {
		return "", "", false
	}
	node = c.Node
	if node == "" {
		// a record of a daemon before 1.71.0, or a profile of no node
		p, err := u.store.Profile(c.Profile)
		if err != nil {
			return "", "", false
		}
		node = nodeOfGroup(u, p.Group)
	}
	if node == "" || !u.hasRules() {
		return node, "", false
	}
	n, err := u.store.Node(node)
	if err != nil {
		// removed: its profile is no more, and no start can build it
		return node, "", false
	}
	nodes := nodesOf(u)
	store, err := s.rulesStore(u)
	if err != nil {
		return node, "", false
	}
	now = heldText(store.Plan(node), n, nodes)
	return node, now, now != c.Rules
}

// applyRules starts the user's running core again where its node's rules are not those it was built with: the same
// profile in the same mode, by the same Connect. The daemon takes a start from a caller it verified alone, so it is
// the user's last one (nodeRules.caller); with none since the daemon started, the rules wait for the window (Watch) or
// for the next Connect (NodeRules.restart_needed says so). A stop of the user's wins: the start is made only while the core
// it replaces still runs.
func (s *server) applyRules(u *user) {
	if _, differ := s.rulesDiffer(u); !differ {
		return
	}
	u.rules.mu.Lock()
	caller := u.rules.caller
	u.rules.mu.Unlock()
	if caller == nil {
		s.ruleNote(u, log.LevelInfo, "the running core's rules changed: in force once Niko's window opens or it is connected again")
		return
	}
	connecting.Lock()
	defer connecting.Unlock()
	c := s.connectionOf(caller)
	if _, differ := s.rulesDiffer(u); c == nil || !differ || s.backAlready(u) {
		return
	}
	core, release, err := s.ruleSetCore(u)
	if err != nil {
		return
	}
	release()
	s.ruleNote(u, log.LevelInfo, "the running core's rules changed: it is started again")
	s.startAgain(u, caller, core, s.requestAgain(u, c), func(level log.Level, line string) { s.ruleNote(u, level, line) }, nil)
	u.feed.publish(&nikopb.Change{Kind: nikopb.Change_NODE_RULES})
}

// startAgain starts the user's running core anew (applyRules, the watchdog's startWithStored), under connecting: request
// by the same Connect for caller, only while core, the one it replaces, still runs; where the start fails and leaves
// nothing running, once more soon, and then in the background (keepStarting): the user asked for none of it. then, where
// given, is called once it runs, whichever try it was, under connecting. Whether it runs. Where the config that ran
// before runs again instead, that is remembered (wentBack).
func (s *server) startAgain(u *user, caller, core context.Context, request *nikopb.ConnectRequest,
	note func(log.Level, string), then func()) bool {
	if then == nil {
		then = func() {}
	}
	kept, of := s.keptFor(u, caller, request), s.builtOf(u)
	life := s.lifecycleNow()
	// core.Err: a stop before life was made. Looked at under the daemon's lock too: a stop there is over
	err, stopped := s.startOwn(caller, startTime, u, request, life, func() bool { return core.Err() == nil })
	if err == nil {
		then()
		return true
	}
	note(log.LevelWarn, "the core started again: "+status.Convert(err).Message())
	// refused before the core was touched, or stopped by the user: as it is
	if stopped || s.connected() {
		return false
	}
	// the core stopped for a start that failed: once more, unless the user stops it meanwhile
	select {
	case <-time.After(s.rulesRetry):
	case <-s.users.context().Done():
		return false
	}
	if err, stopped = s.startOwn(caller, restoreTime, u, request, life, nil); err == nil {
		then()
		return true
	}
	if !stopped && kept != nil && !s.connected() {
		// a setting it does not start with, which the running connection was going on without: so it does still
		ctx, cancel := context.WithTimeout(caller, restoreTime)
		defer cancel()
		keptErr := s.startKept(ctx, u, kept, func() error {
			if !life.untouched() {
				return errStoppedMeanwhile
			}
			life.own()
			return nil
		})
		if keptErr == nil {
			back := &u.rules.back
			if back.of != of {
				*back = wentBack{of: of}
			}
			back.next = s.clock().Add(min(backTryAgain<<min(back.n, 5), backTryAtMost))
			back.n++
			note(log.LevelWarn, "the core runs again with the settings and the rules it ran with before: "+status.Convert(err).Message())
			return false
		}
	}
	if !stopped {
		note(log.LevelError, "the core did not start again, nothing is connected: "+status.Convert(err).Message())
		if !s.connected() {
			s.keepStarting(u, caller, request, life, note, then)
		}
	}
	return false
}

// keptFor is the config that runs, for startAgain to go back to: only where it is of the same profile in the same mode
// and with the node's present credential, without which it would run and connect nothing.
func (s *server) keptFor(u *user, caller context.Context, request *nikopb.ConnectRequest) *nikoconf.Result {
	c := s.connectionOf(caller)
	if c == nil || !c.Proxied || c.Profile != request.ProfileId || c.request().GetMode() != connectedMode(u, request) {
		return nil
	}
	if node, key := c.rowNow(u.store); node != nil && c.Links != c.linksNow(node, key) {
		return nil
	}
	kept, err := keptStart(u, c)
	if err != nil {
		return nil
	}
	return kept
}

// startOwn is a start the daemon makes by itself, by the user's Connect: only where the user neither stopped nor started
// the core since life, and where runs (nil: not asked) says so, both under the daemon's lifecycle lock. stopped: one of
// them did not; not told by the error's code, which a start that failed for another reason may have too.
func (s *server) startOwn(caller context.Context, limit time.Duration, u *user, request *nikopb.ConnectRequest,
	life *lifecycle, runs func() bool) (err error, stopped bool) {
	ctx, cancel := context.WithTimeout(caller, limit)
	defer cancel()
	_, err = s.connect(ctx, request, func() error {
		if stopped = !life.untouched() || runs != nil && !runs(); stopped {
			return errStoppedMeanwhile
		}
		life.own()
		return nil
	})
	if err == nil {
		s.keepConnection(u, request)
	}
	return err, stopped
}

// keepStarting starts the core that startAgain stopped and could not start again, ever more rarely, until one runs: a
// port or a TUN taken for a while must not leave the user without the connection for good. It ends when the user stopped
// the core or asked for another (life, Connect), when the daemon has another owner, and when the profile is gone. Called
// under connecting.
func (s *server) keepStarting(u *user, caller context.Context, request *nikopb.ConnectRequest, life *lifecycle,
	note func(log.Level, string), then func()) {
	connects := s.connects
	// one more try; whether another is due
	try := func() bool {
		connecting.Lock()
		defer connecting.Unlock()
		if s.users.context().Err() != nil || s.connected() || !s.owns(u) || s.connects != connects || !life.untouched() {
			return false
		}
		err, stopped := s.startOwn(caller, startTime, u, request, life, nil)
		if err == nil {
			note(log.LevelInfo, "the core runs again")
			then()
			return false
		}
		if stopped || status.Code(err) == codes.NotFound {
			return false
		}
		note(log.LevelWarn, "the core still does not start: "+status.Convert(err).Message())
		return !s.connected()
	}
	s.background.Go(func() {
		for wait := 10 * s.rulesRetry; ; wait = min(2*wait, 200*s.rulesRetry) {
			select {
			case <-time.After(wait):
			case <-s.users.context().Done():
				return
			}
			if !try() {
				return
			}
		}
	})
}

// autoNodeRules is the timed part, a look a minute: the check of the core's owner's lists, and, once since the daemon
// started, the nodes whose rules the lists' store has not (kept by a daemon before 1.71.0, or a sync cut short).
func (s *server) autoNodeRules(now time.Time) {
	for _, u := range s.users.opened() {
		if !u.hasRules() {
			continue
		}
		u.rules.mu.Lock()
		look := !u.rules.looked
		u.rules.looked = true
		check := !now.Before(u.rules.checkAt)
		u.rules.mu.Unlock()
		if look {
			s.syncMissedRules(u)
		}
		if check && s.ruleSetsWait(u) == nil {
			_ = s.checkRulesSoon(u, false)
		}
	}
}

func (s *server) syncMissedRules(u *user) {
	store, err := s.rulesStore(u)
	if err != nil {
		s.ruleNote(u, log.LevelWarn, "the lists' store: "+err.Error())
		return
	}
	known := store.Status().Nodes
	for _, kept := range u.store.Nodes() {
		if _, ok := known[kept.Node.ID()]; !ok && kept.Node.Rules != "" && !kept.Unreadable {
			s.syncRulesSoon(u, kept.Node.ID())
		}
	}
}

// errRulesChecking: a check of the user's lists runs
var errRulesChecking = errors.New("a check of the lists runs already")

// checkRulesSoon checks the user's lists against GitHub in the background (nikorules.Store.Check), when it is due or
// at once with force: every connection through that user's own running core, as the rule-sets' (coreTransport), never
// around it and never through another's. The core's end stops the check, and that counts as no try.
func (s *server) checkRulesSoon(u *user, force bool) error {
	core, release, err := s.ruleSetCore(u)
	if err != nil {
		return err
	}
	release()
	store, err := s.rulesStore(u)
	if err != nil {
		return err
	}
	r := &u.rules
	r.mu.Lock()
	if r.checking {
		r.mu.Unlock()
		return errRulesChecking
	}
	r.checking = true
	r.checkAt = time.Now().Add(rulesCheckEvery)
	r.mu.Unlock()
	if force {
		u.feed.publish(&nikopb.Change{Kind: nikopb.Change_NODE_RULES})
	}
	s.background.Go(func() {
		defer func() {
			r.mu.Lock()
			r.checking = false
			r.mu.Unlock()
			u.feed.publish(&nikopb.Change{Kind: nikopb.Change_NODE_RULES})
			s.applyRules(u)
		}()
		stoppable, stop := context.WithCancelCause(context.Background())
		defer stop(nil)
		stopped := func() { stop(nikorules.ErrCheckStopped) }
		defer context.AfterFunc(core, stopped)()
		defer context.AfterFunc(s.users.context(), stopped)()
		ctx, cancel := context.WithTimeout(stoppable, rulesCheckTime)
		defer cancel()
		dial := s.coreDial
		if dial == nil {
			dial = dialThroughCore
		}
		github := nikorules.NewGitHub(func(ctx context.Context, network, address string) (net.Conn, error) {
			now, release, err := s.ruleSetCore(u)
			if err != nil {
				return nil, err
			}
			defer release()
			if now != core {
				// another start's: the check ends with the core it began with
				return nil, errCoreStopped
			}
			return dial(ctx, now, network, address)
		})
		defer github.CloseIdleConnections()
		s.noteAlarms(u, store.Check(ctx, github, force))
	})
	return nil
}

func (s *server) CheckNodeRules(ctx context.Context, _ *nikopb.Empty) (*nikopb.Empty, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	switch err = s.checkRulesSoon(u, true); {
	case errors.Is(err, errRuleSetsNoCore):
		return nil, status.Error(codes.FailedPrecondition, "the lists are checked through the connection: connect first")
	case errors.Is(err, errRuleSetsOthersCore):
		return nil, status.Error(codes.FailedPrecondition,
			"the service's VPN is another user's: your lists are checked once you connect")
	case errors.Is(err, errRulesChecking):
		return nil, status.Error(codes.Aborted, err.Error())
	case err != nil:
		return nil, status.Error(codes.Internal, errorText("the lists' store: "+err.Error()))
	}
	return &nikopb.Empty{}, nil
}

func (s *server) GetNodeRules(ctx context.Context, request *nikopb.NodeId) (*nikopb.NodeRules, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	node, err := u.store.Node(request.Id)
	if err != nil {
		return nil, storeError(err)
	}
	nodes := nodesOf(u)
	out := &nikopb.NodeRules{NodeId: request.Id, Lists: &nikopb.RuleLists{Freshness: nikorules.FreshnessUnconfirmed,
		Waiting: s.ruleSetsWait(u) != nil}}
	if !u.hasRules() {
		return out, nil
	}
	store, err := s.rulesStore(u)
	if err != nil {
		return nil, status.Error(codes.Internal, errorText("the lists' store: "+err.Error()))
	}
	now := store.Status()
	out.Preset = now.Nodes[request.Id].Preset
	out.Rules = rulesProto(now.Nodes[request.Id].Rules, node, nodes)
	lists := out.Lists
	lists.Version, lists.Issued, lists.Source = now.Manifest.Version, now.Manifest.Issued, now.Manifest.Source
	lists.Freshness, lists.Signed, lists.Expires = now.Freshness.State, now.Freshness.Signed, now.Freshness.Expires
	lists.Reference = now.Freshness.Reference
	lists.LastOk, lists.LastTry, lists.Failures = now.Check.LastOK, now.Check.LastTry, int32(now.Check.Failures)
	for _, a := range now.Alarms {
		lists.Alarms = append(lists.Alarms, &nikopb.RuleAlarm{Code: a.Code, NodeId: a.Node, Detail: errorText(a.Detail)})
	}
	if node, differ := s.rulesDiffer(u); differ && node == request.Id {
		out.RestartNeeded = true
	}
	r := &u.rules
	r.mu.Lock()
	defer r.mu.Unlock()
	lists.Checking = r.checking
	r.loadNews(u)
	if n, ok := r.news[request.Id]; ok {
		out.News = &nikopb.NodeRulesNews{Id: n.ID, At: n.At, Rules: rulesProto(n.Rules, node, nodes),
			Direct: slices.ContainsFunc(n.Rules, func(r nikorules.PlanRule) bool { return r.Action == nikorules.ActionDirect })}
	}
	return out, nil
}

// nodesOf are the user's nodes as the config's build has them (connectInput): not one sealed on another machine.
func nodesOf(u *user) []nikoray.Node {
	var nodes []nikoray.Node
	for _, kept := range u.store.Nodes() {
		if !kept.Unreadable {
			nodes = append(nodes, *kept.Node)
		}
	}
	return nodes
}

func rulesProto(rules []nikorules.PlanRule, node *nikoray.Node, nodes []nikoray.Node) []*nikopb.NodeRule {
	var out []*nikopb.NodeRule
	for _, r := range rules {
		p := &nikopb.NodeRule{Set: r.Set, Action: r.Action, Relay: r.Relay, Fallback: r.Fallback, Adaptive: r.Adaptive,
			State: r.State, Reason: r.Reason, Does: r.Do, Kinds: int32(r.Kinds), SetKind: r.SetKind, SetCountry: r.SetCountry,
			SetNames: r.SetNames}
		if r.Action == nikorules.ActionRelay {
			p.RelayWay, p.RelayCountry = node.RelayWay(r.Relay, nodes), node.Relay(r.Relay).Country()
		}
		if r.Own != nil {
			p.Own = &nikopb.OwnSet{Names: int64(r.Own.Names), Subnets: int64(r.Own.Subnets), Ipv4: r.Own.IPv4,
				Ipv6_64: r.Own.IPv6}
		}
		out = append(out, p)
	}
	return out
}
