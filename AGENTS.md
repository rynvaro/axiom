# Axiom contributor instructions

These rules apply to humans and coding agents throughout this repository. English is canonical; keep Chinese translations consistent.

## Before changing anything

Read [architecture](docs/architecture.md), [execution specification](docs/spec.md) and [roadmap](docs/roadmap.md). Check the assigned issue and actual repository state. The project is currently documentation-only. Do not scaffold Go/Rust source, choose a license, create build files or publish releases until the maintainer approves those decisions and requests implementation.

## Architectural rules

- Keep Axiom an independent, embeddable execution kernel. No business logic, UI, HTTP/SSE server, MCP client, RAG, memory database or multi-agent scheduler in core.
- Kernel owns its contracts; concrete adapters depend on them. The application composes dependencies. Avoid circular dependencies.
- Prefer mechanisms over policies. Add a kernel primitive only when an actual use case cannot be handled externally through existing boundaries.
- Avoid speculative interfaces, dynamic plugins, global mutable state and unnecessary dependencies.
- Treat models and tools as untrusted. Validate complete tool calls; reject unregistered/disallowed tools. Do not grant implicit execution authority or log secrets.
- Respect terminal state, bounded execution, cancellation, session isolation and event semantics. Do not claim persistence, replay or exactly-once execution without explicit implementation and tests.

## Implementation workflow (after approval)

1. Work on one scoped issue. Identify affected contracts and expected behavior.
2. If a public contract or architecture boundary changes, propose the design update before implementing it.
3. Write deterministic tests with fake model/tool dependencies; no API keys or live network required for unit tests.
4. Make the smallest coherent change. Run the relevant formatter, linter and tests once the language/toolchain is selected.
5. Update documentation and Chinese translation for changed behavior. Mark planned versus implemented features accurately.
6. In the PR, summarize changes, tests run, limitations and any compatibility impact. Do not merge unrelated changes or silently expand scope.

## Review checklist

- Does this belong inside the kernel?
- Does it preserve dependency direction and state invariants?
- Are cancellation, failures, limits and streaming edge cases tested?
- Are secrets protected and side effects explicit?
- Are docs, examples and actual behavior consistent?

When requirements are ambiguous, state assumptions and seek a decision for architecture-changing choices. Do not silently choose a language, license, public API guarantee or production policy.
