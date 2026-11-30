<div align="center">
  <img src="docs/assets/logo.svg" alt="Axiom logo" width="110" />

  <h1>Axiom</h1>

  <p><strong>A minimal, extensible execution kernel for AI agents.</strong></p>
  <p>Minimal by design. Extensible by nature.</p>
  <p>English | <a href="README.zh-CN.md">简体中文</a></p>
</div>

> **Status:** Design stage. No implementation, installable library, or stable API yet.

## What is Axiom?

Axiom is an independently versioned, embeddable agent execution kernel. It owns the mechanics of a single agent run: model interaction, tool coordination, state transitions, context assembly, execution limits and events.

Inspired by the separation of mechanism and policy in operating-system kernels, Axiom is not a complete agent application, a UI, a hosted service or a full orchestration framework. Applications and optional extensions are built on top of the kernel and evolve independently.

## Design principles

- **Minimal but complete:** a small kernel capable of completing a bounded model/tool execution loop.
- **Mechanism over policy:** expose generic execution mechanisms; keep business rules outside.
- **Dependency inversion:** depend on contracts, not concrete model, protocol or storage implementations.
- **Composable and embeddable:** applications assemble the capabilities they need.
- **Independent evolution:** publish the kernel separately; improve it in response to real integration needs.
- **Testability:** deterministic fake models and tools must exercise the engine without network access.

## Architecture

```mermaid
flowchart TD
    A["Applications / CLI / API server"] --> P["Public API"]
    P --> K
    subgraph K["Axiom Kernel"]
      E["Execution engine / state machine"]
      L["Lifecycle and execution limits"]
      C["Context assembly"]
      V["Event emission"]
      E --- L
      E --- C
      E --- V
    end
    K --> I["Extension contracts"]
    I --> M["Model adapter"]
    I --> T["Tool adapter"]
    I --> S["State store"]
    V --> O["External event consumers"]
```

Arrows indicate runtime interaction, not package import direction. Adapters implement contracts owned by the kernel; the application composes them.

## Initial scope (v0.1, planned)

| Capability | Initial scope |
| --- | --- |
| Domain model | Agent definition, Session, Run, Step, Message |
| Execution engine | State-driven model/tool loop, serial tool execution |
| Lifecycle | Start, complete, fail, cancel; explicit execution limits |
| Model and tool ports | Normalized messages, tool calls, streaming deltas |
| Context and state | Basic ordered history, in-memory state |
| Events | Ordered run, model, tool and message events |
| Verification | Fake model/tool tests and a minimal runnable example |

MCP, RAG, persistent memory, semantic compression, durable recovery, approval policy, distributed scheduling, multi-agent orchestration, HTTP/SSE servers and UI are outside the initial kernel scope. Some may later require generic kernel mechanisms; their concrete implementations remain optional.

## Documentation

| Document | Purpose |
| --- | --- |
| [Architecture](docs/architecture.md) | Boundaries, components and extension mechanisms |
| [Execution specification](docs/spec.md) | Proposed contracts, lifecycle, streaming and acceptance tests |
| [Roadmap](docs/roadmap.md) | Incremental implementation plan |
| [AGENTS.md](AGENTS.md) | Rules for human and AI contributors |
| [Chinese documentation](README.zh-CN.md) | Simplified Chinese edition |

English is the canonical design language. Chinese documents are maintained alongside it.

## Development

The repository currently contains design documents only. The implementation language (Go or Rust), packaging and license are not yet finalized. Do not interpret the proposed interfaces as a released API.

See the roadmap for implementation order.
