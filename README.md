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

## Quick Start

Requires Go 1.26 or later. Module: `github.com/rynvaro/axiom`. Cloning the repository and installing the Go toolchain/module dependencies for the first time may require network access. Once available locally, the scripted example itself makes no network requests and requires no API key.

```sh
git clone https://github.com/rynvaro/axiom.git
cd axiom
go run ./examples/calculator
```

With the dependencies available locally, `GOPROXY=off go run ./examples/calculator` checks offline execution from the repository root.

Representative output (the Run ID varies; token figures are scripted example data, not measured provider usage):

```
run 7cfd34e26d513fe2871505244274cd29 started in session s1
[1] run.started
[2] model.started
[3] model.completed (scripted usage: 10 in, 5 out)
[4] message.completed "" (1 tool call)
[5] tool.started call-1
[6] tool.completed call-1
[7] model.started
[8] message.delta "12 + 30 = "
[9] message.delta "42."
[10] model.completed (scripted usage: 10 in, 5 out)
[11] message.completed "12 + 30 = 42."
[12] run.completed
final: 12 + 30 = 42.
scripted usage: 2 model invocations, 20 input tokens, 10 output tokens, 30 total tokens
```

The complete runnable source is [examples/calculator/main.go](examples/calculator/main.go). Its shape, condensed:

```go
ctx := context.Background()
registry := tool.NewStaticRegistry()
if err := registry.Register(calculatorDefinition(), calculatorExecutor{}); err != nil {
	log.Fatalf("register calculator: %v", err)
}
kernel, err := axiom.NewKernel(&scriptedModel{}, registry, memory.New())
if err != nil {
	log.Fatalf("new kernel: %v", err)
}

handle, err := kernel.Start(ctx, domain.RunRequest{
	SessionID: "s1",
	Agent: domain.AgentDefinition{
		ID:           "calculator-agent",
		Instructions: "You are a calculator assistant. Use the calculator tool for arithmetic.",
		ModelRef:     "scripted",
		AllowedTools: []string{"calculator"},
		DefaultLimits: domain.RunLimits{
			MaxSteps: 10,
			Timeout:  30 * time.Second,
		},
	},
	Input: "What is 12 + 30?",
})
if err != nil {
	log.Fatalf("start run: %v", err)
}

for {
	ev, err := handle.Events().Next(context.Background())
	if err == io.EOF {
		break
	}
	if err != nil {
		log.Printf("read event: %v", err)
		_ = handle.Events().Close()
		break
	}
	fmt.Printf("[%d] %s\n", ev.Sequence, ev.Type)
	if ev.Type == event.EventRunCompleted || ev.Type == event.EventRunFailed || ev.Type == event.EventRunCancelled {
		break
	}
}

waitCtx, cancelWait := context.WithTimeout(context.Background(), 45*time.Second)
defer cancelWait()
result, err := handle.Wait(waitCtx)
if err != nil {
	log.Fatalf("wait for run: %v", err)
}
if result.Status != domain.RunStatusCompleted || result.Final == nil {
	log.Fatalf("run ended as %s: %v", result.Status, result.Failure)
}
fmt.Println(result.Final.Text) // 12 + 30 = 42.
```

`calculatorDefinition`, `calculatorExecutor` and `scriptedModel` are helpers local to the example, defined in [examples/calculator/main.go](examples/calculator/main.go); the kernel itself only sees the `tool.Registry`, `model.Model` and `store.Store` ports. The host composes the kernel from those ports — the kernel never imports an adapter.

Contexts differ by role. The context passed to `Start` is the Run lifetime: cancelling it cancels the Run, and a parent deadline or the Run `Timeout` fails it with `limit_exceeded`. The context passed to `Events().Next` is local to that read: cancelling it stops only the read, never the Run. The context passed to `Wait` cancels only that wait; the Run continues and a later `Wait` still returns the result. `GetRun` reads the last successfully committed Store snapshot, and `Cancel` returns true only for the first accepted request, not a guarantee of a Cancelled outcome. Early event-consumer exit, close or overflow does not cancel the Run; `Wait` remains authoritative. A nil error from `Wait` means the wait succeeded, so check the Run status and Final separately.

The API is pre-v1 and unreleased: signatures may change before a release. No real model or provider integration is included, and there is no published tag to install yet.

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
