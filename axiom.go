// Package axiom is a minimal, extensible execution kernel for AI agents.
//
// The kernel owns the mechanics of a single bounded agent run: model
// interaction, tool coordination, state transitions, context assembly,
// execution limits, and events. Applications and optional extensions are
// built on top of the kernel and evolve independently.
//
// This package defines the domain types and public port contracts agreed
// in issue #4 from the accepted design proposal
// (docs/proposals/0001-core-contracts.md), reconciled with the normative
// execution specification (docs/spec.md). The concrete contracts are the
// domain types in types.go, the typed errors in errors.go, and the
// interfaces in ports.go. The execution engine, in-memory store, model
// stream, and tool registry implementations follow in the later v0.0.1
// issues (#5-#9) and are deliberately not part of this package yet, so
// there is still no runnable kernel or released stable API.
package axiom
