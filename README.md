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

### Try the offline example

Requires **Go 1.26+**. Module: `github.com/rynvaro/axiom`. First-time toolchain and dependency downloads may require network access. The example itself needs neither network access nor an API key.

```sh
git clone https://github.com/rynvaro/axiom.git
cd axiom
go run ./examples/calculator
```

Selected output (other events omitted):

```text
...
[5] tool.started call-1
[6] tool.completed call-1
...
[8] message.delta "12 + 30 = "
[9] message.delta "42."
...
[12] run.completed
final: 12 + 30 = 42.
```

The scripted model requests a calculator call, Axiom executes it, and the model streams the answer. Token counts in the full output are scripted, not measured provider usage. With dependencies available locally, use `GOPROXY=off go run ./examples/calculator` to check offline execution.

[Complete runnable example →](examples/calculator/main.go)

### Integrate Axiom

![Axiom public API usage](docs/assets/diagrams/usage.svg)

The host supplies a `model.Model`, a `tool.Registry`, and a `store.Store`; Axiom runs the execution loop. The snippets below are successive steps within a Go function, using the example-local `calculatorDefinition`, `calculatorExecutor`, and `scriptedModel` from [main.go](examples/calculator/main.go). They illustrate the actual public API; the linked example includes the imports and adapter implementations.

**1. Register a tool and create a Kernel**

The tool definition contains its JSON Schema; the executor performs the operation. Inject the model, registry, and in-memory Store.

```go
registry := tool.NewStaticRegistry()
if err := registry.Register(calculatorDefinition(), calculatorExecutor{}); err != nil {
	log.Fatal(err)
}

kernel, err := axiom.NewKernel(&scriptedModel{}, registry, memory.New())
if err != nil {
	log.Fatal(err)
}
```

**2. Define an Agent and start a Run**

Select a model, allowed tools, and execution limits. The Session identifies the conversation; the returned handle identifies this Run.

```go
agent := domain.AgentDefinition{
	ID:           "calculator-agent",
	Instructions: "Use the calculator for arithmetic.",
	ModelRef:     "scripted",
	AllowedTools: []string{"calculator"},
	DefaultLimits: domain.RunLimits{
		MaxSteps: 10,
		Timeout:  30 * time.Second,
	},
}

handle, err := kernel.Start(context.Background(), domain.RunRequest{
	SessionID: "s1",
	Agent:     agent,
	Input:     "What is 12 + 30?",
})
if err != nil {
	log.Fatal(err)
}
```

**3. Consume streamed text (optional)**

Text deltas are provisional. Read events until EOF or a read error, then detach the consumer. Closing the stream, cancellation of a read, or overflow does not cancel the Run.

```go
events := handle.Events()
for {
	ev, err := events.Next(context.Background())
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
```

**4. Get the final result**

Wait independently of event consumption. A nil error means the wait succeeded, not that the Run succeeded; check the terminal status and final message.

```go
waitCtx, cancelWait := context.WithTimeout(context.Background(), 45*time.Second)
defer cancelWait()

result, err := handle.Wait(waitCtx)
if err != nil {
	log.Fatal(err)
}
if result.Status != domain.RunStatusCompleted || result.Final == nil {
	log.Fatalf("run ended as %s: %v", result.Status, result.Failure)
}

fmt.Println(result.Final.Text) // 12 + 30 = 42.
```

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

See the [execution specification](docs/spec.md) for lifecycle, context, event and failure contracts. The API is pre-v1 and unreleased; no published tag or real model provider adapter is included yet.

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

The library is organized into the packages decided in [proposal 0002](docs/proposals/0002-package-architecture.md): `domain` (shared execution vocabulary — identity, configuration, transcript, lifecycle, usage, errors, validation, copy helpers; standard library only), `store` (the persistence port: Store interface and Commit envelope; `store.TerminalHistory` is the shared terminal-publication rule, and `store/memory` is the in-memory adapter), `model` (the model port: Model/Stream interfaces, Request/Event/FinishReason; deterministic scripted fake for tests in model_fake_test.go), `tool` (the tool port: Registry/Executor interfaces, ErrToolInvariant, StaticRegistry, strict Draft 2020-12 subset validation with compile-once Prepare/PreparedValidator, backed by santhosh-tekuri/jsonschema/v6), `event` (the Run event stream: Stream/Event/Type, stream sentinels, bounded in-process RunStream), and the root `axiom` package (Kernel with Start and GetRun, the RunHandle interface, and the execution engine). Adapters depend on these contracts; the kernel never imports adapter packages. Do not add speculative packages.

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
