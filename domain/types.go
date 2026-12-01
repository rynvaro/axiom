package domain

import (
	"encoding/json"
	"time"
)

// JSONSchemaDraft202012 is the only JSON Schema dialect accepted by the
// v0.0.1 tool schema subset. A ToolDefinition whose InputSchema carries a
// $schema keyword must carry exactly this value; see ToolDefinition and
// docs/spec.md.
const JSONSchemaDraft202012 = "https://json-schema.org/draft/2020-12/schema"

// FailureHistoryPolicy controls what a terminal Run publishes to its
// Session history when the Run did not complete. The zero value isolates:
// a failed or cancelled Run publishes nothing, so the next Run starts from
// the last completed prefix. The policy is configured per Agent and may be
// overridden per Run; see AgentDefinition, RunRequest, and RunConfig.
type FailureHistoryPolicy uint8

const (
	// FailureHistoryIsolate is the default policy: a failed or cancelled
	// Run publishes no messages to its Session history.
	FailureHistoryIsolate FailureHistoryPolicy = iota
	// FailureHistoryRetain publishes the longest valid committed prefix of
	// a failed Run plus a typed failure notice. An incomplete tool-call
	// batch and everything after it are excluded; see RunFailureNotice.
	FailureHistoryRetain
)

// Valid reports whether p is one of the defined failure history policies.
func (p FailureHistoryPolicy) Valid() bool {
	return p == FailureHistoryIsolate || p == FailureHistoryRetain
}

// RunLimits bounds one Run. MaxSteps and Timeout are required and must be
// positive; InvocationTimeout is optional, zero meaning no separate
// per-invocation limit, and must not exceed the run deadline.
type RunLimits struct {
	// MaxSteps is the maximum number of model and tool invocations in the
	// Run, including failed or invalid attempted invocations. It must be
	// positive.
	MaxSteps int
	// Timeout is the maximum wall-clock duration of the Run. It must be
	// positive.
	Timeout time.Duration
	// InvocationTimeout bounds a single model or tool invocation. Zero
	// means no separate limit. The configured value may exceed Timeout;
	// the effective timeout is capped by the remaining run duration.
	InvocationTimeout time.Duration
}

// AgentDefinition is the host-supplied configuration of one agent. It is
// immutable input to a Run: the engine copies it into a RunConfig
// snapshot at start and never treats it as a live actor.
type AgentDefinition struct {
	// ID is a nonempty opaque host identifier for the agent.
	ID string
	// Instructions are the host-supplied system instructions for the
	// agent. They are data supplied by the host, never by a model or a
	// tool.
	Instructions string
	// ModelRef names the model the agent runs against. Its format is
	// adapter-defined.
	ModelRef string
	// AllowedTools lists the names of the tools the agent may call. The
	// engine resolves each name through the tool.Registry; see Tool.
	AllowedTools []string
	// DefaultLimits apply when a RunRequest does not override them.
	DefaultLimits RunLimits
	// FailureHistoryPolicy is the default failure history policy for Runs
	// of this agent. The zero value isolates failed history.
	FailureHistoryPolicy FailureHistoryPolicy
}

// RunRequest is the input to start one Run in a Session. Limits and
// FailureHistoryPolicy are optional overrides: a nil Limits uses the
// agent's DefaultLimits, and a nil FailureHistoryPolicy inherits the
// agent's policy. An explicit policy value overrides the agent default
// even when it equals the zero value.
type RunRequest struct {
	// SessionID identifies the Session the Run belongs to.
	SessionID string
	// Agent is the agent definition for the Run. It is copied at start.
	Agent AgentDefinition
	// Input is the user input that starts the Run.
	Input string
	// Limits overrides Agent.DefaultLimits when non-nil.
	Limits *RunLimits
	// FailureHistoryPolicy overrides Agent.FailureHistoryPolicy when
	// non-nil. It is frozen into RunConfig at start.
	FailureHistoryPolicy *FailureHistoryPolicy
}

// RunConfig is the resolved, frozen configuration of one Run, snapshotted
// at start. The engine builds each model.Request from it. System
// instructions are synthesized from this snapshot for every model.Request;
// they are never stored in the Run transcript or Session history.
type RunConfig struct {
	// AgentID identifies the agent this Run was started from.
	AgentID string
	// Instructions are the frozen system instructions for the Run.
	Instructions string
	// ModelRef names the model for the Run.
	ModelRef string
	// Tools are the resolved, registered tool definitions available to
	// the Run. Only tools listed here may be called.
	Tools []ToolDefinition
	// Limits are the resolved execution limits for the Run.
	Limits RunLimits
	// FailureHistoryPolicy is the frozen failure history policy for the
	// Run.
	FailureHistoryPolicy FailureHistoryPolicy
}

// ToolDefinition describes one registered tool. The name and the input
// schema are the contract the model sees; the executor is bound by the
// tool.Registry, not by this definition.
type ToolDefinition struct {
	// Name is the registered tool name the model must use.
	Name string
	// Description is human- and model-readable documentation of what the
	// tool does. It carries no execution authority.
	Description string
	// InputSchema is the JSON Schema for the tool's arguments. It must be
	// a JSON object schema with "type": "object" in the Draft 2020-12
	// subset defined by the execution specification: only the keywords
	// type (a single string), properties, required, additionalProperties
	// (a boolean or a schema; absent means allowed), items, enum, and
	// description are supported. $ref, composition, conditional, and
	// format keywords, boolean schemas (except additionalProperties),
	// remote references, malformed JSON, trailing values, and duplicate
	// object keys are rejected. Keyword allowlist enforcement and strict
	// duplicate-key parsing are the registry's responsibility in issue
	// #7; see Validate for the structural checks performed here.
	InputSchema json.RawMessage
}

// RunStatus is the lifecycle state of a Run. Status and RunPhase are
// separate: status is the lifecycle, phase is the implementation detail
// of a Running Run.
type RunStatus string

const (
	// RunStatusCreated is a Run that has been reserved but not started.
	RunStatusCreated RunStatus = "created"
	// RunStatusRunning is a Run that is executing.
	RunStatusRunning RunStatus = "running"
	// RunStatusCompleted is a Run that committed a final answer.
	RunStatusCompleted RunStatus = "completed"
	// RunStatusFailed is a Run that stopped with a fatal error or an
	// exhausted budget.
	RunStatusFailed RunStatus = "failed"
	// RunStatusCancelled is a Run whose cancellation was accepted.
	RunStatusCancelled RunStatus = "cancelled"
)

// Valid reports whether s is one of the defined Run statuses.
func (s RunStatus) Valid() bool {
	switch s {
	case RunStatusCreated, RunStatusRunning, RunStatusCompleted,
		RunStatusFailed, RunStatusCancelled:
		return true
	default:
		return false
	}
}

// IsTerminal reports whether s is a terminal status. Terminal states are
// immutable and mutually exclusive; exactly one terminal outcome is
// chosen per Run.
func (s RunStatus) IsTerminal() bool {
	switch s {
	case RunStatusCompleted, RunStatusFailed, RunStatusCancelled:
		return true
	default:
		return false
	}
}

// RunPhase is the execution phase of a Running Run. It is meaningful only
// while the Run status is Running; terminal Run snapshots carry the zero
// value.
type RunPhase string

const (
	// RunPhasePreparing is the phase that resolves configuration and
	// reserves the Session.
	RunPhasePreparing RunPhase = "preparing"
	// RunPhaseCallingModel is the phase that streams a model response.
	RunPhaseCallingModel RunPhase = "calling_model"
	// RunPhaseEvaluating is the phase that validates an assembled model
	// response.
	RunPhaseEvaluating RunPhase = "evaluating"
	// RunPhaseExecutingTool is the phase that executes one tool call.
	RunPhaseExecutingTool RunPhase = "executing_tool"
	// RunPhaseCommitting is the phase that commits state and message
	// changes.
	RunPhaseCommitting RunPhase = "committing"
)

// Valid reports whether p is one of the defined Run phases.
func (p RunPhase) Valid() bool {
	switch p {
	case RunPhasePreparing, RunPhaseCallingModel, RunPhaseEvaluating,
		RunPhaseExecutingTool, RunPhaseCommitting:
		return true
	default:
		return false
	}
}

// StepKind distinguishes a model invocation step from a single tool call
// step.
type StepKind string

const (
	// StepKindModel is a model invocation step.
	StepKindModel StepKind = "model"
	// StepKindTool is a single tool call step.
	StepKindTool StepKind = "tool"
)

// Valid reports whether k is one of the defined Step kinds.
func (k StepKind) Valid() bool {
	return k == StepKindModel || k == StepKindTool
}

// StepStatus is the outcome state of one Step.
type StepStatus string

const (
	// StepStatusRunning is a Step that has started and not yet finished.
	StepStatusRunning StepStatus = "running"
	// StepStatusSucceeded is a Step that completed successfully.
	StepStatusSucceeded StepStatus = "succeeded"
	// StepStatusFailed is a Step that finished with an error.
	StepStatusFailed StepStatus = "failed"
	// StepStatusCancelled is a Step that was cancelled before finishing.
	StepStatusCancelled StepStatus = "cancelled"
)

// Valid reports whether s is one of the defined Step statuses.
func (s StepStatus) Valid() bool {
	switch s {
	case StepStatusRunning, StepStatusSucceeded, StepStatusFailed,
		StepStatusCancelled:
		return true
	default:
		return false
	}
}

// MessageRole is the role of a Message. Tool output is data, never a
// privileged instruction; see Message for the field invariants of each
// role.
type MessageRole string

const (
	// MessageRoleSystem is a synthesized system message. It exists only
	// in a constructed model.Request and is never stored in a transcript
	// or history.
	MessageRoleSystem MessageRole = "system"
	// MessageRoleUser is a user-supplied message.
	MessageRoleUser MessageRole = "user"
	// MessageRoleAssistant is a model-produced message.
	MessageRoleAssistant MessageRole = "assistant"
	// MessageRoleTool is a message carrying exactly one ToolResult.
	MessageRoleTool MessageRole = "tool"
)

// Valid reports whether r is one of the defined Message roles.
func (r MessageRole) Valid() bool {
	switch r {
	case MessageRoleSystem, MessageRoleUser, MessageRoleAssistant,
		MessageRoleTool:
		return true
	default:
		return false
	}
}

// Step is one attempted model invocation or one individual tool call
// inside a Run. Steps record execution; they are not conversation
// messages.
type Step struct {
	// ID is unique within its Run.
	ID string
	// Ordinal is the 1-based position of the Step in its Run.
	Ordinal int
	// Kind distinguishes a model step from a tool step.
	Kind StepKind
	// Status is the current outcome state of the Step.
	Status StepStatus
	// Attempt is the attempt number of the Step. It is always 1 in
	// v0.0.1; there are no retries.
	Attempt int
	// ModelStepID identifies the originating model Step of a tool Step.
	// It is empty for model Steps.
	ModelStepID string
	// ToolCallID identifies the ToolCall this tool Step executes. It is
	// empty for model Steps.
	ToolCallID string
	// StartedAt is when the Step started. EndedAt is zero while the Step
	// is running.
	StartedAt time.Time
	EndedAt   time.Time
	// Failure is the terminal error of a failed Step, nil otherwise.
	Failure *RunError
}

// Message is one conversation message. Role-specific field invariants
// apply and are enforced by Validate:
//
//   - system and user messages use Text only: ToolCalls must be empty and
//     ToolResult must be nil.
//   - assistant messages use Text and/or ToolCalls, never ToolResult.
//     A stop response with neither text nor tool calls is a protocol
//     error, not an empty message; see model.FinishReason. Whitespace-only Text
//     counts as text: it is never silently trimmed.
//   - tool messages carry exactly one ToolResult: Text must be empty and
//     ToolCalls must be empty. Tool output lives only in ToolResult.Text.
//
// Message identity is the RunID/MessageID pair, scoped by the enclosing
// Session: RunID is unique only within its Session, so a MessageID is
// meaningful only together with its RunID and Session. The enclosing
// scope is supplied by SessionSnapshot.ID, model.Request.Ref.SessionID,
// or the enclosing RunSnapshot.Ref or Event.Ref as appropriate; a
// detached Message must be accompanied by its enclosing RunRef.
// Messages never carry secrets, contexts, channels, or live handles.
type Message struct {
	// ID is unique within its Run.
	ID string
	// RunID identifies the Run this Message belongs to.
	RunID string
	// Role is the role of the Message.
	Role MessageRole
	// Text is the message text. It is empty for tool messages.
	Text string
	// ModelStepID identifies the model Step that produced an assistant
	// message, or the model Step whose ToolCall a tool message answers.
	// It is empty for system and user messages.
	ModelStepID string
	// ToolCalls are the tool calls of an assistant message. They are
	// empty for every other role.
	ToolCalls []ToolCall
	// ToolResult is the single result of a tool message. It is nil for
	// every other role.
	ToolResult *ToolResult
}

// ToolCall is one model-requested tool invocation. Arguments is the
// complete JSON argument text for the call; fragments are never executed.
type ToolCall struct {
	// ID is the call ID, unique within its model response. It is
	// adapter-normalized; provider call IDs are never used as global IDs.
	ID string
	// Name is the registered tool name to invoke.
	Name string
	// Arguments is the complete JSON argument text for the call.
	Arguments string
}

// ToolResult is the outcome of one ToolCall. Tool output lives only in
// Text; there is no separate Message.Text for tool output. On an error
// result, Text is empty and Failure carries the safe, correlated error
// information; see Validate.
type ToolResult struct {
	// ModelStepID identifies the model Step whose ToolCall this result
	// answers.
	ModelStepID string
	// CallID identifies the ToolCall this result answers.
	CallID string
	// Text is the tool output. It is empty when Failure is set.
	Text string
	// Failure is the error of a failed tool invocation, nil on success.
	// A tool error is a recoverable result for the model unless the
	// engine cannot maintain its invariants; see ErrToolInvariant.
	Failure *RunError
}

// Usage reports token usage for one completed model invocation. Each
// field is optional: a nil field means the provider did not report that
// count, which is distinct from zero. Callers must not derive Total from
// Input and Output; use Total only when the provider reported it.
type Usage struct {
	// InputTokens is the reported number of input tokens, nil if unknown.
	InputTokens *int64
	// OutputTokens is the reported number of output tokens, nil if unknown.
	OutputTokens *int64
	// TotalTokens is the reported total number of tokens, nil if unknown.
	TotalTokens *int64
}

// TokenTally accumulates one token dimension across the model invocations
// of a Run. KnownSum is the sum of reported values only; ReportedInvocations
// counts the invocations that reported a value. A zero KnownSum with zero
// ReportedInvocations means unknown, not zero usage.
type TokenTally struct {
	// KnownSum is the sum of the values reported for this dimension.
	KnownSum int64
	// ReportedInvocations is the number of invocations that reported a
	// value for this dimension.
	ReportedInvocations int
}

// UsageSummary accumulates Usage across the model invocations of a Run.
// ModelInvocations counts every model attempt once, including failed
// attempts. Each reported value is added exactly once, on the completed
// event that reported it; see Add.
type UsageSummary struct {
	// ModelInvocations is the number of model attempts in the Run.
	ModelInvocations int
	// Input is the tally of reported input token counts.
	Input TokenTally
	// Output is the tally of reported output token counts.
	Output TokenTally
	// Total is the tally of reported total token counts.
	Total TokenTally
}

// RunFailureNotice is the typed terminal notice published to a Session
// when a Run fails under the Retain policy. It is a warning, not a
// message: it tells the next Run that a previous Run ended abnormally and
// that part of its transcript was withheld. Under the Isolate policy no
// notice is published either; later Runs receive published notices even
// under Isolate, because a notice is history, not a retained failure.
type RunFailureNotice struct {
	// Ref is the complete identity of the failed Run.
	Ref RunRef
	// AfterMessageID anchors the notice chronologically: it is the ID of
	// the last retained message of the failed Run identified by Ref, or
	// empty when that Run retained no message. It never refers to a
	// message from another Run.
	AfterMessageID string
	// Status is the terminal status of the failed Run (Failed or
	// Cancelled).
	Status RunStatus
	// Failure is a copy of the terminal RunError of the failed or
	// cancelled Run. It is the already-safe error: internal_error or
	// cancelled, with no invented details.
	Failure *RunError
	// IncompleteToolBatch reports whether the failed Run ended with an
	// incomplete tool-call batch: omitted tool calls may already have
	// had external effects, and no fabricated results were published for
	// them.
	IncompleteToolBatch bool
}

// SessionSnapshot is a serializable-shaped public snapshot of a Session.
// It carries no secrets, contexts, channels, or live handles. Snapshots
// returned across a boundary are copies; see Clone.
type SessionSnapshot struct {
	// ID is the Session identifier.
	ID string
	// AgentID identifies the Agent the Session is bound to.
	AgentID string
	// ActiveRunID identifies the currently active Run, or is empty when
	// no Run is active.
	ActiveRunID string
	// History is the ordered published conversation history of the
	// Session.
	History []Message
	// FailureNotices are the typed failure notices published to the
	// Session, in publication order. Each notice identifies its failed
	// Run by its complete Ref; see RunFailureNotice.
	FailureNotices []RunFailureNotice
}

// RunRef is the complete identity of a Run: the Session it belongs to
// and its Run ID, unique within that Session. RunID is unique only
// within its Session; there is no global RunID allocation or lookup.
// RunRef is the identity used by Store.LoadRun, Store.AbortRun,
// RunHandle.Ref, and Kernel.GetRun; see docs/spec.md.
type RunRef struct {
	// SessionID identifies the Session the Run belongs to.
	SessionID string
	// RunID identifies the Run within its Session.
	RunID string
}

// RunSnapshot is a serializable-shaped public snapshot of a Run. It
// carries no secrets, contexts, channels, or live handles. Snapshots
// returned across a boundary are copies; see Clone.
type RunSnapshot struct {
	// Ref is the complete identity of the Run: the Session it belongs
	// to and its Run ID, unique within that Session.
	Ref RunRef
	// Revision is the monotonically increasing revision of the Run.
	Revision uint64
	// Config is the frozen configuration snapshot of the Run.
	Config RunConfig
	// Status is the lifecycle state of the Run.
	Status RunStatus
	// Phase is the execution phase while Status is Running; it is the
	// zero value once the Run is terminal.
	Phase RunPhase
	// Steps are the execution steps of the Run, in ordinal order.
	Steps []Step
	// Transcript is the staged transcript of the Run: its committed
	// messages, including the input message and tool messages. It is
	// published to the Session only at the terminal commit, according to
	// the frozen FailureHistoryPolicy.
	Transcript []Message
	// Usage is the accumulated token usage of the Run.
	Usage UsageSummary
	// CreatedAt is when the Run was reserved. StartedAt is when the Run
	// entered Running. EndedAt is zero while the Run is not terminal.
	CreatedAt time.Time
	StartedAt time.Time
	EndedAt   time.Time
	// Failure is the terminal error of a failed or cancelled Run, nil
	// otherwise.
	Failure *RunError
	// FinalMessageID identifies the final assistant message of a
	// completed Run, or is empty when there is none.
	FinalMessageID string
}

// RunResult is the terminal result of a Run. It is the authoritative
// output of the Run, independent of event consumption.
type RunResult struct {
	// Ref is the complete identity of the Run this result belongs to.
	Ref RunRef
	// Status is the terminal status of the Run.
	Status RunStatus
	// Final is the final assistant message of a completed Run, or nil
	// when there is none.
	Final *Message
	// Usage is the accumulated token usage of the Run.
	Usage UsageSummary
	// Failure is the terminal error of a failed or cancelled Run, nil
	// otherwise.
	Failure *RunError
}
