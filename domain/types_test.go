package domain_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/rynvaro/axiom/domain"
)

func TestRunStatusIsTerminal(t *testing.T) {
	terminal := []domain.RunStatus{
		domain.RunStatusCompleted,
		domain.RunStatusFailed,
		domain.RunStatusCancelled,
	}
	for _, s := range terminal {
		if !s.IsTerminal() {
			t.Errorf("status %q should be terminal", s)
		}
		if !s.Valid() {
			t.Errorf("status %q should be valid", s)
		}
	}
	nonTerminal := []domain.RunStatus{
		domain.RunStatusCreated,
		domain.RunStatusRunning,
		"",
		"paused",
	}
	for _, s := range nonTerminal {
		if s.IsTerminal() {
			t.Errorf("status %q should not be terminal", s)
		}
	}
	if !domain.RunStatusCreated.Valid() || !domain.RunStatusRunning.Valid() {
		t.Error("created and running should be valid statuses")
	}
}

func TestEnumStringValues(t *testing.T) {
	// The wire values are part of the contract: a renamed value would
	// break serialized state and event consumers.
	cases := []struct {
		got, want string
	}{
		{string(domain.RunStatusCreated), "created"},
		{string(domain.RunPhaseCallingModel), "calling_model"},
		{string(domain.StepKindTool), "tool"},
		{string(domain.StepStatusSucceeded), "succeeded"},
		{string(domain.MessageRoleAssistant), "assistant"},
		{string(domain.ErrorTool), "tool_error"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("enum value = %q, want %q", c.got, c.want)
		}
	}
}

func TestFailureHistoryPolicyZeroValueIsIsolate(t *testing.T) {
	var p domain.FailureHistoryPolicy
	if p != domain.FailureHistoryIsolate {
		t.Errorf("zero FailureHistoryPolicy = %v, want Isolate", p)
	}
	if !p.Valid() || !domain.FailureHistoryRetain.Valid() {
		t.Error("Isolate and Retain should both be valid policies")
	}
	if domain.FailureHistoryPolicy(2).Valid() {
		t.Error("policy value 2 should not be valid")
	}
}

func TestCallResultCorrelation(t *testing.T) {
	// One model step produces a tool call; one tool step executes it; one
	// tool message carries the correlated result. The correlation key is
	// (RunID, ModelStepID, ToolCallID) and must match across all three.
	modelStep := domain.Step{
		ID: "step-1", Ordinal: 1, Kind: domain.StepKindModel,
		Status: domain.StepStatusSucceeded, Attempt: 1,
	}
	assistant := domain.Message{
		ID: "msg-1", RunID: "run-1", Role: domain.MessageRoleAssistant,
		ModelStepID: modelStep.ID,
		ToolCalls: []domain.ToolCall{
			{ID: "call-1", Name: "calculator", Arguments: `{"a": 1}`},
		},
	}
	toolStep := domain.Step{
		ID: "step-2", Ordinal: 2, Kind: domain.StepKindTool,
		Status: domain.StepStatusSucceeded, Attempt: 1,
		ModelStepID: modelStep.ID, ToolCallID: "call-1",
	}
	toolMsg := domain.Message{
		ID: "msg-2", RunID: "run-1", Role: domain.MessageRoleTool,
		ModelStepID: modelStep.ID,
		ToolResult: &domain.ToolResult{
			ModelStepID: modelStep.ID, CallID: "call-1", Text: "2",
		},
	}
	for name, err := range map[string]error{
		"model step":   modelStep.Validate(),
		"assistant":    assistant.Validate(),
		"tool step":    toolStep.Validate(),
		"tool message": toolMsg.Validate(),
	} {
		if err != nil {
			t.Errorf("%s should validate: %v", name, err)
		}
	}
	if got := toolMsg.ToolResult.CallID; got != assistant.ToolCalls[0].ID {
		t.Errorf("tool result CallID %q does not match tool call ID %q", got, assistant.ToolCalls[0].ID)
	}
	if toolStep.ModelStepID != modelStep.ID || toolMsg.ModelStepID != modelStep.ID {
		t.Error("tool step and tool message must reference the originating model step")
	}
}

func TestStatusAndPhaseAreSeparate(t *testing.T) {
	// A Run can be Running in any phase, and a terminal Run carries no
	// phase. Status and phase must never be conflated into one field.
	running := domain.RunSnapshot{
		Ref:    domain.RunRef{SessionID: "sess-1", RunID: "run-1"},
		Status: domain.RunStatusRunning, Phase: domain.RunPhaseCallingModel,
	}
	if running.Status.IsTerminal() {
		t.Error("a Running Run must not be terminal")
	}
	terminal := domain.RunSnapshot{
		Ref:    domain.RunRef{SessionID: "sess-1", RunID: "run-1"},
		Status: domain.RunStatusCompleted, Phase: "",
	}
	if !terminal.Status.IsTerminal() {
		t.Error("a Completed Run must be terminal")
	}
	if terminal.Phase.Valid() {
		t.Error("a terminal Run must not carry a phase")
	}
}

func TestSnapshotSerializationRoundTrip(t *testing.T) {
	// Snapshots are serializable-shaped: they must survive a JSON
	// round trip without losing data, and they must not carry live
	// handles. This test pins the shape, not the wire format: no JSON
	// tags are defined in #4, so the default encoding is used.
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	snapshot := domain.RunSnapshot{
		Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-1"}, Revision: 3,
		Config: domain.RunConfig{
			AgentID: "agent-1", Instructions: "Be helpful.",
			ModelRef: "fake-model",
			Tools: []domain.ToolDefinition{
				{Name: "calculator", InputSchema: json.RawMessage(`{"type":"object"}`)},
			},
			Limits:               domain.RunLimits{MaxSteps: 5, Timeout: time.Minute},
			FailureHistoryPolicy: domain.FailureHistoryIsolate,
		},
		Status: domain.RunStatusCompleted, Phase: "",
		Steps: []domain.Step{
			{ID: "step-1", Ordinal: 1, Kind: domain.StepKindModel, Status: domain.StepStatusSucceeded, Attempt: 1},
		},
		Transcript: []domain.Message{
			{ID: "msg-1", RunID: "run-1", Role: domain.MessageRoleUser, Text: "hi"},
		},
		Usage: domain.UsageSummary{
			ModelInvocations: 1,
			Input:            domain.TokenTally{KnownSum: 10, ReportedInvocations: 1},
			Output:           domain.TokenTally{KnownSum: 20, ReportedInvocations: 1},
			Total:            domain.TokenTally{KnownSum: 30, ReportedInvocations: 1},
		},
		CreatedAt: now, StartedAt: now, EndedAt: now,
		FinalMessageID: "msg-1",
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("RunSnapshot should marshal to JSON: %v", err)
	}
	var decoded domain.RunSnapshot
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("RunSnapshot should unmarshal from JSON: %v", err)
	}
	if !reflect.DeepEqual(snapshot, decoded) {
		t.Errorf("JSON round trip changed the snapshot:\n got %+v\nwant %+v", decoded, snapshot)
	}
}

func TestSessionSnapshotSerializationRoundTrip(t *testing.T) {
	snapshot := domain.SessionSnapshot{
		ID: "sess-1", AgentID: "agent-1",
		History: []domain.Message{
			{ID: "msg-0", RunID: "run-0", Role: domain.MessageRoleUser, Text: "hi"},
			{ID: "msg-1", RunID: "run-1", Role: domain.MessageRoleUser, Text: "next"},
		},
		FailureNotices: []domain.RunFailureNotice{
			{
				// AfterMessageID anchors to the last retained message of
				// the failed Run run-0, not to the later run-1 message.
				Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-0"}, AfterMessageID: "msg-0",
				Status:              domain.RunStatusFailed,
				Failure:             &domain.RunError{Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-0"}, Code: domain.ErrorInternal, Message: "boom"},
				IncompleteToolBatch: true,
			},
		},
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("SessionSnapshot should marshal to JSON: %v", err)
	}
	var decoded domain.SessionSnapshot
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("SessionSnapshot should unmarshal from JSON: %v", err)
	}
	if !reflect.DeepEqual(snapshot, decoded) {
		t.Errorf("JSON round trip changed the snapshot:\n got %+v\nwant %+v", decoded, snapshot)
	}
	// The notice's anchor must name a message of the same Run the notice
	// identifies.
	anchored := false
	for _, m := range decoded.History {
		if m.ID == decoded.FailureNotices[0].AfterMessageID && m.RunID == decoded.FailureNotices[0].Ref.RunID {
			anchored = true
		}
	}
	if !anchored {
		t.Errorf("failure notice AfterMessageID %q does not anchor to a message of Run %q", decoded.FailureNotices[0].AfterMessageID, decoded.FailureNotices[0].Ref.RunID)
	}
}
