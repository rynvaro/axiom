// Package axiom is a minimal, extensible execution kernel for AI agents.
//
// The kernel owns the mechanics of a single bounded agent run: model
// interaction, tool coordination, state transitions, context assembly,
// execution limits, and events. Applications and optional extensions are
// built on top of the kernel and evolve independently.
//
// The shared execution vocabulary lives in the domain package and the
// port interfaces in the store, model, tool, and event packages, as
// decided in docs/proposals/0002-package-architecture.md. This package
// holds the public API — Kernel with Start and GetRun and the RunHandle
// interface. The private execution engine lives in internal/execution
// (issue #26). The kernel runs offline with the injected ports; the
// API is pre-v1 and not yet a released stable API.
package axiom
