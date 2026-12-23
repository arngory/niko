package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"libcore/gittags/gittagstest"
	"libcore/nikoresolvers"
	"libcore/resolverlists"
	"libcore/resolverlists/resolverstest"
)

func list() []byte {
	return []byte(`{"also":{},"resolvers":[],"v":1}`)
}

func checker(s *gittagstest.Server) nikoresolvers.Checker {
	return nikoresolvers.Checker{
		Client: s.Client(), Keys: resolverstest.Keys, Repository: s.Repository, GitBase: s.URL, RawBase: s.URL,
	}
}

func TestNoPinNoSnapshotAndNoRequest(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, ".gitkeep")
	os.WriteFile(keep, nil, 0o644)
	// the leftovers of an earlier build go; the directory's own file stays
	for _, name := range []string{"tag", "manifest.json", "resolvers.json", "manifest.json.0123456789ABCDEF.minisig",
		"manifest.json.0123456789abcdef.mldsa65"} {
		os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644)
	}
	s := gittagstest.New(t)
	// no client of its own: with no pin nothing is asked, so an offline build is as good as before
	if err := run(context.Background(), dir, "", "", nikoresolvers.Checker{GitBase: s.URL}); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != ".gitkeep" {
		t.Fatalf("%v", entries)
	}
	if v2, v0, raw := s.Hits(); v2+v0+raw != 0 {
		t.Fatal("asked a server with no pin")
	}
	// a hash with no tag is a half pin
	if err := run(context.Background(), dir, "", "ab", nikoresolvers.Checker{}); err == nil {
		t.Fatal("a hash alone")
	}
}

func TestThePinnedReleaseIsEmbeddedAndReadsBack(t *testing.T) {
	s := gittagstest.New(t)
	f := resolverstest.Release(4, list())
	f.Publish(s)
	dir := t.TempDir()
	if err := run(context.Background(), dir, f.Tag, f.ManifestSHA256(), checker(s)); err != nil {
		t.Fatal(err)
	}
	r, err := resolverlists.ReadSnapshot(os.DirFS(dir), resolverstest.Keys)
	if err != nil || r.Tag != "r1.4" || r.ManifestSHA256 != f.ManifestSHA256() {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestBothSignaturesAreEmbedded(t *testing.T) {
	s := gittagstest.New(t)
	f := resolverstest.Release(4, list()).Hybrid()
	f.Publish(s)
	dir := t.TempDir()
	c := checker(s)
	c.Keys = resolverstest.HybridKeys
	if err := run(context.Background(), dir, f.Tag, f.ManifestSHA256(), c); err != nil {
		t.Fatal(err)
	}
	r, err := resolverlists.ReadSnapshot(os.DirFS(dir), resolverstest.HybridKeys)
	if err != nil || r.MLDSAKeyID != resolverstest.MLKey.Pub.KeyID() {
		t.Fatalf("%+v %v", r, err)
	}
	// and the next build with no pin leaves none of it
	if err := run(context.Background(), dir, "", "", c); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("%v", entries)
	}
}

func TestAReleaseThatIsNotThePinnedWritesNothing(t *testing.T) {
	s := gittagstest.New(t)
	f := resolverstest.Release(4, list())
	f.Publish(s)
	other := resolverstest.Release(4, []byte(`{"also":{},"resolvers":[],"v":1,"x":0}`))
	for name, c := range map[string]struct{ tag, sum string }{
		"another manifest": {f.Tag, other.ManifestSHA256()},
		"no hash":          {f.Tag, ""},
		"no such tag":      {"r1.9", f.ManifestSHA256()},
		"not a tag":        {"main", f.ManifestSHA256()},
	} {
		dir := t.TempDir()
		if err := run(context.Background(), dir, c.tag, c.sum, checker(s)); err == nil {
			t.Errorf("%s: pinned and taken", name)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("%s: %v written", name, entries)
		}
	}
	// signed by a key the table does not hold: refused, and the table is the build's own unless a test gives one
	dir := t.TempDir()
	c := checker(s)
	c.Keys = nikoresolvers.Keys{1: {{Minisign: resolverstest.Derive("another").Pub}}}
	if err := run(context.Background(), dir, f.Tag, f.ManifestSHA256(), c); err == nil {
		t.Fatal("another key")
	}
}
