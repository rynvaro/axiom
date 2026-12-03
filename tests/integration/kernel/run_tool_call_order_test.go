package kernel_test

import (
	"context"
	"testing"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/model"
	"github.com/rynvaro/axiom/store/memory"
)

// TestToolCallsExecuteInDeclaredOrdinalOrder proves the contract of
// issue #39: a provider's logical tool-call order is its declared
// Ordinal, not its stream arrival order. The second call (ordinal 1)
// is announced before the first (ordinal 0), with argument fragments
// interleaved; the engine still commits, executes, and reports the
// calls in ordinal order, and the next model request sees that
// order in its history.
func TestToolCallsExecuteInDeclaredOrdinalOrder(t *testing.T) {
	mem := memory.New()
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) {
		return "result-" + call.ID, nil
	})
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), executor)
	fake := newScriptedModel(
		[]scriptStep{
			scriptCallStart("call-B", "calculator", 1),
			scriptArgsDelta("call-B", `{"a":3,`),
			scriptCallStart("call-A", "calculator", 0),
			scriptArgsDelta("call-A", `{"a":2,`),
			scriptArgsDelta("call-B", `"b":4}`),
			scriptArgsDelta("call-A", `"b":2}`),
			scriptCompleted(model.FinishReasonToolCalls, usageOf(5, 1)),
		},
		scriptStopResponse("done", usageOf(3, 2)),
	)
	kernel := mustKernel(t, fake, registry, mem)

	handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "add"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed", result.Status)
	}
	if result.Final == nil || result.Final.Text != "done" {
		t.Fatalf("final message = %+v, want %q", result.Final, "done")
	}

	// Tools execute in declared ordinal order, each with its own
	// fully assembled arguments, even though call-B arrived first.
	calls := executor.Calls()
	if len(calls) != 2 || calls[0].ID != "call-A" || calls[1].ID != "call-B" {
		t.Fatalf("executor calls = %+v, want call-A then call-B", calls)
	}
	if calls[0].Arguments != `{"a":2,"b":2}` || calls[1].Arguments != `{"a":3,"b":4}` {
		t.Errorf("executor arguments = %q, %q, want the fully assembled JSON for each call",
			calls[0].Arguments, calls[1].Arguments)
	}

	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if len(snap.Transcript) != 5 {
		t.Fatalf("transcript has %d messages, want 5 (user, assistant, two tool results, final)", len(snap.Transcript))
	}
	assistant := snap.Transcript[1]
	if assistant.Role != domain.MessageRoleAssistant || len(assistant.ToolCalls) != 2 ||
		assistant.ToolCalls[0].ID != "call-A" || assistant.ToolCalls[1].ID != "call-B" {
		t.Errorf("assistant message = %+v, want calls call-A then call-B", assistant)
	}
	var toolResults []string
	for _, msg := range snap.Transcript {
		if msg.Role == domain.MessageRoleTool && msg.ToolResult != nil {
			toolResults = append(toolResults, msg.ToolResult.CallID+":"+msg.ToolResult.Text)
		}
	}
	if len(toolResults) != 2 || toolResults[0] != "call-A:result-call-A" || toolResults[1] != "call-B:result-call-B" {
		t.Errorf("tool results = %v, want [call-A:result-call-A call-B:result-call-B]", toolResults)
	}

	// The next model request sees the same declared order in its
	// history: the assistant message lists call-A first, and the
	// tool results follow in that order.
	requests := fake.Requests()
	if len(requests) != 2 {
		t.Fatalf("model requests = %d, want 2", len(requests))
	}
	history := requests[1].Messages
	if len(history) != 5 {
		t.Fatalf("second request has %d messages, want 5 (system, user, assistant, tool, tool)", len(history))
	}
	if len(history[2].ToolCalls) != 2 || history[2].ToolCalls[0].ID != "call-A" ||
		history[2].ToolCalls[1].ID != "call-B" {
		t.Errorf("second request assistant calls = %+v, want call-A then call-B", history[2].ToolCalls)
	}
	if history[3].ToolResult == nil || history[3].ToolResult.CallID != "call-A" ||
		history[4].ToolResult == nil || history[4].ToolResult.CallID != "call-B" {
		t.Errorf("second request tool results = %+v, want call-A then call-B", history[3:5])
	}

	// Both invocations counted once, with their reported usage.
	if result.Usage.ModelInvocations != 2 || result.Usage.Input.KnownSum != 8 || result.Usage.Input.ReportedInvocations != 2 ||
		result.Usage.Output.KnownSum != 3 || result.Usage.Output.ReportedInvocations != 2 ||
		result.Usage.Total.KnownSum != 11 || result.Usage.Total.ReportedInvocations != 2 {
		t.Errorf("usage = %+v, want 2 invocations with input 8, output 3, total 11", result.Usage)
	}
}

// TestToolCallsScrambledDenseOrdinals announces three calls in the
// order 2, 0, 1 with interleaved fragments. The dense set 0..2 is
// valid, so the Run completes with execution in ordinal order.
func TestToolCallsScrambledDenseOrdinals(t *testing.T) {
	mem := memory.New()
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) {
		return "result-" + call.ID, nil
	})
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), executor)
	kernel := mustKernel(t,
		newScriptedModel(
			[]scriptStep{
				scriptCallStart("c2", "calculator", 2),
				scriptArgsDelta("c2", `{"a":6,`),
				scriptCallStart("c0", "calculator", 0),
				scriptArgsDelta("c0", `{"a":2,`),
				scriptCallStart("c1", "calculator", 1),
				scriptArgsDelta("c1", `{"a":4,`),
				scriptArgsDelta("c2", `"b":6}`),
				scriptArgsDelta("c0", `"b":2}`),
				scriptArgsDelta("c1", `"b":4}`),
				scriptCompleted(model.FinishReasonToolCalls, usageOf(5, 1)),
			},
			scriptStopResponse("done", nil),
		),
		registry, mem)

	handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "add"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed", result.Status)
	}
	calls := executor.Calls()
	if len(calls) != 3 || calls[0].ID != "c0" || calls[1].ID != "c1" || calls[2].ID != "c2" {
		t.Fatalf("executor calls = %+v, want c0, c1, c2 in ordinal order", calls)
	}
	if calls[0].Arguments != `{"a":2,"b":2}` || calls[1].Arguments != `{"a":4,"b":4}` ||
		calls[2].Arguments != `{"a":6,"b":6}` {
		t.Errorf("executor arguments = %q, %q, %q, want the fully assembled JSON for each call",
			calls[0].Arguments, calls[1].Arguments, calls[2].Arguments)
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if len(snap.Transcript) < 2 {
		t.Fatalf("transcript has %d messages, want at least 2 (user, assistant)", len(snap.Transcript))
	}
	assistant := snap.Transcript[1]
	if len(assistant.ToolCalls) != 3 ||
		assistant.ToolCalls[0].ID != "c0" || assistant.ToolCalls[1].ID != "c1" ||
		assistant.ToolCalls[2].ID != "c2" {
		t.Errorf("assistant message = %+v, want calls c0, c1, c2 in ordinal order", assistant)
	}
}

// TestToolCallOrdinalValidation covers the ordinal protocol rules:
// negative and duplicate ordinals fail at announcement, while a
// missing position, a huge ordinal, or a single nonzero ordinal
// fails at completion. Every case fails with protocol_error, runs
// no tools, and commits no partial assistant message.
func TestToolCallOrdinalValidation(t *testing.T) {
	cases := map[string]struct {
		script       []scriptStep
		wantMessage  string // the engine's specific protocol diagnostic
		usageOnError bool   // the completed event was consumed, so its usage counts
	}{
		"negative ordinal": {
			script: []scriptStep{
				scriptCallStart("call-1", "calculator", -1),
				scriptCompleted(model.FinishReasonToolCalls, usageOf(10, 5)),
			},
			wantMessage: "model announced a tool call with a negative ordinal",
		},
		"duplicate ordinal for distinct calls": {
			script: []scriptStep{
				scriptCallStart("call-1", "calculator", 0),
				scriptCallStart("call-2", "calculator", 0),
				scriptCompleted(model.FinishReasonToolCalls, usageOf(10, 5)),
			},
			wantMessage: "model announced two tool calls with the same ordinal",
		},
		"missing ordinal at completion": {
			script: []scriptStep{
				scriptCallStart("call-1", "calculator", 0),
				scriptArgsDelta("call-1", `{"a":2,"b":2}`),
				scriptCallStart("call-2", "calculator", 2),
				scriptArgsDelta("call-2", `{"a":3,"b":4}`),
				scriptCompleted(model.FinishReasonToolCalls, usageOf(10, 5)),
			},
			wantMessage:  "model tool_calls response has a missing or out-of-range tool call ordinal",
			usageOnError: true,
		},
		"huge ordinal at completion": {
			script: []scriptStep{
				scriptCallStart("call-1", "calculator", 1<<30),
				scriptArgsDelta("call-1", `{"a":2,"b":2}`),
				scriptCompleted(model.FinishReasonToolCalls, usageOf(10, 5)),
			},
			wantMessage:  "model tool_calls response has a missing or out-of-range tool call ordinal",
			usageOnError: true,
		},
		"single call with nonzero ordinal": {
			script: []scriptStep{
				scriptCallStart("call-1", "calculator", 5),
				scriptArgsDelta("call-1", `{"a":2,"b":2}`),
				scriptCompleted(model.FinishReasonToolCalls, usageOf(10, 5)),
			},
			wantMessage:  "model tool_calls response has a missing or out-of-range tool call ordinal",
			usageOnError: true,
		},
		"duplicate call ID with distinct ordinals": {
			script: []scriptStep{
				scriptCallStart("call-1", "calculator", 0),
				scriptCallStart("call-1", "calculator", 1),
				scriptCompleted(model.FinishReasonToolCalls, usageOf(10, 5)),
			},
			wantMessage: "model announced a duplicate tool call ID",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			mem := memory.New()
			executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) {
				return "4", nil
			})
			registry := newScriptedRegistry()
			registry.add("calculator", calculatorDef(), executor)
			kernel := mustKernel(t, newScriptedModel(c.script), registry, mem)

			handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "add"))
			result := waitResult(t, handle)
			if result.Status != domain.RunStatusFailed || result.Failure == nil ||
				result.Failure.Code != domain.ErrorProtocol {
				t.Fatalf("Run result = %+v, want failed with protocol_error", result)
			}
			if result.Failure.Message != c.wantMessage {
				t.Errorf("Run failure message = %q, want %q", result.Failure.Message, c.wantMessage)
			}
			if executor.CallCount() != 0 {
				t.Errorf("executor calls = %d, want 0 (no tools execute on an ordering failure)", executor.CallCount())
			}
			snap, err := kernel.GetRun(context.Background(), handle.Ref())
			if err != nil {
				t.Fatalf("GetRun should not fail: %v", err)
			}
			if len(snap.Transcript) != 1 {
				t.Errorf("transcript has %d messages, want 1 (user only: no partial assistant message committed)",
					len(snap.Transcript))
			}
			// The failed invocation counts once. When the
			// completed event was consumed before the ordering
			// check, its reported usage counts; when the failure
			// happened at announcement, the usage is unknown.
			if c.usageOnError {
				if result.Usage.ModelInvocations != 1 || result.Usage.Input.KnownSum != 10 ||
					result.Usage.Input.ReportedInvocations != 1 || result.Usage.Output.KnownSum != 5 ||
					result.Usage.Output.ReportedInvocations != 1 || result.Usage.Total.KnownSum != 15 ||
					result.Usage.Total.ReportedInvocations != 1 {
					t.Errorf("usage = %+v, want 1 invocation with input 10, output 5, total 15", result.Usage)
				}
			} else {
				if result.Usage.ModelInvocations != 1 || result.Usage.Input.KnownSum != 0 ||
					result.Usage.Input.ReportedInvocations != 0 || result.Usage.Output.KnownSum != 0 ||
					result.Usage.Output.ReportedInvocations != 0 || result.Usage.Total.KnownSum != 0 ||
					result.Usage.Total.ReportedInvocations != 0 {
					t.Errorf("usage = %+v, want 1 invocation with unknown usage", result.Usage)
				}
			}
		})
	}
}

// TestUnsuccessfulCompletionDoesNotRequireDenseOrdinals proves that
// a length or content-filter completion does not enforce the dense
// ordinal set: a single announced call with ordinal 1 is an
// unsuccessful completion (a model error), not a protocol error,
// and no tools execute.
func TestUnsuccessfulCompletionDoesNotRequireDenseOrdinals(t *testing.T) {
	cases := map[string]struct {
		reason model.FinishReason
		want   string
	}{
		"length": {
			reason: model.FinishReasonLength,
			want:   "model invocation ended: output length limit",
		},
		"content filter": {
			reason: model.FinishReasonContentFilter,
			want:   "model invocation ended: content filter",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			mem := memory.New()
			executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) {
				return "4", nil
			})
			registry := newScriptedRegistry()
			registry.add("calculator", calculatorDef(), executor)
			kernel := mustKernel(t,
				newScriptedModel([]scriptStep{
					scriptCallStart("call-1", "calculator", 1),
					scriptArgsDelta("call-1", `{"a":2,"b":2}`),
					scriptCompleted(c.reason, usageOf(10, 5)),
				}),
				registry, mem)

			handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "add"))
			result := waitResult(t, handle)
			if result.Status != domain.RunStatusFailed || result.Failure == nil ||
				result.Failure.Code != domain.ErrorModel {
				t.Fatalf("Run result = %+v, want failed with model_error", result)
			}
			if result.Failure.Message != c.want {
				t.Errorf("Run failure message = %q, want %q", result.Failure.Message, c.want)
			}
			if executor.CallCount() != 0 {
				t.Errorf("executor calls = %d, want 0 (no tools execute on an unsuccessful completion)", executor.CallCount())
			}
			if result.Usage.ModelInvocations != 1 || result.Usage.Input.KnownSum != 10 ||
				result.Usage.Input.ReportedInvocations != 1 || result.Usage.Output.KnownSum != 5 ||
				result.Usage.Output.ReportedInvocations != 1 || result.Usage.Total.KnownSum != 15 ||
				result.Usage.Total.ReportedInvocations != 1 {
				t.Errorf("usage = %+v, want 1 invocation with input 10, output 5, total 15", result.Usage)
			}
		})
	}
}
