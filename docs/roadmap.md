# Roadmap

[简体中文](zh-CN/roadmap.md) · [Home](../README.md)

For long-term direction see [Vision](vision.md); for the current Kernel-focused discussion, see the [Kernel plan](plans/kernel.md). Future candidates there do not change the v0.0.1 scope.

Checked items are implemented or completed decisions, not a published release. Unchecked items and later candidates are planned. Priorities are dependency order, not delivery dates.

## Phase 0 — design baseline

- [x] Project identity, repository boundary, architecture and proposed execution specification.
- [ ] Maintainer review of the specification and unresolved decisions.
- [x] Adopt Apache-2.0.
- [x] Establish contributor workflow and issue/PR templates.
- [x] Choose Go, module path and minimum toolchain version ([ADR 0001](decisions/0001-go.md)).
- [x] Review and agree source/package layout and concrete API contracts in #3/#4.
- [x] Decide the Go package boundaries and public API organization in #15 ([proposal 0002](proposals/0002-package-architecture.md), accepted by the maintainer decision in Issue #15; PR #16 merged the proposal document).
- [x] Split implementation into small issues with tests and acceptance criteria ([v0.0.1 tracker #1](https://github.com/rynvaro/axiom/issues/1)).

## v0.0.1 — minimal runnable kernel

- [x] Domain types and in-memory store with session isolation.
- [x] State machine, lifecycle and finite execution limits (issue #9).
- [x] Normalized model stream and deterministic fake model.
- [x] Tool registry and validation.
- [x] Serial tool execution and result correlation (issue #9).
- [x] Basic ordered context construction and interrupted-turn handling (issue #9).
- [x] Ordered events and consumer backpressure policy.
- [x] Final result (issue #9).
- [x] Public API, cancellation and end-to-end offline tests (issue #10).
- [x] Minimal example; optional real model adapter outside the kernel dependency graph (issue #10).

Reviewed integration follow-ups are merged: Chat/Streaming (#42/#43), terminal publication (#45), public tool errors (#53), optional idle Session deletion (#54), and retained failure notices (#55). See the [Kernel plan](plans/kernel.md) for evidence, scope and remaining verification. Release acceptance in #1 remains open; no tag is authorized here.

**Exit gate:** an offline model → tool → model run completes, emits events, records state, and handles errors, cancellation and budgets according to the specification.

## Later — evidence-driven kernel mechanisms

Candidates, not fixed release commitments:

- Durable state/checkpoints and safe recovery (including uncertain tool side effects).
- Pause/resume and explicit control decisions for approval.
- Context transformation contracts and stronger usage/limit handling.
- Parallel tools, concurrency controls, event replay and observability integration where justified.

## Outside the kernel

MCP adapters, provider implementations, RAG, long-term memory, summarization/compression, approval UI, token pricing, web/CLI/HTTP/SSE products, scheduling and multi-agent orchestration can evolve independently. A missing generic primitive may justify a kernel change; a product requirement alone does not.

## Release policy

Start with v0.x and communicate breaking changes. Consumers pin releases. Before stabilizing v1, validate the public contracts against at least two materially different consumers. Each feature should have a concrete use case, defined boundary, tests and updated documentation.
