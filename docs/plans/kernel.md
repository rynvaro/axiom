# Kernel development plan

[简体中文](../zh-CN/plans/kernel.md) · [Vision](../vision.md) · [Roadmap](../roadmap.md) · [Execution specification](../spec.md)

**Status:** Living discussion plan, submitted for review. This is not a new behavioral specification, release scope or implementation authorization.

## 1. Current focus and baseline

Focus on a reliable, independently embeddable single-Run Kernel. Develop only the concrete adapters and examples necessary to exercise its contracts. Defer the final project/module organization and full Runtime composition, memory products and orchestration until their respective planning stages.

Current baseline: main at `a7facc74a791515613424c0d2a7d0fd788606fb7` (PR #55 merged). A0 (#26/#27, #28/#29), A1 (#30/#38, #36/#37, #39/#40), Chat (#31/#42) and Streaming (#32/#43) are complete. Terminal publication ordering (#44/#45), public tool errors (#47/#50/#53, Proposal 0004), optional idle Session deletion (#48/#52/#54, Proposal 0005) and retained failure-notice adapter support (#46/#55) are merged. Historical evidence below remains historical. All scoped v0.0.1 implementation tasks in [tracker #1](https://github.com/rynvaro/axiom/issues/1) are complete; release acceptance and publication remain separate. This inventory reflects reviewed code, not a fresh execution of the combined main test suite.

| Area | Implemented | Current limitation |
| --- | --- | --- |
| Execution | AgentDefinition, frozen RunConfig, bounded model/tool loop, legal transitions and recorded Steps | No pause, resume, checkpoint recovery or automatic retry. |
| Session and context | Session isolation, ordered committed history, request assembly, failure-history policy | In-process Store only; no context transformation contract, history pruning or summary. |
| Model | Normalized Model/Stream ports, text/tool argument deltas, explicit tool-call ordinals, finish reasons, Usage, OpenAI-compatible streaming adapter | Single-choice text/function profile; labeled JSON failure notices supported (64 KiB encoded annotation limit; unrepresentable requests rejected); DeepSeek smoke-tested, other providers not live-verified. |
| Tools | Registry, strict schema validation, correlated tool results, serial execution, explicit `tool.PublicError` | No generic idempotency, reconciliation or parallel tools. |
| State | Store port, memory adapter, atomic Session reservation and revision-checked commits, optional `store.SessionDeleter` | No durable backend or cross-process execution ownership/recovery. |
| Events and control | Start, Events, Wait, Cancel, GetRun, ordered bounded live stream, deadlines and step limits | Single live consumer; no durable replay; Usage accounting, not token-budget enforcement. |
| Verification | Offline Calculator, Chat and Streaming, deterministic Kernel/adapter/example tests, reported DeepSeek smoke checks | Combined-main verification and independent application integration remain pending. |

Current contracts and the [accepted package design](../proposals/0002-package-architecture.md) stay in force. Do not change them merely because a future candidate appears below.

## 2. Priority and dependency order

Priorities express current judgment, not version commitments or dates. A candidate may be deferred or removed if existing contracts prove sufficient. Work on one bounded issue at a time.

| Priority | Workstream | Boundary | Next decision / evidence |
| --- | --- | --- | --- |
| P0 / 1 | Private execution engine extraction | Root public API + internal/execution | Complete: #26/#27 merged; tests reorganized by #28/#29. |
| P0 / 2 | Real model adapter | Outside Kernel; required validation companion | Complete: #30/#38 merged; protocol-error and Ordinal dependencies #36/#39 integrated. |
| P0 / 3 | Real execution validation | Example / consumer outside Kernel | Complete: #31/#42 Chat and #32/#43 Streaming; independent application validation remains. |
| P0 / 4 | Context processing contract | Kernel mechanism, external policies | Determine whether existing Model wrapping is sufficient; design a minimal extension only for unmet needs. |
| P0 / 5 | Durable state and recovery design | Kernel + Store contract; backend outside Kernel | Define persistence, safe checkpoints, ownership, interruption and uncertain effects together before selecting implementation steps. |
| P1 / 6 | Persistent Store implementation | Concrete backend outside Kernel | Validate required atomicity and durable state with a minimal local backend, e.g. SQLite, after the relevant contract decision. |
| P1 / 7 | Safe execution recovery | Kernel primitives + external recovery coordination | Checkpoint / resume, ownership and reconciliation, with explicit recovery limits. |
| P1 / 8 | Execution control | Kernel primitives, external policies | Pause/resume and approval boundaries; attempt/retry semantics and budgets. Coordinate with recovery design. |
| P2 / candidate | Advanced execution | Kernel only where justified | Token budgets, parallel tools, event replay, observation extensions, structured inputs/outputs. |

Context and durable-execution design can be discussed independently after the real-model validation identifies gaps. Durable Store, checkpoint, ownership and resume are related decisions, not unrelated feature checkboxes. Do not ship a partial recovery mechanism as a durable-execution guarantee.

## 3. Stage A — real integration and context

### A0. Extract the private execution engine (first task, P0)

**Direction selected by the maintainer:** adopt the private-engine layout now, before real-model integration or new execution mechanisms. This activates the optional `internal/execution` boundary already contemplated by [proposal 0002](../proposals/0002-package-architecture.md); the accepted shared-domain and focused-port architecture remains intact.

**Implementation record:** [Issue #26](https://github.com/rynvaro/axiom/issues/26), [PR #27](https://github.com/rynvaro/axiom/pull/27), code revision `01ff60c`. The single-Run implementation has been extracted from root so future Context, Checkpoint, Resume and execution-control changes can evolve without crowding the public entry point. This is a behavior-preserving refactor, not a new Runtime facade or a redesigned execution loop.

Implemented responsibility layout (tests omitted except for the shared predicate):

```text
axiom/
├── axiom.go
├── kernel.go              # Public Kernel API
├── run_handle.go          # Canonical public RunHandle
├── internal/
│   ├── execution/
│   │   ├── admission.go      # Admission and startup
│   │   ├── run.go            # Execution loop
│   │   ├── run_state.go      # State and commit mechanics
│   │   ├── run_handle.go     # Concrete handle implementation
│   │   ├── run_model.go      # Model interaction and request assembly
│   │   ├── run_tool.go       # Tool execution
│   │   ├── run_events.go     # Event production
│   │   └── run_terminal.go   # Terminal and exceptional outcomes
│   └── nilcheck/          # Shared typed-nil predicate
│       ├── nilcheck.go
│       └── nilcheck_test.go
├── domain/
├── model/
├── tool/
├── event/
├── store/
└── examples/
```

The two `run_handle.go` files intentionally share a responsibility-based name but belong to different Go packages: the root file declares the canonical public `RunHandle` interface, while the internal file contains the concrete handle implementation. The root receives the concrete handle through a narrow internal entry point and returns it as `RunHandle`; the implementation does not import the root interface. The tree shows implementation responsibilities. A0 kept the public behavioral tests at root in `package axiom_test` and did not split the fixtures. Follow-up issue #28 then moved that suite to `tests/integration/kernel/` (`package kernel_test`) and split the shared fixtures by Model/Tool/Store/helper responsibility; the root keeps only the `axiom_test.go` import smoke test. `start_error_mapping_test.go` covers the moved host-facing error boundary; the Calculator behavior was preserved (its scripted tool-call event was later migrated to Ordinal in #40).

Root validates injected dependencies and constructs `execution.Engine` once per Kernel. `Engine.Start` owns cohesive admission/startup and returns its concrete handle; root maps host-facing errors for Start and GetRun. The engine holds dependencies, not shared Run state. The stdlib-only `internal/nilcheck` leaf consolidates typed-nil checks for the constructor, admission-time Executor, Model Stream and registry registration. Each caller retains its own validation and error semantics.

Scope and constraints:
- Root `axiom` retains `Kernel`, `NewKernel`, `Start`, `GetRun` and the single canonical `RunHandle` interface. Preserve their existing signatures, import paths, returned errors and behavioral contracts. No consumer should need to import `internal/execution`.
- Move cohesive execution state, model/tool loop, request assembly, event production, commit/terminal handling and concrete RunHandle implementation into the private engine. Review admission, prepared tool bindings, Session reservation and dependency ownership together; do not mechanically move files or expose mutable internal state just to bridge packages.
- Enforce acyclic dependencies: root → internal/execution → domain and focused ports; root may also depend on the ports directly. Root, execution and tool registration may import the stdlib-only `internal/nilcheck` leaf. The private engine must not import root, concrete adapters or future higher-level modules. Its concrete handle can satisfy the root interface structurally; no duplicate public contracts or aliases to disguise cycles.
- Preserve external-package behavioral tests against the public API as the authoritative suite; A0 kept them at root in `package axiom_test`, and follow-up #28 moved them to `tests/integration/kernel/` (`package kernel_test`) with the shared fixtures split by Model/Tool/Store/helper responsibility. Move or add internal tests only where a real private invariant needs them. Do not make a public test API or delete coverage.
- Do not mix provider adapters, new lifecycle states, recovery implementation, new dependencies or unrelated cleanup into this migration. No module split, no package relocation solely for appearance.

Acceptance and documentation:
- Review the exact migration boundary and dependency graph in the scoped Issue/PR before implementation; use the existing proposal 0002 decision as the basis. If the detailed design requires a new public contract or a substantive boundary change beyond that proposal, review a focused Proposal first.
- Confirm the import graph with `go list -deps ./...`, and run the required gofmt/vet/build/test/race checks on the actual revision with supported Go versions. Preserve existing behavioral coverage and regression cases, especially admission atomicity, state transitions, limits, tool correlation, failure-history publication, cancellation, event ordering/overflow and terminal commit failures. Run the existing Calculator example normally and with cached dependencies offline; report actual results and limitations.
- Review both root READMEs, especially **Quick Start**, Core API, Usage/architecture diagrams and Development/Layout. Keep the Quick Start public integration flow and imports unchanged if compatible; update code snippets, explanations or diagrams where the refactor actually affects them. Verify linked example source and run instructions, and update bilingual architecture/specification/package documentation where implementation ownership is described. Do not claim a changed public API merely because implementation files moved.
- Verification evidence: PR #27 reports gofmt/vet/test/race/build passing on Go 1.26.11 and 1.27.4 at `01ff60c` (209 top-level tests, 391 including subtests, zero failures), plus normal and cached-dependency offline Calculator runs. This documentation update does not independently rerun those checks. Logical architecture diagrams, public API examples and behavioral contracts are unchanged; synchronize only documentation affected by actual package ownership and planning/engineering records.
- Completion means a reviewed, merged, independently usable Kernel with the same observable execution semantics and a clean private-engine boundary. A1 and A2 proceed after this migration; no release publication or future feature authorization is implied.

### A1. OpenAI-compatible Model Adapter (after A0)

The Kernel already owns `model.Model`, `model.Stream` and normalized requests/events. Keep provider-specific logic outside the root engine. Prefer one compatible protocol implementation first, not an adapter for every model name. Validate actual compatibility rather than assuming every compatible provider behaves identically.

**Status: complete.** [Issue #30](https://github.com/rynvaro/axiom/issues/30) and [PR #38](https://github.com/rynvaro/axiom/pull/38) are merged at `ee13232`. The adapter lives in `adapters/openai/` in the root module and uses the pinned official OpenAI Go SDK's Chat Completions request API and public SSE decoder. Kernel and ports do not import the adapter or SDK. The accepted model protocol-error signal (Proposal 0003, #36/#37) and provider-neutral tool-call Ordinal (#39/#40) are implemented; no adapter reorder buffer is required.

Implemented profile: explicit host-supplied BaseURL/APIKey and frozen Run ModelRef, single-choice text/function tools, ordered history and correlated results, incremental/interleaved fragments, strict finish plus `[DONE]`, actual/unknown Usage, context cancellation, response limits, safe errors and no automatic retries. Initially published FailureNotices were rejected before I/O. #46/#55 now renders them as labeled JSON runtime data on the current user message in the derived wire request, preserving canonical history. Unrepresentable notices (including missing anchors and annotations over 64 KiB) are rejected before I/O; encoding is not a prompt-injection guarantee. A later Isolate Run still receives previously retained notices. See the [adapter README](../../adapters/openai/README.md) for exact configuration, limits and supported profile.

Verification record: PR #38 reports passing local gofmt/vet/test/race/build on Go 1.26.11 and 1.27.4 (275 top-level tests, 552 including subtests), normal and cached-offline Calculator, and deterministic local adapter/Kernel fixtures. The reported DeepSeek smoke check on 2026-12-04 covered text streaming and a calculator tool round trip; one earlier model invocation failed for an unconfirmed reason. OpenAI itself was not live-verified. The PR also discloses an uncaptured transient test-failure count followed by clean reruns, and no clean-checkout execution. This plan update does not independently rerun tests or live calls. These historical results do not verify later revisions or all compatible providers.

### A2. Real multi-turn streaming consumer

**Status: complete.** [Chat #31/#42](https://github.com/rynvaro/axiom/pull/42) provides sequential multi-turn Runs in one Session, automatic history and tool calls. [Streaming #32/#43](https://github.com/rynvaro/axiom/pull/43) provides incremental live Events and authoritative Wait; a gated local endpoint verifies output before completion. Both reuse the public API without duplicating the loop. Their PRs report local verification and DeepSeek smoke checks; OpenAI itself remains not live-verified.

**Integration-driven follow-ups (merged):** #44/#45 unifies live terminal publication and Cancel acceptance; #50/#53 adds bounded, explicitly authorized `tool.PublicError` while preserving default sanitization; #52/#54 adds optional idle Session deletion with host-owned lifecycle identity and no required Store change; #46/#55 completes failure-notice rendering. The implementation PRs report passing local checks on Go 1.26.11 and 1.27.4. #55 discloses a prior unreproduced deadline-test failure with unknown cause; the review fixes passed reported reruns. Combined-main verification has not been recorded at this baseline. See tracker #1 for the release gate.

A minimal HTTP/SSE example may follow if it reveals a real consumer need; it is not part of the Kernel. A small KubeCause read-only diagnostic path is a useful additional validation consumer, not a requirement to migrate the entire application or wait for all later capabilities.

### A3. Context processing and extension contract

Current `buildRequest` assembles system instructions, published Session history and the current transcript. A context selection/transformation mechanism may be needed for windowing, summarization and memory retrieval. Investigate whether a Model wrapper or other existing port can solve the use case correctly before adding a Kernel hook.

Design questions:
- At what boundary should a processor run, and who owns the input/output, errors, cancellation and execution/token budgets?
- How should raw committed history remain distinct from derived model context?
- How are tool-call/result batches, instruction authority, Session isolation and failure notices preserved?
- How can external context providers supply data without silently changing the Run's frozen configuration, authorization or persisted transcript?
- What deterministic default preserves current behavior when no processor is configured?

Acceptance direction (#33): evaluate an existing Model wrapper first; record that no new Kernel contract is needed if it suffices, otherwise propose the smallest missing contract. Use one representative policy (such as bounded history selection). Preserve the RunID/MessageID anchor of each retained failure notice when deriving context for the OpenAI adapter, or reject an unrepresentable derived request. The notice bound is not a general context-budget policy. Summarization algorithms, embeddings, RAG and long-term memory backends remain outside the Kernel; no full memory subsystem is authorized here.

### A4. Examples and integration validation

Keep runnable examples outside the Kernel. The following is an explicit example backlog, not a commitment to create all directories immediately.

| Example | Status / priority | Purpose and acceptance direction |
| --- | --- | --- |
| [`examples/calculator/`](../../examples/calculator/) | Implemented | Offline, deterministic model → tool → model run using the public API and an actual tool execution. Retain as a regression example with no provider credentials. |
| [`examples/chat/`](../../examples/chat/) | Implemented ([#31](https://github.com/rynvaro/axiom/issues/31)) | Real model, repeated Runs in one Session, automatic committed-history assembly and tool calls. Show Start, Wait, error handling and cancellation without implementing another Agent Loop. |
| [`examples/streaming/`](../../examples/streaming/) | Implemented ([#32](https://github.com/rynvaro/axiom/issues/32)) | Focused real-model single-Run example showing incremental text via Events, model/tool lifecycle events, provisional versus final text, and the independent authoritative Wait result. |
| `examples/http-sse/` | Candidate / P1 | Minimal host-side HTTP/SSE bridge demonstrating event forwarding, disconnect/cancellation policy and final outcome handling. No HTTP server dependency in the Kernel. |

```text
examples/
├── calculator/    # Implemented: offline tool execution
├── chat/          # Implemented: real model and multi-turn Session
├── streaming/     # Implemented: live text and execution events
└── http-sse/      # P1 candidate: HTTP/SSE integration
```

Chat and streaming exercise the real-consumer goals in A2; their A1 dependency is satisfied. The example host explicitly reads `OPENAI_BASE_URL`, `OPENAI_API_KEY` and `OPENAI_MODEL` and supplies configuration/ModelRef to the adapter and Kernel; the adapter does not read ambient SDK environment defaults. Chat uses sequential interactive input, explicit active-Run cancellation/exit handling and default Isolate failure history. Streaming distinguishes Run, event-observation and wait contexts; a gated local HTTP SSE fixture proves incremental example output through the real adapter before completion. Stopping observation does not automatically cancel the Run. Keep each example focused on its distinct usage pattern; reuse the adapter and avoid duplicated protocol or execution logic. The HTTP/SSE candidate follows the basic streaming example when a consumer need justifies it. Each new example should include English-only run instructions, configuration and limitations (examples are documented in English only, per maintainer direction 2026-12-04), deterministic verification where appropriate, and optional live verification with credentials supplied by the user (never committed). Report actual execution evidence separately from planned behavior; do not require live credentials in the normal test suite.

## 4. Stage B — durable execution and control

### B1. Durable state, checkpoint and ownership contracts

Existing Store transactions and Run revisions provide a starting point, not crash recovery. Determine how a durable backend records complete state, atomically publishes terminal history and manages ownership across process failure. Decide recoverable boundaries, configuration/tool binding reconstruction, time and usage budgets, ownership generations or fencing when needed, and how to distinguish committed, interrupted and uncertain operations.

Design the behavior before implementing a backend. A minimal SQLite backend is a candidate to test atomicity, reopen behavior and failure paths; no database dependency belongs in the Kernel. Persistence of completed history alone must not be called recoverable execution.

### B2. Resume, reconciliation and recovery coordination

A resumed Run should continue only from a validated recoverable state under exclusive execution ownership. A crash between an external tool side effect and result commit makes the outcome uncertain. Define how the Kernel exposes or handles that uncertainty, how external tools can supply stable operation identities or reconciliation evidence, and when execution must stop rather than replay. Do not assume exactly-once effects or safe automatic retries.

The Kernel owns legal transitions and resume semantics; a reusable external coordinator may discover interrupted Runs, arrange ownership and invoke the recovery API. Business-specific compensation remains the responsibility of the tool/application. The current proposal does not establish specific method signatures, lease storage or automatic replay rules.

Acceptance direction: deterministic failure-injection cases across critical commit and invocation boundaries, restart/reopen tests, rejection of stale writers, preserved history/limits, and explicit handling of unresolved external effects. Establish these cases in a concrete Proposal before implementing recovery.

### B3. Pause/resume and bounded retries

Discuss pause at safe execution boundaries, especially before a side-effecting tool for human approval. External policy decides approval; Kernel preserves the execution state and enforces valid control transitions. Decide Session reservation, ownership, cancellation, deadline behavior and recovery of waiting Runs together. A blocking callback that loses state on process failure is not durable pause.

Retry design must distinguish model and tool failures, attempts and accounting, limits, cancellation and potentially executed side effects. Never retry a non-idempotent tool just because the response was lost. Keep retry policy replaceable where practical; Kernel enforces the execution invariants. Coordinate these mechanisms with B1/B2 rather than inventing overlapping state machines.

## 5. Deferred candidates and explicit exclusions

Evaluate token-budget enforcement (currently only Usage), parallel tool execution, event replay/reconnect, observability extensions and structured input/output after there is a demonstrated need. They are not prerequisites to real model use. In particular, live Event Stream and durable event replay are different guarantees.

Do not implement Manager, Planner, DAG, Scheduler, Worker Pool, multi-Agent coordination, full long-term memory, RAG, MCP client, HTTP/SSE service or a mandatory Runtime facade in the Kernel. These can be separate extensions or future modules; their packaging is deferred. If a concrete use case exposes an indispensable execution primitive, review that primitive separately.

## 6. Discussion and decision log

| Topic | Current position | Still open |
| --- | --- | --- |
| Overall direction | Kernel-first composable runtime; Kernel remains independently usable. | Final Go module/repository organization, optional facade. |
| Immediate scope | Finish the Kernel mechanisms and validate with necessary adapters/examples. | Detailed scope of each new feature and version. |
| Execution engine layout | A0 implementation in PR #27: private `internal/execution`, root public API, shared `internal/nilcheck`; error mapping remains at root. | None for A0; reviewed and merged. |
| Model adapters | A1 #30/#38 complete: OpenAI-compatible Chat Completions in the root module, provider-specific implementation outside Kernel. | Further provider verification and evidence-driven context selection; failure notices supported by #55. |
| Memory/context | Kernel owns history and necessary generic extension mechanisms; policies outside. | Whether existing wrappers suffice and precise safe processing contract. |
| Recovery | Correct resume/ownership/state transitions require Kernel/Store primitives; coordination outside. | Recovery contract, backend semantics, uncertain side effects. |
| Orchestration | Outside single-Run Kernel. | Later independent planning. |

**Next discussion:** validate the merged baseline with independent consumers, especially Loreframe or KubeCause; evaluate #33 Context processing using that evidence before introducing any new Kernel interface. Durable-state design remains a separate workstream. This is a working priority, not implementation or release authorization.

## 7. Maintenance workflow

At the start of a new planning session, read [Vision](../vision.md), this plan, the relevant current contract and the latest GitHub state. Discuss one workstream, record agreed conclusions and unresolved questions here, and update the overall roadmap only when the stage-level direction changes.

Use a reviewed Proposal for public API, state/transaction or architecture changes. Create scoped Issues when their requirements, boundaries, dependencies and acceptance criteria are clear. Use PRs for changes and keep English and Simplified Chinese in sync. Preserve evidence, document verification limits and keep completed release gates separate from future planning. No implementation or release is authorized by this plan alone.
