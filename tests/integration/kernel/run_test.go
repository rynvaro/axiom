package kernel_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/model"
	"github.com/rynvaro/axiom/store/memory"
)

func TestRunCompletesWithFinalAnswer(t *testing.T) {
	mem := memory.New()
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), newScriptedExecutor(nil))
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", usageOf(10, 5))),
		registry, mem)

	handle := mustStart(t, kernel, testRequest(testAgent("calculator"), "add 1 and 2"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed", result.Status)
	}
	if result.Final == nil || result.Final.Text != "done" {
		t.Fatalf("final message = %+v, want text %q", result.Final, "done")
	}
	if result.Usage.ModelInvocations != 1 || result.Usage.Input.KnownSum != 10 || result.Usage.Output.KnownSum != 5 {
		t.Errorf("usage = %+v, want 1 invocation with input 10 and output 5", result.Usage)
	}
	if result.Failure != nil {
		t.Errorf("failure = %v, want nil", result.Failure)
	}

	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if snap.Status != domain.RunStatusCompleted || len(snap.Transcript) != 2 {
		t.Errorf("snapshot status = %v with %d messages, want completed with 2", snap.Status, len(snap.Transcript))
	}
	if snap.Transcript[0].Role != domain.MessageRoleUser || snap.Transcript[0].Text != "add 1 and 2" {
		t.Errorf("first transcript message = %+v, want the user input", snap.Transcript[0])
	}
	if snap.Transcript[1].Role != domain.MessageRoleAssistant || snap.Transcript[1].Text != "done" {
		t.Errorf("second transcript message = %+v, want the final answer", snap.Transcript[1])
	}
	if snap.FinalMessageID != snap.Transcript[1].ID {
		t.Errorf("FinalMessageID = %q, want %q", snap.FinalMessageID, snap.Transcript[1].ID)
	}

	session, err := mem.LoadSession(context.Background(), "s1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if len(session.History) != 2 {
		t.Fatalf("session history has %d messages, want 2 (the completed transcript was published)", len(session.History))
	}
	if session.ActiveRunID != "" {
		t.Errorf("ActiveRunID = %q, want empty (the reservation was released)", session.ActiveRunID)
	}

	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	wantTypes := []event.Type{
		event.EventRunStarted,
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
	for i, ev := range events {
		if ev.Sequence != uint64(i+1) {
			t.Errorf("event %d sequence = %d, want %d", i, ev.Sequence, i+1)
		}
		if ev.Version != 1 {
			t.Errorf("event %d version = %d, want 1", i, ev.Version)
		}
		if ev.Ref != handle.Ref() {
			t.Errorf("event %d ref = %+v, want %+v", i, ev.Ref, handle.Ref())
		}
	}
	if events[5].Result == nil || events[5].Result.Status != domain.RunStatusCompleted {
		t.Errorf("run.completed event result = %+v, want the completed result", events[5].Result)
	}
}

func TestWaitCalledTwiceAndCancelledWait(t *testing.T) {
	mem := memory.New()
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	first := waitResult(t, handle)
	// Mutating the first result must not affect the second: each
	// Wait returns an independently owned copy.
	first.Final.Text = "mutated"
	second := waitResult(t, handle)
	if second.Final == nil || second.Final.Text != "done" {
		t.Errorf("second Wait final text = %v, want %q", second.Final, "done")
	}
	if second.Status != domain.RunStatusCompleted {
		t.Errorf("second Wait status = %v, want completed", second.Status)
	}

	// A cancelled Wait context cancels only that wait: the Run is
	// unaffected, and a later Wait still returns the result.
	gate := newScriptGate()
	kernel2 := mustKernel(t,
		newScriptedModel([]scriptStep{scriptGateStep(gate), scriptTextDelta("later"), scriptCompleted(model.FinishReasonStop, nil)}),
		newScriptedRegistry(), memory.New())
	second2 := mustStart(t, kernel2, testRequest(testAgent(), "later"))
	select {
	case <-gate.Entered():
	case <-time.After(testTimeout):
		t.Fatal("Run did not reach the model gate")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := second2.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Wait with a cancelled context = %v, want context.Canceled", err)
	}
	gate.Release()
	if result := waitResult(t, second2); result.Status != domain.RunStatusCompleted {
		t.Errorf("Run status after a cancelled Wait = %v, want completed", result.Status)
	}
}

func TestCancelBeforeStart(t *testing.T) {
	mem := memory.New()
	fake := newScriptedModel(scriptStopResponse("done", nil))
	// The parent is cancelled by the BeginRun decorator, after the
	// reservation succeeds but before the Run goroutine starts:
	// the Run must end Cancelled from Created, never entering
	// Running and never invoking the model. The cancellation
	// happens before the goroutine is launched, so no race with
	// it exists; the gated active-run cancellation case stays in
	// TestCancelFirstAcceptedOnly.
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	cancelling := &cancelOnBeginRunStore{Store: mem, cancel: cancelParent}
	kernel := mustKernel(t, fake, newScriptedRegistry(), cancelling)

	handle, err := kernel.Start(parent, testRequest(testAgent(), "hi"))
	if err != nil {
		t.Fatalf("Start should not fail: %v", err)
	}
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCancelled {
		t.Fatalf("Run status = %v, want cancelled", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorCancelled {
		t.Fatalf("Run failure = %+v, want cancelled", result.Failure)
	}
	if fake.StreamCalls() != 0 {
		t.Errorf("model Stream calls = %d, want 0 (no external invocation)", fake.StreamCalls())
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if snap.Status != domain.RunStatusCancelled {
		t.Errorf("GetRun status = %v, want cancelled", snap.Status)
	}
	if len(snap.Steps) != 0 {
		t.Errorf("GetRun steps = %+v, want none (the Run never entered Running)", snap.Steps)
	}
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	if got := eventTypes(events); len(got) != 1 || got[0] != event.EventRunCancelled {
		t.Errorf("event types = %v, want [run.cancelled] only (no run.started: the Run never started)", got)
	}
	// A retry works: the reservation was released.
	next := mustStart(t, kernel, testRequest(testAgent(), "retry"))
	if result := waitResult(t, next); result.Status != domain.RunStatusCompleted {
		t.Errorf("retry Run status = %v, want completed (the reservation was released)", result.Status)
	}
}

func TestCancelFirstAcceptedOnly(t *testing.T) {
	mem := memory.New()
	gate := newScriptGate()
	kernel := mustKernel(t,
		newScriptedModel([]scriptStep{scriptGateStep(gate), scriptTextDelta("done"), scriptCompleted(model.FinishReasonStop, nil)}),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	select {
	case <-gate.Entered():
	case <-time.After(testTimeout):
		t.Fatal("Run did not reach the model gate")
	}
	if !handle.Cancel() {
		t.Error("first Cancel should be accepted")
	}
	if handle.Cancel() {
		t.Error("second Cancel should return false")
	}
	if handle.Cancel() {
		t.Error("third Cancel should return false")
	}
	gate.Release()
	if result := waitResult(t, handle); result.Status != domain.RunStatusCancelled {
		t.Fatalf("Run status = %v, want cancelled", result.Status)
	}
	if handle.Cancel() {
		t.Error("Cancel after terminal resolution should return false")
	}
}

func TestParentCancellation(t *testing.T) {
	mem := memory.New()
	gate := newScriptGate()
	kernel := mustKernel(t,
		newScriptedModel([]scriptStep{scriptGateStep(gate), scriptTextDelta("done"), scriptCompleted(model.FinishReasonStop, nil)}),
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
	// The Run is parked mid-model when the parent is cancelled:
	// the outcome must be Cancelled, deterministically.
	cancelParent()
	gate.Release()
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCancelled {
		t.Fatalf("Run status = %v, want cancelled", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorCancelled {
		t.Fatalf("Run failure = %+v, want cancelled", result.Failure)
	}
}

func TestParentDeadline(t *testing.T) {
	mem := memory.New()
	gate := newScriptGate()
	kernel := mustKernel(t,
		newScriptedModel([]scriptStep{scriptGateStep(gate), scriptTextDelta("done"), scriptCompleted(model.FinishReasonStop, nil)}),
		newScriptedRegistry(), mem)

	parent, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	handle, err := kernel.Start(parent, testRequest(testAgent(), "hi"))
	if err != nil {
		t.Fatalf("Start should not fail: %v", err)
	}
	select {
	case <-gate.Entered():
	case <-time.After(testTimeout):
		t.Fatal("Run did not reach the model gate")
	}
	// The parent deadline fires while the Run is parked at the
	// gate: the outcome must be Failed with limit_exceeded.
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed {
		t.Fatalf("Run status = %v, want failed", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorLimitExceeded {
		t.Fatalf("Run failure = %+v, want limit_exceeded", result.Failure)
	}
}

func TestRunTimeout(t *testing.T) {
	mem := memory.New()
	gate := newScriptGate()
	kernel := mustKernel(t,
		newScriptedModel([]scriptStep{scriptGateStep(gate), scriptTextDelta("done"), scriptCompleted(model.FinishReasonStop, nil)}),
		newScriptedRegistry(), mem)

	req := testRequest(testAgent(), "hi")
	req.Limits = &domain.RunLimits{MaxSteps: 10, Timeout: 50 * time.Millisecond}
	handle := mustStart(t, kernel, req)
	select {
	case <-gate.Entered():
	case <-time.After(testTimeout):
		t.Fatal("Run did not reach the model gate")
	}
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed {
		t.Fatalf("Run status = %v, want failed", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorLimitExceeded {
		t.Fatalf("Run failure = %+v, want limit_exceeded", result.Failure)
	}
}

func TestTerminalRaceCancelWinsBeforeCompletion(t *testing.T) {
	mem := memory.New()
	gate := newScriptGate()
	kernel := mustKernel(t,
		newScriptedModel([]scriptStep{scriptGateStep(gate), scriptTextDelta("done"), scriptCompleted(model.FinishReasonStop, nil)}),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	select {
	case <-gate.Entered():
	case <-time.After(testTimeout):
		t.Fatal("Run did not reach the model gate")
	}
	// Cancel lands while the model is parked, before the terminal
	// decision: the Run must end Cancelled, not Completed.
	if !handle.Cancel() {
		t.Fatal("Cancel should be accepted")
	}
	gate.Release()
	if result := waitResult(t, handle); result.Status != domain.RunStatusCancelled {
		t.Fatalf("Run status = %v, want cancelled (cancellation observed before the terminal decision)", result.Status)
	}
}

func TestTerminalRaceCompletionWinsAfterTerminal(t *testing.T) {
	mem := memory.New()
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	if got := eventTypes(events); len(got) == 0 || got[len(got)-1] != event.EventRunCompleted {
		t.Fatalf("event types = %v, want the terminal event to be run.completed", got)
	}
	// The terminal commit already landed: Cancel is refused and
	// the outcome stays Completed.
	if handle.Cancel() {
		t.Error("Cancel after terminal resolution should return false")
	}
	if result := waitResult(t, handle); result.Status != domain.RunStatusCompleted {
		t.Errorf("Run status = %v, want completed", result.Status)
	}
}

func TestStepStartIsVisibleViaGetRun(t *testing.T) {
	// A step start is persisted before the external invocation, so
	// GetRun exposes the attempted step while the adapter is
	// active: GetRun reports persisted state, not a live view.
	mem := memory.New()
	gate := newScriptGate()
	kernel := mustKernel(t,
		newScriptedModel([]scriptStep{scriptGateStep(gate), scriptTextDelta("done"), scriptCompleted(model.FinishReasonStop, nil)}),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	select {
	case <-gate.Entered():
	case <-time.After(testTimeout):
		t.Fatal("Run did not reach the model gate")
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if snap.Status != domain.RunStatusRunning {
		t.Errorf("GetRun status = %v, want running", snap.Status)
	}
	if snap.Phase != domain.RunPhaseCallingModel {
		t.Errorf("GetRun phase = %v, want calling_model", snap.Phase)
	}
	if len(snap.Steps) != 1 || snap.Steps[0].Status != domain.StepStatusRunning || snap.Steps[0].Kind != domain.StepKindModel {
		t.Errorf("GetRun steps = %+v, want one Running model step", snap.Steps)
	}
	gate.Release()
	if result := waitResult(t, handle); result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed", result.Status)
	}
}

func TestLifetimeContextEndsAfterWait(t *testing.T) {
	mem := memory.New()
	fake := newScriptedModel(scriptStopResponse("done", nil))
	kernel := mustKernel(t, fake, newScriptedRegistry(), mem)

	// No separate invocation timeout: the model sees the Run
	// lifetime context itself.
	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed", result.Status)
	}
	// The lifetime context is released when the Run resolves: the
	// timer and parent registration must not outlive the Run.
	ctxs := fake.StreamContexts()
	if len(ctxs) != 1 {
		t.Fatalf("Stream contexts = %d, want 1", len(ctxs))
	}
	select {
	case <-ctxs[0].Done():
	default:
		t.Errorf("lifetime context is not done after Wait (the Run timer leaks until Timeout)")
	}
}
