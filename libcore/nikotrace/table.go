// Package nikotrace keeps the table of a trace (NikoService.Trace): the probes' outcomes as the daemon says them,
// hop by hop, what they come to (who answered at each hop, the loss, the round trips) and where the way ends. The
// daemon keeps one to know which hop to probe next and to send the summary; nikoctl keeps one of the probes its
// stream gave, for the report of a run that was interrupted before its summary.
package nikotrace

import (
	"math"
	"net/netip"

	"libcore/nikopb"
)

// SilentTail is how many hops in a row may keep silent behind the last one that answered before the rounds stop
// probing further: a destination that answers no echo is not asked max_hops times a round.
const SilentTail = 5

// The codes a raycontrol node refuses an echo with (icmp-v1 §2): communication administratively prohibited.
const (
	prohibited4 = 13
	prohibited6 = 1
)

// Table is a trace's table. Not for concurrent use.
type Table struct {
	node        nikopb.TraceStart_Node
	destination string
	// rows are the hops, each with what its own probes came to, whatever is known of the way's end
	rows []*row
	// answers counts the answers, to tell a hop's last
	answers uint64
}

type row struct {
	sent, timeouts uint32
	// own are the answers of a node that sends the echoes itself, at hop 0: it shows no address
	own times
	// answerers are those who answered this hop's probes, in the order first seen: a router once for each thing
	// it said
	answerers []*answerer
}

type answerer struct {
	address   string
	outcome   nikopb.PingProbe_Outcome
	code, mtu uint32
	times
}

// times are the round trips of some answers, in microseconds.
type times struct {
	count        uint32
	last         int64
	best, worst  int64
	sum, squares float64
	// at is when the last one was counted (Table.answers then)
	at uint64
}

func (t *times) add(rtt int64, at uint64) {
	if t.count == 0 || rtt < t.best {
		t.best = rtt
	}
	t.worst = max(t.worst, rtt)
	t.count++
	t.last, t.at = rtt, at
	t.sum += float64(rtt)
	t.squares += float64(rtt) * float64(rtt)
}

func (t *times) merge(other times) {
	if other.count == 0 {
		return
	}
	if t.count == 0 || other.best < t.best {
		t.best = other.best
	}
	t.worst = max(t.worst, other.worst)
	if other.at >= t.at {
		t.last, t.at = other.last, other.at
	}
	t.count += other.count
	t.sum += other.sum
	t.squares += other.squares
}

// New is the table of a trace that started so.
func New(start *nikopb.TraceStart) *Table {
	return &Table{node: start.GetNode(), destination: start.GetAddress()}
}

// first is the hop of the smallest hop limit: 0 where the tunnel's far end routes (it answers the limit 1 itself).
func (t *Table) first() int {
	if t.node == nikopb.TraceStart_NODE_ROUTES {
		return 0
	}
	return 1
}

// Add counts a probe's outcome. False for one the table does not show: a hop no trace has (above 255, or 0 where
// there is no node), and a probe past the hop that ends the way, sent before that hop was known (but what the
// router that ends the way said to it is shown, at that router's hop: End).
func (t *Table) Add(p *nikopb.TraceProbe) bool {
	hop := int(p.GetHop())
	if p == nil || hop > 255 || (hop == 0 && t.node == nikopb.TraceStart_NODE_NONE) {
		return false
	}
	for len(t.rows) <= hop {
		t.rows = append(t.rows, &row{})
	}
	r := t.rows[hop]
	r.sent++
	answered := p.Outcome != nikopb.PingProbe_TIMEOUT && p.Outcome != nikopb.PingProbe_OUTCOME_UNSPECIFIED
	if hop == 0 && t.node == nikopb.TraceStart_NODE_SENDS && !t.nodeRefusal(p) {
		// hop 0 of a node that sends the echoes itself is its refusal of the echo to loopback and nothing else: an
		// answer of another kind came from somewhere else (the core's port, say, which answers an echo it finds too
		// big itself) and did not go through the tunnel
		answered = false
	}
	if !answered {
		r.timeouts++
	} else {
		t.answers++
		rtt := max(p.RttUs, 0)
		if hop == 0 && t.node == nikopb.TraceStart_NODE_SENDS {
			// the echo to loopback the node refuses: whatever came for it is the node's and ends nothing
			r.own.add(rtt, t.answers)
			return true
		}
		var who *answerer
		for _, known := range r.answerers {
			if known.address == p.From && known.outcome == p.Outcome && known.code == p.Code && known.mtu == p.Mtu {
				who = known
			}
		}
		if who == nil {
			who = &answerer{address: p.From, outcome: p.Outcome, code: p.Code, mtu: p.Mtu}
			r.answerers = append(r.answerers, who)
		}
		who.add(rtt, t.answers)
	}
	end, known := t.end()
	if !known || hop <= end.hop {
		return true
	}
	return answered && end.by != nil && p.From == end.by.address && p.Outcome == end.by.outcome
}

// ending is where a way ends: the hop, how, and for a router's refusal what it said.
type ending struct {
	hop  int
	kind nikopb.TraceSummary_End
	by   *answerer
}

// end is where the way ends, as the answers so far show it; false while nothing shows it.
//
// The destination's reply ends it at the nearest hop one came from. A router's "unreachable" or "too big" ends it
// at the hop of the probe it answered so, but not farther than one hop behind that router's own: the router where
// the hop limit n ran out says "time exceeded" for n and refuses whatever has a larger one, so its refusal belongs
// to n+1. A router says "host unreachable" only seconds later (when no neighbour answered it), and then for the
// last few of the probes it held: the hop limits of those say nothing of where it is.
func (t *Table) end() (ending, bool) {
	exceeded := map[string]int{}
	for hop, r := range t.rows {
		for _, who := range r.answerers {
			if _, seen := exceeded[who.address]; !seen && who.outcome == nikopb.PingProbe_TIME_EXCEEDED {
				exceeded[who.address] = hop
			}
		}
	}
	// the ends of one hop: reached, before a refusal
	rank := map[nikopb.TraceSummary_End]int{nikopb.TraceSummary_END_DESTINATION: 2, nikopb.TraceSummary_END_UNREACHABLE: 1,
		nikopb.TraceSummary_END_TOO_BIG: 1}
	var found ending
	known := false
	for hop, r := range t.rows {
		for _, who := range r.answerers {
			candidate := ending{hop: hop}
			switch who.outcome {
			case nikopb.PingProbe_REPLY:
				candidate.kind = nikopb.TraceSummary_END_DESTINATION
			case nikopb.PingProbe_UNREACHABLE, nikopb.PingProbe_TOO_BIG:
				candidate.kind, candidate.by = nikopb.TraceSummary_END_UNREACHABLE, who
				if who.outcome == nikopb.PingProbe_TOO_BIG {
					candidate.kind = nikopb.TraceSummary_END_TOO_BIG
				}
				if at, answered := exceeded[who.address]; answered && at+1 < hop {
					candidate.hop = at + 1
				}
				if t.nodesOwn(who) {
					candidate.hop = 0
				}
			default:
				continue
			}
			if !known || candidate.hop < found.hop || (candidate.hop == found.hop && rank[candidate.kind] > rank[found.kind]) {
				found, known = candidate, true
			}
		}
	}
	return found, known
}

// nodesOwn: what a node that sends the echoes itself says of the address asked (refuses it as "prohibited", or its
// port finds the echo too big) comes from that address for every hop limit, the smallest too: no router's, so no hop's.
// The same answer at the smallest limit is what tells it from the destination's own (a REJECT on its firewall says
// "port unreachable" or "host prohibited" to the probes that reach it, and to those alone).
func (t *Table) nodesOwn(who *answerer) bool {
	if t.node != nikopb.TraceStart_NODE_SENDS || who.address != t.destination || t.first() >= len(t.rows) {
		return false
	}
	if who.outcome == nikopb.PingProbe_UNREACHABLE && !t.prohibited(who.code) {
		return false
	}
	for _, same := range t.rows[t.first()].answerers {
		if same.address == who.address && same.outcome == who.outcome && same.code == who.code && same.mtu == who.mtu {
			return true
		}
	}
	return false
}

func (t *Table) prohibited(code uint32) bool {
	if addr, err := netip.ParseAddr(t.destination); err == nil && addr.Is6() && !addr.Is4In6() {
		return code == prohibited6
	}
	return code == prohibited4
}

// nodeRefusal: p is a node's refusal of an echo to loopback ("prohibited"), which is the answer hop 0 stands for.
func (t *Table) nodeRefusal(p *nikopb.TraceProbe) bool {
	from, err := netip.ParseAddr(p.From)
	if err != nil || !from.IsLoopback() || p.Outcome != nikopb.PingProbe_UNREACHABLE {
		return false
	}
	if from.Is6() {
		return p.Code == prohibited6
	}
	return p.Code == prohibited4
}

// End is the hop that ends the way and how; false while none is known. What the node itself said of the address
// ends it at hop 0.
func (t *Table) End() (hop int, kind nikopb.TraceSummary_End, known bool) {
	end, known := t.end()
	if !known {
		return 0, nikopb.TraceSummary_END_NONE, false
	}
	return end.hop, end.kind, true
}

// high is the last hop that ever answered.
func (t *Table) high() int {
	for hop := len(t.rows) - 1; hop > 0; hop-- {
		if len(t.rows[hop].answerers) > 0 {
			return hop
		}
	}
	return 0
}

// Probe: a probe for this hop is worth sending now. Not past the hop that ends the way; and, while none is known,
// not past SilentTail hops behind the last that answered once the hop before this one has kept silent for a whole
// timeout (in the first round nothing has timed out yet: every hop is probed once).
func (t *Table) Probe(hop int) bool {
	if end, _, known := t.End(); known {
		return hop <= end
	}
	if hop <= t.high()+SilentTail || hop-1 >= len(t.rows) || hop < 1 {
		return true
	}
	before := t.rows[hop-1]
	return before.timeouts == 0 || len(before.answerers) > 0
}

// Summary is the table as the daemon sends it, of sent probes: the hops up to the one that ended the way, else up
// to the last that answered and the silent ones behind it, SilentTail at most.
func (t *Table) Summary(sent uint32) *nikopb.TraceSummary {
	summary := &nikopb.TraceSummary{Sent: sent}
	last := min(len(t.rows)-1, t.high()+SilentTail)
	end, known := t.end()
	if known {
		summary.End, last = end.kind, end.hop
		summary.FirstLimitReached = end.kind == nikopb.TraceSummary_END_DESTINATION && end.hop == t.first()
	}
	for hop := 0; hop <= last && hop < len(t.rows); hop++ {
		if hop == 0 && t.node == nikopb.TraceStart_NODE_NONE {
			continue
		}
		r := t.rows[hop]
		line := &nikopb.TraceHop{Hop: uint32(hop), Sent: r.sent}
		all := r.own
		shown := map[*answerer]*nikopb.TraceRouter{}
		show := func(who *answerer, as *answerer) {
			if shown[as] == nil {
				shown[as] = &nikopb.TraceRouter{Address: as.address, Outcome: as.outcome, Code: as.code, Mtu: as.mtu}
				line.Routers = append(line.Routers, shown[as])
			}
			shown[as].Answers += who.count
			all.merge(who.times)
		}
		for _, who := range r.answerers {
			show(who, who)
		}
		// the hop that ends the way with a router's refusal: what that router said so to the probes behind it
		if known && end.by != nil && hop == end.hop {
			var as *answerer
			for _, who := range r.answerers {
				if who.address == end.by.address && who.outcome == end.by.outcome && who.code == end.by.code && who.mtu == end.by.mtu {
					as = who
				}
			}
			if as == nil {
				as = end.by
			}
			for _, behind := range t.rows[hop+1:] {
				for _, who := range behind.answerers {
					if who.address == end.by.address && who.outcome == end.by.outcome {
						show(who, as)
						line.Sent += who.count
					}
				}
			}
		}
		line.Answered = all.count
		if all.count > 0 {
			mean := all.sum / float64(all.count)
			line.LastUs, line.BestUs, line.WorstUs = all.last, all.best, all.worst
			line.AvgUs = int64(math.Round(mean))
			line.StddevUs = int64(math.Round(math.Sqrt(max(all.squares/float64(all.count)-mean*mean, 0))))
		}
		summary.Hops = append(summary.Hops, line)
	}
	return summary
}
