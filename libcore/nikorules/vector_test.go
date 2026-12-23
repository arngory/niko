package nikorules

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"libcore/minisign"
)

// A release is a version of the lists as a reader fetches it: a directory with manifest.json, its signatures by key
// ID, timestamp.json and its signature, and every file the manifest lists. The one checked here is the server's
// signed vector, testdata/vectors/basic, taken through the order of FORMAT.md §9 and then against each tampering;
// testdata/vectors/refuse is the files the server says a reader must refuse.
//
// Both are of arngory/niko-routes at its commit c4feec2b80b2fc597bf36f904f1f6fabf47ec1d6 (its FORMAT.md §10), copied
// by
//
//	libcore/nikorules/testdata/vectors/pull.sh c4feec2b80b2fc597bf36f904f1f6fabf47ec1d6
//
// which writes the commit into testdata/vectors/README.md; TestVectorsSource holds the two to agree. No version of
// the lists is released yet, so the vectors of epoch 0 are all there is to verify: their trust is made in this file
// and lives in the tests only (epoch_test.go).
type release struct {
	dir          string
	trust        Trust
	manifestRaw  []byte
	manifestSigs []string
	timestampRaw []byte
	timestampSig string
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
}

// loadRelease reads a release as a reader with the trust does: the signatures it looks for are those of its own keys'
// IDs, and one that is not there is a key that did not sign
func loadRelease(t *testing.T, dir string, trust Trust) release {
	t.Helper()
	r := release{dir: dir, trust: trust}
	r.manifestRaw = readFile(t, filepath.Join(dir, "manifest.json"))
	for _, name := range ManifestSignatureNames(trust, "manifest.json") {
		sig, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		r.manifestSigs = append(r.manifestSigs, string(sig))
	}
	if len(r.manifestSigs) == 0 {
		t.Fatalf("%s: none of %v is there", dir, ManifestSignatureNames(trust, "manifest.json"))
	}
	r.timestampRaw = readFile(t, filepath.Join(dir, "timestamp.json"))
	r.timestampSig = string(readFile(t, filepath.Join(dir, "timestamp.json.minisig")))
	return r
}

// The parameters of the server's vector: "epoch 0, version 1 (tag m0.1), issued 1767225600, signed 1767225600,
// expires 1768435200" (FORMAT.md §10).
const (
	vectorCommit  = "c4feec2b80b2fc597bf36f904f1f6fabf47ec1d6"
	vectorEpoch   = 0
	vectorVersion = 1
	vectorIssued  = 1767225600
	vectorSigned  = 1767225600
	vectorExpires = 1768435200
)

// vectorKey is a public key of the vectors (testdata/vectors/basic/keys), held to be the one FORMAT.md §10 names.
func vectorKey(t *testing.T, name, id string) minisign.PublicKey {
	t.Helper()
	key, err := minisign.ParsePublicKey(string(readFile(t, "testdata/vectors/basic/keys/"+name)))
	if err != nil {
		t.Fatal(err)
	}
	if got := KeyID(key); got != id {
		t.Fatalf("%s is the key %s, want %s", name, got, id)
	}
	return key
}

// vectorTrust is the trust FORMAT.md §10 gives a reader's test: "trust keys/TEST-ONLY-lists.pub in epoch 0". It is
// made here, in a _test.go file, and nowhere a build compiles.
func vectorTrust(t *testing.T) Trust {
	t.Helper()
	return Trust{Epoch: vectorEpoch, Keys: []minisign.PublicKey{vectorKey(t, "TEST-ONLY-lists.pub", "2B1864395E91D0CF")}}
}

// serverVector is the server's signed vector as a reader with that trust fetches it.
func serverVector(t *testing.T) release {
	t.Helper()
	return loadRelease(t, "testdata/vectors/basic/expected", vectorTrust(t))
}

// productionListsKey is the lists key of epoch 1 (FORMAT.md §2, keys/lists.pub of arngory/niko-routes)
const productionListsKey = "RWRum4O/s2kjNe/TKJoxUXh8thDtnftKOq9cD46bast5FWEukFYO1Ofc"

// The copy is of the commit this file names: pull.sh wrote it into the README beside the vectors.
func TestVectorsSource(t *testing.T) {
	if readme := string(readFile(t, "testdata/vectors/README.md")); !strings.Contains(readme, "\n    "+vectorCommit+"\n") {
		t.Errorf("testdata/vectors/README.md does not name the commit %s: the vectors and this test are of two commits", vectorCommit)
	}
	// no secret half of a key is carried, a throwaway one either
	err := filepath.WalkDir("testdata", func(path string, d os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(path, ".key") {
			t.Errorf("%s: a secret key in the tree", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The server's vector verifies in the order of FORMAT.md §9, and each tampering makes it fail.
func TestServerVector(t *testing.T) {
	r := serverVector(t)
	m := verifyInOrder(t, r)
	if len(m.Files) != 24 || len(m.FreshnessKeys) != 1 || !m.FreshnessKeys[0].Key.Equal(vectorKey(t, "TEST-ONLY-freshness.pub", "E673646E3FEB25B0").Key) {
		t.Errorf("%d files, the freshness keys %v", len(m.Files), m.FreshnessKeys)
	}
	if f, ok := m.Find("zz-inside-only", FormSRS); !ok || f.Kind != KindInsideOnly || f.Country != "zz" || f.License != "CC-BY-4.0" || f.SRSVersion != 5 {
		t.Errorf("zz-inside-only.srs: %+v %v", f, ok)
	}
	if f, ok := m.Find("cdn-testcdn", FormText); !ok || f.Kind != KindCDN || f.Country != "" {
		t.Errorf("cdn-testcdn.txt: %+v %v", f, ok)
	}
	if _, ok := m.Find("cdn-testcdn", FormSRS); ok {
		t.Error("a cdn set as a rule-set")
	}
	if f, ok := m.Find("global.tracker", FormEntries); !ok || f.Kind != KindAds || f.Country != "" {
		t.Errorf("global.tracker.entries.json: %+v %v", f, ok)
	}
	if f, ok := m.Find("country-zz", FormText); !ok || f.Kind != KindCountry || f.License != "CC-BY-SA-4.0" {
		t.Errorf("country-zz.txt: %+v %v", f, ok)
	}
	if _, ok := m.Find("country-zz", FormEntries); ok {
		t.Error("records of a country's addresses")
	}
	entries, err := ParseEntries(readFile(t, filepath.Join(r.dir, "zz.bank.entries.json")))
	if err != nil || len(entries) != 1 {
		t.Fatalf("%v %v", entries, err)
	}
	e := entries[0]
	if e.ID != "bank" || e.Name != "Example Bank" || len(e.Android) != 1 || e.Android[0].Package != "example.bank.app" ||
		len(e.Android[0].CertSHA256) != 1 || e.Android[0].CertSHA256[0] != strings.Repeat("1", 64) ||
		strings.Join(e.CDN, ",") != "testcdn" || strings.Join(e.CIDR, ",") != "192.0.2.0/25,203.0.113.0/24" ||
		strings.Join(e.CNAME, ",") != "bank.testcdn.example" || strings.Join(e.Suffixes, ",") != "bank-static.example,bank.example" ||
		strings.Join(e.Windows, ",") != "ExampleBank.exe" {
		t.Errorf("%+v", e)
	}
	// "manifest.json.minisig is also published, a byte copy of the first key's signature … No reader depends on it":
	// it is not among the names a reader looks for
	for _, name := range ManifestSignatureNames(r.trust, "manifest.json") {
		if name == "manifest.json.minisig" {
			t.Error("the reader looks for the bare manifest.json.minisig")
		}
	}
	if bare := readFile(t, filepath.Join(r.dir, "manifest.json.minisig")); string(bare) != r.manifestSigs[0] {
		t.Error("manifest.json.minisig is not a byte copy of the key's signature")
	}
	refuseTampering(t, r)
}

// refusal is why a file of testdata/vectors/refuse is refused: the kind of the error and, of a malformed file, the
// words of the rule, so that a file refused by another rule than its README names does not pass for refused.
type refusal struct {
	kind  error
	words string
}

// The reason of each file of testdata/vectors/refuse, as its README gives it (in the comments).
var refusals = map[string]refusal{
	// "any JSON file of a version"
	"manifest-bom":                 {ErrFormat, "a byte order mark"},                // a byte-order mark before the value
	"manifest-invalid-utf8":        {ErrFormat, "not UTF-8"},                        // invalid UTF-8 inside a string
	"manifest-trailing-newline":    {ErrFormat, "1 bytes after the value"},          // a byte (LF) after the top-level value
	"manifest-duplicate-key":       {ErrFormat, `the key "version" twice`},          // "version" twice in one object
	"manifest-uppercase-key":       {ErrFormat, `the key "EPOCH" is not [a-z]`},     // key "EPOCH" does not match [a-z][a-z0-9_]*
	"manifest-key-grammar":         {ErrFormat, `the key "x-y" is not [a-z]`},       // key "x-y" does not match [a-z][a-z0-9_]*
	"manifest-number-exponent":     {ErrFormat, "a fraction or an exponent"},        // number 1e0 is not 0|[1-9][0-9]*
	"manifest-number-fraction":     {ErrFormat, "a fraction or an exponent"},        // number 1.0 is not 0|[1-9][0-9]*
	"manifest-number-negative":     {ErrFormat, "a number with a sign"},             // number -1 is not 0|[1-9][0-9]*
	"manifest-number-leading-zero": {ErrFormat, "the number 01 has a leading zero"}, // number 01 is not 0|[1-9][0-9]*
	"manifest-number-above-2-53":   {ErrFormat, "9007199254740993 is above 2^53"},   // number 2^53+1
	"timestamp-trailing-newline":   {ErrFormat, "1 bytes after the value"},          // a byte (LF) after the top-level value
	// "manifest.json and timestamp.json"
	"manifest-country-null":      {ErrFormat, `"country" is not a string`},              // a known key (country) is null
	"manifest-size-string":       {ErrFormat, `"size" is not an integer`},               // a known key (size) has the wrong type
	"manifest-issued-missing":    {ErrFormat, `"issued" is not an integer`},             // a required key (issued) is missing
	"manifest-v2":                {ErrFormat, "the manifest: v is 2"},                   // v is not 1
	"manifest-version-0":         {ErrFormat, "the manifest: version 0"},                // version below 1
	"manifest-epoch-1":           {ErrEpoch, ""},                                        // epoch 1, not the reader's 0
	"manifest-sha256-upper":      {ErrFormat, "sha256 is not 64 lower-case hex digits"}, // sha256 is not 64 lower-case hex
	"manifest-country-bad":       {ErrFormat, `the country "zzz" is not`},               // country "zzz" is not [a-z]{2}
	"manifest-name-bad":          {ErrFormat, `("ads.srs.txt"): the name is not a tag`}, // name "ads.srs.txt": its tag ends in .srs
	"manifest-freshness-empty":   {ErrFormat, "no freshness keys"},                      // freshness_keys is empty
	"manifest-freshness-not-key": {ErrFormat, "is not a minisign public key"},           // a freshness key that is not a minisign public key
	"manifest-cdn-country":       {ErrFormat, "a cdn file with a country"},              // kind cdn with a country
	"timestamp-expires-not-14d":  {ErrFreshnessSpan, ""},                                // expires is signed + 14 days - 1 s
	"timestamp-expires-short":    {ErrFreshnessSpan, ""},                                // expires is signed + 1 day
	"timestamp-epoch-1":          {ErrEpoch, ""},                                        // epoch 1, not the reader's 0
	"timestamp-signed-0":         {ErrFormat, "the timestamp: signed is 0"},             // signed below 1
	"timestamp-v2":               {ErrFormat, "the timestamp: v is 2"},                  // v is not 1
	// the signature's form and its trusted comment
	"manifest-legacy-signature":       {minisign.ErrLegacy, ""}, // signed in the legacy form (Ed, Ed25519 over the file); only ED is taken
	"manifest-comment-without-epoch":  {ErrTrustedComment, ""},  // trusted comment "niko-routes manifest 1", the form without the epoch
	"timestamp-comment-without-epoch": {ErrTrustedComment, ""},  // trusted comment "niko-routes timestamp 1767225600", the form without the epoch
}

// Every file of the server's refuse vectors is refused, and by the rule its README names: "Every signature is valid
// except that of manifest-legacy-signature, which is in the legacy form, so each refusal is by its rule" (FORMAT.md
// §10). The manifests are signed with the vectors' lists key; the timestamps with their freshness key, and "name
// basic/expected/manifest.json".
func TestRefuseVectors(t *testing.T) {
	const dir = "testdata/vectors/refuse"
	trust := vectorTrust(t)
	basic := serverVector(t)
	m, err := VerifyManifest(trust, basic.manifestRaw, basic.manifestSigs, nil, Accepted{})
	if err != nil {
		t.Fatal(err)
	}

	// the files of the directory, the lines of its README and the reasons above are the same set
	named := map[string]string{}
	for _, line := range strings.Split(string(readFile(t, dir+"/README")), "\n") {
		if file, reason, ok := strings.Cut(line, ".json: "); ok && !strings.HasPrefix(line, "#") {
			named[file] = reason
		}
	}
	listed, err := filepath.Glob(dir + "/*.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != len(named) || len(listed) != len(refusals) || len(listed) < 32 {
		t.Errorf("%d files, %d lines of the README, %d reasons here", len(listed), len(named), len(refusals))
	}

	for _, path := range listed {
		name := strings.TrimSuffix(filepath.Base(path), ".json")
		reason, ok := named[name]
		if !ok {
			t.Errorf("%s: the README gives no reason", name)
		}
		want, ok := refusals[name]
		if !ok {
			t.Errorf("%s (%s): no reason is listed in this test", name, reason)
			continue
		}
		raw, sig := readFile(t, path), string(readFile(t, path+".minisig"))

		// the refusal is not the signature's: it holds, under the key that is to have made it
		key, verify := trust.Keys[0], func() error {
			_, err := VerifyManifest(trust, raw, []string{sig}, nil, Accepted{})
			return err
		}
		if strings.HasPrefix(name, "timestamp-") {
			key, verify = m.FreshnessKeys[0], func() error {
				_, err := VerifyTimestamp(m, raw, sig)
				return err
			}
		} else if !strings.HasPrefix(name, "manifest-") {
			t.Errorf("%s: neither a manifest nor a timestamp", name)
			continue
		}
		_, sigErr := minisign.VerifyPrehashed(key, sig, raw)
		if legacy := want.kind == minisign.ErrLegacy; legacy != errors.Is(sigErr, minisign.ErrLegacy) || !legacy && sigErr != nil {
			t.Errorf("%s: its signature: %v", name, sigErr)
		}

		err := verify()
		if err == nil {
			t.Errorf("%s: TAKEN; a reader must refuse it: %s", name, reason)
			continue
		}
		if !errors.Is(err, want.kind) || !strings.Contains(err.Error(), want.words) {
			t.Errorf("%s: refused, and not for its reason (%s): %v", name, reason, err)
		}
		// a bad signature is the legacy one's alone
		if errors.Is(err, ErrSignature) != (want.kind == minisign.ErrLegacy) {
			t.Errorf("%s: %v", name, err)
		}
		// what a file itself is refused for it is refused for unsigned too, read without trust
		if want.kind == ErrFormat || want.kind == ErrFreshnessSpan {
			if strings.HasPrefix(name, "timestamp-") {
				_, _, err = PeekTimestamp(raw)
			} else {
				_, err = decodeManifest(raw)
			}
			if !errors.Is(err, want.kind) || !strings.Contains(err.Error(), want.words) {
				t.Errorf("%s, read without trust: %v", name, err)
			}
		}
	}

	// and none is taken by a build: under the production key, in its epoch, each is a manifest nobody signed
	production, err := minisign.ParsePublicKey(productionListsKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range listed {
		if !strings.HasPrefix(filepath.Base(path), "manifest-") {
			continue
		}
		_, err := VerifyManifest(Trust{Epoch: 1, Keys: []minisign.PublicKey{production}}, readFile(t, path), []string{string(readFile(t, path+".minisig"))}, nil, Accepted{})
		if !errors.Is(err, ErrSignature) {
			t.Errorf("%s under the production key: %v", path, err)
		}
	}
}

// verifyInOrder takes a release through FORMAT.md §9, steps 1 to 6, and answers its manifest.
func verifyInOrder(t *testing.T, r release) *Manifest {
	t.Helper()
	sum := sha256.Sum256(r.manifestRaw)
	manifestSHA := hex.EncodeToString(sum[:])

	// 1. the timestamp without trust: which manifest it names
	version, named, err := PeekTimestamp(r.timestampRaw)
	if err != nil {
		t.Fatalf("step 1, PeekTimestamp: %v", err)
	}
	if version != vectorVersion || named != manifestSHA {
		t.Fatalf("step 1: the timestamp names version %d, %s; the manifest's bytes are %s", version, named, manifestSHA)
	}

	// 2. that manifest under a built-in lists key: the signature, the trusted comment, the epoch, the version
	m, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, nil, Accepted{})
	if err != nil {
		t.Fatalf("step 2, VerifyManifest: %v", err)
	}
	if m.Epoch != vectorEpoch || m.Version != vectorVersion || m.Issued != vectorIssued || m.SHA256 != manifestSHA {
		t.Errorf("step 2: epoch %d, version %d, issued %d, %s", m.Epoch, m.Version, m.Issued, m.SHA256)
	}

	// 3, 4. the timestamp under a freshness key of this manifest; it names this manifest
	ts, err := VerifyTimestamp(m, r.timestampRaw, r.timestampSig)
	if err != nil {
		t.Fatalf("steps 3 and 4, VerifyTimestamp: %v", err)
	}
	if want := (Timestamp{Epoch: vectorEpoch, Version: vectorVersion, SHA256: manifestSHA, Signed: vectorSigned, Expires: vectorExpires}); *ts != want {
		t.Errorf("steps 3 and 4: %+v, want %+v", *ts, want)
	}

	// 5. every file: its size and SHA-256 as the manifest has them; the manifest lists every file beside it
	listed := map[string]bool{}
	for _, f := range m.Files {
		listed[f.Name] = true
		if err := CheckFile(filepath.Join(r.dir, f.Name), f); err != nil {
			t.Errorf("step 5, %s: %v", f.Name, err)
		}
		if tag, form, ok := SplitName(f.Name); !ok || tag != f.Tag || form != f.Form {
			t.Errorf("%s: tag %q, form %q", f.Name, f.Tag, f.Form)
		}
		if f.Form == FormSRS && f.SRSVersion != 5 {
			t.Errorf("%s: srs_version %d", f.Name, f.SRSVersion)
		}
		if f.Form == FormEntries {
			if _, err := ParseEntries(readFile(t, filepath.Join(r.dir, f.Name))); err != nil {
				t.Errorf("%s: %v", f.Name, err)
			}
		}
	}
	onDisk, err := os.ReadDir(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range onDisk {
		if name := e.Name(); !listed[name] && !strings.HasPrefix(name, "manifest.json") && !strings.HasPrefix(name, "timestamp.json") {
			t.Errorf("%s is beside the manifest and not in it (a kind or a form this reader skipped?)", name)
		}
	}

	// 6. installed: the accepted version is now this one, and the same manifest verifies again against it
	if _, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, nil, Accepted{Version: m.Version, SHA256: m.SHA256}); err != nil {
		t.Errorf("step 6, the accepted manifest again: %v", err)
	}
	if _, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, nil, Accepted{Version: m.Version}); err != nil {
		t.Errorf("step 6, the accepted number alone: %v", err)
	}
	return m
}

// refuseTampering holds that each of these makes a release fail, and as the kind of error it is. None needs a secret
// key: they are what anyone between the lists and the reader can do.
func refuseTampering(t *testing.T, r release) {
	m, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, nil, Accepted{})
	if err != nil {
		t.Fatal(err)
	}
	manifestComment := manifestComment(m.Epoch, m.Version)
	timestampComment := timestampComment(m.Epoch, m.Version, vectorSigned)
	manifestSig := r.manifestSigs[0]
	if !strings.Contains(manifestSig, "trusted comment: "+manifestComment+"\n") || !strings.Contains(r.timestampSig, "trusted comment: "+timestampComment+"\n") {
		t.Fatalf("the trusted comments are not %q and %q", manifestComment, timestampComment)
	}

	t.Run("a flipped bit in the manifest, at every byte", func(t *testing.T) {
		for i := range r.manifestRaw {
			changed := bytes.Clone(r.manifestRaw)
			changed[i] ^= 1
			if _, err := VerifyManifest(r.trust, changed, r.manifestSigs, nil, Accepted{}); !errors.Is(err, ErrSignature) {
				t.Fatalf("byte %d: %v", i, err)
			}
		}
		// and a byte added or cut at its end
		for _, changed := range [][]byte{append(bytes.Clone(r.manifestRaw), '\n'), r.manifestRaw[:len(r.manifestRaw)-1]} {
			if _, err := VerifyManifest(r.trust, changed, r.manifestSigs, nil, Accepted{}); !errors.Is(err, ErrSignature) {
				t.Fatalf("%d bytes: %v", len(changed), err)
			}
		}
	})
	t.Run("a flipped bit in the timestamp, at every byte", func(t *testing.T) {
		for i := range r.timestampRaw {
			changed := bytes.Clone(r.timestampRaw)
			changed[i] ^= 1
			if _, err := VerifyTimestamp(m, changed, r.timestampSig); !errors.Is(err, ErrSignature) {
				t.Fatalf("byte %d: %v", i, err)
			}
		}
		if _, err := VerifyTimestamp(m, append(bytes.Clone(r.timestampRaw), '\n'), r.timestampSig); !errors.Is(err, ErrSignature) {
			t.Fatalf("a newline added: %v", err)
		}
	})
	t.Run("a flipped bit in a file at every byte, a byte added, a byte cut", func(t *testing.T) {
		dir := t.TempDir()
		for _, f := range m.Files {
			content := readFile(t, filepath.Join(r.dir, f.Name))
			path := filepath.Join(dir, f.Name)
			for i := range content {
				changed := bytes.Clone(content)
				changed[i] ^= 1
				writeFile(t, path, changed)
				if err := CheckFile(path, f); !errors.Is(err, ErrFileHash) {
					t.Fatalf("%s, byte %d: %v", f.Name, i, err)
				}
			}
			writeFile(t, path, append(bytes.Clone(content), 0))
			if err := CheckFile(path, f); !errors.Is(err, ErrFileSize) {
				t.Fatalf("%s, a byte added: %v", f.Name, err)
			}
			if len(content) > 0 {
				writeFile(t, path, content[:len(content)-1])
				if err := CheckFile(path, f); !errors.Is(err, ErrFileSize) {
					t.Fatalf("%s, a byte cut: %v", f.Name, err)
				}
			}
			writeFile(t, path, content)
			if err := CheckFile(path, f); err != nil {
				t.Fatalf("%s as it is: %v", f.Name, err)
			}
		}
		// one file under another's name
		bank, _ := m.Find("zz.bank", FormSRS)
		if err := CheckFile(filepath.Join(r.dir, "zz-blocked.srs"), bank); !errors.Is(err, ErrFileSize) && !errors.Is(err, ErrFileHash) {
			t.Fatalf("zz-blocked.srs as zz.bank.srs: %v", err)
		}
		if err := CheckFile(filepath.Join(dir, "no-such-file"), bank); err == nil {
			t.Fatal("a file that is not there")
		}
	})
	t.Run("the production key", func(t *testing.T) {
		key, err := minisign.ParsePublicKey(productionListsKey)
		if err != nil {
			t.Fatal(err)
		}
		// in the release's epoch, and as a build has it, in epoch 1
		for _, epoch := range []uint64{m.Epoch, 1} {
			production := Trust{Epoch: epoch, Keys: []minisign.PublicKey{key}}
			if _, err := VerifyManifest(production, r.manifestRaw, r.manifestSigs, nil, Accepted{}); !errors.Is(err, ErrSignature) {
				t.Fatalf("epoch %d: %v", epoch, err)
			}
		}
	})
	t.Run("the trust of epoch 1", func(t *testing.T) {
		epoch1 := Trust{Epoch: 1, Keys: r.trust.Keys}
		if _, err := VerifyManifest(epoch1, r.manifestRaw, r.manifestSigs, nil, Accepted{}); !errors.Is(err, ErrEpoch) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("no key, no signature", func(t *testing.T) {
		if _, err := VerifyManifest(Trust{Epoch: m.Epoch}, r.manifestRaw, r.manifestSigs, nil, Accepted{}); !errors.Is(err, ErrSignature) {
			t.Fatalf("no key: %v", err)
		}
		if _, err := VerifyManifest(r.trust, r.manifestRaw, nil, nil, Accepted{}); !errors.Is(err, ErrSignature) {
			t.Fatalf("no signature: %v", err)
		}
		if _, err := VerifyManifest(r.trust, r.manifestRaw, []string{""}, nil, Accepted{}); !errors.Is(err, ErrSignature) {
			t.Fatalf("an empty signature: %v", err)
		}
		if _, err := VerifyTimestamp(nil, r.timestampRaw, r.timestampSig); !errors.Is(err, ErrSignature) {
			t.Fatalf("no manifest: %v", err)
		}
	})
	t.Run("a swapped trusted comment", func(t *testing.T) {
		// the comment rewritten: its signature no longer holds
		for name, sig := range map[string]string{
			"another version":  strings.Replace(manifestSig, manifestComment, manifestComment+"0", 1),
			"another epoch":    strings.Replace(manifestSig, fmt.Sprintf("m%d.", m.Epoch), fmt.Sprintf("m%d.", m.Epoch+1), 1),
			"a space after":    strings.Replace(manifestSig, manifestComment, manifestComment+" ", 1),
			"the timestamp's":  strings.Replace(manifestSig, manifestComment, timestampComment, 1),
			"none":             strings.Replace(manifestSig, manifestComment, "", 1),
			"another's, whole": swapComment(manifestSig, r.timestampSig),
		} {
			if _, err := VerifyManifest(r.trust, r.manifestRaw, []string{sig}, nil, Accepted{}); !errors.Is(err, ErrTrustedComment) {
				t.Errorf("the manifest, %s: %v", name, err)
			}
		}
		for name, sig := range map[string]string{
			"another time":     strings.Replace(r.timestampSig, timestampComment, timestampComment+"0", 1),
			"another version":  strings.Replace(r.timestampSig, fmt.Sprintf(".%d ", m.Version), fmt.Sprintf(".%d ", m.Version+1), 1),
			"the manifest's":   strings.Replace(r.timestampSig, timestampComment, manifestComment, 1),
			"another's, whole": swapComment(r.timestampSig, manifestSig),
		} {
			if _, err := VerifyTimestamp(m, r.timestampRaw, sig); !errors.Is(err, ErrTrustedComment) {
				t.Errorf("the timestamp, %s: %v", name, err)
			}
		}
	})
	t.Run("one file's signature for the other", func(t *testing.T) {
		// the lists key does not sign timestamps, the freshness key does not sign manifests
		if _, err := VerifyManifest(r.trust, r.manifestRaw, []string{r.timestampSig}, nil, Accepted{}); !errors.Is(err, ErrSignature) {
			t.Errorf("the manifest under the timestamp's signature: %v", err)
		}
		if _, err := VerifyTimestamp(m, r.timestampRaw, manifestSig); !errors.Is(err, ErrSignature) {
			t.Errorf("the timestamp under the manifest's signature: %v", err)
		}
		// nor is a timestamp a manifest for one who trusts the freshness key
		freshness := Trust{Epoch: m.Epoch, Keys: m.FreshnessKeys}
		if _, err := VerifyManifest(freshness, r.timestampRaw, []string{r.timestampSig}, nil, Accepted{}); err == nil {
			t.Error("a timestamp taken for a manifest")
		}
	})
	t.Run("a timestamp naming another manifest", func(t *testing.T) {
		// the manifest the client holds, had it another hash, number or epoch: the signature still holds under its
		// freshness key, and what it names is not this
		other := *m
		other.SHA256 = strings.Repeat("0", 64)
		if _, err := VerifyTimestamp(&other, r.timestampRaw, r.timestampSig); !errors.Is(err, ErrTimestampManifest) {
			t.Errorf("another hash: %v", err)
		}
		other = *m
		other.Version++
		if _, err := VerifyTimestamp(&other, r.timestampRaw, r.timestampSig); !errors.Is(err, ErrTimestampManifest) {
			t.Errorf("another version: %v", err)
		}
		other = *m
		other.Epoch++
		if _, err := VerifyTimestamp(&other, r.timestampRaw, r.timestampSig); !errors.Is(err, ErrEpoch) {
			t.Errorf("another epoch: %v", err)
		}
	})
	t.Run("the accepted version above the manifest's", func(t *testing.T) {
		if _, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, nil, Accepted{Version: m.Version + 1}); !errors.Is(err, ErrRollback) {
			t.Errorf("%v", err)
		}
		if _, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, nil, Accepted{Version: MaxVersion}); !errors.Is(err, ErrRollback) {
			t.Errorf("2^53: %v", err)
		}
	})
	t.Run("the accepted version with another hash", func(t *testing.T) {
		accepted := Accepted{Version: m.Version, SHA256: strings.Repeat("0", 64)}
		_, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, nil, accepted)
		if !errors.Is(err, ErrOtherManifest) {
			t.Errorf("%v", err)
		}
		if errors.Is(err, ErrRollback) || errors.Is(err, ErrSignature) {
			t.Errorf("an error kind of its own, not %v", err)
		}
		// said only of a manifest a lists key signed: the same bytes with a bit flipped are a bad signature
		changed := bytes.Clone(r.manifestRaw)
		changed[len(changed)/2] ^= 1
		if _, err := VerifyManifest(r.trust, changed, r.manifestSigs, nil, accepted); !errors.Is(err, ErrSignature) || errors.Is(err, ErrOtherManifest) {
			t.Errorf("not signed: %v", err)
		}
	})
	t.Run("over the limits", func(t *testing.T) {
		if _, err := VerifyManifest(r.trust, make([]byte, MaxManifestSize+1), r.manifestSigs, nil, Accepted{}); !errors.Is(err, ErrTooLarge) {
			t.Errorf("a manifest over 1 MiB: %v", err)
		}
		if _, err := VerifyTimestamp(m, make([]byte, MaxTimestampSize+1), r.timestampSig); !errors.Is(err, ErrTooLarge) {
			t.Errorf("a timestamp over 4 KiB: %v", err)
		}
		if _, _, err := PeekTimestamp(make([]byte, MaxTimestampSize+1)); !errors.Is(err, ErrTooLarge) {
			t.Errorf("a timestamp over 4 KiB, peeked: %v", err)
		}
	})
	t.Run("a signature file not as minisign writes it", func(t *testing.T) {
		for name, change := range map[string]func(string) string{
			"Windows' line ends":      func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") },
			"no line feed at the end": func(s string) string { return strings.TrimSuffix(s, "\n") },
			"a line after":            func(s string) string { return s + "\n" },
			"a line before":           func(s string) string { return "\n" + s },
			"a space after":           func(s string) string { return s + " " },
		} {
			if _, err := VerifyManifest(r.trust, r.manifestRaw, []string{change(manifestSig)}, nil, Accepted{}); !errors.Is(err, ErrSignature) {
				t.Errorf("the manifest's, %s: %v", name, err)
			}
			if _, err := VerifyTimestamp(m, r.timestampRaw, change(r.timestampSig)); !errors.Is(err, ErrSignature) {
				t.Errorf("the timestamp's, %s: %v", name, err)
			}
		}
	})
}

// swapComment is the signature file sig with the trusted comment and the global signature of from
func swapComment(sig, from string) string {
	a, b := strings.Split(sig, "\n"), strings.Split(from, "\n")
	return strings.Join([]string{a[0], a[1], b[2], b[3], ""}, "\n")
}
