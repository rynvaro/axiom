<div align="center">
  <img src="docs/assets/logo.svg" alt="Axiom logo" width="110" />

  <h1>Axiom</h1>

  <p><strong>A minimal, extensible execution kernel for AI agents.</strong></p>
  <p>Minimal by design. Extensible by nature.</p>
  <p>English | <a href="README.zh-CN.md">简体中文</a></p>
</div>

> **Status:** Importable Go module with a runnable kernel and an offline example (issues #9, #10). The API is pre-v1 and unreleased; no stable API yet.

## What is Axiom?

Axiom is an independently versioned, embeddable agent execution kernel. It owns the mechanics of a single agent run: model interaction, tool coordination, state transitions, context assembly, execution limits and events.

Inspired by the separation of mechanism and policy in operating-system kernels, Axiom is not a complete agent application, a UI, a hosted service or a full orchestration framework. Applications and optional extensions are built on top of the kernel and evolve independently.

## Quick Start

Requires **Go 1.26+**. Module: `github.com/rynvaro/axiom`.

![Axiom public API usage](docs/assets/diagrams/usage.svg)

The host provides a Model, Tool Registry and Store; Axiom manages the execution loop. The following `main()` shows the complete integration flow. The three example-local helpers (`scriptedModel`, `calculatorDefinition`, `calculatorExecutor`) are defined in the example source and omitted here; they are not built-in Axiom APIs.

```go
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"time"

	"github.com/rynvaro/axiom"
	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/store/memory"
	"github.com/rynvaro/axiom/tool"
)

func main() {
	// 1. Prepare dependencies.
	modelAdapter := &scriptedModel{}
	registry := tool.NewStaticRegistry()
	stateStore := memory.New()

	// 2. Register a tool.
	definition := calculatorDefinition()
	executor := calculatorExecutor{}

	if err := registry.Register(definition, executor); err != nil {
		log.Fatal(err)
	}

	// 3. Create the kernel.
	kernel, err := axiom.NewKernel(modelAdapter, registry, stateStore)
	if err != nil {
		log.Fatal(err)
	}

	// 4. Configure the agent and start a run.
	limits := domain.RunLimits{
		MaxSteps: 10,
		Timeout:  30 * time.Second,
	}

	agent := domain.AgentDefinition{
		ID:            "calculator-agent",
		Instructions:  "Use the calculator for arithmetic.",
		ModelRef:      "scripted",
		AllowedTools:  []string{"calculator"},
		DefaultLimits: limits,
	}

	request := domain.RunRequest{
		SessionID: "s1",
		Agent:     agent,
		Input:     "What is 12 + 30?",
	}

	runCtx := context.Background()
	handle, err := kernel.Start(runCtx, request)
	if err != nil {
		log.Fatal(err)
	}

	// 5. Consume provisional text deltas (optional).
	readCtx := context.Background()
	events := handle.Events()

	for {
		ev, err := events.Next(readCtx)
		if err == io.EOF {
			break
		}
		if err != nil {
			log.Printf("read event: %v", err)
			break
		}
		if ev.Type == event.EventMessageDelta {
			fmt.Print(ev.Delta)
		}
	}
	_ = events.Close()
	fmt.Println()

	// 6. Obtain the authoritative final result.
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancelWait()

	result, err := handle.Wait(waitCtx)
	if err != nil {
		log.Fatal(err)
	}
	if result.Status != domain.RunStatusCompleted || result.Final == nil {
		log.Fatalf("run ended as %s: %v", result.Status, result.Failure)
	}

	fmt.Println("Final:", result.Final.Text)
}
```

[Complete offline example and run instructions](examples/calculator/README.md) · [Source](examples/calculator/main.go)

The [interactive Chat example](examples/chat/README.md) shows a real multi-turn Session against an OpenAI-compatible endpoint: one Run per user turn, committed-history assembly, tool calls, and cancellation.

The [Streaming example](examples/streaming/README.md) shows one bounded Run consumed incrementally through its live event stream: text deltas and model/tool lifecycle events while the Run is in flight, with the authoritative result from Wait.

Closing the event stream, cancelling a read or overflowing the event buffer does not cancel the Run. A nil error from `Wait` means the wait succeeded; check the terminal status and final message separately.

### Optional integration capabilities

- `tool.PublicError` lets a registered executor explicitly authorize a bounded, safe failure message; ordinary errors remain sanitized. See [Proposal 0004](docs/proposals/0004-public-tool-errors.md).
- A host can discover `store.SessionDeleter` by type assertion on the memory Store to delete idle Session aggregates. Active reservations cannot be deleted; host admission and lifecycle identity remain external. See [Proposal 0005](docs/proposals/0005-session-deletion.md).
- The [OpenAI-compatible adapter](adapters/openai/README.md) renders retained failure notices as labeled JSON runtime data without mutating canonical history, rejecting unrepresentable notices before I/O.

### Core API

| API | Purpose |
| --- | --- |
| `axiom.NewKernel(model, registry, store)` | Compose injected dependencies. |
| `kernel.Start(ctx, request)` | Admit a Run; `ctx` governs its lifetime. A deadline fails the Run with `limit_exceeded`. |
| `handle.Events().Next(ctx)` | Read a live event. Cancelling the read affects only that read. |
| `handle.Wait(ctx)` | Obtain the authoritative terminal result; cancelling the wait does not cancel the Run. |
| `handle.Cancel()` | Request cooperative cancellation; true means first accepted request, not guaranteed cancellation. |
| `handle.Ref()` | Return the Run identity (SessionID and RunID). |
| `kernel.GetRun(ctx, ref)` | Inspect the last successfully committed Store snapshot. |

See the [execution specification](docs/spec.md) for lifecycle, context, event and failure contracts. The API is pre-v1 and unreleased; no published tag is included yet. The first real model provider adapter, OpenAI-compatible Chat Completions, is included in [`adapters/openai`](adapters/openai/).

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

## Initial scope (v0.0.1, implemented)

| Capability | Initial scope |
| --- | --- |
| Domain model | Agent definition, Session, Run, Step, Message |
| Execution engine | State-driven model/tool loop, serial tool execution |
| Lifecycle | Start, complete, fail, cancel; explicit execution limits |
| Model and tool ports | Normalized messages, tool calls, streaming deltas |
| Context and state | Basic ordered history, in-memory state |
| Events | Ordered run, model, tool and message events |
| Verification | Fake model/tool tests and a minimal runnable example |
| OpenAI adapter | Chat Completions streaming model adapter (`adapters/openai`) |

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

The library is organized into the packages decided in [proposal 0002](docs/proposals/0002-package-architecture.md): `domain` (shared execution vocabulary — identity, configuration, transcript, lifecycle, usage, errors, validation, copy helpers; standard library only), `store` (the persistence port: Store interface, optional SessionDeleter and Commit envelope; `store.TerminalHistory` is the shared terminal-publication rule, and `store/memory` is the in-memory adapter), `model` (the model port: Model/Stream interfaces, Request/Event/FinishReason; deterministic scripted fake for tests in model_fake_test.go), `tool` (the tool port: Registry/Executor interfaces, ErrToolInvariant, PublicError, StaticRegistry, strict Draft 2020-12 subset validation with compile-once Prepare/PreparedValidator, backed by santhosh-tekuri/jsonschema/v6), `event` (the Run event stream: Stream/Event/Type, stream sentinels, bounded in-process RunStream), and the root `axiom` package (public Kernel API, Start, GetRun and the canonical RunHandle interface). The private single-Run engine, including admission and the concrete handle, lives in `internal/execution`. `internal/nilcheck` is a narrowly scoped, standard-library-only typed-nil predicate shared by root, execution and tool registration. Adapters depend on the public contracts; the kernel never imports concrete adapter packages, and examples use only public packages. The first concrete adapter is `adapters/openai`, an OpenAI-compatible Chat Completions adapter for the model port. See [Architecture](docs/architecture.md#2-layers-and-dependency-direction) for package boundaries. Do not add speculative packages.

### Local verification

No GitHub Actions workflow is used. Run these checks locally before opening or updating a PR, and report the Go version and actual results. Verify on Go 1.26 and Go 1.27 when available.

```sh
test -z "$(gofmt -l .)"
go vet ./...
go test ./...
go test -race ./...
go build ./...
```

Focused runs: `go test ./tests/integration/...` runs the public Kernel behavioral suite, and `go test . ./domain ./model ./tool ./event ./store/... ./internal/...` runs the package-local unit/component tests (a bare `go test` at root runs only the import smoke test).

See the roadmap for implementation order.

## License

Axiom is licensed under the [Apache License, Version 2.0](LICENSE) (`Apache-2.0`).
