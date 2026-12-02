package axiom_test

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
)

func TestRequestAssembly(t *testing.T) {
	mem := memory.New()
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) {
		return "4", nil
	})
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), executor)
	fake := newScriptedModel(
		// The first Run consumes two scripts (tool_calls, then
		// stop); the second Run consumes a third.
		scriptToolCallsResponse(usageOf(5, 1), domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"a":2,"b":2}`}),
		scriptStopResponse("The answer is 4.", usageOf(3, 2)),
		scriptStopResponse("Noted.", nil),
	)
	kernel := mustKernel(t, fake, registry, mem)

	first := mustStart(t, kernel, testRequest(testAgent("calculator"), "add 2 and 2"))
	if result := waitResult(t, first); result.Status != domain.RunStatusCompleted {
		t.Fatalf("first Run status = %v, want completed", result.Status)
	}

	// A second Run in the same Session receives the published
	// history of the first Run, in order, after the synthesized
	// system message and before its staged transcript.
	second := mustStart(t, kernel, testRequest(testAgent("calculator"), "and now?"))
	if result := waitResult(t, second); result.Status != domain.RunStatusCompleted {
		t.Fatalf("second Run status = %v, want completed", result.Status)
	}
	reqs := fake.Requests()
	if len(reqs) != 3 {
		t.Fatalf("recorded %d model requests, want 3 (two rounds for the first Run, one for the second)", len(reqs))
	}
	secondReq := reqs[2]
	if len(secondReq.Messages) != 1+4+1 {
		t.Fatalf("second request has %d messages, want 6 (system + 4 history + staged user)", len(secondReq.Messages))
	}
	if secondReq.Messages[0].Role != domain.MessageRoleSystem || secondReq.Messages[0].Text != "You are a test agent." {
		t.Errorf("first request message = %+v, want the synthesized system message from the frozen Instructions", secondReq.Messages[0])
	}
	if secondReq.Messages[1].Text != "add 2 and 2" || secondReq.Messages[4].Text != "The answer is 4." {
		t.Errorf("history messages = %+v, want the first Run's published transcript", secondReq.Messages[1:5])
	}
	if secondReq.Messages[5].Role != domain.MessageRoleUser || secondReq.Messages[5].Text != "and now?" {
		t.Errorf("staged message = %+v, want the second Run's user input", secondReq.Messages[5])
	}
	if len(secondReq.Tools) != 1 || secondReq.Tools[0].Name != "calculator" {
		t.Errorf("request tools = %+v, want the frozen calculator definition", secondReq.Tools)
	}

	// The synthesized system message is never persisted: the
	// second Run's transcript contains only its staged input and
	// the final answer.
	snap, err := kernel.GetRun(context.Background(), second.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if len(snap.Transcript) != 2 {
		t.Fatalf("second transcript has %d messages, want 2", len(snap.Transcript))
	}
	for _, msg := range snap.Transcript {
		if msg.Role == domain.MessageRoleSystem {
			t.Errorf("transcript contains a system message %+v; the synthesized system message must never be persisted", msg)
		}
	}
}

func TestTextDeltasAreIncremental(t *testing.T) {
	mem := memory.New()
	kernel := mustKernel(t,
		newScriptedModel([]scriptStep{
			scriptTextDelta("hel"),
			scriptTextDelta("lo"),
			scriptTextDelta("!"),
			scriptCompleted(model.FinishReasonStop, nil),
		}),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	var deltas []string
	var completed *domain.Message
	for _, ev := range events {
		switch ev.Type {
		case event.EventMessageDelta:
			deltas = append(deltas, ev.Delta)
			if ev.MessageID == "" {
				t.Error("message.delta has no MessageID")
			}
		case event.EventMessageCompleted:
			completed = ev.Message
		}
	}
	if got := strings.Join(deltas, ""); got != "hello!" {
		t.Errorf("deltas joined = %q, want %q", got, "hello!")
	}
	if completed == nil || completed.Text != "hello!" {
		t.Errorf("message.completed = %+v, want the full text %q", completed, "hello!")
	}
	if result := waitResult(t, handle); result.Final == nil || result.Final.Text != "hello!" {
		t.Errorf("final text = %+v, want %q", result.Final, "hello!")
	}
}

func TestFragmentedToolArgumentsAssembled(t *testing.T) {
	mem := memory.New()
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) {
		want, ok := map[string]string{
			"call-1": `{"a":2,"b":2}`,
			"call-2": `{"a":3,"b":4}`,
		}[call.ID]
		if !ok {
			t.Errorf("executor received an unexpected call ID %q", call.ID)
		} else if call.Arguments != want {
			t.Errorf("executor received arguments %q for %s, want the reassembled JSON %q", call.Arguments, call.ID, want)
		}
		return "4", nil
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
	if result := waitResult(t, handle); result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed", result.Status)
	}
	if executor.CallCount() != 2 {
		t.Fatalf("executor calls = %d, want 2 (one per declared call, in order)", executor.CallCount())
	}
	calls := executor.Calls()
	if calls[0].ID != "call-1" || calls[1].ID != "call-2" {
		t.Errorf("executor call order = [%s %s], want [call-1 call-2]", calls[0].ID, calls[1].ID)
	}
	// The second call's arguments were sent in two fragments and
	// must be reassembled before validation and execution.
	if calls[1].Arguments != `{"a":3,"b":4}` {
		t.Errorf("second call arguments = %q, want the reassembled JSON", calls[1].Arguments)
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	// Transcript: user, assistant (tool_calls), two tool results,
	// final assistant.
	if len(snap.Transcript) != 5 {
		t.Fatalf("transcript has %d messages, want 5", len(snap.Transcript))
	}
	if snap.Transcript[2].Role != domain.MessageRoleTool || snap.Transcript[2].ToolResult == nil || snap.Transcript[2].ToolResult.CallID != "call-1" {
		t.Errorf("first tool message = %+v, want the result correlated to call-1", snap.Transcript[2])
	}
	if snap.Transcript[3].Role != domain.MessageRoleTool || snap.Transcript[3].ToolResult == nil || snap.Transcript[3].ToolResult.CallID != "call-2" {
		t.Errorf("second tool message = %+v, want the result correlated to call-2", snap.Transcript[3])
	}
	if snap.Transcript[1].ToolCalls == nil || len(snap.Transcript[1].ToolCalls) != 2 {
		t.Errorf("assistant message tool calls = %+v, want the two declared calls in order", snap.Transcript[1].ToolCalls)
	}
}

func TestMidStreamFailureCommitsNothing(t *testing.T) {
	mem := memory.New()
	kernel := mustKernel(t,
		newScriptedModel([]scriptStep{
			scriptTextDelta("partial"),
			scriptErrorStep(errors.New("model exploded")),
		}),
		newScriptedRegistry(), mem)

	// Under Retain, the failure is published as a notice anchored
	// at the last retained message, not as a transcript message,
	// so the Session can be retried with the failure in context.
	retain := domain.FailureHistoryRetain
	req := testRequest(testAgent(), "hi")
	req.FailureHistoryPolicy = &retain
	handle := mustStart(t, kernel, req)
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed {
		t.Fatalf("Run status = %v, want failed", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorModel {
		t.Fatalf("Run failure = %+v, want model_error", result.Failure)
	}
	if result.Usage.ModelInvocations != 1 {
		t.Errorf("ModelInvocations = %d, want 1 (the attempt counts)", result.Usage.ModelInvocations)
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if len(snap.Transcript) != 1 {
		t.Errorf("transcript has %d messages, want 1 (only the user input; the partial text was never committed)", len(snap.Transcript))
	}
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	for _, ev := range events {
		if ev.Type == event.EventMessageCompleted || ev.Type == event.EventModelCompleted {
			t.Errorf("unexpected event %v after a mid-stream failure", ev.Type)
		}
	}
	// The failure history is published as a notice, not as a
	// transcript message, so the Session can be retried.
	session, err := mem.LoadSession(context.Background(), "s1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if len(session.FailureNotices) != 1 || session.FailureNotices[0].Status != domain.RunStatusFailed {
		t.Errorf("failure notices = %+v, want one Failed notice", session.FailureNotices)
	}
	if len(session.History) != 1 || session.History[0].Text != "hi" {
		t.Errorf("session history = %+v, want only the user message (the partial text was never committed)", session.History)
	}
}

func TestUnsuccessfulCompletionFailsRun(t *testing.T) {
	for _, reason := range []model.FinishReason{model.FinishReasonLength, model.FinishReasonContentFilter} {
		t.Run(string(reason), func(t *testing.T) {
			mem := memory.New()
			executor := newScriptedExecutor(nil)
			registry := newScriptedRegistry()
			registry.add("calculator", calculatorDef(), executor)
			kernel := mustKernel(t,
				newScriptedModel([]scriptStep{
					scriptTextDelta("partial"),
					scriptCompleted(reason, usageOf(8, 2)),
				}),
				registry, mem)

			handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "hi"))
			result := waitResult(t, handle)
			if result.Status != domain.RunStatusFailed {
				t.Fatalf("Run status = %v, want failed", result.Status)
			}
			if result.Failure == nil || result.Failure.Code != domain.ErrorModel {
				t.Fatalf("Run failure = %+v, want model_error", result.Failure)
			}
			// The reported usage counts once, even though the
			// completion was unsuccessful.
			if result.Usage.ModelInvocations != 1 || result.Usage.Input.KnownSum != 8 || result.Usage.Output.KnownSum != 2 {
				t.Errorf("usage = %+v, want 1 invocation with input 8 and output 2", result.Usage)
			}
			if executor.CallCount() != 0 {
				t.Errorf("executor calls = %d, want 0 (no partial message, no tools)", executor.CallCount())
			}
			snap, err := kernel.GetRun(context.Background(), handle.Ref())
			if err != nil {
				t.Fatalf("GetRun should not fail: %v", err)
			}
			if len(snap.Transcript) != 1 {
				t.Errorf("transcript has %d messages, want 1 (the partial text was never committed)", len(snap.Transcript))
			}
			events, err := drainEvents(t, handle)
			if err != nil {
				t.Fatalf("drainEvents = %v", err)
			}
			for _, ev := range events {
				if ev.Type == event.EventMessageCompleted || ev.Type == event.EventModelCompleted {
					t.Errorf("unexpected event %v after an unsuccessful completion", ev.Type)
				}
			}
		})
	}
}

func TestMalformedModelResponsesAreProtocolErrors(t *testing.T) {
	cases := map[string][]scriptStep{
		"empty stop response": {
			scriptCompleted(model.FinishReasonStop, nil),
		},
		"stop with tool calls": {
			scriptCallStart("call-1", "calculator"),
			scriptArgsDelta("call-1", `{"a":1,"b":2}`),
			scriptCompleted(model.FinishReasonStop, nil),
		},
		"tool_calls without calls": {
			scriptCompleted(model.FinishReasonToolCalls, nil),
		},
		"duplicate call IDs": {
			scriptCallStart("call-1", "calculator"),
			scriptCallStart("call-1", "calculator"),
			scriptArgsDelta("call-1", `{"a":1,"b":2}`),
			scriptCompleted(model.FinishReasonToolCalls, nil),
		},
		"unannounced arguments delta": {
			scriptArgsDelta("call-9", `{"a":1}`),
			scriptCompleted(model.FinishReasonToolCalls, nil),
		},
		"unknown finish reason": {
			scriptTextDelta("hi"),
			scriptCompleted(model.FinishReason("bogus"), nil),
		},
		"premature EOF": {
			scriptTextDelta("partial"),
		},
		"empty call ID": {
			scriptCallStart("", "calculator"),
			scriptCompleted(model.FinishReasonToolCalls, nil),
		},
		"empty tool name": {
			scriptCallStart("call-1", ""),
			scriptCompleted(model.FinishReasonToolCalls, nil),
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
			if result.Status != domain.RunStatusFailed {
				t.Fatalf("Run status = %v, want failed", result.Status)
			}
			if result.Failure == nil || result.Failure.Code != domain.ErrorProtocol {
				t.Fatalf("Run failure = %+v, want protocol_error", result.Failure)
			}
			if result.Usage.ModelInvocations != 1 {
				t.Errorf("ModelInvocations = %d, want 1 (the attempt counts)", result.Usage.ModelInvocations)
			}
			if executor.CallCount() != 0 {
				t.Errorf("executor calls = %d, want 0 (a malformed response never reaches tools)", executor.CallCount())
			}
		})
	}
}

func TestUnknownEventKindIsProtocolError(t *testing.T) {
	mem := memory.New()
	kernel := mustKernel(t,
		newScriptedModel([]scriptStep{
			scriptEventStep(model.Event{Kind: model.EventKind("bogus")}),
		}),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed || result.Failure == nil || result.Failure.Code != domain.ErrorProtocol {
		t.Fatalf("Run result = %+v, want failed with protocol_error", result)
	}
}

func TestInvalidUsageIsProtocolError(t *testing.T) {
	mem := memory.New()
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", &domain.Usage{InputTokens: int64ptr(-1)})),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed || result.Failure == nil || result.Failure.Code != domain.ErrorProtocol {
		t.Fatalf("Run result = %+v, want failed with protocol_error", result)
	}
	// The attempt counts, but the invalid totals are not applied.
	if result.Usage.ModelInvocations != 1 || result.Usage.Input.KnownSum != 0 || result.Usage.Input.ReportedInvocations != 0 {
		t.Errorf("usage = %+v, want 1 invocation with no applied totals", result.Usage)
	}
}

func TestStreamErrorIsModelError(t *testing.T) {
	mem := memory.New()
	kernel := mustKernel(t, newFailingScriptedModel(errors.New("model unavailable")), newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed || result.Failure == nil || result.Failure.Code != domain.ErrorModel {
		t.Fatalf("Run result = %+v, want failed with model_error", result)
	}
	if result.Usage.ModelInvocations != 1 {
		t.Errorf("ModelInvocations = %d, want 1 (the attempt counts)", result.Usage.ModelInvocations)
	}
}

func TestInvocationOnlyModelTimeoutIsFatal(t *testing.T) {
	mem := memory.New()
	gate := newScriptGate()
	kernel := mustKernel(t,
		newScriptedModel([]scriptStep{scriptGateStep(gate), scriptTextDelta("done"), scriptCompleted(model.FinishReasonStop, nil)}),
		newScriptedRegistry(), mem)

	// The invocation timeout fires while the model is parked at
	// the gate; the Run fails with model_error instead of
	// continuing or retrying.
	req := testRequest(testAgent(), "hi")
	req.Limits = &domain.RunLimits{MaxSteps: 10, Timeout: 30 * time.Second, InvocationTimeout: 50 * time.Millisecond}
	handle := mustStart(t, kernel, req)
	select {
	case <-gate.Entered():
	case <-time.After(testTimeout):
		t.Fatal("Run did not reach the model gate")
	}
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed || result.Failure == nil || result.Failure.Code != domain.ErrorModel {
		t.Fatalf("Run result = %+v, want failed with model_error", result)
	}
}

func TestUsageCountedOnce(t *testing.T) {
	// Two rounds with reported usage: invocations and tallies add
	// up exactly once per round.
	mem := memory.New()
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) { return "4", nil })
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), executor)
	kernel := mustKernel(t,
		newScriptedModel(
			scriptToolCallsResponse(usageOf(5, 1), domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"a":2,"b":2}`}),
			scriptStopResponse("done", usageOf(3, 2)),
		),
		registry, mem)

	handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "add"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed", result.Status)
	}
	if result.Usage.ModelInvocations != 2 {
		t.Errorf("ModelInvocations = %d, want 2", result.Usage.ModelInvocations)
	}
	if result.Usage.Input.KnownSum != 8 || result.Usage.Input.ReportedInvocations != 2 {
		t.Errorf("input usage = %+v, want sum 8 over 2 reported invocations", result.Usage.Input)
	}
	if result.Usage.Output.KnownSum != 3 || result.Usage.Output.ReportedInvocations != 2 {
		t.Errorf("output usage = %+v, want sum 3 over 2 reported invocations", result.Usage.Output)
	}
	if result.Usage.Total.KnownSum != 11 || result.Usage.Total.ReportedInvocations != 2 {
		t.Errorf("total usage = %+v, want sum 11 over 2 reported invocations", result.Usage.Total)
	}

	// Rounds that report no usage are counted as invocations but
	// keep unknown usage distinct from zero.
	kernel2 := mustKernel(t,
		newScriptedModel(
			scriptToolCallsResponse(nil, domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"a":2,"b":2}`}),
			scriptStopResponse("done", nil),
		),
		registry, memory.New())
	handle2 := mustStart(t, kernel2, testRequest(testAgent("calculator"), "add"))
	result2 := waitResult(t, handle2)
	if result2.Status != domain.RunStatusCompleted {
		t.Fatalf("second Run status = %v, want completed", result2.Status)
	}
	if result2.Usage.ModelInvocations != 2 {
		t.Errorf("ModelInvocations = %d, want 2", result2.Usage.ModelInvocations)
	}
	if result2.Usage.Input.KnownSum != 0 || result2.Usage.Input.ReportedInvocations != 0 {
		t.Errorf("input usage = %+v, want unknown (sum 0, reported 0), distinct from known zero", result2.Usage.Input)
	}
}

func TestToolCallsResponseRequiresExecutor(t *testing.T) {
	// A tool_calls response for a tool whose executor returns an
	// error still resolves the Run through the tool result path,
	// not through a model failure: the executor's failure is a
	// tool_error result, and the model decides what happens next.
	mem := memory.New()
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) {
		return "", errors.New("tool exploded")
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
		t.Fatalf("Run status = %v, want completed", result.Status)
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	// Transcript: user, assistant (tool_calls), failed tool
	// result, final assistant.
	if len(snap.Transcript) != 4 {
		t.Fatalf("transcript has %d messages, want 4", len(snap.Transcript))
	}
	toolMsg := snap.Transcript[2]
	if toolMsg.Role != domain.MessageRoleTool || toolMsg.ToolResult == nil || toolMsg.ToolResult.Failure == nil {
		t.Errorf("tool message = %+v, want a failed tool result", toolMsg)
	}
	if toolMsg.ToolResult.Failure == nil || toolMsg.ToolResult.Failure.Code != domain.ErrorTool {
		t.Errorf("tool result failure = %+v, want tool_error", toolMsg.ToolResult.Failure)
	}
}

func TestModelStepVisibleAfterRound(t *testing.T) {
	mem := memory.New()
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	if result := waitResult(t, handle); result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed", result.Status)
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if len(snap.Steps) != 1 || snap.Steps[0].Kind != domain.StepKindModel || snap.Steps[0].Status != domain.StepStatusSucceeded {
		t.Errorf("steps = %+v, want one Succeeded model step", snap.Steps)
	}
	if snap.Steps[0].ID == "" || snap.Steps[0].EndedAt.IsZero() {
		t.Errorf("model step = %+v, want an ID and an end time", snap.Steps[0])
	}
}
