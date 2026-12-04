package store

import (
	"context"

	"github.com/rynvaro/axiom/domain"
)

// Commit is one atomic store write of Run and Session state. The store
// applies it only when the stored Run revision matches
// ExpectedRunRevision; see Store.
type Commit struct {
	// ExpectedRunRevision is the Run revision the commit was computed
	// against. A mismatch rejects the commit.
	ExpectedRunRevision uint64
	// Next is the Run snapshot to store. The Store deep-copies it before
	// retaining it and never mutates the caller's snapshot; the caller
	// may reuse its original after the call. See Store.CommitRun.
	Next domain.RunSnapshot
}

// Store is the persistence port for Sessions and Runs. All writes are
// atomic: a commit applies the Run and Session changes together or not
// at all, with no partial mutations on error. Only CommitRun is
// revision-checked: it applies only when the stored Run revision
// matches ExpectedRunRevision; see Store.
// The in-memory implementation is issue #5; durable transaction
// semantics are deferred.
//
// Store implementations must return deep copies of snapshots: mutable
// slices, byte buffers, and pointer fields must never be shared with
// stored state or with a previously returned snapshot. The built-in implementation copies snapshots with the exported
// domain.Clone methods; external implementers owe the same copy contract
// themselves.
//
// The same rule applies to input snapshots: a Store deep-copies
// BeginRun's initial snapshot and CommitRun's change.Next before
// retaining them, and never mutates caller input; the caller may reuse
// its original after the call. Returned snapshots are independently
// owned by the caller.
//
// The Run revision changes on each commit; the Session has no revision.
type Store interface {
	// BeginRun is one atomic operation: create the Session if absent,
	// verify the AgentID binding, reject an occupied Session or a
	// duplicate RunID within the same Session, record the Created Run (including the user
	// message), reserve the Session by RunID, and return snapshots with an assigned Run revision. No partial mutations on error. The initial
	// snapshot must be a Created Run with a valid Run Ref, a Config
	// AgentID, a known failure-history policy, positive MaxSteps and
	// Timeout with a non-negative InvocationTimeout, no Steps, no
	// terminal Failure, and a transcript starting with the user message;
	// every transcript message must belong to this Run and pass
	// Message.Validate. A shared Store
	// must coordinate all callers, including multiple engine instances.
	// Different Sessions may execute concurrently. The Store deep-copies
	// initial before retaining it and never mutates it; the caller may
	// reuse its original after the call.
	BeginRun(ctx context.Context, initial domain.RunSnapshot) (domain.SessionSnapshot, domain.RunSnapshot, error)
	// CommitRun applies one revision-checked atomic commit and returns
	// the stored Run snapshot afterwards. It checks identity, the
	// active reservation, the expected Run revision, that the
	// committed RunConfig equals the frozen one recorded at admission,
	// and that the committed transcript preserves the admitted initial
	// transcript prefix; a mismatch rejects the commit with a storage
	// error. It deep-copies the supplied
	// complete next snapshot before retaining it, never mutates the
	// caller's snapshot, and increments the Run revision; the caller may
	// reuse its original after the call. A terminal commit also releases
	// the reservation atomically. Terminal
	// publication happens in the same transaction: on Completed the
	// entire validated transcript is appended to Session history, and
	// on Failed or Cancelled the frozen failure history policy is
	// applied. No partial commits on error. CommitRun covers
	// intermediate transitions too: the engine commits Created to
	// Running before emitting run.started or invoking anything
	// external, and commits Created to Cancelled directly when a Run
	// is cancelled before it starts. A failed Running commit is a
	// storage failure and must not initiate external work.
	//
	// If a terminal commit itself fails, the handle still resolves
	// with Failed and a storage_error, and no authoritative final
	// output; LoadRun may show the last successfully stored
	// nonterminal snapshot. This is an explicit exception to the
	// normal terminal-commit and terminal-event invariant.
	CommitRun(ctx context.Context, change Commit) (domain.RunSnapshot, error)
	// LoadRun returns the stored snapshot of a Run.
	LoadRun(ctx context.Context, ref domain.RunRef) (domain.RunSnapshot, error)
	// LoadSession returns the stored snapshot of a Session.
	LoadSession(ctx context.Context, sessionID string) (domain.SessionSnapshot, error)
	// AbortRun releases the Session reservation of a Run without a
	// terminal commit, for example when the engine cannot commit the
	// terminal state. It must not invent a terminal outcome. AbortRun
	// is attempted with a fresh bounded cleanup context, not the
	// already cancelled Run context. It is idempotent and
	// owner-checked: it releases only that Run's reservation, never
	// publishes history, and does not delete recorded evidence. If
	// cleanup fails, AbortRun reports the error and the Session stays
	// unavailable until host intervention, rather than risking two
	// writers.
	AbortRun(ctx context.Context, ref domain.RunRef) error
}

// SessionDeleter is an optional capability a Store may implement in
// addition to the required Store interface: atomically remove one idle
// Session aggregate (its Session record, history, failure notices and
// all Run records). It is deliberately not part of Store, so existing
// custom Stores keep working without it; a host discovers support
// with a type assertion and decides retention, authorization and
// deletion timing itself. There is no Kernel method, scheduler,
// automatic eviction or TTL.
//
// DeleteSession removes the aggregate only while the Session is idle:
// a nonempty active reservation, including one left held by a failed
// exceptional cleanup, reports session_busy and mutates nothing. A
// missing Session, or an entry already removed while waiting, is
// idempotent success (nil). A stale operation that already selected
// an entry never acts on detached state or retargets a replacement.
// Previously returned immutable snapshots and live terminal handles
// remain usable after deletion; later Store lookups report not_found
// unless the ID has since been recreated. A SessionID names one
// conversation lifetime: reusing a deleted ID is valid only with
// host-side quiescence and fencing of outstanding requests for the
// old lifetime, because identical references first presented after
// recreation cannot be distinguished. See Proposal 0005 and the
// execution specification for the full contract.
type SessionDeleter interface {
	// DeleteSession atomically removes one idle Session aggregate.
	// See SessionDeleter for the outcome table and identity rules.
	DeleteSession(ctx context.Context, sessionID string) error
}
