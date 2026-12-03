# Proposal 0003 — Explicit model protocol error signal

[Issue #34](https://github.com/rynvaro/axiom/issues/34) · [A1 adapter integration](https://github.com/rynvaro/axiom/issues/30)

**Status: Implemented.** The maintainer accepted the design in [Issue #34](https://github.com/rynvaro/axiom/issues/34#issuecomment-7383336290) following the [PR #35 review](https://github.com/rynvaro/axiom/pull/35#pullrequestreview-6172932408). The scoped implementation in [Issue #36](https://github.com/rynvaro/axiom/issues/36) and [PR #37](https://github.com/rynvaro/axiom/pull/37) adds the sentinel and engine classification described below. A1 adapter integration (#30) remains separate.

## 1. Context and decision criteria

Axiom is a production-oriented, embeddable Kernel. Limit feature scope, not correctness. Eliminate complexity through design rather than adding code to manage avoidable complexity.

Evidence baseline: main at `b5fed7e865c1fd6c828a67fd427b1efd3340faff` after A0 (#26 / #27) and the test organization change (#28 / #29). A1 (#30) exposes a concrete gap: a provider adapter may detect malformed JSON, inconsistent tool-call indices or IDs, an unknown finish reason, or invalid stream termination before it can produce a valid normalized model.Event. The Kernel does not observe provider wire data. The [A1 review](https://github.com/rynvaro/axiom/issues/30#issuecomment-7382741534) and [proposal review](https://github.com/rynvaro/axiom/issues/34#issuecomment-7383114103) confirm the existing classification paths.

The objective is one provider-neutral signal that preserves the distinction between a provider/transport failure and a model-protocol violation without forwarding arbitrary adapter diagnostics, adding an event kind, or coupling the Kernel to provider-specific representations.

## 2. Contract before implementation

The Model and Stream interfaces already return errors:

```go
type Model interface {
    Stream(ctx context.Context, req Request) (Stream, error)
}

type Stream interface {
    Next(ctx context.Context) (Event, error)
    Close() error
}
```

These signatures are unchanged by the proposal. A non-nil Next error carries no usable event. The engine owns normalized response validation, state transitions, accounting, and safe terminal outcomes.

In [internal/execution/run_model.go](../../internal/execution/run_model.go):

- `modelRound` handles an error from Model.Stream. It counts the attempted invocation with no usable usage, checks Run context and invocation deadline precedence, then produces a fixed model_error.
- `consumeModel` handles an error from Stream.Next. It counts the attempt with no usable usage, applies Run/invocation context precedence, recognizes premature io.EOF as protocol_error, and otherwise produces a fixed model_error.
- Existing engine validation of normalized events, finish reasons, Usage and assistant responses already produces protocol_error for invalid data. It remains necessary even when adapters can report their own protocol violations.
- A returned domain.RunError does not automatically preserve its category; arbitrary adapter error details do not reach the host.

## 3. Proposed mechanism

Add one exported sentinel to the existing model package, with only a standard-library dependency:

```go
// ErrProtocol reports a model-protocol violation detected by an adapter.
// An error matching ErrProtocol from Model.Stream or Stream.Next is
// classified as a protocol error unless context termination takes precedence.
var ErrProtocol = errors.New("model protocol error")
```

The precise GoDoc must describe the boundary consistently with the specification. Adapters may return the sentinel directly or wrap it with a safe local diagnosis using %w; callers classify it with errors.Is. No new type, method, error-code field or provider-specific interface is needed.

### 3.1 Classification

Extend the meaning of the existing `domain.ErrorProtocol` / `protocol_error` to include adapter-detected violations of the supported model-response protocol (including wire-level framing and invalid data that cannot be represented as a valid normalized event). This is a semantic extension of the existing error category, not a new category.

| Observation | Signal / outcome |
| --- | --- |
| Adapter detects malformed response JSON, inconsistent tool-call identity/index, unknown provider finish reason, invalid required terminal framing | Error matching model.ErrProtocol; protocol_error |
| Stream.Next genuinely reaches EOF before a completed event | Existing io.EOF behavior; protocol_error |
| Kernel receives an invalid normalized event, finish reason, Usage or assistant response | Existing Kernel validation; protocol_error |
| Transport failure, provider rejection/authentication/rate-limit failure, ordinary invocation error | Ordinary error; model_error |
| Unsupported local request/configuration (including an empty required ModelRef or unsupported FailureNotices in A1) | Ordinary error; model_error through Kernel |
| Run cancellation/deadline, invocation context termination | Existing context precedence and classification; unchanged |

The protocol signal must not be used for every provider error. An in-band provider-reported service failure is not automatically a malformed protocol response. An adapter must not misrepresent arbitrary errors as EOF or manufacture invalid normalized events just to get a classification. It should reject malformed wire data at the boundary where it observes the defect. The Kernel remains the final validator of normalized data.

### 3.2 Engine integration

Recognize errors.Is(err, model.ErrProtocol) at both existing model error boundaries, after the current context-precedence checks. In the Next path preserve genuine premature EOF handling and its existing diagnostic before checking the sentinel; check the sentinel where the generic model_error would otherwise be produced. Adapters must not conflate EOF and the sentinel; if an error matches both, the existing Next EOF branch wins. A sentinel-matching error maps to the existing protocolFailure mechanism with a fixed safe message such as "model protocol violation"; never forward the adapter's raw error text or arbitrary domain.RunError category. Keep the existing Run/Step correlation and failure/terminal commit path.

No change to method signatures, normal response processing, execution ownership, context hierarchy or failure-history publication. Do not import the adapter or SDK from any Kernel package.

### 3.3 Usage and attempt accounting

A failed invocation that returns a non-nil error before a usable completed event counts as exactly one attempted model invocation with unknown Usage. Even if the adapter observed a usage frame before detecting a later malformed frame (for example, a missing required terminal marker), the Kernel cannot receive that usage through the existing contract. Preserve previously recorded valid usage totals and reported-invocation counts; unknown is not zero. Do not create a successful or unsuccessful completed event to carry usage that belongs to a malformed response. Do not add an error-payload usage field, separate Usage event or side channel solely for this case.

Existing accounting of actual completed events is unchanged, including unsuccessful length/content_filter completions, rejection of invalid Usage and the existing context precedence for a completed event received at context termination. A protocol error after provisional text/tool-call fragments must not commit the partial assistant message or execute its tools.

## 4. Alternatives and trade-offs

- **No contract change:** ordinary model_error loses a distinction required by actual A1 wire failures. Reject for this use case.
- **Overload EOF or fabricate an invalid event:** conflates transport/parser failure with a different observation and creates implicit coupling to engine implementation. Reject.
- **Pass through arbitrary domain.RunError:** exposes broader error categories and potentially unsafe diagnostics than needed. Reject.
- **Dedicated typed error with metadata:** possible later if an actual boundary needs that data. A sentinel suffices now; reject speculative fields and hierarchies.

The proposed additive sentinel reuses the existing error return, existing category, validation and terminal path. It introduces no dependency direction or second execution mechanism. Existing adapters need not change unless they want to report this newly expressible violation. A future adapter may report additional local diagnostics to its direct caller, but the Kernel must continue to use safe fixed messages. This proposal does not define the A1 terminal-marker parsing strategy or resolve provider compatibility.

## 5. Implementation scope (only after acceptance)

The scoped implementation is tracked in #36 and PR #37. The accepted implementation scope was confined to model error declaration and GoDoc, domain.ErrorProtocol GoDoc, the two engine branches, deterministic port and public Kernel tests, and corresponding English/Simplified Chinese execution specification. Keep tests beside their package or in the existing tests/integration/kernel suite, as appropriate. Reuse existing fixtures and correlation/accounting mechanisms.

Proposed verification cases:

- Direct and wrapped ErrProtocol from both Model.Stream and Stream.Next; protocol_error, fixed safe message, appropriate Run/Step identity and failed outcome.
- Ordinary errors and a returned domain.RunError retain existing classification; genuine premature Next EOF retains its behavior; invalid normalized events are still rejected.
- Context cancellation, parent/Run deadline and invocation-only timeout take precedence over a sentinel error as in the current paths. Include a cancellation race and a stream acquired before the failing read; close it promptly.
- Exactly one attempted invocation and unknown usage when the error occurs before a usable completion, even after provisional fragments. Prior valid usage stays intact. Existing completed-event usage tests continue passing.
- No partial assistant commit or tool execution from a malformed response; preserve existing failed-history policy, terminal publication, reservation release and event guarantees.
- Run gofmt, vet, test, race and build using ADR 0001; verify existing offline Calculator, report actual toolchain evidence and limitations. No live API, CI workflow or provider SDK needed for this contract implementation.

Review the code and its docs together before merge. The English and Simplified Chinese execution specifications must describe the same accepted behavior; do not present the mechanism as implemented before the implementation lands. A1 (#30) may continue independent SDK investigation, but the final adapter protocol-error integration follows the accepted shared contract.

## 6. Decision and exclusions

Accepted by the maintainer in [Issue #34](https://github.com/rynvaro/axiom/issues/34#issuecomment-7383336290). Adopt the narrow sentinel, explicit protocol-error semantic extension and unknown-Usage rule in section 3, including the Next EOF-before-sentinel ordering. The English-only proposal/ADR language policy is also accepted. Implementation is recorded in #36 and PR #37; the historical design and verification requirements above remain the accepted contract.

### Implementation evidence

- `model.ErrProtocol` is declared in `model/model.go`; the two classification branches are in `internal/execution/run_model.go`, preserving context and Next EOF precedence. `domain/errors.go` and the English/Simplified Chinese specifications document the extended category.
- Deterministic public Kernel tests exercise direct/wrapped sentinel errors, both Stream and Next context-precedence paths, EOF precedence, safe diagnostics, attempt accounting, prior Usage preservation and stream cleanup. Review feedback on cancellation testing and the scope of unknown Usage was addressed in commit `14abcc5f78fe89cd6a96a6233f2a49fac006f0e5`.
- PR #37 reports clean gofmt, vet, test, race and build results on Go 1.26.11 and Go 1.27.4, with 217 top-level tests and 415 including subtests, plus normal and cached-offline Calculator verification. These are contributor-reported local results, not an independent test rerun by the reviewer. The final status-only documentation change does not alter Go code or tests.
- The implementation adds no third-party dependency, new event type, signature change or provider-specific Kernel code. The real OpenAI adapter remains tracked by #30; this record does not establish provider compatibility or release readiness.

Non-goals: broader error taxonomy or diagnostic passthrough, new usage reporting channel, changes to public method signatures or Run state, retry/recovery, context hooks, provider transport implementation, release, or CI. The initial adapter's FailureNotices and ModelRef validation stay adapter-local.

References: [Model port](../../model/model.go), [domain errors](../../domain/errors.go), [execution loop](../../internal/execution/run_model.go), [execution specification](../spec.md), [AGENTS.md](../../AGENTS.md), [CONTRIBUTING.md](../../CONTRIBUTING.md).
