package tool

import (
	"context"
	"errors"

	"github.com/rynvaro/axiom/domain"
)

// Registry binds registered tool names to their definitions and
// executors. Only tools resolved through the registry may be executed;
// the model never selects an executor directly.
type Registry interface {
	// Resolve returns the definition and executor for a registered tool
	// name, or ok == false when the name is not registered. The returned
	// definition is a deep copy of the registered definition, including
	// its InputSchema bytes; the caller owns it. The registry must not
	// return an alias to its registered state.
	Resolve(name string) (domain.ToolDefinition, Executor, bool)
}

// Executor executes one validated tool call. It returns the tool
// output text on success. On error it returns a non-nil error and the
// returned text is ignored; the engine maps the error to a ToolResult,
// see the error mapping in docs/spec.md. Returning ErrToolInvariant
// signals a genuine kernel invariant failure and fails the Run; it must
// never be used for ordinary domain errors. The executor must respect
// ctx cancellation; cancellation cannot roll back an external side
// effect.
type Executor interface {
	// Execute runs the validated call and returns its output text.
	Execute(ctx context.Context, call domain.ToolCall) (string, error)
}

// ErrToolInvariant is the sentinel error for the tool executor.
// Callers must test for it with errors.Is, including through
// wrapped errors, so that adapters may add context without
// losing the signal.
var (
	// ErrToolInvariant signals a genuine kernel invariant failure from a
	// tool executor. Any host-registered executor may return it;
	// registration is the trust boundary in v0.0.1, not an additional
	// privilege or trust marker. It must be reserved for invariant
	// failures, never for ordinary domain errors, and it fails the Run
	// with ErrorInternal.
	ErrToolInvariant = errors.New("tool execution invariant violated")
)
