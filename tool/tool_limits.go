package tool

import (
	"errors"
	"fmt"
)

// Resource limits for tool schemas and arguments.
//
// The limits are explicit Axiom bounds, not the incidental limits of
// the Go version or the JSON Schema library in use: encoding/json's
// token reader caps nesting at 10,000 only from Go 1.27 (Go 1.26 has
// no cap), and the validator's own exponent handling is an
// undocumented library behavior. Fixing the bounds here makes the
// contract deterministic across Go and library versions.
//
// The values are generous against what v0.0.1 tools carry. A tool
// schema is a small hand-written JSON Schema (a large one is a few
// kilobytes); a single tool call's arguments are one JSON object
// (a call carrying a long text payload is on the order of a hundred
// kilobytes). Nesting in real schemas and arguments stays below a
// few dozen levels, and no real tool number needs an exponent beyond
// a few hundred — 1e308, the largest finite float64, is well inside
// the bound. The limits are internal constants, not configuration:
// there is no public knob for them, and the Engine maps a limit
// failure to a resource-limit outcome, not to a validation mismatch.
const (
	// maxSchemaSize is the largest accepted tool definition input
	// schema, in bytes.
	maxSchemaSize = 64 * 1024
	// maxArgumentsSize is the largest accepted tool call arguments
	// JSON, in bytes.
	maxArgumentsSize = 1 * 1024 * 1024
	// maxJSONDepth is the largest accepted nesting depth of a JSON
	// value in a tool schema or arguments object. The root value is
	// depth 1.
	maxJSONDepth = 1000
	// maxNumberExponent is the largest accepted absolute exponent of
	// a JSON number literal in a tool schema or arguments object.
	// A literal beyond it is rejected as a resource-limit failure,
	// not as a type mismatch: the value is unrepresentable within
	// the bound, not the wrong kind.
	maxNumberExponent = 1000
)

// ErrResourceLimit is the sentinel for a resource-limit failure: a
// tool schema or arguments value that exceeds one of the bounds in
// this file. Callers must test for it with errors.Is, including
// through wrapping, so the Engine can distinguish a limit failure
// from a validation mismatch. The error message names the bound and
// its value; it never carries input-derived content.
var ErrResourceLimit = errors.New("tool: resource limit exceeded")

// checkSize returns ErrResourceLimit when data exceeds limit. what
// names the input (a schema or arguments), so the failure says which
// bound was hit without echoing the input itself.
func checkSize(data []byte, limit int, what string) error {
	if len(data) > limit {
		return fmt.Errorf("%w: %s exceeds %d bytes", ErrResourceLimit, what, limit)
	}
	return nil
}
