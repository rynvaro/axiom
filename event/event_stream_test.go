package event_test

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
)

func mustRunStream(t *testing.T, capacity int) *event.RunStream {
	t.Helper()
	stream, err := event.NewRunStream(capacity)
	if err != nil {
		t.Fatalf("NewRunStream(%d) should not fail: %v", capacity, err)
	}
	return stream
}

func runEvent(sequence uint64, typ event.Type) event.Event {
	return event.Event{
		Version:   1,
		Ref:       domain.RunRef{SessionID: "s1", RunID: "r1"},
		Sequence:  sequence,
		Type:      typ,
		Timestamp: time.Unix(1, 0).UTC(),
	}
}

func completedEvent(sequence uint64) event.Event {
	ev := runEvent(sequence, event.EventRunCompleted)
	ev.Result = &domain.RunResult{
		Ref:    domain.RunRef{SessionID: "s1", RunID: "r1"},
		Status: domain.RunStatusCompleted,
	}
	return ev
}

func TestRunStreamDeliversInProducerOrder(t *testing.T) {
	// Events are delivered in producer order with their sequence
	// numbers, and the terminal event ends the stream with EOF.
	stream := mustRunStream(t, 10)
	for _, ev := range []event.Event{
		runEvent(1, event.EventRunStarted),
		runEvent(2, event.EventModelStarted),
		runEvent(3, event.EventMessageDelta),
	} {
		if err := stream.Emit(ev); err != nil {
			t.Fatalf("Emit should not fail: %v", err)
		}
	}
	if err := stream.Emit(completedEvent(4)); err != nil {
		t.Fatalf("Emit should not fail: %v", err)
	}
	for want := uint64(1); want <= 4; want++ {
		got, err := stream.Next(context.Background())
		if err != nil {
			t.Fatalf("Next should return event %d: %v", want, err)
		}
		if got.Sequence != want {
			t.Errorf("event sequence = %d, want %d", got.Sequence, want)
		}
	}
	if _, err := stream.Next(context.Background()); !errors.Is(err, io.EOF) {
		t.Errorf("Next after the terminal event = %v, want io.EOF", err)
	}
}

func TestRunStreamTerminalEventTypesEndStream(t *testing.T) {
	// Each terminal event type ends the stream: the event itself
	// is delivered, and the next read is EOF.
	for _, typ := range []event.Type{
		event.EventRunCompleted, event.EventRunFailed, event.EventRunCancelled,
	} {
		t.Run(string(typ), func(t *testing.T) {
			stream := mustRunStream(t, 4)
			ev := runEvent(1, typ)
			if err := stream.Emit(ev); err != nil {
				t.Fatalf("Emit should not fail: %v", err)
			}
			got, err := stream.Next(context.Background())
			if err != nil {
				t.Fatalf("Next should return the terminal event: %v", err)
			}
			if got.Type != typ {
				t.Errorf("event type = %q, want %q", got.Type, typ)
			}
			if _, err := stream.Next(context.Background()); !errors.Is(err, io.EOF) {
				t.Errorf("Next after the terminal event = %v, want io.EOF", err)
			}
		})
	}
}

func TestRunStreamBufferBoundaryAndOverflow(t *testing.T) {
	// A full buffer overflows on the next emission: the consumer
	// is detached, buffered events are not delivered, and the
	// overflow error is sticky.
	stream := mustRunStream(t, 2)
	if err := stream.Emit(runEvent(1, event.EventRunStarted)); err != nil {
		t.Fatalf("Emit should not fail: %v", err)
	}
	if err := stream.Emit(runEvent(2, event.EventModelStarted)); err != nil {
		t.Fatalf("Emit should not fail: %v", err)
	}
	if err := stream.Emit(runEvent(3, event.EventMessageDelta)); !errors.Is(err, event.ErrEventOverflow) {
		t.Errorf("Emit past a full buffer = %v, want ErrEventOverflow", err)
	}
	if _, err := stream.Next(context.Background()); !errors.Is(err, event.ErrEventOverflow) {
		t.Errorf("Next after overflow = %v, want ErrEventOverflow", err)
	}
	if _, err := stream.Next(context.Background()); !errors.Is(err, event.ErrEventOverflow) {
		t.Errorf("second Next after overflow = %v, want ErrEventOverflow", err)
	}
	if err := stream.Emit(runEvent(4, event.EventMessageDelta)); !errors.Is(err, event.ErrEventOverflow) {
		t.Errorf("Emit after overflow = %v, want ErrEventOverflow", err)
	}
}

func TestRunStreamOverflowDoesNotBlockProducer(t *testing.T) {
	// A slow or absent consumer never blocks the producer: once
	// the buffer is full, every further emission fails fast with
	// the overflow error instead of waiting.
	stream := mustRunStream(t, 1)
	if err := stream.Emit(runEvent(1, event.EventRunStarted)); err != nil {
		t.Fatalf("Emit should not fail: %v", err)
	}
	for i := 2; i <= 100; i++ {
		if err := stream.Emit(runEvent(uint64(i), event.EventMessageDelta)); !errors.Is(err, event.ErrEventOverflow) {
			t.Fatalf("Emit %d = %v, want ErrEventOverflow", i, err)
		}
	}
}

func TestRunStreamCloseBeforeExhaustion(t *testing.T) {
	// An explicit close before exhaustion detaches the consumer:
	// buffered events are discarded, Next reports the closed
	// error, and Close is idempotent.
	stream := mustRunStream(t, 4)
	if err := stream.Emit(runEvent(1, event.EventRunStarted)); err != nil {
		t.Fatalf("Emit should not fail: %v", err)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("Close should not fail: %v", err)
	}
	if err := stream.Close(); err != nil {
		t.Errorf("second Close should not fail: %v", err)
	}
	if _, err := stream.Next(context.Background()); !errors.Is(err, event.ErrEventStreamClosed) {
		t.Errorf("Next after close = %v, want ErrEventStreamClosed", err)
	}
	if _, err := stream.Next(context.Background()); !errors.Is(err, event.ErrEventStreamClosed) {
		t.Errorf("second Next after close = %v, want ErrEventStreamClosed", err)
	}
	if err := stream.Emit(runEvent(2, event.EventModelStarted)); !errors.Is(err, event.ErrEventStreamClosed) {
		t.Errorf("Emit after close = %v, want ErrEventStreamClosed", err)
	}
}

func TestRunStreamCloseAfterExhaustionPreservesEOF(t *testing.T) {
	// A close after normal exhaustion preserves EOF, and emitting
	// after exhaustion reports the stream closed.
	stream := mustRunStream(t, 4)
	if err := stream.Emit(completedEvent(1)); err != nil {
		t.Fatalf("Emit should not fail: %v", err)
	}
	got, err := stream.Next(context.Background())
	if err != nil {
		t.Fatalf("Next should return the terminal event: %v", err)
	}
	if got.Type != event.EventRunCompleted {
		t.Errorf("event type = %q, want run.completed", got.Type)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("Close after exhaustion should not fail: %v", err)
	}
	if _, err := stream.Next(context.Background()); !errors.Is(err, io.EOF) {
		t.Errorf("Next after close following exhaustion = %v, want io.EOF", err)
	}
	if err := stream.Emit(runEvent(2, event.EventModelStarted)); !errors.Is(err, event.ErrEventStreamClosed) {
		t.Errorf("Emit after exhaustion = %v, want ErrEventStreamClosed", err)
	}
}

func TestRunStreamOverflowPreservedAfterClose(t *testing.T) {
	// An overflow stays reported even after a close.
	stream := mustRunStream(t, 1)
	if err := stream.Emit(runEvent(1, event.EventRunStarted)); err != nil {
		t.Fatalf("Emit should not fail: %v", err)
	}
	if err := stream.Emit(runEvent(2, event.EventModelStarted)); !errors.Is(err, event.ErrEventOverflow) {
		t.Fatalf("Emit past a full buffer = %v, want ErrEventOverflow", err)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("Close after overflow should not fail: %v", err)
	}
	if _, err := stream.Next(context.Background()); !errors.Is(err, event.ErrEventOverflow) {
		t.Errorf("Next after overflow and close = %v, want ErrEventOverflow", err)
	}
}

func TestRunStreamWaitingConsumerWakesOnClose(t *testing.T) {
	// A consumer blocked in Next wakes when the stream is closed,
	// whether the close happens before or after it starts waiting:
	// both orderings report the closed error.
	stream := mustRunStream(t, 4)
	done := make(chan error, 1)
	go func() {
		_, err := stream.Next(context.Background())
		done <- err
	}()
	if err := stream.Close(); err != nil {
		t.Fatalf("Close should not fail: %v", err)
	}
	if err := <-done; !errors.Is(err, event.ErrEventStreamClosed) {
		t.Errorf("waiting Next after close = %v, want ErrEventStreamClosed", err)
	}
}

func TestRunStreamCancelledReadDoesNotClose(t *testing.T) {
	// Cancelling a Next context returns the context error for that
	// read only: the stream stays usable, buffered events stay
	// queued, and a later read with a fresh context succeeds.
	stream := mustRunStream(t, 4)

	// An already-cancelled context wins over a buffered event,
	// and the event stays queued for the next call.
	if err := stream.Emit(runEvent(1, event.EventRunStarted)); err != nil {
		t.Fatalf("Emit should not fail: %v", err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := stream.Next(cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("Next with a cancelled context = %v, want context.Canceled", err)
	}
	got, err := stream.Next(context.Background())
	if err != nil {
		t.Fatalf("Next after a cancelled read should return the buffered event: %v", err)
	}
	if got.Sequence != 1 {
		t.Errorf("event sequence = %d, want 1", got.Sequence)
	}

	// Cancelling while blocked in Next returns the context error,
	// whether the cancel lands before or after the wait starts.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := stream.Next(ctx)
		done <- err
	}()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled waiting Next = %v, want context.Canceled", err)
	}

	// The stream is still live after the cancelled read.
	if err := stream.Emit(completedEvent(2)); err != nil {
		t.Fatalf("Emit after a cancelled read should not fail: %v", err)
	}
	if _, err := stream.Next(context.Background()); err != nil {
		t.Errorf("Next after a cancelled read should return the terminal event: %v", err)
	}
	if _, err := stream.Next(context.Background()); !errors.Is(err, io.EOF) {
		t.Errorf("Next after the terminal event = %v, want io.EOF", err)
	}
}

func TestRunStreamEventsAreIndependentlyOwned(t *testing.T) {
	// Emit deep-copies the event, and Next transfers ownership of
	// the copy: mutating the producer's event after Emit, or the
	// delivered event after Next, must not affect the other side.
	stream := mustRunStream(t, 4)

	usageValue := int64(10)
	origMessage := &domain.Message{
		ID:          "m1",
		RunID:       "r1",
		Role:        domain.MessageRoleAssistant,
		Text:        "hello",
		ModelStepID: "s1",
		ToolCalls: []domain.ToolCall{
			{ID: "c1", Name: "calculator", Arguments: `{"a":1}`},
		},
	}
	origToolMessage := &domain.Message{
		ID:    "m2",
		RunID: "r1",
		Role:  domain.MessageRoleTool,
		ToolResult: &domain.ToolResult{
			ModelStepID: "s1",
			CallID:      "c1",
			Text:        "2",
			Failure:     &domain.RunError{Code: domain.ErrorTool, Message: "boom"},
		},
	}
	origUsage := &domain.Usage{InputTokens: &usageValue}
	origFailure := &domain.RunError{Code: domain.ErrorModel, Message: "model down"}

	ev := runEvent(1, event.EventMessageCompleted)
	ev.MessageID = "m1"
	ev.Message = origMessage
	if err := stream.Emit(ev); err != nil {
		t.Fatalf("Emit should not fail: %v", err)
	}
	toolEv := runEvent(2, event.EventMessageCompleted)
	toolEv.MessageID = "m2"
	toolEv.Message = origToolMessage
	if err := stream.Emit(toolEv); err != nil {
		t.Fatalf("Emit should not fail: %v", err)
	}
	usageEv := runEvent(3, event.EventModelCompleted)
	usageEv.Usage = origUsage
	if err := stream.Emit(usageEv); err != nil {
		t.Fatalf("Emit should not fail: %v", err)
	}
	failedEv := runEvent(4, event.EventRunFailed)
	failedEv.Failure = origFailure
	if err := stream.Emit(failedEv); err != nil {
		t.Fatalf("Emit should not fail: %v", err)
	}

	// Mutate everything the producer handed over.
	origMessage.Text = "mutated"
	origMessage.ToolCalls[0].Arguments = `{"a":2}`
	origToolMessage.ToolResult.Text = "mutated"
	origToolMessage.ToolResult.Failure.Message = "mutated"
	*origUsage.InputTokens = 99
	origFailure.Message = "mutated"

	got, err := stream.Next(context.Background())
	if err != nil {
		t.Fatalf("Next should return the first event: %v", err)
	}
	if got.Message == origMessage {
		t.Error("delivered Message aliases the producer's Message")
	}
	if got.Message.Text != "hello" {
		t.Errorf("delivered Message text = %q, want %q", got.Message.Text, "hello")
	}
	if got.Message.ToolCalls[0].Arguments != `{"a":1}` {
		t.Errorf("delivered ToolCall arguments = %q, want %q", got.Message.ToolCalls[0].Arguments, `{"a":1}`)
	}
	if &got.Message.ToolCalls[0] == &origMessage.ToolCalls[0] {
		t.Error("delivered ToolCalls alias the producer's ToolCalls")
	}

	got, err = stream.Next(context.Background())
	if err != nil {
		t.Fatalf("Next should return the second event: %v", err)
	}
	if got.Message.ToolResult == origToolMessage.ToolResult {
		t.Error("delivered ToolResult aliases the producer's ToolResult")
	}
	if got.Message.ToolResult.Text != "2" {
		t.Errorf("delivered ToolResult text = %q, want %q", got.Message.ToolResult.Text, "2")
	}
	if got.Message.ToolResult.Failure.Message != "boom" {
		t.Errorf("delivered ToolResult failure = %q, want %q", got.Message.ToolResult.Failure.Message, "boom")
	}

	got, err = stream.Next(context.Background())
	if err != nil {
		t.Fatalf("Next should return the third event: %v", err)
	}
	if got.Usage == origUsage || got.Usage.InputTokens == origUsage.InputTokens {
		t.Error("delivered Usage aliases the producer's Usage")
	}
	if *got.Usage.InputTokens != 10 {
		t.Errorf("delivered Usage input tokens = %d, want 10", *got.Usage.InputTokens)
	}

	got, err = stream.Next(context.Background())
	if err != nil {
		t.Fatalf("Next should return the fourth event: %v", err)
	}
	if got.Failure == origFailure {
		t.Error("delivered Failure aliases the producer's Failure")
	}
	if got.Failure.Message != "model down" {
		t.Errorf("delivered Failure message = %q, want %q", got.Failure.Message, "model down")
	}

	// Mutating a delivered event must not affect the stream: the
	// terminal event was already delivered, so the next read is
	// EOF regardless of the mutation.
	got.Failure.Message = "mutated after delivery"
	if _, err := stream.Next(context.Background()); !errors.Is(err, io.EOF) {
		t.Errorf("Next after the terminal event = %v, want io.EOF", err)
	}
}

func TestRunStreamResultPayloadIsOwned(t *testing.T) {
	// The run.completed Result payload is deep-copied too,
	// including its Final message.
	stream := mustRunStream(t, 4)
	origFinal := &domain.Message{
		ID:    "m1",
		RunID: "r1",
		Role:  domain.MessageRoleAssistant,
		Text:  "final answer",
	}
	origResult := &domain.RunResult{
		Ref:    domain.RunRef{SessionID: "s1", RunID: "r1"},
		Status: domain.RunStatusCompleted,
		Final:  origFinal,
	}
	ev := completedEvent(1)
	ev.Result = origResult
	if err := stream.Emit(ev); err != nil {
		t.Fatalf("Emit should not fail: %v", err)
	}
	origFinal.Text = "mutated"
	got, err := stream.Next(context.Background())
	if err != nil {
		t.Fatalf("Next should return the terminal event: %v", err)
	}
	if got.Result == origResult || got.Result.Final == origFinal {
		t.Error("delivered Result aliases the producer's Result")
	}
	if got.Result.Final.Text != "final answer" {
		t.Errorf("delivered Result final text = %q, want %q", got.Result.Final.Text, "final answer")
	}
}

func TestRunStreamInvalidCapacity(t *testing.T) {
	// A stream that cannot hold even one event would overflow on
	// the first emission, so a zero or negative capacity is an
	// error at construction.
	for _, capacity := range []int{0, -1} {
		stream, err := event.NewRunStream(capacity)
		if err == nil {
			t.Errorf("NewRunStream(%d) should fail", capacity)
		}
		if stream != nil {
			t.Errorf("NewRunStream(%d) should return a nil stream", capacity)
		}
	}
}

func TestRunStreamConcurrentProducerConsumer(t *testing.T) {
	// One producer and one consumer run concurrently: every event
	// is delivered exactly once, in producer order, followed by
	// EOF. The capacity exceeds the total event count, so no
	// overflow is possible regardless of scheduling.
	stream := mustRunStream(t, 32)
	const count = 20
	var wg sync.WaitGroup
	errs := make(chan error, count)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 1; i <= count; i++ {
			var ev event.Event
			if i == count {
				ev = completedEvent(uint64(i))
			} else {
				ev = runEvent(uint64(i), event.EventMessageDelta)
			}
			if err := stream.Emit(ev); err != nil {
				errs <- err
				return
			}
		}
	}()
	for want := uint64(1); want <= count; want++ {
		got, err := stream.Next(context.Background())
		if err != nil {
			t.Fatalf("Next should return event %d: %v", want, err)
		}
		if got.Sequence != want {
			t.Fatalf("event sequence = %d, want %d", got.Sequence, want)
		}
	}
	if _, err := stream.Next(context.Background()); !errors.Is(err, io.EOF) {
		t.Errorf("Next after the terminal event = %v, want io.EOF", err)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("producer Emit failed: %v", err)
	}
}
