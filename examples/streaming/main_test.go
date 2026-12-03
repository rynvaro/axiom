package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rynvaro/axiom"
	openai "github.com/rynvaro/axiom/adapters/openai"
	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/store/memory"
	"github.com/rynvaro/axiom/tool"
)

const testTimeout = 10 * time.Second

// --- SSE builders (same shape as examples/chat) ---

func chunk(delta, finish string) string {
	return "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":" + delta + ",\"finish_reason\":" + finish + "}],\"usage\":null}\n\n"
}

const doneFrame = "data: [DONE]\n\n"

func textAnswer(text string) string {
	return chunk(`{"content":`+strconv.Quote(text)+`}`, `"stop"`) + doneFrame
}

// textAnswerSplit renders a text answer as one chunk per part; the
// last part carries the stop finish reason. The parts arrive as
// separate deltas, proving incremental delivery.
func textAnswerSplit(parts ...string) string {
	var b strings.Builder
	for i, p := range parts {
		finish := `null`
		if i == len(parts)-1 {
			finish = `"stop"`
		}
		b.WriteString(chunk(`{"content":`+strconv.Quote(p)+`}`, finish))
	}
	return b.String() + doneFrame
}

func toolCallAnswer(callID, name, args string) string {
	argsJSON, _ := json.Marshal(args)
	delta := `{"tool_calls":[{"index":0,"id":"` + callID + `","type":"function","function":{"name":"` + name + `","arguments":` + string(argsJSON) + `}}]}`
	return chunk(delta, `"tool_calls"`) + doneFrame
}

// floodToolCallAnswer renders one round with n single-character
// text deltas followed by a tool-call announcement. The text and
// the call belong to the same model round: the engine commits one
// message carrying both, then executes the tool. With n above the
// Run event buffer capacity (256), a consumer that stops reading
// is detached by overflow while the Run continues.
func floodToolCallAnswer(n int, callID, name, args string) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteString(chunk(`{"content":"x"}`, `null`))
	}
	argsJSON, _ := json.Marshal(args)
	delta := `{"tool_calls":[{"index":0,"id":"` + callID + `","type":"function","function":{"name":"` + name + `","arguments":` + string(argsJSON) + `}}]}`
	b.WriteString(chunk(delta, `"tool_calls"`))
	return b.String() + doneFrame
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

// toolResultCallID returns the call ID of the first tool result
// in the request, or "" when the request carries none.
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
// adapter. It answers from the request's messages:
//
//   - "What is 12 + 30?" calls the calculator on the first
//     invocation and answers with the sum in two deltas once the
//     request carries that turn's tool result "42".
//   - "flood please" answers the first invocation with 300
//     single-character deltas plus a calculator call, then with
//     the sum once the request carries the tool result.
//   - "fail please" returns a malformed chunk (protocol error).
//   - anything else gets a short text answer.
//
// With holdAnswer set, the answer round for "What is 12 + 30?"
// writes its first delta, flushes, and blocks until releaseHold
// is called: a delta reaches the consumer while the invocation
// is still open. holding closes when the fixture enters the hold.
type fixtureServer struct {
	mu         sync.Mutex
	requests   int
	sent       [][]byte
	holdAnswer bool
	holding    chan struct{}
	release    chan struct{}
	holdOnce   sync.Once
	relOnce    sync.Once
	second     chan struct{}
	server     *httptest.Server
}

func newFixtureServer(t *testing.T) *fixtureServer {
	t.Helper()
	f := &fixtureServer{
		holding: make(chan struct{}),
		release: make(chan struct{}),
		second:  make(chan struct{}),
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.server.Close)
	return f
}

// releaseHold lets a held answer response continue. It is safe to
// call more than once and safe to defer: a test that fails before
// releasing must not leave the handler blocked past cleanup.
func (f *fixtureServer) releaseHold() {
	f.relOnce.Do(func() { close(f.release) })
}

func (f *fixtureServer) handle(w http.ResponseWriter, req *http.Request) {
	raw, _ := io.ReadAll(req.Body)
	f.mu.Lock()
	n := f.requests
	f.requests++
	f.sent = append(f.sent, raw)
	if f.requests == 2 {
		close(f.second)
	}
	hold := f.holdAnswer && isHeldAnswer(raw)
	f.mu.Unlock()
	if hold {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(chunk(`{"content":"12 + 30 = "}`, `null`)))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		f.holdOnce.Do(func() { close(f.holding) })
		<-f.release
		_, _ = w.Write([]byte(chunk(`{"content":"42."}`, `"stop"`) + doneFrame))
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

// isHeldAnswer reports whether raw is the answer round for
// "What is 12 + 30?", the round the hold applies to.
func isHeldAnswer(raw []byte) bool {
	var req wireRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return false
	}
	return req.lastUserText() == "What is 12 + 30?" && req.hasToolResultSinceLastUser("42")
}

// answerRequest renders the fixture's SSE answer for one Chat
// Completions request body. The dispatch keys on the last user
// message, so a tool result left in the history by an earlier turn
// does not steer a later turn. n is the zero-based request index;
// announced tool call IDs are derived from it, so repeated
// invocations never reuse an ID.
func answerRequest(raw []byte, n int) string {
	var req wireRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return "data: {not json\n\n" + doneFrame
	}
	switch req.lastUserText() {
	case "What is 12 + 30?":
		if req.hasToolResultSinceLastUser("42") {
			return textAnswerSplit("12 + 30 = ", "42.")
		}
		return toolCallAnswer(fmt.Sprintf("call_calc_%d", n), "calculator", `{"a":12,"b":30}`)
	case "flood please":
		if req.hasToolResultSinceLastUser("42") {
			return textAnswer("12 + 30 = 42.")
		}
		return floodToolCallAnswer(300, fmt.Sprintf("call_flood_%d", n), "calculator", `{"a":12,"b":30}`)
	case "fail please":
		return "data: {not json\n\n" + doneFrame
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
		ID:           "streaming-agent",
		Instructions: "You are a helpful streaming assistant. Use the calculator tool for arithmetic.",
		ModelRef:     "test-model",
		AllowedTools: []string{"calculator"},
		DefaultLimits: domain.RunLimits{
			MaxSteps: 10,
			Timeout:  30 * time.Second,
		},
		// FailureHistoryPolicy stays at the zero value (Isolate).
	}
}

func newTestHost(t *testing.T, kernel *axiom.Kernel, sessionID, prompt string, out *bytes.Buffer) *streamHost {
	t.Helper()
	return &streamHost{
		kernel:    kernel,
		agent:     testAgent(),
		sessionID: sessionID,
		prompt:    prompt,
		out:       out,
	}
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

// assertOrdered fails the test unless each wanted string appears
// in out in the given order.
func assertOrdered(t *testing.T, out string, want ...string) {
	t.Helper()
	pos := 0
	for _, w := range want {
		i := strings.Index(out[pos:], w)
		if i < 0 {
			t.Errorf("output = %q, want it to contain %q after position %d", out, w, pos)
			return
		}
		pos += i + len(w)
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

// TestStreamingDeltaBeforeCompletion proves a text delta reaches
// the consumer before the fixture allows the invocation (and the
// Run) to complete: the fixture holds the answer response open
// after its first delta, and the test observes the delta while
// the hold is engaged.
func TestStreamingDeltaBeforeCompletion(t *testing.T) {
	fixture := newFixtureServer(t)
	fixture.holdAnswer = true
	defer fixture.releaseHold()
	exec := &countingCalculator{}
	kernel := newTestKernel(t, fixture, exec)
	var out bytes.Buffer
	host := newTestHost(t, kernel, "s1", "What is 12 + 30?", &out)

	deltaSeen := make(chan struct{})
	var deltaOnce sync.Once
	host.obsHook = func(stream event.Stream, ev event.Event) {
		if ev.Type == event.EventMessageDelta {
			deltaOnce.Do(func() { close(deltaSeen) })
		}
	}
	done := make(chan error, 1)
	go func() { done <- host.run(context.Background()) }()
	// The first delta must reach the consumer while the fixture
	// is still holding the rest of the answer response: the
	// invocation is open, so the delta is genuinely incremental,
	// not a split of a completed answer.
	waitFor(t, deltaSeen, "the first text delta to reach the consumer")
	waitFor(t, fixture.holding, "the fixture to hold the answer response")
	if c := fixture.count(); c != 2 {
		t.Fatalf("provider requests = %d, want 2 (tool call, then the held answer)", c)
	}
	// The Run is still in flight: only now is the rest of the
	// answer released.
	fixture.releaseHold()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run() = %v, want nil", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for the Run to finish after the release")
	}
	assertOrdered(t, out.String(),
		"[live] message.delta \"12 + 30 = \"",
		"[live] message.delta \"42.\"",
		"[live] run.completed",
		"final: 12 + 30 = 42.",
	)
	if calls := exec.snapshot(); len(calls) != 1 {
		t.Errorf("executor calls = %d, want 1", len(calls))
	}
}

// TestStreamingToolRoundTrip runs one Run end to end and checks
// the live events arrive in order, correlate with the tool
// execution, and stay provisional until Wait's authoritative
// result is printed.
func TestStreamingToolRoundTrip(t *testing.T) {
	fixture := newFixtureServer(t)
	exec := &countingCalculator{}
	kernel := newTestKernel(t, fixture, exec)
	var out bytes.Buffer
	host := newTestHost(t, kernel, "s1", "What is 12 + 30?", &out)

	if err := host.run(context.Background()); err != nil {
		t.Fatalf("run() = %v, want nil", err)
	}
	assertOrdered(t, out.String(),
		"[live] run.started",
		"[live] model.started",
		"[live] model.completed",
		"[live] message.completed (tool call: calculator)",
		"[live] tool.started call_calc_0",
		"[live] tool.completed call_calc_0",
		"[live] model.started",
		"[live] message.delta \"12 + 30 = \"",
		"[live] message.delta \"42.\"",
		"[live] model.completed",
		"[live] message.completed \"12 + 30 = 42.\"",
		"[live] run.completed",
		"final: 12 + 30 = 42.",
	)
	// The final answer is printed after the live events, from
	// Wait, not from observation: only one "final:" line exists
	// and it carries the committed text.
	if got := strings.Count(out.String(), "final: "); got != 1 {
		t.Errorf("output has %d final lines, want 1", got)
	}
	// Tool arguments are never rendered as assistant text.
	if strings.Contains(out.String(), `"a":12`) {
		t.Errorf("output renders tool arguments: %q", out.String())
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
	// the call the fixture announced for the first request.
	var secondReq wireRequest
	if err := json.Unmarshal(fixture.body(1), &secondReq); err != nil {
		t.Fatalf("second request body is not valid JSON: %v", err)
	}
	if got := secondReq.toolResultCallID(); got != "call_calc_0" {
		t.Errorf("second request tool result call ID = %q, want call_calc_0", got)
	}
	if !secondReq.hasToolResultSinceLastUser("42") {
		t.Errorf("second request has no tool result 42: %+v", secondReq.Messages)
	}
}

// TestStreamingObservationCancelledThenWait proves ending
// observation mid-flight does not cancel the Run: the host
// reports the ended observation, then Wait still returns the
// terminal result and the Run completes normally.
func TestStreamingObservationCancelledThenWait(t *testing.T) {
	fixture := newFixtureServer(t)
	exec := &countingCalculator{}
	kernel := newTestKernel(t, fixture, exec)
	var out bytes.Buffer
	host := newTestHost(t, kernel, "s1", "What is 12 + 30?", &out)

	var deltaOnce sync.Once
	host.obsHook = func(stream event.Stream, ev event.Event) {
		if ev.Type == event.EventMessageDelta {
			// End observation only, through the host's
			// observation cancel: the Run lifetime context
			// is untouched.
			deltaOnce.Do(func() { host.obsCancel() })
		}
	}
	if err := host.run(context.Background()); err != nil {
		t.Fatalf("run() = %v, want nil", err)
	}
	got := out.String()
	if !strings.Contains(got, "[live] message.delta \"12 + 30 = \"") {
		t.Errorf("output = %q, want the first delta delivered before the cancellation", got)
	}
	if !strings.Contains(got, "observation ended: context canceled") {
		t.Errorf("output = %q, want the ended observation reported", got)
	}
	if !strings.Contains(got, "final: 12 + 30 = 42.") {
		t.Errorf("output = %q, want the authoritative final answer from Wait", got)
	}
	// The Run was not cancelled: no cancellation line, the
	// calculator ran, and both provider requests completed.
	if strings.Contains(got, "Run cancelled.") {
		t.Errorf("output = %q, want no Run cancellation", got)
	}
	if calls := exec.snapshot(); len(calls) != 1 {
		t.Errorf("executor calls = %d, want 1 (the Run completed normally)", len(calls))
	}
	if c := fixture.count(); c != 2 {
		t.Errorf("provider requests = %d, want 2", c)
	}
}

// TestStreamingObservationClosedThenWait proves explicitly
// closing the event stream mid-flight does not cancel the Run:
// the host reports the ended observation, then Wait still
// returns the terminal result.
func TestStreamingObservationClosedThenWait(t *testing.T) {
	fixture := newFixtureServer(t)
	exec := &countingCalculator{}
	kernel := newTestKernel(t, fixture, exec)
	var out bytes.Buffer
	host := newTestHost(t, kernel, "s1", "What is 12 + 30?", &out)

	var deltaOnce sync.Once
	host.obsHook = func(stream event.Stream, ev event.Event) {
		if ev.Type == event.EventMessageDelta {
			// Close detaches only this consumer; the Run
			// continues and Wait stays authoritative.
			deltaOnce.Do(func() { _ = stream.Close() })
		}
	}
	if err := host.run(context.Background()); err != nil {
		t.Fatalf("run() = %v, want nil", err)
	}
	got := out.String()
	if !strings.Contains(got, "[live] message.delta \"12 + 30 = \"") {
		t.Errorf("output = %q, want the first delta delivered before the close", got)
	}
	if !strings.Contains(got, "observation ended: event stream closed") {
		t.Errorf("output = %q, want the ended observation reported", got)
	}
	if !strings.Contains(got, "final: 12 + 30 = 42.") {
		t.Errorf("output = %q, want the authoritative final answer from Wait", got)
	}
	if strings.Contains(got, "Run cancelled.") {
		t.Errorf("output = %q, want no Run cancellation", got)
	}
	if calls := exec.snapshot(); len(calls) != 1 {
		t.Errorf("executor calls = %d, want 1 (the Run completed normally)", len(calls))
	}
	if c := fixture.count(); c != 2 {
		t.Errorf("provider requests = %d, want 2", c)
	}
}

// TestStreamingOverflowDoesNotCancelRun proves an overflowing
// event buffer detaches only the consumer: the host's observe
// loop stalls on its first event while the fixture floods one
// round with 300 text deltas plus a tool call, far above the
// 256-event buffer. By the time the second provider request
// arrives, every round-one event has been emitted and the buffer
// has overflowed, so releasing the loop must surface the
// overflow — and Wait must still return the authoritative
// terminal result.
func TestStreamingOverflowDoesNotCancelRun(t *testing.T) {
	fixture := newFixtureServer(t)
	exec := &countingCalculator{}
	kernel := newTestKernel(t, fixture, exec)
	var out bytes.Buffer
	host := newTestHost(t, kernel, "s1", "flood please", &out)

	release := make(chan struct{})
	var blockOnce sync.Once
	host.obsHook = func(stream event.Stream, ev event.Event) {
		blockOnce.Do(func() { <-release })
	}
	done := make(chan error, 1)
	go func() { done <- host.run(context.Background()) }()
	// The second provider request proves round one finished:
	// all 300 deltas and the tool call were emitted while the
	// consumer read exactly one event, so the 256-event buffer
	// has overflowed before the release.
	waitFor(t, fixture.second, "the second provider request to arrive")
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run() = %v, want nil", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for the Run to finish after the release")
	}
	got := out.String()
	if !strings.Contains(got, "[live] run.started") {
		t.Errorf("output = %q, want the first event delivered before the stall", got)
	}
	if !strings.Contains(got, "observation ended: event stream overflow") {
		t.Errorf("output = %q, want the overflow reported as an ended observation", got)
	}
	// Observation delivered almost nothing, yet Wait produced
	// the final answer: no delta lines, exactly one final line.
	if strings.Contains(got, "message.delta") {
		t.Errorf("output = %q, want no delta lines (the consumer stalled before them)", got)
	}
	if !strings.Contains(got, "final: 12 + 30 = 42.") {
		t.Errorf("output = %q, want the authoritative final answer from Wait", got)
	}
	if strings.Contains(got, "Run cancelled.") {
		t.Errorf("output = %q, want no Run cancellation", got)
	}
	calls := exec.snapshot()
	if len(calls) != 1 {
		t.Fatalf("executor calls = %d, want 1 (the flooded round still called the calculator)", len(calls))
	}
	if calls[0].Name != "calculator" || calls[0].Arguments != `{"a":12,"b":30}` {
		t.Errorf("executor call = %+v, want calculator with the declared arguments", calls[0])
	}
	if got := fixture.count(); got != 2 {
		t.Errorf("provider requests = %d, want 2", got)
	}
}

// TestStreamingFailedRun proves a failed Run still yields its
// terminal result through Wait, with no fabricated answer.
func TestStreamingFailedRun(t *testing.T) {
	fixture := newFixtureServer(t)
	exec := &countingCalculator{}
	kernel := newTestKernel(t, fixture, exec)
	var out bytes.Buffer
	host := newTestHost(t, kernel, "s1", "fail please", &out)

	if err := host.run(context.Background()); err != nil {
		t.Fatalf("run() = %v, want nil (the Run failure is reported, not a host error)", err)
	}
	got := out.String()
	if !strings.Contains(got, "[live] run.failed:") {
		t.Errorf("output = %q, want the live run.failed event", got)
	}
	if !strings.Contains(got, "Run failed:") {
		t.Errorf("output = %q, want the terminal failure reported", got)
	}
	if strings.Contains(got, "final:") {
		t.Errorf("output = %q, want no fabricated final answer", got)
	}
	if strings.Contains(got, "observation ended:") {
		t.Errorf("output = %q, want no ended-observation note (the terminal event was delivered)", got)
	}
	if calls := exec.snapshot(); len(calls) != 0 {
		t.Errorf("executor calls = %d, want 0 (the Run failed before any tool call)", len(calls))
	}
	if c := fixture.count(); c != 1 {
		t.Errorf("provider requests = %d, want 1 (the failure is in the first round)", c)
	}
}
