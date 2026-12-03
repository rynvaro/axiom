package openai

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/model"
)

func TestStreamInputLimit(t *testing.T) {
	// Many small data lines with no blank line between them form
	// one SSE event that never terminates. The SDK decoder bounds
	// one line, not one event, so without a per-invocation budget
	// this event could grow without bound. The adapter must fail
	// with the input-limit error, not a fabricated clean EOF.
	requestDone := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer close(requestDone)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		line := "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-4o-mini\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"" + strings.Repeat("x", 512) + "\"}}]}\n"
		for {
			select {
			case <-req.Context().Done():
				return
			default:
			}
			if _, err := w.Write([]byte(line)); err != nil {
				return
			}
			flusher.Flush()
		}
	}))
	defer server.Close()
	m := newTestModel(t, server.URL)
	s, err := m.Stream(context.Background(), model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	if err != nil {
		t.Fatalf("Stream() = %v, want nil", err)
	}
	defer func() { _ = s.Close() }()
	_, err = s.Next(context.Background())
	if !errors.Is(err, errInputLimit) {
		t.Fatalf("Next() = %v, want %v", err, errInputLimit)
	}
	// The stream is terminal after the limit error.
	if _, err := s.Next(context.Background()); !errors.Is(err, errInputLimit) {
		t.Fatalf("Next() after the limit = %v, want %v", err, errInputLimit)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close() = %v, want nil", err)
	}
	// Close released the provider request: the server stopped
	// serving it instead of writing unbounded input.
	waitFor(t, requestDone, "the provider request to end")
}

func TestStreamAggregateInputLimit(t *testing.T) {
	// Many complete small chunks still exceed the budget in
	// aggregate: the limit is per invocation, not per chunk or
	// per event.
	var body strings.Builder
	chunk := chunkNoUsage("chatcmpl-1", `{"content":"`+strings.Repeat("x", 1024)+`"}`, "null")
	for body.Len() <= maxInputBytes+len(chunk) {
		body.WriteString(chunk)
	}
	s := startTestStream(t, context.Background(), body.String())
	var err error
	for i := 0; i < 100000; i++ {
		_, err = s.Next(context.Background())
		if err != nil {
			break
		}
	}
	if !errors.Is(err, errInputLimit) {
		t.Fatalf("Next() = %v, want %v", err, errInputLimit)
	}
}

func TestStreamTooManyToolCalls(t *testing.T) {
	t.Run("sixty-five calls are rejected", func(t *testing.T) {
		var calls strings.Builder
		for i := 0; i < 65; i++ {
			if i > 0 {
				calls.WriteString(",")
			}
			fmt.Fprintf(&calls, `{"index":%d,"id":"call_%d","type":"function","function":{"name":"add","arguments":""}}`, i, i)
		}
		body := chunkNoUsage("chatcmpl-1", `{"tool_calls":[`+calls.String()+`]}`, "null") + doneFrame
		s := startTestStream(t, context.Background(), body)
		_, err := drainEvents(t, context.Background(), s)
		if !errors.Is(err, errTooManyToolCalls) {
			t.Fatalf("drainEvents() = %v, want %v", err, errTooManyToolCalls)
		}
		if errors.Is(err, model.ErrProtocol) {
			t.Errorf("drainEvents() error matches model.ErrProtocol, want a distinct limit error")
		}
	})
	t.Run("sixty-four calls are accepted", func(t *testing.T) {
		var calls strings.Builder
		for i := 0; i < 64; i++ {
			if i > 0 {
				calls.WriteString(",")
			}
			fmt.Fprintf(&calls, `{"index":%d,"id":"call_%d","type":"function","function":{"name":"add","arguments":""}}`, i, i)
		}
		body := chunkNoUsage("chatcmpl-1", `{"tool_calls":[`+calls.String()+`]}`, `"tool_calls"`) + doneFrame
		s := startTestStream(t, context.Background(), body)
		events, err := drainEvents(t, context.Background(), s)
		if err != nil {
			t.Fatalf("drainEvents() = %v, want nil", err)
		}
		if len(events) != 65 {
			t.Fatalf("events = %d, want 64 starts plus completed", len(events))
		}
		if last := events[len(events)-1]; last.Kind != model.ModelEventCompleted {
			t.Errorf("last event = %#v, want completed", last)
		}
	})
}
