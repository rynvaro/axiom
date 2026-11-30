# Architecture

[简体中文](zh-CN/architecture.md) · [Home](../README.md)

**Status:** proposed design baseline; no implementation claims.

## 1. Purpose and boundary

Axiom is a standalone execution library, not a framework skeleton or an application. Its minimum unit of work is a bounded Run. It provides a working execution mechanism with injected dependencies, even when no network, database or UI exists. The repository has its own releases; applications pin versions and upgrade deliberately. Go versus Rust remains an open decision. A non-native consumer may use an external service or binding; neither is part of the kernel.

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

```mermaid
flowchart TD
    CLI["CLI / server / agent application"] --> K
    CLI --> A["Concrete adapters"]
    A --> K
    subgraph K["Axiom (independent library)"]
      API["Public API"] --> E["Execution engine"]
      E --> D["Domain model / state transitions"]
      E --> C["Context assembly"]
      E --> L["Execution control"]
      E --> EV["Event stream"]
      E --> PORTS["Model / Tool / Store contracts"]
    end
    OBS["External observers"] --> K
```

Arrows are **source dependency** directions between external components and the kernel. Inside the kernel they show logical relationships. Concrete adapters implement kernel-owned contracts. The outer composition root injects dependencies; the kernel must not import adapter packages. Keep internals private unless a real consumer needs a public contract. Do not require dynamic plugin loading or a dependency injection framework.

## 3. Domain model

```mermaid
erDiagram
    AGENT_DEFINITION ||--o{ SESSION : configured_for
    SESSION ||--o{ RUN : contains
    RUN ||--o{ STEP : executes
    RUN ||--o{ EVENT : emits
    SESSION ||--o{ MESSAGE : records
```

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

The engine owns the loop and validates transitions. A for-loop may drive it; the state machine is the source of truth. v0.1 uses serial tool execution and in-process state. Durable checkpointing is future work, not an implied property of a state machine.

## 5. Four extension boundaries

| Boundary | Role | Initial decision |
| --- | --- | --- |
| Public API | Start, observe and cancel runs | Required |
| Interface / port | Supply model, tools, storage | Required |
| Event | Observe execution without changing decisions | Required |
| Hook / policy | Inspect or influence an execution boundary | Future unless a concrete v0.1 need exists |

Events are transport-independent. A server can translate them into SSE; a CLI can render them; an observer can aggregate usage. Event consumers cannot mutate the execution through the event channel. Define explicit control APIs when mutation is needed.

```mermaid
flowchart LR
    M["Model stream"] --> E["Kernel engine"]
    E --> V["Normalized events"]
    V --> UI["CLI / SSE adapter"]
    V --> O["Metrics / traces"]
    E --> S["State store"]
```

## 6. Reliability and trust boundaries

The model and tool results are untrusted data. Only host-registered tools can execute; arguments are validated; no implicit shell, network or filesystem authority. Secrets remain in adapters; avoid exposing them in messages/events. A Run has a finite step budget and deadline, and supports cooperative cancellation. A provider or tool that cannot cancel may have external effects after cancellation; do not promise exactly-once execution. State transitions and final outcome must not depend on an event subscriber remaining connected.

Durability, cross-process leasing, idempotency, recovery after uncertain side effects, approval and multi-run scheduling need additional explicit contracts. Do not fake them with in-memory flags.

## 7. Evolution

Start with a small tested library, deterministic fakes and one useful end-to-end run. Add adapters and products as independent consumers. When integration exposes a missing mechanism, write a design change, add tests, update the kernel and publish a new version. Keep business-specific policy outside. Prefer a simple library and ordinary interfaces over speculative abstractions.
