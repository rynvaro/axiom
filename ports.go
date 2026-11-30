package axiom

import "context"

// RunHandle is the handle to one started Run. It is returned by the engine
// when a Run starts; the engine itself is implemented in issue #9, not
// here. A RunHandle is bound to exactly one Run.
type RunHandle interface {
	// ID returns the ID of the Run.
	ID() string
	// Events returns the ordered event stream of the Run. There is a
	// single live consumer in v0.0.1; see EventStream.
	Events() EventStream
	// Wait blocks until the Run reaches a terminal status and returns
	// its terminal result. It is authoritative and independent of event
	// consumption: a detached consumer still obtains the outcome here.
	// The context governs only the wait; cancelling it does not cancel
	// the Run, and its error is only for an interrupted wait. Wait
	// returns a terminal RunResult as a value, including Failed and
	// Cancelled, and may be called more than once.
	Wait(ctx context.Context) (RunResult, error)
	// Cancel requests cancellation of the Run. It reports whether the
	// cancellation request was accepted; acceptance does not guarantee
	// the Run ends as Cancelled, because cancellation races with
	// completion and the first committed terminal transition wins.
	// Cancellation is cooperative: the engine waits for the active
	// invocation to return before releasing the Session reservation.
	// Cancellation provides no preemption, exactly-once execution, or
	// rollback of external side effects. Cancel is idempotent.
	Cancel() bool
}

// EventStream is the ordered, pull-based event stream of one Run. The
// consumer calls Next until it returns an error: io.EOF after normal
// terminal delivery, a context error when the read is cancelled (which
// does not cancel the Run), or ErrEventOverflow / ErrEventStreamClosed
// when the consumer was detached or the stream was explicitly closed. A
// non-nil error means no usable event was returned. Sequence numbers are
// strictly increasing from 1 within the Run.
type EventStream interface {
	// Next returns the next event of the Run, or an error as described
	// above. A non-nil error means no usable event was returned.
	Next(ctx context.Context) (Event, error)
	// Close explicitly closes the stream before it is exhausted. Close
	// is idempotent and detaches only the consumer. After an explicit
	// Close before exhaustion, Next returns ErrEventStreamClosed, unless
	// the stream was already detached by overflow, in which case the
	// overflow error is preserved. Close after normal exhaustion
	// preserves io.EOF.
	Close() error
}

// Model is the port a model adapter implements. It streams one normalized
// model invocation. A non-streaming provider emits its full text and tool
// calls as events followed by the completed event; it must not claim
// token streaming.
type Model interface {
	// Stream starts one model invocation for the given request and
	// returns its event stream.
	Stream(ctx context.Context, request ModelRequest) (ModelStream, error)
}

// ModelStream is the normalized, pull-based stream of one model
// invocation. The final event is a completed event carrying the finish
// reason and the reported usage, if any. A non-nil error from Next means
// no usable event was returned. Providers must honor context
// cancellation, return promptly when cancelled, and make Close
// idempotent and nonblocking with respect to remote work.
type ModelStream interface {
	// Next returns the next normalized model event, or an error.
	Next(ctx context.Context) (ModelEvent, error)
	// Close releases the stream.
	Close() error
}

// ToolRegistry binds registered tool names to their definitions and
// executors. Only tools resolved through the registry may be executed;
// the model never selects an executor directly.
type ToolRegistry interface {
	// Resolve returns the definition and executor for a registered tool
	// name, or ok == false when the name is not registered.
	Resolve(name string) (ToolDefinition, ToolExecutor, bool)
}

// ToolExecutor executes one validated tool call. It returns the tool
// output text on success. On error it returns a non-nil error and the
// returned text is ignored; the engine maps the error to a ToolResult,
// see the error mapping in docs/spec.md. Returning ErrToolInvariant
// signals a genuine kernel invariant failure and fails the Run; it must
// never be used for ordinary domain errors. The executor must respect
// ctx cancellation; cancellation cannot roll back an external side
// effect.
type ToolExecutor interface {
	// Execute runs the validated call and returns its output text.
	Execute(ctx context.Context, call ToolCall) (string, error)
}

// Store is the persistence port for Sessions and Runs. All writes are
// revision-checked and atomic: a commit applies the Run and Session
// changes together or not at all, with no partial mutations on error.
// The in-memory implementation is issue #5; durable transaction
// semantics are deferred.
//
// Store implementations must return deep copies of snapshots: mutable
// slices, byte buffers, and pointer fields must never be shared with
// stored state or with a previously returned snapshot. The unexported
// clone helpers in this package are available only to the built-in
// implementation; external implementers owe the same copy contract
// themselves.
//
// The Session revision changes on reservation, release, and history
// publication; the Run revision changes on each commit.
type Store interface {
	// BeginRun is one atomic operation: create the Session if absent,
	// verify the AgentID binding, reject an occupied Session or a
	// duplicate RunID, record the Created Run (including the user
	// message), reserve the Session by RunID, and return snapshots with
	// assigned revisions. No partial mutations on error. A shared Store
	// must coordinate all callers, including multiple engine instances.
	// Different Sessions may execute concurrently.
	BeginRun(ctx context.Context, initial RunSnapshot) (SessionSnapshot, RunSnapshot, error)
	// CommitRun applies one revision-checked atomic commit and returns
	// the stored Run snapshot afterwards. It checks identity, the
	// active reservation, and the expected Run revision; a mismatch
	// rejects the commit with a storage error. It copies the supplied
	// complete next snapshot and increments the Run revision; a terminal
	// commit also releases the reservation atomically. Terminal
	// publication happens in the same transaction: on Completed the
	// entire validated transcript is appended to Session history, and
	// on Failed or Cancelled the frozen failure history policy is
	// applied. No partial commits on error. CommitRun covers
	// intermediate transitions too: the engine commits Created to
	// Running before emitting run.started or invoking anything
	// external, and commits Created to Cancelled directly when a Run
	// is cancelled before it starts. A failed Running commit is a
	// storage failure and must not initiate external work.
	//
	// If a terminal commit itself fails, the handle still resolves
	// with Failed and a storage_error, and no authoritative final
	// output; LoadRun may show the last successfully stored
	// nonterminal snapshot. This is an explicit exception to the
	// normal terminal-commit and terminal-event invariant.
	CommitRun(ctx context.Context, change RunCommit) (RunSnapshot, error)
	// LoadRun returns the stored snapshot of a Run.
	LoadRun(ctx context.Context, runID string) (RunSnapshot, error)
	// LoadSession returns the stored snapshot of a Session.
	LoadSession(ctx context.Context, sessionID string) (SessionSnapshot, error)
	// AbortRun releases the Session reservation of a Run without a
	// terminal commit, for example when the engine cannot commit the
	// terminal state. It must not invent a terminal outcome. AbortRun
	// is attempted with a fresh bounded cleanup context, not the
	// already cancelled Run context. It is idempotent and
	// owner-checked: it releases only that Run's reservation, never
	// publishes history, and does not delete recorded evidence. If
	// cleanup fails, AbortRun reports the error and the Session stays
	// unavailable until host intervention, rather than risking two
	// writers.
	AbortRun(ctx context.Context, sessionID, runID string) error
}
