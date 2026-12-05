package nikoservice

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"libcore/nikopb"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
)

// The messages of a run go to the stream in their order, and the run ends after the last was delivered.
func TestBufferedSend(t *testing.T) {
	var mu sync.Mutex
	var got []int
	send, finish, wait := bufferedSend(context.Background(), func(n int) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, n)
		return nil
	})
	for i := 0; i < 3*sendBuffer; i++ {
		if err := send(i); err != nil {
			t.Fatal(err)
		}
	}
	if err := finish(nil); err != nil {
		t.Fatal(err)
	}
	wait()
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3*sendBuffer {
		t.Fatalf("%d delivered", len(got))
	}
	for i, n := range got {
		if n != i {
			t.Fatalf("message %d is %d", i, n)
		}
	}
}

// A client that does not read blocks the stream's send: the run is not held for it, beyond sendStall and beyond the
// core's own end; and the writer is still in the stream's send then, so the handler (wait) waits for it, and what is
// queued is dropped once the run has given up.
func TestBufferedSendStalled(t *testing.T) {
	old := sendStall
	sendStall = 200 * time.Millisecond
	defer func() { sendStall = old }()
	stuck := make(chan struct{})
	var sends atomic.Int64
	stream := func(int) error {
		sends.Add(1)
		<-stuck
		return nil
	}
	ended := func(wait func()) chan struct{} {
		done := make(chan struct{})
		go func() {
			wait()
			close(done)
		}()
		return done
	}
	notYet := func(done chan struct{}) {
		t.Helper()
		select {
		case <-done:
			t.Fatal("the writer was waited for while it was still in the stream's send")
		case <-time.After(100 * time.Millisecond):
		}
	}

	// the buffer fills and the run is told so, within the stall
	send, finish, wait := bufferedSend(context.Background(), stream)
	started := time.Now()
	var err error
	for i := 0; err == nil && i < 10*sendBuffer; i++ {
		err = send(i)
	}
	if code(err) != codes.Unavailable || time.Since(started) > 5*time.Second {
		t.Fatalf("a stalled client: %v after %v", err, time.Since(started))
	}
	finish(err)
	done := ended(wait)
	notYet(done)
	close(stuck)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the writer did not end when the client read again")
	}
	// what the buffer held was dropped, not sent: the one message in the stream's send was all
	if n := sends.Load(); n != 1 {
		t.Fatalf("%d messages went to the stream after the run gave up", n)
	}

	// the run's end (the core stopped) frees it at once, with no stall waited
	stuck = make(chan struct{})
	sends.Store(0)
	run, stop := context.WithCancel(context.Background())
	send, finish, wait = bufferedSend(run, stream)
	for i := 0; i < sendBuffer+1; i++ {
		send(i)
	}
	go func() {
		time.Sleep(20 * time.Millisecond)
		stop()
	}()
	sendStall = time.Minute
	started = time.Now()
	for err = nil; err == nil; err = send(0) {
	}
	if err != context.Canceled || time.Since(started) > 5*time.Second {
		t.Fatalf("the run ended: %v after %v", err, time.Since(started))
	}
	finish(err)
	done = ended(wait)
	notYet(done)
	close(stuck)
	<-done

	// the last messages wait for a client that is slow, not for one that is gone
	stuck = make(chan struct{})
	sendStall = 200 * time.Millisecond
	send, finish, wait = bufferedSend(context.Background(), stream)
	send(1)
	started = time.Now()
	if err = finish(nil); code(err) != codes.Unavailable || time.Since(started) > 5*time.Second {
		t.Fatalf("finish: %v after %v", err, time.Since(started))
	}
	done = ended(wait)
	notYet(done)
	close(stuck)
	<-done
	stuck = make(chan struct{})
}

// stalledStream is a client that has stopped reading: its Send blocks until the stream's context ends or it is let go.
type stalledStream[M any] struct {
	grpc.ServerStream
	ctx     context.Context
	let     chan struct{}
	entered chan struct{}
	once    sync.Once
}

func (s *stalledStream[M]) Context() context.Context { return s.ctx }

func (s *stalledStream[M]) Send(*M) error {
	s.once.Do(func() { close(s.entered) })
	select {
	case <-s.let:
		return nil
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

// A trace to a client that stopped reading ends its run (the core is let go and the next trace may start), but the
// handler returns only once the stream's send has returned, never before: nothing is sent to a stream the handler
// has left.
func TestTraceStalledClient(t *testing.T) {
	oldStall, oldBuffer := sendStall, sendBuffer
	sendStall, sendBuffer = 150*time.Millisecond, 4
	defer func() { sendStall, sendBuffer = oldStall, oldBuffer }()
	node := &icmpNode{ways: traceWays()}
	core, _ := pingCore(t, node, nodeOutbounds)
	s := pingServer(core)
	client := serve(t, s)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := &stalledStream[nikopb.TraceReply]{ctx: ctx, let: make(chan struct{}), entered: make(chan struct{})}
	returned := make(chan error, 1)
	go func() {
		returned <- s.Trace(&nikopb.TraceRequest{Host: traceFar.String(), MaxHops: 10, Cycles: 5, Rate: traceMaxRate,
			IntervalMs: 100, TimeoutMs: 300}, stream)
	}()
	<-stream.entered
	// the run gives up on the client; the handler is still in the stream's send and does not return
	select {
	case err := <-returned:
		t.Fatalf("the handler returned with its writer in the stream's send: %v", err)
	case <-time.After(1500 * time.Millisecond):
	}
	// the next trace is served meanwhile: the stalled one holds neither the core nor the one-at-a-time lock
	run, err := runTrace(t, client, &nikopb.TraceRequest{Host: traceFar.String(), MaxHops: 10, Cycles: 1, Rate: traceMaxRate,
		TimeoutMs: 300})
	if err != nil || run.summary == nil || run.summary.End != nikopb.TraceSummary_END_DESTINATION {
		t.Fatalf("a trace beside the stalled one: %+v %v", run, err)
	}
	// the client goes away: its stream's send returns, then the handler, saying what happened
	cancel()
	select {
	case err := <-returned:
		if code(err) != codes.Unavailable && code(err) != codes.Canceled {
			t.Fatalf("the stalled trace ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the handler did not return when the client went away")
	}
}
