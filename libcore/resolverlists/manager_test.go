package resolverlists

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"libcore/gittags/gittagstest"
	"libcore/nikoresolvers"
	"libcore/resolverlists/resolverstest"
)

var (
	keys    = resolverstest.Keys
	key     = resolverstest.Key
	release = resolverstest.Release
)

type files = resolverstest.Files

func entry(country, id, filtering string, tiers string, v4 ...string) map[string]any {
	e := map[string]any{
		"asn": []any{64500}, "country": country, "id": id, "operator": strings.ToUpper(id), "filtering": filtering,
		"endpoints": []any{map[string]any{"transport": "udp", "port": 53, "v4": v4, "v6": []string{}}},
		"measurements": []any{map[string]any{
			"date": "2026-12-05", "dnstt": true, "masterdns": true, "slipstream": true, "edns": 1232,
			"vantage": map[string]any{"country": country, "kind": "hosting"},
		}},
	}
	if tiers != "" {
		e["tier"] = tiers
	}
	return e
}

// list has entries for ru and the global list, none for de.
func list(extra ...map[string]any) []byte {
	entries := []any{
		entry("ru", "alpha", "none", "isp", "198.51.100.1"),
		entry("ru", "beta", "none", "national", "198.51.100.2", "198.51.100.3"),
		entry("global", "gamma", "malware", "global", "203.0.113.9"),
	}
	for _, e := range extra {
		entries = append(entries, e)
	}
	out, _ := json.Marshal(map[string]any{"v": 1, "also": map[string]any{}, "resolvers": entries})
	return out
}

func TestTheBuildWithNoPinHasNoSnapshot(t *testing.T) {
	// the tree's embedded directory holds only its .gitkeep
	r, err := Embedded(keys)
	if r != nil || err != nil {
		t.Fatalf("%v %v", r, err)
	}
	if _, err := ReadSnapshot(fstest.MapFS{}, keys); err != ErrNoSnapshot {
		t.Fatal(err)
	}
}

func TestReadSnapshotVerifiesAgain(t *testing.T) {
	f := release(3, list())
	r, err := ReadSnapshot(f.Snapshot(), keys)
	if err != nil || r.Tag != "r1.3" || r.Built != 1764892800 {
		t.Fatalf("%+v %v", r, err)
	}
	// a file changed after the build's check is no snapshot
	for name, edit := range map[string]func(fstest.MapFS){
		"resolvers": func(m fstest.MapFS) {
			m["resolvers.json"] = &fstest.MapFile{Data: append(m["resolvers.json"].Data[:len(m["resolvers.json"].Data)-1], ' ', '}')}
		},
		"tag": func(m fstest.MapFS) { m["tag"] = &fstest.MapFile{Data: []byte("r1.4")} },
		"key": func(m fstest.MapFS) {},
	} {
		m := f.Snapshot().(fstest.MapFS)
		edit(m)
		use := keys
		if name == "key" {
			use = nikoresolvers.Keys{1: {{Minisign: resolverstest.Derive("another").Pub}}}
		}
		if r, err := ReadSnapshot(m, use); err == nil || r != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// the snapshot is the floor: held at its version, a check looks above it
	m := New(t.TempDir(), keys, r)
	if got := m.Release(); got != r {
		t.Fatal("the snapshot is the release in force with nothing stored")
	}
	if !strings.Contains(m.Describe(), "r1.3") || !strings.Contains(m.Describe(), "embedded") {
		t.Fatal(m.Describe())
	}
}

func fake(t *testing.T) (*gittagstest.Server, func(files)) {
	s := gittagstest.New(t)
	return s, func(f files) { f.Publish(s) }
}

func manager(t *testing.T, s *gittagstest.Server, dir string, embedded *nikoresolvers.Release) (*Manager, *time.Time) {
	m := New(dir, keys, embedded)
	m.Point(s.Repository, s.URL, s.URL)
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	return m, &now
}

func TestCheckInstallsAtomicallyAndHoldsForADay(t *testing.T) {
	s, publish := fake(t)
	publish(release(1, list()))
	dir := t.TempDir()
	m, now := manager(t, s, dir, nil)
	if m.Release() != nil || len(m.Choices("masterdns", "ru", false, true, true)) != 0 {
		t.Fatal("nothing in force before a check")
	}
	if !m.Due() {
		t.Fatal("never checked: due")
	}
	report, err := m.Check(context.Background(), s.Client(), false)
	if err != nil || report.Installed == nil || report.Installed.Tag != "r1.1" {
		t.Fatalf("%+v %v", report, err)
	}
	// stored whole: a new Manager on the directory has it, verified again
	again := New(dir, keys, nil)
	if r := again.Release(); r == nil || r.Tag != "r1.1" {
		t.Fatalf("%v %v", r, again.Notes())
	}
	// no temporary file is left beside it
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("left: %s", e.Name())
		}
	}
	// what is in force does not change under a running config: it waits for Adopt
	if m.Release() != nil {
		t.Fatal("serving changed before Adopt")
	}
	if !m.Adopt() || m.Release() == nil || m.Adopt() {
		t.Fatal("Adopt takes the held release once")
	}
	// at most once a day
	v2, v0, raw := s.Hits()
	*now = now.Add(23 * time.Hour)
	if m.Due() {
		t.Fatal("due again within a day")
	}
	if report, err := m.Check(context.Background(), s.Client(), false); err != nil || !report.Skipped {
		t.Fatalf("%+v %v", report, err)
	}
	if a, b, c := s.Hits(); a != v2 || b != v0 || c != raw {
		t.Fatal("a skipped check asked the server")
	}
	*now = now.Add(2 * time.Hour)
	if !m.Due() {
		t.Fatal("a day later: due")
	}
	// the one a restart finds is held too
	if again.Due() {
		t.Log("a new Manager reads the same record") // its clock is real: not compared
	}
}

func TestACheckThatFailedIsTriedAgainSooner(t *testing.T) {
	s, _ := fake(t)
	s.V2 = gittagstest.Fault{Status: 500}
	s.V0 = gittagstest.Fault{Status: 500}
	m, now := manager(t, s, t.TempDir(), nil)
	if _, err := m.Check(context.Background(), s.Client(), false); err == nil {
		t.Fatal("a failed listing is a check that did not complete")
	}
	*now = now.Add(RetryInterval - time.Minute)
	if m.Due() {
		t.Fatal("not yet")
	}
	*now = now.Add(2 * time.Minute)
	if !m.Due() {
		t.Fatal("after the retry interval")
	}
	// a clock that went back is due, not stuck for days
	*now = now.Add(-48 * time.Hour)
	if !m.Due() {
		t.Fatal("clock went back")
	}
}

func TestACheckNeverGoesBelowTheSnapshotNorLosesIt(t *testing.T) {
	s, publish := fake(t)
	publish(release(2, list()))
	floor, err := ReadSnapshot(release(5, list()).Snapshot(), keys)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := manager(t, s, t.TempDir(), floor)
	report, err := m.Check(context.Background(), s.Client(), false)
	if err != nil || report.Installed != nil {
		t.Fatalf("%+v %v", report, err)
	}
	if m.Release() != floor {
		t.Fatal("the snapshot stays in force")
	}
	// a stored release below a newer snapshot (the app updated) is passed over
	dir := t.TempDir()
	if err := save(dir, mustRelease(t, release(2, list()))); err != nil {
		t.Fatal(err)
	}
	if got := New(dir, keys, floor).Release(); got != floor {
		t.Fatalf("%v", got)
	}
	// a stored file that does not verify is a note and no list
	if err := os.WriteFile(filepath.Join(dir, currentFile), []byte(`{"tag":"r1.9","manifest":"AA=="}`), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := New(dir, keys, nil)
	if broken.Release() != nil || len(broken.Notes()) != 1 {
		t.Fatalf("%v", broken.Notes())
	}
}

func mustRelease(t *testing.T, f files) *nikoresolvers.Release {
	r, err := ReadSnapshot(f.Snapshot(), keys)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestNoClientNoCheck(t *testing.T) {
	m := New(t.TempDir(), keys, nil)
	if _, err := m.Check(context.Background(), nil, true); err != ErrNoClient {
		t.Fatal(err)
	}
	// nothing is recorded: a check that was not made
	if !m.Due() {
		t.Fatal("recorded")
	}
}

func TestChoices(t *testing.T) {
	r := mustRelease(t, release(1, list()))
	m := New(t.TempDir(), keys, r)
	// masterdns: the addresses across the entries, the tier's order (isp first), one per entry a round
	if got := m.Choices("masterdns", "ru", false, true, true); len(got) != 4 || got[0].Resolver != "198.51.100.1" ||
		got[1].Resolver != "198.51.100.2" || got[0].Transport != "udp" {
		t.Fatalf("%+v", got)
	}
	// slipstream: at most 4
	if got := m.Choices("slipstream", "ru", false, true, true); len(got) != 4 {
		t.Fatalf("%+v", got)
	}
	// dnstt: a candidate each, with the transport named
	got := m.Choices("dnstt", "ru", false, true, true)
	if len(got) < 3 || got[0].Resolver != "udp://198.51.100.1:53" || got[0].Transport != "udp" {
		t.Fatalf("%+v", got)
	}
	// a country the list has no entries for: the app's hardcoded map answers
	if got := m.Choices("dnstt", "de", false, true, true); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	// no country known (none, C, POSIX, not two letters): nothing, the hardcoded map stays
	for _, country := range []string{"", "C", "POSIX", "c", "r1", "rus", " "} {
		if got := m.Choices("dnstt", country, false, true, true); len(got) != 0 {
			t.Fatalf("%q: %+v", country, got)
		}
	}
	// an engine not known, and no list
	if len(m.Choices("wireguard", "ru", false, true, true)) != 0 || len(New(t.TempDir(), keys, nil).Choices("dnstt", "ru", false, true, true)) != 0 {
		t.Fatal("nothing for the unknown")
	}
	// a v6-only network takes no IPv4 address
	if got := m.Choices("masterdns", "ru", false, false, true); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	// neither family known is both
	if got := m.Choices("masterdns", "ru", false, false, false); len(got) != 4 {
		t.Fatalf("%+v", got)
	}
}

func TestDoTByNameAndDoHByURL(t *testing.T) {
	dot := entry("ru", "dot-one", "none", "isp", "198.51.100.77")
	dot["endpoints"] = []any{
		map[string]any{"transport": "dot", "port": 853, "host": "dns.example.net", "v4": []string{"198.51.100.77"}, "v6": []string{}},
		map[string]any{"transport": "doh", "url": "https://dns.example.net/dns-query", "v4": []string{"198.51.100.77"}, "v6": []string{}},
	}
	r := mustRelease(t, release(1, list(dot)))
	got := ChoicesOf(r.List, "dnstt", "ru", false, true, true)
	var names []string
	for _, c := range got {
		names = append(names, c.Transport+" "+c.Resolver)
	}
	joined := strings.Join(names, "|")
	// by name (the core resolves it, and checks the certificate against it), not by the bootstrap address
	if !strings.Contains(joined, "dot tls://dns.example.net:853") || !strings.Contains(joined, "doh https://dns.example.net/dns-query") ||
		strings.Contains(joined, "198.51.100.77:853") {
		t.Fatalf("%q", joined)
	}
	// the engines that take addresses only never get them
	for _, c := range ChoicesOf(r.List, "masterdns", "ru", false, true, true) {
		if strings.Contains(c.Resolver, "dns.example.net") || strings.Contains(c.Resolver, "://") {
			t.Fatalf("%+v", c)
		}
	}
}

func TestTheClientOfACheckIsTheCallersAlone(t *testing.T) {
	// the package never dials: a check with a client whose transport refuses reaches nothing
	m := New(t.TempDir(), keys, nil)
	refused := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, http.ErrHandlerTimeout
	})}
	if _, err := m.Check(context.Background(), refused, true); err == nil {
		t.Fatal("a refused request is a failed check")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A check that ran out of time is a failed one, recorded: not asked again before the retry; one whose context was
// cancelled (the connection went) is not recorded.
func TestATimedOutCheckIsRecordedAndACancelledOneIsNot(t *testing.T) {
	s, publish := fake(t)
	publish(release(1, list()))
	s.V2 = gittagstest.Fault{Delay: 3 * time.Second}
	s.V0 = gittagstest.Fault{Delay: 3 * time.Second}
	m, now := manager(t, s, t.TempDir(), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := m.Check(ctx, s.Client(), false); err == nil {
		t.Fatal("a check over its deadline")
	}
	if m.Due() {
		t.Fatal("a timed-out check is asked again at once")
	}
	*now = now.Add(RetryInterval - time.Minute)
	if m.Due() {
		t.Fatal("before the retry")
	}
	*now = now.Add(2 * time.Minute)
	if !m.Due() {
		t.Fatal("after the retry")
	}
	// cancelled: not recorded
	m2, _ := manager(t, s, t.TempDir(), nil)
	ctx2, cancel2 := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel2)
	if _, err := m2.Check(ctx2, s.Client(), false); err == nil {
		t.Fatal("cancelled")
	}
	if !m2.Due() {
		t.Fatal("a cancelled check is recorded as a failed one")
	}
}

// A store that can not be written never makes a process check more often than the intervals: the last check is kept in
// memory too, and the failure to write is said once.
func TestAStoreThatCannotBeWrittenIsNotAskedForAgain(t *testing.T) {
	s, publish := fake(t)
	publish(release(1, list()))
	// a directory under a regular file: nothing can be created there, on any system (a chmod stops no write on Windows,
	// nor root's)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(blocker, "lists")
	m, now := manager(t, s, dir, nil)
	report, err := m.Check(context.Background(), s.Client(), false)
	if err == nil || report.StoreError == nil || report.Installed != nil {
		t.Fatalf("%+v %v", report, err)
	}
	if m.Due() {
		t.Fatal("asked again at once")
	}
	*now = now.Add(RetryInterval + time.Minute)
	if report, _ = m.Check(context.Background(), s.Client(), false); report.StoreError != nil {
		t.Fatalf("said again: %v", report.StoreError)
	}
	if m.Due() {
		t.Fatal("the second failure is held too")
	}
	// nothing newer to install, the record alone unwritable
	s2, _ := fake(t)
	m2, _ := manager(t, s2, dir, nil)
	if report, err := m2.Check(context.Background(), s2.Client(), false); err != nil || report.StoreError == nil {
		t.Fatalf("%+v %v", report, err)
	}
	if m2.Due() {
		t.Fatal("a completed check not recorded on disk is asked again")
	}
}

func TestAStoredFileOverItsCapIsNotRead(t *testing.T) {
	dir := t.TempDir()
	big := make([]byte, maxStoredSize+1)
	if err := os.WriteFile(filepath.Join(dir, currentFile), big, 0o600); err != nil {
		t.Fatal(err)
	}
	m := New(dir, keys, nil)
	if m.Release() != nil || len(m.Notes()) != 1 || !strings.Contains(m.Notes()[0], "over") {
		t.Fatalf("%v", m.Notes())
	}
	// a real release is far under it
	r := mustRelease(t, release(1, list()))
	if err := save(dir, r); err != nil {
		t.Fatal(err)
	}
	if got, err := load(dir, keys); err != nil || got == nil {
		t.Fatalf("%v %v", got, err)
	}
}
