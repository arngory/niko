package libcore

import (
	"os"
	"path/filepath"
	"testing"
)

// The core gets a root only for a folder it may write in, and through it cannot step outside that folder.
func TestBoxFileManagerOpenRoot(t *testing.T) {
	work := t.TempDir()
	outside := t.TempDir()
	m := &boxFileManager{workDir: work}
	resolved, err := resolvePath(work)
	if err != nil {
		t.Fatal(err)
	}
	m.writable = []string{resolved}

	if _, err := m.OpenRoot(outside); err == nil {
		t.Fatal("a root outside the core's folders was opened")
	}

	inside := filepath.Join(work, "taildrop")
	if err := os.Mkdir(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := m.OpenRoot(inside)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	f, err := root.Create("file")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := os.Symlink(outside, filepath.Join(inside, "out")); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Create(filepath.Join("out", "escaped")); err == nil {
		t.Fatal("a file was created through a link out of the root")
	}
	if _, err := os.Stat(filepath.Join(outside, "escaped")); !os.IsNotExist(err) {
		t.Fatalf("the file outside the root: %v", err)
	}
}
