package nikorules

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// A crash at any step of a change leaves the state before it or the state after it, never a mix: each change below
// is run once whole, its steps counted, then once for each step, cut short there (the change stops, as the process
// would, with nothing cleaned up), and the store opened again must be the one before or the one after, every file it
// names there and whole, nothing else left.

var errCut = errors.New("cut short")

func copyDir(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.Walk(from, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, path)
		target := filepath.Join(to, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		return os.Chtimes(target, info.ModTime(), info.ModTime())
	})
	if err != nil {
		t.Fatal(err)
	}
}

// storeView is what a store is to its users, by paths in its directory.
type storeView struct {
	Accepted  Accepted
	Manifest  StatusManifest
	Have      map[string]string
	Kinds     map[string]int
	Own       []ownSet
	Timestamp int64
	Freshness Freshness
	Held      map[string][]string
}

func viewOf(t *testing.T, s *Store, node string) storeView {
	t.Helper()
	v := storeView{Accepted: s.accepted(), Manifest: s.status().Manifest, Have: map[string]string{}, Kinds: map[string]int{}}
	for tag, set := range s.have(node).Sets {
		rel, err := filepath.Rel(s.dir, set.Path)
		if err != nil {
			t.Fatal(err)
		}
		v.Have[tag], v.Kinds[tag] = filepath.ToSlash(rel), set.Kinds
	}
	v.Own = s.ownSets(node)
	st := newState()
	if _, err := os.Stat(filepath.Join(s.dir, stateName)); err == nil {
		st = readState(t, s.dir)
	}
	if st.Manifest != nil && st.Manifest.Timestamp != nil {
		v.Timestamp = st.Manifest.Timestamp.Signed
	}
	v.Freshness, v.Held = st.Freshness, st.Held
	return v
}

// whole holds a store opened after a crash: nothing refused at the opening (every file the state named was there
// and whole), and nothing on the disk but what the state names or keeps.
func whole(t *testing.T, s *Store) {
	t.Helper()
	if alarms := s.status().Alarms; len(alarms) != 0 {
		t.Errorf("refused at the opening: %+v", alarms)
	}
	st := newState()
	if _, err := os.Stat(filepath.Join(s.dir, stateName)); err == nil {
		st = readState(t, s.dir)
	}
	named := st.named()
	for _, rel := range storeFiles(t, s.dir) {
		if _, kept := st.Keep[rel]; rel == stateName || rel == lockName || named[rel] || kept {
			continue
		}
		t.Errorf("%s left", rel)
	}
	for _, set := range s.have("n1").Sets {
		if _, err := os.Stat(set.Path); err != nil {
			t.Errorf("a set there with no file: %v", err)
		}
	}
}

func TestStoreCrashAtEachStep(t *testing.T) {
	l := newTestLists(t, 1)
	v1 := l.release(1, srsFile("a.srs", "suffix:a.example"), srsFile("b.srs", "cidr:192.0.2.0/24"),
		entriesFile("b.entries.json", "example.b"))
	// b's rule-set the same as version 1's (carried over), its records not (they wait)
	v2 := l.release(2, srsFile("a.srs", "suffix:a2.example"), srsFile("b.srs", "cidr:192.0.2.0/24"),
		entriesFile("b.entries.json", "example.b2"))
	v3 := l.release(3, srsFile("a.srs", "suffix:a3.example"), srsFile("b.srs", "cidr:198.51.100.0/24"),
		entriesFile("b.entries.json", "example.b3"), srsFile("c.srs", "suffix:c.example"))
	src := t.TempDir()
	texts := map[string]string{}
	own := func(tag, text string) FieldSet {
		sum := sha256.Sum256([]byte(text))
		set := FieldSet{Tag: tag, Own: true, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(text))}
		path := filepath.Join(src, set.SHA256)
		writeFile(t, path, []byte(text))
		texts[set.SHA256] = path
		return set
	}
	office := own("own:office", "suffix:office.example\n")
	office2 := own("own:office", "cidr:192.0.2.0/24\nsuffix:office.example\n")
	lab := own("own:lab", "suffix:lab.example\n")
	all := func(r testRelease) map[string]string { return r.files }

	// the base is made at one time, and the store opened then; the change comes later than keepFor, so what the base
	// let go goes in it, and its removals are among the steps cut
	baseClock := func() *fakeClock { return testClock() }
	laterClock := func() *fakeClock {
		c := testClock()
		c.pass(keepFor + time.Minute)
		return c
	}
	openThenLater := func(t *testing.T, dir string) *Store {
		c := testClock()
		s := openStore(t, dir, l.trust, c)
		c.pass(keepFor + time.Minute)
		return s
	}
	empty := func(t *testing.T, dir string) {}
	used := func(t *testing.T, dir string) {
		s := openStore(t, dir, l.trust, baseClock())
		mustInstall(t, s, v1, "a.srs", "b.srs", "b.entries.json")
		if refused, err := s.setOwn("n1", []FieldSet{office}, texts); err != nil || len(refused) != 0 {
			t.Fatal(err, refused)
		}
		if _, err := s.hold("bg", "n1", s.settle("n1", Plan{Rules: []PlanRule{
			{Set: "a", State: StateOK, Do: DoReject, Path: s.have("n1").Sets["a"].Path, Kinds: 1},
		}})); err != nil {
			t.Fatal(err)
		}
		mustInstall(t, s, v2, "a.srs")
		if _, err := s.offer(l.timestamp(v2.m, t0)); err != nil {
			t.Fatal(err)
		}
	}
	changes := []struct {
		name string
		base func(t *testing.T, dir string)
		run  func(s *Store) error
	}{
		{"the first install", empty, func(s *Store) error {
			_, _, err := s.install(v1.raw, v1.sigs, nil, SourceNode, all(v1))
			return err
		}},
		{"a switch of version", used, func(s *Store) error {
			_, _, err := s.install(v3.raw, v3.sigs, nil, SourceNode, all(v3))
			return err
		}},
		{"files of the version in use", used, func(s *Store) error {
			_, _, err := s.install(v2.raw, v2.sigs, nil, SourceGitHub, all(v2))
			return err
		}},
		{"own sets", used, func(s *Store) error {
			_, err := s.setOwn("n1", []FieldSet{office2, lab}, texts)
			return err
		}},
		{"a timestamp", used, func(s *Store) error {
			_, err := s.offer(l.timestamp(v2.m, t0+3600))
			return err
		}},
		{"a Date", used, func(s *Store) error {
			return s.reference(at(t0 + 7200))
		}},
		{"a config's files held", used, func(s *Store) error {
			_, err := s.hold("bg", "n1", Plan{Rules: []PlanRule{
				{Set: "own:office", State: StateOK, Do: DoReject, Path: s.have("n1").Sets["own:office"].Path, Kinds: 1},
			}})
			return err
		}},
	}
	for _, c := range changes {
		t.Run(c.name, func(t *testing.T) {
			base := t.TempDir()
			c.base(t, base)
			fresh := func() string {
				dir := t.TempDir()
				copyDir(t, base, dir)
				return dir
			}
			before := viewOf(t, openStore(t, fresh(), l.trust, laterClock()), "n1")

			dir := fresh()
			s := openThenLater(t, dir)
			var steps []string
			s.cut = func(step string) error {
				steps = append(steps, step)
				return nil
			}
			if err := c.run(s); err != nil {
				t.Fatal(err)
			}
			s.cut = nil
			after := viewOf(t, openStore(t, dir, l.trust, laterClock()), "n1")
			if reflect.DeepEqual(before, after) {
				t.Fatalf("the change changes nothing: %+v", after)
			}
			if len(steps) < 4 {
				t.Fatalf("%d steps: %v", len(steps), steps)
			}

			var asBefore, asAfter int
			for i := range steps {
				dir := fresh()
				s := openThenLater(t, dir)
				n := 0
				s.cut = func(string) error {
					if n++; n == i+1 {
						return errCut
					}
					return nil
				}
				if err := c.run(s); !errors.Is(err, errCut) {
					t.Fatalf("cut at %d (%s): %v", i, steps[i], err)
				}
				again := openStore(t, dir, l.trust, laterClock())
				got := viewOf(t, again, "n1")
				switch {
				case reflect.DeepEqual(got, before):
					asBefore++
				case reflect.DeepEqual(got, after):
					asAfter++
				default:
					t.Errorf("cut at %d (%s): neither before nor after:\n got    %+v\n before %+v\n after  %+v", i, steps[i], got, before, after)
				}
				whole(t, again)
			}
			// the moment of the change is among the steps: the rename of state.json
			if asBefore == 0 || asAfter == 0 {
				t.Errorf("%d cuts left the state before, %d after", asBefore, asAfter)
			}
			t.Logf("%d steps cut: %d before, %d after", len(steps), asBefore, asAfter)
		})
	}
}
