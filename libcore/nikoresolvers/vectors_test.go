package nikoresolvers

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"golang.org/x/crypto/blake2b"

	"libcore/minisign"
)

// The tests sign their own vectors. The keys are derived here, from a fixed text, by a hash: no secret key is in the
// repository, nor a signature that a key of a build checks. Epoch 0 is the vectors' (spec §3.3), which a build refuses.
// Epoch 1 here is another throwaway key, to test the order of
// epochs: it is not the key of the real epoch 1, which is the embedded file's alone.
//
// The production default of lowestEpoch (1) is what the package has when a test does not ask otherwise: a test that
// reads an epoch-0 vector calls epoch0, which lowers it for that test alone.
func epoch0(t *testing.T) {
	t.Helper()
	previous := lowestEpoch
	lowestEpoch = 0
	t.Cleanup(func() { lowestEpoch = previous })
}

type testKey struct {
	priv ed25519.PrivateKey
	id   [8]byte
	pub  minisign.PublicKey
}

func deriveKey(name string) testKey {
	seed := sha256.Sum256([]byte("niko-resolvers test vectors: " + name))
	priv := ed25519.NewKeyFromSeed(seed[:])
	k := testKey{priv: priv}
	copy(k.id[:], seed[24:])
	raw := append(append([]byte("Ed"), k.id[:]...), priv.Public().(ed25519.PublicKey)...)
	pub, err := minisign.ParsePublicKey(base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		panic(err)
	}
	k.pub = pub
	return k
}

var (
	key0      = deriveKey("epoch 0")
	key1      = deriveKey("epoch 1")
	otherKey  = deriveKey("another key")
	testKeys  = Keys{0: {{Minisign: key0.pub}}, 1: {{Minisign: key1.pub}}}
	onlyEpoch = Keys{0: {{Minisign: key0.pub}}}
)

// signature is a minisign signature file as minisign writes it: the algorithm "ED" (over the BLAKE2b-512 of data) or
// "Ed" (over data), and the trusted comment.
func (k testKey) signature(algorithm string, data []byte, comment string) []byte {
	message := data
	if algorithm == "ED" {
		sum := blake2b.Sum512(data)
		message = sum[:]
	}
	sig := ed25519.Sign(k.priv, message)
	global := ed25519.Sign(k.priv, append(append([]byte(nil), sig...), comment...))
	raw := append(append([]byte(algorithm), k.id[:]...), sig...)
	return []byte("untrusted comment: signature from minisign secret key\n" +
		base64.StdEncoding.EncodeToString(raw) + "\n" +
		"trusted comment: " + comment + "\n" +
		base64.StdEncoding.EncodeToString(global) + "\n")
}

// sign is the signature a release's signer makes of a manifest: prehashed, the trusted comment the tag's name.
func (k testKey) sign(manifest []byte, tag string) []byte {
	return k.signature("ED", manifest, TrustedCommentPrefix+tag)
}

// canonical is v as the builder writes JSON: keys sorted, no white space, no final newline.
func canonical(v any) []byte {
	out, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return out
}

type files struct {
	tag                            string
	manifest, signature, resolvers []byte
	manifestSHA256                 string
}

// release is the three files of the release r<epoch>.<version> signed by k, of the list in resolvers.
func release(k testKey, epoch, version uint64, resolvers []byte) files {
	tag := TagName(epoch, version)
	manifest := canonical(map[string]any{
		"built": 1764892800, "epoch": epoch, "version": version, "v": 1,
		"files": []any{map[string]any{"name": "resolvers.json", "sha256": SHA256Hex(resolvers), "size": len(resolvers)}},
	})
	return files{tag: tag, manifest: manifest, signature: k.sign(manifest, tag), resolvers: resolvers,
		manifestSHA256: SHA256Hex(manifest)}
}

// withManifest is a release whose manifest is the given text, signed as the tag says.
func withManifest(k testKey, tag, manifest string, resolvers []byte) files {
	return files{tag: tag, manifest: []byte(manifest), signature: k.sign([]byte(manifest), tag), resolvers: resolvers}
}

// manifestText is a manifest with each key replaceable: the pairs of overrides are key, JSON text of its value (the
// key "" is text added as it is).
func manifestText(resolvers []byte, overrides ...string) string {
	parts := map[string]string{
		"built": "1764892800", "epoch": "0", "version": "1", "v": "1",
		"files": fmt.Sprintf(`[{"name":"resolvers.json","sha256":%q,"size":%d}]`, SHA256Hex(resolvers), len(resolvers)),
	}
	extra := ""
	for i := 0; i+1 < len(overrides); i += 2 {
		if overrides[i] == "" {
			extra += "," + overrides[i+1]
			continue
		}
		if overrides[i+1] == "-" {
			delete(parts, overrides[i])
			continue
		}
		parts[overrides[i]] = overrides[i+1]
	}
	keys := make([]string, 0, len(parts))
	for key := range parts {
		keys = append(keys, key)
	}
	// sorted, as the builder writes them
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("{")
	for i, key := range keys {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, "%q:%s", key, parts[key])
	}
	b.WriteString(extra + "}")
	return b.String()
}

// sampleList is a resolvers.json with the entries of the spec's examples: yandex and nsdi in ru, a family filter and
// a rewriting one, kz with nothing of its own (its "also"), the global list.
func sampleList() map[string]any {
	vantage := func(country, kind string) map[string]any {
		return map[string]any{"country": country, "kind": kind}
	}
	entry := func(country, id, filtering string, endpoints []any, measurements []any) map[string]any {
		return map[string]any{"asn": []any{13238}, "country": country, "id": id, "operator": strings.ToUpper(id),
			"filtering": filtering, "endpoints": endpoints, "measurements": measurements}
	}
	udp := func(port int, v4 []string, v6 []string) map[string]any {
		return map[string]any{"transport": "udp", "port": port, "v4": v4, "v6": v6}
	}
	return map[string]any{
		"v":    1,
		"also": map[string]any{"kz": []any{"global/quad9", "ru/yandex-basic"}},
		"resolvers": []any{
			entry("ru", "family-dns", "family", []any{udp(53, []string{"192.0.2.1"}, []string{})},
				[]any{map[string]any{"date": "2026-12-05", "vantage": vantage("ru", "mobile"), "dnstt": true}}),
			entry("ru", "msk-ix", "none", []any{udp(53, []string{"198.51.100.2"}, []string{})},
				[]any{map[string]any{"date": "2026-12-05", "vantage": vantage("ru", "hosting"), "dnstt": true, "rate_qps": 5, "throttled": true}}),
			entry("ru", "nsdi", "blocklist-state", []any{udp(53, []string{"198.51.100.3"}, []string{})},
				[]any{map[string]any{"date": "2026-12-05", "vantage": vantage("ru", "hosting"), "dnstt": true, "rate_qps": 50, "throttled": false}}),
			entry("ru", "rewriter", "rewrites", []any{udp(53, []string{"192.0.2.9"}, []string{})}, []any{}),
			entry("ru", "yandex-basic", "none", []any{udp(53, []string{"77.88.8.1", "77.88.8.8"}, []string{"2a02:6b8::feed:ff"})},
				[]any{map[string]any{"date": "2026-12-05", "vantage": vantage("ru", "hosting"), "dnstt": true, "rate_qps": 20, "throttled": false}}),
			entry("global", "quad9", "malware", []any{udp(53, []string{"9.9.9.9"}, []string{"2620:fe::fe"})},
				[]any{map[string]any{"date": "2026-12-05", "vantage": vantage("ru", "hosting"), "dnstt": true, "edns": 1232}}),
		},
	}
}
