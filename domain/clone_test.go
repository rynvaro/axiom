// Internal tests for the unexported clone helpers in clone.go. The
// nested clone helpers are unexported by design: copying a nested value
// is an internal mechanism of this package. The top-level snapshot
// Clone methods are exported so a Store in another package can copy
// snapshots; these tests run in package domain and call both.
package domain

import (
	"encoding/json"
	"testing"
)

func TestSessionSnapshotCloneIsolation(t *testing.T) {
	original := SessionSnapshot{
		ID: "sess-1", AgentID: "agent-1",
		History: []Message{
			{
				ID: "msg-1", RunID: "run-1", Role: MessageRoleUser, Text: "hi",
			},
			{
				ID: "msg-2", RunID: "run-1", Role: MessageRoleAssistant,
				ModelStepID: "step-1",
				ToolCalls:   []ToolCall{{ID: "call-1", Name: "calculator", Arguments: "{}"}},
			},
			{
				ID: "msg-3", RunID: "run-1", Role: MessageRoleTool,
				ModelStepID: "step-1",
				ToolResult:  &ToolResult{ModelStepID: "step-1", CallID: "call-1", Text: "2"},
			},
		},
		FailureNotices: []RunFailureNotice{
			{
				Ref: RunRef{SessionID: "sess-1", RunID: "run-0"}, Status: RunStatusFailed,
				Failure: &RunError{Ref: RunRef{SessionID: "sess-1", RunID: "run-0"}, Code: ErrorInternal, Message: "boom"},
			},
		},
	}
	copied := original.Clone()
	// Mutate every mutable part of the original through its own fields.
	original.History[0].Text = "changed"
	original.History[1].ToolCalls[0].Name = "other"
	original.History[2].ToolResult.Text = "changed"
	original.FailureNotices[0].Failure.Message = "changed"
	original.FailureNotices[0].Failure.Ref.RunID = "run-9"
	if copied.History[0].Text != "hi" {
		t.Errorf("cloned history text = %q, want hi", copied.History[0].Text)
	}
	if copied.History[1].ToolCalls[0].Name != "calculator" {
		t.Errorf("cloned tool call name = %q, want calculator", copied.History[1].ToolCalls[0].Name)
	}
	if copied.History[2].ToolResult.Text != "2" {
		t.Errorf("cloned tool result text = %q, want 2", copied.History[2].ToolResult.Text)
	}
	if copied.FailureNotices[0].Failure.Message != "boom" {
		t.Errorf("cloned notice failure = %q, want boom", copied.FailureNotices[0].Failure.Message)
	}
	if copied.FailureNotices[0].Failure.Ref != (RunRef{SessionID: "sess-1", RunID: "run-0"}) {
		t.Errorf("cloned notice failure Ref = %+v, want run-0", copied.FailureNotices[0].Failure.Ref)
	}
}

func TestRunSnapshotCloneIsolation(t *testing.T) {
	original := RunSnapshot{
		Ref: RunRef{SessionID: "sess-1", RunID: "run-1"}, Revision: 3,
		Config: RunConfig{
			AgentID: "agent-1",
			Tools: []ToolDefinition{
				{Name: "calculator", InputSchema: json.RawMessage(`{"type":"object"}`)},
			},
		},
		Status: RunStatusFailed,
		Steps: []Step{
			{ID: "step-1", Ordinal: 1, Kind: StepKindModel, Status: StepStatusFailed, Attempt: 1, Failure: &RunError{Ref: RunRef{SessionID: "sess-1", RunID: "run-1"}, Code: ErrorModel, Message: "bad"}},
		},
		Transcript: []Message{
			{ID: "msg-1", RunID: "run-1", Role: MessageRoleUser, Text: "hi"},
		},
		Failure: &RunError{Ref: RunRef{SessionID: "sess-1", RunID: "run-1"}, Code: ErrorModel, Message: "bad"},
	}
	copied := original.Clone()
	original.Config.Tools[0].InputSchema[0] = 'X'
	original.Config.Tools[0].Name = "other"
	original.Steps[0].Failure.Message = "changed"
	original.Steps[0].Failure.Ref.RunID = "run-9"
	original.Transcript[0].Text = "changed"
	original.Failure.Message = "changed"
	original.Failure.Ref.RunID = "run-9"
	if string(copied.Config.Tools[0].InputSchema) != `{"type":"object"}` {
		t.Errorf("cloned schema bytes = %s, want original JSON", copied.Config.Tools[0].InputSchema)
	}
	if copied.Config.Tools[0].Name != "calculator" {
		t.Errorf("cloned tool name = %q, want calculator", copied.Config.Tools[0].Name)
	}
	if copied.Steps[0].Failure.Message != "bad" {
		t.Errorf("cloned step failure = %q, want bad", copied.Steps[0].Failure.Message)
	}
	if copied.Steps[0].Failure.Ref != (RunRef{SessionID: "sess-1", RunID: "run-1"}) {
		t.Errorf("cloned step failure Ref = %+v, want run-1", copied.Steps[0].Failure.Ref)
	}
	if copied.Transcript[0].Text != "hi" {
		t.Errorf("cloned transcript text = %q, want hi", copied.Transcript[0].Text)
	}
	if copied.Failure.Message != "bad" {
		t.Errorf("cloned run failure = %q, want bad", copied.Failure.Message)
	}
	if copied.Failure.Ref != (RunRef{SessionID: "sess-1", RunID: "run-1"}) {
		t.Errorf("cloned run failure Ref = %+v, want run-1", copied.Failure.Ref)
	}
}

func TestCloneHandlesNilSlicesAndPointers(t *testing.T) {
	// Cloning a zero-value snapshot must not allocate or panic, and the
	// clone must stay nil where the original is nil.
	original := RunSnapshot{Ref: RunRef{SessionID: "sess-1", RunID: "run-1"}}
	copied := original.Clone()
	if copied.Steps != nil || copied.Transcript != nil || copied.Failure != nil {
		t.Errorf("clone of a zero-value snapshot should keep nil fields, got %+v", copied)
	}
	session := SessionSnapshot{ID: "sess-1"}
	copiedSession := session.Clone()
	if copiedSession.History != nil || copiedSession.FailureNotices != nil {
		t.Errorf("clone of a zero-value session should keep nil fields, got %+v", copiedSession)
	}
	var nilErr *RunError
	if nilErr.Clone() != nil {
		t.Error("cloning a nil RunError should return nil")
	}
}
