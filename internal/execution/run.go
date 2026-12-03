package execution

import (
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
)

// run is the Run goroutine: one execution writer, no global lock.
// Every path ends the Run through exactly one terminal resolution
// and then returns.
func (r *runState) run() {
	// Release the lifetime context when execution exits, whatever
	// the outcome: a completed Run must not retain its timer and
	// parent cancellation registration until the configured Timeout.
	// Cancelling here cannot change the terminal outcome, which is
	// already decided before run returns.
	defer r.cancel()
	// Cancellation before start: commit Created to Cancelled (or the
	// context outcome) directly, never entering Running and never
	// invoking anything external.
	if err := r.ctx.Err(); err != nil {
		status, failure := contextOutcome(r.ref, err)
		r.terminate(status, failure)
		return
	}
	if !r.commitRunning() {
		return
	}
	r.emit(event.EventRunStarted, nil)
	for {
		resp, failure := r.modelRound()
		if failure != nil {
			r.terminateFailure(failure)
			return
		}
		terminal, failure := r.commitAssistant(resp)
		if failure != nil {
			r.terminateFailure(failure)
			return
		}
		if terminal {
			return
		}
		if failure := r.executeBatch(resp); failure != nil {
			r.terminateFailure(failure)
			return
		}
	}
}

// commitRunning commits Created to Running. A failed Running commit
// is a storage failure and must not initiate external work.
func (r *runState) commitRunning() bool {
	next := r.working.Clone()
	next.Status = domain.RunStatusRunning
	next.Phase = domain.RunPhasePreparing
	next.StartedAt = time.Now().UTC()
	if _, err := r.commit(r.ctx, next); err != nil {
		r.commitFailed()
		return false
	}
	return true
}

// commitFailed resolves the Run after a non-terminal commit failure.
// A context-ended Run resolves with the context outcome; any other
// failure is a storage failure, resolved through a legal Failed
// terminal commit if possible, otherwise the exceptional cleanup
// path.
func (r *runState) commitFailed() {
	if err := r.ctx.Err(); err != nil {
		status, failure := contextOutcome(r.ref, err)
		r.terminate(status, failure)
		return
	}
	r.terminateStorage()
}

// afterCommitError maps a non-terminal commit error to the terminal
// decision the loop must take: the context outcome when the Run
// context ended, the storage-failure path otherwise.
func (r *runState) afterCommitError() *runFailure {
	if err := r.ctx.Err(); err != nil {
		return ctxRunFailure(r)
	}
	return &runFailure{storage: true}
}
