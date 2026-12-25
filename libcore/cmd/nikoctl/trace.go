package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"strings"
	"unicode/utf8"

	"libcore/nikopb"
	"libcore/nikotrace"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// trace: the way beyond the node, hop by hop (NikoService.Trace), as mtr's report and with what ping has: no TUN and
// no privileges, through the ICMP port of the connected profile's outbound. It says first what a hop is here, as
// the profile shows its node: the way from this computer to the node is the tunnel and no router of it is a hop;
// hop 0 is the node, timed through the tunnel, hop 1 the first router after it. The table's lines are the same in
// every locale, for the tools that read them; what is said around them is in the run's language.
//
//	TRACE host.example (203.0.113.20) through proxy (naive), profile home (id 3)
//	Hop 1 is the first router AFTER THE NODE: ...
//	Hop  Address                         Loss%   Snt    Last     Avg    Best   Worst   StDev
//	  0  (the node, through the tunnel)   0.0%    10    45.1    44.9    44.0    47.2     0.9
//	  1  198.51.100.11                    0.0%    10    46.0    46.3    45.2    49.9     1.2
//	  2  ???                            100.0%    10       -       -       -       -       -
//	  3  198.51.100.12 (5)               10.0%    10    51.0    52.2    50.1    58.3     2.4
//	     198.51.100.13 (4)
//	  4  203.0.113.20                     0.0%    10    60.1    60.4    59.8    61.9     0.6
//	The destination answered at hop 4.
//
// No names are looked up for the addresses, with or without -n: a reverse lookup from here would show every router
// on the way to this computer's resolver, outside the tunnel, and answer with this network's view of them.
// Interrupted, it shows the table of what it had seen. It fails where the daemon refuses (a profile without ICMP, an
// address a raycontrol node does not ping); a destination that keeps silent is a table, not a failure.
func (a *app) traceCommand(flags *endpointFlags, args []string) error {
	set := flag.NewFlagSet("trace", flag.ContinueOnError)
	maxHops := set.Uint("m", 0, "")
	cycles := set.Uint("c", 0, "")
	interval := set.Float64("i", 0, "")
	size := set.Int("s", -1, "")
	wait := set.Float64("W", 0, "")
	rate := set.Uint("rate", 0, "")
	asJSON := set.Bool("json", false, "")
	// names are never looked up: mtr's and traceroute's -n is taken and changes nothing
	set.Bool("n", false, "")
	args, err := parse(set, flags, args)
	if err != nil {
		return err
	}
	if len(args) != 1 {
		return usageError{a.t("trace takes one host", "trace принимает один хост")}
	}
	host := args[0]
	// the daemon's bounds are its own to say (INVALID_ARGUMENT); here only what the request cannot carry
	if *maxHops > math.MaxUint32 || *cycles > math.MaxUint32 || *rate > math.MaxUint32 || *interval < 0 ||
		*interval > 3600 || *wait < 0 || *wait > 3600 || *size < -1 || *size > math.MaxInt32 {
		return usageError{a.t("trace: -m, -c, -i, -s, -W and --rate take numbers that are not negative",
			"trace: -m, -c, -i, -s, -W и --rate принимают неотрицательные числа")}
	}
	request := &nikopb.TraceRequest{Host: host, MaxHops: uint32(*maxHops), Cycles: uint32(*cycles), Rate: uint32(*rate)}
	if *interval > 0 {
		request.IntervalMs = max(uint32(math.Round(*interval*1000)), 1)
	}
	if *wait > 0 {
		request.TimeoutMs = max(uint32(math.Round(*wait*1000)), 1)
	}
	if *size >= 0 {
		bytes := uint32(*size)
		request.Size = &bytes
	}
	c, err := a.dial(flags)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	stream, err := c.niko.Trace(ctx, request)
	if err != nil {
		return a.traceError(err)
	}
	var start *nikopb.TraceStart
	var connected *tracedProfile
	// the table of what the stream said so far: an interrupted run's
	var seen *nikotrace.Table
	var probes uint32
	var summary *nikopb.TraceSummary
	interrupted := false
	for summary == nil {
		reply, err := stream.Recv()
		if err != nil {
			if ctx.Err() != nil {
				if seen == nil {
					return a.fail("interrupted before the trace started", "прервано до начала трассировки")
				}
				interrupted = true
				summary = seen.Summary(probes)
				break
			}
			if errors.Is(err, io.EOF) {
				return a.fail("the trace ended without its table", "трассировка закончилась без таблицы")
			}
			return a.traceError(err)
		}
		switch {
		case reply.Start != nil && start == nil:
			start, seen = reply.Start, nikotrace.New(reply.Start)
			connected = a.connectedProfile(c)
			if !*asJSON {
				a.traceHeader(host, start, connected)
			}
		case reply.Probe != nil && seen != nil:
			if seen.Add(reply.Probe) {
				probes++
			}
			if tracedProbe != nil {
				tracedProbe(probes)
			}
		case reply.Summary != nil && start != nil:
			summary = reply.Summary
		}
	}
	if *asJSON {
		if err = a.printJSON(traceReport(host, start, connected, summary, interrupted)); err != nil {
			return err
		}
	} else {
		fmt.Fprint(a.stdout, traceTable(start, summary))
		if interrupted {
			a.say("Interrupted: the table of the probes whose outcome came.",
				"Прервано: таблица по пробам, исход которых успел прийти.")
		}
		a.traceEnd(start, summary)
	}
	// a daemon of 1.69.3's test builds said its refusal of such an address so, after the start: Niko's refusal too
	if summary.End == nikopb.TraceSummary_END_PROHIBITED {
		return a.notPublic(plain(start.Address), "")
	}
	return nil
}

// traceError is callError, with an older service's answer said for what it is: it has no Trace (API 14).
func (a *app) traceError(err error) error {
	if s, ok := status.FromError(err); ok && s.Code() == codes.Unimplemented {
		return a.fail("the service is older: trace needs API 14", "служба старее: для trace нужен API 14")
	}
	return a.callError(err)
}

// tracedProbe is called by tests after each probe the stream gave is counted: n is how many were.
var tracedProbe func(n uint32)

// tracedProfile is the profile the core runs: its id, name and type, nothing of
// its server.
type tracedProfile struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// connectedProfile is the profile the core runs for this caller (Info.Connection: the connected one may be another);
// nil where none, and where the daemon does not tell.
func (a *app) connectedProfile(c *client) *tracedProfile {
	ctx, cancel := context.WithTimeout(context.Background(), shortCall)
	defer cancel()
	info, err := c.niko.GetInfo(ctx, &nikopb.GetInfoRequest{})
	if err != nil || info.Connection == nil || !info.Connection.Running || info.Connection.ProfileId == 0 {
		return nil
	}
	profile := &tracedProfile{ID: info.Connection.ProfileId, Name: info.Connection.Name}
	// a group's choice: the profile it is at
	through := info.Connection.ThroughId
	if through != 0 {
		profile.ID = through
	}
	// the type is the profile's now, where it still is
	if p, err := c.niko.GetProfile(ctx, &nikopb.ProfileId{Id: profile.ID}); err == nil {
		profile.Type = p.Type
		if through != 0 {
			profile.Name = p.Name
		}
	}
	return profile
}

// traceHeader says what is traced, through what, and what a hop is on this way.
func (a *app) traceHeader(host string, start *nikopb.TraceStart, connected *tracedProfile) {
	profile := ""
	if connected != nil {
		profile = fmt.Sprintf(a.t(", profile %s (id %d)", ", профиль %s (id %d)"), plain(connected.Name),
			connected.ID)
	}
	fmt.Fprintf(a.stdout, "TRACE %s (%s) %s %s (%s)%s\n", plain(host), plain(start.Address), a.t("through", "через"),
		plain(start.Outbound), plain(start.OutboundType), profile)
	switch start.Node {
	case nikopb.TraceStart_NODE_SENDS:
		a.say("Hop 1 is the first router AFTER THE NODE: the node sends the probes itself. The way from this\n"+
			"computer to the node is the tunnel, it is no router hop; hop 0 is the node, timed through the tunnel\n"+
			"by an echo it refuses at once, sending nothing.",
			"Хоп 1 — первый маршрутизатор ЗА УЗЛОМ: пробы шлёт сам узел. Путь от этого компьютера до узла —\n"+
				"туннель, хопов маршрутизаторов в нём нет; хоп 0 — сам узел, время через туннель по эхо-запросу,\n"+
				"в котором узел сразу отказывает, ничего не отправляя.")
	case nikopb.TraceStart_NODE_ROUTES:
		a.say("Hop 1 is the first router AFTER THE NODE. The way from this computer to the node is the tunnel,\n"+
			"it is no router hop; hop 0 is the node, the tunnel's far end, which answers the probe with the hop\n"+
			"limit 1 itself.",
			"Хоп 1 — первый маршрутизатор ЗА УЗЛОМ. Путь от этого компьютера до узла — туннель, хопов\n"+
				"маршрутизаторов в нём нет; хоп 0 — сам узел, дальний конец туннеля: он сам отвечает на пробу\n"+
				"с пределом хопов 1.")
	default:
		a.say("No node on this way: the outbound sends from this computer, hop 1 is its first router.",
			"Узла на этом пути нет: выход шлёт с этого компьютера, хоп 1 — его первый маршрутизатор.")
	}
	a.say("%d cycles, up to %d hops, %d bytes of data. Addresses only: no names are looked up.",
		"Циклов: %d, хопов не больше %d, данных в пробе: %d байт. Только адреса: имена не запрашиваются.",
		start.Cycles, start.MaxHops, start.Size)
}

// nodeLabel marks hop 0 in the table.
const nodeLabel = "(the node, through the tunnel)"

// traceCells are a hop's address cells, a line each: who answered, with the answers of each where they are several
// and what a router said beside "time exceeded"; "???" for a hop that kept silent.
func traceCells(start *nikopb.TraceStart, hop *nikopb.TraceHop) []string {
	var cells []string
	for _, router := range hop.Routers {
		cell := plain(router.Address)
		if len(hop.Routers) > 1 {
			cell += fmt.Sprintf(" (%d)", router.Answers)
		}
		switch router.Outcome {
		case nikopb.PingProbe_UNREACHABLE:
			cell += fmt.Sprintf(" !unreachable (code %d)", router.Code)
		case nikopb.PingProbe_TOO_BIG:
			cell += fmt.Sprintf(" !too big (mtu %d)", router.Mtu)
		}
		cells = append(cells, cell)
	}
	if hop.Hop == 0 && start.GetNode() != nikopb.TraceStart_NODE_NONE {
		if len(cells) == 0 {
			return []string{nodeLabel}
		}
		cells[0] += " " + nodeLabel
	}
	if len(cells) == 0 {
		return []string{"???"}
	}
	return cells
}

// traceTable is the hops' table, as mtr's report: the hop, who answered, the loss, the probes, and the answers'
// times in milliseconds.
func traceTable(start *nikopb.TraceStart, summary *nikopb.TraceSummary) string {
	const head = "Address"
	width := utf8.RuneCountInString(head)
	lines := make([][]string, len(summary.Hops))
	for i, hop := range summary.Hops {
		lines[i] = traceCells(start, hop)
		for _, cell := range lines[i] {
			width = max(width, utf8.RuneCountInString(cell))
		}
	}
	pad := func(cell string) string { return cell + strings.Repeat(" ", width-utf8.RuneCountInString(cell)) }
	var b strings.Builder
	fmt.Fprintf(&b, "Hop  %s  %6s %5s %7s %7s %7s %7s %7s\n", pad(head), "Loss%", "Snt", "Last", "Avg", "Best", "Worst",
		"StDev")
	for i, hop := range summary.Hops {
		loss := 100.0
		if hop.Sent > 0 {
			loss = 100 * float64(hop.Sent-min(hop.Answered, hop.Sent)) / float64(hop.Sent)
		}
		fmt.Fprintf(&b, "%3d  %s  %5.1f%% %5d", hop.Hop, pad(lines[i][0]), loss, hop.Sent)
		for _, us := range []int64{hop.LastUs, hop.AvgUs, hop.BestUs, hop.WorstUs, hop.StddevUs} {
			if hop.Answered == 0 {
				fmt.Fprintf(&b, " %7s", "-")
			} else {
				fmt.Fprintf(&b, " %7.1f", float64(us)/1000)
			}
		}
		b.WriteByte('\n')
		for _, cell := range lines[i][1:] {
			fmt.Fprintf(&b, "     %s\n", cell)
		}
	}
	return b.String()
}

// traceEnd says how the way ended.
func (a *app) traceEnd(start *nikopb.TraceStart, summary *nikopb.TraceSummary) {
	last := &nikopb.TraceHop{}
	answered := false
	for _, hop := range summary.Hops {
		last = hop
		answered = answered || (len(hop.Routers) > 0)
	}
	router := &nikopb.TraceRouter{}
	for _, r := range last.Routers {
		if r.Outcome == nikopb.PingProbe_UNREACHABLE || r.Outcome == nikopb.PingProbe_TOO_BIG {
			router = r
		}
	}
	defer a.traceDirectNote(start, summary)
	switch summary.End {
	case nikopb.TraceSummary_END_DESTINATION:
		a.say("The destination answered at hop %d.", "Назначение ответило на хопе %d.", last.Hop)
		switch {
		case !summary.FirstLimitReached:
		case start.Node == nikopb.TraceStart_NODE_SENDS:
			a.say("It answered the probe with the hop limit 1: it is next to the node, or the node does not pass the\n"+
				"hop limit on. Then every destination looks one hop away, and this is no path.",
				"Оно ответило на пробу с пределом хопов 1: оно рядом с узлом, или узел не передаёт предел хопов.\n"+
					"Тогда любое назначение выглядит как один хоп, и это не путь.")
		case start.Node == nikopb.TraceStart_NODE_ROUTES:
			a.say("It answered the probe with the hop limit 1: it is the tunnel's far end itself, or that end answers\n"+
				"for it and does not route the probes on. Then this is no path.",
				"Оно ответило на пробу с пределом хопов 1: это сам дальний конец туннеля, или тот отвечает за него\n"+
					"и не маршрутизирует пробы дальше. Тогда это не путь.")
		}
	case nikopb.TraceSummary_END_UNREACHABLE:
		a.say("The way ends at hop %d: %s says the destination is unreachable (ICMP code %d).",
			"Путь кончается на хопе %d: %s отвечает, что назначение недостижимо (код ICMP %d).", last.Hop,
			plain(router.Address), router.Code)
	case nikopb.TraceSummary_END_TOO_BIG:
		a.say("The way ends at hop %d: %s says the probe is too big, the largest packet that passes is %d bytes.",
			"Путь кончается на хопе %d: %s отвечает, что проба слишком велика, проходит пакет не больше %d байт.",
			last.Hop, plain(router.Address), router.Mtu)
	case nikopb.TraceSummary_END_PROHIBITED:
		a.say("No probe was sent: there are no hops to show.", "Ни одна проба не ушла: хопов нет.")
	default:
		if answered {
			a.say("The destination did not answer: the way is shown as far as anyone answered, within %d hops.",
				"Назначение не ответило: путь показан, пока кто-то отвечал, в пределах %d хопов.", start.MaxHops)
		} else {
			a.say("Nobody answered: no router after the node, and not the destination.",
				"Никто не ответил: ни один маршрутизатор за узлом и не назначение.")
		}
	}
}

// traceDirectNote: a direct outbound sends from this computer, and on Linux the ping socket of an unprivileged
// process gets no ICMP errors (no IP_RECVERR): "time exceeded" never arrives, whatever the routers say. Said where
// the hops before the destination all kept silent.
func (a *app) traceDirectNote(start *nikopb.TraceStart, summary *nikopb.TraceSummary) {
	if start.Node != nikopb.TraceStart_NODE_NONE || summary.End == nikopb.TraceSummary_END_PROHIBITED {
		return
	}
	silent := 0
	for _, hop := range summary.Hops {
		for _, router := range hop.Routers {
			if router.Outcome == nikopb.PingProbe_TIME_EXCEEDED {
				return
			}
		}
		if len(hop.Routers) == 0 {
			silent++
		}
	}
	if silent == 0 {
		return
	}
	a.say("No router answered \"time exceeded\". With a direct outbound the probes go from this computer, and an\n"+
		"unprivileged nikod on Linux gets no ICMP errors on its ping socket: every hop before the destination looks\n"+
		"silent whatever the routers say. Run nikod with privileges, or trace through a node.",
		"Никто не ответил «time exceeded». При прямом выходе пробы идут с этого компьютера, а nikod без прав в Linux не\n"+
			"получает ошибок ICMP на своём сокете ping: каждый хоп до назначения выглядит молчащим, что бы ни сказали\n"+
			"маршрутизаторы. Запустите nikod с правами или трассируйте через узел.")
}

// The trace as --json gives it: the daemon's start and summary, the times in microseconds.
type tracedRouter struct {
	Address string `json:"address"`
	Answers uint32 `json:"answers"`
	// time_exceeded, reply (the destination), unreachable (with its code), too_big (with its mtu)
	Outcome string `json:"outcome"`
	Code    uint32 `json:"code,omitempty"`
	MTU     uint32 `json:"mtu,omitempty"`
}

type tracedHop struct {
	Hop uint32 `json:"hop"`
	// the node itself (hop 0), not a router after it
	Node     bool           `json:"node,omitempty"`
	Routers  []tracedRouter `json:"routers"`
	Sent     uint32         `json:"sent"`
	Answered uint32         `json:"answered"`
	// in percent
	Loss     float64 `json:"loss"`
	LastUs   int64   `json:"last_us"`
	AvgUs    int64   `json:"avg_us"`
	BestUs   int64   `json:"best_us"`
	WorstUs  int64   `json:"worst_us"`
	StddevUs int64   `json:"stddev_us"`
}

type tracedReport struct {
	Host         string `json:"host"`
	Address      string `json:"address"`
	Outbound     string `json:"outbound"`
	OutboundType string `json:"outbound_type"`
	// the profile the core runs (not the connected one), where the daemon tells it
	Profile *tracedProfile `json:"profile,omitempty"`
	// how the profile shows its node, hop 0: sends (the node sends the probes itself, hop 0 is timed by an echo it
	// refuses), routes (the tunnel's far end answers the hop limit 1), none (no node: sent from this computer)
	Node    string `json:"node"`
	Cycles  uint32 `json:"cycles"`
	MaxHops uint32 `json:"max_hops"`
	Size    uint32 `json:"size"`
	// destination, unreachable, too_big, prohibited (no probe sent: an address a raycontrol node does not ping, as a
	// daemon of 1.69.3's test builds said it), none (not reached)
	End               string      `json:"end"`
	FirstLimitReached bool        `json:"first_limit_reached"`
	Interrupted       bool        `json:"interrupted"`
	Sent              uint32      `json:"sent"`
	Hops              []tracedHop `json:"hops"`
}

func traceReport(host string, start *nikopb.TraceStart, connected *tracedProfile, summary *nikopb.TraceSummary,
	interrupted bool) tracedReport {
	lower := func(name, prefix string) string { return strings.ToLower(strings.TrimPrefix(name, prefix)) }
	report := tracedReport{Host: host, Address: start.Address, Outbound: start.Outbound, OutboundType: start.OutboundType,
		Profile: connected, Node: lower(start.Node.String(), "NODE_"), Cycles: start.Cycles, MaxHops: start.MaxHops,
		Size: start.Size, End: lower(summary.End.String(), "END_"), FirstLimitReached: summary.FirstLimitReached,
		Interrupted: interrupted, Sent: summary.Sent, Hops: []tracedHop{}}
	for _, hop := range summary.Hops {
		line := tracedHop{Hop: hop.Hop, Node: hop.Hop == 0 && start.Node != nikopb.TraceStart_NODE_NONE,
			Routers: []tracedRouter{}, Sent: hop.Sent, Answered: hop.Answered, Loss: 100, LastUs: hop.LastUs,
			AvgUs: hop.AvgUs, BestUs: hop.BestUs, WorstUs: hop.WorstUs, StddevUs: hop.StddevUs}
		if hop.Sent > 0 {
			line.Loss = math.Round(1000*float64(hop.Sent-min(hop.Answered, hop.Sent))/float64(hop.Sent)) / 10
		}
		for _, router := range hop.Routers {
			line.Routers = append(line.Routers, tracedRouter{Address: router.Address, Answers: router.Answers,
				Outcome: strings.ToLower(router.Outcome.String()), Code: router.Code, MTU: router.Mtu})
		}
		report.Hops = append(report.Hops, line)
	}
	return report
}
