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
	"time"

	"libcore/nikopb"
)

// ping: ICMP echo through the connected profile (NikoService.Ping), with no TUN and no privileges: the daemon hands
// the echo requests to the ICMP port of the running core's outbound, where the profile has one (a naive profile of a
// raycontrol node with ICMP on, a WireGuard profile). Its lines are ping's own, in every locale, as the tools that
// read ping's output take them; what the daemon refuses is said in the run's language.
//
//	PING one.one.one.one (1.1.1.1) 56 bytes of data, through proxy (naive)[, ttl 3]
//	64 bytes from 1.1.1.1: icmp_seq=1 time=23.4 ms
//	From 198.51.100.1: icmp_seq=2 Time to live exceeded
//	no answer for icmp_seq=3
//	--- one.one.one.one ping statistics ---
//	3 packets transmitted, 1 received, 1 errors, 66.7% packet loss
//	rtt min/avg/max/mdev = 23.400/23.400/23.400/0.000 ms
//
// It fails (1) where no reply came at all, as ping does. Interrupted, it says the statistics of what it had seen.
func (a *app) pingCommand(flags *endpointFlags, args []string) error {
	set := flag.NewFlagSet("ping", flag.ContinueOnError)
	count := set.Uint("c", 0, "")
	interval := set.Float64("i", 0, "")
	size := set.Int("s", -1, "")
	wait := set.Float64("W", 0, "")
	ttl := set.Uint("t", 0, "")
	args, err := parse(set, flags, args)
	if err != nil {
		return err
	}
	if len(args) != 1 {
		return usageError{a.t("ping takes one host", "ping принимает один хост")}
	}
	host := args[0]
	request := &nikopb.PingRequest{Host: host, Count: uint32(*count), Ttl: uint32(*ttl)}
	// the daemon's bounds are its own to say (INVALID_ARGUMENT); here only what the request cannot carry
	if *count > math.MaxUint32 || *ttl > math.MaxUint32 || *interval < 0 || *interval > 3600 || *wait < 0 ||
		*wait > 3600 || *size < -1 || *size > math.MaxInt32 {
		return usageError{a.t("ping: -c, -i, -s, -W and -t take numbers that are not negative",
			"ping: -c, -i, -s, -W и -t принимают неотрицательные числа")}
	}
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
	stream, err := c.niko.Ping(ctx, request)
	if err != nil {
		return a.callError(err)
	}
	// what the stream said so far: the statistics of an interrupted run are counted here
	var seen pingSeen
	var summary *nikopb.PingSummary
	for summary == nil {
		reply, err := stream.Recv()
		if err != nil {
			// interrupted: the statistics of what came
			if ctx.Err() != nil && seen.started {
				break
			}
			if errors.Is(err, io.EOF) {
				return a.fail("the ping ended without its statistics", "ping закончился без статистики")
			}
			return a.callError(err)
		}
		switch {
		case reply.Start != nil:
			// an older service ignores the field: the probes would go with 64 and look like a path that has none
			if *ttl > 0 && reply.Start.Ttl == 0 {
				return a.fail("the service does not set a hop limit: it needs API 14", "служба не задаёт предел хопов: нужен API 14")
			}
			seen.started = true
			// the TTL is said where one was asked: a router where it ends answers "time to live exceeded"
			limit := ""
			if *ttl > 0 && reply.Start.Ttl > 0 {
				limit = fmt.Sprintf(", ttl %d", reply.Start.Ttl)
			}
			fmt.Fprintf(a.stdout, "PING %s (%s) %d bytes of data, through %s (%s)%s\n", plain(host),
				plain(reply.Start.Address), reply.Start.Size, plain(reply.Start.Outbound), plain(reply.Start.OutboundType),
				limit)
		case reply.Probe != nil:
			seen.add(reply.Probe)
			fmt.Fprintln(a.stdout, pingLine(reply.Probe))
		case reply.Summary != nil:
			summary = reply.Summary
		}
	}
	if summary == nil {
		summary = seen.summary()
	}
	fmt.Fprintf(a.stdout, "--- %s ping statistics ---\n", plain(host))
	loss := 100.0
	if summary.Sent > 0 {
		loss = 100 * float64(summary.Sent-summary.Received) / float64(summary.Sent)
	}
	errorsSaid := ""
	if summary.Errors > 0 {
		errorsSaid = fmt.Sprintf(" %d errors,", summary.Errors)
	}
	fmt.Fprintf(a.stdout, "%d packets transmitted, %d received,%s %s%% packet loss\n", summary.Sent, summary.Received,
		errorsSaid, trimFloat(loss))
	if summary.Received > 0 {
		fmt.Fprintf(a.stdout, "rtt min/avg/max/mdev = %.3f/%.3f/%.3f/%.3f ms\n", float64(summary.RttMinUs)/1000,
			float64(summary.RttAvgUs)/1000, float64(summary.RttMaxUs)/1000, float64(summary.RttMdevUs)/1000)
		return nil
	}
	return a.fail("no reply from %s", "нет ответа от %s", plain(host))
}

// pingLine is a probe's outcome as ping says it.
func pingLine(p *nikopb.PingProbe) string {
	switch p.Outcome {
	case nikopb.PingProbe_REPLY:
		return fmt.Sprintf("%d bytes from %s: icmp_seq=%d time=%s ms", p.Bytes, plain(p.From), p.Seq, pingTime(p.RttUs))
	case nikopb.PingProbe_TIMEOUT:
		return fmt.Sprintf("no answer for icmp_seq=%d", p.Seq)
	case nikopb.PingProbe_UNREACHABLE:
		return fmt.Sprintf("From %s: icmp_seq=%d Destination unreachable (code %d)", plain(p.From), p.Seq, p.Code)
	case nikopb.PingProbe_TIME_EXCEEDED:
		return fmt.Sprintf("From %s: icmp_seq=%d Time to live exceeded", plain(p.From), p.Seq)
	case nikopb.PingProbe_TOO_BIG:
		return fmt.Sprintf("From %s: icmp_seq=%d Packet too big (mtu = %d)", plain(p.From), p.Seq, p.Mtu)
	}
	return fmt.Sprintf("icmp_seq=%d %s", p.Seq, p.Outcome)
}

// pingTime is a round trip in milliseconds as ping writes it: three significant digits under 100 ms.
func pingTime(us int64) string {
	ms := float64(us) / 1000
	switch {
	case ms < 1:
		return fmt.Sprintf("%.3f", ms)
	case ms < 10:
		return fmt.Sprintf("%.2f", ms)
	case ms < 100:
		return fmt.Sprintf("%.1f", ms)
	}
	return fmt.Sprintf("%.0f", ms)
}

// trimFloat is a percentage with one digit after the point, or none where it is whole.
func trimFloat(v float64) string {
	if v == math.Trunc(v) {
		return fmt.Sprintf("%.0f", v)
	}
	return fmt.Sprintf("%.1f", v)
}

// pingSeen are the probes a run's stream gave before it was interrupted: the statistics the daemon had no time to
// send.
type pingSeen struct {
	started        bool
	probes, errors uint32
	rtts           []time.Duration
}

func (s *pingSeen) add(p *nikopb.PingProbe) {
	s.probes++
	switch p.Outcome {
	case nikopb.PingProbe_REPLY:
		s.rtts = append(s.rtts, time.Duration(p.RttUs)*time.Microsecond)
	case nikopb.PingProbe_TIMEOUT:
	default:
		s.errors++
	}
}

// summary counts the probes whose outcome came: one sent and not yet answered when the run was interrupted is not
// among them, as ping leaves it out.
func (s *pingSeen) summary() *nikopb.PingSummary {
	summary := &nikopb.PingSummary{Sent: s.probes, Received: uint32(len(s.rtts)), Errors: s.errors}
	if len(s.rtts) == 0 {
		return summary
	}
	var sum, squares float64
	low, high := s.rtts[0], s.rtts[0]
	for _, rtt := range s.rtts {
		low, high = min(low, rtt), max(high, rtt)
		sum += float64(rtt)
		squares += float64(rtt) * float64(rtt)
	}
	mean := sum / float64(len(s.rtts))
	summary.RttMinUs, summary.RttMaxUs = low.Microseconds(), high.Microseconds()
	summary.RttAvgUs = time.Duration(mean).Microseconds()
	summary.RttMdevUs = time.Duration(math.Sqrt(max(squares/float64(len(s.rtts))-mean*mean, 0))).Microseconds()
	return summary
}
