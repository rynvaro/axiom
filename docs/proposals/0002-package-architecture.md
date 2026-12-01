# Proposal 0002 — Go package architecture and public API

[简体中文](../zh-CN/proposals/0002-package-architecture.md) · [Issue #15](https://github.com/rynvaro/axiom/issues/15)

**Status: Accepted — implementation authorized.** The maintainer adopted Alternative D in the explicit decision recorded in [Issue #15](https://github.com/rynvaro/axiom/issues/15#issuecomment-7314903248) on 2026-12-01. PR #16 merged the bilingual proposal document; the separate maintainer decision in Issue #15 is the approval and authorization for the implementation sequence.

## 1. Context and decision criteria

Axiom is a production-oriented, embeddable execution kernel, not a demo. Limit feature scope, not the quality of mechanisms. **Eliminate complexity through design rather than adding code to manage complexity that could have been avoided.**

The initial single-package layout was reasonable when #4 contained only contracts and helpers: it avoided guessing at import boundaries and exposing private helpers. With #5's concrete Store implementation and the independently replaceable Model and Tool ports, a real boundary is now visible: a provider or storage adapter should be able to implement its port without depending on the execution engine or other adapters. Go packages enforce visibility and import direction; filename prefixes do not. This is the reason to reassess the layout, not production branding or file count. Keeping a cohesive single package remains a valid alternative where splitting brings no measurable design benefit.

Evidence baseline: main at `d9dc13386833ba6700dbcd6c9c570bc305322531`; #4 is merged. PR #14 at `f0885b2b8248431944d452ec8bf2aeab70b86b61` contains the initial memory Store and proposed engineering principles. The maintainer-approved direction in #5 is Session aggregation, composite RunRef identity, independent Session locks, immutable snapshots and removal of the unused Session revision. The revised implementation is not merged. #6–#9 are subsequent implementation work. No stable public API has shipped.

### Actual dependencies in the current code

| Existing declaration | Direct domain/contract dependencies |
| --- | --- |
| AgentDefinition, RunRequest | RunLimits, FailureHistoryPolicy, AgentDefinition |
| RunConfig | ToolDefinition, RunLimits, FailureHistoryPolicy |
| Message | MessageRole, ToolCall, ToolResult |
| ToolResult, Step | RunError |
| RunFailureNotice | RunStatus, RunError |
| SessionSnapshot | Message, RunFailureNotice |
| RunSnapshot | RunConfig, Step, Message, UsageSummary, RunStatus, RunPhase, RunError |
| RunResult | Message, UsageSummary, RunStatus, RunError |
| ModelRequest | Message, ToolDefinition, RunFailureNotice |
| ModelEvent | ModelEventKind, FinishReason, Usage |
| Event | EventType, Message, Usage, RunError, RunResult |
| Store | RunSnapshot, SessionSnapshot, RunCommit (which contains RunSnapshot) |
| Model, ModelStream | ModelRequest, ModelEvent |
| ToolRegistry, ToolExecutor | ToolDefinition, ToolCall |
| RunHandle | EventStream, RunResult |

This is a type dependency graph within one Go package, not yet an import graph. Moving the ToolDefinition/ToolCall/ToolResult family wholesale into a behavioral tool package would make the persisted Run and Message types depend on that package. If the tool package in turn imports run/error data, a cycle becomes likely. Similarly, splitting Session and Run without first settling their shared transcript and failure vocabulary introduces edges with little independent value.

Existing `clone.go` owns deep-copy helpers for ToolDefinition, RunConfig, Step, Message, ToolResult, RunFailureNotice, SessionSnapshot and RunSnapshot; `validate.go` owns their local invariants and UsageSummary.Add. `store.go` in #14 owns reservation, CAS, publication, prefix selection and locks. Any package proposal must explain where those mechanisms go, not simply move types.

## 2. Alternatives

| Alternative | Benefits | Costs / reason not selected initially |
| --- | --- | --- |
| A. Keep all contracts and engine in root; adapters import root | One import; current methods and tests stay; least immediate migration. Works if host assembles every adapter. | Adapters transitively depend on engine implementation; root cannot import its adapters; private helper access crosses a boundary; engine internals and public domain share a namespace. A valid fallback if the proposed split cannot justify its public surface. |
| B. One low-level contracts/types package; root engine and all adapters depend on it | Simple acyclic graph; easy migration of #4; permits private engine packages. | A package defined only by "contains contracts" has weak ownership. Model stream protocol, registry operations and Store transactions would all change the same package; risks a dumping ground. |
| C. Fully separate agent/session/run/message/model/tool/event packages | Clear names when the domains are genuinely independent; localized APIs. | Current RunConfig, Message, RunError, Usage and snapshots form a cohesive shared vocabulary. Splitting every noun produces excessive edges, aliases or tiny packages, and risks cycles. |
| D. Shared execution-domain values plus focused port packages | Keeps tightly related cross-component values together; separates model/tool/store/event behavior; adapters need only the relevant port and shared values; root can remain the composition-facing API. | Additional import paths, public copy/history helpers where justified, migration of #4 and #5, more public surfaces to maintain. The package graph and usage examples must justify these costs. |

**Accepted decision: Alternative D.** The maintainer approved this package architecture in the decision recorded in Issue #15 on 2026-12-01. The alternatives and trade-offs below remain part of the decision record; they are not an open request to restart the A/B/C/D comparison. This decision is based on the concrete dependency graph and type ownership, not on modularity for its own sake. If implementation evidence later shows that a boundary causes duplicated types or public helpers that exist only for implementation convenience, make the smallest focused adjustment and record it through a separate Issue/PR.

Naming: prefer `domain` for the execution vocabulary if it remains cohesive, not because every project needs a domain layer. `schema` suggests data representation and is less clear for lifecycle semantics; `contracts`, `types`, `api` and `common` are not forbidden but do not by themselves establish ownership. Prefer short names that read well with exported declarations. See [Go package names](https://go.dev/blog/package-names) and [module layout](https://go.dev/doc/modules/layout). The exact name and public symbol naming are review decisions.

## 3. Proposed ownership and import boundaries

One Go module (`github.com/rynvaro/axiom`). The tree describes a target, not a command to create empty packages. No separate Go modules, provider SDKs or speculative directories.

```text
axiom/                 # Kernel construction, Start/GetRun, RunHandle
  domain/              # execution identity, configuration, transcript, lifecycle, usage, errors
  store/               # Store port, commit envelope, shared storage publication rules
    memory/            # concrete in-memory adapter (issue #5)
  model/               # model port and normalized stream protocol (issue #6)
  tool/                # registry/executor ports, registration and validation (issue #7)
  event/               # public execution event protocol and stream port (issue #8)
  internal/            # private code only where a concrete boundary is justified
    execution/         # candidate for #9, not a required pre-created package
  docs/
  examples/            # #10
```

| Package | Owns | Allowed project imports | Must not import |
| --- | --- | --- | --- |
| domain | Cross-component execution values, local validation, value copy semantics, typed errors | None | Root, ports, implementations |
| store | Store interface, Commit envelope, deterministic publication rules | domain | Root, memory, model/tool/event implementations |
| store/memory | Session entry/index, locks, CAS transaction, immutable stored snapshot ownership | store, domain | Root, other implementations |
| model | Model/Stream ports; normalized request, event, finish semantics and #6 assembly | domain | Root, store, tool implementation, provider SDKs |
| tool | Registry/Executor ports, #7 registry and schema checks, invariant error sentinel | domain | Root, store, model or provider integrations |
| event | Event and Stream contracts, stream sentinels; #8 private buffering implementation if useful | domain | Root, storage/model/tool implementations |
| internal/execution (candidate) | Bounded loop, state machine, request assembly, run control implementation | domain, store, model, tool, event | Root, concrete provider or storage adapters |
| axiom | Public Kernel API and dependency composition, RunHandle interface | domain, store, model, tool, event, internal/execution if created | Concrete adapters |
| host/external adapters | Application policy, dependencies and concrete integrations | Relevant public packages | internal packages |

Standard library imports are permitted throughout. Third-party dependencies remain subject to the accepted engineering decision; a separately imported adapter is not automatically a separately versioned module. If a future adapter's SDK bloats the module dependency graph, evaluate a separate module/repository then. Do not promise dependency isolation beyond Go's actual module/import behavior.

```mermaid
graph TD
    Host[Host application] --> Root[axiom]
    Host --> Mem[store/memory]
    Host --> Ext[External model/tool adapters]
    Root --> Exec[internal/execution if justified]
    Root --> D[domain]
    Root --> S[store]
    Root --> M[model]
    Root --> T[tool]
    Root --> E[event]
    Exec --> D
    Exec --> S
    Exec --> M
    Exec --> T
    Exec --> E
    Mem --> S
    Mem --> D
    Ext --> M
    Ext --> T
    Ext --> D
    S --> D
    M --> D
    T --> D
    E --> D
```

Arrows mean **imports/depends on**, not execution flow. The graph is acyclic by construction if these boundaries hold. Do not use aliases or callbacks solely to hide a cycle. The root package can implement execution directly first if a separate internal execution package would add indirection without benefit. If it delegates to internal/execution, the internal package can return its own concrete handle implementing the root RunHandle structurally; it must not import root. Do not create a duplicate RunHandle interface merely to bridge packages.

The `model` and `tool` packages are intentional public extension points even though the engine is currently their only in-repository importer. External provider and tool-adapter packages should depend on these narrow contracts plus `domain`, rather than importing the root Kernel package and inheriting a dependency on its composition-facing API. They are ordinary Go interface packages, not a plugin loader or a promise of dynamic tool hot reload.

### Shared rules and data ownership

- Domain contains the actual shared execution vocabulary, including ToolDefinition/ToolCall/ToolResult and Usage, because they are embedded in persisted Run/Message and model input. It must not contain the registry, provider stream protocol, storage locks, event buffers, orchestration policies or arbitrary utilities. Keep domain files grouped by responsibility. Local Validate methods remain on their owning types; behavior/protocol validation remains with the relevant consumer. `JSONSchemaDraft202012` stays beside `ToolDefinition` in domain because `ToolDefinition.Validate` checks the `$schema` dialect; domain must not import tool, while tool may import domain for the stricter registry/schema checks.
- Snapshot/config/message deep-copy behavior belongs with the value types, not one storage implementation. Prefer a small documented public Clone method on mutable value types actually needed by external implementations (at least RunSnapshot and SessionSnapshot; assess RunConfig, Message, ToolDefinition, Usage and RunResult at their boundaries). Nested helpers remain private. Do not duplicate copy routines or expose every private function. Clone returns independent mutable data; sharing immutable internals is an implementation detail. Add coverage for nested pointers, slices and schema bytes.
- Store owns the deterministic terminal publication rule, including Retain prefix integrity and same-Run failure-notice anchors, not memory-specific locking. Reuse one implementation in built-in and future stores. Candidate API: `store.TerminalHistory(run domain.RunSnapshot) (messages []domain.Message, notice *domain.RunFailureNotice, err error)`. It is a pure computation on a validated terminal snapshot, returns independently owned publishable data, and neither mutates input nor performs storage I/O. Completed publishes the validated full transcript; Failed/Cancelled isolate returns no messages/notice; retain returns the valid prefix plus notice. Exact signature and validation boundary require review; do not introduce a second transition engine or a public helper solely to move files. Store implementations remain responsible for atomic commit and reservation, not the helper.
- Store must protect frozen config and recorded input from mutation across commits and preserve raw execution evidence. Session is the transaction boundary; only Run revision is used for CAS. Keep Session index lock for lookup/first publication, independent Session locks for admission/commit/abort, immutable stored values, and no global Run index. The memory adapter is not a durable store; retention/eviction, restart recovery and cross-process guarantees are out of scope. Do not hide those operational limits.
- Kernel owns state transitions, invocation and cancellation/error precedence, assembled transcript validation and context assembly. Store validation of local transaction invariants does not replace the engine's responsibilities. Event buffering is separate from provider stream normalization; do not combine two distinct stream protocols.

## 4. Public API and extension examples (proposed)

Prefer a small root facade rather than re-exporting every domain type. All cross-package types have one canonical declaration. No compatibility aliases merely for hypothetical users before a stable release; document any migration. Use concise names that retain meaning with their package qualifier. Keep behavioral contracts small and implementable outside the module.

Illustrative target signatures (not implemented or compiler-verified; final constructor/options shape is a #9 design decision):

```go
// axiom
func NewKernel(m model.Model, t tool.Registry, s store.Store) (*Kernel, error)
func (k *Kernel) Start(ctx context.Context, req domain.RunRequest) (RunHandle, error)
func (k *Kernel) GetRun(ctx context.Context, ref domain.RunRef) (domain.RunSnapshot, error)

type RunHandle interface {
    Ref() domain.RunRef
    Events() event.Stream
    Wait(context.Context) (domain.RunResult, error)
    Cancel() bool
}

// domain
type RunRef struct {
    SessionID string
    RunID string
}

// store
type Store interface {
    BeginRun(context.Context, domain.RunSnapshot) (domain.SessionSnapshot, domain.RunSnapshot, error)
    CommitRun(context.Context, Commit) (domain.RunSnapshot, error)
    LoadRun(context.Context, domain.RunRef) (domain.RunSnapshot, error)
    LoadSession(context.Context, string) (domain.SessionSnapshot, error)
    AbortRun(context.Context, domain.RunRef) error
}
type Commit struct {
    ExpectedRunRevision uint64
    Next domain.RunSnapshot
}

// model
type Model interface {
    Stream(context.Context, Request) (Stream, error)
}
type Stream interface {
    Next(context.Context) (Event, error)
    Close() error
}

// tool
type Registry interface {
    Resolve(string) (domain.ToolDefinition, Executor, bool)
}
type Executor interface {
    Execute(context.Context, domain.ToolCall) (string, error)
}

// event
type Stream interface {
    Next(context.Context) (Event, error)
    Close() error
}
```

The complete Run identity is the pair (`SessionID`, `RunID`); `SessionID` identifies the aggregate within a Store, and `RunID` is unique only within that Session. Use `domain.RunRef` as the canonical complete identity, with these exact field rules:

- `RunSnapshot.Ref` and `RunResult.Ref` are required `RunRef` fields, replacing separate `SessionID`/`RunID` identity fields. `RunHandle.Ref()` returns the same complete reference. `Store.LoadRun`, `Store.AbortRun` and `Kernel.GetRun` accept `domain.RunRef`.
- `Event.Ref` and `RunFailureNotice.Ref` are required `RunRef` fields. `RunFailureNotice.AfterMessageID` must identify a message in the same Run named by `Ref`, never a message from an earlier Run in the Session.
- `model.Request.Ref` is required and identifies the current Run plus its enclosing Session. Its history may contain messages from earlier Runs in that same Session.
- `RunError.Ref` replaces its standalone `RunID` and is populated once a Run identity exists. It may be the zero value for pre-admission errors, before a Run has been assigned.
- `Message` deliberately retains its existing `RunID` field and does **not** gain a `Ref`. A Message is a scoped value, not an independently addressable resource: in `SessionSnapshot.History`, `SessionSnapshot.ID` plus each message's `RunID` identifies its Run; in `model.Request.History`, `model.Request.Ref.SessionID` plus each message's `RunID` does the same. In a `RunSnapshot.Transcript`, the enclosing `RunSnapshot.Ref` supplies the complete scope and every message's `RunID` must equal `Ref.RunID`. When a Message is emitted in an Event, `Event.Ref` supplies its complete identity. Any future API that exposes a detached Message must carry an explicit enclosing `RunRef` rather than silently treating `RunID` as globally unique.
- `SessionSnapshot.ActiveRunID` remains a `RunID` scoped by `SessionSnapshot.ID`. `Step` remains scoped to its enclosing Run; `ToolCall` remains scoped to its originating model Step. Pre-admission errors may have no complete Ref. Synthesized system messages must not invent persisted message identity.

This makes independently consumed Run-addressed values unambiguous without redundantly storing `SessionID` in every transcript message. Keep one source of identity per scope; do not introduce competing IDs, ID encoding/routing or a global Run allocator.

Host composition (illustrative; the model and registry arguments are supplied by the application, not concrete providers in core):

```go
import (
    "context"

    "github.com/rynvaro/axiom"
    "github.com/rynvaro/axiom/domain"
    "github.com/rynvaro/axiom/model"
    "github.com/rynvaro/axiom/store/memory"
    "github.com/rynvaro/axiom/tool"
)

func build(m model.Model, tools tool.Registry) (*axiom.Kernel, error) {
    return axiom.NewKernel(m, tools, memory.New())
}

func start(ctx context.Context, k *axiom.Kernel, req domain.RunRequest) (axiom.RunHandle, error) {
    return k.Start(ctx, req)
}
```

Custom integration is structural Go interface satisfaction, not a plugin loader. An external package's compile-time checks and representative methods would look like:

```go
// External adapter package; databaseStore, providerModel and providerStream
// are the application's own types. Their other methods are omitted here.
var _ store.Store = (*databaseStore)(nil)
var _ model.Model = (*providerModel)(nil)
var _ model.Stream = (*providerStream)(nil)
var _ tool.Executor = echo{}

func (s *databaseStore) LoadRun(ctx context.Context, ref domain.RunRef) (domain.RunSnapshot, error) {
    return s.loadBySessionAndRun(ctx, ref.SessionID, ref.RunID)
}

func (m *providerModel) Stream(ctx context.Context, req model.Request) (model.Stream, error) {
    return m.openNormalizedStream(ctx, req)
}

type echo struct{}

func (echo) Execute(ctx context.Context, call domain.ToolCall) (string, error) {
    if err := ctx.Err(); err != nil {
        return "", err
    }
    return call.Arguments, nil
}
```

These snippets illustrate signatures, not a complete adapter or production tool. External Store implements all five methods above with the required atomicity, copy semantics and owner checks; external model produces normalized events with complete calls, cancellation and Close semantics; tool registries provide the declared definition/executor and validate schemas. No external adapter imports `internal` or needs a concrete provider implementation. No claim of executable examples until #10.

## 5. Migration inventory and sequence

The following maps all existing exported declaration families in #4; members, constants and methods move with their owner except explicitly noted. Reviewers should verify against the actual branch before implementation.

| Current root symbol(s) | Proposed owner/name |
| --- | --- |
| AgentDefinition, RunRequest, RunLimits, RunConfig, FailureHistoryPolicy and its constants | domain, same names |
| RunStatus, RunPhase, StepKind, StepStatus, MessageRole and all associated constants/methods | domain, same names |
| Step, ToolDefinition, ToolCall, ToolResult, Usage, TokenTally, UsageSummary, SessionSnapshot | domain, same names; remove SessionSnapshot.Revision; SessionSnapshot.ActiveRunID remains scoped by SessionSnapshot.ID |
| Message | domain; retain `RunID` without `Ref`, resolved by the enclosing Session scope; see the exact scope rules in §4 |
| RunSnapshot, RunResult, RunFailureNotice | domain; use required `Ref RunRef`; RunSnapshot replaces separate SessionID/RunID fields, and RunFailureNotice.AfterMessageID is scoped to its Ref |
| ErrorCode, all Error* codes, RunError, Error/Clone/Valid methods | domain; RunError replaces `RunID` with `Ref RunRef`, which may be zero only before admission |
| JSONSchemaDraft202012 | domain, alongside ToolDefinition; `ToolDefinition.Validate` checks the `$schema` dialect, so moving the constant to tool would create a domain↔tool import cycle |
| RunCommit, Store | store.Commit, store.Store |
| ModelRequest, ModelEvent, ModelEventKind, FinishReason, Model, ModelStream | model.Request (with required `Ref domain.RunRef`), model.Event, model.EventKind, model.FinishReason, model.Model, model.Stream; corresponding constants and methods move here |
| ToolRegistry, ToolExecutor, ErrToolInvariant | tool.Registry, tool.Executor, tool.ErrToolInvariant |
| Event, EventType, EventStream, ErrEventOverflow, ErrEventStreamClosed | event.Event (with required `Ref domain.RunRef`), event.Type, event.Stream, event.ErrEventOverflow, event.ErrEventStreamClosed; event constants and methods move here |
| RunHandle | axiom.RunHandle, Ref replaces ID |
| NewMemoryStore (#14, not merged) | memory.New() store.Store |
| Validate, Valid, IsTerminal, IsSuccessful, UsageSummary.Add | Remain on canonical owning types; preserve behavior |
| Private clone/validation/publication helpers | Domain value methods/private helpers, port-owned validation or reusable store publication mechanism as appropriate; no blanket export |

Approved migration order (maintainer decision recorded in Issue #15):
1. Record the selected architecture and exact names/identity signatures in an ADR and reconcile EN/ZH normative specs, architecture diagrams, AGENTS and contributing instructions. Keep the old accepted proposal historically accurate with an explicit superseding link. Do not mark proposed features implemented. Coordinate #14 before changes.
2. If moving contracts, land a focused contract migration PR from main before #14 relies on the new import paths. Coordinate the RunRef and Session revision refinement with #5; choose a single PR to own those contract changes, not two conflicting implementations. No adapter or engine expansion in that prerequisite. Update package GoDoc, contract tests, imports, README and examples. All tests should pass in each merged step.
3. Rebase/update #14 on the agreed contract layout. Build MemoryStore in its chosen package; run the already required correctness regressions, independent Session lock tests, race tests and benchmarks. Keep existing engineering principles changes, resolving overlapping docs coherently. Review before merge.
4. #6 uses model request/stream contracts and domain values; #7 uses tool ports/domain types and the existing schema subset; #8 uses event contracts and domain RunRef; #9 composes all ports from the root, with private execution package only if actual boundaries justify it. #10 exercises the public imports as a host. Do not start incompatible parallel contract moves.

No permanent root aliases unless a real compatibility consumer justifies them. The current pre-release project may make documented breaking contract changes; a later stable API requires an explicit compatibility policy. Verify import graph with `go list -deps ./...`, package builds, external-package compile checks, required gofmt/vet/test/race/build, and the existing #5 benchmarks. No source checks are claimed for this documentation proposal.

## 6. Non-goals and review decisions

No migration, new module, provider adapter, Redis/SQLite backend, memory compression, distributed recovery, multi-agent scheduling, or new dependency in this design PR. No production-readiness guarantee. No speculative interface added merely to make the directory tree appear clean. The existing runtime semantics (failure history, cancellation, event ordering, tool validation and execution bounds) remain unless an explicitly accepted contract refinement changes them.

Review questions:
- D1: Is the shared execution domain cohesive enough to justify its own public package, or does A/B give simpler actual ownership? Is `domain` the right name?
- D2: Do the focused store/model/tool/event ports provide meaningful extension boundaries? In particular, are model/tool justified as separate public packages now, even though the engine is currently their only in-repository importer? Is the root facade minimal and usable?
- D3: Does the proposed graph hold for real imports, clone/validation/history rules and externally implemented adapters? Propose a smaller coherent helper surface if needed.
- D4: Is the RunRef field migration and removal of Session revision complete, without duplicate identity or ambiguity? Confirm exact names and API signatures before implementation.
- D5: Which focused PR lands shared contracts first, and how does #14 rebase without losing its already-approved correctness requirements? Which changes are genuinely deferred to #6–#9?

The contributor should implement against this accepted baseline, not treat the illustrative tree as a mandate to create speculative packages. The maintainer decision and implementation authorization are recorded in Issue #15; PR #16 merged the bilingual proposal document but did not itself authorize source migration. This proposal is the accepted package-architecture baseline for the implementation sequence. Revisit a boundary only when concrete code or integration evidence exposes a problem, and record that focused change through an Issue/PR.
