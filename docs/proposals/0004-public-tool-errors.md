# Proposal 0004 — Explicit model-visible tool errors

[Issue #47](https://github.com/rynvaro/axiom/issues/47)

**Status: Implemented.** Accepted by the maintainer in [Issue #47](https://github.com/rynvaro/axiom/issues/47#issuecomment-7416306775). Implemented in [Issue #50](https://github.com/rynvaro/axiom/issues/50) as specified below; the implementation follows the accepted contract in sections 3–5, with no additional public mechanism.

## 1. Context and decision criteria

Axiom is a production-oriented, embeddable Kernel. Limit feature scope, not correctness. Eliminate complexity through design rather than adding code to manage avoidable complexity.

Evidence baseline: main at `de15d07` (merge of PR #45, terminal publication). The engine's tool-error mapping (`internal/execution/run_tool.go`, `mapExecutorError`) collapses every non-nil executor error, after the invariant-sentinel and invocation-context checks, to the fixed message "tool execution failed". The model cannot distinguish "file not found: report.csv" from a crash, so it cannot correct. Returning structured data with a nil error is not a substitute: the step status would be success, and there is no failure for the model to react to.

The objective is one minimal, explicit mechanism for an executor to authorize a safe failure message, reusing the existing Executor interface, ToolResult failure path, and error classification. No new taxonomy, retry machinery, or generalized error envelope.

## 2. Contract before implementation

The `tool.Executor` interface is unchanged by this proposal:

```go
type Executor interface {
	// Execute runs the validated call and returns its output text.
	Execute(ctx context.Context, call domain.ToolCall) (string, error)
}
```

In `mapExecutorError`, the current order is: `tool.ErrToolInvariant` (fatal, `domain.ErrorInternal`) takes precedence; then invocation-context termination discards returned text and reports a fixed cancellation/timeout message; then a nil error returns success with the returned text; any other non-nil error maps to a fixed `domain.ErrorTool` failure with the message "tool execution failed". Run-context precedence is handled by the caller (`executeCall` checks `r.ctx.Err()` first).

A failed `ToolResult` is committed to the Run transcript, emitted in a `tool.failed` event, and sent to the model in the next request (the OpenAI adapter renders it as `Tool call failed: tool_error: <message>`). The engine currently has no bound on tool result text.

## 3. Proposed mechanism

Add one exported error type to the existing `tool` package, with only a standard-library dependency:

```go
// PublicError is an executor error whose Message is safe to show the
// model. The executor author explicitly owns the safety of Message:
// validation cannot detect secrets. The engine adopts Message only
// when it passes the validation in section 3.1; otherwise it falls
// back to the generic tool failure.
type PublicError struct {
	// Message is the safe failure message, authorized for the model.
	Message string
}

// Error returns Message, or a fixed string for a nil receiver.
// Callers must not use Error on an enclosing wrapper: the engine
// reads the Message field of the matched PublicError only.
func (e *PublicError) Error() string {
	if e == nil {
		return "tool public error"
	}
	return e.Message
}
```

`mapExecutorError` recognizes the type through `errors.As` and adopts the matched `Message` as the failed result's message, keeping the existing `domain.ErrorTool` code. The `Executor` interface and default sanitization are unchanged: a plain error still maps to the generic message, and no executor is required to use the new type.

### 3.1 Validation

A matched `PublicError` is valid only when its `Message` is nonblank, valid UTF-8, and at most **4096 UTF-8 bytes**. Nonblank means the message contains at least one non-whitespace rune; the message is adopted verbatim when valid. An invalid, oversized, or typed-nil match falls back to the existing generic error, without panic or raw-text leakage.

The 4096-byte cap is a proposed design choice, not an existing limit: the engine currently bounds no tool result text. The message is persisted in the transcript, published to Session history when the enclosing Run completes (and, under Retain, in the valid retained prefix of a failed or cancelled Run), emitted in `tool.failed` events, and sent in a subsequent model request when one happens, so the cap bounds all four surfaces with one number. Single-digit KiB keeps a failure message useful (a file path, a missing key, a short reason) without letting one failure bloat the transcript, history, events, or the next request.

### 3.2 Precedence and wrapped errors

Precedence, in order:

| Observation | Outcome |
| --- | --- |
| Run context ended (`executeCall` checks `r.ctx.Err()` first) | Existing Run-context outcome; unchanged |
| Error matches `tool.ErrToolInvariant` | Fatal, `domain.ErrorInternal`; unchanged |
| Invocation context ended (timeout/cancelled) | Returned text discarded; fixed cancellation/timeout message; unchanged. A `PublicError` returned alongside a dead invocation context must not surface: the call did not complete |
| Valid `PublicError` (errors.As match, passes section 3.1) | Failed `ToolResult` with `domain.ErrorTool` and the authorized message |
| Any other non-nil error | Generic "tool execution failed"; unchanged |
| Nil error | Success with the returned text; unchanged |

Wrapped and joined errors: `errors.As` selects the first `*PublicError` in the chain; if that match is invalid (typed-nil, blank, invalid UTF-8, oversized), the engine falls back to the generic error and does not scan further. Invariant and invocation-context precedence still win even when a valid `PublicError` is present in the chain. A typed-nil `(*PublicError)(nil)`, direct or wrapped, is treated as invalid: for `var publicErr *tool.PublicError`, checking `publicErr != nil` after `errors.As` is enough for typed-nil detection — no reflection-based nilcheck helper is required for a concrete pointer. Returned success text is never published on failure: a `(text, err)` return publishes only the mapped failure.

### 3.3 Visibility

The authorized message surfaces in the failed `ToolResult` (committed transcript and steps) and the `tool.failed` event. Those two are separate from Session-history publication. The message reaches Session history in two cases: when the enclosing Run ultimately **completes** — regardless of Retain/Isolate — and when the enclosing Run fails or is cancelled under Retain, if the failed tool call lies within the valid retained prefix (its batch completed, with results in declared call order, before the failure point). Retain controls publication of failed/cancelled Runs' valid prefixes; it does not exclude recoverable failed tool calls that are part of a valid prefix. Model visibility is conditional on a subsequent invocation: a recoverable tool failure does not guarantee a next model request (the Run may end, or the host may not invoke the model again), so the message reaches the model only when a later request happens. Document this visibility in `tool/doc.go` and the specification, so executor authors know what they are publishing.

Keep the existing adapter rendering (`Tool call failed: tool_error: <message>`). The doubled prefix is pre-existing rendering; changing it is out of scope unless reviewed.

### 3.4 Executor ownership and security

Executor authors explicitly own the safety of their public message; validation cannot detect secrets. The engine uses only the matched `Message` field, never `Error()` from an enclosing wrapper or internal cause, so wrapper text and internal diagnostics cannot leak through the type. A `PublicError` carries no code, cause, or metadata field: the message is the whole authorization.

## 4. Alternatives and trade-offs

- **Leave the generic message:** the gap is real — the model cannot distinguish failures or correct — and returning data with a nil error gives the wrong step status. Reject.
- **New error taxonomy or registry:** a category system is more machinery than this boundary needs; a single explicit type reuses the existing failure path. Reject.
- **Details envelope or structured error payload:** speculative fields with no consumer today; the message is the only data the model needs. Reject.
- **Change the Executor interface:** breaks every executor for a distinction expressible through the existing error return. Reject.
- **Automatic retry on public errors:** retry policy belongs to the host, not the error type; out of scope.

The proposed type reuses the existing error return, existing `domain.ErrorTool` code, existing failure commit path, and existing event. It introduces no dependency direction, second execution mechanism, or adapter change. Existing executors need not change; the Calculator and other examples are unaffected.

## 5. Implementation scope (only after acceptance)

The scoped implementation is tracked in #50. The accepted scope is confined to: the `tool.PublicError` declaration and GoDoc, the `mapExecutorError` recognition and validation, deterministic public integration and security tests, and the `tool/doc.go` plus bilingual specification synchronization described in section 3.3.

Proposed verification cases:

- Valid `PublicError` surfaces verbatim as the failed result's message, with the existing `domain.ErrorTool` code, Run/Step correlation, and recoverable-failure semantics.
- Blank, invalid-UTF-8, oversized (over 4096 bytes), and typed-nil matches fall back to the generic message, without panic or raw-text leakage; boundary at exactly 4096 bytes.
- Precedence: invariant wins over a valid `PublicError`; invocation-context termination wins; Run-context outcome wins; a valid `PublicError` in a wrapped or joined chain is selected by first `errors.As` match; an invalid first match falls back to generic without scanning further.
- Visibility: the message appears in the committed transcript, the `tool.failed` event, a subsequent model request when one happens, and Session history for a completed Run under both Retain and Isolate, as well as in the valid retained prefix of a failed or cancelled Run under Retain when the failed call's batch completed before the failure point; a failed/cancelled Run's prefix publication is otherwise unchanged.
- No adapter or example change is needed; existing executors keep the generic mapping.
- Run gofmt, vet, test, race and build using ADR 0001; verify the existing offline Calculator, report actual toolchain evidence and limitations. No live API, CI workflow, or provider SDK needed for this contract implementation.

Review the code and its docs together before merge. The English and Simplified Chinese execution specifications must describe the same accepted behavior; do not present the mechanism as implemented before the implementation lands.

## 6. Decision and exclusions

Accepted by the maintainer in [Issue #47](https://github.com/rynvaro/axiom/issues/47#issuecomment-7416306775): the public error type, validation, precedence, first-match behavior, ownership, visibility and compatibility are approved. The proposal's acceptance is recorded here; its document status is reconciled to Implemented in the implementation PR. Implemented in [Issue #50](https://github.com/rynvaro/axiom/issues/50) following the accepted contract in sections 3–5.

Non-goals: broader error taxonomy or diagnostic passthrough, new usage reporting, changes to public method signatures or Run state, retry/recovery, context hooks, provider transport implementation, adapter rendering changes, release, or CI.

References: [tool package](../../tool/tool.go), [tool documentation](../../tool/doc.go), [execution loop](../../internal/execution/run_tool.go), [execution specification](../spec.md), [AGENTS.md](../../AGENTS.md), [CONTRIBUTING.md](../../CONTRIBUTING.md).
