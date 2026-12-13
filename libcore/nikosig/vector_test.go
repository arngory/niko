package nikosig

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/blake2b"

	"libcore/minisign"
)

// TestServerVector: the vector raycontrol's sigtool and internal/hybridsig read (hybrid-sig-v1 §4,
// testdata/vector), byte for byte; nikosig takes every case as the node does. The test keys are pinned for the
// signer, X is message.txt.
func TestServerVector(t *testing.T) {
	dir := filepath.Join("testdata", "vector")
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var cases []struct {
		Name    string  `json:"name"`
		Minisig string  `json:"minisig"`
		MLDSA   *string `json:"mldsa65"`
		Result  string  `json:"result"`
	}
	if err := json.Unmarshal(read("cases.json"), &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 11 {
		t.Fatalf("%d cases, the vector has 11", len(cases))
	}
	mini, err := minisign.ParsePublicKey(string(read("test-minisign.pub")))
	if err != nil {
		t.Fatal(err)
	}
	ml, err := ParsePublicKey(strings.TrimSpace(string(read("test-mldsa65.pub"))))
	if err != nil {
		t.Fatal(err)
	}
	if ml.KeyID() != "0aa4a9f8f88c567c" {
		t.Fatalf("key ID %s", ml.KeyID())
	}
	sum := blake2b.Sum512(read("message.txt"))
	want := map[string]error{
		"signature":        ErrSignature,
		"comment-mismatch": ErrTrustedComment,
		"format":           ErrFormat,
		"legacy":           minisign.ErrLegacy,
		"unknown-key":      ErrUnknownKey,
		// an upper-case key ID is no key ID of the format: refused as the file's form
		"key-id": ErrFormat,
	}
	for _, c := range cases {
		var mldsa []byte
		if c.MLDSA != nil {
			mldsa = read(*c.MLDSA)
			if mldsa == nil {
				mldsa = []byte{} // an empty file that is there
			}
		}
		minisig := string(read(c.Minisig))
		trusted, err := Verifier{Minisign: mini, MLDSA: []PublicKey{ml}}.Verify(sum, minisig, mldsa)
		if c.Result == "ok" {
			if err != nil || trusted != "hybrid-sig-v1 test vector 1, тест" {
				t.Errorf("%s: %q, %v", c.Name, trusted, err)
			}
		} else if w, ok := want[c.Result]; !ok {
			t.Errorf("%s: a result %q the test does not know", c.Name, c.Result)
		} else if !errors.Is(err, w) {
			t.Errorf("%s: %v, want %v", c.Name, err, w)
		}
		// no ML-DSA key pinned (step 1 before the owner's keys): .mldsa65 is not read, every case of the good
		// minisig holds and the legacy one is still refused
		trusted, err = Verifier{Minisign: mini}.Verify(sum, minisig, mldsa)
		switch c.Minisig {
		case "message.txt.minisig":
			if err != nil || trusted != "hybrid-sig-v1 test vector 1, тест" {
				t.Errorf("%s, no key pinned: %q, %v", c.Name, trusted, err)
			}
		case "neg-legacy-Ed.minisig":
			if !errors.Is(err, minisign.ErrLegacy) {
				t.Errorf("%s, no key pinned: %v", c.Name, err)
			}
		default:
			// signed so by the minisign key, with another comment: minisign alone holds it, and its comment is
			// not the vector's
			if err != nil || trusted == "hybrid-sig-v1 test vector 1, тест" {
				t.Errorf("%s, no key pinned: %q, %v", c.Name, trusted, err)
			}
		}
	}
}
