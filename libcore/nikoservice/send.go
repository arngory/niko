package nikoservice

import (
	"context"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// A run of Ping or Trace holds the core (Instance.Hold) while it runs, and stream.Send is not tied to the core's
// context: a client that stops reading (a terminal under Ctrl-Z) fills the HTTP/2 window with a trace's messages (up
// to 3000 probes), Send blocks, and a stop of the core, or another user's Connect, waits for the run. So the run
// hands its messages to a writer of its own through a buffer, and gives up on a client that does not take them.
const (
	// sendBuffer messages wait for the writer
	sendBuffer = 256
)

// sendStall is how long a run waits for room in the buffer, and after its last message for the writer to deliver the
// rest, before it ends the run: a client that does not read for so long is not served.
var sendStall = 10 * time.Second

// bufferedSend gives a run a send that does not block on the stream: messages go to a writer that calls the stream's
// send. The send ends with the run's context, and fails after sendStall of a full buffer. finish is called with the
// run's own error once the run has sent its last message: it waits (as long) for the writer to deliver what is
// left, and returns the error that the run should end with. The writer ends with its stream, which ends when the
// handler returns.
func bufferedSend[M any](run context.Context, send func(M) error) (func(M) error, func(error) error) {
	queue := make(chan M, sendBuffer)
	delivered := make(chan struct{})
	var mu sync.Mutex
	var failed error
	go func() {
		defer close(delivered)
		for message := range queue {
			if err := send(message); err != nil {
				mu.Lock()
				failed = err
				mu.Unlock()
				// whoever fills the buffer is told by its timeout; the rest is dropped as it comes
				for range queue {
				}
				return
			}
		}
	}()
	failure := func() error {
		mu.Lock()
		defer mu.Unlock()
		return failed
	}
	stalled := status.Error(codes.Unavailable, "the client does not read the run's messages")
	enqueue := func(message M) error {
		if err := failure(); err != nil {
			return err
		}
		select {
		case queue <- message:
			return nil
		default:
		}
		timer := time.NewTimer(sendStall)
		defer timer.Stop()
		select {
		case queue <- message:
			return nil
		case <-run.Done():
			return run.Err()
		case <-timer.C:
			return stalled
		}
	}
	finish := func(runErr error) error {
		close(queue)
		// what the run sent before it failed is delivered too, as far as the client takes it
		timer := time.NewTimer(sendStall)
		defer timer.Stop()
		select {
		case <-delivered:
			if runErr != nil {
				return runErr
			}
			return failure()
		case <-run.Done():
			return run.Err()
		case <-timer.C:
			if runErr != nil {
				return runErr
			}
			return stalled
		}
	}
	return enqueue, finish
}
