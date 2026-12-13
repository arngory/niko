package raysub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func sequence(from byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = from + byte(i)
	}
	return out
}

// the node's vectors (app-attest-v1 §4.2)
func TestNekoAttestVectors(t *testing.T) {
	pinA, pinB := bytes.Repeat([]byte{0x11}, 32), bytes.Repeat([]byte{0x22}, 32)
	binding, err := AttestBinding(1, [][]byte{pinB, pinA, pinA})
	if err != nil || hex.EncodeToString(binding) != "e45dab2ebb807e93837a09ac0a796d6d246d1f634b35a6bf3c3d53a6c82b9b89" {
		t.Fatalf("binding(1, S) %x, %v", binding, err)
	}
	certA, certB := sha256.Sum256([]byte("cert-a")), sha256.Sum256([]byte("cert-b"))
	binding, err = AttestBinding(2, [][]byte{certA[:], certB[:]})
	if err != nil || hex.EncodeToString(binding) != "359129aa5eb00880bfee773dc6a278fdddf0e14407cf07ed7e7c7f29f03804af" {
		t.Fatalf("binding(2, S) %x, %v", binding, err)
	}
	subPin := bytes.Repeat([]byte{0x33}, 32)
	binding, err = AttestBinding(3, [][]byte{subPin})
	if err != nil || hex.EncodeToString(binding) != "40e9e884cc3c2faa8102e6d9f44c037bb992fedf204d42fa36c17de226fd82b2" {
		t.Fatalf("binding(3, S) %x, %v", binding, err)
	}
	c, err := AttestKeyChallenge(sequence(0x40, 32), hex.EncodeToString(sequence(0xa0, 16)), base64.RawURLEncoding.EncodeToString(subPin))
	if err != nil || hex.EncodeToString(c) != "09e47d4b15ec5113c085c99645c1642c3d4f47020668ae884b947f81b83cf463" {
		t.Fatalf("c %x, %v", c, err)
	}
	for name, values := range map[string][][]byte{"none": nil, "short": {{1, 2}}, "nine": func() (v [][]byte) {
		for i := range 9 {
			v = append(v, bytes.Repeat([]byte{byte(i)}, 32))
		}
		return
	}()} {
		if _, err = AttestBinding(1, values); err == nil {
			t.Fatal("a binding of ", name)
		}
	}
	if _, err = AttestKeyChallenge(sequence(0, 31), nodeID, base64.RawURLEncoding.EncodeToString(subPin)); err == nil {
		t.Fatal("a challenge of 31 bytes")
	}
	if _, err = AttestKeyChallenge(sequence(0, 32), "zz", base64.RawURLEncoding.EncodeToString(subPin)); err == nil {
		t.Fatal("a node ID not in hex")
	}
}

// the challenge and the registration at a node: POST, RC1, the c of the node's challenge with this pin; the
// node's refusals as the subscription's
func TestNekoAttestRegister(t *testing.T) {
	challenge := sequence(0x40, 32)
	var sawChain []string
	var sawType string
	status := http.StatusOK
	verdict := `{"v":1,"verdict":"ok","level":"tee","rkp":true,"until":1767312000,"key":"a2V5"}`
	n := newNode(t, func(n *node) {
		n.attest = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "method", http.StatusMethodNotAllowed)
				return
			}
			if status != http.StatusOK {
				if status == http.StatusTooManyRequests {
					w.Header().Set("Retry-After", "120")
				}
				w.WriteHeader(status)
				return
			}
			switch r.URL.Path {
			case "/attest/v1/challenge":
				json.NewEncoder(w).Encode(map[string]any{"v": 1, "challenge": base64.RawURLEncoding.EncodeToString(challenge), "expires": 1767312600})
			case "/attest/v1/register":
				sawType = r.Header.Get("Content-Type")
				var body struct {
					V     int      `json:"v"`
					Chain []string `json:"chain"`
				}
				raw, _ := io.ReadAll(r.Body)
				if json.Unmarshal(raw, &body) != nil || body.V != 1 {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				sawChain = body.Chain
				io.WriteString(w, verdict)
			default:
				http.NotFound(w, r)
			}
		})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	got, err := Attest(ctx, n.request)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := AttestKeyChallenge(challenge, nodeID, n.request.Pin)
	if got.C != base64.RawURLEncoding.EncodeToString(want) || got.Expires != 1767312600 {
		t.Fatalf("challenge %+v", got)
	}
	answer, err := AttestRegister(ctx, n.request, []string{"bGVhZg", "cm9vdA"})
	if err != nil {
		t.Fatal(err)
	}
	if answer.Verdict != "ok" || answer.Level != "tee" || !answer.RKP || answer.Until != 1767312000 || answer.Key != "a2V5" {
		t.Fatalf("verdict %+v", answer)
	}
	if len(sawChain) != 2 || sawChain[0] != "bGVhZg" || sawType != "application/json" {
		t.Fatalf("the node saw %v, %q", sawChain, sawType)
	}
	verdict = `{"v":1,"verdict":"refused","reason":"patch"}`
	if answer, err = AttestRegister(ctx, n.request, []string{"bGVhZg"}); err != nil || answer.Verdict != "refused" || answer.Reason != "patch" {
		t.Fatalf("refused: %+v, %v", answer, err)
	}
	for _, bad := range []string{`{"v":1,"verdict":"ok"}`, `{"v":1,"verdict":"maybe"}`, `{"v":2,"verdict":"ok","until":1,"key":"k"}`, `[]`} {
		verdict = bad
		if _, err = AttestRegister(ctx, n.request, []string{"bGVhZg"}); err == nil {
			t.Fatal("taken: ", bad)
		}
	}
	if _, err = AttestRegister(ctx, n.request, make([]string, 11)); err == nil {
		t.Fatal("a chain of 11")
	}
	status = http.StatusNotFound
	if _, err = Attest(ctx, n.request); !errors.Is(err, ErrNotFound) {
		t.Fatal("404: ", err)
	}
	status = http.StatusTooManyRequests
	var busy *BusyError
	if _, err = AttestRegister(ctx, n.request, []string{"bGVhZg"}); !errors.As(err, &busy) || busy.RetryAfter != 2*time.Minute {
		t.Fatal("429: ", err)
	}
	status = http.StatusBadRequest
	if _, err = AttestRegister(ctx, n.request, []string{"bGVhZg"}); err == nil {
		t.Fatal("400 taken")
	}
}

// the challenge is bound to the pin the TLS was checked by: another pin gives another c
func TestNekoAttestBoundToPin(t *testing.T) {
	challenge := sequence(0x40, 32)
	a, _ := AttestKeyChallenge(challenge, nodeID, base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)))
	b, _ := AttestKeyChallenge(challenge, nodeID, base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32)))
	if bytes.Equal(a, b) {
		t.Fatal("c does not depend on the pin")
	}
}

// the registration's answer broken off after the node read it: the outcome is unknown, and the same body (its
// challenge used) is not sent again
func TestNekoAttestRegisterBrokenOff(t *testing.T) {
	var registers atomic.Int32
	n := newNode(t, func(n *node) {
		n.attest = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			registers.Add(1)
			io.ReadAll(r.Body)
			panic(http.ErrAbortHandler)
		})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := AttestRegister(ctx, n.request, []string{"bGVhZg"})
	if !errors.Is(err, ErrAttestUnknown) {
		t.Fatal("broken off: ", err)
	}
	if registers.Load() != 1 {
		t.Fatalf("%d registrations sent", registers.Load())
	}
}

// Our own deadline ends the registration after its chain went out: its outcome is unknown all the same, and the
// chain goes to no other address
func TestNekoAttestRegisterDeadline(t *testing.T) {
	var registers atomic.Int32
	release := make(chan struct{})
	defer close(release)
	n := newNode(t, func(n *node) {
		n.attest = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			registers.Add(1)
			io.ReadAll(r.Body)
			<-release
		})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := AttestRegister(ctx, n.request, []string{"bGVhZg"})
	if !errors.Is(err, ErrAttestUnknown) {
		t.Fatal("deadline after the chain went out: ", err)
	}
	if registers.Load() != 1 {
		t.Fatalf("%d registrations sent", registers.Load())
	}
}
