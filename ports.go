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
	Wait(ctx context.Context) (RunResult, error)
	// Cancel requests cancellation of the Run. It reports whether the
	// cancellation request was accepted; acceptance does not guarantee
	// the Run ends as Cancelled, because cancellation races with
	// completion and the first committed terminal transition wins.
	Cancel() bool
}

// EventStream is the ordered, pull-based event stream of one Run. The
// consumer calls Next until it returns an error: io.EOF after normal
// terminal delivery, a context error when the read is cancelled, or
// ErrEventOverflow / ErrEventStreamClosed when the consumer was detached
// or the stream was explicitly closed. Close releases the stream; after
// Close, Next returns ErrEventStreamClosed unless the stream was already
// detached by overflow, in which case the overflow error is preserved.
type EventStream interface {
	// Next returns the next event of the Run, or an error as described
	// above. A non-nil error means no usable event was returned.
	Next(ctx context.Context) (Event, error)
	// Close explicitly closes the stream before it is exhausted.
	Close() error
}

// Model is the port a model adapter implements. It streams one normalized
// model invocation. A non-streaming provider adapts a complete response
// into one final event, but must not claim token streaming.
type Model interface {
	// Stream starts one model invocation for the given request and
	// returns its event stream.
	Stream(ctx context.Context, request ModelRequest) (ModelStream, error)
}

// ModelStream is the normalized, pull-based stream of one model
// invocation. The final event is a completed event carrying the finish
// reason and the reported usage, if any. A non-nil error from Next means
// no usable event was returned.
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
// changes together or not at all. The in-memory implementation is issue
// #5; durable transaction semantics are deferred.
type Store interface {
	// BeginRun reserves a Session for a new Run and persists the
	// initial Run snapshot. It returns the Session and Run snapshots
	// after reservation. A competing BeginRun on a Session with an
	// active Run fails with a session busy error.
	BeginRun(ctx context.Context, initial RunSnapshot) (SessionSnapshot, RunSnapshot, error)
	// CommitRun applies one revision-checked atomic commit and returns
	// the stored Run snapshot afterwards. A revision mismatch rejects
	// the commit with a storage error. CommitRun covers intermediate
	// transitions too: the engine commits Created to Running before
	// emitting run.started or invoking anything external, and commits
	// Created to Cancelled directly when a Run is cancelled before it
	// starts.
	CommitRun(ctx context.Context, change RunCommit) (RunSnapshot, error)
	// LoadRun returns the stored snapshot of a Run.
	LoadRun(ctx context.Context, runID string) (RunSnapshot, error)
	// LoadSession returns the stored snapshot of a Session.
	LoadSession(ctx context.Context, sessionID string) (SessionSnapshot, error)
	// AbortRun releases the Session reservation of a Run without a
	// terminal commit, for example when the engine cannot commit the
	// terminal state. It must not invent a terminal outcome.
	AbortRun(ctx context.Context, sessionID, runID string) error
}
