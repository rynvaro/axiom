// Command chat is an interactive multi-turn example of the Axiom
// public API: a small terminal host composes the real
// OpenAI-compatible adapter with the Kernel, starts one Run per
// user turn in a single Session, and prints the committed final
// answer (or the terminal failure) of each turn. Committed history
// is assembled by the Kernel; the host keeps no transcript and
// implements no Agent Loop of its own.
//
// The host reads its configuration from the environment:
//
//	OPENAI_BASE_URL  Chat Completions endpoint (empty selects the OpenAI default)
//	OPENAI_API_KEY   bearer token (empty sends no Authorization header)
//	OPENAI_MODEL     model reference (required; becomes the frozen Run ModelRef)
//
// Run it from the repository root:
//
//	OPENAI_MODEL=gpt-4o-mini go run ./examples/chat
//
// A real provider is optional for the default test suite, which
// drives the example against a local fixture server instead.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/rynvaro/axiom"
	openai "github.com/rynvaro/axiom/adapters/openai"
	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/store/memory"
	"github.com/rynvaro/axiom/tool"
)

const (
	// agentID and sessionID are reused for every Run of the
	// session, so follow-up turns use the committed history
	// automatically.
	agentID   = "chat-agent"
	sessionID = "chat-session"

	agentInstructions = "You are a helpful chat assistant. Use the calculator tool for arithmetic."

	// runTimeout bounds one Run; waitTimeout bounds the host's
	// wait for its terminal result and is longer than the Run
	// timeout, so a Run normally terminates itself before the
	// wait can expire.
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

// chatHost runs one interactive session: repeated Runs in a single
// Session through the public Kernel API. It keeps no transcript;
// the Kernel assembles committed history for each Run.
type chatHost struct {
	kernel    *axiom.Kernel
	agent     domain.AgentDefinition
	sessionID string
	in        io.Reader
	out       io.Writer
	// signals delivers SIGINT. A nil channel disables interruption:
	// select never chooses it. main wires the real signal channel;
	// tests drive it directly.
	signals <-chan os.Signal
	// waitTimeout bounds the host's wait for a Run's terminal
	// result. A zero value selects the default waitTimeout.
	// main sets the default explicitly; tests set a short bound
	// to prove the unresolved-wait path without waiting out the
	// production bound.
	waitTimeout time.Duration
}

// lineResult is one line read from the input, or the end of it.
type lineResult struct {
	line string
	eof  bool
	err  error
}

// readLines feeds input lines to out until the input ends. It stops
// promptly when done closes, so returning from run never leaves it
// blocked on a send.
func (h *chatHost) readLines(out chan<- lineResult, done <-chan struct{}) {
	scanner := bufio.NewScanner(h.in)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		res := lineResult{line: scanner.Text()}
		select {
		case out <- res:
		case <-done:
			return
		}
	}
	res := lineResult{eof: true, err: scanner.Err()}
	select {
	case out <- res:
	case <-done:
	}
}

// run reads user turns until EOF, an exit command, or SIGINT at the
// prompt. It returns nil on a clean exit. A scanner error is
// reported, not hidden.
//
// Interrupt policy, in full: SIGINT while a Run is active cancels
// that Run through the public Cancel and the turn ends with the
// Run's terminal result; the loop then returns to the prompt.
// Repeated interrupts during the same Run only re-request
// cancellation (Cancel is idempotent) and never exit the loop.
// SIGINT at the prompt, the "exit" or "quit" command, or EOF
// (Ctrl-D) ends the session. EOF while a Run is active does not
// interrupt the Run: the turn completes first, and the loop exits
// when it reads again.
//
// A terminal Run failure (failed or cancelled) ends the turn and
// the loop can continue: no Run owns the Session afterwards. An
// unresolved host wait is different: the Run may still own the
// Session, so the loop stops instead of starting another turn.
// The same applies when the parent context ends while waiting at
// the prompt: the loop stops and reports the context error. These
// checks are deterministic: the loop tests the parent before each
// prompt and on input receipt, so a buffered EOF can never win
// over an ended parent by select chance.
func (h *chatHost) run(ctx context.Context) error {
	lines := make(chan lineResult, 1)
	done := make(chan struct{})
	defer close(done)
	go h.readLines(lines, done)
	for {
		// Check the parent before prompting: after a terminal
		// cancelled turn the parent may already be done while
		// an EOF is also buffered, and select would choose
		// between them at random. The explicit check makes the
		// cancelled exit deterministic.
		if err := ctx.Err(); err != nil {
			return err
		}
		fmt.Fprint(h.out, "You: ")
		select {
		case <-ctx.Done():
			// The parent context ended while waiting at the
			// prompt; there is no Run to interrupt, but the
			// host stops rather than starting another turn.
			return ctx.Err()
		case <-h.signals:
			// SIGINT at the prompt exits; there is no Run to interrupt.
			fmt.Fprintln(h.out, "Bye.")
			return nil
		case res := <-lines:
			// The parent may have ended while this line was in
			// flight; an ended host must not start a turn or
			// report EOF as a clean exit.
			if err := ctx.Err(); err != nil {
				return err
			}
			// Check the scanner error before EOF: a failed
			// read (or an oversized line) is an error, not a
			// clean end of input.
			if res.err != nil {
				return fmt.Errorf("read input: %w", res.err)
			}
			if res.eof {
				fmt.Fprintln(h.out, "Bye.")
				return nil
			}
			line := strings.TrimSpace(res.line)
			if line == "" {
				continue
			}
			if line == "exit" || line == "quit" {
				fmt.Fprintln(h.out, "Bye.")
				return nil
			}
			out := h.runTurn(ctx, line)
			h.printTurn(out)
			if out.unresolved {
				// The wait was interrupted before the Run's
				// terminal result was observed; the Run may
				// still own the Session, so no further turn
				// is safe.
				return out.err
			}
		}
	}
}

// turnOutcome is the outcome of one turn. err is a host error (a
// failed Start or an interrupted Wait), not a Run failure; a failed
// or cancelled Run is reported in result instead. unresolved marks
// an interrupted Wait: the Run's terminal result was never
// observed, so the caller must not start another turn. tools counts
// only successful calculator executions (see toolCallCount).
type turnOutcome struct {
	result     domain.RunResult
	tools      int
	err        error
	unresolved bool
}

// runTurn starts one Run for the user's input and waits for its
// terminal result. The returned outcome carries the terminal Run
// status; a nil Wait error does not imply success, so callers must
// check result.Status (and result.Final) before treating a turn as
// answered. When the wait itself is interrupted, the outcome is
// marked unresolved and the Run is asked to stop: the host is
// abandoning observation, and leaving the Run to continue would
// keep the Session owned by a Run the host no longer tracks.
func (h *chatHost) runTurn(ctx context.Context, input string) turnOutcome {
	handle, err := h.kernel.Start(ctx, domain.RunRequest{
		SessionID: h.sessionID,
		Agent:     h.agent,
		Input:     input,
	})
	if err != nil {
		return turnOutcome{err: fmt.Errorf("start run: %w", err)}
	}
	result, err := h.waitForResult(ctx, handle)
	if err != nil {
		// Request cancellation: the wait ended before the
		// terminal result was observed, so the Run may still
		// be alive. Cancel is idempotent and a no-op once the
		// Run is terminal.
		handle.Cancel()
		return turnOutcome{err: fmt.Errorf("wait for run: %w", err), unresolved: true}
	}
	return turnOutcome{result: result, tools: h.toolCallCount(ctx, handle)}
}

// waitOutcome is the terminal result of a Wait call.
type waitOutcome struct {
	result domain.RunResult
	err    error
}

// waitForResult waits for the Run's terminal result while watching
// for SIGINT. An interrupt cancels the Run through the public
// Cancel and the wait continues until the Run reaches its terminal
// status; the interrupt never fabricates an answer and never exits
// the loop.
func (h *chatHost) waitForResult(ctx context.Context, handle axiom.RunHandle) (domain.RunResult, error) {
	timeout := h.waitTimeout
	if timeout <= 0 {
		timeout = waitTimeout
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	done := make(chan waitOutcome, 1)
	go func() {
		result, err := handle.Wait(waitCtx)
		done <- waitOutcome{result: result, err: err}
	}()
	for {
		select {
		case out := <-done:
			return out.result, out.err
		case <-h.signals:
			handle.Cancel()
		}
	}
}

// toolCallCount counts the successful calculator executions of the
// Run, from the committed snapshot. It is best-effort display
// information: a snapshot error means the note is omitted, never a
// fabricated count. Only succeeded tool steps count: a rejected
// call (unknown or disallowed name, invalid arguments) is committed
// as a failed tool step without ever invoking the executor, so it
// must not be reported as calculator use. Tool arguments are never
// rendered as assistant text; only the count is shown.
func (h *chatHost) toolCallCount(ctx context.Context, handle axiom.RunHandle) int {
	snap, err := h.kernel.GetRun(ctx, handle.Ref())
	if err != nil {
		return 0
	}
	n := 0
	for _, step := range snap.Steps {
		if step.Kind == domain.StepKindTool && step.Status == domain.StepStatusSucceeded {
			n++
		}
	}
	return n
}

// printTurn prints the committed final answer of a completed turn,
// or the terminal failure of a failed or cancelled turn. Nothing
// is printed as an answer when the Run did not complete.
func (h *chatHost) printTurn(out turnOutcome) {
	if out.err != nil {
		fmt.Fprintf(h.out, "error: %v\n", out.err)
		return
	}
	switch out.result.Status {
	case domain.RunStatusCompleted:
		if out.result.Final == nil {
			// The engine guarantees a final message on
			// completion; a nil Final here would be a contract
			// violation, so report it rather than print an
			// empty answer.
			fmt.Fprintln(h.out, "Run completed without a final answer.")
			return
		}
		note := ""
		if out.tools == 1 {
			note = " [used the calculator]"
		} else if out.tools > 1 {
			note = fmt.Sprintf(" [used the calculator %d times]", out.tools)
		}
		fmt.Fprintf(h.out, "Assistant: %s%s\n", out.result.Final.Text, note)
	case domain.RunStatusCancelled:
		fmt.Fprintln(h.out, "Run cancelled.")
	case domain.RunStatusFailed:
		if out.result.Failure != nil {
			fmt.Fprintf(h.out, "Run failed: %v\n", out.result.Failure)
		} else {
			fmt.Fprintln(h.out, "Run failed.")
		}
	default:
		fmt.Fprintf(h.out, "Run ended with unexpected status %q.\n", out.result.Status)
	}
}

func main() {
	cfg, err := configFromEnv()
	if err != nil {
		log.Fatalf("chat: %v", err)
	}
	model, err := openai.New(openai.Config{BaseURL: cfg.baseURL, APIKey: cfg.apiKey})
	if err != nil {
		log.Fatalf("chat: create model: %v", err)
	}
	registry := tool.NewStaticRegistry()
	if err := registry.Register(calculatorDefinition(), calculatorExecutor{}); err != nil {
		log.Fatalf("chat: register calculator: %v", err)
	}
	kernel, err := axiom.NewKernel(model, registry, memory.New())
	if err != nil {
		log.Fatalf("chat: create kernel: %v", err)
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
		// failure notice, so the next turn starts clean. The
		// adapter rejects published FailureNotices before any
		// I/O; the host never drops notices or changes this
		// policy.
	}
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt)
	defer signal.Stop(sigCh)
	fmt.Fprintln(os.Stdout, "Axiom chat. Type a message per line; 'exit' or Ctrl-D ends the session. Ctrl-C during a run cancels it.")
	host := &chatHost{
		kernel:      kernel,
		agent:       agent,
		sessionID:   sessionID,
		in:          os.Stdin,
		out:         os.Stdout,
		signals:     sigCh,
		waitTimeout: waitTimeout,
	}
	if err := host.run(context.Background()); err != nil {
		log.Fatalf("chat: %v", err)
	}
}
