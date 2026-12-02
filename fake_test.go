// Test-only scripted adapters for the engine tests in this package
// (issue #9). They follow the model and tool fakes' pattern but live
// here, in package axiom_test, because the engine's core case needs
// per-invocation scripts: round 1 returns tool_calls, round 2
// returns stop, which a single fixed script replayed on every Stream
// call cannot express. Nothing in this file is production code.

package axiom_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/rynvaro/axiom"
	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/model"
	"github.com/rynvaro/axiom/store"
	"github.com/rynvaro/axiom/tool"
)

// testTimeout bounds waits that must complete promptly. It is a
// failure bound, not a timing assumption: a correct Run resolves
// immediately, and the bound only keeps a hung Run from hanging the
// suite until the global test timeout.
const testTimeout = 10 * time.Second

// scriptGate is a deterministic synchronization barrier between two
// scripted events. The stream or executor closes Entered when it
// reaches the gate; the test observes that and calls Release to let
// it proceed. Release is safe to call before arrival and more than
// once.
type scriptGate struct {
	entered     chan struct{}
	release     chan struct{}
	enterOnce   sync.Once
	releaseOnce sync.Once
}

func newScriptGate() *scriptGate {
	return &scriptGate{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
}

// Entered returns a channel closed when the scripted adapter reaches
// the gate.
func (g *scriptGate) Entered() <-chan struct{} {
	return g.entered
}

// Release lets an adapter waiting at the gate proceed.
func (g *scriptGate) Release() {
	g.releaseOnce.Do(func() { close(g.release) })
}

func (g *scriptGate) arrive() {
	g.enterOnce.Do(func() { close(g.entered) })
}

type scriptStepKind int

const (
	// scriptStepInvalid is the zero value: a step with no kind set.
	// A zero scriptStep is a test-authoring bug and panics in Next.
	scriptStepInvalid scriptStepKind = iota
	scriptStepEvent
	scriptStepError
	scriptStepGate
)

// scriptStep is one scripted step of a fake stream: emit an event,
// return an error, or pause at a gate until the test releases it.
type scriptStep struct {
	kind  scriptStepKind
	event model.Event
	err   error
	gate  *scriptGate
}

// scriptEventStep scripts one event to emit, returned verbatim.
func scriptEventStep(ev model.Event) scriptStep {
	return scriptStep{kind: scriptStepEvent, event: ev}
}

// scriptErrorStep scripts one error to return from Next, with no
// usable event. An error step ends the stream: later Next calls
// return io.EOF.
func scriptErrorStep(err error) scriptStep {
	return scriptStep{kind: scriptStepError, err: err}
}

// scriptGateStep scripts a pause: Next blocks at the gate until the
// test releases it or the Next context ends.
func scriptGateStep(gate *scriptGate) scriptStep {
	return scriptStep{kind: scriptStepGate, gate: gate}
}

// scriptTextDelta scripts one text fragment.
func scriptTextDelta(text string) scriptStep {
	return scriptEventStep(model.Event{Kind: model.ModelEventTextDelta, TextDelta: text})
}

// scriptCallStart scripts one tool-call announcement.
func scriptCallStart(id, name string) scriptStep {
	return scriptEventStep(model.Event{Kind: model.ModelEventToolCallStart, CallID: id, ToolName: name})
}

// scriptArgsDelta scripts one fragment of a call's JSON arguments.
func scriptArgsDelta(id, fragment string) scriptStep {
	return scriptEventStep(model.Event{Kind: model.ModelEventToolArgumentsDelta, CallID: id, ArgumentsDelta: fragment})
}

// scriptCompleted scripts the terminal event of one invocation.
func scriptCompleted(reason model.FinishReason, usage *domain.Usage) scriptStep {
	return scriptEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: reason, Usage: usage})
}

// scriptStopResponse scripts a complete stop round: one text delta
// and the completed event.
func scriptStopResponse(text string, usage *domain.Usage) []scriptStep {
	return []scriptStep{
		scriptTextDelta(text),
		scriptCompleted(model.FinishReasonStop, usage),
	}
}

// scriptToolCallsResponse scripts a complete tool_calls round for
// the given calls, in declared order. Each call's arguments are
// emitted in two fragments, so assembly by CallID is exercised.
// The calls carry their IDs and names; Arguments holds the complete
// JSON text to split. The completed event carries usage when given.
func scriptToolCallsResponse(usage *domain.Usage, calls ...domain.ToolCall) []scriptStep {
	steps := make([]scriptStep, 0, len(calls)*3+1)
	for _, call := range calls {
		steps = append(steps, scriptCallStart(call.ID, call.Name))
		half := len(call.Arguments) / 2
		steps = append(steps, scriptArgsDelta(call.ID, call.Arguments[:half]))
		steps = append(steps, scriptArgsDelta(call.ID, call.Arguments[half:]))
	}
	return append(steps, scriptCompleted(model.FinishReasonToolCalls, usage))
}

// scriptedModel is a deterministic scripted model with
// per-invocation scripts: each Stream call consumes the next script
// in the queue. It records a deep copy of every request it receives,
// so tests can assert what the engine asked for. It also records
// the context each Stream call received, so tests can assert the
// lifetime context the engine handed out.
type scriptedModel struct {
	mu         sync.Mutex
	scripts    [][]scriptStep
	requests   []model.Request
	streamCtxs []context.Context
	streamErr  error
}

// newScriptedModel returns a model that consumes one script per
// Stream call, in order. A Stream call with no script left gets an
// empty script: its Next returns io.EOF immediately.
func newScriptedModel(scripts ...[]scriptStep) *scriptedModel {
	return &scriptedModel{scripts: scripts}
}

// newFailingScriptedModel returns a model whose Stream always fails
// with err before any event.
func newFailingScriptedModel(err error) *scriptedModel {
	return &scriptedModel{streamErr: err}
}

// Stream implements model.Model. It respects a cancelled context and
// returns streamErr, if set, before any event.
func (m *scriptedModel) Stream(ctx context.Context, request model.Request) (model.Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.streamErr != nil {
		return nil, m.streamErr
	}
	recorded := copyScriptRequest(request)
	m.mu.Lock()
	m.requests = append(m.requests, recorded)
	m.streamCtxs = append(m.streamCtxs, ctx)
	var script []scriptStep
	if len(m.scripts) > 0 {
		script, m.scripts = m.scripts[0], m.scripts[1:]
	}
	m.mu.Unlock()
	owned := make([]scriptStep, len(script))
	copy(owned, script)
	return &scriptedStream{script: owned, closeCh: make(chan struct{})}, nil
}

// Requests returns deep copies of the requests this fake received,
// in call order.
func (m *scriptedModel) Requests() []model.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	requests := make([]model.Request, len(m.requests))
	for i, req := range m.requests {
		requests[i] = copyScriptRequest(req)
	}
	return requests
}

// StreamCalls returns the number of Stream calls received.
func (m *scriptedModel) StreamCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.requests)
}

// StreamContexts returns the contexts the Stream calls received, in
// call order.
func (m *scriptedModel) StreamContexts() []context.Context {
	m.mu.Lock()
	defer m.mu.Unlock()
	ctxs := make([]context.Context, len(m.streamCtxs))
	copy(ctxs, m.streamCtxs)
	return ctxs
}

// scriptedStream is a deterministic scripted stream. It emits its
// script in order and returns a deep copy of each scripted event.
// After a completed event, an error step, or the end of the script,
// Next returns io.EOF. A completed event ends the stream even when
// the script has further steps. A cancelled gate wait consumes the
// gate step; the next Next call continues at the following step.
// Close wakes a Next parked at a gate with io.EOF. Next is not safe
// for concurrent use; the engine consumes serially.
type scriptedStream struct {
	script []scriptStep

	closeCh   chan struct{}
	closeOnce sync.Once

	mu     sync.Mutex
	pos    int
	done   bool
	closed bool
}

// Next implements model.Stream.
func (s *scriptedStream) Next(ctx context.Context) (model.Event, error) {
	if err := ctx.Err(); err != nil {
		return model.Event{}, err
	}
	s.mu.Lock()
	if s.done || s.closed || s.pos >= len(s.script) {
		s.done = true
		s.mu.Unlock()
		return model.Event{}, io.EOF
	}
	step := s.script[s.pos]
	s.pos++
	s.mu.Unlock()

	switch step.kind {
	case scriptStepEvent:
		event := copyScriptEvent(step.event)
		if event.Kind == model.ModelEventCompleted {
			s.mu.Lock()
			s.done = true
			s.mu.Unlock()
		}
		return event, nil
	case scriptStepError:
		s.mu.Lock()
		s.done = true
		s.mu.Unlock()
		return model.Event{}, step.err
	case scriptStepGate:
		step.gate.arrive()
		select {
		case <-step.gate.release:
		case <-ctx.Done():
			return model.Event{}, ctx.Err()
		case <-s.closeCh:
			return model.Event{}, io.EOF
		}
		return s.Next(ctx)
	default:
		panic("axiom: scripted model script contains a step with no kind")
	}
}

// Close implements model.Stream. It is idempotent, returns nil, and
// never blocks on a Next parked at a gate.
func (s *scriptedStream) Close() error {
	s.closeOnce.Do(func() { close(s.closeCh) })
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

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

// cancelOnBeginRunStore decorates a store.Store: after a successful
// BeginRun it cancels cancel. The Run goroutine therefore observes
// the cancellation before it can enter Running: this is the
// deterministic admission boundary for cancellation-before-start
// tests, replacing a racy immediate Cancel after Start.
type cancelOnBeginRunStore struct {
	store.Store
	cancel context.CancelFunc
}

// BeginRun implements store.Store.
func (s *cancelOnBeginRunStore) BeginRun(ctx context.Context, initial domain.RunSnapshot) (domain.SessionSnapshot, domain.RunSnapshot, error) {
	session, admitted, err := s.Store.BeginRun(ctx, initial)
	if err == nil {
		s.cancel()
	}
	return session, admitted, err
}

// failingStore decorates a store.Store and fails selected operations
// with a plain error, so tests can exercise the engine's storage
// failure paths. A plain error (not a *domain.RunError) also proves
// the engine maps untyped Store errors to a fixed storage error.
type failingStore struct {
	store.Store

	mu              sync.Mutex
	failCommitRun   func(n int, change store.Commit) bool
	failAbortRun    bool
	commitRuns      int
	terminalCommits int
	abortRuns       int
	gateTerminal    *scriptGate
}

// newFailingStore wraps base with failure controls off.
func newFailingStore(base store.Store) *failingStore {
	return &failingStore{Store: base}
}

// CommitRun implements store.Store, failing when failCommitRun says so.
func (s *failingStore) CommitRun(ctx context.Context, change store.Commit) (domain.RunSnapshot, error) {
	s.mu.Lock()
	s.commitRuns++
	n := s.commitRuns
	fail := s.failCommitRun != nil && s.failCommitRun(n, change)
	var gate *scriptGate
	if change.Next.Status.IsTerminal() {
		s.terminalCommits++
		// One-shot: only the first terminal commit waits at the
		// gate, so a retried terminal commit cannot hang the test.
		gate = s.gateTerminal
		s.gateTerminal = nil
	}
	s.mu.Unlock()
	if gate != nil {
		gate.arrive()
		select {
		case <-gate.release:
		case <-ctx.Done():
			return domain.RunSnapshot{}, ctx.Err()
		}
	}
	if fail {
		return domain.RunSnapshot{}, errors.New("store: fake commit failure")
	}
	return s.Store.CommitRun(ctx, change)
}

// AbortRun implements store.Store, failing when failAbortRun is set.
func (s *failingStore) AbortRun(ctx context.Context, ref domain.RunRef) error {
	s.mu.Lock()
	s.abortRuns++
	fail := s.failAbortRun
	s.mu.Unlock()
	if fail {
		return errors.New("store: fake abort failure")
	}
	return s.Store.AbortRun(ctx, ref)
}

// CommitRuns returns the number of CommitRun calls received.
func (s *failingStore) CommitRuns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commitRuns
}

// AbortRuns returns the number of AbortRun calls received.
func (s *failingStore) AbortRuns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.abortRuns
}

// failNthCommitRun fails exactly the nth CommitRun call.
func (s *failingStore) failNthCommitRun(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failCommitRun = func(call int, change store.Commit) bool { return call == n }
}

// TerminalCommits returns the number of CommitRun calls whose next
// snapshot is terminal.
func (s *failingStore) TerminalCommits() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.terminalCommits
}

// failTerminalCommits fails every CommitRun whose next snapshot is
// terminal.
func (s *failingStore) failTerminalCommits() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failCommitRun = func(call int, change store.Commit) bool { return change.Next.Status.IsTerminal() }
}

// failFirstTerminalCommit fails only the first CommitRun whose next
// snapshot is terminal. Later terminal commits succeed: this is how
// tests prove a failed final commit does not trigger a second
// terminal write.
func (s *failingStore) failFirstTerminalCommit() {
	s.mu.Lock()
	defer s.mu.Unlock()
	failed := false
	s.failCommitRun = func(call int, change store.Commit) bool {
		if !change.Next.Status.IsTerminal() || failed {
			return false
		}
		failed = true
		return true
	}
}

// failFirstToolResultCommit fails only the first CommitRun whose next
// transcript contains a tool message: the outcome commit of the
// first tool result. Later commits succeed.
func (s *failingStore) failFirstToolResultCommit() {
	s.mu.Lock()
	defer s.mu.Unlock()
	failed := false
	s.failCommitRun = func(call int, change store.Commit) bool {
		if failed {
			return false
		}
		for _, msg := range change.Next.Transcript {
			if msg.Role == domain.MessageRoleTool {
				failed = true
				return true
			}
		}
		return false
	}
}

// setTerminalGate parks the first terminal CommitRun at gate until
// the test releases it or its context ends. It must be called
// before the Run starts.
func (s *failingStore) setTerminalGate(gate *scriptGate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gateTerminal = gate
}

// testAgent returns an agent definition for tests: one agent with
// the given allowed tools, a 30s Run timeout, and a 10-step budget.
func testAgent(tools ...string) domain.AgentDefinition {
	return domain.AgentDefinition{
		ID:           "agent-1",
		Instructions: "You are a test agent.",
		ModelRef:     "fake-model",
		AllowedTools: tools,
		DefaultLimits: domain.RunLimits{
			MaxSteps: 10,
			Timeout:  30 * time.Second,
		},
	}
}

// toolDef returns a valid minimal tool definition for name: an
// object schema with no properties, so any JSON object is a valid
// argument.
func toolDef(name string) domain.ToolDefinition {
	return domain.ToolDefinition{
		Name:        name,
		Description: "Test tool " + name + ".",
		InputSchema: []byte(`{"type":"object"}`),
	}
}

// calculatorDef returns the calculator tool definition: two
// required numbers a and b.
func calculatorDef() domain.ToolDefinition {
	return domain.ToolDefinition{
		Name:        "calculator",
		Description: "Adds two numbers.",
		InputSchema: []byte(`{"type":"object","properties":{"a":{"type":"number"},"b":{"type":"number"}},"required":["a","b"]}`),
	}
}

// testRequest returns a RunRequest for session s1 with the given
// agent and input.
func testRequest(agent domain.AgentDefinition, input string) domain.RunRequest {
	return domain.RunRequest{SessionID: "s1", Agent: agent, Input: input}
}

// mustKernel builds a Kernel or fails the test.
func mustKernel(t *testing.T, m model.Model, reg tool.Registry, s store.Store) *axiom.Kernel {
	t.Helper()
	kernel, err := axiom.NewKernel(m, reg, s)
	if err != nil {
		t.Fatalf("NewKernel should not fail: %v", err)
	}
	return kernel
}

// mustStart starts a Run or fails the test.
func mustStart(t *testing.T, kernel *axiom.Kernel, req domain.RunRequest) axiom.RunHandle {
	t.Helper()
	handle, err := kernel.Start(context.Background(), req)
	if err != nil {
		t.Fatalf("Start should not fail: %v", err)
	}
	return handle
}

// waitResult waits for a Run's terminal result, bounded so a hung
// Run fails the test locally instead of hanging the suite.
func waitResult(t *testing.T, handle axiom.RunHandle) domain.RunResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	result, err := handle.Wait(ctx)
	if err != nil {
		t.Fatalf("Wait should return the terminal result: %v", err)
	}
	return result
}

// drainEvents reads a Run's event stream until it ends, bounded so
// a missing terminal event fails the test locally. It returns the
// events in order and the terminal read error (io.EOF after normal
// terminal delivery, ErrEventOverflow, or ErrEventStreamClosed).
func drainEvents(t *testing.T, handle axiom.RunHandle) ([]event.Event, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	var events []event.Event
	for {
		ev, err := handle.Events().Next(ctx)
		if err != nil {
			return events, err
		}
		events = append(events, ev)
		// The terminal event marks exhaustion: the stream yields
		// io.EOF after it, so stop here.
		switch ev.Type {
		case event.EventRunCompleted, event.EventRunFailed, event.EventRunCancelled:
			return events, nil
		}
	}
}

// eventTypes returns the types of events in order, for assertions.
func eventTypes(events []event.Event) []event.Type {
	types := make([]event.Type, len(events))
	for i, ev := range events {
		types[i] = ev.Type
	}
	return types
}

func int64ptr(n int64) *int64 { return &n }

// usageOf builds a Usage reporting the given input and output token
// counts.
func usageOf(in, out int64) *domain.Usage {
	// The fake model reports all three dimensions consistently,
	// so the total is the sum of input and output.
	return &domain.Usage{InputTokens: int64ptr(in), OutputTokens: int64ptr(out), TotalTokens: int64ptr(in + out)}
}

// copyScriptEvent returns an independent copy of ev, preserving the
// distinction between unknown usage (nil) and reported usage.
func copyScriptEvent(ev model.Event) model.Event {
	ev.Usage = copyScriptUsage(ev.Usage)
	return ev
}

func copyScriptUsage(u *domain.Usage) *domain.Usage {
	if u == nil {
		return nil
	}
	copied := *u
	if u.InputTokens != nil {
		v := *u.InputTokens
		copied.InputTokens = &v
	}
	if u.OutputTokens != nil {
		v := *u.OutputTokens
		copied.OutputTokens = &v
	}
	if u.TotalTokens != nil {
		v := *u.TotalTokens
		copied.TotalTokens = &v
	}
	return &copied
}

// copyScriptRequest returns an independent copy of req: messages,
// tools, and failure notices are copied, including nested byte
// slices and error pointers.
func copyScriptRequest(req model.Request) model.Request {
	if req.Messages != nil {
		messages := make([]domain.Message, len(req.Messages))
		for i, msg := range req.Messages {
			messages[i] = copyScriptMessage(msg)
		}
		req.Messages = messages
	}
	if req.Tools != nil {
		tools := make([]domain.ToolDefinition, len(req.Tools))
		for i, def := range req.Tools {
			tools[i] = copyScriptToolDefinition(def)
		}
		req.Tools = tools
	}
	if req.FailureNotices != nil {
		notices := make([]domain.RunFailureNotice, len(req.FailureNotices))
		for i, notice := range req.FailureNotices {
			notices[i] = copyScriptNotice(notice)
		}
		req.FailureNotices = notices
	}
	return req
}

func copyScriptMessage(msg domain.Message) domain.Message {
	if msg.ToolCalls != nil {
		calls := make([]domain.ToolCall, len(msg.ToolCalls))
		copy(calls, msg.ToolCalls)
		msg.ToolCalls = calls
	}
	if msg.ToolResult != nil {
		result := *msg.ToolResult
		result.Failure = result.Failure.Clone()
		msg.ToolResult = &result
	}
	return msg
}

func copyScriptToolDefinition(def domain.ToolDefinition) domain.ToolDefinition {
	if def.InputSchema != nil {
		def.InputSchema = bytes.Clone(def.InputSchema)
	}
	return def
}

func copyScriptNotice(notice domain.RunFailureNotice) domain.RunFailureNotice {
	notice.Failure = notice.Failure.Clone()
	return notice
}
