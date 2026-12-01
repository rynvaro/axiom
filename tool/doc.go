// Package tool is the tool port: the Registry and Executor interfaces and
// the ErrToolInvariant sentinel. Only tools resolved through the registry
// may be executed; the model never selects an executor directly. See
// docs/proposals/0002-package-architecture.md for the package-boundary
// decision.
package tool
