package axiom

import (
	"context"
	"errors"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/internal/execution"
	"github.com/rynvaro/axiom/internal/nilcheck"
	"github.com/rynvaro/axiom/model"
	"github.com/rynvaro/axiom/store"
	"github.com/rynvaro/axiom/tool"
)

// Kernel is the public execution kernel: it admits Runs, owns the
// Start/GetRun API, and composes the injected Model, Registry and
// Store ports. A Kernel holds the private execution engine and the
// Store for host-facing lookups, and no Run state, so Start may be
// called concurrently for distinct Sessions; the Store serializes
// admission per Session.
type Kernel struct {
	engine *execution.Engine
	store  store.Store
}

// NewKernel returns a Kernel using the injected ports. It rejects nil
// dependencies, including typed-nil values (a nil pointer stored in
// an interface), because a typed-nil adapter would fail only at the
// first call, after a Run was admitted. There are no functional
// options in v0.0.1.
func NewKernel(m model.Model, registry tool.Registry, s store.Store) (*Kernel, error) {
	if nilcheck.IsNil(m) {
		return nil, errors.New("axiom: NewKernel requires a non-nil Model")
	}
	if nilcheck.IsNil(registry) {
		return nil, errors.New("axiom: NewKernel requires a non-nil Registry")
	}
	if nilcheck.IsNil(s) {
		return nil, errors.New("axiom: NewKernel requires a non-nil Store")
	}
	return &Kernel{engine: execution.New(m, registry, s), store: s}, nil
}

// Start admits and starts one Run through the private execution
// engine and returns its handle.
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
// Start returns after admission without waiting for the Running
// commit or Run completion, so Cancel can still land on a Created
// Run. The launched goroutine may already have progressed before
// Start returns, so the Run is not guaranteed to still be Created
// when the handle is received.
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
// Store errors from admission are mapped at this host-facing
// boundary; every other error is a typed RunError or a context
// error, unchanged from the engine.
func (k *Kernel) Start(ctx context.Context, req domain.RunRequest) (RunHandle, error) {
	handle, err := k.engine.Start(ctx, req)
	if err != nil {
		return nil, mapStoreError(err)
	}
	return handle, nil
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
//
// The mapping lives at the root because the root is the host-facing
// boundary: the engine returns admission Store errors unmapped, and
// this one policy maps them for Start and for GetRun, with no
// duplicate policy in the engine.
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
