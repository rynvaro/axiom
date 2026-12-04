# Architecture

[简体中文](zh-CN/architecture.md) · [Home](../README.md)

**Status:** accepted architecture baseline, with implemented package boundaries reconciled in A0 (issue #26 / PR #27). Future mechanisms are identified explicitly; this is not a release or production-readiness claim.

## 1. Purpose and boundary

Axiom is a standalone execution library, not a framework skeleton or an application. Its minimum unit of work is a bounded Run. It provides a working execution mechanism with injected dependencies, even when no network, database or UI exists. The repository has its own releases; applications pin versions and upgrade deliberately. Go is the accepted implementation language; see [engineering decision](decisions/0001-go.md). A non-native consumer may use an external service or binding; neither is part of the kernel.

Axiom borrows the mechanism/policy separation from OS kernels, not Linux's privilege model or dynamic module loader.

| Inside the kernel | External implementation or policy |
| --- | --- |
| Execution engine, legal transitions, terminal outcome | Business prompts and workflows |
| Model/tool contracts and coordination | Provider SDKs, MCP, HTTP/local adapters |
| Base context assembly, message semantics | RAG, memory, summarization, compression |
| Run state, session isolation, state contract | SQLite, Redis, durable recovery orchestration |
| Cancellation, limits, usage accounting | Cost analytics, routing and retry policy |
| Ordered event production | SSE, WebSocket, UI, logging, metrics |
| Future suspension/resumption primitive | Approval rules, approval interface |
| Single-run execution | DAG, scheduler, multi-agent coordination |

The right column is not a promise to implement those features in Axiom. A generic mechanism should enter the kernel only when demonstrated needs cannot be met outside it.

## 2. Layers and dependency direction

![Source dependency direction](assets/diagrams/dependency-direction.svg)

Arrows indicate external source dependencies; boxes inside the kernel show logical components. Concrete adapters implement kernel-owned contracts. The outer composition root injects dependencies; the kernel must not import adapter packages. Keep internals private unless a real consumer needs a public contract. Do not require dynamic plugin loading or a dependency injection framework.

The shared execution vocabulary remains in `domain` (standard library only); `store`, `model`, `tool`, and `event` own the focused port contracts. The root `axiom` package owns the public `Kernel`, `NewKernel`, `Start`, `GetRun` and canonical `RunHandle` interface, dependency composition and host-facing error mapping. A0 ([issue #26](https://github.com/rynvaro/axiom/issues/26), [PR #27](https://github.com/rynvaro/axiom/pull/27)) places cohesive Run admission/startup, execution state, the model/tool loop, events, terminal handling and the concrete handle in `internal/execution`. The concrete handle satisfies the root interface structurally; the engine never imports root or concrete adapters. Root and engine may import the public domain and ports. Root, execution and `tool` share `internal/nilcheck`, a standard-library-only leaf; each caller retains its validation and error policy. Hosts, adapters and examples use only the relevant public packages. This implementation organization preserves [proposal 0002](proposals/0002-package-architecture.md) and the logical architecture shown above.

The in-memory Store adapter lives in `store/memory`: one entry per Session, each with its own lock, holding its Runs and Session snapshot; the terminal publication rules are the pure function `store.TerminalHistory`, shared by any future adapter. The optional `store.SessionDeleter` capability (Proposal 0005) lets hosts remove idle Session aggregates while preserving the required Store port, reservation checks and independent-session concurrency. Host lifecycle admission and retention policy remain outside the Kernel. `tool.PublicError` (Proposal 0004) uses the existing Executor error and ToolResult path; it does not introduce a new execution boundary.

## 3. Domain model

![Domain model](assets/diagrams/domain-model.svg)

An Agent definition describes instructions and available capabilities, not a live execution. A Session is the conversation boundary; a Run is one bounded invocation; a Step is a recorded model invocation or individual tool invocation. Messages are durable-shaped semantic records, not provider wire objects. See [specification](spec.md) for ownership and mutation rules.

## 4. Execution flow

```mermaid
sequenceDiagram
    participant App
    participant Kernel
    participant Model
    participant Tool
    participant Store
    App->>Kernel: Start(agent, session, input, limits)
    Kernel->>Store: Record input / initial state
    loop Until terminal or budget exhausted
        Kernel->>Model: Normalized request
        Model-->>Kernel: Stream deltas / terminal response
        Kernel-->>App: Ordered events
        Kernel->>Store: Commit assistant message
        opt Complete validated tool call
            Kernel->>Tool: Execute call
            Tool-->>Kernel: Result
            Kernel->>Store: Record result
            Kernel-->>App: Tool event
        end
    end
    Kernel->>Store: Record terminal outcome
    Kernel-->>App: Terminal event / result
```

The engine owns the loop and validates transitions. A for-loop may drive it; the state machine is the source of truth. v0.0.1 uses serial tool execution and in-process state. Durable checkpointing is future work, not an implied property of a state machine.

## 5. Four extension boundaries

| Boundary | Role | Initial decision |
| --- | --- | --- |
| Public API | Start, observe and cancel runs | Required |
| Interface / port | Supply model, tools, storage | Required |
| Event | Observe execution without changing decisions | Required |
| Hook / policy | Inspect or influence an execution boundary | Future unless a concrete v0.0.1 need exists |

Events are transport-independent. A server can translate them into SSE; a CLI can render them; an observer can aggregate usage. Event consumers cannot mutate the execution through the event channel. Define explicit control APIs when mutation is needed.

![Event stream](assets/diagrams/event-stream.svg)

### External composition boundary

The kernel is unaware of coordination between agents. Consumers can compose independent Runs in separate Sessions using the existing Start / Wait / GetRun / Cancel contracts and per-run ordered events. The consumer transforms a completed Run's result into the next Run's input. Current contracts provide text input, final results and correlation identifiers, without requiring message routing, shared artifact storage, task dependencies or global budgets in the kernel. A Session still permits only one active Run; the host and adapters must ensure concurrency safety of shared adapters and external resources. If a concrete use case needs structured input/output, artifact references, suspension/resumption or cross-run correlation, evaluate existing interfaces first and add only the necessary generic mechanisms. These are not new v0.0.1 commitments.

## 6. Reliability and trust boundaries

The model and tool results are untrusted data. Only host-registered tools can execute; arguments are validated; no implicit shell, network or filesystem authority. Secrets remain in adapters; avoid exposing them in messages/events. A Run has a finite step budget and deadline, and supports cooperative cancellation. A provider or tool that cannot cancel may have external effects after cancellation; do not promise exactly-once execution. State transitions and final outcome must not depend on an event subscriber remaining connected.

Durability, cross-process leasing, idempotency, recovery after uncertain side effects, approval and multi-run scheduling need additional explicit contracts. Do not fake them with in-memory flags.

## 7. Evolution

Start with a small tested library, deterministic fakes and one useful end-to-end run. Add adapters and products as independent consumers. When integration exposes a missing mechanism, write a design change, add tests, update the kernel and publish a new version. Keep business-specific policy outside. Prefer a simple library and ordinary interfaces over speculative abstractions.
