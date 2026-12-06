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
//
// The writer never outlives the handler: grpc-go does not allow SendMsg once the handler has returned (the status is
// written then). So the run's part ends as soon as it must (the core's Hold is released with it) and the handler,
// outside the core's hold and with nothing of its own held, waits for the writer to exit: a client that goes away
// ends its stream's context and its blocked Send returns at once; one that only stopped reading keeps the handler
// waiting, which holds nothing now.
var sendBuffer = 256

// sendStall is how long a run waits for room in the buffer, and after its last message for the writer to deliver the
// rest, before it ends the run: a client that does not read for so long is not served.
var sendStall = 10 * time.Second

// bufferedSend gives a run a send that does not block on the stream: messages go to a writer that calls the stream's
// send. The send ends with the run's context, and fails after sendStall of a full buffer. finish is called with the
// run's own error once the run has sent its last message: it waits (as long) for the writer to deliver what is
// left, and returns the error that the run should end with; where it gives up the writer drops what is queued.
// wait is called by the handler after the run's part is over and whatever the run held is let go: it returns once
// the writer has exited, which is when the stream may be left.
func bufferedSend[M any](run context.Context, send func(M) error) (enqueue func(M) error, finish func(error) error, wait func()) {
	queue := make(chan M, sendBuffer)
	delivered := make(chan struct{})
	givenUp := make(chan struct{})
	var giveUp sync.Once
	abandon := func() { giveUp.Do(func() { close(givenUp) }) }
	var mu sync.Mutex
	var failed error
	go func() {
		defer close(delivered)
		for message := range queue {
			select {
			case <-givenUp:
				// the run gave up on the client: what is queued is dropped, no more is sent
				continue
			default:
			}
			if err := send(message); err != nil {
				mu.Lock()
				failed = err
				mu.Unlock()
				abandon()
			}
		}
	}()
	failure := func() error {
		mu.Lock()
		defer mu.Unlock()
		return failed
	}
	stalled := status.Error(codes.Unavailable, "the client does not read the run's messages")
	enqueue = func(message M) error {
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
			abandon()
			return run.Err()
		case <-timer.C:
			abandon()
			return stalled
		}
	}
	finish = func(runErr error) error {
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
			abandon()
			return run.Err()
		case <-timer.C:
			abandon()
			if runErr != nil {
				return runErr
			}
			return stalled
		}
	}
	wait = func() { <-delivered }
	return enqueue, finish, wait
}
