package nikoresolvers

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"testing"

	"libcore/minisign"
)

func verifyFiles(keys Keys, f files) (*Release, error) {
	return Verify(keys, f.tag, f.manifest, f.signature, nil, f.resolvers)
}

func goodList() []byte { return canonical(sampleList()) }

func TestVerifyGood(t *testing.T) {
	epoch0(t)
	f := release(key0, 0, 12, goodList())
	r, err := verifyFiles(testKeys, f)
	if err != nil {
		t.Fatal(err)
	}
	if r.Tag != "r0.12" || r.Epoch != 0 || r.Version != 12 || r.Built != 1764892800 || r.ManifestSHA256 != SHA256Hex(f.manifest) ||
		r.KeyID != KeyID(key0.pub) || len(r.List.Entries) != 6 {
		t.Fatalf("%+v", r)
	}
	// the bytes are kept as they were fetched, to be installed together
	if !bytes.Equal(r.ManifestJSON, f.manifest) || !bytes.Equal(r.Signature, f.signature) || !bytes.Equal(r.ResolversJSON, f.resolvers) {
		t.Fatal("the files are not the ones verified")
	}
	// and read again from them, a release is the same
	again, err := Verify(testKeys, r.Tag, r.ManifestJSON, r.Signature, r.MLDSA, r.ResolversJSON)
	if err != nil || again.ManifestSHA256 != r.ManifestSHA256 {
		t.Fatalf("%v", err)
	}
	if h := r.Held(); h != (Held{Epoch: 0, Version: 12, ManifestSHA256: SHA256Hex(f.manifest)}) {
		t.Fatalf("%+v", h)
	}
	// epoch 1, signed by epoch 1's key
	if _, err := verifyFiles(testKeys, release(key1, 1, 3, goodList())); err != nil {
		t.Fatal(err)
	}
	// the name of the signature file is the key's ID in 16 upper-case hex digits
	if name := SignatureName(key0.pub); len(name) != len("manifest.json.")+16+len(".minisig") || !strings.HasPrefix(name, "manifest.json.") ||
		!strings.HasSuffix(name, ".minisig") || strings.ToUpper(name[14:30]) != name[14:30] {
		t.Fatalf("%s", name)
	}
}

func TestKeyID(t *testing.T) {
	// minisign prints the ID's 8 bytes as a little-endian number
	key := minisign.PublicKey{ID: [8]byte{0xB5, 0x98, 0xED, 0x45, 0x16, 0x55, 0x80, 0x76}}
	if got := KeyID(key); got != "7680551645ED98B5" {
		t.Fatal(got)
	}
}

func TestVerifyRefuses(t *testing.T) {
	epoch0(t)
	good := release(key0, 0, 12, goodList())
	list := goodList()
	for name, c := range map[string]struct {
		keys Keys
		f    files
		want error
	}{
		"a wrong trusted comment": {testKeys, files{tag: "r0.12", manifest: good.manifest, resolvers: list,
			signature: key0.signature("ED", good.manifest, "niko-resolvers manifest r0.13")}, ErrTrustedComment},
		"niko-routes' comment": {testKeys, files{tag: "r0.12", manifest: good.manifest, resolvers: list,
			signature: key0.signature("ED", good.manifest, "niko-routes manifest m0.12")}, ErrTrustedComment},
		"a comment with a space after": {testKeys, files{tag: "r0.12", manifest: good.manifest, resolvers: list,
			signature: key0.signature("ED", good.manifest, "niko-resolvers manifest r0.12 ")}, ErrTrustedComment},
		"no comment": {testKeys, files{tag: "r0.12", manifest: good.manifest, resolvers: list,
			signature: key0.signature("ED", good.manifest, "")}, ErrTrustedComment},
		"the legacy form, whose signature holds": {testKeys, files{tag: "r0.12", manifest: good.manifest, resolvers: list,
			signature: key0.signature("Ed", good.manifest, "niko-resolvers manifest r0.12")}, minisign.ErrLegacy},
		"a signature of other bytes": {testKeys, files{tag: "r0.12", manifest: good.manifest, resolvers: list,
			signature: key0.sign([]byte(`{"v":1}`), "r0.12")}, minisign.ErrSignature},
		"another key's": {testKeys, files{tag: "r0.12", manifest: good.manifest, resolvers: list,
			signature: otherKey.sign(good.manifest, "r0.12")}, minisign.ErrOtherKey},
		"a signature of another epoch's key": {testKeys, files{tag: "r0.12", manifest: good.manifest, resolvers: list,
			signature: key1.sign(good.manifest, "r0.12")}, ErrSignature},
		"no signature": {testKeys, files{tag: "r0.12", manifest: good.manifest, resolvers: list}, ErrSignature},
		"a signature that is not one": {testKeys, files{tag: "r0.12", manifest: good.manifest, resolvers: list,
			signature: []byte("not a signature")}, ErrSignature},
		"an epoch with no key":            {onlyEpoch, release(key1, 1, 12, list), ErrEpoch},
		"a tag with leading zeros":        {testKeys, withManifest(key0, "r0.012", manifestText(list, "version", "12"), list), ErrFormat},
		"the tag r0.08 holding version 8": {testKeys, withManifest(key0, "r0.08", manifestText(list, "version", "8"), list), ErrFormat},
		"a tag with a version of its own": {testKeys, withManifest(key0, "r0.9", manifestText(list, "version", "8"), list), ErrTagMismatch},
		"a tag with another epoch":        {testKeys, withManifest(key0, "r0.8", manifestText(list, "version", "8", "epoch", "1"), list), ErrTagMismatch},
		"a tag of a branch's name":        {testKeys, withManifest(key0, "main", manifestText(list, "version", "8"), list), ErrFormat},
		"version 0":                       {testKeys, withManifest(key0, "r0.0", manifestText(list, "version", "0"), list), ErrFormat},
		"a manifest of another v":         {testKeys, withManifest(key0, "r0.8", manifestText(list, "version", "8", "v", "2"), list), ErrFormat},
		"a manifest not strict":           {testKeys, withManifest(key0, "r0.8", manifestText(list, "version", "8")+"\n", list), ErrFormat},
	} {
		_, err := verifyFiles(c.keys, c.f)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	// the last two of those are the legacy and the comment errors under ErrSignature or alone, as the caller tests
	_, err := verifyFiles(testKeys, files{tag: "r0.12", manifest: good.manifest, resolvers: list,
		signature: key0.signature("Ed", good.manifest, "niko-resolvers manifest r0.12")})
	if !errors.Is(err, ErrSignature) || !errors.Is(err, minisign.ErrLegacy) {
		t.Errorf("legacy: %v", err)
	}
}

func TestVerifyFileChecks(t *testing.T) {
	epoch0(t)
	list := goodList()
	good := release(key0, 0, 12, list)
	// the manifest names another list: the hash, and before it the size
	other := bytes.Replace(list, []byte("MSK-IX"), []byte("MSK-IY"), 1)
	if _, err := Verify(testKeys, good.tag, good.manifest, good.signature, nil, other); !errors.Is(err, ErrFileHash) {
		t.Errorf("a list of the size but another hash: %v", err)
	}
	if _, err := Verify(testKeys, good.tag, good.manifest, good.signature, nil, append(bytes.Clone(list), ' ')); !errors.Is(err, ErrFileSize) {
		t.Errorf("a longer list: %v", err)
	}
	if _, err := Verify(testKeys, good.tag, good.manifest, good.signature, nil, list[:len(list)-1]); !errors.Is(err, ErrFileSize) {
		t.Errorf("a shorter list: %v", err)
	}
	if _, err := Verify(testKeys, good.tag, good.manifest, good.signature, nil, nil); !errors.Is(err, ErrFileSize) {
		t.Errorf("no list: %v", err)
	}
	// a hash that holds of a list that is not strict: the hash is checked before the parse and the parse refuses it
	bad := []byte(`{"also":{},"resolvers":[],"v":1}` + "\n")
	f := release(key0, 0, 12, bad)
	if _, err := verifyFiles(testKeys, f); !errors.Is(err, ErrFormat) {
		t.Errorf("a list with a final newline: %v", err)
	}
}

func TestOversizeFiles(t *testing.T) {
	epoch0(t)
	list := goodList()
	good := release(key0, 0, 12, list)
	// a manifest over 4 KiB is refused before anything of it is read: signed, otherwise right, and the padding is
	// white space, which JSON takes
	padded := string(good.manifest[:len(good.manifest)-1]) + strings.Repeat(" ", MaxManifestSize) + "}"
	f := withManifest(key0, good.tag, padded, list)
	if _, err := verifyFiles(testKeys, f); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a manifest over 4 KiB: %v", err)
	}
	// exactly 4 KiB is taken
	exact := string(good.manifest[:len(good.manifest)-1]) + strings.Repeat(" ", MaxManifestSize-len(good.manifest)) + "}"
	if len(exact) != MaxManifestSize {
		t.Fatalf("%d", len(exact))
	}
	if _, err := verifyFiles(testKeys, withManifest(key0, good.tag, exact, list)); err != nil {
		t.Errorf("a manifest of exactly 4 KiB: %v", err)
	}
	if _, err := DecodeManifest(make([]byte, MaxManifestSize+1), testKeys); !errors.Is(err, ErrTooLarge) {
		t.Errorf("DecodeManifest: %v", err)
	}
	// a signature file over 4 KiB
	long := append(bytes.Clone(good.signature), bytes.Repeat([]byte("\n"), MaxSignatureSize)...)
	if _, err := Verify(testKeys, good.tag, good.manifest, long, nil, list); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a signature over 4 KiB: %v", err)
	}
	// resolvers.json over 1 MiB, and a manifest that says so: refused by its size
	big := bytes.Repeat([]byte(" "), MaxResolversSize+1)
	big[0] = '{'
	big[len(big)-1] = '}'
	if _, err := DecodeList(big); !errors.Is(err, ErrTooLarge) {
		t.Errorf("DecodeList: %v", err)
	}
	if _, err := verifyFiles(testKeys, release(key0, 0, 12, big)); !errors.Is(err, ErrFormat) {
		t.Errorf("a manifest of a file over 1 MiB: %v", err)
	}
	m := string(good.manifest)
	if _, err := verifyFiles(testKeys, withManifest(key0, good.tag, strings.Replace(m, `"size":`+strconv.Itoa(len(list)), `"size":1048577`, 1), list)); !errors.Is(err, ErrFormat) {
		t.Errorf("a size over 1 MiB in the manifest: %v", err)
	}
	// the list handed over is over 1 MiB though its manifest says less: the cap is checked before the hash
	if _, err := Verify(testKeys, good.tag, good.manifest, good.signature, nil, big); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a list over 1 MiB: %v", err)
	}
	// exactly 1 MiB is taken
	exactList := append(bytes.Clone(list[:len(list)-1]), bytes.Repeat([]byte(" "), MaxResolversSize-len(list))...)
	exactList = append(exactList, '}')
	if len(exactList) != MaxResolversSize {
		t.Fatal(len(exactList))
	}
	if _, err := verifyFiles(testKeys, release(key0, 0, 12, exactList)); err != nil {
		t.Errorf("a list of exactly 1 MiB: %v", err)
	}
}

func TestHeldFloor(t *testing.T) {
	epoch0(t)
	good := release(key0, 0, 12, goodList())
	r, _ := verifyFiles(testKeys, good)
	held := r.Held()
	for name, c := range map[string]struct {
		epoch, version uint64
		sha            string
		want           error
	}{
		"a higher version":                    {0, 13, "x", nil},
		"a much higher version":               {0, 1 << 53, "x", nil},
		"a higher epoch with a lower version": {1, 1, "x", nil},
		"a lower version":                     {0, 11, "x", ErrRollback},
		"the version 1":                       {0, 1, "x", ErrRollback},
		"the held one itself":                 {0, 12, r.ManifestSHA256, ErrRollback},
		"the held version, another manifest":  {0, 12, SHA256Hex([]byte("other")), ErrOtherManifest},
	} {
		if err := held.Supersedes(c.epoch, c.version, c.sha); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	// a lower epoch is never taken, whatever its version
	hi := Held{Epoch: 1, Version: 2}
	if err := hi.Supersedes(0, 500, "x"); !errors.Is(err, ErrRollback) {
		t.Errorf("a lower epoch: %v", err)
	}
	if err := (Held{}).Supersedes(0, 1, "x"); err != nil {
		t.Errorf("nothing held: %v", err)
	}
	// the held version when its hash is not known is a rollback and not an event
	if err := (Held{Epoch: 0, Version: 4}).Supersedes(0, 4, "x"); !errors.Is(err, ErrRollback) {
		t.Errorf("%v", err)
	}
	// the embedded snapshot is the floor: the higher of the releases given
	snapshot, _ := verifyFiles(testKeys, release(key0, 0, 20, goodList()))
	if floor := Floor(r, snapshot, nil); floor.Version != 20 || floor.ManifestSHA256 != snapshot.ManifestSHA256 {
		t.Errorf("%+v", floor)
	}
	if floor := Floor(nil, nil); floor != (Held{}) {
		t.Errorf("%+v", floor)
	}
	higherEpoch, _ := verifyFiles(testKeys, release(key1, 1, 1, goodList()))
	if floor := Floor(snapshot, higherEpoch); floor.Epoch != 1 {
		t.Errorf("%+v", floor)
	}
}

func TestEpochZeroIsNoBuilds(t *testing.T) {
	// the default of the package is a build's: nothing a test file did before this one has lowered it
	if lowestEpoch != 1 {
		t.Fatalf("lowestEpoch is %d", lowestEpoch)
	}
	// the table of a build has epoch 1 and the key of the embedded file, and no epoch 0
	keys, err := BuildKeys()
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || len(keys[1]) != 1 || KeyID(keys[1][0].Minisign) != "7680551645ED98B5" || keys.Has(0) || !keys.Has(1) {
		t.Fatalf("%v", keys)
	}
	if got := keys.Epochs(0); len(got) != 1 || got[0] != 1 {
		t.Fatalf("%v", got)
	}
	if got := keys.Epochs(2); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	// a table with a key for epoch 0 is not read for it: even a vector that verifies, signed by that very key
	f := release(key0, 0, 12, goodList())
	if _, err := verifyFiles(testKeys, f); !errors.Is(err, ErrEpoch) {
		t.Errorf("a vector of epoch 0 in a build: %v", err)
	}
	if testKeys.Has(0) || len(testKeys.Epochs(0)) != 1 {
		t.Errorf("%v", testKeys.Epochs(0))
	}
	if _, err := DecodeManifest(f.manifest, testKeys); !errors.Is(err, ErrEpoch) {
		t.Errorf("%v", err)
	}
	// epoch 1 of a table of a build verifies
	if _, err := verifyFiles(testKeys, release(key1, 1, 3, goodList())); err != nil {
		t.Errorf("%v", err)
	}
	// and the same vector is read when a test lowers the epoch, for that test alone
	t.Run("lowered", func(t *testing.T) {
		epoch0(t)
		if _, err := verifyFiles(testKeys, f); err != nil {
			t.Error(err)
		}
	})
	if lowestEpoch != 1 {
		t.Fatal("the lowered epoch is kept")
	}
}
