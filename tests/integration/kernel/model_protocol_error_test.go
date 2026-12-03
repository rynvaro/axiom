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
			if result.Usage.ModelInvocations != 1 || result.Usage.Input.KnownSum != 0 || result.Usage.Input.ReportedInvocations != 0 || result.Usage.Output.KnownSum != 0 || result.Usage.Output.ReportedInvocations != 0 || result.Usage.Total.KnownSum != 0 || result.Usage.Total.ReportedInvocations != 0 {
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
			scriptCallStart("call-1", "calculator", 0),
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
			if result.Usage.ModelInvocations != 1 || result.Usage.Input.KnownSum != 0 || result.Usage.Input.ReportedInvocations != 0 || result.Usage.Output.KnownSum != 0 || result.Usage.Output.ReportedInvocations != 0 || result.Usage.Total.KnownSum != 0 || result.Usage.Total.ReportedInvocations != 0 {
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

// sentinelAfterTermination is a model whose chosen boundary returns
// model.ErrProtocol only after the invocation context has ended, so a
// test can prove context precedence wins over a sentinel that
// genuinely arrives while the context is terminated. The same type
// serves as both model and stream: for the "stream" boundary, Stream
// itself waits and returns the sentinel; for the "next" boundary,
// Stream returns the fake as its stream and Next waits and returns
// the sentinel. The entered and returned channels prove the targeted
// boundary was reached and the sentinel was actually returned, and
// Close is counted so stream cleanup can be asserted.
type sentinelAfterTermination struct {
	boundary   string
	entered    chan struct{}
	returned   chan struct{}
	once       sync.Once
	mu         sync.Mutex
	closeCalls int
}

func newSentinelAfterTermination(boundary string) *sentinelAfterTermination {
	return &sentinelAfterTermination{
		boundary: boundary,
		entered:  make(chan struct{}),
		returned: make(chan struct{}),
	}
}

func (m *sentinelAfterTermination) Stream(ctx context.Context, request model.Request) (model.Stream, error) {
	if m.boundary == "stream" {
		close(m.entered)
		<-ctx.Done()
		close(m.returned)
		return nil, model.ErrProtocol
	}
	return m, nil
}

func (m *sentinelAfterTermination) Next(ctx context.Context) (model.Event, error) {
	m.once.Do(func() { close(m.entered) })
	<-ctx.Done()
	close(m.returned)
	return model.Event{}, model.ErrProtocol
}

func (m *sentinelAfterTermination) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closeCalls++
	return nil
}

func (m *sentinelAfterTermination) CloseCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closeCalls
}

func TestModelProtocolErrorContextPrecedence(t *testing.T) {
	// Each case drives one termination (Run cancellation, parent
	// deadline, Run timeout, invocation-only timeout) against one
	// model boundary (Stream or Next). The fake returns the sentinel
	// only after the invocation context has ended, so the test
	// proves context precedence wins over a sentinel that genuinely
	// arrives while the context is terminated. No sleeps order the
	// steps: entry and return are signaled, and terminations fire
	// on their own timers or an explicit cancel.
	cases := []struct {
		name       string
		boundary   string
		terminate  string
		wantStatus domain.RunStatus
		wantCode   domain.ErrorCode
		wantMsg    string
	}{
		{"stream/cancel", "stream", "cancel", domain.RunStatusCancelled, domain.ErrorCancelled, "run cancelled"},
		{"next/cancel", "next", "cancel", domain.RunStatusCancelled, domain.ErrorCancelled, "run cancelled"},
		{"stream/parent-deadline", "stream", "parent-deadline", domain.RunStatusFailed, domain.ErrorLimitExceeded, "run deadline exceeded"},
		{"next/parent-deadline", "next", "parent-deadline", domain.RunStatusFailed, domain.ErrorLimitExceeded, "run deadline exceeded"},
		{"stream/run-timeout", "stream", "run-timeout", domain.RunStatusFailed, domain.ErrorLimitExceeded, "run deadline exceeded"},
		{"next/run-timeout", "next", "run-timeout", domain.RunStatusFailed, domain.ErrorLimitExceeded, "run deadline exceeded"},
		{"stream/invocation-timeout", "stream", "invocation-timeout", domain.RunStatusFailed, domain.ErrorModel, "model invocation timed out"},
		{"next/invocation-timeout", "next", "invocation-timeout", domain.RunStatusFailed, domain.ErrorModel, "model invocation timed out"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mem := memory.New()
			fake := newSentinelAfterTermination(tc.boundary)
			kernel := mustKernel(t, fake, newScriptedRegistry(), mem)

			req := testRequest(testAgent(), "hi")
			parent := context.Background()
			var cancel context.CancelFunc
			switch tc.terminate {
			case "cancel":
				parent, cancel = context.WithCancel(context.Background())
				t.Cleanup(cancel)
			case "parent-deadline":
				parent, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
				t.Cleanup(cancel)
			case "run-timeout":
				req.Limits = &domain.RunLimits{MaxSteps: 10, Timeout: 50 * time.Millisecond}
			case "invocation-timeout":
				req.Limits = &domain.RunLimits{MaxSteps: 10, Timeout: 30 * time.Second, InvocationTimeout: 50 * time.Millisecond}
			}
			handle, err := kernel.Start(parent, req)
			if err != nil {
				t.Fatalf("Start should not fail: %v", err)
			}
			// Wait for the fake to reach the targeted boundary.
			select {
			case <-fake.entered:
			case <-time.After(testTimeout):
				t.Fatal("Run did not reach the model boundary")
			}
			// For cancellation, end the context now; the other
			// terminations fire on their own timers.
			if tc.terminate == "cancel" {
				cancel()
			}
			// Wait for the fake to actually return the sentinel:
			// the test must prove the boundary was reached with
			// the context ended, not merely that the Run ended.
			select {
			case <-fake.returned:
			case <-time.After(testTimeout):
				t.Fatal("fake did not return the sentinel")
			}
			result := waitResult(t, handle)
			if result.Status != tc.wantStatus || result.Failure == nil || result.Failure.Code != tc.wantCode {
				t.Fatalf("Run result = %+v, want %v with %v", result, tc.wantStatus, tc.wantCode)
			}
			if result.Failure.Message != tc.wantMsg {
				t.Errorf("Run failure message = %q, want %q", result.Failure.Message, tc.wantMsg)
			}
			// The attempt counts once with unknown usage, even
			// though the sentinel arrived.
			if result.Usage.ModelInvocations != 1 || result.Usage.Input.KnownSum != 0 || result.Usage.Input.ReportedInvocations != 0 || result.Usage.Output.KnownSum != 0 || result.Usage.Output.ReportedInvocations != 0 || result.Usage.Total.KnownSum != 0 || result.Usage.Total.ReportedInvocations != 0 {
				t.Errorf("usage = %+v, want 1 invocation with unknown usage", result.Usage)
			}
			// A stream acquired for the Next boundary is released;
			// the Stream boundary acquires no stream.
			if tc.boundary == "next" {
				if fake.CloseCalls() != 1 {
					t.Errorf("stream Close calls = %d, want 1", fake.CloseCalls())
				}
			} else if fake.CloseCalls() != 0 {
				t.Errorf("stream Close calls = %d, want 0 (no stream was acquired)", fake.CloseCalls())
			}
		})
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
	if result.Usage.ModelInvocations != 2 || result.Usage.Input.KnownSum != 10 || result.Usage.Input.ReportedInvocations != 1 || result.Usage.Output.KnownSum != 5 || result.Usage.Output.ReportedInvocations != 1 || result.Usage.Total.KnownSum != 15 || result.Usage.Total.ReportedInvocations != 1 {
		t.Errorf("usage = %+v, want 2 invocations with input 10, output 5, total 15 from the first round", result.Usage)
	}
	if executor.CallCount() != 1 {
		t.Errorf("executor calls = %d, want 1 (the first round's tool executed)", executor.CallCount())
	}
}
