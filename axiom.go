// Package axiom is a minimal, extensible execution kernel for AI agents.
//
// The kernel owns the mechanics of a single bounded agent run: model
// interaction, tool coordination, state transitions, context assembly,
// execution limits, and events. Applications and optional extensions are
// built on top of the kernel and evolve independently.
//
// This package currently contains only the package documentation. The
// domain types and public port contracts are defined in issue #4, and the
// execution engine follows in the later v0.0.1 issues. No public API is
// released yet; do not depend on the proposed interfaces in docs/spec.md.
package axiom
