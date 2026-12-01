package domain

import (
	"encoding/json"
	"math"
)

// invalidInputError builds the RunError returned by the Validate methods
// in this file. Validation failures are always invalid_input errors;
// they carry no Run, Step, or ToolCall IDs because validation runs before
// those identities are assigned.
func invalidInputError(message string) *RunError {
	return &RunError{Code: ErrorInvalidInput, Message: message}
}

// Validate checks the structural invariants of a RunLimits value: MaxSteps
// and Timeout must be positive, and InvocationTimeout must not be
// negative. It returns an invalid_input RunError on failure.
func (l RunLimits) Validate() error {
	if l.MaxSteps <= 0 {
		return invalidInputError("run limits: MaxSteps must be positive")
	}
	if l.Timeout <= 0 {
		return invalidInputError("run limits: Timeout must be positive")
	}
	if l.InvocationTimeout < 0 {
		return invalidInputError("run limits: InvocationTimeout must not be negative")
	}
	return nil
}

// Validate checks the structural invariants of an AgentDefinition: a
// nonempty ID, valid DefaultLimits, a defined FailureHistoryPolicy, and
// nonempty allowed tool names. It does not check that the allowed tools
// are registered; registration is the registry's responsibility.
func (a AgentDefinition) Validate() error {
	if a.ID == "" {
		return invalidInputError("agent definition: ID must not be empty")
	}
	if err := a.DefaultLimits.Validate(); err != nil {
		return err
	}
	if !a.FailureHistoryPolicy.Valid() {
		return invalidInputError("agent definition: unknown FailureHistoryPolicy")
	}
	for _, name := range a.AllowedTools {
		if name == "" {
			return invalidInputError("agent definition: allowed tool name must not be empty")
		}
	}
	return nil
}

// Validate checks the structural invariants of a RunRequest: a nonempty
// SessionID, a valid Agent, and valid optional overrides. A nil Limits
// inherits the agent default; a nil FailureHistoryPolicy inherits the
// agent policy. An explicit policy value is checked even when it equals
// the zero value.
func (r RunRequest) Validate() error {
	if r.SessionID == "" {
		return invalidInputError("run request: SessionID must not be empty")
	}
	if err := r.Agent.Validate(); err != nil {
		return err
	}
	if r.Limits != nil {
		if err := r.Limits.Validate(); err != nil {
			return err
		}
	}
	if r.FailureHistoryPolicy != nil && !r.FailureHistoryPolicy.Valid() {
		return invalidInputError("run request: unknown FailureHistoryPolicy")
	}
	return nil
}

// Validate checks the structural invariants of a RunConfig: a nonempty
// AgentID, valid Limits, a defined FailureHistoryPolicy, and valid tool
// definitions.
func (c RunConfig) Validate() error {
	if c.AgentID == "" {
		return invalidInputError("run config: AgentID must not be empty")
	}
	if err := c.Limits.Validate(); err != nil {
		return err
	}
	if !c.FailureHistoryPolicy.Valid() {
		return invalidInputError("run config: unknown FailureHistoryPolicy")
	}
	for _, tool := range c.Tools {
		if err := tool.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// Validate checks the structural invariants of a ToolDefinition: a
// nonempty Name and an InputSchema that is a JSON object schema with
// "type": "object". A $schema keyword, when present, must equal
// JSONSchemaDraft202012.
//
// Validate deliberately does not enforce the keyword allowlist or
// duplicate-key rejection: the allowlist is enforced by the registry in
// issue #7, and duplicate-key rejection needs the strict JSON parser #7
// chooses, because encoding/json accepts duplicate keys. Registry schema
// validation is mandatory for every resolved allowed definition,
// including definitions from a host-supplied registry. Callers must not
// treat a successful Validate as proof that a schema satisfies the full
// Draft 2020-12 subset.
func (t ToolDefinition) Validate() error {
	if t.Name == "" {
		return invalidInputError("tool definition: Name must not be empty")
	}
	if len(t.InputSchema) == 0 {
		return invalidInputError("tool definition: InputSchema must not be empty")
	}
	var schema map[string]json.RawMessage
	if err := json.Unmarshal(t.InputSchema, &schema); err != nil {
		return invalidInputError("tool definition: InputSchema must be valid JSON")
	}
	var schemaType string
	if raw, ok := schema["type"]; ok {
		if err := json.Unmarshal(raw, &schemaType); err != nil || schemaType != "object" {
			return invalidInputError("tool definition: InputSchema type must be \"object\"")
		}
	} else {
		return invalidInputError("tool definition: InputSchema must declare type \"object\"")
	}
	if raw, ok := schema["$schema"]; ok {
		var dialect string
		if err := json.Unmarshal(raw, &dialect); err != nil || dialect != JSONSchemaDraft202012 {
			return invalidInputError("tool definition: InputSchema $schema must be " + JSONSchemaDraft202012)
		}
	}
	return nil
}

// Validate checks the structural invariants of a Step: a nonempty ID, an
// ordinal starting at 1, a defined kind and status, Attempt equal to 1
// (there are no retries in v0.0.1), and the parent-ID rules: a model Step
// carries no parent IDs, while a tool Step references its originating
// model Step and ToolCall.
func (s Step) Validate() error {
	if s.ID == "" {
		return invalidInputError("step: ID must not be empty")
	}
	if s.Ordinal < 1 {
		return invalidInputError("step: Ordinal must start at 1")
	}
	if !s.Kind.Valid() {
		return invalidInputError("step: unknown Kind")
	}
	if !s.Status.Valid() {
		return invalidInputError("step: unknown Status")
	}
	if s.Attempt != 1 {
		return invalidInputError("step: Attempt must be 1 in v0.0.1")
	}
	switch s.Kind {
	case StepKindModel:
		if s.ModelStepID != "" || s.ToolCallID != "" {
			return invalidInputError("step: model step must not carry parent IDs")
		}
	case StepKindTool:
		if s.ModelStepID == "" || s.ToolCallID == "" {
			return invalidInputError("step: tool step must reference its model step and tool call")
		}
	}
	return nil
}

// Validate checks the role-specific field invariants of a Message:
//
//   - system and user messages use Text only: ToolCalls must be empty,
//     ToolResult must be nil, and ModelStepID must be empty.
//   - assistant messages use Text and/or ToolCalls, never ToolResult.
//     An assistant message with neither text nor tool calls is invalid:
//     a stop response with neither is a protocol error, not an empty
//     message. Whitespace-only Text counts as text and is never
//     trimmed. ToolCall IDs must be unique within a single assistant
//     message; the same ID may appear again in a different model step.
//   - tool messages carry exactly one ToolResult: Text must be empty,
//     ToolCalls must be empty, and ModelStepID must equal
//     ToolResult.ModelStepID.
//
// Validate returns invalid_input errors. That code is for host input and
// configuration; when the engine rejects a normalized model response, it
// maps the failure to protocol_error rather than forwarding
// invalid_input.
//
// Validate does not check that a message's IDs exist in any store, that
// a ToolCall ID matches a call in another message, or that a ToolCall's
// Arguments are valid JSON; cross-message correlation and argument
// validation happen before execution in issues #7 and #9.
func (m Message) Validate() error {
	if m.ID == "" {
		return invalidInputError("message: ID must not be empty")
	}
	if m.RunID == "" {
		return invalidInputError("message: RunID must not be empty")
	}
	if !m.Role.Valid() {
		return invalidInputError("message: unknown Role")
	}
	switch m.Role {
	case MessageRoleSystem, MessageRoleUser:
		if len(m.ToolCalls) != 0 {
			return invalidInputError("message: system and user messages must not carry tool calls")
		}
		if m.ToolResult != nil {
			return invalidInputError("message: system and user messages must not carry a tool result")
		}
		if m.ModelStepID != "" {
			return invalidInputError("message: system and user messages must not carry a model step ID")
		}
	case MessageRoleAssistant:
		if m.ToolResult != nil {
			return invalidInputError("message: assistant messages must not carry a tool result")
		}
		if m.ModelStepID == "" {
			return invalidInputError("message: assistant messages must carry the producing model step ID")
		}
		if m.Text == "" && len(m.ToolCalls) == 0 {
			return invalidInputError("message: assistant message must have text or tool calls")
		}
		seen := make(map[string]struct{}, len(m.ToolCalls))
		for _, call := range m.ToolCalls {
			if call.ID == "" || call.Name == "" {
				return invalidInputError("message: tool call must have an ID and a name")
			}
			if _, duplicate := seen[call.ID]; duplicate {
				return invalidInputError("message: duplicate tool call ID in one assistant message")
			}
			seen[call.ID] = struct{}{}
		}
	case MessageRoleTool:
		if m.Text != "" {
			return invalidInputError("message: tool messages must not carry text")
		}
		if len(m.ToolCalls) != 0 {
			return invalidInputError("message: tool messages must not carry tool calls")
		}
		if m.ToolResult == nil {
			return invalidInputError("message: tool messages must carry a tool result")
		}
		if err := m.ToolResult.Validate(); err != nil {
			return err
		}
		if m.ModelStepID != m.ToolResult.ModelStepID {
			return invalidInputError("message: tool message model step ID must match its tool result")
		}
	}
	return nil
}

// Validate checks the structural invariants of a ToolResult: nonempty
// ModelStepID and CallID, a defined Failure code when Failure is set,
// and, on an error result, empty Text. The error information of a failed
// invocation lives in Failure; Text must not duplicate it. A successful
// result may carry empty Text. When Failure carries a nonempty nested
// ToolCallID, it must equal this result's CallID: a mismatch is locally
// contradictory. An empty nested ID remains allowed. Validate returns
// invalid_input errors; when the engine rejects a normalized model
// response, it maps the failure to protocol_error rather than
// forwarding invalid_input.
//
// Validate does not check that CallID matches a call in the originating
// assistant message or that ModelStepID matches a recorded step; that
// cross-message correlation belongs to the engine in issue #9.
func (r ToolResult) Validate() error {
	if r.ModelStepID == "" {
		return invalidInputError("tool result: ModelStepID must not be empty")
	}
	if r.CallID == "" {
		return invalidInputError("tool result: CallID must not be empty")
	}
	if r.Failure != nil {
		if !r.Failure.Code.Valid() {
			return invalidInputError("tool result: Failure Code must be a defined error code")
		}
		if r.Failure.ToolCallID != "" && r.Failure.ToolCallID != r.CallID {
			return invalidInputError("tool result: Failure ToolCallID must equal CallID when set")
		}
		if r.Text != "" {
			return invalidInputError("tool result: Text must be empty on an error result")
		}
	}
	return nil
}

// Add records one model invocation attempt into the summary. Call Add
// exactly once per model attempt: pass the Usage reported by the
// completed event, or nil when the attempt produced no usable usage, for
// example on a failed attempt. ModelInvocations increments on every call,
// including calls that report invalid usage: an attempt happened, and the
// count must reflect it. Each reported value is added exactly once and
// increments its ReportedInvocations.
//
// A negative, otherwise invalid, or overflowing reported value is a
// protocol error: Add returns a RunError with Code ErrorProtocol and
// leaves all token tallies unchanged, so no invalid or partially applied
// usage is ever accumulated from that event. The attempt itself is still
// counted, so ReportedInvocations can never equal ModelInvocations
// while an invalid report was discarded. Previously recorded valid
// totals are preserved. Total is accumulated independently; it is never
// derived from Input and Output.
//
// Counters are guarded against overflow: a counter that would overflow
// is a protocol error rather than a wrap. The guard cannot trigger in
// practice, but the contract is explicit: counts never wrap.
func (s *UsageSummary) Add(u *Usage) error {
	if s.ModelInvocations == math.MaxInt {
		return &RunError{Code: ErrorProtocol, Message: "model invocation count overflow"}
	}
	s.ModelInvocations++
	if u == nil {
		return nil
	}
	// Validate every reported value before mutating any tally.
	if err := checkUsageValue(u.InputTokens); err != nil {
		return err
	}
	if err := checkUsageValue(u.OutputTokens); err != nil {
		return err
	}
	if err := checkUsageValue(u.TotalTokens); err != nil {
		return err
	}
	if err := checkUsageOverflow(s.Input, u.InputTokens); err != nil {
		return err
	}
	if err := checkUsageOverflow(s.Output, u.OutputTokens); err != nil {
		return err
	}
	if err := checkUsageOverflow(s.Total, u.TotalTokens); err != nil {
		return err
	}
	// Only a reported dimension can overflow its report counter.
	if u.InputTokens != nil {
		if err := checkReportCountOverflow(s.Input); err != nil {
			return err
		}
	}
	if u.OutputTokens != nil {
		if err := checkReportCountOverflow(s.Output); err != nil {
			return err
		}
	}
	if u.TotalTokens != nil {
		if err := checkReportCountOverflow(s.Total); err != nil {
			return err
		}
	}
	addUsageValue(&s.Input, u.InputTokens)
	addUsageValue(&s.Output, u.OutputTokens)
	addUsageValue(&s.Total, u.TotalTokens)
	return nil
}

// checkUsageValue rejects a reported token count that is negative.
func checkUsageValue(v *int64) error {
	if v != nil && *v < 0 {
		return &RunError{Code: ErrorProtocol, Message: "usage token count must not be negative"}
	}
	return nil
}

// checkUsageOverflow rejects a reported token count that would overflow
// the accumulated sum.
func checkUsageOverflow(tally TokenTally, v *int64) error {
	if v != nil && *v > math.MaxInt64-tally.KnownSum {
		return &RunError{Code: ErrorProtocol, Message: "usage token count overflow"}
	}
	return nil
}

// checkReportCountOverflow rejects a report that would overflow the
// tally's report counter.
func checkReportCountOverflow(tally TokenTally) error {
	if tally.ReportedInvocations == math.MaxInt {
		return &RunError{Code: ErrorProtocol, Message: "usage report count overflow"}
	}
	return nil
}

// addUsageValue adds one reported value to a tally. A nil value means
// the provider did not report this dimension and adds nothing.
func addUsageValue(tally *TokenTally, v *int64) {
	if v == nil {
		return
	}
	tally.KnownSum += *v
	tally.ReportedInvocations++
}
