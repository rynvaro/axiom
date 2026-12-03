// Consumer-independence tests for issue #10. These run the real
// Kernel from package axiom_test and prove, from the consumer's side,
// that event consumption and the Run are independent: closing the
// event stream or cancelling a read never cancels the Run, deltas
// arrive while the Run is still in flight, and the snapshots and
// event payloads a consumer receives are independently owned.
package kernel_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/model"
	"github.com/rynvaro/axiom/store/memory"
)

// consumerReadContext signals when Next reaches its empty-stream wait.
type consumerReadContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *consumerReadContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestClosingEventStreamDoesNotCancelRun(t *testing.T) {
	mem := memory.New()
	gate := newScriptGate()
	defer gate.Release()
	kernel := mustKernel(t,
		newScriptedModel([]scriptStep{scriptGateStep(gate), scriptTextDelta("done"), scriptCompleted(model.FinishReasonStop, nil)}),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	// Read the first event, then close the stream while the Run is
	// still parked at the model gate: closing detaches this
	// consumer only.
	ev, err := handle.Events().Next(ctx)
	if err != nil || ev.Type != event.EventRunStarted {
		t.Fatalf("first event = %+v, %v; want run.started", ev, err)
	}
	if err := handle.Events().Close(); err != nil {
		t.Fatalf("Events().Close should not fail: %v", err)
	}
	gate.Release()
	if result := waitResult(t, handle); result.Status != domain.RunStatusCompleted || result.Final == nil || result.Final.Text != "done" {
		t.Errorf("Run result = %+v, want completed with final text %q", result, "done")
	}
}

func TestCancelledEventReadDoesNotCancelRun(t *testing.T) {
	mem := memory.New()
	gate := newScriptGate()
	defer gate.Release()
	kernel := mustKernel(t,
		newScriptedModel([]scriptStep{scriptGateStep(gate), scriptTextDelta("done"), scriptCompleted(model.FinishReasonStop, nil)}),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	// Drain the two events emitted before the model gate, so the
	// parked read below is really waiting for the next event.
	for i := 0; i < 2; i++ {
		if _, err := handle.Events().Next(ctx); err != nil {
			t.Fatalf("drain event %d = %v", i, err)
		}
	}
	// Park a read on the stream while the Run is still at the model
	// gate, then cancel only that read.
	readCtx, cancelRead := context.WithCancel(context.Background())
	defer cancelRead()
	waitingCtx := &consumerReadContext{Context: readCtx, waiting: make(chan struct{})}
	readErr := make(chan error, 1)
	go func() {
		_, err := handle.Events().Next(waitingCtx)
		readErr <- err
	}()
	select {
	case <-gate.Entered():
	case <-time.After(testTimeout):
		t.Fatal("Run did not reach the model gate")
	}
	select {
	case <-waitingCtx.waiting:
	case <-ctx.Done():
		t.Fatal("event reader did not reach the wait boundary")
	}
	cancelRead()
	select {
	case err := <-readErr:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("cancelled read = %v, want context.Canceled", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("cancelled read did not return")
	}
	gate.Release()
	ev, err := handle.Events().Next(ctx)
	if err != nil || ev.Type != event.EventMessageDelta || ev.Delta != "done" {
		t.Fatalf("next read after cancellation = %+v, %v; want message.delta done", ev, err)
	}
	if result := waitResult(t, handle); result.Status != domain.RunStatusCompleted || result.Final == nil || result.Final.Text != "done" {
		t.Errorf("Run result = %+v, want completed with final text %q", result, "done")
	}
}

func TestDeltaArrivesWhileRunIsInFlight(t *testing.T) {
	mem := memory.New()
	gate := newScriptGate()
	defer gate.Release()
	kernel := mustKernel(t,
		newScriptedModel([]scriptStep{
			scriptTextDelta("hel"),
			scriptGateStep(gate),
			scriptTextDelta("lo!"),
			scriptCompleted(model.FinishReasonStop, nil),
		}),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	// The Run waits for the terminal result on its own goroutine so
	// the test can observe events while it is still in flight.
	type waitOutcome struct {
		result domain.RunResult
		err    error
	}
	done := make(chan waitOutcome, 1)
	waitCtx, cancelWait := context.WithTimeout(context.Background(), testTimeout)
	defer cancelWait()
	go func() {
		result, err := handle.Wait(waitCtx)
		done <- waitOutcome{result, err}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	// The first delta arrives before the model gate is released:
	// the consumer sees incremental text while the Run is still
	// running, not only after it completes.
	sawDelta := false
	for !sawDelta {
		ev, err := handle.Events().Next(ctx)
		if err != nil {
			t.Fatalf("read event = %v", err)
		}
		if ev.Type == event.EventMessageDelta {
			if ev.Delta != "hel" {
				t.Fatalf("first delta = %q, want %q", ev.Delta, "hel")
			}
			sawDelta = true
		}
	}
	select {
	case outcome := <-done:
		t.Fatalf("Run completed while the model was still gated: %+v, %v", outcome.result, outcome.err)
	default:
	}
	gate.Release()
	select {
	case outcome := <-done:
		if outcome.err != nil {
			t.Fatalf("Wait should not fail: %v", outcome.err)
		}
		if outcome.result.Status != domain.RunStatusCompleted || outcome.result.Final == nil || outcome.result.Final.Text != "hello!" {
			t.Errorf("Run result = %+v, want completed with final text %q", outcome.result, "hello!")
		}
	case <-time.After(testTimeout):
		t.Fatal("Run did not complete after the gate was released")
	}
}

func TestGetRunSnapshotIsOwnedByConsumer(t *testing.T) {
	mem := memory.New()
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	if result := waitResult(t, handle); result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed", result.Status)
	}
	first, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	// Mutating the returned snapshot must not corrupt the stored
	// Run: the consumer owns its copy.
	first.Transcript[0].Text = "mutated"
	first.Status = domain.RunStatusFailed
	second, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if second.Status != domain.RunStatusCompleted {
		t.Errorf("second GetRun status = %v, want completed", second.Status)
	}
	if second.Transcript[0].Text != "hi" {
		t.Errorf("second GetRun transcript[0] = %q, want %q", second.Transcript[0].Text, "hi")
	}
}

func TestEventPayloadIsOwnedByConsumer(t *testing.T) {
	mem := memory.New()
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	// Mutating the received events must not corrupt the Run: the
	// consumer owns each event payload.
	for i := range events {
		if events[i].Message != nil {
			events[i].Message.Text = "mutated"
		}
		if events[i].Result != nil && events[i].Result.Final != nil {
			events[i].Result.Final.Text = "mutated"
		}
	}
	if result := waitResult(t, handle); result.Status != domain.RunStatusCompleted || result.Final == nil || result.Final.Text != "done" {
		t.Errorf("Wait result = %+v, want completed with final text %q", result, "done")
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if snap.Transcript[len(snap.Transcript)-1].Text != "done" {
		t.Errorf("stored transcript last message = %q, want %q", snap.Transcript[len(snap.Transcript)-1].Text, "done")
	}
}
