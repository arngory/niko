// Package nodeprobe is a channel probe of a raycontrol node (probe-v1) as the app and the desktop daemon make it: the
// request, its steps, and the ways it goes, to the node itself or through a tunnel.
package nodeprobe

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"syscall"
	"time"

	"libcore/probe"
	"libcore/raynames"
	"libcore/rayprobe"

	"github.com/sagernet/sing-box/protocol/knock"
)

// Request is a channel probe of a raycontrol node (probe-v1): the subscription's endpoint and device as for
// the subscription itself, and what to measure. Zero steps are skipped.
type Request struct {
	Host     string             `json:"host"`
	Port     int                `json:"port"`
	Pin      string             `json:"pin"`
	DeviceID string             `json:"device_id"`
	SPA      knock.SPAv2Options `json:"spa"` // device_key set
	// through a tunnel: the probe name (probe.tunnel), dialled through the instance
	Tunnel string `json:"tunnel,omitempty"`
	// names-v1: the node's addresses from its signed data, with Host its name (raynames)
	Addrs []string `json:"addrs,omitempty"`

	DownBytes int64 `json:"down_bytes,omitempty"`
	UpBytes   int64 `json:"up_bytes,omitempty"`
	EchoCount int   `json:"echo_count,omitempty"`
	EchoSize  int   `json:"echo_size,omitempty"`
	Link      bool  `json:"link,omitempty"`
	// the anonymous summary to send (probe-v1.md §6.1), directly only
	Report json.RawMessage `json:"report,omitempty"`
	// echo datagram sizes for the path's MTU (rayprobe.Client.PathMTU), a few of each
	MTUSizes []int `json:"mtu_sizes,omitempty"`
	// each step's limit (default 10 s, at most the server's 30 s)
	WindowMs int `json:"window_ms,omitempty"`
}

type Result struct {
	Down      *rayprobe.DownResult `json:"down,omitempty"`
	Up        *rayprobe.UpResult   `json:"up,omitempty"`
	Echo      *rayprobe.EchoResult `json:"echo,omitempty"`
	Link      json.RawMessage      `json:"link,omitempty"`
	LinkError string               `json:"link_error,omitempty"`
	// the summary: 204 taken, or the node's status (404, 409, 429 with ReportRetryAfter, 400); 0 with ReportError
	// when no answer came
	ReportStatus     int    `json:"report_status,omitempty"`
	ReportRetryAfter int    `json:"report_retry_after,omitempty"`
	ReportError      string `json:"report_error,omitempty"`
	// the largest echo size that came back (0: none), and each size's count
	UDPMTU int                `json:"udp_mtu,omitempty"`
	MTU    []rayprobe.MTUStep `json:"mtu,omitempty"`
	// directly: the SPA carrier that opened the port, "udp" or "tcp" (spa-v2.md §10)
	SPACarrier string `json:"spa_carrier,omitempty"`
	// directly: the node is known by a name alone, and its lookup gave no address to knock at
	NoAddress bool `json:"-"`
}

func (r *Request) window() time.Duration {
	w := time.Duration(r.WindowMs) * time.Millisecond
	if w <= 0 {
		return 10 * time.Second
	}
	return min(w, 30*time.Second)
}

func (r *Request) Run(ctx context.Context, e *rayprobe.Endpoint) *Result {
	c := rayprobe.NewClient(e)
	defer c.Close()
	out := &Result{}
	window := r.window()
	if r.Link {
		raw, err := c.Link(ctx)
		if err != nil {
			out.LinkError = err.Error()
		} else {
			out.Link = raw
		}
	}
	// a measuring step the node refused (4xx: another probe running, the day's volume spent) ends the measurement:
	// the next steps would only spend traffic and the node's patience (P4)
	refused := func(status int) bool { return status >= 400 && status < 500 }
	if r.DownBytes > 0 {
		out.Down = c.Down(ctx, r.DownBytes, probe.Options{WindowMs: int(window.Milliseconds())})
		if refused(out.Down.Status) {
			return r.finish(ctx, c, out, window)
		}
	}
	if r.UpBytes > 0 {
		// past the server's 30 s: on a slow uplink the server stops at its limit and answers what it got
		out.Up = c.Up(ctx, r.UpBytes, max(window, 35*time.Second))
		if refused(out.Up.Status) {
			return r.finish(ctx, c, out, window)
		}
	}
	if r.EchoCount > 0 {
		echoCtx, cancel := context.WithTimeout(ctx, window)
		out.Echo = c.Echo(echoCtx, r.EchoCount, r.EchoSize, 20*time.Millisecond)
		cancel()
		if refused(out.Echo.Status) {
			return r.finish(ctx, c, out, window)
		}
	}
	if len(r.MTUSizes) > 0 {
		// each size within the window: a lost one waits for late echoes, and on a slow path several of them would
		// spend a shared window before the small sizes that pass
		out.UDPMTU, out.MTU = c.PathMTU(ctx, r.MTUSizes, 4, window)
	}
	return r.finish(ctx, c, out, window)
}

// finish sends the summary, when asked: it is not a measurement and goes also after a refused step.
func (r *Request) finish(ctx context.Context, c *rayprobe.Client, out *Result, window time.Duration) *Result {
	if len(r.Report) > 0 {
		reportCtx, cancel := context.WithTimeout(ctx, window)
		err := c.Report(reportCtx, r.Report)
		cancel()
		var status *rayprobe.StatusError
		switch {
		case err == nil:
			out.ReportStatus = 204
		case errors.As(err, &status):
			out.ReportStatus, out.ReportRetryAfter = status.Status, status.RetryAfter
		default:
			out.ReportError = err.Error()
		}
	}
	return out
}

// Answered: some step got an HTTP answer, so the port was open; a download that got its first byte and then
// stalled (a DPI freezing the body) was answered too, and another carrier would only replace that result
func (o *Result) Answered() bool {
	return o.Link != nil || o.Down != nil && (o.Down.OK || o.Down.Status != 0 || o.Down.FirstByteMs > 0) || o.Up != nil && (o.Up.OK || o.Up.Status != 0) ||
		o.Echo != nil && (o.Echo.OK || o.Echo.Status != 0) || o.ReportStatus != 0 || o.UDPMTU > 0
}

// Key is the key the request's SPA and its requests are signed with: the device's, and at a relay's probe endpoint
// (relay-v1 §9.1) K_relay, the only key of the device the relay knows.
func (r *Request) Key() ([]byte, error) {
	key, err := hex.DecodeString(r.SPA.DeviceKey)
	if err != nil || len(key) != 32 {
		return nil, errors.New("raycontrol probe: bad device key")
	}
	relay := r.SPA.Relay
	if relay == nil {
		return key, nil
	}
	exit, err1 := hex.DecodeString(relay.ExitNodeID)
	relayNode, err2 := hex.DecodeString(r.SPA.NodeID)
	if err1 != nil || err2 != nil || len(exit) != 16 || len(relayNode) != 16 || relay.ID == "" {
		return nil, errors.New("raycontrol probe: bad relay")
	}
	return knock.RelayKey(key, exit, relayNode, relay.ID)
}

// Limit bounds a whole request, all its steps.
const Limit = 2 * time.Minute

// Direct measures the channel to the node itself (the subscription endpoint after SPA v2, over UDP and, when nothing
// answers, over the TCP carrier). control is each socket's, lookup the node's name's.
func (r *Request) Direct(ctx context.Context, control func(network, address string, conn syscall.RawConn) error,
	lookup raynames.Lookup) (*Result, error) {
	key, err := r.Key()
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: control}
	ctx, cancel := context.WithTimeout(ctx, Limit)
	defer cancel()
	// names-v1: the first of the node's addresses for one lookup of its name; the probe measures one path
	targets, nameWarning := raynames.Targets(ctx, lookup, r.Host, r.Addrs, knock.TakesV3(r.SPA))
	host, serverName := targets[0].Address, targets[0].ServerName
	if serverName == "" && net.ParseIP(host) == nil {
		serverName = host
	}
	e := &rayprobe.Endpoint{
		Address: net.JoinHostPort(host, strconv.Itoa(r.Port)), Pin: r.Pin, ServerName: serverName,
		DeviceID: r.DeviceID, DeviceKey: key, Dial: dialer.DialContext,
	}
	var out *Result
	spa := r.SPA
	for _, carrier := range spa.TryCarriers() {
		if err = knock.SendSPAv2Named(ctx, dialer, host, serverName, spa, carrier, time.Now()); err != nil {
			return nil, err
		}
		if out = r.Run(ctx, e); out.Answered() {
			out.SPACarrier = carrier.String()
			break
		}
	}
	// spa-v3 §6 p. 3: v3 opened nothing at an address of the signed data (a node rolled back), v2 there once
	if (out == nil || !out.Answered()) && ctx.Err() == nil && targets[0].Signed && knock.KnocksV3(spa, host) {
		spa = spa.V2()
		for _, carrier := range spa.TryCarriers() {
			if err = knock.SendSPAv2Named(ctx, dialer, host, serverName, spa, carrier, time.Now()); err != nil {
				return nil, err
			}
			if out = r.Run(ctx, e); out.Answered() {
				out.SPACarrier = carrier.String()
				break
			}
		}
	}
	if out != nil {
		out.NoAddress = nameWarning != "" && net.ParseIP(host) == nil
	}
	return out, nil
}

// Tunnelled measures the channel at the probe name (probe-v1.md §1.1), which dial reaches: the tunnel as a whole, its
// exit included.
func (r *Request) Tunnelled(ctx context.Context, dial func(ctx context.Context, network, address string) (net.Conn, error)) (*Result, error) {
	key, err := r.Key()
	if err != nil {
		return nil, err
	}
	if r.Tunnel == "" {
		return nil, errors.New("raycontrol probe: no probe name for the tunnel")
	}
	// link is the server's view of the device's address, and the summary is about the network it comes from: through
	// a tunnel both would be the node's own (409)
	r.Link = false
	r.Report = nil
	ctx, cancel := context.WithTimeout(ctx, Limit)
	defer cancel()
	return r.Run(ctx, &rayprobe.Endpoint{
		Address: net.JoinHostPort(r.Tunnel, "443"), Pin: r.Pin, ServerName: r.Tunnel,
		DeviceID: r.DeviceID, DeviceKey: key, Dial: dial,
	}), nil
}
