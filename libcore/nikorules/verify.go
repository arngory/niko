package nikorules

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"golang.org/x/crypto/blake2b"

	"libcore/minisign"
	"libcore/nikosig"
)

// The checks of FORMAT.md §9 steps 1–5, as pure functions: nothing here keeps state, reads a clock or fetches. A
// signature is checked over the bytes as fetched before anything parses them; what is parsed without trust
// (PeekTimestamp) answers nothing a caller may act on beyond "fetch this manifest".

// PeekTimestamp reads a timestamp.json without trust, to learn which manifest it names (FORMAT.md §9 step 1): that
// manifest's version and SHA-256. Nothing it answers is verified; VerifyTimestamp is what verifies. raw over
// MaxTimestampSize is refused.
func PeekTimestamp(raw []byte) (version uint64, sha256 string, err error) {
	if len(raw) > MaxTimestampSize {
		return 0, "", fmt.Errorf("%w: a timestamp of %d bytes, the limit is %d", ErrTooLarge, len(raw), MaxTimestampSize)
	}
	ts, err := decodeTimestamp(raw)
	if err != nil {
		return 0, "", err
	}
	return ts.Version, ts.SHA256, nil
}

// how much a refused signature tells: the one that tells most is what the caller reads
func telling(err error) int {
	switch {
	case errors.Is(err, minisign.ErrTrustedComment):
		return 4 // the key's signature of the file holds, its signature of the comment does not
	case errors.Is(err, minisign.ErrSignature), errors.Is(err, minisign.ErrLegacy), errors.Is(err, minisign.ErrAlgorithm):
		return 3 // signed with one of the keys, and it does not hold
	case errors.Is(err, minisign.ErrOtherKey):
		return 1
	}
	for _, kind := range []error{nikosig.ErrSignature, nikosig.ErrTrustedComment, nikosig.ErrUnknownKey, nikosig.ErrFormat,
		nikosig.ErrTooLarge, nikosig.ErrRequired} {
		if errors.Is(err, kind) {
			return 3 // the file of one of the keys' pairs, and it does not hold
		}
	}
	return 2 // not a signature file, too long
}

// signedComments is the trusted comments of the signatures of sigs that hold over data under one of signers, in the
// prehashed form, the signer's ML-DSA-65 file in mldsa holding too when it is there and the signer has a key for it: a
// signature of a trusted key says what its comment says, so the caller holds each against the comment it expects.
// With none, an error that is ErrSignature, or ErrTrustedComment when a key's signature of the file held and its
// signature of the comment did not.
func signedComments(signers []nikosig.Verifier, sigs []string, mldsa MLDSAFiles, data []byte) ([]string, error) {
	sum := blake2b.Sum512(data)
	var comments []string
	var refused error
	for _, sig := range sigs {
		if len(sig) > MaxSignatureSize {
			err := fmt.Errorf("%w: a signature of %d bytes, the limit is %d", ErrTooLarge, len(sig), MaxSignatureSize)
			if refused == nil || telling(err) > telling(refused) {
				refused = err
			}
			continue
		}
		for _, signer := range signers {
			file, _ := mldsa.of(signer)
			comment, err := signer.Verify(sum, sig, file)
			if err == nil {
				comments = append(comments, comment)
				break
			}
			if refused == nil || telling(err) > telling(refused) {
				refused = err
			}
		}
	}
	if len(comments) > 0 {
		return comments, nil
	}
	switch {
	case refused == nil:
		return nil, fmt.Errorf("%w: no signature, or no key to hold it against", ErrSignature)
	case errors.Is(refused, minisign.ErrTrustedComment):
		return nil, fmt.Errorf("%w: %w", ErrTrustedComment, refused)
	}
	return nil, fmt.Errorf("%w: %w", ErrSignature, refused)
}

// lowestEpoch is the lowest epoch a reader's trust may have: "Epoch 0 belongs to the test vectors. Production builds
// of the readers use an epoch ≥ 1 (now 1) and refuse every other … A vector therefore cannot verify in a release
// build, even if its throwaway key leaked into one" (FORMAT.md §8). The checks refuse a trust below it whatever its
// keys, so no caller can make a build take the vectors' epoch. Nothing a build compiles changes it: the package's own
// tests lower it, in a _test.go file, to run the server's vectors.
var lowestEpoch uint64 = 1

// VerifyManifest is the manifest of raw, the bytes of a manifest.json as fetched, when one of sigs (the texts of its
// signature files, see ManifestSignatureNames; whichever key's each is) holds under a lists key of t in the prehashed
// form, and that key's ML-DSA-65 file in mldsa with it when it is there (hybrid-sig-v1 step 1), with the trusted
// comment "niko-routes manifest m<epoch>.<version>", its epoch is t's, and its version is at most 2^53 and not below
// acc's (FORMAT.md §9 step 2). The accepted version with another SHA-256 is ErrOtherManifest,
// said only of a manifest a lists key signed for this epoch: bytes nobody trusted signed are a bad signature, not an
// event a node could raise at will. A trust of an epoch below 1 is ErrEpoch before anything is read. It does not move
// acc: installing is the store's.
func VerifyManifest(t Trust, raw []byte, sigs []string, mldsa MLDSAFiles, acc Accepted) (*Manifest, error) {
	if t.Epoch < lowestEpoch {
		return nil, fmt.Errorf("%w: a trust of epoch %d; a build's is at least %d", ErrEpoch, t.Epoch, lowestEpoch)
	}
	if len(raw) > MaxManifestSize {
		return nil, fmt.Errorf("%w: a manifest of %d bytes, the limit is %d", ErrTooLarge, len(raw), MaxManifestSize)
	}
	// the signature first: bytes nobody trusted signed do not reach the parser
	comments, err := signedComments(t.signers(), sigs, mldsa, raw)
	if err != nil {
		return nil, fmt.Errorf("the manifest: %w", err)
	}
	m, err := decodeManifest(raw)
	if err != nil {
		return nil, err
	}
	// "the trusted comment is exactly the one below", of the file's own epoch and version: a signature of one
	// version does not pass for another's, nor one epoch's for another's
	if want := trustedComment(m); !slices.Contains(comments, want) {
		return nil, fmt.Errorf("%w: the manifest is signed as %q, want %q", ErrTrustedComment, comments, want)
	}
	if m.Epoch != t.Epoch {
		return nil, fmt.Errorf("%w: the manifest's is %d, this reader's is %d", ErrEpoch, m.Epoch, t.Epoch)
	}
	if m.Version < acc.Version {
		return nil, fmt.Errorf("%w: the manifest's is %d, accepted is %d", ErrRollback, m.Version, acc.Version)
	}
	if m.Version == acc.Version && acc.SHA256 != "" && m.SHA256 != acc.SHA256 {
		return nil, fmt.Errorf("%w: version %d is %s here, accepted as %s", ErrOtherManifest, m.Version, m.SHA256, acc.SHA256)
	}
	return m, nil
}

// trustedComment is the trusted comment a manifest's signatures carry: its own epoch and version.
func trustedComment(m *Manifest) string {
	return fmt.Sprintf("niko-routes manifest m%d.%d", m.Epoch, m.Version)
}

// VerifyTimestamp is the timestamp of raw, the bytes of a timestamp.json as fetched, when sig (the text of its
// .minisig) holds under one of m's freshness keys in the prehashed form with the trusted comment "niko-routes
// timestamp m<epoch>.<version> <signed>", it names m's epoch, SHA-256 and version, and expires is signed +
// FreshnessSpan exactly (FORMAT.md §9 steps 3 and 4, §5). Whether the signature is fresh is not decided here (step 7).
func VerifyTimestamp(m *Manifest, raw []byte, sig string) (*Timestamp, error) {
	if m == nil {
		return nil, fmt.Errorf("%w: no manifest to take the freshness keys from", ErrSignature)
	}
	if m.Epoch < lowestEpoch {
		return nil, fmt.Errorf("%w: a manifest of epoch %d; a build's is at least %d", ErrEpoch, m.Epoch, lowestEpoch)
	}
	if len(raw) > MaxTimestampSize {
		return nil, fmt.Errorf("%w: a timestamp of %d bytes, the limit is %d", ErrTooLarge, len(raw), MaxTimestampSize)
	}
	// the freshness keys come from the manifest, which names minisign keys alone: timestamp.json.mldsa65 is not read
	signers := make([]nikosig.Verifier, 0, len(m.FreshnessKeys))
	for _, key := range m.FreshnessKeys {
		signers = append(signers, nikosig.Verifier{Minisign: key})
	}
	comments, err := signedComments(signers, []string{sig}, nil, raw)
	if err != nil {
		return nil, fmt.Errorf("the timestamp: %w", err)
	}
	ts, err := decodeTimestamp(raw)
	if err != nil {
		return nil, err
	}
	if want := fmt.Sprintf("niko-routes timestamp m%d.%d %d", ts.Epoch, ts.Version, ts.Signed); !slices.Contains(comments, want) {
		return nil, fmt.Errorf("%w: the timestamp is signed as %q, want %q", ErrTrustedComment, comments, want)
	}
	if ts.Epoch != m.Epoch {
		return nil, fmt.Errorf("%w: the timestamp's is %d, the manifest's is %d", ErrEpoch, ts.Epoch, m.Epoch)
	}
	if ts.SHA256 != m.SHA256 || ts.Version != m.Version {
		return nil, fmt.Errorf("%w: it names version %d (%s), the manifest is version %d (%s)", ErrTimestampManifest,
			ts.Version, ts.SHA256, m.Version, m.SHA256)
	}
	return ts, nil
}

// CheckFile holds the file at path against want, a file of a verified manifest: its size first, then its SHA-256,
// reading no further than want's size, "before anything parses it" (FORMAT.md §9 step 5). A file the manifest gives
// more than MaxFileSize is ErrTooLarge and a rule-set of a format above MaxSRSVersion is ErrSRSVersion, both before
// the file is opened.
func CheckFile(path string, want File) error {
	if want.Size < 0 || want.Size > MaxFileSize {
		return fmt.Errorf("%w: %s of %d bytes, the limit is %d", ErrTooLarge, want.Name, want.Size, MaxFileSize)
	}
	if want.Form == FormSRS && want.SRSVersion > MaxSRSVersion {
		return fmt.Errorf("%w: %s is of the format %d, the core reads up to %d", ErrSRSVersion, want.Name, want.SRSVersion, MaxSRSVersion)
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is not a regular file", ErrFileSize, path)
	}
	if info.Size() != want.Size {
		return fmt.Errorf("%w: %s is %d bytes, the manifest says %d", ErrFileSize, want.Name, info.Size(), want.Size)
	}
	// one byte past the size: a file that grew since it was measured is another file
	hash := sha256.New()
	read, err := io.Copy(hash, io.LimitReader(file, want.Size+1))
	if err != nil {
		return err
	}
	if read != want.Size {
		return fmt.Errorf("%w: %s changed while it was read (%d bytes), the manifest says %d", ErrFileSize, want.Name, read, want.Size)
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != want.SHA256 {
		return fmt.Errorf("%w: %s is %s, the manifest says %s", ErrFileHash, want.Name, got, want.SHA256)
	}
	return nil
}
