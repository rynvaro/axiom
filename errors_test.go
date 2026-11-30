package axiom_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/rynvaro/axiom"
)

func TestSentinelErrorsAreDetectableThroughWrapping(t *testing.T) {
	// Adapters may wrap a sentinel with context; errors.Is must still
	// find it. The three sentinels must be distinct values.
	sentinels := []struct {
		name string
		err  error
	}{
		{"overflow", axiom.ErrEventOverflow},
		{"closed", axiom.ErrEventStreamClosed},
		{"invariant", axiom.ErrToolInvariant},
	}
	for _, s := range sentinels {
		wrapped := fmt.Errorf("adapter context: %w", s.err)
		if !errors.Is(wrapped, s.err) {
			t.Errorf("%s sentinel should be detectable with errors.Is through wrapping", s.name)
		}
		if !errors.Is(s.err, s.err) {
			t.Errorf("%s sentinel should match itself", s.name)
		}
	}
	if errors.Is(axiom.ErrEventOverflow, axiom.ErrEventStreamClosed) {
		t.Error("overflow and closed sentinels must be distinct")
	}
	if errors.Is(axiom.ErrEventOverflow, axiom.ErrToolInvariant) {
		t.Error("overflow and invariant sentinels must be distinct")
	}
}

func TestRunErrorMessage(t *testing.T) {
	err := &axiom.RunError{Code: axiom.ErrorInvalidInput, Message: "bad limits"}
	if got := err.Error(); got != "invalid_input: bad limits" {
		t.Errorf("RunError.Error() = %q, want %q", got, "invalid_input: bad limits")
	}
	bare := &axiom.RunError{Code: axiom.ErrorCancelled}
	if got := bare.Error(); got != "cancelled" {
		t.Errorf("RunError.Error() without message = %q, want %q", got, "cancelled")
	}
	var nilErr *axiom.RunError
	if got := nilErr.Error(); got == "" {
		t.Error("a nil *RunError should still render a non-empty message, not panic")
	}
}

func TestRunErrorIsAs(t *testing.T) {
	original := &axiom.RunError{
		Code: axiom.ErrorStorage, Message: "revision mismatch",
		RunID: "run-1",
	}
	wrapped := fmt.Errorf("commit failed: %w", original)
	var target *axiom.RunError
	if !errors.As(wrapped, &target) {
		t.Fatal("RunError should be recoverable with errors.As")
	}
	if target.Code != axiom.ErrorStorage || target.RunID != "run-1" {
		t.Errorf("errors.As recovered %+v, want storage error for run-1", target)
	}
	if !errors.Is(wrapped, original) {
		t.Error("a wrapped RunError should match the original with errors.Is")
	}
}

func TestErrorCodeValues(t *testing.T) {
	// Error codes are stable machine-readable strings from the accepted
	// design proposal; a renamed code would break consumers.
	codes := map[axiom.ErrorCode]string{
		axiom.ErrorInvalidInput:  "invalid_input",
		axiom.ErrorSessionBusy:   "session_busy",
		axiom.ErrorNotFound:      "not_found",
		axiom.ErrorModel:         "model_error",
		axiom.ErrorProtocol:      "protocol_error",
		axiom.ErrorToolRejected:  "tool_rejected",
		axiom.ErrorTool:          "tool_error",
		axiom.ErrorLimitExceeded: "limit_exceeded",
		axiom.ErrorStorage:       "storage_error",
		axiom.ErrorInternal:      "internal_error",
		axiom.ErrorCancelled:     "cancelled",
	}
	for code, want := range codes {
		if string(code) != want {
			t.Errorf("error code = %q, want %q", string(code), want)
		}
		if !code.Valid() {
			t.Errorf("error code %q should be valid", code)
		}
	}
	if axiom.ErrorCode("").Valid() || axiom.ErrorCode("unknown").Valid() {
		t.Error("empty and unknown error codes should not be valid")
	}
}
