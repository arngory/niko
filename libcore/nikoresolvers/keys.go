package nikoresolvers

import (
	"embed"
	"errors"
	"fmt"
	"slices"
	"strings"

	"libcore/minisign"
	"libcore/nikosig"
)

// The public key of epoch 1 (spec §3.5, key ID 7680551645ED98B5): keys/resolvers.pub of arngory/niko-resolvers at
// 4bdf872, a minisign public key file. It is a file of its own, embedded, and never written as text in Go source.
//
//go:embed keys/resolvers-epoch1.pub
var epoch1Key string

// The directory of the public keys: the ML-DSA-65 key paired with epoch 1's (hybrid-sig-v1), once the owner has made it,
// is keys/resolvers-epoch1.mldsa65.pub in it, and Epoch1MLDSAKeyID its ID.
//
//go:embed keys
var keyFiles embed.FS

// lowestEpoch is the lowest epoch a reader takes: "Epoch 0 is for test vectors only. No production Niko carries a
// key for it, so a vector never verifies in a release build even if its throwaway key leaked into one. The first
// real epoch is 1" (spec §3.3). A table with a key for a lower epoch is not read for it, whatever the table: no
// caller can make a build take the vectors' epoch. Nothing a build compiles changes it; the package's own tests
// lower it, in a _test.go file, to run the vectors.
var lowestEpoch uint64 = 1

// Keys maps an epoch to the signer(s) of its releases: "a reader accepts only the epochs it has a key for" (spec §3.3).
// A signer is its minisign key and the ML-DSA-65 keys paired with it, never another signer's; an epoch whose releases
// must have both signatures has Required set (step 2 of hybrid-sig-v1: a new epoch).
type Keys map[uint64][]nikosig.Verifier

// BuildKeys is the table of this build: epoch 1 and the key embedded for it. There is no epoch 0 in it.
func BuildKeys() (Keys, error) {
	key, err := minisign.ParsePublicKey(epoch1Key)
	if err != nil {
		return nil, fmt.Errorf("nikoresolvers: the key of epoch 1: %w", err)
	}
	if id := KeyID(key); id != Epoch1KeyID {
		return nil, fmt.Errorf("nikoresolvers: the key of epoch 1 is %s, not %s", id, Epoch1KeyID)
	}
	mldsa, err := nikosig.PinnedKey(keyFiles, "keys/resolvers-epoch1.mldsa65.pub", Epoch1MLDSAKeyID)
	if err != nil {
		return nil, fmt.Errorf("nikoresolvers: the ML-DSA-65 key of epoch 1: %w", err)
	}
	return Keys{1: {{Minisign: key, MLDSA: mldsa}}}, nil
}

// Epoch1KeyID is the ID of epoch 1's key (spec §3.5), which BuildKeys holds the embedded file to.
const Epoch1KeyID = "7680551645ED98B5"

// Epoch1MLDSAKeyID is the ID of the ML-DSA-65 key paired with it, which BuildKeys holds the embedded file to; empty
// while there is no such key, and then no release's .mldsa65 file is asked for.
const Epoch1MLDSAKeyID = ""

// Has says whether the table has a key for the epoch, and the epoch is one a build takes.
func (k Keys) Has(epoch uint64) bool {
	return epoch >= lowestEpoch && len(k[epoch]) > 0
}

// PinsMLDSA says whether id is the ID of an ML-DSA-65 key the table pins, whichever signer's.
func (k Keys) PinsMLDSA(id string) bool {
	for _, signers := range k {
		for _, signer := range signers {
			if slices.ContainsFunc(signer.MLDSA, func(key nikosig.PublicKey) bool { return key.KeyID() == id }) {
				return true
			}
		}
	}
	return false
}

// Epochs are the epochs of the table a reader takes that are not below from, ascending: "every epoch the reader has a
// key for and that is not below the held epoch" (spec §3.4).
func (k Keys) Epochs(from uint64) []uint64 {
	var out []uint64
	for epoch := range k {
		if epoch >= from && k.Has(epoch) {
			out = append(out, epoch)
		}
	}
	slices.Sort(out)
	return out
}

// KeyID is a key's ID as minisign prints it: 16 upper-case hex digits, the 8 bytes of the ID taken as a little-endian
// number.
func KeyID(key minisign.PublicKey) string {
	var b strings.Builder
	for i := len(key.ID) - 1; i >= 0; i-- {
		fmt.Fprintf(&b, "%02X", key.ID[i])
	}
	return b.String()
}

// SignatureName is the name of the file that holds the signature of manifest.json made by the key: "a reader looks
// for that name for each key it trusts and for nothing else" (spec §3.1).
func SignatureName(key minisign.PublicKey) string {
	return ManifestName + "." + KeyID(key) + ".minisig"
}

// MLDSASignatureName is the name of the file that holds the ML-DSA-65 signature of manifest.json made by the key,
// beside the minisign one (hybrid-sig-v1).
func MLDSASignatureName(key nikosig.PublicKey) string { return key.FileName(ManifestName) }

var errNoKey = errors.New("nikoresolvers: no key for the epoch")
