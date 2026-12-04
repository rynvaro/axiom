// Public capability tests for optional session deletion (Proposal
// 0005): discovery by assertion, deletion through the Kernel's Store,
// busy deletion during a Run, a live terminal handle and Wait after
// persisted state is removed, and a stuck reservation after failed
// cleanup. All deterministic, offline, fake model only.

package kernel_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/model"
	"github.com/rynvaro/axiom/store"
	"github.com/rynvaro/axiom/store/memory"
)

// mustSessionDeleter asserts the optional deletion capability on a
// Store, or fails the test.
func mustSessionDeleter(t *testing.T, s store.Store) store.SessionDeleter {
	t.Helper()
	deleter, ok := s.(store.SessionDeleter)
	if !ok {
		t.Fatal("store should implement store.SessionDeleter")
	}
	return deleter
}

// kernelRunErrorCode extracts the domain error code from an error,
// or fails the test when the error is not a *domain.RunError.
func kernelRunErrorCode(t *testing.T, err error) domain.ErrorCode {
	t.Helper()
	var runErr *domain.RunError
	if !errors.As(err, &runErr) {
		t.Fatalf("error %v is not a *domain.RunError", err)
	}
	return runErr.Code
}

// deleteAfterTerminalCommitStore deletes the Session from the inner
// store immediately after a terminal commit returns, so the test
// observes deletion in the interval between terminal commit and live
// handle resolution. It records any deletion error instead of
// failing the commit: the engine must see the successful commit.
type deleteAfterTerminalCommitStore struct {
	store.Store
	deleter store.SessionDeleter

	mu        sync.Mutex
	deleted   chan struct{}
	deleteErr error
	once      sync.Once
}

func (s *deleteAfterTerminalCommitStore) CommitRun(ctx context.Context, change store.Commit) (domain.RunSnapshot, error) {
	committed, err := s.Store.CommitRun(ctx, change)
	if err == nil && committed.Status.IsTerminal() {
		s.once.Do(func() {
			s.mu.Lock()
			s.deleteErr = s.deleter.DeleteSession(ctx, committed.Ref.SessionID)
			close(s.deleted)
			s.mu.Unlock()
		})
	}
	return committed, err
}

func (s *deleteAfterTerminalCommitStore) DeleteErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deleteErr
}

func TestKernelDeleteSessionAfterCompletion(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	kernel := mustKernel(t,
		newScriptedModel(
			scriptStopResponse("done", nil),
			scriptStopResponse("done", nil),
			scriptStopResponse("done", nil),
		),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted || result.Final == nil || result.Final.Text != "done" {
		t.Fatalf("Wait result = %+v, want completed with final text done", result)
	}
	deleter := mustSessionDeleter(t, mem)
	if err := deleter.DeleteSession(ctx, "s1"); err != nil {
		t.Fatalf("DeleteSession after completion = %v, want nil", err)
	}
	if _, err := kernel.GetRun(ctx, handle.Ref()); kernelRunErrorCode(t, err) != domain.ErrorNotFound {
		t.Errorf("GetRun after deletion = %v, want not_found", err)
	}
	// An unrelated Session is unaffected, and the deleted ID can be
	// reused for a new conversation.
	other := mustStart(t, kernel, domain.RunRequest{SessionID: "s2", Agent: testAgent(), Input: "hi"})
	if result := waitResult(t, other); result.Status != domain.RunStatusCompleted {
		t.Errorf("Run in another Session status = %v, want completed", result.Status)
	}
	retry := mustStart(t, kernel, testRequest(testAgent(), "again"))
	if result := waitResult(t, retry); result.Status != domain.RunStatusCompleted {
		t.Errorf("Run in the reused Session status = %v, want completed", result.Status)
	}
}

func TestKernelDeleteSessionBusyDuringRun(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	gate := newScriptGate()
	kernel := mustKernel(t,
		newScriptedModel([]scriptStep{scriptGateStep(gate), scriptTextDelta("done"), scriptCompleted(model.FinishReasonStop, nil)}),
		newScriptedRegistry(), mem)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	select {
	case <-gate.Entered():
	case <-time.After(testTimeout):
		t.Fatal("model never reached the gate")
	}
	deleter := mustSessionDeleter(t, mem)
	if err := deleter.DeleteSession(ctx, "s1"); kernelRunErrorCode(t, err) != domain.ErrorSessionBusy {
		t.Errorf("DeleteSession during a Run = %v, want session_busy", err)
	}
	gate.Release()
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted || result.Final == nil || result.Final.Text != "done" {
		t.Fatalf("Wait result = %+v, want completed with final text done", result)
	}
	if err := deleter.DeleteSession(ctx, "s1"); err != nil {
		t.Errorf("DeleteSession after completion = %v, want nil", err)
	}
}

func TestKernelWaitValidAfterDeletionBetweenCommitAndResolution(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	deleter := mustSessionDeleter(t, mem)
	decorated := &deleteAfterTerminalCommitStore{Store: mem, deleter: deleter, deleted: make(chan struct{})}
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), decorated)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	events, err := drainEvents(t, handle)
	if err != nil {
		t.Fatalf("drainEvents = %v", err)
	}
	if got := eventTypes(events); got[len(got)-1] != event.EventRunCompleted {
		t.Errorf("last event = %v, want run.completed", got[len(got)-1])
	}
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusCompleted || result.Final == nil || result.Final.Text != "done" {
		t.Fatalf("Wait result = %+v, want completed with final text done", result)
	}
	select {
	case <-decorated.deleted:
	case <-time.After(testTimeout):
		t.Fatal("the terminal commit did not delete the Session")
	}
	if err := decorated.DeleteErr(); err != nil {
		t.Fatalf("DeleteSession inside the terminal commit failed: %v", err)
	}
	// The persisted records are gone, but the live handle already
	// resolved from its independent snapshot.
	if _, err := kernel.GetRun(ctx, handle.Ref()); kernelRunErrorCode(t, err) != domain.ErrorNotFound {
		t.Errorf("GetRun after deletion = %v, want not_found", err)
	}
	if _, err := mem.LoadSession(ctx, "s1"); kernelRunErrorCode(t, err) != domain.ErrorNotFound {
		t.Errorf("LoadSession after deletion = %v, want not_found", err)
	}
}

func TestKernelDeleteSessionBusyAfterFailedCleanup(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	failing := newFailingStore(mem)
	failing.failTerminalCommits()
	failing.failAbortRun = true
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), failing)

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	result := waitResult(t, handle)
	if result.Status != domain.RunStatusFailed {
		t.Fatalf("Run status = %v, want failed", result.Status)
	}
	if result.Failure == nil || result.Failure.Code != domain.ErrorStorage {
		t.Fatalf("Run failure = %+v, want storage_error", result.Failure)
	}
	// The failed cleanup left the reservation held: deletion is
	// busy, not a recovery path.
	deleter := mustSessionDeleter(t, mem)
	if err := deleter.DeleteSession(ctx, "s1"); kernelRunErrorCode(t, err) != domain.ErrorSessionBusy {
		t.Errorf("DeleteSession after failed cleanup = %v, want session_busy", err)
	}
	if failing.AbortRuns() != 1 {
		t.Errorf("AbortRun calls = %d, want 1", failing.AbortRuns())
	}
}
