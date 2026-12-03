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

func TestMaxStepsBudget(t *testing.T) {
	// MaxSteps counts steps, and every step start checks the
	// budget first. With a budget of 2, a tool_calls round (model
	// step + tool step) exhausts the budget before a second model
	// round is allowed.
	mem := memory.New()
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) { return "4", nil })
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), executor)
	fake := newScriptedModel(
		scriptToolCallsResponse(nil, domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"a":2,"b":2}`}),
		scriptStopResponse("done", nil),
	)
	kernel := mustKernel(t, fake, registry, mem)

	req := testRequest(testAgent("calculator"), "add")
	req.Limits = &domain.RunLimits{MaxSteps: 2, Timeout: 30 * time.Second}
	handle := mustStart(t, kernel, req)
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed {
		t.Fatalf("Run status = %v, want failed", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorLimitExceeded {
		t.Fatalf("Run failure = %+v, want limit_exceeded", result.Failure)
	}
	if fake.StreamCalls() != 1 {
		t.Errorf("model Stream calls = %d, want 1 (no second round after the budget is exhausted)", fake.StreamCalls())
	}
	if executor.CallCount() != 1 {
		t.Errorf("executor calls = %d, want 1 (the tool step ran within the budget)", executor.CallCount())
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if len(snap.Steps) != 2 {
		t.Errorf("steps = %d, want 2 (model + tool)", len(snap.Steps))
	}
	if len(snap.Transcript) != 3 {
		t.Errorf("transcript has %d messages, want 3 (user, assistant, tool result)", len(snap.Transcript))
	}

	// Boundary: with a budget of 1, the model step runs but the
	// tool step is refused before the executor is invoked.
	executor2 := newScriptedExecutor(func(call domain.ToolCall) (string, error) { return "4", nil })
	registry2 := newScriptedRegistry()
	registry2.add("calculator", calculatorDef(), executor2)
	kernel2 := mustKernel(t,
		newScriptedModel(
			scriptToolCallsResponse(nil, domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"a":2,"b":2}`}),
			scriptStopResponse("done", nil),
		),
		registry2, memory.New())
	req2 := testRequest(testAgent("calculator"), "add")
	req2.Limits = &domain.RunLimits{MaxSteps: 1, Timeout: 30 * time.Second}
	handle2 := mustStart(t, kernel2, req2)
	result2 := waitResult(t, handle2)
	if result2.Status != domain.RunStatusFailed || result2.Failure == nil || result2.Failure.Code != domain.ErrorLimitExceeded {
		t.Fatalf("budget-1 Run result = %+v, want failed with limit_exceeded", result2)
	}
	if executor2.CallCount() != 0 {
		t.Errorf("executor calls = %d, want 0 (the tool step is refused at the budget edge)", executor2.CallCount())
	}
	snap2, err := kernel2.GetRun(context.Background(), handle2.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if len(snap2.Steps) != 1 || len(snap2.Transcript) != 2 {
		t.Errorf("budget-1 Run has %d steps and %d transcript messages, want 1 step (model) and 2 messages (user, assistant)", len(snap2.Steps), len(snap2.Transcript))
	}

	// Boundary: a single-step Run fits exactly in a budget of 1.
	kernel3 := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), memory.New())
	req3 := testRequest(testAgent(), "hi")
	req3.Limits = &domain.RunLimits{MaxSteps: 1, Timeout: 30 * time.Second}
	handle3 := mustStart(t, kernel3, req3)
	if result := waitResult(t, handle3); result.Status != domain.RunStatusCompleted {
		t.Errorf("single-step Run status = %v, want completed", result.Status)
	}
}

func TestStepStartCommitFailure(t *testing.T) {
	// The model step-start commit is the second CommitRun (after
	// Created->Running). Failing it must fail the Run with
	// storage_error without invoking the model at all.
	mem := memory.New()
	failing := newFailingStore(mem)
	failing.failNthCommitRun(2)
	fake := newScriptedModel(scriptStopResponse("done", nil))
	kernel := mustKernel(t, fake, newScriptedRegistry(), failing)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed {
		t.Fatalf("Run status = %v, want failed", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorStorage {
		t.Fatalf("Run failure = %+v, want storage_error", result.Failure)
	}
	if fake.StreamCalls() != 0 {
		t.Errorf("model Stream calls = %d, want 0 (a failed step start never invokes the model)", fake.StreamCalls())
	}
	// The legal Failed terminal commit landed: GetRun shows the
	// Failed Run, and the Session is released.
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if snap.Status != domain.RunStatusFailed {
		t.Errorf("GetRun status = %v, want failed", snap.Status)
	}
	if failing.CommitRuns() != 3 {
		t.Errorf("CommitRun calls = %d, want 3 (Running, failed step start, terminal Failed)", failing.CommitRuns())
	}
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	if got := eventTypes(events); len(got) != 2 || got[0] != event.EventRunStarted || got[1] != event.EventRunFailed {
		t.Errorf("event types = %v, want [run.started run.failed] (no model.started: the step never started)", got)
	}
	next := mustStart(t, kernel, testRequest(testAgent(), "retry"))
	if result := waitResult(t, next); result.Status != domain.RunStatusCompleted {
		t.Errorf("retry Run status = %v, want completed (the reservation was released)", result.Status)
	}
}

func TestRunningCommitFailure(t *testing.T) {
	// The Created->Running commit is the first CommitRun. Failing
	// it must fail the Run with storage_error without invoking
	// anything.
	mem := memory.New()
	failing := newFailingStore(mem)
	failing.failNthCommitRun(1)
	fake := newScriptedModel(scriptStopResponse("done", nil))
	kernel := mustKernel(t, fake, newScriptedRegistry(), failing)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed {
		t.Fatalf("Run status = %v, want failed", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorStorage {
		t.Fatalf("Run failure = %+v, want storage_error", result.Failure)
	}
	if fake.StreamCalls() != 0 {
		t.Errorf("model Stream calls = %d, want 0", fake.StreamCalls())
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if snap.Status != domain.RunStatusFailed {
		t.Errorf("GetRun status = %v, want failed", snap.Status)
	}
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	if got := eventTypes(events); len(got) != 1 || got[0] != event.EventRunFailed {
		t.Errorf("event types = %v, want [run.failed] only (run.started is emitted only after the Running commit lands)", got)
	}
}

func TestTerminalCommitFailure(t *testing.T) {
	// Every terminal commit fails. The Run resolves Failed with
	// storage_error through the exceptional path: AbortRun runs on
	// a fresh bounded context, the last nonterminal snapshot stays
	// in the Store, and the Session is released.
	mem := memory.New()
	failing := newFailingStore(mem)
	failing.failTerminalCommits()
	fake := newScriptedModel(scriptStopResponse("done", nil))
	kernel := mustKernel(t, fake, newScriptedRegistry(), failing)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed {
		t.Fatalf("Run status = %v, want failed", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorStorage {
		t.Fatalf("Run failure = %+v, want storage_error", result.Failure)
	}
	if result.Final != nil {
		t.Errorf("final message = %+v, want nil (the terminal commit never landed)", result.Final)
	}
	if failing.AbortRuns() != 1 {
		t.Errorf("AbortRun calls = %d, want 1", failing.AbortRuns())
	}
	// GetRun shows the last nonterminal snapshot: Running, with
	// the model step still Running. The live result is Failed.
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if snap.Status != domain.RunStatusRunning {
		t.Errorf("GetRun status = %v, want running (the terminal commit never landed)", snap.Status)
	}
	if len(snap.Steps) != 1 || snap.Steps[0].Status != domain.StepStatusRunning {
		t.Errorf("GetRun steps = %+v, want one Running model step", snap.Steps)
	}
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	wantTypes := []event.Type{
		event.EventRunStarted,
		event.EventModelStarted,
		event.EventMessageDelta,
		event.EventRunFailed,
	}
	if got := eventTypes(events); len(got) != len(wantTypes) {
		t.Fatalf("event types = %v, want %v (no model.completed: the terminal commit failed)", got, wantTypes)
	} else {
		for i, want := range wantTypes {
			if got[i] != want {
				t.Errorf("event %d type = %v, want %v", i, got[i], want)
			}
		}
	}
	// The Session was released by the successful AbortRun, so a
	// later Start succeeds. The retry uses a fresh kernel over the
	// same memory store (the failing decorator stays attached to
	// the first kernel) and a fresh model script.
	kernel2 := mustKernel(t,
		newScriptedModel(scriptStopResponse("retry done", nil)),
		newScriptedRegistry(), mem)
	next := mustStart(t, kernel2, testRequest(testAgent(), "retry"))
	if result := waitResult(t, next); result.Status != domain.RunStatusCompleted {
		t.Errorf("retry Run status = %v, want completed", result.Status)
	}
}

func TestAbortRunFailure(t *testing.T) {
	// Terminal commits fail AND AbortRun fails. The Run still
	// resolves Failed with storage_error, but the failure message
	// names the cleanup failure explicitly, and the Session stays
	// reserved: a later Start is rejected with session_busy.
	mem := memory.New()
	failing := newFailingStore(mem)
	failing.failTerminalCommits()
	failing.failAbortRun = true
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), failing)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed {
		t.Fatalf("Run status = %v, want failed", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorStorage {
		t.Fatalf("Run failure = %+v, want storage_error", result.Failure)
	}
	if !strings.Contains(result.Failure.Message, "session cleanup failed") {
		t.Errorf("Run failure message = %q, want it to name the cleanup failure", result.Failure.Message)
	}
	if failing.AbortRuns() != 1 {
		t.Errorf("AbortRun calls = %d, want 1 (the bounded cleanup attempt ran once)", failing.AbortRuns())
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if snap.Status != domain.RunStatusRunning {
		t.Errorf("GetRun status = %v, want running (no terminal state could be persisted)", snap.Status)
	}
	_, err = kernel.Start(context.Background(), testRequest(testAgent(), "retry"))
	var runErr *domain.RunError
	if !errors.As(err, &runErr) || runErr.Code != domain.ErrorSessionBusy {
		t.Errorf("retry Start = %v, want session_busy (the reservation was not released)", err)
	}
}

func TestEventOverflow(t *testing.T) {
	// 300 text deltas with no consumer reading overflow the 256
	// event buffer. The consumer is detached with ErrEventOverflow,
	// but the Run itself still completes normally.
	mem := memory.New()
	steps := make([]scriptStep, 0, 301)
	for range 300 {
		steps = append(steps, scriptTextDelta("x"))
	}
	steps = append(steps, scriptCompleted(model.FinishReasonStop, nil))
	kernel := mustKernel(t,
		newScriptedModel(steps),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	if result := waitResult(t, handle); result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed (overflow detaches the consumer, it never stops the Run)", result.Status)
	}
	_, err := drainEvents(t, handle)
	if !errors.Is(err, event.ErrEventOverflow) {
		t.Errorf("drainEvents = %v, want ErrEventOverflow", err)
	}
}

func TestInterruptedBatchIsolate(t *testing.T) {
	// An invariant violation interrupts a two-call batch after
	// the first call succeeded. Under Isolate, the Failed Run
	// publishes nothing to the Session history.
	mem := memory.New()
	calls := 0
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) {
		calls++
		if call.ID == "call-2" {
			return "", tool.ErrToolInvariant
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
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed || result.Failure == nil || result.Failure.Code != domain.ErrorInternal {
		t.Fatalf("Run result = %+v, want failed with internal_error", result)
	}
	if calls != 2 {
		t.Errorf("executor calls = %d, want 2 (call-1 ran, call-2 raised the invariant)", calls)
	}
	session, err := mem.LoadSession(context.Background(), "s1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if len(session.History) != 0 {
		t.Errorf("session history has %d messages, want 0 (Isolate publishes nothing from a failed Run)", len(session.History))
	}
	if len(session.FailureNotices) != 0 {
		t.Errorf("failure notices = %+v, want none under Isolate", session.FailureNotices)
	}
	if session.ActiveRunID != "" {
		t.Errorf("ActiveRunID = %q, want empty (the reservation was released)", session.ActiveRunID)
	}
}

func TestInterruptedBatchRetain(t *testing.T) {
	// The same interrupted batch under Retain publishes the
	// longest valid prefix (the user message only) plus a notice
	// marking the batch incomplete.
	mem := memory.New()
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) {
		if call.ID == "call-2" {
			return "", tool.ErrToolInvariant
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

	retain := domain.FailureHistoryRetain
	req := testRequest(testAgent("calculator"), "add")
	req.FailureHistoryPolicy = &retain
	handle := mustStart(t, kernel, req)
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed || result.Failure == nil || result.Failure.Code != domain.ErrorInternal {
		t.Fatalf("Run result = %+v, want failed with internal_error", result)
	}
	session, err := mem.LoadSession(context.Background(), "s1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if len(session.History) != 1 || session.History[0].Text != "add" {
		t.Errorf("session history = %+v, want only the user message (the incomplete batch is excluded)", session.History)
	}
	if len(session.FailureNotices) != 1 {
		t.Fatalf("failure notices = %+v, want one notice", session.FailureNotices)
	}
	notice := session.FailureNotices[0]
	if notice.Status != domain.RunStatusFailed || !notice.IncompleteToolBatch {
		t.Errorf("notice = %+v, want a Failed notice with IncompleteToolBatch=true", notice)
	}
	if notice.AfterMessageID != session.History[0].ID {
		t.Errorf("notice AfterMessageID = %q, want %q (the last retained message)", notice.AfterMessageID, session.History[0].ID)
	}
	// The notice reaches the next Run's model request.
	fake := newScriptedModel(scriptStopResponse("noted", nil))
	kernel2 := mustKernel(t, fake, newScriptedRegistry(), mem)
	next := mustStart(t, kernel2, testRequest(testAgent(), "continue"))
	if result := waitResult(t, next); result.Status != domain.RunStatusCompleted {
		t.Fatalf("next Run status = %v, want completed", result.Status)
	}
	reqs := fake.Requests()
	if len(reqs) != 1 || len(reqs[0].FailureNotices) != 1 || !reqs[0].FailureNotices[0].IncompleteToolBatch {
		t.Errorf("next request failure notices = %+v, want the retained notice", reqs[0].FailureNotices)
	}
}

func TestFailedRunUnderIsolateKeepsSessionUsable(t *testing.T) {
	// A failed Run under the default Isolate policy leaves the
	// Session usable: the next Run sees only the earlier
	// completed history, with no failure notice.
	mem := memory.New()
	kernel := mustKernel(t,
		newScriptedModel(
			scriptStopResponse("first", nil),
			[]scriptStep{scriptErrorStep(errors.New("boom"))},
			scriptStopResponse("third", nil),
		),
		newScriptedRegistry(), mem)

	first := mustStart(t, kernel, testRequest(testAgent(), "one"))
	if result := waitResult(t, first); result.Status != domain.RunStatusCompleted {
		t.Fatalf("first Run status = %v, want completed", result.Status)
	}
	second := mustStart(t, kernel, testRequest(testAgent(), "two"))
	if result := waitResult(t, second); result.Status != domain.RunStatusFailed {
		t.Fatalf("second Run status = %v, want failed", result.Status)
	}
	third := mustStart(t, kernel, testRequest(testAgent(), "three"))
	if result := waitResult(t, third); result.Status != domain.RunStatusCompleted {
		t.Fatalf("third Run status = %v, want completed", result.Status)
	}
	session, err := mem.LoadSession(context.Background(), "s1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	// History: first Run's two messages + third Run's two. The
	// failed second Run contributed nothing.
	if len(session.History) != 4 {
		t.Fatalf("session history has %d messages, want 4", len(session.History))
	}
	if session.History[0].Text != "one" || session.History[2].Text != "three" {
		t.Errorf("session history = %+v, want the first and third Runs' transcripts", session.History)
	}
}

func TestFirstTerminalCommitFailureIsExceptional(t *testing.T) {
	// Only the first terminal commit fails. The Run must resolve
	// Failed with storage_error through the exceptional path: no
	// second terminal write is attempted, so under Retain nothing
	// is published and the Session keeps no history or notices.
	mem := memory.New()
	failing := newFailingStore(mem)
	failing.failFirstTerminalCommit()
	fake := newScriptedModel(scriptStopResponse("done", usageOf(10, 5)))
	kernel := mustKernel(t, fake, newScriptedRegistry(), failing)

	agent := testAgent()
	agent.FailureHistoryPolicy = domain.FailureHistoryRetain
	handle := mustStart(t, kernel, testRequest(agent, "hi"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed {
		t.Fatalf("Run status = %v, want failed", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorStorage {
		t.Fatalf("Run failure = %+v, want storage_error", result.Failure)
	}
	if result.Final != nil {
		t.Errorf("final message = %+v, want nil (the terminal commit never landed)", result.Final)
	}
	if failing.TerminalCommits() != 1 {
		t.Errorf("terminal CommitRun calls = %d, want 1 (no second terminal write)", failing.TerminalCommits())
	}
	if failing.AbortRuns() != 1 {
		t.Errorf("AbortRun calls = %d, want 1", failing.AbortRuns())
	}
	// Nothing was published: the Session has no history and no
	// failure notice, even under Retain.
	session, err := mem.LoadSession(context.Background(), "s1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if len(session.History) != 0 || len(session.FailureNotices) != 0 {
		t.Errorf("session history = %+v, notices = %+v, want both empty (a failed terminal commit publishes nothing)", session.History, session.FailureNotices)
	}
	// GetRun shows the last nonterminal snapshot: Running, with
	// the model step still Running.
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if snap.Status != domain.RunStatusRunning {
		t.Errorf("GetRun status = %v, want running (the terminal commit never landed)", snap.Status)
	}
	if len(snap.Steps) != 1 || snap.Steps[0].Status != domain.StepStatusRunning {
		t.Errorf("GetRun steps = %+v, want one Running model step", snap.Steps)
	}
}

func TestTerminalCommitGateCancellationLoses(t *testing.T) {
	// Cancellation during an already-started successful terminal
	// commit loses: the commit was in flight before the cancel,
	// and it lands, so the Run completes.
	mem := memory.New()
	failing := newFailingStore(mem)
	gate := newScriptGate()
	failing.setTerminalGate(gate)
	fake := newScriptedModel(scriptStopResponse("done", nil))
	kernel := mustKernel(t, fake, newScriptedRegistry(), failing)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	select {
	case <-gate.Entered():
	case <-time.After(testTimeout):
		t.Fatal("terminal commit did not start")
	}
	// The terminal commit is in flight when Cancel is accepted.
	if !handle.Cancel() {
		t.Fatal("Cancel should be accepted while the Run is Running")
	}
	gate.Release()
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed (the in-flight terminal commit wins over the cancel)", result.Status)
	}
	if result.Final == nil || result.Final.Text != "done" {
		t.Fatalf("final message = %+v, want the committed answer", result.Final)
	}
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	types := eventTypes(events)
	if types[len(types)-1] != event.EventRunCompleted {
		t.Errorf("last event = %v, want run.completed (not run.cancelled)", types[len(types)-1])
	}
}

func TestToolResultCommitFailure(t *testing.T) {
	// The tool result's outcome commit fails, separately from a
	// step-start failure: the executor already ran, but the result
	// never persists. The Run fails with storage_error through a
	// legal Failed terminal commit, and the second model round
	// never runs.
	mem := memory.New()
	failing := newFailingStore(mem)
	failing.failFirstToolResultCommit()
	executor := newScriptedExecutor(func(call domain.ToolCall) (string, error) { return "4", nil })
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), executor)
	fake := newScriptedModel(
		scriptToolCallsResponse(nil, domain.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"a":2,"b":2}`}),
		scriptStopResponse("done", nil),
	)
	kernel := mustKernel(t, fake, registry, failing)

	handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "add"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed {
		t.Fatalf("Run status = %v, want failed", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorStorage {
		t.Fatalf("Run failure = %+v, want storage_error", result.Failure)
	}
	if executor.CallCount() != 1 {
		t.Errorf("executor calls = %d, want 1 (the call ran; only its result commit failed)", executor.CallCount())
	}
	if fake.StreamCalls() != 1 {
		t.Errorf("model Stream calls = %d, want 1 (no second round after the failed outcome commit)", fake.StreamCalls())
	}
	// GetRun shows the legal Failed terminal commit: the assistant
	// tool_calls message is there, but no tool message was ever
	// persisted.
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if snap.Status != domain.RunStatusFailed {
		t.Errorf("GetRun status = %v, want failed", snap.Status)
	}
	for _, msg := range snap.Transcript {
		if msg.Role == domain.MessageRoleTool {
			t.Errorf("transcript contains a tool message %v, want none (the result commit failed)", msg)
		}
	}
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	for _, ev := range events {
		if ev.Type == event.EventToolCompleted || ev.Type == event.EventToolFailed {
			t.Errorf("unexpected event %v (the tool result was never committed)", ev.Type)
		}
	}
}

func TestTerminalCommitFailurePreservesUsage(t *testing.T) {
	// The model attempt reported valid usage, but the terminal
	// commit failed. The live result keeps the actual accounting;
	// the stored snapshot keeps the last committed usage, which
	// predates the attempt.
	mem := memory.New()
	failing := newFailingStore(mem)
	failing.failTerminalCommits()
	fake := newScriptedModel(scriptStopResponse("done", usageOf(10, 5)))
	kernel := mustKernel(t, fake, newScriptedRegistry(), failing)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed {
		t.Fatalf("Run status = %v, want failed", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorStorage {
		t.Fatalf("Run failure = %+v, want storage_error", result.Failure)
	}
	if result.Final != nil {
		t.Errorf("final message = %+v, want nil (the terminal commit never landed)", result.Final)
	}
	// The live result counts the attempt that actually happened.
	if result.Usage.ModelInvocations != 1 || result.Usage.Input.KnownSum != 10 || result.Usage.Output.KnownSum != 5 || result.Usage.Total.KnownSum != 15 {
		t.Errorf("usage = %+v, want 1 invocation with input 10, output 5, total 15", result.Usage)
	}
	// The stored snapshot is unchanged: the step-start commit
	// recorded usage before the attempt.
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if snap.Status != domain.RunStatusRunning {
		t.Errorf("GetRun status = %v, want running", snap.Status)
	}
	if snap.Usage.ModelInvocations != 0 {
		t.Errorf("stored usage = %+v, want 0 invocations (the attempt was never committed)", snap.Usage)
	}
}
