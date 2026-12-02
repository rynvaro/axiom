// Command calculator is a minimal offline example of the Axiom public
// API: a scripted model asks the calculator tool to add two numbers,
// the kernel validates the call against its schema and runs it, and a
// second model round consumes the correlated result and answers in
// streamed text. No network access and no API key are involved; the
// model is scripted, so the run is deterministic.
//
// Run it from the repository root:
//
//	go run ./examples/calculator
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"sync"
	"time"

	"github.com/rynvaro/axiom"
	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/model"
	"github.com/rynvaro/axiom/store/memory"
	"github.com/rynvaro/axiom/tool"
)

// calculatorDefinition is the tool's public contract: two numbers,
// both required.
func calculatorDefinition() domain.ToolDefinition {
	return domain.ToolDefinition{
		Name:        "calculator",
		Description: "Adds two numbers.",
		InputSchema: []byte(`{"type":"object","properties":{"a":{"type":"number"},"b":{"type":"number"}},"required":["a","b"]}`),
	}
}

// calculatorExecutor implements tool.Executor. It adds the two
// validated arguments and returns the sum as text.
type calculatorExecutor struct{}

func (calculatorExecutor) Execute(ctx context.Context, call domain.ToolCall) (string, error) {
	var args struct {
		A float64 `json:"a"`
		B float64 `json:"b"`
	}
	if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil {
		return "", err
	}
	return fmt.Sprintf("%v", args.A+args.B), nil
}

// scriptedModel is a small offline model adapter. The first
// invocation asks the calculator to add 12 and 30; the second
// invocation reads the tool call and its correlated result out of
// the request and answers in two text deltas.
type scriptedModel struct {
	mu          sync.Mutex
	invocations int
}

// Stream implements model.Model.
func (m *scriptedModel) Stream(ctx context.Context, req model.Request) (model.Stream, error) {
	m.mu.Lock()
	m.invocations++
	round := m.invocations
	m.mu.Unlock()

	switch round {
	case 1:
		return newScriptedStream([]model.Event{
			{Kind: model.ModelEventToolCallStart, CallID: "call-1", ToolName: "calculator"},
			{Kind: model.ModelEventToolArgumentsDelta, CallID: "call-1", ArgumentsDelta: `{"a":12,"b":30}`},
			{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonToolCalls, Usage: &domain.Usage{InputTokens: int64Ptr(10), OutputTokens: int64Ptr(5), TotalTokens: int64Ptr(15)}},
		}), nil
	case 2:
		a, b, result, err := readCalculatorResult(req.Messages)
		if err != nil {
			return nil, err
		}
		return newScriptedStream([]model.Event{
			{Kind: model.ModelEventTextDelta, TextDelta: fmt.Sprintf("%v + %v = ", a, b)},
			{Kind: model.ModelEventTextDelta, TextDelta: result + "."},
			{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop, Usage: &domain.Usage{InputTokens: int64Ptr(10), OutputTokens: int64Ptr(5), TotalTokens: int64Ptr(15)}},
		}), nil
	default:
		return nil, fmt.Errorf("scripted model: unexpected invocation %d", round)
	}
}

func int64Ptr(v int64) *int64 { return &v }

// readCalculatorResult finds the calculator call and its correlated
// result in the model request: the assistant message carrying the
// tool call, and the tool message carrying the executor's text.
func readCalculatorResult(messages []domain.Message) (a, b float64, result string, err error) {
	var argsJSON string
	for _, msg := range messages {
		switch msg.Role {
		case domain.MessageRoleAssistant:
			for _, call := range msg.ToolCalls {
				if call.Name == "calculator" {
					argsJSON = call.Arguments
				}
			}
		case domain.MessageRoleTool:
			if msg.ToolResult != nil {
				result = msg.ToolResult.Text
			}
		}
	}
	if argsJSON == "" || result == "" {
		return 0, 0, "", fmt.Errorf("scripted model: no calculator call and result in the request")
	}
	var args struct {
		A float64 `json:"a"`
		B float64 `json:"b"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return 0, 0, "", err
	}
	return args.A, args.B, result, nil
}

// scriptedStream replays a fixed list of model events.
type scriptedStream struct {
	mu     sync.Mutex
	events []model.Event
	closed bool
}

func newScriptedStream(events []model.Event) *scriptedStream {
	return &scriptedStream{events: events}
}

// Next implements model.Stream.
func (s *scriptedStream) Next(ctx context.Context) (model.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return model.Event{}, io.EOF
	}
	if len(s.events) == 0 {
		return model.Event{}, io.EOF
	}
	ev := s.events[0]
	s.events = s.events[1:]
	return ev, nil
}

// Close implements model.Stream.
func (s *scriptedStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func main() {
	ctx := context.Background()

	registry := tool.NewStaticRegistry()
	if err := registry.Register(calculatorDefinition(), calculatorExecutor{}); err != nil {
		log.Fatalf("register calculator: %v", err)
	}
	kernel, err := axiom.NewKernel(&scriptedModel{}, registry, memory.New())
	if err != nil {
		log.Fatalf("new kernel: %v", err)
	}

	handle, err := kernel.Start(ctx, domain.RunRequest{
		SessionID: "s1",
		Agent: domain.AgentDefinition{
			ID:           "calculator-agent",
			Instructions: "You are a calculator assistant. Use the calculator tool for arithmetic.",
			ModelRef:     "scripted",
			AllowedTools: []string{"calculator"},
			DefaultLimits: domain.RunLimits{
				MaxSteps: 10,
				Timeout:  30 * time.Second,
			},
		},
		Input: "What is 12 + 30?",
	})
	if err != nil {
		log.Fatalf("start run: %v", err)
	}
	fmt.Printf("run %s started in session %s\n", handle.Ref().RunID, handle.Ref().SessionID)

	// Consume the Run's events as they arrive. The read context is
	// local to this consumer: cancelling it would stop only this
	// read, never the Run.
	for {
		ev, err := handle.Events().Next(ctx)
		if err == io.EOF {
			break
		}
		if err != nil {
			log.Fatalf("read event: %v", err)
		}
		printEvent(ev)
		if ev.Type == event.EventRunCompleted || ev.Type == event.EventRunFailed || ev.Type == event.EventRunCancelled {
			break
		}
	}

	// Wait is authoritative for the outcome even if event
	// consumption stopped early.
	result, err := handle.Wait(ctx)
	if err != nil {
		log.Fatalf("wait for run: %v", err)
	}
	fmt.Printf("final: %s\n", result.Final.Text)
	fmt.Printf("usage: %d model invocations, %d input tokens, %d output tokens, %d total tokens\n",
		result.Usage.ModelInvocations,
		result.Usage.Input.KnownSum,
		result.Usage.Output.KnownSum,
		result.Usage.Total.KnownSum)
}

func printEvent(ev event.Event) {
	switch ev.Type {
	case event.EventMessageDelta:
		fmt.Printf("[%d] message.delta %q\n", ev.Sequence, ev.Delta)
	case event.EventMessageCompleted:
		if len(ev.Message.ToolCalls) > 0 {
			fmt.Printf("[%d] message.completed %q (%d tool call)\n", ev.Sequence, ev.Message.Text, len(ev.Message.ToolCalls))
		} else {
			fmt.Printf("[%d] message.completed %q\n", ev.Sequence, ev.Message.Text)
		}
	case event.EventModelCompleted:
		if ev.Usage != nil {
			fmt.Printf("[%d] model.completed (usage: %d in, %d out)\n", ev.Sequence, usageValue(ev.Usage.InputTokens), usageValue(ev.Usage.OutputTokens))
		} else {
			fmt.Printf("[%d] model.completed\n", ev.Sequence)
		}
	case event.EventToolStarted:
		fmt.Printf("[%d] tool.started %s\n", ev.Sequence, ev.ToolCallID)
	case event.EventToolCompleted:
		fmt.Printf("[%d] tool.completed %s\n", ev.Sequence, ev.ToolCallID)
	case event.EventRunFailed:
		fmt.Printf("[%d] run.failed: %s\n", ev.Sequence, ev.Failure.Message)
	case event.EventRunCancelled:
		fmt.Printf("[%d] run.cancelled\n", ev.Sequence)
	default:
		fmt.Printf("[%d] %s\n", ev.Sequence, ev.Type)
	}
}

func usageValue(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}
