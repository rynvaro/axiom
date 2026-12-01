package event

import (
	"context"
	"errors"
	"time"

	"github.com/rynvaro/axiom/domain"
)

// Type identifies the type of a Run event. Event payloads must not
// expose credentials.
type Type string

const (
	// EventRunStarted is emitted when a Run enters Running.
	EventRunStarted Type = "run.started"
	// EventModelStarted is emitted when a model invocation starts.
	EventModelStarted Type = "model.started"
	// EventMessageDelta is a provisional text fragment of the current
	// model round. It is not a committed message.
	EventMessageDelta Type = "message.delta"
	// EventMessageCompleted is emitted when a message is committed.
	EventMessageCompleted Type = "message.completed"
	// EventModelCompleted is emitted when a model invocation completes
	// successfully.
	EventModelCompleted Type = "model.completed"
	// EventToolStarted is emitted when a tool call starts executing.
	EventToolStarted Type = "tool.started"
	// EventToolCompleted is emitted when a tool call completes
	// successfully.
	EventToolCompleted Type = "tool.completed"
	// EventToolFailed is emitted when a tool call is rejected or fails.
	// A tool rejection emits tool.failed without tool.started.
	EventToolFailed Type = "tool.failed"
	// EventRunCompleted is emitted after committing the terminal
	// Completed state.
	EventRunCompleted Type = "run.completed"
	// EventRunFailed is emitted after committing the terminal Failed
	// state.
	EventRunFailed Type = "run.failed"
	// EventRunCancelled is emitted after committing the terminal
	// Cancelled state.
	EventRunCancelled Type = "run.cancelled"
)

// Valid reports whether t is one of the defined event types.
func (t Type) Valid() bool {
	switch t {
	case EventRunStarted, EventModelStarted, EventMessageDelta,
		EventMessageCompleted, EventModelCompleted, EventToolStarted,
		EventToolCompleted, EventToolFailed, EventRunCompleted,
		EventRunFailed, EventRunCancelled:
		return true
	default:
		return false
	}
}

// Event is one ordered observation of a Run. Sequence numbers increase
// within a Run. Event payloads must not expose credentials.
//
// Required payload fields depend on Type; unrelated payload fields are
// absent:
//
//   - run.started: no payload beyond the base fields.
//   - model.started: StepID.
//   - message.delta: MessageID and Delta; the provisional text shares the
//     preassigned MessageID of the later message.completed.
//   - message.completed: MessageID and Message.
//   - model.completed: StepID, and Usage when the provider reported any.
//   - tool.started: StepID and ToolCallID.
//   - tool.completed: StepID and ToolCallID.
//   - tool.failed: StepID, ToolCallID, and Failure.
//   - run.completed: Result.
//   - run.failed: Failure.
//   - run.cancelled: Failure, the cancellation reason.
//
// Each event returned by Stream.Next is independently owned by the
// consumer, including its pointer payloads; the stream must not mutate
// a returned event or retain a mutable alias to it.
type Event struct {
	// Version is the event schema version.
	Version uint16
	// Ref is the complete identity of the Run the event belongs to.
	Ref domain.RunRef
	// Sequence is the strictly increasing sequence number of the event
	// within its Run, starting at 1. There is no global ordering across
	// Runs.
	Sequence uint64
	// Type is the type of the event.
	Type Type
	// Timestamp is when the event was emitted.
	Timestamp time.Time
	// StepID identifies the Step the event relates to, if any.
	StepID string
	// MessageID identifies the Message the event relates to, if any.
	MessageID string
	// ToolCallID identifies the ToolCall the event relates to, if any.
	ToolCallID string
	// Delta is a provisional text fragment, for message.delta events.
	Delta string
	// Message is the committed message, for message.completed events.
	Message *domain.Message
	// Usage is the token usage reported by the model, for model.completed
	// events, when the provider reported any.
	Usage *domain.Usage
	// Failure is the terminal or step error, for run.failed,
	// run.cancelled, and tool.failed events.
	Failure *domain.RunError
	// Result is the terminal result, for run.completed events.
	Result *domain.RunResult
}

// Stream is the ordered, pull-based event stream of one Run. The
// consumer calls Next until it returns an error: io.EOF after normal
// terminal delivery, a context error when the read is cancelled (which
// does not cancel the Run), or ErrEventOverflow / ErrEventStreamClosed
// when the consumer was detached or the stream was explicitly closed. A
// non-nil error means no usable event was returned. Sequence numbers are
// strictly increasing from 1 within the Run.
type Stream interface {
	// Next returns the next event of the Run, or an error as described
	// above. A non-nil error means no usable event was returned. Each
	// event returned by Next is independently owned by the caller; the
	// stream must not retain a mutable alias to a returned event or
	// mutate it afterwards.
	Next(ctx context.Context) (Event, error)
	// Close explicitly closes the stream before it is exhausted. Close
	// is idempotent and detaches only the consumer. After an explicit
	// Close before exhaustion, Next returns ErrEventStreamClosed, unless
	// the stream was already detached by overflow, in which case the
	// overflow error is preserved. Close after normal exhaustion
	// preserves io.EOF.
	Close() error
}

// Sentinel errors for the event stream. Callers must test for them
// with errors.Is, including through wrapped errors, so that
// adapters may add context without losing the signal.
var (
	// ErrEventOverflow signals that the bounded event buffer overflowed
	// and the consumer was detached. The Run continues; Wait and GetRun
	// remain authoritative.
	ErrEventOverflow = errors.New("event stream overflow")
	// ErrEventStreamClosed signals that the event stream was explicitly
	// closed before it was exhausted. It is distinct from a normal EOF
	// after terminal delivery and from an overflow.
	ErrEventStreamClosed = errors.New("event stream closed")
)
