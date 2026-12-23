package nikorules

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"libcore/minisign"
)

// The tests take the vectors' epoch: the server's signed vectors are of epoch 0, and so are the files the tests sign
// themselves. This file is the only place that lowers lowestEpoch, and no build compiles it.
func init() {
	lowestEpoch = 0
}

// asABuild runs check with lowestEpoch as a build has it.
func asABuild(t *testing.T, check func()) {
	t.Helper()
	was := lowestEpoch
	lowestEpoch = 1
	defer func() { lowestEpoch = was }()
	check()
}

// A build cannot be made to trust epoch 0: "A vector therefore cannot verify in a release build, even if its
// throwaway key leaked into one" (FORMAT.md §8). With the vectors' key handed to the checks as a trust of epoch 0,
// which is all a caller could do, the vectors do not verify.
func TestNoBuildTrustsEpochZero(t *testing.T) {
	r := serverVector(t)
	m, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, nil, Accepted{})
	if err != nil || r.trust.Epoch != 0 {
		t.Fatalf("the vector under the tests' trust of epoch %d: %v", r.trust.Epoch, err)
	}
	if _, err := VerifyTimestamp(m, r.timestampRaw, r.timestampSig); err != nil {
		t.Fatal(err)
	}
	refused, err := filepath.Glob("testdata/vectors/refuse/manifest-*.json")
	if err != nil || len(refused) == 0 {
		t.Fatalf("%v, %d files", err, len(refused))
	}

	asABuild(t, func() {
		// the vector, under its own key, in its own epoch
		if _, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, nil, Accepted{}); !errors.Is(err, ErrEpoch) {
			t.Errorf("the vector under a trust of epoch 0, in a build: %v", err)
		}
		// its key in the build's epoch: the manifest says 0
		if _, err := VerifyManifest(Trust{Epoch: 1, Keys: r.trust.Keys}, r.manifestRaw, r.manifestSigs, nil, Accepted{}); !errors.Is(err, ErrEpoch) {
			t.Errorf("the vector under its key as epoch 1's: %v", err)
		}
		// a trust of epoch 0 with no key, with the production key
		production, err := minisign.ParsePublicKey(productionListsKey)
		if err != nil {
			t.Fatal(err)
		}
		for name, keys := range map[string][]minisign.PublicKey{"no key": nil, "the production key": {production}, "both": {production, r.trust.Keys[0]}} {
			if _, err := VerifyManifest(Trust{Epoch: 0, Keys: keys}, r.manifestRaw, r.manifestSigs, nil, Accepted{}); !errors.Is(err, ErrEpoch) {
				t.Errorf("a trust of epoch 0 with %s: %v", name, err)
			}
		}
		// a manifest of epoch 0, however a caller came by it, gives no timestamp
		if _, err := VerifyTimestamp(m, r.timestampRaw, r.timestampSig); !errors.Is(err, ErrEpoch) {
			t.Errorf("the vector's timestamp under a manifest of epoch 0: %v", err)
		}
		// nor is any file of the refuse vectors taken: the one of epoch 1 among them (manifest-epoch-1, signed with
		// the vectors' key) is a manifest of epoch 1 only for one who trusts that key, and no build has it
		// (TestNoVectorKeyEmbedded, beside the built-in key)
		for _, path := range refused {
			raw, sig := readFile(t, path), string(readFile(t, path+".minisig"))
			if _, err := VerifyManifest(r.trust, raw, []string{sig}, nil, Accepted{}); !errors.Is(err, ErrEpoch) {
				t.Errorf("%s under a trust of epoch 0, in a build: %v", path, err)
			}
			if _, err := VerifyManifest(Trust{Epoch: 1, Keys: []minisign.PublicKey{production}}, raw, []string{sig}, nil, Accepted{}); !errors.Is(err, ErrSignature) {
				t.Errorf("%s under the production key: %v", path, err)
			}
		}
	})

	// back as the tests have it
	if _, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, nil, Accepted{}); err != nil {
		t.Fatal(err)
	}
}

// What a build compiles (the files that are not tests) declares lowestEpoch as 1 and never writes to it; and the
// vectors' keys and the trust of epoch 0 are in test files only.
func TestLowestEpochIsTheBuilds(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	declared := 0
	for _, name := range files {
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		// no build tag keeps a file out of some builds, where another could stand in for it
		if strings.Contains(string(src), "lowestEpoch") && strings.Contains(string(src), "//go:build") {
			t.Errorf("%s: lowestEpoch in a file under a build tag", name)
		}
		for _, word := range []string{"2B1864395E91D0CF", "E673646E3FEB25B0", "RWTP0JFeOWQYKwfXHuAls1V67rgxmyIkXbThAYph", "RWSwJes/bmRz5jOvGAN336CGg484PkMHv"} {
			if strings.Contains(string(src), word) {
				t.Errorf("%s: a key of the test vectors (%s) in what a build compiles", name, word)
			}
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		written := func(e ast.Expr, how string) {
			ast.Inspect(e, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == "lowestEpoch" {
					t.Errorf("%s: lowestEpoch is %s", fset.Position(id.Pos()), how)
				}
				return true
			})
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ValueSpec:
				for i, id := range n.Names {
					if id.Name != "lowestEpoch" {
						continue
					}
					declared++
					value, ok := ast.Expr(nil), i < len(n.Values)
					if ok {
						value = n.Values[i]
					}
					if lit, isLit := value.(*ast.BasicLit); !ok || !isLit || lit.Value != "1" {
						t.Errorf("%s: lowestEpoch is not declared as 1", fset.Position(id.Pos()))
					}
				}
			case *ast.AssignStmt:
				for _, lhs := range n.Lhs {
					written(lhs, "assigned")
				}
			case *ast.IncDecStmt:
				written(n.X, "changed")
			case *ast.UnaryExpr:
				if n.Op == token.AND {
					written(n.X, "taken the address of")
				}
			}
			return true
		})
	}
	if declared != 1 {
		t.Errorf("lowestEpoch is declared %d times in what a build compiles", declared)
	}
}
