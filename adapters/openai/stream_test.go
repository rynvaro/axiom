package openai

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/model"
)

// chunk renders one Chat Completions chunk as an SSE data frame.
func chunk(id, delta, finish string) string {
	return "data: {\"id\":\"" + id + "\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-4o-mini\",\"choices\":[{\"index\":0,\"delta\":" + delta + ",\"finish_reason\":" + finish + "}],\"usage\":null}\n\n"
}

func chunkNoUsage(id, delta, finish string) string {
	return "data: {\"id\":\"" + id + "\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-4o-mini\",\"choices\":[{\"index\":0,\"delta\":" + delta + ",\"finish_reason\":" + finish + "}]}\n\n"
}

// usageFrame renders the trailing usage frame: empty choices with
// reported usage, sent before [DONE] when usage was requested.
func usageFrame(usage string) string {
	return "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-4o-mini\",\"choices\":[],\"usage\":" + usage + "}\n\n"
}

const doneFrame = "data: [DONE]\n\n"

// drainEvents collects events until the completed event or an error.
// It mirrors the engine: it stops at completed and does not read to
// EOF for a second completed event.
func drainEvents(t *testing.T, ctx context.Context, s model.Stream) ([]model.Event, error) {
	t.Helper()
	var events []model.Event
	for {
		ev, err := s.Next(ctx)
		if err != nil {
			return events, err
		}
		events = append(events, ev)
		if ev.Kind == model.ModelEventCompleted {
			return events, nil
		}
	}
}

func startTestStream(t *testing.T, ctx context.Context, body string) model.Stream {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	m := newTestModel(t, server.URL)
	s, err := m.Stream(ctx, model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	if err != nil {
		t.Fatalf("Stream() = %v, want nil", err)
	}
	return s
}

func TestStreamTextDeltasAndUsage(t *testing.T) {
	body := chunk("chatcmpl-1", `{"role":"assistant","content":"Hel"}`, "null") +
		chunk("chatcmpl-1", `{"content":"lo"}`, `"stop"`) +
		usageFrame(`{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}`) +
		doneFrame
	s := startTestStream(t, context.Background(), body)
	events, err := drainEvents(t, context.Background(), s)
	if err != nil {
		t.Fatalf("drainEvents() = %v, want nil", err)
	}
	if len(events) != 3 {
		t.Fatalf("events = %d, want 3: %#v", len(events), events)
	}
	if events[0].Kind != model.ModelEventTextDelta || events[0].TextDelta != "Hel" {
		t.Errorf("event 0 = %#v, want text_delta Hel", events[0])
	}
	if events[1].Kind != model.ModelEventTextDelta || events[1].TextDelta != "lo" {
		t.Errorf("event 1 = %#v, want text_delta lo", events[1])
	}
	last := events[2]
	if last.Kind != model.ModelEventCompleted || last.FinishReason != model.FinishReasonStop {
		t.Errorf("event 2 = %#v, want completed stop", last)
	}
	if last.Usage == nil {
		t.Fatal("completed Usage = nil, want reported usage")
	}
	if got := *last.Usage.InputTokens; got != 10 {
		t.Errorf("InputTokens = %d, want 10", got)
	}
	if got := *last.Usage.OutputTokens; got != 5 {
		t.Errorf("OutputTokens = %d, want 5", got)
	}
	if got := *last.Usage.TotalTokens; got != 15 {
		t.Errorf("TotalTokens = %d, want 15", got)
	}
}

func TestStreamUsagePresence(t *testing.T) {
	cases := []struct {
		name  string
		body  string
		check func(t *testing.T, usage *domain.Usage)
	}{
		{
			name: "absent usage",
			body: chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, `"stop"`) + doneFrame,
			check: func(t *testing.T, usage *domain.Usage) {
				if usage != nil {
					t.Errorf("Usage = %#v, want nil", usage)
				}
			},
		},
		{
			name: "null usage",
			body: chunk("chatcmpl-1", `{"content":"hi"}`, `"stop"`) + doneFrame,
			check: func(t *testing.T, usage *domain.Usage) {
				if usage != nil {
					t.Errorf("Usage = %#v, want nil for null usage", usage)
				}
			},
		},
		{
			name: "explicit zero usage",
			body: chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, `"stop"`) +
				usageFrame(`{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}`) + doneFrame,
			check: func(t *testing.T, usage *domain.Usage) {
				if usage == nil {
					t.Fatal("Usage = nil, want explicit zeros")
				}
				for name, field := range map[string]*int64{"input": usage.InputTokens, "output": usage.OutputTokens, "total": usage.TotalTokens} {
					if field == nil || *field != 0 {
						t.Errorf("%s = %v, want a pointer to 0", name, field)
					}
				}
			},
		},
		{
			name: "partial usage",
			body: chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, `"stop"`) +
				usageFrame(`{"prompt_tokens":7}`) + doneFrame,
			check: func(t *testing.T, usage *domain.Usage) {
				if usage == nil {
					t.Fatal("Usage = nil, want partial usage")
				}
				if usage.InputTokens == nil || *usage.InputTokens != 7 {
					t.Errorf("InputTokens = %v, want 7", usage.InputTokens)
				}
				if usage.OutputTokens != nil || usage.TotalTokens != nil {
					t.Errorf("unreported fields = %v/%v, want nil", usage.OutputTokens, usage.TotalTokens)
				}
			},
		},
		{
			name: "usage in a content chunk",
			body: "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-4o-mini\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2,\"total_tokens\":5}}\n\n" + doneFrame,
			check: func(t *testing.T, usage *domain.Usage) {
				if usage == nil || usage.InputTokens == nil || *usage.InputTokens != 3 {
					t.Errorf("Usage = %#v, want input 3", usage)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := startTestStream(t, context.Background(), tc.body)
			events, err := drainEvents(t, context.Background(), s)
			if err != nil {
				t.Fatalf("drainEvents() = %v, want nil", err)
			}
			last := events[len(events)-1]
			if last.Kind != model.ModelEventCompleted {
				t.Fatalf("last event = %#v, want completed", last)
			}
			tc.check(t, last.Usage)
		})
	}
}

func TestStreamToolCallsInterleaved(t *testing.T) {
	body := chunk("chatcmpl-1", `{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"add","arguments":""}}]}`, "null") +
		chunk("chatcmpl-1", `{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"sub","arguments":""}}]}`, "null") +
		chunk("chatcmpl-1", `{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\":"}}]}`, "null") +
		chunk("chatcmpl-1", `{"tool_calls":[{"index":1,"function":{"arguments":"{\"a\":"}}]}`, "null") +
		chunk("chatcmpl-1", `{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]}`, "null") +
		chunk("chatcmpl-1", `{"tool_calls":[{"index":1,"function":{"arguments":"2}"}}]}`, `"tool_calls"`) +
		doneFrame
	s := startTestStream(t, context.Background(), body)
	events, err := drainEvents(t, context.Background(), s)
	if err != nil {
		t.Fatalf("drainEvents() = %v, want nil", err)
	}
	want := []model.Event{
		{Kind: model.ModelEventToolCallStart, CallID: "call_a", ToolName: "add"},
		{Kind: model.ModelEventToolCallStart, CallID: "call_b", ToolName: "sub"},
		{Kind: model.ModelEventToolArgumentsDelta, CallID: "call_a", ArgumentsDelta: `{"a":`},
		{Kind: model.ModelEventToolArgumentsDelta, CallID: "call_b", ArgumentsDelta: `{"a":`},
		{Kind: model.ModelEventToolArgumentsDelta, CallID: "call_a", ArgumentsDelta: "1}"},
		{Kind: model.ModelEventToolArgumentsDelta, CallID: "call_b", ArgumentsDelta: "2}"},
		{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonToolCalls},
	}
	if len(events) != len(want) {
		t.Fatalf("events = %d, want %d: %#v", len(events), len(want), events)
	}
	for i := range want {
		if events[i] != want[i] {
			t.Errorf("event %d = %#v, want %#v", i, events[i], want[i])
		}
	}
}

func TestStreamProtocolErrors(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "done without finish",
			body: chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, "null") + doneFrame,
		},
		{
			name: "malformed chunk",
			body: "data: {not json\n\n" + doneFrame,
		},
		{
			name: "unknown finish reason",
			body: chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, `"teleport"`) + doneFrame,
		},
		{
			name: "multiple choices",
			body: "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-4o-mini\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"a\"},\"finish_reason\":null},{\"index\":1,\"delta\":{\"content\":\"b\"},\"finish_reason\":null}]}\n\n" + doneFrame,
		},
		{
			name: "non-zero choice index",
			body: "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-4o-mini\",\"choices\":[{\"index\":1,\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\n\n" + doneFrame,
		},
		{
			name: "content after finish",
			body: chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, `"stop"`) +
				chunkNoUsage("chatcmpl-1", `{"content":"more"}`, "null") + doneFrame,
		},
		{
			name: "choiceless chunk without usage",
			body: "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-4o-mini\",\"choices\":[]}\n\n" + doneFrame,
		},
		{
			name: "duplicate tool call ID",
			body: chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"add","arguments":""}}]}`, "null") +
				chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":1,"id":"call_a","type":"function","function":{"name":"sub","arguments":""}}]}`, "null") + doneFrame,
		},
		{
			name: "conflicting tool call name",
			body: chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"add","arguments":""}}]}`, "null") +
				chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":0,"function":{"name":"sub","arguments":""}}]}`, "null") + doneFrame,
		},
		{
			name: "conflicting tool call ID",
			body: chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"add","arguments":""}}]}`, "null") +
				chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":0,"id":"call_b","function":{"arguments":""}}]}`, "null") + doneFrame,
		},
		{
			name: "first fragment without ID",
			body: chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":0,"type":"function","function":{"name":"add","arguments":""}}]}`, "null") + doneFrame,
		},
		{
			name: "first fragment without name",
			body: chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"arguments":""}}]}`, "null") + doneFrame,
		},
		{
			name: "tool call delta without index",
			body: chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"id":"call_a","type":"function","function":{"name":"add","arguments":""}}]}`, "null") + doneFrame,
		},
		{
			name: "negative tool call index",
			body: chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":-1,"id":"call_a","type":"function","function":{"name":"add","arguments":""}}]}`, "null") + doneFrame,
		},
		{
			name: "unsupported tool call type",
			body: chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":0,"id":"call_a","type":"custom","function":{"name":"add","arguments":""}}]}`, "null") + doneFrame,
		},
		{
			name: "audio delta",
			body: chunkNoUsage("chatcmpl-1", `{"audio":{"id":"aud_1"}}`, "null") + doneFrame,
		},
		{
			name: "deprecated function_call delta",
			body: chunkNoUsage("chatcmpl-1", `{"function_call":{"name":"add","arguments":"{}"}}`, "null") + doneFrame,
		},
		{
			name: "negative usage",
			body: chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, `"stop"`) +
				usageFrame(`{"prompt_tokens":-1}`) + doneFrame,
		},
		{
			name: "marker-like text is not the marker",
			body: chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, `"stop"`) +
				"data: [DONE] \n\n" + doneFrame,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := startTestStream(t, context.Background(), tc.body)
			_, err := drainEvents(t, context.Background(), s)
			if !errors.Is(err, model.ErrProtocol) {
				t.Fatalf("drainEvents() = %v, want an error matching model.ErrProtocol", err)
			}
		})
	}
}

func TestStreamCleanEOFIsPremature(t *testing.T) {
	// Even after a finish reason, a clean end without [DONE] is
	// premature termination: io.EOF, not a completed event.
	body := chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, `"stop"`)
	s := startTestStream(t, context.Background(), body)
	events, err := drainEvents(t, context.Background(), s)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("drainEvents() = %v, want io.EOF", err)
	}
	if len(events) != 1 || events[0].Kind != model.ModelEventTextDelta {
		t.Fatalf("events = %#v, want one text delta before EOF", events)
	}
}

func TestStreamInBandErrorIsOrdinary(t *testing.T) {
	body := "data: {\"error\":{\"message\":\"overloaded\",\"type\":\"server_error\"}}\n\n"
	s := startTestStream(t, context.Background(), body)
	_, err := drainEvents(t, context.Background(), s)
	if err == nil {
		t.Fatal("drainEvents() = nil error, want an error")
	}
	if errors.Is(err, model.ErrProtocol) || errors.Is(err, io.EOF) {
		t.Fatalf("drainEvents() = %v, want an ordinary error, not protocol_error or EOF", err)
	}
}

func TestStreamRefusalIsText(t *testing.T) {
	body := chunkNoUsage("chatcmpl-1", `{"refusal":"I cannot help with that."}`, `"stop"`) + doneFrame
	s := startTestStream(t, context.Background(), body)
	events, err := drainEvents(t, context.Background(), s)
	if err != nil {
		t.Fatalf("drainEvents() = %v, want nil", err)
	}
	if len(events) != 2 || events[0].Kind != model.ModelEventTextDelta || events[0].TextDelta != "I cannot help with that." {
		t.Fatalf("events = %#v, want the refusal as a text delta", events)
	}
}

func TestStreamArgumentsSizeLimit(t *testing.T) {
	big := strings.Repeat("a", 600<<10)
	body := chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"add","arguments":"`+big+`"}}]}`, "null") +
		chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":0,"function":{"arguments":"`+big+`"}}]}`, `"tool_calls"`) +
		doneFrame
	s := startTestStream(t, context.Background(), body)
	_, err := drainEvents(t, context.Background(), s)
	if err == nil {
		t.Fatal("drainEvents() = nil error, want an error")
	}
	if errors.Is(err, model.ErrProtocol) || errors.Is(err, io.EOF) {
		t.Fatalf("drainEvents() = %v, want an ordinary size-limit error", err)
	}
}

func TestStreamCancellation(t *testing.T) {
	flushed := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("ResponseWriter does not flush")
			return
		}
		_, _ = w.Write([]byte(chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, "null")))
		flusher.Flush()
		close(flushed)
		<-req.Context().Done()
	}))
	defer server.Close()
	m := newTestModel(t, server.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, err := m.Stream(ctx, model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	if err != nil {
		t.Fatalf("Stream() = %v, want nil", err)
	}
	ev, err := s.Next(ctx)
	if err != nil || ev.Kind != model.ModelEventTextDelta {
		t.Fatalf("first Next() = %#v, %v, want a text delta", ev, err)
	}
	select {
	case <-flushed:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not flush the first chunk")
	}
	cancel()
	done := make(chan error, 1)
	go func() {
		_, err := s.Next(ctx)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("second Next() = nil error, want an error after cancel")
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("second Next() = %v, want an error matching context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second Next() did not return after cancel")
	}
}

func TestStreamClose(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("ResponseWriter does not flush")
			return
		}
		_, _ = w.Write([]byte(chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, "null")))
		flusher.Flush()
		<-req.Context().Done()
	}))
	defer server.Close()
	m := newTestModel(t, server.URL)
	ctx := context.Background()
	s, err := m.Stream(ctx, model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	if err != nil {
		t.Fatalf("Stream() = %v, want nil", err)
	}
	ev, err := s.Next(ctx)
	if err != nil || ev.Kind != model.ModelEventTextDelta {
		t.Fatalf("first Next() = %#v, %v, want a text delta", ev, err)
	}
	// A second Next blocks on the provider; Close must unblock it.
	done := make(chan error, 1)
	go func() {
		_, err := s.Next(ctx)
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	if err := s.Close(); err != nil {
		t.Fatalf("Close() = %v, want nil", err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("blocked Next() = nil error, want an error after Close")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("blocked Next() did not return after Close")
	}
	if err := s.Close(); err != nil {
		t.Errorf("second Close() = %v, want nil (idempotent)", err)
	}
	if _, err := s.Next(ctx); !errors.Is(err, errStreamClosed) {
		t.Errorf("Next() after Close = %v, want errStreamClosed", err)
	}
}

func TestStreamNextAfterCompletedIsEOF(t *testing.T) {
	body := chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, `"stop"`) + doneFrame
	s := startTestStream(t, context.Background(), body)
	if _, err := drainEvents(t, context.Background(), s); err != nil {
		t.Fatalf("drainEvents() = %v, want nil", err)
	}
	if _, err := s.Next(context.Background()); !errors.Is(err, io.EOF) {
		t.Errorf("Next() after completed = %v, want io.EOF", err)
	}
}
