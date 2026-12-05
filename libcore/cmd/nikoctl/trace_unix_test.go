//go:build unix

package main

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"libcore/nikopb"
)

// Interrupted, a trace shows the table of the probes whose outcome had come, counted as the daemon counts them.
func TestTraceInterrupted(t *testing.T) {
	d := newFakeDaemon()
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	fakeTrace.Lock()
	fakeTrace.replies = []*nikopb.TraceReply{traceStart(nikopb.TraceStart_NODE_SENDS, "naive"),
		{Probe: &nikopb.TraceProbe{Hop: 0, Cycle: 1, Outcome: nikopb.PingProbe_UNREACHABLE, From: "127.0.0.1", Code: 13, RttUs: 40000}},
		{Probe: &nikopb.TraceProbe{Hop: 1, Cycle: 1, Outcome: nikopb.PingProbe_TIME_EXCEEDED, From: "198.51.100.11", RttUs: 41000}},
		{Probe: &nikopb.TraceProbe{Hop: 2, Cycle: 1, Outcome: nikopb.PingProbe_TIMEOUT}},
		{Probe: &nikopb.TraceProbe{Hop: 1, Cycle: 2, Outcome: nikopb.PingProbe_TIME_EXCEEDED, From: "198.51.100.11", RttUs: 43000}},
	}
	fakeTrace.err = nil
	sent, hold := make(chan struct{}), make(chan struct{})
	fakeTrace.sent, fakeTrace.hold = sent, hold
	fakeTrace.Unlock()
	defer func() {
		close(hold)
		fakeTrace.Lock()
		fakeTrace.sent, fakeTrace.hold = nil, nil
		fakeTrace.Unlock()
	}()
	go func() {
		// the daemon was asked, so nikoctl already takes the interrupt itself; what it sent is read by then
		<-sent
		time.Sleep(300 * time.Millisecond)
		syscall.Kill(os.Getpid(), syscall.SIGINT)
	}()
	code, out, stderr := c.run("trace", "203.0.113.20")
	want := `Hop  Address                          Loss%   Snt    Last     Avg    Best   Worst   StDev
  0  (the node, through the tunnel)    0.0%     1    40.0    40.0    40.0    40.0     0.0
  1  198.51.100.11                     0.0%     2    43.0    42.0    41.0    43.0     1.0
  2  ???                             100.0%     1       -       -       -       -       -
Interrupted: the table of the probes whose outcome came.
The destination did not answer: the way is shown as far as anyone answered, within 30 hops.
`
	if code != exitOK || !strings.HasSuffix(out, want) {
		t.Fatalf("%d\n%s%s\nwant:\n%s", code, out, stderr, want)
	}
}
