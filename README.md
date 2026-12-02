<div align="center">
  <img src="docs/assets/logo.svg" alt="Axiom logo" width="110" />

  <h1>Axiom</h1>

  <p><strong>A minimal, extensible execution kernel for AI agents.</strong></p>
  <p>Minimal by design. Extensible by nature.</p>
  <p>English | <a href="README.zh-CN.md">简体中文</a></p>
</div>

> **Status:** Importable Go module with the core contracts defined in issue #4; no runnable kernel or stable API yet.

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

![Axiom kernel architecture](docs/assets/diagrams/architecture.svg)

Arrows indicate runtime interaction, not package import direction. Adapters implement contracts owned by the kernel; the application composes them.

## Initial scope (v0.0.1, planned)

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
| [Execution specification](docs/spec.md) | Agreed contracts, lifecycle, streaming and acceptance tests |
| [Roadmap](docs/roadmap.md) | Incremental implementation plan |
| [AGENTS.md](AGENTS.md) | Rules for human and AI contributors |
| [Contributing](CONTRIBUTING.md) | Issue, branch, review and contribution workflow |
| [Chinese documentation](README.zh-CN.md) | Simplified Chinese edition |

English is the canonical design language. Chinese documents are maintained alongside it.

## Development

The kernel is implemented in Go (minimum Go 1.26) as module `github.com/rynvaro/axiom`. See [the accepted engineering decision](docs/decisions/0001-go.md). Do not interpret the proposed interfaces in `docs/spec.md` as a released API.

### Layout

The library is organized into the packages decided in [proposal 0002](docs/proposals/0002-package-architecture.md): `domain` (shared execution vocabulary — identity, configuration, transcript, lifecycle, usage, errors, validation, copy helpers; standard library only), `store` (the persistence port: Store interface and Commit envelope; `store.TerminalHistory` is the shared terminal-publication rule, and `store/memory` is the in-memory adapter), `model` (the model port: Model/Stream interfaces, Request/Event/FinishReason; deterministic scripted fake for tests in model_fake_test.go), `tool` (the tool port: Registry/Executor interfaces, ErrToolInvariant, StaticRegistry, strict Draft 2020-12 subset validation with compile-once Prepare/PreparedValidator, backed by santhosh-tekuri/jsonschema/v6), `event` (the Run event stream: Stream/Event/Type, stream sentinels, bounded in-process RunStream), and the root `axiom` package (the RunHandle interface; the Kernel engine follows in issue #9). Adapters depend on these contracts; the kernel never imports adapter packages. Do not add speculative packages.

### Local verification

No GitHub Actions workflow is used. Run these checks locally before opening or updating a PR, and report the Go version and actual results. Verify on Go 1.26 and Go 1.27 when available.

```sh
test -z "$(gofmt -l .)"
go vet ./...
go test ./...
go test -race ./...
go build ./...
```

See the roadmap for implementation order.

## License

Axiom is licensed under the [Apache License, Version 2.0](LICENSE) (`Apache-2.0`).
