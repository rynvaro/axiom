// Terminal-publication tests for issue #44. These run the real
// Kernel from package axiom_test and prove, from the consumer's side,
// the publication boundary of the unified terminal finalizer:
// cancellation is accepted only until the engine publishes the
// immutable terminal snapshot; once a terminal event (or the normal
// end of the stream after it) is observed, a subsequent Cancel
// returns false. Wait stays authoritative and independent of event
// consumption throughout, including for detached and overflowed
// consumers and for the exceptional terminal-storage-failure path.
package kernel_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/rynvaro/axiom"
	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/model"
	"github.com/rynvaro/axiom/store/memory"
)

// drainToEOF reads the event stream until normal exhaustion (io.EOF)
// and returns the events delivered before it. The terminal event is
// the last one delivered; the next read reports EOF.
func drainToEOF(t *testing.T, handle axiom.RunHandle) []event.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	var events []event.Event
	for {
		ev, err := handle.Events().Next(ctx)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return events
			}
			t.Fatalf("Next = %v, want io.EOF after the terminal event", err)
		}
		events = append(events, ev)
	}
}

func TestCancelAfterTerminalEventEOFRefused(t *testing.T) {
	// Ordinary final assistant path: the Run completes through
	// commitAssistant, and the terminal snapshot is published
	// before run.completed becomes observable. Draining to EOF and
	// then cancelling must be refused.
	mem := memory.New()
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	events := drainToEOF(t, handle)
	if got := eventTypes(events); len(got) == 0 || got[len(got)-1] != event.EventRunCompleted {
		t.Fatalf("event types = %v, want the last event to be run.completed", got)
	}
	if handle.Cancel() {
		t.Error("Cancel after the terminal event and EOF should return false")
	}
	if result := waitResult(t, handle); result.Status != domain.RunStatusCompleted || result.Final == nil || result.Final.Text != "done" {
		t.Errorf("Run result = %+v, want completed with final text %q", result, "done")
	}
}

func TestCancelAfterCancelledTerminalEventRefused(t *testing.T) {
	// Cancellation path: Cancel is accepted while the model is
	// parked, the Run ends Cancelled, and a Cancel after the
	// run.cancelled event is refused.
	mem := memory.New()
	gate := newScriptGate()
	defer gate.Release()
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
		t.Fatal("Cancel should be accepted while the Run is parked at the model gate")
	}
	gate.Release()
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	if got := eventTypes(events); len(got) == 0 || got[len(got)-1] != event.EventRunCancelled {
		t.Fatalf("event types = %v, want the last event to be run.cancelled", got)
	}
	if handle.Cancel() {
		t.Error("Cancel after the run.cancelled event should return false")
	}
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCancelled {
		t.Fatalf("Run status = %v, want cancelled", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorCancelled {
		t.Fatalf("Run failure = %+v, want cancelled", result.Failure)
	}
}

func TestCancelAfterStorageErrorTerminalEventRefused(t *testing.T) {
	// Normal storage-error termination: the model step-start commit
	// fails, the Run resolves through a legal Failed terminal
	// commit, and a Cancel after the run.failed event is refused.
	mem := memory.New()
	failing := newFailingStore(mem)
	failing.failNthCommitRun(2)
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), failing)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	if got := eventTypes(events); len(got) != 2 || got[0] != event.EventRunStarted || got[1] != event.EventRunFailed {
		t.Fatalf("event types = %v, want [run.started run.failed]", got)
	}
	if handle.Cancel() {
		t.Error("Cancel after the run.failed event should return false")
	}
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed {
		t.Fatalf("Run status = %v, want failed", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorStorage {
		t.Fatalf("Run failure = %+v, want storage_error", result.Failure)
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if snap.Status != domain.RunStatusFailed {
		t.Errorf("GetRun status = %v, want failed (the legal terminal commit landed)", snap.Status)
	}
}

func TestCancelDuringAbortRunCleanupAccepted(t *testing.T) {
	// Exceptional path: every terminal commit fails, so the Run
	// resolves through the bounded AbortRun cleanup. The terminal
	// outcome is already determined (Failed/storage_error), but the
	// live snapshot is not published until the cleanup finishes:
	// a Cancel accepted during the cleanup window must not change
	// the outcome. This is the deliberate trade-off of the uniform
	// handle lifecycle: acceptance is decided at publication, not
	// at the terminal decision.
	mem := memory.New()
	failing := newFailingStore(mem)
	failing.failTerminalCommits()
	abortGate := newScriptGate()
	failing.setAbortGate(abortGate)
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), failing)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	select {
	case <-abortGate.Entered():
	case <-time.After(testTimeout):
		t.Fatal("AbortRun did not start")
	}
	if !handle.Cancel() {
		t.Fatal("Cancel should be accepted while the exceptional cleanup is still running")
	}
	abortGate.Release()
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed {
		t.Fatalf("Run status = %v, want failed (the accepted Cancel must not change the determined outcome)", result.Status)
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
}

func TestCancelAfterExceptionalTerminalEventRefused(t *testing.T) {
	// Exceptional path: every terminal commit fails, the Run
	// resolves Failed with storage_error, and a Cancel after the
	// run.failed event is refused. The event describes unpersisted
	// state: GetRun still shows the last nonterminal snapshot.
	mem := memory.New()
	failing := newFailingStore(mem)
	failing.failTerminalCommits()
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), failing)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	if got := eventTypes(events); len(got) == 0 || got[len(got)-1] != event.EventRunFailed {
		t.Fatalf("event types = %v, want the last event to be run.failed", got)
	}
	if handle.Cancel() {
		t.Error("Cancel after the exceptional run.failed event should return false")
	}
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
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if snap.Status != domain.RunStatusRunning {
		t.Errorf("GetRun status = %v, want running (the terminal commit never landed)", snap.Status)
	}
}

func TestCancelAfterExceptionalCleanupFailureRefused(t *testing.T) {
	// Exceptional path with a failed cleanup: terminal commits fail
	// and AbortRun fails. The Run still resolves Failed with
	// storage_error naming the cleanup failure, a Cancel after the
	// run.failed event is refused, and the Session stays
	// unavailable: a later Start is rejected with session_busy.
	mem := memory.New()
	failing := newFailingStore(mem)
	failing.failTerminalCommits()
	failing.failAbortRun = true
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), failing)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	if got := eventTypes(events); len(got) == 0 || got[len(got)-1] != event.EventRunFailed {
		t.Fatalf("event types = %v, want the last event to be run.failed", got)
	}
	if handle.Cancel() {
		t.Error("Cancel after the run.failed event should return false")
	}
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
	_, err = kernel.Start(context.Background(), testRequest(testAgent(), "retry"))
	var runErr *domain.RunError
	if !errors.As(err, &runErr) || runErr.Code != domain.ErrorSessionBusy {
		t.Errorf("retry Start = %v, want session_busy (the reservation was not released)", err)
	}
}

func TestDetachedObserverCancelAfterTerminalRefused(t *testing.T) {
	// A consumer that detached early never observes the terminal
	// event, yet Cancel is still refused once the Run resolved:
	// the publication boundary is the published snapshot, not the
	// event delivery. Wait stays authoritative without any further
	// consumption.
	mem := memory.New()
	gate := newScriptGate()
	defer gate.Release()
	kernel := mustKernel(t,
		newScriptedModel([]scriptStep{scriptGateStep(gate), scriptTextDelta("done"), scriptCompleted(model.FinishReasonStop, nil)}),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	ev, err := handle.Events().Next(ctx)
	if err != nil || ev.Type != event.EventRunStarted {
		t.Fatalf("first event = %+v, %v; want run.started", ev, err)
	}
	if err := handle.Events().Close(); err != nil {
		t.Fatalf("Events().Close should not fail: %v", err)
	}
	gate.Release()
	if result := waitResult(t, handle); result.Status != domain.RunStatusCompleted || result.Final == nil || result.Final.Text != "done" {
		t.Fatalf("Run result = %+v, want completed with final text %q", result, "done")
	}
	if handle.Cancel() {
		t.Error("Cancel after terminal resolution should return false")
	}
}

func TestOverflowedObserverCancelAfterTerminalRefused(t *testing.T) {
	// 300 text deltas with no consumer reading overflow the 256
	// event buffer and detach the consumer, but the Run still
	// completes normally and Cancel is refused afterwards. Wait
	// stays authoritative; the overflow error is reported on the
	// next read.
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
	if handle.Cancel() {
		t.Error("Cancel after terminal resolution should return false")
	}
	_, err := drainEvents(t, handle)
	if !errors.Is(err, event.ErrEventOverflow) {
		t.Errorf("drainEvents = %v, want ErrEventOverflow", err)
	}
}

func TestWaitIndependentOfConsumption(t *testing.T) {
	// Wait alone returns the terminal result without any event
	// consumption at all; a later Cancel is refused.
	mem := memory.New()
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	if result := waitResult(t, handle); result.Status != domain.RunStatusCompleted || result.Final == nil || result.Final.Text != "done" {
		t.Fatalf("Run result = %+v, want completed with final text %q", result, "done")
	}
	if handle.Cancel() {
		t.Error("Cancel after terminal resolution should return false")
	}
}
