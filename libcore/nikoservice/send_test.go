package nikoservice

import (
	"context"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
)

// The messages of a run go to the stream in their order, and the run ends after the last was delivered.
func TestBufferedSend(t *testing.T) {
	var mu sync.Mutex
	var got []int
	send, finish := bufferedSend(context.Background(), func(n int) error {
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
// core's own end.
func TestBufferedSendStalled(t *testing.T) {
	old := sendStall
	sendStall = 200 * time.Millisecond
	defer func() { sendStall = old }()
	stuck := make(chan struct{})
	defer close(stuck)
	stream := func(int) error {
		<-stuck
		return nil
	}

	// the buffer fills and the run is told so, within the stall
	send, finish := bufferedSend(context.Background(), stream)
	started := time.Now()
	var err error
	for i := 0; err == nil && i < 10*sendBuffer; i++ {
		err = send(i)
	}
	if code(err) != codes.Unavailable || time.Since(started) > 5*time.Second {
		t.Fatalf("a stalled client: %v after %v", err, time.Since(started))
	}
	finish(err)

	// the run's end (the core stopped) frees it at once, with no stall waited
	run, stop := context.WithCancel(context.Background())
	send, finish = bufferedSend(run, stream)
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

	// the last messages wait for a client that is slow, not for one that is gone
	sendStall = 200 * time.Millisecond
	send, finish = bufferedSend(context.Background(), stream)
	send(1)
	started = time.Now()
	if err = finish(nil); code(err) != codes.Unavailable || time.Since(started) > 5*time.Second {
		t.Fatalf("finish: %v after %v", err, time.Since(started))
	}
}
