// Package tool is the tool port: the Registry and Executor interfaces,
// the ErrToolInvariant sentinel, the StaticRegistry implementation,
// and the strict Draft 2020-12 subset validation the Engine applies
// to every resolved allowed definition (ValidateDefinition,
// ValidateArguments, and the compile-once Prepare/PreparedValidator).
// Schema compilation and instance validation are delegated to the
// reviewed JSON Schema library santhosh-tekuri/jsonschema/v6; the
// strict JSON input boundary (malformed input, invalid UTF-8,
// duplicate object keys, trailing values, resource bounds) and the
// subset keyword allowlist stay Axiom's, and no loader is configured
// so validation stays offline. Only tools resolved through the
// registry may be executed; the model never selects an executor
// directly. See docs/proposals/0002-package-architecture.md for the
// package-boundary decision.
package tool
