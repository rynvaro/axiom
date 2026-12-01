// Package store is the persistence port for Sessions and Runs: the Store
// interface, the Commit envelope, and TerminalHistory, the shared pure
// terminal-publication rule. The in-memory implementation is in the
// store/memory subpackage (issue #5); durable transaction semantics are
// deferred. See docs/proposals/0002-package-architecture.md for the
// package-boundary decision.
package store
