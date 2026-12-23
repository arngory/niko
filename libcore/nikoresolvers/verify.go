package nikoresolvers

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"golang.org/x/crypto/blake2b"

	"libcore/gittags"
	"libcore/minisign"
	"libcore/nikosig"
)

// Release is a release of the lists, verified: the three files and what they say. The bytes are kept as they were
// fetched, for the caller to install together and atomically (spec §3.4 step 5): Verify, handed the same bytes and
// the tag, gives the same Release back, which is how a held or an embedded release is read again.
type Release struct {
	// Tag is the release's tag, "r1.12", and Epoch and Version are the manifest's, which the tag's name equals.
	Tag            string
	Epoch, Version uint64
	// Built is the manifest's build time, unix seconds: what a client shows as the list's age.
	Built uint64
	// Commit is the commit the files were fetched at; empty for a release read from stored bytes.
	Commit string
	// ManifestSHA256 is the hex SHA-256 of ManifestJSON: "one version, one manifest".
	ManifestSHA256 string

	// ManifestJSON, Signature and ResolversJSON are manifest.json, the signature file that verified it
	// (manifest.json.<key ID>.minisig) and resolvers.json, as fetched.
	ManifestJSON, Signature, ResolversJSON []byte
	// KeyID is the key whose signature held.
	KeyID string
	// MLDSA is the ML-DSA-65 signature file that held beside Signature (manifest.json.<key ID>.mldsa65), as fetched, and
	// MLDSAKeyID its key; nil and empty when there was none, or the signer has no such key pinned.
	MLDSA      []byte
	MLDSAKeyID string

	List *List
}

// Held is the release as a reader holds it.
func (r *Release) Held() Held {
	return Held{Epoch: r.Epoch, Version: r.Version, ManifestSHA256: r.ManifestSHA256}
}

// SHA256Hex is the hex SHA-256 of data, as the manifest writes it.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ParseTag is the epoch and the version of a canonical tag name "r<E>.<N>" (spec §1): decimal, no leading zeros, each
// at most 2^53, the version at least 1.
func ParseTag(tag string) (epoch, version uint64, ok bool) {
	v, ok := gittags.ParseTag(TagPrefix, tag)
	return v.Epoch, v.N, ok
}

// Verify is the release of the tag whose files are given: manifest.json, one signature file of it
// (manifest.json.<key ID>.minisig), the same signer's ML-DSA-65 one (manifest.json.<key ID>.mldsa65, nil when there is
// none; an empty file is not nil) and resolvers.json, as fetched. It is VerifyManifest and VerifyResolvers.
func Verify(keys Keys, tag string, manifest, signature, mldsa, resolvers []byte) (*Release, error) {
	r, m, err := VerifyManifest(keys, tag, manifest, signature, mldsa)
	if err != nil {
		return nil, err
	}
	if err := VerifyResolvers(m, resolvers, r); err != nil {
		return nil, err
	}
	return r, nil
}

// VerifyManifest is steps 2 and 3 of spec §3.4 for the manifest: manifest.json (at most 4 KiB) and a signature file
// of it (at most 4 KiB) for the tag. The tag's name is canonical; its epoch is one of keys; one key of that epoch
// signed the bytes in the prehashed form ("ED"; the legacy "Ed" is refused, whether or not it holds), and with the
// exact trusted comment "niko-resolvers manifest <tag>"; with an ML-DSA-65 key pinned for that signer, mldsa holds as
// well, under a key of the same signer (nikosig.Verifier: nil is no file, and a file that is there must hold); then the
// manifest is read strictly and its epoch and version
// are the tag's. The Release it answers has no resolvers.json yet: that is VerifyResolvers' to fill, from what the
// manifest says of it.
func VerifyManifest(keys Keys, tag string, manifest, signature, mldsa []byte) (*Release, *Manifest, error) {
	epoch, version, ok := ParseTag(tag)
	if !ok {
		return nil, nil, fmt.Errorf("%w: %q is not a tag name r<epoch>.<version>, decimal with no leading zeros", ErrFormat, tag)
	}
	if !keys.Has(epoch) {
		return nil, nil, fmt.Errorf("%w: %s", ErrEpoch, tag)
	}
	if len(manifest) > MaxManifestSize {
		return nil, nil, fmt.Errorf("%w: a manifest of %d bytes, the limit is %d", ErrTooLarge, len(manifest), MaxManifestSize)
	}
	if len(signature) > MaxSignatureSize {
		return nil, nil, fmt.Errorf("%w: a signature of %d bytes, the limit is %d", ErrTooLarge, len(signature), MaxSignatureSize)
	}
	signer, err := verifySignature(keys[epoch], tag, manifest, signature, mldsa)
	if err != nil {
		return nil, nil, err
	}
	var mldsaKeyID string
	if len(signer.MLDSA) == 0 {
		// not read, so not a part of what was verified
		mldsa = nil
	} else if mldsa != nil {
		if mldsaKeyID, err = nikosig.FileKeyID(mldsa); err != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrSignature, err)
		}
	}
	m, err := DecodeManifest(manifest, keys)
	if err != nil {
		return nil, nil, err
	}
	if m.Epoch != epoch || m.Version != version || TagName(m.Epoch, m.Version) != tag {
		return nil, nil, fmt.Errorf("%w: %s holds epoch %d, version %d", ErrTagMismatch, tag, m.Epoch, m.Version)
	}
	return &Release{
		Tag: tag, Epoch: m.Epoch, Version: m.Version, Built: m.Built,
		ManifestSHA256: SHA256Hex(manifest), ManifestJSON: manifest, Signature: signature, KeyID: KeyID(signer.Minisign),
		MLDSA: mldsa, MLDSAKeyID: mldsaKeyID,
	}, m, nil
}

// verifySignature is the signer of the epoch whose signatures hold over the manifest: the minisign one, in the prehashed
// form, and the ML-DSA-65 one when it is there and the signer has a key for it, with the trusted comment of the tag.
func verifySignature(signers []nikosig.Verifier, tag string, manifest, signature, mldsa []byte) (nikosig.Verifier, error) {
	sum := blake2b.Sum512(manifest)
	var refused error
	for _, signer := range signers {
		trusted, err := signer.Verify(sum, string(signature), mldsa)
		if err != nil {
			// the most telling refusal is kept: the legacy form over the rest, and any over "another signer's"
			if refused == nil || errors.Is(err, minisign.ErrLegacy) || anotherSigner(refused) && !anotherSigner(err) {
				refused = err
			}
			continue
		}
		if want := TrustedCommentPrefix + tag; trusted != want {
			return nikosig.Verifier{}, fmt.Errorf("%w: %q, not %q", ErrTrustedComment, trusted, want)
		}
		return signer, nil
	}
	if refused == nil {
		refused = errNoKey
	}
	return nikosig.Verifier{}, fmt.Errorf("%w: %w", ErrSignature, refused)
}

// anotherSigner says a signature was refused for being of a key that is not the signer's, not for being wrong.
func anotherSigner(err error) bool {
	return errors.Is(err, minisign.ErrOtherKey) || errors.Is(err, nikosig.ErrUnknownKey)
}

// VerifyResolvers is steps 4 of spec §3.4: resolvers.json of at most the manifest's size (and 1 MiB) with that size
// and that SHA-256, checked before it is parsed, then read strictly. On success it fills the release's ResolversJSON
// and List. release may be nil, for a caller that wants the list alone.
func VerifyResolvers(m *Manifest, resolvers []byte, release *Release) error {
	if len(resolvers) > MaxResolversSize {
		return fmt.Errorf("%w: resolvers.json is %d bytes, the limit is %d", ErrTooLarge, len(resolvers), MaxResolversSize)
	}
	if uint64(len(resolvers)) != m.Resolvers.Size {
		return fmt.Errorf("%w: resolvers.json is %d bytes, the manifest says %d", ErrFileSize, len(resolvers), m.Resolvers.Size)
	}
	if sum := SHA256Hex(resolvers); sum != m.Resolvers.SHA256 {
		return fmt.Errorf("%w: resolvers.json is %s, the manifest says %s", ErrFileHash, sum, m.Resolvers.SHA256)
	}
	list, err := DecodeList(resolvers)
	if err != nil {
		return err
	}
	if release != nil {
		release.ResolversJSON, release.List = resolvers, list
	}
	return nil
}
