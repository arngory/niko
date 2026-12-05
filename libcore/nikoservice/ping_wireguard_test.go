//go:build with_wireguard && with_gvisor

package nikoservice

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"

	"libcore/nikopb"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/option"

	"google.golang.org/grpc/codes"
)

func wireGuardCore(t *testing.T, config string) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(include.Context(context.Background()))
	t.Cleanup(cancel)
	var options option.Options
	if err := options.UnmarshalJSONContext(ctx, []byte(config)); err != nil {
		t.Fatal(err)
	}
	instance, err := box.New(box.Options{Context: ctx, Options: options})
	if err != nil {
		t.Fatal(err)
	}
	if err = instance.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { instance.Close() })
	return ctx
}

// Ping through a WireGuard profile, whose port is its tunnel: the tunnel's other end answers an echo to its address
// there. The requests come from the port's own address, the profile's in the tunnel, and go whole, with the TTL of
// the caller's: a trace's hop 0 is the tunnel's far end. The port takes one return path: where another holds it (a
// TUN's, in VPN mode) Ping is refused and that path stays; after a run the port is free.
//
// The tunnel's end that waits for the other listens on every address of the machine, as WireGuard does (a UDP port
// for the test's half a second, behind keys made here): run in CI, and where NIKO_TEST_WIREGUARD is set.
func TestPingWireGuard(t *testing.T) {
	if os.Getenv("CI") == "" && os.Getenv("NIKO_TEST_WIREGUARD") == "" {
		t.Skip("listens beyond 127.0.0.1: in CI, or with NIKO_TEST_WIREGUARD=1")
	}
	key := func() (string, string) {
		private, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(private.Bytes()), base64.StdEncoding.EncodeToString(private.PublicKey().Bytes())
	}
	serverKey, serverPublic := key()
	clientKey, clientPublic := key()
	listener, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.LocalAddr().(*net.UDPAddr).Port
	listener.Close()
	wireGuardCore(t, fmt.Sprintf(`{"log": {"level": "error"},
		"endpoints": [{"type": "wireguard", "tag": "wg-server", "address": ["10.9.0.1/24"], "private_key": %q,
			"listen_port": %d, "peers": [{"public_key": %q, "allowed_ips": ["10.9.0.2/32"]}]}],
		"outbounds": [{"type": "direct", "tag": "direct"}], "route": {"final": "direct"}}`, serverKey, port, clientPublic))
	core := wireGuardCore(t, fmt.Sprintf(`{"log": {"level": "error"},
		"endpoints": [{"type": "wireguard", "tag": "proxy", "address": ["10.9.0.2/32"], "private_key": %q,
			"peers": [{"address": "127.0.0.1", "port": %d, "public_key": %q, "allowed_ips": ["0.0.0.0/0"]}]}],
		"outbounds": [{"type": "direct", "tag": "direct"}], "route": {"final": "proxy"}}`, clientKey, port, serverPublic))
	client := serve(t, pingServer(core))
	request := &nikopb.PingRequest{Host: "10.9.0.1", Count: 3, IntervalMs: 100, TimeoutMs: 3000}
	for range 2 {
		run, err := runPing(t, client, request)
		if err != nil || run.start.Outbound != "proxy" || run.start.OutboundType != "wireguard" || run.summary == nil ||
			run.summary.Sent != 3 || run.summary.Received != 3 {
			t.Fatalf("through WireGuard: %+v %v", run, err)
		}
		for _, probe := range run.probes {
			if probe.Outcome != nikopb.PingProbe_REPLY || probe.From != "10.9.0.1" || probe.Bytes != 64 {
				t.Fatalf("%v", probe)
			}
		}
	}
	// the tunnel carries the request whole, with the TTL asked, 255 too: its far end, asked itself, answers the
	// smallest
	for _, ttl := range []uint32{1, 255} {
		run, err := runPing(t, client, &nikopb.PingRequest{Host: "10.9.0.1", Count: 1, Ttl: ttl, TimeoutMs: 3000})
		if err != nil || run.start.Ttl != ttl || len(run.probes) != 1 || run.probes[0].Outcome != nikopb.PingProbe_REPLY {
			t.Fatalf("TTL %d through WireGuard: %+v %v", ttl, run, err)
		}
	}
	// a trace: the far end routes, so it is hop 0, the hop limit 1; here it is the destination too, which is said
	traced, err := runTrace(t, client, &nikopb.TraceRequest{Host: "10.9.0.1", Cycles: 2, Rate: 20, IntervalMs: 100, TimeoutMs: 3000})
	if err != nil || traced.start.Node != nikopb.TraceStart_NODE_ROUTES || traced.start.OutboundType != "wireguard" ||
		traced.summary == nil || traced.summary.End != nikopb.TraceSummary_END_DESTINATION || !traced.summary.FirstLimitReached ||
		len(traced.summary.Hops) != 1 || traced.summary.Sent != 3 {
		t.Fatalf("a trace through WireGuard: %+v %v", traced, err)
	}
	if hop := traced.summary.Hops[0]; hop.Hop != 0 || hop.Sent != 2 || hop.Answered != 2 || len(hop.Routers) != 1 ||
		hop.Routers[0].Address != "10.9.0.1" || hop.Routers[0].Outcome != nikopb.PingProbe_REPLY {
		t.Fatalf("a trace through WireGuard: %v", hop)
	}
	// the tunnel has no IPv6
	if _, err = runPing(t, client, &nikopb.PingRequest{Host: "2001:db8::1"}); code(err) != codes.FailedPrecondition ||
		!strings.Contains(err.Error(), "carries no IPv6") {
		t.Fatalf("IPv6: %v", err)
	}
	// the port's one return path taken: refused, and the holder keeps it
	found, err := pingOutbound(core)
	if err != nil {
		t.Fatal(err)
	}
	holder := &tunReturn{}
	if err = found.(adapter.FlowOutbound).AttachReturn(holder); err != nil {
		t.Fatal(err)
	}
	if _, err = runPing(t, client, request); code(err) != codes.FailedPrecondition ||
		!strings.Contains(err.Error(), "took no return path") {
		t.Fatalf("beside another return path: %v", err)
	}
	if err = found.(adapter.FlowOutbound).AttachReturn(holder); err != nil {
		t.Fatalf("the holder's path was taken away: %v", err)
	}
}
