package openai

import (
	"errors"
	"fmt"
)

// ErrFailureNotices reports that a request carries failure notices.
// Chat Completions has no compliant representation for kernel-origin
// failure notices, so the adapter rejects such a request before any
// provider request is made. This is not a silent dropping policy:
// sessions with published failure notices cannot continue through
// this adapter until a compliant representation is agreed.
var ErrFailureNotices = errors.New("openai: request carries failure notices, which Chat Completions cannot represent")

// ErrEmptyModelRef reports that a request names no model. ModelRef is
// the only model selection source; an empty or whitespace-only value
// is rejected before any provider request is made.
var ErrEmptyModelRef = errors.New("openai: model reference is empty")

// errStreamClosed reports that a stream was used after Close. It is
// an adapter-local lifecycle error, never a protocol error.
var errStreamClosed = errors.New("openai: stream is closed")

// errInputLimit reports that a provider response exceeded the
// adapter's per-invocation input budget. It is an adapter-local
// resource limit, not a provider protocol violation: the engine
// classifies it as a model error. The limit bounds the total
// response body bytes read in one invocation — error bodies as well
// as SSE bodies, enforced by SDK response middleware — so a
// multi-line event without a delimiter cannot accumulate unbounded
// memory, and neither can a large or endless error body.
var errInputLimit = errors.New("openai: stream input exceeds the supported size")

// errTooManyToolCalls reports that a provider stream announced more
// tool calls than the adapter supports in one invocation. Like the
// input budget it is an adapter-local resource limit, classified by
// the engine as a model error, not a protocol error.
var errTooManyToolCalls = errors.New("openai: too many tool calls in one invocation")

// newProviderError renders a provider HTTP rejection safely: the
// status code is the operator's diagnostic, while the provider's
// error message is never forwarded, so no provider payload leaks
// into adapter errors.
func newProviderError(status int) error {
	return fmt.Errorf("openai: provider request failed with status %d", status)
}
