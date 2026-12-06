package nikoservice

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"libcore/nikopb"

	"github.com/sagernet/sing-box/adapter"
	C "github.com/sagernet/sing-box/constant"

	"google.golang.org/grpc/codes"
)

// The addresses a trace of the tests goes to (documentation ones) and the routers on their ways.
var (
	traceFar     = netip.MustParseAddr("203.0.113.20")
	traceFar6    = netip.MustParseAddr("2001:db8::20")
	traceCut     = netip.MustParseAddr("203.0.113.21")
	traceRouters = []netip.Addr{netip.MustParseAddr("198.51.100.11"), netip.MustParseAddr("198.51.100.12"),
		netip.MustParseAddr("198.51.100.13"), netip.MustParseAddr("198.51.100.14")}
	traceRouters6 = []netip.Addr{netip.MustParseAddr("2001:db8:ffff::1"), netip.MustParseAddr("2001:db8:ffff::2")}
)

// traceWays: traceFar is five hops from the node, the second router keeps silent and the third hop is two routers
// in turn; traceFar6 is three hops away; traceCut's second router says the host is unreachable.
func traceWays() map[netip.Addr][][]netip.Addr {
	return map[netip.Addr][][]netip.Addr{
		traceFar:  {{traceRouters[0]}, {}, {traceRouters[1], traceRouters[2]}, {traceRouters[3]}},
		traceFar6: {{traceRouters6[0]}, {traceRouters6[1]}},
		traceCut:  {{traceRouters[0]}},
	}
}

// traced is a run of Trace as its stream gave it.
type traced struct {
	start   *nikopb.TraceStart
	probes  []*nikopb.TraceProbe
	summary *nikopb.TraceSummary
}

func runTrace(t *testing.T, client nikopb.NikoServiceClient, request *nikopb.TraceRequest) (traced, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	stream, err := client.Trace(ctx, request)
	if err != nil {
		return traced{}, err
	}
	var run traced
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

// addresses are a hop's routers, sorted.
func addresses(hop *nikopb.TraceHop) []string {
	var list []string
	for _, router := range hop.Routers {
		list = append(list, router.Address)
	}
	slices.Sort(list)
	return list
}

// A whole trace through a profile whose node sends the echoes: hop 0 is the node's own answer through the tunnel,
// then the routers by the hop limit their probes ended at (a silent one, a hop of two in turn), then the
// destination, where the rounds stop.
func TestTrace(t *testing.T) {
	node := &icmpNode{ways: traceWays()}
	core, _ := pingCore(t, node, nodeOutbounds)
	client := serve(t, pingServer(core))
	const cycles = 4
	run, err := runTrace(t, client, &nikopb.TraceRequest{Host: traceFar.String(), MaxHops: 10, Cycles: cycles, Rate: 20,
		IntervalMs: 100, TimeoutMs: 300})
	if err != nil {
		t.Fatal(err)
	}
	if s := run.start; s == nil || s.Address != traceFar.String() || s.Outbound != "proxy" || s.OutboundType != typeICMPNode ||
		s.Size != 56 || s.MaxHops != 10 || s.Cycles != cycles || s.Node != nikopb.TraceStart_NODE_SENDS {
		t.Fatalf("start: %v", run.start)
	}
	s := run.summary
	if s == nil || s.End != nikopb.TraceSummary_END_DESTINATION || s.FirstLimitReached || len(s.Hops) != 6 {
		t.Fatalf("summary: %v", s)
	}
	// the warm-up, then a round's hop 0 and five hops; a probe past the destination only where its answer was late
	if s.Sent < 1+cycles*6 || s.Sent > 1+cycles*6+5 {
		t.Fatalf("%d probes sent", s.Sent)
	}
	for i, hop := range s.Hops {
		if hop.Hop != uint32(i) || hop.Sent != cycles {
			t.Fatalf("hop %d: %v", i, hop)
		}
		if i == 2 {
			if hop.Answered != 0 || len(hop.Routers) != 0 || hop.AvgUs != 0 || hop.LastUs != 0 {
				t.Fatalf("the silent hop: %v", hop)
			}
			continue
		}
		// the node answers 20 ms after it read the echo
		if hop.Answered != cycles || hop.BestUs < 20000 || hop.BestUs > hop.AvgUs || hop.AvgUs > hop.WorstUs ||
			hop.WorstUs > 5000000 || hop.LastUs < hop.BestUs || hop.LastUs > hop.WorstUs || hop.StddevUs < 0 {
			t.Fatalf("hop %d: %v", i, hop)
		}
	}
	// the node shows no address; a hop of two routers shows both, each with its answers
	if len(s.Hops[0].Routers) != 0 {
		t.Fatalf("hop 0: %v", s.Hops[0])
	}
	for hop, want := range map[int][]string{1: {traceRouters[0].String()}, 3: {traceRouters[1].String(), traceRouters[2].String()},
		4: {traceRouters[3].String()}, 5: {traceFar.String()}} {
		if got := addresses(s.Hops[hop]); !slices.Equal(got, want) {
			t.Errorf("hop %d: answered by %v, want %v", hop, got, want)
		}
		for _, router := range s.Hops[hop].Routers {
			outcome, answers := nikopb.PingProbe_TIME_EXCEEDED, uint32(cycles)
			if hop == 5 {
				outcome = nikopb.PingProbe_REPLY
			}
			if hop == 3 {
				answers = cycles / 2
			}
			if router.Outcome != outcome || router.Answers != answers {
				t.Errorf("hop %d: %v", hop, router)
			}
		}
	}
	// each probe counted was said as it came, none past the destination; hop 0's is the node's refusal
	if len(run.probes) != cycles*6 {
		t.Fatalf("%d probes said", len(run.probes))
	}
	perCycle := map[uint32]int{}
	for _, probe := range run.probes {
		perCycle[probe.Cycle]++
		switch {
		case probe.Hop > 5 || probe.Cycle < 1 || probe.Cycle > cycles:
			t.Errorf("%v", probe)
		case probe.Hop == 0 && (probe.Outcome != nikopb.PingProbe_UNREACHABLE || probe.From != "127.0.0.1" || probe.Code != 13):
			t.Errorf("hop 0: %v", probe)
		case probe.Hop == 2 && probe.Outcome != nikopb.PingProbe_TIMEOUT:
			t.Errorf("the silent hop: %v", probe)
		case probe.Hop == 5 && (probe.Outcome != nikopb.PingProbe_REPLY || probe.From != traceFar.String()):
			t.Errorf("the destination: %v", probe)
		}
	}
	for cycle := uint32(1); cycle <= cycles; cycle++ {
		if perCycle[cycle] != 6 {
			t.Errorf("cycle %d: %d probes", cycle, perCycle[cycle])
		}
	}
	// what the node read: the warm-up with its own limit first, each hop's limit once a round, none above those
	// asked; one stream
	limits := node.limitsSeen()
	if len(limits) != int(s.Sent) || limits[0] != 64 || node.streams.Load() != 1 {
		t.Fatalf("the node read %d echoes on %d streams, the first with the limit %d", len(limits), node.streams.Load(), limits[0])
	}
	seen := map[uint8]int{}
	for _, limit := range limits {
		seen[limit]++
	}
	for limit, times := range seen {
		if (limit >= 1 && limit <= 5 && times != cycles) || (limit > 10 && limit != 64) || (limit == 64 && times != cycles+1) {
			t.Errorf("the hop limit %d came %d times", limit, times)
		}
	}

	// IPv6: the hop limit, hop 0 by an echo to ::1
	run, err = runTrace(t, client, &nikopb.TraceRequest{Host: traceFar6.String(), Cycles: 2, Rate: 20, IntervalMs: 100, TimeoutMs: 300})
	if err != nil || run.summary == nil || run.summary.End != nikopb.TraceSummary_END_DESTINATION || len(run.summary.Hops) != 4 {
		t.Fatalf("IPv6: %+v %v", run, err)
	}
	for hop, want := range map[int][]string{0: nil, 1: {traceRouters6[0].String()}, 2: {traceRouters6[1].String()}, 3: {traceFar6.String()}} {
		if got := run.summary.Hops[hop]; !slices.Equal(addresses(got), want) || got.Sent != 2 || got.Answered != 2 {
			t.Errorf("IPv6 hop %d: %v", hop, got)
		}
	}
	for _, probe := range run.probes {
		if probe.Hop == 0 && (probe.Outcome != nikopb.PingProbe_UNREACHABLE || probe.From != "::1" || probe.Code != 1) {
			t.Errorf("IPv6 hop 0: %v", probe)
		}
	}
}

// How a way ends: a destination that keeps silent (the rounds stop probing behind the hops that never answered), the
// node's own address, a router that says unreachable or too big, and a destination at the first hop.
func TestTraceEnds(t *testing.T) {
	node := &icmpNode{ways: traceWays()}
	core, _ := pingCore(t, node, nodeOutbounds)
	client := serve(t, pingServer(core))
	trace := func(host string) traced {
		t.Helper()
		run, err := runTrace(t, client, &nikopb.TraceRequest{Host: host, MaxHops: 8, Cycles: 2, Rate: 20, IntervalMs: 100,
			TimeoutMs: 200})
		if err != nil || run.start == nil || run.summary == nil {
			t.Fatalf("%s: %+v %v", host, run, err)
		}
		if hop := run.summary.Hops[0]; hop.Hop != 0 || hop.Sent != 2 || hop.Answered != 2 || len(hop.Routers) != 0 {
			t.Fatalf("%s: hop 0: %v", host, hop)
		}
		return run
	}

	// nobody answers: every hop once, then the first five alone; the table shows those
	run := trace(pingSilent.String())
	if s := run.summary; s.End != nikopb.TraceSummary_END_NONE || len(s.Hops) != 6 || s.Sent != 1+2+8+5 || s.FirstLimitReached {
		t.Fatalf("silent: %v", s)
	}
	for _, hop := range run.summary.Hops[1:] {
		if hop.Sent != 2 || hop.Answered != 0 || len(hop.Routers) != 0 || hop.AvgUs != 0 {
			t.Fatalf("silent: %v", hop)
		}
	}

	// the node's own address, a public one: the node says "prohibited" of it itself, for every hop limit, which ends
	// the way at the node after the first round (an address that is not public is refused before any probe:
	// TestPingNotPublic)
	own, err := runTrace(t, client, &nikopb.TraceRequest{Host: pingNodeOwn.String(), MaxHops: 8, Cycles: 3, Rate: 20,
		IntervalMs: 100, TimeoutMs: 200})
	if err != nil || own.start == nil || own.summary == nil {
		t.Fatalf("the node's own: %+v %v", own, err)
	}
	// one round: the probe before it, hop 0's and hop 1's, which the node's own answer ends at hop 0
	if s := own.summary; s.End != nikopb.TraceSummary_END_UNREACHABLE || s.Sent != 3 || len(s.Hops) != 1 ||
		len(s.Hops[0].Routers) != 1 || s.Hops[0].Routers[0].Address != pingNodeOwn.String() || s.Hops[0].Routers[0].Code != 13 {
		t.Fatalf("the node's own: %v", s)
	}

	// the second router says the host is unreachable: the way ends there, with its code
	run = trace(traceCut.String())
	if s := run.summary; s.End != nikopb.TraceSummary_END_UNREACHABLE || len(s.Hops) != 3 ||
		!slices.Equal(addresses(s.Hops[1]), []string{traceRouters[0].String()}) || len(s.Hops[2].Routers) != 1 {
		t.Fatalf("unreachable: %v", s)
	}
	if router := run.summary.Hops[2].Routers[0]; router.Address != traceRouters[1].String() ||
		router.Outcome != nikopb.PingProbe_UNREACHABLE || router.Code != 1 || router.Answers != 2 {
		t.Fatalf("unreachable: %v", router)
	}

	// too big for the first router: with the MTU it said
	run = trace(pingNarrow.String())
	if s := run.summary; s.End != nikopb.TraceSummary_END_TOO_BIG || len(s.Hops) != 2 || len(s.Hops[1].Routers) != 1 {
		t.Fatalf("too big: %v", s)
	}
	if router := run.summary.Hops[1].Routers[0]; router.Address != pingRouter.String() ||
		router.Outcome != nikopb.PingProbe_TOO_BIG || router.Mtu != 1400 {
		t.Fatalf("too big: %v", router)
	}

	// a destination that answers the smallest hop limit (by name: the core's DNS): said, as a node that does not
	// pass the limit on would look the same
	run = trace("ping.example.test")
	if s := run.summary; run.start.Address != pingAnswers.String() || s.End != nikopb.TraceSummary_END_DESTINATION ||
		len(s.Hops) != 2 || !s.FirstLimitReached || !slices.Equal(addresses(s.Hops[1]), []string{pingAnswers.String()}) {
		t.Fatalf("at the first hop: %v", s)
	}
}

// What a trace and a ping may not ask; a hop limit above the node's 64 is refused where the node sends the echoes.
func TestTraceBounds(t *testing.T) {
	node := &icmpNode{ways: traceWays()}
	core, _ := pingCore(t, node, nodeOutbounds)
	client := serve(t, pingServer(core))
	huge := uint32(pingMaxSize + 1)
	for _, request := range []*nikopb.TraceRequest{{}, {Host: "a b"}, {Host: "x.test", MaxHops: traceMaxHops + 1},
		{Host: "x.test", Cycles: traceMaxCycles + 1}, {Host: "x.test", MaxHops: 64, Cycles: 100},
		{Host: "x.test", IntervalMs: 99}, {Host: "x.test", IntervalMs: 60001}, {Host: "x.test", TimeoutMs: 99},
		{Host: "x.test", TimeoutMs: 5001}, {Host: "x.test", Rate: traceMaxRate + 1}, {Host: "x.test", Size: &huge}} {
		if _, err := runTrace(t, client, request); code(err) != codes.InvalidArgument {
			t.Errorf("%v: %v", request, err)
		}
	}
	if plan, err := planTrace(&nikopb.TraceRequest{Host: "x.test"}); err != nil || plan.maxHops != 30 || plan.cycles != 10 ||
		plan.interval != time.Second || plan.gap != 100*time.Millisecond || plan.timeout != 5*time.Second || plan.size != 56 {
		t.Fatalf("the defaults: %+v %v", plan, err)
	}
	if plan, err := planTrace(&nikopb.TraceRequest{Host: "x.test", Rate: traceMaxRate, MaxHops: 30, Cycles: 100}); err != nil ||
		plan.gap != 50*time.Millisecond {
		t.Fatalf("the fastest: %+v %v", plan, err)
	}
	_, err := runTrace(t, client, &nikopb.TraceRequest{Host: traceFar.String(), MaxHops: 65, Cycles: 1})
	if code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "hop limit of 64 at most") {
		t.Fatalf("65 hops through a node: %v", err)
	}
	if _, err = runPing(t, client, &nikopb.PingRequest{Host: traceFar.String(), Ttl: 65}); code(err) != codes.InvalidArgument ||
		!strings.Contains(err.Error(), "sends an echo with 64 at most") {
		t.Fatalf("a ping with the TTL 65 through a node: %v", err)
	}
	if _, err = runPing(t, client, &nikopb.PingRequest{Host: traceFar.String(), Ttl: 256}); code(err) != codes.InvalidArgument {
		t.Fatalf("a ping with the TTL 256: %v", err)
	}
	if node.echoes.Load() != 0 {
		t.Fatalf("%d echoes sent", node.echoes.Load())
	}
}

// Ping with a TTL of the caller's is one probe of a trace: the router where it ends answers, or the destination.
func TestPingTTL(t *testing.T) {
	node := &icmpNode{ways: traceWays()}
	core, _ := pingCore(t, node, nodeOutbounds)
	client := serve(t, pingServer(core))
	for _, c := range []struct {
		ttl     uint32
		outcome nikopb.PingProbe_Outcome
		from    netip.Addr
	}{{1, nikopb.PingProbe_TIME_EXCEEDED, traceRouters[0]}, {4, nikopb.PingProbe_TIME_EXCEEDED, traceRouters[3]},
		{5, nikopb.PingProbe_REPLY, traceFar}, {0, nikopb.PingProbe_REPLY, traceFar}} {
		run, err := runPing(t, client, &nikopb.PingRequest{Host: traceFar.String(), Count: 1, Ttl: c.ttl})
		if err != nil || len(run.probes) != 1 || run.probes[0].Outcome != c.outcome || run.probes[0].From != c.from.String() {
			t.Fatalf("TTL %d: %+v %v", c.ttl, run, err)
		}
		// none asked is 64
		want := c.ttl
		if want == 0 {
			want = 64
		}
		if run.start.Ttl != want {
			t.Fatalf("TTL %d: started with %d", c.ttl, run.start.Ttl)
		}
	}
	if limits := node.limitsSeen(); !slices.Equal(limits, []uint8{1, 4, 5, 64}) {
		t.Fatalf("the node read the hop limits %v", limits)
	}
}

// A node with ICMP off ends the stream on the probe before the rounds: said as its refusal after that one timeout,
// with no table of hops that never were; and at once while the core keeps the port closed.
func TestTraceRefused(t *testing.T) {
	node := &icmpNode{refuse: true}
	core, _ := pingCore(t, node, nodeOutbounds)
	client := serve(t, pingServer(core))
	run, err := runTrace(t, client, &nikopb.TraceRequest{Host: pingAnswers.String(), TimeoutMs: 300})
	if code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "refused by its node") {
		t.Fatalf("refused: %+v %v", run, err)
	}
	if run.start == nil || run.summary != nil || len(run.probes) != 0 {
		t.Fatalf("refused: %+v", run)
	}
	if _, err = runTrace(t, client, &nikopb.TraceRequest{Host: pingAnswers.String()}); code(err) != codes.FailedPrecondition ||
		!strings.Contains(err.Error(), "does not take an echo") {
		t.Fatalf("while refused: %v", err)
	}
	// a profile without ICMP: Ping's words, nothing sent
	core, _ = pingCore(t, &icmpNode{}, `[{"type": "socks", "tag": "proxy", "server": "192.0.2.1", "server_port": 1080}]`)
	if _, err = runTrace(t, serve(t, pingServer(core)), &nikopb.TraceRequest{Host: pingAnswers.String()}); code(err) != codes.FailedPrecondition ||
		!strings.Contains(err.Error(), "no ICMP through this profile: its outbound proxy (socks) carries none") {
		t.Fatalf("no ICMP: %v", err)
	}
	if _, err = runTrace(t, serve(t, &server{}), &nikopb.TraceRequest{Host: pingAnswers.String()}); code(err) != codes.FailedPrecondition {
		t.Fatalf("no core: %v", err)
	}
}

// One trace runs at a time; it ends with its caller and with the core (ABORTED), and the next one may run.
func TestTraceOneAtATime(t *testing.T) {
	node := &icmpNode{}
	core, stopCore := pingCore(t, node, nodeOutbounds)
	client := serve(t, pingServer(core))
	long := &nikopb.TraceRequest{Host: pingSilent.String(), Cycles: 100, TimeoutMs: 5000}
	started := func(ctx context.Context) nikopb.NikoService_TraceClient {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			stream, err := client.Trace(ctx, long)
			if err != nil {
				t.Fatal(err)
			}
			reply, err := stream.Recv()
			if err == nil && reply.Start != nil {
				return stream
			}
			// the trace before this one is still on its way out
			if code(err) != codes.Aborted || time.Now().After(deadline) {
				t.Fatalf("%v %v", reply, err)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	stream := started(ctx)
	if _, err := runTrace(t, client, long); code(err) != codes.Aborted || !strings.Contains(err.Error(), "a trace runs already") {
		t.Fatalf("a second trace: %v", err)
	}
	// a ping beside the trace is another matter
	if run, err := runPing(t, client, &nikopb.PingRequest{Host: pingAnswers.String(), Count: 1}); err != nil || run.summary.Received != 1 {
		t.Fatalf("a ping beside a trace: %+v %v", run, err)
	}
	cancel()
	for {
		if _, err := stream.Recv(); err != nil {
			if code(err) != codes.Canceled {
				t.Fatalf("a caller gone: %v", err)
			}
			break
		}
	}
	stream = started(context.Background())
	began := time.Now()
	stopCore()
	for {
		if _, err := stream.Recv(); err != nil {
			if code(err) != codes.Aborted || !strings.Contains(err.Error(), "the core stopped during the trace") ||
				time.Since(began) > 2*time.Second {
				t.Fatalf("a core stopped: %v after %v", err, time.Since(began))
			}
			break
		}
	}
}

// The pace is the node's limits, which drop silently what is over them (icmp-v1 §3): the probes go one by one, no
// two closer than the rate allows, and while traceMaxWaiting of them may still wait on the node (each for traceHeld,
// answered or not) the next one is not sent.
func TestTracePace(t *testing.T) {
	t.Parallel()
	node := &icmpNode{}
	core, _ := pingCore(t, node, nodeOutbounds)
	client := serve(t, pingServer(core))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// nobody answers but the node itself for hop 0: every hop's probe is kept by the node for its 5 s
	stream, err := client.Trace(ctx, &nikopb.TraceRequest{Host: pingSilent.String(), MaxHops: 64, Cycles: 1, Rate: traceMaxRate})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			if _, err := stream.Recv(); err != nil {
				return
			}
		}
	}()
	// the probes of the hops (not hop 0's, the echo to loopback), as the node sees them: until the one after
	// traceMaxWaiting came
	var hops []time.Time
	for deadline := time.Now().Add(traceHeld + 5*time.Second); len(hops) <= traceMaxWaiting; {
		if time.Now().After(deadline) {
			t.Fatalf("%d probes of the hops in %v", len(hops), traceHeld+5*time.Second)
		}
		time.Sleep(20 * time.Millisecond)
		hops = node.arrivalsSeen()
	}
	cancel()
	// the cap is 20 a second whatever is asked: a probe is never sent before its gap is over (a timer only runs late),
	// so the span of the first traceMaxWaiting is at least their gaps; 5 % less is the clocks' own, and a node asked
	// 26 times a second (1.8 s for these) would not pass
	gap := time.Second / 20
	if took, least := hops[traceMaxWaiting-1].Sub(hops[0]), time.Duration(traceMaxWaiting-1)*gap*95/100; took < least {
		t.Errorf("%d probes came within %v, the cap allows no less than %v", traceMaxWaiting, took, least)
	}
	for i := 1; i < traceMaxWaiting; i++ {
		if between := hops[i].Sub(hops[i-1]); between < gap/2 {
			t.Errorf("probes %d and %d came %v apart, the gap is %v", i, i+1, between, gap)
		}
	}
	// the first traceMaxWaiting go at the rate; the next waits until the node forgets the first
	if filled := hops[traceMaxWaiting-1].Sub(hops[0]); filled > traceHeld-time.Second {
		t.Fatalf("%d probes took %v", traceMaxWaiting, filled)
	}
	if waited := hops[traceMaxWaiting].Sub(hops[0]); waited < traceHeld-250*time.Millisecond {
		t.Fatalf("probe %d went %v after the first: the node still kept %d", traceMaxWaiting+1, waited, traceMaxWaiting)
	}
}

// A run's return path takes the answers to its own requests alone: about its destination (or the second address it
// asks), for its source, with its id; an answer or an error quoting another id, another source or another
// destination is left to the paths after it, as is whatever is no answer at all.
func TestPingReturn(t *testing.T) {
	source, other := netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("172.19.0.1")
	exceeded := func(source, destination netip.Addr, id, seq uint16, quoted int) []byte {
		request := echoRequest(source, destination, 1, id, seq, []byte("some data of the echo"))
		packet := echoRequest(traceRouters[0], source, echoTTL, 0, 0, make([]byte, quoted))
		packet[20] = icmp4TimeExceeded
		copy(packet[28:], request[:quoted])
		return packet
	}
	reply := func(from, to netip.Addr, id, seq uint16) []byte {
		packet := echoRequest(from, to, echoTTL, id, seq, nil)
		packet[20] = icmp4EchoReply
		return packet
	}
	path := &pingReturn{source: source, destination: traceFar, also: source, id: 77, answers: make(chan pingAnswered, 16)}
	for _, c := range []struct {
		name   string
		packet []byte
		taken  bool
		seq    uint16
	}{
		{"time exceeded quoting the whole request", exceeded(source, traceFar, 77, 5, 49), true, 5},
		// RFC 792: the header and 64 bits of the datagram's data, which is the echo's own header
		{"time exceeded quoting 8 bytes", exceeded(source, traceFar, 77, 6, 28), true, 6},
		{"time exceeded quoting 7 bytes", exceeded(source, traceFar, 77, 6, 27), false, 0},
		{"a quote of another id", exceeded(source, traceFar, 78, 7, 28), false, 0},
		{"a quote of another destination", exceeded(source, traceCut, 77, 8, 28), false, 0},
		{"a quote of another source", exceeded(other, traceFar, 77, 9, 28), false, 0},
		{"a quote about the second address", exceeded(source, source, 77, 10, 28), true, 10},
		{"the destination's reply", reply(traceFar, source, 77, 11), true, 11},
		{"a reply with another id", reply(traceFar, source, 78, 12), false, 0},
		{"a reply from elsewhere", reply(traceCut, source, 77, 13), false, 0},
		{"a reply for another", reply(traceFar, other, 77, 14), false, 0},
		{"a request", echoRequest(traceFar, source, echoTTL, 77, 15, nil), false, 0},
		{"nothing", nil, false, 0},
	} {
		left := path.ReturnPackets([][]byte{c.packet})
		if c.taken != (len(left) == 0) {
			t.Errorf("%s: taken %v", c.name, len(left) == 0)
			continue
		}
		if !c.taken {
			continue
		}
		select {
		case answer := <-path.answers:
			if answer.seq != c.seq || answer.id != 77 {
				t.Errorf("%s: %+v", c.name, answer)
			}
		default:
			t.Errorf("%s: taken and not given", c.name)
		}
	}
	// a path with no second address takes nothing about another address than its own
	path.also = netip.Addr{}
	if left := path.ReturnPackets([][]byte{exceeded(source, source, 77, 10, 28)}); len(left) != 1 {
		t.Fatal("an answer about another address taken")
	}
	// a closed path takes nothing
	path.closed.Store(true)
	if left := path.ReturnPackets([][]byte{reply(traceFar, source, 77, 11)}); len(left) != 1 {
		t.Fatal("a closed path took a packet")
	}
}

// answerSeeds are packets a port may give back: answers of every kind, in both families, whole.
func answerSeeds() [][]byte {
	source, source6 := netip.MustParseAddr("127.0.0.1"), netip.IPv6Loopback()
	request := echoRequest(source, traceFar, 3, 0x1234, 7, []byte("data"))
	request6 := echoRequest(source6, traceFar6, 3, 9, 300, []byte("six"))
	reply := echoRequest(traceFar, source, echoTTL, 0x1234, 7, []byte("data"))
	reply[20] = icmp4EchoReply
	reply6 := echoRequest(traceFar6, source6, echoTTL, 9, 300, []byte("six"))
	reply6[40] = icmp6EchoReply
	seeds := [][]byte{request, request6, reply, reply6}
	for _, kind := range [][2]byte{{icmp4TimeExceeded, 0}, {icmp4Unreachable, 1}, {icmp4Unreachable, icmp4FragNeeded}} {
		packet := echoRequest(traceRouters[0], source, echoTTL, 0, 1400, make([]byte, 28))
		packet[20], packet[21] = kind[0], kind[1]
		copy(packet[28:], request[:28])
		seeds = append(seeds, packet)
	}
	for _, kind := range []byte{icmp6TimeExceeded, icmp6Unreachable, icmp6TooBig} {
		packet := echoRequest(traceRouters6[0], source6, echoTTL, 0, 1280, make([]byte, 48))
		packet[40] = kind
		copy(packet[48:], request6[:48])
		seeds = append(seeds, packet)
	}
	// an IPv4 header with options, and a quote of one
	options := append([]byte{0x46, 0, 0, 36, 0, 0, 0x40, 0, 64, 1, 0, 0}, source.AsSlice()...)
	options = append(options, traceFar.AsSlice()...)
	options = append(options, 1, 1, 1, 0, icmp4EchoReply, 0, 0, 0, 0x12, 0x34, 0, 7)
	return append(seeds, options)
}

// checkAnswer reads any bytes as an answer: never a panic, and what is taken for an answer is a whole one.
func checkAnswer(t *testing.T, packet []byte) {
	answer, ok := parseAnswer(packet)
	if !ok {
		return
	}
	if !answer.from.IsValid() || !answer.to.IsValid() || !answer.asked.IsValid() || answer.from.Is4() != answer.to.Is4() ||
		answer.from.Is4() != answer.asked.Is4() || answer.outcome == nikopb.PingProbe_OUTCOME_UNSPECIFIED ||
		answer.outcome == nikopb.PingProbe_TIMEOUT || (answer.outcome == nikopb.PingProbe_REPLY && answer.bytes < icmpHeader) {
		t.Fatalf("% x taken for %+v", packet, answer)
	}
	// its own run's return path takes it, and gives the same
	path := &pingReturn{source: answer.to, destination: answer.asked, id: answer.id, answers: make(chan pingAnswered, 1)}
	if left := path.ReturnPackets([][]byte{packet}); len(left) != 0 {
		t.Fatalf("% x: an answer its own path left", packet)
	}
	if got := <-path.answers; got.echoAnswer != answer {
		t.Fatalf("% x: %+v, then %+v", packet, answer, got.echoAnswer)
	}
}

// Every parser of what a port gives back is safe on arbitrary bytes: here each answer cut at every length, with
// every byte changed and with its lengths overstated; FuzzParseAnswer for the rest.
func TestParseAnswerAnyBytes(t *testing.T) {
	for _, seed := range answerSeeds() {
		for cut := 0; cut <= len(seed); cut++ {
			checkAnswer(t, seed[:cut])
		}
		for i := range seed {
			for _, value := range []byte{0, 1, 4, 0x45, 0x4f, 0x60, 0xff, seed[i] ^ 0x80} {
				changed := append([]byte(nil), seed...)
				changed[i] = value
				checkAnswer(t, changed)
				checkAnswer(t, changed[:len(changed)-1])
			}
		}
		long := append([]byte(nil), seed...)
		if len(long) >= 8 {
			binary.BigEndian.PutUint16(long[2:4], 0xffff)
			binary.BigEndian.PutUint16(long[4:6], 0xffff)
			checkAnswer(t, long)
		}
	}
}

func FuzzParseAnswer(f *testing.F) {
	for _, seed := range answerSeeds() {
		f.Add(seed)
	}
	f.Add([]byte{})
	f.Add([]byte{0x45})
	f.Fuzz(checkAnswer)
}

// The addresses a raycontrol node pings are public unicast ones (icmp-v1 §3, naive.Public): not private, loopback,
// link-local, CGNAT, multicast, broadcast, nor IPv6 that carries IPv4. Ping and Trace refuse the others through such a
// node (TestPingNotPublic), and nothing else.
func TestNodePublic(t *testing.T) {
	for host, public := range map[string]bool{"203.0.113.20": true, "8.8.8.8": true, "2001:db8::20": true,
		"2606:4700:4700::1111": true, "10.0.0.1": false, "172.16.0.1": false, "192.168.1.1": false, "127.0.0.1": false,
		"169.254.1.1": false, "100.64.0.1": false, "224.0.0.1": false, "255.255.255.255": false, "0.1.2.3": false,
		"198.18.0.1": false, "240.0.0.1": false, "192.0.0.8": false, "168.63.129.16": false, "::1": false, "fe80::1": false,
		"fc00::1": false, "ff02::1": false, "64:ff9b::a9fe:a9fe": false, "2002::1": false, "::ffff:10.0.0.1": false,
		"::ffff:8.8.8.8": true, "::": false, "64:ff9b:1::1": false, "::ffff:100.64.0.1": false, "::ffff:203.0.113.1": true,
		// the documentation ranges are the internet's to the node: the tests ping them through it
		"192.0.2.1": true, "198.51.100.1": true, "203.0.113.1": true, "2001:db8::1": true} {
		if got := nodePublic(netip.MustParseAddr(host)); got != public {
			t.Errorf("%s: public is %v", host, got)
		}
	}
}

// An echo the node answers "too big" for before it leaves (more than 1452 bytes of data) would make the core's port
// answer from the destination itself: no hop is reached. A trace through a node that sends the echoes refuses it.
func TestTraceTooLarge(t *testing.T) {
	node := &icmpNode{ways: traceWays()}
	core, _ := pingCore(t, node, nodeOutbounds)
	client := serve(t, pingServer(core))
	size := uint32(nodeMaxPayload + 1)
	_, err := runTrace(t, client, &nikopb.TraceRequest{Host: traceFar.String(), Cycles: 1, Size: &size})
	if code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "1452 bytes of data at most") {
		t.Fatalf("1453 bytes: %v", err)
	}
	if node.echoes.Load() != 0 {
		t.Fatalf("%d echoes sent", node.echoes.Load())
	}
	size = nodeMaxPayload
	if run, err := runTrace(t, client, &nikopb.TraceRequest{Host: traceFar.String(), Cycles: 1, MaxHops: 6, Size: &size,
		TimeoutMs: 300}); err != nil || run.summary == nil || run.summary.End != nikopb.TraceSummary_END_DESTINATION {
		t.Fatalf("1452 bytes: %+v %v", run, err)
	}
}

// typedOutbound is an outbound that says its type and nothing else.
type typedOutbound struct {
	adapter.Outbound
	kind string
}

func (o typedOutbound) Type() string { return o.kind }

// How a profile's outbound shows its node: a naive one sends the echoes itself, direct and bridge send from this
// computer (no node, no hop 0), the others carry the packets to a far end that routes them.
func TestTraceNode(t *testing.T) {
	for kind, want := range map[string]nikopb.TraceStart_Node{C.TypeNaive: nikopb.TraceStart_NODE_SENDS,
		C.TypeDirect: nikopb.TraceStart_NODE_NONE, C.TypeBridge: nikopb.TraceStart_NODE_NONE,
		C.TypeWireGuard: nikopb.TraceStart_NODE_ROUTES} {
		if got := traceNode(typedOutbound{kind: kind}); got != want {
			t.Errorf("%s: %v, want %v", kind, got, want)
		}
	}
}
