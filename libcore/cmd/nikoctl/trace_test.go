package main

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"libcore/nikopb"

	"github.com/sagernet/sing-box/daemon"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// fakeTrace is what the fake daemon answers a Trace with, and what it was asked; sent is closed once the replies
// went, and the stream is held open until hold is closed (nil: it ends at once).
var fakeTrace struct {
	sync.Mutex
	asked   []*nikopb.TraceRequest
	replies []*nikopb.TraceReply
	err     error
	sent    chan struct{}
	hold    chan struct{}
}

func (f fakeNiko) Trace(request *nikopb.TraceRequest, stream grpc.ServerStreamingServer[nikopb.TraceReply]) error {
	fakeTrace.Lock()
	fakeTrace.asked = append(fakeTrace.asked, request)
	replies, err, sent, hold := fakeTrace.replies, fakeTrace.err, fakeTrace.sent, fakeTrace.hold
	fakeTrace.Unlock()
	for _, reply := range replies {
		if err := stream.Send(reply); err != nil {
			return err
		}
	}
	if sent != nil {
		close(sent)
	}
	if hold != nil {
		select {
		case <-hold:
		case <-stream.Context().Done():
			return status.FromContextError(stream.Context().Err()).Err()
		}
	}
	return err
}

// runsProfile: the core runs the profile of this id, as the daemon tells it (the selected one is another matter).
func (d *fakeDaemon) runsProfile(id int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.phase, d.connected, d.connectedMode = daemon.ServiceStatus_STARTED, id, "proxy"
}

func traceStart(node nikopb.TraceStart_Node, outboundType string) *nikopb.TraceReply {
	return &nikopb.TraceReply{Start: &nikopb.TraceStart{Address: "203.0.113.20", Outbound: "proxy", OutboundType: outboundType,
		Size: 56, MaxHops: 30, Cycles: 10, Node: node}}
}

func exceeded(address string, answers uint32) *nikopb.TraceRouter {
	return &nikopb.TraceRouter{Address: address, Answers: answers, Outcome: nikopb.PingProbe_TIME_EXCEEDED}
}

// trace: the daemon's table as mtr's report, after what a hop is on this way; the flags as the request's fields.
func TestTrace(t *testing.T) {
	d := newFakeDaemon()
	d.runsProfile(3)
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	fakeTrace.replies = []*nikopb.TraceReply{traceStart(nikopb.TraceStart_NODE_SENDS, "naive"),
		{Probe: &nikopb.TraceProbe{Hop: 1, Cycle: 1, Outcome: nikopb.PingProbe_TIME_EXCEEDED, From: "198.51.100.11", RttUs: 46000}},
		{Summary: &nikopb.TraceSummary{End: nikopb.TraceSummary_END_DESTINATION, Sent: 51, Hops: []*nikopb.TraceHop{
			{Hop: 0, Sent: 10, Answered: 10, LastUs: 45100, AvgUs: 44900, BestUs: 44000, WorstUs: 47200, StddevUs: 900},
			{Hop: 1, Routers: []*nikopb.TraceRouter{exceeded("198.51.100.11", 10)}, Sent: 10, Answered: 10, LastUs: 46000,
				AvgUs: 46300, BestUs: 45200, WorstUs: 49949, StddevUs: 1200},
			{Hop: 2, Sent: 10},
			{Hop: 3, Routers: []*nikopb.TraceRouter{exceeded("198.51.100.12", 5), exceeded("198.51.100.13", 4)}, Sent: 10,
				Answered: 9, LastUs: 51000, AvgUs: 52200, BestUs: 50100, WorstUs: 158300, StddevUs: 2400},
			{Hop: 4, Routers: []*nikopb.TraceRouter{{Address: "203.0.113.20", Answers: 10, Outcome: nikopb.PingProbe_REPLY}},
				Sent: 10, Answered: 10, LastUs: 60100, AvgUs: 60400, BestUs: 59800, WorstUs: 61900, StddevUs: 600},
		}}},
	}
	out := c.ok("trace", "host.example", "-m", "20", "-c", "10", "-i", "0.5", "-W", "2.5", "-s", "56", "--rate", "15", "-n")
	want := `TRACE host.example (203.0.113.20) through proxy (naive), profile alpha (id 3)
Hop 1 is the first router AFTER THE NODE: the node sends the probes itself. The way from this
computer to the node is the tunnel, it is no router hop; hop 0 is the node, timed through the tunnel
by an echo it refuses at once, sending nothing.
10 cycles, up to 30 hops, 56 bytes of data. Addresses only: no names are looked up.
Hop  Address                          Loss%   Snt    Last     Avg    Best   Worst   StDev
  0  (the node, through the tunnel)    0.0%    10    45.1    44.9    44.0    47.2     0.9
  1  198.51.100.11                     0.0%    10    46.0    46.3    45.2    49.9     1.2
  2  ???                             100.0%    10       -       -       -       -       -
  3  198.51.100.12 (5)                10.0%    10    51.0    52.2    50.1   158.3     2.4
     198.51.100.13 (4)
  4  203.0.113.20                      0.0%    10    60.1    60.4    59.8    61.9     0.6
The destination answered at hop 4.
`
	if out != want {
		t.Fatalf("trace:\n%s\nwant:\n%s", out, want)
	}
	if asked := fakeTrace.asked[0]; asked.Host != "host.example" || asked.MaxHops != 20 || asked.Cycles != 10 ||
		asked.IntervalMs != 500 || asked.TimeoutMs != 2500 || asked.Size == nil || *asked.Size != 56 || asked.Rate != 15 {
		t.Fatalf("asked: %v", asked)
	}
	// the defaults are the daemon's: nothing asked but the host
	c.ok("trace", "203.0.113.20")
	if asked := fakeTrace.asked[1]; asked.MaxHops != 0 || asked.Cycles != 0 || asked.IntervalMs != 0 || asked.TimeoutMs != 0 ||
		asked.Size != nil || asked.Rate != 0 {
		t.Fatalf("asked: %v", asked)
	}

	// --json: the same, for a program; no words around it
	var report tracedReport
	out = c.ok("trace", "host.example", "--json")
	if err := json.Unmarshal([]byte(out), &report); err != nil || strings.Contains(out, "TRACE") {
		t.Fatalf("%v\n%s", err, out)
	}
	if report.Host != "host.example" || report.Address != "203.0.113.20" || report.Outbound != "proxy" ||
		report.OutboundType != "naive" || report.Node != "sends" || report.End != "destination" || report.Sent != 51 ||
		report.Interrupted || report.FirstLimitReached || report.Cycles != 10 || report.MaxHops != 30 || len(report.Hops) != 5 ||
		report.Profile == nil || report.Profile.Name != "alpha" || strings.Contains(out, "203.0.113.5") {
		t.Fatalf("%+v\n%s", report, out)
	}
	if hop := report.Hops[0]; !hop.Node || len(hop.Routers) != 0 || hop.Loss != 0 || hop.AvgUs != 44900 {
		t.Fatalf("%+v", hop)
	}
	if hop := report.Hops[2]; hop.Node || hop.Loss != 100 || hop.Answered != 0 || hop.Routers == nil {
		t.Fatalf("%+v", hop)
	}
	if hop := report.Hops[3]; hop.Loss != 10 || len(hop.Routers) != 2 || hop.Routers[1].Address != "198.51.100.13" ||
		hop.Routers[1].Answers != 4 || hop.Routers[1].Outcome != "time_exceeded" || hop.WorstUs != 158300 {
		t.Fatalf("%+v", hop)
	}
	if report.Hops[4].Routers[0].Outcome != "reply" {
		t.Fatalf("%+v", report.Hops[4])
	}
}

// How a way ends, and what a hop is through each kind of profile: said plainly, in the run's language.
func TestTraceEnds(t *testing.T) {
	d := newFakeDaemon()
	d.runsProfile(3)
	address := d.serveTCP(t)
	c := newCLI(t, "NIKOD_ADDRESS", address)
	ru := newCLI(t, "NIKOD_ADDRESS", address, "LANG", "ru_RU.UTF-8")
	node := &nikopb.TraceHop{Hop: 0, Sent: 2, Answered: 2, LastUs: 40000, AvgUs: 40000, BestUs: 40000, WorstUs: 40000}
	first := &nikopb.TraceHop{Hop: 1, Routers: []*nikopb.TraceRouter{exceeded("198.51.100.11", 2)}, Sent: 2, Answered: 2,
		LastUs: 41000, AvgUs: 41000, BestUs: 41000, WorstUs: 41000}
	for _, x := range []struct {
		name    string
		start   *nikopb.TraceReply
		summary *nikopb.TraceSummary
		code    int
		said    []string
		saidRU  []string
	}{
		{"unreachable", traceStart(nikopb.TraceStart_NODE_SENDS, "naive"),
			&nikopb.TraceSummary{End: nikopb.TraceSummary_END_UNREACHABLE, Hops: []*nikopb.TraceHop{node, first,
				{Hop: 2, Routers: []*nikopb.TraceRouter{{Address: "198.51.100.12", Answers: 2,
					Outcome: nikopb.PingProbe_UNREACHABLE, Code: 1}}, Sent: 2, Answered: 2}}}, exitOK,
			[]string{"  2  198.51.100.12 !unreachable (code 1) ",
				"The way ends at hop 2: 198.51.100.12 says the destination is unreachable (ICMP code 1)."},
			[]string{"Путь кончается на хопе 2: 198.51.100.12 отвечает, что назначение недостижимо (код ICMP 1)."}},
		// a router's "too big" comes with the largest packet that passes
		{"too big", traceStart(nikopb.TraceStart_NODE_SENDS, "naive"),
			&nikopb.TraceSummary{End: nikopb.TraceSummary_END_TOO_BIG, Hops: []*nikopb.TraceHop{node,
				{Hop: 1, Routers: []*nikopb.TraceRouter{{Address: "198.51.100.11", Answers: 2,
					Outcome: nikopb.PingProbe_TOO_BIG, Code: 4, Mtu: 1400}}, Sent: 2, Answered: 2}}}, exitOK,
			[]string{"  1  198.51.100.11 !too big (mtu 1400) ", "the largest packet that passes is 1400 bytes."},
			[]string{"проходит пакет не больше 1400 байт."}},
		// a daemon of 1.69.3's test builds refused an address a raycontrol node does not ping after the start: Niko's
		// refusal, as the daemon's INVALID_ARGUMENT says it now, and the run fails
		{"prohibited", traceStart(nikopb.TraceStart_NODE_SENDS, "naive"),
			&nikopb.TraceSummary{End: nikopb.TraceSummary_END_PROHIBITED, Hops: []*nikopb.TraceHop{node}}, exitError,
			[]string{"  0  (the node, through the tunnel) ", "No probe was sent: there are no hops to show.",
				"nikoctl: Niko sends no probes to 203.0.113.20 through a raycontrol node: the node refuses an address " +
					"that is not public (private, CGNAT, loopback, link-local, multicast, IPv6 with IPv4 inside, reserved)\n"},
			[]string{"Ни одна проба не ушла: хопов нет.", "nikoctl: Niko не шлёт проб на 203.0.113.20 через узел raycontrol: " +
				"узел отклоняет адрес, который не публичный"}},
		{"not reached", traceStart(nikopb.TraceStart_NODE_SENDS, "naive"),
			&nikopb.TraceSummary{End: nikopb.TraceSummary_END_NONE, Hops: []*nikopb.TraceHop{node, first, {Hop: 2, Sent: 2}}}, exitOK,
			[]string{"The destination did not answer: the way is shown as far as anyone answered, within 30 hops."},
			[]string{"Назначение не ответило: путь показан, пока кто-то отвечал, в пределах 30 хопов."}},
		// hop 0 with no answer has no time: none is made up
		{"all silent", traceStart(nikopb.TraceStart_NODE_SENDS, "naive"),
			&nikopb.TraceSummary{End: nikopb.TraceSummary_END_NONE, Hops: []*nikopb.TraceHop{{Hop: 0, Sent: 2}, {Hop: 1, Sent: 2}}}, exitOK,
			[]string{"  0  (the node, through the tunnel)  100.0%     2       -       -       -       -       -\n",
				"  1  ???                             100.0%     2       -", "Nobody answered: no router after the node, and not the destination."},
			[]string{"Никто не ответил: ни один маршрутизатор за узлом и не назначение."}},
		// every probe answered by the destination at the smallest hop limit: no path, and said so
		{"at the first limit", traceStart(nikopb.TraceStart_NODE_SENDS, "naive"),
			&nikopb.TraceSummary{End: nikopb.TraceSummary_END_DESTINATION, FirstLimitReached: true, Hops: []*nikopb.TraceHop{node,
				{Hop: 1, Routers: []*nikopb.TraceRouter{{Address: "203.0.113.20", Answers: 2, Outcome: nikopb.PingProbe_REPLY}},
					Sent: 2, Answered: 2}}}, exitOK,
			[]string{"The destination answered at hop 1.", "it is next to the node, or the node does not pass the\nhop limit on.",
				"this is no path."},
			[]string{"оно рядом с узлом, или узел не передаёт предел хопов.", "это не путь."}},
		// a tunnel of whole packets: its far end is hop 0, with its address
		{"a routed tunnel", traceStart(nikopb.TraceStart_NODE_ROUTES, "wireguard"),
			&nikopb.TraceSummary{End: nikopb.TraceSummary_END_DESTINATION, Hops: []*nikopb.TraceHop{
				{Hop: 0, Routers: []*nikopb.TraceRouter{exceeded("192.0.2.1", 2)}, Sent: 2, Answered: 2, LastUs: 30000, AvgUs: 30000},
				{Hop: 1, Routers: []*nikopb.TraceRouter{{Address: "203.0.113.20", Answers: 2, Outcome: nikopb.PingProbe_REPLY}},
					Sent: 2, Answered: 2}}}, exitOK,
			[]string{"through proxy (wireguard)", "hop 0 is the node, the tunnel's far end, which answers the probe with the hop\nlimit 1 itself.",
				"  0  192.0.2.1 (the node, through the tunnel) ", "The destination answered at hop 1."},
			[]string{"через proxy (wireguard), профиль alpha (id 3)", "хоп 0 — сам узел, дальний конец туннеля",
				"  0  192.0.2.1 (the node, through the tunnel) ", "Назначение ответило на хопе 1."}},
		{"the far end itself", traceStart(nikopb.TraceStart_NODE_ROUTES, "wireguard"),
			&nikopb.TraceSummary{End: nikopb.TraceSummary_END_DESTINATION, FirstLimitReached: true, Hops: []*nikopb.TraceHop{
				{Hop: 0, Routers: []*nikopb.TraceRouter{{Address: "203.0.113.20", Answers: 2, Outcome: nikopb.PingProbe_REPLY}},
					Sent: 2, Answered: 2}}}, exitOK,
			[]string{"The destination answered at hop 0.", "it is the tunnel's far end itself, or that end answers\nfor it"},
			[]string{"это сам дальний конец туннеля"}},
		// no node: sent from this computer, no hop 0
		{"direct", traceStart(nikopb.TraceStart_NODE_NONE, "direct"),
			&nikopb.TraceSummary{End: nikopb.TraceSummary_END_DESTINATION, Hops: []*nikopb.TraceHop{first,
				{Hop: 2, Routers: []*nikopb.TraceRouter{{Address: "203.0.113.20", Answers: 2, Outcome: nikopb.PingProbe_REPLY}},
					Sent: 2, Answered: 2}}}, exitOK,
			[]string{"No node on this way: the outbound sends from this computer, hop 1 is its first router.",
				"  1  198.51.100.11 ", "The destination answered at hop 2."},
			[]string{"Узла на этом пути нет"}},
	} {
		fakeTrace.replies = []*nikopb.TraceReply{x.start, {Summary: x.summary}}
		code, out, stderr := c.run("trace", "203.0.113.20")
		if code != x.code {
			t.Errorf("%s: %d\n%s%s", x.name, code, out, stderr)
		}
		for _, said := range x.said {
			if !strings.Contains(out+stderr, said) {
				t.Errorf("%s: no %q in\n%s%s", x.name, said, out, stderr)
			}
		}
		if x.name == "direct" && strings.Contains(out, nodeLabel) {
			t.Errorf("%s: a node shown:\n%s", x.name, out)
		}
		_, out, stderr = ru.run("trace", "203.0.113.20")
		for _, said := range x.saidRU {
			if !strings.Contains(out+stderr, said) {
				t.Errorf("%s: no %q in\n%s%s", x.name, said, out, stderr)
			}
		}
		// the table's lines are the same in every locale
		if !strings.Contains(out, "Hop  Address") || !strings.Contains(out, " Loss%   Snt    Last     Avg    Best   Worst   StDev\n") {
			t.Errorf("%s: the table's head in Russian:\n%s", x.name, out)
		}
	}

	// a profile without ICMP, a second trace, no core, an address a raycontrol node does not ping (Niko's refusal,
	// before the start): the daemon's words, nothing else
	for said, err := range map[string]error{
		"nikoctl: " + notPublicRefusal + "\n": status.Error(codes.InvalidArgument, notPublicRefusal),
		"no ICMP through this profile: its outbound proxy (vless)": status.Error(codes.FailedPrecondition,
			"no ICMP through this profile: its outbound proxy (vless) carries none"),
		"a trace runs already":  status.Error(codes.Aborted, "a trace runs already"),
		"the core does not run": status.Error(codes.FailedPrecondition, "the core does not run"),
	} {
		fakeTrace.replies, fakeTrace.err = nil, err
		if code, out, stderr := c.run("trace", "203.0.113.20"); code != exitError || out != "" || !strings.Contains(stderr, said) {
			t.Fatalf("%s: %d\n%s%s", said, code, out, stderr)
		}
	}
	// a stream the daemon ended midway (the core stopped): its error after the header, no table
	fakeTrace.replies, fakeTrace.err = []*nikopb.TraceReply{traceStart(nikopb.TraceStart_NODE_SENDS, "naive")},
		status.Error(codes.Aborted, "the core stopped during the trace")
	if code, out, stderr := c.run("trace", "203.0.113.20"); code != exitError || !strings.Contains(stderr, "the core stopped") ||
		strings.Contains(out, "Hop  Address") {
		t.Fatalf("stopped: %d\n%s%s", code, out, stderr)
	}
	// a stream that ends with no table, and a summary before any start
	fakeTrace.err = nil
	if stderr := c.fails(exitError, "trace", "203.0.113.20"); !strings.Contains(stderr, "ended without its table") {
		t.Fatalf("no table: %s", stderr)
	}
	fakeTrace.replies = []*nikopb.TraceReply{{Summary: &nikopb.TraceSummary{}}}
	if stderr := c.fails(exitError, "trace", "203.0.113.20"); !strings.Contains(stderr, "ended without its table") {
		t.Fatalf("a summary alone: %s", stderr)
	}
	for _, args := range [][]string{{"trace"}, {"trace", "a", "b"}, {"trace", "a", "-c", "x"}, {"trace", "a", "-m", "-1"},
		{"trace", "a", "-i", "-1"}, {"trace", "a", "-s", "-2"}, {"trace", "a", "-W", "-1"}, {"trace", "a", "--rate", "fast"},
		{"trace", "a", "--tsv"}} {
		c.fails(exitUsage, args...)
	}
	if out := c.ok("help"); !strings.Contains(out, "trace HOST") || !strings.Contains(out, "faster reads as loss") {
		t.Fatalf("help: %s", out)
	}
	if out := ru.ok("help"); !strings.Contains(out, "trace ХОСТ") || !strings.Contains(out, "хоп 0 — сам узел") {
		t.Fatalf("help: %s", out)
	}

	// nothing of the daemon's or the network's reaches the terminal as an escape sequence: a host, an outbound's tag,
	// a profile's name, a router's address
	d.profiles[0].Name = "al\x1b]0;title\x07pha\u202e"
	evil := traceStart(nikopb.TraceStart_NODE_SENDS, "na\x1b[31mive")
	evil.Start.Address, evil.Start.Outbound = "203.0.113.20\x1b[2J", "pro\u009bxy"
	fakeTrace.replies = []*nikopb.TraceReply{evil, {Summary: &nikopb.TraceSummary{End: nikopb.TraceSummary_END_UNREACHABLE,
		Hops: []*nikopb.TraceHop{node, {Hop: 1, Routers: []*nikopb.TraceRouter{{Address: "198.51.100.11\x1b[1A\r\n", Answers: 1,
			Outcome: nikopb.PingProbe_UNREACHABLE}}, Sent: 1, Answered: 1}}}}}
	_, out, stderr := c.run("trace", "evil\x1b[2Jhost")
	if strings.ContainsAny(out+stderr, "\x1b\x07\u009b\r\u202e") || !strings.Contains(out, "TRACE evilhost (203.0.113.20) through proxy (naive)") ||
		!strings.Contains(out, "profile alpha (id 3)") {
		t.Fatalf("control characters printed: %q%q", out, stderr)
	}
	if out = c.ok("trace", "evil\x1b[2Jhost", "--json"); strings.ContainsAny(out, "\x1b\x07\u009b\u202e") {
		t.Fatalf("control characters in the JSON: %q", out)
	}
}

// ping -t: the hop limit asked is the request's, and said in the first line.
func TestPingTTL(t *testing.T) {
	d := newFakeDaemon()
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	fakePing.Lock()
	fakePing.asked = nil
	fakePing.replies = []*nikopb.PingReply{
		{Start: &nikopb.PingStart{Address: "203.0.113.1", Outbound: "proxy", OutboundType: "naive", Size: 56, Ttl: 3}},
		{Probe: &nikopb.PingProbe{Seq: 1, Outcome: nikopb.PingProbe_TIME_EXCEEDED, From: "198.51.100.1"}},
		{Summary: &nikopb.PingSummary{Sent: 1, Errors: 1}}}
	fakePing.err = nil
	fakePing.Unlock()
	code, out, _ := c.run("ping", "-t", "3", "-c", "1", "203.0.113.1")
	if code != exitError || !strings.HasPrefix(out, "PING 203.0.113.1 (203.0.113.1) 56 bytes of data, through proxy (naive), ttl 3\n"+
		"From 198.51.100.1: icmp_seq=1 Time to live exceeded\n") {
		t.Fatalf("%d\n%s", code, out)
	}
	// without -t the first line is as it was, whatever the daemon's default
	_, out, _ = c.run("ping", "-c", "1", "203.0.113.1")
	if !strings.HasPrefix(out, "PING 203.0.113.1 (203.0.113.1) 56 bytes of data, through proxy (naive)\n") {
		t.Fatalf("%s", out)
	}
	if fakePing.asked[0].Ttl != 3 || fakePing.asked[1].Ttl != 0 {
		t.Fatalf("asked: %v", fakePing.asked)
	}
	for _, args := range [][]string{{"ping", "a", "-t", "-1"}, {"ping", "a", "-t", "x"}} {
		c.fails(exitUsage, args...)
	}
}

// An older service ignores what it does not know: ping -t would go with 64 and look like a path that has no routers,
// and it has no Trace at all. Both are said for what they are.
func TestOlderService(t *testing.T) {
	d := newFakeDaemon()
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	ru := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t), "LANG", "ru_RU.UTF-8")
	fakePing.Lock()
	fakePing.replies = []*nikopb.PingReply{
		{Start: &nikopb.PingStart{Address: "203.0.113.1", Outbound: "proxy", OutboundType: "naive", Size: 56}},
		{Probe: &nikopb.PingProbe{Seq: 1, Outcome: nikopb.PingProbe_REPLY, From: "203.0.113.1", RttUs: 1000, Bytes: 64}},
		{Summary: &nikopb.PingSummary{Sent: 1, Received: 1}}}
	fakePing.err = nil
	fakePing.Unlock()
	code, out, stderr := c.run("ping", "-t", "3", "-c", "1", "203.0.113.1")
	if code != exitError || !strings.Contains(stderr, "the service does not set a hop limit: it needs API 14") ||
		strings.Contains(out, "bytes from") {
		t.Fatalf("ping -t: %d\n%s%s", code, out, stderr)
	}
	if _, _, stderr = ru.run("ping", "-t", "3", "-c", "1", "203.0.113.1"); !strings.Contains(stderr, "нужен API 14") {
		t.Fatalf("ping -t, ru: %s", stderr)
	}
	// without -t the same answers are a ping
	if code, out, _ = c.run("ping", "-c", "1", "203.0.113.1"); code != exitOK || !strings.Contains(out, "bytes from") {
		t.Fatalf("ping: %d\n%s", code, out)
	}

	fakeTrace.Lock()
	fakeTrace.replies, fakeTrace.err = nil, status.Error(codes.Unimplemented, "unknown method Trace for service niko.v1.NikoService")
	fakeTrace.Unlock()
	defer func() {
		fakeTrace.Lock()
		fakeTrace.err = nil
		fakeTrace.Unlock()
	}()
	code, _, stderr = c.run("trace", "203.0.113.20")
	if code != exitError || strings.TrimSpace(stderr) != "nikoctl: the service is older: trace needs API 14" {
		t.Fatalf("trace: %d %q", code, stderr)
	}
	if _, _, stderr = ru.run("trace", "203.0.113.20"); !strings.Contains(stderr, "для trace нужен API 14") {
		t.Fatalf("trace, ru: %q", stderr)
	}
}

// A direct outbound sends from this computer, where an unprivileged nikod on Linux gets no ICMP errors: when no
// router answered, and there are hops that kept silent, the table says why. A node's trace, or one with a router that
// answered, says nothing of the kind.
func TestTraceDirectNote(t *testing.T) {
	d := newFakeDaemon()
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	silent := &nikopb.TraceSummary{End: nikopb.TraceSummary_END_NONE, Hops: []*nikopb.TraceHop{{Hop: 1, Sent: 2}, {Hop: 2, Sent: 2}}}
	answered := &nikopb.TraceSummary{End: nikopb.TraceSummary_END_NONE, Hops: []*nikopb.TraceHop{
		{Hop: 1, Routers: []*nikopb.TraceRouter{exceeded("198.51.100.11", 2)}, Sent: 2, Answered: 2}, {Hop: 2, Sent: 2}}}
	const note = "No router answered \"time exceeded\". With a direct outbound"
	for name, x := range map[string]struct {
		node    nikopb.TraceStart_Node
		summary *nikopb.TraceSummary
		noted   bool
	}{"direct, all silent": {nikopb.TraceStart_NODE_NONE, silent, true},
		"direct, a router answered": {nikopb.TraceStart_NODE_NONE, answered, false},
		"a node, all silent":        {nikopb.TraceStart_NODE_SENDS, silent, false}} {
		fakeTrace.Lock()
		fakeTrace.replies, fakeTrace.err = []*nikopb.TraceReply{traceStart(x.node, "direct"), {Summary: x.summary}}, nil
		fakeTrace.Unlock()
		code, out, stderr := c.run("trace", "203.0.113.20")
		if code != exitOK || strings.Contains(out, note) != x.noted {
			t.Errorf("%s: %d\n%s%s", name, code, out, stderr)
		}
	}
}

// The profile the trace names is the one the core runs, not the one selected: after a Connect that failed, or a
// selection made since, they differ. With none running the header names none.
func TestTraceProfile(t *testing.T) {
	d := newFakeDaemon()
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	fakeTrace.Lock()
	fakeTrace.replies = []*nikopb.TraceReply{traceStart(nikopb.TraceStart_NODE_SENDS, "naive"),
		{Summary: &nikopb.TraceSummary{End: nikopb.TraceSummary_END_NONE, Hops: []*nikopb.TraceHop{{Hop: 0, Sent: 1}}}}}
	fakeTrace.err = nil
	fakeTrace.Unlock()
	// alpha (id 3) is selected; the core runs beta (id 4)
	d.runsProfile(4)
	if out := c.ok("trace", "203.0.113.20"); !strings.Contains(out, "through proxy (naive), profile beta (id 4)\n") ||
		strings.Contains(out, "alpha") {
		t.Fatalf("%s", out)
	}
	var report struct {
		Profile *struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"profile"`
	}
	if err := json.Unmarshal([]byte(c.ok("trace", "203.0.113.20", "--json")), &report); err != nil || report.Profile == nil ||
		report.Profile.ID != 4 || report.Profile.Name != "beta" {
		t.Fatalf("%+v %v", report, err)
	}
	// nothing runs for this caller
	d.mu.Lock()
	d.phase, d.connected = daemon.ServiceStatus_IDLE, 0
	d.mu.Unlock()
	if out := c.ok("trace", "203.0.113.20"); !strings.Contains(out, "through proxy (naive)\n") || strings.Contains(out, "profile ") {
		t.Fatalf("%s", out)
	}
	if out := c.ok("trace", "203.0.113.20", "--json"); strings.Contains(out, `"profile"`) {
		t.Fatalf("%s", out)
	}
}
