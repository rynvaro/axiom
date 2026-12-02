package axiom

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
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

// Kernel is the public execution kernel: it admits Runs, owns the
// Start/GetRun API, and composes the injected Model, Registry and
// Store ports. A Kernel holds only its injected dependencies and no
// Run state, so Start may be called concurrently for distinct
// Sessions; the Store serializes admission per Session.
type Kernel struct {
	model    model.Model
	registry tool.Registry
	store    store.Store
}

// NewKernel returns a Kernel using the injected ports. It rejects nil
// dependencies, including typed-nil values (a nil pointer stored in
// an interface), because a typed-nil adapter would fail only at the
// first call, after a Run was admitted. There are no functional
// options in v0.0.1.
func NewKernel(m model.Model, registry tool.Registry, s store.Store) (*Kernel, error) {
	if isNilDependency(m) {
		return nil, errors.New("axiom: NewKernel requires a non-nil Model")
	}
	if isNilDependency(registry) {
		return nil, errors.New("axiom: NewKernel requires a non-nil Registry")
	}
	if isNilDependency(s) {
		return nil, errors.New("axiom: NewKernel requires a non-nil Store")
	}
	return &Kernel{model: m, registry: registry, store: s}, nil
}

// isNilDependency reports whether v is nil. A plain == nil check
// catches only a nil interface; a typed-nil value (a nil pointer
// stored in an interface) would pass it and fail later at the first
// call, so nil-capable dynamic kinds are checked with reflection,
// following the same pattern as the tool registry's typed-nil check.
func isNilDependency(v any) bool {
	if v == nil {
		return true
	}
	value := reflect.ValueOf(v)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map,
		reflect.Pointer, reflect.Slice, reflect.UnsafePointer:
		return value.IsNil()
	default:
		return false
	}
}

// isNilExecutor reports whether executor is nil, including a
// typed-nil executor. It mirrors the tool registry's check, applied
// here to a Registry result instead of a registration.
func isNilExecutor(executor tool.Executor) bool {
	return isNilDependency(executor)
}

// Start validates req, resolves and prepares the agent's allowed
// tools, atomically reserves the Session through Store.BeginRun, and
// returns the handle to the started Run. Start returns after
// admission, before the Running commit, so Cancel can still land on a
// Created Run.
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
func (k *Kernel) Start(ctx context.Context, req domain.RunRequest) (RunHandle, error) {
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
	tools, defs, err := k.prepareTools(req.Agent.AllowedTools)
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
	session, admitted, err := k.store.BeginRun(ctx, initial)
	if err != nil {
		return nil, mapStoreError(err)
	}
	runCtx, runCancel := context.WithTimeout(ctx, config.Limits.Timeout)
	stream, err := event.NewRunStream(defaultEventBufferCapacity)
	if err != nil {
		// Unreachable for the fixed capacity, but an admitted Run
		// must never be left without a stream: release the
		// reservation before failing.
		runCancel()
		k.abortQuietly(ref)
		return nil, &domain.RunError{Code: domain.ErrorStorage, Message: "axiom: cannot create Run event stream"}
	}
	state := newRunState(ref, k.model, k.store, config, tools, session, admitted, stream, runCtx, runCancel)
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
func (k *Kernel) prepareTools(names []string) ([]preparedTool, []domain.ToolDefinition, error) {
	tools := make([]preparedTool, 0, len(names))
	defs := make([]domain.ToolDefinition, 0, len(names))
	for _, name := range names {
		def, executor, ok := k.registry.Resolve(name)
		if !ok {
			return nil, nil, &domain.RunError{Code: domain.ErrorInvalidInput, Message: fmt.Sprintf("axiom: allowed tool %q is not registered", name)}
		}
		if isNilExecutor(executor) {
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
func (k *Kernel) abortQuietly(ref domain.RunRef) {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	_ = k.store.AbortRun(ctx, ref)
}

// GetRun returns the stored snapshot of a Run. It is a straight
// Store lookup: a *domain.RunError with a defined code (not_found for
// a missing Run) is preserved, context errors pass through as-is
// rather than being mislabeled as storage failures, and anything else
// is a fixed storage error. The live handle is authoritative for the
// exceptional store-failure case, where GetRun shows the last
// persisted nonterminal snapshot.
func (k *Kernel) GetRun(ctx context.Context, ref domain.RunRef) (domain.RunSnapshot, error) {
	if ref.SessionID == "" || ref.RunID == "" {
		return domain.RunSnapshot{}, &domain.RunError{Code: domain.ErrorInvalidInput, Message: "axiom: GetRun requires a Run Ref"}
	}
	snap, err := k.store.LoadRun(ctx, ref)
	if err != nil {
		return domain.RunSnapshot{}, mapStoreError(err)
	}
	return snap, nil
}

// mapStoreError maps a Store error at a host-facing boundary
// (admission or lookup). Context errors pass through as-is, so a
// cancelled admission or lookup is never mislabeled as a storage
// failure. A typed Store RunError with a defined code is returned as
// a clone, preserving the category without sharing the Store's error
// value. Anything else — an untyped error or an undefined code — is a
// fixed storage error with no adapter-supplied text. Errors that go
// into a Run (terminal failures, tool results, events) never use this
// helper: the engine constructs fixed safe errors for those itself.
func mapStoreError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var runErr *domain.RunError
	if errors.As(err, &runErr) && runErr.Code.Valid() {
		return runErr.Clone()
	}
	return &domain.RunError{Code: domain.ErrorStorage, Message: "axiom: store operation failed"}
}

// storageError is the fixed safe error for a failed store operation
// inside a Run. The Store's own error text is never surfaced here:
// it may carry adapter internals, and the terminal failure must stay
// a safe, bounded value.
func storageError(ref domain.RunRef) *domain.RunError {
	return &domain.RunError{Code: domain.ErrorStorage, Message: "run failed: storage error", Ref: ref}
}

// protocolError is the fixed safe error for a malformed normalized
// model response. The message names the defect; it never carries
// adapter-supplied content.
func protocolError(ref domain.RunRef, message string) *domain.RunError {
	return &domain.RunError{Code: domain.ErrorProtocol, Message: message, Ref: ref}
}

// modelError is the fixed safe error for a model or provider failure.
func modelError(ref domain.RunRef, message string) *domain.RunError {
	return &domain.RunError{Code: domain.ErrorModel, Message: message, Ref: ref}
}

// contextOutcome maps an ended Run context to the terminal outcome:
// an explicit or parent cancellation is Cancelled; a parent deadline
// or Run timeout is Failed with limit_exceeded.
func contextOutcome(ref domain.RunRef, err error) (domain.RunStatus, *domain.RunError) {
	if errors.Is(err, context.DeadlineExceeded) {
		return domain.RunStatusFailed, &domain.RunError{Code: domain.ErrorLimitExceeded, Message: "run deadline exceeded", Ref: ref}
	}
	return domain.RunStatusCancelled, &domain.RunError{Code: domain.ErrorCancelled, Message: "run cancelled", Ref: ref}
}
