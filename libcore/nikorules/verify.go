package nikorules

// The checks of FORMAT.md §9 steps 1–5, as pure functions. Stubs until the formats and the signatures are written.

// PeekTimestamp reads a timestamp.json without trust, to learn which manifest it names (FORMAT.md §9 step 1): that
// manifest's version and SHA-256. Nothing it answers is verified; VerifyTimestamp is what verifies. raw over
// MaxTimestampSize is refused.
func PeekTimestamp(raw []byte) (version uint64, sha256 string, err error) {
	return 0, "", ErrNotImplemented
}

// VerifyManifest is the manifest of raw, the bytes of a manifest.json as fetched, when one of sigs (the texts of its
// manifest.json.<key ID>.minisig files) holds under a lists key of t in the prehashed form with the trusted comment
// "niko-routes manifest m<epoch>.<version>", its epoch is t's, and its version is at most 2^53 and not below acc's
// (FORMAT.md §9 step 2). The accepted version with another SHA-256 is ErrOtherManifest, said only of a manifest a
// lists key signed. It does not move acc: installing is the store's.
func VerifyManifest(t Trust, raw []byte, sigs []string, acc Accepted) (*Manifest, error) {
	return nil, ErrNotImplemented
}

// VerifyTimestamp is the timestamp of raw, the bytes of a timestamp.json as fetched, when sig (the text of its
// .minisig) holds under one of m's freshness keys in the prehashed form with the trusted comment "niko-routes
// timestamp m<epoch>.<version> <signed>", it names m's epoch, SHA-256 and version, and expires is signed +
// FreshnessSpan exactly (FORMAT.md §9 steps 3 and 4, §5). Whether the signature is fresh is not decided here (step 7).
func VerifyTimestamp(m *Manifest, raw []byte, sig string) (*Timestamp, error) {
	return nil, ErrNotImplemented
}

// CheckFile holds the file at path against want, a file of a verified manifest: its size first, then its SHA-256,
// reading no further than want's size, "before anything parses it" (FORMAT.md §9 step 5). A rule-set of a format
// above MaxSRSVersion is ErrSRSVersion.
func CheckFile(path string, want File) error {
	return ErrNotImplemented
}

// ParseEntries reads a <tag>.entries.json (FORMAT.md §6, "Records") whose size and SHA-256 were checked.
func ParseEntries(raw []byte) ([]Entry, error) {
	return nil, ErrNotImplemented
}
