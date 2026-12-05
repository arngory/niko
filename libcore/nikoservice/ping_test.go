package nikoservice

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"libcore/nikopb"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/outbound"
	"github.com/sagernet/sing-box/common/nikoicmp"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-tun"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The addresses of the tests' node (documentation ones): what it does with an echo to each.
var (
	pingAnswers  = netip.MustParseAddr("203.0.113.1")
	pingAnswers6 = netip.MustParseAddr("2001:db8::1")
	pingSilent   = netip.MustParseAddr("203.0.113.9")
	pingFarAway  = netip.MustParseAddr("203.0.113.3")
	pingNarrow   = netip.MustParseAddr("203.0.113.4")
	pingHalf     = netip.MustParseAddr("203.0.113.5")
	// pingNodeOwn is the node's own address: public, and the node refuses it as it refuses one that is not public
	pingNodeOwn = netip.MustParseAddr("203.0.113.6")
	pingRouter  = netip.MustParseAddr("198.51.100.1")
)

// The tests' node sends the echoes itself, as a naive node: a trace's hop 0 is the echo it refuses.
func init() { nodeSendsTypes = append(nodeSendsTypes, typeICMPNode) }

// icmpNode is a node of raycontrol icmp-v1 as the core's port sees it, as the core's own tests of the port have one
// (common/nikoicmp's port_test.go): the stream's version byte, the client's echo frames, its answers by the address
// asked. The core's naive inbound serves no ICMP: the node's own server does (rayd naive).
type icmpNode struct {
	// refuse: the stream ends right after its version, as a node with ICMP off ends it
	refuse  bool
	streams atomic.Int64
	echoes  atomic.Int64
	half    atomic.Int64
	// ways are the routers before an address, hop by hop from the node's gateway: an echo whose hop limit ends at
	// one is answered by it with time exceeded (a hop of several routers: by each in turn; of none: by nobody)
	ways map[netip.Addr][][]netip.Addr
	// limits are the hop limits the echoes came with, in their order (0: the node's own 64), arrivals when those to
	// another address than loopback came
	limitsAccess sync.Mutex
	limits       []uint8
	arrivals     []time.Time
	turns        atomic.Int64
}

func (n *icmpNode) limitsSeen() []uint8 {
	n.limitsAccess.Lock()
	defer n.limitsAccess.Unlock()
	return append([]uint8(nil), n.limits...)
}

func (n *icmpNode) arrivalsSeen() []time.Time {
	n.limitsAccess.Lock()
	defer n.limitsAccess.Unlock()
	return append([]time.Time(nil), n.arrivals...)
}

func (n *icmpNode) dial(context.Context) (net.Conn, error) {
	client, node := net.Pipe()
	n.streams.Add(1)
	go n.serve(node)
	return client, nil
}

func (n *icmpNode) serve(conn net.Conn) {
	defer conn.Close()
	var version [1]byte
	if _, err := io.ReadFull(conn, version[:]); err != nil || version[0] != 1 || n.refuse {
		return
	}
	var writing sync.Mutex
	for {
		// [kind 1][af 4|6][dst 4|16][ttl][id][seq][len][payload]
		var head [2]byte
		if _, err := io.ReadFull(conn, head[:]); err != nil || head[0] != 1 {
			return
		}
		dst := make([]byte, 4)
		if head[1] == 6 {
			dst = make([]byte, 16)
		}
		var rest [7]byte
		if _, err := io.ReadFull(conn, dst); err != nil {
			return
		}
		if _, err := io.ReadFull(conn, rest[:]); err != nil {
			return
		}
		payload := make([]byte, binary.BigEndian.Uint16(rest[5:7]))
		if _, err := io.ReadFull(conn, payload); err != nil {
			return
		}
		n.echoes.Add(1)
		to, _ := netip.AddrFromSlice(dst)
		limit := rest[0]
		n.limitsAccess.Lock()
		n.limits = append(n.limits, limit)
		if !to.IsLoopback() {
			n.arrivals = append(n.arrivals, time.Now())
		}
		n.limitsAccess.Unlock()
		if limit == 0 {
			limit = 64
		}
		// [kind][code][af][from 4|16][id][seq][len][payload]
		answer := func(kind, code uint8, from netip.Addr, payload []byte) {
			frame := []byte{kind, code, head[1]}
			frame = append(frame, from.AsSlice()...)
			frame = append(frame, rest[1:5]...)
			frame = binary.BigEndian.AppendUint16(frame, uint16(len(payload)))
			frame = append(frame, payload...)
			go func() {
				time.Sleep(20 * time.Millisecond)
				writing.Lock()
				defer writing.Unlock()
				conn.Write(frame)
			}()
		}
		// the node pings public addresses alone, and not its own: another is refused at once, nothing sent (icmp-v1
		// §2, §3)
		if !nodePublic(to) || to == pingNodeOwn {
			code := uint8(13)
			if to.Is6() {
				code = 1
			}
			answer(3, code, to, nil)
			continue
		}
		if way := n.ways[to]; int(limit) <= len(way) {
			if routers := way[limit-1]; len(routers) > 0 {
				answer(2, 0, routers[int(n.turns.Add(1))%len(routers)], nil)
			}
			continue
		}
		switch to {
		case pingAnswers, pingAnswers6, traceFar, traceFar6:
			answer(1, 0, to, payload)
		case traceCut:
			answer(3, 1, traceRouters[1], nil)
		case pingHalf:
			if n.half.Add(1)%2 == 1 {
				answer(1, 0, to, payload)
			}
		case pingFarAway:
			answer(2, 0, pingRouter, nil)
		case pingNarrow:
			answer(4, 0, pingRouter, []byte{0x05, 0x78})
		}
	}
}

// icmpNodeOutbound is an outbound with the port of a naive outbound with icmp (protocol/naive's Outbound: the same
// port, the same answers to the TUN's questions), without Chromium's network stack, which libcore's tests are built
// without.
type icmpNodeOutbound struct {
	outbound.Adapter
	port *nikoicmp.Port
}

type icmpNodeOptions struct{}

const typeICMPNode = "icmp-node"

// typeICMPTunnel is an outbound whose port the tests take for a tunnel of whole packets, as WireGuard's: its node
// does not send the echoes itself (not in nodeSendsTypes), its far end routes them
const typeICMPTunnel = "icmp-tunnel"

func (o *icmpNodeOutbound) DialContext(context.Context, string, M.Socksaddr) (net.Conn, error) {
	return nil, errors.New("the tests' node carries ICMP alone")
}

func (o *icmpNodeOutbound) ListenPacket(context.Context, M.Socksaddr) (net.PacketConn, error) {
	return nil, errors.New("the tests' node carries ICMP alone")
}

func (o *icmpNodeOutbound) PreMatchFlow(network string, destination netip.Addr) adapter.PreMatchAction {
	if network == N.NetworkICMP && destination.IsValid() && o.port.Available() {
		return adapter.PreMatchFlow
	}
	return adapter.PreMatchContinue
}

func (o *icmpNodeOutbound) PortAddresses() (netip.Addr, netip.Addr) { return o.port.PortAddresses() }
func (o *icmpNodeOutbound) PortMTU() uint32                         { return o.port.PortMTU() }
func (o *icmpNodeOutbound) AttachReturn(r tun.Return) error         { return o.port.AttachReturn(r) }
func (o *icmpNodeOutbound) DetachReturn(r tun.Return) error         { return o.port.DetachReturn(r) }
func (o *icmpNodeOutbound) WritePackets(packets [][]byte) error     { return o.port.WritePackets(packets) }

// pingCore is a running core whose outbounds are these (JSON, the profile's tagged "proxy"); an outbound of the type
// icmp-node is the tests' node's, one of icmp-tunnel the same node's port taken for a tunnel of whole packets. Its
// DNS answers ping.example.test and private.example.test from fixed hosts.
func pingCore(t *testing.T, node *icmpNode, outbounds string) (context.Context, func()) {
	t.Helper()
	registry := include.OutboundRegistry()
	for _, kind := range []string{typeICMPNode, typeICMPTunnel} {
		outbound.Register[icmpNodeOptions](registry, kind, func(ctx context.Context, _ adapter.Router,
			logger log.ContextLogger, tag string, _ icmpNodeOptions) (adapter.Outbound, error) {
			return &icmpNodeOutbound{Adapter: outbound.NewAdapter(kind, tag, []string{N.NetworkTCP, N.NetworkICMP},
				nil), port: nikoicmp.NewPort(ctx, logger, node.dial)}, nil
		})
	}
	ctx, cancel := context.WithCancel(box.Context(context.Background(), include.InboundRegistry(), registry,
		include.EndpointRegistry(), include.DNSTransportRegistry(), include.ServiceRegistry(),
		include.CertificateProviderRegistry()))
	t.Cleanup(cancel)
	var options option.Options
	err := options.UnmarshalJSONContext(ctx, []byte(`{
		"log": {"level": "error"},
		"dns": {"servers": [{"type": "hosts", "tag": "dns-hosts", "path": [], "predefined": {
			"ping.example.test": ["203.0.113.1"], "ping6.example.test": ["2001:db8::1"],
			"private.example.test": ["192.168.1.1"]}}]},
		"outbounds": `+outbounds+`,
		"route": {"final": "proxy"}
	}`))
	if err != nil {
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
	return ctx, cancel
}

const nodeOutbounds = `[{"type": "icmp-node", "tag": "proxy"}, {"type": "direct", "tag": "direct"}]`

func pingServer(core context.Context) *server {
	return &server{core: func() (context.Context, func()) { return core, func() {} }}
}

// pinged is a run of Ping as its stream gave it.
type pinged struct {
	start   *nikopb.PingStart
	probes  []*nikopb.PingProbe
	summary *nikopb.PingSummary
}

func runPing(t *testing.T, client nikopb.NikoServiceClient, request *nikopb.PingRequest) (pinged, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stream, err := client.Ping(ctx, request)
	if err != nil {
		return pinged{}, err
	}
	var run pinged
	for {
		reply, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return run, nil
		}
		if err != nil {
			return run, err
		}
		switch {
		case reply.Start != nil:
			if run.start != nil || len(run.probes) > 0 || run.summary != nil {
				t.Errorf("start again or late: %v", reply)
			}
			run.start = reply.Start
		case reply.Probe != nil:
			if run.start == nil || run.summary != nil {
				t.Errorf("a probe before the start or after the summary: %v", reply)
			}
			run.probes = append(run.probes, reply.Probe)
		case reply.Summary != nil:
			run.summary = reply.Summary
		default:
			t.Errorf("an empty message: %v", reply)
		}
	}
}

// The echo request as the port reads it, and the answers as the port writes them back.
func TestPingPackets(t *testing.T) {
	source, destination := netip.MustParseAddr("127.0.0.1"), pingAnswers
	request := echoRequest(source, destination, echoTTL, 0x1234, 7, []byte("data"))
	if len(request) != 32 || request[0] != 0x45 || request[6] != 0x40 || request[8] != 64 || request[9] != 1 ||
		internetChecksum(request[:20], 0) != 0 || internetChecksum(request[20:], 0) != 0 ||
		netip.AddrFrom4([4]byte(request[12:16])) != source || netip.AddrFrom4([4]byte(request[16:20])) != destination ||
		request[20] != 8 || binary.BigEndian.Uint16(request[24:26]) != 0x1234 || binary.BigEndian.Uint16(request[26:28]) != 7 ||
		string(request[28:]) != "data" {
		t.Fatalf("IPv4 echo request: % x", request)
	}
	// a request is no answer
	if _, ok := parseAnswer(request); ok {
		t.Fatal("an echo request taken for an answer")
	}
	// the TTL asked is the header's, under a checksum of its own; nothing else of the packet differs
	for _, ttl := range []uint8{1, 2, 30, 64, 255} {
		limited := echoRequest(source, destination, ttl, 0x1234, 7, []byte("data"))
		if limited[8] != ttl || internetChecksum(limited[:20], 0) != 0 || internetChecksum(limited[20:], 0) != 0 {
			t.Fatalf("IPv4 echo request with TTL %d: % x", ttl, limited)
		}
		limited[8] = request[8]
		copy(limited[10:12], request[10:12])
		if string(limited) != string(request) {
			t.Fatalf("IPv4 echo request with TTL %d differs beyond its TTL: % x", ttl, limited)
		}
	}
	// its reply: the same with the addresses turned and type 0
	reply := echoRequest(destination, source, echoTTL, 0x1234, 7, []byte("data"))
	reply[20] = 0
	answer, ok := parseAnswer(reply)
	if !ok || answer.outcome != nikopb.PingProbe_REPLY || answer.from != destination || answer.to != source ||
		answer.asked != destination || answer.id != 0x1234 || answer.seq != 7 || answer.bytes != 12 {
		t.Fatalf("IPv4 reply: %+v %v", answer, ok)
	}
	// an error from a router, quoting the request's header and first 8 bytes
	icmpError := func(kind, code byte, rest uint32, quote []byte) []byte {
		packet := echoRequest(pingRouter, source, echoTTL, 0, 0, make([]byte, len(quote)))
		packet[20], packet[21] = kind, code
		binary.BigEndian.PutUint32(packet[24:28], rest)
		copy(packet[28:], quote)
		return packet
	}
	for _, c := range []struct {
		name    string
		packet  []byte
		outcome nikopb.PingProbe_Outcome
		code    uint8
		mtu     uint32
	}{
		{"time exceeded", icmpError(11, 0, 0, request[:28]), nikopb.PingProbe_TIME_EXCEEDED, 0, 0},
		{"host unreachable", icmpError(3, 1, 0, request[:28]), nikopb.PingProbe_UNREACHABLE, 1, 0},
		{"fragmentation needed", icmpError(3, 4, 1400, request[:28]), nikopb.PingProbe_TOO_BIG, 4, 1400},
	} {
		answer, ok := parseAnswer(c.packet)
		if !ok || answer.outcome != c.outcome || answer.code != c.code || answer.mtu != c.mtu ||
			answer.from != pingRouter || answer.to != source || answer.asked != destination || answer.id != 0x1234 ||
			answer.seq != 7 {
			t.Errorf("%s: %+v %v", c.name, answer, ok)
		}
	}
	// an error about what is no echo request, a cut quote, another protocol
	udp := append([]byte(nil), request[:28]...)
	udp[9] = 17
	other := append([]byte(nil), reply...)
	other[9] = 6
	for name, packet := range map[string][]byte{"an error about UDP": icmpError(3, 3, 0, udp),
		"a cut quote": icmpError(11, 0, 0, request[:24]), "TCP": other, "nothing": nil, "a cut header": reply[:24]} {
		if answer, ok := parseAnswer(packet); ok {
			t.Errorf("%s taken: %+v", name, answer)
		}
	}

	source6, destination6, router6 := netip.IPv6Loopback(), pingAnswers6, netip.MustParseAddr("2001:db8::fe")
	request = echoRequest(source6, destination6, echoTTL, 9, 300, []byte("six"))
	checksum6 := func(packet []byte) uint16 {
		var pseudo uint32
		for i := 8; i < 40; i += 2 {
			pseudo += uint32(binary.BigEndian.Uint16(packet[i : i+2]))
		}
		return internetChecksum(packet[40:], pseudo+uint32(len(packet)-40)+58)
	}
	if len(request) != 51 || request[0] != 0x60 || binary.BigEndian.Uint16(request[4:6]) != 11 || request[6] != 58 ||
		request[7] != 64 || request[40] != 128 || checksum6(request) != 0 {
		t.Fatalf("IPv6 echo request: % x", request)
	}
	// the hop limit asked is the header's; ICMPv6's checksum does not cover it
	for _, limit := range []uint8{1, 3, 64, 255} {
		limited := echoRequest(source6, destination6, limit, 9, 300, []byte("six"))
		if limited[7] != limit || checksum6(limited) != 0 {
			t.Fatalf("IPv6 echo request with hop limit %d: % x", limit, limited)
		}
		limited[7] = request[7]
		if string(limited) != string(request) {
			t.Fatalf("IPv6 echo request with hop limit %d differs beyond it: % x", limit, limited)
		}
	}
	// time exceeded from a router, quoting the request's header and first 8 bytes
	exceeded := echoRequest(router6, source6, echoTTL, 0, 0, make([]byte, 48))
	exceeded[40] = 3
	copy(exceeded[48:], echoRequest(source6, destination6, 1, 9, 300, []byte("six"))[:48])
	if answer, ok := parseAnswer(exceeded); !ok || answer.outcome != nikopb.PingProbe_TIME_EXCEEDED ||
		answer.from != router6 || answer.to != source6 || answer.asked != destination6 || answer.id != 9 || answer.seq != 300 {
		t.Fatalf("IPv6 time exceeded: %+v %v", answer, ok)
	}
	reply = echoRequest(destination6, source6, echoTTL, 9, 300, []byte("six"))
	reply[40] = 129
	if answer, ok := parseAnswer(reply); !ok || answer.outcome != nikopb.PingProbe_REPLY || answer.from != destination6 ||
		answer.to != source6 || answer.id != 9 || answer.seq != 300 || answer.bytes != 11 {
		t.Fatalf("IPv6 reply: %+v %v", answer, ok)
	}
	tooBig := echoRequest(router6, source6, echoTTL, 0, 0, make([]byte, 48))
	tooBig[40] = 2
	binary.BigEndian.PutUint32(tooBig[44:48], 1280)
	copy(tooBig[48:], request[:48])
	if answer, ok := parseAnswer(tooBig); !ok || answer.outcome != nikopb.PingProbe_TOO_BIG || answer.mtu != 1280 ||
		answer.from != router6 || answer.asked != destination6 || answer.id != 9 || answer.seq != 300 {
		t.Fatalf("IPv6 packet too big: %+v %v", answer, ok)
	}
}

// Ping through a profile whose node pings for it: the replies with their times, a name by the core's DNS, IPv6, and
// what a host that keeps silent, a router on the way and the node itself answer.
func TestPing(t *testing.T) {
	node := &icmpNode{}
	core, _ := pingCore(t, node, nodeOutbounds)
	client := serve(t, pingServer(core))

	run, err := runPing(t, client, &nikopb.PingRequest{Host: pingAnswers.String(), Count: 3, IntervalMs: 100})
	if err != nil {
		t.Fatal(err)
	}
	if run.start == nil || run.start.Address != pingAnswers.String() || run.start.Outbound != "proxy" ||
		run.start.OutboundType != typeICMPNode || run.start.Size != 56 {
		t.Fatalf("start: %v", run.start)
	}
	if len(run.probes) != 3 {
		t.Fatalf("probes: %v", run.probes)
	}
	for i, probe := range run.probes {
		if probe.Seq != uint32(i+1) || probe.Outcome != nikopb.PingProbe_REPLY || probe.From != pingAnswers.String() ||
			probe.Bytes != 64 || probe.RttUs < 20000 || probe.RttUs > 5000000 {
			t.Fatalf("probe %d: %v", i, probe)
		}
	}
	if s := run.summary; s == nil || s.Sent != 3 || s.Received != 3 || s.Errors != 0 || s.RttMinUs < 20000 ||
		s.RttMinUs > s.RttAvgUs || s.RttAvgUs > s.RttMaxUs || s.RttMdevUs < 0 {
		t.Fatalf("summary: %v", run.summary)
	}
	// one stream to the node for the run, kept for the next
	if node.streams.Load() != 1 || node.echoes.Load() != 3 {
		t.Fatalf("streams %d, echoes %d", node.streams.Load(), node.echoes.Load())
	}

	// a name: the core's DNS answers it (fixed hosts here), no resolver of the system's is asked
	run, err = runPing(t, client, &nikopb.PingRequest{Host: "ping.example.test.", Count: 1})
	if err != nil || run.start.Address != pingAnswers.String() || len(run.probes) != 1 ||
		run.probes[0].Outcome != nikopb.PingProbe_REPLY {
		t.Fatalf("by name: %+v %v", run, err)
	}
	if _, err = runPing(t, client, &nikopb.PingRequest{Host: "nowhere.example.test"}); code(err) != codes.NotFound {
		t.Fatalf("a name the DNS does not know: %v", err)
	}
	// IPv6, by address and by name; the data's size as asked
	size := uint32(0)
	for _, host := range []string{pingAnswers6.String(), "[2001:db8::1]", "ping6.example.test"} {
		run, err = runPing(t, client, &nikopb.PingRequest{Host: host, Count: 1, Size: &size})
		if err != nil || run.start.Address != pingAnswers6.String() || run.start.Size != 0 || len(run.probes) != 1 ||
			run.probes[0].Outcome != nikopb.PingProbe_REPLY || run.probes[0].From != pingAnswers6.String() ||
			run.probes[0].Bytes != 8 {
			t.Fatalf("%s: %+v %v", host, run, err)
		}
	}

	// a host that keeps silent: each probe's timeout, in its order, and all lost
	began := time.Now()
	run, err = runPing(t, client, &nikopb.PingRequest{Host: pingSilent.String(), Count: 2, IntervalMs: 100, TimeoutMs: 300})
	if err != nil || len(run.probes) != 2 || run.probes[0].Outcome != nikopb.PingProbe_TIMEOUT || run.probes[0].Seq != 1 ||
		run.probes[1].Outcome != nikopb.PingProbe_TIMEOUT || run.probes[1].Seq != 2 || run.summary.Sent != 2 ||
		run.summary.Received != 0 || run.summary.Errors != 0 || run.summary.RttAvgUs != 0 {
		t.Fatalf("silent: %+v %v", run, err)
	}
	if took := time.Since(began); took < 400*time.Millisecond || took > 5*time.Second {
		t.Fatalf("two timeouts of 300 ms, 100 ms apart, took %v", took)
	}
	// every second echo answered
	run, err = runPing(t, client, &nikopb.PingRequest{Host: pingHalf.String(), Count: 4, IntervalMs: 100, TimeoutMs: 300})
	if err != nil || len(run.probes) != 4 || run.summary.Sent != 4 || run.summary.Received != 2 {
		t.Fatalf("half: %+v %v", run, err)
	}

	// the node's and the routers' errors: who said what, at once, counted as errors and lost
	large := uint32(1453)
	for _, c := range []struct {
		name    string
		request *nikopb.PingRequest
		outcome nikopb.PingProbe_Outcome
		from    netip.Addr
		code    uint32
		mtu     uint32
	}{
		// the node's own address, which only the node knows for one
		{"prohibited by the node", &nikopb.PingRequest{Host: pingNodeOwn.String()}, nikopb.PingProbe_UNREACHABLE, pingNodeOwn, 13, 0},
		{"time exceeded on the way", &nikopb.PingRequest{Host: pingFarAway.String()}, nikopb.PingProbe_TIME_EXCEEDED, pingRouter, 0, 0},
		{"too big for a router", &nikopb.PingRequest{Host: pingNarrow.String()}, nikopb.PingProbe_TOO_BIG, pingRouter, 4, 1400},
		// longer than the node carries: the port answers for it, at the node's largest packet
		{"too big for the node", &nikopb.PingRequest{Host: pingAnswers.String(), Size: &large}, nikopb.PingProbe_TOO_BIG, pingAnswers, 4, 1480},
	} {
		c.request.Count = 1
		run, err = runPing(t, client, c.request)
		if err != nil || len(run.probes) != 1 {
			t.Fatalf("%s: %+v %v", c.name, run, err)
		}
		if p := run.probes[0]; p.Outcome != c.outcome || p.From != c.from.String() || p.Code != c.code || p.Mtu != c.mtu ||
			run.summary.Errors != 1 || run.summary.Received != 0 {
			t.Errorf("%s: %v, %v", c.name, p, run.summary)
		}
	}
	// the largest echo the node carries passes
	large = 1452
	run, err = runPing(t, client, &nikopb.PingRequest{Host: pingAnswers.String(), Count: 1, Size: &large})
	if err != nil || len(run.probes) != 1 || run.probes[0].Outcome != nikopb.PingProbe_REPLY || run.probes[0].Bytes != 1460 {
		t.Fatalf("1452 bytes: %+v %v", run, err)
	}

	// what a request may not ask
	huge := uint32(pingMaxSize + 1)
	for _, request := range []*nikopb.PingRequest{{}, {Host: "a b"}, {Host: "fe80::1%eth0"}, {Host: "x.test", Count: pingMaxCount + 1},
		{Host: "x.test", IntervalMs: 99}, {Host: "x.test", IntervalMs: 60001}, {Host: "x.test", TimeoutMs: 99},
		{Host: "x.test", TimeoutMs: 60001}, {Host: "x.test", Size: &huge}} {
		if _, err = runPing(t, client, request); code(err) != codes.InvalidArgument {
			t.Errorf("%v: %v", request, err)
		}
	}
}

// A profile whose outbound carries no ICMP says so at once, with the outbound, and sends nothing: a protocol with no
// port, the member a selector has chosen, a config with no "proxy" (its final outbound), no core.
func TestPingNoICMP(t *testing.T) {
	node := &icmpNode{}
	for _, c := range []struct {
		name, outbounds, said string
	}{
		{"a protocol without a port", `[{"type": "socks", "tag": "proxy", "server": "192.0.2.1", "server_port": 1080}]`,
			"its outbound proxy (socks) carries none"},
		{"a selector's member", `[{"type": "selector", "tag": "proxy", "outbounds": ["a", "node"], "default": "a"},
			{"type": "socks", "tag": "a", "server": "192.0.2.1", "server_port": 1080}, {"type": "icmp-node", "tag": "node"}]`,
			"its outbound a (socks) carries none"},
	} {
		core, _ := pingCore(t, node, c.outbounds)
		began := time.Now()
		_, err := runPing(t, serve(t, pingServer(core)), &nikopb.PingRequest{Host: pingAnswers.String()})
		if code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "no ICMP through this profile") ||
			!strings.Contains(err.Error(), c.said) {
			t.Errorf("%s: %v", c.name, err)
		}
		if time.Since(began) > 2*time.Second {
			t.Errorf("%s: said after %v", c.name, time.Since(began))
		}
	}
	// the selector's other member, and a config that names its final outbound otherwise: through the node
	for name, outbounds := range map[string]string{
		"a selector's member with a port": `[{"type": "selector", "tag": "proxy", "outbounds": ["a", "node"], "default": "node"},
			{"type": "socks", "tag": "a", "server": "192.0.2.1", "server_port": 1080}, {"type": "icmp-node", "tag": "node"}]`,
	} {
		core, _ := pingCore(t, node, outbounds)
		run, err := runPing(t, serve(t, pingServer(core)), &nikopb.PingRequest{Host: pingAnswers.String(), Count: 1})
		if err != nil || run.start.Outbound != "node" || run.summary.Received != 1 {
			t.Errorf("%s: %+v %v", name, run, err)
		}
	}
	if node.echoes.Load() != 1 {
		t.Fatalf("echoes sent: %d", node.echoes.Load())
	}
	// a port with an address of its own and one family: its address is the requests' source, the other family none
	if source := pingSource(onlyIPv4{}, pingAnswers6); source.IsValid() {
		t.Fatalf("a source for IPv6 of a port without it: %v", source)
	}
	if source := pingSource(onlyIPv4{}, pingAnswers); source != netip.MustParseAddr("10.9.0.2") {
		t.Fatalf("the port's own address is the source: %v", source)
	}
	for name, s := range map[string]*server{"no core": {core: func() (context.Context, func()) { return nil, nil }},
		"no daemon": {}} {
		if _, err := runPing(t, serve(t, s), &nikopb.PingRequest{Host: pingAnswers.String()}); code(err) != codes.FailedPrecondition {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// onlyIPv4 is a port with an address of its own and no IPv6, as a WireGuard profile of an IPv4 tunnel.
type onlyIPv4 struct{ tun.Port }

func (onlyIPv4) PortAddresses() (netip.Addr, netip.Addr) {
	return netip.MustParseAddr("10.9.0.2"), netip.Addr{}
}

// A node with ICMP off ends the stream at once: said as the node's refusal after the first probe's timeout, not as a
// host that keeps silent; and at once while the core keeps the port closed.
func TestPingRefused(t *testing.T) {
	node := &icmpNode{refuse: true}
	core, _ := pingCore(t, node, nodeOutbounds)
	client := serve(t, pingServer(core))
	run, err := runPing(t, client, &nikopb.PingRequest{Host: pingAnswers.String(), Count: 5, TimeoutMs: 300})
	if code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "refused by its node") {
		t.Fatalf("refused: %+v %v", run, err)
	}
	if run.summary != nil || len(run.probes) != 1 || run.probes[0].Outcome != nikopb.PingProbe_TIMEOUT {
		t.Fatalf("refused: %+v", run)
	}
	began := time.Now()
	_, err = runPing(t, client, &nikopb.PingRequest{Host: pingAnswers.String(), TimeoutMs: 300})
	if code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "does not take an echo") ||
		time.Since(began) > 250*time.Millisecond {
		t.Fatalf("while refused: %v after %v", err, time.Since(began))
	}
}

// Through a node that sends the echoes itself, an address it does not ping (icmp-v1 §3: raycontrol's naive.Public)
// is refused by Ping and by Trace alike before any probe, as Niko's refusal and not the node's answer: nothing
// reaches the node, not even a stream. The documentation ranges are public to the node and go. Through a tunnel of
// whole packets (WireGuard) a private address goes: its far end may route to a network behind it.
func TestPingNotPublic(t *testing.T) {
	node := &icmpNode{ways: traceWays()}
	core, _ := pingCore(t, node, nodeOutbounds)
	client := serve(t, pingServer(core))
	for host, address := range map[string]string{"192.168.1.1": "192.168.1.1", "10.0.0.1": "10.0.0.1",
		"127.0.0.1": "127.0.0.1", "::1": "::1", "fe80::1": "fe80::1", "::ffff:10.0.0.1": "10.0.0.1",
		"100.64.0.1": "100.64.0.1", "[::1]": "::1", "private.example.test": "192.168.1.1"} {
		said := "Niko sends no probes to " + address + " through the raycontrol node of the outbound proxy (icmp-node): " +
			"the node refuses an address that is not public (private, CGNAT, loopback, link-local, multicast, IPv6 " +
			"with IPv4 inside, reserved)"
		run, err := runPing(t, client, &nikopb.PingRequest{Host: host, Count: 2, IntervalMs: 100, TimeoutMs: 300})
		if code(err) != codes.InvalidArgument || status.Convert(err).Message() != said || run.start != nil ||
			len(run.probes) != 0 || run.summary != nil {
			t.Errorf("ping %s: %+v %v", host, run, err)
		}
		traced, err := runTrace(t, client, &nikopb.TraceRequest{Host: host, Cycles: 1, IntervalMs: 100, TimeoutMs: 300})
		if code(err) != codes.InvalidArgument || status.Convert(err).Message() != said || traced.start != nil ||
			len(traced.probes) != 0 || traced.summary != nil {
			t.Errorf("trace %s: %+v %v", host, traced, err)
		}
		// a hop limit over the node's 64 changes nothing: the address is said first
		if _, err = runPing(t, client, &nikopb.PingRequest{Host: host, Ttl: 65}); status.Convert(err).Message() != said {
			t.Errorf("ping -t 65 %s: %v", host, err)
		}
	}
	if node.streams.Load() != 0 || node.echoes.Load() != 0 {
		t.Fatalf("the node saw %d streams, %d echoes", node.streams.Load(), node.echoes.Load())
	}

	// the documentation ranges are public to the node: each of them goes (the node keeps silent for most)
	for _, host := range []string{pingAnswers.String(), pingAnswers6.String(), "192.0.2.1", "198.51.100.1", "203.0.113.9",
		"2001:db8::9"} {
		before := node.echoes.Load()
		run, err := runPing(t, client, &nikopb.PingRequest{Host: host, Count: 1, TimeoutMs: 300})
		if err != nil || run.start == nil || len(run.probes) != 1 || node.echoes.Load() != before+1 {
			t.Errorf("ping %s: %+v %v", host, run, err)
		}
	}
	before := node.echoes.Load()
	traced, err := runTrace(t, client, &nikopb.TraceRequest{Host: "2001:db8::9", Cycles: 1, MaxHops: 2, IntervalMs: 100,
		TimeoutMs: 300})
	if err != nil || traced.start == nil || traced.summary == nil || node.echoes.Load() == before {
		t.Errorf("trace 2001:db8::9: %+v %v", traced, err)
	}

	// a tunnel of whole packets: a private address goes as any other, with the trace's hops of a routed tunnel
	tunnel := &icmpNode{}
	core, _ = pingCore(t, tunnel, `[{"type": "icmp-tunnel", "tag": "proxy"}]`)
	client = serve(t, pingServer(core))
	run, err := runPing(t, client, &nikopb.PingRequest{Host: "192.168.1.1", Count: 1, TimeoutMs: 300})
	if err != nil || run.start == nil || run.start.OutboundType != typeICMPTunnel || len(run.probes) != 1 ||
		tunnel.echoes.Load() != 1 {
		t.Fatalf("ping through a tunnel: %+v %v, %d echoes", run, err, tunnel.echoes.Load())
	}
	traced, err = runTrace(t, client, &nikopb.TraceRequest{Host: "10.0.0.1", Cycles: 1, MaxHops: 1, IntervalMs: 100,
		TimeoutMs: 300})
	if err != nil || traced.start == nil || traced.start.Node != nikopb.TraceStart_NODE_ROUTES || traced.summary == nil ||
		tunnel.echoes.Load() < 2 {
		t.Fatalf("trace through a tunnel: %+v %v, %d echoes", traced, err, tunnel.echoes.Load())
	}
}

// tunReturn is a TUN's return path on the port, as sing-tun's (its ICMP forwarder's and its flow dispatcher's): of
// the port's packets it takes those of its own flow, an app's ping (the app's address, the destination and the id),
// and leaves the others.
type tunReturn struct {
	app, destination netip.Addr
	id               uint16
	taken            atomic.Int64
	others           atomic.Int64
}

func (r *tunReturn) ReturnHeadroom() int { return 0 }

func (r *tunReturn) ReturnPackets(packets [][]byte) [][]byte {
	left := packets[:0]
	for _, packet := range packets {
		if answer, ok := parseAnswer(packet); ok && answer.to == r.app && answer.asked == r.destination && answer.id == r.id {
			r.taken.Add(1)
			continue
		}
		r.others.Add(1)
		left = append(left, packet)
	}
	return left
}

// Ping beside a TUN on the same port (VPN mode): an app pings the same host through the TUN while Ping runs. Each
// gets all of its own answers and none of the other's, whichever return path the port asks first.
func TestPingBesideTUN(t *testing.T) {
	for _, tunFirst := range []bool{true, false} {
		node := &icmpNode{}
		core, _ := pingCore(t, node, nodeOutbounds)
		client := serve(t, pingServer(core))
		found, err := pingOutbound(core)
		if err != nil {
			t.Fatal(err)
		}
		port := found.(adapter.FlowOutbound)
		app := &tunReturn{app: netip.MustParseAddr("172.19.0.1"), destination: pingAnswers, id: 77}
		const echoes = 5
		appPings := func() {
			for seq := uint16(1); seq <= echoes; seq++ {
				port.WritePackets([][]byte{echoRequest(app.app, app.destination, echoTTL, app.id, seq, []byte("an app's ping"))})
				time.Sleep(60 * time.Millisecond)
			}
		}
		if tunFirst {
			port.AttachReturn(app)
		}
		done := make(chan struct{})
		var run pinged
		go func() {
			defer close(done)
			run, err = runPing(t, client, &nikopb.PingRequest{Host: pingAnswers.String(), Count: echoes, IntervalMs: 100})
		}()
		if !tunFirst {
			// the TUN attaches with its first flow, here once Ping has its own path
			time.Sleep(50 * time.Millisecond)
			port.AttachReturn(app)
		}
		appPings()
		<-done
		if err != nil || run.summary == nil || run.summary.Received != echoes {
			t.Fatalf("TUN first %v: Ping's own: %+v %v", tunFirst, run, err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for app.taken.Load() < echoes && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if app.taken.Load() != echoes {
			t.Fatalf("TUN first %v: the app got %d of its %d replies", tunFirst, app.taken.Load(), echoes)
		}
		// asked first, the TUN's path saw Ping's replies and left them; asked second, it never saw them
		if seen := app.others.Load(); (tunFirst && seen != echoes) || (!tunFirst && seen != 0) {
			t.Fatalf("TUN first %v: the TUN's path was offered %d packets of others", tunFirst, seen)
		}
		// Ping's path is gone with its run: the port keeps the TUN's alone
		port.WritePackets([][]byte{echoRequest(app.app, app.destination, echoTTL, app.id, 100, nil)})
		for app.taken.Load() < echoes+1 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if app.taken.Load() != echoes+1 {
			t.Fatalf("TUN first %v: no reply to the app after Ping's run", tunFirst)
		}
	}
}

// A run ends with the core (ABORTED, as RouteTest) and with its caller; the hold on the core is let go.
func TestPingStops(t *testing.T) {
	node := &icmpNode{}
	core, stopCore := pingCore(t, node, nodeOutbounds)
	var released atomic.Int64
	s := &server{core: func() (context.Context, func()) { return core, func() { released.Add(1) } }}
	client := serve(t, s)
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := client.Ping(ctx, &nikopb.PingRequest{Host: pingSilent.String(), Count: 100, TimeoutMs: 60000})
	if err != nil {
		t.Fatal(err)
	}
	if reply, err := stream.Recv(); err != nil || reply.Start == nil {
		t.Fatalf("%v %v", reply, err)
	}
	cancel()
	if _, err = stream.Recv(); code(err) != codes.Canceled {
		t.Fatalf("a caller gone: %v", err)
	}
	stream, err = client.Ping(context.Background(), &nikopb.PingRequest{Host: pingSilent.String(), Count: 100, TimeoutMs: 60000})
	if err != nil {
		t.Fatal(err)
	}
	if reply, err := stream.Recv(); err != nil || reply.Start == nil {
		t.Fatalf("%v %v", reply, err)
	}
	began := time.Now()
	stopCore()
	if _, err = stream.Recv(); code(err) != codes.Aborted || time.Since(began) > 2*time.Second {
		t.Fatalf("a core stopped: %v after %v", err, time.Since(began))
	}
	deadline := time.Now().Add(2 * time.Second)
	for released.Load() != 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if released.Load() != 2 {
		t.Fatalf("the core let go %d times of 2", released.Load())
	}
}
