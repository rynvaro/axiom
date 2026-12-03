package execution

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/internal/nilcheck"
	"github.com/rynvaro/axiom/model"
	"github.com/rynvaro/axiom/store"
	"github.com/rynvaro/axiom/tool"
)

// defaultEventBufferCapacity is the fixed capacity of a Run's event
// buffer. It is an internal constant, not a public knob: 256 covers
// several model rounds with deltas for a typical Run, and overflow
// stays the defined slow-consumer path, never a Run failure.
const defaultEventBufferCapacity = 256

// eventSchemaVersion is the fixed event schema version emitted with
// every Run event. It is an internal constant, not a public knob.
const eventSchemaVersion = 1

// cleanupTimeout bounds the fresh contexts used for terminal
// persistence and session cleanup after the Run context has ended.
// Terminal CommitRun and AbortRun use a fresh context with this bound,
// never the already cancelled or expired Run context.
const cleanupTimeout = 5 * time.Second

// Engine is the private single-Run execution engine: it owns the
// admission-to-start sequence, the execution loop, and the concrete
// RunHandle. An Engine holds only its injected dependencies and no
// Run state, so Start may be called concurrently for distinct
// Sessions; the Store serializes admission per Session.
//
// The Engine is constructed by the root Kernel from already
// validated ports and never imports the root package: the concrete
// handle it returns satisfies the root RunHandle interface
// structurally.
type Engine struct {
	model    model.Model
	registry tool.Registry
	store    store.Store
}

// New returns an Engine using the injected ports. The ports must
// already be validated by the root NewKernel, including typed-nil
// rejection: a typed-nil adapter would fail only at the first call,
// after a Run was admitted. There are no functional options in
// v0.0.1.
func New(m model.Model, registry tool.Registry, s store.Store) *Engine {
	return &Engine{model: m, registry: registry, store: s}
}

// Start validates req, resolves and prepares the agent's allowed
// tools, atomically reserves the Session through Store.BeginRun, and
// returns the handle to the started Run. Start returns after
// admission without waiting for the Running commit or Run completion,
// so Cancel can still land on a Created Run. The launched goroutine
// may already have progressed before Start returns, so the Run is not
// guaranteed to still be Created when the handle is received.
//
// Admission order: the request is validated first; duplicate allowed
// tool names are rejected; each allowed tool is resolved through the
// Registry and prepared once (tool.Prepare) before BeginRun, so an
// invalid allowed definition fails admission with invalid_input and
// no Session is reserved. The same path serves built-in and
// host-supplied custom registries: the engine only ever sees
// tool.Registry, and Prepare is applied to every resolved allowed
// definition regardless of where it came from. A resource-limit
// rejection of arguments is not an admission failure: it is a normal
// tool_rejected outcome at execution time.
//
// The supplied ctx governs the lifetime of the Run: the Run context
// derives from it with the frozen Timeout, so a parent cancellation
// cancels the Run and a parent deadline fails it with
// limit_exceeded. A host wanting execution to survive an HTTP
// disconnect must supply a separate managed context. If admission has
// succeeded, the admitted Run is resolved normally even if the parent
// is now cancelled; a cancelled admission returns the context error
// and starts no Run.
//
// Start returns the concrete handle, which satisfies the root
// RunHandle interface structurally; the caller converts it to that
// interface. Store errors are returned unmapped: the host-facing
// boundary maps them, so a failed BeginRun surfaces the raw Store
// error here. Every other error is a typed RunError or a context
// error, in the same categories as before the extraction.
func (e *Engine) Start(ctx context.Context, req domain.RunRequest) (*runHandle, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	limits := req.Agent.DefaultLimits
	if req.Limits != nil {
		limits = *req.Limits
	}
	policy := req.Agent.FailureHistoryPolicy
	if req.FailureHistoryPolicy != nil {
		policy = *req.FailureHistoryPolicy
	}
	if err := checkDuplicateTools(req.Agent.AllowedTools); err != nil {
		return nil, err
	}
	tools, defs, err := e.prepareTools(req.Agent.AllowedTools)
	if err != nil {
		return nil, err
	}
	config := domain.RunConfig{
		AgentID:              req.Agent.ID,
		Instructions:         req.Agent.Instructions,
		ModelRef:             req.Agent.ModelRef,
		Tools:                defs,
		Limits:               limits,
		FailureHistoryPolicy: policy,
	}
	runID, err := newRunID()
	if err != nil {
		return nil, err
	}
	ref := domain.RunRef{SessionID: req.SessionID, RunID: runID}
	initial := domain.RunSnapshot{
		Ref:       ref,
		Config:    config,
		Status:    domain.RunStatusCreated,
		CreatedAt: time.Now().UTC(),
		Transcript: []domain.Message{
			{ID: "msg-1", RunID: runID, Role: domain.MessageRoleUser, Text: req.Input},
		},
	}
	session, admitted, err := e.store.BeginRun(ctx, initial)
	if err != nil {
		return nil, err
	}
	runCtx, runCancel := context.WithTimeout(ctx, config.Limits.Timeout)
	stream, err := event.NewRunStream(defaultEventBufferCapacity)
	if err != nil {
		// Unreachable for the fixed capacity, but an admitted Run
		// must never be left without a stream: release the
		// reservation before failing.
		runCancel()
		e.abortQuietly(ref)
		return nil, &domain.RunError{Code: domain.ErrorStorage, Message: "axiom: cannot create Run event stream"}
	}
	state := newRunState(ref, e.model, e.store, config, tools, session, admitted, stream, runCtx, runCancel)
	handle := &runHandle{state: state}
	go state.run()
	return handle, nil
}

// checkDuplicateTools rejects a repeated allowed tool name. Duplicates
// are a host configuration error: silently normalizing them would hide
// a mistake, and preparing the same name twice would leave two
// bindings for one tool.
func checkDuplicateTools(names []string) error {
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if _, duplicate := seen[name]; duplicate {
			return &domain.RunError{Code: domain.ErrorInvalidInput, Message: fmt.Sprintf("axiom: duplicate allowed tool %q", name)}
		}
		seen[name] = struct{}{}
	}
	return nil
}

// prepareTools resolves and prepares each allowed tool name, in
// declared order. It returns the Run-local bindings and the frozen
// definitions (taken from the prepared validators, in the same order).
// A name the Registry does not resolve, a nil or typed-nil executor,
// a definition whose Name does not match the requested name, or a
// Prepare failure is an invalid allowed definition and fails
// admission with invalid_input, before any Session is reserved.
func (e *Engine) prepareTools(names []string) ([]preparedTool, []domain.ToolDefinition, error) {
	tools := make([]preparedTool, 0, len(names))
	defs := make([]domain.ToolDefinition, 0, len(names))
	for _, name := range names {
		def, executor, ok := e.registry.Resolve(name)
		if !ok {
			return nil, nil, &domain.RunError{Code: domain.ErrorInvalidInput, Message: fmt.Sprintf("axiom: allowed tool %q is not registered", name)}
		}
		if nilcheck.IsNil(executor) {
			return nil, nil, &domain.RunError{Code: domain.ErrorInvalidInput, Message: fmt.Sprintf("axiom: allowed tool %q has a nil executor", name)}
		}
		if def.Name != name {
			return nil, nil, &domain.RunError{Code: domain.ErrorInvalidInput, Message: fmt.Sprintf("axiom: registry returned a definition with a mismatched name for tool %q", name)}
		}
		prepared, err := tool.Prepare(def)
		if err != nil {
			return nil, nil, &domain.RunError{Code: domain.ErrorInvalidInput, Message: fmt.Sprintf("axiom: allowed tool %q has an invalid definition", name)}
		}
		tools = append(tools, preparedTool{name: name, validator: prepared, executor: executor})
		defs = append(defs, prepared.Definition())
	}
	return tools, defs, nil
}

// newRunID generates a Run ID: 16 bytes from crypto/rand,
// hex-encoded. Run IDs are unique only within their Session; the
// Store rejects a duplicate.
func newRunID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", &domain.RunError{Code: domain.ErrorInternal, Message: "axiom: cannot generate Run ID"}
	}
	return hex.EncodeToString(id[:]), nil
}

// abortQuietly releases a Session reservation after a Start failure
// that happened after admission. It uses a fresh bounded cleanup
// context, and its error is ignored: Start is already failing, and
// there is no Run to report the cleanup outcome to.
func (e *Engine) abortQuietly(ref domain.RunRef) {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	_ = e.store.AbortRun(ctx, ref)
}
