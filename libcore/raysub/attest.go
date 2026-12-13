package raysub

// app-attest-v1 §3 (arngory/raycontrol docs/spec/app-attest-v1.md): the challenge and the registration, on the
// subscription's port with its knock, its pinned TLS and the device's RC1, as /sub/v1. The key itself is the app's
// (Android Keystore); here only what goes over the wire and the challenge the key is made with.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"libcore/rayclient"
)

const (
	attestRegisterLabel = "app-attest-v1 register\x00"
	attestBindingLabel  = "app-attest-v1 binding\x00"
	// §3.4: 10 certificates at most, a body of 64 KiB
	attestMaxChain  = 10
	attestMaxBody   = 64 << 10
	attestMaxAnswer = 16 << 10
)

// ErrAttestUnknown: the registration's answer broke off after it was sent; the node may have taken the key. Not sent
// again with the same challenge: the next registration takes a new one.
var ErrAttestUnknown = errors.New("raycontrol attest: the registration's answer broke off, its outcome is unknown")

// AttestChallenge is the node's challenge (§3.2) as the key takes it: C is SHA-256 of the register label, the
// challenge, the node's ID and binding(3, {sub.pin}) (§3.3), base64url; the node's challenge lives until Expires.
type AttestChallenge struct {
	C       string `json:"c"`
	Expires int64  `json:"expires"`
}

// AttestVerdict is the node's answer to a registration (§3.4): "ok" with the device's level, RKP, until and the
// key's SHA-256 SPKI (base64url), or "refused" with the reason.
type AttestVerdict struct {
	Verdict string `json:"verdict"`
	Reason  string `json:"reason,omitempty"`
	Level   string `json:"level,omitempty"`
	RKP     bool   `json:"rkp,omitempty"`
	Until   int64  `json:"until,omitempty"`
	Key     string `json:"key,omitempty"`
}

// AttestBinding is binding(kind, set) of §4.2: SHA-256 of the label, the kind, the count and the values of 32 bytes,
// sorted and without repeats; 1 to 8 of them.
func AttestBinding(kind byte, set [][]byte) ([]byte, error) {
	values := make([][]byte, 0, len(set))
	for _, value := range set {
		if len(value) != sha256.Size {
			return nil, errors.New("attest: a value of the binding is not 32 bytes")
		}
		values = append(values, value)
	}
	slices.SortFunc(values, bytes.Compare)
	values = slices.CompactFunc(values, bytes.Equal)
	if len(values) == 0 || len(values) > 8 {
		return nil, errors.New("attest: " + strconv.Itoa(len(values)) + " values for the binding, 1 to 8 are taken")
	}
	hash := sha256.New()
	hash.Write([]byte(attestBindingLabel))
	hash.Write([]byte{kind, byte(len(values))})
	for _, value := range values {
		hash.Write(value)
	}
	return hash.Sum(nil), nil
}

// AttestKeyChallenge is c of §3.3, what the new key is made with: SHA-256("app-attest-v1 register" ‖ 0 ‖ challenge ‖
// node_id ‖ binding(3, {sub.pin})). The pin is the one this request checked the TLS by, so the registration does not
// pass through another node.
func AttestKeyChallenge(challenge []byte, nodeID string, pin string) ([]byte, error) {
	id, err := hex.DecodeString(nodeID)
	if err != nil || len(id) != 16 {
		return nil, errors.New("attest: the node's ID is not 32 hex digits")
	}
	if len(challenge) != 32 {
		return nil, errors.New("attest: the challenge is not 32 bytes")
	}
	pinRaw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(pin, "="))
	if err != nil || len(pinRaw) != sha256.Size {
		return nil, errors.New("attest: the subscription's pin is not a SHA-256")
	}
	binding, err := AttestBinding(3, [][]byte{pinRaw})
	if err != nil {
		return nil, err
	}
	hash := sha256.New()
	hash.Write([]byte(attestRegisterLabel))
	hash.Write(challenge)
	hash.Write(id)
	hash.Write(binding)
	return hash.Sum(nil), nil
}

// Attest asks the node for a challenge (§3.2) and gives it as the key's challenge c. ErrNotFound: mode off, or the
// device unknown; *BusyError: more than 24 a day.
func Attest(ctx context.Context, r Request) (*AttestChallenge, error) {
	answer, _, err := onTargets(ctx, r, func(ctx context.Context, at Request) ([]byte, error) {
		answer, _, err := exchange(ctx, at, "raycontrol attest", func(client *http.Client, deviceKey []byte) ([]byte, error) {
			return at.post(ctx, client, deviceKey, "/attest/v1/challenge", nil)
		})
		return answer, err
	})
	if err != nil {
		return nil, err
	}
	var challenge struct {
		V         int    `json:"v"`
		Challenge string `json:"challenge"`
		Expires   int64  `json:"expires"`
	}
	if err = json.Unmarshal(answer, &challenge); err != nil || challenge.V != 1 {
		return nil, errors.New("raycontrol attest: not a challenge")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(challenge.Challenge, "="))
	if err != nil {
		return nil, errors.New("raycontrol attest: the challenge is not base64url")
	}
	c, err := AttestKeyChallenge(raw, r.NodeID, r.Pin)
	if err != nil {
		return nil, err
	}
	return &AttestChallenge{C: base64.RawURLEncoding.EncodeToString(c), Expires: challenge.Expires}, nil
}

// AttestRegister sends the new key's chain (§3.4), leaf first, each certificate DER in base64url.
func AttestRegister(ctx context.Context, r Request, chain []string) (*AttestVerdict, error) {
	if len(chain) == 0 || len(chain) > attestMaxChain {
		return nil, errors.New("raycontrol attest: " + strconv.Itoa(len(chain)) + " certificates in the chain, 1 to 10 are taken")
	}
	body, err := json.Marshal(struct {
		V     int      `json:"v"`
		Chain []string `json:"chain"`
	}{1, chain})
	if err != nil {
		return nil, err
	}
	if len(body) > attestMaxBody {
		return nil, errors.New("raycontrol attest: the chain is over 64 KiB")
	}
	answer, _, err := onTargets(ctx, r, func(ctx context.Context, at Request) ([]byte, error) {
		answer, _, err := exchange(ctx, at, "raycontrol attest", func(client *http.Client, deviceKey []byte) ([]byte, error) {
			return at.post(ctx, client, deviceKey, "/attest/v1/register", body)
		})
		if errors.Is(err, ErrBroken) {
			// the node may have taken the key: the challenge is used, so the same body elsewhere (another address, a
			// relay) only gets "challenge" back
			return nil, fmt.Errorf("%w: %v", ErrAttestUnknown, err)
		}
		return answer, err
	})
	if err != nil {
		return nil, err
	}
	var verdict struct {
		V int `json:"v"`
		AttestVerdict
	}
	if err = json.Unmarshal(answer, &verdict); err != nil || verdict.V != 1 {
		return nil, errors.New("raycontrol attest: not a verdict")
	}
	switch verdict.Verdict {
	case "ok":
		if verdict.Until == 0 || verdict.Key == "" {
			return nil, errors.New("raycontrol attest: a verdict ok without until or key")
		}
	case "refused":
	default:
		return nil, errors.New("raycontrol attest: an unknown verdict")
	}
	return &verdict.AttestVerdict, nil
}

// post is one POST of app-attest at this address: the answer's body on 200; ErrNotFound, *BusyError and statusError
// as get has them.
func (r *Request) post(ctx context.Context, client *http.Client, deviceKey []byte, path string, body []byte) ([]byte, error) {
	url := "https://" + net.JoinHostPort(r.Host, strconv.Itoa(r.Port)) + path
	var connected atomic.Bool
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) { connected.Store(false) },
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	request, err := http.NewRequestWithContext(traced, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("X-Raycontrol-Device", r.DeviceID)
	request.Header.Set("Authorization", authToken(deviceKey, r.now()().Unix()/60))
	rayclient.Apply(request.Header)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	if err != nil {
		if errors.Is(err, errPin) {
			return nil, errPin
		}
		return nil, sentOff(ctx, connected.Load(), body != nil, err)
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, ErrNotFound
	case http.StatusTooManyRequests:
		wait, ok := retryAfterSeconds(response.Header.Get("Retry-After"))
		if !ok {
			wait = busyDefault
		}
		return nil, &BusyError{RetryAfter: wait}
	default:
		return nil, statusError(response.StatusCode)
	}
	answer, err := io.ReadAll(io.LimitReader(response.Body, attestMaxAnswer))
	if err != nil {
		return nil, sentOff(ctx, true, body != nil, err)
	}
	return answer, nil
}

// sentOff is brokenOff for app-attest: a body that may have reached the node (connected, the registration's chain)
// is broken off even when our own deadline ended it, since the node may have taken it all the same and the challenge
// is then used; the same body elsewhere would only waste one of the day's registrations on "challenge".
func sentOff(ctx context.Context, connected, body bool, err error) error {
	if connected && body {
		return fmt.Errorf("%w: %v", ErrBroken, err)
	}
	return brokenOff(ctx, connected, err)
}
