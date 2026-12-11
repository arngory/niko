package nikosig

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"golang.org/x/crypto/blake2b"

	"libcore/minisign"
)

// mlKey is an ML-DSA-65 key from a fixed seed: the same each time, and none of any build's
type mlKey struct {
	pub  PublicKey
	priv *mldsa65.PrivateKey
}

func newMLKey(t testing.TB, n byte) mlKey {
	t.Helper()
	seed := [mldsa65.SeedSize]byte{n}
	pk, sk := mldsa65.NewKeyFromSeed(&seed)
	pub, err := ParsePublicKey(base64.StdEncoding.EncodeToString(pk.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	return mlKey{pub: pub, priv: sk}
}

// sign is the signature file of sum and trusted as a signer writes it, naming the key ID id
func (k mlKey) sign(t testing.TB, id string, sum [blake2b.Size]byte, trusted string) []byte {
	t.Helper()
	sig := make([]byte, mldsa65.SignatureSize)
	if err := mldsa65.SignTo(k.priv, message(sum, trusted), []byte(Context), true, sig); err != nil {
		t.Fatal(err)
	}
	return []byte(fileText(id, trusted, base64.StdEncoding.EncodeToString(sig)))
}

func fileText(id, trusted, sig string) string {
	return header + "\n" + keyPrefix + id + "\n" + trustedPrefix + trusted + "\n" + signaturePrefix + sig + "\n"
}

// edKey is a throwaway minisign key derived from a fixed text
type edKey struct {
	priv ed25519.PrivateKey
	id   [8]byte
	pub  minisign.PublicKey
}

func newEdKey(t testing.TB, name string) edKey {
	t.Helper()
	seed := sha256.Sum256([]byte("nikosig tests: " + name))
	k := edKey{priv: ed25519.NewKeyFromSeed(seed[:])}
	copy(k.id[:], seed[24:])
	raw := append(append([]byte("Ed"), k.id[:]...), k.priv.Public().(ed25519.PublicKey)...)
	pub, err := minisign.ParsePublicKey(base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	k.pub = pub
	return k
}

// minisig is what minisign writes for data: alg "ED" over its BLAKE2b-512, "Ed" (legacy) over the data itself
func (k edKey) minisig(alg string, data []byte, trusted string) string {
	msg := data
	if alg == "ED" {
		sum := blake2b.Sum512(data)
		msg = sum[:]
	}
	sig := ed25519.Sign(k.priv, msg)
	global := ed25519.Sign(k.priv, append(append([]byte(nil), sig...), trusted...))
	raw := append(append([]byte(alg), k.id[:]...), sig...)
	return "untrusted comment: signature from minisign secret key\n" + base64.StdEncoding.EncodeToString(raw) + "\n" +
		"trusted comment: " + trusted + "\n" + base64.StdEncoding.EncodeToString(global) + "\n"
}

// fixture is a signed file and both of its signatures
type fixture struct {
	ed      edKey
	ml      mlKey
	data    []byte
	sum     [blake2b.Size]byte
	trusted string
	minisig string
	mldsa   []byte
}

func newFixture(t testing.TB) fixture {
	t.Helper()
	f := fixture{ed: newEdKey(t, "signer"), ml: newMLKey(t, 1), data: []byte(`{"v":1,"epoch":2}`),
		trusted: "niko-routes manifest 2.17"}
	f.sum = blake2b.Sum512(f.data)
	f.minisig = f.ed.minisig("ED", f.data, f.trusted)
	f.mldsa = f.ml.sign(t, f.ml.pub.KeyID(), f.sum, f.trusted)
	return f
}

func (f fixture) verifier(required bool) Verifier {
	return Verifier{Minisign: f.ed.pub, MLDSA: []PublicKey{f.ml.pub}, Required: required}
}

func TestVerify(t *testing.T) {
	f := newFixture(t)
	for _, required := range []bool{false, true} {
		if trusted, err := f.verifier(required).Verify(f.sum, f.minisig, f.mldsa); err != nil || trusted != f.trusted {
			t.Fatalf("required %v: %q %v", required, trusted, err)
		}
	}
	// the key found by its ID among several pinned
	other := newMLKey(t, 2)
	v := Verifier{Minisign: f.ed.pub, MLDSA: []PublicKey{{}, other.pub, f.ml.pub}}
	if _, err := v.Verify(f.sum, f.minisig, f.mldsa); err != nil {
		t.Fatalf("among several keys: %v", err)
	}
	// a trusted comment of 1024 bytes, the longest, and an empty one
	for _, trusted := range []string{strings.Repeat("x", MaxTrustedComment), ""} {
		mldsa := f.ml.sign(t, f.ml.pub.KeyID(), f.sum, trusted)
		if got, err := f.verifier(true).Verify(f.sum, f.ed.minisig("ED", f.data, trusted), mldsa); err != nil || got != trusted {
			t.Fatalf("a trusted comment of %d bytes: %v", len(trusted), err)
		}
	}
	// spaces are the comment's, signed so in both files
	trusted := " niko-routes manifest 2.17  "
	if got, err := f.verifier(true).Verify(f.sum, f.ed.minisig("ED", f.data, trusted), f.ml.sign(t, f.ml.pub.KeyID(), f.sum, trusted)); err != nil || got != trusted {
		t.Fatalf("spaces: %q %v", got, err)
	}
}

func TestPublicKey(t *testing.T) {
	seed := [mldsa65.SeedSize]byte{1}
	pk, _ := mldsa65.NewKeyFromSeed(&seed)
	key, err := ParsePublicKey(base64.StdEncoding.EncodeToString(pk.Bytes()) + "\n")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(pk.Bytes())
	if id := key.KeyID(); id != hex.EncodeToString(sum[:8]) || !isKeyID(id) {
		t.Fatalf("key ID %q", id)
	}
	if name := key.FileName("manifest.json"); name != "manifest.json."+key.KeyID()+".mldsa65" {
		t.Fatalf("file name %q", name)
	}
	if other := newMLKey(t, 2); other.pub.KeyID() == key.KeyID() {
		t.Fatal("two keys, one ID")
	}
	raw := base64.StdEncoding.EncodeToString(pk.Bytes())
	ed := newEdKey(t, "signer")
	for name, text := range map[string]string{
		"empty":          "",
		"not base64":     "!!",
		"short":          base64.StdEncoding.EncodeToString(pk.Bytes()[1:]),
		"long":           base64.StdEncoding.EncodeToString(append(pk.Bytes(), 0)),
		"url base64":     base64.URLEncoding.EncodeToString(pk.Bytes()),
		"no padding":     strings.TrimRight(raw, "="),
		"two keys":       raw + "\n" + raw,
		"a minisign key": base64.StdEncoding.EncodeToString(append(append([]byte("Ed"), ed.id[:]...), ed.priv.Public().(ed25519.PublicKey)...)),
	} {
		if _, err := ParsePublicKey(text); !errors.Is(err, ErrNotPublicKey) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// each refusal on its own, everything else as in the good fixture
func TestRefusals(t *testing.T) {
	f := newFixture(t)
	id := f.ml.pub.KeyID()
	l := strings.Split(string(f.mldsa), "\n")
	file := func(lines ...string) []byte { return []byte(strings.Join(lines, "\n")) }
	sigOf := func(n int) string { return base64.StdEncoding.EncodeToString(make([]byte, n)) }
	other := newMLKey(t, 2)
	changed := append([]byte(nil), f.data...)
	changed[0] ^= 1
	long := strings.Repeat("x", MaxTrustedComment+1)
	big := append(append([]byte(nil), f.mldsa...), strings.Repeat("x", MaxFileSize+1-len(f.mldsa))...)

	type c struct {
		sum      [blake2b.Size]byte
		minisig  string
		mldsa    []byte
		required bool
		want     error
	}
	good := func(edit func(*c)) c {
		x := c{sum: f.sum, minisig: f.minisig, mldsa: f.mldsa, want: nil}
		edit(&x)
		return x
	}
	for name, x := range map[string]c{
		// the signed file
		"a tampered file": good(func(x *c) { x.sum = blake2b.Sum512(changed); x.want = minisign.ErrSignature }),
		"a tampered file, the minisign signature made for it": good(func(x *c) {
			x.sum = blake2b.Sum512(changed)
			x.minisig = f.ed.minisig("ED", changed, f.trusted)
			x.want = ErrSignature
		}),
		// the trusted comment
		"another trusted comment in the .mldsa65": good(func(x *c) {
			x.mldsa = file(l[0], l[1], trustedPrefix+"niko-routes manifest 2.18", l[3], "")
			x.want = ErrTrustedComment
		}),
		"another trusted comment in the .minisig, signed so": good(func(x *c) {
			x.minisig = f.ed.minisig("ED", f.data, "niko-routes manifest 2.18")
			x.want = ErrTrustedComment
		}),
		"another trusted comment in the .minisig, not signed so": good(func(x *c) {
			x.minisig = strings.Replace(f.minisig, "manifest 2.17", "manifest 2.18", 1)
			x.want = minisign.ErrTrustedComment
		}),
		"another trusted comment in both, the .mldsa65 not signed so": good(func(x *c) {
			x.minisig = f.ed.minisig("ED", f.data, "niko-routes manifest 2.18")
			x.mldsa = file(l[0], l[1], trustedPrefix+"niko-routes manifest 2.18", l[3], "")
			x.want = ErrSignature
		}),
		"a space after the trusted comment in the .mldsa65": good(func(x *c) {
			x.mldsa = file(l[0], l[1], l[2]+" ", l[3], "")
			x.want = ErrTrustedComment
		}),
		"a space after the trusted comment in the .minisig, signed so": good(func(x *c) {
			x.minisig = f.ed.minisig("ED", f.data, f.trusted+" ")
			x.want = ErrTrustedComment
		}),
		"a trusted comment of 1025 bytes": good(func(x *c) {
			x.minisig = f.ed.minisig("ED", f.data, long)
			x.mldsa = f.ml.sign(t, id, f.sum, long)
			x.want = ErrFormat
		}),
		// the key
		"signed with another key under the pinned key's ID": good(func(x *c) {
			x.mldsa = other.sign(t, id, f.sum, f.trusted)
			x.want = ErrSignature
		}),
		"signed with another key under its own ID": good(func(x *c) {
			x.mldsa = other.sign(t, other.pub.KeyID(), f.sum, f.trusted)
			x.want = ErrUnknownKey
		}),
		"an unknown key ID": good(func(x *c) {
			x.mldsa = file(l[0], keyPrefix+"0123456789abcdef", l[2], l[3], "")
			x.want = ErrUnknownKey
		}),
		"an upper-case key ID": good(func(x *c) {
			x.mldsa = file(l[0], keyPrefix+strings.ToUpper(id), l[2], l[3], "")
			x.want = ErrFormat
		}),
		"a key ID too short":      good(func(x *c) { x.mldsa = file(l[0], keyPrefix+id[:15], l[2], l[3], ""); x.want = ErrFormat }),
		"a key ID too long":       good(func(x *c) { x.mldsa = file(l[0], keyPrefix+id+"0", l[2], l[3], ""); x.want = ErrFormat }),
		"a key ID not hex":        good(func(x *c) { x.mldsa = file(l[0], keyPrefix+"g"+id[1:], l[2], l[3], ""); x.want = ErrFormat }),
		"a space in the key line": good(func(x *c) { x.mldsa = file(l[0], keyPrefix+" "+id, l[2], l[3], ""); x.want = ErrFormat }),
		// the lines
		"\\r\\n line ends":                   good(func(x *c) { x.mldsa = []byte(strings.ReplaceAll(string(f.mldsa), "\n", "\r\n")); x.want = ErrFormat }),
		"a \\r at the comment's end":         good(func(x *c) { x.mldsa = file(l[0], l[1], l[2]+"\r", l[3], ""); x.want = ErrFormat }),
		"an extra line":                      good(func(x *c) { x.mldsa = file(l[0], l[1], l[2], l[3], "more", ""); x.want = ErrFormat }),
		"an empty line after":                good(func(x *c) { x.mldsa = file(l[0], l[1], l[2], l[3], "", ""); x.want = ErrFormat }),
		"an empty line before":               good(func(x *c) { x.mldsa = file("", l[0], l[1], l[2], l[3], ""); x.want = ErrFormat }),
		"a missing line":                     good(func(x *c) { x.mldsa = file(l[0], l[1], l[3], ""); x.want = ErrFormat }),
		"no header":                          good(func(x *c) { x.mldsa = file(l[1], l[2], l[3], ""); x.want = ErrFormat }),
		"another header":                     good(func(x *c) { x.mldsa = file("niko-sig-v2 mldsa65", l[1], l[2], l[3], ""); x.want = ErrFormat }),
		"lines out of order":                 good(func(x *c) { x.mldsa = file(l[0], l[2], l[1], l[3], ""); x.want = ErrFormat }),
		"no line feed at the end":            good(func(x *c) { x.mldsa = file(l[0], l[1], l[2], l[3]); x.want = ErrFormat }),
		"something after the last line feed": good(func(x *c) { x.mldsa = file(l[0], l[1], l[2], l[3], " "); x.want = ErrFormat }),
		"empty":                              good(func(x *c) { x.mldsa = []byte{}; x.want = ErrFormat }),
		// the signature
		"bad base64": good(func(x *c) {
			x.mldsa = file(l[0], l[1], l[2], signaturePrefix+"!!"+l[3][len(signaturePrefix)+2:], "")
			x.want = ErrFormat
		}),
		"url base64": good(func(x *c) {
			x.mldsa = file(l[0], l[1], l[2], signaturePrefix+base64.URLEncoding.EncodeToString(bytes.Repeat([]byte{0xff}, mldsa65.SignatureSize)), "")
			x.want = ErrFormat
		}),
		"spaces around the signature": good(func(x *c) { x.mldsa = file(l[0], l[1], l[2], l[3]+" ", ""); x.want = ErrFormat }),
		"a signature of 3308 bytes":   good(func(x *c) { x.mldsa = file(l[0], l[1], l[2], signaturePrefix+sigOf(3308), ""); x.want = ErrFormat }),
		"a signature of 3310 bytes":   good(func(x *c) { x.mldsa = file(l[0], l[1], l[2], signaturePrefix+sigOf(3310), ""); x.want = ErrFormat }),
		"a signature of zeros":        good(func(x *c) { x.mldsa = file(l[0], l[1], l[2], signaturePrefix+sigOf(3309), ""); x.want = ErrSignature }),
		// the size
		"a file of 8 KiB + 1": good(func(x *c) { x.mldsa = big; x.want = ErrTooLarge }),
		// the minisign signature
		"a legacy Ed minisig next to an .mldsa65": good(func(x *c) {
			x.minisig = f.ed.minisig("Ed", f.data, f.trusted)
			x.want = minisign.ErrLegacy
		}),
		"another minisign key": good(func(x *c) {
			x.minisig = newEdKey(t, "other").minisig("ED", f.data, f.trusted)
			x.want = minisign.ErrOtherKey
		}),
		// whether the file must be there
		"required, the file absent":     good(func(x *c) { x.mldsa = nil; x.required = true; x.want = ErrRequired }),
		"required, an empty file":       good(func(x *c) { x.mldsa = []byte{}; x.required = true; x.want = ErrFormat }),
		"not required, the file absent": good(func(x *c) { x.mldsa = nil }),
		"not required, the file absent, the minisig tampered": good(func(x *c) {
			x.mldsa = nil
			x.sum = blake2b.Sum512(changed)
			x.want = minisign.ErrSignature
		}),
	} {
		v := f.verifier(x.required)
		trusted, err := v.Verify(x.sum, x.minisig, x.mldsa)
		switch {
		case x.want == nil && (err != nil || trusted != f.trusted):
			t.Errorf("%s: %q %v", name, trusted, err)
		case x.want != nil && (!errors.Is(err, x.want) || trusted != ""):
			t.Errorf("%s: %q %v, want %v", name, trusted, err, x.want)
		}
	}
	if len(big) != MaxFileSize+1 {
		t.Fatalf("the large file is %d bytes", len(big))
	}
	// a file of 8 KiB is not refused for its size
	if _, err := f.verifier(false).Verify(f.sum, f.minisig, big[:MaxFileSize]); !errors.Is(err, ErrFormat) {
		t.Fatalf("a file of 8 KiB: %v", err)
	}
	// no ML-DSA-65 key pinned for the signer: the file is not read, there or not, good or not, and minisign alone holds
	noKeys := Verifier{Minisign: f.ed.pub}
	for name, mldsa := range map[string][]byte{
		"absent": nil, "good": f.mldsa, "empty": {}, "not a signature file": []byte("x"), "too large": big,
		"another key's":           other.sign(t, other.pub.KeyID(), f.sum, f.trusted),
		"another trusted comment": file(l[0], l[1], trustedPrefix+"niko-routes manifest 2.18", l[3], ""),
	} {
		if trusted, err := noKeys.Verify(f.sum, f.minisig, mldsa); err != nil || trusted != f.trusted {
			t.Errorf("no key pinned, a file %s: %q %v", name, trusted, err)
		}
		// a tampered minisig is still refused
		if _, err := noKeys.Verify(blake2b.Sum512(changed), f.minisig, mldsa); !errors.Is(err, minisign.ErrSignature) {
			t.Errorf("no key pinned, a file %s, the file tampered: %v", name, err)
		}
		if _, err := noKeys.Verify(f.sum, f.ed.minisig("Ed", f.data, f.trusted), mldsa); !errors.Is(err, minisign.ErrLegacy) {
			t.Errorf("no key pinned, a file %s, a legacy minisig: %v", name, err)
		}
		// required with no key pinned is the caller's mistake, and never passes
		if _, err := (Verifier{Minisign: f.ed.pub, Required: true}).Verify(f.sum, f.minisig, mldsa); !errors.Is(err, ErrNoKeys) {
			t.Errorf("required, no key pinned, a file %s: %v", name, err)
		}
	}
	if _, err := (Verifier{Minisign: f.ed.pub, MLDSA: []PublicKey{}, Required: true}).Verify(f.sum, f.minisig, f.mldsa); !errors.Is(err, ErrNoKeys) {
		t.Errorf("required, an empty key list: %v", err)
	}
	// the errors hold none of the files' contents
	_, err := f.verifier(false).Verify(f.sum, f.minisig, file(l[0], l[1], trustedPrefix+"secret-ish", l[3], ""))
	if err == nil || strings.Contains(err.Error(), "secret-ish") || strings.Contains(err.Error(), id) {
		t.Fatalf("the error: %v", err)
	}
}

func TestMessage(t *testing.T) {
	var sum [blake2b.Size]byte
	for i := range sum {
		sum[i] = byte(i)
	}
	m := message(sum, "ab")
	want := append(append([]byte("niko-sig-v1\x00"), sum[:]...), 0, 2, 'a', 'b')
	if string(m) != string(want) {
		t.Fatalf("%x", m)
	}
}

// parse takes a file only as a signer writes it: what it takes, written back, is the same bytes
func FuzzParse(f *testing.F) {
	fx := newFixture(f)
	f.Add(fx.mldsa)
	f.Add([]byte{})
	f.Add([]byte(fileText("0123456789abcdef", "", "")))
	f.Add([]byte(strings.ReplaceAll(string(fx.mldsa), "\n", "\r\n")))
	f.Add([]byte(header + "\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		p, err := parse(b)
		if err != nil {
			return
		}
		if len(p.signature) != mldsa65.SignatureSize || !isKeyID(p.keyID) || len(p.trusted) > MaxTrustedComment {
			t.Fatalf("taken: %q", b)
		}
		if fileText(p.keyID, p.trusted, base64.StdEncoding.EncodeToString(p.signature)) != string(b) {
			t.Fatalf("not as written: %q", b)
		}
	})
}
