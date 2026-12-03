package kernel_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/model"
	"github.com/rynvaro/axiom/store/memory"
	"github.com/rynvaro/axiom/tool"
)

func TestToolBatchRoundTrip(t *testing.T) {
	mem := memory.New()
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) {
		return "4", nil
	})
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), executor)
	kernel := mustKernel(t,
		newScriptedModel(
			scriptToolCallsResponse(usageOf(5, 1), domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"a":2,"b":2}`}),
			scriptStopResponse("The answer is 4.", usageOf(3, 2)),
		),
		registry, mem)

	handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "add 2 and 2"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed", result.Status)
	}
	if result.Final == nil || result.Final.Text != "The answer is 4." {
		t.Fatalf("final message = %+v, want %q", result.Final, "The answer is 4.")
	}
	if executor.CallCount() != 1 {
		t.Fatalf("executor calls = %d, want 1", executor.CallCount())
	}
	if got := executor.Calls()[0]; got.Arguments != `{"a":2,"b":2}` || got.Name != "calculator" {
		t.Errorf("executor call = %+v, want calculator with the declared arguments", got)
	}

	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if len(snap.Steps) != 3 {
		t.Fatalf("steps = %d, want 3 (model, tool, model)", len(snap.Steps))
	}
	for i, want := range []domain.StepKind{domain.StepKindModel, domain.StepKindTool, domain.StepKindModel} {
		if snap.Steps[i].Kind != want || snap.Steps[i].Status != domain.StepStatusSucceeded {
			t.Errorf("step %d = %+v, want a Succeeded %v step", i, snap.Steps[i], want)
		}
	}
	if snap.Steps[1].ModelStepID != snap.Steps[0].ID || snap.Steps[1].ToolCallID != "call-1" {
		t.Errorf("tool step = %+v, want it correlated to the model step %q and call-1", snap.Steps[1], snap.Steps[0].ID)
	}
	if len(snap.Transcript) != 4 {
		t.Fatalf("transcript has %d messages, want 4 (user, assistant, tool result, final)", len(snap.Transcript))
	}
	toolMsg := snap.Transcript[2]
	if toolMsg.Role != domain.MessageRoleTool || toolMsg.ToolResult == nil || toolMsg.ToolResult.Failure != nil || toolMsg.ToolResult.Text != "4" {
		t.Errorf("tool message = %+v, want the successful result %q", toolMsg, "4")
	}
	if toolMsg.ToolResult.ModelStepID != snap.Steps[0].ID || toolMsg.ToolResult.CallID != "call-1" {
		t.Errorf("tool result = %+v, want it correlated to the model step and call-1", toolMsg.ToolResult)
	}

	session, err := mem.LoadSession(context.Background(), "s1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if len(session.History) != 4 {
		t.Errorf("session history has %d messages, want the full completed transcript", len(session.History))
	}

	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	wantTypes := []event.Type{
		event.EventRunStarted,
		event.EventModelStarted,
		event.EventModelCompleted,
		event.EventMessageCompleted,
		event.EventToolStarted,
		event.EventToolCompleted,
		event.EventModelStarted,
		event.EventMessageDelta,
		event.EventModelCompleted,
		event.EventMessageCompleted,
		event.EventRunCompleted,
	}
	if got := eventTypes(events); len(got) != len(wantTypes) {
		t.Fatalf("event types = %v, want %v", got, wantTypes)
	} else {
		for i, want := range wantTypes {
			if got[i] != want {
				t.Errorf("event %d type = %v, want %v", i, got[i], want)
			}
		}
	}
	if events[4].StepID == "" || events[4].ToolCallID != "call-1" {
		t.Errorf("tool.started event = %+v, want the step and call-1", events[4])
	}
	if events[5].StepID == "" || events[5].ToolCallID != "call-1" {
		t.Errorf("tool.completed event = %+v, want the step and call-1 (the result text lives in the committed tool message)", events[5])
	}
}

func TestUnknownToolCallRejected(t *testing.T) {
	mem := memory.New()
	executor := newScriptedExecutor(nil)
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), executor)
	kernel := mustKernel(t,
		newScriptedModel(
			scriptToolCallsResponse(nil, domain.ToolCall{ID: "call-1", Name: "mystery", Arguments: `{}`}),
			scriptStopResponse("I cannot call that tool.", nil),
		),
		registry, mem)

	handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "use the mystery tool"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed (a rejected call is a normal result, not a Run failure)", result.Status)
	}
	if executor.CallCount() != 0 {
		t.Errorf("executor calls = %d, want 0 (an unregistered tool is never invoked)", executor.CallCount())
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if len(snap.Transcript) != 4 {
		t.Fatalf("transcript has %d messages, want 4 (user, assistant, rejected result, final)", len(snap.Transcript))
	}
	toolMsg := snap.Transcript[2]
	if toolMsg.Role != domain.MessageRoleTool || toolMsg.ToolResult == nil || toolMsg.ToolResult.Failure == nil {
		t.Fatalf("tool message = %+v, want a rejected result", toolMsg)
	}
	if toolMsg.ToolResult.Failure.Code != domain.ErrorToolRejected {
		t.Errorf("tool result failure = %+v, want tool_rejected", toolMsg.ToolResult.Failure)
	}
	if toolMsg.ToolResult.Text != "" {
		t.Errorf("tool result text = %q, want empty (no fabricated result)", toolMsg.ToolResult.Text)
	}
	// The rejected call still consumes a step: the Run has a
	// Failed tool step between the two model steps.
	if len(snap.Steps) != 3 || snap.Steps[1].Kind != domain.StepKindTool || snap.Steps[1].Status != domain.StepStatusFailed {
		t.Errorf("steps = %+v, want model, Failed tool, model", snap.Steps)
	}
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	for _, ev := range events {
		if ev.Type == event.EventToolStarted {
			t.Error("tool.started must not be emitted for a rejected call")
		}
	}
	if got := eventTypes(events); len(got) == 0 || got[len(got)-1] != event.EventRunCompleted {
		t.Errorf("event types = %v, want the terminal event to be run.completed", got)
	}
}

func TestInvalidArgumentsRejected(t *testing.T) {
	cases := map[string]string{
		"missing required field": `{"a":1}`,
		"malformed JSON":         `{"a":1,`,
		"wrong type":             `{"a":"two","b":2}`,
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			mem := memory.New()
			executor := newScriptedExecutor(nil)
			registry := newScriptedRegistry()
			registry.add("calculator", calculatorDef(), executor)
			kernel := mustKernel(t,
				newScriptedModel(
					scriptToolCallsResponse(nil, domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: args}),
					scriptStopResponse("The arguments were invalid.", nil),
				),
				registry, mem)

			handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "add"))
			result := waitResult(t, handle)
			if result.Status != domain.RunStatusCompleted {
				t.Fatalf("Run status = %v, want completed (a rejected call is a normal result)", result.Status)
			}
			if executor.CallCount() != 0 {
				t.Errorf("executor calls = %d, want 0 (invalid arguments never reach the executor)", executor.CallCount())
			}
			snap, err := kernel.GetRun(context.Background(), handle.Ref())
			if err != nil {
				t.Fatalf("GetRun should not fail: %v", err)
			}
			toolMsg := snap.Transcript[2]
			if toolMsg.ToolResult == nil || toolMsg.ToolResult.Failure == nil || toolMsg.ToolResult.Failure.Code != domain.ErrorToolRejected {
				t.Errorf("tool result = %+v, want tool_rejected", toolMsg.ToolResult)
			}
		})
	}
}

func TestResourceLimitRejectionIsNormal(t *testing.T) {
	// An argument that exceeds the resource bound is a normal
	// tool_rejected outcome, not a Run failure: the executor is
	// never called and the Run continues.
	mem := memory.New()
	executor := newScriptedExecutor(nil)
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), executor)
	huge := `{"a":1,"b":2,"pad":"` + strings.Repeat("x", 1024*1024) + `"}`
	kernel := mustKernel(t,
		newScriptedModel(
			scriptToolCallsResponse(nil, domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: huge}),
			scriptStopResponse("Too big.", nil),
		),
		registry, mem)

	handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "add"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed (a resource-limit rejection is a normal tool result)", result.Status)
	}
	if executor.CallCount() != 0 {
		t.Errorf("executor calls = %d, want 0", executor.CallCount())
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	toolMsg := snap.Transcript[2]
	if toolMsg.ToolResult == nil || toolMsg.ToolResult.Failure == nil || toolMsg.ToolResult.Failure.Code != domain.ErrorToolRejected {
		t.Errorf("tool result = %+v, want tool_rejected", toolMsg.ToolResult)
	}
}

func TestToolInvariantFailureIsFatal(t *testing.T) {
	mem := memory.New()
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) {
		return "", tool.ErrToolInvariant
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

	handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "add"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed {
		t.Fatalf("Run status = %v, want failed", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorInternal {
		t.Fatalf("Run failure = %+v, want internal_error", result.Failure)
	}
	// The invariant violation ends the batch: the second call is
	// never executed, and no fabricated result is committed.
	if executor.CallCount() != 1 {
		t.Errorf("executor calls = %d, want 1 (the batch stops at the invariant violation)", executor.CallCount())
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
		if ev.Type == event.EventToolCompleted || ev.Type == event.EventToolFailed {
			t.Errorf("unexpected event %v after an invariant violation", ev.Type)
		}
	}
}

func TestToolInvocationTimeoutIsRecoverable(t *testing.T) {
	mem := memory.New()
	gate := newScriptGate()
	executor := newScriptedExecutor(nil)
	executor.setGate(gate)
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), executor)
	kernel := mustKernel(t,
		newScriptedModel(
			scriptToolCallsResponse(nil, domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"a":2,"b":2}`}),
			scriptStopResponse("The tool timed out.", nil),
		),
		registry, mem)

	// The invocation timeout fires while the executor is parked
	// at the gate; the failure is a tool_error result and the Run
	// continues.
	req := testRequest(testAgent("calculator"), "add")
	req.Limits = &domain.RunLimits{MaxSteps: 10, Timeout: 30 * time.Second, InvocationTimeout: 50 * time.Millisecond}
	handle := mustStart(t, kernel, req)
	select {
	case <-gate.Entered():
	case <-time.After(testTimeout):
		t.Fatal("executor did not reach the gate")
	}
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed (an invocation timeout is a recoverable tool result)", result.Status)
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	toolMsg := snap.Transcript[2]
	if toolMsg.ToolResult == nil || toolMsg.ToolResult.Failure == nil || toolMsg.ToolResult.Failure.Code != domain.ErrorTool {
		t.Errorf("tool result = %+v, want tool_error", toolMsg.ToolResult)
	}
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	var failed *event.Event
	for i, ev := range events {
		if ev.Type == event.EventToolFailed {
			failed = &events[i]
		}
	}
	if failed == nil || failed.Failure == nil || failed.Failure.Code != domain.ErrorTool {
		t.Errorf("tool.failed event = %+v, want the tool_error", failed)
	}
}

func TestRunContextEndWinsOverToolError(t *testing.T) {
	mem := memory.New()
	gate := newScriptGate()
	executor := newScriptedExecutor(nil)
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
	// The Run context ends while the executor is parked: the
	// outcome is Cancelled, not a tool_error result.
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
		if ev.Type == event.EventToolCompleted || ev.Type == event.EventToolFailed {
			t.Errorf("unexpected event %v after the Run context ended", ev.Type)
		}
	}
}

func TestToolStepVisibleWhileExecuting(t *testing.T) {
	// A tool step start is persisted before Execute is invoked,
	// so GetRun exposes the attempted step while the executor is
	// active.
	mem := memory.New()
	gate := newScriptGate()
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) { return "4", nil })
	executor.setGate(gate)
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), executor)
	kernel := mustKernel(t,
		newScriptedModel(
			scriptToolCallsResponse(nil, domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"a":2,"b":2}`}),
			scriptStopResponse("done", nil),
		),
		registry, mem)

	handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "add"))
	select {
	case <-gate.Entered():
	case <-time.After(testTimeout):
		t.Fatal("executor did not reach the gate")
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if len(snap.Steps) != 2 || snap.Steps[1].Kind != domain.StepKindTool || snap.Steps[1].Status != domain.StepStatusRunning {
		t.Errorf("steps = %+v, want a Succeeded model step and a Running tool step", snap.Steps)
	}
	if snap.Phase != domain.RunPhaseExecutingTool {
		t.Errorf("phase = %v, want executing_tool", snap.Phase)
	}
	gate.Release()
	if result := waitResult(t, handle); result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed", result.Status)
	}
}

// timeoutTextExecutor waits for its invocation context to end, then
// returns nonempty text with a nil error: a nonconforming executor
// that reports success for a timed-out call.
type timeoutTextExecutor struct{}

func (timeoutTextExecutor) Execute(ctx context.Context, call domain.ToolCall) (string, error) {
	<-ctx.Done()
	return "timed-out result", nil
}

func TestExecutorTextAfterInvocationTimeoutIsDiscarded(t *testing.T) {
	mem := memory.New()
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), timeoutTextExecutor{})
	kernel := mustKernel(t,
		newScriptedModel(
			scriptToolCallsResponse(nil, domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"a":2,"b":2}`}),
			scriptStopResponse("The tool timed out.", nil),
		),
		registry, mem)

	// The invocation timeout fires while the executor waits for its
	// context to end; it then returns text with a nil error. The
	// text must be discarded: the result is a tool_error, not a
	// success, and the Run continues to the next model round.
	req := testRequest(testAgent("calculator"), "add")
	req.Limits = &domain.RunLimits{MaxSteps: 10, Timeout: 30 * time.Second, InvocationTimeout: 50 * time.Millisecond}
	handle := mustStart(t, kernel, req)
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed (a timed-out call is a recoverable tool result)", result.Status)
	}
	if result.Final == nil || result.Final.Text != "The tool timed out." {
		t.Fatalf("final message = %+v, want the second round's answer", result.Final)
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	toolMsg := snap.Transcript[2]
	if toolMsg.ToolResult == nil {
		t.Fatalf("tool message = %+v, want a result", toolMsg)
	}
	if toolMsg.ToolResult.Text != "" {
		t.Errorf("tool result text = %q, want empty (the timed-out text is discarded)", toolMsg.ToolResult.Text)
	}
	failure := toolMsg.ToolResult.Failure
	if failure == nil || failure.Code != domain.ErrorTool {
		t.Fatalf("tool result failure = %+v, want tool_error", failure)
	}
	if failure.Message != "tool invocation timed out" {
		t.Errorf("tool result failure message = %q, want the timeout reason", failure.Message)
	}
	// The failure carries the complete correlation identity.
	toolStep := snap.Steps[1]
	if failure.Ref != handle.Ref() || failure.StepID != toolStep.ID || failure.ToolCallID != "call-1" {
		t.Errorf("tool result failure = %+v, want Ref %v, StepID %q, ToolCallID %q", failure, handle.Ref(), toolStep.ID, "call-1")
	}
	if toolStep.Failure == nil || *toolStep.Failure != *failure {
		t.Errorf("tool step failure = %+v, want the same correlated tool_error", toolStep.Failure)
	}
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	for _, ev := range events {
		if ev.Type == event.EventToolCompleted {
			t.Errorf("unexpected tool.completed after a timed-out call")
		}
	}
	var failed *event.Event
	for i, ev := range events {
		if ev.Type == event.EventToolFailed {
			failed = &events[i]
		}
	}
	if failed == nil || failed.Failure == nil || failed.Failure.Code != domain.ErrorTool {
		t.Errorf("tool.failed event = %+v, want the tool_error", failed)
	}
}

func TestExecutorErrorCarriesCorrelation(t *testing.T) {
	mem := memory.New()
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) {
		return "", errors.New("executor blew up")
	})
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), executor)
	kernel := mustKernel(t,
		newScriptedModel(
			scriptToolCallsResponse(nil, domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"a":2,"b":2}`}),
			scriptStopResponse("done", nil),
		),
		registry, mem)

	handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "add"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed (an executor error is a recoverable tool result)", result.Status)
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	toolMsg := snap.Transcript[2]
	if toolMsg.ToolResult == nil || toolMsg.ToolResult.Failure == nil {
		t.Fatalf("tool message = %+v, want a failure result", toolMsg)
	}
	failure := toolMsg.ToolResult.Failure
	if failure.Code != domain.ErrorTool || failure.Message != "tool execution failed" {
		t.Errorf("tool result failure = %+v, want the fixed tool_error", failure)
	}
	// The executor's error text is never surfaced.
	if strings.Contains(failure.Message, "blew up") {
		t.Errorf("tool result failure message = %q, must not echo the executor error", failure.Message)
	}
	toolStep := snap.Steps[1]
	if failure.Ref != handle.Ref() || failure.StepID != toolStep.ID || failure.ToolCallID != "call-1" {
		t.Errorf("tool result failure = %+v, want Ref %v, StepID %q, ToolCallID %q", failure, handle.Ref(), toolStep.ID, "call-1")
	}
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	var failed *event.Event
	for i, ev := range events {
		if ev.Type == event.EventToolFailed {
			failed = &events[i]
		}
	}
	if failed == nil || failed.Failure == nil || failed.Failure.Ref != handle.Ref() || failed.Failure.StepID != toolStep.ID || failed.Failure.ToolCallID != "call-1" {
		t.Errorf("tool.failed event failure = %+v, want the correlated tool_error", failed)
	}
}

func TestInvariantErrorCarriesCorrelation(t *testing.T) {
	mem := memory.New()
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) {
		return "", tool.ErrToolInvariant
	})
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), executor)
	kernel := mustKernel(t,
		newScriptedModel(
			scriptToolCallsResponse(nil, domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"a":2,"b":2}`}),
			scriptStopResponse("done", nil),
		),
		registry, mem)

	handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "add"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed || result.Failure == nil || result.Failure.Code != domain.ErrorInternal {
		t.Fatalf("Run result = %+v, want failed with internal_error", result)
	}
	// The fatal failure names the Run, the tool step, and the call.
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	toolStep := snap.Steps[1]
	if result.Failure.Ref != handle.Ref() || result.Failure.StepID != toolStep.ID || result.Failure.ToolCallID != "call-1" {
		t.Errorf("Run failure = %+v, want Ref %v, StepID %q, ToolCallID %q", result.Failure, handle.Ref(), toolStep.ID, "call-1")
	}
	if toolStep.Failure == nil || *toolStep.Failure != *result.Failure {
		t.Errorf("tool step failure = %+v, want the same correlated internal_error", toolStep.Failure)
	}
}

func TestInterleavedToolArgumentsAssembled(t *testing.T) {
	mem := memory.New()
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) {
		if call.ID == "call-A" {
			return "result-A", nil
		}
		return "result-B", nil
	})
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), executor)
	// Interleaved fragments: start A, fragment A, start B,
	// fragment B, fragment A again, fragment B again. The second
	// write to A's arguments happens after the per-call builders
	// slice grew for B: a builder copied by value would panic
	// here ("strings: illegal use of non-zero Builder copied by
	// value"), crashing the Run goroutine.
	kernel := mustKernel(t,
		newScriptedModel(
			[]scriptStep{
				scriptCallStart("call-A", "calculator", 0),
				scriptArgsDelta("call-A", `{"a":2,`),
				scriptCallStart("call-B", "calculator", 1),
				scriptArgsDelta("call-B", `{"a":3,`),
				scriptArgsDelta("call-A", `"b":2}`),
				scriptArgsDelta("call-B", `"b":4}`),
				scriptCompleted(model.FinishReasonToolCalls, nil),
			},
			scriptStopResponse("done", nil),
		),
		registry, mem)

	handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "add"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed", result.Status)
	}
	// Both calls executed in declared ordinal order, each with
	// its own fully assembled arguments.
	calls := executor.Calls()
	if len(calls) != 2 || calls[0].ID != "call-A" || calls[1].ID != "call-B" {
		t.Fatalf("executor calls = %+v, want call-A then call-B", calls)
	}
	if calls[0].Arguments != `{"a":2,"b":2}` || calls[1].Arguments != `{"a":3,"b":4}` {
		t.Errorf("executor arguments = %q, %q, want the fully assembled JSON for each call", calls[0].Arguments, calls[1].Arguments)
	}
	// Each result is correlated to its own call.
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	var toolResults []string
	for _, msg := range snap.Transcript {
		if msg.Role == domain.MessageRoleTool && msg.ToolResult != nil {
			toolResults = append(toolResults, msg.ToolResult.CallID+":"+msg.ToolResult.Text)
		}
	}
	if len(toolResults) != 2 || toolResults[0] != "call-A:result-A" || toolResults[1] != "call-B:result-B" {
		t.Errorf("tool results = %v, want [call-A:result-A call-B:result-B]", toolResults)
	}
}
