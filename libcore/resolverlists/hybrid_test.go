package resolverlists

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"libcore/nikoresolvers"
	"libcore/nikosig"
	"libcore/nikosig/nikosigtest"
	"libcore/resolverlists/resolverstest"
)

var hybridKeys = resolverstest.HybridKeys

func TestTheStoreKeepsBothSignatures(t *testing.T) {
	s, publish := fake(t)
	publish(release(1, list()).Hybrid())
	dir := t.TempDir()
	m := New(dir, hybridKeys, nil)
	m.Point(s.Repository, s.URL, s.URL)
	if report, err := m.Check(context.Background(), s.Client(), true); err != nil || report.Installed == nil || report.Installed.MLDSA == nil {
		t.Fatalf("%+v %v", report, err)
	}
	r, err := load(dir, hybridKeys)
	if err != nil || r == nil || r.MLDSAKeyID != resolverstest.MLKey.Pub.KeyID() {
		t.Fatalf("%+v %v", r, err)
	}
	// verified again on the way back, both of them
	path := filepath.Join(dir, currentFile)
	raw, _ := os.ReadFile(path)
	var kept stored
	if err := json.Unmarshal(raw, &kept); err != nil {
		t.Fatal(err)
	}
	kept.MLDSA[len(kept.MLDSA)-100] ^= 1
	changed, _ := json.Marshal(kept)
	os.WriteFile(path, changed, 0o600)
	if r, err := load(dir, hybridKeys); err == nil || r != nil {
		t.Fatalf("a changed file: %+v %v", r, err)
	}
}

// A release stored by a build before the key was pinned has no "mldsa": it reads as one with no such file, and the app's
// update does not lose the list.
func TestTheStoreOfAnOlderBuildReads(t *testing.T) {
	dir := t.TempDir()
	r, err := ReadSnapshot(release(1, list()).Hybrid().Snapshot(), keys)
	if err != nil || r.MLDSA != nil {
		t.Fatalf("%+v %v", r, err)
	}
	if err := save(dir, r); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, currentFile))
	if bytes.Contains(raw, []byte(`"mldsa"`)) {
		t.Fatal("a field for no file")
	}
	if r, err := load(dir, hybridKeys); err != nil || r == nil || r.Tag != "r1.1" {
		t.Fatalf("%+v %v", r, err)
	}
}

// Another ML-DSA-65 key pinned in the place of the one the held release was signed with: the release stays, on its
// minisign signature, until the next check.
func TestTheStoreOutlivesAChangedKey(t *testing.T) {
	dir := t.TempDir()
	r, err := ReadSnapshot(release(1, list()).Hybrid().Snapshot(), hybridKeys)
	if err != nil || r.MLDSA == nil {
		t.Fatalf("%+v %v", r, err)
	}
	if err := save(dir, r); err != nil {
		t.Fatal(err)
	}
	other := nikoresolvers.Keys{}
	for epoch, signers := range hybridKeys {
		for _, signer := range signers {
			signer.MLDSA = []nikosig.PublicKey{nikosigtest.Derive("resolverlists, the next key").Pub}
			other[epoch] = append(other[epoch], signer)
		}
	}
	if r, err := load(dir, other); err != nil || r == nil || r.Tag != "r1.1" || r.MLDSA != nil {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestReadSnapshotOfBothSignatures(t *testing.T) {
	name := nikoresolvers.MLDSASignatureName(resolverstest.MLKey.Pub)
	f := release(3, list()).Hybrid()
	if r, err := ReadSnapshot(f.Snapshot(), hybridKeys); err != nil || r.MLDSAKeyID != resolverstest.MLKey.Pub.KeyID() {
		t.Fatalf("%+v %v", r, err)
	}
	if r, err := ReadSnapshot(release(3, list()).Snapshot(), hybridKeys); err != nil || r.MLDSA != nil {
		t.Fatalf("no file: %+v %v", r, err)
	}
	for what, data := range map[string][]byte{"changed": append([]byte("x"), f.MLDSA...), "empty": {}, "nil": nil} {
		m := f.Snapshot().(fstest.MapFS)
		m[name] = &fstest.MapFile{Data: data}
		if r, err := ReadSnapshot(m, hybridKeys); err == nil || r != nil {
			t.Errorf("%s: %+v %v", what, r, err)
		}
	}
}
