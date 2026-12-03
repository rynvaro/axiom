package execution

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
