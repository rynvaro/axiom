package model

import (
	"context"
	"errors"

	"github.com/rynvaro/axiom/domain"
)

// FinishReason reports how a model invocation completed. It is normalized
// by the model adapter: known provider reasons map to one of these four
// values, and an unrecognized provider reason is a protocol error, never
// a successful stop.
type FinishReason string

const (
	// FinishReasonStop is a normal completion with a final answer.
	FinishReasonStop FinishReason = "stop"
	// FinishReasonToolCalls is a completion that requests tool calls.
	FinishReasonToolCalls FinishReason = "tool_calls"
	// FinishReasonLength is an unsuccessful completion: the response was
	// truncated by a length limit. It fails the Run with a model error;
	// no partial message is committed and no tools are executed.
	FinishReasonLength FinishReason = "length"
	// FinishReasonContentFilter is an unsuccessful completion: the
	// response was stopped by a content filter. It is handled like
	// FinishReasonLength.
	FinishReasonContentFilter FinishReason = "content_filter"
)

// Valid reports whether f is one of the defined finish reasons.
func (f FinishReason) Valid() bool {
	switch f {
	case FinishReasonStop, FinishReasonToolCalls, FinishReasonLength,
		FinishReasonContentFilter:
		return true
	default:
		return false
	}
}

// IsSuccessful reports whether f is a successful completion. Only stop
// and tool_calls are successful; length and content_filter are
// unsuccessful completions that fail the Run.
func (f FinishReason) IsSuccessful() bool {
	return f == FinishReasonStop || f == FinishReasonToolCalls
}

// EventKind distinguishes the kinds of events in a normalized model
// stream.
type EventKind string

const (
	// ModelEventTextDelta is a fragment of assistant text.
	ModelEventTextDelta EventKind = "text_delta"
	// ModelEventToolCallStart announces a tool call, before its
	// arguments arrive. The announcement carries the call's
	// declared logical position (see Event.Ordinal); it does not
	// by itself fix execution order, which the engine derives
	// from Ordinal at completion.
	ModelEventToolCallStart EventKind = "tool_call_start"
	// ModelEventToolArgumentsDelta is a fragment of a tool call's JSON
	// arguments.
	ModelEventToolArgumentsDelta EventKind = "tool_arguments_delta"
	// ModelEventCompleted is the terminal event of a model invocation,
	// carrying the finish reason and the reported usage, if any.
	ModelEventCompleted EventKind = "completed"
)

// Valid reports whether k is one of the defined model event kinds.
func (k EventKind) Valid() bool {
	switch k {
	case ModelEventTextDelta, ModelEventToolCallStart,
		ModelEventToolArgumentsDelta, ModelEventCompleted:
		return true
	default:
		return false
	}
}

// Request is one request to a model. It is assembled by the engine
// from the frozen RunConfig, the published Session history, and the Run's
// staged transcript. Messages are ordered; the synthesized system message
// comes first and is derived from RunConfig for this request only.
//
// The Request values are independently owned deep copies of the
// engine's frozen state: Messages, Tools, and FailureNotices (including
// nested RawMessage bytes and RunError pointers) are copies, not
// aliases to frozen RunConfig or stored snapshots. The adapter owns the
// values it receives and may retain them.
type Request struct {
	// Ref is the complete identity of the Run this request belongs to.
	Ref domain.RunRef
	// ModelRef names the model to invoke, from the frozen RunConfig.
	ModelRef string
	// Messages are the ordered messages for this request: the synthesized
	// system message, the published history, and the staged transcript.
	Messages []domain.Message
	// Tools are the tool definitions available to this request.
	Tools []domain.ToolDefinition
	// FailureNotices are the typed failure notices published to the
	// Session, passed to the model so it can see that a previous Run
	// ended abnormally. A notice carries at least the prior Run's
	// complete Ref, its terminal status, a safe error code and message,
	// a chronological anchor, and an incomplete-batch warning. Notices
	// are passed in publication order, as explicitly labeled kernel-origin,
	// non-privileged runtime data: never as a fabricated assistant
	// answer, a tool result, an actual user utterance, or a system
	// instruction.
	FailureNotices []domain.RunFailureNotice
}

// Event is one normalized event in a model stream. Events are
// observations of one model invocation; they are not Run events.
type Event struct {
	// Kind is the kind of the event.
	Kind EventKind
	// TextDelta is a fragment of assistant text, for text_delta events.
	TextDelta string
	// CallID is the adapter-normalized ID of the tool call, for
	// tool_call_start and tool_arguments_delta events.
	CallID string
	// ToolName is the requested tool name, for tool_call_start events.
	ToolName string
	// Ordinal is the zero-based logical position of the tool call
	// within one model invocation, for tool_call_start events.
	// It declares execution order: the engine executes, persists,
	// and reports the invocation's calls in ascending Ordinal
	// order, not in stream arrival order. CallID remains the
	// fragment-correlation identity and is not replaced by
	// Ordinal. A successful tool_calls completion requires a
	// unique dense ordinal set 0..n-1 over the announced calls;
	// a negative, duplicate, or out-of-range ordinal is a
	// protocol error. Adapters map the provider's declared
	// position to Ordinal; for protocols without a separate
	// declared position, the adapter assigns declaration order
	// explicitly. Ordinal is meaningless on other event kinds.
	Ordinal int
	// ArgumentsDelta is a fragment of the tool call's JSON arguments,
	// for tool_arguments_delta events.
	ArgumentsDelta string
	// FinishReason is how the invocation completed, for completed events.
	FinishReason FinishReason
	// Usage is the token usage reported by the provider for this
	// invocation, nil when the provider reported none. It is counted
	// once, on this completed event.
	Usage *domain.Usage
}

// ErrProtocol reports a model-protocol violation detected by an adapter.
// An error matching ErrProtocol from Model.Stream or Stream.Next is
// classified as a protocol error unless context termination takes
// precedence. Adapters return it for malformed wire data, inconsistent
// tool-call identity, an unknown provider finish reason, or invalid
// terminal framing: defects that cannot be represented as a valid
// normalized event. Transport failures, provider rejections, and
// unsupported local configuration remain ordinary model errors.
var ErrProtocol = errors.New("model protocol error")

// Model is the port a model adapter implements. It streams one normalized
// model invocation. A non-streaming provider emits its full text and tool
// calls as events followed by the completed event; it must not claim
// token streaming.
type Model interface {
	// Stream starts one model invocation for the given request and
	// returns its event stream.
	Stream(ctx context.Context, request Request) (Stream, error)
}

// Stream is the normalized, pull-based stream of one model
// invocation. The final event is a completed event carrying the finish
// reason and the reported usage, if any. A non-nil error from Next means
// no usable event was returned. Providers must honor context
// cancellation, return promptly when cancelled, and make Close
// idempotent and nonblocking with respect to remote work.
type Stream interface {
	// Next returns the next normalized model event, or an error. Each
	// event returned by Next is independently owned by the caller; the
	// stream must not retain a mutable alias to a returned event or
	// mutate it afterwards.
	Next(ctx context.Context) (Event, error)
	// Close releases the stream.
	Close() error
}
