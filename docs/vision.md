# Axiom vision

[简体中文](zh-CN/vision.md) · [Home](../README.md) · [Roadmap](roadmap.md) · [Kernel plan](plans/kernel.md)

**Status:** Maintainer-aligned long-term direction, submitted for review. This document describes a target, not a shipped architecture or authorization to implement future modules. The current behavioral contract remains [spec.md](spec.md), with the accepted package boundary in [proposal 0002](proposals/0002-package-architecture.md).

## 1. Purpose

Axiom aims to become a kernel-first, composable Agent runtime infrastructure for Go applications. Its essential foundation is an independently embeddable execution kernel: applications should not repeatedly implement model/tool loops, conversation state, execution control, events and reliability mechanisms.

Over time, reusable adapters and runtime extensions can reduce the work required to build applications such as KubeCause and RDMA Agent. Applications should remain responsible for their domain tools, instructions, domain knowledge, business permissions, approval decisions and user experience.

A developer should be able to use only the Kernel or compose additional modules when necessary. A full runtime assembly is a convenience, not a mandatory dependency or a separate server.

## 2. Target architecture

The following diagram shows responsibility boundaries, not mandatory execution stages or a concrete Go package layout. Everything other than the existing Kernel and its current adapters is a future direction.

```mermaid
flowchart TB
    APP["Applications — KubeCause / RDMA Agent / others"]
    subgraph AX["Axiom ecosystem — logical responsibility boundaries"]
        API["Runtime API / Composition (optional)"]
        ORCH["Orchestration (optional)<br/>Manager / Planner / DAG / Scheduler / Workers"]
        EXT["Reusable runtime extensions (optional)<br/>Context policies / Memory / Recovery coordination"]
        CORE["Execution Kernel<br/>Run / Session / Model & Tool contracts / State / Events / Control"]
        AD["Adapters / Backends<br/>Model providers / MCP / Storage"]
    end
    APP --> API
    APP --> CORE
    API --> ORCH
    API --> EXT
    API --> CORE
    API --> AD
    ORCH --> CORE
    EXT --> CORE
    AD -. implements kernel-owned ports .-> CORE
```

Arrows describe logical composition and use; they are not a package-level import graph. In particular, adapters can depend on the port packages without importing the root engine. The Kernel must not import concrete adapters or higher-level runtime modules. A host can assemble the Kernel directly with selected adapters, without the Runtime API or Orchestration.

| Responsibility | Intended boundary |
| --- | --- |
| Execution Kernel | Correct execution of one bounded Run, including Session isolation, transcript and state transitions, normalized model and tool coordination, limits and events; generic control and recovery primitives when justified. |
| Adapters / Backends | Implement Kernel-owned ports for model providers, MCP tools and storage systems; handle provider-specific protocol and infrastructure details. |
| Context and Memory | Reusable history selection, summarization, retrieval and memory policies, with safe context transformation and injection mechanisms supplied by the Kernel when necessary. |
| Recovery coordination | Detect interrupted executions, arrange ownership and trigger recovery using Kernel and Store contracts. Never invent a second execution engine to reconstruct a partially completed Run. |
| Orchestration | Coordinate multiple Runs, task dependencies, planning, scheduling and concurrency. Deterministic scheduling should not require LLM decisions. |
| Runtime API / Composition | Optional convenient assembly, configuration and lifecycle management of selected modules. |
| Application | Domain instructions, tools, data, authorization, business decisions and user-facing interfaces. |

## 3. Boundary principles

- Mechanism over policy. If an extension can be implemented completely and reliably through existing public contracts, keep it outside the Kernel. If correctness requires internal state transitions, execution ownership, transaction boundaries or a precise lifecycle interception point, consider the smallest generic Kernel primitive first.
- Keep the Kernel independently usable, with acyclic source dependencies and explicit interfaces. Do not make a user import orchestration, memory services or a provider SDK merely to execute a Run.
- Eliminate avoidable complexity through design. Do not add speculative packages, abstractions, hooks or dependencies just to match a diagram.
- Distinguish logical responsibility, Go package, Go module and GitHub repository boundaries. They need not coincide.
- Prefer a coherent, modular project organization for the current development scale; defer final packaging and repository separation until actual dependency, release or maintenance needs justify it. A separate project may build on the Kernel without changing its internals. Do not pre-create directories or move existing packages solely for the future architecture.
- Limit feature scope, not reliability. Preserve the current invariants around isolation, bounded execution, cancellation, tool authorization and ownership. Never equate persistence with recovery or promise exactly-once external effects.
- Validate each extension against real consumers. Do not require every planned module to exist before trying a small real integration.

## 4. Scope and non-goals

The long-term vision includes optional reusable modules for model integration, context and memory, durable execution and recovery coordination, and multi-Run orchestration. These are directions, not a commitment to implement all of them or to ship them together.

The Kernel is not a complete Agent framework, an application, a web server, a distributed scheduling service, a knowledge database or a business-policy engine. Concrete storage and provider implementations, retrieval and summarization algorithms, approval policies, application UIs and domain tools remain outside the Kernel. A hosted platform, management console and distributed service are not current project commitments.

The initial v0.0.1 scope remains unchanged. The current root Go API and accepted package design are retained. No rename, migration, new runtime facade, public contract change or release is implied by this document.

## 5. Example of intended adoption

A future KubeCause integration can register its Kubernetes diagnostic tools, supply its instructions and knowledge, select a model adapter and Store, and call the Kernel directly or use an optional Runtime API. Axiom handles the model/tool loop, Session history, execution state and event delivery. Future context, memory and recovery extensions can be enabled as needed; KubeCause retains diagnostic policy, cluster permissions, approval decisions and its HTTP/UI layer.

This is an integration target, not an existing implementation. Start with one read-only diagnostic path rather than migrating the whole application. A materially different consumer such as RDMA Agent can later test whether the same execution mechanisms are genuinely domain-independent.

## 6. How to evolve the project

- [Vision](vision.md): relatively stable purpose, target boundaries and design principles.
- [Roadmap](roadmap.md): project-level stages and progress.
- [Kernel plan](plans/kernel.md): living, frequently updated discussion and prioritization of the current Kernel-focused work.
- [Architecture](architecture.md) and [specification](spec.md): agreed architecture and behavioral contracts; future candidates do not override them.
- [Proposals](proposals/) and [decisions](decisions/): concrete changes to public contracts, architecture or important engineering decisions, reviewed before implementation.
- GitHub Issues and PRs: bounded implementation tasks and reviewed changes.

Read the current documents before a new discussion, update the plan with agreed conclusions and remaining questions, and use proposals when a concrete contract or architectural boundary would change. Do not treat a conversation transcript as the authoritative design. The vision and plan may be reviewed and updated in documentation PRs; they do not themselves authorize every candidate feature. The immediate work remains focused on the Kernel and its necessary validation integrations.
