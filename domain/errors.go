package domain

// ErrorCode is the typed category of a RunError. Codes are stable
// machine-readable strings; the Message of a RunError carries the safe,
// human-readable detail. Unknown error codes must never be invented by an
// adapter: map an unrecognized failure to ErrorInternal.
type ErrorCode string

const (
	// ErrorInvalidInput is invalid host input or an invalid contract
	// value, such as a bad configuration or an unknown policy value.
	ErrorInvalidInput ErrorCode = "invalid_input"
	// ErrorSessionBusy is a competing Start on a Session that already has
	// an active Run, or deletion of a Session that still has an active
	// reservation.
	ErrorSessionBusy ErrorCode = "session_busy"
	// ErrorNotFound is a requested Run or Session that does not exist.
	ErrorNotFound ErrorCode = "not_found"
	// ErrorModel is a model or provider failure, including an
	// unsuccessful completion (length or content filter) that fails the
	// Run.
	ErrorModel ErrorCode = "model_error"
	// ErrorProtocol is a malformed normalized protocol event, an
	// unrecognized provider finish reason, an invalid Usage report, an
	// empty assistant response, or an adapter-detected violation of the
	// supported model-response protocol, reported with an error matching
	// the model port's protocol-error signal.
	ErrorProtocol ErrorCode = "protocol_error"
	// ErrorToolRejected is a tool call that was rejected before
	// execution: unknown or disallowed tool, or invalid arguments.
	ErrorToolRejected ErrorCode = "tool_rejected"
	// ErrorTool is an ordinary tool execution error. It is a recoverable
	// result for the model, not a fatal Run failure.
	ErrorTool ErrorCode = "tool_error"
	// ErrorLimitExceeded is an exhausted step budget or deadline.
	ErrorLimitExceeded ErrorCode = "limit_exceeded"
	// ErrorStorage is a store failure, such as a rejected revision-checked
	// commit.
	ErrorStorage ErrorCode = "storage_error"
	// ErrorInternal is a fatal kernel invariant failure, including an
	// ErrToolInvariant signal from a trusted executor.
	ErrorInternal ErrorCode = "internal_error"
	// ErrorCancelled is a Run or Step cancelled by request.
	ErrorCancelled ErrorCode = "cancelled"
)

// Valid reports whether c is one of the defined error codes.
func (c ErrorCode) Valid() bool {
	switch c {
	case ErrorInvalidInput, ErrorSessionBusy, ErrorNotFound, ErrorModel,
		ErrorProtocol, ErrorToolRejected, ErrorTool, ErrorLimitExceeded,
		ErrorStorage, ErrorInternal, ErrorCancelled:
		return true
	default:
		return false
	}
}

// RunError is the typed error carried by Steps, ToolResults, Events, and
// terminal Run outcomes. Message must be safe to surface: it never
// contains secrets, credentials, or provider-internal detail. Ref identifies the Run the error relates to; StepID and ToolCallID
// identify the Step and ToolCall. They are empty when not applicable.
type RunError struct {
	// Code is the error category.
	Code ErrorCode
	// Message is the safe, human-readable detail of the error.
	Message string
	// Ref identifies the Run the error relates to, if any. It is the
	// zero value for a pre-admission error, before a Run has been
	// assigned.
	Ref RunRef
	// StepID identifies the Step the error relates to, if any.
	StepID string
	// ToolCallID identifies the ToolCall the error relates to, if any.
	ToolCallID string
}

// Error implements the error interface. It renders as "code: message"
// when a message is present, or as the code alone. It never panics on a
// nil receiver.
func (e *RunError) Error() string {
	if e == nil {
		return "run error"
	}
	if e.Message != "" {
		return string(e.Code) + ": " + e.Message
	}
	return string(e.Code)
}

// Clone returns a deep copy of e, or nil when e is nil. RunError values
// are treated as immutable after creation; Clone exists so that snapshot
// copies never share a mutable error value with their source.
func (e *RunError) Clone() *RunError {
	if e == nil {
		return nil
	}
	copied := *e
	return &copied
}
