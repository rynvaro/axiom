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
// currently holds the public RunHandle interface; the execution engine
// follows in issue #9, so there is still no runnable kernel or released
// stable API.
package axiom
