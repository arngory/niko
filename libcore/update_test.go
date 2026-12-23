package libcore

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"os"
	"strings"
	"testing"

	"golang.org/x/crypto/blake2b"

	"libcore/minisign"
	"libcore/nikosig"
	"libcore/nikosig/nikosigtest"
)

// updateSigner is a throwaway minisign key made from a fixed text; alg is "ED" (prehashed) or "Ed" (legacy).
func updateSigner() (public string, sign func(alg string, data []byte, trusted string) string) {
	seed := sha256.Sum256([]byte("libcore update test"))
	private := ed25519.NewKeyFromSeed(seed[:])
	id := []byte("updtest1")
	line := func(parts ...[]byte) string {
		var all []byte
		for _, part := range parts {
			all = append(all, part...)
		}
		return base64.StdEncoding.EncodeToString(all)
	}
	return line([]byte("Ed"), id, private.Public().(ed25519.PublicKey)), func(alg string, data []byte, trusted string) string {
		if alg == "ED" {
			sum := blake2b.Sum512(data)
			data = sum[:]
		}
		signature := ed25519.Sign(private, data)
		global := ed25519.Sign(private, append(append([]byte{}, signature...), trusted...))
		return "untrusted comment: test\n" + line([]byte(alg), id, signature) + "\ntrusted comment: " + trusted + "\n" + line(global) + "\n"
	}
}

func TestUpdateSumsVerify(t *testing.T) {
	public, sign := updateSigner()
	ml, other := nikosigtest.Derive("app update"), nikosigtest.Derive("app update, another")
	sums := []byte("0000  Niko-1.71.0-arm64-v8a.apk\n")
	const tag = "niko v1.71.0"
	minisig := sign("ED", sums, tag)
	good := ml.Sign(sums, tag)
	for _, c := range []struct {
		name    string
		key     string
		minisig string
		mldsa   []byte
		present bool
		want    error
	}{
		{"both", ml.Text, minisig, good, true, nil},
		{"the key file's line end", ml.Text + "\n", minisig, good, true, nil},
		{"the release has no file", ml.Text, minisig, nil, false, nil},
		{"no key in the build", "", minisig, []byte("x"), true, nil},
		{"empty, as gomobile hands it over", ml.Text, minisig, nil, true, nikosig.ErrFormat},
		{"another key's", ml.Text, minisig, other.Sign(sums, tag), true, nikosig.ErrUnknownKey},
		{"of another release", ml.Text, minisig, ml.Sign(sums, "niko v1.70.0"), true, nikosig.ErrTrustedComment},
		{"of other sums", ml.Text, minisig, ml.Sign([]byte("other"), tag), true, nikosig.ErrSignature},
		{"minisign does not hold, ML-DSA does", ml.Text, sign("ED", []byte("other"), tag), good, true, minisign.ErrSignature},
		{"the legacy form", "", sign("Ed", sums, tag), nil, false, minisign.ErrLegacy},
		{"a key that is none", "AAAA", minisig, nil, false, nikosig.ErrNotPublicKey},
	} {
		trusted, err := UpdateSumsVerify(public, c.key, sums, c.minisig, c.mldsa, c.present)
		if !errors.Is(err, c.want) || (err == nil) != (trusted == tag) {
			t.Errorf("%s: %q, %v, want %v", c.name, trusted, err, c.want)
		}
	}
}

func TestUpdateMLDSAFileName(t *testing.T) {
	ml := nikosigtest.Derive("app update")
	if name, err := UpdateMLDSAFileName(ml.Text); err != nil || name != "SHA256SUMS."+ml.Pub.KeyID()+".mldsa65" {
		t.Errorf("%q, %v", name, err)
	}
	if name, err := UpdateMLDSAFileName(""); err != nil || name != "" {
		t.Errorf("no key: %q, %v", name, err)
	}
	if _, err := UpdateMLDSAFileName("AAAA"); err == nil {
		t.Error("a key that is none is taken")
	}
}

// The app's ML-DSA-65 key, once niko-update.mldsa65.pub is there: a key, and none of the lists'.
func TestUpdateMLDSAKeyFile(t *testing.T) {
	text, err := os.ReadFile("../niko-update.mldsa65.pub")
	if errors.Is(err, os.ErrNotExist) {
		t.Skip("no key yet")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nikosig.ParsePublicKey(string(text)); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"nikoresolvers/keys/resolvers-epoch1.mldsa65.pub", "nikorules/keys/lists-epoch1.mldsa65.pub"} {
		if list, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(list)) == strings.TrimSpace(string(text)) {
			t.Errorf("the app's key is %s", path)
		}
	}
}
