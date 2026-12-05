package main

import (
	"strings"
	"sync"
	"testing"

	"libcore/nikopb"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// fakePing is what the fake daemon answers a Ping with, and what it was asked.
var fakePing struct {
	sync.Mutex
	asked   []*nikopb.PingRequest
	replies []*nikopb.PingReply
	err     error
}

func (f fakeNiko) Ping(request *nikopb.PingRequest, stream grpc.ServerStreamingServer[nikopb.PingReply]) error {
	fakePing.Lock()
	defer fakePing.Unlock()
	fakePing.asked = append(fakePing.asked, request)
	for _, reply := range fakePing.replies {
		if err := stream.Send(reply); err != nil {
			return err
		}
	}
	return fakePing.err
}

// notPublicRefusal is the daemon's refusal of an address a raycontrol node does not ping (nikoservice's
// notPublicRefused).
const notPublicRefusal = "Niko sends no probes to 10.0.0.1 through the raycontrol node of the outbound proxy (naive): " +
	"the node refuses an address that is not public (private, CGNAT, loopback, link-local, multicast, IPv6 with IPv4 " +
	"inside, reserved)"

// ping: the daemon's run in ping's own lines, the flags as the request's fields; it fails where no reply came, and
// with the daemon's words where the profile carries no ICMP.
func TestPing(t *testing.T) {
	d := newFakeDaemon()
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	start := &nikopb.PingReply{Start: &nikopb.PingStart{Address: "203.0.113.1", Outbound: "proxy", OutboundType: "naive", Size: 56}}
	fakePing.replies = []*nikopb.PingReply{start,
		{Probe: &nikopb.PingProbe{Seq: 1, Outcome: nikopb.PingProbe_REPLY, From: "203.0.113.1", RttUs: 23456, Bytes: 64}},
		{Probe: &nikopb.PingProbe{Seq: 2, Outcome: nikopb.PingProbe_TIME_EXCEEDED, From: "198.51.100.1"}},
		{Probe: &nikopb.PingProbe{Seq: 3, Outcome: nikopb.PingProbe_TIMEOUT}},
		{Probe: &nikopb.PingProbe{Seq: 4, Outcome: nikopb.PingProbe_TOO_BIG, From: "198.51.100.1", Code: 4, Mtu: 1400}},
		{Probe: &nikopb.PingProbe{Seq: 5, Outcome: nikopb.PingProbe_UNREACHABLE, From: "203.0.113.1", Code: 13}},
		{Probe: &nikopb.PingProbe{Seq: 6, Outcome: nikopb.PingProbe_REPLY, From: "203.0.113.1", RttUs: 512, Bytes: 64}},
		{Summary: &nikopb.PingSummary{Sent: 6, Received: 2, Errors: 3, RttMinUs: 512, RttAvgUs: 11984, RttMaxUs: 23456, RttMdevUs: 11472}},
	}
	out := c.ok("ping", "host.example", "-c", "6", "-i", "0.2", "-s", "56", "-W", "1.5")
	want := `PING host.example (203.0.113.1) 56 bytes of data, through proxy (naive)
64 bytes from 203.0.113.1: icmp_seq=1 time=23.5 ms
From 198.51.100.1: icmp_seq=2 Time to live exceeded
no answer for icmp_seq=3
From 198.51.100.1: icmp_seq=4 Packet too big (mtu = 1400)
From 203.0.113.1: icmp_seq=5 Destination unreachable (code 13)
64 bytes from 203.0.113.1: icmp_seq=6 time=0.512 ms
--- host.example ping statistics ---
6 packets transmitted, 2 received, 3 errors, 66.7% packet loss
rtt min/avg/max/mdev = 0.512/11.984/23.456/11.472 ms
`
	if out != want {
		t.Fatalf("ping:\n%s\nwant:\n%s", out, want)
	}
	if asked := fakePing.asked[0]; asked.Host != "host.example" || asked.Count != 6 || asked.IntervalMs != 200 ||
		asked.Size == nil || *asked.Size != 56 || asked.TimeoutMs != 1500 {
		t.Fatalf("asked: %v", asked)
	}
	// the defaults are the daemon's: nothing asked but the host; -s 0 is asked
	c.ok("ping", "203.0.113.1")
	c.ok("ping", "-s", "0", "203.0.113.1")
	if asked := fakePing.asked[1]; asked.Count != 0 || asked.IntervalMs != 0 || asked.Size != nil || asked.TimeoutMs != 0 {
		t.Fatalf("asked: %v", asked)
	}
	if asked := fakePing.asked[2]; asked.Size == nil || *asked.Size != 0 {
		t.Fatalf("asked: %v", asked)
	}

	// no reply at all: the statistics, and a failure, as ping's
	fakePing.replies = []*nikopb.PingReply{start, {Probe: &nikopb.PingProbe{Seq: 1, Outcome: nikopb.PingProbe_TIMEOUT}},
		{Summary: &nikopb.PingSummary{Sent: 1}}}
	code, out, stderr := c.run("ping", "203.0.113.9", "-c", "1")
	if code != exitError || !strings.Contains(out, "1 packets transmitted, 0 received, 100% packet loss\n") ||
		strings.Contains(out, "rtt") || !strings.Contains(stderr, "no reply from 203.0.113.9") {
		t.Fatalf("all lost: %d\n%s%s", code, out, stderr)
	}
	// a profile without ICMP: the daemon's words, nothing else
	fakePing.replies, fakePing.err = nil, status.Error(codes.FailedPrecondition,
		"no ICMP through this profile: its outbound proxy (vless) carries none")
	code, out, stderr = c.run("ping", "203.0.113.1")
	if code != exitError || out != "" || !strings.Contains(stderr, "no ICMP through this profile: its outbound proxy (vless)") {
		t.Fatalf("no ICMP: %d\n%s%s", code, out, stderr)
	}
	// an address a raycontrol node does not ping: Niko's refusal before any probe, said as such and not as an answer
	// of the node's or the address's, in the run's language
	fakePing.replies, fakePing.err = nil, status.Error(codes.InvalidArgument, notPublicRefusal)
	code, out, stderr = c.run("ping", "10.0.0.1")
	if code != exitError || out != "" || stderr != "nikoctl: "+notPublicRefusal+"\n" {
		t.Fatalf("not public: %d\n%s%s", code, out, stderr)
	}
	ru := newCLI(t, "NIKOD_ADDRESS", c.env["NIKOD_ADDRESS"], "LANG", "ru_RU.UTF-8")
	code, out, stderr = ru.run("ping", "10.0.0.1")
	if code != exitError || out != "" || stderr != "nikoctl: Niko не шлёт проб на 10.0.0.1 через узел raycontrol: узел "+
		"отклоняет адрес, который не публичный (частный, CGNAT, loopback, link-local, multicast, IPv6 с IPv4 внутри, "+
		"зарезервированный)\n" {
		t.Fatalf("not public, in Russian: %d\n%s%s", code, out, stderr)
	}
	// another INVALID_ARGUMENT is the daemon's words as they are
	fakePing.err = status.Error(codes.InvalidArgument, "ttl 65: the node of the outbound proxy (naive) sends an echo with 64 at most")
	if _, _, stderr = ru.run("ping", "-t", "65", "203.0.113.1"); stderr != "nikoctl: ttl 65: the node of the outbound "+
		"proxy (naive) sends an echo with 64 at most\n" {
		t.Fatalf("ttl 65, in Russian: %s", stderr)
	}
	// a stream the daemon ended midway (the core stopped): its error after what came
	fakePing.replies, fakePing.err = []*nikopb.PingReply{start}, status.Error(codes.Aborted, "the core stopped during the ping")
	if stderr = c.fails(exitError, "ping", "203.0.113.1"); !strings.Contains(stderr, "the core stopped") {
		t.Fatalf("stopped: %s", stderr)
	}
	fakePing.err = nil
	for _, args := range [][]string{{"ping"}, {"ping", "a", "b"}, {"ping", "a", "-c", "x"}, {"ping", "a", "-i", "-1"},
		{"ping", "a", "-s", "-2"}, {"ping", "a", "-W", "-1"}} {
		c.fails(exitUsage, args...)
	}
	// a name with an escape sequence does not reach the terminal as one
	fakePing.replies = []*nikopb.PingReply{start, {Summary: &nikopb.PingSummary{Sent: 1}}}
	if _, out, _ = c.run("ping", "evil\x1b[2Jhost"); strings.Contains(out, "\x1b") {
		t.Fatalf("an escape sequence printed: %q", out)
	}
}

// The statistics of an interrupted run are those of the probes whose outcome came.
func TestPingSeen(t *testing.T) {
	var seen pingSeen
	for _, p := range []*nikopb.PingProbe{{Seq: 1, Outcome: nikopb.PingProbe_REPLY, RttUs: 1000},
		{Seq: 2, Outcome: nikopb.PingProbe_TIMEOUT}, {Seq: 3, Outcome: nikopb.PingProbe_UNREACHABLE},
		{Seq: 4, Outcome: nikopb.PingProbe_REPLY, RttUs: 3000}} {
		seen.add(p)
	}
	if s := seen.summary(); s.Sent != 4 || s.Received != 2 || s.Errors != 1 || s.RttMinUs != 1000 || s.RttAvgUs != 2000 ||
		s.RttMaxUs != 3000 || s.RttMdevUs != 1000 {
		t.Fatalf("%v", s)
	}
	if s := (&pingSeen{}).summary(); s.Sent != 0 || s.Received != 0 || s.RttAvgUs != 0 {
		t.Fatalf("nothing seen: %v", s)
	}
}
