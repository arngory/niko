// Package resolverstest signs releases of the resolver lists for tests, with a key derived from a fixed text: no secret
// key is in the repository, and nothing here verifies under a key of a build. Its table has the key at epoch 1, as the
// caller's table of a Manager (the table is the caller's; BuildKeys' is the real key's alone, and epoch 0, the vectors'
// epoch, is libcore/nikoresolvers' own to test). Only tests import it.
package resolverstest

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"testing/fstest"

	"golang.org/x/crypto/blake2b"

	"libcore/gittags/gittagstest"
	"libcore/minisign"
	"libcore/nikoresolvers"
	"libcore/nikosig"
	"libcore/nikosig/nikosigtest"
)

// Key is the signing key of the tests' epoch 1; Keys the table that holds its public half. MLKey is the ML-DSA-65 key
// paired with it, and HybridKeys the table that pins both.
var (
	Key        = Derive("epoch 1")
	Keys       = nikoresolvers.Keys{1: {{Minisign: Key.Pub}}}
	MLKey      = nikosigtest.Derive("resolverlists epoch 1")
	HybridKeys = nikoresolvers.Keys{1: {{Minisign: Key.Pub, MLDSA: []nikosig.PublicKey{MLKey.Pub}}}}
)

// SigningKey is a throwaway minisign key.
type SigningKey struct {
	priv ed25519.PrivateKey
	id   [8]byte
	Pub  minisign.PublicKey
}

// Derive is the key of a name: the same each time, and none of any build's.
func Derive(name string) SigningKey {
	seed := sha256.Sum256([]byte("niko-resolvers test vectors: resolverlists " + name))
	priv := ed25519.NewKeyFromSeed(seed[:])
	k := SigningKey{priv: priv}
	copy(k.id[:], seed[24:])
	raw := append(append([]byte("Ed"), k.id[:]...), priv.Public().(ed25519.PublicKey)...)
	pub, err := minisign.ParsePublicKey(base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		panic(err)
	}
	k.Pub = pub
	return k
}

// Sign is the signature file of a manifest as a release's signer makes it: prehashed, the trusted comment the tag's.
func (k SigningKey) Sign(manifest []byte, tag string) []byte {
	sum := blake2b.Sum512(manifest)
	sig := ed25519.Sign(k.priv, sum[:])
	comment := nikoresolvers.TrustedCommentPrefix + tag
	global := ed25519.Sign(k.priv, append(append([]byte(nil), sig...), comment...))
	raw := append(append([]byte("ED"), k.id[:]...), sig...)
	return []byte("untrusted comment: signature from minisign secret key\n" +
		base64.StdEncoding.EncodeToString(raw) + "\n" +
		"trusted comment: " + comment + "\n" +
		base64.StdEncoding.EncodeToString(global) + "\n")
}

// Files are the files of a release and its tag; MLDSA is nil for a release with the minisign signature alone.
type Files struct {
	Tag                            string
	Manifest, Signature, Resolvers []byte
	MLDSA                          []byte
}

// Hybrid is the release with MLKey's signature beside the minisign one.
func (f Files) Hybrid() Files {
	f.MLDSA = MLKey.Sign(f.Manifest, nikoresolvers.TrustedCommentPrefix+f.Tag)
	return f
}

// Release is r1.<version> signed by Key, of the list.
func Release(version uint64, list []byte) Files {
	tag := nikoresolvers.TagName(1, version)
	manifest, _ := json.Marshal(map[string]any{
		"built": 1764892800, "epoch": 1, "version": version, "v": 1,
		"files": []any{map[string]any{"name": "resolvers.json", "sha256": nikoresolvers.SHA256Hex(list), "size": len(list)}},
	})
	return Files{Tag: tag, Manifest: manifest, Signature: Key.Sign(manifest, tag), Resolvers: list}
}

// Snapshot is the files as the build's snapshot directory holds them.
func (f Files) Snapshot() fs.FS {
	files := fstest.MapFS{
		"tag":           {Data: []byte(f.Tag)},
		"manifest.json": {Data: f.Manifest},
		"manifest.json." + nikoresolvers.KeyID(Key.Pub) + ".minisig": {Data: f.Signature},
		"resolvers.json": {Data: f.Resolvers},
	}
	if f.MLDSA != nil {
		files[nikoresolvers.MLDSASignatureName(MLKey.Pub)] = &fstest.MapFile{Data: f.MLDSA}
	}
	return files
}

// Publish puts the release on the fake GitHub, at a commit of its own.
func (f Files) Publish(s *gittagstest.Server) {
	epoch, version, _ := nikoresolvers.ParseTag(f.Tag)
	commit := gittagstest.Commit(int(epoch)*1000 + int(version))
	s.AddTag(f.Tag, commit, false)
	s.Put(commit, "manifest.json", f.Manifest)
	s.Put(commit, nikoresolvers.SignatureName(Key.Pub), f.Signature)
	s.Put(commit, "resolvers.json", f.Resolvers)
	if f.MLDSA != nil {
		s.Put(commit, nikoresolvers.MLDSASignatureName(MLKey.Pub), f.MLDSA)
	}
}

// ManifestSHA256 is the hash a pin holds for the release.
func (f Files) ManifestSHA256() string { return nikoresolvers.SHA256Hex(f.Manifest) }
