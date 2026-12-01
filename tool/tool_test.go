package tool_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/tool"
)

func TestSentinelErrorsAreDetectableThroughWrapping(t *testing.T) {
	// Adapters may wrap a sentinel with context; errors.Is must still
	// find it. The tool invariant sentinel must be distinct from the
	// event stream sentinels.
	wrapped := fmt.Errorf("adapter context: %w", tool.ErrToolInvariant)
	if !errors.Is(wrapped, tool.ErrToolInvariant) {
		t.Error("invariant sentinel should be detectable with errors.Is through wrapping")
	}
	if !errors.Is(tool.ErrToolInvariant, tool.ErrToolInvariant) {
		t.Error("invariant sentinel should match itself")
	}
	if errors.Is(tool.ErrToolInvariant, event.ErrEventOverflow) {
		t.Error("invariant and overflow sentinels must be distinct")
	}
}
