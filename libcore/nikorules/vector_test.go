package nikorules

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"libcore/minisign"
)

// A release is a version of the lists as a reader fetches it: a directory with manifest.json, its signatures by key
// ID, timestamp.json and its signature, and every file the manifest lists. Two are checked the same way, in the order
// of FORMAT.md §9 and then against each tampering: one this test makes and signs itself with throwaway keys, and the
// server's signed vector (testdata/vectors, copied by its pull.sh).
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

// The parameters of the server's vector (FORMAT.md §10), which the test's own release takes too.
const (
	vectorEpoch   = 0
	vectorVersion = 1
	vectorIssued  = 1767225600
	vectorSigned  = 1767225600
)

// selfMadeRelease writes and signs a release with keys made here: epoch 0, version 1, the sets of a country zz in
// their three forms, a set bound to no country, a country's addresses, a CDN's ranges.
func selfMadeRelease(t *testing.T) (release, signer, signer) {
	t.Helper()
	lists, fresh := newSigner(t, 1), newSigner(t, 2)
	dir := t.TempDir()
	records := `[{"android":[{"cert_sha256":["` + strings.Repeat("1", 64) + `"],"package":"example.bank.app"}],"cdn":["testcdn"],` +
		`"cidr":["192.0.2.0/25"],"cname":["bank.testcdn.example"],"id":"bank","name":"Example Bank",` +
		`"suffixes":["bank.example"],"windows":["ExampleBank.exe"]}]`
	type made struct{ name, kind, form, country, license, content string }
	files := []made{
		{"ads.entries.json", "ads", "entries", "", "CC0-1.0", `[{"android":[],"cdn":[],"cidr":[],"cname":[],"id":"tracker","name":"Example Tracker","suffixes":["tracker.example"],"windows":[]}]`},
		{"ads.srs", "ads", "srs", "", "CC0-1.0", "SRS\x05 a rule-set's bytes: the reader hashes them and parses nothing"},
		{"ads.txt", "ads", "text", "", "CC0-1.0", "suffix:tracker.example\n"},
		{"cdn-testcdn.txt", "cdn", "text", "", "CC0-1.0", "cidr:198.51.100.0/24\ncidr:2001:db8:cd::/48\n"},
		{"country-zz.srs", "country", "srs", "zz", "CC-BY-SA-4.0", "SRS\x05 country zz"},
		{"country-zz.txt", "country", "text", "zz", "CC-BY-SA-4.0", "cidr:203.0.113.0/24\n"},
		{"zz-blocked.srs", "blocked", "srs", "zz", "CC0-1.0", "SRS\x05 zz blocked"},
		{"zz-blocked.txt", "blocked", "text", "zz", "CC0-1.0", ""},
		{"zz-inside-only.entries.json", "inside-only", "entries", "zz", "CC-BY-4.0", records},
		{"zz-inside-only.srs", "inside-only", "srs", "zz", "CC-BY-4.0", "SRS\x05 zz inside only"},
		{"zz-inside-only.txt", "inside-only", "text", "zz", "CC-BY-4.0", "cidr:192.0.2.0/25\nsuffix:bank.example\n"},
		{"zz.bank.entries.json", "inside-only", "entries", "zz", "CC-BY-4.0", records},
		{"zz.bank.srs", "inside-only", "srs", "zz", "CC-BY-4.0", "SRS\x05 zz inside only"},
	}
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	listed := make([]string, 0, len(files))
	for _, f := range files {
		writeFile(t, filepath.Join(dir, f.name), []byte(f.content))
		sum := sha256.Sum256([]byte(f.content))
		entry := map[string]string{
			"form": `"` + f.form + `"`, "kind": `"` + f.kind + `"`, "license": `"` + f.license + `"`, "name": `"` + f.name + `"`,
			"sha256": `"` + hex.EncodeToString(sum[:]) + `"`, "size": fmt.Sprint(len(f.content)),
		}
		if f.country != "" {
			entry["country"] = `"` + f.country + `"`
		}
		if f.form == "srs" {
			entry["srs_version"] = "5"
		}
		listed = append(listed, keyed(entry, nil))
	}
	manifest := []byte(keyed(map[string]string{
		"epoch": fmt.Sprint(vectorEpoch), "files": "[" + strings.Join(listed, ",") + "]", "freshness_keys": `["` + fresh.text() + `"]`,
		"issued": fmt.Sprint(vectorIssued), "v": "1", "version": fmt.Sprint(vectorVersion),
	}, nil))
	sum := sha256.Sum256(manifest)
	timestamp := []byte(fmt.Sprintf(`{"epoch":%d,"expires":%d,"manifest":{"sha256":"%s","version":%d},"signed":%d,"v":1}`,
		vectorEpoch, vectorSigned+fortnight, hex.EncodeToString(sum[:]), vectorVersion, vectorSigned))
	trust := Trust{Epoch: vectorEpoch, Keys: []minisign.PublicKey{lists.key}}
	writeFile(t, filepath.Join(dir, "manifest.json"), manifest)
	writeFile(t, filepath.Join(dir, ManifestSignatureNames(trust, "manifest.json")[0]),
		[]byte(lists.sign("ED", manifest, manifestComment(vectorEpoch, vectorVersion))))
	// the copy for people, which no reader looks for: signed here with a comment no reader would take
	writeFile(t, filepath.Join(dir, "manifest.json.minisig"), []byte(lists.sign("ED", manifest, "a copy for people")))
	writeFile(t, filepath.Join(dir, "timestamp.json"), timestamp)
	writeFile(t, filepath.Join(dir, "timestamp.json.minisig"),
		[]byte(fresh.sign("ED", timestamp, timestampComment(vectorEpoch, vectorVersion, vectorSigned))))
	return loadRelease(t, dir, trust), lists, fresh
}

// vectorAwaited is why the server's vector is not checked yet. Take the skip out with the copy of the re-cut vector
// (testdata/vectors/README.md): until then nothing here passes on the superseded bytes of 55a1e98.
const vectorAwaited = "the server's vector is awaited: arngory/niko-routes is cutting it again for the format " +
	"decisions of 2026-12-05 (a signature file per key ID, the trusted comments with the tag's name, epoch in " +
	"timestamp.json); the vector of its commit 55a1e98 does not verify under them and is not copied. When the " +
	"commit is announced: libcore/nikorules/testdata/vectors/pull.sh <commit>, then delete this skip"

// serverVector is the server's signed vector, trusted as FORMAT.md §10 says: "trust keys/TEST-ONLY-lists.pub in epoch
// 0". That trust is made here, in a _test.go file, and nowhere a build compiles.
func serverVector(t *testing.T) release {
	t.Helper()
	t.Skip(vectorAwaited)
	const dir = "testdata/vectors/basic"
	key, err := minisign.ParsePublicKey(string(readFile(t, dir+"/keys/TEST-ONLY-lists.pub")))
	if err != nil {
		t.Fatal(err)
	}
	if got := KeyID(key); got != "2B1864395E91D0CF" {
		t.Fatalf("the vector's lists key is %s, want 2B1864395E91D0CF", got)
	}
	return loadRelease(t, dir+"/expected", Trust{Epoch: 0, Keys: []minisign.PublicKey{key}})
}

// productionListsKey is the lists key of epoch 1 (FORMAT.md §2, keys/lists.pub of arngory/niko-routes)
const productionListsKey = "RWRum4O/s2kjNe/TKJoxUXh8thDtnftKOq9cD46bast5FWEukFYO1Ofc"

func TestSelfMadeRelease(t *testing.T) {
	r, _, fresh := selfMadeRelease(t)
	m := verifyInOrder(t, r)
	if len(m.Files) != 13 || len(m.FreshnessKeys) != 1 || !bytes.Equal(m.FreshnessKeys[0].Key, fresh.key.Key) {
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
	if f, ok := m.Find("ads", FormEntries); !ok || f.Kind != KindAds || f.Country != "" {
		t.Errorf("ads.entries.json: %+v %v", f, ok)
	}
	if f, ok := m.Find("zz-blocked", FormText); !ok || f.Size != 0 {
		t.Errorf("zz-blocked.txt, an empty set: %+v %v", f, ok)
	}
	entries, err := ParseEntries(readFile(t, filepath.Join(r.dir, "zz.bank.entries.json")))
	if err != nil || len(entries) != 1 {
		t.Fatalf("%v %v", entries, err)
	}
	e := entries[0]
	if e.ID != "bank" || e.Name != "Example Bank" || len(e.Android) != 1 || e.Android[0].Package != "example.bank.app" ||
		len(e.Android[0].CertSHA256) != 1 || e.Android[0].CertSHA256[0] != strings.Repeat("1", 64) ||
		strings.Join(e.CDN, ",") != "testcdn" || strings.Join(e.CIDR, ",") != "192.0.2.0/25" ||
		strings.Join(e.CNAME, ",") != "bank.testcdn.example" || strings.Join(e.Suffixes, ",") != "bank.example" ||
		strings.Join(e.Windows, ",") != "ExampleBank.exe" {
		t.Errorf("%+v", e)
	}
	// the copy for people is not what a reader fetched, and would not have passed: no reader depends on it
	bare := string(readFile(t, filepath.Join(r.dir, "manifest.json.minisig")))
	for _, sig := range r.manifestSigs {
		if sig == bare {
			t.Error("the reader fetched the bare manifest.json.minisig")
		}
	}
	refuseTampering(t, r)
}

// The server's vector verifies in the order of FORMAT.md §9, and each tampering makes it fail.
func TestServerVector(t *testing.T) {
	r := serverVector(t)
	m := verifyInOrder(t, r)
	if len(m.FreshnessKeys) != 1 || KeyID(m.FreshnessKeys[0]) != "E673646E3FEB25B0" {
		t.Errorf("the vector's freshness keys are %v, want E673646E3FEB25B0", m.FreshnessKeys)
	}
	refuseTampering(t, r)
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
	m, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, Accepted{})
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
	if want := (Timestamp{Epoch: vectorEpoch, Version: vectorVersion, SHA256: manifestSHA, Signed: vectorSigned, Expires: vectorSigned + fortnight}); *ts != want {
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
	if _, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, Accepted{Version: m.Version, SHA256: m.SHA256}); err != nil {
		t.Errorf("step 6, the accepted manifest again: %v", err)
	}
	if _, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, Accepted{Version: m.Version}); err != nil {
		t.Errorf("step 6, the accepted number alone: %v", err)
	}
	return m
}

// refuseTampering holds that each of these makes a release fail, and as the kind of error it is. None needs a secret
// key: they are what anyone between the lists and the reader can do.
func refuseTampering(t *testing.T, r release) {
	m, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, Accepted{})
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
			if _, err := VerifyManifest(r.trust, changed, r.manifestSigs, Accepted{}); !errors.Is(err, ErrSignature) {
				t.Fatalf("byte %d: %v", i, err)
			}
		}
		// and a byte added or cut at its end
		for _, changed := range [][]byte{append(bytes.Clone(r.manifestRaw), '\n'), r.manifestRaw[:len(r.manifestRaw)-1]} {
			if _, err := VerifyManifest(r.trust, changed, r.manifestSigs, Accepted{}); !errors.Is(err, ErrSignature) {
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
			if _, err := VerifyManifest(production, r.manifestRaw, r.manifestSigs, Accepted{}); !errors.Is(err, ErrSignature) {
				t.Fatalf("epoch %d: %v", epoch, err)
			}
		}
	})
	t.Run("the trust of epoch 1", func(t *testing.T) {
		epoch1 := Trust{Epoch: 1, Keys: r.trust.Keys}
		if _, err := VerifyManifest(epoch1, r.manifestRaw, r.manifestSigs, Accepted{}); !errors.Is(err, ErrEpoch) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("no key, no signature", func(t *testing.T) {
		if _, err := VerifyManifest(Trust{Epoch: m.Epoch}, r.manifestRaw, r.manifestSigs, Accepted{}); !errors.Is(err, ErrSignature) {
			t.Fatalf("no key: %v", err)
		}
		if _, err := VerifyManifest(r.trust, r.manifestRaw, nil, Accepted{}); !errors.Is(err, ErrSignature) {
			t.Fatalf("no signature: %v", err)
		}
		if _, err := VerifyManifest(r.trust, r.manifestRaw, []string{""}, Accepted{}); !errors.Is(err, ErrSignature) {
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
			if _, err := VerifyManifest(r.trust, r.manifestRaw, []string{sig}, Accepted{}); !errors.Is(err, ErrTrustedComment) {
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
		if _, err := VerifyManifest(r.trust, r.manifestRaw, []string{r.timestampSig}, Accepted{}); !errors.Is(err, ErrSignature) {
			t.Errorf("the manifest under the timestamp's signature: %v", err)
		}
		if _, err := VerifyTimestamp(m, r.timestampRaw, manifestSig); !errors.Is(err, ErrSignature) {
			t.Errorf("the timestamp under the manifest's signature: %v", err)
		}
		// nor is a timestamp a manifest for one who trusts the freshness key
		freshness := Trust{Epoch: m.Epoch, Keys: m.FreshnessKeys}
		if _, err := VerifyManifest(freshness, r.timestampRaw, []string{r.timestampSig}, Accepted{}); err == nil {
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
		if _, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, Accepted{Version: m.Version + 1}); !errors.Is(err, ErrRollback) {
			t.Errorf("%v", err)
		}
		if _, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, Accepted{Version: MaxVersion}); !errors.Is(err, ErrRollback) {
			t.Errorf("2^53: %v", err)
		}
	})
	t.Run("the accepted version with another hash", func(t *testing.T) {
		accepted := Accepted{Version: m.Version, SHA256: strings.Repeat("0", 64)}
		_, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, accepted)
		if !errors.Is(err, ErrOtherManifest) {
			t.Errorf("%v", err)
		}
		if errors.Is(err, ErrRollback) || errors.Is(err, ErrSignature) {
			t.Errorf("an error kind of its own, not %v", err)
		}
		// said only of a manifest a lists key signed: the same bytes with a bit flipped are a bad signature
		changed := bytes.Clone(r.manifestRaw)
		changed[len(changed)/2] ^= 1
		if _, err := VerifyManifest(r.trust, changed, r.manifestSigs, accepted); !errors.Is(err, ErrSignature) || errors.Is(err, ErrOtherManifest) {
			t.Errorf("not signed: %v", err)
		}
	})
	t.Run("over the limits", func(t *testing.T) {
		if _, err := VerifyManifest(r.trust, make([]byte, MaxManifestSize+1), r.manifestSigs, Accepted{}); !errors.Is(err, ErrTooLarge) {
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
			if _, err := VerifyManifest(r.trust, r.manifestRaw, []string{change(manifestSig)}, Accepted{}); !errors.Is(err, ErrSignature) {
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
