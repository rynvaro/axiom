package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rynvaro/axiom"
	openai "github.com/rynvaro/axiom/adapters/openai"
	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/store/memory"
	"github.com/rynvaro/axiom/tool"
)

const testTimeout = 10 * time.Second

// --- SSE builders (same shape as tests/integration/openai) ---

func chunk(delta, finish string) string {
	return "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":" + delta + ",\"finish_reason\":" + finish + "}],\"usage\":null}\n\n"
}

const doneFrame = "data: [DONE]\n\n"

func textAnswer(text string) string {
	return chunk(`{"content":`+strconv.Quote(text)+`}`, `"stop"`) + doneFrame
}

func toolCallAnswer(callID, name, args string) string {
	argsJSON, _ := json.Marshal(args)
	delta := `{"tool_calls":[{"index":0,"id":"` + callID + `","type":"function","function":{"name":"` + name + `","arguments":` + string(argsJSON) + `}}]}`
	return chunk(delta, `"tool_calls"`) + doneFrame
}

// --- Wire request inspection ---

// wireRequest is the subset of a Chat Completions request the
// fixture inspects: ordered messages with roles, text, tool calls
// and tool results.
type wireRequest struct {
	Messages []wireMessage `json:"messages"`
}

type wireMessage struct {
	Role       string         `json:"role"`
	Content    string         `json:"content"`
	ToolCalls  []wireToolCall `json:"tool_calls"`
	ToolCallID string         `json:"tool_call_id"`
}

type wireToolCall struct {
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func (r wireRequest) lastUserText() string {
	for i := len(r.Messages) - 1; i >= 0; i-- {
		if r.Messages[i].Role == "user" {
			return r.Messages[i].Content
		}
	}
	return ""
}

func (r wireRequest) hasUserText(text string) bool {
	for _, m := range r.Messages {
		if m.Role == "user" && m.Content == text {
			return true
		}
	}
	return false
}

func (r wireRequest) hasToolResult(text string) bool {
	for _, m := range r.Messages {
		if m.Role == "tool" && m.Content == text {
			return true
		}
	}
	return false
}

// hasToolResultSinceLastUser reports whether a tool result with the
// given content arrives after the last user message, that is, in
// the current turn. A result left in the history by an earlier turn
// does not count.
func (r wireRequest) hasToolResultSinceLastUser(text string) bool {
	lastUser := -1
	for i, m := range r.Messages {
		if m.Role == "user" {
			lastUser = i
		}
	}
	for i := lastUser + 1; i < len(r.Messages); i++ {
		if r.Messages[i].Role == "tool" && r.Messages[i].Content == text {
			return true
		}
	}
	return false
}

func (r wireRequest) hasToolMessage() bool {
	for _, m := range r.Messages {
		if m.Role == "tool" {
			return true
		}
	}
	return false
}

// lastToolCallID returns the ID of the most recently announced
// tool call in the request, or "" when the request announces none.
// The newest announcement is the one that matters: earlier
// announcements in the same request are history from prior turns.
func (r wireRequest) lastToolCallID() string {
	id := ""
	for _, m := range r.Messages {
		if len(m.ToolCalls) > 0 {
			id = m.ToolCalls[0].ID
		}
	}
	return id
}

func (r wireRequest) toolResultCallID() string {
	for _, m := range r.Messages {
		if m.Role == "tool" && m.ToolCallID != "" {
			return m.ToolCallID
		}
	}
	return ""
}

// --- Fixture server ---

// fixtureServer is a local HTTP SSE fixture driving the real A1
// adapter. It answers from the request's messages, so the script
// follows the conversation instead of a fixed request order:
//
//   - "What is 12 + 30?" calls the calculator on the first
//     invocation and answers with the sum once the request carries
//     that turn's tool result "42".
//   - "What is my favorite color?" answers from the history: the
//     remembered color when an earlier turn stated it,
//     "I don't know." otherwise.
//   - "fail please" returns a malformed chunk (protocol error).
//   - anything else gets a short text answer.
//
// With blockFirst set, the first request holds its response open
// until the request context ends, which proves cancellation
// releases the provider request.
type fixtureServer struct {
	mu         sync.Mutex
	requests   int
	sent       [][]byte
	blockFirst bool
	received   chan struct{}
	released   chan struct{}
	relOnce    sync.Once
	server     *httptest.Server
}

func newFixtureServer(t *testing.T, blockFirst bool) *fixtureServer {
	t.Helper()
	f := &fixtureServer{
		blockFirst: blockFirst,
		received:   make(chan struct{}),
		released:   make(chan struct{}),
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fixtureServer) handle(w http.ResponseWriter, req *http.Request) {
	raw, _ := io.ReadAll(req.Body)
	f.mu.Lock()
	n := f.requests
	f.requests++
	f.sent = append(f.sent, raw)
	block := f.blockFirst && n == 0
	f.mu.Unlock()
	if block {
		close(f.received)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-req.Context().Done()
		f.relOnce.Do(func() { close(f.released) })
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = w.Write([]byte(answerRequest(raw, n)))
}

func (f *fixtureServer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

// body returns the recorded request body for the nth provider
// request, or nil when fewer requests were made.
func (f *fixtureServer) body(n int) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n < 0 || n >= len(f.sent) {
		return nil
	}
	return f.sent[n]
}

// answerRequest renders the fixture's SSE answer for one Chat
// Completions request body. The dispatch keys on the last user
// message, so a tool result left in the history by an earlier turn
// does not steer a later turn: only the turn that asked for the
// calculation reads its own tool result. n is the zero-based
// request index; announced tool call IDs are derived from it, so
// repeated invocations never reuse an ID.
func answerRequest(raw []byte, n int) string {
	var req wireRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return "data: {not json\n\n" + doneFrame
	}
	switch req.lastUserText() {
	case "What is 12 + 30?":
		if req.hasToolResultSinceLastUser("42") {
			return textAnswer("12 + 30 = 42.")
		}
		return toolCallAnswer(fmt.Sprintf("call_calc_%d", n), "calculator", `{"a":12,"b":30}`)
	case "try the bad tool":
		// The model announces a tool the agent does not allow;
		// the engine rejects it without invoking the executor
		// and returns the rejection as a tool result. The next
		// request carries that tool message and recovers.
		if req.hasToolMessage() {
			return textAnswer("Recovered.")
		}
		return toolCallAnswer(fmt.Sprintf("call_bad_%d", n), "unknown_tool", `{"a":1,"b":2}`)
	case "What is my favorite color?":
		if req.hasUserText("My favorite color is blue.") {
			return textAnswer("Your favorite color is blue.")
		}
		return textAnswer("I don't know.")
	case "fail please":
		return "data: {not json\n\n" + doneFrame
	case "My favorite color is blue.":
		return textAnswer("Noted.")
	case "Thanks!":
		return textAnswer("You're welcome.")
	default:
		return textAnswer("Hi there.")
	}
}

// --- Test hosts ---

// countingCalculator records the calls it executes and answers
// with the real calculator result.
type countingCalculator struct {
	mu    sync.Mutex
	calls []domain.ToolCall
}

func (e *countingCalculator) Execute(ctx context.Context, call domain.ToolCall) (string, error) {
	e.mu.Lock()
	e.calls = append(e.calls, call)
	e.mu.Unlock()
	return calculatorExecutor{}.Execute(ctx, call)
}

func (e *countingCalculator) snapshot() []domain.ToolCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]domain.ToolCall, len(e.calls))
	copy(out, e.calls)
	return out
}

func newTestKernel(t *testing.T, fixture *fixtureServer, exec *countingCalculator) *axiom.Kernel {
	t.Helper()
	m, err := openai.New(openai.Config{BaseURL: fixture.server.URL, APIKey: "test-key"})
	if err != nil {
		t.Fatalf("openai.New() = %v, want nil", err)
	}
	registry := tool.NewStaticRegistry()
	if err := registry.Register(calculatorDefinition(), exec); err != nil {
		t.Fatalf("Register should not fail: %v", err)
	}
	kernel, err := axiom.NewKernel(m, registry, memory.New())
	if err != nil {
		t.Fatalf("NewKernel should not fail: %v", err)
	}
	return kernel
}

func testAgent() domain.AgentDefinition {
	return domain.AgentDefinition{
		ID:           "chat-agent",
		Instructions: "You are a helpful chat assistant. Use the calculator tool for arithmetic.",
		ModelRef:     "test-model",
		AllowedTools: []string{"calculator"},
		DefaultLimits: domain.RunLimits{
			MaxSteps: 10,
			Timeout:  30 * time.Second,
		},
		// FailureHistoryPolicy stays at the zero value (Isolate).
	}
}

// newTestHost builds a host with a driven signal channel; the test
// sends os.Interrupt on the returned channel to simulate Ctrl-C.
func newTestHost(t *testing.T, kernel *axiom.Kernel, sessionID string, out *bytes.Buffer) (*chatHost, chan os.Signal) {
	t.Helper()
	sigCh := make(chan os.Signal, 2)
	host := &chatHost{
		kernel:    kernel,
		agent:     testAgent(),
		sessionID: sessionID,
		in:        strings.NewReader(""),
		out:       out,
		signals:   sigCh,
	}
	return host, sigCh
}

// waitFor fails the test if ch does not close within the bound. The
// bound only guards against a hung test; the gate itself is the
// channel, not a sleep.
func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(testTimeout):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestConfigFromEnv(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "https://example.invalid/v1")
	t.Setenv("OPENAI_API_KEY", "test-key")
	t.Setenv("OPENAI_MODEL", "test-model")
	cfg, err := configFromEnv()
	if err != nil {
		t.Fatalf("configFromEnv() = %v, want nil", err)
	}
	if cfg.baseURL != "https://example.invalid/v1" || cfg.apiKey != "test-key" || cfg.model != "test-model" {
		t.Errorf("config = %+v, want the three variables passed through", cfg)
	}

	t.Setenv("OPENAI_MODEL", "  ")
	if _, err := configFromEnv(); err == nil {
		t.Error("whitespace-only OPENAI_MODEL should be rejected")
	}
	t.Setenv("OPENAI_MODEL", "")
	if _, err := configFromEnv(); err == nil {
		t.Error("empty OPENAI_MODEL should be rejected")
	}

	// Empty BaseURL and APIKey are valid: the adapter defaults
	// apply (OpenAI endpoint, no Authorization header).
	t.Setenv("OPENAI_BASE_URL", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("OPENAI_MODEL", "test-model")
	cfg, err = configFromEnv()
	if err != nil {
		t.Fatalf("configFromEnv() with empty BaseURL/APIKey = %v, want nil", err)
	}
	if cfg.baseURL != "" || cfg.apiKey != "" || cfg.model != "test-model" {
		t.Errorf("config = %+v, want empty BaseURL/APIKey passed through", cfg)
	}
}

func TestChatHistoryAcrossTurns(t *testing.T) {
	fixture := newFixtureServer(t, false)
	exec := &countingCalculator{}
	kernel := newTestKernel(t, fixture, exec)
	var out bytes.Buffer
	host, _ := newTestHost(t, kernel, "s1", &out)

	ctx := context.Background()
	first := host.runTurn(ctx, "My favorite color is blue.")
	if first.err != nil || first.result.Status != domain.RunStatusCompleted || first.result.Final == nil || first.result.Final.Text != "Noted." {
		t.Fatalf("first turn = %+v, %v; want completed with %q", first.result, first.err, "Noted.")
	}
	second := host.runTurn(ctx, "What is my favorite color?")
	if second.err != nil || second.result.Status != domain.RunStatusCompleted || second.result.Final == nil || second.result.Final.Text != "Your favorite color is blue." {
		t.Fatalf("second turn = %+v, %v; want completed with %q", second.result, second.err, "Your favorite color is blue.")
	}

	// The second turn's provider request carries the first turn's
	// committed history: the earlier user message and the
	// assistant's answer, ahead of the new user message.
	if got := fixture.count(); got != 2 {
		t.Fatalf("provider requests = %d, want 2", got)
	}
	var secondReq wireRequest
	if err := json.Unmarshal(fixture.body(1), &secondReq); err != nil {
		t.Fatalf("second request body is not valid JSON: %v", err)
	}
	if !secondReq.hasUserText("My favorite color is blue.") {
		t.Errorf("second request has no first-turn user message: %+v", secondReq.Messages)
	}
	found := false
	for _, m := range secondReq.Messages {
		if m.Role == "assistant" && strings.Contains(m.Content, "Noted.") {
			found = true
		}
	}
	if !found {
		t.Errorf("second request has no first-turn assistant answer: %+v", secondReq.Messages)
	}
	if last := secondReq.lastUserText(); last != "What is my favorite color?" {
		t.Errorf("second request last user message = %q, want the new turn's input", last)
	}
	if got := len(exec.snapshot()); got != 0 {
		t.Errorf("executor calls = %d, want 0 (no tool in the history turns)", got)
	}
}

func TestChatToolRoundTrip(t *testing.T) {
	fixture := newFixtureServer(t, false)
	exec := &countingCalculator{}
	kernel := newTestKernel(t, fixture, exec)
	var out bytes.Buffer
	host, _ := newTestHost(t, kernel, "s1", &out)

	turn := host.runTurn(context.Background(), "What is 12 + 30?")
	if turn.err != nil || turn.result.Status != domain.RunStatusCompleted {
		t.Fatalf("turn = %+v, %v; want completed", turn.result, turn.err)
	}
	if turn.result.Final == nil || turn.result.Final.Text != "12 + 30 = 42." {
		t.Fatalf("final = %+v, want %q", turn.result.Final, "12 + 30 = 42.")
	}
	if turn.tools != 1 {
		t.Errorf("turn tools = %d, want 1", turn.tools)
	}
	calls := exec.snapshot()
	if len(calls) != 1 {
		t.Fatalf("executor calls = %d, want 1", len(calls))
	}
	if calls[0].Name != "calculator" || calls[0].Arguments != `{"a":12,"b":30}` {
		t.Errorf("executor call = %+v, want calculator with the declared arguments", calls[0])
	}
	if got := fixture.count(); got != 2 {
		t.Fatalf("provider requests = %d, want 2 (tool call, then answer)", got)
	}
	// The second request carries the tool result correlated with
	// the call the fixture announced for the first request
	// ("call_calc_0"); the engine echoes the announced ID in the
	// assistant message of the same request.
	var secondReq wireRequest
	if err := json.Unmarshal(fixture.body(1), &secondReq); err != nil {
		t.Fatalf("second request body is not valid JSON: %v", err)
	}
	if got := secondReq.toolResultCallID(); got != "call_calc_0" {
		t.Errorf("second request tool result call ID = %q, want call_calc_0", got)
	}
	if got := secondReq.lastToolCallID(); got != secondReq.toolResultCallID() {
		t.Errorf("second request announced call ID = %q, want it to match the tool result %q", got, secondReq.toolResultCallID())
	}
	if !secondReq.hasToolResult("42") {
		t.Errorf("second request has no tool result 42: %+v", secondReq.Messages)
	}
	// The committed snapshot holds the full round trip.
	snap, err := kernel.GetRun(context.Background(), turn.result.Ref)
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if len(snap.Transcript) != 4 {
		t.Fatalf("transcript has %d messages, want 4 (user, assistant, tool result, final)", len(snap.Transcript))
	}
	toolSteps := 0
	for _, step := range snap.Steps {
		if step.Kind == domain.StepKindTool {
			toolSteps++
		}
	}
	if toolSteps != 1 {
		t.Errorf("tool steps = %d, want 1", toolSteps)
	}
	// The printed turn names the tool use without rendering its
	// arguments as assistant text.
	host.printTurn(turn)
	if got := out.String(); !strings.Contains(got, "Assistant: 12 + 30 = 42. [used the calculator]") {
		t.Errorf("printed turn = %q, want the final answer with the tool note", got)
	}
	if strings.Contains(out.String(), `"a":12`) {
		t.Errorf("printed turn renders tool arguments: %q", out.String())
	}
}

func TestChatFailedTurnThenSuccess(t *testing.T) {
	fixture := newFixtureServer(t, false)
	exec := &countingCalculator{}
	kernel := newTestKernel(t, fixture, exec)
	var out bytes.Buffer
	host, _ := newTestHost(t, kernel, "s1", &out)

	ctx := context.Background()
	failed := host.runTurn(ctx, "fail please")
	if failed.err != nil {
		t.Fatalf("failed turn host error = %v, want a Run failure instead", failed.err)
	}
	if failed.result.Status != domain.RunStatusFailed {
		t.Fatalf("failed turn status = %v, want failed", failed.result.Status)
	}
	if failed.result.Failure == nil || failed.result.Failure.Code != domain.ErrorProtocol {
		t.Fatalf("failed turn failure = %+v, want protocol_error", failed.result.Failure)
	}
	if failed.result.Final != nil {
		t.Errorf("failed turn final = %+v, want nil (no fabricated answer)", failed.result.Final)
	}

	// The default Isolate policy publishes no failure notice, so
	// the next turn starts clean and reaches the provider.
	next := host.runTurn(ctx, "Hello")
	if next.err != nil || next.result.Status != domain.RunStatusCompleted || next.result.Final == nil || next.result.Final.Text != "Hi there." {
		t.Fatalf("next turn = %+v, %v; want completed with %q", next.result, next.err, "Hi there.")
	}
	if got := fixture.count(); got != 2 {
		t.Fatalf("provider requests = %d, want 2 (the second turn must reach the provider)", got)
	}
	host.printTurn(failed)
	if got := out.String(); !strings.Contains(got, "Run failed:") {
		t.Errorf("printed failure = %q, want a Run failed line", got)
	}
	if strings.Contains(out.String(), "Assistant:") {
		t.Errorf("printed failure renders an answer: %q", out.String())
	}
}

func TestChatIndependentSessions(t *testing.T) {
	fixture := newFixtureServer(t, false)
	exec := &countingCalculator{}
	kernel := newTestKernel(t, fixture, exec)
	ctx := context.Background()

	var outA, outB bytes.Buffer
	hostA, _ := newTestHost(t, kernel, "s-a", &outA)
	hostB, _ := newTestHost(t, kernel, "s-b", &outB)

	turnA := hostA.runTurn(ctx, "My favorite color is blue.")
	if turnA.err != nil || turnA.result.Status != domain.RunStatusCompleted {
		t.Fatalf("session A turn = %+v, %v; want completed", turnA.result, turnA.err)
	}
	turnB := hostB.runTurn(ctx, "What is my favorite color?")
	if turnB.err != nil || turnB.result.Status != domain.RunStatusCompleted || turnB.result.Final == nil || turnB.result.Final.Text != "I don't know." {
		t.Fatalf("session B turn = %+v, %v; want completed with %q", turnB.result, turnB.err, "I don't know.")
	}
	if got := fixture.count(); got != 2 {
		t.Fatalf("provider requests = %d, want 2", got)
	}
	// Session B's request carries only its own history.
	var reqB wireRequest
	if err := json.Unmarshal(fixture.body(1), &reqB); err != nil {
		t.Fatalf("session B request body is not valid JSON: %v", err)
	}
	if reqB.hasUserText("My favorite color is blue.") {
		t.Errorf("session B request carries session A's history: %+v", reqB.Messages)
	}
	// Session A still remembers.
	again := hostA.runTurn(ctx, "What is my favorite color?")
	if again.err != nil || again.result.Status != domain.RunStatusCompleted || again.result.Final == nil || again.result.Final.Text != "Your favorite color is blue." {
		t.Fatalf("session A follow-up = %+v, %v; want completed with the remembered color", again.result, again.err)
	}
}

func TestChatCancelActiveRunThenNextTurn(t *testing.T) {
	fixture := newFixtureServer(t, true)
	exec := &countingCalculator{}
	kernel := newTestKernel(t, fixture, exec)
	var out bytes.Buffer
	host, sigCh := newTestHost(t, kernel, "s1", &out)

	// A cancellable parent is registered immediately: a failed
	// gate or assertion below must not leave cleanup waiting for
	// the full Run timeout on the blocked provider request.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	outcomeCh := make(chan turnOutcome, 1)
	go func() {
		outcomeCh <- host.runTurn(ctx, "Hello")
	}()
	// The provider request must be in flight before the interrupt
	// lands; otherwise the test would prove nothing about the
	// active Run.
	waitFor(t, fixture.received, "the provider request to arrive")
	sigCh <- os.Interrupt
	// Cancellation releases the provider request before any caller
	// Close: the fixture observes the request context ending.
	waitFor(t, fixture.released, "the provider request to be released")
	var outcome turnOutcome
	select {
	case outcome = <-outcomeCh:
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for the cancelled turn to end")
	}
	if outcome.err != nil {
		t.Fatalf("cancelled turn host error = %v, want a Cancelled Run", outcome.err)
	}
	if outcome.result.Status != domain.RunStatusCancelled {
		t.Fatalf("cancelled turn status = %v, want cancelled", outcome.result.Status)
	}
	if outcome.result.Final != nil {
		t.Errorf("cancelled turn final = %+v, want nil (no fabricated answer)", outcome.result.Final)
	}
	host.printTurn(outcome)
	if got := out.String(); !strings.Contains(got, "Run cancelled.") {
		t.Errorf("printed cancellation = %q, want a Run cancelled line", got)
	}

	// The session still works after the cancellation.
	next := host.runTurn(ctx, "Hello")
	if next.err != nil || next.result.Status != domain.RunStatusCompleted || next.result.Final == nil || next.result.Final.Text != "Hi there." {
		t.Fatalf("next turn = %+v, %v; want completed with %q", next.result, next.err, "Hi there.")
	}
}

func TestChatRejectedToolCallNotCounted(t *testing.T) {
	fixture := newFixtureServer(t, false)
	exec := &countingCalculator{}
	kernel := newTestKernel(t, fixture, exec)
	var out bytes.Buffer
	host, _ := newTestHost(t, kernel, "s1", &out)

	turn := host.runTurn(context.Background(), "try the bad tool")
	if turn.err != nil || turn.result.Status != domain.RunStatusCompleted {
		t.Fatalf("turn = %+v, %v; want completed", turn.result, turn.err)
	}
	if turn.result.Final == nil || turn.result.Final.Text != "Recovered." {
		t.Fatalf("final = %+v, want %q", turn.result.Final, "Recovered.")
	}
	if turn.tools != 0 {
		t.Errorf("turn tools = %d, want 0 (the rejected call never ran the executor)", turn.tools)
	}
	if calls := exec.snapshot(); len(calls) != 0 {
		t.Errorf("executor calls = %d, want 0", len(calls))
	}
	if got := fixture.count(); got != 2 {
		t.Fatalf("provider requests = %d, want 2 (rejected call, then recovery)", got)
	}
	// The rejected attempt is committed as a failed tool step, so
	// the snapshot proves the attempt happened and was not
	// counted as successful use.
	snap, err := kernel.GetRun(context.Background(), turn.result.Ref)
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	failedTools := 0
	for _, step := range snap.Steps {
		if step.Kind == domain.StepKindTool {
			if step.Status != domain.StepStatusFailed {
				t.Errorf("tool step status = %v, want failed", step.Status)
			}
			failedTools++
		}
	}
	if failedTools != 1 {
		t.Errorf("tool steps = %d, want 1 rejected attempt", failedTools)
	}
	host.printTurn(turn)
	if got := out.String(); strings.Contains(got, "[used the calculator]") {
		t.Errorf("printed turn = %q, want no tool-use note", got)
	}
	if got := out.String(); !strings.Contains(got, "Assistant: Recovered.") {
		t.Errorf("printed turn = %q, want the recovery answer", got)
	}
}

func TestChatSecondCalculationSameSession(t *testing.T) {
	fixture := newFixtureServer(t, false)
	exec := &countingCalculator{}
	kernel := newTestKernel(t, fixture, exec)
	var out bytes.Buffer
	host, _ := newTestHost(t, kernel, "s1", &out)

	ctx := context.Background()
	first := host.runTurn(ctx, "What is 12 + 30?")
	if first.err != nil || first.result.Status != domain.RunStatusCompleted || first.result.Final == nil || first.result.Final.Text != "12 + 30 = 42." {
		t.Fatalf("first turn = %+v, %v; want completed with %q", first.result, first.err, "12 + 30 = 42.")
	}
	if first.tools != 1 {
		t.Errorf("first turn tools = %d, want 1", first.tools)
	}
	// Asking the exact same question again must request a new
	// calculator execution: the earlier turn's tool result is
	// history now, not this turn's result.
	second := host.runTurn(ctx, "What is 12 + 30?")
	if second.err != nil || second.result.Status != domain.RunStatusCompleted || second.result.Final == nil || second.result.Final.Text != "12 + 30 = 42." {
		t.Fatalf("second turn = %+v, %v; want completed with %q", second.result, second.err, "12 + 30 = 42.")
	}
	if second.tools != 1 {
		t.Errorf("second turn tools = %d, want 1 (a new execution, not the old result)", second.tools)
	}
	if calls := exec.snapshot(); len(calls) != 2 {
		t.Fatalf("executor calls = %d, want 2 (one per turn)", len(calls))
	}
	if got := fixture.count(); got != 4 {
		t.Fatalf("provider requests = %d, want 4 (tool call and answer per turn)", got)
	}
	// The two invocations announce distinct call IDs: the second
	// turn's answer request echoes "call_calc_2", the first
	// turn's "call_calc_0".
	var firstAnswerReq, secondAnswerReq wireRequest
	if err := json.Unmarshal(fixture.body(1), &firstAnswerReq); err != nil {
		t.Fatalf("second request body is not valid JSON: %v", err)
	}
	if err := json.Unmarshal(fixture.body(3), &secondAnswerReq); err != nil {
		t.Fatalf("fourth request body is not valid JSON: %v", err)
	}
	if firstAnswerReq.lastToolCallID() == "" || firstAnswerReq.lastToolCallID() == secondAnswerReq.lastToolCallID() {
		t.Errorf("announced call IDs = %q and %q, want two distinct non-empty IDs", firstAnswerReq.lastToolCallID(), secondAnswerReq.lastToolCallID())
	}
}

// errReader fails every read with a fixed error.
type errReader struct{ err error }

func (r errReader) Read(p []byte) (int, error) { return 0, r.err }

func TestChatLoopInputError(t *testing.T) {
	readErr := errors.New("input read failed")

	t.Run("FailingReader", func(t *testing.T) {
		fixture := newFixtureServer(t, false)
		exec := &countingCalculator{}
		kernel := newTestKernel(t, fixture, exec)
		var out bytes.Buffer
		host := &chatHost{
			kernel:    kernel,
			agent:     testAgent(),
			sessionID: "s1",
			in:        errReader{err: readErr},
			out:       &out,
			signals:   make(chan os.Signal, 2),
		}
		err := host.run(context.Background())
		if !errors.Is(err, readErr) {
			t.Fatalf("run() = %v, want the input read error", err)
		}
		if got := out.String(); strings.Contains(got, "Bye.") {
			t.Errorf("loop output = %q, want no clean-exit Bye.", got)
		}
		if c := fixture.count(); c != 0 {
			t.Errorf("provider requests = %d, want 0 (no Run for the rejected input)", c)
		}
	})

	t.Run("OversizedLine", func(t *testing.T) {
		fixture := newFixtureServer(t, false)
		exec := &countingCalculator{}
		kernel := newTestKernel(t, fixture, exec)
		var out bytes.Buffer
		host := &chatHost{
			kernel:    kernel,
			agent:     testAgent(),
			sessionID: "s1",
			in:        strings.NewReader(strings.Repeat("x", 1024*1024+1) + "\n"),
			out:       &out,
			signals:   make(chan os.Signal, 2),
		}
		err := host.run(context.Background())
		if !errors.Is(err, bufio.ErrTooLong) {
			t.Fatalf("run() = %v, want bufio.ErrTooLong for a line over the 1 MiB bound", err)
		}
		if got := out.String(); strings.Contains(got, "Bye.") {
			t.Errorf("loop output = %q, want no clean-exit Bye.", got)
		}
		if c := fixture.count(); c != 0 {
			t.Errorf("provider requests = %d, want 0 (no Run for the rejected input)", c)
		}
	})
}

func TestChatInterruptedWaitStopsLoop(t *testing.T) {
	t.Run("WaitInterrupted", func(t *testing.T) {
		fixture := newFixtureServer(t, true)
		exec := &countingCalculator{}
		kernel := newTestKernel(t, fixture, exec)
		var out bytes.Buffer

		// A cancellable parent is registered immediately: a
		// failed gate or assertion below must not leave
		// cleanup waiting for the full Run timeout on the
		// blocked provider request.
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		host := &chatHost{
			kernel:    kernel,
			agent:     testAgent(),
			sessionID: "s1",
			in:        strings.NewReader("Hello\n"),
			out:       &out,
			signals:   make(chan os.Signal, 2),
		}
		done := make(chan error, 1)
		go func() { done <- host.run(ctx) }()
		// The provider request must be in flight before the
		// parent context is cancelled; otherwise the test
		// would prove nothing about the active Run.
		waitFor(t, fixture.received, "the provider request to arrive")
		cancel()
		// Cancellation releases the provider request, and the
		// loop stops instead of prompting for another turn.
		waitFor(t, fixture.released, "the provider request to be released")
		var err error
		select {
		case err = <-done:
		case <-time.After(testTimeout):
			t.Fatal("timed out waiting for the loop to stop on an interrupted wait")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("run() = %v, want context.Canceled", err)
		}
		// Either valid outcome is accepted: the wait may be
		// interrupted (error display) or the Run may reach its
		// terminal Cancelled result first (cancellation
		// display). Which one wins is the Kernel's Wait select,
		// not a host defect; both end the host.
		if got := out.String(); !strings.Contains(got, "error:") && !strings.Contains(got, "Run cancelled.") {
			t.Errorf("loop output = %q, want the interrupted wait or the terminal cancellation reported", got)
		}
		if got := strings.Count(out.String(), "You: "); got != 1 {
			t.Errorf("loop output has %d prompts, want 1 (no second turn after the interrupted wait)", got)
		}
		if c := fixture.count(); c != 1 {
			t.Errorf("provider requests = %d, want 1 (no turn after the interrupted wait)", c)
		}
	})

	t.Run("PromptCancelled", func(t *testing.T) {
		fixture := newFixtureServer(t, false)
		exec := &countingCalculator{}
		kernel := newTestKernel(t, fixture, exec)
		var out bytes.Buffer
		// The pipe never delivers input, so the prompt select
		// has only the cancelled parent context ready.
		reader, writer := io.Pipe()
		defer func() { _ = writer.Close() }()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		host := &chatHost{
			kernel:    kernel,
			agent:     testAgent(),
			sessionID: "s1",
			in:        reader,
			out:       &out,
			signals:   make(chan os.Signal, 2),
		}
		cancel()
		done := make(chan error, 1)
		go func() { done <- host.run(ctx) }()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("run() = %v, want context.Canceled", err)
			}
		case <-time.After(testTimeout):
			t.Fatal("timed out waiting for the loop to stop on a cancelled parent context")
		}
		if c := fixture.count(); c != 0 {
			t.Errorf("provider requests = %d, want 0 (no turn started)", c)
		}
	})
}

// TestChatWaitTimeoutStopsLoop proves the unresolved-Wait path
// with an independently expiring wait: the parent stays alive and
// the Run stays blocked on the provider, so the only way the wait
// ends is the host's short wait bound. The host then requests
// cancellation and stops instead of starting another turn.
func TestChatWaitTimeoutStopsLoop(t *testing.T) {
	fixture := newFixtureServer(t, true)
	exec := &countingCalculator{}
	kernel := newTestKernel(t, fixture, exec)
	var out bytes.Buffer
	host := &chatHost{
		kernel:    kernel,
		agent:     testAgent(),
		sessionID: "s1",
		in:        strings.NewReader("Hello\n"),
		out:       &out,
		signals:   make(chan os.Signal, 2),
		// Short wait bound: the Run stays blocked on the
		// provider, so the wait must expire while the Run is
		// still active. The parent context is never cancelled,
		// which isolates the wait expiry from Run cancellation.
		waitTimeout: 1 * time.Second,
	}
	done := make(chan error, 1)
	go func() { done <- host.run(context.Background()) }()
	// The provider request must be in flight before the wait
	// bound expires; otherwise the test would prove nothing
	// about the active Run.
	waitFor(t, fixture.received, "the provider request to arrive")
	// The expired wait requests cancellation, which releases
	// the provider request; the loop stops instead of
	// prompting for another turn.
	waitFor(t, fixture.released, "the provider request to be released")
	var err error
	select {
	case err = <-done:
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for the loop to stop on an expired wait")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("run() = %v, want context.DeadlineExceeded", err)
	}
	if got := out.String(); !strings.Contains(got, "error:") {
		t.Errorf("loop output = %q, want the wait error reported", got)
	}
	if got := strings.Count(out.String(), "You: "); got != 1 {
		t.Errorf("loop output has %d prompts, want 1 (no second turn after the expired wait)", got)
	}
	if c := fixture.count(); c != 1 {
		t.Errorf("provider requests = %d, want 1 (no turn after the expired wait)", c)
	}
	if c := len(exec.snapshot()); c != 0 {
		t.Errorf("executor calls = %d, want 0 (the calculator never ran)", c)
	}
}

func TestChatLoop(t *testing.T) {
	fixture := newFixtureServer(t, false)
	exec := &countingCalculator{}
	kernel := newTestKernel(t, fixture, exec)
	var out bytes.Buffer
	host := &chatHost{
		kernel:    kernel,
		agent:     testAgent(),
		sessionID: "s1",
		in:        strings.NewReader("Hello\n\nWhat is 12 + 30?\nThanks!\nexit\n"),
		out:       &out,
		signals:   make(chan os.Signal, 2),
	}
	if err := host.run(context.Background()); err != nil {
		t.Fatalf("run() = %v, want nil", err)
	}
	got := out.String()
	for _, want := range []string{
		"You: ",
		"Assistant: Hi there.",
		"Assistant: 12 + 30 = 42. [used the calculator]",
		// The turn after the tool turn still answers from its
		// own input: the tool result left in the history does
		// not steer it.
		"Assistant: You're welcome.",
		"Bye.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("loop output = %q, want it to contain %q", got, want)
		}
	}
	if c := fixture.count(); c != 4 {
		t.Errorf("provider requests = %d, want 4 (Hello, tool call, answer, Thanks!)", c)
	}
}

func TestChatLoopEOF(t *testing.T) {
	fixture := newFixtureServer(t, false)
	exec := &countingCalculator{}
	kernel := newTestKernel(t, fixture, exec)
	var out bytes.Buffer
	host := &chatHost{
		kernel:    kernel,
		agent:     testAgent(),
		sessionID: "s1",
		in:        strings.NewReader("Hello\n"),
		out:       &out,
		signals:   make(chan os.Signal, 2),
	}
	if err := host.run(context.Background()); err != nil {
		t.Fatalf("run() = %v, want nil", err)
	}
	got := out.String()
	if !strings.Contains(got, "Assistant: Hi there.") || !strings.Contains(got, "Bye.") {
		t.Errorf("loop output = %q, want one answered turn then Bye.", got)
	}
}

func TestChatLoopQuit(t *testing.T) {
	fixture := newFixtureServer(t, false)
	exec := &countingCalculator{}
	kernel := newTestKernel(t, fixture, exec)
	var out bytes.Buffer
	host := &chatHost{
		kernel:    kernel,
		agent:     testAgent(),
		sessionID: "s1",
		in:        strings.NewReader("quit\n"),
		out:       &out,
		signals:   make(chan os.Signal, 2),
	}
	if err := host.run(context.Background()); err != nil {
		t.Fatalf("run() = %v, want nil", err)
	}
	if got := out.String(); !strings.Contains(got, "Bye.") {
		t.Errorf("loop output = %q, want Bye.", got)
	}
	if c := fixture.count(); c != 0 {
		t.Errorf("provider requests = %d, want 0 (quit before any turn)", c)
	}
}

func TestChatLoopSignalAtPrompt(t *testing.T) {
	fixture := newFixtureServer(t, false)
	exec := &countingCalculator{}
	kernel := newTestKernel(t, fixture, exec)
	var out bytes.Buffer
	reader, writer := io.Pipe()
	defer func() { _ = writer.Close() }()
	sigCh := make(chan os.Signal, 2)
	host := &chatHost{
		kernel:    kernel,
		agent:     testAgent(),
		sessionID: "s1",
		in:        reader,
		out:       &out,
		signals:   sigCh,
	}
	done := make(chan error, 1)
	go func() { done <- host.run(context.Background()) }()
	// No input is ever written: the loop is blocked at the prompt.
	sigCh <- os.Interrupt
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run() = %v, want nil", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for the loop to exit on SIGINT")
	}
	if got := out.String(); !strings.Contains(got, "Bye.") {
		t.Errorf("loop output = %q, want Bye.", got)
	}
	if c := fixture.count(); c != 0 {
		t.Errorf("provider requests = %d, want 0 (signal at the prompt starts no turn)", c)
	}
}
