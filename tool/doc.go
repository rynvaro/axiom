// Package tool is the tool port: the Registry and Executor interfaces,
// the ErrToolInvariant sentinel, the PublicError type for an
// executor-authorized model-visible failure message, the
// StaticRegistry implementation, and the strict Draft 2020-12 subset
// validation the Engine applies to every resolved allowed definition
// (ValidateDefinition, ValidateArguments, and the compile-once
// Prepare/PreparedValidator). Schema compilation and instance
// validation are delegated to the reviewed JSON Schema library
// santhosh-tekuri/jsonschema/v6; the strict JSON input boundary
// (malformed input, invalid UTF-8, duplicate object keys, trailing
// values, resource bounds) and the subset keyword allowlist stay
// Axiom's, and no loader is configured so validation stays offline.
// Only tools resolved through the registry may be executed; the model
// never selects an executor directly. See
// docs/proposals/0002-package-architecture.md for the package-boundary
// decision.
//
// A validated PublicError message surfaces in the failed ToolResult
// (committed transcript and steps), the tool.failed event, a
// subsequent model request when one happens, and Session history: for
// a completed Run under both Retain and Isolate, and in the valid
// retained prefix of a failed or cancelled Run under Retain when the
// failed call's batch completed before the failure point. Model
// visibility requires a later request that actually contains the
// result; no result publication is guaranteed on an unsuccessful
// Store commit. Executor authors own the safety of the message they
// authorize; validation cannot detect secrets. See
// docs/proposals/0004-public-tool-errors.md for the accepted contract.
package tool
