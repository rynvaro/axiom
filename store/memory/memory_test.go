package memory

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/store"
)

func testConfig(policy domain.FailureHistoryPolicy) domain.RunConfig {
	return domain.RunConfig{
		AgentID:      "agent-1",
		Instructions: "test instructions",
		ModelRef:     "model-1",
		Tools: []domain.ToolDefinition{
			{Name: "calculator", Description: "adds", InputSchema: json.RawMessage(`{"type":"object"}`)},
		},
		Limits:               domain.RunLimits{MaxSteps: 10, Timeout: time.Minute, InvocationTimeout: time.Second},
		FailureHistoryPolicy: policy,
	}
}

func newRun(sessionID, runID string, status domain.RunStatus, transcript []domain.Message) domain.RunSnapshot {
	return domain.RunSnapshot{
		Ref:        domain.RunRef{SessionID: sessionID, RunID: runID},
		Config:     testConfig(domain.FailureHistoryIsolate),
		Status:     status,
		Transcript: transcript,
	}
}

func retainRun(sessionID, runID string, status domain.RunStatus, transcript []domain.Message) domain.RunSnapshot {
	r := newRun(sessionID, runID, status, transcript)
	r.Config.FailureHistoryPolicy = domain.FailureHistoryRetain
	return r
}

func userMsg(id, runID string) domain.Message {
	return domain.Message{ID: id, RunID: runID, Role: domain.MessageRoleUser, Text: "hi"}
}

func assistantTextMsg(id, runID, stepID string) domain.Message {
	return domain.Message{ID: id, RunID: runID, Role: domain.MessageRoleAssistant, ModelStepID: stepID, Text: "answer"}
}

func assistantCallsMsg(id, runID, stepID string, calls []domain.ToolCall) domain.Message {
	return domain.Message{ID: id, RunID: runID, Role: domain.MessageRoleAssistant, ModelStepID: stepID, ToolCalls: calls}
}

func toolMsg(id, runID, stepID, callID, text string) domain.Message {
	return domain.Message{ID: id, RunID: runID, Role: domain.MessageRoleTool, ModelStepID: stepID, ToolResult: &domain.ToolResult{ModelStepID: stepID, CallID: callID, Text: text}}
}

func messageIDs(msgs []domain.Message) []string {
	ids := make([]string, len(msgs))
	for i, m := range msgs {
		ids[i] = m.ID
	}
	return ids
}

func runCode(t *testing.T, err error) domain.ErrorCode {
	t.Helper()
	var runErr *domain.RunError
	if !errors.As(err, &runErr) {
		t.Fatalf("error %v is not a *domain.RunError", err)
	}
	return runErr.Code
}

func mustBeginRun(t *testing.T, st store.Store, sessionID, runID string) domain.RunSnapshot {
	t.Helper()
	return mustBeginRunPolicy(t, st, sessionID, runID, domain.FailureHistoryIsolate)
}

func mustBeginRunPolicy(t *testing.T, st store.Store, sessionID, runID string, policy domain.FailureHistoryPolicy) domain.RunSnapshot {
	t.Helper()
	ctx := context.Background()
	initial := newRun(sessionID, runID, domain.RunStatusCreated, []domain.Message{userMsg("m1", runID)})
	initial.Config.FailureHistoryPolicy = policy
	_, run, err := st.BeginRun(ctx, initial)
	if err != nil {
		t.Fatalf("BeginRun(%s, %s) should not fail: %v", sessionID, runID, err)
	}
	return run
}

func TestMemoryStoreBeginRunAndLoad(t *testing.T) {
	ctx := context.Background()
	st := New()
	_, run, err := st.BeginRun(ctx, newRun("sess-1", "run-1", domain.RunStatusCreated, []domain.Message{userMsg("m1", "run-1")}))
	if err != nil {
		t.Fatalf("BeginRun should not fail: %v", err)
	}
	if run.Revision != 1 {
		t.Errorf("run revision = %d, want 1", run.Revision)
	}
	if run.CreatedAt.IsZero() {
		t.Error("run CreatedAt should be set at reservation")
	}
	if run.Status != domain.RunStatusCreated {
		t.Errorf("run status = %s, want created", run.Status)
	}
	sess, err := st.LoadSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if sess.AgentID != "agent-1" || sess.ActiveRunID != "run-1" {
		t.Errorf("session = %+v, want agent-1/run-1", sess)
	}
	loaded, err := st.LoadRun(ctx, domain.RunRef{SessionID: "sess-1", RunID: "run-1"})
	if err != nil {
		t.Fatalf("LoadRun should not fail: %v", err)
	}
	if loaded.Ref != run.Ref || loaded.Revision != 1 {
		t.Errorf("loaded run = %+v, want the admitted Run", loaded)
	}
}

func TestMemoryStoreBeginRunValidation(t *testing.T) {
	base := newRun("sess-1", "run-1", domain.RunStatusCreated, []domain.Message{userMsg("m1", "run-1")})
	cases := []struct {
		name string
		mut  func(*domain.RunSnapshot)
	}{
		{"empty SessionID", func(r *domain.RunSnapshot) { r.Ref.SessionID = "" }},
		{"empty RunID", func(r *domain.RunSnapshot) { r.Ref.RunID = "" }},
		{"empty AgentID", func(r *domain.RunSnapshot) { r.Config.AgentID = "" }},
		{"not Created", func(r *domain.RunSnapshot) { r.Status = domain.RunStatusRunning }},
		{"unknown policy", func(r *domain.RunSnapshot) { r.Config.FailureHistoryPolicy = domain.FailureHistoryPolicy(99) }},
		{"zero MaxSteps", func(r *domain.RunSnapshot) { r.Config.Limits.MaxSteps = 0 }},
		{"zero Timeout", func(r *domain.RunSnapshot) { r.Config.Limits.Timeout = 0 }},
		{"negative InvocationTimeout", func(r *domain.RunSnapshot) { r.Config.Limits.InvocationTimeout = -time.Second }},
		{"steps present", func(r *domain.RunSnapshot) { r.Steps = []domain.Step{{ID: "s1"}} }},
		{"failure present", func(r *domain.RunSnapshot) { r.Failure = &domain.RunError{Code: domain.ErrorModel} }},
		{"empty transcript", func(r *domain.RunSnapshot) { r.Transcript = nil }},
		{"first message not user", func(r *domain.RunSnapshot) {
			r.Transcript = []domain.Message{assistantTextMsg("m1", "run-1", "step-1")}
		}},
		{"transcript message from another Run", func(r *domain.RunSnapshot) {
			r.Transcript = []domain.Message{userMsg("m1", "run-2")}
		}},
		{"invalid transcript message", func(r *domain.RunSnapshot) {
			r.Transcript = []domain.Message{{ID: "m1", RunID: "run-1", Role: domain.MessageRoleUser, Text: "hi", ToolCalls: []domain.ToolCall{{ID: "c", Name: "t"}}}}
		}},
	}
	for _, c := range cases {
		st := New()
		initial := base.Clone()
		c.mut(&initial)
		if _, _, err := st.BeginRun(context.Background(), initial); err == nil {
			t.Errorf("%s: expected an error", c.name)
			continue
		}
		// A failed admission leaves no empty Session behind.
		if _, err := st.LoadSession(context.Background(), "sess-1"); err == nil {
			t.Errorf("%s: failed admission left an empty Session behind", c.name)
		} else if runCode(t, err) != domain.ErrorNotFound {
			t.Errorf("%s: LoadSession error code = %s, want not_found", c.name, runCode(t, err))
		}
	}
}

func TestMemoryStoreCompetingBeginRun(t *testing.T) {
	ctx := context.Background()
	st := New()
	const n = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			runID := "run-" + string(rune('1'+i))
			_, _, err := st.BeginRun(ctx, newRun("sess-1", runID, domain.RunStatusCreated, []domain.Message{userMsg("m1", runID)}))
			results[i] = err
		}(i)
	}
	close(start)
	wg.Wait()
	succeeded, busy := 0, 0
	for _, err := range results {
		switch {
		case err == nil:
			succeeded++
		case runCode(t, err) == domain.ErrorSessionBusy:
			busy++
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if succeeded != 1 || busy != n-1 {
		t.Errorf("succeeded = %d, busy = %d, want 1 and %d", succeeded, busy, n-1)
	}
	sess, err := st.LoadSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if sess.ActiveRunID == "" {
		t.Error("session should have exactly one active Run")
	}
}

func TestMemoryStoreConcurrentFirstCreation(t *testing.T) {
	ctx := context.Background()
	// Same new Session, different RunIDs: exactly one wins creation.
	st := New()
	const n = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			runID := "run-" + string(rune('1'+i))
			_, _, err := st.BeginRun(ctx, newRun("sess-1", runID, domain.RunStatusCreated, []domain.Message{userMsg("m1", runID)}))
			results[i] = err
		}(i)
	}
	close(start)
	wg.Wait()
	succeeded := 0
	for _, err := range results {
		if err == nil {
			succeeded++
		} else if runCode(t, err) != domain.ErrorSessionBusy {
			t.Errorf("unexpected error: %v", err)
		}
	}
	if succeeded != 1 {
		t.Errorf("succeeded = %d, want 1", succeeded)
	}
	// Different new Sessions: all succeed.
	st = New()
	start = make(chan struct{})
	results = make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, _, err := st.BeginRun(ctx, newRun("sess-"+string(rune('1'+i)), "run-1", domain.RunStatusCreated, []domain.Message{userMsg("m1", "run-1")}))
			results[i] = err
		}(i)
	}
	close(start)
	wg.Wait()
	for i, err := range results {
		if err != nil {
			t.Errorf("session %d: BeginRun should not fail: %v", i, err)
		}
	}
}

func TestMemoryStoreCrossSessionRunIDReuse(t *testing.T) {
	ctx := context.Background()
	st := New()
	mustBeginRun(t, st, "sess-a", "run-1")
	mustBeginRun(t, st, "sess-b", "run-1")
	a, err := st.LoadRun(ctx, domain.RunRef{SessionID: "sess-a", RunID: "run-1"})
	if err != nil {
		t.Fatalf("LoadRun sess-a should not fail: %v", err)
	}
	b, err := st.LoadRun(ctx, domain.RunRef{SessionID: "sess-b", RunID: "run-1"})
	if err != nil {
		t.Fatalf("LoadRun sess-b should not fail: %v", err)
	}
	if a.Ref.SessionID != "sess-a" || b.Ref.SessionID != "sess-b" {
		t.Errorf("runs leaked across Sessions: %+v / %+v", a.Ref, b.Ref)
	}
	// A duplicate RunID within one Session is rejected.
	if _, _, err := st.BeginRun(ctx, newRun("sess-a", "run-1", domain.RunStatusCreated, []domain.Message{userMsg("m1", "run-1")})); err == nil {
		t.Error("duplicate RunID within a Session: expected an error")
	}
}

func TestMemoryStoreBlockedSessionDoesNotHoldIndex(t *testing.T) {
	ctx := context.Background()
	st := New().(*Store)
	mustBeginRun(t, st, "sess-a", "run-1")
	entry := st.getEntry("sess-a")
	if entry == nil {
		t.Fatal("sess-a entry should exist")
	}
	// Hold sess-a's lock for the whole test.
	if err := entry.lock.lock(ctx); err != nil {
		t.Fatalf("holding sess-a lock should not fail: %v", err)
	}
	defer entry.lock.unlock()
	// While sess-a is held, work on sess-b must complete: no global lock.
	done := make(chan error, 1)
	go func() {
		_, _, err := st.BeginRun(ctx, newRun("sess-b", "run-1", domain.RunStatusCreated, []domain.Message{userMsg("m1", "run-1")}))
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("BeginRun on another Session should not fail: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("BeginRun on another Session blocked behind a held Session lock")
	}
}

func TestMemoryStoreCancellationWhileWaiting(t *testing.T) {
	ctx := context.Background()
	st := New().(*Store)
	mustBeginRun(t, st, "sess-a", "run-1")
	entry := st.getEntry("sess-a")
	if entry == nil {
		t.Fatal("sess-a entry should exist")
	}
	if err := entry.lock.lock(ctx); err != nil {
		t.Fatalf("holding sess-a lock should not fail: %v", err)
	}
	// A second BeginRun on the same Session blocks on the entry lock;
	// cancelling its context must return promptly without mutating.
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, _, err := st.BeginRun(cctx, newRun("sess-a", "run-2", domain.RunStatusCreated, []domain.Message{userMsg("m1", "run-2")}))
		done <- err
	}()
	// Wait until the caller has entered the lock wait path, then
	// cancel: no sleep, the test proceeds only after observing the
	// waiter, so the cancellation provably lands while it waits.
	deadline := time.Now().Add(5 * time.Second)
	for entry.lock.waiters() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the second BeginRun never entered the lock wait path")
		}
		runtime.Gosched()
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled BeginRun did not return")
	}
	// Release the lock before asserting on stored state: LoadRun takes
	// the same entry lock.
	entry.lock.unlock()
	if _, err := st.LoadRun(ctx, domain.RunRef{SessionID: "sess-a", RunID: "run-2"}); err == nil {
		t.Error("cancelled BeginRun mutated state: run-2 exists")
	}
	loaded, err := st.LoadRun(ctx, domain.RunRef{SessionID: "sess-a", RunID: "run-1"})
	if err != nil || loaded.Revision != 1 {
		t.Errorf("original Run changed by the cancelled call: %+v / %v", loaded, err)
	}
}

func TestMemoryStoreFirstCreationCancellation(t *testing.T) {
	ctx := context.Background()
	st := New().(*Store)
	// Hold the index lock so the fresh-entry path blocks before the
	// publication boundary. The hook parks the caller exactly at the
	// boundary, so the cancellation provably lands after the fresh
	// lock was acquired and before publication: no timing, no coin
	// flip on which select branch the lock takes.
	st.mu.Lock()
	entered := make(chan struct{})
	release := make(chan struct{})
	beginRunPrePublishHook = func() {
		close(entered)
		<-release
	}
	defer func() { beginRunPrePublishHook = nil }()
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, _, err := st.BeginRun(cctx, newRun("sess-1", "run-1", domain.RunStatusCreated, []domain.Message{userMsg("m1", "run-1")}))
		done <- err
	}()
	st.mu.Unlock()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the first creation never reached the publication boundary")
	}
	cancel()
	close(release)
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled first creation did not return")
	}
	if _, err := st.LoadSession(ctx, "sess-1"); err == nil {
		t.Error("cancelled first creation published a Session")
	}
}

func TestMemoryStoreLoadCancellationWhileWaiting(t *testing.T) {
	ctx := context.Background()
	st := New().(*Store)
	mustBeginRun(t, st, "sess-a", "run-1")
	entry := st.getEntry("sess-a")
	if entry == nil {
		t.Fatal("sess-a entry should exist")
	}
	if err := entry.lock.lock(ctx); err != nil {
		t.Fatalf("holding sess-a lock should not fail: %v", err)
	}
	// A LoadRun and a LoadSession on the same Session both block on
	// the entry lock; cancelling their context must return promptly
	// without a snapshot.
	cctx, cancel := context.WithCancel(ctx)
	runDone := make(chan error, 1)
	sessDone := make(chan error, 1)
	go func() {
		_, err := st.LoadRun(cctx, domain.RunRef{SessionID: "sess-a", RunID: "run-1"})
		runDone <- err
	}()
	go func() {
		_, err := st.LoadSession(cctx, "sess-a")
		sessDone <- err
	}()
	// Wait until both callers have entered the lock wait path, then
	// cancel: no sleep, the test proceeds only after observing the
	// waiters, so the cancellation provably lands while they wait.
	deadline := time.Now().Add(5 * time.Second)
	for entry.lock.waiters() < 2 {
		if time.Now().After(deadline) {
			t.Fatal("the loads never entered the lock wait path")
		}
		runtime.Gosched()
	}
	cancel()
	for _, c := range []struct {
		name string
		done chan error
	}{{"LoadRun", runDone}, {"LoadSession", sessDone}} {
		select {
		case err := <-c.done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("%s error = %v, want context.Canceled", c.name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("cancelled %s did not return", c.name)
		}
	}
	entry.lock.unlock()
	// The stored state is unchanged and readable afterwards.
	if _, err := st.LoadRun(ctx, domain.RunRef{SessionID: "sess-a", RunID: "run-1"}); err != nil {
		t.Errorf("LoadRun after cancellation should not fail: %v", err)
	}
}

func TestMemoryStoreNoEmptySessionAfterCancelledAdmission(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	st := New()
	if _, _, err := st.BeginRun(ctx, newRun("sess-1", "run-1", domain.RunStatusCreated, []domain.Message{userMsg("m1", "run-1")})); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if _, err := st.LoadSession(context.Background(), "sess-1"); err == nil {
		t.Error("cancelled admission left an empty Session behind")
	}
}

func TestMemoryStoreCommitRunRevisions(t *testing.T) {
	ctx := context.Background()
	st := New()
	mustBeginRun(t, st, "sess-1", "run-1")
	next := newRun("sess-1", "run-1", domain.RunStatusRunning, []domain.Message{userMsg("m1", "run-1"), assistantTextMsg("m2", "run-1", "step-1")})
	committed, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: next})
	if err != nil {
		t.Fatalf("CommitRun should not fail: %v", err)
	}
	if committed.Revision != 2 {
		t.Errorf("revision = %d, want 2", committed.Revision)
	}
	// A stale revision is rejected and mutates nothing.
	stale := newRun("sess-1", "run-1", domain.RunStatusRunning, []domain.Message{userMsg("m1", "run-1")})
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: stale}); err == nil {
		t.Error("stale revision: expected an error")
	} else if runCode(t, err) != domain.ErrorStorage {
		t.Errorf("stale revision error code = %s, want storage_error", runCode(t, err))
	}
	loaded, err := st.LoadRun(ctx, domain.RunRef{SessionID: "sess-1", RunID: "run-1"})
	if err != nil {
		t.Fatalf("LoadRun should not fail: %v", err)
	}
	if loaded.Revision != 2 || len(loaded.Transcript) != 2 {
		t.Errorf("failed commit partially mutated state: %+v", loaded)
	}
}

func TestMemoryStoreCommitRunFrozenConfig(t *testing.T) {
	ctx := context.Background()
	st := New()
	mustBeginRun(t, st, "sess-1", "run-1")
	// Changing the frozen RunConfig is rejected and mutates nothing.
	changed := newRun("sess-1", "run-1", domain.RunStatusRunning, []domain.Message{userMsg("m1", "run-1")})
	changed.Config.ModelRef = "model-2"
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: changed}); err == nil {
		t.Error("changed ModelRef: expected an error")
	} else if runCode(t, err) != domain.ErrorStorage {
		t.Errorf("changed config error code = %s, want storage_error", runCode(t, err))
	}
	changed = newRun("sess-1", "run-1", domain.RunStatusRunning, []domain.Message{userMsg("m1", "run-1")})
	changed.Config.Tools = append(changed.Config.Tools, domain.ToolDefinition{Name: "other"})
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: changed}); err == nil {
		t.Error("changed Tools: expected an error")
	}
	changed = newRun("sess-1", "run-1", domain.RunStatusRunning, []domain.Message{userMsg("m1", "run-1")})
	changed.Config.FailureHistoryPolicy = domain.FailureHistoryRetain
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: changed}); err == nil {
		t.Error("changed failure policy: expected an error")
	}
	loaded, err := st.LoadRun(ctx, domain.RunRef{SessionID: "sess-1", RunID: "run-1"})
	if err != nil || loaded.Revision != 1 {
		t.Errorf("rejected commits mutated state: %+v / %v", loaded, err)
	}
	// An identical Config, rebuilt from the stored snapshot, is accepted.
	same := loaded.Clone()
	same.Status = domain.RunStatusRunning
	same.Transcript = append(same.Transcript, assistantTextMsg("m2", "run-1", "step-1"))
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: same}); err != nil {
		t.Errorf("identical Config should commit: %v", err)
	}
}

func TestMemoryStoreCommitRunPreservesAdmittedInput(t *testing.T) {
	ctx := context.Background()
	st := New()
	// Admit a Run whose initial transcript has two messages: the user
	// input and one assistant reply. Both are frozen.
	initial := newRun("sess-1", "run-1", domain.RunStatusCreated, []domain.Message{
		userMsg("m1", "run-1"),
		assistantTextMsg("m2", "run-1", "step-1"),
	})
	if _, _, err := st.BeginRun(ctx, initial); err != nil {
		t.Fatalf("BeginRun should not fail: %v", err)
	}
	cases := []struct {
		name string
		mut  func(*domain.RunSnapshot)
	}{
		{"changed text", func(r *domain.RunSnapshot) { r.Transcript[0].Text = "different" }},
		{"changed ID", func(r *domain.RunSnapshot) { r.Transcript[0].ID = "m9" }},
		{"changed later initial message", func(r *domain.RunSnapshot) { r.Transcript[1].Text = "different" }},
		{"removed first message", func(r *domain.RunSnapshot) { r.Transcript = r.Transcript[1:] }},
		{"empty transcript", func(r *domain.RunSnapshot) { r.Transcript = nil }},
	}
	for _, c := range cases {
		next := newRun("sess-1", "run-1", domain.RunStatusRunning, []domain.Message{
			userMsg("m1", "run-1"),
			assistantTextMsg("m2", "run-1", "step-1"),
			assistantTextMsg("m3", "run-1", "step-2"),
		})
		c.mut(&next)
		if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: next}); err == nil {
			t.Errorf("%s: expected an error", c.name)
		} else if runCode(t, err) != domain.ErrorStorage {
			t.Errorf("%s: error code = %s, want storage_error", c.name, runCode(t, err))
		}
	}
	// Nothing changed: revision, reservation, and history are intact,
	// and a commit preserving the admitted input still succeeds.
	loaded, err := st.LoadRun(ctx, domain.RunRef{SessionID: "sess-1", RunID: "run-1"})
	if err != nil || loaded.Revision != 1 {
		t.Errorf("rejected commits mutated state: %+v / %v", loaded, err)
	}
	sess, err := st.LoadSession(ctx, "sess-1")
	if err != nil || sess.ActiveRunID != "run-1" || len(sess.History) != 0 {
		t.Errorf("rejected commits changed the Session: %+v / %v", sess, err)
	}
	next := newRun("sess-1", "run-1", domain.RunStatusRunning, []domain.Message{
		userMsg("m1", "run-1"),
		assistantTextMsg("m2", "run-1", "step-1"),
		assistantTextMsg("m3", "run-1", "step-2"),
	})
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: next}); err != nil {
		t.Errorf("a commit preserving the admitted input should succeed: %v", err)
	}
}

func TestMemoryStoreSameRevisionTerminalCommits(t *testing.T) {
	ctx := context.Background()
	st := New()
	// Seed a completed prior Run: the race must append exactly one
	// winning transcript after this history.
	mustBeginRun(t, st, "sess-1", "run-1")
	prior := newRun("sess-1", "run-1", domain.RunStatusCompleted, []domain.Message{
		userMsg("m1", "run-1"),
		assistantTextMsg("m2", "run-1", "step-1"),
	})
	prior.FinalMessageID = "m2"
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: prior}); err != nil {
		t.Fatalf("prior Run terminal commit should not fail: %v", err)
	}
	mustBeginRun(t, st, "sess-1", "run-2")
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			// The two racers differ in the second message ID, so the
			// published history shows exactly which one won.
			secondID := "m2a"
			if i == 1 {
				secondID = "m2b"
			}
			next := newRun("sess-1", "run-2", domain.RunStatusCompleted, []domain.Message{
				userMsg("m1", "run-2"),
				assistantTextMsg(secondID, "run-2", "step-1"),
			})
			next.FinalMessageID = secondID
			_, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: next})
			results[i] = err
		}(i)
	}
	close(start)
	wg.Wait()
	succeeded := 0
	for _, err := range results {
		if err == nil {
			succeeded++
		} else if runCode(t, err) != domain.ErrorStorage {
			t.Errorf("unexpected error: %v", err)
		}
	}
	if succeeded != 1 {
		t.Errorf("succeeded = %d, want 1", succeeded)
	}
	loaded, err := st.LoadRun(ctx, domain.RunRef{SessionID: "sess-1", RunID: "run-2"})
	if err != nil {
		t.Fatalf("LoadRun should not fail: %v", err)
	}
	if loaded.Revision != 2 || !loaded.Status.IsTerminal() {
		t.Errorf("stored Run = %+v, want one terminal commit at revision 2", loaded)
	}
	// Exactly one winning transcript appended after the prior history:
	// the prior [m1 m2] plus one [m1 m2a|m2b], no duplicates, and the
	// published suffix agrees with the stored Run.
	sess, err := st.LoadSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if sess.ActiveRunID != "" {
		t.Errorf("reservation should be released, got %q", sess.ActiveRunID)
	}
	if got := messageIDs(sess.History); len(got) != 4 {
		t.Errorf("history = %v, want 4 messages (prior 2 + winner 2)", got)
	} else {
		if got[0] != "m1" || got[1] != "m2" {
			t.Errorf("history prefix = %v, want the prior Run's [m1 m2]", got[:2])
		}
		if got[2] != "m1" || (got[3] != "m2a" && got[3] != "m2b") {
			t.Errorf("history suffix = %v, want the winner's [m1 m2a|m2b]", got[2:])
		}
		if got[3] != loaded.Transcript[1].ID {
			t.Errorf("published history suffix %v disagrees with the stored Run %v", got[2:], messageIDs(loaded.Transcript))
		}
	}
	if len(sess.FailureNotices) != 0 {
		t.Errorf("completed Runs should publish no notices, got %d", len(sess.FailureNotices))
	}
}

func TestMemoryStoreCommitRunTerminalCompleted(t *testing.T) {
	ctx := context.Background()
	st := New()
	mustBeginRun(t, st, "sess-1", "run-1")
	next := newRun("sess-1", "run-1", domain.RunStatusCompleted, []domain.Message{
		userMsg("m1", "run-1"),
		assistantTextMsg("m2", "run-1", "step-1"),
	})
	next.FinalMessageID = "m2"
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: next}); err != nil {
		t.Fatalf("terminal CommitRun should not fail: %v", err)
	}
	sess, err := st.LoadSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if got := messageIDs(sess.History); len(got) != 2 || got[1] != "m2" {
		t.Errorf("history = %v, want [m1 m2]", got)
	}
	if sess.ActiveRunID != "" {
		t.Errorf("reservation should be released, got %q", sess.ActiveRunID)
	}
	if len(sess.FailureNotices) != 0 {
		t.Errorf("completed Run should publish no notice, got %d", len(sess.FailureNotices))
	}
	// A commit to an already terminal Run is rejected.
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 2, Next: next}); err == nil {
		t.Error("commit after terminal: expected an error")
	}
}

func TestMemoryStoreCommitRunTerminalFailedIsolate(t *testing.T) {
	ctx := context.Background()
	st := New()
	mustBeginRun(t, st, "sess-1", "run-1")
	next := newRun("sess-1", "run-1", domain.RunStatusFailed, []domain.Message{userMsg("m1", "run-1")})
	next.Failure = &domain.RunError{Code: domain.ErrorModel, Message: "boom"}
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: next}); err != nil {
		t.Fatalf("terminal CommitRun should not fail: %v", err)
	}
	sess, err := st.LoadSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if len(sess.History) != 0 || len(sess.FailureNotices) != 0 {
		t.Errorf("isolate should publish nothing, got history %v and %d notices", messageIDs(sess.History), len(sess.FailureNotices))
	}
	// The failed Run's record is preserved for LoadRun.
	loaded, err := st.LoadRun(ctx, domain.RunRef{SessionID: "sess-1", RunID: "run-1"})
	if err != nil || loaded.Status != domain.RunStatusFailed {
		t.Errorf("failed Run record = %+v / %v, want failed", loaded, err)
	}
}

func TestMemoryStoreCommitRunTerminalFailedRetain(t *testing.T) {
	ctx := context.Background()
	st := New()
	mustBeginRunPolicy(t, st, "sess-1", "run-1", domain.FailureHistoryRetain)
	transcript := []domain.Message{
		userMsg("m1", "run-1"),
		assistantTextMsg("m2", "run-1", "step-1"),
		assistantCallsMsg("m3", "run-1", "step-2", []domain.ToolCall{
			{ID: "c1", Name: "calculator", Arguments: "{}"},
			{ID: "c2", Name: "calculator", Arguments: "{}"},
		}),
		toolMsg("m4", "run-1", "step-2", "c1", "2"),
		toolMsg("m5", "run-1", "step-2", "c2", "3"),
		assistantCallsMsg("m6", "run-1", "step-3", []domain.ToolCall{
			{ID: "c3", Name: "calculator", Arguments: "{}"},
			{ID: "c4", Name: "calculator", Arguments: "{}"},
		}),
		toolMsg("m7", "run-1", "step-3", "c3", "4"),
	}
	next := retainRun("sess-1", "run-1", domain.RunStatusFailed, transcript)
	next.Failure = &domain.RunError{Code: domain.ErrorModel, Message: "boom"}
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: next}); err != nil {
		t.Fatalf("terminal CommitRun should not fail: %v", err)
	}
	sess, err := st.LoadSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	// The complete batch is retained; the incomplete batch (c4 has no
	// result) and everything after it are excluded.
	if got := messageIDs(sess.History); len(got) != 5 || got[4] != "m5" {
		t.Errorf("history = %v, want [m1 m2 m3 m4 m5]", got)
	}
	if len(sess.FailureNotices) != 1 {
		t.Fatalf("want exactly 1 failure notice, got %d", len(sess.FailureNotices))
	}
	notice := sess.FailureNotices[0]
	if notice.Ref != (domain.RunRef{SessionID: "sess-1", RunID: "run-1"}) || notice.Status != domain.RunStatusFailed {
		t.Errorf("notice = %+v, want run-1/failed", notice)
	}
	if notice.Failure == nil || notice.Failure.Code != domain.ErrorModel || notice.Failure.Message != "boom" {
		t.Errorf("notice failure = %+v, want model_error/boom", notice.Failure)
	}
	if notice.Failure.Ref != (domain.RunRef{SessionID: "sess-1", RunID: "run-1"}) {
		t.Errorf("notice failure Ref = %+v, want the Run's Ref", notice.Failure.Ref)
	}
	if notice.AfterMessageID != "m5" {
		t.Errorf("notice AfterMessageID = %q, want m5", notice.AfterMessageID)
	}
	if !notice.IncompleteToolBatch {
		t.Error("notice should flag the omitted incomplete tool batch")
	}
}

func TestMemoryStoreCrossRunNoticeAnchor(t *testing.T) {
	ctx := context.Background()
	st := New()
	// Run 1 completes and publishes [m1] to the Session history.
	mustBeginRun(t, st, "sess-1", "run-1")
	next := newRun("sess-1", "run-1", domain.RunStatusCompleted, []domain.Message{userMsg("m1", "run-1")})
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: next}); err != nil {
		t.Fatalf("Run 1 terminal commit should not fail: %v", err)
	}
	// Run 2 fails under Retain: its admitted input is its own user
	// message m9, and the following batch is incomplete, so the prefix
	// is [m9] and the notice anchors at m9 — never at Run 1's m1.
	initial2 := newRun("sess-1", "run-2", domain.RunStatusCreated, []domain.Message{userMsg("m9", "run-2")})
	initial2.Config.FailureHistoryPolicy = domain.FailureHistoryRetain
	if _, _, err := st.BeginRun(ctx, initial2); err != nil {
		t.Fatalf("BeginRun run-2 should not fail: %v", err)
	}
	next2 := retainRun("sess-1", "run-2", domain.RunStatusFailed, []domain.Message{
		userMsg("m9", "run-2"),
		assistantCallsMsg("m2", "run-2", "step-1", []domain.ToolCall{{ID: "c1", Name: "calculator"}}),
	})
	next2.Failure = &domain.RunError{Code: domain.ErrorModel, Message: "boom"}
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: next2}); err != nil {
		t.Fatalf("Run 2 terminal commit should not fail: %v", err)
	}
	sess, err := st.LoadSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if got := messageIDs(sess.History); len(got) != 2 || got[0] != "m1" || got[1] != "m9" {
		t.Errorf("history = %v, want Run 1's [m1] plus Run 2's [m9]", got)
	}
	if len(sess.FailureNotices) != 1 {
		t.Fatalf("want exactly 1 failure notice, got %d", len(sess.FailureNotices))
	}
	if sess.FailureNotices[0].AfterMessageID != "m9" {
		t.Errorf("notice AfterMessageID = %q, want m9 (Run 2's own retained message)", sess.FailureNotices[0].AfterMessageID)
	}
	if sess.FailureNotices[0].Ref.RunID != "run-2" {
		t.Errorf("notice Ref = %+v, want run-2", sess.FailureNotices[0].Ref)
	}
}

func TestMemoryStoreMessageIDReuseAcrossRuns(t *testing.T) {
	ctx := context.Background()
	st := New()
	// The same Message ID in different Runs is valid: IDs are unique
	// within a Run, not across Runs or Sessions.
	mustBeginRun(t, st, "sess-a", "run-1")
	nextA := newRun("sess-a", "run-1", domain.RunStatusCompleted, []domain.Message{userMsg("m1", "run-1")})
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: nextA}); err != nil {
		t.Fatalf("sess-a terminal commit should not fail: %v", err)
	}
	mustBeginRun(t, st, "sess-b", "run-1")
	nextB := newRun("sess-b", "run-1", domain.RunStatusCompleted, []domain.Message{userMsg("m1", "run-1")})
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: nextB}); err != nil {
		t.Fatalf("sess-b terminal commit should not fail: %v", err)
	}
	// The same Session, a later Run: the ID is reused again.
	mustBeginRun(t, st, "sess-a", "run-2")
	nextA2 := newRun("sess-a", "run-2", domain.RunStatusCompleted, []domain.Message{userMsg("m1", "run-2")})
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: nextA2}); err != nil {
		t.Fatalf("sess-a run-2 terminal commit should not fail: %v", err)
	}
	sess, err := st.LoadSession(ctx, "sess-a")
	if err != nil || len(sess.History) != 2 {
		t.Errorf("sess-a history = %+v / %v, want two published m1 messages", sess, err)
	}
}

func TestMemoryStoreTerminalFailureSynthesized(t *testing.T) {
	ctx := context.Background()
	st := New()
	mustBeginRunPolicy(t, st, "sess-1", "run-1", domain.FailureHistoryRetain)
	next := retainRun("sess-1", "run-1", domain.RunStatusFailed, []domain.Message{userMsg("m1", "run-1")})
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: next}); err != nil {
		t.Fatalf("terminal CommitRun should not fail: %v", err)
	}
	sess, err := st.LoadSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if len(sess.FailureNotices) != 1 || sess.FailureNotices[0].Failure == nil {
		t.Fatalf("want a notice with a synthesized failure, got %+v", sess.FailureNotices)
	}
	if sess.FailureNotices[0].Failure.Code != domain.ErrorInternal {
		t.Errorf("synthesized failure code = %s, want internal_error", sess.FailureNotices[0].Failure.Code)
	}
	if sess.FailureNotices[0].Failure.Ref != (domain.RunRef{SessionID: "sess-1", RunID: "run-1"}) {
		t.Errorf("synthesized failure Ref = %+v, want the Run's Ref", sess.FailureNotices[0].Failure.Ref)
	}
}

func TestMemoryStoreAbortRun(t *testing.T) {
	ctx := context.Background()
	st := New()
	mustBeginRun(t, st, "sess-1", "run-1")
	ref := domain.RunRef{SessionID: "sess-1", RunID: "run-1"}
	if err := st.AbortRun(ctx, ref); err != nil {
		t.Fatalf("AbortRun should not fail: %v", err)
	}
	// Idempotent: a second abort succeeds with no effect.
	if err := st.AbortRun(ctx, ref); err != nil {
		t.Fatalf("second AbortRun should not fail: %v", err)
	}
	sess, err := st.LoadSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("LoadSession should not fail: %v", err)
	}
	if sess.ActiveRunID != "" {
		t.Errorf("reservation should be released, got %q", sess.ActiveRunID)
	}
	// The Run keeps its last committed state.
	loaded, err := st.LoadRun(ctx, ref)
	if err != nil || loaded.Status != domain.RunStatusCreated {
		t.Errorf("aborted Run = %+v / %v, want created", loaded, err)
	}
	// A commit after abort is rejected: no active reservation.
	next := newRun("sess-1", "run-1", domain.RunStatusRunning, []domain.Message{userMsg("m1", "run-1")})
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: next}); err == nil {
		t.Error("commit after abort: expected an error")
	}
	// A new Run can start in the Session after the abort.
	mustBeginRun(t, st, "sess-1", "run-2")
}

func TestMemoryStoreAbortRunWrongOwner(t *testing.T) {
	ctx := context.Background()
	st := New()
	mustBeginRun(t, st, "sess-1", "run-1")
	next := newRun("sess-1", "run-1", domain.RunStatusCompleted, []domain.Message{userMsg("m1", "run-1")})
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: next}); err != nil {
		t.Fatalf("Run 1 terminal commit should not fail: %v", err)
	}
	mustBeginRun(t, st, "sess-1", "run-2")
	// run-1 exists, but the reservation belongs to run-2.
	if err := st.AbortRun(ctx, domain.RunRef{SessionID: "sess-1", RunID: "run-1"}); err == nil {
		t.Error("abort of a non-owner Run: expected an error")
	} else if runCode(t, err) != domain.ErrorStorage {
		t.Errorf("abort error code = %s, want storage_error", runCode(t, err))
	}
	if err := st.AbortRun(ctx, domain.RunRef{SessionID: "sess-1", RunID: "run-9"}); err == nil {
		t.Error("abort of an unknown Run: expected an error")
	} else if runCode(t, err) != domain.ErrorNotFound {
		t.Errorf("abort error code = %s, want not_found", runCode(t, err))
	}
}

func TestMemoryStoreLoadNotFound(t *testing.T) {
	ctx := context.Background()
	st := New()
	if _, err := st.LoadRun(ctx, domain.RunRef{SessionID: "sess-1", RunID: "run-1"}); err == nil {
		t.Error("LoadRun of an unknown Run: expected an error")
	} else if runCode(t, err) != domain.ErrorNotFound {
		t.Errorf("LoadRun error code = %s, want not_found", runCode(t, err))
	}
	if _, err := st.LoadSession(ctx, "sess-1"); err == nil {
		t.Error("LoadSession of an unknown Session: expected an error")
	} else if runCode(t, err) != domain.ErrorNotFound {
		t.Errorf("LoadSession error code = %s, want not_found", runCode(t, err))
	}
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: newRun("sess-1", "run-1", domain.RunStatusRunning, nil)}); err == nil {
		t.Error("CommitRun of an unknown Run: expected an error")
	}
}

func TestMemoryStoreSnapshotIsolation(t *testing.T) {
	ctx := context.Background()
	st := New()
	initial := newRun("sess-1", "run-1", domain.RunStatusCreated, []domain.Message{userMsg("m1", "run-1")})
	_, run, err := st.BeginRun(ctx, initial)
	if err != nil {
		t.Fatalf("BeginRun should not fail: %v", err)
	}
	// Mutating the caller's initial snapshot must not corrupt storage.
	initial.Config.Tools[0].InputSchema[0] = 'X'
	initial.Config.Tools[0].Name = "other"
	initial.Transcript[0].Text = "changed"
	loaded, err := st.LoadRun(ctx, domain.RunRef{SessionID: "sess-1", RunID: "run-1"})
	if err != nil {
		t.Fatalf("LoadRun should not fail: %v", err)
	}
	if string(loaded.Config.Tools[0].InputSchema) != `{"type":"object"}` || loaded.Config.Tools[0].Name != "calculator" || loaded.Transcript[0].Text != "hi" {
		t.Errorf("stored Run was corrupted through the initial snapshot: %+v", loaded)
	}
	// Mutating a returned snapshot must not corrupt storage.
	run.Transcript[0].Text = "changed"
	run.Config.Tools[0].Name = "other"
	loaded, _ = st.LoadRun(ctx, domain.RunRef{SessionID: "sess-1", RunID: "run-1"})
	if loaded.Transcript[0].Text != "hi" || loaded.Config.Tools[0].Name != "calculator" {
		t.Errorf("stored Run was corrupted through a returned snapshot: %+v", loaded)
	}
	// An older snapshot stays unchanged after a later commit.
	before, err := st.LoadRun(ctx, domain.RunRef{SessionID: "sess-1", RunID: "run-1"})
	if err != nil {
		t.Fatalf("LoadRun should not fail: %v", err)
	}
	next := before.Clone()
	next.Status = domain.RunStatusRunning
	next.Transcript = append(next.Transcript, assistantTextMsg("m2", "run-1", "step-1"))
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: next}); err != nil {
		t.Fatalf("CommitRun should not fail: %v", err)
	}
	if before.Revision != 1 || len(before.Transcript) != 1 {
		t.Errorf("older snapshot changed after a later commit: %+v", before)
	}
	// Mutating the submitted snapshot after the commit must not
	// corrupt storage.
	next.Transcript[1].Text = "changed"
	loaded, _ = st.LoadRun(ctx, domain.RunRef{SessionID: "sess-1", RunID: "run-1"})
	if loaded.Transcript[1].Text != "answer" {
		t.Errorf("stored Run was corrupted through the submitted snapshot: %+v", loaded)
	}
}

func TestMemoryStoreConcurrentSessions(t *testing.T) {
	ctx := context.Background()
	st := New()
	const n = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			sessionID := "sess-" + string(rune('1'+i))
			_, _, err := st.BeginRun(ctx, newRun(sessionID, "run-1", domain.RunStatusCreated, []domain.Message{userMsg("m1", "run-1")}))
			if err != nil {
				errs[i] = err
				return
			}
			next := newRun(sessionID, "run-1", domain.RunStatusCompleted, []domain.Message{userMsg("m1", "run-1")})
			_, err = st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: next})
			errs[i] = err
		}(i)
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("session %d: %v", i, err)
		}
	}
	for i := 0; i < n; i++ {
		sessionID := "sess-" + string(rune('1'+i))
		sess, err := st.LoadSession(ctx, sessionID)
		if err != nil || len(sess.History) != 1 || sess.ActiveRunID != "" {
			t.Errorf("session %s = %+v / %v, want one published message and no reservation", sessionID, sess, err)
		}
	}
}
