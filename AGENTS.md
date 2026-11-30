# Axiom contributor instructions

These rules apply to humans and coding agents throughout this repository. English is canonical; keep Chinese translations consistent.

## Before changing anything

Read [architecture](docs/architecture.md), [execution specification](docs/spec.md) and [roadmap](docs/roadmap.md). Check the assigned issue and actual repository state. The project is currently documentation-only. Axiom uses Apache-2.0. Read [CONTRIBUTING.md](CONTRIBUTING.md) for the issue/branch/PR workflow. Follow the accepted [Go engineering decision](docs/decisions/0001-go.md). Source/package layout is deliberately undecided; propose only the minimum layout needed in #3 and review public package boundaries in #4. Do not create source/build files outside an authorized implementation issue. Do not change the license or publish releases without maintainer approval.

## Architectural rules

- Keep Axiom an independent, embeddable execution kernel. No business logic, UI, HTTP/SSE server, MCP client, RAG, memory database or multi-agent scheduler in core.
- Kernel owns its contracts; concrete adapters depend on them. The application composes dependencies. Avoid circular dependencies.
- Prefer mechanisms over policies. Add a kernel primitive only when an actual use case cannot be handled externally through existing boundaries.
- Avoid speculative interfaces, dynamic plugins, global mutable state and unnecessary dependencies.
- Treat models and tools as untrusted. Validate complete tool calls; reject unregistered/disallowed tools. Do not grant implicit execution authority or log secrets.
- Respect terminal state, bounded execution, cancellation, session isolation and event semantics. Do not claim persistence, replay or exactly-once execution without explicit implementation and tests.

## Implementation workflow (after approval)

1. Work on one scoped issue. Check its dependencies and claim it before starting. Create a separate branch (or worktree), identify affected contracts and expected behavior. Never push implementation directly to main without maintainer authorization.
2. If a public contract or architecture boundary changes, propose the design update before implementing it.
3. Write deterministic tests with fake model/tool dependencies; no API keys or live network required for unit tests.
4. Make the smallest coherent change. Run the required Go verification commands in the engineering decision once the project is initialized.
5. Update documentation and Chinese translation for changed behavior. Mark planned versus implemented features accurately.
6. Open a PR referencing the issue (use `Closes #N` only when the PR fully resolves it); summarize changes, tests actually run, limitations and compatibility impact. Do not self-merge without maintainer authorization, merge unrelated changes or silently expand scope.

## Review checklist

- Does this belong inside the kernel?
- Does it preserve dependency direction and state invariants?
- Are cancellation, failures, limits and streaming edge cases tested?
- Are secrets protected and side effects explicit?
- Are docs, examples and actual behavior consistent?

When requirements are ambiguous, state assumptions and seek a decision for architecture-changing choices. Do not silently change the language, toolchain, license, or promise a public API guarantee or production policy.
