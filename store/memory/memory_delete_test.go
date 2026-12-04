// Tests for optional session deletion (Proposal 0005) and the shared
// current-entry lock protocol: DeleteSession semantics, stale
// selected-entry races, cancellation boundaries, and the host
// lifecycle identity boundary. Deterministic: races are gated on
// lock waiters or test hooks, never on sleeps.

package memory

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/store"
)

// commitTerminal commits admitted as a terminal Run with the given
// status and failure, preserving the admitted transcript.
func commitTerminal(t *testing.T, st store.Store, admitted domain.RunSnapshot, status domain.RunStatus, failure *domain.RunError) domain.RunSnapshot {
	t.Helper()
	next := admitted
	next.Status = status
	next.Failure = failure
	committed, err := st.CommitRun(context.Background(), store.Commit{ExpectedRunRevision: admitted.Revision, Next: next})
	if err != nil {
		t.Fatalf("CommitRun to %v should not fail: %v", status, err)
	}
	return committed
}

// waitEntryWaiters waits until at least n callers have entered the
// entry's lock wait path, so a test can act while an operation is
// provably waiting. No sleep: the test proceeds only after observing
// the waiter.
func waitEntryWaiters(t *testing.T, entry *sessionEntry, n int32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for entry.lock.waiters() < n {
		if time.Now().After(deadline) {
			t.Fatalf("entry waiters = %d, want at least %d", entry.lock.waiters(), n)
		}
		runtime.Gosched()
	}
}

// publishReplacement builds a replacement entry for sessionID with
// one admitted Run, but does not publish it: the caller publishes it
// under the index lock. The replacement is a complete, valid entry,
// so a test can prove a stale operation left it untouched.
func publishReplacement(t *testing.T, st *Store, sessionID, runID string) *sessionEntry {
	t.Helper()
	repl := newSessionEntry(sessionID)
	ctx := context.Background()
	if err := repl.lock.lock(ctx); err != nil {
		t.Fatalf("locking the replacement entry should not fail: %v", err)
	}
	initial := newRun(sessionID, runID, domain.RunStatusCreated, []domain.Message{userMsg("m1", runID)})
	initial = initial.Clone()
	if _, _, err := st.admit(repl, initial); err != nil {
		repl.lock.unlock()
		t.Fatalf("admitting the replacement Run should not fail: %v", err)
	}
	repl.lock.unlock()
	return repl
}

func TestSessionDeleterCapability(t *testing.T) {
	var _ store.SessionDeleter = (*Store)(nil)
	s := New()
	deleter, ok := s.(store.SessionDeleter)
	if !ok {
		t.Fatal("memory.New() should implement store.SessionDeleter")
	}
	if err := deleter.DeleteSession(context.Background(), "absent"); err != nil {
		t.Errorf("DeleteSession on an absent Session = %v, want nil", err)
	}
	// A Store that only embeds store.Store does not gain the
	// capability: discovery is by assertion, and custom Stores are
	// not forced to implement it.
	type plainStore struct{ store.Store }
	if _, ok := any(plainStore{Store: s}).(store.SessionDeleter); ok {
		t.Error("a Store without DeleteSession must not satisfy SessionDeleter")
	}
}

func TestDeleteSessionIdleRemovesAggregate(t *testing.T) {
	ctx := context.Background()
	st := New().(*Store)
	run1 := mustBeginRun(t, st, "sess-a", "run-1")
	commitTerminal(t, st, run1, domain.RunStatusCompleted, nil)
	run2 := mustBeginRunPolicy(t, st, "sess-a", "run-2", domain.FailureHistoryRetain)
	commitTerminal(t, st, run2, domain.RunStatusFailed, &domain.RunError{Code: domain.ErrorModel, Message: "model boom"})
	mustBeginRun(t, st, "sess-b", "run-1")

	sess, err := st.LoadSession(ctx, "sess-a")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if len(sess.History) != 2 {
		t.Errorf("history = %d messages, want 2 (completed Run plus retained failed prefix)", len(sess.History))
	}
	if len(sess.FailureNotices) != 1 {
		t.Errorf("notices = %d, want 1", len(sess.FailureNotices))
	} else if sess.FailureNotices[0].AfterMessageID != "m1" {
		t.Errorf("notice anchor = %q, want m1", sess.FailureNotices[0].AfterMessageID)
	}

	if err := st.DeleteSession(ctx, "sess-a"); err != nil {
		t.Fatalf("DeleteSession on an idle Session should not fail: %v", err)
	}
	if _, err := st.LoadSession(ctx, "sess-a"); runCode(t, err) != domain.ErrorNotFound {
		t.Errorf("LoadSession after deletion = %v, want not_found", err)
	}
	for _, runID := range []string{"run-1", "run-2"} {
		if _, err := st.LoadRun(ctx, domain.RunRef{SessionID: "sess-a", RunID: runID}); runCode(t, err) != domain.ErrorNotFound {
			t.Errorf("LoadRun(%s) after deletion = %v, want not_found", runID, err)
		}
	}
	// An unrelated Session is unaffected.
	if _, err := st.LoadSession(ctx, "sess-b"); err != nil {
		t.Errorf("unrelated Session changed by deletion: %v", err)
	}
	// Implicit recreation on the same ID works, with no old state.
	mustBeginRun(t, st, "sess-a", "run-9")
	sess, err = st.LoadSession(ctx, "sess-a")
	if err != nil {
		t.Fatalf("LoadSession after recreation should not fail: %v", err)
	}
	if len(sess.History) != 0 || len(sess.FailureNotices) != 0 {
		t.Errorf("recreated Session carries old history (%d) or notices (%d)", len(sess.History), len(sess.FailureNotices))
	}
}

func TestDeleteSessionMissingRepeatedAndEmpty(t *testing.T) {
	ctx := context.Background()
	st := New().(*Store)
	if err := st.DeleteSession(ctx, "nope"); err != nil {
		t.Errorf("DeleteSession on an absent Session = %v, want nil", err)
	}
	if err := st.DeleteSession(ctx, "nope"); err != nil {
		t.Errorf("repeated DeleteSession on an absent Session = %v, want nil", err)
	}
	if err := st.DeleteSession(ctx, ""); runCode(t, err) != domain.ErrorInvalidInput {
		t.Errorf("DeleteSession on an empty ID = %v, want invalid_input", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := st.DeleteSession(cctx, "nope"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled DeleteSession = %v, want context.Canceled", err)
	}
}

func TestDeleteSessionBusy(t *testing.T) {
	ctx := context.Background()
	st := New().(*Store)
	run := mustBeginRun(t, st, "sess-a", "run-1")
	if err := st.DeleteSession(ctx, "sess-a"); runCode(t, err) != domain.ErrorSessionBusy {
		t.Errorf("DeleteSession on a reserved Session = %v, want session_busy", err)
	}
	// Busy deletion mutates nothing: the reservation and the Run are
	// exactly as admitted.
	if _, err := st.LoadRun(ctx, run.Ref); err != nil {
		t.Errorf("busy deletion changed stored state: %v", err)
	}
	if _, _, err := st.BeginRun(ctx, newRun("sess-a", "run-2", domain.RunStatusCreated, []domain.Message{userMsg("m1", "run-2")})); runCode(t, err) != domain.ErrorSessionBusy {
		t.Errorf("BeginRun after busy deletion = %v, want session_busy (reservation intact)", err)
	}
	// A successful AbortRun releases the reservation; deletion then
	// succeeds.
	if err := st.AbortRun(ctx, run.Ref); err != nil {
		t.Fatalf("AbortRun should not fail: %v", err)
	}
	if err := st.DeleteSession(ctx, "sess-a"); err != nil {
		t.Errorf("DeleteSession after AbortRun = %v, want nil", err)
	}
	if _, err := st.LoadSession(ctx, "sess-a"); runCode(t, err) != domain.ErrorNotFound {
		t.Errorf("LoadSession after deletion = %v, want not_found", err)
	}
}

func TestDeleteSessionBusyAfterFailedCleanup(t *testing.T) {
	ctx := context.Background()
	st := New().(*Store)
	run := mustBeginRun(t, st, "sess-a", "run-1")
	// A failed cleanup leaves the reservation held: AbortRun with a
	// cancelled context reports the context error and mutates nothing.
	// This is the stuck-reservation state a failed exceptional
	// cleanup produces.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := st.AbortRun(cctx, run.Ref); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled AbortRun = %v, want context.Canceled", err)
	}
	if err := st.DeleteSession(ctx, "sess-a"); runCode(t, err) != domain.ErrorSessionBusy {
		t.Errorf("DeleteSession on a stuck reservation = %v, want session_busy", err)
	}
	if _, err := st.LoadRun(ctx, run.Ref); err != nil {
		t.Errorf("failed cleanup changed stored state: %v", err)
	}
	// Deletion is not a recovery mechanism: only a live release
	// unblocks it.
	if err := st.AbortRun(ctx, run.Ref); err != nil {
		t.Fatalf("AbortRun should not fail: %v", err)
	}
	if err := st.DeleteSession(ctx, "sess-a"); err != nil {
		t.Errorf("DeleteSession after release = %v, want nil", err)
	}
}

func TestDeleteSessionAfterTerminalCommit(t *testing.T) {
	ctx := context.Background()
	st := New().(*Store)
	run := mustBeginRun(t, st, "sess-a", "run-1")
	committed := commitTerminal(t, st, run, domain.RunStatusCompleted, nil)
	if committed.Status != domain.RunStatusCompleted {
		t.Fatalf("committed status = %v, want completed", committed.Status)
	}
	// A terminal commit releases the reservation, so deletion may
	// proceed immediately afterwards.
	if err := st.DeleteSession(ctx, "sess-a"); err != nil {
		t.Errorf("DeleteSession after terminal commit = %v, want nil", err)
	}
	if _, err := st.LoadSession(ctx, "sess-a"); runCode(t, err) != domain.ErrorNotFound {
		t.Errorf("LoadSession after deletion = %v, want not_found", err)
	}
}

func TestDeleteSessionCancellation(t *testing.T) {
	ctx := context.Background()
	st := New().(*Store)
	run := mustBeginRun(t, st, "sess-a", "run-1")
	if err := st.AbortRun(ctx, run.Ref); err != nil {
		t.Fatalf("AbortRun should not fail: %v", err)
	}

	// Cancellation before the operation starts: no mutation.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := st.DeleteSession(cctx, "sess-a"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled DeleteSession = %v, want context.Canceled", err)
	}
	if _, err := st.LoadSession(ctx, "sess-a"); err != nil {
		t.Errorf("cancelled DeleteSession mutated state: %v", err)
	}

	// Cancellation while waiting for the entry lock: no mutation.
	entry := st.getEntry("sess-a")
	if entry == nil {
		t.Fatal("sess-a entry should exist")
	}
	if err := entry.lock.lock(ctx); err != nil {
		t.Fatalf("holding the entry lock should not fail: %v", err)
	}
	wctx, wcancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- st.DeleteSession(wctx, "sess-a") }()
	waitEntryWaiters(t, entry, 1)
	wcancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("DeleteSession cancelled while waiting = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled DeleteSession did not return")
	}
	entry.lock.unlock()
	if _, err := st.LoadSession(ctx, "sess-a"); err != nil {
		t.Errorf("DeleteSession cancelled while waiting mutated state: %v", err)
	}

	// Cancellation exactly at the removal boundary, via the hook:
	// the hook fires after the index lock is acquired and before the
	// cancellation recheck, so the cancellation provably lands
	// before mutation, with no timing involved.
	entered := make(chan struct{})
	bctx, bcancel := context.WithCancel(ctx)
	deleteSessionPreRemoveHook = func() {
		close(entered)
		bcancel()
	}
	defer func() { deleteSessionPreRemoveHook = nil }()
	removed := make(chan error, 1)
	go func() { removed <- st.DeleteSession(bctx, "sess-a") }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("DeleteSession never reached the removal boundary")
	}
	select {
	case err := <-removed:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("DeleteSession cancelled at the removal boundary = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("DeleteSession cancelled at the removal boundary did not return")
	}
	if _, err := st.LoadSession(ctx, "sess-a"); err != nil {
		t.Errorf("DeleteSession cancelled at the removal boundary mutated state: %v", err)
	}
}

func TestDeleteSessionConcurrentDeletes(t *testing.T) {
	ctx := context.Background()
	st := New().(*Store)
	run := mustBeginRun(t, st, "sess-a", "run-1")
	if err := st.AbortRun(ctx, run.Ref); err != nil {
		t.Fatalf("AbortRun should not fail: %v", err)
	}
	const n = 8
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = st.DeleteSession(context.Background(), "sess-a")
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("concurrent delete %d = %v, want nil (idempotent)", i, err)
		}
	}
	if _, err := st.LoadSession(ctx, "sess-a"); runCode(t, err) != domain.ErrorNotFound {
		t.Errorf("LoadSession after concurrent deletes = %v, want not_found", err)
	}
}

// staleOp describes one existing-entry operation racing a deletion
// that removes its selected entry while it waits for the entry lock.
type staleOp struct {
	name string
	// prepare admits the fixture and returns the operation to run.
	prepare func(t *testing.T, st *Store) func(context.Context) error
	// wantNil is set for operations whose stale outcome is
	// idempotent success (DeleteSession); the rest want not_found.
	wantNil bool
	// verifyOld checks the detached old entry is untouched.
	verifyOld func(t *testing.T, old *sessionEntry)
	// verifyReplacement checks the replacement entry is untouched.
	verifyReplacement func(t *testing.T, repl *sessionEntry)
}

func TestStaleSelectedEntryOperations(t *testing.T) {
	ops := []staleOp{
		{
			name: "BeginRun",
			prepare: func(t *testing.T, st *Store) func(context.Context) error {
				run := mustBeginRun(t, st, "sess-a", "run-1")
				if err := st.AbortRun(context.Background(), run.Ref); err != nil {
					t.Fatalf("AbortRun should not fail: %v", err)
				}
				return func(ctx context.Context) error {
					_, _, err := st.BeginRun(ctx, newRun("sess-a", "run-2", domain.RunStatusCreated, []domain.Message{userMsg("m1", "run-2")}))
					return err
				}
			},
			verifyOld: func(t *testing.T, old *sessionEntry) {
				if _, exists := old.runs["run-2"]; exists {
					t.Error("stale BeginRun admitted run-2 into the detached entry")
				}
				if _, exists := old.runs["run-1"]; !exists {
					t.Error("stale BeginRun lost run-1 from the detached entry")
				}
			},
			verifyReplacement: func(t *testing.T, repl *sessionEntry) {
				if _, exists := repl.runs["run-2"]; exists {
					t.Error("stale BeginRun retargeted run-2 into the replacement entry")
				}
				if _, exists := repl.runs["run-9"]; !exists {
					t.Error("stale BeginRun lost the replacement Run")
				}
			},
		},
		{
			name: "CommitRun",
			prepare: func(t *testing.T, st *Store) func(context.Context) error {
				run := mustBeginRun(t, st, "sess-a", "run-1")
				return func(ctx context.Context) error {
					next := run
					next.Status = domain.RunStatusRunning
					_, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: run.Revision, Next: next})
					return err
				}
			},
			verifyOld: func(t *testing.T, old *sessionEntry) {
				stored := old.runs["run-1"]
				if stored.snapshot.Revision != 1 || stored.snapshot.Status != domain.RunStatusCreated {
					t.Errorf("stale CommitRun applied to the detached entry: revision %d status %v", stored.snapshot.Revision, stored.snapshot.Status)
				}
			},
			verifyReplacement: func(t *testing.T, repl *sessionEntry) {
				stored := repl.runs["run-9"]
				if stored.snapshot.Revision != 1 || stored.snapshot.Status != domain.RunStatusCreated {
					t.Errorf("stale CommitRun modified the replacement entry: revision %d status %v", stored.snapshot.Revision, stored.snapshot.Status)
				}
			},
		},
		{
			name: "LoadRun",
			prepare: func(t *testing.T, st *Store) func(context.Context) error {
				run := mustBeginRun(t, st, "sess-a", "run-1")
				return func(ctx context.Context) error {
					_, err := st.LoadRun(ctx, run.Ref)
					return err
				}
			},
			verifyOld: func(t *testing.T, old *sessionEntry) {
				if _, exists := old.runs["run-1"]; !exists {
					t.Error("stale LoadRun lost run-1 from the detached entry")
				}
			},
			verifyReplacement: func(t *testing.T, repl *sessionEntry) {
				if _, exists := repl.runs["run-9"]; !exists {
					t.Error("stale LoadRun lost the replacement Run")
				}
			},
		},
		{
			name: "LoadSession",
			prepare: func(t *testing.T, st *Store) func(context.Context) error {
				mustBeginRun(t, st, "sess-a", "run-1")
				return func(ctx context.Context) error {
					_, err := st.LoadSession(ctx, "sess-a")
					return err
				}
			},
			verifyOld: func(t *testing.T, old *sessionEntry) {
				if old.session.ActiveRunID != "run-1" {
					t.Errorf("stale LoadSession saw a changed detached entry: ActiveRunID %q", old.session.ActiveRunID)
				}
			},
			verifyReplacement: func(t *testing.T, repl *sessionEntry) {
				if repl.session.ActiveRunID != "run-9" {
					t.Errorf("stale LoadSession saw a changed replacement entry: ActiveRunID %q", repl.session.ActiveRunID)
				}
			},
		},
		{
			name: "AbortRun",
			prepare: func(t *testing.T, st *Store) func(context.Context) error {
				run := mustBeginRun(t, st, "sess-a", "run-1")
				return func(ctx context.Context) error {
					return st.AbortRun(ctx, run.Ref)
				}
			},
			verifyOld: func(t *testing.T, old *sessionEntry) {
				if old.session.ActiveRunID != "run-1" {
					t.Errorf("stale AbortRun released the detached reservation: ActiveRunID %q", old.session.ActiveRunID)
				}
			},
			verifyReplacement: func(t *testing.T, repl *sessionEntry) {
				if repl.session.ActiveRunID != "run-9" {
					t.Errorf("stale AbortRun released the replacement reservation: ActiveRunID %q", repl.session.ActiveRunID)
				}
			},
		},
		{
			name: "DeleteSession",
			prepare: func(t *testing.T, st *Store) func(context.Context) error {
				run := mustBeginRun(t, st, "sess-a", "run-1")
				if err := st.AbortRun(context.Background(), run.Ref); err != nil {
					t.Fatalf("AbortRun should not fail: %v", err)
				}
				return func(ctx context.Context) error {
					return st.DeleteSession(ctx, "sess-a")
				}
			},
			wantNil: true,
			verifyOld: func(t *testing.T, old *sessionEntry) {
				if _, exists := old.runs["run-1"]; !exists {
					t.Error("stale DeleteSession lost run-1 from the detached entry")
				}
			},
			verifyReplacement: func(t *testing.T, repl *sessionEntry) {
				if _, exists := repl.runs["run-9"]; !exists {
					t.Error("stale DeleteSession deleted the replacement Run")
				}
				if repl.session.ActiveRunID != "run-9" {
					t.Errorf("stale DeleteSession changed the replacement reservation: ActiveRunID %q", repl.session.ActiveRunID)
				}
			},
		},
	}
	for _, tc := range ops {
		for _, withReplacement := range []bool{false, true} {
			variant := "no-replacement"
			if withReplacement {
				variant = "with-replacement"
			}
			t.Run(tc.name+"/"+variant, func(t *testing.T) {
				ctx := context.Background()
				st := New().(*Store)
				op := tc.prepare(t, st)
				old := st.getEntry("sess-a")
				if old == nil {
					t.Fatal("fixture entry should exist")
				}
				var repl *sessionEntry
				if withReplacement {
					repl = publishReplacement(t, st, "sess-a", "run-9")
				}
				// Hold the old entry's lock, then start the
				// operation: it provably waits on that lock (the
				// waiter count gates the next step, so no sleep).
				if err := old.lock.lock(ctx); err != nil {
					t.Fatalf("holding the old entry lock should not fail: %v", err)
				}
				done := make(chan error, 1)
				go func() { done <- op(ctx) }()
				waitEntryWaiters(t, old, 1)
				// Remove the selected entry while the operation
				// waits, optionally publishing a replacement under
				// the same index hold. Holding the entry lock
				// while taking the index lock follows the lock
				// order; the operation cannot acquire the old
				// lock until it is released below.
				st.mu.Lock()
				delete(st.sessions, "sess-a")
				if repl != nil {
					st.sessions["sess-a"] = repl
				}
				st.mu.Unlock()
				old.lock.unlock()
				select {
				case err := <-done:
					if tc.wantNil {
						if err != nil {
							t.Errorf("stale %s error = %v, want nil", tc.name, err)
						}
					} else if runCode(t, err) != domain.ErrorNotFound {
						t.Errorf("stale %s error = %v, want not_found", tc.name, err)
					}
				case <-time.After(5 * time.Second):
					t.Fatalf("stale %s did not return", tc.name)
				}
				tc.verifyOld(t, old)
				if repl != nil {
					tc.verifyReplacement(t, repl)
					// The public view must show the replacement,
					// intact and addressable, not the old entry.
					sess, err := st.LoadSession(ctx, "sess-a")
					if err != nil {
						t.Errorf("LoadSession after stale %s should see the replacement: %v", tc.name, err)
					} else if sess.ActiveRunID != "run-9" {
						t.Errorf("replacement ActiveRunID = %q, want run-9", sess.ActiveRunID)
					}
					if _, err := st.LoadRun(ctx, domain.RunRef{SessionID: "sess-a", RunID: "run-1"}); runCode(t, err) != domain.ErrorNotFound {
						t.Errorf("LoadRun of the old Run after stale %s = %v, want not_found", tc.name, err)
					}
				} else {
					if _, err := st.LoadSession(ctx, "sess-a"); runCode(t, err) != domain.ErrorNotFound {
						t.Errorf("LoadSession after stale %s = %v, want not_found", tc.name, err)
					}
				}
			})
		}
	}
}

func TestNoIndexLockWhileWaitingForSessionLock(t *testing.T) {
	ctx := context.Background()
	st := New().(*Store)
	mustBeginRun(t, st, "sess-a", "run-1")
	entry := st.getEntry("sess-a")
	if entry == nil {
		t.Fatal("sess-a entry should exist")
	}
	if err := entry.lock.lock(ctx); err != nil {
		t.Fatalf("holding the entry lock should not fail: %v", err)
	}
	// A BeginRun on sess-a blocks on the entry lock. While it waits,
	// work on sess-b must complete: no global index lock is held
	// across the session wait.
	done := make(chan error, 1)
	go func() {
		_, _, err := st.BeginRun(ctx, newRun("sess-a", "run-2", domain.RunStatusCreated, []domain.Message{userMsg("m1", "run-2")}))
		done <- err
	}()
	waitEntryWaiters(t, entry, 1)
	if _, _, err := st.BeginRun(ctx, newRun("sess-b", "run-1", domain.RunStatusCreated, []domain.Message{userMsg("m1", "run-1")})); err != nil {
		t.Errorf("BeginRun on another Session while one waits = %v, want nil", err)
	}
	entry.lock.unlock()
	select {
	case err := <-done:
		if runCode(t, err) != domain.ErrorSessionBusy {
			t.Errorf("waiting BeginRun = %v, want session_busy (run-1 still reserved)", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiting BeginRun did not return")
	}
}

func TestValidReadCaptureBeforeDeletion(t *testing.T) {
	ctx := context.Background()
	st := New().(*Store)
	run := mustBeginRun(t, st, "sess-a", "run-1")
	snap1, err := st.LoadRun(ctx, run.Ref)
	if err != nil {
		t.Fatalf("LoadRun should not fail: %v", err)
	}
	snap2, err := st.LoadRun(ctx, run.Ref)
	if err != nil {
		t.Fatalf("LoadRun should not fail: %v", err)
	}
	// The two captures are independently owned.
	snap1.Transcript[0].Text = "tampered"
	if snap2.Transcript[0].Text != "hi" {
		t.Error("LoadRun snapshots share mutable state")
	}
	// Release the reservation so the Session is idle, then delete.
	if err := st.AbortRun(ctx, run.Ref); err != nil {
		t.Fatalf("AbortRun should not fail: %v", err)
	}
	if err := st.DeleteSession(ctx, "sess-a"); err != nil {
		t.Fatalf("DeleteSession should not fail: %v", err)
	}
	// The snapshot captured before deletion stays valid and usable.
	if snap2.Revision != 1 || snap2.Status != domain.RunStatusCreated || snap2.Transcript[0].Text != "hi" {
		t.Errorf("captured snapshot changed after deletion: %+v", snap2)
	}
	if _, err := st.LoadRun(ctx, run.Ref); runCode(t, err) != domain.ErrorNotFound {
		t.Errorf("LoadRun after deletion = %v, want not_found", err)
	}
}

func TestDeleteSessionFreshCreationRace(t *testing.T) {
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		st := New().(*Store)
		beginDone := make(chan error, 1)
		deleteDone := make(chan error, 1)
		go func() {
			_, _, err := st.BeginRun(ctx, newRun("sess-1", "run-1", domain.RunStatusCreated, []domain.Message{userMsg("m1", "run-1")}))
			beginDone <- err
		}()
		go func() {
			deleteDone <- st.DeleteSession(ctx, "sess-1")
		}()
		select {
		case err := <-beginDone:
			if err != nil {
				t.Fatalf("iteration %d: BeginRun = %v, want nil", i, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("iteration %d: BeginRun did not return", i)
		}
		select {
		case err := <-deleteDone:
			// DeleteSession linearizes either before creation
			// (nil: absent) or after admission (session_busy:
			// reserved). Both are valid linearizations.
			if err != nil && runCode(t, err) != domain.ErrorSessionBusy {
				t.Fatalf("iteration %d: DeleteSession = %v, want nil or session_busy", i, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("iteration %d: DeleteSession did not return", i)
		}
		// Either way the Run was admitted and the Session exists
		// with run-1 reserved: deletion never prevents creation,
		// and a nil delete is not a promise the ID stays absent.
		sess, err := st.LoadSession(ctx, "sess-1")
		if err != nil {
			t.Fatalf("iteration %d: LoadSession = %v, want the admitted Session", i, err)
		}
		if sess.ActiveRunID != "run-1" {
			t.Errorf("iteration %d: ActiveRunID = %q, want run-1", i, sess.ActiveRunID)
		}
	}
}

func TestFreshIDLifecyleAndReuseAfterQuiescence(t *testing.T) {
	ctx := context.Background()
	st := New().(*Store)
	// A fresh, non-reused SessionID per conversation.
	runA := mustBeginRun(t, st, "sess-a", "run-1")
	commitTerminal(t, st, runA, domain.RunStatusCompleted, nil)
	mustBeginRun(t, st, "sess-b", "run-1")
	if err := st.DeleteSession(ctx, "sess-a"); err != nil {
		t.Fatalf("DeleteSession should not fail: %v", err)
	}
	if _, err := st.LoadSession(ctx, "sess-b"); err != nil {
		t.Errorf("deleting sess-a changed sess-b: %v", err)
	}
	// Deliberate reuse of the same ID after quiescence: no
	// outstanding operation addresses the old lifetime, so
	// recreation is safe and starts from empty history.
	mustBeginRun(t, st, "sess-a", "run-2")
	sess, err := st.LoadSession(ctx, "sess-a")
	if err != nil {
		t.Fatalf("LoadSession after recreation should not fail: %v", err)
	}
	if len(sess.History) != 0 || len(sess.FailureNotices) != 0 {
		t.Errorf("recreated Session carries old history (%d) or notices (%d)", len(sess.History), len(sess.FailureNotices))
	}
	if _, err := st.LoadRun(ctx, domain.RunRef{SessionID: "sess-a", RunID: "run-1"}); runCode(t, err) != domain.ErrorNotFound {
		t.Errorf("LoadRun of the old Run after recreation = %v, want not_found", err)
	}
	// The supported boundary, documented here and in the
	// specification: had the new lifetime reused RunID run-1 as
	// well, a lookup for it would return the new Run. The Store
	// cannot distinguish identical references first presented
	// after recreation; reuse is safe only with host-side
	// quiescence and fencing. No test here claims otherwise.
}
