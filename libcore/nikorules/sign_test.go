package nikorules

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/blake2b"

	"libcore/minisign"
)

// signer is a throwaway minisign key made in a test: the tests' own vectors are signed with such keys, and so is
// what no honest vector holds (a legacy signature, a wrong trusted comment under a trusted key).
type signer struct {
	key  minisign.PublicKey
	priv ed25519.PrivateKey
}

func newSigner(t *testing.T, number byte) signer {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return signer{minisign.PublicKey{ID: [8]byte{number, 2, 3, 4, 5, 6, 7, 8}, Key: pub}, priv}
}

// text is the key as a manifest's freshness_keys and a .pub file's second line write it
func (s signer) text() string {
	return base64.StdEncoding.EncodeToString(append(append([]byte("Ed"), s.key.ID[:]...), s.key.Key...))
}

// sign is a .minisig file as minisign writes it: alg "ED" over the BLAKE2b-512 of data (the prehashed form), "Ed"
// over data itself (the legacy form)
func (s signer) sign(alg string, data []byte, trusted string) string {
	message := data
	if alg == "ED" {
		sum := blake2b.Sum512(data)
		message = sum[:]
	}
	signature := ed25519.Sign(s.priv, message)
	global := ed25519.Sign(s.priv, append(bytes.Clone(signature), trusted...))
	return "untrusted comment: signature from minisign secret key\n" +
		base64.StdEncoding.EncodeToString(append(append([]byte(alg), s.key.ID[:]...), signature...)) + "\n" +
		"trusted comment: " + trusted + "\n" + base64.StdEncoding.EncodeToString(global) + "\n"
}

// The trusted comments, as the format decisions of 2026-12-05 (d) write them: with the tag's name.
func manifestComment(epoch, version uint64) string {
	return fmt.Sprintf("niko-routes manifest m%d.%d", epoch, version)
}

func timestampComment(epoch, version uint64, signed int64) string {
	return fmt.Sprintf("niko-routes timestamp m%d.%d %d", epoch, version, signed)
}

const (
	someSigned = 1767225600
	fortnight  = 1209600
)

// ownManifest is a small manifest in an epoch with the freshness keys given
func ownManifest(epoch, version uint64, freshness ...signer) []byte {
	keys := make([]string, 0, len(freshness))
	for _, f := range freshness {
		keys = append(keys, `"`+f.text()+`"`)
	}
	return []byte(fmt.Sprintf(`{"epoch":%d,"files":[%s],"freshness_keys":[%s],"issued":1767225600,"v":1,"version":%d}`,
		epoch, fileJSON(nil), strings.Join(keys, ","), version))
}

// ownTimestamp is a timestamp naming m, signed at a time, with the term of 14 days
func ownTimestamp(m *Manifest, signed int64) []byte {
	return []byte(fmt.Sprintf(`{"epoch":%d,"expires":%d,"manifest":{"sha256":"%s","version":%d},"signed":%d,"v":1}`,
		m.Epoch, signed+fortnight, m.SHA256, m.Version, signed))
}

// signedManifest is a manifest of the epoch and version, verified under a trust of the lists key alone
func signedManifest(t *testing.T, lists signer, epoch, version uint64, freshness ...signer) (Trust, *Manifest) {
	t.Helper()
	trust := Trust{Epoch: epoch, Keys: []minisign.PublicKey{lists.key}}
	raw := ownManifest(epoch, version, freshness...)
	m, err := VerifyManifest(trust, raw, []string{lists.sign("ED", raw, manifestComment(epoch, version))}, Accepted{})
	if err != nil {
		t.Fatal(err)
	}
	return trust, m
}

func TestKeyID(t *testing.T) {
	key, err := minisign.ParsePublicKey(productionListsKey)
	if err != nil {
		t.Fatal(err)
	}
	if got := KeyID(key); got != "352369B3BF839B6E" {
		t.Errorf("the lists key of epoch 1 is %s, want 352369B3BF839B6E", got)
	}
	// a key number with zero bytes at its top keeps its sixteen digits
	if got := KeyID(minisign.PublicKey{ID: [8]byte{0x01, 0, 0, 0, 0, 0, 0, 0}}); got != "0000000000000001" {
		t.Errorf("%s", got)
	}
}

// A reader looks only for <manifest>.<key ID>.minisig, one per lists key it trusts, from the first key on, and
// "accepts the manifest if any one verifies" (FORMAT.md §2; the format decisions of 2026-12-05, a)
func TestSeveralListsKeys(t *testing.T) {
	old, next, stranger, fresh := newSigner(t, 1), newSigner(t, 2), newSigner(t, 3), newSigner(t, 4)
	trust := Trust{Epoch: 0, Keys: []minisign.PublicKey{old.key, next.key}}
	names := ManifestSignatureNames(trust, "manifest.json")
	if len(names) != 2 || names[0] != "manifest.json."+KeyID(old.key)+".minisig" || names[1] != "manifest.json."+KeyID(next.key)+".minisig" {
		t.Errorf("two lists keys look for %v", names)
	}
	// one key looks for its own file too, never for the bare manifest.json.minisig
	if got := ManifestSignatureNames(Trust{Keys: trust.Keys[:1]}, "/rules/v1/m/1042.json"); len(got) != 1 || got[0] != "/rules/v1/m/1042.json."+KeyID(old.key)+".minisig" {
		t.Errorf("one lists key looks for %v", got)
	}
	production, _ := minisign.ParsePublicKey(productionListsKey)
	if got := ManifestSignatureNames(Trust{Epoch: 1, Keys: []minisign.PublicKey{production}}, "manifest.json"); len(got) != 1 || got[0] != "manifest.json.352369B3BF839B6E.minisig" {
		t.Errorf("the lists key of epoch 1 looks for %v", got)
	}
	if got := ManifestSignatureNames(Trust{}, "manifest.json"); len(got) != 0 {
		t.Errorf("no key looks for %v", got)
	}
	raw := ownManifest(0, 7, fresh)
	comment := manifestComment(0, 7)
	byOld, byNext, byStranger := old.sign("ED", raw, comment), next.sign("ED", raw, comment), stranger.sign("ED", raw, comment)
	for name, sigs := range map[string][]string{
		"the old key's alone":                   {byOld},
		"the new key's alone":                   {byNext},
		"both":                                  {byOld, byNext},
		"a stranger's, then a trusted one":      {byStranger, byNext},
		"a trusted one, then a stranger's":      {byOld, byStranger},
		"a broken file, then a trusted one":     {"not a signature", byOld},
		"a legacy one, then a prehashed one":    {old.sign("Ed", raw, comment), byNext},
		"another comment, then the right one":   {old.sign("ED", raw, manifestComment(0, 8)), byNext},
		"the same key twice, one comment wrong": {old.sign("ED", raw, manifestComment(0, 8)), byOld},
	} {
		if m, err := VerifyManifest(trust, raw, sigs, Accepted{}); err != nil || m.Version != 7 {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, sigs := range map[string][]string{
		"a stranger's alone": {byStranger},
		"none":               {},
		"a broken file":      {"not a signature"},
		// under a trusted key's number, signed by another
		"a stranger under a trusted key's number": {signer{old.key, stranger.priv}.sign("ED", raw, comment)},
		"another manifest's":                      {old.sign("ED", ownManifest(0, 8, fresh), comment)},
	} {
		if _, err := VerifyManifest(trust, raw, sigs, Accepted{}); !errors.Is(err, ErrSignature) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// "A reader refuses the legacy form (Ed, Ed25519 over the file itself), so there is one way to make a signature, not
// two" (FORMAT.md §2)
func TestLegacySignatureRefused(t *testing.T) {
	lists, fresh := newSigner(t, 1), newSigner(t, 2)
	trust := Trust{Epoch: 0, Keys: []minisign.PublicKey{lists.key}}
	raw := ownManifest(0, 7, fresh)
	// the control: the same key, the same bytes, the same comment, prehashed
	m, err := VerifyManifest(trust, raw, []string{lists.sign("ED", raw, manifestComment(0, 7))}, Accepted{})
	if err != nil {
		t.Fatal(err)
	}
	legacy := lists.sign("Ed", raw, manifestComment(0, 7))
	// it is a signature that holds: the app updates' check, which takes both forms, takes it
	if _, err := minisign.Verify(lists.key, legacy, raw); err != nil {
		t.Fatalf("the legacy signature itself does not hold: %v", err)
	}
	if _, err := VerifyManifest(trust, raw, []string{legacy}, Accepted{}); !errors.Is(err, ErrSignature) || !errors.Is(err, minisign.ErrLegacy) {
		t.Errorf("a legacy signature of a manifest: %v", err)
	}
	ts := ownTimestamp(m, someSigned)
	if _, err := VerifyTimestamp(m, ts, fresh.sign("ED", ts, timestampComment(0, 7, someSigned))); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyTimestamp(m, ts, fresh.sign("Ed", ts, timestampComment(0, 7, someSigned))); !errors.Is(err, ErrSignature) || !errors.Is(err, minisign.ErrLegacy) {
		t.Errorf("a legacy signature of a timestamp: %v", err)
	}
	// a label that is neither
	if _, err := VerifyManifest(trust, raw, []string{lists.sign("EX", raw, manifestComment(0, 7))}, Accepted{}); !errors.Is(err, ErrSignature) {
		t.Errorf("an unknown algorithm: %v", err)
	}
}

// "the trusted comment is exactly the one below": niko-routes manifest m<epoch>.<version>, niko-routes timestamp
// m<epoch>.<version> <signed>, the decimal values without leading zeros. These signatures hold; what they say is
// something else.
func TestTrustedCommentExact(t *testing.T) {
	lists, fresh := newSigner(t, 1), newSigner(t, 2)
	trust := Trust{Epoch: 0, Keys: []minisign.PublicKey{lists.key}}
	raw := ownManifest(0, 7, fresh)
	for _, comment := range []string{
		"niko-routes manifest m0.8", "niko-routes manifest m1.7", "niko-routes manifest m0.07", "niko-routes manifest m00.7",
		"niko-routes manifest m0.7 ", " niko-routes manifest m0.7", "niko-routes manifest  m0.7", "niko-routes manifest m0.7.0",
		"niko-routes manifest 0.7", "niko-routes manifest m0-7", "niko-routes manifest M0.7", "Niko-Routes manifest m0.7",
		"niko-routes manifest", "niko-routes timestamp m0.7", "niko v7", "", "niko-routes manifest m0.7\tx",
		"niko-routes manifest m0.7 1767225600", "timestamp:1767225600\tfile:manifest.json\thashed",
		// the comment before the format decisions of 2026-12-05: the version alone
		"niko-routes manifest 7",
	} {
		if _, err := VerifyManifest(trust, raw, []string{lists.sign("ED", raw, comment)}, Accepted{}); !errors.Is(err, ErrTrustedComment) {
			t.Errorf("a manifest signed as %q: %v", comment, err)
		}
	}
	m, err := VerifyManifest(trust, raw, []string{lists.sign("ED", raw, manifestComment(0, 7))}, Accepted{})
	if err != nil {
		t.Fatal(err)
	}
	ts := ownTimestamp(m, someSigned)
	for _, comment := range []string{
		"niko-routes timestamp m0.7 1767225601", "niko-routes timestamp m0.7 01767225600", "niko-routes timestamp m0.7 1768435200",
		"niko-routes timestamp m0.8 1767225600", "niko-routes timestamp m1.7 1767225600", "niko-routes timestamp m0.7",
		"niko-routes timestamp m0.7  1767225600", "niko-routes timestamp m0.7 1767225600 ", "niko-routes manifest m0.7", "",
		// the comment before the format decisions of 2026-12-05: the signing time alone
		"niko-routes timestamp 1767225600",
	} {
		if _, err := VerifyTimestamp(m, ts, fresh.sign("ED", ts, comment)); !errors.Is(err, ErrTrustedComment) {
			t.Errorf("a timestamp signed as %q: %v", comment, err)
		}
	}
	// the largest epoch and version write their comment in full
	bigTrust := Trust{Epoch: MaxVersion, Keys: trust.Keys}
	big := ownManifest(MaxVersion, MaxVersion, fresh)
	if _, err := VerifyManifest(bigTrust, big, []string{lists.sign("ED", big, "niko-routes manifest m9007199254740992.9007199254740992")}, Accepted{Version: MaxVersion}); err != nil {
		t.Errorf("epoch and version 2^53: %v", err)
	}
}

// "Verify timestamp.json.minisig under a key of this manifest's freshness_keys" (FORMAT.md §9 step 3): not under a
// lists key, not under a key of another manifest
func TestTimestampUnderThisManifestsKeys(t *testing.T) {
	lists, first, second, revoked := newSigner(t, 1), newSigner(t, 2), newSigner(t, 3), newSigner(t, 4)
	// version 7 lists the revoked key, version 8 no longer does
	_, old := signedManifest(t, lists, 0, 7, first, revoked)
	_, m := signedManifest(t, lists, 0, 8, first, second)
	ts := ownTimestamp(m, someSigned)
	comment := timestampComment(0, 8, someSigned)
	for name, s := range map[string]signer{"the first key": first, "the second key": second} {
		got, err := VerifyTimestamp(m, ts, s.sign("ED", ts, comment))
		if err != nil || got.Epoch != 0 || got.Version != 8 || got.SHA256 != m.SHA256 || got.Signed != someSigned || got.Expires != someSigned+fortnight {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
	for name, s := range map[string]signer{"the lists key": lists, "a key the manifest dropped": revoked} {
		if _, err := VerifyTimestamp(m, ts, s.sign("ED", ts, comment)); !errors.Is(err, ErrSignature) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// the dropped key still signs for the manifest that lists it, and a timestamp of that one does not pass for this
	oldTS := ownTimestamp(old, someSigned)
	oldComment := timestampComment(0, 7, someSigned)
	oldSig := revoked.sign("ED", oldTS, oldComment)
	if _, err := VerifyTimestamp(old, oldTS, oldSig); err != nil {
		t.Errorf("the old manifest's timestamp under its own key: %v", err)
	}
	if _, err := VerifyTimestamp(m, oldTS, oldSig); !errors.Is(err, ErrSignature) {
		t.Errorf("the old manifest's timestamp for the new manifest: %v", err)
	}
	// a key of both manifests signs a timestamp that names the old one: the signature holds, and it names another
	if _, err := VerifyTimestamp(m, oldTS, first.sign("ED", oldTS, oldComment)); !errors.Is(err, ErrTimestampManifest) {
		t.Errorf("a timestamp naming the old manifest: %v", err)
	}
	// the right number with another hash, the right hash with another number
	for name, other := range map[string]Manifest{
		"another hash":    {Version: m.Version, SHA256: strings.Repeat("ab", 32)},
		"another version": {Version: m.Version + 1, SHA256: m.SHA256},
	} {
		raw := ownTimestamp(&other, someSigned)
		if _, err := VerifyTimestamp(m, raw, first.sign("ED", raw, timestampComment(0, other.Version, someSigned))); !errors.Is(err, ErrTimestampManifest) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a timestamp of another epoch, under a freshness key both epochs' manifests list: its own comment holds, and its
	// epoch is not the manifest's
	otherEpoch := Manifest{Epoch: 1, Version: m.Version, SHA256: m.SHA256}
	raw := ownTimestamp(&otherEpoch, someSigned)
	if _, err := VerifyTimestamp(m, raw, first.sign("ED", raw, timestampComment(1, m.Version, someSigned))); !errors.Is(err, ErrEpoch) {
		t.Errorf("a timestamp of epoch 1 for a manifest of epoch 0: %v", err)
	}
	// and under this epoch's comment it is not what it says
	if _, err := VerifyTimestamp(m, raw, first.sign("ED", raw, comment)); !errors.Is(err, ErrTrustedComment) {
		t.Errorf("a timestamp of epoch 1 signed as epoch 0's: %v", err)
	}
}

// "1 ≤ signed, expires = signed + 1 209 600 exactly, expires ≤ 2^53" (the format decisions of 2026-12-05, b)
func TestTimestampTerm(t *testing.T) {
	lists, fresh := newSigner(t, 1), newSigner(t, 2)
	_, m := signedManifest(t, lists, 0, 7, fresh)
	for _, c := range []struct {
		name            string
		signed, expires uint64
		want            error
	}{
		{"14 days", someSigned, someSigned + fortnight, nil},
		{"14 days from the first second", 1, 1 + fortnight, nil},
		{"14 days up to 2^53", 1<<53 - fortnight, 1 << 53, nil},
		{"14 days and a second", someSigned, someSigned + fortnight + 1, ErrFreshnessSpan},
		{"14 days less a second", someSigned, someSigned + fortnight - 1, ErrFreshnessSpan},
		{"a day", someSigned, someSigned + 86400, ErrFreshnessSpan},
		{"a year", someSigned, someSigned + 365*86400, ErrFreshnessSpan},
		{"to 2^53", someSigned, 1 << 53, ErrFreshnessSpan},
		{"as it is signed", someSigned, someSigned, ErrFreshnessSpan},
		// before it is signed: on unsigned numbers expires − signed wraps, here to 14 days less than 2^64
		{"a second before it is signed", someSigned, someSigned - 1, ErrFreshnessSpan},
		{"14 days before it is signed", someSigned + fortnight, someSigned, ErrFreshnessSpan},
		{"at zero", someSigned, 0, ErrFreshnessSpan},
		{"signed at zero", 0, fortnight, ErrFormat},
		{"past 2^53", 1<<53 - fortnight + 1, 1<<53 + 1, ErrFormat},
	} {
		ts := []byte(fmt.Sprintf(`{"epoch":0,"expires":%d,"manifest":{"sha256":"%s","version":7},"signed":%d,"v":1}`, c.expires, m.SHA256, c.signed))
		_, err := VerifyTimestamp(m, ts, fresh.sign("ED", ts, timestampComment(0, 7, int64(c.signed))))
		if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("expires %s: %v", c.name, err)
		}
		// the untrusted read refuses the same files: a strict reader refuses the whole file
		_, _, err = PeekTimestamp(ts)
		if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("expires %s, peeked: %v", c.name, err)
		}
	}
}

// FORMAT.md §8: the epoch is the reader's, the version does not go back, one version is one manifest
func TestEpochAndVersion(t *testing.T) {
	lists, fresh := newSigner(t, 1), newSigner(t, 2)
	keys := []minisign.PublicKey{lists.key}
	raw := ownManifest(0, 7, fresh)
	sigs := []string{lists.sign("ED", raw, manifestComment(0, 7))}
	m, err := VerifyManifest(Trust{Epoch: 0, Keys: keys}, raw, sigs, Accepted{})
	if err != nil {
		t.Fatal(err)
	}
	for _, epoch := range []uint64{1, 2, MaxVersion} {
		if _, err := VerifyManifest(Trust{Epoch: epoch, Keys: keys}, raw, sigs, Accepted{}); !errors.Is(err, ErrEpoch) {
			t.Errorf("a manifest of epoch 0 for a reader of epoch %d: %v", epoch, err)
		}
	}
	// a manifest of epoch 1 for a reader of epoch 1, and for the vectors' epoch
	one := ownManifest(1, 7, fresh)
	oneSigs := []string{lists.sign("ED", one, manifestComment(1, 7))}
	if _, err := VerifyManifest(Trust{Epoch: 1, Keys: keys}, one, oneSigs, Accepted{}); err != nil {
		t.Errorf("epoch 1 for epoch 1: %v", err)
	}
	if _, err := VerifyManifest(Trust{Epoch: 0, Keys: keys}, one, oneSigs, Accepted{}); !errors.Is(err, ErrEpoch) {
		t.Errorf("epoch 1 for epoch 0: %v", err)
	}
	// a manifest of epoch 1 under the comment of epoch 0's tag: the comment is the file's own, so it is not this
	if _, err := VerifyManifest(Trust{Epoch: 0, Keys: keys}, one, []string{lists.sign("ED", one, manifestComment(0, 7))}, Accepted{}); !errors.Is(err, ErrTrustedComment) {
		t.Errorf("epoch 1 signed as epoch 0's: %v", err)
	}
	trust := Trust{Epoch: 0, Keys: keys}
	for _, c := range []struct {
		name string
		acc  Accepted
		want error
	}{
		{"none accepted", Accepted{}, nil},
		{"an older one accepted", Accepted{Version: 6, SHA256: strings.Repeat("0", 64)}, nil},
		{"this one accepted", Accepted{Version: 7, SHA256: m.SHA256}, nil},
		{"this number accepted, its hash not kept", Accepted{Version: 7}, nil},
		{"this number accepted with another hash", Accepted{Version: 7, SHA256: strings.Repeat("0", 64)}, ErrOtherManifest},
		{"a newer one accepted", Accepted{Version: 8, SHA256: m.SHA256}, ErrRollback},
		{"2^53 accepted", Accepted{Version: MaxVersion}, ErrRollback},
	} {
		_, err := VerifyManifest(trust, raw, sigs, c.acc)
		if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}
