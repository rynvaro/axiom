package model_test

import (
	"context"
	"errors"
	"io"
	"reflect"
	"testing"
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/model"
)

func int64ptr(v int64) *int64 {
	return &v
}

// drainFakeStream reads events until Next returns an error and returns
// the events collected before it, plus that terminal error.
func drainFakeStream(ctx context.Context, s model.Stream) ([]model.Event, error) {
	var events []model.Event
	for {
		ev, err := s.Next(ctx)
		if err != nil {
			return events, err
		}
		events = append(events, ev)
	}
}

// waitForGate fails the test unless the stream reaches the gate
// within the deadline. The gate already supplies a channel
// notification, so this is a single select, not a poll.
func waitForGate(t *testing.T, gate *fakeGate) {
	t.Helper()
	select {
	case <-gate.Entered():
	case <-time.After(5 * time.Second):
		t.Fatal("the stream never reached the gate")
	}
}

// fakeRequest builds a request with messages, a tool definition, and
// two failure notices, for ownership and notice-preservation tests.
// The messages are ordered as the Engine assembles them: the
// synthesized system message first, then the published history, then
// the staged transcript. The published history carries the retained
// message m0 of the failed run-0, which the first notice anchors
// to; the anchor is only valid because that message exists here.
// The staged transcript ends with a correlated failed tool result:
// empty Text, a tool_error Failure whose Ref is this Run and whose
// CallID matches the assistant message's tool call.
func fakeRequest() model.Request {
	return model.Request{
		Ref:      domain.RunRef{SessionID: "sess-1", RunID: "run-1"},
		ModelRef: "fake-model",
		Messages: []domain.Message{
			{ID: "m1", RunID: "run-1", Role: domain.MessageRoleSystem, Text: "You are helpful."},
			{ID: "m0", RunID: "run-0", Role: domain.MessageRoleUser, Text: "Earlier question."},
			{ID: "m2", RunID: "run-1", Role: domain.MessageRoleUser, Text: "What is 2+2?"},
			{
				ID: "m3", RunID: "run-1", Role: domain.MessageRoleAssistant,
				ModelStepID: "step-1",
				ToolCalls:   []domain.ToolCall{{ID: "c1", Name: "calculator", Arguments: `{"a": 2}`}},
			},
			{
				ID: "m4", RunID: "run-1", Role: domain.MessageRoleTool,
				ModelStepID: "step-1",
				ToolResult: &domain.ToolResult{
					ModelStepID: "step-1", CallID: "c1", Text: "",
					Failure: &domain.RunError{
						Code: domain.ErrorTool, Message: "calculator exploded",
						Ref:    domain.RunRef{SessionID: "sess-1", RunID: "run-1"},
						StepID: "step-1", ToolCallID: "c1",
					},
				},
			},
		},
		Tools: []domain.ToolDefinition{
			{Name: "calculator", Description: "Adds numbers.", InputSchema: []byte(`{"type":"object"}`)},
		},
		FailureNotices: []domain.RunFailureNotice{
			{
				Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-0"}, AfterMessageID: "m0",
				Status: domain.RunStatusFailed,
				Failure: &domain.RunError{Code: domain.ErrorInternal, Message: "boom",
					Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-0"}},
			},
			{
				Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-0b"}, AfterMessageID: "",
				Status: domain.RunStatusCancelled, IncompleteToolBatch: true,
				Failure: &domain.RunError{Code: domain.ErrorCancelled, Message: "cancelled",
					Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-0b"}},
			},
		},
	}
}

func TestFakeModelTextDeltaBeforeCompleted(t *testing.T) {
	gate := newFakeGate()
	fake := newFakeModel([]fakeStep{
		fakeEventStep(model.Event{Kind: model.ModelEventTextDelta, TextDelta: "Hel"}),
		fakeGateStep(gate),
		fakeEventStep(model.Event{Kind: model.ModelEventTextDelta, TextDelta: "lo"}),
		fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop}),
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := fake.Stream(ctx, fakeRequest())
	if err != nil {
		t.Fatalf("Stream should not fail: %v", err)
	}
	defer stream.Close()

	// The first delta is observable while the stream is parked at
	// the gate: the terminal completed event has not been emitted
	// yet, so delivery is genuinely incremental. The second Next
	// runs in a goroutine because it blocks at the gate until the
	// test releases it. The context is cancellable and the receive
	// is bounded, so a failed gate assertion always cleans up the
	// parked read instead of hanging the test.
	ev, err := stream.Next(ctx)
	if err != nil {
		t.Fatalf("first Next should not fail: %v", err)
	}
	if ev.Kind != model.ModelEventTextDelta || ev.TextDelta != "Hel" {
		t.Fatalf("first event = %+v, want text_delta \"Hel\"", ev)
	}
	type nextResult struct {
		ev  model.Event
		err error
	}
	second := make(chan nextResult, 1)
	go func() {
		ev, err := stream.Next(ctx)
		second <- nextResult{ev, err}
	}()
	waitForGate(t, gate)
	gate.Release()
	var res nextResult
	select {
	case res = <-second:
	case <-time.After(5 * time.Second):
		t.Fatal("second Next did not return after the gate release")
	}
	if res.err != nil {
		t.Fatalf("second Next should not fail: %v", res.err)
	}
	if res.ev.Kind != model.ModelEventTextDelta || res.ev.TextDelta != "lo" {
		t.Fatalf("second event = %+v, want text_delta \"lo\"", res.ev)
	}
	ev, err = stream.Next(ctx)
	if err != nil {
		t.Fatalf("third Next should not fail: %v", err)
	}
	if ev.Kind != model.ModelEventCompleted || ev.FinishReason != model.FinishReasonStop {
		t.Fatalf("third event = %+v, want completed stop", ev)
	}
	// After completed, the stream is exhausted.
	if _, err := stream.Next(ctx); !errors.Is(err, io.EOF) {
		t.Errorf("Next after completed = %v, want io.EOF", err)
	}
}

func TestFakeModelToolCallFragmentsPreserveIdentityAndOrder(t *testing.T) {
	fake := newFakeModel([]fakeStep{
		fakeEventStep(model.Event{Kind: model.ModelEventToolCallStart, CallID: "c1", ToolName: "calculator", Ordinal: 0}),
		fakeEventStep(model.Event{Kind: model.ModelEventToolArgumentsDelta, CallID: "c1", ArgumentsDelta: `{"a": `}),
		fakeEventStep(model.Event{Kind: model.ModelEventToolArgumentsDelta, CallID: "c1", ArgumentsDelta: `2}`}),
		fakeEventStep(model.Event{Kind: model.ModelEventToolCallStart, CallID: "c2", ToolName: "calculator", Ordinal: 1}),
		fakeEventStep(model.Event{Kind: model.ModelEventToolArgumentsDelta, CallID: "c2", ArgumentsDelta: `{"a": 3}`}),
		fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonToolCalls}),
	})
	ctx := context.Background()
	stream, err := fake.Stream(ctx, fakeRequest())
	if err != nil {
		t.Fatalf("Stream should not fail: %v", err)
	}
	defer stream.Close()
	events, err := drainFakeStream(ctx, stream)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("drain error = %v, want io.EOF", err)
	}
	if len(events) != 6 {
		t.Fatalf("got %d events, want 6", len(events))
	}
	// The declared call order is c1 then c2: c1 announces
	// ordinal 0 and c2 announces ordinal 1, and each call's
	// fragments arrive in order with a stable call ID. The fake
	// emits fragments verbatim; it never assembles or executes them.
	// Assembly is the Engine's job: concatenating the fragments
	// here, as the Engine would, yields the complete arguments.
	fragments := map[string]string{}
	order := []string{}
	for _, ev := range events {
		switch ev.Kind {
		case model.ModelEventToolCallStart:
			order = append(order, ev.CallID)
		case model.ModelEventToolArgumentsDelta:
			fragments[ev.CallID] += ev.ArgumentsDelta
		}
	}
	if !reflect.DeepEqual(order, []string{"c1", "c2"}) {
		t.Errorf("call order = %v, want [c1 c2]", order)
	}
	if fragments["c1"] != `{"a": 2}` {
		t.Errorf("c1 arguments = %q, want %q", fragments["c1"], `{"a": 2}`)
	}
	if fragments["c2"] != `{"a": 3}` {
		t.Errorf("c2 arguments = %q, want %q", fragments["c2"], `{"a": 3}`)
	}
}

func TestFakeModelNonStreamingShape(t *testing.T) {
	// A non-streaming provider emits its full text and tool calls as
	// events followed by completed, without claiming token streaming:
	// the same script shape, with no gates.
	fake := newFakeModel([]fakeStep{
		fakeEventStep(model.Event{Kind: model.ModelEventTextDelta, TextDelta: "The answer is 4."}),
		fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop}),
	})
	ctx := context.Background()
	stream, err := fake.Stream(ctx, fakeRequest())
	if err != nil {
		t.Fatalf("Stream should not fail: %v", err)
	}
	defer stream.Close()
	events, err := drainFakeStream(ctx, stream)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("drain error = %v, want io.EOF", err)
	}
	if len(events) != 2 || events[0].TextDelta != "The answer is 4." ||
		events[1].Kind != model.ModelEventCompleted {
		t.Fatalf("events = %+v, want full text then completed", events)
	}
}

func TestFakeModelPrematureEOF(t *testing.T) {
	// The script ends without a completed event. The fake signals
	// exhaustion with io.EOF and does not classify it: the Engine
	// treats EOF before completed as a protocol error.
	fake := newFakeModel([]fakeStep{
		fakeEventStep(model.Event{Kind: model.ModelEventTextDelta, TextDelta: "Hel"}),
	})
	ctx := context.Background()
	stream, err := fake.Stream(ctx, fakeRequest())
	if err != nil {
		t.Fatalf("Stream should not fail: %v", err)
	}
	defer stream.Close()
	events, err := drainFakeStream(ctx, stream)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("drain error = %v, want io.EOF", err)
	}
	if len(events) != 1 || events[0].TextDelta != "Hel" {
		t.Fatalf("events = %+v, want one text delta", events)
	}
}

func TestFakeModelMalformedSequences(t *testing.T) {
	// The fake does not validate its script: a malformed sequence is
	// emitted verbatim, so Engine tests can rely on the fake to
	// produce the input the Engine's protocol validation must reject.
	cases := []struct {
		name   string
		script []fakeStep
		want   []model.Event
	}{
		{
			"arguments delta for an undeclared call",
			[]fakeStep{
				fakeEventStep(model.Event{Kind: model.ModelEventToolArgumentsDelta, CallID: "c9", ArgumentsDelta: `{}`}),
				fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonToolCalls}),
			},
			[]model.Event{
				{Kind: model.ModelEventToolArgumentsDelta, CallID: "c9", ArgumentsDelta: `{}`},
				{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonToolCalls},
			},
		},
		{
			"duplicate call ID in two starts",
			[]fakeStep{
				fakeEventStep(model.Event{Kind: model.ModelEventToolCallStart, CallID: "c1", ToolName: "calculator", Ordinal: 0}),
				fakeEventStep(model.Event{Kind: model.ModelEventToolCallStart, CallID: "c1", ToolName: "calculator", Ordinal: 0}),
				fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonToolCalls}),
			},
			[]model.Event{
				{Kind: model.ModelEventToolCallStart, CallID: "c1", ToolName: "calculator", Ordinal: 0},
				{Kind: model.ModelEventToolCallStart, CallID: "c1", ToolName: "calculator", Ordinal: 0},
				{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonToolCalls},
			},
		},
		{
			"tool_calls completion with no calls",
			[]fakeStep{
				fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonToolCalls}),
			},
			[]model.Event{
				{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonToolCalls},
			},
		},
		{
			"stop completion after tool calls",
			[]fakeStep{
				fakeEventStep(model.Event{Kind: model.ModelEventToolCallStart, CallID: "c1", ToolName: "calculator", Ordinal: 0}),
				fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop}),
			},
			[]model.Event{
				{Kind: model.ModelEventToolCallStart, CallID: "c1", ToolName: "calculator", Ordinal: 0},
				{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop},
			},
		},
		{
			"empty finish reason",
			[]fakeStep{
				fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: ""}),
			},
			[]model.Event{
				{Kind: model.ModelEventCompleted, FinishReason: ""},
			},
		},
		{
			"negative Usage passes through unvalidated",
			[]fakeStep{
				fakeEventStep(model.Event{
					Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop,
					Usage: &domain.Usage{InputTokens: int64ptr(-1)},
				}),
			},
			[]model.Event{
				{
					Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop,
					Usage: &domain.Usage{InputTokens: int64ptr(-1)},
				},
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := newFakeModel(c.script)
			ctx := context.Background()
			stream, err := fake.Stream(ctx, fakeRequest())
			if err != nil {
				t.Fatalf("Stream should not fail: %v", err)
			}
			defer stream.Close()
			events, err := drainFakeStream(ctx, stream)
			if !errors.Is(err, io.EOF) {
				t.Fatalf("drain error = %v, want io.EOF", err)
			}
			if !reflect.DeepEqual(events, c.want) {
				t.Fatalf("events = %+v, want %+v", events, c.want)
			}
		})
	}
}

func TestFakeModelSecondCompletedIsNotEmitted(t *testing.T) {
	// The adapter must not emit further semantic events after
	// completed: a second scripted completed event is swallowed and
	// Next returns io.EOF instead.
	fake := newFakeModel([]fakeStep{
		fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop}),
		fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop}),
	})
	ctx := context.Background()
	stream, err := fake.Stream(ctx, fakeRequest())
	if err != nil {
		t.Fatalf("Stream should not fail: %v", err)
	}
	defer stream.Close()
	events, err := drainFakeStream(ctx, stream)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("drain error = %v, want io.EOF", err)
	}
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
}

func TestFakeModelStreamError(t *testing.T) {
	t.Run("Stream fails before any event", func(t *testing.T) {
		fake := newFailingFakeModel(errFakeAdapter)
		stream, err := fake.Stream(context.Background(), fakeRequest())
		if !errors.Is(err, errFakeAdapter) {
			t.Fatalf("Stream error = %v, want errFakeAdapter", err)
		}
		if stream != nil {
			t.Errorf("Stream returned a stream with an error")
		}
	})
	t.Run("error step returns no usable event and ends the stream", func(t *testing.T) {
		fake := newFakeModel([]fakeStep{
			fakeEventStep(model.Event{Kind: model.ModelEventTextDelta, TextDelta: "Hel"}),
			fakeErrorStep(errFakeAdapter),
			fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop}),
		})
		ctx := context.Background()
		stream, err := fake.Stream(ctx, fakeRequest())
		if err != nil {
			t.Fatalf("Stream should not fail: %v", err)
		}
		defer stream.Close()
		ev, err := stream.Next(ctx)
		if err != nil {
			t.Fatalf("first Next should not fail: %v", err)
		}
		if ev.TextDelta != "Hel" {
			t.Fatalf("first event = %+v, want text_delta \"Hel\"", ev)
		}
		ev, err = stream.Next(ctx)
		if !errors.Is(err, errFakeAdapter) {
			t.Fatalf("second Next error = %v, want errFakeAdapter", err)
		}
		if ev != (model.Event{}) {
			t.Errorf("error Next returned a usable event: %+v", ev)
		}
		if _, err := stream.Next(ctx); !errors.Is(err, io.EOF) {
			t.Errorf("Next after the error = %v, want io.EOF", err)
		}
	})
}

func TestFakeModelNextRespectsContext(t *testing.T) {
	t.Run("already cancelled context returns promptly", func(t *testing.T) {
		fake := newFakeModel([]fakeStep{
			fakeEventStep(model.Event{Kind: model.ModelEventTextDelta, TextDelta: "Hel"}),
		})
		stream, err := fake.Stream(context.Background(), fakeRequest())
		if err != nil {
			t.Fatalf("Stream should not fail: %v", err)
		}
		defer stream.Close()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		ev, err := stream.Next(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Next error = %v, want context.Canceled", err)
		}
		if ev != (model.Event{}) {
			t.Errorf("cancelled Next returned a usable event: %+v", ev)
		}
	})
	t.Run("cancel while parked at a gate", func(t *testing.T) {
		gate := newFakeGate()
		fake := newFakeModel([]fakeStep{
			fakeGateStep(gate),
			fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop}),
		})
		stream, err := fake.Stream(context.Background(), fakeRequest())
		if err != nil {
			t.Fatalf("Stream should not fail: %v", err)
		}
		defer stream.Close()
		ctx, cancel := context.WithCancel(context.Background())
		// Cancel is deferred before waitForGate, so a failed gate
		// assertion still cleans up the parked read.
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := stream.Next(ctx)
			done <- err
		}()
		waitForGate(t, gate)
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Next error = %v, want context.Canceled", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("cancelled Next did not return")
		}
		// The cancelled wait consumed the gate step: a fresh
		// context continues at the following step.
		ev, err := stream.Next(context.Background())
		if err != nil {
			t.Fatalf("Next after cancellation should not fail: %v", err)
		}
		if ev.Kind != model.ModelEventCompleted {
			t.Fatalf("event = %+v, want completed", ev)
		}
	})
}

func TestFakeModelStreamRespectsContextAtStart(t *testing.T) {
	fake := newFakeModel([]fakeStep{
		fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop}),
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stream, err := fake.Stream(ctx, fakeRequest())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Stream error = %v, want context.Canceled", err)
	}
	if stream != nil {
		t.Errorf("Stream returned a stream with an error")
	}
	if got := fake.Requests(); len(got) != 0 {
		t.Errorf("cancelled Stream recorded %d requests, want 0", len(got))
	}
}

func TestFakeModelCloseIsIdempotent(t *testing.T) {
	fake := newFakeModel([]fakeStep{
		fakeEventStep(model.Event{Kind: model.ModelEventTextDelta, TextDelta: "Hel"}),
		fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop}),
	})
	ctx := context.Background()
	stream, err := fake.Stream(ctx, fakeRequest())
	if err != nil {
		t.Fatalf("Stream should not fail: %v", err)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("first Close should not fail: %v", err)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("second Close should not fail: %v", err)
	}
	if _, err := stream.Next(ctx); !errors.Is(err, io.EOF) {
		t.Errorf("Next after Close = %v, want io.EOF", err)
	}
}

func TestFakeModelCloseWakesParkedNext(t *testing.T) {
	gate := newFakeGate()
	fake := newFakeModel([]fakeStep{
		fakeGateStep(gate),
		fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop}),
	})
	stream, err := fake.Stream(context.Background(), fakeRequest())
	if err != nil {
		t.Fatalf("Stream should not fail: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	// Cancel is deferred before waitForGate, so a failed gate
	// assertion still cleans up the parked read.
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := stream.Next(ctx)
		done <- err
	}()
	waitForGate(t, gate)
	// Close returns promptly even though a Next is parked at the
	// gate, and it wakes that Next: the parked read ends with
	// io.EOF. Waking on Close is a fake-specific choice, not a
	// public model.Stream invariant; it gives every parked read a
	// deterministic cleanup path.
	closed := make(chan error, 1)
	go func() { closed <- stream.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close should not fail: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close blocked on a parked Next")
	}
	select {
	case err := <-done:
		if !errors.Is(err, io.EOF) {
			t.Errorf("parked Next error = %v, want io.EOF", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not wake the parked Next")
	}
	// Close is idempotent, and no further semantic event is
	// delivered after closure: the scripted completed event after
	// the gate is never emitted.
	if err := stream.Close(); err != nil {
		t.Fatalf("second Close should not fail: %v", err)
	}
	if _, err := stream.Next(ctx); !errors.Is(err, io.EOF) {
		t.Errorf("Next after Close = %v, want io.EOF", err)
	}
}

func TestFakeModelEventOwnership(t *testing.T) {
	usage := &domain.Usage{InputTokens: int64ptr(10), OutputTokens: int64ptr(20), TotalTokens: int64ptr(30)}
	fake := newFakeModel([]fakeStep{
		fakeEventStep(model.Event{Kind: model.ModelEventTextDelta, TextDelta: "Hel"}),
		fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop, Usage: usage}),
	})
	// The fake takes an owned copy of the script at construction:
	// mutating the caller's Usage afterwards must not affect it.
	*usage.InputTokens = 555
	*usage.OutputTokens = 555
	*usage.TotalTokens = 555
	ctx := context.Background()
	first, err := fake.Stream(ctx, fakeRequest())
	if err != nil {
		t.Fatalf("first Stream should not fail: %v", err)
	}
	defer first.Close()
	second, err := fake.Stream(ctx, fakeRequest())
	if err != nil {
		t.Fatalf("second Stream should not fail: %v", err)
	}
	defer second.Close()

	// Mutating an event returned by one stream must not affect the
	// same scripted event returned by the other stream.
	ev, err := first.Next(ctx)
	if err != nil {
		t.Fatalf("first Next should not fail: %v", err)
	}
	ev.TextDelta = "corrupted"
	ev, err = first.Next(ctx)
	if err != nil {
		t.Fatalf("second Next should not fail: %v", err)
	}
	*ev.Usage.InputTokens = 999
	*ev.Usage.OutputTokens = 999
	*ev.Usage.TotalTokens = 999

	ev, err = second.Next(ctx)
	if err != nil {
		t.Fatalf("second stream Next should not fail: %v", err)
	}
	if ev.TextDelta != "Hel" {
		t.Errorf("second stream text = %q, want \"Hel\"", ev.TextDelta)
	}
	ev, err = second.Next(ctx)
	if err != nil {
		t.Fatalf("second stream Next should not fail: %v", err)
	}
	if ev.Usage == nil || *ev.Usage.InputTokens != 10 || *ev.Usage.OutputTokens != 20 ||
		*ev.Usage.TotalTokens != 30 {
		t.Errorf("second stream Usage = %+v, want input 10 output 20 total 30", ev.Usage)
	}
	// The scripted Usage still holds the values the test wrote
	// after construction (555), not the 999 written into a returned
	// event: the fake never aliases the caller's Usage.
	if *usage.InputTokens != 555 || *usage.OutputTokens != 555 || *usage.TotalTokens != 555 {
		t.Errorf("scripted Usage was mutated: %+v", usage)
	}
}

func TestFakeModelRequestOwnership(t *testing.T) {
	fake := newFakeModel([]fakeStep{
		fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop}),
	})
	ctx := context.Background()
	request := fakeRequest()
	stream, err := fake.Stream(ctx, request)
	if err != nil {
		t.Fatalf("Stream should not fail: %v", err)
	}
	defer stream.Close()

	// Mutating the caller's request after Stream must not affect the
	// fake's recorded copy: messages, nested tool calls and results
	// (including the nested Failure), schema bytes, and notice
	// errors are all independently owned.
	request.Messages[2].Text = "corrupted"
	request.Messages[3].ToolCalls[0].Arguments = "corrupted"
	request.Messages[4].ToolResult.Text = "corrupted"
	request.Messages[4].ToolResult.Failure.Message = "corrupted"
	request.Tools[0].InputSchema[0] = 'X'
	request.FailureNotices[0].Failure.Message = "corrupted"
	request.FailureNotices[0].AfterMessageID = "corrupted"

	recorded := fake.Requests()
	if len(recorded) != 1 {
		t.Fatalf("recorded %d requests, want 1", len(recorded))
	}
	if recorded[0].Messages[2].Text != "What is 2+2?" {
		t.Errorf("recorded message text = %q, want the original", recorded[0].Messages[2].Text)
	}
	if recorded[0].Messages[3].ToolCalls[0].Arguments != `{"a": 2}` {
		t.Errorf("recorded tool arguments = %q, want the original", recorded[0].Messages[3].ToolCalls[0].Arguments)
	}
	if recorded[0].Messages[4].ToolResult.Text != "" ||
		recorded[0].Messages[4].ToolResult.Failure.Message != "calculator exploded" {
		t.Errorf("recorded tool result = %+v, want the original failed result",
			recorded[0].Messages[4].ToolResult)
	}
	if string(recorded[0].Tools[0].InputSchema) != `{"type":"object"}` {
		t.Errorf("recorded schema = %q, want the original", recorded[0].Tools[0].InputSchema)
	}
	if recorded[0].FailureNotices[0].Failure.Message != "boom" ||
		recorded[0].FailureNotices[0].AfterMessageID != "m0" {
		t.Errorf("recorded notice = %+v, want the original", recorded[0].FailureNotices[0])
	}
	// Mutating a copy returned by Requests must not affect the
	// fake's internal record either.
	recorded[0].Messages[2].Text = "corrupted again"
	recorded[0].Messages[3].ToolCalls[0].Arguments = "corrupted again"
	recorded[0].Messages[4].ToolResult.Failure.Message = "corrupted again"
	recorded[0].Tools[0].InputSchema[0] = 'Y'
	if again := fake.Requests(); again[0].Messages[2].Text != "What is 2+2?" ||
		again[0].Messages[3].ToolCalls[0].Arguments != `{"a": 2}` ||
		again[0].Messages[4].ToolResult.Failure.Message != "calculator exploded" ||
		string(again[0].Tools[0].InputSchema) != `{"type":"object"}` {
		t.Errorf("Requests copy is aliased to the fake's record: %+v", again[0])
	}
}

func TestFakeModelUsageUnknownVsZero(t *testing.T) {
	fake := newFakeModel([]fakeStep{
		fakeEventStep(model.Event{
			Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop,
			Usage: &domain.Usage{InputTokens: nil, OutputTokens: int64ptr(0), TotalTokens: nil},
		}),
	})
	ctx := context.Background()
	stream, err := fake.Stream(ctx, fakeRequest())
	if err != nil {
		t.Fatalf("Stream should not fail: %v", err)
	}
	defer stream.Close()
	ev, err := stream.Next(ctx)
	if err != nil {
		t.Fatalf("Next should not fail: %v", err)
	}
	// Unknown (nil) stays unknown and is distinct from a known zero.
	if ev.Usage == nil {
		t.Fatal("Usage is nil, want a Usage with nil input and zero output")
	}
	if ev.Usage.InputTokens != nil {
		t.Errorf("InputTokens = %v, want nil (unknown)", *ev.Usage.InputTokens)
	}
	if ev.Usage.OutputTokens == nil || *ev.Usage.OutputTokens != 0 {
		t.Errorf("OutputTokens = %v, want a known zero", ev.Usage.OutputTokens)
	}
	if ev.Usage.TotalTokens != nil {
		t.Errorf("TotalTokens = %v, want nil (unknown)", *ev.Usage.TotalTokens)
	}
}

func TestFakeModelUsageAbsentIsUnknown(t *testing.T) {
	fake := newFakeModel([]fakeStep{
		fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop}),
	})
	ctx := context.Background()
	stream, err := fake.Stream(ctx, fakeRequest())
	if err != nil {
		t.Fatalf("Stream should not fail: %v", err)
	}
	defer stream.Close()
	ev, err := stream.Next(ctx)
	if err != nil {
		t.Fatalf("Next should not fail: %v", err)
	}
	if ev.Usage != nil {
		t.Errorf("Usage = %+v, want nil (provider reported none)", ev.Usage)
	}
}

func TestFakeModelFailureNoticesPreserved(t *testing.T) {
	fake := newFakeModel([]fakeStep{
		fakeEventStep(model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop}),
	})
	ctx := context.Background()
	stream, err := fake.Stream(ctx, fakeRequest())
	if err != nil {
		t.Fatalf("Stream should not fail: %v", err)
	}
	defer stream.Close()
	if _, err := stream.Next(ctx); err != nil {
		t.Fatalf("Next should not fail: %v", err)
	}
	recorded := fake.Requests()
	if len(recorded) != 1 {
		t.Fatalf("recorded %d requests, want 1", len(recorded))
	}
	notices := recorded[0].FailureNotices
	if len(notices) != 2 {
		t.Fatalf("recorded %d notices, want 2", len(notices))
	}
	// The first notice's anchor is valid: the retained message m0
	// of run-0 exists in the request's published history.
	found := false
	for _, msg := range recorded[0].Messages {
		if msg.ID == "m0" && msg.RunID == "run-0" {
			found = true
		}
	}
	if !found {
		t.Errorf("no run-0 message m0 in the request, but the first notice anchors there")
	}
	// Typed notices and their order survive the request boundary:
	// the first is the failed Run's notice anchored after m0, the
	// second is the cancelled Run's incomplete-batch warning.
	if notices[0].Ref.RunID != "run-0" || notices[0].AfterMessageID != "m0" ||
		notices[0].Status != domain.RunStatusFailed || notices[0].IncompleteToolBatch {
		t.Errorf("first notice = %+v, want the failed Run's notice after m0", notices[0])
	}
	if notices[1].Ref.RunID != "run-0b" || notices[1].Status != domain.RunStatusCancelled ||
		!notices[1].IncompleteToolBatch {
		t.Errorf("second notice = %+v, want the cancelled Run's incomplete-batch notice", notices[1])
	}
}

func TestEventKind(t *testing.T) {
	valid := []model.EventKind{
		model.ModelEventTextDelta,
		model.ModelEventToolCallStart,
		model.ModelEventToolArgumentsDelta,
		model.ModelEventCompleted,
	}
	for _, kind := range valid {
		if !kind.Valid() {
			t.Errorf("event kind %q should be valid", kind)
		}
	}
	for _, invalid := range []model.EventKind{"", "delta", "TEXT_DELTA"} {
		if invalid.Valid() {
			t.Errorf("event kind %q should not be valid", invalid)
		}
	}
}
