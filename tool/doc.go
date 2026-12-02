// Package tool is the tool port: the Registry and Executor interfaces,
// the ErrToolInvariant sentinel, the StaticRegistry implementation,
// and the strict Draft 2020-12 subset validation the Engine applies
// to every resolved allowed definition (ValidateDefinition and
// ValidateArguments). Only tools resolved through the registry may be
// executed; the model never selects an executor directly. See
// docs/proposals/0002-package-architecture.md for the package-boundary
// decision.
package tool
