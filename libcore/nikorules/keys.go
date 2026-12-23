package nikorules

import (
	"embed"
	"fmt"

	"libcore/minisign"
	"libcore/nikosig"
)

// buildEpoch is the epoch of the lists keys this build trusts: "Production builds of the readers use an epoch ≥ 1
// (now 1) and refuse every other" (FORMAT.md §8). A release that drops a leaked lists key raises it, and the accepted
// version starts again from zero (rules-v1 §3.4).
const buildEpoch uint64 = 1

// The lists key of epoch 1, key ID 352369B3BF839B6E: arngory/niko-routes keys/lists.pub as of its commit
// 10ee32d639b6cd9c0d80fe4b43f7cd7f44205894, byte for byte. It signs manifest.json and nothing else: not the app's
// updates (niko-update.pub), not the desktop window's (libcore/nikoupdater). The freshness key is never embedded: "the
// freshness keys a reader takes only from the signed manifest" (FORMAT.md §2). Nothing replaces the key at run time.
//
//go:embed keys/lists-epoch1.pub
var listsEpoch1Pub string

// The directory of the lists keys: the ML-DSA-65 key paired with epoch 1's (hybrid-sig-v1), once the owner has made it,
// is keys/lists-epoch1.mldsa65.pub in it, and listsEpoch1MLDSAKeyID its ID; empty while there is no such key, and then
// no manifest's .mldsa65 file is asked for.
//
//go:embed keys
var keyFiles embed.FS

const listsEpoch1MLDSAKeyID = ""

// BuildTrust is what this build trusts for the lists: epoch 1 and its lists key. An embedded file that does not parse
// is an error, never a trust without keys. It is the only place outside the tests that makes a Trust with keys: the
// test vectors' epoch 0 and their throwaway keys exist in _test.go files alone (keys_test.go holds that).
func BuildTrust() (Trust, error) {
	files := []struct{ name, text, mldsa, mldsaID string }{
		{"keys/lists-epoch1.pub", listsEpoch1Pub, "keys/lists-epoch1.mldsa65.pub", listsEpoch1MLDSAKeyID},
	}
	keys := make([]minisign.PublicKey, 0, len(files))
	pairs := map[string][]nikosig.PublicKey{}
	for _, f := range files {
		key, err := minisign.ParsePublicKey(f.text)
		if err != nil {
			return Trust{}, fmt.Errorf("nikorules: %s: %w", f.name, err)
		}
		keys = append(keys, key)
		pair, err := nikosig.PinnedKey(keyFiles, f.mldsa, f.mldsaID)
		if err != nil {
			return Trust{}, fmt.Errorf("nikorules: %w", err)
		}
		if len(pair) > 0 {
			pairs[KeyID(key)] = pair
		}
	}
	// not on the constant alone: a build whose epoch came out as the test vectors' has no trust at all
	trust := Trust{Epoch: buildEpoch, Keys: keys, MLDSA: pairs}
	if trust.Epoch < 1 {
		return Trust{}, fmt.Errorf("nikorules: epoch %d is the test vectors'; a build's is 1 or more", trust.Epoch)
	}
	return trust, nil
}
