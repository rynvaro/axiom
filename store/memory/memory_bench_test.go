package memory

import (
	"context"
	"fmt"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/store"
)

// benchRunCycle runs one full Run lifecycle on a Session: BeginRun and
// a terminal CommitRun to Completed. The RunID is unique per cycle so
// consecutive cycles do not collide.
//
// Callers rotate the Session every 100 cycles so the published history
// stays representative (at most about 200 messages). A terminal commit
// copies the Session history into a fresh slice, because stored
// snapshots are never mutated in place, so its cost grows linearly with
// history size; an unbounded history would dominate the measurement.
func benchRunCycle(b *testing.B, st *Store, sessionID string, i int) {
	b.Helper()
	ctx := context.Background()
	runID := "run-" + strconv.Itoa(i)
	_, _, err := st.BeginRun(ctx, newRun(sessionID, runID, domain.RunStatusCreated, []domain.Message{userMsg("m1", runID)}))
	if err != nil {
		b.Fatalf("BeginRun should not fail: %v", err)
	}
	next := newRun(sessionID, runID, domain.RunStatusCompleted, []domain.Message{userMsg("m1", runID), assistantTextMsg("m2", runID, "step-1")})
	next.FinalMessageID = "m2"
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: next}); err != nil {
		b.Fatalf("CommitRun should not fail: %v", err)
	}
}

// BenchmarkMemoryStoreSingleSession measures admission and terminal
// commit on one Session at a time, back to back. The workload is one
// Run cycle per iteration: BeginRun plus a Completed commit with a
// two-message transcript. The Session rotates every 100 cycles so the
// published history stays representative.
func BenchmarkMemoryStoreSingleSession(b *testing.B) {
	st := New().(*Store)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchRunCycle(b, st, fmt.Sprintf("sess-%d", i/100), i)
	}
}

// BenchmarkMemoryStoreMultiSession measures the same Run cycle spread
// across Sessions, one per goroutine, so the Sessions progress
// independently without sharing a lock. Each worker rotates its Session
// every 100 cycles so the published history stays representative.
func BenchmarkMemoryStoreMultiSession(b *testing.B) {
	st := New().(*Store)
	var workers atomic.Int64
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		worker := workers.Add(1)
		i := 0
		for pb.Next() {
			benchRunCycle(b, st, fmt.Sprintf("sess-%d-%d", worker, i/100), i)
			i++
		}
	})
}

// BenchmarkMemoryStoreLoadSession measures LoadSession on a Session
// with 100 published messages, the read path with a representative
// history size.
func BenchmarkMemoryStoreLoadSession(b *testing.B) {
	ctx := context.Background()
	st := New().(*Store)
	transcript := make([]domain.Message, 0, 100)
	for i := 0; i < 100; i++ {
		transcript = append(transcript, userMsg(fmt.Sprintf("m%d", i+1), "run-1"))
	}
	if _, _, err := st.BeginRun(ctx, newRun("sess-1", "run-1", domain.RunStatusCreated, []domain.Message{userMsg("m1", "run-1")})); err != nil {
		b.Fatalf("BeginRun should not fail: %v", err)
	}
	next := newRun("sess-1", "run-1", domain.RunStatusCompleted, transcript)
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: next}); err != nil {
		b.Fatalf("CommitRun should not fail: %v", err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := st.LoadSession(ctx, "sess-1"); err != nil {
			b.Fatalf("LoadSession should not fail: %v", err)
		}
	}
}

// BenchmarkMemoryStoreLoadRun measures LoadRun on a Run with a
// 100-message transcript, the read path with a representative size.
func BenchmarkMemoryStoreLoadRun(b *testing.B) {
	ctx := context.Background()
	st := New().(*Store)
	transcript := make([]domain.Message, 0, 100)
	for i := 0; i < 100; i++ {
		transcript = append(transcript, userMsg(fmt.Sprintf("m%d", i+1), "run-1"))
	}
	if _, _, err := st.BeginRun(ctx, newRun("sess-1", "run-1", domain.RunStatusCreated, []domain.Message{userMsg("m1", "run-1")})); err != nil {
		b.Fatalf("BeginRun should not fail: %v", err)
	}
	next := newRun("sess-1", "run-1", domain.RunStatusRunning, transcript)
	if _, err := st.CommitRun(ctx, store.Commit{ExpectedRunRevision: 1, Next: next}); err != nil {
		b.Fatalf("CommitRun should not fail: %v", err)
	}
	ref := domain.RunRef{SessionID: "sess-1", RunID: "run-1"}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := st.LoadRun(ctx, ref); err != nil {
			b.Fatalf("LoadRun should not fail: %v", err)
		}
	}
}
