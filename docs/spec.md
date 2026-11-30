# Execution specification

[简体中文](zh-CN/spec.md) · [Architecture](architecture.md)

**Status:** proposed v0.0.1 behavioral contract, language-neutral. Names are illustrative, not released signatures. MUST denotes a proposed invariant; SHOULD denotes a recommendation. Changes before implementation require maintainer review.

## 1. Data and ownership

| Entity | Minimum fields / responsibility |
| --- | --- |
| AgentDefinition | ID, instructions, model reference, allowed tool definitions, default limits |
| Session | ID, agent reference, ordered committed messages, revision |
| Run | ID, session ID, resolved configuration snapshot, status, phase, step count, usage, timestamps, outcome |
| Step | ID, run ID, ordinal, kind (model/tool), status, attempt (1 initially), timing, outcome/error |
| Message | ID, role (system/user/assistant/tool), typed content, optional tool calls or tool result correlation |
| ToolCall | call ID, registered tool name, complete JSON arguments |
| ToolResult | call ID, success/error status, typed result content |
| Event | schema version, run ID, sequence, type, timestamp, optional step/message/call ID, typed payload |

IDs MUST be unique within their declared scope. A Run snapshots instructions, tool definitions and limits at start; secrets and live handles are not serialized. Message roles and tool call/result relationships MUST survive normalization. System instructions originate from host configuration; tool text is data, not privileged instructions. v0.0.1 supports text and structured tool calls/results, not multimodal payloads.

Session history owns committed messages. The Run owns execution progress and its outcome. A session permits at most one active Run in v0.0.1; competing starts return a busy error, while distinct sessions may run independently. State is isolated per run/session. No implicit shared mutable state between runs.

## 2. Conceptual ports and API

```text
Kernel.Start(sessionID, agentDefinition, userInput, limits) -> RunHandle
RunHandle.Events() -> ordered event stream
RunHandle.Wait() -> terminal RunResult
RunHandle.Cancel() -> acknowledgement
Kernel.GetRun(runID) -> state snapshot
Model.Stream(context, ModelRequest) -> ModelEvent stream
ToolRegistry.Resolve(name) -> ToolDefinition + ToolExecutor
ToolExecutor.Execute(context, validatedCall) -> ToolResult
Store.LoadSession(id), Store.LoadRun(id)
Store.Commit(expectedRevision, stateAndMessageChanges)
```

These are behavioral contracts, not language-specific code. A non-streaming provider can adapt a complete response into one final event, but must not claim token streaming. The kernel must collect a complete normalized response for state and history. The host injects model, registry and store. A minimal memory implementation and fake adapters are sufficient initially. A commit atomically updates related run/session/message changes in the in-memory store; durable transaction semantics are deferred.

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

The diagram omits error and cancellation edges inside the Running composite state: each phase can terminate through the outer edges. Terminal states are immutable and mutually exclusive. Exactly one terminal outcome is chosen by the engine; cancellation racing with completion is resolved by the first committed terminal transition. A future Waiting state and Resume operation are not part of v0.0.1.

## 4. Execution algorithm

1. Validate configuration, reserve the session, snapshot limits, persist input and initialize Run.
2. Construct model request from instructions, ordered committed messages and registered allowed tool schemas.
3. Check deadline, cancellation and remaining step budget before starting each model/tool step; count each invocation (including failed or invalid attempted invocations) once. No retries by default.
4. Consume model stream, accumulate text and tool argument fragments by call identity. Do not execute fragments. A provider-specific adapter resolves wire-level indices into stable call IDs.
5. On a valid final model response, commit one assistant message. If it contains no tool calls, commit terminal Completed with final output. If calls exist, process in declared order, producing exactly one correlated result per call before another model request.
6. For each tool call, check registration, allowlist, schema and limits. Unknown/disallowed tools and invalid arguments become structured error results without invoking a tool; ordinary tool errors are likewise returned to the model. Invalid response envelopes (e.g., duplicate call IDs) are fatal protocol errors. No automatic replay of side-effectful tools.
7. Commit tool results, rebuild context and iterate. On fatal provider/store/protocol error or exhausted budget, stop with Failed. On accepted cancellation, stop initiating work and signal active dependencies. Always release the session reservation.

A tool call batch interrupted by failure or cancellation must not leave dangling tool-call messages in the next request: preserve the execution record and resolve unexecuted pending calls with synthetic interrupted results when committing the terminal state, or exclude the incomplete turn from the next model context as one unit. v0.0.1 chooses the latter; the previous committed conversation prefix remains available. Failed turns may be inspected via run state. Do not silently retry.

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
    K-->>C: message.completed
    K-->>C: tool.started / tool.completed
    Note over K,C: Repeat model round if tools were requested
    K-->>C: run.completed or run.failed or run.cancelled
```

Minimum event types: run.started, model.started, message.delta, message.completed, model.completed, tool.started, tool.completed, tool.failed, run.completed, run.failed, run.cancelled. A model failure may be described in the terminal error. Tool rejection emits tool.failed without tool.started. Usage, when supplied by the model, is included in model completion and accumulated once per invocation; unknown usage stays unknown rather than zero. Provisional text may belong to an intermediate model round, not the final response. On stream failure it is not a committed message. The final RunResult identifies the authoritative output.

Sequence numbers increase within a run. A single live consumer is sufficient in v0.0.1. Use a bounded buffer; if the subscriber falls behind, detach it with an explicit overflow/stream error rather than blocking execution indefinitely or silently claiming lossless delivery. Wait/GetRun remain authoritative and independent of event consumption. No durable replay or reconnect guarantee. Terminal event is emitted after committing terminal state; a detached consumer can still obtain the outcome via Wait. Event payloads must not expose credentials.

## 6. Limits and errors

Required finite host-configured maximum steps and run timeout; optional per-invocation timeout bounded by the run deadline. No default unlimited execution. Usage is informational in v0.0.1; token/cost enforcement is future work. Propagate cancellation to model/tool adapters; cancellation cannot roll back an external side effect.

Error categories: invalid input, session busy, model/provider/protocol, tool rejection/execution, limit exceeded, storage/internal, cancelled. Typed error includes category, safe message and relevant IDs. Tool errors are recoverable results unless the engine cannot maintain its invariants. No arbitrary retry, automatic fallback or automatic recovery in v0.0.1.

## 7. Acceptance criteria

- Fake model returns final answer without tools; history and outcome are correct.
- Fake model calls a calculator, receives the correlated result, then returns a final answer.
- Multiple complete tool calls execute in declared order; invalid or unknown tools never execute.
- Split tool arguments are assembled before validation/execution; malformed and duplicate IDs are handled.
- Text deltas are ordered, intermediate/provisional text is distinguished from final output.
- Provider failure mid-stream does not commit a partial assistant message.
- Loop stops at maximum steps or deadline; cancellation propagates and produces one terminal outcome.
- Slow/disconnected event consumer does not prevent completion; overflow is explicit.
- Concurrent sessions stay isolated; competing runs in the same session are rejected.
- Interrupted tool batch does not corrupt future model context; store failure is surfaced.
- Usage is counted once; unknown usage is distinguished from zero.
- Tests run offline; a minimal real-model adapter/example may be supplied outside the core as a test fixture or separate consumer.

## 8. Deferred contracts

Durable checkpoints, recovery/leases, side-effect reconciliation and idempotency, pause/resume, approvals, parallel tool calls, context middleware, token budgets, multi-subscriber/replay, multi-agent and scheduler are not implemented by this spec. Review contracts when a real use case appears. Do not add placeholder public abstractions solely to anticipate them.
