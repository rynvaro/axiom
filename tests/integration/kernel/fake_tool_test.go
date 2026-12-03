package kernel_test

import (
	"bytes"
	"context"
	"sync"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/tool"
)

// scriptedExecutor is a deterministic scripted executor. It records
// every call and answers each one with handle, or with an empty
// success when handle is nil. When gate is set, Execute parks at the
// gate until the test releases it or the passed context ends.
type scriptedExecutor struct {
	mu     sync.Mutex
	calls  []domain.ToolCall
	handle func(call domain.ToolCall) (string, error)
	gate   *scriptGate
}

func newScriptedExecutor(handle func(call domain.ToolCall) (string, error)) *scriptedExecutor {
	return &scriptedExecutor{handle: handle}
}

// setGate parks Execute at the gate until it is released or the
// invocation context ends. It must be called before the Run starts.
func (e *scriptedExecutor) setGate(gate *scriptGate) {
	e.gate = gate
}

// Execute implements tool.Executor.
func (e *scriptedExecutor) Execute(ctx context.Context, call domain.ToolCall) (string, error) {
	e.mu.Lock()
	e.calls = append(e.calls, call)
	e.mu.Unlock()
	if e.gate != nil {
		e.gate.arrive()
		select {
		case <-e.gate.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if e.handle != nil {
		return e.handle(call)
	}
	return "", nil
}

// Calls returns copies of the calls this executor received, in order.
func (e *scriptedExecutor) Calls() []domain.ToolCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	calls := make([]domain.ToolCall, len(e.calls))
	copy(calls, e.calls)
	return calls
}

// CallCount returns the number of calls received.
func (e *scriptedExecutor) CallCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.calls)
}

// scriptedRegistry is a deterministic in-memory Registry backed by
// a map. Resolve returns a deep copy of the registered definition,
// so the caller owns it; the executor is the live handle.
type scriptedRegistry struct {
	mu      sync.Mutex
	entries map[string]registryEntry
}

type registryEntry struct {
	def      domain.ToolDefinition
	executor tool.Executor
}

func newScriptedRegistry() *scriptedRegistry {
	return &scriptedRegistry{entries: make(map[string]registryEntry)}
}

// add registers def under name with executor. The name and the
// definition's Name may differ on purpose: that is how tests model
// a misbehaving custom Registry.
func (r *scriptedRegistry) add(name string, def domain.ToolDefinition, executor tool.Executor) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries[name] = registryEntry{def: def, executor: executor}
}

// Resolve implements tool.Registry.
func (r *scriptedRegistry) Resolve(name string) (domain.ToolDefinition, tool.Executor, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.entries[name]
	if !ok {
		return domain.ToolDefinition{}, nil, false
	}
	def := entry.def
	def.InputSchema = bytes.Clone(def.InputSchema)
	return def, entry.executor, true
}
