package kernel_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rynvaro/axiom"
	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/store"
	"github.com/rynvaro/axiom/store/memory"
	"github.com/rynvaro/axiom/tool"
)

// runToolErrorRun starts a Run whose model issues one calculator call
// and then stops, with the executor answering via handle. It returns
// the memory store, the scripted model (for request inspection), the
// kernel, the handle, and the terminal result.
func runToolErrorRun(t *testing.T, handle func(call domain.ToolCall) (string, error), agent domain.AgentDefinition, req domain.RunRequest) (store.Store, *scriptedModel, *axiom.Kernel, axiom.RunHandle, domain.RunResult) {
	t.Helper()
	mem := memory.New()
	executor := newScriptedExecutor(handle)
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), executor)
	fake := newScriptedModel(
		scriptToolCallsResponse(nil, domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"a":2,"b":2}`}),
		scriptStopResponse("done", nil),
	)
	kernel := mustKernel(t, fake, registry, mem)
	runHandle := mustStart(t, kernel, req)
	return mem, fake, kernel, runHandle, waitResult(t, runHandle)
}

// findToolMessage returns the tool message of a snapshot, or fails
// the test when there is none.
func findToolMessage(t *testing.T, snap domain.RunSnapshot) *domain.Message {
	t.Helper()
	for i := range snap.Transcript {
		if snap.Transcript[i].Role == domain.MessageRoleTool && snap.Transcript[i].ToolResult != nil {
			return &snap.Transcript[i]
		}
	}
	t.Fatalf("snapshot transcript = %+v, want a tool message", snap.Transcript)
	return nil
}

// assertPublicToolFailure checks that the committed tool message, its
// step, and the tool.failed event all carry the same correlated
// tool_error failure with the wanted message, and that no
// tool.completed event was emitted.
func assertPublicToolFailure(t *testing.T, snap domain.RunSnapshot, events []event.Event, ref domain.RunRef, wantMessage string) {
	t.Helper()
	toolMsg := findToolMessage(t, snap)
	var toolStep *domain.Step
	for i := range snap.Steps {
		if snap.Steps[i].Kind == domain.StepKindTool {
			toolStep = &snap.Steps[i]
		}
	}
	if toolStep == nil {
		t.Fatalf("snapshot = %+v, want a tool step", snap)
	}
	failure := toolMsg.ToolResult.Failure
	if failure == nil || failure.Code != domain.ErrorTool || failure.Message != wantMessage {
		t.Fatalf("tool result failure = %+v, want tool_error %q", failure, wantMessage)
	}
	if failure.Ref != ref || failure.StepID != toolStep.ID || failure.ToolCallID != "call-1" {
		t.Errorf("tool result failure = %+v, want Ref %v, StepID %q, ToolCallID %q", failure, ref, toolStep.ID, "call-1")
	}
	if toolStep.Failure == nil || *toolStep.Failure != *failure {
		t.Errorf("tool step failure = %+v, want the same correlated tool_error", toolStep.Failure)
	}
	if toolStep.Status != domain.StepStatusFailed {
		t.Errorf("tool step status = %v, want Failed", toolStep.Status)
	}
	var failed *event.Event
	for i, ev := range events {
		if ev.Type == event.EventToolCompleted {
			t.Errorf("unexpected tool.completed event after a failed tool call")
		}
		if ev.Type == event.EventToolFailed {
			failed = &events[i]
		}
	}
	if failed == nil || failed.Failure == nil || *failed.Failure != *failure {
		t.Errorf("tool.failed event failure = %+v, want the same correlated tool_error", failed)
	}
}

func TestPublicErrorMapping(t *testing.T) {
	const generic = "tool execution failed"
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"direct valid", &tool.PublicError{Message: "file not found: report.csv"}, "file not found: report.csv"},
		{"wrapped valid", fmt.Errorf("outer boom: %w", &tool.PublicError{Message: "missing key: id"}), "missing key: id"},
		{"joined first valid", errors.Join(&tool.PublicError{Message: "first"}, &tool.PublicError{Message: "second"}), "first"},
		{"joined valid then plain", errors.Join(&tool.PublicError{Message: "only"}, errors.New("plain")), "only"},
		{"joined first invalid", errors.Join(&tool.PublicError{Message: ""}, &tool.PublicError{Message: "second"}), generic},
		{"typed nil direct", (*tool.PublicError)(nil), generic},
		{"typed nil wrapped", fmt.Errorf("wrap: %w", (*tool.PublicError)(nil)), generic},
		{"blank", &tool.PublicError{Message: ""}, generic},
		{"whitespace only", &tool.PublicError{Message: "  \t\n "}, generic},
		{"invalid UTF-8", &tool.PublicError{Message: string([]byte{0xff, 0xfe}) + "bad"}, generic},
		{"exactly 4096 bytes", &tool.PublicError{Message: strings.Repeat("a", 4096)}, strings.Repeat("a", 4096)},
		{"4097 bytes", &tool.PublicError{Message: strings.Repeat("a", 4097)}, generic},
		{"exactly 4096 bytes multibyte", &tool.PublicError{Message: strings.Repeat("é", 2048)}, strings.Repeat("é", 2048)},
		{"4097 bytes multibyte", &tool.PublicError{Message: strings.Repeat("é", 2048) + "x"}, generic},
		{"ordinary error", errors.New("executor blew up"), generic},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mem, fake, kernel, handle, result := runToolErrorRun(t,
				func(call domain.ToolCall) (string, error) {
					// Returned text must never be published on
					// failure, whatever the error is.
					return "returned success text", tc.err
				},
				testAgent("calculator"), testRequest(testAgent("calculator"), "add 2 and 2"))
			if result.Status != domain.RunStatusCompleted {
				t.Fatalf("Run status = %v, want completed (a tool failure is recoverable)", result.Status)
			}
			if result.Final == nil || result.Final.Text != "done" {
				t.Fatalf("final message = %+v, want the second round's answer", result.Final)
			}
			snap, err := kernel.GetRun(context.Background(), handle.Ref())
			if err != nil {
				t.Fatalf("GetRun should not fail: %v", err)
			}
			events, err := drainEvents(t, handle)
			if err != nil {
				t.Fatalf("drainEvents = %v", err)
			}
			assertPublicToolFailure(t, snap, events, handle.Ref(), tc.want)
			// Returned success text is never published on failure,
			// and no wrapper or cause text leaks into the message.
			toolMsg := findToolMessage(t, snap)
			if toolMsg.ToolResult.Text != "" {
				t.Errorf("tool result text = %q, want empty (returned text is discarded on failure)", toolMsg.ToolResult.Text)
			}
			for _, leaked := range []string{"returned success text", "outer boom", "blew up", "wrap:", "plain"} {
				if strings.Contains(toolMsg.ToolResult.Failure.Message, leaked) {
					t.Errorf("tool result failure message = %q, must not contain %q", toolMsg.ToolResult.Failure.Message, leaked)
				}
			}
			// The completed Run publishes its full transcript to
			// Session history under the default Isolate policy,
			// including the failed tool result.
			session, err := mem.LoadSession(context.Background(), "s1")
			if err != nil {
				t.Fatalf("LoadSession should not fail: %v", err)
			}
			if len(session.History) != 4 {
				t.Fatalf("session history has %d messages, want 4 (the full completed transcript)", len(session.History))
			}
			historyFailure := findToolMessage(t, domain.RunSnapshot{Transcript: session.History}).ToolResult.Failure
			if historyFailure == nil || historyFailure.Code != domain.ErrorTool || historyFailure.Message != tc.want {
				t.Errorf("history tool failure = %+v, want tool_error %q", historyFailure, tc.want)
			}
			// The second model request actually contains the failed
			// tool result: model visibility is conditional on a
			// subsequent invocation, and this Run made one.
			reqs := fake.Requests()
			if len(reqs) != 2 {
				t.Fatalf("model requests = %d, want 2", len(reqs))
			}
			var reqFailure *domain.RunError
			for _, msg := range reqs[1].Messages {
				if msg.Role == domain.MessageRoleTool && msg.ToolResult != nil && msg.ToolResult.CallID == "call-1" {
					reqFailure = msg.ToolResult.Failure
				}
			}
			if reqFailure == nil || reqFailure.Code != domain.ErrorTool || reqFailure.Message != tc.want {
				t.Errorf("second request tool failure = %+v, want tool_error %q", reqFailure, tc.want)
			}
		})
	}
}

func TestPublicErrorInvariantPrecedence(t *testing.T) {
	// The invariant sentinel wins over a valid PublicError in the
	// same joined error: the Run fails fatal with internal_error,
	// and no fabricated tool result is committed.
	_, _, kernel, handle, result := runToolErrorRun(t,
		func(call domain.ToolCall) (string, error) {
			return "", errors.Join(tool.ErrToolInvariant, &tool.PublicError{Message: "should not surface"})
		},
		testAgent("calculator"), testRequest(testAgent("calculator"), "add 2 and 2"))
	if result.Status != domain.RunStatusFailed || result.Failure == nil || result.Failure.Code != domain.ErrorInternal {
		t.Fatalf("Run result = %+v, want failed with internal_error", result)
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if len(snap.Transcript) != 2 {
		t.Errorf("transcript has %d messages, want 2 (user and the assistant tool_calls; no fabricated result)", len(snap.Transcript))
	}
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	for _, ev := range events {
		if ev.Type == event.EventToolFailed {
			t.Errorf("unexpected tool.failed event after an invariant violation")
		}
	}
}

// publicErrorAfterContextEndExecutor waits for its invocation context
// to end, then returns a PublicError: the call did not complete, so
// the PublicError must not surface.
type publicErrorAfterContextEndExecutor struct{}

func (publicErrorAfterContextEndExecutor) Execute(ctx context.Context, call domain.ToolCall) (string, error) {
	<-ctx.Done()
	return "late text", &tool.PublicError{Message: "should not surface"}
}

func TestPublicErrorInvocationTimeoutPrecedence(t *testing.T) {
	mem := memory.New()
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), publicErrorAfterContextEndExecutor{})
	kernel := mustKernel(t,
		newScriptedModel(
			scriptToolCallsResponse(nil, domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"a":2,"b":2}`}),
			scriptStopResponse("The tool timed out.", nil),
		),
		registry, mem)

	req := testRequest(testAgent("calculator"), "add")
	req.Limits = &domain.RunLimits{MaxSteps: 10, Timeout: 30 * time.Second, InvocationTimeout: 50 * time.Millisecond}
	handle := mustStart(t, kernel, req)
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed (an invocation timeout is a recoverable tool result)", result.Status)
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	failure := toolFailureMessage(t, snap)
	if failure.Code != domain.ErrorTool || failure.Message != "tool invocation timed out" {
		t.Errorf("tool result failure = %+v, want the timeout reason, not the PublicError", failure)
	}
	if strings.Contains(failure.Message, "should not surface") {
		t.Errorf("tool result failure message = %q, must not surface the PublicError", failure.Message)
	}
	if toolResultText(t, snap) != "" {
		t.Errorf("tool result text = %q, want empty (the late text is discarded)", toolResultText(t, snap))
	}
}

// toolFailureMessage finds the tool message in a snapshot and returns
// its failure, or fails the test when there is none.
func toolFailureMessage(t *testing.T, snap domain.RunSnapshot) *domain.RunError {
	t.Helper()
	toolMsg := findToolMessage(t, snap)
	if toolMsg.ToolResult.Failure == nil {
		t.Fatalf("tool message = %+v, want a failure result", toolMsg.ToolResult)
	}
	return toolMsg.ToolResult.Failure
}

// toolResultText finds the tool message in a snapshot and returns its
// result text.
func toolResultText(t *testing.T, snap domain.RunSnapshot) string {
	t.Helper()
	return findToolMessage(t, snap).ToolResult.Text
}

func TestPublicErrorRunContextPrecedence(t *testing.T) {
	// The Run context ends while the executor is parked: the Run is
	// Cancelled, and the PublicError the executor returns afterwards
	// never surfaces as a tool result.
	mem := memory.New()
	gate := newScriptGate()
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) {
		return "", &tool.PublicError{Message: "should not surface"}
	})
	executor.setGate(gate)
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), executor)
	kernel := mustKernel(t,
		newScriptedModel(
			scriptToolCallsResponse(nil, domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"a":2,"b":2}`}),
			scriptStopResponse("done", nil),
		),
		registry, mem)

	parent, cancelParent := context.WithCancel(context.Background())
	handle, err := kernel.Start(parent, testRequest(testAgent("calculator"), "add"))
	if err != nil {
		t.Fatalf("Start should not fail: %v", err)
	}
	select {
	case <-gate.Entered():
	case <-time.After(testTimeout):
		t.Fatal("executor did not reach the gate")
	}
	cancelParent()
	gate.Release()
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCancelled {
		t.Fatalf("Run status = %v, want cancelled", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorCancelled {
		t.Fatalf("Run failure = %+v, want cancelled", result.Failure)
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if len(snap.Transcript) != 2 {
		t.Errorf("transcript has %d messages, want 2 (user and the assistant tool_calls; the interrupted result was never committed)", len(snap.Transcript))
	}
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	for _, ev := range events {
		if ev.Type == event.EventToolFailed {
			t.Errorf("unexpected tool.failed event after the Run context ended")
		}
	}
}

func TestPublicErrorHistoryCompletedRetain(t *testing.T) {
	// A completed Run under Retain publishes its full transcript,
	// including the failed tool result with the authorized message.
	agent := testAgent("calculator")
	agent.FailureHistoryPolicy = domain.FailureHistoryRetain
	mem, _, _, _, result := runToolErrorRun(t,
		func(call domain.ToolCall) (string, error) {
			return "", &tool.PublicError{Message: "file not found: report.csv"}
		},
		agent, testRequest(agent, "add 2 and 2"))
	if result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed", result.Status)
	}
	session, err := mem.LoadSession(context.Background(), "s1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if len(session.History) != 4 {
		t.Fatalf("session history has %d messages, want 4 (the full completed transcript)", len(session.History))
	}
	failure := findToolMessage(t, domain.RunSnapshot{Transcript: session.History}).ToolResult.Failure
	if failure == nil || failure.Code != domain.ErrorTool || failure.Message != "file not found: report.csv" {
		t.Errorf("history tool failure = %+v, want tool_error with the authorized message", failure)
	}
	if len(session.FailureNotices) != 0 {
		t.Errorf("failure notices = %+v, want none (a completed Run publishes no notice)", session.FailureNotices)
	}
}

func TestPublicErrorHistoryRetainedPrefixAfterLimitFailure(t *testing.T) {
	// A failed Run under Retain publishes its valid prefix. The Run
	// fails on the step budget after the tool failure, so the
	// completed tool-call batch (user, assistant, failed tool
	// result) is the retained prefix.
	retain := domain.FailureHistoryRetain
	agent := testAgent("calculator")
	req := testRequest(agent, "add 2 and 2")
	req.FailureHistoryPolicy = &retain
	req.Limits = &domain.RunLimits{MaxSteps: 2, Timeout: 30 * time.Second}
	mem, _, _, _, result := runToolErrorRun(t,
		func(call domain.ToolCall) (string, error) {
			return "", &tool.PublicError{Message: "file not found: report.csv"}
		},
		agent, req)
	if result.Status != domain.RunStatusFailed || result.Failure == nil || result.Failure.Code != domain.ErrorLimitExceeded {
		t.Fatalf("Run result = %+v, want failed with limit_exceeded", result)
	}
	session, err := mem.LoadSession(context.Background(), "s1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if len(session.History) != 3 {
		t.Fatalf("session history has %d messages, want 3 (user, assistant, failed tool result)", len(session.History))
	}
	failure := findToolMessage(t, domain.RunSnapshot{Transcript: session.History}).ToolResult.Failure
	if failure == nil || failure.Code != domain.ErrorTool || failure.Message != "file not found: report.csv" {
		t.Errorf("history tool failure = %+v, want tool_error with the authorized message", failure)
	}
	if len(session.FailureNotices) != 1 || session.FailureNotices[0].IncompleteToolBatch {
		t.Errorf("failure notices = %+v, want one notice with IncompleteToolBatch=false", session.FailureNotices)
	}
}

func TestPublicErrorHistoryIsolateFailedRunHistoryEmpty(t *testing.T) {
	agent := testAgent("calculator")
	req := testRequest(agent, "add 2 and 2")
	req.Limits = &domain.RunLimits{MaxSteps: 2, Timeout: 30 * time.Second}
	mem, _, _, _, result := runToolErrorRun(t,
		func(call domain.ToolCall) (string, error) {
			return "", &tool.PublicError{Message: "file not found: report.csv"}
		},
		agent, req)
	if result.Status != domain.RunStatusFailed || result.Failure == nil || result.Failure.Code != domain.ErrorLimitExceeded {
		t.Fatalf("Run result = %+v, want failed with limit_exceeded", result)
	}
	session, err := mem.LoadSession(context.Background(), "s1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if len(session.History) != 0 || len(session.FailureNotices) != 0 {
		t.Errorf("session history = %+v, notices = %+v, want both empty (Isolate publishes nothing for a failed Run)", session.History, session.FailureNotices)
	}
}

func TestPublicErrorExcludedIncompleteBatchRetain(t *testing.T) {
	// Two calls in one batch: the first fails with a PublicError
	// and its result is committed, the second hits the invariant
	// sentinel and fails the Run. The batch is incomplete, so under
	// Retain the whole batch is excluded from the published prefix:
	// the PublicError message never reaches Session history.
	retain := domain.FailureHistoryRetain
	agent := testAgent("calculator")
	req := testRequest(agent, "add 2 and 2")
	req.FailureHistoryPolicy = &retain
	mem := memory.New()
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) {
		if call.ID == "call-2" {
			return "", tool.ErrToolInvariant
		}
		return "", &tool.PublicError{Message: "file not found: report.csv"}
	})
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), executor)
	kernel := mustKernel(t,
		newScriptedModel(
			scriptToolCallsResponse(nil,
				domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"a":2,"b":2}`},
				domain.ToolCall{ID: "call-2", Name: "calculator", Arguments: `{"a":3,"b":4}`},
			),
			scriptStopResponse("done", nil),
		),
		registry, mem)

	handle := mustStart(t, kernel, req)
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed || result.Failure == nil || result.Failure.Code != domain.ErrorInternal {
		t.Fatalf("Run result = %+v, want failed with internal_error", result)
	}
	// The PublicError result is still in the Run transcript (the
	// committed record), even though the batch is excluded from
	// history publication.
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	failure := toolFailureMessage(t, snap)
	if failure.Code != domain.ErrorTool || failure.Message != "file not found: report.csv" {
		t.Errorf("transcript tool failure = %+v, want tool_error with the authorized message", failure)
	}
	session, err := mem.LoadSession(context.Background(), "s1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if len(session.History) != 1 || session.History[0].Text != "add 2 and 2" {
		t.Errorf("session history = %+v, want only the user message (the incomplete batch is excluded)", session.History)
	}
	if len(session.FailureNotices) != 1 || !session.FailureNotices[0].IncompleteToolBatch {
		t.Errorf("failure notices = %+v, want one notice with IncompleteToolBatch=true", session.FailureNotices)
	}
}
