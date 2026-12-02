// The scripted fake model in this file is test-only support for the
// model port (issue #6). It is not a production provider adapter and
// it is not importable: Engine tests in other packages define their
// own scripted model. The fake implements model.Model and
// model.Stream exactly as the public contracts specify, and it emits
// its script verbatim: it does not validate the scripted events, so a
// malformed sequence (an undeclared call delta, a duplicate call ID,
// an inconsistent finish reason, an invalid Usage) is returned as
// scripted, for the Engine's protocol validation to reject. The
// Engine owns assembly of text and argument fragments into complete
// messages and calls, protocol validation, and the decision to
// execute tools; this fake never assembles or executes anything.

package model_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/model"
)

// fakeGate is a deterministic synchronization barrier between two
// scripted events. The stream closes Entered when it reaches the
// gate; the test observes that and calls Release to let the stream
// proceed. Release is safe to call before the stream arrives and
// more than once. A gated script is intended for a single stream: a
// second stream replaying the same script shares the gate state, so
// it sees the gate as already entered and already released.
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

// Entered returns a channel that is closed when a stream reaches the
// gate.
func (g *fakeGate) Entered() <-chan struct{} {
	return g.entered
}

// Release lets a stream waiting at the gate proceed.
func (g *fakeGate) Release() {
	g.releaseOnce.Do(func() { close(g.release) })
}

// arrive signals that a stream has reached the gate. It is
// separate from the wait itself: the stream selects on the gate
// release, its Next context, and its own close signal together in
// Next, so Close can wake a parked gate wait.
func (g *fakeGate) arrive() {
	g.enterOnce.Do(func() { close(g.entered) })
}

type fakeStepKind int

const (
	// fakeStepInvalid is the zero value: a step with no kind set.
	// A zero fakeStep is a test-authoring bug and panics in Next.
	fakeStepInvalid fakeStepKind = iota
	fakeStepEvent
	fakeStepError
	fakeStepGate
)

// fakeStep is one scripted step of a fake stream: emit an event,
// return an error, or pause at a gate until the test releases it.
type fakeStep struct {
	kind  fakeStepKind
	event model.Event
	err   error
	gate  *fakeGate
}

// fakeEventStep scripts one event to emit, returned verbatim.
func fakeEventStep(event model.Event) fakeStep {
	return fakeStep{kind: fakeStepEvent, event: event}
}

// fakeErrorStep scripts one error to return from Next, with no
// usable event. An error step ends the stream: later Next calls
// return io.EOF.
func fakeErrorStep(err error) fakeStep {
	return fakeStep{kind: fakeStepError, err: err}
}

// fakeGateStep scripts a pause: Next blocks at the gate until the
// test releases it or the Next context ends.
func fakeGateStep(gate *fakeGate) fakeStep {
	return fakeStep{kind: fakeStepGate, gate: gate}
}

// fakeModel is a deterministic scripted model. Every Stream call
// replays the same script from the start and records a deep copy of
// the request it received, so tests can assert what the Engine (or
// the test itself) asked for.
type fakeModel struct {
	script    []fakeStep
	streamErr error

	mu       sync.Mutex
	requests []model.Request
}

// newFakeModel returns a model that replays script on every Stream
// call. It takes an owned copy of the script at construction: the
// scripted events are deep copied, so mutating the caller's script
// afterwards never affects the fake. Gates are the intentional
// exception: they are shared controls, and the test holds them to
// pause and release the stream.
func newFakeModel(script []fakeStep) *fakeModel {
	owned := make([]fakeStep, len(script))
	for i, step := range script {
		owned[i] = step
		if step.kind == fakeStepEvent {
			owned[i].event = copyFakeEvent(step.event)
		}
	}
	return &fakeModel{script: owned}
}

// newFailingFakeModel returns a model whose Stream always fails with
// err before any event, modelling a transport or provider error at
// invocation time.
func newFailingFakeModel(err error) *fakeModel {
	return &fakeModel{streamErr: err}
}

// Stream implements model.Model. It respects a cancelled context and
// returns streamErr, if set, before any event. The request is deep
// copied on receipt: the fake owns its record, and the caller may
// reuse or mutate its original afterwards.
func (m *fakeModel) Stream(ctx context.Context, request model.Request) (model.Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.streamErr != nil {
		return nil, m.streamErr
	}
	recorded := copyFakeRequest(request)
	m.mu.Lock()
	m.requests = append(m.requests, recorded)
	m.mu.Unlock()
	script := make([]fakeStep, len(m.script))
	copy(script, m.script)
	return &fakeStream{script: script, closeCh: make(chan struct{})}, nil
}

// Requests returns deep copies of the requests this fake received, in
// call order. The copies are independent: mutating a returned request
// never affects the fake's record.
func (m *fakeModel) Requests() []model.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	requests := make([]model.Request, len(m.requests))
	for i, req := range m.requests {
		requests[i] = copyFakeRequest(req)
	}
	return requests
}

// fakeStream is a deterministic scripted stream. It emits its script
// in order and returns a deep copy of each scripted event, so the
// caller owns every returned event and mutating one never affects
// the script or another stream replaying it.
//
// After a completed event, an error step, or the end of the script,
// Next returns io.EOF. A completed event ends the stream even when
// the script has further steps: the adapter must not emit further
// semantic events after completed. A cancelled gate wait consumes
// the gate step; the next Next call continues at the following step.
// Close wakes a Next parked at a gate with io.EOF: that is a
// fake-specific choice, not a public model.Stream invariant, made so
// a parked read always has a deterministic cleanup path. Next is not
// safe for concurrent use; the Engine consumes serially.
type fakeStream struct {
	script []fakeStep

	// closeCh is closed by Close. It is a private close signal: a
	// Next parked at a gate selects on it alongside the gate
	// release and its context.
	closeCh   chan struct{}
	closeOnce sync.Once

	mu     sync.Mutex
	pos    int
	done   bool
	closed bool
}

// Next implements model.Stream. A non-nil error means no usable
// event was returned.
func (s *fakeStream) Next(ctx context.Context) (model.Event, error) {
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
	case fakeStepEvent:
		event := copyFakeEvent(step.event)
		if event.Kind == model.ModelEventCompleted {
			s.mu.Lock()
			s.done = true
			s.mu.Unlock()
		}
		return event, nil
	case fakeStepError:
		s.mu.Lock()
		s.done = true
		s.mu.Unlock()
		return model.Event{}, step.err
	case fakeStepGate:
		// The gate wait watches three things at once: the test
		// releasing the gate, the Next context ending, and the
		// stream being closed. Close wakes a parked wait with
		// io.EOF; a cancelled wait returns the context error.
		step.gate.arrive()
		select {
		case <-step.gate.release:
		case <-ctx.Done():
			return model.Event{}, ctx.Err()
		case <-s.closeCh:
			return model.Event{}, io.EOF
		}
		// The gate is passed: continue at the following step. A
		// cancelled or closed wait is not retried; the Engine stops
		// consuming on a context error or EOF anyway.
		return s.Next(ctx)
	default:
		// A zero step is a test-authoring bug, not a scripted
		// sequence: fail fast instead of returning a silent event.
		panic("model: fake script contains a step with no kind")
	}
}

// Close implements model.Stream. It is idempotent, returns nil, and
// never blocks on a Next parked at a gate: closing wakes a parked
// gate wait, and that Next returns io.EOF with no event. After
// Close, Next returns io.EOF.
func (s *fakeStream) Close() error {
	s.closeOnce.Do(func() { close(s.closeCh) })
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

// copyFakeEvent returns an independent copy of ev. The Usage, when
// present, is deep copied so the caller owns the reported pointers.
func copyFakeEvent(ev model.Event) model.Event {
	ev.Usage = copyFakeUsage(ev.Usage)
	return ev
}

// copyFakeUsage returns an independent copy of u, preserving the
// distinction between an unknown value (nil) and a known zero.
func copyFakeUsage(u *domain.Usage) *domain.Usage {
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

// copyFakeRequest returns an independent copy of req: messages,
// tools, and failure notices are copied, including nested byte
// slices and error pointers, so neither side shares a mutable alias
// with the other.
func copyFakeRequest(req model.Request) model.Request {
	if req.Messages != nil {
		messages := make([]domain.Message, len(req.Messages))
		for i, msg := range req.Messages {
			messages[i] = copyFakeMessage(msg)
		}
		req.Messages = messages
	}
	if req.Tools != nil {
		tools := make([]domain.ToolDefinition, len(req.Tools))
		for i, tool := range req.Tools {
			tools[i] = copyFakeToolDefinition(tool)
		}
		req.Tools = tools
	}
	if req.FailureNotices != nil {
		notices := make([]domain.RunFailureNotice, len(req.FailureNotices))
		for i, notice := range req.FailureNotices {
			notices[i] = copyFakeNotice(notice)
		}
		req.FailureNotices = notices
	}
	return req
}

func copyFakeMessage(msg domain.Message) domain.Message {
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

func copyFakeToolDefinition(tool domain.ToolDefinition) domain.ToolDefinition {
	if tool.InputSchema != nil {
		tool.InputSchema = bytes.Clone(tool.InputSchema)
	}
	return tool
}

func copyFakeNotice(notice domain.RunFailureNotice) domain.RunFailureNotice {
	notice.Failure = notice.Failure.Clone()
	return notice
}

// errFakeAdapter is the scripted adapter error used by the tests.
var errFakeAdapter = errors.New("model: fake adapter failure")
