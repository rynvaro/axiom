# Proposal 0005 — Optional session deletion and safe Store lifecycle

[Issue #48](https://github.com/rynvaro/axiom/issues/48) · [Reviewed design](https://github.com/rynvaro/axiom/issues/48#issuecomment-7415953490) · [Maintainer direction](https://github.com/rynvaro/axiom/issues/48#issuecomment-7416047673)

**Status: Implemented.** Accepted by the maintainer in [Issue #48](https://github.com/rynvaro/axiom/issues/48#issuecomment-7416461073). The design direction was agreed in #48; this document specifies the public contract. Source implementation is recorded in #52; see the implementation evidence in §6.

## 1. Context and decision criteria

Axiom is a production-oriented, embeddable Kernel. Limit feature scope, not correctness. Eliminate complexity through design rather than adding code to manage complexity that could have been avoided.

Evidence baseline: main at `de15d07`; the Store implementation is unchanged at `e58834b`. The required Store port has five operations, but no removal operation. The built-in memory Store retains every admitted Run and published Session history for its lifetime. A long-lived application sharing a Store cannot reclaim an individual completed session. Separate per-session stores can be useful but are not a universal alternative.

The objective is atomic removal of an idle Session aggregate, with explicit identity and concurrency semantics. Preserve the execution loop, required Store interface, independent-session concurrency and cancellable waits. The application owns admission, retention, authorization and expiration policy.

## 2. Public contract

Add one optional interface to package `store`:

```go
type SessionDeleter interface {
    DeleteSession(ctx context.Context, sessionID string) error
}
```

A supporting Store implements it in addition to the unchanged required `store.Store`. The built-in `*memory.Store` implements both. Keep `memory.New() store.Store` unchanged; an application may discover support through a type assertion:

```go
s := memory.New()
if deleter, ok := s.(store.SessionDeleter); ok {
    err := deleter.DeleteSession(ctx, sessionID)
    // Handle err.
}
```

No new Kernel method, configuration, dependency, automatic deletion policy or requirement on custom Store implementations.

DeleteSession atomically removes one idle Session aggregate: the Session record and its history, failure notices and all associated Run records. It does not individually mutate stored snapshots. Its outcomes are:

| Condition | Result |
| --- | --- |
| Context already ended, or cancellation observed before the operation linearizes | Context error; no mutation |
| Empty session ID | `domain.ErrorInvalidInput` |
| Session absent at initial lookup | nil (idempotent no-op) |
| Selected entry already removed while waiting | nil (idempotent no-op; never delete its replacement) |
| Current entry has a nonempty active reservation | `domain.ErrorSessionBusy`; no mutation |
| Current entry is idle | Atomic removal; nil |

Use existing safe typed error categories; clarify the existing ErrorSessionBusy GoDoc to include deletion of a reserved Session. Preserve existing input/context checks. Cancellation is cooperative: check before mutation at the deletion boundary, and do not turn a successful removal into a context error if cancellation occurs afterwards. The contract does not promise atomicity between the context's cancellation instant and a map mutation. A cancelled no-op must not silently report success if cancellation was observed at its decision boundary.

A failed exceptional AbortRun cleanup that leaves a reservation held remains busy. Deletion is not a force-abort, reservation repair or recovery mechanism. Once a terminal commit or successful AbortRun releases the reservation, deletion may proceed. It need not wait for live handle resolution: Wait and terminal event publication use the independently owned execution snapshot, not a subsequent Store read. GetRun and Store lookups after deletion report not_found unless the ID/Run has since been recreated. Previously returned immutable/independently owned snapshots and live handles remain usable. Deletion removes the Store's retained references, not every external copy; it does not guarantee immediate GC, secure erasure or physical deletion from backups.

## 3. Identity and host responsibility

Treat SessionID as the identity of a conversation lifetime, not a reusable user ID, display label or conversation slot. A host using deletion MUST prevent old lifecycle requests from targeting a new lifetime. Prefer a fresh, non-reused SessionID when starting a new conversation, closing the old lifecycle's admission and draining/fencing its outstanding requests before deletion. RunID remains unique within a Session lifetime. The Store does not allocate IDs or authorize requests.

Preserve BeginRun's implicit creation rule: when an ID is absent, a new Run may create a Session, including deliberate reuse of a deleted ID. No tombstone or permanent ID reservation is introduced. Reuse is valid only with host-side quiescence/fencing of old requests, including delayed BeginRun and DeleteSession as well as CommitRun and AbortRun. A late BeginRun can recreate an absent ID; a delayed deletion first selecting a replacement can delete it if idle. A RunRef and revision can coincide across reused lifetimes. The Store cannot distinguish an old intent from a new request if the identifiers are identical and first presented after recreation. Do not claim unconditional cross-generation safety.

Separately, the Store MUST prevent operations that already selected an old entry from acting on detached state or transparently retargeting a replacement. This is enforceable without new public identity fields. A selected entry is a private object identity, not a generation exposed to callers.

## 4. Memory Store design

### 4.1 Shared existing-entry lock protocol

Keep the typed sessions map, existing index mutex and context-aware per-entry seqLock. Membership and pointer identity in the map are the liveness authority. No duplicated alive/deleted flag, reference count, generation or additional lock type.

An operation looks up an entry under the index mutex and releases that mutex before waiting on the entry lock. After acquiring the selected entry's lock, it briefly reacquires the index mutex to check that the map still points to exactly that entry, and checks context again. On success it owns the entry lock; on failure it owns no lock.

Illustrative private helper (the exact name and error organization are implementation choices):

```go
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
            Code: domain.ErrorNotFound,
            Message: "store: Session not found",
        }
    }
    return nil
}
```

Use one shared protocol for BeginRun (existing-entry path), CommitRun, LoadRun, LoadSession, AbortRun and DeleteSession. Keep initial lookup distinct: BeginRun distinguishes initial absence from a stale selected entry, and CommitRun retains terminal-history preparation outside the entry lock. Preserve existing validation, cancellation checks at mutation boundaries, revision/owner checks, snapshot copying and error precedence except for the specified stale-entry outcome. Do not introduce a generic locking framework.

Lock order is entry lock -> short index mutex whenever both are held. Never wait on an entry lock while holding the index mutex. Do not hold the index mutex across history preparation, snapshot copying, external I/O or a session wait. Once a current entry is locked and validated, it cannot be detached by another operation until its lock is released: removal follows the same protocol.

Fresh BeginRun continues to prepare and admit a private entry and atomically publish it under the index mutex, with the existing cancellation recheck and conflict handling. A conflict before selection of an existing entry may retry discovery as today. Once an existing entry has been selected, do not retry a stale result against a new entry.

### 4.2 Deletion

1. Check context and nonempty ID, look up the entry. If absent, check context and return nil.
2. Acquire the selected entry through the shared current-entry protocol. If it became detached, report nil (only for that specific stale-entry outcome); propagate cancellation or other errors.
3. Under the entry lock, check context and reject a nonempty ActiveRunID.
4. Under the entry lock acquire the index mutex, check context immediately before mutation, remove the selected entry from the map, release both locks and return nil. Current identity is protected by the entry lock plus the shared removal protocol. The map removal is the successful deletion linearization point.

Do not clear the detached object's maps or mutate snapshots in place. It becomes collectible when outstanding references are released. The index mutex is not held while waiting for the entry lock, and unrelated Sessions retain independent progress.

### 4.3 Concurrent outcomes

The following table describes operations that already selected the same entry. Existing validation and owner/revision checks still apply.

| Operation | Operation linearizes before deletion | Selected entry is removed first |
| --- | --- | --- |
| BeginRun | Admits and reserves; deletion fails busy while reserved | not_found; no silent recreation or retarget |
| CommitRun | Ordinary atomic commit; terminal commit may permit deletion next | not_found; no detached commit |
| AbortRun | Owner-checked release; may permit deletion next | not_found; no release of a replacement reservation |
| LoadRun / LoadSession | Captures immutable snapshot; copying may finish after deletion | not_found; no detached read |
| DeleteSession | Removes idle entry | nil; already removed, does not delete replacement |

A read linearizes when it captures the current immutable snapshot under the validated entry lock. A stale-entry rejection linearizes at the identity check; the operation is tied to its originally selected entry, not whichever object now has the same ID. An initially absent delete linearizes at its absence observation. Two deletes selecting the same entry are idempotent even if a replacement appears between them. A successful deletion is not a promise that the ID remains absent forever. An initially absent BeginRun can create a fresh entry under the existing publication rule.

A busy delete is not a wait-for-Run-completion operation. It may wait for the entry lock, but must reject a reservation that is still present when it makes its decision. A racing terminal commit or successful AbortRun may release that reservation first. Exceptional cleanup failure does not bypass the busy check. Operations already linearized may return their successful result even if deletion occurs before the caller receives it. Start's existing host-facing Store error mapping preserves not_found for a stale admission; a host must not blindly retry closed lifecycle requests.

## 5. Alternatives and trade-offs

- Extend required Store: unnecessarily breaks custom implementations. Reject.
- Host-only retention via a Store per Session: useful in some hosts, does not address shared Store use. Retain as an application option.
- Direct map removal without entry validation: permits detached operations. Reject.
- Hold the index mutex across all session access: sacrifices independent-session concurrency and cancellable session waits. Reject.
- Replace typed map with sync.Map: no measured bottleneck or correctness benefit for this design; would broaden publication/cancellation changes. Defer, not a performance claim.
- Add liveness flags, reference counts, generations or tombstones: duplicate state or new identity/retention machinery without a demonstrated need. Reject for this scope. If an application must support overlapping reuse of identical identities, revisit the public identity contract separately.
- Add Kernel TTL, eviction or force-deletion logic: application policy or recovery concerns, not this primitive. Reject.

The selected mechanism preserves valid capabilities and avoids additional lifecycle state; its trade-off is a short index identity check for existing-entry operations and an explicit host obligation at the lifecycle boundary.

## 6. Implementation and verification (after acceptance)

Use one scoped implementation issue and PR. Add optional interface/GoDoc, memory Store implementation and shared private helper, with focused tests. Preserve required Store and Kernel behavior; update relevant GoDoc, memory package retention comments and paired EN/ZH normative documentation (including deletion, retention and identity limitations); mark this Proposal Implemented only with implementation evidence.

Deterministic verification, using package-local tests for private entry/lock invariants and public tests for capability and Kernel behavior:

- Idle deletion removes all Run records, history and failure notices; missing/repeated deletion is idempotent; empty ID is invalid; unrelated Sessions unaffected. Verify capability assertion without changing memory.New or required Store.
- Busy deletion leaves state unchanged; terminal commit and successful AbortRun permit deletion; a failed cleanup reservation remains busy. Verify a live terminal handle and Wait after persisted state is removed, including deletion between terminal commit and resolution where practicable with controlled public test gates.
- Exercise all existing-entry methods and concurrent deletion when a selected entry becomes stale, with and without a replacement. Verify no detached writes, stale reads, silent retarget or modification of a replacement. Use existing package-local lock/entry access for deterministic helper tests and operation-boundary tests. Do not bypass production validation or add a new framework merely to manufacture a race.
- Exercise opposite ordering: valid admission blocks deletion while reserved, terminal commit/release permits it, and a valid captured read can return an independently owned snapshot after deletion. Verify deep-copy and immutable snapshot guarantees.
- Context cancellation while waiting and at deletion/publication boundaries causes no mutation; no global index mutex held across a session wait. Cover simultaneous fresh admissions and deletion/creation races, same-entry concurrent deletion, fresh-ID lifecycle and deliberate ID reuse after quiescence.
- Do not assert that a delayed request with identical reused identifiers first presented after recreation can be distinguished by the Store. Test and document the supported identity boundary instead.
- Preserve admission/commit/abort semantics, existing custom Store compatibility and unrelated examples. Run required ADR 0001 local gofmt/vet/test/race/build and offline Calculator verification; record actual results and full failure output. No sleeps as correctness assertions, no network credentials or CI workflow.

### Implementation evidence

- `store.SessionDeleter` is declared in `store/store.go`; `DeleteSession` and the shared `lockCurrentEntry` helper are in `store/memory/memory.go`; `domain/errors.go` documents the busy case for deletion, and the memory package retention comment no longer claims there is no deletion. The English and Simplified Chinese specifications (§2 and §7) document the capability, the identity limitation and the host quiescence/fencing obligation.
- Deterministic package-local tests in `store/memory/memory_delete_test.go` cover idle removal, idempotent missing/repeated deletion, empty ID, busy deletion including a stuck reservation after failed cleanup, terminal commit and successful AbortRun enabling deletion, cancellation while waiting and at the removal boundary, stale selected-entry operations for all five existing-entry methods with and without a replacement, simultaneous deletes, no index lock held across a session wait, valid read capture before deletion, fresh admission/publication races, fresh-ID lifecycle and deliberate same-ID reuse after quiescence. Public Kernel tests in `tests/integration/kernel/store_deletion_test.go` cover deletion after completion, busy deletion during a Run, Wait resolving from the live handle after persisted state is removed between terminal commit and resolution, and busy deletion after failed cleanup. No test asserts that a delayed request with identical reused identifiers first presented after recreation can be distinguished.
- ADR 0001 verification reports clean gofmt, vet, test, race and build results on Go 1.26.11 and Go 1.27.4, with 325 top-level tests and 618 including subtests, 0 failures, plus normal and `GOPROXY=off` Calculator verification, both printing `final: 12 + 30 = 42.` These are contributor-reported local results, not an independent test rerun by the reviewer.
- One test-only hook, `deleteSessionPreRemoveHook`, mirrors the existing `beginRunPrePublishHook` for the removal-boundary cancellation test; it is nil in production, runs while the index lock is held, and must not call back into the Store.
- The implementation adds no third-party dependency, new event type or signature change; `memory.New()` is unchanged and custom Stores are unaffected, since the capability is discovered by type assertion. The required Store and Kernel APIs are unchanged.

## 7. Decision and exclusions

The design is grounded in #48 and the accepted direction linked above; acceptance of this Proposal is separate from source implementation. Independent of #46, #50 and #33. No durable Store implementation, distributed coordination, checkpoint/recovery, history compaction, automatic eviction, TTL scheduling, force deletion, authorization service, new public identity fields or changes to required Store/Kernel APIs.

References: [Store port](../../store/store.go), [Memory Store](../../store/memory/memory.go), [domain errors](../../domain/errors.go), [Kernel](../../kernel.go), [execution specification](../spec.md), [AGENTS.md](../../AGENTS.md), [CONTRIBUTING.md](../../CONTRIBUTING.md).
