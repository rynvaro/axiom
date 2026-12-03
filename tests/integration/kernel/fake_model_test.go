// Test-only scripted adapters for the engine tests in this package
// (issue #9). They follow the model and tool fakes' pattern but live
// here, in package kernel_test, because the engine's core case needs
// per-invocation scripts: round 1 returns tool_calls, round 2
// returns stop, which a single fixed script replayed on every Stream
// call cannot express. Nothing in this file is production code.

package kernel_test

import (
	"context"
	"io"
	"sync"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/model"
)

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

// scriptCallStart scripts one tool-call announcement with its
// declared ordinal: the zero-based logical position of the call
// within this invocation.
func scriptCallStart(id, name string, ordinal int) scriptStep {
	return scriptEventStep(model.Event{Kind: model.ModelEventToolCallStart, CallID: id, ToolName: name, Ordinal: ordinal})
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
// JSON text to split. Each call's ordinal is its position in the
// input slice. The completed event carries usage when given.
func scriptToolCallsResponse(usage *domain.Usage, calls ...domain.ToolCall) []scriptStep {
	steps := make([]scriptStep, 0, len(calls)*3+1)
	for i, call := range calls {
		steps = append(steps, scriptCallStart(call.ID, call.Name, i))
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
