package libcore

import (
	"golang.org/x/crypto/blake2b"

	"libcore/minisign"
	"libcore/nikosig"
)

// MinisignVerify is the trusted comment of signature (a .minisig file's text) over data under publicKey (a .pub
// file's text, or its key line), or an error when the signature or its trusted comment does not hold.
func MinisignVerify(publicKey string, signature string, data []byte) (string, error) {
	key, err := minisign.ParsePublicKey(publicKey)
	if err != nil {
		return "", err
	}
	return minisign.Verify(key, signature, data)
}

// UpdateSumsVerify is the trusted comment of sums, the SHA256SUMS of a release of the app (release.yml), or an error
// when a signature does not hold: signature, the text of its .minisig, under publicKey (niko-update.pub's key line) in
// the prehashed form alone, and mldsa, its ML-DSA-65 file (hybrid-sig-v1), under mldsaKey (niko-update.mldsa65.pub),
// empty in a build that pins none. mldsaPresent says the release has that file: gomobile hands an empty array over as
// nil, and an empty file that is there is refused, not taken for none. With no file the minisign signature alone holds
// (step 1).
func UpdateSumsVerify(publicKey string, mldsaKey string, sums []byte, signature string, mldsa []byte, mldsaPresent bool) (string, error) {
	key, err := minisign.ParsePublicKey(publicKey)
	if err != nil {
		return "", err
	}
	verifier := nikosig.Verifier{Minisign: key}
	if mldsaKey != "" {
		pinned, err := nikosig.ParsePublicKey(mldsaKey)
		if err != nil {
			return "", err
		}
		verifier.MLDSA = []nikosig.PublicKey{pinned}
	}
	switch {
	case !mldsaPresent:
		mldsa = nil
	case mldsa == nil:
		mldsa = []byte{}
	}
	return verifier.Verify(blake2b.Sum512(sums), signature, mldsa)
}

// UpdateMLDSAFileName is the name of the ML-DSA-65 signature file of a release's SHA256SUMS made with mldsaKey, or
// empty with no key: there is no such file to ask for then.
func UpdateMLDSAFileName(mldsaKey string) (string, error) {
	if mldsaKey == "" {
		return "", nil
	}
	key, err := nikosig.ParsePublicKey(mldsaKey)
	if err != nil {
		return "", err
	}
	return key.FileName("SHA256SUMS"), nil
}
