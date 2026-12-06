package nikotrace

import (
	"slices"
	"testing"

	"libcore/nikopb"
)

const (
	destination = "203.0.113.20"
	routerA     = "198.51.100.11"
	routerB     = "198.51.100.12"
	routerC     = "198.51.100.13"
)

func answer(hop, cycle uint32, outcome nikopb.PingProbe_Outcome, from string, rttUs int64) *nikopb.TraceProbe {
	return &nikopb.TraceProbe{Hop: hop, Cycle: cycle, Outcome: outcome, From: from, RttUs: rttUs}
}

func timeout(hop, cycle uint32) *nikopb.TraceProbe {
	return &nikopb.TraceProbe{Hop: hop, Cycle: cycle, Outcome: nikopb.PingProbe_TIMEOUT}
}

func routers(hop *nikopb.TraceHop) []string {
	var list []string
	for _, router := range hop.Routers {
		list = append(list, router.Address)
	}
	return list
}

// A hop's line: the loss, the routers of a balanced way with their answers, the times.
func TestTableHops(t *testing.T) {
	table := New(&nikopb.TraceStart{Address: destination, Node: nikopb.TraceStart_NODE_SENDS})
	for _, p := range []*nikopb.TraceProbe{
		// the node's refusal of the echo to loopback is hop 0's answer and ends nothing
		{Hop: 0, Cycle: 1, Outcome: nikopb.PingProbe_UNREACHABLE, From: "127.0.0.1", Code: 13, RttUs: 40000},
		answer(1, 1, nikopb.PingProbe_TIME_EXCEEDED, routerA, 41000),
		answer(2, 1, nikopb.PingProbe_TIME_EXCEEDED, routerB, 50000),
		{Hop: 0, Cycle: 2, Outcome: nikopb.PingProbe_UNREACHABLE, From: "127.0.0.1", Code: 13, RttUs: 44000},
		timeout(1, 2),
		answer(2, 2, nikopb.PingProbe_TIME_EXCEEDED, routerC, 70000),
		timeout(0, 3),
		answer(1, 3, nikopb.PingProbe_TIME_EXCEEDED, routerA, 43000),
		answer(2, 3, nikopb.PingProbe_TIME_EXCEEDED, routerB, 60000),
		answer(1, 4, nikopb.PingProbe_TIME_EXCEEDED, routerA, 48000),
		timeout(2, 4),
	} {
		if !table.Add(p) {
			t.Fatalf("not counted: %v", p)
		}
	}
	if _, _, known := table.End(); known {
		t.Fatal("the way ended with no answer that ends it")
	}
	s := table.Summary(11)
	if s.Sent != 11 || s.End != nikopb.TraceSummary_END_NONE || s.FirstLimitReached || len(s.Hops) != 3 {
		t.Fatalf("%v", s)
	}
	// hop 0: two answers of three, no address
	if hop := s.Hops[0]; hop.Hop != 0 || hop.Sent != 3 || hop.Answered != 2 || len(hop.Routers) != 0 || hop.LastUs != 44000 ||
		hop.AvgUs != 42000 || hop.BestUs != 40000 || hop.WorstUs != 44000 || hop.StddevUs != 2000 {
		t.Fatalf("hop 0: %v", hop)
	}
	// hop 1: one router, a probe lost: the last, the mean, the least, the largest and the deviation of the three
	if hop := s.Hops[1]; hop.Hop != 1 || hop.Sent != 4 || hop.Answered != 3 || !slices.Equal(routers(hop), []string{routerA}) ||
		hop.Routers[0].Answers != 3 || hop.Routers[0].Outcome != nikopb.PingProbe_TIME_EXCEEDED || hop.LastUs != 48000 ||
		hop.AvgUs != 44000 || hop.BestUs != 41000 || hop.WorstUs != 48000 || hop.StddevUs != 2944 {
		t.Fatalf("hop 1: %v", hop)
	}
	// hop 2: a balanced way, both routers in the order first seen, each with its answers
	if hop := s.Hops[2]; hop.Sent != 4 || hop.Answered != 3 || !slices.Equal(routers(hop), []string{routerB, routerC}) ||
		hop.Routers[0].Answers != 2 || hop.Routers[1].Answers != 1 || hop.AvgUs != 60000 || hop.LastUs != 60000 {
		t.Fatalf("hop 2: %v", hop)
	}
}

// The way ends at the nearest hop the destination answered from: what was counted behind it goes, what comes for a
// hop behind it later is not counted, and no probe goes past it.
func TestTableStopsAtDestination(t *testing.T) {
	table := New(&nikopb.TraceStart{Address: destination, Node: nikopb.TraceStart_NODE_SENDS})
	// the first round's probes were all sent before any answer: those past the destination are answered by it too
	for hop := uint32(1); hop <= 3; hop++ {
		table.Add(answer(hop, 1, nikopb.PingProbe_TIME_EXCEEDED, routerA, 1000))
	}
	if !table.Add(timeout(7, 1)) || !table.Add(answer(6, 1, nikopb.PingProbe_REPLY, destination, 9000)) {
		t.Fatal("not counted before the end was known")
	}
	if end, kind, known := table.End(); !known || end != 6 || kind != nikopb.TraceSummary_END_DESTINATION {
		t.Fatalf("ended at %d (%v, %v)", end, kind, known)
	}
	if !table.Add(answer(4, 1, nikopb.PingProbe_REPLY, destination, 7000)) {
		t.Fatal("the nearer answer not counted")
	}
	if table.Add(answer(5, 1, nikopb.PingProbe_REPLY, destination, 8000)) || table.Add(timeout(8, 1)) {
		t.Fatal("a probe past the destination counted")
	}
	if end, kind, known := table.End(); !known || end != 4 || kind != nikopb.TraceSummary_END_DESTINATION {
		t.Fatalf("ended at %d (%v, %v)", end, kind, known)
	}
	for hop, want := range map[int]bool{1: true, 4: true, 5: false, 30: false} {
		if table.Probe(hop) != want {
			t.Errorf("a probe for hop %d: %v", hop, !want)
		}
	}
	s := table.Summary(8)
	if s.End != nikopb.TraceSummary_END_DESTINATION || s.FirstLimitReached || len(s.Hops) != 5 ||
		!slices.Equal(routers(s.Hops[4]), []string{destination}) || s.Hops[4].Routers[0].Outcome != nikopb.PingProbe_REPLY {
		t.Fatalf("%v", s)
	}
	// hop 0 was never probed here (an interrupted run's table): shown with nothing sent
	if s.Hops[0].Sent != 0 || s.Hops[4].Sent != 1 {
		t.Fatalf("%v", s.Hops)
	}
}

// Nobody answers: every hop is probed while nothing has timed out, then the first SilentTail alone, and the table
// shows those. Behind a router that answers the tail starts from it.
func TestTableSilent(t *testing.T) {
	table := New(&nikopb.TraceStart{Address: destination, Node: nikopb.TraceStart_NODE_NONE})
	for hop := 1; hop <= 30; hop++ {
		if !table.Probe(hop) {
			t.Fatalf("hop %d not probed in the first round", hop)
		}
	}
	for hop := uint32(1); hop <= 30; hop++ {
		table.Add(timeout(hop, 1))
	}
	for hop := 1; hop <= 30; hop++ {
		if table.Probe(hop) != (hop <= SilentTail) {
			t.Fatalf("hop %d probed: %v", hop, hop > SilentTail)
		}
	}
	s := table.Summary(30)
	if s.End != nikopb.TraceSummary_END_NONE || len(s.Hops) != SilentTail || s.Hops[0].Hop != 1 {
		t.Fatalf("%v", s)
	}
	for _, hop := range s.Hops {
		if hop.Sent != 1 || hop.Answered != 0 || len(hop.Routers) != 0 || hop.AvgUs != 0 || hop.BestUs != 0 {
			t.Fatalf("%v", hop)
		}
	}
	// a router at hop 7 answers a later round: the tail is behind it
	table.Add(answer(7, 2, nikopb.PingProbe_TIME_EXCEEDED, routerA, 5000))
	for hop, want := range map[int]bool{7: true, 12: true, 13: false} {
		if table.Probe(hop) != want {
			t.Errorf("behind hop 7, a probe for hop %d: %v", hop, !want)
		}
	}
	if s = table.Summary(31); len(s.Hops) != 12 || s.Hops[6].Answered != 1 {
		t.Fatalf("%v", s)
	}
	// a hop whose probe is only late, not yet timed out, does not stop the round
	fresh := New(&nikopb.TraceStart{Address: destination})
	fresh.Add(timeout(1, 1))
	if !fresh.Probe(6) || !fresh.Probe(7) {
		t.Fatal("stopped behind hops nothing is known of")
	}
}

// What ends a way beside the destination's answer: a router's unreachable or too big, and a node's own refusal of
// the address, which is no hop.
func TestTableEnds(t *testing.T) {
	sends := &nikopb.TraceStart{Address: destination, Node: nikopb.TraceStart_NODE_SENDS}
	table := New(sends)
	table.Add(answer(1, 1, nikopb.PingProbe_TIME_EXCEEDED, routerA, 1000))
	table.Add(&nikopb.TraceProbe{Hop: 2, Cycle: 1, Outcome: nikopb.PingProbe_UNREACHABLE, From: routerB, Code: 1, RttUs: 2000})
	s := table.Summary(2)
	if s.End != nikopb.TraceSummary_END_UNREACHABLE || len(s.Hops) != 3 || s.Hops[2].Routers[0].Code != 1 || table.Probe(3) {
		t.Fatalf("unreachable: %v", s)
	}
	// the destination's own answer at the same hop: reached
	table.Add(answer(2, 2, nikopb.PingProbe_REPLY, destination, 2000))
	if _, kind, _ := table.End(); kind != nikopb.TraceSummary_END_DESTINATION {
		t.Fatalf("reached at the hop a router refused at: %v", kind)
	}

	table = New(sends)
	table.Add(&nikopb.TraceProbe{Hop: 3, Cycle: 1, Outcome: nikopb.PingProbe_TOO_BIG, From: routerC, Code: 4, Mtu: 1400, RttUs: 3000})
	if s = table.Summary(1); s.End != nikopb.TraceSummary_END_TOO_BIG || len(s.Hops) != 4 || s.Hops[3].Routers[0].Mtu != 1400 {
		t.Fatalf("too big: %v", s)
	}

	// what a node that sends the echoes says of the address itself comes from that address for every hop limit: it is
	// no router's, so no hop's, and ends the way at the node (hop 0) whichever hop it came at
	said := func(hop uint32, outcome nikopb.PingProbe_Outcome, from string, code, mtu uint32) *nikopb.TraceProbe {
		return &nikopb.TraceProbe{Hop: hop, Cycle: 1, Outcome: outcome, From: from, Code: code, Mtu: mtu, RttUs: 1000}
	}
	// the node's refusal comes for the smallest hop limit too: seen at hop 2 alone it is the destination's own
	table = New(sends)
	table.Add(said(2, nikopb.PingProbe_UNREACHABLE, destination, 13, 0))
	if end, kind, _ := table.End(); kind != nikopb.TraceSummary_END_UNREACHABLE || end != 2 {
		t.Fatalf("at hop 2 alone: %d %v", end, kind)
	}
	table.Add(said(1, nikopb.PingProbe_UNREACHABLE, destination, 13, 0))
	if end, kind, known := table.End(); !known || end != 0 || kind != nikopb.TraceSummary_END_UNREACHABLE || table.Probe(1) {
		t.Fatalf("the node's refusal: %d %v %v", end, kind, known)
	}
	table = New(sends)
	table.Add(said(1, nikopb.PingProbe_TOO_BIG, destination, 0, 1480))
	if end, kind, known := table.End(); !known || end != 0 || kind != nikopb.TraceSummary_END_TOO_BIG || table.Probe(1) {
		t.Fatalf("the port's too big: %d %v %v", end, kind, known)
	}
	if s = table.Summary(1); s.End != nikopb.TraceSummary_END_TOO_BIG || len(s.Hops) != 1 || s.Hops[0].Hop != 0 ||
		len(s.Hops[0].Routers) != 1 || s.Hops[0].Routers[0].Mtu != 1480 {
		t.Fatalf("the port's too big: %v", s)
	}
	// not the node's: a router's, a tunnel whose far end routes (a host's own firewall)
	for name, c := range map[string]struct {
		start *nikopb.TraceStart
		probe *nikopb.TraceProbe
	}{
		"a router":        {sends, said(1, nikopb.PingProbe_UNREACHABLE, routerA, 13, 0)},
		"a routed tunnel": {&nikopb.TraceStart{Address: destination, Node: nikopb.TraceStart_NODE_ROUTES}, said(1, nikopb.PingProbe_UNREACHABLE, destination, 13, 0)},
	} {
		table = New(c.start)
		table.Add(c.probe)
		if end, kind, _ := table.End(); kind != nikopb.TraceSummary_END_UNREACHABLE || end != 1 {
			t.Errorf("%s: %v at %d", name, kind, end)
		}
	}
}

// A destination with a REJECT of its own says "port unreachable" or "host prohibited" to the probes that reach it,
// from its own address, at its own hop: the routers before it answered, the way ends there, and nothing is the
// node's (the node's answer would have come for the smallest hop limit as well, with the code of "prohibited").
func TestTableDestinationRejects(t *testing.T) {
	for name, code := range map[string]uint32{"port unreachable": 3, "host prohibited": 10, "prohibited, but at hop 4 alone": 13} {
		table := New(&nikopb.TraceStart{Address: destination, Node: nikopb.TraceStart_NODE_SENDS})
		for cycle := uint32(1); cycle <= 2; cycle++ {
			table.Add(answer(1, cycle, nikopb.PingProbe_TIME_EXCEEDED, routerA, 1000))
			table.Add(answer(2, cycle, nikopb.PingProbe_TIME_EXCEEDED, routerB, 2000))
			table.Add(answer(3, cycle, nikopb.PingProbe_TIME_EXCEEDED, routerC, 3000))
			table.Add(&nikopb.TraceProbe{Hop: 4, Cycle: cycle, Outcome: nikopb.PingProbe_UNREACHABLE, From: destination, Code: code,
				RttUs: 4000})
		}
		end, kind, known := table.End()
		if !known || end != 4 || kind != nikopb.TraceSummary_END_UNREACHABLE || !table.Probe(1) || !table.Probe(4) || table.Probe(5) {
			t.Fatalf("%s: %d %v %v", name, end, kind, known)
		}
		s := table.Summary(8)
		if s.End != nikopb.TraceSummary_END_UNREACHABLE || len(s.Hops) != 5 || s.Hops[0].Hop != 0 {
			t.Fatalf("%s: %v", name, s)
		}
		for hop := 1; hop <= 3; hop++ {
			if s.Hops[hop].Answered != 2 || len(s.Hops[hop].Routers) != 1 {
				t.Fatalf("%s: hop %d: %v", name, hop, s.Hops[hop])
			}
		}
		if last := s.Hops[4]; len(last.Routers) != 1 || last.Routers[0].Address != destination || last.Routers[0].Code != code ||
			last.Answered != 2 {
			t.Fatalf("%s: %v", name, last)
		}
	}
}

// Hop 0 of a node that sends the echoes is its refusal of the echo to loopback: an answer of another kind (the
// core's port answering "too big" from the destination, a time exceeded) is none of the node's and counts as
// no answer.
func TestTableNodeHop(t *testing.T) {
	table := New(&nikopb.TraceStart{Address: destination, Node: nikopb.TraceStart_NODE_SENDS})
	refusal := func(from string, code uint32) *nikopb.TraceProbe {
		return &nikopb.TraceProbe{Hop: 0, Cycle: 1, Outcome: nikopb.PingProbe_UNREACHABLE, From: from, Code: code, RttUs: 4000}
	}
	for _, p := range []*nikopb.TraceProbe{refusal("127.0.0.1", 13), refusal("::1", 1),
		refusal("127.0.0.1", 1), refusal("::1", 13), refusal(destination, 13),
		{Hop: 0, Cycle: 1, Outcome: nikopb.PingProbe_TOO_BIG, From: destination, Mtu: 1480, RttUs: 1},
		{Hop: 0, Cycle: 1, Outcome: nikopb.PingProbe_TIME_EXCEEDED, From: routerA, RttUs: 1}} {
		table.Add(p)
	}
	hop := table.Summary(7).Hops[0]
	if hop.Sent != 7 || hop.Answered != 2 || len(hop.Routers) != 0 {
		t.Fatalf("hop 0: %v", hop)
	}
	if _, _, known := table.End(); known {
		t.Fatal("hop 0's answers end the way")
	}
}

// A router says "host unreachable" only when nobody answered it for the next hop, seconds later, and then to the
// probes it still held: those with the largest hop limits, whose own hops had timed out. Its refusal belongs one hop
// behind where it said "time exceeded", whatever the hop limit of the probe it answered.
func TestTableLateRefusal(t *testing.T) {
	refusal := func(hop uint32, from string, rttUs int64) *nikopb.TraceProbe {
		return &nikopb.TraceProbe{Hop: hop, Cycle: 1, Outcome: nikopb.PingProbe_UNREACHABLE, From: from, Code: 1, RttUs: rttUs}
	}
	table := New(&nikopb.TraceStart{Address: destination})
	table.Add(answer(1, 1, nikopb.PingProbe_TIME_EXCEEDED, routerA, 1000))
	table.Add(answer(2, 1, nikopb.PingProbe_TIME_EXCEEDED, routerB, 2000))
	for hop := uint32(3); hop <= 8; hop++ {
		table.Add(timeout(hop, 1))
	}
	if !table.Add(refusal(9, routerB, 3000000)) {
		t.Fatal("the refusal that ends the way is not counted")
	}
	if end, kind, known := table.End(); !known || end != 3 || kind != nikopb.TraceSummary_END_UNREACHABLE {
		t.Fatalf("%d %v %v", end, kind, known)
	}
	if !table.Probe(3) || table.Probe(4) {
		t.Fatal("the probes do not stop one hop behind the router that refused")
	}
	// what else comes for the hops behind: the same router's refusal is its hop's, the rest is nobody's
	if !table.Add(refusal(10, routerB, 3100000)) || table.Add(timeout(11, 1)) || table.Add(refusal(12, routerC, 1)) ||
		table.Add(answer(13, 1, nikopb.PingProbe_TIME_EXCEEDED, routerB, 1)) {
		t.Fatal("past the end")
	}
	s := table.Summary(13)
	if s.End != nikopb.TraceSummary_END_UNREACHABLE || len(s.Hops) != 3 {
		t.Fatalf("%v", s)
	}
	// hop 3: its own probe, which timed out, and the two the router refused later
	if hop := s.Hops[2]; hop.Hop != 3 || hop.Sent != 3 || hop.Answered != 2 || !slices.Equal(routers(hop), []string{routerB}) ||
		hop.Routers[0].Outcome != nikopb.PingProbe_UNREACHABLE || hop.Routers[0].Code != 1 || hop.Routers[0].Answers != 2 ||
		hop.LastUs != 3100000 || hop.BestUs != 3000000 {
		t.Fatalf("hop 3: %v", hop)
	}
	// hop 2 keeps what the router said there
	if hop := s.Hops[1]; hop.Sent != 1 || hop.Routers[0].Outcome != nikopb.PingProbe_TIME_EXCEEDED {
		t.Fatalf("hop 2: %v", hop)
	}
	// the next round's probe of hop 3, answered in time: one line with the others
	table.Add(&nikopb.TraceProbe{Hop: 3, Cycle: 2, Outcome: nikopb.PingProbe_UNREACHABLE, From: routerB, Code: 1, RttUs: 2900000})
	if hop := table.Summary(14).Hops[2]; hop.Sent != 4 || hop.Answered != 3 || len(hop.Routers) != 1 || hop.Routers[0].Answers != 3 ||
		hop.LastUs != 2900000 || hop.BestUs != 2900000 {
		t.Fatalf("hop 3 after the next round: %v", hop)
	}

	// a router that never said "time exceeded": its refusal stays at the hop of the probe it answered, and a
	// nearer one from it moves the end there
	table = New(&nikopb.TraceStart{Address: destination})
	table.Add(answer(1, 1, nikopb.PingProbe_TIME_EXCEEDED, routerA, 1000))
	table.Add(refusal(7, routerC, 1000))
	if end, _, _ := table.End(); end != 7 {
		t.Fatalf("a router seen nowhere else: the end at %d", end)
	}
	table.Add(refusal(4, routerC, 1000))
	if end, _, _ := table.End(); end != 4 {
		t.Fatalf("the nearer refusal: the end at %d", end)
	}
	if hop := table.Summary(3).Hops[3]; hop.Hop != 4 || hop.Sent != 2 || hop.Routers[0].Answers != 2 {
		t.Fatalf("%v", hop)
	}
	// the refusal one hop behind the router's own is where it belongs already
	table = New(&nikopb.TraceStart{Address: destination})
	table.Add(answer(2, 1, nikopb.PingProbe_TIME_EXCEEDED, routerB, 1000))
	table.Add(&nikopb.TraceProbe{Hop: 3, Cycle: 1, Outcome: nikopb.PingProbe_TOO_BIG, From: routerB, Code: 4, Mtu: 1300, RttUs: 900})
	if end, kind, _ := table.End(); end != 3 || kind != nikopb.TraceSummary_END_TOO_BIG {
		t.Fatalf("too big: %v at %d", kind, end)
	}
}

// The smallest hop limit there is: 1 is hop 1 where the node sends the echoes or there is none, hop 0 where the
// tunnel's far end routes. A destination that answers it is said so.
func TestTableFirstLimit(t *testing.T) {
	for _, c := range []struct {
		node  nikopb.TraceStart_Node
		hop   uint32
		first bool
		hops  int
	}{
		{nikopb.TraceStart_NODE_SENDS, 1, true, 2}, {nikopb.TraceStart_NODE_SENDS, 2, false, 3},
		{nikopb.TraceStart_NODE_ROUTES, 0, true, 1}, {nikopb.TraceStart_NODE_ROUTES, 1, false, 2},
		// no node: no hop 0 in the table
		{nikopb.TraceStart_NODE_NONE, 1, true, 1},
	} {
		table := New(&nikopb.TraceStart{Address: destination, Node: c.node})
		if !table.Add(answer(c.hop, 1, nikopb.PingProbe_REPLY, destination, 1000)) {
			t.Fatalf("%v: not counted", c)
		}
		if s := table.Summary(1); s.End != nikopb.TraceSummary_END_DESTINATION || s.FirstLimitReached != c.first || len(s.Hops) != c.hops {
			t.Errorf("%+v: %v", c, s)
		}
	}
	// a routed tunnel's hop 0 is a router as the others: its address is shown
	table := New(&nikopb.TraceStart{Address: destination, Node: nikopb.TraceStart_NODE_ROUTES})
	table.Add(answer(0, 1, nikopb.PingProbe_TIME_EXCEEDED, "192.0.2.1", 1000))
	if s := table.Summary(1); len(s.Hops) != 1 || !slices.Equal(routers(s.Hops[0]), []string{"192.0.2.1"}) {
		t.Fatalf("%v", s)
	}
	// what no trace has is not counted, whoever sends it
	none := New(&nikopb.TraceStart{Address: destination})
	if none.Add(answer(0, 1, nikopb.PingProbe_TIME_EXCEEDED, routerA, 1)) || none.Add(answer(256, 1, nikopb.PingProbe_TIME_EXCEEDED, routerA, 1)) ||
		New(nil).Add(nil) {
		t.Fatal("a hop no trace has counted")
	}
	// a time below zero (a clock that stepped) is none
	none.Add(answer(1, 1, nikopb.PingProbe_TIME_EXCEEDED, routerA, -5))
	if s := none.Summary(1); s.Hops[0].BestUs != 0 || s.Hops[0].AvgUs != 0 || s.Hops[0].Answered != 1 {
		t.Fatalf("%v", s)
	}
}
