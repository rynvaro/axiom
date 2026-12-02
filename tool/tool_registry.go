package tool

import (
	"bytes"
	"fmt"
	"reflect"
	"sync"

	"github.com/rynvaro/axiom/domain"
)

// StaticRegistry is a minimal in-process registry: a fixed set of
// host-registered tools, each bound to a copied ToolDefinition and
// its live Executor. Registration is the trust boundary: a
// definition is validated at registration time (see
// ValidateDefinition) and duplicate or invalid registrations are
// rejected, so a registered tool is always valid to resolve. There
// is no dynamic plugin loading, hot reload, or remote execution;
// the host registers its tools before the Engine starts, and the
// registry never changes afterwards in normal use. Register and
// Resolve are safe for concurrent use. The zero value is usable:
// the map is initialized lazily on first Register.
type StaticRegistry struct {
	mu    sync.RWMutex
	tools map[string]registeredTool
}

type registeredTool struct {
	definition domain.ToolDefinition
	executor   Executor
}

// NewStaticRegistry returns an empty registry.
func NewStaticRegistry() *StaticRegistry {
	return &StaticRegistry{tools: make(map[string]registeredTool)}
}

// Register binds name to definition and executor. The definition is
// validated (see ValidateDefinition) and copied before it is stored,
// so the caller may reuse or mutate its original afterwards. A nil
// executor, an invalid definition, or a name that is already
// registered is rejected deterministically and registers nothing.
func (r *StaticRegistry) Register(definition domain.ToolDefinition, executor Executor) error {
	if isNilExecutor(executor) {
		return fmt.Errorf("tool: executor must not be nil")
	}
	if err := ValidateDefinition(definition); err != nil {
		return err
	}
	definition.InputSchema = bytes.Clone(definition.InputSchema)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tools == nil {
		r.tools = make(map[string]registeredTool)
	}
	if _, duplicate := r.tools[definition.Name]; duplicate {
		return fmt.Errorf("tool: tool %q is already registered", definition.Name)
	}
	r.tools[definition.Name] = registeredTool{definition: definition, executor: executor}
	return nil
}

// isNilExecutor reports whether executor is nil. A plain == nil
// check catches only a nil interface; a typed-nil executor (a nil
// *myExecutor stored in the interface) would pass it and fail later
// at the first call, so nil-capable dynamic kinds are checked with
// reflection. The check runs at admission, before any binding is
// installed.
func isNilExecutor(executor Executor) bool {
	if executor == nil {
		return true
	}
	value := reflect.ValueOf(executor)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice, reflect.UnsafePointer:
		return value.IsNil()
	default:
		return false
	}
}

// Resolve returns the definition and executor for a registered tool
// name, or ok == false when the name is not registered. The returned
// definition is a deep copy of the registered definition, including
// its InputSchema bytes; the caller owns it and mutating it never
// affects the registry. The executor is the live handle registered
// alongside it.
func (r *StaticRegistry) Resolve(name string) (domain.ToolDefinition, Executor, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	registered, ok := r.tools[name]
	if !ok {
		return domain.ToolDefinition{}, nil, false
	}
	definition := registered.definition
	definition.InputSchema = bytes.Clone(definition.InputSchema)
	return definition, registered.executor, true
}

// StaticRegistry implements Registry.
var _ Registry = (*StaticRegistry)(nil)
