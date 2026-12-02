package tool_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/tool"
)

func TestStaticRegistryRegisterAndResolve(t *testing.T) {
	registry := tool.NewStaticRegistry()
	executor := newFakeExecutor("4", nil)
	def := calculatorDef(`{"type": "object", "properties": {"a": {"type": "number"}}, "required": ["a"]}`)
	if err := registry.Register(def, executor); err != nil {
		t.Fatalf("Register should not fail: %v", err)
	}
	resolved, resolvedExecutor, ok := registry.Resolve("calculator")
	if !ok {
		t.Fatal("Resolve should find the registered tool")
	}
	if resolved.Name != "calculator" || string(resolved.InputSchema) != `{"type": "object", "properties": {"a": {"type": "number"}}, "required": ["a"]}` {
		t.Errorf("resolved definition = %+v, want the registered definition", resolved)
	}
	if resolvedExecutor != executor {
		t.Error("Resolve should return the live executor")
	}
	// The resolved executor runs the call and records it.
	call := domain.ToolCall{ID: "c1", Name: "calculator", Arguments: `{"a": 2}`}
	output, err := resolvedExecutor.Execute(context.Background(), call)
	if err != nil {
		t.Fatalf("Execute should not fail: %v", err)
	}
	if output != "4" {
		t.Errorf("Execute output = %q, want %q", output, "4")
	}
	if got := executor.Calls(); len(got) != 1 || got[0] != call {
		t.Errorf("executor calls = %+v, want [%+v]", got, call)
	}
}

func TestStaticRegistryResolveUnknown(t *testing.T) {
	registry := tool.NewStaticRegistry()
	if _, _, ok := registry.Resolve("missing"); ok {
		t.Error("Resolve should report ok == false for an unknown name")
	}
}

func TestStaticRegistryDuplicateRejected(t *testing.T) {
	registry := tool.NewStaticRegistry()
	def := calculatorDef(`{"type": "object"}`)
	if err := registry.Register(def, newFakeExecutor("ok", nil)); err != nil {
		t.Fatalf("first Register should not fail: %v", err)
	}
	if err := registry.Register(def, newFakeExecutor("ok", nil)); err == nil {
		t.Error("duplicate Register should fail")
	}
	// The original registration still resolves to the first executor.
	_, executor, ok := registry.Resolve("calculator")
	if !ok {
		t.Fatal("original registration should still resolve")
	}
	if output, err := executor.Execute(context.Background(), domain.ToolCall{ID: "c1", Name: "calculator", Arguments: `{}`}); err != nil || output != "ok" {
		t.Errorf("original executor should still serve: output %q err %v", output, err)
	}
}

func TestStaticRegistryInvalidRejected(t *testing.T) {
	cases := []struct {
		name     string
		def      domain.ToolDefinition
		executor tool.Executor
	}{
		{"nil executor", calculatorDef(`{"type": "object"}`), nil},
		{"empty name", domain.ToolDefinition{Name: "", InputSchema: []byte(`{"type": "object"}`)}, newFakeExecutor("ok", nil)},
		{"invalid schema", calculatorDef(`{"type": "object", "$ref": "#/$defs/x"}`), newFakeExecutor("ok", nil)},
		{"duplicate key in schema", calculatorDef(`{"type": "object", "type": "object"}`), newFakeExecutor("ok", nil)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			registry := tool.NewStaticRegistry()
			if err := registry.Register(c.def, c.executor); err == nil {
				t.Error("Register should fail")
			}
			if _, _, ok := registry.Resolve(c.def.Name); ok {
				t.Error("a rejected registration must not resolve")
			}
		})
	}
}

func TestStaticRegistryDefinitionIsCopied(t *testing.T) {
	registry := tool.NewStaticRegistry()
	schema := []byte(`{"type": "object"}`)
	def := domain.ToolDefinition{Name: "calculator", InputSchema: schema}
	if err := registry.Register(def, newFakeExecutor("ok", nil)); err != nil {
		t.Fatalf("Register should not fail: %v", err)
	}
	// Mutating the caller's schema bytes after registration must not
	// affect the registry.
	schema[0] = 'X'
	resolved, _, ok := registry.Resolve("calculator")
	if !ok {
		t.Fatal("Resolve should find the registered tool")
	}
	if string(resolved.InputSchema) != `{"type": "object"}` {
		t.Errorf("resolved schema = %q, want the original", resolved.InputSchema)
	}
	// Mutating a resolved copy must not affect the registry either.
	resolved.InputSchema[0] = 'Y'
	again, _, ok := registry.Resolve("calculator")
	if !ok {
		t.Fatal("Resolve should find the registered tool")
	}
	if string(again.InputSchema) != `{"type": "object"}` {
		t.Errorf("resolved schema after mutation = %q, want the original", again.InputSchema)
	}
}

func TestStaticRegistryConcurrentResolve(t *testing.T) {
	registry := tool.NewStaticRegistry()
	if err := registry.Register(calculatorDef(`{"type": "object"}`), newFakeExecutor("ok", nil)); err != nil {
		t.Fatalf("Register should not fail: %v", err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if _, _, ok := registry.Resolve("calculator"); !ok {
					t.Error("concurrent Resolve should find the registered tool")
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestExecutorOrdinaryErrorIsRecoverable(t *testing.T) {
	// An ordinary executor error is a recoverable tool failure: the
	// call was invoked exactly once, the returned text is empty on
	// error, and the error is not the invariant sentinel.
	cause := errors.New("calculator exploded")
	executor := newFakeExecutor("", cause)
	output, err := executor.Execute(context.Background(), domain.ToolCall{ID: "c1", Name: "calculator", Arguments: `{}`})
	if err == nil {
		t.Fatal("Execute should fail")
	}
	if output != "" {
		t.Errorf("error output = %q, want empty", output)
	}
	if !errors.Is(err, cause) {
		t.Errorf("error = %v, want the scripted error", err)
	}
	if errors.Is(err, tool.ErrToolInvariant) {
		t.Error("an ordinary error must not be the invariant sentinel")
	}
	if executor.CallCount() != 1 {
		t.Errorf("executor call count = %d, want 1", executor.CallCount())
	}
}

func TestExecutorInvariantErrorIsDetectable(t *testing.T) {
	// A genuine invariant failure is identifiable with errors.Is,
	// including when the adapter wraps it with context.
	wrapped := fmt.Errorf("adapter context: %w", tool.ErrToolInvariant)
	executor := newFakeExecutor("", wrapped)
	_, err := executor.Execute(context.Background(), domain.ToolCall{ID: "c1", Name: "calculator", Arguments: `{}`})
	if !errors.Is(err, tool.ErrToolInvariant) {
		t.Errorf("error = %v, want the invariant sentinel through wrapping", err)
	}
}

func TestExecutorCancellationPropagated(t *testing.T) {
	// Cancellation of a blocked execution is propagated by the
	// caller: the Execute call returns the context error, the call
	// was recorded exactly once, and nothing retries it.
	gate := newFakeGate()
	executor := newGatedFakeExecutor("late", nil, gate)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := executor.Execute(ctx, domain.ToolCall{ID: "c1", Name: "calculator", Arguments: `{}`})
		done <- err
	}()
	select {
	case <-gate.Entered():
	case <-time.After(5 * time.Second):
		t.Fatal("execution never reached the gate")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Execute error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled Execute did not return")
	}
	if executor.CallCount() != 1 {
		t.Errorf("executor call count = %d, want 1: no retry", executor.CallCount())
	}
}

func TestExecutorSerialOrder(t *testing.T) {
	// Calls reach the executor one at a time, in the order they were
	// made: the serial execution the Engine relies on. No call is
	// retried or reordered.
	executor := newFakeExecutor("ok", nil)
	for i := 0; i < 3; i++ {
		call := domain.ToolCall{ID: fmt.Sprintf("c%d", i), Name: "calculator", Arguments: `{}`}
		if _, err := executor.Execute(context.Background(), call); err != nil {
			t.Fatalf("Execute should not fail: %v", err)
		}
	}
	calls := executor.Calls()
	if len(calls) != 3 {
		t.Fatalf("executor calls = %d, want 3", len(calls))
	}
	for i, call := range calls {
		if call.ID != fmt.Sprintf("c%d", i) {
			t.Errorf("call %d = %q, want in order", i, call.ID)
		}
	}
}

func TestRejectedCallDoesNotInvokeExecutor(t *testing.T) {
	// The Engine validates before executing: an invalid-arguments
	// call is rejected by ValidateArguments, and the executor is
	// never invoked for it. The executor's invocation count stays
	// zero, and the Engine can still build one correlated result
	// from the validation error (that construction is #9's job).
	registry := tool.NewStaticRegistry()
	executor := newFakeExecutor("ok", nil)
	def := calculatorDef(`{"type": "object", "properties": {"a": {"type": "number"}}, "required": ["a"]}`)
	if err := registry.Register(def, executor); err != nil {
		t.Fatalf("Register should not fail: %v", err)
	}
	resolved, _, ok := registry.Resolve("calculator")
	if !ok {
		t.Fatal("Resolve should find the registered tool")
	}
	call := domain.ToolCall{ID: "c1", Name: "calculator", Arguments: `{"a": "not a number"}`}
	if err := tool.ValidateArguments(resolved, call.Arguments); err == nil {
		t.Fatal("ValidateArguments should reject the call")
	}
	// The Engine does not call Execute for a rejected call.
	if executor.CallCount() != 0 {
		t.Errorf("executor call count = %d, want 0", executor.CallCount())
	}
}

func TestStaticRegistryTypedNilExecutorRejected(t *testing.T) {
	// A typed-nil executor (a nil *fakeExecutor stored in the
	// Executor interface) must be rejected at registration, the
	// same as a nil interface: the plain == nil check does not
	// catch it, and the failure would otherwise surface only at
	// the first call. No binding is installed.
	registry := tool.NewStaticRegistry()
	def := calculatorDef(`{"type": "object"}`)
	var nilExecutor *fakeExecutor
	if err := registry.Register(def, nilExecutor); err == nil {
		t.Fatal("Register should reject a typed-nil executor")
	}
	if _, _, ok := registry.Resolve("calculator"); ok {
		t.Error("a rejected registration must not resolve")
	}
	// A non-nil executor of the same concrete type still registers.
	if err := registry.Register(def, newFakeExecutor("ok", nil)); err != nil {
		t.Fatalf("Register should accept a non-nil executor: %v", err)
	}
}

func TestStaticRegistryZeroValueUsable(t *testing.T) {
	// The exported zero value works without NewStaticRegistry:
	// the map is initialized lazily on first Register, and Resolve
	// on an empty registry reports ok == false.
	var registry tool.StaticRegistry
	if _, _, ok := registry.Resolve("calculator"); ok {
		t.Error("Resolve on an empty zero-value registry should report ok == false")
	}
	def := calculatorDef(`{"type": "object"}`)
	if err := registry.Register(def, newFakeExecutor("ok", nil)); err != nil {
		t.Fatalf("Register on a zero-value registry should not fail: %v", err)
	}
	if _, _, ok := registry.Resolve("calculator"); !ok {
		t.Error("Resolve should find the registered tool")
	}
}

func TestStaticRegistryConcurrentRegisterAndResolve(t *testing.T) {
	// Concurrent Register of distinct names and concurrent Resolve
	// are safe: every registration lands exactly once, and every
	// Resolve finds its tool. Run with -race.
	registry := tool.NewStaticRegistry()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("tool-%d", i)
			def := domain.ToolDefinition{Name: name, InputSchema: []byte(`{"type": "object"}`)}
			if err := registry.Register(def, newFakeExecutor("ok", nil)); err != nil {
				t.Errorf("concurrent Register(%s) should not fail: %v", name, err)
				return
			}
			for j := 0; j < 20; j++ {
				if _, _, ok := registry.Resolve(name); !ok {
					t.Errorf("concurrent Resolve(%s) should find the registered tool", name)
					return
				}
			}
		}(i)
	}
	wg.Wait()
	for i := 0; i < 8; i++ {
		if _, _, ok := registry.Resolve(fmt.Sprintf("tool-%d", i)); !ok {
			t.Errorf("tool-%d should resolve after concurrent registration", i)
		}
	}
}
