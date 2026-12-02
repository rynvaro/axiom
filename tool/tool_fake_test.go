// The scripted fake executor in this file is test-only support for
// the tool port (issue #7). It implements tool.Executor with a fixed
// scripted outcome, records every call it receives, and can pause
// before returning so cancellation tests can observe a blocked
// execution. It never retries or replays: one Execute call is one
// recorded invocation. The Engine owns the decision to execute, the
// serial order of calls, and the construction of ToolResults; this
// fake only supplies the executor behavior those decisions act on.

package tool_test

import (
	"context"
	"sync"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/tool"
)

// fakeGate is a deterministic synchronization barrier before an
// executor returns. The executor closes Entered when it reaches the
// gate; the test observes that and calls Release to let it proceed,
// or cancels the Execute context.
type fakeGate struct {
	entered     chan struct{}
	release     chan struct{}
	enterOnce   sync.Once
	releaseOnce sync.Once
}

func newFakeGate() *fakeGate {
	return &fakeGate{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
}

// Entered returns a channel that is closed when an execution reaches
// the gate.
func (g *fakeGate) Entered() <-chan struct{} {
	return g.entered
}

// Release lets an execution waiting at the gate proceed. It is safe
// to call before the execution arrives and more than once.
func (g *fakeGate) Release() {
	g.releaseOnce.Do(func() { close(g.release) })
}

// arrive signals that an execution has reached the gate.
func (g *fakeGate) arrive() {
	g.enterOnce.Do(func() { close(g.entered) })
}

// fakeExecutor is a scripted executor. Every Execute call records
// the call, optionally pauses at the gate until released or the
// context ends, and then returns the scripted output and error.
// A nil err is success; a non-nil err is returned with empty text,
// and the caller (the Engine) maps it to a ToolResult.
type fakeExecutor struct {
	output string
	err    error
	gate   *fakeGate

	mu    sync.Mutex
	calls []domain.ToolCall
}

// newFakeExecutor returns an executor that always returns output
// and err.
func newFakeExecutor(output string, err error) *fakeExecutor {
	return &fakeExecutor{output: output, err: err}
}

// newGatedFakeExecutor returns an executor that pauses at gate
// before returning output and err.
func newGatedFakeExecutor(output string, err error, gate *fakeGate) *fakeExecutor {
	return &fakeExecutor{output: output, err: err, gate: gate}
}

// Execute implements tool.Executor. It respects a cancelled context
// while parked at the gate, returning the context error with no
// output text.
func (f *fakeExecutor) Execute(ctx context.Context, call domain.ToolCall) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
	if f.gate != nil {
		f.gate.arrive()
		select {
		case <-f.gate.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return f.output, f.err
}

// Calls returns copies of the calls this executor received, in
// order. ToolCall holds only strings, so a struct copy is a deep
// copy.
func (f *fakeExecutor) Calls() []domain.ToolCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := make([]domain.ToolCall, len(f.calls))
	copy(calls, f.calls)
	return calls
}

// CallCount returns the number of Execute calls received.
func (f *fakeExecutor) CallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// customRegistry is a Registry implementation that returns whatever
// definition the test supplies, without validating it. It models a
// host-supplied custom Registry: the Engine must validate the
// returned definition itself instead of trusting it.
type customRegistry struct {
	definition domain.ToolDefinition
	executor   tool.Executor
}

func (r *customRegistry) Resolve(name string) (domain.ToolDefinition, tool.Executor, bool) {
	if name != r.definition.Name {
		return domain.ToolDefinition{}, nil, false
	}
	return r.definition, r.executor, true
}
