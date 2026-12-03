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

// newProviderError renders a provider HTTP rejection safely: the
// status code is the operator's diagnostic, while the provider's
// error message is never forwarded, so no provider payload leaks
// into adapter errors.
func newProviderError(status int) error {
	return fmt.Errorf("openai: provider request failed with status %d", status)
}
