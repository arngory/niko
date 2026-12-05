package nikoservice

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"math"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"libcore/nikopb"

	"github.com/sagernet/sing-box/adapter"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-tun"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Ping: ICMP echo through the connected profile with no TUN and no ping of the system's (API 13), for a computer
// where nothing runs with privileges: proxy mode has no TUN to carry a ping, and the system's ping needs one.
//
// The core gives an outbound that carries packets a port (adapter.FlowOutbound, sing-tun's Port): the TUN hands it an
// app's IP packets and takes the answers on a return path it attached. Ping is such a client of the port beside the
// TUN: it builds the echo requests itself (ping_packet.go), hands them to the port of the profile's outbound and takes
// the answers on a return path of its own. A naive outbound's port (the core's common/nikoicmp, raycontrol icmp-v1)
// carries each echo on a stream to the node, which pings for the client; it is there only with the option icmp, which
// the build sets for a profile whose link says icmp=1 (nikoconf's icmpThroughNode). A WireGuard endpoint's port is
// its tunnel.
//
// Beside a TUN (VPN mode). A port offers each answer to its return paths in the order attached until one takes it;
// the TUN's takes those of its own flows alone (their source, destination and id) and Ping's those of its own
// requests alone, so neither sees the other's:
//   - the source of Ping's requests is the port's own address where it has one (WireGuard's), else loopback: a port
//     of no address (naive's) takes any source and answers to it, and no flow of a TUN comes from loopback;
//   - the id is random and the seq starts at a random number: a naive port knows a pending echo by its family, id
//     and seq alone (icmp-v1 carries no source), so an app's ping through the TUN with the same id and seq within
//     the node's 5 s would take the answer; with both random that is one in 2^32 for each echo.
//
// naive's port and direct's take any number of return paths; a WireGuard's takes one. Beside a TUN, Ping would take
// that one away from it (the TUN attaches with its first flow, and forwards TCP and UDP by the same port): refused
// there, and the system's own ping goes through the TUN and the same port anyway.

// The request's defaults and bounds (niko_service.proto's PingRequest).
const (
	pingCount       = 4
	pingMaxCount    = 1000
	pingInterval    = time.Second
	pingMinInterval = 100 * time.Millisecond
	pingMaxInterval = time.Minute
	pingSize        = 56
	pingMaxSize     = 65000
	pingTimeout     = 5 * time.Second
	pingMinTimeout  = 100 * time.Millisecond
	pingMaxTimeout  = time.Minute
	// pingLookup bounds the lookup of a name by the core's DNS
	pingLookup = 10 * time.Second
)

// pingPlan is a request with its defaults.
type pingPlan struct {
	host              string
	count             int
	interval, timeout time.Duration
	size              int
}

func planPing(request *nikopb.PingRequest) (pingPlan, error) {
	plan := pingPlan{host: strings.TrimSuffix(strings.TrimSpace(request.Host), "."), count: pingCount,
		interval: pingInterval, timeout: pingTimeout, size: pingSize}
	if plan.host == "" {
		return plan, status.Error(codes.InvalidArgument, "no host")
	}
	if request.Count > pingMaxCount {
		return plan, status.Errorf(codes.InvalidArgument, "count %d: %d at most", request.Count, pingMaxCount)
	}
	if request.Count > 0 {
		plan.count = int(request.Count)
	}
	if request.IntervalMs > 0 {
		plan.interval = time.Duration(request.IntervalMs) * time.Millisecond
		if plan.interval < pingMinInterval || plan.interval > pingMaxInterval {
			return plan, status.Errorf(codes.InvalidArgument, "interval %v: from %v to %v", plan.interval,
				pingMinInterval, pingMaxInterval)
		}
	}
	if request.TimeoutMs > 0 {
		plan.timeout = time.Duration(request.TimeoutMs) * time.Millisecond
		if plan.timeout < pingMinTimeout || plan.timeout > pingMaxTimeout {
			return plan, status.Errorf(codes.InvalidArgument, "timeout %v: from %v to %v", plan.timeout, pingMinTimeout,
				pingMaxTimeout)
		}
	}
	if request.Size != nil {
		if *request.Size > pingMaxSize {
			return plan, status.Errorf(codes.InvalidArgument, "size %d: %d bytes at most", *request.Size, pingMaxSize)
		}
		plan.size = int(*request.Size)
	}
	return plan, nil
}

func (s *server) Ping(request *nikopb.PingRequest, stream grpc.ServerStreamingServer[nikopb.PingReply]) error {
	plan, err := planPing(request)
	if err != nil {
		return err
	}
	ctx := stream.Context()
	var core context.Context
	var release func()
	if s.core != nil {
		core, release = s.core()
	}
	if core == nil {
		return status.Error(codes.FailedPrecondition, "the core does not run")
	}
	defer release()
	// the core's services from its context, the caller's cancellation from the stream's: a stop of the core ends the
	// run at once, as it waits for those who hold the core
	run, cancel := context.WithCancel(core)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	err = ping(run, plan, stream.Send)
	if core.Err() != nil {
		return status.Error(codes.Aborted, "the core stopped during the ping")
	}
	if ctx.Err() != nil {
		return status.FromContextError(ctx.Err()).Err()
	}
	return err
}

// pingOutbound is the outbound whose port carries the profile's ICMP: the build's "proxy" (nikoconf's tagProxy: the
// profile's exit hop, or its group's selector or automatic choice), else the config's final one (a custom config);
// of a group, the member chosen now.
func pingOutbound(core context.Context) (adapter.Outbound, error) {
	manager := service.FromContext[adapter.OutboundManager](core)
	if manager == nil {
		return nil, status.Error(codes.FailedPrecondition, "the core has no outbounds")
	}
	outbound, loaded := manager.Outbound("proxy")
	if !loaded {
		outbound = manager.Default()
	}
	for outbound != nil {
		group, isGroup := outbound.(adapter.OutboundGroup)
		if !isGroup {
			return outbound, nil
		}
		// a group chooses for TCP and for UDP; ICMP goes where TCP does
		if outbound = group.Selected(N.NetworkICMP); outbound == nil {
			outbound = group.Selected(N.NetworkTCP)
		}
	}
	return nil, status.Error(codes.FailedPrecondition, "the core has no outbound for the profile")
}

// noICMP: the profile's outbound carries no ICMP.
func noICMP(outbound adapter.Outbound, why string) error {
	return status.Errorf(codes.FailedPrecondition, "no ICMP through this profile: its outbound %s (%s) %s",
		outbound.Tag(), outbound.Type(), why)
}

// severalReturnPaths: a port of this type takes a return path beside the TUN's (naive's nikoicmp.Port, direct's
// ping.Port); the others' (a WireGuard device's) takes one.
func severalReturnPaths(outboundType string) bool {
	return outboundType == C.TypeNaive || outboundType == C.TypeDirect
}

// ping runs a plan against the running core: start, each probe's outcome, the summary, to send.
func ping(ctx context.Context, plan pingPlan, send func(*nikopb.PingReply) error) error {
	outbound, err := pingOutbound(ctx)
	if err != nil {
		return err
	}
	port, isPort := outbound.(adapter.FlowOutbound)
	if !isPort || !slices.Contains(outbound.Network(), N.NetworkICMP) {
		return noICMP(outbound, "carries none: a naive profile of a raycontrol node with ICMP on does (icmp=1 in its "+
			"link; in VPN mode with the setting icmp_through_node), and a WireGuard profile")
	}
	destination, err := pingDestination(ctx, plan.host, port)
	if err != nil {
		return err
	}
	// what the TUN asks before it hands the port a flow: a naive's port is there while its node takes the stream
	if port.PreMatchFlow(N.NetworkICMP, destination) != adapter.PreMatchFlow {
		return noICMP(outbound, "does not take an echo to "+destination.String()+" now: the node refused the ICMP "+
			"stream or could not be reached (the core asks it again in up to 5 minutes)")
	}
	source := pingSource(port, destination)
	if !source.IsValid() {
		return noICMP(outbound, "carries no "+family(destination)+" (the address is "+destination.String()+")")
	}
	packetSize := plan.size + icmpHeader + ip4Header
	if destination.Is6() {
		packetSize = plan.size + icmpHeader + ip6Header
	}
	if mtu := port.PortMTU(); mtu > 0 && uint32(packetSize) > mtu {
		return status.Errorf(codes.InvalidArgument, "size %d: a packet of %d bytes, the profile's outbound carries %d",
			plan.size, packetSize, mtu)
	}
	if !severalReturnPaths(outbound.Type()) && hasTUN(ctx) {
		return noICMP(outbound, "gives its packets back to the TUN alone: in VPN mode the system's ping goes through "+
			"the TUN and this outbound")
	}
	var id, firstSeq uint16
	var random [4]byte
	if _, err = rand.Read(random[:]); err != nil {
		return status.Error(codes.Internal, err.Error())
	}
	id, firstSeq = binary.BigEndian.Uint16(random[:2]), binary.BigEndian.Uint16(random[2:])
	answers := &pingReturn{source: source, destination: destination, id: id, answers: make(chan pingAnswered, 64)}
	if err = port.AttachReturn(answers); err != nil {
		return noICMP(outbound, "took no return path for the answers: "+err.Error())
	}
	defer func() {
		answers.closed.Store(true)
		_ = port.DetachReturn(answers)
	}()
	if err = send(&nikopb.PingReply{Start: &nikopb.PingStart{Address: destination.String(), Outbound: outbound.Tag(),
		OutboundType: outbound.Type(), Size: uint32(plan.size)}}); err != nil {
		return err
	}

	data := make([]byte, plan.size)
	for i := range data {
		data[i] = byte(i)
	}
	type probe struct {
		seq      uint32
		sent     time.Time
		deadline time.Time
	}
	// the probes waiting for their answers, by the seq on the wire, in the order sent: the first one's deadline is
	// the nearest
	waiting := map[uint16]*probe{}
	var order []uint16
	summary := &nikopb.PingSummary{}
	var rtts []time.Duration
	nextSend := time.NewTimer(0)
	defer nextSend.Stop()
	nextDeadline := time.NewTimer(time.Hour)
	defer nextDeadline.Stop()
	for int(summary.Sent) < plan.count || len(waiting) > 0 {
		for len(order) > 0 && waiting[order[0]] == nil {
			order = order[1:]
		}
		nextDeadline.Stop()
		if len(order) > 0 {
			nextDeadline.Reset(time.Until(waiting[order[0]].deadline))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-nextSend.C:
			wire := firstSeq + uint16(summary.Sent)
			summary.Sent++
			sent := &probe{seq: summary.Sent, sent: time.Now()}
			sent.deadline = sent.sent.Add(plan.timeout)
			waiting[wire] = sent
			order = append(order, wire)
			if err = port.WritePackets([][]byte{echoRequest(source, destination, id, wire, data)}); err != nil {
				return status.Errorf(codes.Unavailable, "the outbound %s (%s) took no packet: %v", outbound.Tag(),
					outbound.Type(), err)
			}
			if int(summary.Sent) < plan.count {
				nextSend.Reset(plan.interval)
			}
		case got := <-answers.answers:
			asked := waiting[got.seq]
			if asked == nil {
				// an answer after its timeout, or a second one
				continue
			}
			delete(waiting, got.seq)
			result := &nikopb.PingProbe{Seq: asked.seq, Outcome: got.outcome, From: got.from.String(),
				RttUs: got.at.Sub(asked.sent).Microseconds(), Code: uint32(got.code), Mtu: got.mtu}
			if got.outcome == nikopb.PingProbe_REPLY {
				result.Bytes = uint32(got.bytes)
				summary.Received++
				rtts = append(rtts, got.at.Sub(asked.sent))
			} else {
				summary.Errors++
			}
			if err = send(&nikopb.PingReply{Probe: result}); err != nil {
				return err
			}
		case <-nextDeadline.C:
			now := time.Now()
			for len(order) > 0 {
				late := waiting[order[0]]
				if late != nil && late.deadline.After(now) {
					break
				}
				if late != nil {
					delete(waiting, order[0])
					if err = send(&nikopb.PingReply{Probe: &nikopb.PingProbe{Seq: late.seq,
						Outcome: nikopb.PingProbe_TIMEOUT}}); err != nil {
						return err
					}
				}
				order = order[1:]
			}
			// nothing ever came and the port is no longer there: the node ended the ICMP stream at once, which is
			// how it refuses (icmp-v1 §3: ICMP off for the service); said so, not as a host that keeps silent
			if summary.Received == 0 && summary.Errors == 0 &&
				port.PreMatchFlow(N.NetworkICMP, destination) != adapter.PreMatchFlow {
				return noICMP(outbound, "was refused by its node: the node ended the ICMP stream (ICMP is off there, "+
					"or the node could not be reached)")
			}
		}
	}
	if len(rtts) > 0 {
		var sum, squares float64
		low, high := rtts[0], rtts[0]
		for _, rtt := range rtts {
			low, high = min(low, rtt), max(high, rtt)
			sum += float64(rtt)
			squares += float64(rtt) * float64(rtt)
		}
		mean := sum / float64(len(rtts))
		summary.RttMinUs, summary.RttMaxUs = low.Microseconds(), high.Microseconds()
		summary.RttAvgUs = time.Duration(mean).Microseconds()
		summary.RttMdevUs = time.Duration(math.Sqrt(max(squares/float64(len(rtts))-mean*mean, 0))).Microseconds()
	}
	return send(&nikopb.PingReply{Summary: summary})
}

// pingDestination is the address to ping: the host's own, or the first the core's DNS answers for the name that the
// port carries the family of. The DNS is the core's, through its DNS rules as a connection of no inbound's: the
// remote DNS through the profile for a name no rule takes, never the system's resolver, and no fake address (those
// are the TUN's queries').
func pingDestination(ctx context.Context, host string, port tun.Port) (netip.Addr, error) {
	if addr, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		if addr.Zone() != "" {
			return netip.Addr{}, status.Errorf(codes.InvalidArgument, "host %q: an address with a zone", host)
		}
		return addr.Unmap(), nil
	}
	if !M.IsDomainName(host) {
		return netip.Addr{}, status.Errorf(codes.InvalidArgument, "host %q: a domain or an address", host)
	}
	dnsRouter := service.FromContext[adapter.DNSRouter](ctx)
	if dnsRouter == nil {
		return netip.Addr{}, status.Error(codes.FailedPrecondition, "the core has no DNS")
	}
	lookup, cancel := context.WithTimeout(ctx, pingLookup)
	defer cancel()
	addresses, err := dnsRouter.Lookup(adapter.WithContext(lookup, &adapter.InboundContext{}), host,
		adapter.DNSQueryOptions{})
	if err != nil {
		if ctx.Err() == nil && lookup.Err() != nil {
			return netip.Addr{}, status.Errorf(codes.DeadlineExceeded, "%s: the core's DNS did not answer in %v", host,
				pingLookup)
		}
		return netip.Addr{}, status.Errorf(codes.NotFound, "%s: the core's DNS: %v", host, err)
	}
	for _, addr := range addresses {
		if addr = addr.Unmap(); pingSource(port, addr).IsValid() {
			return addr, nil
		}
	}
	if len(addresses) == 0 {
		return netip.Addr{}, status.Errorf(codes.NotFound, "%s: the core's DNS has no address for it", host)
	}
	// none of a family the port carries: said for the first, with its family
	return addresses[0].Unmap(), nil
}

// pingSource is the source of the requests to a destination: the port's own address of the family where it has one,
// loopback where the port takes any (an unspecified address: it answers to the request's source, whatever it is);
// none where the port carries no such family.
func pingSource(port tun.Port, destination netip.Addr) netip.Addr {
	source, source6 := port.PortAddresses()
	loopback := netip.AddrFrom4([4]byte{127, 0, 0, 1})
	if destination.Is6() {
		source, loopback = source6, netip.IPv6Loopback()
	}
	if source.IsValid() && source.IsUnspecified() {
		return loopback
	}
	return source
}

func family(a netip.Addr) string {
	if a.Is6() {
		return "IPv6"
	}
	return "IPv4"
}

// hasTUN: the running core has a TUN (VPN mode).
func hasTUN(core context.Context) bool {
	manager := service.FromContext[adapter.InboundManager](core)
	if manager == nil {
		return false
	}
	return slices.ContainsFunc(manager.Inbounds(), func(in adapter.Inbound) bool { return in.Type() == C.TypeTun })
}

// pingAnswered is an answer to one of a run's requests, and when it came.
type pingAnswered struct {
	echoAnswer
	at time.Time
}

// pingReturn is a run's return path on the port (tun.Return): of the packets the port gives back it takes the
// answers to the run's own requests, those for its source that carry its id about its destination, and leaves every
// other to the paths after it (the TUN's).
type pingReturn struct {
	source, destination netip.Addr
	id                  uint16
	answers             chan pingAnswered
	closed              atomic.Bool
}

func (r *pingReturn) ReturnHeadroom() int { return 0 }

// ReturnPackets is called by the port, from its own goroutines: the packets are the port's and are not kept.
func (r *pingReturn) ReturnPackets(packets [][]byte) [][]byte {
	if r.closed.Load() {
		return packets
	}
	now := time.Now()
	left := packets[:0]
	for _, packet := range packets {
		answer, ok := parseAnswer(packet)
		if !ok || answer.to != r.source || answer.id != r.id || answer.asked != r.destination {
			left = append(left, packet)
			continue
		}
		select {
		case r.answers <- pingAnswered{answer, now}:
		default:
			// more answers than the run reads: this one is lost to it, as on a full socket
		}
	}
	return left
}
