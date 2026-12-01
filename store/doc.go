// Package store is the persistence port for Sessions and Runs: the Store
// interface and the Commit envelope. The in-memory implementation is
// issue #5; durable transaction semantics are deferred. See
// docs/proposals/0002-package-architecture.md for the package-boundary
// decision.
package store
