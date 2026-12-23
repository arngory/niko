package nikorules

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeSource serves files by path, and counts what was asked of it.
type fakeSource struct {
	files map[string][]byte
	asked []string
	// fails is the error of a path, in place of its file
	fails map[string]error
}

func (f *fakeSource) Get(ctx context.Context, path string, max int64, out string) (time.Time, error) {
	f.asked = append(f.asked, path)
	if err := f.fails[path]; err != nil {
		return time.Time{}, err
	}
	b, ok := f.files[path]
	if !ok {
		return time.Time{}, fmt.Errorf("%w: 404", ErrNotHeld)
	}
	if int64(len(b)) > max {
		return time.Time{}, ErrTooLarge
	}
	return time.Time{}, os.WriteFile(out, b, 0o600)
}

// nodeServes is a node's port serving a release as rayd does: the manifest and its signature under /rules/v1/, each
// rule-set by its SHA-256. It answers the field for the given enforce rules.
func nodeServes(t *testing.T, l *testLists, r testRelease, enforce ...EnforceRule) (*fakeSource, *Field) {
	t.Helper()
	src := &fakeSource{files: map[string][]byte{}}
	f := &Field{V: 1, Enforce: enforce}
	path := "/rules/v1/manifest-" + r.m.SHA256 + ".json"
	src.files[path] = r.raw
	src.files[ManifestSignatureNames(l.trust, path)[0]] = []byte(r.sigs[0])
	f.Manifest = &FieldManifest{Version: r.m.Version, SHA256: r.m.SHA256, Path: path}
	for _, file := range r.m.Files {
		if file.Form != FormSRS {
			continue
		}
		body, err := os.ReadFile(r.files[file.Name])
		if err != nil {
			t.Fatal(err)
		}
		p := "/rules/v1/" + file.SHA256 + ".srs"
		src.files[p] = body
		f.Sets = append(f.Sets, FieldSet{Tag: file.Tag, SHA256: file.SHA256, Size: file.Size, Path: p})
	}
	return src, f
}

func planStates(p Plan) []string {
	var out []string
	for _, r := range p.Rules {
		out = append(out, r.Set+":"+r.State+":"+r.Do)
	}
	return out
}

func TestSyncInstallsAndPlans(t *testing.T) {
	l := newTestLists(t, 1)
	r := l.release(3, srsFile("ru-blocked.srs", "suffix:blocked.example"), srsFile("ads.srs", "suffix:ads.example"))
	s := openStore(t, t.TempDir(), l.trust, testClock())
	src, f := nodeServes(t, l, r, EnforceRule{Set: "ru-blocked", Action: ActionNode})
	s.sync(context.Background(), "n1", f, nil, []Source{src})

	if m, _, _, _ := s.inUse(); m == nil || m.Version != 3 {
		t.Fatalf("manifest in use: %+v", m)
	}
	// only the set a rule names is fetched
	if slices.Contains(src.asked, "/rules/v1/"+mustFind(t, r.m, "ads", FormSRS).SHA256+".srs") {
		t.Errorf("fetched a set no rule names: %v", src.asked)
	}
	p := s.plan("n1", nil)
	if got := planStates(p); !slices.Equal(got, []string{"ru-blocked:ok:proxy"}) {
		t.Fatalf("plan %v", got)
	}
	if p.Node != "n1" || p.Rules[0].Path == "" {
		t.Errorf("plan %+v", p)
	}
	// the same field again fetches nothing more than the manifest's hash says is there
	src.asked = nil
	s.sync(context.Background(), "n1", f, nil, []Source{src})
	if len(src.asked) != 0 {
		t.Errorf("asked again: %v", src.asked)
	}
	// another node, no field: nothing for it; the field gone, the node's plan is empty
	if p := s.plan("n2", nil); len(p.Rules) != 0 {
		t.Errorf("n2: %+v", p)
	}
	s.sync(context.Background(), "n1", nil, nil, []Source{src})
	if p := s.plan("n1", nil); len(p.Rules) != 0 {
		t.Errorf("after the field went: %+v", p)
	}
}

func mustFind(t *testing.T, m *Manifest, tag, form string) File {
	t.Helper()
	f, ok := m.Find(tag, form)
	if !ok {
		t.Fatalf("%s.%s not in the manifest", tag, form)
	}
	return f
}

func TestSyncRefusesAForgedSet(t *testing.T) {
	l := newTestLists(t, 1)
	r := l.release(3, srsFile("ru-blocked.srs", "suffix:blocked.example"))
	s := openStore(t, t.TempDir(), l.trust, testClock())
	src, f := nodeServes(t, l, r, EnforceRule{Set: "ru-blocked", Action: ActionDirect})
	// the node serves other bytes under the manifest's hash
	src.files[f.Sets[0].Path] = fakeSRS(5, "suffix:other.example")
	s.sync(context.Background(), "n1", f, nil, []Source{src})
	if got := planStates(s.plan("n1", nil)); !slices.Equal(got, []string{"ru-blocked:waiting:none"}) {
		t.Fatalf("plan %v", got)
	}
	if codes := alarmCodes(s.Status().Alarms); !slices.Contains(codes, AlarmFileRefused+":n1") {
		t.Errorf("alarms %v", codes)
	}
}

func TestSyncRefusesAManifestNotSigned(t *testing.T) {
	l := newTestLists(t, 1)
	r := l.release(3, srsFile("ru-blocked.srs", "suffix:blocked.example"))
	s := openStore(t, t.TempDir(), l.trust, testClock())
	src, f := nodeServes(t, l, r, EnforceRule{Set: "ru-blocked", Action: ActionNode})
	other := seededSigner(1, "not the lists key")
	src.files[ManifestSignatureNames(l.trust, f.Manifest.Path)[0]] = []byte(other.sign("ED", r.raw, manifestComment(1, 3)))
	s.sync(context.Background(), "n1", f, nil, []Source{src})
	if m, _, _, _ := s.inUse(); m != nil {
		t.Fatalf("a manifest in use: %d", m.Version)
	}
	if got := planStates(s.plan("n1", nil)); !slices.Equal(got, []string{"ru-blocked:not-found:none"}) {
		t.Fatalf("plan %v", got)
	}
	if codes := alarmCodes(s.Status().Alarms); !slices.Contains(codes, AlarmManifestRefused+":n1") {
		t.Errorf("alarms %v", codes)
	}
}

func TestSyncKeepsNewerLists(t *testing.T) {
	l := newTestLists(t, 1)
	newer := l.release(5, srsFile("ru-blocked.srs", "suffix:new.example"))
	older := l.release(4, srsFile("ru-blocked.srs", "suffix:old.example"))
	s := openStore(t, t.TempDir(), l.trust, testClock())
	src, f := nodeServes(t, l, newer, EnforceRule{Set: "ru-blocked", Action: ActionNode})
	s.sync(context.Background(), "n1", f, nil, []Source{src})
	src2, f2 := nodeServes(t, l, older, EnforceRule{Set: "ru-blocked", Action: ActionNode})
	s.sync(context.Background(), "n2", f2, nil, []Source{src2})
	if m, _, _, _ := s.inUse(); m == nil || m.Version != 5 {
		t.Fatalf("in use %+v", m)
	}
	if len(src2.asked) != 0 {
		t.Errorf("fetched older lists: %v", src2.asked)
	}
	// the older node's rule runs on this device's own newer file
	if got := planStates(s.plan("n2", nil)); !slices.Equal(got, []string{"ru-blocked:ok:proxy"}) {
		t.Fatalf("plan %v", got)
	}
}

func TestSyncEntriesFromGitHub(t *testing.T) {
	l := newTestLists(t, 1)
	r := l.release(3, srsFile("ru-inside-only.srs", "suffix:bank.example"), entriesFile("ru-inside-only.entries.json", "ru.bank"))
	s := openStore(t, t.TempDir(), l.trust, testClock())
	var checked []string
	s.SetPackages(func(tag string, entries []Entry) []string {
		checked = append(checked, tag)
		return []string{"ru.bank"}
	})
	src, f := nodeServes(t, l, r, EnforceRule{Set: "ru-inside-only", Action: ActionDirect})
	// without its records the set is not there
	s.sync(context.Background(), "n1", f, nil, []Source{src})
	if got := planStates(s.plan("n1", nil)); !slices.Equal(got, []string{"ru-inside-only:waiting:none"}) {
		t.Fatalf("plan without records %v", got)
	}
	// GitHub by the file's name
	body, err := os.ReadFile(r.files["ru-inside-only.entries.json"])
	if err != nil {
		t.Fatal(err)
	}
	gh := &fakeSource{files: map[string][]byte{"ru-inside-only.entries.json": body}}
	s.sync(context.Background(), "n1", f, nil, []Source{src, gh})
	p := s.plan("n1", nil)
	if got := planStates(p); !slices.Equal(got, []string{"ru-inside-only:ok:direct"}) {
		t.Fatalf("plan %v", got)
	}
	if !slices.Equal(p.Rules[0].Packages, []string{"ru.bank"}) || !slices.Contains(checked, "ru-inside-only") {
		t.Errorf("packages %v, checked %v", p.Rules[0].Packages, checked)
	}
}

func TestSyncOwnSets(t *testing.T) {
	l := newTestLists(t, 1)
	s := openStore(t, t.TempDir(), l.trust, testClock())
	text := []byte("suffix:office.example\n")
	sha := sha256Hex(text)
	src := &fakeSource{files: map[string][]byte{"/rules/v1/" + sha + ".txt": text}}
	f := &Field{V: 1,
		Sets:    []FieldSet{{Tag: "own:office", SHA256: sha, Size: int64(len(text)), Path: "/rules/v1/" + sha + ".txt", Own: true}},
		Enforce: []EnforceRule{{Set: "own:office", Action: ActionDirect}},
	}
	s.sync(context.Background(), "n1", f, nil, []Source{src})
	p := s.plan("n1", nil)
	if got := planStates(p); !slices.Equal(got, []string{"own:office:ok:direct"}) {
		t.Errorf("plan %v", got)
	}
	// the status says what the own set holds
	if st := s.Status(); len(st.Nodes["n1"].Rules) != 1 || st.Nodes["n1"].Rules[0].Own == nil {
		t.Errorf("status %+v", st.Nodes)
	} else if o := st.Nodes["n1"].Rules[0].Own; o.Names != 1 || o.Subnets != 0 || o.IPv4 != 0 {
		t.Errorf("own %+v", o)
	}
	if _, err := os.Stat(p.Rules[0].Path); err != nil || filepath.Dir(p.Rules[0].Path) == "" {
		t.Errorf("own set's file: %v", err)
	}
	// held for a core, then the field gone: the file stays while held
	held, err := s.hold("bg", "n1", p)
	if err != nil || len(held.Rules) != 1 {
		t.Fatalf("hold %v %+v", err, held)
	}
	s.sync(context.Background(), "n1", nil, nil, []Source{src})
	if _, err := os.Stat(p.Rules[0].Path); err != nil {
		t.Errorf("a held file went: %v", err)
	}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestStoreCheckInstallsFromGitHub(t *testing.T) {
	f, l, all := published(t, 3)
	s := openStore(t, t.TempDir(), l.trust, testClock())
	// no node with a rules field: GitHub is not asked, unless forced
	s.check(context.Background(), f.reader(), false)
	if len(f.fetched()) != 0 {
		t.Fatalf("checked with no node's rules: %v", f.fetched())
	}
	_ = s.change(func(x *session) error {
		return x.setPart(partSync, map[string]syncNode{"n1": {Field: &Field{V: SchemaVersion}}})
	})
	s.check(context.Background(), f.reader(), false)
	m, _, _, _ := s.inUse()
	if m == nil || m.Version != 3 || m.SHA256 != all[2].SHA256 {
		t.Fatalf("in use %+v", m)
	}
	st := s.Status()
	if st.Manifest.Source != SourceGitHub || st.Check.LastOK == 0 || st.Check.Failures != 0 {
		t.Errorf("status %+v", st)
	}
	// not due again: nothing asked of GitHub
	before := len(f.fetched())
	s.check(context.Background(), f.reader(), false)
	if len(f.fetched()) != before {
		t.Errorf("checked again when not due")
	}
	// forced: asked
	s.check(context.Background(), f.reader(), true)
	if len(f.fetched()) == before {
		t.Errorf("a forced check asked nothing")
	}
}

// A node that serves older lists than this device has: its manifest is not taken, the files of the manifest in use
// that its rules need are, from the node under the same SHA-256 or from the other sources.
func TestSyncOlderNodeGetsTheFilesInUse(t *testing.T) {
	l := newTestLists(t, 1)
	newer := l.release(5, srsFile("ru-blocked.srs", "suffix:new.example"), srsFile("ads.srs", "suffix:ads.example"))
	older := l.release(4, srsFile("ru-blocked.srs", "suffix:old.example"), srsFile("ads.srs", "suffix:ads.example"))
	s := openStore(t, t.TempDir(), l.trust, testClock())
	src, f := nodeServes(t, l, newer, EnforceRule{Set: "ru-blocked", Action: ActionNode})
	s.sync(context.Background(), "n1", f, nil, []Source{src})
	src2, f2 := nodeServes(t, l, older, EnforceRule{Set: "ads", Action: ActionDirect})
	gh := &fakeSource{files: map[string][]byte{}}
	s.sync(context.Background(), "n2", f2, nil, []Source{src2, gh})
	if got := planStates(s.plan("n2", nil)); !slices.Equal(got, []string{"ads:ok:direct"}) {
		t.Errorf("plan %v", got)
	}
	if m, _, _, _ := s.inUse(); m == nil || m.Version != 5 {
		t.Errorf("in use %+v", m)
	}
	// the node's set of another SHA-256 is not taken for the one in use
	src3, f3 := nodeServes(t, l, older, EnforceRule{Set: "ru-blocked", Action: ActionDirect})
	s.sync(context.Background(), "n3", f3, nil, []Source{src3})
	for _, path := range src3.asked {
		if strings.HasSuffix(path, ".srs") {
			t.Errorf("asked the node for %s", path)
		}
	}
}

func TestWantsEarly(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	ok := CheckState{Last: CheckOK, LastTry: now.Unix() - 60}
	if wantsEarly(ok, true, now) {
		t.Error("a minute after a check that completed")
	}
	ok.LastTry = now.Unix() - int64(wantsEarlyGap/time.Second)
	if !wantsEarly(ok, true, now) || wantsEarly(ok, false, now) {
		t.Error("the gap passed")
	}
	failed := CheckState{Last: CheckFailed, LastTry: now.Unix() - int64(wantsEarlyGap/time.Second)}
	if wantsEarly(failed, true, now) {
		t.Error("after a failed check: CheckRetry's")
	}
}

func TestWantsFiles(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	c := CheckState{Last: CheckOK, LastTry: now.Unix() - 60}
	if wantsFiles(c, true, now) {
		t.Error("a minute after a try")
	}
	c.LastTry = now.Unix() - int64(CheckRetry/time.Second)
	if !wantsFiles(c, true, now) || wantsFiles(c, false, now) {
		t.Error("a day after a try")
	}
}

// A check stopped from outside is no try: nothing kept, no failure counted. One out of its time is a failed try.
func TestStoreCheckStoppedKeepsNothing(t *testing.T) {
	f, l, _ := published(t, 1)
	s := openStore(t, t.TempDir(), l.trust, testClock())
	ctx, stop := context.WithCancelCause(context.Background())
	stop(ErrCheckStopped)
	s.check(ctx, f.reader(), true)
	if st := s.Status(); st.Check.LastTry != 0 || st.Check.Failures != 0 {
		t.Errorf("a stopped check kept %+v", st.Check)
	}
	late, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer cancel()
	s.check(late, f.reader(), true)
	if st := s.Status(); st.Check.LastTry == 0 || st.Check.Failures != 1 {
		t.Errorf("a check out of its time: %+v", st.Check)
	}
}

// The status names a rule's set for a person: the kind of its files in the manifest in use, and for an app's set the
// names of its records; a node's own set and a tag the manifest has not, nothing (the screen shows the tag).
func TestStatusDescribesSets(t *testing.T) {
	l := newTestLists(t, 1)
	r := l.release(3, srsFile("ru-blocked.srs", "suffix:blocked.example"), srsFile("ru.bank.srs", "suffix:bank.example"),
		entriesFile("ru.bank.entries.json", "ru.bank"))
	s := openStore(t, t.TempDir(), l.trust, testClock())
	src, f := nodeServes(t, l, r, EnforceRule{Set: "ru-blocked", Action: ActionNode}, EnforceRule{Set: "ru.bank", Action: ActionDirect})
	s.sync(context.Background(), "n1", f, nil, []Source{src})
	gh := &fakeSource{files: map[string][]byte{}}
	for _, name := range []string{"ru.bank.entries.json"} {
		body, err := os.ReadFile(r.files[name])
		if err != nil {
			t.Fatal(err)
		}
		gh.files[name] = body
	}
	s.sync(context.Background(), "n1", f, nil, []Source{src, gh})
	describe := s.describer()
	rules := []PlanRule{{Set: "ru-blocked"}, {Set: "ru.bank"}, {Set: "own:office"}, {Set: "gone"}}
	for i := range rules {
		describe(&rules[i])
	}
	if r := rules[0]; r.SetKind != KindBlocked || r.SetNames != nil {
		t.Errorf("a kind's set: %+v", r)
	}
	if r := rules[1]; r.SetKind != KindBlocked || !slices.Equal(r.SetNames, []string{"Example Bank"}) {
		t.Errorf("an app's set: %+v", r)
	}
	for _, r := range rules[2:] {
		if r.SetKind != "" || r.SetCountry != "" || r.SetNames != nil {
			t.Errorf("%s: %+v", r.Set, r)
		}
	}
}

// A node no longer on the device is forgotten by Retain: its field and own sets, whichever process synced it last.
func TestRetainForgetsRemovedNodes(t *testing.T) {
	l := newTestLists(t, 1)
	s := openStore(t, t.TempDir(), l.trust, testClock())
	text := []byte("suffix:office.example\n")
	sha := sha256Hex(text)
	src := &fakeSource{files: map[string][]byte{"/rules/v1/" + sha + ".txt": text}}
	f := &Field{V: 1,
		Sets:    []FieldSet{{Tag: "own:office", SHA256: sha, Size: int64(len(text)), Path: "/rules/v1/" + sha + ".txt", Own: true}},
		Enforce: []EnforceRule{{Set: "own:office", Action: ActionDirect}},
	}
	s.sync(context.Background(), "n1", f, nil, []Source{src})
	s.sync(context.Background(), "n2", f, nil, []Source{src})
	st := s.Retain(context.Background(), []string{"n2"})
	if _, ok := st.Nodes["n1"]; ok || st.Nodes["n2"].Rules == nil {
		t.Errorf("nodes %+v", st.Nodes)
	}
	if len(s.ownSets("n1")) != 0 || len(s.ownSets("n2")) != 1 {
		t.Errorf("own sets n1 %v n2 %v", s.ownSets("n1"), s.ownSets("n2"))
	}
	if !s.anyField() {
		t.Error("n2 kept no field")
	}
	s.Retain(context.Background(), nil)
	if s.anyField() {
		t.Error("a field after all nodes gone")
	}
}

// could-not-verify is of the lists in use: none while no node has a field, and counted from when the lists came
// into use; a field dropped and given again does not restart the count.
func TestCheckAlarmsFromTheField(t *testing.T) {
	l := newTestLists(t, 1)
	s := openStore(t, t.TempDir(), l.trust, testClock())
	// a check state of long ago: failures in a row, nothing completed
	_ = s.change(func(x *session) error {
		return x.setPart(partCheck, checkPart{State: CheckState{First: 1, LastTry: 2, Failures: 10}})
	})
	has := func(st Status) bool {
		for _, a := range st.Alarms {
			if a.Code == AlarmCouldNotVerify {
				return true
			}
		}
		return false
	}
	if has(s.Status()) {
		t.Error("could-not-verify with no node's field")
	}
	field := &Field{V: SchemaVersion}
	s.sync(context.Background(), "n1", field, nil, nil)
	if has(s.Status()) {
		t.Error("could-not-verify counted from before the lists came into use")
	}
	// the count of a check gone wrong since: the use's start does not hide it
	now := storeTime{s}.Present().Unix()
	_ = s.change(func(x *session) error {
		return x.setPart(partCheck, checkPart{State: CheckState{First: now, LastTry: now + 1, Failures: 10}})
	})
	if !has(s.Status()) {
		t.Fatal("no could-not-verify for ten failures since the use began")
	}
	// the field dropped and given again: the use's start stays, the alarm with it
	s.sync(context.Background(), "n1", nil, nil, nil)
	s.sync(context.Background(), "n1", field, nil, nil)
	if !has(s.Status()) {
		t.Error("a field dropped and given again hid could-not-verify")
	}
	var use useState
	_ = s.read(func(x *session) error {
		_, _ = x.part(partUse, &use)
		return nil
	})
	if use.Since == 0 || use.Since > now || use.Unused != 0 {
		t.Errorf("use %+v", use)
	}
}
