package event_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/rynvaro/axiom/event"
)

func TestEnumStringValues(t *testing.T) {
	// The wire values are part of the contract: a renamed value would
	// break serialized state and event consumers.
	cases := []struct {
		got, want string
	}{
		{string(event.EventRunFailed), "run.failed"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("enum value = %q, want %q", c.got, c.want)
		}
	}
}

func TestSentinelErrorsAreDetectableThroughWrapping(t *testing.T) {
	// Adapters may wrap a sentinel with context; errors.Is must still
	// find it. The two stream sentinels must be distinct values.
	sentinels := []struct {
		name string
		err  error
	}{
		{"overflow", event.ErrEventOverflow},
		{"closed", event.ErrEventStreamClosed},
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
	if errors.Is(event.ErrEventOverflow, event.ErrEventStreamClosed) {
		t.Error("overflow and closed sentinels must be distinct")
	}
}
