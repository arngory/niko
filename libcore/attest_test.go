package libcore

import (
	"bytes"
	"encoding/base64"
	"testing"
)

func TestNekoAttestSignAnswer(t *testing.T) {
	enc := base64.RawURLEncoding
	key, signature := bytes.Repeat([]byte{7}, 32), []byte{0x30, 0x06, 2, 1, 1, 2, 1, 1}
	gotKey, gotSignature, err := attestSignAnswer(enc.EncodeToString(key) + "." + enc.EncodeToString(signature))
	if err != nil || !bytes.Equal(gotKey, key) || !bytes.Equal(gotSignature, signature) {
		t.Fatalf("%x %x %v", gotKey, gotSignature, err)
	}
	for _, bad := range []string{"", ".", enc.EncodeToString(key), enc.EncodeToString(key[:31]) + "." + enc.EncodeToString(signature),
		enc.EncodeToString(key) + ".", enc.EncodeToString(key) + ".!!", "!!." + enc.EncodeToString(signature)} {
		if _, _, err = attestSignAnswer(bad); err == nil {
			t.Fatalf("taken: %q", bad)
		}
	}
}
