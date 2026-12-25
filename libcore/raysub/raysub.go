// Package raysub fetches a raycontrol subscription (arngory/raycontrol
// docs/spec/subscription-v1.md): SPA v2 to open the port, HTTPS with
// X25519MLKEM768 only and a pinned key, both node signatures checked.
package raysub

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"libcore/rayclient"
	"libcore/raynames"

	"github.com/sagernet/sing-box/protocol/knock"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

const (
	signLabel = "raycontrol-sub-v1"
	authLabel = "raycontrol-sub-v1 auth"
	// spa-v2.md §7: the node keeps time within 30 s
	MaxClockSkew = 30 * time.Second
	maxBody      = 4 << 20
)

type Request struct {
	Host     string             `json:"host"`
	Port     int                `json:"port"`
	Pin      string             `json:"pin"` // base64url SHA-256 of the SubjectPublicKeyInfo
	DeviceID string             `json:"device_id"`
	NodeID   string             `json:"node_id"`
	Ed25519  string             `json:"ed25519"` // hex
	MLDSA65  string             `json:"mldsa65"` // base64url
	SPA      knock.SPAv2Options `json:"spa"`     // device_key set
	LastSeq  uint64             `json:"last_seq"`
	// LAN is the device's consent to lan-v1 (raycontrol v0.23.0): "on" shows it to the user's other devices, "off"
	// hides it, sent as X-Raycontrol-LAN; "" sends no header, and the node keeps what it had
	LAN string `json:"lan,omitempty"`
	// Addrs: names-v1, the node's addresses from its signed data, with Host its name (raynames): the request goes to
	// an address of one lookup of Host that is one of them, else to them
	Addrs []string `json:"addrs,omitempty"`
	// a socket control that keeps the sockets out of the app's own VPN (nil in tests)
	Control func(network, address string, conn syscall.RawConn) error `json:"-"`
	// overrides for tests
	Now     func() time.Time `json:"-"`
	Timeout time.Duration    `json:"-"`
	Lookup  raynames.Lookup  `json:"-"`
	// the name the address of Host stands for (names-v1), and how long its connection may take
	serverName  string
	dialTimeout time.Duration
}

// at: r for one of the targets of its node (raynames.Targets)
func (r Request) at(target raynames.Target, last bool) Request {
	r.Host, r.serverName = target.Address, target.ServerName
	if !last {
		r.dialTimeout = raynames.DialTimeout
	}
	return r
}

type Next struct {
	Link string `json:"link"`
	From int64  `json:"from"`
}

type Profile struct {
	Svc  uint16 `json:"svc"`
	Name string `json:"name"`
	Link string `json:"link"`
	Next *Next  `json:"next,omitempty"`
	// Via names the relays the profile also goes through (relay-v1 §4): the same link with the relay's host
	Via []string `json:"via,omitempty"`
}

// ProbeInfo is the payload's `probe`: the node answers channel probes (probe-v1.md §1), directly and through the
// tunnels of TunnelSvc at the name Tunnel.
type ProbeInfo struct {
	V         int      `json:"v"`
	UDP       bool     `json:"udp"`
	Tunnel    string   `json:"tunnel,omitempty"`
	TunnelSvc []uint16 `json:"tunnel_svc,omitempty"`
	// optional fields of the summary the node takes (probe-v1.md §6.1, raycontrol v0.8): sent only when listed
	Report []string `json:"report,omitempty"`
}

// Hints is the payload's `hints` (probe-v1.md §6.2): the clients' summaries for the network the subscription was
// asked from (its AS), only with k reports from it. A starting order for a network without the device's own results.
type Hints struct {
	Order       []uint16 `json:"order,omitempty"`
	Avoid       []uint16 `json:"avoid,omitempty"`
	UDPBlocked  bool     `json:"udp_blocked,omitempty"`
	TCPStallKiB int      `json:"tcp_stall_kib,omitempty"`
	UDPMTU      string   `json:"udp_mtu,omitempty"` // the UDP MTU bucket of most reports from the network
	Devices     int64    `json:"devices"`
	Days        int      `json:"days"`
	// relay-v1 §9: the network reaches the node through its relay; dnsprobe-v1: the resolver kind per tunnel kind
	ViaRelay bool              `json:"via_relay,omitempty"`
	DNS      map[string]string `json:"dns,omitempty"`
}

// DNSProbe is the payload's dns_probe (dnsprobe-v1 §2): the key that probes the resolvers of the node's dnstt.
type DNSProbe struct {
	V   int    `json:"v"`
	Key string `json:"key"`
}

type Payload struct {
	V        int        `json:"v"`
	NodeID   string     `json:"node_id"`
	Seq      uint64     `json:"seq"`
	Time     int64      `json:"time"`
	Issued   int64      `json:"issued"`
	Expires  int64      `json:"expires"`
	Profiles []Profile  `json:"profiles"`
	Probe    *ProbeInfo `json:"probe,omitempty"`
	Hints    *Hints     `json:"hints,omitempty"`
	SPA      *SPAInfo   `json:"spa,omitempty"`
	// Relays in front of the node (relay-v1 §4, a draft until the format is frozen)
	Relays   []Relay   `json:"relays,omitempty"`
	DNSProbe *DNSProbe `json:"dns_probe,omitempty"`

	// the payload as the node signed it: what the app reads (MarshalJSON), whole, with the fields this struct
	// does not name
	raw json.RawMessage
}

// MarshalJSON gives the payload as the node signed it when it came from one (verify), so the app gets every field
// the node sent, not only those named here.
func (p Payload) MarshalJSON() ([]byte, error) {
	if len(p.raw) > 0 {
		return p.raw, nil
	}
	type plain Payload
	return json.Marshal(plain(p))
}

// PayloadOf is a payload of its JSON as a node signed it, kept whole as verify keeps it (MarshalJSON gives it back):
// for a payload that came another way than Fetch, a test's.
func PayloadOf(raw []byte) (Payload, error) {
	var p Payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return Payload{}, err
	}
	p.raw = append(json.RawMessage(nil), raw...)
	return p, nil
}

// SPAInfo is the subscription's spa (raycontrol v0.10.1): the carriers the node takes, in the order to try them.
// Relay is a relay in front of the node: its address and its own SPA, knocked at with K_relay (knock.SPARelay).
type Relay struct {
	ID     string             `json:"id"`
	Host   string             `json:"host"`
	SubPin string             `json:"sub_pin,omitempty"`
	SPA    knock.SPAv2Options `json:"spa"`
	// Probe is the relay's probe-v1 endpoint (relay-v1 §9.2, R6-c); nil: the relay measures nothing
	Probe *RelayProbe `json:"probe,omitempty"`
}

// RelayProbe: at Host:Port, pinned, RC1 with K_relay; Svc names it in an explicit knock scope; Report: it takes
// summaries (path relay).
type RelayProbe struct {
	V      int    `json:"v"`
	Port   int    `json:"port"`
	Pin    string `json:"pin"`
	Svc    uint16 `json:"svc"`
	UDP    bool   `json:"udp"`
	Report bool   `json:"report"`
}

type SPAInfo struct {
	Carriers []string `json:"carriers,omitempty"`
}

type Result struct {
	Payload Payload `json:"payload"`
	// node clock minus ours, seconds; over 30 s SPA v2 fails
	ClockSkew int64 `json:"clock_skew_s"`
	// the TCP carrier was needed to open the port (a ClientHello or bare, SPACarrier)
	SPAOverTCP bool   `json:"spa_over_tcp"`
	SPACarrier string `json:"spa_carrier"`
	// names-v1: why the node was not reached at an address its name resolved to (a forged answer, none)
	Names string `json:"names,omitempty"`
}

type envelope struct {
	Payload string            `json:"payload"`
	Sig     map[string]string `json:"sig"`
}

// Features: what this client takes beyond the subscription's base, X-Raycontrol-Features: words by commas, each
// matched by the node exactly, case and all (names-v1 §4; a header over 512 bytes gives none). names (raycontrol
// v0.34.0): links by the node's names with its addresses as niko-ip; xhttp (raycontrol v0.37.1): the profiles of XHTTP
// form A over REALITY, its link, next and via_links (xhttp-a-v1 §12.3), which a node gives no client without the word;
// xhttp-cdn (raycontrol v0.38.0): the profile through a CDN, form B (xhttp-b-v1 §8)
const Features = "names,xhttp,xhttp-cdn"

var ErrNotFound = errors.New("raycontrol subscription: the node does not know this device (revoked, disabled or wrong key)")

// ErrNoAnswer: the port stayed closed after SPA v2 over UDP and TCP. A clock off by more than 30 s is a likely
// cause (the node drops the packet), so the app adds that hint to this error.
var ErrNoAnswer = errors.New("raycontrol subscription: the node did not answer")

// ErrBroken: the node's answer broke off. The connection completed its TLS with the pinned key and failed after that:
// a reset, an end before the answer's start, a body cut short, an HTTP/2 stream's error, no answer in time. The node
// is there, its port is open and the knock was taken (so the clock is right too): another knock at this address
// changes nothing, and Fetch goes on to the node's next address, which may be another path. Tried again as
// ErrNoAnswer is.
var ErrBroken = errors.New("raycontrol subscription: the node's answer broke off")

// BusyError: the node is busy (429, raycontrol v0.37.3: it paces /sub/v1 per device, and a request whose turn is more
// than 5 s away is told when to come back). Not a failure: the caller asks again after RetryAfter, by its schedule;
// Fetch does not wait here, and asks no other carrier or address, which reach the same node and the same pace.
type BusyError struct {
	// the node's Retry-After as it told it, whole seconds; busyDefault without one. The node's word, not a wait to
	// keep whatever it is: the schedules take 15 minutes of it at most (RaySubscription.busyBase, nikoservice's
	// busyWait)
	RetryAfter time.Duration
}

// busyText is what the app tells a BusyError by, the seconds after it (RaySubscription.busyWait): the binding gives
// the app an error's text alone.
const busyText = "raycontrol subscription: the node is busy, retry after "

// busyDefault stands for a Retry-After that is missing, is a date or does not read: the longest the node's default
// pace tells.
const busyDefault = 30 * time.Second

func (e *BusyError) Error() string {
	return busyText + strconv.FormatInt(int64(e.RetryAfter/time.Second), 10) + " s"
}

type statusError int

func (e statusError) Error() string { return "HTTP " + strconv.Itoa(int(e)) }

// Fetch opens the port with SPA v2 (UDP, then the TCP carrier) and returns the verified payload: at each of the
// node's addresses for the request in turn (names-v1), until one answers. A busy node's answer (BusyError) is one.
func Fetch(ctx context.Context, r Request) (*Result, error) {
	result, warning, err := onTargets(ctx, r, fetch)
	if result != nil {
		result.Names = warning
	}
	return result, err
}

// onTargets runs one on the node's targets in turn (names-v1) until one answers: what the node's subscription port
// gives, the subscription and app-attest's requests alike. warning is names-v1's about the node's name; err has it.
func onTargets[T any](ctx context.Context, r Request, one func(context.Context, Request) (T, error)) (T, string, error) {
	targets, warning := raynames.Targets(ctx, r.Lookup, r.Host, r.Addrs, knock.TakesV3(r.SPA))
	var lastErr error
	for i, target := range targets {
		at := r.at(target, i == len(targets)-1)
		result, err := one(ctx, at)
		// spa-v3 §6 p. 3: v3 opened nothing at an address of the signed data (a node rolled back before v0.35.0),
		// v2 there once
		if errors.Is(err, ErrNoAnswer) && ctx.Err() == nil && target.Signed && knock.KnocksV3(at.SPA, at.Host) {
			at.SPA = at.SPA.V2()
			result, err = one(ctx, at)
		}
		// an answer that broke off is this address's, as a closed port is: the node's next address may be another path
		// (not v2 above: the knock was taken)
		if err == nil || !(errors.Is(err, ErrNoAnswer) || errors.Is(err, ErrBroken)) || ctx.Err() != nil {
			return result, warning, withNames(err, warning)
		}
		// of the two the broken answer is the one told: it says the node is there and the clock is right
		if !errors.Is(lastErr, ErrBroken) || errors.Is(err, ErrBroken) {
			lastErr = err
		}
	}
	var none T
	return none, warning, withNames(lastErr, warning)
}

// withNames: err after names-v1's warning about the node's name, if any; before it, so that the app's reading of
// the error from its start ("raycontrol api: <code>: ...") stays as it was
func withNames(err error, warning string) error {
	if err == nil || warning == "" {
		return err
	}
	return fmt.Errorf("names: %s; %w", warning, err)
}

func fetch(ctx context.Context, r Request) (*Result, error) {
	now := r.now()
	envelope, carrier, err := exchange(ctx, r, "raycontrol subscription", func(client *http.Client, deviceKey []byte) (*envelope, error) {
		return r.get(ctx, client, deviceKey, now())
	})
	if err != nil {
		return nil, err
	}
	result, err := r.verify(envelope, now())
	if result != nil {
		result.SPAOverTCP = carrier != knock.CarrierUDP
		result.SPACarrier = carrier.String()
	}
	return result, err
}

func (r *Request) now() func() time.Time {
	if r.Now != nil {
		return r.Now
	}
	return time.Now
}

// exchange knocks and asks at one address of the node: UDP twice (the slot may turn), then the others the node takes
// (a ClientHello, then bare TCP for an older node). label starts the error of a status the request does not know.
func exchange[T any](ctx context.Context, r Request, label string, ask func(client *http.Client, deviceKey []byte) (T, error)) (T, knock.Carrier, error) {
	var none T
	timeout := r.Timeout
	if timeout == 0 {
		timeout = 15 * time.Second
	}
	deviceKey, err := hex.DecodeString(r.SPA.DeviceKey)
	if err != nil || len(deviceKey) != 32 {
		return none, 0, errors.New(label + ": bad device key")
	}
	client := r.httpClient(timeout)
	// one request per refresh: nothing to keep alive afterwards
	defer client.CloseIdleConnections()
	now := r.now()
	var lastErr error
	for _, carrier := range r.SPA.FetchCarriers() {
		if err = r.knock(ctx, carrier, now()); err != nil {
			return none, carrier, err
		}
		var answer T
		answer, lastErr = ask(client, deviceKey)
		if lastErr == nil {
			return answer, carrier, nil
		}
		// the node answered, or its answer broke off inside the pinned TLS (the port is open): another knock changes
		// nothing
		var busy *BusyError
		if errors.Is(lastErr, ErrNotFound) || errors.Is(lastErr, errPin) || errors.Is(lastErr, ErrBroken) ||
			errors.As(lastErr, &busy) {
			return none, carrier, lastErr
		}
		var status statusError
		if errors.As(lastErr, &status) {
			return none, carrier, fmt.Errorf("%s: %w", label, lastErr)
		}
	}
	return none, 0, fmt.Errorf("%w: %v", ErrNoAnswer, lastErr)
}

func (r *Request) dialer() *net.Dialer {
	timeout := r.dialTimeout
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	return &net.Dialer{Timeout: timeout, Control: r.Control}
}

// knock sends one SPA v2 packet over the carrier and waits for the rules to apply.
func (r *Request) knock(ctx context.Context, carrier knock.Carrier, now time.Time) error {
	return knock.SendSPAv2Named(ctx, r.dialer(), r.Host, r.serverName, r.SPA, carrier, now)
}

var errPin = errors.New("raycontrol subscription: the server key does not match the pin")

// ErrPin: a key other than the pinned one answered. Any TLS middlebox on the path does it, so it says nothing of the
// node: another way to it (a relay) may get the node's answer, as the app asks the subscription again elsewhere.
var ErrPin = errPin

// noRedirect keeps every raycontrol request on the pinned node and on TLS: a 3xx is returned as is and
// fails the status check, it is never followed (a Location could point to plain http or another host).
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// NoRedirect is noRedirect for rayprobe.
var NoRedirect = noRedirect

func (r *Request) httpClient(timeout time.Duration) *http.Client {
	serverName := r.serverName
	if serverName == "" && net.ParseIP(r.Host) == nil {
		serverName = r.Host
	}
	return &http.Client{
		Timeout:       timeout,
		CheckRedirect: noRedirect,
		Transport: &http.Transport{
			DialContext:       r.dialer().DialContext,
			TLSClientConfig:   TLSConfig(serverName, r.Pin),
			ForceAttemptHTTP2: true,
			Proxy:             nil,
		},
	}
}

// TLSConfig is the TLS of the node's subscription endpoint (subscription-v1.md §1), which the channel probe shares
// (probe-v1.md §1): TLS 1.3, X25519MLKEM768 only, the self-signed certificate checked by its key pin.
func TLSConfig(serverName, pin string) *tls.Config {
	return &tls.Config{
		MinVersion:       tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{tls.X25519MLKEM768},
		// the certificate is self-signed; it is checked by its key pin below
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errPin
			}
			cert, err := x509.ParseCertificate(raw[0])
			if err != nil {
				return err
			}
			sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
			if !hmac.Equal([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(pin)) {
				return errPin
			}
			return nil
		},
		ServerName: serverName,
	}
}

// Authorization is the device's RC1 token for the minute of now (subscription-v1.md §2), the value of the
// Authorization header next to X-Raycontrol-Device.
func Authorization(deviceKey []byte, now time.Time) string {
	return authToken(deviceKey, now.Unix()/60)
}

func authToken(deviceKey []byte, minute int64) string {
	mac := hmac.New(sha256.New, deviceKey)
	mac.Write([]byte(authLabel))
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(minute))
	mac.Write(b[:])
	return "RC1 " + strconv.FormatInt(minute, 10) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (r *Request) get(ctx context.Context, client *http.Client, deviceKey []byte, now time.Time) (*envelope, error) {
	url := "https://" + net.JoinHostPort(r.Host, strconv.Itoa(r.Port)) + "/sub/v1"
	// whether the request has its connection: the client gives one only with its TLS completed, the key pinned
	// (TLSConfig), so what fails from then on is not a closed port. Asked for anew (the transport's own retry on a
	// connection it kept), it has none again
	var connected atomic.Bool
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) { connected.Store(false) },
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	request, err := http.NewRequestWithContext(traced, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("X-Raycontrol-Device", r.DeviceID)
	request.Header.Set("Authorization", authToken(deviceKey, now.Unix()/60))
	rayclient.Apply(request.Header)
	if r.LAN == "on" || r.LAN == "off" {
		request.Header.Set("X-Raycontrol-LAN", r.LAN)
	}
	// names-v1, xhttp-a-v1: what the client takes beyond the base (the node skips words it does not know)
	request.Header.Set("X-Raycontrol-Features", Features)
	response, err := client.Do(request)
	if err != nil {
		if errors.Is(err, errPin) {
			return nil, errPin
		}
		return nil, brokenOff(ctx, connected.Load(), err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if response.StatusCode == http.StatusTooManyRequests {
		wait, ok := retryAfterSeconds(response.Header.Get("Retry-After"))
		if !ok {
			wait = busyDefault
		}
		return nil, &BusyError{RetryAfter: wait}
	}
	if response.StatusCode != http.StatusOK {
		return nil, statusError(response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxBody))
	if err != nil {
		return nil, brokenOff(ctx, true, err)
	}
	var e envelope
	if err = json.Unmarshal(body, &e); err != nil {
		return nil, errors.New("raycontrol subscription: not an envelope")
	}
	return &e, nil
}

// brokenOff is err of a request as fetch reads it: ErrBroken once the request had its connection; err as it is before
// that (the port stayed closed, the TLS did not complete), and when the caller gave up (ctx), which says nothing of
// the node.
func brokenOff(ctx context.Context, connected bool, err error) error {
	if !connected || ctx.Err() != nil {
		return err
	}
	return fmt.Errorf("%w: %v", ErrBroken, err)
}

// verify checks the signatures and the payload (subscription-v1.md §5).
func (r *Request) verify(e *envelope, now time.Time) (*Result, error) {
	enc := base64.RawURLEncoding
	body, err := enc.DecodeString(e.Payload)
	if err != nil {
		return nil, errors.New("raycontrol subscription: bad payload encoding")
	}
	message := append([]byte(signLabel), body...)
	edPub, err := hex.DecodeString(r.Ed25519)
	if err != nil || len(edPub) != ed25519.PublicKeySize {
		return nil, errors.New("raycontrol subscription: the node has no valid ed25519 key (import the registration again)")
	}
	edSig, err := enc.DecodeString(e.Sig["ed25519"])
	if err != nil || !ed25519.Verify(edPub, message, edSig) {
		return nil, errors.New("raycontrol subscription: the ed25519 signature does not verify")
	}
	mlRaw, err := enc.DecodeString(r.MLDSA65)
	var mlPub mldsa65.PublicKey
	if err != nil || mlPub.UnmarshalBinary(mlRaw) != nil {
		return nil, errors.New("raycontrol subscription: the node has no valid ML-DSA-65 key (import the registration again)")
	}
	mlSig, err := enc.DecodeString(e.Sig["mldsa65"])
	if err != nil || !mldsa65.Verify(&mlPub, message, nil, mlSig) {
		return nil, errors.New("raycontrol subscription: the ML-DSA-65 signature does not verify")
	}
	var p Payload
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err = decoder.Decode(&p); err != nil || !json.Valid(body) {
		return nil, errors.New("raycontrol subscription: bad payload")
	}
	p.raw = body
	switch {
	case p.V != 1:
		return nil, fmt.Errorf("raycontrol subscription: version %d", p.V)
	case p.NodeID != r.NodeID:
		return nil, errors.New("raycontrol subscription: signed for another node")
	case p.Seq < r.LastSeq:
		return nil, fmt.Errorf("raycontrol subscription: older than the one we have (seq %d < %d)", p.Seq, r.LastSeq)
	case p.Expires <= now.Unix():
		return nil, errors.New("raycontrol subscription: expired")
	}
	return &Result{Payload: p, ClockSkew: p.Time - now.Unix()}, nil
}
