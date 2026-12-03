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

func int64Ptr(v int64) *int64 { return &v }

// usageEqual compares two Usage values by their reported counts,
// not by pointer identity: nil means unreported, distinct from an
// explicitly reported zero.
func usageEqual(a, b *domain.Usage) bool {
	if a == nil || b == nil {
		return a == b
	}
	equal := func(x, y *int64) bool {
		if x == nil || y == nil {
			return x == y
		}
		return *x == *y
	}
	return equal(a.InputTokens, b.InputTokens) &&
		equal(a.OutputTokens, b.OutputTokens) &&
		equal(a.TotalTokens, b.TotalTokens)
}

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
	// Register cleanup immediately after acquiring the stream, so
	// a failed assertion below cannot leave the request hanging
	// when the test server closes.
	t.Cleanup(func() { _ = s.Close() })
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

func TestStreamCompletedUsageOwnership(t *testing.T) {
	body := chunk("chatcmpl-1", `{"content":"hi"}`, `"stop"`) +
		usageFrame(`{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}`) +
		doneFrame
	s := startTestStream(t, context.Background(), body)
	events, err := drainEvents(t, context.Background(), s)
	if err != nil {
		t.Fatalf("drainEvents() = %v, want nil", err)
	}
	completed := events[len(events)-1]
	if completed.Kind != model.ModelEventCompleted {
		t.Fatalf("last event = %#v, want completed", completed)
	}
	if completed.Usage == nil || !usageEqual(completed.Usage, &domain.Usage{InputTokens: int64Ptr(10), OutputTokens: int64Ptr(5), TotalTokens: int64Ptr(15)}) {
		t.Fatalf("completed usage = %#v, want 10/5/15", completed.Usage)
	}
	// The completed event owns its usage: the caller may mutate
	// the returned counts, and the stream must retain nothing
	// that could observe it.
	*completed.Usage.InputTokens = 999
	st, ok := s.(*stream)
	if !ok {
		t.Fatalf("stream = %T, want *stream", s)
	}
	if st.usage != nil {
		t.Errorf("stream retains usage = %#v, want nil after transfer", st.usage)
	}
	if n := cap(st.pending); n > 0 {
		if slot := st.pending[:n][0]; slot != (model.Event{}) {
			t.Errorf("popped queue slot retains %#v, want the zero event", slot)
		}
	}
	// The transfer changed ownership, not the terminal state.
	if _, err := s.Next(context.Background()); err != io.EOF {
		t.Errorf("Next() after completed = %v, want io.EOF", err)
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
			name: "null count field is unreported",
			body: chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, `"stop"`) +
				usageFrame(`{"prompt_tokens":null,"total_tokens":5}`) + doneFrame,
			check: func(t *testing.T, usage *domain.Usage) {
				if usage == nil {
					t.Fatal("Usage = nil, want total 5")
				}
				if usage.InputTokens != nil {
					t.Errorf("InputTokens = %v, want nil for null count", usage.InputTokens)
				}
				if usage.TotalTokens == nil || *usage.TotalTokens != 5 {
					t.Errorf("TotalTokens = %v, want 5", usage.TotalTokens)
				}
			},
		},
		{
			name: "empty usage object is unreported",
			body: "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-4o-mini\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}],\"usage\":{}}\n\n" + doneFrame,
			check: func(t *testing.T, usage *domain.Usage) {
				if usage != nil {
					t.Errorf("Usage = %#v, want nil for an empty usage object", usage)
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

func TestStreamUsageMergeFrames(t *testing.T) {
	// A later usage frame may repeat identical values or add
	// fields not yet reported; the merged result is what the
	// completed event carries.
	t.Run("additive frames merge", func(t *testing.T) {
		body := chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, `"stop"`) +
			usageFrame(`{"prompt_tokens":10}`) +
			usageFrame(`{"completion_tokens":5,"total_tokens":15}`) +
			doneFrame
		s := startTestStream(t, context.Background(), body)
		events, err := drainEvents(t, context.Background(), s)
		if err != nil {
			t.Fatalf("drainEvents() = %v, want nil", err)
		}
		last := events[len(events)-1]
		if last.Kind != model.ModelEventCompleted {
			t.Fatalf("last event = %#v, want completed", last)
		}
		want := &domain.Usage{InputTokens: int64Ptr(10), OutputTokens: int64Ptr(5), TotalTokens: int64Ptr(15)}
		if !usageEqual(last.Usage, want) {
			t.Errorf("completed usage = %+v, want %+v", last.Usage, want)
		}
	})
	t.Run("identical repeat merges", func(t *testing.T) {
		body := chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, `"stop"`) +
			usageFrame(`{"prompt_tokens":10,"total_tokens":12}`) +
			usageFrame(`{"prompt_tokens":10,"total_tokens":12}`) +
			doneFrame
		s := startTestStream(t, context.Background(), body)
		events, err := drainEvents(t, context.Background(), s)
		if err != nil {
			t.Fatalf("drainEvents() = %v, want nil", err)
		}
		last := events[len(events)-1]
		want := &domain.Usage{InputTokens: int64Ptr(10), TotalTokens: int64Ptr(12)}
		if !usageEqual(last.Usage, want) {
			t.Errorf("completed usage = %+v, want %+v", last.Usage, want)
		}
	})
}

func TestStreamToolCallsReversedAnnouncements(t *testing.T) {
	// Wire index 1 is announced before index 0, with argument
	// fragments interleaved. Arrival order is preserved (no
	// reorder buffer): the events carry the provider index as
	// Ordinal, and the Kernel derives execution order from it.
	body := chunk("chatcmpl-1", `{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"sub","arguments":""}}]}`, "null") +
		chunk("chatcmpl-1", `{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"add","arguments":""}}]}`, "null") +
		chunk("chatcmpl-1", `{"tool_calls":[{"index":1,"function":{"arguments":"{\"a\":"}}]}`, "null") +
		chunk("chatcmpl-1", `{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\":"}}]}`, "null") +
		chunk("chatcmpl-1", `{"tool_calls":[{"index":1,"function":{"arguments":"2}"}}]}`, "null") +
		chunk("chatcmpl-1", `{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]}`, `"tool_calls"`) +
		doneFrame
	s := startTestStream(t, context.Background(), body)
	events, err := drainEvents(t, context.Background(), s)
	if err != nil {
		t.Fatalf("drainEvents() = %v, want nil", err)
	}
	want := []model.Event{
		{Kind: model.ModelEventToolCallStart, CallID: "call_b", ToolName: "sub", Ordinal: 1},
		{Kind: model.ModelEventToolCallStart, CallID: "call_a", ToolName: "add", Ordinal: 0},
		{Kind: model.ModelEventToolArgumentsDelta, CallID: "call_b", ArgumentsDelta: `{"a":`},
		{Kind: model.ModelEventToolArgumentsDelta, CallID: "call_a", ArgumentsDelta: `{"a":`},
		{Kind: model.ModelEventToolArgumentsDelta, CallID: "call_b", ArgumentsDelta: "2}"},
		{Kind: model.ModelEventToolArgumentsDelta, CallID: "call_a", ArgumentsDelta: "1}"},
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
		{Kind: model.ModelEventToolCallStart, CallID: "call_a", ToolName: "add", Ordinal: 0},
		{Kind: model.ModelEventToolCallStart, CallID: "call_b", ToolName: "sub", Ordinal: 1},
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
			name: "choice index missing",
			body: `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-4o-mini","choices":[{"delta":{"content":"hi"}}]}` + "\n\n" + doneFrame,
		},
		{
			name: "choice index is a float",
			body: `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-4o-mini","choices":[{"index":1.5,"delta":{"content":"hi"}}]}` + "\n\n" + doneFrame,
		},
		{
			name: "choice index is a string",
			body: `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-4o-mini","choices":[{"index":"0","delta":{"content":"hi"}}]}` + "\n\n" + doneFrame,
		},
		{
			name: "choice index overflows",
			body: `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-4o-mini","choices":[{"index":100000000000000000000,"delta":{"content":"hi"}}]}` + "\n\n" + doneFrame,
		},
		{
			name: "choice index is null",
			body: `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-4o-mini","choices":[{"index":null,"delta":{"content":"hi"}}]}` + "\n\n" + doneFrame,
		},
		{
			name: "choices is not an array",
			body: `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-4o-mini","choices":"x","usage":{"prompt_tokens":5}}` + "\n\n" + doneFrame,
		},
		{
			name: "delta is not an object",
			body: `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-4o-mini","choices":[{"index":0,"delta":"x"}]}` + "\n\n" + doneFrame,
		},
		{
			name: "content is a number",
			body: chunkNoUsage("chatcmpl-1", `{"content":123}`, "null") + doneFrame,
		},
		{
			name: "content is malformed after a valid fragment",
			body: chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, "null") +
				chunkNoUsage("chatcmpl-1", `{"content":123}`, "null") +
				doneFrame,
		},
		{
			name: "finish reason is a number",
			body: chunkNoUsage("chatcmpl-1", `{}`, `123`) + doneFrame,
		},
		{
			name: "audio is a string",
			body: chunkNoUsage("chatcmpl-1", `{"audio":"x"}`, "null") + doneFrame,
		},
		{
			name: "function call is a string",
			body: chunkNoUsage("chatcmpl-1", `{"function_call":"x"}`, "null") + doneFrame,
		},
		{
			name: "tool calls is not an array",
			body: chunkNoUsage("chatcmpl-1", `{"tool_calls":{}}`, "null") + doneFrame,
		},
		{
			name: "tool call index is a float",
			body: chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":0.5,"id":"call_a","type":"function","function":{"name":"add","arguments":""}}]}`, "null") + doneFrame,
		},
		{
			name: "tool call index is a string",
			body: chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":"0","id":"call_a","type":"function","function":{"name":"add","arguments":""}}]}`, "null") + doneFrame,
		},
		{
			name: "tool call id is a number",
			body: chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":0,"id":123,"type":"function","function":{"name":"add","arguments":""}}]}`, "null") + doneFrame,
		},
		{
			name: "tool call type is a number",
			body: chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":0,"id":"call_a","type":5,"function":{"name":"add","arguments":""}}]}`, "null") + doneFrame,
		},
		{
			name: "tool call arguments is a number",
			body: chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"add","arguments":42}}]}`, "null") + doneFrame,
		},
		{
			name: "tool call arguments malformed after a valid fragment",
			body: chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"add","arguments":"{\"a\":"}}]}`, "null") +
				chunkNoUsage("chatcmpl-1", `{"tool_calls":[{"index":0,"function":{"arguments":42}}]}`, "null") +
				doneFrame,
		},
		{
			name: "usage is a string",
			body: `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-4o-mini","choices":[],"usage":"x"}` + "\n\n" + doneFrame,
		},
		{
			name: "usage count is a float",
			body: chunkNoUsage("chatcmpl-1", `{}`, `"stop"`) + usageFrame(`{"prompt_tokens":1.5}`) + doneFrame,
		},
		{
			name: "usage count overflows",
			body: chunkNoUsage("chatcmpl-1", `{}`, `"stop"`) + usageFrame(`{"prompt_tokens":100000000000000000000}`) + doneFrame,
		},
		{
			name: "usage count is a string",
			body: chunkNoUsage("chatcmpl-1", `{}`, `"stop"`) + usageFrame(`{"prompt_tokens":"10"}`) + doneFrame,
		},
		{
			name: "conflicting usage reports",
			body: chunkNoUsage("chatcmpl-1", `{}`, `"stop"`) + usageFrame(`{"prompt_tokens":10}`) + usageFrame(`{"prompt_tokens":11}`) + doneFrame,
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
