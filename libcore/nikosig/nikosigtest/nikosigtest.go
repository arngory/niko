// Package nikosigtest signs files for tests as hybrid-sig-v1's signer does, with an ML-DSA-65 key derived from a fixed
// text: no secret key is in the repository, and nothing here verifies under a key of a build. The signed message is
// written out here from the format's description (libcore/nikosig), not taken from the verifier. Only tests import it.
package nikosigtest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
	"golang.org/x/crypto/blake2b"

	"libcore/nikosig"
)

// Key is a throwaway ML-DSA-65 key. Text is its public half as a key file holds it.
type Key struct {
	priv *mldsa65.PrivateKey
	Pub  nikosig.PublicKey
	Text string
}

// Derive is the key of a name: the same each time, and none of any build's.
func Derive(name string) Key {
	seed := sha256.Sum256([]byte("nikosigtest: " + name))
	public, private := mldsa65.NewKeyFromSeed(&seed)
	text := base64.StdEncoding.EncodeToString(public.Bytes())
	pub, err := nikosig.ParsePublicKey(text)
	if err != nil {
		panic(err)
	}
	return Key{priv: private, Pub: pub, Text: text}
}

// Sign is the signature file of data with the trusted comment.
func (k Key) Sign(data []byte, trusted string) []byte {
	sum := blake2b.Sum512(data)
	message := append([]byte("niko-sig-v1\x00"), sum[:]...)
	message = binary.BigEndian.AppendUint16(message, uint16(len(trusted)))
	message = append(message, trusted...)
	signature := make([]byte, mldsa65.SignatureSize)
	if err := mldsa65.SignTo(k.priv, message, []byte("niko-sig-v1"), true, signature); err != nil {
		panic(err)
	}
	return []byte("niko-sig-v1 mldsa65\nkey: " + k.Pub.KeyID() + "\ntrusted comment: " + trusted +
		"\nsignature: " + base64.StdEncoding.EncodeToString(signature) + "\n")
}
