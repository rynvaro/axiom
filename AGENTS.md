# Axiom contributor instructions

These rules apply to humans and coding agents throughout this repository. English is canonical; maintain complete and semantically equivalent Simplified Chinese translations of bilingual project documentation.

## Before changing anything

Read [architecture](docs/architecture.md), [execution specification](docs/spec.md) and [roadmap](docs/roadmap.md). Check the assigned issue and actual repository state. Axiom uses Apache-2.0. Read [CONTRIBUTING.md](CONTRIBUTING.md) for the issue/branch/PR workflow. Follow the accepted [Go engineering decision](docs/decisions/0001-go.md). Source/package layout follows the accepted proposal 0002 (docs/proposals/0002-package-architecture.md) and the [implemented package boundaries](docs/architecture.md#2-layers-and-dependency-direction): domain, store, model, tool, event, the root axiom package, and the private internal/execution and internal/nilcheck packages. Review public package boundaries before changing them. Do not create source/build files outside an authorized implementation issue. Do not change the license or publish releases without maintainer approval.

## Engineering principles

- Axiom is a production-oriented, embeddable execution kernel, not a demo or proof of concept. An early version limits feature scope, not the quality of the mechanisms it implements. Design for correctness, isolation, reliability, resource bounds, maintainability and real integration; state unsupported operational guarantees explicitly. Do not claim production readiness merely because these principles are adopted.
- **Eliminate complexity through design rather than adding code to manage complexity that could have been avoided.** Revisit identity, ownership, transaction boundaries and dependency direction when a design creates unnecessary coordination, duplicated state or corrective branches. Prefer a coherent root-cause correction over accumulating patches. Record trade-offs; do not replace avoidable complexity with speculative abstractions or unmeasured optimization.
- Keep logical components cohesive. Within one Go package, prefer component-prefixed implementation and test filenames (for example, `store_memory.go` and `store_memory_test.go`); separate substantial reusable logic by responsibility. Do not create packages or directories merely for appearance. Review actual import boundaries before splitting packages.

## Architectural rules

- Keep Axiom an independent, embeddable execution kernel. No business logic, UI, HTTP/SSE server, MCP client, RAG, memory database or multi-agent scheduler in core.
- Kernel owns its contracts; concrete adapters depend on them. The application composes dependencies. Avoid circular dependencies.
- Root `axiom` owns the public Kernel API and canonical RunHandle interface, dependency composition and host-facing error mapping. Keep cohesive Run admission and execution mechanisms in `internal/execution`; it must not import root or concrete adapters. Root and execution may import the focused public domain and ports; `domain` imports only the standard library. Do not duplicate public interfaces or expose mutable execution state merely to bridge packages.
- `internal/nilcheck` is a standard-library-only leaf for typed-nil detection shared by root, execution and tool registration. Keep validation and error policy with each caller. Do not turn this leaf into a general-purpose utils/common package. Examples model external consumers and must use only public packages, not private execution or helper packages.
- Prefer mechanisms over policies. Add a kernel primitive only when an actual use case cannot be handled externally through existing boundaries.
- Avoid speculative interfaces, dynamic plugins, global mutable state and unnecessary dependencies.
- Treat models and tools as untrusted. Validate complete tool calls; reject unregistered/disallowed tools. Do not grant implicit execution authority or log secrets.
- Respect terminal state, bounded execution, cancellation, session isolation and event semantics. Do not claim persistence, replay or exactly-once execution without explicit implementation and tests.

## Coding conventions

- Use English for source-code identifiers, comments, GoDoc, developer-facing error messages and log messages. Preserve user-supplied content, localized product content and protocol-defined literals where required.
- Document exported packages, types, functions and methods using idiomatic Go documentation comments; begin declaration comments with the declared name where appropriate.
- Explain intent, invariants, concurrency constraints and non-obvious behavior instead of restating code.
- Use English by default for commit messages, issues and pull requests. English documentation is canonical; maintain Simplified Chinese translations where applicable.
- Follow idiomatic Go conventions and format code with gofmt.
- Run the required local verification checks in ADR 0001 before requesting review; report actual results. GitHub Actions is not part of the project workflow. Do not add GitHub Actions workflows without a new maintainer decision.

## Bilingual documentation

- New design proposals and ADRs default to English only. A translation is optional unless the maintainer explicitly requests one. Existing bilingual document pairs, including historical proposals and ADRs, remain intact and subject to the synchronization rules below. Keep established bilingual reader-facing and normative documents (README, architecture, vision, specification, roadmap, and plans) synchronized; reflect accepted contract changes in the applicable bilingual specification rather than requiring a translation of every design discussion.
- English is the canonical version; in case of ambiguity, refer to English. The Simplified Chinese version must be a complete translation, not an abridged review summary.
- For paired documentation, preserve section structure, technical details, decisions and trade-offs, requirements, examples, code blocks and interface signatures, diagrams and acceptance criteria. Translate prose and diagram labels as appropriate; do not change technical meaning or omit edge cases. Shared diagrams and identical code blocks may be reused.
- Update both language versions in the same PR whenever their corresponding content changes. Keep cross-language links accurate. Do not silently omit information.
- If a translation must temporarily lag, mark it explicitly in the affected document, identify the missing sections or source revision, and record the exception for maintainer review. Complete the translation before merge unless the maintainer explicitly approves the exception.
- Check section correspondence, technical meaning and code/example parity during review.

## Implementation workflow (after approval)

1. Work on one scoped issue. Check its dependencies and claim it before starting. Create a separate branch (or worktree), identify affected contracts and expected behavior. All changes must go through a pull request after this policy is adopted; do not push directly to main.
2. If a public contract or architecture boundary changes, propose the design update before implementing it.
3. Write deterministic tests with fake model/tool dependencies; no API keys or live network required for unit tests. Keep package-local tests beside their implementation; keep the authoritative public Kernel behavioral suite in `tests/integration/kernel/` (`package kernel_test`), importing only public packages. Organize tests by the boundary they verify, not the location of implementation files. Add internal tests for genuinely private invariants and shared mechanisms where useful.
4. Make the smallest coherent change. Run the required Go verification commands in the engineering decision once the project is initialized.
5. Update both documentation languages for changed behavior according to the bilingual documentation rules. Mark planned versus implemented features accurately.
6. Open a PR referencing the issue (use `Closes #N` only when the PR fully resolves it); summarize changes, tests actually run, limitations and compatibility impact. Do not self-merge without maintainer authorization, merge unrelated changes or silently expand scope. The maintainer reviews the PR and local verification evidence before merging.

## Review checklist

- Does this belong inside the kernel?
- Does the design eliminate avoidable complexity at its source, and are its correctness and operational limitations explicit?
- Does it preserve dependency direction and state invariants?
- Do package imports follow the standing rules (domain imports only the standard library; the kernel never imports adapters)?
- Are cancellation, failures, limits and streaming edge cases tested?
- Are secrets protected and side effects explicit?
- Are docs, examples and actual behavior consistent?

When requirements are ambiguous, state assumptions and seek a decision for architecture-changing choices. Do not silently change the language, toolchain, license, or promise a public API guarantee or production policy.
