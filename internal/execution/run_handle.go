package execution

import (
	"context"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
)

// runHandle is the concrete RunHandle: a thin view over one runState.
// Ref and the stream reference are immutable; Wait reads only the
// published terminal snapshot; Cancel touches only the small handle
// control state and the lifetime context.
//
// The type satisfies the root axiom.RunHandle interface structurally;
// the engine never imports the root package, and the root converts
// the concrete handle to that interface when a Run starts.
type runHandle struct {
	state *runState
}

// Ref returns the complete identity of the Run.
func (h *runHandle) Ref() domain.RunRef { return h.state.ref }

// Events returns the ordered event stream of the Run.
func (h *runHandle) Events() event.Stream { return h.state.stream }

// Wait blocks until the Run reaches a terminal status and returns
// its terminal result. Cancelling the Wait context returns the
// context error for that wait only; the Run is unaffected. Wait may
// be called more than once, concurrently; each call returns an
// independently owned copy of the terminal result.
func (h *runHandle) Wait(ctx context.Context) (domain.RunResult, error) {
	select {
	case <-h.state.done:
	case <-ctx.Done():
		return domain.RunResult{}, ctx.Err()
	}
	return h.state.result(), nil
}

// Cancel requests cancellation of the Run. It returns true only for
// the first accepted request: repeats and requests after the terminal
// snapshot is published return false. Acceptance does not guarantee
// the Run ends as Cancelled: a terminal commit already in progress
// can win, and the first committed terminal transition is
// authoritative. The committed transition settles which outcome wins;
// request acceptance is decided separately, at publication of the
// immutable terminal snapshot under the handle lock: a cancellation
// accepted before publication can still lose to an already committed
// terminal result, while observing a terminal event guarantees a
// subsequent Cancel returns false. Cancel signals the lifetime
// context; the Run goroutine turns the request into the terminal
// outcome.
func (h *runHandle) Cancel() bool {
	h.state.mu.Lock()
	if h.state.terminal != nil || h.state.cancelAccepted {
		h.state.mu.Unlock()
		return false
	}
	h.state.cancelAccepted = true
	h.state.mu.Unlock()
	h.state.cancel()
	return true
}
