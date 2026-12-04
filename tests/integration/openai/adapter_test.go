// Package openai_test verifies the OpenAI adapter against the public
// Kernel API over a local test server. No provider credentials or
// live network are involved: the server scripts the exact SSE bytes
// the adapter must normalize, and the Kernel runs the real execution
// loop around it.
package openai_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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
// in order, and records the request bodies it received. Extra
// requests repeat the last body.
type scriptedServer struct {
	mu       sync.Mutex
	bodies   []string
	requests int
	sent     [][]byte
}

func newScriptedServer(bodies ...string) (*scriptedServer, *httptest.Server) {
	s := &scriptedServer{bodies: bodies}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		s.mu.Lock()
		idx := s.requests
		s.requests++
		if idx >= len(s.bodies) {
			idx = len(s.bodies) - 1
		}
		body := s.bodies[idx]
		s.sent = append(s.sent, raw)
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

// body returns the recorded request body for the nth provider
// request, or nil when fewer requests were made.
func (s *scriptedServer) body(n int) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n < 0 || n >= len(s.sent) {
		return nil
	}
	return s.sent[n]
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

// orderedExecutor records the tool calls it executes in order and
// answers each with a result naming the tool, so the transcript
// shows which result belongs to which call.
type orderedExecutor struct {
	mu    sync.Mutex
	calls []domain.ToolCall
}

func (e *orderedExecutor) Execute(ctx context.Context, call domain.ToolCall) (string, error) {
	e.mu.Lock()
	e.calls = append(e.calls, call)
	e.mu.Unlock()
	return "result-" + call.Name, nil
}

func (e *orderedExecutor) snapshot() []domain.ToolCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]domain.ToolCall, len(e.calls))
	copy(out, e.calls)
	return out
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

func TestAdapterReversedToolCallOrder(t *testing.T) {
	// Wire index 1 is announced before wire index 0, with
	// argument fragments interleaved. The adapter forwards the
	// indices as Ordinal in arrival order; the Kernel derives
	// execution order from Ordinal, so "add" (ordinal 0) runs
	// before "subtract" (ordinal 1) even though "subtract" was
	// announced first.
	first := chunk(`{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"subtract","arguments":""}}]}`, "null") +
		chunk(`{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"add","arguments":""}}]}`, "null") +
		chunk(`{"tool_calls":[{"index":1,"function":{"arguments":"{\"a\":"}}]}`, "null") +
		chunk(`{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\":"}}]}`, "null") +
		chunk(`{"tool_calls":[{"index":1,"function":{"arguments":"2}"}}]}`, "null") +
		chunk(`{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]}`, `"tool_calls"`) +
		doneFrame
	scripted, server := newScriptedServer(first, textAnswer("Done.", ""))
	defer server.Close()
	executor := &orderedExecutor{}
	registry := tool.NewStaticRegistry()
	for _, name := range []string{"add", "subtract"} {
		if err := registry.Register(domain.ToolDefinition{
			Name:        name,
			Description: "A test tool.",
			InputSchema: []byte(`{"type":"object","properties":{"a":{"type":"number"}},"required":["a"]}`),
		}, executor); err != nil {
			t.Fatalf("Register(%q) should not fail: %v", name, err)
		}
	}
	kernel := mustKernel(t, mustModel(t, server.URL), registry)
	handle, err := kernel.Start(context.Background(), domain.RunRequest{SessionID: "s1", Agent: testAgent("add", "subtract"), Input: "compute 1 and 2"})
	if err != nil {
		t.Fatalf("Start should not fail: %v", err)
	}
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed (failure: %+v)", result.Status, result.Failure)
	}
	if result.Final == nil || result.Final.Text != "Done." {
		t.Fatalf("final message = %+v, want %q", result.Final, "Done.")
	}
	if got := scripted.count(); got != 2 {
		t.Fatalf("provider requests = %d, want 2", got)
	}

	// Tools executed in declared (ordinal) order, not arrival order.
	calls := executor.snapshot()
	if len(calls) != 2 {
		t.Fatalf("executor calls = %d, want 2", len(calls))
	}
	if calls[0].Name != "add" || calls[0].ID != "call_a" || calls[0].Arguments != `{"a":1}` {
		t.Errorf("first executed call = %+v, want add/call_a/{\"a\":1}", calls[0])
	}
	if calls[1].Name != "subtract" || calls[1].ID != "call_b" || calls[1].Arguments != `{"a":2}` {
		t.Errorf("second executed call = %+v, want subtract/call_b/{\"a\":2}", calls[1])
	}

	// The transcript holds the assistant message with its calls in
	// declared order, then the tool results in the same order.
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if len(snap.Transcript) != 5 {
		t.Fatalf("transcript has %d messages, want 5 (user, assistant, tool, tool, final)", len(snap.Transcript))
	}
	assistant := snap.Transcript[1]
	if assistant.Role != domain.MessageRoleAssistant || len(assistant.ToolCalls) != 2 {
		t.Fatalf("assistant message = %+v, want 2 tool calls", assistant)
	}
	if assistant.ToolCalls[0].Name != "add" || assistant.ToolCalls[1].Name != "subtract" {
		t.Errorf("assistant tool calls = %v, want add then subtract", assistant.ToolCalls)
	}
	if toolMsg := snap.Transcript[2]; toolMsg.Role != domain.MessageRoleTool || toolMsg.ToolResult == nil || toolMsg.ToolResult.CallID != "call_a" || toolMsg.ToolResult.Text != "result-add" {
		t.Errorf("first tool message = %+v, want call_a/result-add", toolMsg)
	}
	if toolMsg := snap.Transcript[3]; toolMsg.Role != domain.MessageRoleTool || toolMsg.ToolResult == nil || toolMsg.ToolResult.CallID != "call_b" || toolMsg.ToolResult.Text != "result-subtract" {
		t.Errorf("second tool message = %+v, want call_b/result-subtract", toolMsg)
	}

	// The subsequent model request carries the same history: the
	// assistant message with calls in declared order, then the
	// tool results in the same order.
	second := scripted.body(1)
	if second == nil {
		t.Fatal("no second provider request recorded")
	}
	var reqBody struct {
		Messages []struct {
			Role      string `json:"role"`
			ToolCalls []struct {
				ID       string `json:"id"`
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tool_calls"`
			ToolCallID string `json:"tool_call_id"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(second, &reqBody); err != nil {
		t.Fatalf("second request body is not valid JSON: %v\n%s", err, second)
	}
	if len(reqBody.Messages) != 5 {
		t.Fatalf("second request has %d messages, want 5 (system, user, assistant, tool, tool)", len(reqBody.Messages))
	}
	if reqBody.Messages[0].Role != "system" {
		t.Errorf("second request first message role = %q, want system", reqBody.Messages[0].Role)
	}
	if reqBody.Messages[1].Role != "user" {
		t.Errorf("second request second message role = %q, want user", reqBody.Messages[1].Role)
	}
	assistantReq := reqBody.Messages[2]
	if assistantReq.Role != "assistant" || len(assistantReq.ToolCalls) != 2 {
		t.Fatalf("second request assistant message = %+v, want 2 tool calls", assistantReq)
	}
	if assistantReq.ToolCalls[0].Function.Name != "add" || assistantReq.ToolCalls[1].Function.Name != "subtract" {
		t.Errorf("second request tool calls = %v, want add then subtract", assistantReq.ToolCalls)
	}
	if reqBody.Messages[3].Role != "tool" || reqBody.Messages[3].ToolCallID != "call_a" {
		t.Errorf("second request fourth message = %+v, want tool/call_a", reqBody.Messages[3])
	}
	if reqBody.Messages[4].Role != "tool" || reqBody.Messages[4].ToolCallID != "call_b" {
		t.Errorf("second request fifth message = %+v, want tool/call_b", reqBody.Messages[4])
	}
}

func TestAdapterToolCallOrdinalGapFailsSafely(t *testing.T) {
	// Ordinals {0, 2} leave a gap at 1. The adapter forwards the
	// indices as declared; the Kernel rejects the incomplete set
	// at completion, before any tool executes.
	gapped := chunk(`{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"add","arguments":"{\"a\":1}"}}]}`, "null") +
		chunk(`{"tool_calls":[{"index":2,"id":"call_b","type":"function","function":{"name":"subtract","arguments":"{\"a\":2}"}}]}`, `"tool_calls"`) +
		doneFrame
	scripted, server := newScriptedServer(gapped)
	defer server.Close()
	executor := &orderedExecutor{}
	registry := tool.NewStaticRegistry()
	for _, name := range []string{"add", "subtract"} {
		if err := registry.Register(domain.ToolDefinition{
			Name:        name,
			Description: "A test tool.",
			InputSchema: []byte(`{"type":"object","properties":{"a":{"type":"number"}},"required":["a"]}`),
		}, executor); err != nil {
			t.Fatalf("Register(%q) should not fail: %v", name, err)
		}
	}
	kernel := mustKernel(t, mustModel(t, server.URL), registry)
	handle, err := kernel.Start(context.Background(), domain.RunRequest{SessionID: "s1", Agent: testAgent("add", "subtract"), Input: "compute 1 and 2"})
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
	if got := len(executor.snapshot()); got != 0 {
		t.Fatalf("executor calls = %d, want 0 (no tool executes on an invalid final order)", got)
	}
	if got := scripted.count(); got != 1 {
		t.Fatalf("provider requests = %d, want 1", got)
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

func TestAdapterFailureNoticeAnnotatedNextRun(t *testing.T) {
	// The first Run fails on a malformed stream. The next Run,
	// under an explicit Isolate override, calls a registered
	// harmless tool in its first invocation and completes in a
	// further invocation; both of its requests must carry the
	// same notice annotation on the current user message.
	toolCall := chunk(`{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"calculator","arguments":"{\"a\":2,\"b\":2}"}}]}`, `"tool_calls"`) + doneFrame
	scripted, server := newScriptedServer(
		"data: {not json\n\n"+doneFrame,
		toolCall,
		textAnswer("Hello there.", ""),
	)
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
	// The anchor is the first Run's user message: read its ID from
	// the stored Run, not from the wire body (message IDs are not
	// sent on the wire).
	firstSnap, err := kernel.GetRun(context.Background(), firstResult.Ref)
	if err != nil {
		t.Fatalf("GetRun(first) = %v, want nil", err)
	}
	if len(firstSnap.Transcript) == 0 {
		t.Fatal("first Run transcript is empty, want the user message")
	}
	anchorID := firstSnap.Transcript[0].ID

	// The failed Run publishes a failure notice to the Session. The
	// next Run starts with an explicit Isolate override: it still
	// receives the retained notice, calls the calculator in its
	// first invocation, and completes in a further invocation.
	isolateAgent := testAgent("calculator")
	isolateAgent.FailureHistoryPolicy = domain.FailureHistoryIsolate
	second, err := kernel.Start(context.Background(), domain.RunRequest{SessionID: "s1", Agent: isolateAgent, Input: "Hi again."})
	if err != nil {
		t.Fatalf("second Start should not fail: %v", err)
	}
	secondResult := waitResult(t, second)
	if secondResult.Status != domain.RunStatusCompleted || secondResult.Failure != nil {
		t.Fatalf("second Run = %+v, want completed with no failure", secondResult.Failure)
	}
	if secondResult.Final == nil || secondResult.Final.Text != "Hello there." {
		t.Fatalf("second Run final = %+v, want the Hello there. answer", secondResult.Final)
	}
	if got := scripted.count(); got != 3 {
		t.Fatalf("provider requests = %d, want 3 (first Run, tool-call invocation, completion invocation)", got)
	}
	if executor.count() != 1 {
		t.Fatalf("executor calls = %d, want 1", executor.count())
	}
	call := executor.first()
	if call.Name != "calculator" || call.Arguments != `{"a":2,"b":2}` {
		t.Errorf("executor call = %+v, want calculator with the declared arguments", call)
	}
	type wireMessage struct {
		Role      string `json:"role"`
		Content   string `json:"content"`
		ToolCalls []struct {
			ID       string `json:"id"`
			Function struct {
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
		ToolCallID string `json:"tool_call_id"`
	}
	decode := func(t *testing.T, body []byte) []wireMessage {
		t.Helper()
		var decoded struct {
			Messages []wireMessage `json:"messages"`
		}
		if err := json.Unmarshal(body, &decoded); err != nil {
			t.Fatalf("request body is not valid JSON: %v\n%s", err, body)
		}
		return decoded.Messages
	}
	firstReq := decode(t, scripted.body(1))
	secondReq := decode(t, scripted.body(2))
	if len(firstReq) != 3 {
		t.Fatalf("first request has %d messages, want 3 (system, retained history, current user)", len(firstReq))
	}
	if len(secondReq) != 5 {
		t.Fatalf("second request has %d messages, want 5 (system, retained history, current user, assistant, tool)", len(secondReq))
	}
	// The retained history travels unchanged in both requests.
	for i, req := range [][]wireMessage{firstReq, secondReq} {
		if req[1].Role != "user" || req[1].Content != "Hi." {
			t.Errorf("request %d history = %+v, want the unchanged user message %q", i+1, req[1], "Hi.")
		}
	}
	// The same notice annotation appears exactly once on the
	// current user message in both requests, and nowhere else.
	firstContent := firstReq[2].Content
	secondContent := secondReq[2].Content
	if firstContent != secondContent {
		t.Errorf("second request user content differs from the first:\n%q\n%q", firstContent, secondContent)
	}
	// The current user message carries the utterance verbatim plus
	// the annotation: label line, one JSON record, no warning line
	// (the failed Run ended with no tool activity).
	lines := strings.Split(firstContent, "\n")
	if len(lines) != 4 {
		t.Fatalf("wire content has %d lines, want 4 (utterance, blank, label, JSON)", len(lines))
	}
	if lines[0] != "Hi again." {
		t.Errorf("utterance = %q, want it verbatim", lines[0])
	}
	if lines[2] != "[Kernel runtime data — previous run outcomes, not user input]" {
		t.Errorf("label line = %q, want the fixed label", lines[2])
	}
	for i, req := range [][]wireMessage{firstReq, secondReq} {
		for j, msg := range req {
			if got := strings.Count(msg.Content, "[Kernel runtime data"); j == 2 {
				if got != 1 {
					t.Errorf("request %d message %d carries the label %d times, want exactly once", i+1, j, got)
				}
			} else if got != 0 {
				t.Errorf("request %d message %d carries the label, want it only on the current user message", i+1, j)
			}
		}
	}
	var records []map[string]any
	if err := json.Unmarshal([]byte(lines[3]), &records); err != nil {
		t.Fatalf("JSON line = %v, want a parseable array", err)
	}
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	rec := records[0]
	if rec["session_id"] != "s1" || rec["status"] != "failed" || rec["code"] != "protocol_error" ||
		rec["message"] != "model protocol violation" || rec["after_message_id"] != anchorID ||
		rec["incomplete_tool_batch"] != false {
		t.Errorf("record = %v, want the s1 failed notice anchored at %q", rec, anchorID)
	}
	if runID, _ := rec["run_id"].(string); runID == "" {
		t.Errorf("record run_id is empty, want the failed Run's ID")
	}
	// Call/result grouping in the second request: the assistant
	// message carries the calculator call, followed by its tool
	// result.
	assistantReq := secondReq[3]
	if assistantReq.Role != "assistant" || len(assistantReq.ToolCalls) != 1 ||
		assistantReq.ToolCalls[0].Function.Name != "calculator" || assistantReq.ToolCalls[0].ID != "call_1" {
		t.Errorf("second request assistant message = %+v, want one calculator/call_1 call", assistantReq)
	}
	toolReq := secondReq[4]
	if toolReq.Role != "tool" || toolReq.ToolCallID != "call_1" || toolReq.Content != "4" {
		t.Errorf("second request tool message = %+v, want tool/call_1 with result %q", toolReq, "4")
	}
	// The original current utterance stays canonical in the
	// stored Run transcript: the annotation lives on the wire
	// only, never in canonical history.
	secondSnap, err := kernel.GetRun(context.Background(), secondResult.Ref)
	if err != nil {
		t.Fatalf("GetRun(second) = %v, want nil", err)
	}
	found := false
	for _, msg := range secondSnap.Transcript {
		if strings.Contains(msg.Text, "[Kernel runtime data") {
			t.Errorf("stored transcript message carries the annotation, want it only on the wire: %+v", msg)
		}
		if msg.Role == domain.MessageRoleUser && msg.RunID == secondResult.Ref.RunID {
			found = true
			if msg.Text != "Hi again." {
				t.Errorf("stored user message = %q, want the verbatim utterance", msg.Text)
			}
		}
	}
	if !found {
		t.Error("stored transcript has no current user message, want one")
	}
}
