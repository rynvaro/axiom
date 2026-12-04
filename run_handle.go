package axiom

import (
	"context"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
)

// RunHandle is the handle to one started Run. It is returned by the engine
// when a Run starts; the engine itself is implemented in issue #9, not
// here. A RunHandle is bound to exactly one Run.
type RunHandle interface {
	// Ref returns the complete identity of the Run.
	Ref() domain.RunRef
	// Events returns the ordered event stream of the Run. There is a
	// single live consumer in v0.0.1; see event.Stream.
	Events() event.Stream
	// Wait blocks until the Run reaches a terminal status and returns
	// its terminal result. It is authoritative and independent of event
	// consumption: a detached consumer still obtains the outcome here.
	// The context governs only the wait; cancelling it does not cancel
	// the Run, and its error is only for an interrupted wait. Wait
	// returns a terminal RunResult as a value, including Failed and
	// Cancelled, and may be called more than once. Wait returns an
	// independent copy of the terminal result, including its pointer
	// payloads; the caller owns it. The engine must not return an alias
	// to its stored Run state.
	Wait(ctx context.Context) (domain.RunResult, error)
	// Cancel requests cancellation of the Run. It reports whether the
	// cancellation request was accepted; acceptance does not guarantee
	// the Run ends as Cancelled, because cancellation races with
	// completion and the first committed terminal transition wins:
	// that sentence settles which outcome is authoritative. Request
	// acceptance is decided separately: a request is accepted only
	// until the engine publishes the immutable terminal snapshot
	// for the Run; once published, no new cancellation request is
	// accepted. A consumer that observes a terminal event (or the
	// normal end of the stream after it) is therefore guaranteed
	// that a subsequent Cancel returns false, while a cancellation
	// accepted before publication can still lose to an already
	// committed terminal result. Cancellation is cooperative: the
	// engine waits for the active invocation to return before
	// releasing the Session reservation. Cancellation provides no
	// preemption, exactly-once execution, or rollback of external
	// side effects. Cancel is idempotent.
	Cancel() bool
}
