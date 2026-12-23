package nikorules

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"
)

// Two openers of one directory: Android's UI and its :bg service, two Stores in one process, two daemons. Every
// change and every consistent read is under the file lock, and reads the state from the disk again.

// lockedFor holds the lock of s for d inside a change, saying when it is in and writing "out" in markers when done.
func lockedFor(s *Store, d time.Duration, in func(), markers string) error {
	return s.change(func(x *session) error {
		in()
		time.Sleep(d)
		return os.WriteFile(filepath.Join(markers, "out"), nil, 0o600)
	})
}

func TestStoreTwoOpenersOneProcess(t *testing.T) {
	l := newTestLists(t, 1)
	dir := t.TempDir()
	a := openStore(t, dir, l.trust, testClock())
	b := openStore(t, dir, l.trust, testClock())

	// b waits while a holds the lock
	markers := t.TempDir()
	inside := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- lockedFor(a, 300*time.Millisecond, func() { close(inside) }, markers) }()
	<-inside
	err := b.read(func(x *session) error {
		if _, err := os.Stat(filepath.Join(markers, "out")); err != nil {
			return fmt.Errorf("b read while a held the lock: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// many changes at once from both, in a random order: the accepted version only grows, each change sees the
	// other's, and what is left is whole
	const versions = 24
	releases := make([]testRelease, versions+1)
	for v := 1; v <= versions; v++ {
		releases[v] = l.release(uint64(v), srsFile("a.srs", fmt.Sprintf("suffix:a%d.example", v)),
			srsFile("b.srs", "cidr:192.0.2.0/24"))
	}
	order := rand.Perm(versions)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var failures []error
	for i, v := range order {
		s := a
		if i%2 == 1 {
			s = b
		}
		r := releases[v+1]
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, refused, err := s.install(r.raw, r.sigs, nil, SourceNode, r.files)
			if err == nil && len(refused) > 0 {
				err = fmt.Errorf("refused %v", refused)
			}
			if err == nil {
				// right after it, under the lock again: not below what this one installed
				if acc := s.accepted(); acc.Version < r.m.Version {
					err = fmt.Errorf("accepted %d after %d was installed", acc.Version, r.m.Version)
				}
			}
			if err != nil && !errors.Is(err, ErrRollback) {
				mu.Lock()
				failures = append(failures, err)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	for _, err := range failures {
		t.Error(err)
	}
	for _, s := range []*Store{a, b, openStore(t, dir, l.trust, testClock())} {
		if acc := s.accepted(); acc.Version != versions || acc.SHA256 != releases[versions].m.SHA256 {
			t.Errorf("accepted %+v", acc)
		}
		if st := s.status(); st.Manifest.Version != versions || len(st.Alarms) != 0 {
			t.Errorf("status %+v", st)
		}
		if got := haveTags(s, "n"); !slices.Equal(got, []string{"a", "b"}) {
			t.Errorf("have %v", got)
		}
	}
}

// helperEnv names the store's directory for TestStoreHelperProcess, which then is the second process.
const (
	helperEnv     = "NIKORULES_STORE_HELPER"
	helperModeEnv = "NIKORULES_STORE_HELPER_MODE"
	helperMarkEnv = "NIKORULES_STORE_HELPER_MARKERS"
)

// TestStoreHelperProcess is the other process of TestStoreTwoProcesses; alone it does nothing.
func TestStoreHelperProcess(t *testing.T) {
	dir := os.Getenv(helperEnv)
	if dir == "" {
		t.Skip("the second process of TestStoreTwoProcesses")
	}
	l := newTestLists(t, 1)
	s := openStore(t, dir, l.trust, testClock())
	switch os.Getenv(helperModeEnv) {
	case "hold":
		markers := os.Getenv(helperMarkEnv)
		err := lockedFor(s, 500*time.Millisecond, func() { writeFile(t, filepath.Join(markers, "in"), nil) }, markers)
		if err != nil {
			t.Fatal(err)
		}
	case "install":
		for v := uint64(2); v <= 40; v += 2 {
			installVersion(t, s, l, v)
		}
	default:
		t.Fatal("no mode")
	}
}

// installVersion installs the version v of the two processes' lists, which both make the same.
func installVersion(t *testing.T, s *Store, l *testLists, v uint64) {
	t.Helper()
	r := l.release(v, srsFile("a.srs", fmt.Sprintf("suffix:a%d.example", v)), srsFile("b.srs", "cidr:192.0.2.0/24"))
	_, refused, err := s.install(r.raw, r.sigs, nil, SourceNode, r.files)
	if errors.Is(err, ErrRollback) {
		return
	}
	if err != nil || len(refused) > 0 {
		t.Fatalf("version %d: %v %v", v, err, refused)
	}
	if acc := s.accepted(); acc.Version < v {
		t.Fatalf("accepted %d after %d was installed", acc.Version, v)
	}
}

func helper(t *testing.T, dir, mode, markers string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^TestStoreHelperProcess$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), helperEnv+"="+dir, helperModeEnv+"="+mode, helperMarkEnv+"="+markers)
	return cmd
}

func TestStoreTwoProcesses(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("two processes are tested on Linux")
	}
	l := newTestLists(t, 1)
	dir := t.TempDir()
	s := openStore(t, dir, l.trust, testClock())

	// the other process holds the lock: this one waits
	markers := t.TempDir()
	hold := helper(t, dir, "hold", markers)
	out, err := os.CreateTemp(t.TempDir(), "helper")
	if err != nil {
		t.Fatal(err)
	}
	hold.Stdout, hold.Stderr = out, out
	if err := hold.Start(); err != nil {
		t.Fatal(err)
	}
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(markers, "in")); err == nil {
			break
		}
		if time.Since(start) > 30*time.Second {
			t.Fatal("the other process never took the lock")
		}
	}
	err = s.read(func(x *session) error {
		if _, err := os.Stat(filepath.Join(markers, "out")); err != nil {
			return fmt.Errorf("read while the other process held the lock: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
	if err := hold.Wait(); err != nil {
		t.Fatalf("the other process: %v\n%s", err, readFile(t, out.Name()))
	}

	// both install at once, odd versions here and even there
	install := helper(t, dir, "install", markers)
	output := make(chan []byte, 1)
	go func() {
		b, err := install.CombinedOutput()
		if err != nil {
			b = append(b, err.Error()...)
		} else {
			b = nil
		}
		output <- b
	}()
	for v := uint64(1); v <= 39; v += 2 {
		installVersion(t, s, l, v)
	}
	if failed := <-output; failed != nil {
		t.Fatalf("the other process: %s", failed)
	}
	again := openStore(t, dir, l.trust, testClock())
	if acc := again.accepted(); acc.Version != 40 {
		t.Errorf("accepted %+v", acc)
	}
	if st := again.status(); st.Manifest.Version != 40 || len(st.Alarms) != 0 {
		t.Errorf("status %+v", st)
	}
	if got := haveTags(again, "n"); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("have %v", got)
	}
}
