package nikoservice

import (
	"context"
	"net/netip"
	"time"

	"libcore/nikopb"
	"libcore/nikotrace"

	"github.com/sagernet/sing-box/adapter"
	C "github.com/sagernet/sing-box/constant"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Trace: the way beyond the node, hop by hop (API 14), as mtr's report and with what Ping has: echo requests of the
// daemon's own through the ICMP port of the profile's outbound, with no TUN and no privileges. A probe is an echo
// request with a hop limit: the router where the limit runs out answers "time exceeded", and so names itself; the
// destination answers the first probe that reaches it. A round probes each hop once, the hops one after another at
// the plan's rate; the rounds give each hop its loss and its times (nikotrace keeps the table).
//
// What a hop is depends on who sends the echo (TraceStart.Node):
//   - a naive node sends it itself, with the hop limit the core's port read out of the request's header
//     (common/nikoicmp: 1 to nodeMaxTTL, icmp-v1 §3). The limit 1 ends at the node's gateway: hop 1. The node is no
//     router on that way and never answers "time exceeded"; hop 0 is timed by an echo to loopback each round, which
//     the node refuses at once ("prohibited", icmp-v1 §2: an address that is not public) without sending anything:
//     the round trip of the tunnel and of the node's answer, nothing behind it;
//   - a tunnel of whole IP packets (WireGuard) carries the request as it is, and its far end routes it: the limit 1
//     ends there, which is hop 0, and hop n is the limit n+1;
//   - direct (a config of the user's own) sends from this computer: no node, hop 1 is the first router from here.
//
// The pace is the node's limits (icmp-v1 §3), which drop silently what is over them, so that it reads as loss: 30
// echoes a second of a user with a burst of 60, across all the user's streams; 64 echoes waiting for an answer on a
// stream, each forgotten after 5 s, answered or not. So a probe goes every 100 ms (the request may ask for 50), a
// probe that got no answer counts as waiting on the node for 5 s whatever the plan's timeout, and no probe goes
// while traceMaxWaiting wait: room is left for a ping of the user's on the same stream. One trace runs at a time.
//
// Before the rounds one probe of hop 0 goes and its answer is waited for: it opens what the first packet opens (the
// node's ICMP stream, a WireGuard handshake), which would otherwise be counted into the first round's times; a node
// with ICMP off ends the stream on it, and is said so after one timeout.

// The request's defaults and bounds (niko_service.proto's TraceRequest).
const (
	traceHops       = 30
	traceMaxHops    = 254
	traceCycles     = 10
	traceMaxCycles  = 100
	traceMaxProbes  = 3000
	traceRate       = 10
	traceMaxRate    = 20
	traceMaxTimeout = 5 * time.Second
	// traceMaxWaiting probes at most wait for an answer, each for traceHeld on the node
	traceMaxWaiting = 48
	traceHeld       = 5 * time.Second
)

// tracePlan is a request with its defaults.
type tracePlan struct {
	host            string
	maxHops, cycles int
	// interval is between the starts of two rounds, gap between two probes
	interval, gap, timeout time.Duration
	size                   int
}

func planTrace(request *nikopb.TraceRequest) (tracePlan, error) {
	// the host, the size and the interval are Ping's, with its words
	base, err := planPing(&nikopb.PingRequest{Host: request.Host, Size: request.Size, IntervalMs: request.IntervalMs})
	plan := tracePlan{host: base.host, maxHops: traceHops, cycles: traceCycles, interval: base.interval,
		gap: time.Second / traceRate, timeout: pingTimeout, size: base.size}
	if err != nil {
		return plan, err
	}
	if request.MaxHops > traceMaxHops {
		return plan, status.Errorf(codes.InvalidArgument, "max hops %d: %d at most", request.MaxHops, traceMaxHops)
	}
	if request.MaxHops > 0 {
		plan.maxHops = int(request.MaxHops)
	}
	if request.Cycles > traceMaxCycles {
		return plan, status.Errorf(codes.InvalidArgument, "cycles %d: %d at most", request.Cycles, traceMaxCycles)
	}
	if request.Cycles > 0 {
		plan.cycles = int(request.Cycles)
	}
	if plan.maxHops*plan.cycles > traceMaxProbes {
		return plan, status.Errorf(codes.InvalidArgument, "%d hops in %d cycles: %d probes at most", plan.maxHops,
			plan.cycles, traceMaxProbes)
	}
	if request.TimeoutMs > 0 {
		plan.timeout = time.Duration(request.TimeoutMs) * time.Millisecond
		if plan.timeout < pingMinTimeout || plan.timeout > traceMaxTimeout {
			return plan, status.Errorf(codes.InvalidArgument, "timeout %v: from %v to %v", plan.timeout, pingMinTimeout,
				traceMaxTimeout)
		}
	}
	if request.Rate > traceMaxRate {
		return plan, status.Errorf(codes.InvalidArgument, "rate %d: %d probes a second at most (a node drops what is "+
			"over its limits, which reads as loss)", request.Rate, traceMaxRate)
	}
	if request.Rate > 0 {
		plan.gap = time.Second / time.Duration(request.Rate)
	}
	return plan, nil
}

func (s *server) Trace(request *nikopb.TraceRequest, stream grpc.ServerStreamingServer[nikopb.TraceReply]) error {
	plan, err := planTrace(request)
	if err != nil {
		return err
	}
	if !s.tracing.CompareAndSwap(false, true) {
		return status.Error(codes.Aborted, "a trace runs already")
	}
	released := false
	release := func() {
		if !released {
			released = true
			s.tracing.Store(false)
		}
	}
	defer release()
	var wait func()
	err = s.throughCore(stream.Context(), "trace", func(run context.Context) error {
		send, finish, writer := bufferedSend(run, stream.Send)
		wait = writer
		return finish(trace(run, plan, send))
	})
	// the core is let go and the next trace may start: the stream is left once its writer is done, which a client
	// that stopped reading delays and nothing else
	release()
	if wait != nil {
		wait()
	}
	return err
}

// traceNode is how the profile's outbound shows its node.
func traceNode(outbound adapter.Outbound) nikopb.TraceStart_Node {
	switch {
	case nodeSends(outbound):
		return nikopb.TraceStart_NODE_SENDS
	case outbound.Type() == C.TypeDirect || outbound.Type() == C.TypeBridge:
		return nikopb.TraceStart_NODE_NONE
	}
	return nikopb.TraceStart_NODE_ROUTES
}

// trace runs a plan against the running core: start, each probe's outcome, the summary, to send.
func trace(ctx context.Context, plan tracePlan, send func(*nikopb.TraceReply) error) error {
	path, err := openEchoPath(ctx, plan.host, plan.size, func(path *echoPath) error {
		if !nodeSends(path.outbound) {
			return nil
		}
		if plan.maxHops > nodeMaxTTL {
			return status.Errorf(codes.InvalidArgument, "max hops %d: the node of the outbound %s (%s) sends an echo "+
				"with a hop limit of %d at most", plan.maxHops, path.outbound.Tag(), path.outbound.Type(), nodeMaxTTL)
		}
		// the node answers a longer echo with "too big" itself and sends nothing, and the core's port does so before
		// the echo leaves: no hop would be reached
		if plan.size > nodeMaxPayload {
			return status.Errorf(codes.InvalidArgument, "size %d: the node of the outbound %s (%s) takes %d bytes of data at "+
				"most in an echo", plan.size, path.outbound.Tag(), path.outbound.Type(), nodeMaxPayload)
		}
		// hop 0's echo, which the node refuses
		path.also = netip.AddrFrom4([4]byte{127, 0, 0, 1})
		if path.destination.Is6() {
			path.also = netip.IPv6Loopback()
		}
		return nil
	})
	if err != nil {
		return err
	}
	defer path.close()
	start := &nikopb.TraceStart{Address: path.destination.String(), Outbound: path.outbound.Tag(),
		OutboundType: path.outbound.Type(), Size: uint32(plan.size), MaxHops: uint32(plan.maxHops),
		Cycles: uint32(plan.cycles), Node: traceNode(path.outbound)}
	if err = send(&nikopb.TraceReply{Start: start}); err != nil {
		return err
	}
	// a node pings public addresses alone (icmp-v1 §3): said before any probe, which would spend the user's tokens
	// on the node for nothing
	if start.Node == nikopb.TraceStart_NODE_SENDS && !nodePublic(path.destination) {
		return send(&nikopb.TraceReply{Summary: &nikopb.TraceSummary{End: nikopb.TraceSummary_END_PROHIBITED}})
	}
	// the first hop, and what its hop limit is more than its number
	first, ahead := 1, 0
	if start.Node == nikopb.TraceStart_NODE_ROUTES {
		first, ahead = 0, 1
	}
	nodeRefuses := start.Node == nikopb.TraceStart_NODE_SENDS
	table := nikotrace.New(start)
	data := make([]byte, plan.size)
	for i := range data {
		data[i] = byte(i)
	}

	type probe struct {
		hop, cycle int
		// refused: hop 0 of a node that sends the echoes itself, the echo to loopback
		refused bool
		// warm: the probe before the rounds, which is not counted
		warm           bool
		sent, deadline time.Time
	}
	// the probes waiting for their answers, by the seq on the wire, in the order sent: the first one's deadline is
	// the nearest; held are those the node may still keep, with the time it forgets each
	waiting := map[uint16]*probe{}
	var order []uint16
	held := map[uint16]time.Time{}
	var sent uint32
	var lastSent time.Time
	answered := false
	launch := func(p *probe) error {
		wire := path.firstSeq + uint16(sent)
		sent++
		lastSent = time.Now()
		p.sent, p.deadline = lastSent, lastSent.Add(plan.timeout)
		waiting[wire] = p
		order = append(order, wire)
		held[wire] = lastSent.Add(traceHeld)
		to, limit := path.destination, uint8(p.hop+ahead)
		if p.refused {
			to, limit = path.also, echoTTL
		}
		if err := path.port.WritePackets([][]byte{echoRequest(path.source, to, limit, path.id, wire, data)}); err != nil {
			return status.Errorf(codes.Unavailable, "the outbound %s (%s) took no packet: %v", path.outbound.Tag(),
				path.outbound.Type(), err)
		}
		return nil
	}
	// said counts an outcome and sends it; one past the hop that ended the way is neither, and once that hop is
	// known the probes past it are waited for no longer
	said := func(reply *nikopb.TraceProbe) error {
		if !table.Add(reply) {
			return nil
		}
		if end, _, known := table.End(); known {
			for wire, p := range waiting {
				if !p.refused && !p.warm && p.hop > end {
					delete(waiting, wire)
				}
			}
		}
		return send(&nikopb.TraceReply{Probe: reply})
	}

	round, hop, refusedSent := 1, first, !nodeRefuses
	roundStart := time.Now()
	sending, blocked := true, false
	nextSend := time.NewTimer(time.Hour)
	defer nextSend.Stop()
	nextDeadline := time.NewTimer(time.Hour)
	defer nextDeadline.Stop()
	// afterGap schedules the next probe: not before at, and not within the gap of the last one
	afterGap := func(at time.Time) {
		if next := lastSent.Add(plan.gap); next.After(at) {
			at = next
		}
		nextSend.Reset(max(time.Until(at), 0))
	}
	if start.Node == nikopb.TraceStart_NODE_NONE {
		afterGap(roundStart)
	} else if err = launch(&probe{hop: 0, refused: nodeRefuses, warm: true}); err != nil {
		return err
	}
	for sending || len(waiting) > 0 {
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
			now := time.Now()
			var next *probe
			switch {
			case !sending:
				continue
			case !refusedSent:
				next = &probe{cycle: round, refused: true}
			case hop <= plan.maxHops && table.Probe(hop):
				next = &probe{hop: hop, cycle: round}
			}
			if next == nil {
				// the round is over
				// what the node itself said of the address ends the way at hop 0: no round shows more
				if round++; round > plan.cycles || (nodeRefuses && endHop0(table)) {
					sending = false
					continue
				}
				hop, refusedSent = first, !nodeRefuses
				if roundStart = roundStart.Add(plan.interval); roundStart.Before(now) {
					roundStart = now
				}
				afterGap(roundStart)
				continue
			}
			for wire, until := range held {
				if !until.After(now) {
					delete(held, wire)
				}
			}
			if len(held) >= traceMaxWaiting {
				// no room on the node: until it forgets the oldest, or an answer comes
				var oldest time.Time
				for _, until := range held {
					if oldest.IsZero() || until.Before(oldest) {
						oldest = until
					}
				}
				blocked = true
				nextSend.Reset(max(time.Until(oldest), 0))
				continue
			}
			if err = launch(next); err != nil {
				return err
			}
			if next.refused {
				refusedSent = true
			} else {
				hop++
			}
			nextSend.Reset(plan.gap)
		case got := <-path.answers.answers:
			asked := waiting[got.seq]
			if asked == nil {
				// an answer after its timeout, a second one, or one past the hop that ended the way: the node keeps
				// its echo no longer
				if _, isHeld := held[got.seq]; isHeld {
					delete(held, got.seq)
					if blocked {
						blocked = false
						afterGap(time.Now())
					}
				}
				continue
			}
			if want := path.destination; (asked.refused && got.asked != path.also) || (!asked.refused && got.asked != want) {
				// about the other address than this probe's
				continue
			}
			delete(waiting, got.seq)
			delete(held, got.seq)
			if blocked {
				blocked = false
				afterGap(time.Now())
			}
			answered = true
			if asked.warm {
				roundStart = time.Now()
				afterGap(roundStart)
				continue
			}
			if err = said(&nikopb.TraceProbe{Hop: uint32(asked.hop), Cycle: uint32(asked.cycle), Outcome: got.outcome,
				From: got.from.String(), RttUs: got.at.Sub(asked.sent).Microseconds(), Code: uint32(got.code),
				Mtu: got.mtu}); err != nil {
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
					if late.warm {
						roundStart = now
						afterGap(roundStart)
					} else if err = said(&nikopb.TraceProbe{Hop: uint32(late.hop), Cycle: uint32(late.cycle),
						Outcome: nikopb.PingProbe_TIMEOUT}); err != nil {
						return err
					}
				}
				order = order[1:]
			}
			// nothing ever came and the port is no longer there
			if !answered {
				if err = path.refusedByNode(); err != nil {
					return err
				}
			}
		}
	}
	return send(&nikopb.TraceReply{Summary: table.Summary(sent)})
}

// endHop0: the way ends at the node (it said "unreachable" or "too big" of the address itself).
func endHop0(table *nikotrace.Table) bool {
	hop, _, known := table.End()
	return known && hop == 0
}

// notPublic are the prefixes beside the private ranges that a raycontrol node does not ping (naive.Public, icmp-v1
// §3: IPv6 that carries IPv4, "this network", protocol assignments, benchmarking, reserved, the cloud's own).
var notPublic = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("168.63.129.16/32")}

// nodePublic: a raycontrol node sends an echo to this address (a public unicast one; the node's own addresses it
// refuses too, which only it knows: it answers "prohibited" for them).
func nodePublic(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	for _, prefix := range notPublic {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}
