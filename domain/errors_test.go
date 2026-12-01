package domain_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/rynvaro/axiom/domain"
)

func TestRunErrorMessage(t *testing.T) {
	err := &domain.RunError{Code: domain.ErrorInvalidInput, Message: "bad limits"}
	if got := err.Error(); got != "invalid_input: bad limits" {
		t.Errorf("RunError.Error() = %q, want %q", got, "invalid_input: bad limits")
	}
	bare := &domain.RunError{Code: domain.ErrorCancelled}
	if got := bare.Error(); got != "cancelled" {
		t.Errorf("RunError.Error() without message = %q, want %q", got, "cancelled")
	}
	var nilErr *domain.RunError
	if got := nilErr.Error(); got == "" {
		t.Error("a nil *RunError should still render a non-empty message, not panic")
	}
}

func TestRunErrorIsAs(t *testing.T) {
	original := &domain.RunError{
		Code: domain.ErrorStorage, Message: "revision mismatch",
		Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-1"},
	}
	wrapped := fmt.Errorf("commit failed: %w", original)
	var target *domain.RunError
	if !errors.As(wrapped, &target) {
		t.Fatal("RunError should be recoverable with errors.As")
	}
	if target.Code != domain.ErrorStorage || target.Ref.RunID != "run-1" {
		t.Errorf("errors.As recovered %+v, want storage error for run-1", target)
	}
	if !errors.Is(wrapped, original) {
		t.Error("a wrapped RunError should match the original with errors.Is")
	}
}

func TestErrorCodeValues(t *testing.T) {
	// Error codes are stable machine-readable strings from the accepted
	// design proposal; a renamed code would break consumers.
	codes := map[domain.ErrorCode]string{
		domain.ErrorInvalidInput:  "invalid_input",
		domain.ErrorSessionBusy:   "session_busy",
		domain.ErrorNotFound:      "not_found",
		domain.ErrorModel:         "model_error",
		domain.ErrorProtocol:      "protocol_error",
		domain.ErrorToolRejected:  "tool_rejected",
		domain.ErrorTool:          "tool_error",
		domain.ErrorLimitExceeded: "limit_exceeded",
		domain.ErrorStorage:       "storage_error",
		domain.ErrorInternal:      "internal_error",
		domain.ErrorCancelled:     "cancelled",
	}
	for code, want := range codes {
		if string(code) != want {
			t.Errorf("error code = %q, want %q", string(code), want)
		}
		if !code.Valid() {
			t.Errorf("error code %q should be valid", code)
		}
	}
	if domain.ErrorCode("").Valid() || domain.ErrorCode("unknown").Valid() {
		t.Error("empty and unknown error codes should not be valid")
	}
}
