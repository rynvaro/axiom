package kernel_test

import (
	"context"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/model"
	"github.com/rynvaro/axiom/store/memory"
)

func TestModelProtocolErrorFromStream(t *testing.T) {
	cases := map[string]error{
		"direct":  model.ErrProtocol,
		"wrapped": fmt.Errorf("adapter diagnosis: %w", model.ErrProtocol),
	}
	for name, err := range cases {
		t.Run(name, func(t *testing.T) {
			mem := memory.New()
			executor := newScriptedExecutor(nil)
			registry := newScriptedRegistry()
			registry.add("calculator", calculatorDef(), executor)
			kernel := mustKernel(t, newFailingScriptedModel(err), registry, mem)

			handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "hi"))
			result := waitResult(t, handle)
			if result.Status != domain.RunStatusFailed || result.Failure == nil || result.Failure.Code != domain.ErrorProtocol {
				t.Fatalf("Run result = %+v, want failed with protocol_error", result)
			}
			if result.Failure.Message != "model protocol violation" {
				t.Errorf("Run failure message = %q, want the fixed safe message", result.Failure.Message)
			}
			// The attempt counts, but no usage is reported.
			if result.Usage.ModelInvocations != 1 || result.Usage.Input.KnownSum != 0 || result.Usage.Input.ReportedInvocations != 0 || result.Usage.Output.KnownSum != 0 || result.Usage.Output.ReportedInvocations != 0 {
				t.Errorf("usage = %+v, want 1 invocation with unknown usage", result.Usage)
			}
			if executor.CallCount() != 0 {
				t.Errorf("executor calls = %d, want 0 (a failed Stream never reaches tools)", executor.CallCount())
			}
			if result.Final != nil {
				t.Errorf("final message = %+v, want nil (no response was produced)", result.Final)
			}
			// The protocol error names the Run; the step's copy
			// additionally carries the step identity.
			snap, err := kernel.GetRun(context.Background(), handle.Ref())
			if err != nil {
				t.Fatalf("GetRun should not fail: %v", err)
			}
			if len(snap.Steps) != 1 {
				t.Fatalf("GetRun steps = %+v, want one model step", snap.Steps)
			}
			step := snap.Steps[0]
			if result.Failure.Ref != handle.Ref() {
				t.Errorf("Run failure = %+v, want Ref %v", result.Failure, handle.Ref())
			}
			if step.Failure == nil || step.Failure.Code != domain.ErrorProtocol || step.Failure.Message != "model protocol violation" || step.Failure.Ref != handle.Ref() || step.Failure.StepID != step.ID {
				t.Errorf("model step failure = %+v, want the correlated protocol_error with Ref %v and StepID %q", step.Failure, handle.Ref(), step.ID)
			}
			if len(snap.Transcript) != 1 {
				t.Errorf("transcript has %d messages, want 1 (nothing was committed)", len(snap.Transcript))
			}
		})
	}
}

func TestModelProtocolErrorFromNext(t *testing.T) {
	cases := map[string][]scriptStep{
		"direct": {
			scriptErrorStep(model.ErrProtocol),
		},
		"wrapped": {
			scriptErrorStep(fmt.Errorf("adapter diagnosis: %w", model.ErrProtocol)),
		},
		"after provisional text delta": {
			scriptTextDelta("partial"),
			scriptErrorStep(model.ErrProtocol),
		},
		"after provisional tool-call fragments": {
			scriptCallStart("call-1", "calculator"),
			scriptArgsDelta("call-1", `{"a":1}`),
			scriptErrorStep(model.ErrProtocol),
		},
	}
	for name, script := range cases {
		t.Run(name, func(t *testing.T) {
			mem := memory.New()
			executor := newScriptedExecutor(nil)
			registry := newScriptedRegistry()
			registry.add("calculator", calculatorDef(), executor)
			kernel := mustKernel(t, newScriptedModel(script), registry, mem)

			handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "hi"))
			result := waitResult(t, handle)
			if result.Status != domain.RunStatusFailed || result.Failure == nil || result.Failure.Code != domain.ErrorProtocol {
				t.Fatalf("Run result = %+v, want failed with protocol_error", result)
			}
			if result.Failure.Message != "model protocol violation" {
				t.Errorf("Run failure message = %q, want the fixed safe message", result.Failure.Message)
			}
			// The attempt counts, but no usage is reported.
			if result.Usage.ModelInvocations != 1 || result.Usage.Input.KnownSum != 0 || result.Usage.Input.ReportedInvocations != 0 {
				t.Errorf("usage = %+v, want 1 invocation with unknown usage", result.Usage)
			}
			if executor.CallCount() != 0 {
				t.Errorf("executor calls = %d, want 0 (a malformed response never reaches tools)", executor.CallCount())
			}
			if result.Final != nil {
				t.Errorf("final message = %+v, want nil (the partial response was never committed)", result.Final)
			}
			snap, err := kernel.GetRun(context.Background(), handle.Ref())
			if err != nil {
				t.Fatalf("GetRun should not fail: %v", err)
			}
			if len(snap.Steps) != 1 {
				t.Fatalf("GetRun steps = %+v, want one model step", snap.Steps)
			}
			step := snap.Steps[0]
			if step.Failure == nil || step.Failure.Code != domain.ErrorProtocol || step.Failure.Message != "model protocol violation" || step.Failure.Ref != handle.Ref() || step.Failure.StepID != step.ID {
				t.Errorf("model step failure = %+v, want the correlated protocol_error with Ref %v and StepID %q", step.Failure, handle.Ref(), step.ID)
			}
			if len(snap.Transcript) != 1 {
				t.Errorf("transcript has %d messages, want 1 (the partial response was never committed)", len(snap.Transcript))
			}
		})
	}
}

// errorStream returns one error from Next, then io.EOF, and counts
// Close calls, so tests can prove the engine releases the stream on
// the failing read path.
type errorStream struct {
	mu         sync.Mutex
	err        error
	done       bool
	closeCalls int
}

func (s *errorStream) Next(ctx context.Context) (model.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return model.Event{}, io.EOF
	}
	s.done = true
	return model.Event{}, s.err
}

func (s *errorStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeCalls++
	return nil
}

func (s *errorStream) CloseCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closeCalls
}

type errorStreamModel struct {
	stream *errorStream
}

func (m *errorStreamModel) Stream(ctx context.Context, request model.Request) (model.Stream, error) {
	return m.stream, nil
}

func TestModelProtocolErrorStreamIsClosedAfterNextError(t *testing.T) {
	mem := memory.New()
	stream := &errorStream{err: model.ErrProtocol}
	kernel := mustKernel(t, &errorStreamModel{stream: stream}, newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed || result.Failure == nil || result.Failure.Code != domain.ErrorProtocol {
		t.Fatalf("Run result = %+v, want failed with protocol_error", result)
	}
	if stream.CloseCalls() != 1 {
		t.Errorf("stream Close calls = %d, want 1 (the failing read path releases the stream)", stream.CloseCalls())
	}
}

func TestModelProtocolErrorEOFPrecedence(t *testing.T) {
	mem := memory.New()
	kernel := mustKernel(t,
		newScriptedModel([]scriptStep{
			scriptErrorStep(fmt.Errorf("truncated: %w: %w", io.EOF, model.ErrProtocol)),
		}),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed || result.Failure == nil || result.Failure.Code != domain.ErrorProtocol {
		t.Fatalf("Run result = %+v, want failed with protocol_error", result)
	}
	// An error matching both EOF and the sentinel keeps the
	// genuine premature EOF diagnostic.
	if result.Failure.Message != "model stream ended before completed" {
		t.Errorf("Run failure message = %q, want the EOF diagnostic", result.Failure.Message)
	}
}

func TestArbitraryRunErrorFromModelRemainsModelError(t *testing.T) {
	cases := map[string]struct {
		model model.Model
	}{
		"Stream returns a RunError": {
			model: newFailingScriptedModel(&domain.RunError{Code: domain.ErrorInternal, Message: "adapter boom"}),
		},
		"Next returns a wrapped RunError": {
			model: newScriptedModel([]scriptStep{
				scriptErrorStep(fmt.Errorf("wrap: %w", &domain.RunError{Code: domain.ErrorInternal, Message: "adapter boom"})),
			}),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			mem := memory.New()
			kernel := mustKernel(t, tc.model, newScriptedRegistry(), mem)

			handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
			result := waitResult(t, handle)
			if result.Status != domain.RunStatusFailed || result.Failure == nil || result.Failure.Code != domain.ErrorModel {
				t.Fatalf("Run result = %+v, want failed with model_error", result)
			}
			// The adapter's error category and message do not
			// reach the host: the engine uses its fixed message.
			if result.Failure.Message != "model invocation failed" {
				t.Errorf("Run failure message = %q, want the fixed safe message", result.Failure.Message)
			}
		})
	}
}

func TestModelProtocolErrorCancellationPrecedence(t *testing.T) {
	mem := memory.New()
	gate := newScriptGate()
	kernel := mustKernel(t,
		newScriptedModel([]scriptStep{scriptGateStep(gate), scriptErrorStep(model.ErrProtocol)}),
		newScriptedRegistry(), mem)

	parent, cancelParent := context.WithCancel(context.Background())
	handle, err := kernel.Start(parent, testRequest(testAgent(), "hi"))
	if err != nil {
		t.Fatalf("Start should not fail: %v", err)
	}
	select {
	case <-gate.Entered():
	case <-time.After(testTimeout):
		t.Fatal("Run did not reach the model gate")
	}
	// Cancel while the model step is Running: the cancellation
	// must win over the sentinel error the stream would return
	// after the gate.
	cancelParent()
	gate.Release()
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCancelled || result.Failure == nil || result.Failure.Code != domain.ErrorCancelled {
		t.Fatalf("Run result = %+v, want cancelled", result)
	}
	if result.Usage.ModelInvocations != 1 {
		t.Errorf("ModelInvocations = %d, want 1 (the attempt counts)", result.Usage.ModelInvocations)
	}
}

// timeoutSentinelStream waits for its invocation context to end,
// then returns the protocol sentinel: the invocation timeout must
// win over the sentinel.
type timeoutSentinelStream struct{}

func (s *timeoutSentinelStream) Next(ctx context.Context) (model.Event, error) {
	<-ctx.Done()
	return model.Event{}, model.ErrProtocol
}

func (s *timeoutSentinelStream) Close() error { return nil }

type timeoutSentinelModel struct{}

func (m *timeoutSentinelModel) Stream(ctx context.Context, request model.Request) (model.Stream, error) {
	return &timeoutSentinelStream{}, nil
}

func TestModelProtocolErrorInvocationTimeoutPrecedence(t *testing.T) {
	mem := memory.New()
	kernel := mustKernel(t, &timeoutSentinelModel{}, newScriptedRegistry(), mem)

	req := testRequest(testAgent(), "hi")
	req.Limits = &domain.RunLimits{MaxSteps: 10, Timeout: 30 * time.Second, InvocationTimeout: 50 * time.Millisecond}
	handle := mustStart(t, kernel, req)
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed || result.Failure == nil || result.Failure.Code != domain.ErrorModel {
		t.Fatalf("Run result = %+v, want failed with model_error", result)
	}
	if result.Failure.Message != "model invocation timed out" {
		t.Errorf("Run failure message = %q, want the timeout reason", result.Failure.Message)
	}
}

func TestModelProtocolErrorPreservesEarlierUsage(t *testing.T) {
	mem := memory.New()
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) {
		return "4", nil
	})
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), executor)
	kernel := mustKernel(t,
		newScriptedModel(
			scriptToolCallsResponse(usageOf(10, 5), domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"a":2,"b":2}`}),
			[]scriptStep{scriptErrorStep(model.ErrProtocol)},
		),
		registry, mem)

	handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "add 2 and 2"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed || result.Failure == nil || result.Failure.Code != domain.ErrorProtocol {
		t.Fatalf("Run result = %+v, want failed with protocol_error", result)
	}
	if result.Failure.Message != "model protocol violation" {
		t.Errorf("Run failure message = %q, want the fixed safe message", result.Failure.Message)
	}
	// The first round's reported usage stays intact; the failed
	// second invocation counts once with unknown usage.
	if result.Usage.ModelInvocations != 2 || result.Usage.Input.KnownSum != 10 || result.Usage.Input.ReportedInvocations != 1 || result.Usage.Output.KnownSum != 5 || result.Usage.Total.KnownSum != 15 {
		t.Errorf("usage = %+v, want 2 invocations with input 10, output 5, total 15 from the first round", result.Usage)
	}
	if executor.CallCount() != 1 {
		t.Errorf("executor calls = %d, want 1 (the first round's tool executed)", executor.CallCount())
	}
}
