// Command streaming is a focused single-Run example of the Axiom
// public API: a small host composes the real OpenAI-compatible
// adapter with the Kernel, starts one bounded Run, consumes its
// live events incrementally while the Run is in flight, and then
// reports the authoritative terminal result from Wait.
//
// The host reads its configuration from the environment:
//
//	OPENAI_BASE_URL  Chat Completions endpoint (empty selects the OpenAI default)
//	OPENAI_API_KEY   bearer token (empty sends no Authorization header)
//	OPENAI_MODEL     model reference (required; becomes the frozen Run ModelRef)
//
// Run it from the repository root:
//
//	OPENAI_MODEL=gpt-4o-mini go run ./examples/streaming
//
// The Run prompt defaults to "What is 12 + 30?" and may be
// overridden with one positional argument. A real provider is
// optional for the default test suite, which drives the example
// against a local fixture server instead.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"time"

	"github.com/rynvaro/axiom"
	openai "github.com/rynvaro/axiom/adapters/openai"
	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/store/memory"
	"github.com/rynvaro/axiom/tool"
)

const (
	agentID   = "streaming-agent"
	sessionID = "streaming-session"

	agentInstructions = "You are a helpful streaming assistant. Use the calculator tool for arithmetic."

	defaultPrompt = "What is 12 + 30?"

	// runTimeout bounds one Run; waitTimeout bounds the host's
	// final wait for its terminal result and is longer than the
	// Run timeout, so a Run normally terminates itself before
	// the wait can expire.
	runTimeout  = 120 * time.Second
	waitTimeout = 150 * time.Second

	maxSteps = 10
)

// config is the host-supplied configuration. The adapter itself
// never reads the process environment; the host reads these three
// variables and passes them explicitly.
type config struct {
	baseURL string
	apiKey  string
	model   string
}

func configFromEnv() (config, error) {
	cfg := config{
		baseURL: os.Getenv("OPENAI_BASE_URL"),
		apiKey:  os.Getenv("OPENAI_API_KEY"),
		model:   strings.TrimSpace(os.Getenv("OPENAI_MODEL")),
	}
	if cfg.model == "" {
		return config{}, errors.New("OPENAI_MODEL is required and must name a model")
	}
	return cfg, nil
}

// calculatorDefinition is the tool's public contract: two numbers,
// both required. It is the same shape as the calculator example's
// tool: small, deterministic and harmless.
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

// streamHost runs one bounded Run and consumes its live events
// incrementally while the Run is in flight. It keeps no transcript
// and implements no Agent Loop of its own.
type streamHost struct {
	kernel    *axiom.Kernel
	agent     domain.AgentDefinition
	sessionID string
	prompt    string
	out       io.Writer
	// obsHook, if non-nil, is called for every observed event
	// before it is printed. Tests use it to observe delivery
	// (for example, to end observation after the first delta).
	// The stream is passed so a test can close it mid-flight.
	obsHook func(stream event.Stream, ev event.Event)
	// obsCancel cancels the observation context. run sets it
	// before observation starts; tests use it through obsHook
	// to end observation mid-flight without touching the Run.
	obsCancel context.CancelFunc
	// waitTimeout bounds the host's final wait for the Run's
	// terminal result. A zero value selects the default
	// waitTimeout. main sets the default explicitly; tests set
	// a short bound to prove the wait-expiry shutdown without
	// waiting out the production bound.
	waitTimeout time.Duration
}

// run starts one bounded Run for the configured prompt, consumes
// its live events incrementally while it is in flight, and then
// reports the authoritative terminal result from Wait.
//
// The three contexts are distinct:
//
//   - The Run (lifetime) context bounds the Run itself. It is the
//     context passed to Start; ending it cancels the Run.
//   - The observation context is passed to Next. Ending it stops
//     observation with a context error; the Run continues, and
//     Wait stays independently usable afterwards.
//   - The wait context bounds the final Wait. Ending it interrupts
//     the wait only; the Run continues, and a later Wait can still
//     observe the terminal result. That is the public Wait
//     contract. This host is one-shot: if its Wait returns an
//     error, the host reports the error and exits; the deferred
//     lifetime-context cancellation then asks the Run to stop,
//     and no later Wait happens in this host. Cancellation is
//     cooperative — a request, not evidence the Run reached a
//     terminal state — so the host never claims the Run is known
//     terminal or that it leaves it running.
//
// Observation ends when the terminal event is delivered (Next
// returns io.EOF), when observation is cancelled, or when the
// stream is closed or overflows. None of those ends the Run: this
// host never calls Cancel — the Run is bounded by its own timeout,
// and cancelling it is a host policy this example does not have.
// After observation ends, Wait is always consulted for the
// authoritative terminal result. Live text is provisional and is
// never presented as the final answer.
func (h *streamHost) run(ctx context.Context) error {
	runCtx, cancelRun := context.WithTimeout(ctx, runTimeout)
	defer cancelRun()
	handle, err := h.kernel.Start(runCtx, domain.RunRequest{
		SessionID: h.sessionID,
		Agent:     h.agent,
		Input:     h.prompt,
	})
	if err != nil {
		return fmt.Errorf("start run: %w", err)
	}
	obsCtx, cancelObs := context.WithCancel(ctx)
	h.obsCancel = cancelObs
	defer cancelObs()
	if err := h.observe(obsCtx, handle.Events()); err != nil {
		// Observation ended without the terminal event: the
		// live stream is over, but the Run is not. Report it
		// and keep going to Wait.
		fmt.Fprintf(h.out, "observation ended: %v\n", err)
	}
	// Detach explicitly now that observation is over, whatever
	// the outcome. Cancelling the observation context only
	// cancels one Next read — queued events stay queued and
	// the stream stays usable — so it does not detach this
	// consumer. Close detaches it and discards buffered
	// events; without it, events would keep accumulating in
	// the bounded buffer while the host waits. Close is
	// idempotent after EOF, close, or overflow, and never
	// cancels or pauses the Run.
	_ = handle.Events().Close()
	timeout := h.waitTimeout
	if timeout <= 0 {
		timeout = waitTimeout
	}
	waitCtx, cancelWait := context.WithTimeout(ctx, timeout)
	defer cancelWait()
	result, err := handle.Wait(waitCtx)
	if err != nil {
		return fmt.Errorf("wait for run: %w", err)
	}
	h.printResult(result)
	return nil
}

// observe consumes the Run's live events until the terminal event
// is delivered (io.EOF) or Next reports an error. Every event is
// printed as it arrives; text deltas are provisional fragments of
// the message being assembled, not the final answer. It returns
// nil on clean exhaustion (the terminal event was delivered) and
// the Next error otherwise. Either way the Run is unaffected: a
// cancelled read, an explicit close, or an overflow detaches only
// this consumer. The caller closes the stream after observe
// returns; cancelling the observation context alone does not
// detach (it only cancels one Next read and leaves queued events
// in place).
func (h *streamHost) observe(ctx context.Context, stream event.Stream) error {
	for {
		ev, err := stream.Next(ctx)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if h.obsHook != nil {
			h.obsHook(stream, ev)
		}
		h.printEvent(ev)
	}
}

// printEvent renders one live event. Text deltas print as
// provisional fragments; lifecycle events print as one line each.
// Tool arguments are never rendered: only the tool name (from the
// committed message) and the call ID are shown.
//
// Every line carries the correlation IDs the event already has,
// so provisional fragments can be matched to their committed
// message and repeated calls told apart: MessageID on message
// events (a delta shares the preassigned ID of its later
// message.completed), StepID on model and tool lifecycle events,
// and call IDs alongside tool names on the announcement. The same
// wire CallID may legally recur in a later model invocation, so
// the StepID is what distinguishes repeated calls.
func (h *streamHost) printEvent(ev event.Event) {
	switch ev.Type {
	case event.EventMessageDelta:
		fmt.Fprintf(h.out, "[live] message.delta %s %q\n", ev.MessageID, ev.Delta)
	case event.EventMessageCompleted:
		if ev.Message == nil {
			fmt.Fprintf(h.out, "[live] message.completed %s\n", ev.MessageID)
			return
		}
		line := "[live] message.completed " + ev.MessageID
		if ev.Message.Text != "" {
			line += fmt.Sprintf(" %q", ev.Message.Text)
		}
		if len(ev.Message.ToolCalls) > 0 {
			calls := make([]string, len(ev.Message.ToolCalls))
			for i, call := range ev.Message.ToolCalls {
				calls[i] = call.Name + " " + call.ID
			}
			what := "tool call"
			if len(calls) > 1 {
				what = "tool calls"
			}
			line += fmt.Sprintf(" (%s: %s)", what, strings.Join(calls, ", "))
		}
		fmt.Fprintln(h.out, line)
	case event.EventModelStarted:
		fmt.Fprintf(h.out, "[live] model.started %s\n", ev.StepID)
	case event.EventModelCompleted:
		fmt.Fprintf(h.out, "[live] model.completed %s\n", ev.StepID)
	case event.EventToolStarted:
		fmt.Fprintf(h.out, "[live] tool.started %s %s\n", ev.StepID, ev.ToolCallID)
	case event.EventToolCompleted:
		fmt.Fprintf(h.out, "[live] tool.completed %s %s\n", ev.StepID, ev.ToolCallID)
	case event.EventToolFailed:
		fmt.Fprintf(h.out, "[live] tool.failed %s %s: %v\n", ev.StepID, ev.ToolCallID, ev.Failure)
	case event.EventRunCompleted:
		fmt.Fprintln(h.out, "[live] run.completed")
	case event.EventRunFailed:
		fmt.Fprintf(h.out, "[live] run.failed: %v\n", ev.Failure)
	case event.EventRunCancelled:
		fmt.Fprintf(h.out, "[live] run.cancelled: %v\n", ev.Failure)
	default:
		fmt.Fprintf(h.out, "[live] %s\n", ev.Type)
	}
}

// printResult prints the authoritative terminal result from Wait.
// A nil Wait error does not imply success: the status and the final
// message are checked before anything is presented as an answer.
func (h *streamHost) printResult(result domain.RunResult) {
	switch result.Status {
	case domain.RunStatusCompleted:
		if result.Final == nil {
			// The engine guarantees a final message on
			// completion; a nil Final here would be a contract
			// violation, so report it rather than print an
			// empty answer.
			fmt.Fprintln(h.out, "Run completed without a final answer.")
			return
		}
		fmt.Fprintf(h.out, "final: %s\n", result.Final.Text)
	case domain.RunStatusCancelled:
		fmt.Fprintln(h.out, "Run cancelled.")
	case domain.RunStatusFailed:
		if result.Failure != nil {
			fmt.Fprintf(h.out, "Run failed: %v\n", result.Failure)
		} else {
			fmt.Fprintln(h.out, "Run failed.")
		}
	default:
		fmt.Fprintf(h.out, "Run ended with unexpected status %q.\n", result.Status)
	}
}

func main() {
	cfg, err := configFromEnv()
	if err != nil {
		log.Fatalf("streaming: %v", err)
	}
	model, err := openai.New(openai.Config{BaseURL: cfg.baseURL, APIKey: cfg.apiKey})
	if err != nil {
		log.Fatalf("streaming: create model: %v", err)
	}
	registry := tool.NewStaticRegistry()
	if err := registry.Register(calculatorDefinition(), calculatorExecutor{}); err != nil {
		log.Fatalf("streaming: register calculator: %v", err)
	}
	kernel, err := axiom.NewKernel(model, registry, memory.New())
	if err != nil {
		log.Fatalf("streaming: create kernel: %v", err)
	}
	agent := domain.AgentDefinition{
		ID:           agentID,
		Instructions: agentInstructions,
		ModelRef:     cfg.model,
		AllowedTools: []string{"calculator"},
		DefaultLimits: domain.RunLimits{
			MaxSteps: maxSteps,
			Timeout:  runTimeout,
		},
		// FailureHistoryPolicy stays at the zero value
		// (FailureHistoryIsolate): a failed Run publishes no
		// failure notice. The adapter rejects published
		// FailureNotices before any I/O; the host never drops
		// notices or changes this policy.
	}
	prompt := defaultPrompt
	if len(os.Args) > 1 {
		prompt = os.Args[1]
	}
	host := &streamHost{
		kernel:      kernel,
		agent:       agent,
		sessionID:   sessionID,
		prompt:      prompt,
		out:         os.Stdout,
		waitTimeout: waitTimeout,
	}
	fmt.Fprintln(os.Stdout, "Axiom streaming. One Run; live events are provisional, the final answer comes from Wait.")
	if err := host.run(context.Background()); err != nil {
		log.Fatalf("streaming: %v", err)
	}
}
