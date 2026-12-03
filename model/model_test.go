package model_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/rynvaro/axiom/model"
)

func TestFinishReason(t *testing.T) {
	successful := map[model.FinishReason]bool{
		model.FinishReasonStop:          true,
		model.FinishReasonToolCalls:     true,
		model.FinishReasonLength:        false,
		model.FinishReasonContentFilter: false,
	}
	for reason, wantSuccessful := range successful {
		if !reason.Valid() {
			t.Errorf("finish reason %q should be valid", reason)
		}
		if got := reason.IsSuccessful(); got != wantSuccessful {
			t.Errorf("finish reason %q: IsSuccessful() = %v, want %v", reason, got, wantSuccessful)
		}
	}
	for _, invalid := range []model.FinishReason{"", "error", "STOP"} {
		if invalid.Valid() {
			t.Errorf("finish reason %q should not be valid", invalid)
		}
		if invalid.IsSuccessful() {
			t.Errorf("finish reason %q should not be successful", invalid)
		}
	}
}

func TestEnumStringValues(t *testing.T) {
	// The wire values are part of the contract: a renamed value would
	// break serialized state and event consumers.
	cases := []struct {
		got, want string
	}{
		{string(model.FinishReasonContentFilter), "content_filter"},
		{string(model.ModelEventToolArgumentsDelta), "tool_arguments_delta"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("enum value = %q, want %q", c.got, c.want)
		}
	}
}

func TestErrProtocolMatching(t *testing.T) {
	if !errors.Is(model.ErrProtocol, model.ErrProtocol) {
		t.Error("ErrProtocol should match itself")
	}
	wrapped := fmt.Errorf("adapter diagnosis: %w", model.ErrProtocol)
	if !errors.Is(wrapped, model.ErrProtocol) {
		t.Error("wrapped ErrProtocol should match through errors.Is")
	}
	if errors.Is(errors.New("model unavailable"), model.ErrProtocol) {
		t.Error("an ordinary error should not match ErrProtocol")
	}
	if errors.Is(fmt.Errorf("wrap: %w", errors.New("model unavailable")), model.ErrProtocol) {
		t.Error("a wrapped ordinary error should not match ErrProtocol")
	}
}
