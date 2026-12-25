package libcore

import (
	"encoding/base64"
	"errors"
	"strings"
)

// nikoAttest is the sing-box fork's adapter.NikoAttest over NikoInterface (app-attest-client.md §4.2): the key is
// the app's (Android Keystore), the core asks it to sign. Strings cross gomobile in base64url; a Kotlin exception
// does not cross it, so a failure is an empty answer.
type nikoAttest struct {
	niko NikoInterface
	// watched: the running core's; a test or probe core signs, but tells the app nothing
	watched bool
}

func (a nikoAttest) AttestSign(nodeID string, message []byte, previous bool) (keyID, signature []byte, err error) {
	answer := a.niko.AttestSign(nodeID, base64.RawURLEncoding.EncodeToString(message), previous)
	return attestSignAnswer(answer)
}

func attestSignAnswer(answer string) (keyID, signature []byte, err error) {
	keyText, signatureText, found := strings.Cut(answer, ".")
	if !found {
		return nil, nil, errors.New("attest: the app has no key for the node, or could not sign")
	}
	keyID, err = base64.RawURLEncoding.DecodeString(keyText)
	if err != nil || len(keyID) != 32 {
		return nil, nil, errors.New("attest: the app's key ID is not 32 bytes of base64url")
	}
	signature, err = base64.RawURLEncoding.DecodeString(signatureText)
	if err != nil || len(signature) == 0 {
		return nil, nil, errors.New("attest: the app's signature is not base64url")
	}
	return keyID, signature, nil
}

func (a nikoAttest) AttestRefused(outbound, refused string, udp bool) {
	if a.watched {
		a.niko.AttestRefused(outbound, refused, udp)
	}
}

func (a nikoAttest) AttestRegister(nodeID string) {
	if a.watched {
		a.niko.AttestRegister(nodeID)
	}
}
