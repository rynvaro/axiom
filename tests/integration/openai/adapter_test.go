// Package openai_test verifies the OpenAI adapter against the public
// Kernel API over a local test server. No provider credentials or
// live network are involved: the server scripts the exact SSE bytes
// the adapter must normalize, and the Kernel runs the real execution
// loop around it.
package openai_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/rynvaro/axiom"
	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/store/memory"
	"github.com/rynvaro/axiom/tool"

	openai "github.com/rynvaro/axiom/adapters/openai"
)

const testTimeout = 10 * time.Second

// scriptedServer serves one scripted SSE body per provider request,
// in order. Extra requests repeat the last body.
type scriptedServer struct {
	mu       sync.Mutex
	bodies   []string
	requests int
}

func newScriptedServer(bodies ...string) (*scriptedServer, *httptest.Server) {
	s := &scriptedServer{bodies: bodies}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		s.mu.Lock()
		idx := s.requests
		s.requests++
		if idx >= len(s.bodies) {
			idx = len(s.bodies) - 1
		}
		body := s.bodies[idx]
		s.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(body))
	}))
	return s, server
}

func (s *scriptedServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

func chunk(delta, finish string) string {
	return "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-4o-mini\",\"choices\":[{\"index\":0,\"delta\":" + delta + ",\"finish_reason\":" + finish + "}],\"usage\":null}\n\n"
}

func usageFrame(usage string) string {
	return "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-4o-mini\",\"choices\":[],\"usage\":" + usage + "}\n\n"
}

const doneFrame = "data: [DONE]\n\n"

func textAnswer(text, usage string) string {
	body := chunk(`{"content":`+quote(text)+`}`, `"stop"`)
	if usage != "" {
		body += usageFrame(usage)
	}
	return body + doneFrame
}

func quote(s string) string {
	return `"` + s + `"`
}

// countingExecutor records the tool calls it executes and answers
// with a fixed result.
type countingExecutor struct {
	mu    sync.Mutex
	calls []domain.ToolCall
	out   string
}

func (e *countingExecutor) Execute(ctx context.Context, call domain.ToolCall) (string, error) {
	e.mu.Lock()
	e.calls = append(e.calls, call)
	e.mu.Unlock()
	return e.out, nil
}

func (e *countingExecutor) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.calls)
}

func (e *countingExecutor) first() domain.ToolCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls[0]
}

func testAgent(tools ...string) domain.AgentDefinition {
	return domain.AgentDefinition{
		ID:           "agent-1",
		Instructions: "You are a test agent.",
		ModelRef:     "gpt-4o-mini",
		AllowedTools: tools,
		DefaultLimits: domain.RunLimits{
			MaxSteps: 10,
			Timeout:  30 * time.Second,
		},
	}
}

func mustKernel(t *testing.T, m *openai.Model, reg tool.Registry) *axiom.Kernel {
	t.Helper()
	kernel, err := axiom.NewKernel(m, reg, memory.New())
	if err != nil {
		t.Fatalf("NewKernel should not fail: %v", err)
	}
	return kernel
}

func mustModel(t *testing.T, serverURL string) *openai.Model {
	t.Helper()
	m, err := openai.New(openai.Config{BaseURL: serverURL, APIKey: "test-key"})
	if err != nil {
		t.Fatalf("openai.New() = %v, want nil", err)
	}
	return m
}

func waitResult(t *testing.T, handle axiom.RunHandle) domain.RunResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	result, err := handle.Wait(ctx)
	if err != nil {
		t.Fatalf("Wait should return the terminal result: %v", err)
	}
	return result
}

func TestAdapterTextRun(t *testing.T) {
	_, server := newScriptedServer(textAnswer("Hello there.", `{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}`))
	defer server.Close()
	kernel := mustKernel(t, mustModel(t, server.URL), tool.NewStaticRegistry())
	handle, err := kernel.Start(context.Background(), domain.RunRequest{SessionID: "s1", Agent: testAgent(), Input: "Hi."})
	if err != nil {
		t.Fatalf("Start should not fail: %v", err)
	}
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed (failure: %+v)", result.Status, result.Failure)
	}
	if result.Final == nil || result.Final.Text != "Hello there." {
		t.Fatalf("final message = %+v, want %q", result.Final, "Hello there.")
	}
	if result.Usage.ModelInvocations != 1 {
		t.Errorf("ModelInvocations = %d, want 1", result.Usage.ModelInvocations)
	}
	if result.Usage.Input.KnownSum != 10 || result.Usage.Input.ReportedInvocations != 1 {
		t.Errorf("input usage = %+v, want sum 10 reported once", result.Usage.Input)
	}
	if result.Usage.Output.KnownSum != 5 || result.Usage.Output.ReportedInvocations != 1 {
		t.Errorf("output usage = %+v, want sum 5 reported once", result.Usage.Output)
	}
	if result.Usage.Total.KnownSum != 15 || result.Usage.Total.ReportedInvocations != 1 {
		t.Errorf("total usage = %+v, want sum 15 reported once", result.Usage.Total)
	}
}

func TestAdapterToolRoundTrip(t *testing.T) {
	toolCall := chunk(`{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"calculator","arguments":"{\"a\":2,\"b\":2}"}}]}`, `"tool_calls"`) + doneFrame
	_, server := newScriptedServer(toolCall, textAnswer("The answer is 4.", ""))
	defer server.Close()
	executor := &countingExecutor{out: "4"}
	registry := tool.NewStaticRegistry()
	if err := registry.Register(domain.ToolDefinition{
		Name:        "calculator",
		Description: "Adds two numbers.",
		InputSchema: []byte(`{"type":"object","properties":{"a":{"type":"number"},"b":{"type":"number"}},"required":["a","b"]}`),
	}, executor); err != nil {
		t.Fatalf("Register should not fail: %v", err)
	}
	kernel := mustKernel(t, mustModel(t, server.URL), registry)
	handle, err := kernel.Start(context.Background(), domain.RunRequest{SessionID: "s1", Agent: testAgent("calculator"), Input: "add 2 and 2"})
	if err != nil {
		t.Fatalf("Start should not fail: %v", err)
	}
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed (failure: %+v)", result.Status, result.Failure)
	}
	if result.Final == nil || result.Final.Text != "The answer is 4." {
		t.Fatalf("final message = %+v, want %q", result.Final, "The answer is 4.")
	}
	if executor.count() != 1 {
		t.Fatalf("executor calls = %d, want 1", executor.count())
	}
	call := executor.first()
	if call.Name != "calculator" || call.Arguments != `{"a":2,"b":2}` {
		t.Errorf("executor call = %+v, want calculator with the declared arguments", call)
	}
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if len(snap.Steps) != 3 {
		t.Fatalf("steps = %d, want 3 (model, tool, model)", len(snap.Steps))
	}
	if len(snap.Transcript) != 4 {
		t.Fatalf("transcript has %d messages, want 4 (user, assistant, tool result, final)", len(snap.Transcript))
	}
	toolMsg := snap.Transcript[2]
	if toolMsg.Role != domain.MessageRoleTool || toolMsg.ToolResult == nil || toolMsg.ToolResult.Failure != nil || toolMsg.ToolResult.Text != "4" {
		t.Errorf("tool message = %+v, want the successful result %q", toolMsg, "4")
	}
}

func TestAdapterMalformedStreamFailsRun(t *testing.T) {
	_, server := newScriptedServer("data: {not json\n\n" + doneFrame)
	defer server.Close()
	kernel := mustKernel(t, mustModel(t, server.URL), tool.NewStaticRegistry())
	handle, err := kernel.Start(context.Background(), domain.RunRequest{SessionID: "s1", Agent: testAgent(), Input: "Hi."})
	if err != nil {
		t.Fatalf("Start should not fail: %v", err)
	}
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed {
		t.Fatalf("Run status = %v, want failed", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorProtocol {
		t.Fatalf("failure = %+v, want protocol_error", result.Failure)
	}
}

func TestAdapterFailureNoticeBlocksNextRun(t *testing.T) {
	scripted, server := newScriptedServer(
		"data: {not json\n\n"+doneFrame,
		textAnswer("Hello there.", ""),
	)
	defer server.Close()
	kernel := mustKernel(t, mustModel(t, server.URL), tool.NewStaticRegistry())
	// Retain publishes the failed Run's notice to the Session; the
	// default Isolate policy publishes nothing, so the next Run
	// would start clean.
	agent := testAgent()
	agent.FailureHistoryPolicy = domain.FailureHistoryRetain

	first, err := kernel.Start(context.Background(), domain.RunRequest{SessionID: "s1", Agent: agent, Input: "Hi."})
	if err != nil {
		t.Fatalf("first Start should not fail: %v", err)
	}
	firstResult := waitResult(t, first)
	if firstResult.Status != domain.RunStatusFailed || firstResult.Failure.Code != domain.ErrorProtocol {
		t.Fatalf("first Run = %+v, want a protocol_error failure", firstResult.Failure)
	}

	// The failed Run publishes a failure notice to the Session. The
	// next Run carries it, and the adapter must reject the request
	// before any provider request is made.
	second, err := kernel.Start(context.Background(), domain.RunRequest{SessionID: "s1", Agent: agent, Input: "Hi again."})
	if err != nil {
		t.Fatalf("second Start should not fail: %v", err)
	}
	secondResult := waitResult(t, second)
	if secondResult.Status != domain.RunStatusFailed {
		t.Fatalf("second Run status = %v, want failed", secondResult.Status)
	}
	if secondResult.Failure == nil || secondResult.Failure.Code != domain.ErrorModel {
		t.Fatalf("second failure = %+v, want model_error", secondResult.Failure)
	}
	if got := scripted.count(); got != 1 {
		t.Fatalf("provider requests = %d, want 1 (the second Run must not reach the provider)", got)
	}
}
