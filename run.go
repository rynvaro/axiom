package axiom

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/model"
	"github.com/rynvaro/axiom/store"
	"github.com/rynvaro/axiom/tool"
)

// preparedTool is one allowed tool's Run-local binding: the prepared
// validator and the live executor, keyed by the tool name. One small
// struct holds both, instead of parallel maps; the frozen RunConfig
// preserves the declared tool order.
type preparedTool struct {
	name      string
	validator *tool.PreparedValidator
	executor  tool.Executor
}

// runFailure is a terminal decision produced inside a model round or
// a tool batch: the main loop must end the Run with it. status is
// Failed or Cancelled. storage reports a non-terminal Store commit
// failure: the loop must try a legal Failed/storage_error terminal
// commit first, and only then the exceptional cleanup path. terminal
// reports that the final terminal commit itself failed: a second
// terminal write must never be attempted, and the loop goes directly
// to the exceptional cleanup path.
type runFailure struct {
	status   domain.RunStatus
	failure  *domain.RunError
	storage  bool
	terminal bool
}

// errRunContextEnded marks a model or tool invocation that ended
// because the Run context ended. It is an internal control signal,
// never a RunError: the loop resolves the Run with the context
// outcome instead.
var errRunContextEnded = errors.New("axiom: run context ended")

// errStoreCommit marks a Store commit failure inside a round or
// batch. It is an internal control signal, never a RunError: the
// loop resolves the Run through the storage-failure path instead.
var errStoreCommit = errors.New("axiom: store commit failed")

// runState is the private per-Run runtime. The Run goroutine owns
// everything except the small handle control state guarded by mu:
// cancelAccepted, terminal, and done. The working snapshot, the
// usage tallies, the event sequence, and the prepared tools are
// goroutine-owned; the loop never shares them with another goroutine,
// so there is no lock around execution state.
//
// The working snapshot always equals the last successfully committed
// state: every state change goes through commit, which replaces it
// only on success. A failed commit leaves it untouched, so the
// terminal snapshot is always built from committed evidence, never
// from staged state that failed to persist.
type runState struct {
	ref      domain.RunRef
	model    model.Model
	store    store.Store
	config   domain.RunConfig
	tools    []preparedTool
	byName   map[string]preparedTool
	session  domain.SessionSnapshot
	working  domain.RunSnapshot
	expected uint64
	usage    domain.UsageSummary
	stream   *event.RunStream
	seq      uint64
	ctx      context.Context
	cancel   context.CancelFunc

	mu             sync.Mutex
	cancelAccepted bool
	terminal       *domain.RunSnapshot
	done           chan struct{}
	resolveOnce    sync.Once
}

// newRunState builds the per-Run runtime for an admitted Run. The
// session snapshot is the published history and failure notices
// returned by BeginRun, fixed for the Run's lifetime; admitted is
// the Created Run snapshot with its assigned revision. The caller
// owns the stream, the lifetime context, and its cancel func.
func newRunState(ref domain.RunRef, m model.Model, s store.Store, config domain.RunConfig, tools []preparedTool, session domain.SessionSnapshot, admitted domain.RunSnapshot, stream *event.RunStream, runCtx context.Context, runCancel context.CancelFunc) *runState {
	byName := make(map[string]preparedTool, len(tools))
	for _, binding := range tools {
		byName[binding.name] = binding
	}
	return &runState{
		ref:      ref,
		model:    m,
		store:    s,
		config:   config,
		tools:    tools,
		byName:   byName,
		session:  session,
		working:  admitted,
		expected: admitted.Revision,
		stream:   stream,
		ctx:      runCtx,
		cancel:   runCancel,
		done:     make(chan struct{}),
	}
}

// runHandle is the concrete RunHandle: a thin view over one runState.
// Ref and the stream reference are immutable; Wait reads only the
// published terminal snapshot; Cancel touches only the small handle
// control state and the lifetime context.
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
// the first accepted request: repeats and requests after terminal
// resolution return false. Acceptance does not guarantee the Run
// ends as Cancelled: a terminal commit already in progress can win,
// and the first committed terminal transition is authoritative.
// Cancel signals the lifetime context; the Run goroutine turns the
// request into the terminal outcome.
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

// result builds the terminal RunResult from the published terminal
// snapshot. It is called only after done is closed, so terminal is
// non-nil. The result is independently owned: Final points into a
// fresh clone of the snapshot.
func (r *runState) result() domain.RunResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	return resultFromSnapshot(*r.terminal)
}

// resultFromSnapshot builds the terminal RunResult for snap. The
// result is independently owned: the snapshot is cloned first, so
// Final points into the clone and the caller owns it.
func resultFromSnapshot(snap domain.RunSnapshot) domain.RunResult {
	snap = snap.Clone()
	result := domain.RunResult{
		Ref:     snap.Ref,
		Status:  snap.Status,
		Usage:   snap.Usage,
		Failure: snap.Failure,
	}
	if snap.FinalMessageID != "" {
		for i := range snap.Transcript {
			if snap.Transcript[i].ID == snap.FinalMessageID {
				final := snap.Transcript[i]
				result.Final = &final
				break
			}
		}
	}
	return result
}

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

// commit applies next as one revision-checked Store commit. The
// current usage tallies are recorded with every commit: usage is
// cumulative accounting, and the tallies belong to the Run whether
// or not this commit is terminal. On success it replaces the working
// snapshot and expected revision with the returned snapshot. On
// failure it leaves the working snapshot at the last committed state
// and returns the Store error; the caller must not reuse the staged
// next snapshot.
func (r *runState) commit(ctx context.Context, next domain.RunSnapshot) (domain.RunSnapshot, error) {
	next.Usage = r.usage
	committed, err := r.store.CommitRun(ctx, store.Commit{ExpectedRunRevision: r.expected, Next: next})
	if err != nil {
		return domain.RunSnapshot{}, err
	}
	r.working = committed
	r.expected = committed.Revision
	return committed, nil
}

// commitFresh applies next as a terminal commit with a fresh bounded
// cleanup context. Terminal persistence must never use the already
// cancelled or expired Run context.
func (r *runState) commitFresh(next domain.RunSnapshot) (domain.RunSnapshot, error) {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	return r.commit(ctx, next)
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
// cleanup path applies.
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
	r.emitTerminal(committed)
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
	r.emitTerminal(committed)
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
// nonterminal snapshot.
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
	r.emit(event.EventRunFailed, func(ev *event.Event) { ev.Failure = failure })
	r.resolve(snap)
}

// resolve publishes the terminal snapshot and closes done. The
// lifetime context is released before done closes, so a Wait that
// observes done always finds the adapter-visible contexts ended:
// the lifetime context is the parent of every invocation context
// the Run handed out. The terminal result is published before done
// is closed, so a Wait that observes done always finds it. Resolve
// is idempotent by construction: the loop resolves exactly once, and
// the Once guards a programming error from closing done twice.
func (r *runState) resolve(snap domain.RunSnapshot) {
	r.resolveOnce.Do(func() {
		r.cancel()
		terminal := snap.Clone()
		r.mu.Lock()
		r.terminal = &terminal
		close(r.done)
		r.mu.Unlock()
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

// completeStep marks the step with id in next as finished: Succeeded
// when failure is nil, Failed otherwise. The step must exist; it was
// recorded by a successful step-start commit before the invocation.
func completeStep(next *domain.RunSnapshot, stepID string, failure *domain.RunError) {
	for i := range next.Steps {
		if next.Steps[i].ID != stepID {
			continue
		}
		next.Steps[i].EndedAt = time.Now().UTC()
		next.Steps[i].Failure = failure
		if failure == nil {
			next.Steps[i].Status = domain.StepStatusSucceeded
		} else {
			next.Steps[i].Status = domain.StepStatusFailed
		}
		return
	}
}

// nextStepID returns the ID for the next step to reserve: ordinals
// start at 1 and count each model and tool attempt in order.
func (r *runState) nextStepID() (string, int) {
	ordinal := len(r.working.Steps) + 1
	return fmt.Sprintf("step-%d", ordinal), ordinal
}

// nextMessageID returns the ID for the next message to append:
// message IDs are per-Run counters over the staged transcript,
// which starts with the user message msg-1.
func (r *runState) nextMessageID() string {
	return fmt.Sprintf("msg-%d", len(r.working.Transcript)+1)
}

// invocationCtx derives the context for one model or tool
// invocation from the Run lifetime context. The effective
// invocation timeout is capped by the remaining Run time; a zero
// InvocationTimeout means no separate limit, so the Run context is
// used directly. The caller must call the returned cancel func when
// the invocation ends.
func (r *runState) invocationCtx() (context.Context, context.CancelFunc) {
	limit := r.config.Limits.InvocationTimeout
	if limit <= 0 {
		return r.ctx, func() {}
	}
	if deadline, ok := r.ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining < limit {
			limit = remaining
		}
	}
	return context.WithTimeout(r.ctx, limit)
}
