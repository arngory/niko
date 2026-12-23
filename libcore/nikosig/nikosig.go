// Package nikosig checks the second, post-quantum signature of Niko's signed files (hybrid-sig-v1, agreed between the
// client and the server): an ML-DSA-65 signature in a file X.mldsa65 next to the minisign signature X.minisig, over
// the same BLAKE2b-512 of X and the same trusted comment. X.minisig does not change, and a reader that does not know
// X.mldsa65 does not read it.
//
// The file X.mldsa65 is UTF-8 text of exactly four lines, each ending in a line feed, in this order, nothing after:
//
//	niko-sig-v1 mldsa65
//	key: <16 lower-case hex digits: the first 8 bytes of the SHA-256 of the ML-DSA-65 public key>
//	trusted comment: <the trusted comment, byte for byte as in X.minisig>
//	signature: <standard base64, with padding, of the 3309-byte ML-DSA-65 signature>
//
// The signature is ML-DSA-65 (FIPS 204) in its pure mode, with the context string "niko-sig-v1", over
//
//	"niko-sig-v1" || 0x00 || BLAKE2b-512(X) (64 bytes) || len(tc) as a big-endian uint16 || tc
//
// where tc is the trusted comment without "trusted comment: " and without its line feed, at most 1024 bytes.
//
// The verifier refuses a file over 8 KiB; an extra, missing or reordered line, or a carriage return anywhere; a key ID
// that is not 16 lower-case hex digits or is not among the pinned keys; base64 that is not canonical or a signature
// of another length; a trusted comment over 1024 bytes or one that differs in any byte from the minisign signature's;
// and a minisign signature of the legacy, not prehashed, form ("Ed"). A file that is present must verify: there is no
// fallback to the minisign signature alone. Whether the file must be present is the caller's (Verifier.Required).
//
// A reader that pins no ML-DSA-65 key for a signer does not read X.mldsa65 at all and verifies as before, on the
// minisign signature alone; required with no key pinned is a mistake of the caller's, refused (ErrNoKeys).
package nikosig

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"golang.org/x/crypto/blake2b"

	"libcore/minisign"
)

const (
	// Context is the ML-DSA-65 context string, and the domain the signed message starts with.
	Context = "niko-sig-v1"
	// Extension is what the signature file's name adds to the signed file's: X.mldsa65, or X.<key ID>.mldsa65.
	Extension = ".mldsa65"
	// MaxFileSize is the largest signature file taken, in bytes: a caller reads at most one byte more.
	MaxFileSize = 8 << 10
	// MaxTrustedComment is the longest trusted comment taken, in bytes.
	MaxTrustedComment = 1024

	header          = Context + " mldsa65"
	keyPrefix       = "key: "
	trustedPrefix   = "trusted comment: "
	signaturePrefix = "signature: "
	keyIDSize       = 8
)

var (
	ErrNotPublicKey   = errors.New("nikosig: not an ML-DSA-65 public key")
	ErrTooLarge       = errors.New("nikosig: the signature file is too large")
	ErrFormat         = errors.New("nikosig: not a niko-sig-v1 signature file")
	ErrUnknownKey     = errors.New("nikosig: signed with a key that is not pinned")
	ErrTrustedComment = errors.New("nikosig: the trusted comment is not the minisign signature's")
	ErrSignature      = errors.New("nikosig: the ML-DSA-65 signature does not hold")
	ErrRequired       = errors.New("nikosig: the ML-DSA-65 signature is required and there is none")
	ErrNoKeys         = errors.New("nikosig: the ML-DSA-65 signature is required and no key is pinned")
)

// PublicKey is a pinned ML-DSA-65 public key and its key ID.
type PublicKey struct {
	key *mldsa65.PublicKey
	id  string
}

// ParsePublicKey takes the standard base64 of a packed ML-DSA-65 public key (1952 bytes).
func ParsePublicKey(text string) (PublicKey, error) {
	raw, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(text))
	if err != nil || len(raw) != mldsa65.PublicKeySize {
		return PublicKey{}, ErrNotPublicKey
	}
	key := new(mldsa65.PublicKey)
	if key.UnmarshalBinary(raw) != nil {
		return PublicKey{}, ErrNotPublicKey
	}
	sum := sha256.Sum256(raw)
	return PublicKey{key: key, id: hex.EncodeToString(sum[:keyIDSize])}, nil
}

// KeyID is the key's ID as the signature file's line "key:" names it: the first 8 bytes of the SHA-256 of the packed
// key, in 16 lower-case hex digits. It is the ML-DSA-65 key's own, not the ID of the minisign key it is paired with.
func (k PublicKey) KeyID() string { return k.id }

// FileName is the name of the signature file of base made with the key: base.<key ID>.mldsa65. The name without the
// key ID is base + Extension.
func (k PublicKey) FileName(base string) string { return base + "." + k.id + Extension }

// PinnedKey is the ML-DSA-65 key a build pins for a signer: the file name of fsys (the base64 of the packed key on one
// line), held to id, the key ID the code names. Neither, an empty id and no file, is a signer with no key yet: nil, and
// its signature files are not read. One without the other, or a file of another key, is an error: a list of keys never
// gets shorter in silence, which would leave the minisign signature alone to hold.
func PinnedKey(fsys fs.FS, name, id string) ([]PublicKey, error) {
	text, err := fs.ReadFile(fsys, name)
	if errors.Is(err, fs.ErrNotExist) {
		if id == "" {
			return nil, nil
		}
		return nil, fmt.Errorf("nikosig: the key %s is pinned and %s is not there", id, name)
	}
	if err != nil {
		return nil, err
	}
	key, err := ParsePublicKey(string(text))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if key.id != id {
		return nil, fmt.Errorf("nikosig: %s is the key %s, the pinned one is %q", name, key.id, id)
	}
	return []PublicKey{key}, nil
}

// FileKeyID is the key ID a signature file names, read strictly. It says nothing of the signature: Verify does.
func FileKeyID(mldsa []byte) (string, error) {
	f, err := parse(mldsa)
	return f.keyID, err
}

// file is a signature file as read: its key ID, trusted comment and signature
type file struct {
	keyID     string
	trusted   string
	signature []byte
}

// parse reads a signature file strictly; it does not check the signature
func parse(b []byte) (file, error) {
	if len(b) > MaxFileSize {
		return file{}, ErrTooLarge
	}
	if bytes.IndexByte(b, '\r') >= 0 {
		return file{}, ErrFormat
	}
	// four lines and what follows the last line feed, which is nothing
	l := strings.Split(string(b), "\n")
	if len(l) != 5 || l[4] != "" || l[0] != header ||
		!strings.HasPrefix(l[1], keyPrefix) || !strings.HasPrefix(l[2], trustedPrefix) ||
		!strings.HasPrefix(l[3], signaturePrefix) {
		return file{}, ErrFormat
	}
	f := file{keyID: l[1][len(keyPrefix):], trusted: l[2][len(trustedPrefix):]}
	if !isKeyID(f.keyID) || len(f.trusted) > MaxTrustedComment {
		return file{}, ErrFormat
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(l[3][len(signaturePrefix):])
	if err != nil || len(sig) != mldsa65.SignatureSize {
		return file{}, ErrFormat
	}
	f.signature = sig
	return f, nil
}

// isKeyID is whether s is 16 lower-case hex digits
func isKeyID(s string) bool {
	if len(s) != 2*keyIDSize {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// message is what the ML-DSA-65 signature is over
func message(sum [blake2b.Size]byte, trusted string) []byte {
	m := make([]byte, 0, len(Context)+1+blake2b.Size+2+len(trusted))
	m = append(m, Context...)
	m = append(m, 0)
	m = append(m, sum[:]...)
	m = binary.BigEndian.AppendUint16(m, uint16(len(trusted)))
	return append(m, trusted...)
}

// Verifier is what a reader pins for one signer: its minisign key, its ML-DSA-65 keys, and whether the ML-DSA-65
// signature must be there.
type Verifier struct {
	Minisign minisign.PublicKey
	// MLDSA: none pinned, the signature file is not read, whether it is there or not, and the minisign signature
	// alone holds (unless Required, refused with ErrNoKeys).
	MLDSA []PublicKey
	// Required: a missing signature file is refused (ErrRequired). Unset, a missing file leaves the minisign
	// signature alone to hold; a file that is there must hold either way, when a key is pinned.
	Required bool
}

// Verify is the trusted comment of a file signed so, or an error when a signature does not hold. sum is the file's
// BLAKE2b-512 (blake2b.Sum512, or blake2b.New512 over a stream: the file is read once for both signatures), minisig
// the text of X.minisig, and mldsa the bytes of X.mldsa65 or nil when there is none; an empty file that is there is
// not nil, and is refused.
//
// The minisign signature is read by minisign.VerifyPrehashedSum: strictly, the prehashed form alone, its errors
// returned as they are (minisign.ErrLegacy for the legacy form). The errors never hold the files' contents.
func (v Verifier) Verify(sum [blake2b.Size]byte, minisig string, mldsa []byte) (string, error) {
	if len(v.MLDSA) == 0 {
		if v.Required {
			return "", ErrNoKeys
		}
		// no key pinned for the signer: X.mldsa65 is not read, as before step 1
		return minisign.VerifyPrehashedSum(v.Minisign, minisig, sum)
	}
	if mldsa == nil {
		if v.Required {
			return "", ErrRequired
		}
		return minisign.VerifyPrehashedSum(v.Minisign, minisig, sum)
	}
	f, err := parse(mldsa)
	if err != nil {
		return "", err
	}
	var key *mldsa65.PublicKey
	for _, k := range v.MLDSA {
		if k.key != nil && k.id == f.keyID {
			key = k.key
			break
		}
	}
	if key == nil {
		return "", ErrUnknownKey
	}
	trusted, err := minisign.VerifyPrehashedSum(v.Minisign, minisig, sum)
	if err != nil {
		return "", err
	}
	// the bytes as read from both files, not trimmed nor normalized
	if trusted != f.trusted {
		return "", ErrTrustedComment
	}
	if !mldsa65.Verify(key, message(sum, f.trusted), []byte(Context), f.signature) {
		return "", ErrSignature
	}
	return trusted, nil
}
