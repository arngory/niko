package nikorules

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"libcore/minisign"
)

// keyIDText is a key's ID as minisign prints it: the key number read as a little-endian 64-bit integer, in 16
// upper-case hex digits (FORMAT.md §2)
func keyIDText(k minisign.PublicKey) string {
	return fmt.Sprintf("%016X", binary.LittleEndian.Uint64(k.ID[:]))
}

// keyText is a key as the second line of its .pub file has it: base64("Ed" ‖ key number ‖ Ed25519 public key)
func keyText(k minisign.PublicKey) string {
	return base64.StdEncoding.EncodeToString(append(append([]byte("Ed"), k.ID[:]...), k.Key...))
}

func TestBuildTrust(t *testing.T) {
	trust, err := BuildTrust()
	if err != nil {
		t.Fatal(err)
	}
	if trust.Epoch != 1 {
		t.Errorf("the build's epoch is %d, want 1", trust.Epoch)
	}
	if len(trust.Keys) != 1 {
		t.Fatalf("%d lists keys, want one", len(trust.Keys))
	}
	if got := keyIDText(trust.Keys[0]); got != "352369B3BF839B6E" {
		t.Errorf("the lists key's ID is %s, want 352369B3BF839B6E", got)
	}
	if got := keyText(trust.Keys[0]); got != "RWRum4O/s2kjNe/TKJoxUXh8thDtnftKOq9cD46bast5FWEukFYO1Ofc" {
		t.Errorf("the lists key is %s", got)
	}
}

// the keys the lists key must not be: the app's update key, the desktop window's update keys, the lists' freshness
// key of epoch 1 (a reader takes it from the signed manifest only), the test vectors' throwaway keys
func TestListsKeyIsNoOtherKey(t *testing.T) {
	trust, err := BuildTrust()
	if err != nil {
		t.Fatal(err)
	}
	others := map[string]minisign.PublicKey{}
	for name, path := range map[string]string{
		"the app's niko-update.pub":      "../../niko-update.pub",
		"the window's update key":        "../nikoupdater/niko-desktop-update.pub",
		"the window's backup update key": "../nikoupdater/niko-desktop-backup.pub",
	} {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		key, err := minisign.ParsePublicKey(string(text))
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		others[name] = key
	}
	for name, text := range map[string]string{
		// FORMAT.md §2, keys/freshness.pub of arngory/niko-routes
		"the freshness key of epoch 1": "RWQ0SnHSRWorBsIT6VTgSFEq3Hw9uTibv2o6tImCKkVihJRuQIL4AvDR",
		// testdata/vectors/basic/keys of arngory/niko-routes
		"the TEST-ONLY lists key":     "RWTP0JFeOWQYKwfXHuAls1V67rgxmyIkXbThAYph/iIx0FbgMIO+s/bJ",
		"the TEST-ONLY freshness key": "RWSwJes/bmRz5jOvGAN336CGg484PkMHv/ER60F2r5JnoZvEdhtl8s66",
	} {
		key, err := minisign.ParsePublicKey(text)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		others[name] = key
	}
	if got := keyIDText(others["the TEST-ONLY lists key"]); got != "2B1864395E91D0CF" {
		t.Fatalf("the TEST-ONLY lists key's ID is %s", got)
	}
	for _, mine := range trust.Keys {
		for name, other := range others {
			if mine.ID == other.ID || bytes.Equal(mine.Key, other.Key) {
				t.Errorf("a lists key of the build is %s", name)
			}
		}
	}
}

// The guarantee does not rest on the epoch alone: no key embedded in a build is a test vector's, by its ID, by its
// bytes, by its file's name or by what its file says of itself.
func TestNoVectorKeyEmbedded(t *testing.T) {
	trust, err := BuildTrust()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range trust.Keys {
		// testdata/vectors/basic/keys of arngory/niko-routes: the lists key and the freshness key
		if id := keyIDText(key); id == "2B1864395E91D0CF" || id == "E673646E3FEB25B0" {
			t.Errorf("the build trusts the test vectors' key %s", id)
		}
	}
	entries, err := os.ReadDir("keys")
	if err != nil {
		t.Fatal(err)
	}
	pairs := 0
	for id, pair := range trust.MLDSA {
		pairs += len(pair)
		if !slices.ContainsFunc(trust.Keys, func(k minisign.PublicKey) bool { return KeyID(k) == id }) {
			t.Errorf("an ML-DSA-65 key is paired with %s, no lists key of the build", id)
		}
	}
	if len(entries) != len(trust.Keys)+pairs {
		t.Errorf("%d files in keys/, %d keys in the trust and %d paired with them: every file there is embedded and trusted",
			len(entries), len(trust.Keys), pairs)
	}
	for _, e := range entries {
		text, err := os.ReadFile(filepath.Join("keys", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range []string{"TEST", "test", "vector", "throwaway"} {
			if strings.Contains(e.Name(), word) || bytes.Contains(text, []byte(word)) {
				t.Errorf("keys/%s says %q: a test's key among the build's", e.Name(), word)
			}
		}
		if strings.HasSuffix(e.Name(), ".mldsa65.pub") {
			// BuildTrust held it to its ID (nikosig.PinnedKey)
			continue
		}
		key, err := minisign.ParsePublicKey(string(text))
		if err != nil {
			t.Fatalf("keys/%s: %v", e.Name(), err)
		}
		if id := keyIDText(key); id == "2B1864395E91D0CF" || id == "E673646E3FEB25B0" {
			t.Errorf("keys/%s is the test vectors' key %s", e.Name(), id)
		}
		// the file is one of the trust's keys: nothing lies in keys/ unused, waiting to be embedded
		found := false
		for _, trusted := range trust.Keys {
			found = found || trusted.ID == key.ID && bytes.Equal(trusted.Key, key.Key)
		}
		if !found {
			t.Errorf("keys/%s is not a key of the build's trust", e.Name())
		}
	}
}

// storesMLDSA: store_ops.go sets the MLDSA of the manifest in use, the signature files it keeps, not a trust's keys.
func storesMLDSA(name string) bool { return name == "store_ops.go" }

// A build has no way to trust epoch 0 or a key that is not in keys/: outside the _test.go files only BuildTrust (in
// keys.go) makes a Trust with anything in it or sets a Trust's keys, the only files embedded are of keys/, which holds
// keys/lists-epoch1.pub and the ML-DSA-65 key of its pair alone, and no file names the vectors' keys or their directory. The test trust (epoch 0, the
// vectors' lists key) is made in _test.go files, which no build compiles.
func TestOnlyTheBuildMakesATrust(t *testing.T) {
	entries, err := os.ReadDir("keys")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "lists-epoch1.pub" && e.Name() != "lists-epoch1.mldsa65.pub" {
			t.Errorf("keys/%s: the lists keys of the build are embedded from here; nothing else belongs here", e.Name())
		}
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		text, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range []string{"TEST-ONLY", "testdata"} {
			if bytes.Contains(text, []byte(word)) {
				t.Errorf("%s names %q: the vectors and their keys are the tests' alone", name, word)
			}
		}
		parsed, err := parser.ParseFile(fset, name, text, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for _, group := range parsed.Comments {
			for _, c := range group.List {
				// the lists key from keys.go; beside it only the TLS roots the check against GitHub dials with
				// (github.go), which sign no list
				lists := name == "keys.go" && (c.Text == "//go:embed keys/lists-epoch1.pub" || c.Text == "//go:embed keys")
				roots := name == "github.go" && c.Text == "//go:embed github_roots.pem"
				if strings.HasPrefix(c.Text, "//go:embed") && !lists && !roots {
					t.Errorf("%s: %s: only keys.go embeds the lists key, and github.go GitHub's roots", name, c.Text)
				}
			}
		}
		ast.Inspect(parsed, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CompositeLit:
				if id, ok := n.Type.(*ast.Ident); ok && id.Name == "Trust" && len(n.Elts) > 0 && name != "keys.go" {
					t.Errorf("%s: a Trust made outside keys.go", fset.Position(n.Pos()))
				}
			case *ast.AssignStmt:
				// t.Keys = …: the keys of a Trust changed after it was made
				for _, left := range n.Lhs {
					if sel, ok := left.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Keys" || sel.Sel.Name == "MLDSA" && !storesMLDSA(name)) && name != "keys.go" {
						t.Errorf("%s: %s assigned outside keys.go", fset.Position(n.Pos()), sel.Sel.Name)
					}
				}
			}
			return true
		})
	}
	// and the one place that does make it writes the constant, which is not the vectors' epoch
	if buildEpoch < 1 {
		t.Errorf("the build's epoch is %d: epoch 0 is the test vectors'", buildEpoch)
	}
}
