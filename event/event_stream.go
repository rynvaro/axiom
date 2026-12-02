package event

import (
	"context"
	"fmt"
	"io"
	"sync"

	"github.com/rynvaro/axiom/domain"
)

// RunStream is the concrete in-process implementation of Stream for
// one Run. It is a bounded FIFO queue with one live consumer: the
// Engine (#9) is the single producer and calls Emit, the consumer
// calls Next until the stream ends. The buffer is finite and
// configured at construction; a slow consumer never blocks the
// producer or the Run.
//
// State precedence for the consumer: an overflow stays reported even
// after a close, an explicit close before exhaustion reports
// ErrEventStreamClosed, and normal exhaustion (after the terminal
// event has been delivered) reports io.EOF — a close after
// exhaustion preserves EOF. Cancelling a Next context returns the
// context error for that read only: it does not close the stream,
// cancel the Run, or drop buffered events.
//
// Ownership: Emit deep-copies the event, so the producer may reuse
// or mutate its event after Emit returns. Next transfers ownership
// of the buffered copy to the consumer; the stream retains no
// mutable alias to a delivered event and never mutates it
// afterwards.
//
// RunStream serves a single consumer. Concurrent Next calls do not
// corrupt state, but they divide the event sequence between the
// callers instead of forming one logical consumer.
//
// A RunStream must be created with NewRunStream.
type RunStream struct {
	mu sync.Mutex
	// capacity is the largest number of undelivered events the
	// buffer holds. It is fixed at construction and at least 1.
	capacity int
	// queue is the FIFO buffer, front at index 0.
	queue []Event
	// wake is signalled (one pending signal at most) on every state
	// change an Emit or Close causes, so a waiting Next re-checks
	// state. It is created once and never closed.
	wake chan struct{}
	// overflowed means the buffer filled while the consumer was
	// behind, and the consumer was detached. It is sticky: once
	// set, every Next returns ErrEventOverflow.
	overflowed bool
	// closed means the consumer explicitly closed the stream before
	// exhaustion. Buffered events are discarded on close.
	closed bool
	// exhausted means the terminal event has been delivered. The
	// next Next after delivery returns io.EOF.
	exhausted bool
}

// RunStream implements Stream.
var _ Stream = (*RunStream)(nil)

// NewRunStream returns a RunStream with a buffer of the given
// capacity. The capacity must be at least 1: a zero or negative
// capacity is an error, because a stream that cannot hold even one
// event would overflow on the first emission.
func NewRunStream(capacity int) (*RunStream, error) {
	if capacity < 1 {
		return nil, fmt.Errorf("event: stream capacity must be at least 1, got %d", capacity)
	}
	return &RunStream{
		capacity: capacity,
		wake:     make(chan struct{}, 1),
	}, nil
}

// Emit enqueues ev for the consumer, preserving producer order. It
// never blocks on the consumer: when the buffer is full, the
// consumer is detached with an overflow, the buffered events are
// discarded, and Emit returns ErrEventOverflow. The event that
// triggered the overflow is dropped, not delivered.
//
// Emit after detachment returns the consumer's terminal error:
// ErrEventOverflow once overflowed, ErrEventStreamClosed once the
// stream was explicitly closed or normally exhausted. The Run
// continues regardless; the Engine treats a detached consumer as
// best-effort delivery lost, and Wait remains authoritative.
//
// The event is deep-copied on enqueue, including its pointer
// payloads, so the producer may reuse or mutate its event after
// Emit returns.
func (s *RunStream) Emit(ev Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.overflowed:
		return ErrEventOverflow
	case s.closed || s.exhausted:
		return ErrEventStreamClosed
	case len(s.queue) >= s.capacity:
		s.overflowed = true
		s.queue = nil
		s.signal()
		return ErrEventOverflow
	default:
		s.queue = append(s.queue, cloneEvent(ev))
		s.signal()
		return nil
	}
}

// Next returns the next event of the Run, in producer order. A
// cancelled context returns the context error for that read only;
// the stream stays usable and buffered events stay queued. Each
// returned event is independently owned by the caller.
func (s *RunStream) Next(ctx context.Context) (Event, error) {
	for {
		s.mu.Lock()
		// A cancelled read wins over a buffered event: the event
		// stays queued for the next call, so cancelling a read
		// never loses an event.
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return Event{}, err
		}
		switch {
		case s.overflowed:
			s.mu.Unlock()
			return Event{}, ErrEventOverflow
		case s.closed:
			s.mu.Unlock()
			return Event{}, ErrEventStreamClosed
		case s.exhausted:
			s.mu.Unlock()
			return Event{}, io.EOF
		case len(s.queue) > 0:
			ev := s.queue[0]
			s.queue[0] = Event{}
			s.queue = s.queue[1:]
			if isTerminalEvent(ev.Type) {
				s.exhausted = true
			}
			s.mu.Unlock()
			return ev, nil
		}
		// Nothing to deliver: wait for a state change or for the
		// read to be cancelled. The wake signal is buffered, so a
		// state change between unlocking and selecting is not
		// lost; the loop re-checks state (and the context) after
		// every wakeup.
		wake := s.wake
		s.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return Event{}, ctx.Err()
		}
	}
}

// Close explicitly closes the stream before it is exhausted. Close
// is idempotent and always returns nil: a repeated close, a close
// after overflow, and a close after normal exhaustion are all
// no-ops. Close detaches only the consumer; it does not cancel or
// pause the Run, and buffered events are discarded.
func (s *RunStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.overflowed || s.exhausted || s.closed {
		return nil
	}
	s.closed = true
	s.queue = nil
	s.signal()
	return nil
}

// signal records one pending wakeup for a waiting Next. It is a
// non-blocking send on a capacity-1 channel, so a producer never
// blocks on a consumer that is not waiting, and repeated signals
// collapse into one.
func (s *RunStream) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// isTerminalEvent reports whether t is a terminal Run event, after
// whose delivery the stream is exhausted.
func isTerminalEvent(t Type) bool {
	switch t {
	case EventRunCompleted, EventRunFailed, EventRunCancelled:
		return true
	default:
		return false
	}
}

// cloneEvent returns an independently owned deep copy of ev. The
// stream clones on Emit so that neither the producer's later
// mutation nor the consumer's later mutation of a delivered event
// can affect the other side.
func cloneEvent(ev Event) Event {
	out := ev
	if ev.Message != nil {
		out.Message = cloneMessage(ev.Message)
	}
	if ev.Usage != nil {
		out.Usage = cloneUsage(ev.Usage)
	}
	if ev.Failure != nil {
		out.Failure = cloneRunError(ev.Failure)
	}
	if ev.Result != nil {
		out.Result = cloneRunResult(ev.Result)
	}
	return out
}

// cloneMessage returns an independently owned deep copy of m.
func cloneMessage(m *domain.Message) *domain.Message {
	out := *m
	if len(m.ToolCalls) > 0 {
		out.ToolCalls = append([]domain.ToolCall(nil), m.ToolCalls...)
	}
	if m.ToolResult != nil {
		result := *m.ToolResult
		if m.ToolResult.Failure != nil {
			result.Failure = cloneRunError(m.ToolResult.Failure)
		}
		out.ToolResult = &result
	}
	return &out
}

// cloneUsage returns an independently owned deep copy of u. Each
// reported dimension is a pointer to distinguish unknown from
// zero, so the pointed-to values are copied, not the pointers.
func cloneUsage(u *domain.Usage) *domain.Usage {
	out := *u
	if u.InputTokens != nil {
		v := *u.InputTokens
		out.InputTokens = &v
	}
	if u.OutputTokens != nil {
		v := *u.OutputTokens
		out.OutputTokens = &v
	}
	if u.TotalTokens != nil {
		v := *u.TotalTokens
		out.TotalTokens = &v
	}
	return &out
}

// cloneRunError returns an independently owned copy of e. RunError
// carries only value fields, so a struct copy suffices.
func cloneRunError(e *domain.RunError) *domain.RunError {
	out := *e
	return &out
}

// cloneRunResult returns an independently owned deep copy of r.
func cloneRunResult(r *domain.RunResult) *domain.RunResult {
	out := *r
	if r.Final != nil {
		out.Final = cloneMessage(r.Final)
	}
	if r.Failure != nil {
		out.Failure = cloneRunError(r.Failure)
	}
	return &out
}
