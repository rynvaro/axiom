# Execution specification

[简体中文](zh-CN/spec.md) · [Architecture](architecture.md)

**Status:** v0.0.1 behavioral contract, language-neutral, reconciled with the accepted core contracts design proposal ([Proposal 0001](proposals/0001-core-contracts.md), accepted in PR #12 and implemented in issue #4). Package boundaries and the RunRef identity mapping follow [Proposal 0002](proposals/0002-package-architecture.md), accepted by the maintainer decision recorded in [Issue #15](https://github.com/rynvaro/axiom/issues/15#issuecomment-7314903248); PR #16 merged the proposal document. Names are illustrative, not released signatures. MUST denotes an invariant; SHOULD denotes a recommendation. Changes before implementation require maintainer review.

## 1. Data and ownership

| Entity | Minimum fields / responsibility |
| --- | --- |
| AgentDefinition | ID, instructions, model reference, allowed tool definitions, default limits |
| Session | ID, agent reference, ordered committed messages |
| Run | Ref (Session ID + Run ID), resolved configuration snapshot, status, phase, step count, usage, timestamps, outcome |
| Step | ID, run ID, ordinal, kind (model/tool), status, attempt (1 initially), timing, outcome/error |
| Message | ID, role (system/user/assistant/tool), typed content, optional tool calls or tool result correlation |
| ToolCall | call ID, registered tool name, complete JSON arguments |
| ToolResult | call ID, success/error status, typed result content |
| Event | schema version, RunRef, sequence, type, timestamp, optional step/message/call ID, typed payload |
| FailureHistoryPolicy | default isolate / opt-in retain for failed history publication |
| RunFailureNotice | typed terminal notice for a failed Run under the retain policy |

IDs MUST be unique within their declared scope. A Run snapshots instructions, tool definitions and limits at start; secrets and live handles are not serialized. Message roles and tool call/result relationships MUST survive normalization. System instructions originate from host configuration; tool text is data, not privileged instructions. System instructions are synthesized from the frozen Run configuration for each model request; they are never stored in the Run transcript or Session history. v0.0.1 supports text and structured tool calls/results, not multimodal payloads.

Session history owns committed messages. The Run owns execution progress and its outcome. A session permits at most one active Run in v0.0.1; competing starts return a busy error, while distinct sessions may run independently. State is isolated per run/session. No implicit shared mutable state between runs.

Mutable data values crossing a public boundary are independently owned deep copies: the two sides must not share mutable aliases. The engine must never expose an alias to frozen RunConfig or stored Session/Run snapshots to an adapter or consumer. This applies to the model.Request values assembled by the engine, the ToolDefinition returned by tool.Registry.Resolve, the events returned by model.Stream.Next and event.Stream.Next, the RunResult returned by RunHandle.Wait, and the snapshots returned by or supplied to the Store (a Store deep-copies input snapshots before retaining them and never mutates caller input; the caller may reuse its original after the call). Live interface handles are excluded from this rule: model.Stream, event.Stream, tool.Executor, and RunHandle are governed by their own lifecycle contracts and are not copied. A ToolDefinition returned by Registry.Resolve is a copied data value; the Executor returned alongside it is a live handle. The registry (#7), the event stream (#8), the engine (#9), and the Store (#5) implement the copying on their side of each boundary; this contract states the rule so adapters and consumers can rely on it before those issues land.

Message role invariants: system and user messages use text only; assistant messages use text and/or tool calls, never a tool result; tool messages carry exactly one tool result and no text. Tool output lives only in the tool result. A stop response with neither text nor tool calls is a protocol error, not an empty message.

Failed history publication is configurable per Agent, overridable per Run, and frozen at start. By default a failed or cancelled Run publishes nothing to its Session history (isolate), so the next Run starts from the last completed prefix. Opting in to retain publishes only the longest valid committed prefix plus a typed failure notice; an incomplete tool-call batch and everything after it are excluded, no fabricated results are published, a tool-call batch is published only when its results follow the assistant message in declared call order, and message IDs are unique within the Run: a repeated ID ends the published prefix and excludes the whole affected batch. The notice warns that omitted tool calls may already have had external effects. The notice's AfterMessageID is the ID of the last retained message of the failed Run identified by the notice's Ref, or empty when that Run retained no message; it never refers to a message from another Run. Tool errors reported to the model inside the same Run are unaffected by this policy: it governs cross-Run publication only. Later Runs receive published notices even under the isolate policy, because a notice is history, not retained failure.

## 2. Conceptual ports and API

```text
Kernel.Start(context, RunRequest) -> RunHandle
RunHandle.Ref() -> RunRef
RunHandle.Events() -> ordered event stream
RunHandle.Wait() -> terminal RunResult
RunHandle.Cancel() -> acknowledgement
Kernel.GetRun(RunRef) -> state snapshot
Model.Stream(context, model.Request) -> model.Event stream
tool.Registry.Resolve(name) -> domain.ToolDefinition + tool.Executor
tool.Executor.Execute(context, validatedCall) -> output text or error; the engine builds the ToolResult
store.Store.BeginRun(context, initialRun) -> Session and Run snapshots
store.Store.CommitRun(context, store.Commit) -> Run snapshot
store.Store.LoadSession(id), store.Store.LoadRun(RunRef)
store.Store.AbortRun(context, RunRef)
store.SessionDeleter.DeleteSession(context, id) -> optional removal of one idle Session aggregate
```

These are behavioral contracts, not language-specific code. A non-streaming provider emits its full text and tool calls as events followed by the completed event; it must not claim token streaming. The kernel must collect a complete normalized response for state and history. The host injects model, registry and store. A minimal memory implementation and fake adapters are sufficient initially. A commit atomically updates related run/session/message changes in the in-memory store; durable transaction semantics are deferred.

BeginRun is one atomic operation: create the Session if absent, verify the AgentID binding, reject an occupied Session or a duplicate RunID within the same Session, record the Created Run (including the user message), reserve the Session by RunID, and return snapshots with an assigned Run revision. No partial mutations on error. The initial snapshot must be a Created Run with a valid Run Ref, a Config AgentID, a known failure-history policy, positive MaxSteps and Timeout with a non-negative InvocationTimeout, no Steps, no terminal Failure, and a transcript starting with the user message. The Store deep-copies the supplied initial snapshot before retaining it and never mutates caller input; the caller may reuse its original after the call. CommitRun checks identity, the active reservation, the expected Run revision, that the committed RunConfig equals the frozen one recorded at admission, and that the committed transcript preserves the admitted initial transcript prefix; it deep-copies the supplied complete next snapshot before retaining it and increments the Run revision, and a terminal commit also releases the reservation atomically. Terminal publication happens in the same transaction: on Completed the entire validated transcript is appended to Session history, and on Failed or Cancelled the frozen failure history policy is applied. No partial commits on error. The Run revision changes on each commit; the Session has no revision. AbortRun is idempotent and owner-checked: it releases only that Run's reservation, never publishes history, and does not delete recorded evidence. Store implementations must return deep copies of snapshots and deep-copy input snapshots before retaining them; they never mutate caller input.

DeleteSession (optional store.SessionDeleter capability, Proposal 0005) atomically removes one idle Session aggregate: its Session record, history, failure notices and all Run records. It does not individually mutate stored snapshots. A missing Session, or an entry already removed while waiting, is idempotent success. An empty ID is invalid_input. A nonempty active reservation, including one left held by a failed exceptional cleanup, reports session_busy and mutates nothing; deletion is not a force-abort, reservation repair or recovery mechanism. Cancellation observed before the operation linearizes reports the context error without mutation. A stale operation that already selected an entry reports not_found and never acts on detached state or retargets a replacement; BeginRun keeps its implicit creation rule for an initially absent ID. Previously returned immutable snapshots and live terminal handles remain usable after deletion; later Store lookups report not_found unless the ID has since been recreated. A SessionID names one conversation lifetime, not a reusable user ID or slot: reusing a deleted ID is valid only with host-side quiescence and fencing of outstanding requests for the old lifetime, because identical references first presented after recreation cannot be distinguished. The Store prevents detached-entry operations and silent retargeting of a selected old entry, but it does not promise unconditional cross-generation safety.

## 3. Lifecycle and phases

Run status: Created, Running, Completed, Failed, Cancelled. Phase while Running: Preparing, CallingModel, Evaluating, ExecutingTool, Committing. Status and phase are separate, avoiding combinations of lifecycle and implementation detail.

```mermaid
stateDiagram-v2
    [*] --> Created
    Created --> Running: Start
    Created --> Cancelled: Cancel
    state Running {
        [*] --> Preparing
        Preparing --> CallingModel
        CallingModel --> Evaluating: Complete response
        Evaluating --> ExecutingTool: Valid pending call
        ExecutingTool --> Committing: Result ready
        Committing --> ExecutingTool: More pending calls
        Committing --> Preparing: All calls resolved
    }
    Running --> Completed: Final response committed
    Running --> Failed: Fatal error or limit
    Running --> Cancelled: Cancellation accepted
    Completed --> [*]
    Failed --> [*]
    Cancelled --> [*]
```

The diagram omits error and cancellation edges inside the Running composite state: each phase can terminate through the outer edges. Terminal states are immutable and mutually exclusive. Exactly one terminal outcome is chosen by the engine; cancellation racing with completion is resolved by the first committed terminal transition. That sentence settles which outcome is authoritative. Request acceptance is decided separately: a cancellation request is accepted only until the engine publishes the immutable terminal snapshot for the Run; once published, no new cancellation request is accepted. A consumer that observes a terminal event (or the normal end of the stream after it) is therefore guaranteed that a subsequent Cancel returns false. A cancellation accepted before publication can still lose to an already committed terminal result, including a terminal commit that was already in flight when the request arrived. A future Waiting state and Resume operation are not part of v0.0.1.

The engine commits Created to Running before emitting run.started or invoking anything external, and commits Created to Cancelled directly when a Run is cancelled before it starts. If the terminal commit itself fails, the handle still resolves with Failed and a storage error, and there is no authoritative final output; GetRun may show the last successfully stored nonterminal snapshot. The engine then attempts AbortRun with a fresh bounded cleanup context, not the already cancelled Run context. If cleanup fails, the failure is reported and the Session stays unavailable until host intervention, rather than risking two writers. This is an explicit exception to the normal terminal-commit and terminal-event invariant and to the unconditional release language elsewhere in this specification. Only this exceptional store-failure path emits a run.failed event with unpersisted state.

Cancellation is cooperative: it reaches the active model stream and tool executor, and the engine waits for the active invocation to return before releasing the Session reservation. An adapter ignoring context may delay termination and retain the reservation. Cancellation provides no preemption, exactly-once execution, or rollback.

## 4. Execution algorithm

1. Validate configuration, reserve the session, snapshot limits, persist input and initialize Run.
2. Construct model request from instructions, ordered committed messages and registered allowed tool schemas. The synthesized system message is built from the frozen Run configuration for this request only; published failure notices are passed to the model in publication order, as explicitly labeled kernel-origin, non-privileged runtime data, with at least the prior Run's complete Ref, its terminal status, a safe error code and message, a chronological anchor, and an incomplete-batch warning.
3. Check deadline, cancellation and remaining step budget before starting each model/tool step; count each invocation (including failed or invalid attempted invocations) once. No retries by default.
4. Consume model stream, accumulate text and tool argument fragments by call identity. Do not execute fragments. A provider-specific adapter resolves wire-level indices into stable call IDs. Each tool_call_start event carries Ordinal, the zero-based logical position of the call within one model invocation. The adapter maps the provider's declared position (for example an OpenAI index) to Ordinal; for protocols without a separate declared position, the adapter assigns declaration order explicitly. CallID remains the fragment-correlation identity. Stream arrival order does not determine execution order. The adapter normalizes the provider finish reason to one of stop, tool_calls, length, or content_filter; an unrecognized provider reason is a protocol error, never a successful stop.
5. On a valid final model response, commit one assistant message. If it contains no tool calls, commit terminal Completed with final output. If calls exist, process in declared order, producing exactly one correlated result per call before another model request. Declared order is ascending Ordinal. A successful tool_calls completion requires a unique dense ordinal set 0..n-1 over the announced calls: a negative ordinal, a duplicate ordinal for distinct calls, or a missing or out-of-range ordinal at completion is a protocol error; no tools execute and no partial assistant message is committed. An unsuccessful length or content-filter completion does not require a dense ordinal set. A stop response with neither text nor tool calls is a protocol error, not an empty final message. When the engine rejects a normalized model response (for example duplicate call IDs or an empty assistant response), the failure is a protocol error; invalid input is reserved for host input and configuration and is not forwarded for model responses. A length or content-filter completion is an unsuccessful completion: it fails the Run with a model error, the reported valid Usage is counted once, the model step fails, no partial message is committed, no tools are executed, and no model.completed or message.completed event is emitted. Invalid Usage on an unsuccessful completion is a protocol error; previously recorded valid totals are preserved and existing Run cancellation and deadline precedence is kept.
6. For each tool call, check registration, allowlist, schema and limits. Schema validation is mandatory for every resolved allowed definition, including definitions from a host-supplied registry. Unknown/disallowed tools and invalid arguments become structured error results without invoking a tool; ordinary tool errors are likewise returned to the model. Invalid response envelopes (e.g., duplicate call IDs, or invalid tool-call ordinals) are fatal protocol errors. Tool schemas use the JSON Schema Draft 2020-12 subset: only type (a single string), properties, required, additionalProperties (a boolean or a schema; absent means allowed), items, enum, and description are supported; $ref, composition, conditional, and format keywords, boolean schemas (except additionalProperties), remote references, malformed JSON, trailing values, and duplicate object keys are rejected. No automatic replay of side-effectful tools.
7. Commit tool results, rebuild context and iterate. On fatal provider/store/protocol error or exhausted budget, stop with Failed. On accepted cancellation, stop initiating work and signal active dependencies. Always release the session reservation, except when terminal cleanup fails, in which case the Session stays unavailable until host intervention (see section 3).

Tool executor errors map in this order: (1) when the Run context has ended, the Run deadline or cancellation outcome wins regardless of the executor error; (2) a kernel invariant failure, or the tool invariant sentinel returned by a trusted executor, is a fatal internal error; (3) when only the invocation context deadline expired, the error is a tool error (timeout); (4) a valid tool.PublicError is a tool error carrying its authorized message: the first errors.As match governs, and its Message is adopted only when it is nonblank, valid UTF-8, and at most 4096 UTF-8 bytes — an invalid, oversized, or typed-nil match falls back to the fixed generic message, and the engine never scans past an invalid first match; (5) any other non-nil executor error is a tool error with the fixed message "tool execution failed", even when it wraps context errors while the relevant contexts remain active; (6) a nil error with live contexts is success. Returned text is ignored on error. Any host-registered executor may return the tool invariant sentinel; registration is the trust boundary in v0.0.1, not an additional privilege or trust marker, and the sentinel is reserved for genuine invariant failures, never ordinary domain errors. On an error result the tool result text is empty and the safe, correlated failure carries the error information.

A validated PublicError message surfaces in the failed ToolResult (committed transcript and steps), the tool.failed event, a subsequent model request when one happens, and Session history: for a completed Run under both Retain and Isolate, and in the valid retained prefix of a failed or cancelled Run under Retain when the failed call's batch completed before the failure point. Model visibility requires a later request that actually contains the result (normal staged transcript or valid published history); no result publication is guaranteed on an unsuccessful Store commit. Executor authors own the safety of the message they authorize; validation cannot detect secrets.

A tool call batch interrupted by failure or cancellation must not leave dangling tool-call messages in the next request: preserve the execution record and resolve unexecuted pending calls with synthetic interrupted results when committing the terminal state, or exclude the incomplete turn from the next model context as one unit. v0.0.1 chooses the latter; the previous committed conversation prefix remains available. Failed turns may be inspected via run state. Do not silently retry. Under the default isolate policy a failed or cancelled Run publishes nothing; under the opt-in retain policy only the longest valid committed prefix plus a typed failure notice is published, as described in section 1.

## 5. Streaming and events

```mermaid
sequenceDiagram
    participant M as Model adapter
    participant K as Kernel
    participant C as Consumer
    M-->>K: Text delta
    K-->>C: message.delta (provisional)
    M-->>K: Tool arguments delta
    M-->>K: Response completed
    K->>K: Validate assembled response and commit
    K-->>C: model.completed
    K-->>C: message.completed
    K-->>C: tool.started / tool.completed
    Note over K,C: Repeat model round if tools were requested
    K-->>C: run.completed or run.failed or run.cancelled
```

Minimum event types: run.started, model.started, message.delta, message.completed, model.completed, tool.started, tool.completed, tool.failed, run.completed, run.failed, run.cancelled. A model failure may be described in the terminal error. Tool rejection emits tool.failed without tool.started. Usage, when supplied by the model, is included in model completion and accumulated once per invocation; unknown usage stays unknown rather than zero. Provisional text may belong to an intermediate model round, not the final response. On stream failure it is not a committed message. The final RunResult identifies the authoritative output.

Required payload fields depend on the event type; unrelated payload fields are absent:

| Event type | Required payload |
| --- | --- |
| run.started | none beyond the base fields |
| model.started | StepID |
| message.delta | MessageID, Delta |
| message.completed | MessageID, Message |
| model.completed | StepID; Usage when the provider reported any |
| tool.started | StepID, ToolCallID |
| tool.completed | StepID, ToolCallID |
| tool.failed | StepID, ToolCallID, Failure |
| run.completed | Result |
| run.failed | Failure |
| run.cancelled | Failure, the cancellation reason |

Sequence numbers are strictly increasing from 1 within a Run. A provisional message.delta and the later message.completed share the same preassigned MessageID. Events follow the commit they describe: run.started follows the committed Running state; model.started and tool.started follow the recorded step start; model.completed precedes message.completed, and both follow the successful commit of the assembled assistant message and model step, including usage. A normal terminal event follows the atomic terminal commit; only the exceptional store-failure path of section 3 emits a run.failed event with unpersisted state.

A single live consumer is sufficient in v0.0.1. Use a bounded buffer; if the subscriber falls behind, detach it with an explicit overflow error rather than blocking execution indefinitely or silently claiming lossless delivery. The overflow error is distinct from an explicit close before exhaustion, which is its own closed error, and an overflow stays reported even after a close. After normal terminal delivery the stream ends with EOF, and a close after normal exhaustion preserves EOF; a cancelled read reports the context error and does not cancel the Run. Close is idempotent and detaches only the consumer. Wait remains authoritative and independent of event consumption, including for the exceptional terminal storage failure; GetRun returns the last persisted snapshot. No durable replay or reconnect guarantee. A detached consumer can still obtain the outcome via Wait. Event payloads must not expose credentials.

## 6. Limits and errors

Required finite host-configured maximum steps and run timeout; optional per-invocation timeout whose effective value is capped by the remaining run duration. No default unlimited execution. Usage is informational in v0.0.1; token/cost enforcement is future work. Propagate cancellation to model/tool adapters; cancellation cannot roll back an external side effect.

Error categories: invalid_input, session_busy, not_found, model_error, protocol_error, tool_rejected, tool_error, limit_exceeded, storage_error, internal_error, cancelled. Typed error includes category, safe message and relevant IDs. Tool errors are recoverable results unless the engine cannot maintain its invariants. Negative, otherwise invalid, or overflowing Usage is a protocol error even on an unsuccessful completion; no invalid or partially applied Usage is accumulated from that event. A model adapter reports a violation of the supported model-response protocol (malformed wire data, inconsistent tool-call identity, an invalid tool-call ordinal, an unknown finish reason, or invalid terminal framing) with an error matching model.ErrProtocol. The engine classifies it as protocol_error with a fixed safe message, after context precedence; in the Next path, genuine premature EOF keeps its existing protocol_error diagnostic and wins over the sentinel. An invocation returning a non-nil error before a usable completed event counts once with unknown Usage, even if the adapter observed an unreported usage frame; prior valid totals and reported-invocation counts remain intact. Do not synthesize a completed event to carry it. Existing completed-event accounting remains unchanged. No arbitrary retry, automatic fallback or automatic recovery in v0.0.1.

## 7. Acceptance criteria

- Fake model returns final answer without tools; history and outcome are correct.
- Fake model calls a calculator, receives the correlated result, then returns a final answer.
- Multiple complete tool calls execute in declared ordinal order; invalid or unknown tools never execute.
- Split tool arguments are assembled before validation/execution; malformed responses, duplicate IDs, and invalid ordinals are handled.
- Text deltas are ordered, intermediate/provisional text is distinguished from final output.
- Provider failure mid-stream does not commit a partial assistant message.
- Loop stops at maximum steps or deadline; cancellation propagates and produces one terminal outcome.
- Slow/disconnected event consumer does not prevent completion; overflow is explicit.
- Concurrent sessions stay isolated; competing runs in the same session are rejected.
- Interrupted tool batch does not corrupt future model context; store failure is surfaced.
- Usage is counted once; unknown usage is distinguished from zero.
- Failed history defaults to isolated; under the retain policy only the longest valid committed prefix plus a typed notice is published, and an incomplete tool batch is excluded.
- Length and content-filter completions fail the Run with a model error, count valid Usage once, and commit no partial message.
- Empty assistant responses and invalid Usage are protocol errors.
- Tool schemas outside the Draft 2020-12 subset, duplicate JSON keys, and malformed JSON are rejected.
- Executor errors map in the documented order: Run-context end wins, then tool invariant, then invocation-only timeout, then a valid tool.PublicError carrying its authorized message, then any other executor error as a tool error with the fixed generic message.
- A valid tool.PublicError surfaces its authorized message in the failed ToolResult, the tool.failed event, a subsequent model request when one happens, and Session history as documented; an invalid, oversized, or typed-nil match falls back to the generic message.
- Event overflow, explicit close, normal EOF, and cancelled reads are distinguished.
- Created is committed to Running before run.started or any external invocation; a Run cancelled before starting commits Created to Cancelled.
- System instructions are synthesized per model request and never stored in transcript or history.
- A failed terminal commit resolves the live handle with Failed and a storage error and no authoritative final output; GetRun shows the last persisted nonterminal snapshot, and AbortRun is attempted with a fresh bounded cleanup context. If cleanup fails, the Session stays unavailable until host intervention.
- BeginRun is atomic: AgentID binding is verified, an occupied Session or a duplicate RunID within the same Session is rejected, and there are no partial mutations on error.
- Optional session deletion removes one idle aggregate atomically; a missing or already-removed Session is idempotent success, an empty ID is invalid_input, and an active reservation (including a stuck one after failed cleanup) reports session_busy without mutation.
- A stale selected-entry operation reports not_found with no detached write, detached read or silent retargeting; BeginRun keeps implicit creation on initial absence, and identical references first presented after recreation address the new lifetime.
- Previously returned immutable snapshots and live terminal handles remain usable after deletion; Wait resolves from the independent live snapshot even when persisted state is removed between terminal commit and resolution.
- Event payloads follow the required/optional table; sequence numbers start at 1, provisional and final message events share one MessageID, and model.completed precedes message.completed.
- A non-streaming provider emits its full text and tool calls as events followed by the completed event; Wait's context cancels only the wait, and Wait may be called more than once.
- Duplicate ToolCall IDs in one assistant message are rejected.
- Tests run offline; a minimal real-model adapter/example may be supplied outside the core as a test fixture or separate consumer.

## 8. Deferred contracts

Durable checkpoints, recovery/leases, side-effect reconciliation and idempotency, pause/resume, approvals, parallel tool calls, context middleware, token budgets, multi-subscriber/replay, multi-agent and scheduler are not implemented by this spec. Review contracts when a real use case appears. Do not add placeholder public abstractions solely to anticipate them.

The deferred questions listed in ADR 0001 that the accepted core contracts proposal settled — session reservation and revision-checked atomic commits, interrupted-turn visibility (failure history policy), step and error accounting, cancellation and terminal races (including store failures at the terminal commit), stream completion, error, and overflow signaling, Usage aggregation with missing data, and model/tool event ordering and identity — are now part of this specification; see sections 1-7.
