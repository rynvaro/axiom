package kernel_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/rynvaro/axiom"
	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/model"
	"github.com/rynvaro/axiom/store"
	"github.com/rynvaro/axiom/tool"
)

// testTimeout bounds waits that must complete promptly. It is a
// failure bound, not a timing assumption: a correct Run resolves
// immediately, and the bound only keeps a hung Run from hanging the
// suite until the global test timeout.
const testTimeout = 10 * time.Second

// testAgent returns an agent definition for tests: one agent with
// the given allowed tools, a 30s Run timeout, and a 10-step budget.
func testAgent(tools ...string) domain.AgentDefinition {
	return domain.AgentDefinition{
		ID:           "agent-1",
		Instructions: "You are a test agent.",
		ModelRef:     "fake-model",
		AllowedTools: tools,
		DefaultLimits: domain.RunLimits{
			MaxSteps: 10,
			Timeout:  30 * time.Second,
		},
	}
}

// toolDef returns a valid minimal tool definition for name: an
// object schema with no properties, so any JSON object is a valid
// argument.
func toolDef(name string) domain.ToolDefinition {
	return domain.ToolDefinition{
		Name:        name,
		Description: "Test tool " + name + ".",
		InputSchema: []byte(`{"type":"object"}`),
	}
}

// calculatorDef returns the calculator tool definition: two
// required numbers a and b.
func calculatorDef() domain.ToolDefinition {
	return domain.ToolDefinition{
		Name:        "calculator",
		Description: "Adds two numbers.",
		InputSchema: []byte(`{"type":"object","properties":{"a":{"type":"number"},"b":{"type":"number"}},"required":["a","b"]}`),
	}
}

// testRequest returns a RunRequest for session s1 with the given
// agent and input.
func testRequest(agent domain.AgentDefinition, input string) domain.RunRequest {
	return domain.RunRequest{SessionID: "s1", Agent: agent, Input: input}
}

// mustKernel builds a Kernel or fails the test.
func mustKernel(t *testing.T, m model.Model, reg tool.Registry, s store.Store) *axiom.Kernel {
	t.Helper()
	kernel, err := axiom.NewKernel(m, reg, s)
	if err != nil {
		t.Fatalf("NewKernel should not fail: %v", err)
	}
	return kernel
}

// mustStart starts a Run or fails the test.
func mustStart(t *testing.T, kernel *axiom.Kernel, req domain.RunRequest) axiom.RunHandle {
	t.Helper()
	handle, err := kernel.Start(context.Background(), req)
	if err != nil {
		t.Fatalf("Start should not fail: %v", err)
	}
	return handle
}

// waitResult waits for a Run's terminal result, bounded so a hung
// Run fails the test locally instead of hanging the suite.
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

// drainEvents reads a Run's event stream until it ends, bounded so
// a missing terminal event fails the test locally. It returns the
// events in order and the terminal read error (io.EOF after normal
// terminal delivery, ErrEventOverflow, or ErrEventStreamClosed).
func drainEvents(t *testing.T, handle axiom.RunHandle) ([]event.Event, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	var events []event.Event
	for {
		ev, err := handle.Events().Next(ctx)
		if err != nil {
			return events, err
		}
		events = append(events, ev)
		// The terminal event marks exhaustion: the stream yields
		// io.EOF after it, so stop here.
		switch ev.Type {
		case event.EventRunCompleted, event.EventRunFailed, event.EventRunCancelled:
			return events, nil
		}
	}
}

// eventTypes returns the types of events in order, for assertions.
func eventTypes(events []event.Event) []event.Type {
	types := make([]event.Type, len(events))
	for i, ev := range events {
		types[i] = ev.Type
	}
	return types
}

func int64ptr(n int64) *int64 { return &n }

// usageOf builds a Usage reporting the given input and output token
// counts.
func usageOf(in, out int64) *domain.Usage {
	// The fake model reports all three dimensions consistently,
	// so the total is the sum of input and output.
	return &domain.Usage{InputTokens: int64ptr(in), OutputTokens: int64ptr(out), TotalTokens: int64ptr(in + out)}
}

// copyScriptEvent returns an independent copy of ev, preserving the
// distinction between unknown usage (nil) and reported usage.
func copyScriptEvent(ev model.Event) model.Event {
	ev.Usage = copyScriptUsage(ev.Usage)
	return ev
}

func copyScriptUsage(u *domain.Usage) *domain.Usage {
	if u == nil {
		return nil
	}
	copied := *u
	if u.InputTokens != nil {
		v := *u.InputTokens
		copied.InputTokens = &v
	}
	if u.OutputTokens != nil {
		v := *u.OutputTokens
		copied.OutputTokens = &v
	}
	if u.TotalTokens != nil {
		v := *u.TotalTokens
		copied.TotalTokens = &v
	}
	return &copied
}

// copyScriptRequest returns an independent copy of req: messages,
// tools, and failure notices are copied, including nested byte
// slices and error pointers.
func copyScriptRequest(req model.Request) model.Request {
	if req.Messages != nil {
		messages := make([]domain.Message, len(req.Messages))
		for i, msg := range req.Messages {
			messages[i] = copyScriptMessage(msg)
		}
		req.Messages = messages
	}
	if req.Tools != nil {
		tools := make([]domain.ToolDefinition, len(req.Tools))
		for i, def := range req.Tools {
			tools[i] = copyScriptToolDefinition(def)
		}
		req.Tools = tools
	}
	if req.FailureNotices != nil {
		notices := make([]domain.RunFailureNotice, len(req.FailureNotices))
		for i, notice := range req.FailureNotices {
			notices[i] = copyScriptNotice(notice)
		}
		req.FailureNotices = notices
	}
	return req
}

func copyScriptMessage(msg domain.Message) domain.Message {
	if msg.ToolCalls != nil {
		calls := make([]domain.ToolCall, len(msg.ToolCalls))
		copy(calls, msg.ToolCalls)
		msg.ToolCalls = calls
	}
	if msg.ToolResult != nil {
		result := *msg.ToolResult
		result.Failure = result.Failure.Clone()
		msg.ToolResult = &result
	}
	return msg
}

func copyScriptToolDefinition(def domain.ToolDefinition) domain.ToolDefinition {
	if def.InputSchema != nil {
		def.InputSchema = bytes.Clone(def.InputSchema)
	}
	return def
}

func copyScriptNotice(notice domain.RunFailureNotice) domain.RunFailureNotice {
	notice.Failure = notice.Failure.Clone()
	return notice
}
