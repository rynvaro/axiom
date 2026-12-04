// Package memory is the in-memory implementation of store.Store: the
// v0.0.1 store for tests, the engine, and the minimal example. Durable
// storage, cross-process locking, eviction, and checkpoints are out of
// scope.
//
// A Store keeps one entry per Session. Each entry holds its own Runs,
// its Session snapshot, and its own lock, so operations on different
// Sessions never block each other; the index lock protects
// lookup/creation only and is never held while waiting for a Session
// lock. Stored snapshots are internally immutable: they are replaced,
// never mutated, including nested slices, byte buffers, and pointers.
// The Store deep-copies input snapshots before retaining them and
// returns deep copies, so a caller can never corrupt stored state
// through a snapshot it holds, and a later write can never change a
// snapshot already handed out.
//
// Retention is unbounded by default: the Store keeps every admitted
// Run and every published message until the host removes it. There is
// no automatic eviction. A host may delete one idle Session aggregate
// at a time through the optional store.SessionDeleter capability; see
// DeleteSession. Deletion removes the Store's retained references, not
// snapshots or live handles already handed out, and it is not a
// recovery mechanism for a Session whose reservation is stuck after a
// failed cleanup. A SessionID names one conversation lifetime:
// reusing a deleted ID requires host-side quiescence and fencing of
// outstanding requests for the old lifetime; see the execution
// specification.
package memory

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/store"
)

// New returns an in-memory store.Store.
func New() store.Store {
	return &Store{sessions: make(map[string]*sessionEntry)}
}

// Store is the in-memory implementation of store.Store.
//
// Concurrency: the index lock (mu) protects the sessions map only. An
// operation resolves its Session entry under mu, releases mu, and then
// takes that entry's lock; it never holds mu while waiting for an entry
// lock. After acquiring the entry lock it briefly retakes mu to
// confirm the map still points to exactly that entry (see
// lockCurrentEntry): an entry removed while the operation waited is
// reported not_found, never used detached or silently retargeted.
// Entry locks are FIFO and their acquisition honors ctx, so a
// cancelled caller waiting for a busy Session returns promptly without
// mutating anything. All state changes for one Session happen under
// that Session's lock, which is the linearization point of each
// operation: BeginRun admits, CommitRun applies, AbortRun releases,
// and DeleteSession removes, each atomically. Copying, validation, and
// terminal-publication preparation happen outside the entry lock where
// safe; cancellation, identity, reservation, and revision are
// rechecked at the mutation boundary, after the lock is acquired.
type Store struct {
	mu       sync.Mutex
	sessions map[string]*sessionEntry
}

// sessionEntry is one Session aggregate: its stored Session snapshot,
// its stored Runs by RunID, and its lock. A stored snapshot is never
// mutated in place; BeginRun, CommitRun, and AbortRun replace the
// session field with a new snapshot value, and replace the Run value
// in runs on commit. An entry reaches the index only after its first
// Run is admitted, so a published entry always holds a Run. An entry
// may later be removed from the index by DeleteSession; a reference
// selected before removal must pass the lockCurrentEntry identity
// check before it is used, and is never used detached afterwards.
type sessionEntry struct {
	id      string
	lock    *seqLock
	session domain.SessionSnapshot
	runs    map[string]storedRun
}

func newSessionEntry(id string) *sessionEntry {
	return &sessionEntry{id: id, lock: newSeqLock(), runs: make(map[string]storedRun)}
}

// storedRun is one stored Run: its snapshot and the initial transcript
// admitted with it. The initial transcript is frozen: CommitRun must
// preserve it as a prefix of every committed transcript, so the
// recorded user input can never be rewritten or removed. The initial
// transcript shares its backing array with the stored snapshot's
// transcript; neither is ever mutated in place.
type storedRun struct {
	snapshot domain.RunSnapshot
	initial  []domain.Message
}

// seqLock is a FIFO mutual-exclusion lock whose acquisition honors ctx.
// It has no read mode: loads take the same lock, capture the stored
// snapshot value, and deep-copy outside the lock, which is safe because
// stored snapshots are never mutated in place.
type seqLock struct {
	ch      chan struct{}
	waiting atomic.Int32
}

func newSeqLock() *seqLock { return &seqLock{ch: make(chan struct{}, 1)} }

func (l *seqLock) lock(ctx context.Context) error {
	l.waiting.Add(1)
	defer l.waiting.Add(-1)
	select {
	case l.ch <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *seqLock) unlock() { <-l.ch }

// waiters reports how many callers are currently waiting to acquire
// the lock. It exists for tests that must confirm a caller has entered
// the wait path before cancelling it.
func (l *seqLock) waiters() int32 { return l.waiting.Load() }

// beginRunPrePublishHook runs, when set, in BeginRun's fresh-entry
// path after the index lock is acquired and before the cancellation
// recheck and publication. It exists only for tests that must cancel
// exactly at the publication boundary; it is nil in production.
var beginRunPrePublishHook func()

// deleteSessionPreRemoveHook runs, when set, in DeleteSession after
// the index lock is acquired and before the cancellation recheck and
// removal. It exists only for tests that must cancel exactly at the
// removal boundary; it is nil in production. The hook runs while the
// index lock is held, so it must not call back into the Store.
var deleteSessionPreRemoveHook func()

// lockCurrentEntry acquires a selected entry's lock and confirms the
// entry is still current: the sessions map must still point to
// exactly that entry. It is the one shared protocol for every
// existing-entry operation (BeginRun, CommitRun, LoadRun, LoadSession,
// AbortRun, DeleteSession). On success the caller owns entry.lock; on
// error it owns no lock. A stale entry reports not_found; a cancelled
// wait reports the context error. The lock order is entry lock, then
// a brief index lock for the identity check; the index lock is never
// held while waiting for an entry lock.
func (s *Store) lockCurrentEntry(ctx context.Context, entry *sessionEntry) error {
	if err := entry.lock.lock(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	current := s.sessions[entry.id] == entry
	err := ctx.Err()
	s.mu.Unlock()
	if err != nil {
		entry.lock.unlock()
		return err
	}
	if !current {
		entry.lock.unlock()
		return &domain.RunError{
			Code:    domain.ErrorNotFound,
			Message: "store: Session not found",
		}
	}
	return nil
}

// BeginRun reserves a Session for a new Run and records the initial
// Run snapshot. It creates the Session if absent, verifies the AgentID
// binding, rejects an occupied Session with session_busy and a
// duplicate RunID within the same Session with invalid_input, records
// the Created Run, and returns snapshots with the Run revision assigned
// to 1 and CreatedAt set to the reservation time. The supplied revision
// is ignored. The initial snapshot must be a Created Run with a valid
// Run Ref, a Config AgentID, a known failure-history policy, positive
// MaxSteps and Timeout with a non-negative InvocationTimeout, no Steps,
// no terminal Failure, and a transcript starting with the user message;
// every transcript message must belong to this Run and pass
// Message.Validate. No partial mutations on error, and a failed
// admission leaves no empty Session behind: a new entry is prepared
// privately and published into the index only after its first Run is
// admitted, so an entry that reaches the index always holds a Run.
// If the selected entry was removed while waiting for its lock,
// BeginRun reports not_found and does not silently create or retarget
// a replacement.
func (s *Store) BeginRun(ctx context.Context, initial domain.RunSnapshot) (domain.SessionSnapshot, domain.RunSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return domain.SessionSnapshot{}, domain.RunSnapshot{}, err
	}
	if err := validateInitial(initial); err != nil {
		return domain.SessionSnapshot{}, domain.RunSnapshot{}, err
	}
	// Deep-copy outside the lock: the Store never retains an alias to
	// caller input, and never mutates it.
	initial = initial.Clone()
	for {
		entry := s.getEntry(initial.Ref.SessionID)
		if entry != nil {
			if err := s.lockCurrentEntry(ctx, entry); err != nil {
				return domain.SessionSnapshot{}, domain.RunSnapshot{}, err
			}
			session, run, err := s.admit(entry, initial)
			entry.lock.unlock()
			return session, run, err
		}
		// No entry yet: prepare a fresh one privately, admit the Run
		// into it, and publish it atomically. If another caller wins
		// creation meanwhile, discard this entry and use theirs.
		fresh := newSessionEntry(initial.Ref.SessionID)
		if err := fresh.lock.lock(ctx); err != nil {
			return domain.SessionSnapshot{}, domain.RunSnapshot{}, err
		}
		session, run, err := s.admit(fresh, initial)
		if err != nil {
			fresh.lock.unlock()
			return domain.SessionSnapshot{}, domain.RunSnapshot{}, err
		}
		s.mu.Lock()
		if _, ok := s.sessions[initial.Ref.SessionID]; ok {
			s.mu.Unlock()
			fresh.lock.unlock()
			continue
		}
		// Recheck cancellation immediately before publishing: the
		// fresh lock can be acquired even when ctx.Done() is ready,
		// and the caller may have been cancelled while waiting for
		// the index lock. A cancelled publication leaves nothing
		// behind.
		if beginRunPrePublishHook != nil {
			beginRunPrePublishHook()
		}
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			fresh.lock.unlock()
			return domain.SessionSnapshot{}, domain.RunSnapshot{}, err
		}
		s.sessions[initial.Ref.SessionID] = fresh
		s.mu.Unlock()
		fresh.lock.unlock()
		return session, run, nil
	}
}

// validateInitial checks an initial Run snapshot for admission. It is
// pure and runs outside any lock.
func validateInitial(initial domain.RunSnapshot) error {
	if initial.Ref.SessionID == "" || initial.Ref.RunID == "" {
		return &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: BeginRun requires a Run Ref"}
	}
	if initial.Config.AgentID == "" {
		return &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: BeginRun requires a Config AgentID"}
	}
	if initial.Status != domain.RunStatusCreated {
		return &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: BeginRun requires a Created Run"}
	}
	if !initial.Config.FailureHistoryPolicy.Valid() {
		return &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: BeginRun requires a known failure history policy"}
	}
	if initial.Config.Limits.MaxSteps <= 0 || initial.Config.Limits.Timeout <= 0 || initial.Config.Limits.InvocationTimeout < 0 {
		return &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: BeginRun requires positive MaxSteps and Timeout and a non-negative InvocationTimeout"}
	}
	if len(initial.Steps) != 0 {
		return &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: BeginRun requires a Run with no Steps"}
	}
	if initial.Failure != nil {
		return &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: BeginRun requires a Run with no terminal Failure"}
	}
	if len(initial.Transcript) == 0 || initial.Transcript[0].Role != domain.MessageRoleUser {
		return &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: BeginRun requires a transcript starting with the user message"}
	}
	for _, msg := range initial.Transcript {
		if msg.RunID != initial.Ref.RunID {
			return &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: BeginRun transcript message belongs to another Run"}
		}
		if err := msg.Validate(); err != nil {
			return &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: BeginRun transcript message is invalid: " + err.Error()}
		}
	}
	return nil
}

// admit records a validated initial Run in its Session entry. The
// caller must hold the entry lock. It validates the AgentID binding,
// the active reservation, and the RunID uniqueness, then mutates; on
// error it mutates nothing.
func (s *Store) admit(entry *sessionEntry, initial domain.RunSnapshot) (domain.SessionSnapshot, domain.RunSnapshot, error) {
	if entry.session.AgentID != "" && entry.session.AgentID != initial.Config.AgentID {
		return domain.SessionSnapshot{}, domain.RunSnapshot{}, &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: Session AgentID binding mismatch"}
	}
	if entry.session.ActiveRunID != "" {
		return domain.SessionSnapshot{}, domain.RunSnapshot{}, &domain.RunError{Code: domain.ErrorSessionBusy, Message: "store: Session already has an active Run"}
	}
	if _, exists := entry.runs[initial.Ref.RunID]; exists {
		return domain.SessionSnapshot{}, domain.RunSnapshot{}, &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: duplicate RunID within the Session"}
	}
	run := initial
	run.Revision = 1
	run.CreatedAt = time.Now().UTC()
	session := entry.session
	session.ID = initial.Ref.SessionID
	session.AgentID = initial.Config.AgentID
	session.ActiveRunID = initial.Ref.RunID
	entry.session = session
	entry.runs[initial.Ref.RunID] = storedRun{snapshot: run, initial: initial.Transcript}
	return session.Clone(), run.Clone(), nil
}

// CommitRun applies one revision-checked atomic commit and returns the
// stored Run snapshot afterwards. It checks identity, the active
// reservation, the expected Run revision, that the committed RunConfig
// equals the frozen one recorded at admission, and that the committed
// transcript preserves the admitted initial transcript prefix; a
// mismatch rejects the commit with a storage error, as does a commit to
// an already terminal Run or a Run without an active reservation. It
// deep-copies the supplied complete next snapshot and increments the
// Run revision; a terminal commit also publishes history and releases
// the reservation atomically, using store.TerminalHistory for the
// publication rules. The terminal publication is prepared from the
// private next snapshot before the Session lock is acquired, so the
// O(transcript) validation and copy do not block other operations on
// the Session; a preparation error is reported only after the state
// checks, so a stale revision or other state error takes precedence.
// No partial commits on error. The Store does not validate the
// engine's lifecycle transitions; that is the engine's job. If the
// selected entry was removed while waiting for its lock, CommitRun
// reports not_found and commits nothing.
func (s *Store) CommitRun(ctx context.Context, change store.Commit) (domain.RunSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return domain.RunSnapshot{}, err
	}
	if change.Next.Ref.SessionID == "" || change.Next.Ref.RunID == "" {
		return domain.RunSnapshot{}, &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: CommitRun requires a Run Ref"}
	}
	if !change.Next.Status.Valid() {
		return domain.RunSnapshot{}, &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: CommitRun requires a known Run status"}
	}
	// Deep-copy outside the lock: the Store never retains an alias to
	// caller input, and never mutates it.
	next := change.Next.Clone()
	entry := s.getEntry(change.Next.Ref.SessionID)
	if entry == nil {
		return domain.RunSnapshot{}, &domain.RunError{Code: domain.ErrorNotFound, Message: "store: Session not found"}
	}
	// Precompute the terminal publication from the private next
	// snapshot before acquiring the entry lock: TerminalHistory reads
	// only the Run, so the O(transcript) validation and copy do not
	// block other operations on the Session.
	var published []domain.Message
	var notice *domain.RunFailureNotice
	var prepErr error
	if next.Status.IsTerminal() {
		published, notice, prepErr = store.TerminalHistory(next)
	}
	if err := s.lockCurrentEntry(ctx, entry); err != nil {
		return domain.RunSnapshot{}, err
	}
	defer entry.lock.unlock()
	return s.commit(entry, change.ExpectedRunRevision, next, published, notice, prepErr)
}

// commit applies a copied next snapshot to its Session entry. The
// caller must hold the entry lock. It rechecks identity, reservation,
// revision, the frozen RunConfig, and the admitted initial transcript
// prefix at the mutation boundary, then mutates; on error it mutates
// nothing. A terminal-publication preparation error is reported only
// after those state checks, so a stale revision or other state error
// takes precedence.
func (s *Store) commit(entry *sessionEntry, expected uint64, next domain.RunSnapshot, published []domain.Message, notice *domain.RunFailureNotice, prepErr error) (domain.RunSnapshot, error) {
	stored, exists := entry.runs[next.Ref.RunID]
	if !exists {
		return domain.RunSnapshot{}, &domain.RunError{Code: domain.ErrorNotFound, Message: "store: Run not found"}
	}
	if stored.snapshot.Status.IsTerminal() {
		return domain.RunSnapshot{}, &domain.RunError{Code: domain.ErrorStorage, Message: "store: Run is already terminal"}
	}
	if entry.session.ActiveRunID != next.Ref.RunID {
		return domain.RunSnapshot{}, &domain.RunError{Code: domain.ErrorStorage, Message: "store: no active reservation for this Run"}
	}
	if expected != stored.snapshot.Revision {
		return domain.RunSnapshot{}, &domain.RunError{Code: domain.ErrorStorage, Message: "store: Run revision mismatch"}
	}
	if !configsEqual(next.Config, stored.snapshot.Config) {
		return domain.RunSnapshot{}, &domain.RunError{Code: domain.ErrorStorage, Message: "store: RunConfig is frozen and must not change"}
	}
	if !hasInitialPrefix(stored.initial, next.Transcript) {
		return domain.RunSnapshot{}, &domain.RunError{Code: domain.ErrorStorage, Message: "store: CommitRun must preserve the admitted input"}
	}
	if next.Status.IsTerminal() && prepErr != nil {
		return domain.RunSnapshot{}, prepErr
	}
	committed := next
	committed.Revision = stored.snapshot.Revision + 1
	if committed.Status.IsTerminal() {
		session := entry.session
		session.History = appendPublished(session.History, published)
		if notice != nil {
			session.FailureNotices = appendNotice(session.FailureNotices, *notice)
		}
		session.ActiveRunID = ""
		entry.session = session
	}
	entry.runs[next.Ref.RunID] = storedRun{snapshot: committed, initial: stored.initial}
	return committed.Clone(), nil
}

// hasInitialPrefix reports whether transcript starts with the admitted
// initial transcript, message for message. A Run's transcript only
// grows by appending; the recorded input is never rewritten or
// removed.
func hasInitialPrefix(initial, transcript []domain.Message) bool {
	if len(transcript) < len(initial) {
		return false
	}
	for i := range initial {
		if !messagesEqual(initial[i], transcript[i]) {
			return false
		}
	}
	return true
}

// messagesEqual reports whether two messages are the same recorded
// message: the same ID, Run, role, text, step, calls, and result,
// including a tool result's failure. A nil tool result differs from a
// present one; nil and empty tool calls are equal when both have none.
func messagesEqual(a, b domain.Message) bool {
	if a.ID != b.ID || a.RunID != b.RunID || a.Role != b.Role || a.Text != b.Text || a.ModelStepID != b.ModelStepID {
		return false
	}
	if len(a.ToolCalls) != len(b.ToolCalls) {
		return false
	}
	for i := range a.ToolCalls {
		if a.ToolCalls[i].ID != b.ToolCalls[i].ID || a.ToolCalls[i].Name != b.ToolCalls[i].Name || a.ToolCalls[i].Arguments != b.ToolCalls[i].Arguments {
			return false
		}
	}
	if (a.ToolResult == nil) != (b.ToolResult == nil) {
		return false
	}
	if a.ToolResult != nil {
		ar, br := a.ToolResult, b.ToolResult
		if ar.ModelStepID != br.ModelStepID || ar.CallID != br.CallID || ar.Text != br.Text {
			return false
		}
		if (ar.Failure == nil) != (br.Failure == nil) {
			return false
		}
		if ar.Failure != nil {
			af, bf := ar.Failure, br.Failure
			if af.Code != bf.Code || af.Message != bf.Message || af.Ref != bf.Ref || af.StepID != bf.StepID || af.ToolCallID != bf.ToolCallID {
				return false
			}
		}
	}
	return true
}

// configsEqual reports whether two RunConfigs are the same frozen
// configuration. Tool schemas compare by bytes, so nil and empty
// schemas are equal; field order in Tools matters.
func configsEqual(a, b domain.RunConfig) bool {
	if a.AgentID != b.AgentID || a.Instructions != b.Instructions || a.ModelRef != b.ModelRef || a.Limits != b.Limits || a.FailureHistoryPolicy != b.FailureHistoryPolicy {
		return false
	}
	if len(a.Tools) != len(b.Tools) {
		return false
	}
	for i := range a.Tools {
		if a.Tools[i].Name != b.Tools[i].Name || a.Tools[i].Description != b.Tools[i].Description || !bytes.Equal(a.Tools[i].InputSchema, b.Tools[i].InputSchema) {
			return false
		}
	}
	return true
}

// appendPublished returns a new history with the published messages
// appended, without mutating the stored history's backing array.
func appendPublished(history []domain.Message, published []domain.Message) []domain.Message {
	if len(published) == 0 {
		return history
	}
	next := make([]domain.Message, 0, len(history)+len(published))
	next = append(next, history...)
	next = append(next, published...)
	return next
}

// appendNotice returns a new notice list with the notice appended,
// without mutating the stored list's backing array.
func appendNotice(notices []domain.RunFailureNotice, notice domain.RunFailureNotice) []domain.RunFailureNotice {
	next := make([]domain.RunFailureNotice, 0, len(notices)+1)
	next = append(next, notices...)
	next = append(next, notice)
	return next
}

// LoadRun returns a copy of the stored snapshot of a Run. If the
// selected entry was removed while waiting for its lock, LoadRun
// reports not_found and returns no snapshot.
func (s *Store) LoadRun(ctx context.Context, ref domain.RunRef) (domain.RunSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return domain.RunSnapshot{}, err
	}
	if ref.SessionID == "" || ref.RunID == "" {
		return domain.RunSnapshot{}, &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: LoadRun requires a Run Ref"}
	}
	entry := s.getEntry(ref.SessionID)
	if entry == nil {
		return domain.RunSnapshot{}, &domain.RunError{Code: domain.ErrorNotFound, Message: "store: Session not found"}
	}
	if err := s.lockCurrentEntry(ctx, entry); err != nil {
		return domain.RunSnapshot{}, err
	}
	stored, exists := entry.runs[ref.RunID]
	entry.lock.unlock()
	if !exists {
		return domain.RunSnapshot{}, &domain.RunError{Code: domain.ErrorNotFound, Message: "store: Run not found"}
	}
	// The stored snapshot is never mutated in place, so deep-copying
	// outside the lock is safe.
	return stored.snapshot.Clone(), nil
}

// LoadSession returns a copy of the stored snapshot of a Session. If
// the selected entry was removed while waiting for its lock,
// LoadSession reports not_found and returns no snapshot.
func (s *Store) LoadSession(ctx context.Context, sessionID string) (domain.SessionSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return domain.SessionSnapshot{}, err
	}
	if sessionID == "" {
		return domain.SessionSnapshot{}, &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: LoadSession requires a Session ID"}
	}
	entry := s.getEntry(sessionID)
	if entry == nil {
		return domain.SessionSnapshot{}, &domain.RunError{Code: domain.ErrorNotFound, Message: "store: Session not found"}
	}
	if err := s.lockCurrentEntry(ctx, entry); err != nil {
		return domain.SessionSnapshot{}, err
	}
	stored := entry.session
	entry.lock.unlock()
	// The stored snapshot is never mutated in place, so deep-copying
	// outside the lock is safe.
	return stored.Clone(), nil
}

// AbortRun releases the Session reservation of a Run without a
// terminal commit, for example when the engine cannot commit the
// terminal state. It must not invent a terminal outcome. AbortRun is
// idempotent: a second call after the reservation is already released
// succeeds with no effect. It is owner-checked: if the Session
// reservation belongs to another Run, it fails with a storage error.
// It never publishes history and does not delete recorded evidence:
// the Run keeps its last committed state. If the selected entry was
// removed while waiting for its lock, AbortRun reports not_found and
// releases nothing.
func (s *Store) AbortRun(ctx context.Context, ref domain.RunRef) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ref.SessionID == "" || ref.RunID == "" {
		return &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: AbortRun requires a Run Ref"}
	}
	entry := s.getEntry(ref.SessionID)
	if entry == nil {
		return &domain.RunError{Code: domain.ErrorNotFound, Message: "store: Session not found"}
	}
	if err := s.lockCurrentEntry(ctx, entry); err != nil {
		return err
	}
	defer entry.lock.unlock()
	if _, exists := entry.runs[ref.RunID]; !exists {
		return &domain.RunError{Code: domain.ErrorNotFound, Message: "store: Run not found"}
	}
	if entry.session.ActiveRunID != "" && entry.session.ActiveRunID != ref.RunID {
		return &domain.RunError{Code: domain.ErrorStorage, Message: "store: Session reservation owned by another Run"}
	}
	if entry.session.ActiveRunID == ref.RunID {
		session := entry.session
		session.ActiveRunID = ""
		entry.session = session
	}
	return nil
}

// DeleteSession atomically removes one idle Session aggregate: its
// Session record, history, failure notices and all Run records. It
// does not individually mutate stored snapshots; the detached entry
// becomes collectible when outstanding references are released. A
// missing Session, or an entry already removed while waiting, is
// idempotent success (nil) and never deletes a replacement. An empty
// ID is invalid_input. A nonempty active reservation, including one
// left held by a failed exceptional cleanup, reports session_busy and
// mutates nothing. Cancellation observed before the operation
// linearizes reports the context error without mutation; cancellation
// after a successful removal cannot roll it back. Previously returned
// immutable snapshots and live terminal handles remain usable; later
// Store lookups report not_found unless the ID has since been
// recreated.
func (s *Store) DeleteSession(ctx context.Context, sessionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if sessionID == "" {
		return &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: DeleteSession requires a Session ID"}
	}
	entry := s.getEntry(sessionID)
	if entry == nil {
		// Absent at initial lookup: idempotent, but check context
		// before reporting success for an absence observed while
		// cancelled.
		if err := ctx.Err(); err != nil {
			return err
		}
		return nil
	}
	if err := s.lockCurrentEntry(ctx, entry); err != nil {
		// Only the stale-entry outcome is idempotent here: the
		// entry was already removed. Cancellation and other errors
		// propagate.
		var runErr *domain.RunError
		if errors.As(err, &runErr) && runErr.Code == domain.ErrorNotFound {
			return nil
		}
		return err
	}
	defer entry.lock.unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if entry.session.ActiveRunID != "" {
		return &domain.RunError{Code: domain.ErrorSessionBusy, Message: "store: Session has an active Run"}
	}
	s.mu.Lock()
	// Recheck cancellation immediately before mutation: the entry
	// lock can be acquired even when ctx.Done() is ready, and the
	// caller may have been cancelled while waiting for the index
	// lock. A cancelled removal leaves everything behind.
	if deleteSessionPreRemoveHook != nil {
		deleteSessionPreRemoveHook()
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return err
	}
	delete(s.sessions, sessionID)
	s.mu.Unlock()
	return nil
}

// getEntry returns the Session entry for a Session ID, or nil when
// there is none. It holds the index lock only for the lookup.
func (s *Store) getEntry(sessionID string) *sessionEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[sessionID]
}
