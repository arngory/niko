package resolverlists

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"libcore/nikoresolvers"
)

// The snapshot of the build (spec §8.1): the release the pin names (buildScript/lib/resolvers/env.sh), fetched,
// verified and put into embedded/ by cmd/resolversembed before the build. With no pin the directory holds only its
// .gitkeep, and the build has no snapshot: the floor of spec §3.3 is empty and the hardcoded lists answer.
//
//go:embed all:embedded
var embeddedFS embed.FS

// The files of a snapshot, as cmd/resolversembed writes them: the tag's name, and the release's three files under the
// names a release has at its commit.
const (
	snapshotDir = "embedded"
	// TagFile holds the tag of the embedded release, "r1.12", and nothing else.
	TagFile = "tag"
)

// ErrNoSnapshot is a directory with no snapshot in it.
var ErrNoSnapshot = errors.New("resolverlists: no snapshot")

// Embedded is the release embedded in this build, verified again against keys when the program starts: a nil release
// and no error when the build has none (no pin). A snapshot that does not verify is an error, and no snapshot is held
// for it: the build step verified it, so this is a file changed after, which no release has.
func Embedded(keys nikoresolvers.Keys) (*nikoresolvers.Release, error) {
	sub, err := fs.Sub(embeddedFS, snapshotDir)
	if err != nil {
		return nil, err
	}
	release, err := ReadSnapshot(sub, keys)
	if errors.Is(err, ErrNoSnapshot) {
		return nil, nil
	}
	return release, err
}

// ReadSnapshot is the release in fsys's root: TagFile, manifest.json, one manifest.json.<key ID>.minisig, the same
// signer's manifest.json.<key ID>.mldsa65 when the release has one, and resolvers.json, verified as a release is (nikoresolvers.Verify). ErrNoSnapshot when there is no TagFile.
func ReadSnapshot(fsys fs.FS, keys nikoresolvers.Keys) (*nikoresolvers.Release, error) {
	tag, err := fs.ReadFile(fsys, TagFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoSnapshot
	}
	if err != nil {
		return nil, err
	}
	manifest, err := fs.ReadFile(fsys, nikoresolvers.ManifestName)
	if err != nil {
		return nil, fmt.Errorf("resolverlists: the snapshot: %w", err)
	}
	resolvers, err := fs.ReadFile(fsys, nikoresolvers.ResolversName)
	if err != nil {
		return nil, fmt.Errorf("resolverlists: the snapshot: %w", err)
	}
	names, err := fs.Glob(fsys, nikoresolvers.ManifestName+".*.minisig")
	if err != nil || len(names) == 0 {
		return nil, fmt.Errorf("resolverlists: the snapshot has no signature file")
	}
	var refusal error
	for _, name := range names {
		signature, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("resolverlists: the snapshot: %w", err)
		}
		mldsa, err := snapshotMLDSA(fsys, keys, name)
		if err != nil {
			return nil, fmt.Errorf("resolverlists: the snapshot: %w", err)
		}
		release, err := nikoresolvers.Verify(keys, strings.TrimSpace(string(tag)), manifest, signature, mldsa, resolvers)
		if err == nil {
			return release, nil
		}
		refusal = err
	}
	return nil, fmt.Errorf("resolverlists: the snapshot: %w", refusal)
}

// snapshotMLDSA is the ML-DSA-65 signature file in fsys of the signer whose .minisig is named so, nil when there is none
// or the signer has no such key pinned.
func snapshotMLDSA(fsys fs.FS, keys nikoresolvers.Keys, minisig string) ([]byte, error) {
	for _, signers := range keys {
		for _, signer := range signers {
			if nikoresolvers.SignatureName(signer.Minisign) != minisig {
				continue
			}
			for _, key := range signer.MLDSA {
				mldsa, err := fs.ReadFile(fsys, nikoresolvers.MLDSASignatureName(key))
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				if err == nil && mldsa == nil {
					mldsa = []byte{} // a file that is there, however short
				}
				return mldsa, err
			}
		}
	}
	return nil, nil
}
