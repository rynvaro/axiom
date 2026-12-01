// Package domain is the shared execution vocabulary of the Axiom kernel:
// the identity, configuration, transcript, lifecycle, usage, and error
// types, their local validation, and the value-copy methods that let
// snapshots cross a package boundary without sharing mutable state.
//
// Domain imports only the standard library. The port interfaces live in
// the store, model, tool, and event packages; the Kernel and its handle
// live in the root package. See docs/proposals/0002-package-architecture.md
// for the package-boundary decision.
package domain
