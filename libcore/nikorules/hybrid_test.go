package nikorules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"libcore/minisign"
	"libcore/nikosig"
	"libcore/nikosig/nikosigtest"
)

// hybrid-sig-v1 step 1: the ML-DSA-65 signature of manifest.json beside the minisign one.

var (
	listsML = nikosigtest.Derive("nikorules lists")
	otherML = nikosigtest.Derive("nikorules other")
)

// paired is t with ML-DSA-65 keys beside its lists keys, in their order.
func paired(t Trust, keys ...nikosigtest.Key) Trust {
	t.MLDSA = map[string][]nikosig.PublicKey{}
	for i, key := range keys {
		t.MLDSA[KeyID(t.Keys[i])] = []nikosig.PublicKey{key.Pub}
	}
	return t
}

func TestManifestOfBothSignatures(t *testing.T) {
	l := newTestLists(t, 1)
	r := l.release(7)
	comment := manifestComment(1, 7)
	second := seededSigner(3, "second lists key")
	one := paired(l.trust, listsML)
	two := paired(Trust{Epoch: 1, Keys: []minisign.PublicKey{l.lists.key, second.key}}, listsML, otherML)
	good := listsML.Sign(r.raw, comment)
	id, otherID := listsML.Pub.KeyID(), otherML.Pub.KeyID()
	bySecond := []string{second.sign("ED", r.raw, comment)}
	cases := []struct {
		name  string
		trust Trust
		sigs  []string
		mldsa MLDSAFiles
		want  error
	}{
		{"both hold", one, r.sigs, MLDSAFiles{id: good}, nil},
		{"no file", one, r.sigs, nil, nil},
		{"no key pinned, a file that does not hold", l.trust, r.sigs, MLDSAFiles{id: []byte("x")}, nil},
		{"of other bytes", one, r.sigs, MLDSAFiles{id: listsML.Sign([]byte("other"), comment)}, nikosig.ErrSignature},
		{"another comment", one, r.sigs, MLDSAFiles{id: listsML.Sign(r.raw, manifestComment(1, 8))}, nikosig.ErrTrustedComment},
		{"another key's under this name", one, r.sigs, MLDSAFiles{id: otherML.Sign(r.raw, comment)}, nikosig.ErrUnknownKey},
		{"empty", one, r.sigs, MLDSAFiles{id: {}}, nikosig.ErrFormat},
		{"nil under a name is a file, empty", one, r.sigs, MLDSAFiles{id: nil}, nikosig.ErrFormat},
		{"too long", one, r.sigs, MLDSAFiles{id: bytes.Repeat([]byte("a"), nikosig.MaxFileSize+1)}, nikosig.ErrTooLarge},
		{"ML-DSA alone", one, nil, MLDSAFiles{id: good}, ErrSignature},
		{"the second key's pair", two, bySecond, MLDSAFiles{otherID: otherML.Sign(r.raw, comment)}, nil},
		{"the second key, the first one's file under the second's name", two, bySecond, MLDSAFiles{otherID: good}, nikosig.ErrUnknownKey},
		{"the first key's pair does not hold, the second's does", two, append(slices.Clone(r.sigs), bySecond...),
			MLDSAFiles{id: []byte("x"), otherID: otherML.Sign(r.raw, comment)}, nil},
	}
	for _, c := range cases {
		m, err := VerifyManifest(c.trust, r.raw, c.sigs, c.mldsa, Accepted{})
		if c.want == nil {
			if err != nil || m.Version != 7 {
				t.Errorf("%s: %v", c.name, err)
			}
			continue
		}
		if !errors.Is(err, c.want) || !errors.Is(err, ErrSignature) {
			t.Errorf("%s: %v, want %v and ErrSignature", c.name, err, c.want)
		}
	}
	// the reason named is the file's, not that the other lists key is not this signature's
	if _, err := VerifyManifest(two, r.raw, r.sigs, MLDSAFiles{id: {}}, Accepted{}); !errors.Is(err, nikosig.ErrFormat) {
		t.Errorf("the reason: %v", err)
	}
}

// The files a sync takes from the node: a 404 is no file, a failure leaves the manifest for the next sync with no alarm,
// a file that does not hold is an alarm.
func TestSyncTakesThePair(t *testing.T) {
	l := newTestLists(t, 1)
	r := l.release(3, srsFile("ru-blocked.srs", "suffix:blocked.example"))
	trust := paired(l.trust, listsML)
	for _, c := range []struct {
		name   string
		file   []byte
		fails  error
		in     bool
		alarms int
	}{
		{"both", listsML.Sign(r.raw, manifestComment(1, 3)), nil, true, 0},
		{"the node does not hold it", nil, nil, true, 0},
		{"the network failed", nil, errors.New("reset"), false, 0},
		{"does not hold", listsML.Sign(r.raw, manifestComment(1, 4)), nil, false, 1},
		{"empty", []byte{}, nil, false, 1},
	} {
		s := openStore(t, t.TempDir(), trust, testClock())
		src, f := nodeServes(t, l, r, EnforceRule{Set: "ru-blocked", Action: ActionNode})
		name := listsML.Pub.FileName(f.Manifest.Path)
		if c.file != nil {
			src.files[name] = c.file
		}
		src.fails = map[string]error{name: c.fails}
		s.sync(context.Background(), "n1", f, nil, []Source{src})
		if !slices.Contains(src.asked, name) {
			t.Errorf("%s: %s not asked for: %v", c.name, name, src.asked)
		}
		m, _, _, mldsa := s.inUse()
		if (m != nil) != c.in {
			t.Errorf("%s: a manifest in use: %v", c.name, m != nil)
		}
		if m != nil && !bytes.Equal(mldsa[listsML.Pub.KeyID()], c.file) {
			t.Errorf("%s: the file kept is %q", c.name, mldsa[listsML.Pub.KeyID()])
		}
		refused := 0
		for _, code := range alarmCodes(s.Status().Alarms) {
			if strings.HasPrefix(code, AlarmManifestRefused) {
				refused++
			}
		}
		if refused != c.alarms {
			t.Errorf("%s: %d manifest-refused, want %d", c.name, refused, c.alarms)
		}
	}
	// no key pinned: nothing is asked for
	s := openStore(t, t.TempDir(), l.trust, testClock())
	src, f := nodeServes(t, l, r)
	s.sync(context.Background(), "n1", f, nil, []Source{src})
	for _, path := range src.asked {
		if strings.HasSuffix(path, nikosig.Extension) {
			t.Errorf("asked for %s with no key", path)
		}
	}
}

func TestStoreKeepsThePair(t *testing.T) {
	l := newTestLists(t, 1)
	r := l.release(3)
	trust := paired(l.trust, listsML)
	id := listsML.Pub.KeyID()
	good := listsML.Sign(r.raw, manifestComment(1, 3))
	dir := t.TempDir()
	open := func(trust Trust) (*Store, *Manifest) {
		s := openStore(t, dir, trust, testClock())
		m, _, _, _ := s.inUse()
		return s, m
	}
	// installed by a build with no key: the state has no field, and a build with the key reads it
	s, _ := open(l.trust)
	if _, _, err := s.install(r.raw, r.sigs, MLDSAFiles{id: good}, SourceNode, nil); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(filepath.Join(dir, stateName))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(text, []byte(`"mldsa"`)) {
		t.Errorf("a file nobody checked is kept: %s", text)
	}
	s, m := open(trust)
	if m == nil {
		t.Fatal("the state of a build with no key is dropped")
	}
	// the same manifest with its file: added to the one in use, and held again at Open
	if _, _, err := s.install(r.raw, r.sigs, MLDSAFiles{id: good, "0000000000000000": []byte("x")}, SourceNode, nil); err != nil {
		t.Fatal(err)
	}
	if _, m = open(trust); m == nil {
		t.Fatal("the manifest with both is dropped")
	}
	if kept := readState(t, dir).Manifest.MLDSA; len(kept) != 1 || !bytes.Equal(kept[id], good) {
		t.Errorf("kept %d files", len(kept))
	}
	// the file changed on the disk
	st := readState(t, dir)
	st.Manifest.MLDSA[id] = listsML.Sign([]byte("other"), manifestComment(1, 3))
	if text, err = json.Marshal(st); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, stateName), text)
	if _, m = open(trust); m != nil {
		t.Error("a manifest whose ML-DSA-65 file does not hold is in use after Open")
	}
	// refused at the install: nothing changes
	fresh := openStore(t, t.TempDir(), trust, testClock())
	if _, _, err := fresh.install(r.raw, r.sigs, MLDSAFiles{id: {}}, SourceGitHub, nil); !errors.Is(err, nikosig.ErrFormat) {
		t.Errorf("install: %v", err)
	}
	if m, _, _, _ := fresh.inUse(); m != nil {
		t.Error("installed all the same")
	}
}

func TestCheckTakesThePair(t *testing.T) {
	f, l, all := published(t, 2)
	trust := paired(l.trust, listsML)
	name := listsML.Pub.FileName("manifest.json")
	check := func() CheckResult {
		return RunCheck(context.Background(), f.reader(), CheckInput{Trust: trust}, &ghTime{present: at(someSigned)})
	}
	raw := func(n uint64) []byte { return f.files[commitOf(tagOf(n))+"/manifest.json"] }
	// a 404: the minisign signature alone
	if r := check(); r.Install == nil || r.Install.Manifest.SHA256 != all[1].SHA256 || len(r.Install.MLDSA) != 0 {
		t.Fatalf("no file: %+v", r)
	}
	good := listsML.Sign(raw(2), manifestComment(1, 2))
	f.put(commitOf("m1.2"), name, good)
	if r := check(); r.Install == nil || !bytes.Equal(r.Install.MLDSA[listsML.Pub.KeyID()], good) {
		t.Fatalf("both: %+v", r)
	}
	for what, file := range map[string][]byte{
		"empty":    {},
		"too long": bytes.Repeat([]byte("a"), nikosig.MaxFileSize+1),
		"another":  listsML.Sign(raw(1), manifestComment(1, 1)),
	} {
		f.put(commitOf("m1.2"), name, file)
		if r := check(); r.Install != nil && r.Install.Manifest.Version == 2 {
			t.Errorf("%s: version 2 is taken", what)
		}
	}
}

func tagOf(n uint64) string {
	return strings.TrimPrefix(manifestComment(1, n), "niko-routes manifest ")
}
