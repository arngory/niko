// Package nikorules is the client's side of rules-v1: the signed routing lists a node mirrors from arngory/niko-routes
// and the administrator's rules a subscription carries for them. The client trusts neither the node nor the mirror: it
// verifies the lists itself, under a lists key built into it, and takes from the node only the bytes.
//
// What it follows:
//   - the byte-exact format: arngory/niko-routes docs/FORMAT.md (quoted here as "FORMAT.md §N"); where it and the
//     specification differ, FORMAT.md wins. The package follows the format decisions of the specification's owner of
//     2026-12-05 (strict readers, a signature per key ID, the trusted comments with the tag's name, a timestamp per
//     epoch with an exact term, a node's own sets as text) ahead of FORMAT.md's text;
//   - the specification: raycontrol docs/spec/rules-v1.md ("rules-v1 §N"): §3 the signatures, §3.5 the order of the
//     checks, §5 the subscription's rules field, §6 enforce, §7 what the client checks;
//   - the client's design: docs/research/routing-apps.md §3, §5.
//
// The order of the checks (FORMAT.md §9, rules-v1 §3.5), and who does each:
//
//  1. timestamp.json read without trust, to learn which manifest it names: PeekTimestamp;
//  2. that manifest under a built-in lists key, its trusted comment, its epoch, its version: VerifyManifest;
//  3. timestamp.json under a key of this manifest's freshness_keys, its trusted comment, and
//  4. that it names this manifest's SHA-256 and version: VerifyTimestamp;
//  5. every file used, its size and SHA-256 as the manifest has them, before anything parses it: CheckFile;
//  6. the manifest is installed whatever the clock says: the Store;
//  7. freshness, apart from the manifest, from the timestamp's signatures and the Clock.
//
// The package is a leaf: it imports libcore/minisign, libcore/nikosig and what they need, nothing else of Niko. What
// needs the core (the check that a file is a rule-set the core loads) is given to it as a function (Open's checkSRS).
// Android calls it through the gomobile binding (libcore/rules.go), the desktop daemon directly.
//
// Active turns the whole package on or off together: off, it is inert.
//
// One file, one owner: types.go is the contract (the types, the constants, the error kinds) and is frozen; each other
// file belongs to the part that fills it, and until then holds stubs that answer ErrNotImplemented.
package nikorules
