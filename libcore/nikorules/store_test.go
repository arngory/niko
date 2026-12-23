package nikorules

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"libcore/minisign"
)

// The store's tests run without the core (the package is a leaf, and ci.yml's golden job has no core's checkout): a
// rule-set here is "SRS", its format's number, "fake" and the lines of a set's text, which fakeCheck reads as the
// core would read the shape. The core's own reading is libcore/ruleset's CheckEnforced, tested there on the server's
// vector.

const fakeMarker = "fake\n"

func fakeSRS(version byte, lines ...string) []byte {
	b := append([]byte("SRS"), version)
	b = append(b, fakeMarker...)
	for _, line := range lines {
		b = append(b, line+"\n"...)
	}
	return b
}

// fakeCheck is the core's check of a set: names (suffix:) 1, subnets (cidr:) 2, a line it does not know refused.
func fakeCheck(path string) (int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	if len(raw) < 4 || string(raw[:3]) != "SRS" {
		return 0, errors.New("not a rule-set")
	}
	body, ok := bytes.CutPrefix(raw[4:], []byte(fakeMarker))
	if !ok {
		return 0, errors.New("not a rule-set of the tests")
	}
	kinds := 0
	for _, line := range strings.Split(strings.TrimSuffix(string(body), "\n"), "\n") {
		switch {
		case line == "":
		case strings.HasPrefix(line, "suffix:"):
			kinds |= 1
		case strings.HasPrefix(line, "cidr:"):
			kinds |= 2
		default:
			return 0, fmt.Errorf("the core refuses %q", line)
		}
	}
	return kinds, nil
}

func fakeBuild(w io.Writer, suffixes, cidrs []string) error {
	var lines []string
	for _, s := range suffixes {
		lines = append(lines, "suffix:"+s)
	}
	for _, c := range cidrs {
		lines = append(lines, "cidr:"+c)
	}
	_, err := w.Write(fakeSRS(5, lines...))
	return err
}

var fakeCore = Core{Check: fakeCheck, Build: fakeBuild}

// seededSigner is a throwaway key made the same in every process of a test (the two processes of the lock's test):
// its seed is a hash of a label, not a key written down.
func seededSigner(number byte, label string) signer {
	seed := sha256.Sum256([]byte("nikorules store test " + label))
	priv := ed25519.NewKeyFromSeed(seed[:])
	return signer{minisign.PublicKey{ID: [8]byte{number, 9, 9, 9, 9, 9, 9, 9}, Key: priv.Public().(ed25519.PublicKey)}, priv}
}

// testLists makes releases of the lists signed with throwaway keys, their files in a directory of downloads.
type testLists struct {
	t     *testing.T
	epoch uint64
	lists signer
	fresh signer
	trust Trust
	src   string
}

func newTestLists(t *testing.T, epoch uint64) *testLists {
	l := &testLists{t: t, epoch: epoch, lists: seededSigner(1, "lists"), fresh: seededSigner(2, "freshness"), src: t.TempDir()}
	l.trust = Trust{Epoch: epoch, Keys: []minisign.PublicKey{l.lists.key}}
	return l
}

// listFile is a file of a release: its name, kind and bytes; srsVersion is the manifest's srs_version of a rule-set
// ("5" when empty), size other than 0 the manifest's size (the bytes' length otherwise).
type listFile struct {
	name, kind string
	body       []byte
	srsVersion string
	size       int64
}

func srsFile(name string, lines ...string) listFile {
	return listFile{name: name, kind: KindBlocked, body: fakeSRS(5, lines...)}
}

func entriesFile(name, pkg string) listFile {
	return listFile{name: name, kind: KindBlocked, body: []byte(`[` + entryJSON(map[string]string{
		"android": `[{"cert_sha256":["` + someSHA + `"],"package":"` + pkg + `"}]`,
	}) + `]`)}
}

// testRelease is a release as fetched: the manifest's bytes, its signatures, its files by name to their download.
type testRelease struct {
	raw   []byte
	sigs  []string
	files map[string]string
	m     *Manifest
}

func (l *testLists) release(version uint64, files ...listFile) testRelease {
	return l.releaseIssued(version, 1767225600, files...)
}

func (l *testLists) releaseIssued(version uint64, issued int64, files ...listFile) testRelease {
	l.t.Helper()
	files = slices.Clone(files)
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	dir := filepath.Join(l.src, fmt.Sprintf("v%d-%d", version, issued))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		l.t.Fatal(err)
	}
	r := testRelease{files: map[string]string{}}
	var items []string
	for _, f := range files {
		_, form, ok := SplitName(f.name)
		if !ok {
			l.t.Fatalf("%s is no file's name", f.name)
		}
		sum := sha256.Sum256(f.body)
		size := int64(len(f.body))
		if f.size != 0 {
			size = f.size
		}
		item := map[string]string{
			"form": `"` + form + `"`, "kind": `"` + f.kind + `"`, "license": `"CC0-1.0"`, "name": `"` + f.name + `"`,
			"sha256": `"` + hex.EncodeToString(sum[:]) + `"`, "size": fmt.Sprint(size),
		}
		if form == FormSRS {
			item["srs_version"] = "5"
			if f.srsVersion != "" {
				item["srs_version"] = f.srsVersion
			}
		}
		items = append(items, keyed(item, nil))
		path := filepath.Join(dir, f.name)
		writeFile(l.t, path, f.body)
		r.files[f.name] = path
	}
	r.raw = []byte(fmt.Sprintf(`{"epoch":%d,"files":[%s],"freshness_keys":["%s"],"issued":%d,"v":1,"version":%d}`,
		l.epoch, strings.Join(items, ","), l.fresh.text(), issued, version))
	r.sigs = []string{l.lists.sign("ED", r.raw, manifestComment(l.epoch, version))}
	m, err := VerifyManifest(l.trust, r.raw, r.sigs, nil, Accepted{})
	if err != nil {
		l.t.Fatal(err)
	}
	r.m = m
	return r
}

func (l *testLists) timestamp(m *Manifest, signed int64) ([]byte, string) {
	raw := ownTimestamp(m, signed)
	return raw, l.fresh.sign("ED", raw, timestampComment(m.Epoch, m.Version, signed))
}

func testClock() *fakeClock {
	return &fakeClock{wall: at(t0), boot: "boot_id:one", elapsed: time.Hour}
}

func openStore(t *testing.T, dir string, trust Trust, c Clock) *Store {
	t.Helper()
	s, err := OpenCore(dir, trust, c, fakeCore)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mustInstall(t *testing.T, s *Store, r testRelease, names ...string) *Manifest {
	t.Helper()
	files := map[string]string{}
	for _, name := range names {
		files[name] = r.files[name]
	}
	m, refused, err := s.install(r.raw, r.sigs, nil, SourceNode, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(refused) > 0 {
		t.Fatalf("refused: %v", refused)
	}
	return m
}

// haveTags is the tags of a node's sets there, sorted.
func haveTags(s *Store, node string) []string {
	var out []string
	for tag := range s.have(node).Sets {
		out = append(out, tag)
	}
	sort.Strings(out)
	return out
}

// storeFiles is every file under the store's directory, by its path there.
func storeFiles(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			rel, _ := filepath.Rel(dir, path)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

func readState(t *testing.T, dir string) *state {
	t.Helper()
	var st state
	if err := json.Unmarshal(readFile(t, filepath.Join(dir, stateName)), &st); err != nil {
		t.Fatal(err)
	}
	return &st
}

func TestStoreInstallAndHave(t *testing.T) {
	l := newTestLists(t, 1)
	dir := t.TempDir()
	s := openStore(t, dir, l.trust, testClock())
	if got := haveTags(s, "n1"); len(got) != 0 {
		t.Fatalf("an empty store has %v", got)
	}
	r := l.release(3,
		srsFile("zz-blocked.srs", "suffix:bank.example"),
		entriesFile("zz-blocked.entries.json", "example.bank.app"),
		srsFile("country-zz.srs", "cidr:192.0.2.0/24"),
		srsFile("ads.srs", "suffix:ads.example", "cidr:198.51.100.0/24"),
		entriesFile("ads.entries.json", "example.ads.app"),
		listFile{name: "cdn-testcdn.txt", kind: KindCDN, body: []byte("cidr:203.0.113.0/24\n")},
	)
	// ads.entries.json is not given: the set waits for its records
	mustInstall(t, s, r, "zz-blocked.srs", "zz-blocked.entries.json", "country-zz.srs", "ads.srs", "cdn-testcdn.txt")
	if got := haveTags(s, "n1"); !slices.Equal(got, []string{"country-zz", "zz-blocked"}) {
		t.Fatalf("have %v", got)
	}
	h := s.have("n1").Sets
	if h["zz-blocked"].Kinds != 1 || h["country-zz"].Kinds != 2 {
		t.Errorf("kinds %+v", h)
	}
	for tag, set := range h {
		if !filepath.IsAbs(set.Path) || !strings.HasPrefix(set.Path, s.dir) {
			t.Errorf("%s at %s", tag, set.Path)
		}
		f, _ := r.m.Find(tag, FormSRS)
		if filepath.Base(set.Path) != f.SHA256+".srs" {
			t.Errorf("%s is %s, not named by its SHA-256", tag, set.Path)
		}
		if err := CheckFile(set.Path, f); err != nil {
			t.Error(err)
		}
	}
	if acc := s.accepted(); acc.Version != 3 || acc.SHA256 != r.m.SHA256 {
		t.Errorf("accepted %+v", acc)
	}
	entries, err := s.entries("zz-blocked")
	if err != nil || len(entries) != 1 || entries[0].Android[0].Package != "example.bank.app" {
		t.Errorf("entries %v %v", entries, err)
	}
	if _, err := s.entries("ads"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ads's records: %v", err)
	}
	st := s.status()
	if st.Manifest.Version != 3 || st.Manifest.Source != SourceNode || st.Manifest.Issued != 1767225600 || st.Epoch != 1 ||
		st.Freshness.State != FreshnessUnconfirmed || st.Alarms == nil || st.Nodes == nil {
		t.Errorf("status %+v", st)
	}

	// the records come: the set is there; then a second store on the directory sees the same
	if _, refused, err := s.install(r.raw, r.sigs, nil, SourceGitHub, map[string]string{"ads.entries.json": r.files["ads.entries.json"]}); err != nil || len(refused) > 0 {
		t.Fatal(err, refused)
	}
	if got := haveTags(s, "n1"); !slices.Equal(got, []string{"ads", "country-zz", "zz-blocked"}) {
		t.Fatalf("have %v", got)
	}
	again := openStore(t, dir, l.trust, testClock())
	if got := haveTags(again, "n1"); !slices.Equal(got, []string{"ads", "country-zz", "zz-blocked"}) {
		t.Fatalf("reopened, have %v", got)
	}
	if again.status().Manifest.Source != SourceNode {
		t.Error("the same manifest again changed its source")
	}
	if len(again.status().Alarms) != 0 {
		t.Errorf("alarms %v", again.status().Alarms)
	}
}

// No file of the store is named by a tag or a node's id: "own:con", "con", "nul" are tags, and reserved names on
// Windows.
func TestStoreNamesNoFileByTag(t *testing.T) {
	l := newTestLists(t, 1)
	dir := t.TempDir()
	s := openStore(t, dir, l.trust, testClock())
	r := l.release(1, srsFile("con.srs", "suffix:a.example"), srsFile("nul.srs", "suffix:b.example"),
		entriesFile("aux.entries.json", "example.app"), srsFile("aux.srs", "suffix:c.example"))
	mustInstall(t, s, r, "con.srs", "nul.srs", "aux.srs", "aux.entries.json")
	text := []byte("suffix:office.example\n")
	sum := sha256.Sum256(text)
	textPath := filepath.Join(t.TempDir(), "own.txt")
	writeFile(t, textPath, text)
	own := FieldSet{Tag: "own:con", Own: true, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(text))}
	if refused, err := s.setOwn("con", []FieldSet{own}, map[string]string{own.SHA256: textPath}); err != nil || len(refused) > 0 {
		t.Fatal(err, refused)
	}
	if got := haveTags(s, "con"); !slices.Equal(got, []string{"aux", "con", "nul", "own:con"}) {
		t.Fatalf("have %v", got)
	}
	for _, rel := range storeFiles(t, dir) {
		if rel == stateName || rel == lockName {
			continue
		}
		if !managed(rel) {
			t.Errorf("%s is not a file named by its SHA-256", rel)
		}
		for _, word := range []string{"con", "nul", "aux", "own"} {
			if strings.Contains(filepath.Base(rel), word) {
				t.Errorf("%s holds %q", rel, word)
			}
		}
	}
}

func TestStoreAcceptedPerEpoch(t *testing.T) {
	l := newTestLists(t, 1)
	dir := t.TempDir()
	s := openStore(t, dir, l.trust, testClock())
	v2 := l.release(2, srsFile("a.srs", "suffix:a.example"))
	mustInstall(t, s, v2, "a.srs")

	// never below the accepted version, nor the accepted version with another hash: #252's checks, under the lock
	v1 := l.release(1, srsFile("a.srs", "suffix:a.example"))
	if _, _, err := s.install(v1.raw, v1.sigs, nil, SourceNode, nil); !errors.Is(err, ErrRollback) {
		t.Fatalf("version 1 after 2: %v", err)
	}
	other := l.releaseIssued(2, 1767225601, srsFile("a.srs", "suffix:a.example"))
	if _, _, err := s.install(other.raw, other.sigs, nil, SourceGitHub, nil); !errors.Is(err, ErrOtherManifest) {
		t.Fatalf("version 2 with another hash: %v", err)
	}
	if acc := s.accepted(); acc.Version != 2 || acc.SHA256 != v2.m.SHA256 || s.status().Manifest.Version != 2 {
		t.Fatalf("accepted %+v after the refusals", acc)
	}
	// a signature of no trusted key changes nothing either
	stranger := seededSigner(7, "stranger")
	v3 := l.release(3, srsFile("a.srs", "suffix:a.example"))
	if _, _, err := s.install(v3.raw, []string{stranger.sign("ED", v3.raw, manifestComment(1, 3))}, nil, SourceNode, nil); !errors.Is(err, ErrSignature) {
		t.Fatalf("an untrusted signature: %v", err)
	}

	// the snapshot: verified with no floor, never moves the accepted version
	if _, _, err := s.install(v1.raw, v1.sigs, nil, SourceSnapshot, map[string]string{"a.srs": v1.files["a.srs"]}); err != nil {
		t.Fatal(err)
	}
	if st := s.status(); st.Manifest.Version != 1 || st.Manifest.Source != SourceSnapshot || s.accepted().Version != 2 {
		t.Fatalf("the snapshot in use: %+v, accepted %+v", st.Manifest, s.accepted())
	}
	if _, _, err := s.install(v1.raw, v1.sigs, nil, SourceNode, nil); !errors.Is(err, ErrRollback) {
		t.Fatalf("the snapshot's version from a node: %v", err)
	}
	// reopened, the snapshot in use (below the accepted version) is still taken
	if again := openStore(t, dir, l.trust, testClock()); again.status().Manifest.Version != 1 || len(again.status().Alarms) != 0 {
		t.Fatalf("reopened: %+v", again.status())
	}
	mustInstall(t, s, v2)

	// a build of another epoch: its own floor from zero; the manifest of epoch 1 is not of its trust and goes
	l2 := newTestLists(t, 2)
	s2 := openStore(t, dir, l2.trust, testClock())
	if st := s2.status(); st.Manifest.Version != 0 || len(st.Alarms) != 1 || st.Alarms[0].Code != AlarmManifestRefused {
		t.Fatalf("epoch 2 opened epoch 1's: %+v", st)
	}
	if acc := s2.accepted(); acc != (Accepted{}) {
		t.Fatalf("epoch 2 starts at %+v", acc)
	}
	e2v1 := l2.release(1, srsFile("a.srs", "suffix:a.example"))
	mustInstall(t, s2, e2v1, "a.srs")
	st := readState(t, dir)
	if st.Accepted["1"].Version != 2 || st.Accepted["2"].Version != 1 {
		t.Fatalf("accepted by epoch %+v", st.Accepted)
	}
	// and back to a build of epoch 1: its floor is as it left it
	s1 := openStore(t, dir, l.trust, testClock())
	if _, _, err := s1.install(v1.raw, v1.sigs, nil, SourceNode, nil); !errors.Is(err, ErrRollback) {
		t.Fatalf("epoch 1 again, version 1: %v", err)
	}
	if acc := s1.accepted(); acc.Version != 2 {
		t.Fatalf("epoch 1 again: %+v", acc)
	}
}

// "A reader moves to a version's files all together, never to some files of one version and some of another"
func TestStoreSwitchIsWhole(t *testing.T) {
	l := newTestLists(t, 1)
	dir := t.TempDir()
	s := openStore(t, dir, l.trust, testClock())
	v1 := l.release(1,
		srsFile("a.srs", "suffix:a.example"), srsFile("b.srs", "suffix:b.example"),
		srsFile("c.srs", "cidr:192.0.2.0/24"), entriesFile("c.entries.json", "example.c"))
	mustInstall(t, s, v1, "a.srs", "b.srs", "c.srs", "c.entries.json")
	pathOf := func(tag string) string { return s.have("n").Sets[tag].Path }
	bPath := pathOf("b")

	// version 2: a's set changed, b's not, c's records changed and its rule-set not
	v2 := l.release(2,
		srsFile("a.srs", "suffix:a.example", "suffix:a2.example"), srsFile("b.srs", "suffix:b.example"),
		srsFile("c.srs", "cidr:192.0.2.0/24"), entriesFile("c.entries.json", "example.c2"))
	mustInstall(t, s, v2)
	if got := haveTags(s, "n"); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("after the switch with no file given: %v", got)
	}
	if pathOf("b") != bPath {
		t.Error("a set the same in two versions changed its path")
	}
	mustInstall(t, s, v2, "a.srs", "c.entries.json")
	if got := haveTags(s, "n"); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("with the files: %v", got)
	}
	if entries, err := s.entries("c"); err != nil || entries[0].Android[0].Package != "example.c2" {
		t.Fatalf("c's records %v %v", entries, err)
	}
	if f, _ := v2.m.Find("a", FormSRS); filepath.Base(pathOf("a")) != f.SHA256+".srs" {
		t.Error("a's file is not version 2's")
	}
}

func TestStoreRefusesFiles(t *testing.T) {
	l := newTestLists(t, 1)
	s := openStore(t, t.TempDir(), l.trust, testClock())
	good := fakeSRS(5, "suffix:a.example")
	r := l.release(1,
		listFile{name: "short.srs", kind: KindBlocked, body: good, size: int64(len(good)) + 1},
		srsFile("hash.srs", "suffix:h.example"),
		srsFile("missing.srs", "suffix:m.example"),
		listFile{name: "newer.srs", kind: KindBlocked, body: fakeSRS(6, "suffix:a.example"), srsVersion: "6"},
		// the bytes of fine.srs, which is there: held to this entry all the same
		listFile{name: "header.srs", kind: KindBlocked, body: fakeSRS(5, "suffix:a.example"), srsVersion: "4"},
		listFile{name: "magic.srs", kind: KindBlocked, body: append([]byte("XYZ\x05"), fakeMarker...)},
		srsFile("core.srs", "suffix:a.example", "query_type:1"),
		listFile{name: "bad.entries.json", kind: KindBlocked, body: []byte(`[{"id":"x"}]`)},
		listFile{name: "bad.txt", kind: KindBlocked, body: []byte("suffix:b.example\nsuffix:a.example\n")},
		srsFile("fine.srs", "suffix:a.example"),
	)
	files := map[string]string{}
	for name, path := range r.files {
		files[name] = path
	}
	// hash.srs downloaded as other bytes of its size
	other := filepath.Join(t.TempDir(), "hash.srs")
	writeFile(t, other, fakeSRS(5, "suffix:x.example"))
	files["hash.srs"] = other
	files["missing.srs"] = filepath.Join(t.TempDir(), "nothing")
	files["gone.srs"] = filepath.Join(t.TempDir(), "nothing")
	_, refused, err := s.install(r.raw, r.sigs, nil, SourceNode, files)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]error{
		"short.srs": ErrFileSize, "hash.srs": ErrFileHash, "newer.srs": ErrSRSVersion,
		"header.srs": ErrFormat, "magic.srs": ErrFormat, "core.srs": ErrFormat, "bad.entries.json": ErrFormat,
		"bad.txt": ErrFormat, "missing.srs": os.ErrNotExist, "gone.srs": ErrFormat,
	}
	for name, kind := range want {
		if !errors.Is(refused[name], kind) {
			t.Errorf("%s: %v, want %v", name, refused[name], kind)
		}
	}
	if len(refused) != len(want) {
		t.Errorf("refused %v", refused)
	}
	if got := haveTags(s, "n"); !slices.Equal(got, []string{"fine"}) {
		t.Fatalf("have %v", got)
	}
	// nothing refused is left on the disk
	for _, rel := range storeFiles(t, s.dir) {
		if strings.HasPrefix(rel, dirTmp+"/") {
			t.Errorf("%s left", rel)
		}
	}
}

// A manifest that gives a rule-set srs_version 0 is malformed as a whole (the manifest takes 1 to 255): the release is
// refused, not that one file, and nothing of it is installed.
func TestStoreRefusesSRSVersionZero(t *testing.T) {
	l := newTestLists(t, 1)
	s := openStore(t, t.TempDir(), l.trust, testClock())
	// the helper takes only a manifest that verifies: zero.srs is made srs_version 7, then 0, signed anew
	r := l.release(1,
		listFile{name: "zero.srs", kind: KindBlocked, body: fakeSRS(0, "suffix:a.example"), srsVersion: "7"},
		srsFile("fine.srs", "suffix:a.example"),
	)
	if bytes.Count(r.raw, []byte(`"srs_version":7`)) != 1 {
		t.Fatalf("manifest %s", r.raw)
	}
	r.raw = bytes.Replace(r.raw, []byte(`"srs_version":7`), []byte(`"srs_version":0`), 1)
	r.sigs = []string{l.lists.sign("ED", r.raw, manifestComment(l.epoch, 1))}
	if _, _, err := s.install(r.raw, r.sigs, nil, SourceNode, r.files); !errors.Is(err, ErrFormat) {
		t.Fatalf("installed: %v", err)
	}
	if got := haveTags(s, "n"); len(got) != 0 {
		t.Fatalf("have %v", got)
	}
}

func TestStoreRecheckAtOpen(t *testing.T) {
	l := newTestLists(t, 1)
	dir := t.TempDir()
	clock := testClock()
	s := openStore(t, dir, l.trust, clock)
	r := l.release(4, srsFile("a.srs", "suffix:a.example"), srsFile("b.srs", "cidr:192.0.2.0/24"),
		entriesFile("b.entries.json", "example.b"))
	mustInstall(t, s, r, "a.srs", "b.srs", "b.entries.json")
	tsRaw, tsSig := l.timestamp(r.m, t0)
	if _, err := s.offer(tsRaw, tsSig); err != nil {
		t.Fatal(err)
	}
	h := s.have("n").Sets

	t.Run("a set's file changed", func(t *testing.T) {
		raw := readFile(t, h["a"].Path)
		raw[len(raw)-2] ^= 1
		writeFile(t, h["a"].Path, raw)
		again := openStore(t, dir, l.trust, clock)
		if got := haveTags(again, "n"); !slices.Equal(got, []string{"b"}) {
			t.Fatalf("have %v", got)
		}
		if _, err := os.Stat(h["a"].Path); !errors.Is(err, os.ErrNotExist) {
			t.Error("the broken file stays")
		}
		if alarms := again.status().Alarms; len(alarms) != 1 || alarms[0].Code != AlarmFileRefused || !strings.Contains(alarms[0].Detail, "a.srs") {
			t.Errorf("alarms %+v", alarms)
		}
	})
	t.Run("records cut short", func(t *testing.T) {
		f, _ := r.m.Find("b", FormEntries)
		path := filepath.Join(dir, filepath.FromSlash(setRel(f.SHA256, FormEntries)))
		if err := os.Truncate(path, 3); err != nil {
			t.Fatal(err)
		}
		again := openStore(t, dir, l.trust, clock)
		if got := haveTags(again, "n"); len(got) != 0 {
			t.Fatalf("have %v", got)
		}
	})
	t.Run("a core that now refuses", func(t *testing.T) {
		mustInstall(t, s, r, "a.srs", "b.entries.json")
		strict := Core{Check: func(path string) (int, error) {
			kinds, err := fakeCheck(path)
			if kinds&2 != 0 {
				return 0, errors.New("no subnets today")
			}
			return kinds, err
		}}
		again, err := OpenCore(dir, l.trust, clock, strict)
		if err != nil {
			t.Fatal(err)
		}
		if got := haveTags(again, "n"); !slices.Equal(got, []string{"a"}) {
			t.Fatalf("have %v", got)
		}
	})
	t.Run("the kept timestamp", func(t *testing.T) {
		mustInstall(t, s, r, "b.srs")
		if st := readState(t, dir); st.Manifest.Timestamp == nil || st.Manifest.Timestamp.Signed != t0 {
			t.Fatalf("the timestamp is not kept: %+v", st.Manifest)
		}
		st := readState(t, dir)
		st.Manifest.Timestamp.Sig = strings.Replace(st.Manifest.Timestamp.Sig, "\ntrusted comment: niko", "\ntrusted comment: xniko", 1)
		raw, _ := json.Marshal(st)
		writeFile(t, filepath.Join(dir, stateName), raw)
		openStore(t, dir, l.trust, clock)
		if st := readState(t, dir); st.Manifest.Timestamp != nil {
			t.Error("a timestamp that no longer verifies is kept")
		}
		if got := haveTags(s, "n"); !slices.Equal(got, []string{"a", "b"}) {
			t.Fatalf("have %v", got)
		}
	})
	t.Run("a state that names files outside", func(t *testing.T) {
		st := readState(t, dir)
		st.Manifest.Files["../../escape.srs"] = present{SHA256: "../../../etc"}
		st.Manifest.Files["a.srs"] = present{SHA256: "../" + strings.Repeat("a", 61)}
		st.Keep = map[string]int64{"../outside": t0, "sets/x": t0}
		st.Held = map[string][]string{"bg": {"../../outside"}}
		raw, _ := json.Marshal(st)
		writeFile(t, filepath.Join(dir, stateName), raw)
		outside := filepath.Join(filepath.Dir(dir), "outside")
		writeFile(t, outside, []byte("not the store's"))
		again := openStore(t, dir, l.trust, clock)
		if _, err := os.Stat(outside); err != nil {
			t.Fatal("a file outside the store is gone")
		}
		if got := haveTags(again, "n"); !slices.Equal(got, []string{"b"}) {
			t.Fatalf("have %v", got)
		}
	})
	t.Run("the manifest's bytes changed", func(t *testing.T) {
		path := filepath.Join(dir, filepath.FromSlash(manifestRel(r.m.SHA256)))
		raw := readFile(t, path)
		writeFile(t, path, bytes.Replace(raw, []byte(`"issued":1767225600`), []byte(`"issued":1767225601`), 1))
		again := openStore(t, dir, l.trust, clock)
		if st := again.status(); st.Manifest.Version != 0 || len(st.Alarms) != 1 || st.Alarms[0].Code != AlarmManifestRefused {
			t.Fatalf("status %+v", st)
		}
		if got := haveTags(again, "n"); len(got) != 0 {
			t.Fatalf("have %v", got)
		}
		for _, rel := range storeFiles(t, dir) {
			if strings.HasPrefix(rel, dirSets+"/") || strings.HasPrefix(rel, dirManifest+"/") {
				t.Errorf("%s stays", rel)
			}
		}
		// the floor stays: the manifest was dropped, not the version accepted
		if acc := again.accepted(); acc.Version != 4 {
			t.Errorf("accepted %+v", acc)
		}
	})
	t.Run("an unreadable state", func(t *testing.T) {
		writeFile(t, filepath.Join(dir, stateName), []byte("{"))
		again := openStore(t, dir, l.trust, clock)
		if again.accepted() != (Accepted{}) {
			t.Error("taken from an unreadable state")
		}
		mustInstall(t, again, r, "a.srs")
	})
}

func TestStoreFreshness(t *testing.T) {
	l := newTestLists(t, 1)
	dir := t.TempDir()
	clock := testClock()
	s := openStore(t, dir, l.trust, clock)
	v1 := l.release(1, srsFile("a.srs", "suffix:a.example"))
	if _, err := s.offer(l.timestamp(v1.m, t0)); !errors.Is(err, ErrTimestampManifest) {
		t.Fatalf("a timestamp with no manifest: %v", err)
	}
	mustInstall(t, s, v1)
	// no reference yet: it waits
	if _, err := s.offer(l.timestamp(v1.m, t0)); err != nil {
		t.Fatal(err)
	}
	if st := s.status().Freshness; st.State != FreshnessUnconfirmed {
		t.Fatalf("%+v", st)
	}
	if err := s.reference(at(t0 + 3600)); err != nil {
		t.Fatal(err)
	}
	if st := s.status().Freshness; st.State != FreshnessConfirmed || st.Signed != t0 || !st.Reference {
		t.Fatalf("%+v", st)
	}
	// kept: another store on the directory, and a reopened one, read the same
	if st := openStore(t, dir, l.trust, clock).status().Freshness; st.State != FreshnessConfirmed {
		t.Fatalf("reopened: %+v", st)
	}
	// a Date behind is counted and kept
	if err := s.reference(at(t0)); !errors.Is(err, ErrDateBehind) {
		t.Fatalf("a Date behind: %v", err)
	}
	if st := readState(t, dir); st.Freshness.Behind != 1 || st.Freshness.Latest != t0+3600 {
		t.Fatalf("the freshness kept %+v", st.Freshness)
	}
	// signed too far ahead: refused, and the confirmed one stays
	if _, err := s.offer(l.timestamp(v1.m, t0+10*24*3600)); !errors.Is(err, ErrSignedAhead) {
		t.Fatalf("10 days ahead: %v", err)
	}
	if st := readState(t, dir); st.Manifest.Timestamp.Signed != t0 {
		t.Fatalf("kept %d", st.Manifest.Timestamp.Signed)
	}
	// a timestamp of another manifest
	other := l.release(2, srsFile("a.srs", "suffix:a.example"))
	if _, err := s.offer(l.timestamp(other.m, t0)); !errors.Is(err, ErrTimestampManifest) {
		t.Fatalf("another manifest's timestamp: %v", err)
	}
	// the next version starts its freshness from nothing; the latest Date stays
	mustInstall(t, s, other)
	if st := s.status().Freshness; st.State != FreshnessUnconfirmed || st.Signed != 0 {
		t.Fatalf("version 2: %+v", st)
	}
	if st := readState(t, dir); st.Freshness.Latest != t0+3600 || st.Manifest.Timestamp != nil {
		t.Fatalf("version 2 kept %+v %+v", st.Freshness, st.Manifest.Timestamp)
	}
}

func TestStoreOwnSets(t *testing.T) {
	l := newTestLists(t, 1)
	dir := t.TempDir()
	clock := testClock()
	s := openStore(t, dir, l.trust, clock)
	texts := map[string]string{}
	src := t.TempDir()
	own := func(tag, text string) FieldSet {
		sum := sha256.Sum256([]byte(text))
		set := FieldSet{Tag: tag, Own: true, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(text)), Path: "/rules/v1/x.txt"}
		path := filepath.Join(src, set.SHA256)
		writeFile(t, path, []byte(text))
		texts[set.SHA256] = path
		return set
	}
	office := own("own:office", "cidr:10.0.0.0/8\ncidr:10.1.0.0/16\ncidr:2001:db8::/32\nsuffix:office.example\n")
	empty := own("own:empty", "")
	names := own("own:names", "suffix:a.example\nsuffix:b.example\n")
	manifestSet := FieldSet{Tag: "zz-blocked", SHA256: someSHA, Size: 5}
	refused, err := s.setOwn("n1", []FieldSet{office, empty, names, manifestSet}, texts)
	if err != nil || len(refused) != 0 {
		t.Fatal(err, refused)
	}
	h := s.have("n1").Sets
	if len(h) != 3 || h["own:office"].Kinds != 3 || h["own:empty"].Kinds != 0 || h["own:names"].Kinds != 1 {
		t.Fatalf("have %+v", h)
	}
	if filepath.Base(h["own:office"].Path) != office.SHA256+".srs" || filepath.Base(filepath.Dir(h["own:office"].Path)) != dirOwn {
		t.Errorf("own:office at %s", h["own:office"].Path)
	}
	sets := s.ownSets("n1")
	byTag := map[string]ownSet{}
	for _, o := range sets {
		byTag[o.Tag] = o
	}
	// 10.0.0.0/8 holds 10.1.0.0/16; 2001:db8::/32 is 2^32 networks /64
	if o := byTag["own:office"]; o.Names != 1 || o.Subnets != 3 || o.IPv4 != 1<<24 || o.IPv6 != 1<<32 {
		t.Errorf("own:office %+v", o)
	}
	if got := haveTags(s, "n2"); len(got) != 0 {
		t.Errorf("another node has %v", got)
	}

	// another node with the same text, not fetched: built already
	same := office
	same.Tag = "own:hq"
	if refused, err := s.setOwn("n2", []FieldSet{same}, nil); err != nil || len(refused) != 0 {
		t.Fatal(err, refused)
	}
	if got := haveTags(s, "n2"); !slices.Equal(got, []string{"own:hq"}) {
		t.Fatalf("n2 has %v", got)
	}
	// a set not fetched waits; the others stay
	later := own("own:later", "suffix:later.example\n")
	delete(texts, later.SHA256)
	if refused, err := s.setOwn("n1", []FieldSet{office, later}, texts); err != nil || len(refused) != 0 {
		t.Fatal(err, refused)
	}
	if got := haveTags(s, "n1"); !slices.Equal(got, []string{"own:office"}) {
		t.Fatalf("n1 has %v", got)
	}

	// reopened: the rule-sets are held to what was built
	again := openStore(t, dir, l.trust, clock)
	if got := haveTags(again, "n1"); !slices.Equal(got, []string{"own:office"}) {
		t.Fatalf("reopened, n1 has %v", got)
	}
	path := again.have("n1").Sets["own:office"].Path
	raw := readFile(t, path)
	writeFile(t, path, append(raw, "suffix:evil.example\n"...))
	again = openStore(t, dir, l.trust, clock)
	if got := haveTags(again, "n1"); len(got) != 0 {
		t.Fatalf("a changed rule-set is taken: %v", got)
	}
	if got := haveTags(again, "n2"); len(got) != 0 {
		t.Fatalf("n2's, the same file, is taken: %v", got)
	}
	if alarms := again.status().Alarms; len(alarms) != 2 || alarms[0].Code != AlarmFileRefused {
		t.Errorf("alarms %+v", alarms)
	}

	t.Run("refused", func(t *testing.T) {
		lines := make([]string, MaxOwnSetLines+1)
		for i := range lines {
			lines[i] = fmt.Sprintf("suffix:a%05d.example", i)
		}
		long := own("own:long", strings.Join(lines, "\n")+"\n")
		long.Size = int64(len(strings.Join(lines, "\n")) + 1)
		unsorted := own("own:unsorted", "suffix:b.example\nsuffix:a.example\n")
		upper := own("own:upper", "suffix:A.example\n")
		host := own("own:host", "cidr:192.0.2.1/24\n")
		final := own("own:final", "suffix:a.example")
		sized := own("own:sized", "suffix:a.example\n")
		sized.Size++
		hashed := own("own:hashed", "suffix:hashed.example\n")
		tag := own("own:Bad", "suffix:a.example\n")
		prefixless := own("office", "suffix:a.example\n")
		big := own("own:big", "")
		big.Size = MaxOwnSetSize + 1
		cases := map[string]error{
			long.Tag: ErrFormat, unsorted.Tag: ErrFormat, upper.Tag: ErrFormat, host.Tag: ErrFormat, final.Tag: ErrFormat,
			sized.Tag: ErrFileSize, hashed.Tag: ErrFileHash, tag.Tag: ErrFormat, prefixless.Tag: ErrFormat, big.Tag: ErrTooLarge,
		}
		// the download is other bytes of its size
		writeFile(t, texts[hashed.SHA256], []byte("suffix:hashxd.example\n"))
		sets := []FieldSet{long, unsorted, upper, host, final, sized, hashed, tag, prefixless, big}
		refused, err := s.setOwn("n3", sets, texts)
		if err != nil {
			t.Fatal(err)
		}
		for tag, kind := range cases {
			if !errors.Is(refused[tag], kind) {
				t.Errorf("%s: %v, want %v", tag, refused[tag], kind)
			}
		}
		if got := haveTags(s, "n3"); len(got) != 0 {
			t.Errorf("n3 has %v", got)
		}
		// over the bounds: none
		var many []FieldSet
		for i := 0; i <= MaxOwnSets; i++ {
			many = append(many, own(fmt.Sprintf("own:s%d", i), fmt.Sprintf("suffix:s%d.example\n", i)))
		}
		refused, err = s.setOwn("n3", many, texts)
		if err != nil || len(refused) != len(many) || !errors.Is(refused["own:s0"], ErrTooLarge) {
			t.Fatalf("%d own sets: %v %v", len(many), refused, err)
		}
		if refused, err := s.setOwn("n3", many[:MaxOwnSets], texts); err != nil || len(refused) != 0 || len(haveTags(s, "n3")) != MaxOwnSets {
			t.Fatalf("%d own sets: %v %v", MaxOwnSets, refused, err)
		}
	})
	t.Run("no builder", func(t *testing.T) {
		plain, err := Open(t.TempDir(), l.trust, clock, fakeCheck)
		if err != nil {
			t.Fatal(err)
		}
		refused, err := plain.setOwn("n", []FieldSet{names}, texts)
		if err != nil || !errors.Is(refused[names.Tag], errNoBuilder) {
			t.Fatalf("%v %v", refused, err)
		}
		if got := haveTags(plain, "n"); len(got) != 0 {
			t.Fatalf("have %v", got)
		}
	})
	t.Run("a builder whose set is not its text", func(t *testing.T) {
		liar := Core{Check: fakeCheck, Build: func(w io.Writer, suffixes, cidrs []string) error {
			return fakeBuild(w, suffixes, nil)
		}}
		lying, err := OpenCore(t.TempDir(), l.trust, clock, liar)
		if err != nil {
			t.Fatal(err)
		}
		refused, err := lying.setOwn("n", []FieldSet{office}, texts)
		if err != nil || !errors.Is(refused[office.Tag], ErrFormat) {
			t.Fatalf("%v %v", refused, err)
		}
	})
	t.Run("none left", func(t *testing.T) {
		if refused, err := s.setOwn("n2", nil, nil); err != nil || len(refused) != 0 {
			t.Fatal(err, refused)
		}
		if st := readState(t, dir); st.Own["n2"] != nil {
			t.Errorf("n2's own sets stay: %+v", st.Own["n2"])
		}
	})
}

func TestStoreSettleAndHold(t *testing.T) {
	l := newTestLists(t, 1)
	dir := t.TempDir()
	clock := testClock()
	s := openStore(t, dir, l.trust, clock)
	v1 := l.release(1, srsFile("a.srs", "suffix:a.example"), srsFile("b.srs", "cidr:192.0.2.0/24"))
	mustInstall(t, s, v1, "a.srs", "b.srs")
	h := s.have("n").Sets
	plan := Plan{V: 1, Manifest: 1, Rules: []PlanRule{
		{Set: "a", Action: ActionBlock, State: StateOK, Do: DoReject, Tag: "rules:a", Path: h["a"].Path, Kinds: 1},
		{Set: "b", Action: ActionNode, State: StateOK, Do: DoProxy, Tag: "rules:b", Path: "/elsewhere/b.srs", Kinds: 2},
		{Set: "c", Action: ActionBlock, State: StateWaiting, Do: DoNone, Tag: "rules:c"},
		{Set: "b", Action: ActionDirect, State: StateOK, Do: DoDirect, Tag: "rules:b", Path: h["b"].Path, Kinds: 1},
	}}
	got := s.settle("n", plan)
	if got.Node != "n" || got.Rules[0].Do != DoReject || got.Rules[1].Do != DoNone || got.Rules[1].Path != "" ||
		got.Rules[1].State != StateWaiting || got.Rules[2].Do != DoNone || got.Rules[3].Do != DoNone {
		t.Fatalf("settled %+v", got.Rules)
	}
	if plan.Rules[1].Do != DoProxy {
		t.Error("settle changed the plan given")
	}

	// the files of a running config: held across switches, and past keepFor
	held, err := s.hold("bg", "n", Plan{Rules: []PlanRule{
		{Set: "a", State: StateOK, Do: DoReject, Path: h["a"].Path, Kinds: 1},
		{Set: "b", State: StateOK, Do: DoProxy, Path: h["b"].Path, Kinds: 2},
	}})
	if err != nil || held.Rules[0].Do != DoReject || held.Rules[1].Do != DoProxy {
		t.Fatal(err, held)
	}
	v2 := l.release(2, srsFile("a.srs", "suffix:a2.example"), srsFile("b.srs", "cidr:198.51.100.0/24"))
	mustInstall(t, s, v2, "a.srs", "b.srs")
	clock.pass(keepFor + time.Minute)
	v3 := l.release(3, srsFile("a.srs", "suffix:a3.example"), srsFile("b.srs", "cidr:203.0.113.0/24"))
	mustInstall(t, s, v3, "a.srs", "b.srs")
	clock.pass(keepFor + time.Minute)
	openStore(t, dir, l.trust, clock)
	for _, tag := range []string{"a", "b"} {
		if _, err := os.Stat(h[tag].Path); err != nil {
			t.Fatalf("the held file of %s: %v", tag, err)
		}
	}
	// version 2's, not held, went once kept long enough
	h2 := map[string]string{}
	for _, tag := range []string{"a", "b"} {
		f, _ := v2.m.Find(tag, FormSRS)
		h2[tag] = filepath.Join(dir, filepath.FromSlash(setRel(f.SHA256, FormSRS)))
		if _, err := os.Stat(h2[tag]); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("version 2's %s stays: %v", tag, err)
		}
	}
	// the next config: the held files are those of the new plan; the old ones are let go, kept a while, then gone
	h3 := s.have("n").Sets
	if _, err := s.hold("bg", "n", Plan{Rules: []PlanRule{{Set: "a", State: StateOK, Do: DoReject, Path: h3["a"].Path, Kinds: 1}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(h["a"].Path); err != nil {
		t.Fatalf("let go and removed at once: %v", err)
	}
	clock.pass(keepFor + time.Minute)
	if err := s.release("bg"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(h["a"].Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("version 1's file stays: %v", err)
	}
	if _, err := os.Stat(h3["a"].Path); err != nil {
		t.Fatalf("version 3's file: %v", err)
	}
	if st := readState(t, dir); st.Held != nil {
		t.Errorf("held %v", st.Held)
	}
}

// What a change lets go stays keepFor: a core that started with the plan of before finds its files.
func TestStoreKeepsWhatItLetGo(t *testing.T) {
	l := newTestLists(t, 1)
	dir := t.TempDir()
	clock := testClock()
	s := openStore(t, dir, l.trust, clock)
	v1 := l.release(1, srsFile("a.srs", "suffix:a.example"))
	mustInstall(t, s, v1, "a.srs")
	old := s.have("n").Sets["a"].Path
	v2 := l.release(2, srsFile("a.srs", "suffix:a2.example"))
	mustInstall(t, s, v2, "a.srs")
	clock.pass(keepFor - time.Minute)
	openStore(t, dir, l.trust, clock)
	if _, err := os.Stat(old); err != nil {
		t.Fatalf("gone before keepFor: %v", err)
	}
	clock.pass(2 * time.Minute)
	openStore(t, dir, l.trust, clock)
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stays after keepFor: %v", err)
	}
	// a clock set back far lets it go too
	v3 := l.release(3, srsFile("a.srs", "suffix:a3.example"))
	mustInstall(t, s, v3, "a.srs")
	old = filepath.Join(dir, filepath.FromSlash(setRel(func() string { f, _ := v2.m.Find("a", FormSRS); return f.SHA256 }(), FormSRS)))
	clock.wall = clock.wall.Add(-time.Hour)
	openStore(t, dir, l.trust, clock)
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stays with the clock set back: %v", err)
	}
	// nothing but what the state names, the lock and the state
	st := readState(t, dir)
	named := st.named()
	for _, rel := range storeFiles(t, dir) {
		if rel != stateName && rel != lockName && !named[rel] {
			t.Errorf("%s stays", rel)
		}
	}
}

func TestStoreIncoming(t *testing.T) {
	l := newTestLists(t, 1)
	dir := t.TempDir()
	clock := testClock()
	s := openStore(t, dir, l.trust, clock)
	fresh, err := s.incomingFile()
	if err != nil {
		t.Fatal(err)
	}
	stale, err := s.incomingFile()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(fresh) != filepath.Join(s.dir, dirIncoming) {
		t.Fatalf("%s is not in incoming/", fresh)
	}
	old := time.Now().Add(-incomingAge - time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	openStore(t, dir, l.trust, clock)
	if _, err := os.Stat(fresh); err != nil {
		t.Error("a download of now is gone")
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Error("a download a day old stays")
	}
}

func TestStoreParts(t *testing.T) {
	l := newTestLists(t, 1)
	dir := t.TempDir()
	s := openStore(t, dir, l.trust, testClock())
	type check struct {
		LastOK int64 `json:"last_ok"`
	}
	if err := s.change(func(x *session) error { return x.setPart("check", check{LastOK: 7}) }); err != nil {
		t.Fatal(err)
	}
	var got check
	var ok bool
	other := openStore(t, dir, l.trust, testClock())
	if err := other.read(func(x *session) (err error) { ok, err = x.part("check", &got); return err }); err != nil || !ok || got.LastOK != 7 {
		t.Fatalf("%v %v %+v", err, ok, got)
	}
	if err := s.change(func(x *session) error { return x.setPart("check", nil) }); err != nil {
		t.Fatal(err)
	}
	if err := other.read(func(x *session) (err error) { ok, err = x.part("check", &got); return err }); err != nil || ok {
		t.Fatalf("%v %v", err, ok)
	}
}

func TestStoreOpenNeedsTheCore(t *testing.T) {
	if _, err := Open(t.TempDir(), Trust{Epoch: 1}, testClock(), nil); err == nil {
		t.Error("opened with no check")
	}
	if _, err := OpenCore(t.TempDir(), Trust{Epoch: 1}, nil, fakeCore); err == nil {
		t.Error("opened with no clock")
	}
}

// The server's signed vector through the store: every set with its records, its timestamp confirmed. The core's
// reading of its .srs is libcore/ruleset's test; here the kinds are its texts'.
func TestStoreServerVector(t *testing.T) {
	r := serverVector(t)
	kinds := map[string]int{}
	m, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, nil, Accepted{})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range m.Files {
		files[f.Name] = filepath.Join(r.dir, f.Name)
		if f.Form == FormSRS {
			text, err := parseText(readFile(t, filepath.Join(r.dir, f.Tag+".txt")), 0)
			if err != nil {
				t.Fatal(err)
			}
			kinds[f.SHA256] = ownKinds(len(text.Suffixes), len(text.Prefixes))
		}
	}
	vectorCore := Core{Check: func(path string) (int, error) {
		sum, _, err := sha256File(path)
		if err != nil {
			return 0, err
		}
		k, ok := kinds[sum]
		if !ok {
			return 0, errors.New("not a set of the vector")
		}
		return k, nil
	}}
	clock := &fakeClock{wall: at(vectorSigned), boot: "boot_id:v", elapsed: time.Hour}
	s, err := OpenCore(t.TempDir(), r.trust, clock, vectorCore)
	if err != nil {
		t.Fatal(err)
	}
	if _, refused, err := s.install(r.manifestRaw, r.manifestSigs, nil, SourceGitHub, files); err != nil || len(refused) != 0 {
		t.Fatal(err, refused)
	}
	want := []string{"ads", "country-zz", "global.tracker", "zz-blocked", "zz-inside-only", "zz.bank", "zz.messenger", "zz.news"}
	if got := haveTags(s, "n"); !slices.Equal(got, want) {
		t.Fatalf("have %v", got)
	}
	if _, err := s.offer(r.timestampRaw, r.timestampSig); err != nil {
		t.Fatal(err)
	}
	if err := s.reference(at(vectorSigned + 3600)); err != nil {
		t.Fatal(err)
	}
	if st := s.status(); st.Freshness.State != FreshnessConfirmed || st.Freshness.Expires != vectorExpires || st.Manifest.Version != vectorVersion {
		t.Fatalf("%+v", st)
	}
	// ads and global.tracker are the same bytes: one file
	h := s.have("n").Sets
	if h["ads"].Path != h["global.tracker"].Path {
		t.Errorf("two files of one SHA-256: %s, %s", h["ads"].Path, h["global.tracker"].Path)
	}
}

// A version whose file has the bytes of one still on the disk (kept, or held by a running config) takes that file as
// it is, checked against its own entry, and renames nothing over it.
func TestStoreTakesBackAFileKept(t *testing.T) {
	l := newTestLists(t, 1)
	s := openStore(t, t.TempDir(), l.trust, testClock())
	v1 := l.release(1, srsFile("a.srs", "suffix:a.example"))
	mustInstall(t, s, v1, "a.srs")
	path := s.have("n").Sets["a"].Path
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	mustInstall(t, s, l.release(2, srsFile("a.srs", "suffix:a2.example")), "a.srs")
	v3 := l.release(3, srsFile("a.srs", "suffix:a.example"))
	garbage := filepath.Join(t.TempDir(), "a.srs")
	writeFile(t, garbage, []byte("not the file"))
	if _, refused, err := s.install(v3.raw, v3.sigs, nil, SourceNode, map[string]string{"a.srs": garbage}); err != nil || len(refused) != 0 {
		t.Fatal(err, refused)
	}
	if got := s.have("n").Sets["a"].Path; got != path {
		t.Fatalf("a at %s, not %s", got, path)
	}
	again, err := os.Stat(path)
	if err != nil || !os.SameFile(info, again) {
		t.Fatalf("the file was replaced: %v", err)
	}
}
