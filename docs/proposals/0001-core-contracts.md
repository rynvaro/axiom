# Proposal 0001 — Core contracts for v0.0.1

[简体中文](../zh-CN/proposals/0001-core-contracts.md) · [Issue #4](https://github.com/rynvaro/axiom/issues/4) · [Architecture](../architecture.md) · [Specification](../spec.md) · [ADR 0001](../decisions/0001-go.md)

**Status: Accepted by the maintainer (PR #12, merged 2026-12-01).** This proposal is now historical; the normative specification is [docs/spec.md](../spec.md) (and its Chinese translation), reconciled with this proposal in issue #4. The exact approved Go signatures are recorded in the code and GoDoc of the root package. See the acceptance note at the end of this document for the signature refinements made during #4.

**Superseded in part by [Proposal 0002](0002-package-architecture.md) (package architecture and public API organization, accepted by the maintainer decision in Issue #15; PR #16 merged the proposal document):** the single root package layout and the RunID-based identity fields are replaced by the `domain`, `store`, `model`, `tool`, and `event` packages and the RunRef field mapping. The core contract decisions D1–D6 stand; the exact approved Go signatures now live in those packages and their GoDoc, not only in the root package.

**Addendum (issue #5, PR #14):** the Store design is refined by the maintainer-approved production-oriented redesign: `RunRef{SessionID, RunID}` is the complete Run identity; the Session is the aggregate and atomic transaction boundary, with per-Session locks and no global Run index; published snapshots are internally immutable; `store.TerminalHistory` is the shared pure terminal-publication rule; a committed RunConfig must equal the frozen one recorded at admission. The in-memory implementation lives in `store/memory`. The core contract decisions D1–D6 stand.

## 1. Scope and decision summary

Define the shared contracts required by #5 (store), #6 (model), #7 (tools), #8 (events/controls) and #9 (engine). Do not implement these subsystems in #4. No provider SDK, HTTP/SSE, MCP, RAG, durable recovery, approvals, scheduler, multi-agent protocol or new production dependency. The maintainer has intentionally left package/directory layout open.

| Decision | Recommendation | Alternative and trade-off |
| --- | --- | --- |
| D1. History publication | Stage the entire Run transcript; publish atomically at terminal commit. Default isolate Failed/Cancelled history; opt in to retain a valid prefix and a typed terminal notice. Execution traces are independent. | Unconditional isolation loses cross-Run failure context; unconditional retention risks incomplete tool chains. The maintainer accepted the configurable two-policy direction; reconcile spec §4 on proposal acceptance. |
| D2. Model and event streams | Context-aware pull streams (Next/Close), bounded nonblocking public event queue. | Channels alone are idiomatic but require an additional error/termination mechanism and careful producer cancellation. |
| D3. Session ownership | Atomic per-session reservation with Run ID as owner; revision-checked atomic writes. | A process-local engine mutex alone cannot guarantee correctness when several engine instances share a Store. |
| D4. Cancellation | Cooperative adapters; one terminal outcome, no claim of hard preemption or rollback. | Detaching arbitrary stuck tools can release resources too early and permit overlapping side effects. |
| D5. Public data | Small serializable-shaped snapshots, typed errors/events, explicit model/tool correlation, independent Run IDs. | Provider wire structs or arbitrary interface{} payloads couple consumers to implementations. |
| D6. Package boundaries | Decide by actual dependency graph in #4; contracts owned by kernel, concrete components implement them. | Pre-create public packages now: risks circular imports and premature public commitments. |

## 2. Domain and ownership

```mermaid
flowchart TD
    A["AgentDefinition (host configuration)"] --> R["Run configuration snapshot"]
    S["Session (published history)"] --> R
    R --> X["Run transcript + steps + outcome"]
    X -->|atomic terminal publication by policy| S
    X --> E["Per-run event stream"]
    R --> M["Model request = instructions + history + current transcript"]
```

AgentDefinition is immutable input to Start (copied, not a live actor). Session is bound to one AgentID, can be created on first use, and owns the published history. A Run belongs to one Session, represents one bounded invocation, and owns its input, staged transcript, steps and terminal result. Step is one attempted model or individual tool call. Events are observations, not conversation messages or commands.

ID contracts: AgentID and SessionID are nonempty opaque host identifiers; RunID is kernel-generated and unique within the shared Store; StepID and MessageID are unique within a Run (message identity is the RunID/MessageID pair); ToolCallID is adapter-normalized and unique within its model response, with correlation scoped by RunID and model StepID. The engine assigns IDs and ordinals before recording steps. Never use provider call IDs as global IDs. Use explicit aliases or defined string types as appropriate, not a dependency for UUID generation. No secrets, contexts, channels, executor handles or mutable provider objects in snapshots.

### Illustrative Go shapes

```go
type FailureHistoryPolicy uint8

const (
    FailureHistoryIsolate FailureHistoryPolicy = iota
    FailureHistoryRetain
)

type AgentDefinition struct {
    ID string
    Instructions string
    ModelRef string
    AllowedTools []string
    DefaultLimits RunLimits
    FailureHistoryPolicy FailureHistoryPolicy // Zero value isolates.
}
type RunLimits struct {
    MaxSteps int
    Timeout time.Duration
    InvocationTimeout time.Duration // Zero means no separate limit.
}
type RunRequest struct {
    SessionID string
    Agent AgentDefinition
    Input string
    Limits *RunLimits // Optional complete override, not a field merge.
    FailureHistoryPolicy *FailureHistoryPolicy // Nil inherits Agent default.
}
type RunConfig struct {
    AgentID string
    Instructions string
    ModelRef string
    Tools []ToolDefinition
    Limits RunLimits
    FailureHistoryPolicy FailureHistoryPolicy // Resolved at Start.
}
type SessionSnapshot struct {
    ID, AgentID, ActiveRunID string
    Revision uint64
    History []Message
    FailureNotices []RunFailureNotice
}
type RunFailureNotice struct {
    RunID, AfterMessageID string
    Status RunStatus // Failed or Cancelled.
    Failure *RunError // Sanitized terminal reason.
    IncompleteToolBatch bool // Effects may have occurred in omitted calls.
}
type RunSnapshot struct {
    ID, SessionID string
    Revision uint64
    Config RunConfig
    Status RunStatus
    Phase RunPhase
    Steps []Step
    Transcript []Message
    Usage UsageSummary
    CreatedAt, StartedAt, EndedAt time.Time
    Failure *RunError
    FinalMessageID string
}
type Step struct {
    ID string
    Ordinal int
    Kind StepKind // model or tool
    Status StepStatus // running, succeeded, failed, cancelled
    Attempt int // Always 1 in v0.0.1.
    ModelStepID, ToolCallID string // Empty for model steps; required for tool steps.
    StartedAt, EndedAt time.Time
    Failure *RunError
}
type Message struct {
    ID, RunID string
    Role MessageRole
    Text string
    ModelStepID string
    ToolCalls []ToolCall
    ToolResult *ToolResult
}
type ToolCall struct {
    ID, Name string
    Arguments string // Exact assembled JSON text; can be invalid.
}
type ToolResult struct {
    ModelStepID, CallID string
    Text string
    Failure *RunError
}
```

Use typed enums for status, phase, role, step kind/status and error category. Terminal status is Completed, Failed or Cancelled; Phase is meaningful only while Running. The system instruction is synthesized from the RunConfig on each model request, not accepted as a user-supplied privileged message. Transcript stores user, assistant and tool messages. Assistant tool calls and subsequent tool messages preserve correlation; one tool result per call.

Identity and role invariants: a model Step has its own ID, and its ModelStepID and ToolCallID are empty. A tool Step has its own ID and references the originating model Step.ID and ToolCall.ID. A user message (or synthesized system message) has no ModelStepID; an assistant message carries the producing model Step.ID; a tool message carries the same originating ModelStepID as its ToolResult and the tool Step. The correlation key remains (RunID, ModelStepID, ToolCallID), not ToolCallID alone. For system/user roles, use Message.Text only; for assistant, use Message.Text and/or ToolCalls, with no ToolResult; for tool, ToolResult is required, Message.Text is empty and ToolCalls is empty. ToolResult.Text is the single source of tool output; adapters encode its Failure separately or alongside that text, without duplicating the text in Message.Text. Tool result text may carry JSON as text, but generic multimodal/structured-output/artifact APIs are deferred. Invalid argument text is preserved safely rather than forcing it into a json.RawMessage that cannot serialize. Adapters that cannot represent a malformed call when replaying must report a protocol error, not silently drop correlation.

All mutable slices/maps/byte buffers/pointers crossing the kernel boundary are copied or have documented exclusive ownership. Public snapshots are copies; external mutation must not change stored state. Freeze resolved allowed definitions and executor references at Start; executors remain live runtime dependencies, not stored configuration. Concurrent safety of shared adapters and external resources is a host/adapter obligation. Validate nonempty IDs, positive MaxSteps/Timeout and nonnegative InvocationTimeout before reserving a Session. No implicit default unlimited run.

FailureHistoryPolicy is configured by the host: the zero value isolates failed history; RunRequest may override the AgentDefinition default (nil inherits, a non-nil pointer to Isolate explicitly overrides Retain). Resolve and validate the enum before session reservation; unknown values are invalid_input. Freeze the resolved policy in RunConfig for the lifetime of the Run. It controls only publication of this Run at terminal commit, not earlier published history, execution trace retention or same-Run tool feedback.

## 3. Public API and lifetime

```go
type RunHandle interface {
    ID() string
    Events() EventStream
    Wait(ctx context.Context) (RunResult, error)
    Cancel() bool
}
type RunResult struct {
    RunID, SessionID string
    Status RunStatus
    Final *Message
    Usage UsageSummary
    Failure *RunError
}
type EventStream interface {
    Next(ctx context.Context) (Event, error)
    Close() error
}
// Intended engine methods (implement in #9, not #4):
// Start(ctx context.Context, request RunRequest) (RunHandle, error)
// GetRun(ctx context.Context, runID string) (RunSnapshot, error)
```

Start validates configuration and atomically reserves the Session/records the initial Run before returning the handle. A rejected Start returns a typed error and no handle; no reservation is leaked. A successful Start creates exactly one execution, even if the consumer never reads events. The supplied context governs the lifetime of the Run; an HTTP host wanting a run to survive disconnect must provide a separate managed context. Wait's context governs only the wait; Wait may be called more than once and does not cancel the Run. Wait returns a terminal RunResult (including Failed/Cancelled) as a value; its own error is for an interrupted wait. GetRun returns a Store snapshot; the live handle is authoritative for the exceptional store-failure case in §6.

Cancel is idempotent and returns true only for the first accepted cancellation *request*, not a guarantee of a Cancelled terminal result. Completion may win if its terminal commit is already in progress. The engine is the sole writer of transitions and stops initiating new work after observing cancellation. Terminal results are immutable. Run deadline expiry is Failed/limit_exceeded; explicit or parent-context cancellation is Cancelled. If the parent deadline expires, treat it as a deadline/limit failure. No Pause or Resume API yet.

## 4. Model port and real streaming

```go
type Model interface {
    Stream(ctx context.Context, request ModelRequest) (ModelStream, error)
}
type ModelRequest struct {
    ModelRef string
    Messages []Message
    FailureNotices []RunFailureNotice // Host-origin context, not dialogue.
    Tools []ToolDefinition
}
type ModelStream interface {
    Next(ctx context.Context) (ModelEvent, error)
    Close() error
}
type FinishReason string

const (
    FinishReasonStop          FinishReason = "stop"
    FinishReasonToolCalls     FinishReason = "tool_calls"
    FinishReasonLength        FinishReason = "length"
    FinishReasonContentFilter FinishReason = "content_filter"
)
type ModelEvent struct {
    Kind ModelEventKind
    TextDelta string
    CallID, ToolName, ArgumentsDelta string
    FinishReason FinishReason
    Usage *Usage
}
type Usage struct {
    InputTokens, OutputTokens, TotalTokens *int64
}
type TokenTally struct {
    KnownSum int64
    ReportedInvocations int
}
type UsageSummary struct {
    ModelInvocations int
    Input, Output, Total TokenTally
}
```

One model invocation receives an ordered stream with these tagged events:

| Kind | Required fields / meaning |
| --- | --- |
| text_delta | TextDelta; immediately emit corresponding public message.delta. |
| tool_call_start | CallID, ToolName; unique call ID; declares tool order. |
| tool_arguments_delta | Existing CallID, ArgumentsDelta; concatenate exactly. |
| completed | FinishReason (stop, tool_calls, length or content_filter), optional Usage; exactly once, last semantic event. |

Unknown kinds, duplicate call IDs, deltas for undeclared calls, inconsistent finish reason or EOF before completed are protocol failures. A completion with tool_calls requires at least one call; stop requires none. The FinishReason enum above is exhaustive for v0.0.1: stop and tool_calls are successful model responses; length (truncated output) and content_filter are explicit unsuccessful completions and produce Failed/model_error, with a safe reason identifying the termination. Unknown/empty FinishReason is protocol_error. On length/content_filter, count reported valid Usage once, mark the model Step failed, do not commit the partial assistant message, do not execute any returned tool calls, and do not emit model.completed/message.completed. A transport/provider error before a completed event is returned by Stream or Next as error and maps to model_error, except kernel-observed Run cancellation/deadline and malformed normalized protocol (protocol_error, including premature EOF). A non-nil Next error means no usable event; adapters must not return a usable event together with an error. The kernel stops consuming at completed and closes the stream; adapter must not emit further semantic events. A non-streaming adapter may emit its full text/calls followed by completed; do not fake token-by-token streaming.

Build ModelRequest from system instruction, published Session history, its typed failure notices and the current Run transcript. FailureNotices is copied from the reserved Session snapshot; each notice is anchored after the retained message identified by (RunID, AfterMessageID). Preserve chronological order. The model adapter must convey notices as explicitly labeled kernel-origin, non-privileged runtime data, not a fabricated assistant answer, tool result, actual user utterance or system instruction. Provider-specific encoding is deliberately adapter-defined, not a new universal message role. The minimum semantic encoding includes the prior RunID, terminal status, safe error code/message, chronological anchor and incomplete-batch warning when present. The adapter may use structured data or an explicitly labeled, escaped non-privileged data block; it must not present the notice as user-authored or promote it to privileged instructions. If safe faithful encoding is unavailable, return a protocol error rather than silently discard notices or elevate their authority. #6 tests preservation of the typed notice and order with the fake model; concrete provider encoding tests belong to future adapters. This limitation can make Retain unavailable with an incompatible adapter. Never execute argument fragments; validate assembled calls after completed. Ordinary malformed JSON arguments are tool rejection results, distinct from malformed stream envelopes.

Usage fields are optional independently: nil means unknown, zero means a known zero. Validate nonnegative counts; do not fabricate TotalTokens from partial data or substitute zero. Increment ModelInvocations for each model attempt once (including failed attempts). On completed, add each reported value once and increment its ReportedInvocations. KnownSum is a known subtotal, not an exact total unless ReportedInvocations equals ModelInvocations. Fail on arithmetic overflow rather than wrap. Providers and stream implementations must honor context cancellation, return promptly when cancelled, and make Close idempotent and nonblocking with respect to remote work. Never spawn an unbounded goroutine merely to hide an adapter that ignores context.

## 5. Tool ports

```go
type ToolDefinition struct {
    Name, Description string
    InputSchema json.RawMessage
}
type ToolRegistry interface {
    Resolve(name string) (ToolDefinition, ToolExecutor, bool)
}
type ToolExecutor interface {
    Execute(ctx context.Context, call ToolCall) (string, error)
}
```

Registry is host-owned; resolve each allowed name at Start and capture matching immutable definitions and live executors. Reject invalid registry entries/configuration (including invalid schemas) before accepting the Run. A model-selected name outside the snapshot/allowlist is rejected; no implicit shell/network/file authority. #7 implements actual registry/schema checks; #4 defines contracts. Use a documented subset of JSON Schema Draft 2020-12, not full dialect support. #4 fixes the portable subset; #7 chooses and tests a mature reviewed validator per ADR. The root must be an object schema with type "object". If present, root $schema must equal https://json-schema.org/draft/2020-12/schema; absence means this subset.

| Supported keyword | Constraint |
| --- | --- |
| type | One of object, array, string, number, integer, boolean, null (single string). |
| properties | Map of names to supported object-form schemas, recursively. |
| required | Array of unique strings; standard required-property semantics. |
| additionalProperties | Boolean or supported object-form schema; absent means allowed. |
| items | A single supported object-form schema for array elements. |
| enum | Nonempty array of JSON values, evaluated using JSON Schema equality. |
| description | String annotation, not validation. |

The optional root $schema and the above keywords are the complete initial allowlist at schema positions; reject unknown or unsupported keywords (including all $ref, composition, conditional and format keywords), malformed schema values and boolean schemas except the additionalProperties boolean form. Property names and enum values are data, not schema keywords. Never fetch remote schemas. Validate the schema at registration/Start and validate one complete JSON object against it before Execute. Preserve Draft 2020-12 semantics for the supported keywords, including numeric integer semantics, nested validation and absent additionalProperties. Reject malformed JSON, trailing values and duplicate object keys in schemas/arguments; do not silently coerce data types or ignore unsupported rules. Provider adapters must not silently weaken the kernel's validator; provider wire-schema compatibility is adapter-specific.

Every attempted call consumes one step, even if rejected before invoking a tool. Validate complete JSON, schema and allowlist before Execute; only valid calls reach executors. The engine, not the executor, generates the correlated ToolResult. Ordinary tool errors and rejections are safe structured results for the model; cancellation/deadline or invariant failure is fatal to the Run. Always include committed, correlated tool error results in the next model request within the same Run if execution can continue, irrespective of FailureHistoryPolicy. The model may decide to correct arguments, use another allowed tool or explain the failure; this is a new budgeted call, not a kernel retry. The executor must obey the passed context; cancelling cannot undo effects already performed.

Error mapping is ordered: (1) if the Run context has ended, the engine applies the Run's deadline/cancellation outcome regardless of the executor error or apparent success; (2) a known kernel invariant failure or errors.Is(err, ErrToolInvariant) from a trusted registered executor maps to fatal internal_error (never a model-recoverable result); (3) if only the invocation context deadline expired while the Run is active, produce tool_error with a safe timeout reason; (4) otherwise any non-nil executor error maps to tool_error, even if it wraps context.Canceled or context.DeadlineExceeded while the relevant contexts remain active; (5) nil error with valid active contexts is success. An independently cancelled invocation while the Run is active is an ordinary tool_error. Ignore returned text on error, expose only a safe correlated failure, and do not trust a tool error string as a kernel status or as an instruction. ErrToolInvariant is reserved for trusted adapters reporting a genuine execution invariant violation, not expected domain errors. Registry/allowlist/schema rejections are tool_rejected and never invoke Execute; storage failures remain storage_error. No retries, parallel tool execution or implicit fallback in this version. Never automatically replay side effects.

## 6. Store, session isolation and failure atomicity

```go
type Store interface {
    BeginRun(ctx context.Context, initial RunSnapshot) (SessionSnapshot, RunSnapshot, error)
    CommitRun(ctx context.Context, change RunCommit) (RunSnapshot, error)
    LoadRun(ctx context.Context, runID string) (RunSnapshot, error)
    LoadSession(ctx context.Context, sessionID string) (SessionSnapshot, error)
    AbortRun(ctx context.Context, sessionID, runID string) error
}
type RunCommit struct {
    ExpectedRunRevision uint64
    Next RunSnapshot
}
```

BeginRun is one atomic operation: create Session if absent, verify AgentID binding, reject an occupied Session or duplicate RunID, record Created Run (including user message), reserve Session by RunID and return snapshots with assigned revisions. No partial mutations on error. A shared Store must coordinate all callers, including multiple Kernel instances. Different Sessions may execute concurrently. Session revision changes on reservation/release/history publication; Run revision changes on each commit. Start uses the returned Session history as its stable prefix. v0.0.1 offers no public history mutation operation.

CommitRun checks identity, active reservation and expected Run revision, copies the supplied complete next snapshot and increments Run revision; terminal commit also releases the reservation atomically. CommitRun covers intermediate as well as terminal transitions. In #9 the engine commits Created → Running before run.started or any external invocation; if cancelled before starting, it may commit Created → Cancelled directly. A failed Running commit is a storage failure and must not initiate external work. On Completed, append the entire validated transcript (input through final assistant response) to Session history in the same transaction, regardless of policy. For Failed/Cancelled, apply the frozen policy described below in that same transaction. History messages and notices, terminal Run state and reservation release are atomic. No partial commits on error. Entire snapshots are an initial simplicity trade-off, not a durable storage format or performance guarantee; #4 may propose a delta-based representation preserving identical atomicity.

### Failure history publication (D1)

| Policy | Failed / Cancelled terminal commit |
| --- | --- |
| FailureHistoryIsolate (default) | Publish no messages or failure notices from this Run. Previous Session history is unchanged. |
| FailureHistoryRetain | Append the longest valid committed transcript prefix and one typed RunFailureNotice, in order. |

Retain preserves the recorded user input and complete assistant messages, with each assistant tool-call batch included only if every call has exactly one complete correlated tool result (success or error). If a batch is incomplete, exclude the entire batch (assistant call message and its results) and any suffix from the published prefix; do not fabricate tool results or replay calls. Uncommitted streaming deltas never enter history. If the Run fails before a model response, retain the recorded user input and terminal notice. The notice identifies the Run, terminal status, sanitized error code/reason and the last retained message ID, and flags an omitted incomplete tool batch when applicable. RunFailureNotice.Failure is a deep copy of the already safe typed terminal RunError, not a second independently rewritten error. The engine must supply a safe terminal error for Failed/Cancelled (use internal_error for an unexplained internal failure or cancelled for cancellation, without invented details). The notice must not include raw adapter errors, credentials or privileged instructions. If an incomplete batch was omitted, the notice warns that omitted calls may already have had external effects and must not be assumed safe to repeat. No LLM-generated summaries, configurable filters or policy plugins in v0.0.1.

The engine determines the valid publication from its committed transcript and resolved policy; Store CommitRun enforces the atomic terminal publication contract, with the exact division of validation helpers agreed in #4/#5/#9. Never alter previous history entries, inject partial messages or treat the notice as an instruction. Later Runs receive already published notices through ModelRequest even if their own policy is Isolate; that policy controls their own future publication only.

Execution trace retention is independent of policy: the recorded transcript, completed tool results and steps remain inspectable via Run snapshot. Neither policy rolls back external effects. Storage failure can prevent publication under either policy, as described below. Known v0.0.1 limitation: in-memory Session history, notices and stored Run snapshots accumulate without automatic eviction or compression; hosts must bound usage/lifetime externally. No new retention service or memory policy is added. D1's configurable direction is accepted by the maintainer; the concrete contracts remain part of this proposal pending review.

Store errors are fatal, not ordinary tool results. If a terminal commit itself fails, the handle still resolves with Failed/storage_error and no authoritative final output; GetRun may show the last successfully stored nonterminal snapshot. Attempt AbortRun with a fresh bounded cleanup context (not the already cancelled run context). AbortRun is idempotent, owner-checked, releases only that Run's reservation, never publishes history, and does not delete recorded evidence. If cleanup fails, report it and leave the Session unavailable until host intervention rather than risk two writers. This is an explicit exception to the normal terminal-commit/terminal-event invariant and the previous unconditional release language; it must be reflected in spec on acceptance. Store implementations must provide definite all-or-nothing error semantics; uncertain distributed commits are out of scope.

## 7. Event contract, ordering and backpressure

```go
type Event struct {
    Version uint16 // Initial event schema version 1.
    RunID string
    Sequence uint64
    Type EventType
    Timestamp time.Time
    StepID, MessageID, ToolCallID string
    Delta string
    Message *Message
    Usage *Usage
    Failure *RunError
    Result *RunResult
}
```

Use a tagged payload contract: required fields depend on Type, unrelated payload fields are absent. Event IDs correlate with actual Run/Step/Message/Call identities; provisional message.delta and message.completed share the same preassigned MessageID. Sequence is strictly increasing from 1 per Run; no global ordering or durable delivery. Public events are copies. Raw tool argument fragments need not be exposed to consumers. Do not include credentials, provider headers or raw sensitive errors in events/logs; the host is responsible for handling potentially sensitive message/tool data.

Normal order:

```mermaid
sequenceDiagram
    participant H as Host
    participant K as Kernel
    participant M as Model
    participant T as Tool
    H->>K: Start
    K-->>H: run.started
    K-->>H: model.started
    K->>M: Stream
    M-->>K: text_delta
    K-->>H: message.delta (immediate)
    M-->>K: completed (tool_calls)
    K-->>H: model.completed
    K-->>H: message.completed
    K-->>H: tool.started
    K->>T: Execute
    T-->>K: result
    K-->>H: tool.completed
    Note over K,M: Repeat model round
    K-->>H: run.completed (after terminal commit)
```

run.started follows committed Running state; model.started/tool.started follow recorded step start; message.delta is provisional and precedes completion. model.completed then message.completed follow the successful commit of assembled assistant message and model step, including usage. Rejected tools produce tool.failed without tool.started; ordinary execution errors produce tool.failed after tool.started. Tool result event follows recorded result. A fatal model failure has no model.completed and is described by terminal failure; a failed or interrupted tool attempt may be represented by the terminal failure if no result can be committed. Normal terminal event follows atomic terminal commit; only the exceptional store-failure path in §6 emits run.failed with unpersisted state. Created cancellation may emit only a terminal event.

One preallocated bounded live queue per Run, available before execution starts. Events() returns the same single-consumer stream; no replay, broadcasting or SSE transport. Next(ctx) waits for the next event, returns io.EOF after normal terminal delivery, returns context error for a cancelled read (which does not cancel Run), and returns an error matching errors.Is(err, ErrEventOverflow) if detached for slowness. Close is idempotent and detaches only the consumer; explicit Close before normal exhaustion causes subsequent reads to match ErrEventStreamClosed, not io.EOF. Normal exhaustion remains io.EOF. Overflow is sticky even after Close and observable independently of queue capacity; discard pending buffered events and detach, never silently skip or block the Run. Normal terminal event must be readable if the consumer remains attached and capacity permits; overflow may prevent terminal delivery, but Wait remains independent and authoritative. #8 must define/test buffer capacity and closure synchronization; keep it finite and avoid races or goroutine leaks. No artificial delay or chunking of completed text.

## 8. Lifecycle, step accounting and errors

```go
// Consumer errors; not Run failures.
var (
    ErrEventOverflow     = errors.New("event stream overflow")
    ErrEventStreamClosed = errors.New("event stream closed")
)

// Trusted adapter signal for an execution invariant failure.
var ErrToolInvariant = errors.New("tool execution invariant violated")

type RunError struct {
    Code ErrorCode
    Message string
    RunID, StepID, ToolCallID string
}
```

Use machine-readable error codes for invalid_input, session_busy, not_found, model_error, protocol_error, tool_rejected, tool_error, limit_exceeded, storage_error, internal_error and cancelled. ErrEventOverflow and ErrEventStreamClosed are separate consumer errors, not Run failures. ErrToolInvariant is a trusted adapter sentinel, classified by the ordered mapping in §5. #4 declares these sentinels; implementations may wrap them but must preserve errors.Is. Error values exposed to Go callers may implement error; persist only safe typed data, not arbitrary error objects/stack traces. Never include secrets; preserve errors.Is/errors.As behavior as appropriate for public errors.

Engine serializes state transitions per Run; distinct Sessions may run concurrently. Step ordinal starts at 1 and counts each model invocation attempt and each tool attempt (including validation rejection), not deltas, phase transitions or storage calls. Check cancellation, run deadline and remaining budget before reserving the next step. Persist step start before external invocation; if persistence fails, do not invoke. A final successful model step is allowed at the last available step; if another step is required, fail with limit_exceeded. InvocationTimeout is bounded by remaining run time; model timeout fails the Run; tool-only timeout is an ordinary tool failure if the overall Run remains valid. Run deadline/cancellation takes precedence when observed before terminal decision. Define deterministic race tests rather than claiming wall-clock guarantees.

Cooperative cancellation reaches active model stream/tool executor; wait for it to return before releasing the Session. An adapter ignoring context may delay termination and retain the reservation. Do not pretend cancellation provides preemption, exactly-once execution or rollback. Never initiate further calls once a terminal outcome has been chosen. A terminal commit race is serialized by the engine; cancellation racing after a successful commit cannot change Completed to Cancelled. Use bounded cleanup context for terminal persistence/release even after the Run context expires.

## 9. Package and implementation boundary

Contracts must not import concrete adapters or engine implementation. Keep dependency graph acyclic; one public root package or focused packages are both acceptable if the maintainer approves. Do not create directories just to mirror diagrams. #4 delivers real Go types, interfaces, documentation and tests for contract invariants; no placeholder engine implementation, fake production provider or empty subsystems. #5–#8 implement against the agreed contracts; #9 integrates and implements public Start/GetRun; #10 verifies end to end.

| Owner | Deliverable |
| --- | --- |
| #4 | Concrete reviewed signatures, enums, typed payloads, ownership/copy rules, validation helpers only where intrinsic to contracts; update spec and tests. |
| #5 | Atomic memory Store, reservation, snapshots, revision and failure tests. |
| #6 | Normalized model stream and deterministic fake model, assembly/usage tests. |
| #7 | Registry, schema validation, serial execution semantics and fake tools. |
| #8 | Bounded event stream, overflow/close and execution-control primitives. |
| #9 | Engine lifecycle, public Start/GetRun, context assembly, integration and terminal semantics. |
| #10 | Offline public-API acceptance matrix, example and documentation. |

## 10. Acceptance and review

- [ ] Maintainer accepts D1–D6 or requests changes before implementation.
- [ ] #4 reconciles the accepted proposal with spec.md and Chinese translation; no competing normative documents. Record exact approved Go signatures in code/GoDoc.
- [ ] Contract tests cover IDs/correlation, serialization without live objects, enum/role invariants (including FinishReason and Step/message ownership), sentinel errors.Is behavior, optional usage (including zero), and mutation isolation where helper code exists.
- [ ] Downstream tests cover atomic session admission and terminal publication, default failed/cancelled history isolation, opt-in valid-prefix retention and notice encoding, policy inheritance/override/freeze and unknown-value rejection, same-Run error feedback under both policies, exclusion of interrupted tool batches, atomic failure publication and store-error cleanup, Created → Running commit before invocation, true incremental deltas before provider completion, multi-call ordering, malformed streams and length/content_filter without tool execution, usage on unsuccessful completion, schema subset acceptance/rejection and error-mapping precedence, overflow/explicit close/EOF distinction, deadline/cancel races and repeated Wait. Use deterministic barriers rather than timing-dependent sleeps where possible.
- [ ] Local gofmt, go vet, go test, go test -race and go build checks with actual Go versions/results; no GitHub Actions.
- [ ] No source layout is mandated by this proposal; no expansion of the v0.0.1 scope. This design PR does not close #4.

## Acceptance note

The maintainer accepted this proposal in PR #12 (merge commit af37159) and authorized the #4 implementation to record the concrete Go signatures. The implementation kept the proposal semantics and made the following refinements, each with its rationale:

- `RunError.Error()` was added: the proposal shapes omitted it, but a Go error value needs it to implement the error interface. It renders as `code: message`, or the code alone, and never panics on a nil receiver.
- `Validate` methods were added on `RunLimits`, `AgentDefinition`, `RunRequest`, `RunConfig`, `ToolDefinition`, `Step`, `Message`, and `ToolResult`. They encode the contract preconditions and role invariants stated in this proposal (for example, the assistant text-or-tool-calls rule and the tool-step parent-ID rule). They return `*RunError` with code `invalid_input`. The follow-up review of PR #13 added one local check: a nonempty `ToolResult.Failure.ToolCallID` must equal `ToolResult.CallID`; an empty nested ID remains allowed. Matching a CallID to an actual call in another message is cross-message validation owned by the engine in #9, not by `ToolResult.Validate`.
- `UsageSummary.Add` was added. It encodes the aggregation rules of §4: one call per model attempt (nil Usage for an attempt with no usable usage), each reported value counted once, overflow failing instead of wrapping, and invalid or overflowing values reported as `protocol_error` with all token tallies left unchanged. ModelInvocations still increments on every call, including calls that report invalid usage, so a discarded invalid report can never make the known subtotal look like an exact total. Counters are guarded against overflow.
- Copy helpers were added as unexported `clone` methods on snapshots, messages, steps, configuration, and tool definitions. They implement the copy/ownership rule of §2. They are unexported because copying is an internal kernel mechanism and public snapshots are read-only views; the store and engine in this package are the only callers. The Store GoDoc states the same copy contract for external implementers, since the helpers are not available to them.
- `Valid()` was added on the enum types, `IsTerminal()` on `RunStatus`, and `IsSuccessful()` on `FinishReason`. They encode the lifecycle and finish rules of §4 and §8 so that adapters and the engine can test them without repeating switch statements.
- No JSON tags were added to the domain types. The wire shape is the default Go JSON encoding; the serialization round-trip is tested, but a stable wire format is a later decision, not part of #4.
- No `Kernel` type or `Start`/`GetRun` was defined in #4. The engine is issue #9, per §9; #4 defines only the types and ports the engine will implement against.
- A terminal `RunSnapshot` carries the zero value for `Phase`. The proposal states that phase is meaningful only while Running but does not specify the terminal value; the zero value is the natural Go choice.
- `RunError` values are constructed with struct literals; no constructor was added, to keep the public surface minimal.
- The follow-up review checklist of issue #4 (eight second-order items from the PR #12 review) was resolved in the #4 contracts, GoDoc, and specification as follows: any host-registered executor may return `ErrToolInvariant` (registration is the trust boundary); the synthesized system message exists only in each `ModelRequest`; `ToolResult.Text` is empty on error results; an empty assistant response is a protocol error; strict duplicate-key JSON parsing and schema keyword allowlist enforcement belong to issue #7; unrecognized provider finish reasons are protocol errors; invalid Usage is a protocol error. Subsystem behavior tests for these items belong to the downstream issues named in the checklist, not to #4.
