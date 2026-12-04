package kernel_test

import (
	"context"
	"errors"
	"sync"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/store"
)

// cancelOnBeginRunStore decorates a store.Store: after a successful
// BeginRun it cancels cancel. The Run goroutine therefore observes
// the cancellation before it can enter Running: this is the
// deterministic admission boundary for cancellation-before-start
// tests, replacing a racy immediate Cancel after Start.
type cancelOnBeginRunStore struct {
	store.Store
	cancel context.CancelFunc
}

// BeginRun implements store.Store.
func (s *cancelOnBeginRunStore) BeginRun(ctx context.Context, initial domain.RunSnapshot) (domain.SessionSnapshot, domain.RunSnapshot, error) {
	session, admitted, err := s.Store.BeginRun(ctx, initial)
	if err == nil {
		s.cancel()
	}
	return session, admitted, err
}

// failingStore decorates a store.Store and fails selected operations
// with a plain error, so tests can exercise the engine's storage
// failure paths. A plain error (not a *domain.RunError) also proves
// the engine maps untyped Store errors to a fixed storage error.
type failingStore struct {
	store.Store

	mu              sync.Mutex
	failCommitRun   func(n int, change store.Commit) bool
	failAbortRun    bool
	commitRuns      int
	terminalCommits int
	abortRuns       int
	gateTerminal    *scriptGate
	gateAbort       *scriptGate
}

// newFailingStore wraps base with failure controls off.
func newFailingStore(base store.Store) *failingStore {
	return &failingStore{Store: base}
}

// CommitRun implements store.Store, failing when failCommitRun says so.
func (s *failingStore) CommitRun(ctx context.Context, change store.Commit) (domain.RunSnapshot, error) {
	s.mu.Lock()
	s.commitRuns++
	n := s.commitRuns
	fail := s.failCommitRun != nil && s.failCommitRun(n, change)
	var gate *scriptGate
	if change.Next.Status.IsTerminal() {
		s.terminalCommits++
		// One-shot: only the first terminal commit waits at the
		// gate, so a retried terminal commit cannot hang the test.
		gate = s.gateTerminal
		s.gateTerminal = nil
	}
	s.mu.Unlock()
	if gate != nil {
		gate.arrive()
		select {
		case <-gate.release:
		case <-ctx.Done():
			return domain.RunSnapshot{}, ctx.Err()
		}
	}
	if fail {
		return domain.RunSnapshot{}, errors.New("store: fake commit failure")
	}
	return s.Store.CommitRun(ctx, change)
}

// AbortRun implements store.Store, failing when failAbortRun is set.
func (s *failingStore) AbortRun(ctx context.Context, ref domain.RunRef) error {
	s.mu.Lock()
	s.abortRuns++
	fail := s.failAbortRun
	// One-shot: only the first AbortRun waits at the gate, so a
	// retried cleanup cannot hang the test.
	gate := s.gateAbort
	s.gateAbort = nil
	s.mu.Unlock()
	if gate != nil {
		gate.arrive()
		select {
		case <-gate.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if fail {
		return errors.New("store: fake abort failure")
	}
	return s.Store.AbortRun(ctx, ref)
}

// CommitRuns returns the number of CommitRun calls received.
func (s *failingStore) CommitRuns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commitRuns
}

// AbortRuns returns the number of AbortRun calls received.
func (s *failingStore) AbortRuns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.abortRuns
}

// failNthCommitRun fails exactly the nth CommitRun call.
func (s *failingStore) failNthCommitRun(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failCommitRun = func(call int, change store.Commit) bool { return call == n }
}

// TerminalCommits returns the number of CommitRun calls whose next
// snapshot is terminal.
func (s *failingStore) TerminalCommits() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.terminalCommits
}

// failTerminalCommits fails every CommitRun whose next snapshot is
// terminal.
func (s *failingStore) failTerminalCommits() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failCommitRun = func(call int, change store.Commit) bool { return change.Next.Status.IsTerminal() }
}

// failFirstTerminalCommit fails only the first CommitRun whose next
// snapshot is terminal. Later terminal commits succeed: this is how
// tests prove a failed final commit does not trigger a second
// terminal write.
func (s *failingStore) failFirstTerminalCommit() {
	s.mu.Lock()
	defer s.mu.Unlock()
	failed := false
	s.failCommitRun = func(call int, change store.Commit) bool {
		if !change.Next.Status.IsTerminal() || failed {
			return false
		}
		failed = true
		return true
	}
}

// failFirstToolResultCommit fails only the first CommitRun whose next
// transcript contains a tool message: the outcome commit of the
// first tool result. Later commits succeed.
func (s *failingStore) failFirstToolResultCommit() {
	s.mu.Lock()
	defer s.mu.Unlock()
	failed := false
	s.failCommitRun = func(call int, change store.Commit) bool {
		if failed {
			return false
		}
		for _, msg := range change.Next.Transcript {
			if msg.Role == domain.MessageRoleTool {
				failed = true
				return true
			}
		}
		return false
	}
}

// setTerminalGate parks the first terminal CommitRun at gate until
// the test releases it or its context ends. It must be called
// before the Run starts.
func (s *failingStore) setTerminalGate(gate *scriptGate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gateTerminal = gate
}

// setAbortGate parks the first AbortRun at gate until the test
// releases it or its context ends. It must be called before the Run
// starts.
func (s *failingStore) setAbortGate(gate *scriptGate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gateAbort = gate
}
