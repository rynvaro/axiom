package execution

import (
	"context"
	"errors"
	"time"

	"github.com/rynvaro/axiom/domain"
)

// storageError is the fixed safe error for a failed store operation
// inside a Run. The Store's own error text is never surfaced here:
// it may carry adapter internals, and the terminal failure must stay
// a safe, bounded value.
func storageError(ref domain.RunRef) *domain.RunError {
	return &domain.RunError{Code: domain.ErrorStorage, Message: "run failed: storage error", Ref: ref}
}

// protocolError is the fixed safe error for a malformed normalized
// model response. The message names the defect; it never carries
// adapter-supplied content.
func protocolError(ref domain.RunRef, message string) *domain.RunError {
	return &domain.RunError{Code: domain.ErrorProtocol, Message: message, Ref: ref}
}

// modelError is the fixed safe error for a model or provider failure.
func modelError(ref domain.RunRef, message string) *domain.RunError {
	return &domain.RunError{Code: domain.ErrorModel, Message: message, Ref: ref}
}

// contextOutcome maps an ended Run context to the terminal outcome:
// an explicit or parent cancellation is Cancelled; a parent deadline
// or Run timeout is Failed with limit_exceeded.
func contextOutcome(ref domain.RunRef, err error) (domain.RunStatus, *domain.RunError) {
	if errors.Is(err, context.DeadlineExceeded) {
		return domain.RunStatusFailed, &domain.RunError{Code: domain.ErrorLimitExceeded, Message: "run deadline exceeded", Ref: ref}
	}
	return domain.RunStatusCancelled, &domain.RunError{Code: domain.ErrorCancelled, Message: "run cancelled", Ref: ref}
}

// terminateFailure ends the Run with the terminal decision produced
// inside a round or batch. A failed terminal commit goes directly to
// the exceptional cleanup path: a second terminal write must never be
// attempted, so a Store that fails only the Completed commit cannot
// publish history or notices through a retried Failed commit.
func (r *runState) terminateFailure(f *runFailure) {
	if f.terminal {
		r.terminateExceptional()
		return
	}
	if f.storage {
		r.terminateStorage()
		return
	}
	r.terminate(f.status, f.failure)
}

// terminate commits one terminal outcome from the last committed
// state and resolves the Run. If the Run context ended before the
// terminal decision, the context outcome wins: cancellation or a
// deadline observed before the terminal commit takes precedence over
// any other failure. On terminal commit failure the exceptional
// cleanup path applies. The terminal event is emitted by resolve,
// after the terminal snapshot is published under the handle lock.
func (r *runState) terminate(status domain.RunStatus, failure *domain.RunError) {
	if err := r.ctx.Err(); err != nil {
		status, failure = contextOutcome(r.ref, err)
	}
	next := r.working.Clone()
	next.Status = status
	next.Phase = ""
	next.EndedAt = time.Now().UTC()
	next.Failure = failure
	finalizeRunningSteps(&next, status, failure)
	committed, err := r.commitFresh(next)
	if err != nil {
		r.terminateExceptional()
		return
	}
	r.resolve(committed)
}

// terminateStorage resolves the Run after a non-terminal commit
// failure: it tries a legal Failed/storage_error terminal commit
// from the last committed state first. If that also fails, the
// exceptional cleanup path applies.
func (r *runState) terminateStorage() {
	next := r.working.Clone()
	next.Status = domain.RunStatusFailed
	next.Phase = ""
	next.EndedAt = time.Now().UTC()
	next.Failure = storageError(r.ref)
	finalizeRunningSteps(&next, domain.RunStatusFailed, next.Failure)
	committed, err := r.commitFresh(next)
	if err != nil {
		r.terminateExceptional()
		return
	}
	r.resolve(committed)
}

// terminateExceptional resolves the Run when its terminal state
// could not be persisted. It completes the bounded AbortRun cleanup
// attempt first, so the cleanup result can be reported consistently
// in the resolved live outcome: the safe storage_error message names
// a failed cleanup explicitly, and the host can inspect
// LoadSession.ActiveRunID to see whether the reservation was
// released. The in-memory terminal snapshot is Failed with no
// authoritative final output; GetRun still shows the last persisted
// nonterminal snapshot. resolve publishes the live snapshot and
// emits the run.failed event; the event still describes unpersisted
// state, and no terminal write is retried.
func (r *runState) terminateExceptional() {
	cleanupFailed := false
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	err := r.store.AbortRun(ctx, r.ref)
	cancel()
	if err != nil {
		cleanupFailed = true
	}
	failure := storageError(r.ref)
	if cleanupFailed {
		failure = &domain.RunError{
			Code:    domain.ErrorStorage,
			Message: "run failed: storage error; session cleanup failed",
			Ref:     r.ref,
		}
	}
	snap := r.working.Clone()
	snap.Status = domain.RunStatusFailed
	snap.Phase = ""
	snap.EndedAt = time.Now().UTC()
	snap.Failure = failure
	// The live result carries the actual valid usage accounting,
	// including an attempt whose completed report arrived but whose
	// terminal commit failed: the last committed snapshot cannot
	// hold it, but the attempt did happen. No uncommitted final
	// text is exposed.
	snap.Usage = r.usage
	finalizeRunningSteps(&snap, domain.RunStatusFailed, failure)
	r.resolve(snap)
}

// resolve is the single terminal finalizer: every terminal path
// ends here, exactly once. It publishes the immutable terminal
// snapshot under the handle lock first, so a consumer that observes
// the terminal event (or the normal end of the stream after it) is
// guaranteed that a subsequent Cancel returns false: Cancel
// consults the published snapshot. The terminal event is emitted
// after publication, and only then is the lifetime context released
// and done closed, so Wait readiness never precedes event emission
// and never depends on the consumer draining the stream. The
// lifetime context is released before done closes, so a Wait that
// observes done always finds the adapter-visible contexts ended:
// the lifetime context is the parent of every invocation context
// the Run handed out. The terminal result is published before done
// is closed, so a Wait that observes done always finds it. The
// snapshot is cloned first, so resolve never retains an alias to
// the caller's snapshot. Resolve is idempotent by construction:
// the loop resolves exactly once, and the Once guards a programming
// error from closing done twice.
func (r *runState) resolve(snap domain.RunSnapshot) {
	r.resolveOnce.Do(func() {
		terminal := snap.Clone()
		r.mu.Lock()
		r.terminal = &terminal
		r.mu.Unlock()
		r.emitTerminal(terminal)
		r.cancel()
		close(r.done)
	})
}

// finalizeRunningSteps marks any step still Running in snap with the
// terminal outcome: Cancelled for a cancelled Run, Failed otherwise.
// The step's EndedAt is set and its Failure carries the terminal
// error, so GetRun never shows a step as Running after the Run ends.
func finalizeRunningSteps(snap *domain.RunSnapshot, status domain.RunStatus, failure *domain.RunError) {
	now := time.Now().UTC()
	for i := range snap.Steps {
		if snap.Steps[i].Status != domain.StepStatusRunning {
			continue
		}
		snap.Steps[i].EndedAt = now
		stepFailure := failure.Clone()
		// Enrich the step's failure with the step's own identity
		// where the terminal error does not already carry it: a
		// Run-level error (context outcome, usage protocol error)
		// knows the Run but not the active step. The RunRef is
		// always the enclosing Run's. Never overwrite an identity
		// the error already carries: it may name a different step
		// or call than the one still Running here.
		if stepFailure != nil {
			if stepFailure.Ref == (domain.RunRef{}) {
				stepFailure.Ref = snap.Ref
			}
			if stepFailure.StepID == "" {
				stepFailure.StepID = snap.Steps[i].ID
			}
			if stepFailure.ToolCallID == "" && snap.Steps[i].ToolCallID != "" {
				stepFailure.ToolCallID = snap.Steps[i].ToolCallID
			}
		}
		snap.Steps[i].Failure = stepFailure
		if status == domain.RunStatusCancelled {
			snap.Steps[i].Status = domain.StepStatusCancelled
		} else {
			snap.Steps[i].Status = domain.StepStatusFailed
		}
	}
}

// ctxRunFailure builds the terminal decision for a Run whose context
// ended: explicit or parent cancellation is Cancelled, a parent
// deadline or Run timeout is Failed with limit_exceeded.
func ctxRunFailure(r *runState) *runFailure {
	status, failure := contextOutcome(r.ref, r.ctx.Err())
	return &runFailure{status: status, failure: failure}
}

// modelFailure builds a Failed terminal decision for a model or
// provider failure.
func modelFailure(ref domain.RunRef, message string) *runFailure {
	return &runFailure{status: domain.RunStatusFailed, failure: modelError(ref, message)}
}

// protocolFailure builds a Failed terminal decision for a malformed
// normalized model response.
func protocolFailure(ref domain.RunRef, message string) *runFailure {
	return &runFailure{status: domain.RunStatusFailed, failure: protocolError(ref, message)}
}

// limitExceededError is the fixed safe error for an exhausted step
// budget.
func limitExceededError(ref domain.RunRef) *domain.RunError {
	return &domain.RunError{Code: domain.ErrorLimitExceeded, Message: "run step budget exhausted", Ref: ref}
}
