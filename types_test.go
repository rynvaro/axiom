package axiom_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/rynvaro/axiom"
)

func TestRunStatusIsTerminal(t *testing.T) {
	terminal := []axiom.RunStatus{
		axiom.RunStatusCompleted,
		axiom.RunStatusFailed,
		axiom.RunStatusCancelled,
	}
	for _, s := range terminal {
		if !s.IsTerminal() {
			t.Errorf("status %q should be terminal", s)
		}
		if !s.Valid() {
			t.Errorf("status %q should be valid", s)
		}
	}
	nonTerminal := []axiom.RunStatus{
		axiom.RunStatusCreated,
		axiom.RunStatusRunning,
		"",
		"paused",
	}
	for _, s := range nonTerminal {
		if s.IsTerminal() {
			t.Errorf("status %q should not be terminal", s)
		}
	}
	if !axiom.RunStatusCreated.Valid() || !axiom.RunStatusRunning.Valid() {
		t.Error("created and running should be valid statuses")
	}
}

func TestFinishReason(t *testing.T) {
	successful := map[axiom.FinishReason]bool{
		axiom.FinishReasonStop:          true,
		axiom.FinishReasonToolCalls:     true,
		axiom.FinishReasonLength:        false,
		axiom.FinishReasonContentFilter: false,
	}
	for reason, wantSuccessful := range successful {
		if !reason.Valid() {
			t.Errorf("finish reason %q should be valid", reason)
		}
		if got := reason.IsSuccessful(); got != wantSuccessful {
			t.Errorf("finish reason %q: IsSuccessful() = %v, want %v", reason, got, wantSuccessful)
		}
	}
	for _, invalid := range []axiom.FinishReason{"", "error", "STOP"} {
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
		{string(axiom.RunStatusCreated), "created"},
		{string(axiom.RunPhaseCallingModel), "calling_model"},
		{string(axiom.StepKindTool), "tool"},
		{string(axiom.StepStatusSucceeded), "succeeded"},
		{string(axiom.MessageRoleAssistant), "assistant"},
		{string(axiom.FinishReasonContentFilter), "content_filter"},
		{string(axiom.ModelEventToolArgumentsDelta), "tool_arguments_delta"},
		{string(axiom.EventRunFailed), "run.failed"},
		{string(axiom.ErrorTool), "tool_error"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("enum value = %q, want %q", c.got, c.want)
		}
	}
}

func TestFailureHistoryPolicyZeroValueIsIsolate(t *testing.T) {
	var p axiom.FailureHistoryPolicy
	if p != axiom.FailureHistoryIsolate {
		t.Errorf("zero FailureHistoryPolicy = %v, want Isolate", p)
	}
	if !p.Valid() || !axiom.FailureHistoryRetain.Valid() {
		t.Error("Isolate and Retain should both be valid policies")
	}
	if axiom.FailureHistoryPolicy(2).Valid() {
		t.Error("policy value 2 should not be valid")
	}
}

func TestCallResultCorrelation(t *testing.T) {
	// One model step produces a tool call; one tool step executes it; one
	// tool message carries the correlated result. The correlation key is
	// (RunID, ModelStepID, ToolCallID) and must match across all three.
	modelStep := axiom.Step{
		ID: "step-1", Ordinal: 1, Kind: axiom.StepKindModel,
		Status: axiom.StepStatusSucceeded, Attempt: 1,
	}
	assistant := axiom.Message{
		ID: "msg-1", RunID: "run-1", Role: axiom.MessageRoleAssistant,
		ModelStepID: modelStep.ID,
		ToolCalls: []axiom.ToolCall{
			{ID: "call-1", Name: "calculator", Arguments: `{"a": 1}`},
		},
	}
	toolStep := axiom.Step{
		ID: "step-2", Ordinal: 2, Kind: axiom.StepKindTool,
		Status: axiom.StepStatusSucceeded, Attempt: 1,
		ModelStepID: modelStep.ID, ToolCallID: "call-1",
	}
	toolMsg := axiom.Message{
		ID: "msg-2", RunID: "run-1", Role: axiom.MessageRoleTool,
		ModelStepID: modelStep.ID,
		ToolResult: &axiom.ToolResult{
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
	running := axiom.RunSnapshot{
		ID: "run-1", SessionID: "sess-1",
		Status: axiom.RunStatusRunning, Phase: axiom.RunPhaseCallingModel,
	}
	if running.Status.IsTerminal() {
		t.Error("a Running Run must not be terminal")
	}
	terminal := axiom.RunSnapshot{
		ID: "run-1", SessionID: "sess-1",
		Status: axiom.RunStatusCompleted, Phase: "",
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
	snapshot := axiom.RunSnapshot{
		ID: "run-1", SessionID: "sess-1", Revision: 3,
		Config: axiom.RunConfig{
			AgentID: "agent-1", Instructions: "Be helpful.",
			ModelRef: "fake-model",
			Tools: []axiom.ToolDefinition{
				{Name: "calculator", InputSchema: json.RawMessage(`{"type":"object"}`)},
			},
			Limits:               axiom.RunLimits{MaxSteps: 5, Timeout: time.Minute},
			FailureHistoryPolicy: axiom.FailureHistoryIsolate,
		},
		Status: axiom.RunStatusCompleted, Phase: "",
		Steps: []axiom.Step{
			{ID: "step-1", Ordinal: 1, Kind: axiom.StepKindModel, Status: axiom.StepStatusSucceeded, Attempt: 1},
		},
		Transcript: []axiom.Message{
			{ID: "msg-1", RunID: "run-1", Role: axiom.MessageRoleUser, Text: "hi"},
		},
		Usage: axiom.UsageSummary{
			ModelInvocations: 1,
			Input:            axiom.TokenTally{KnownSum: 10, ReportedInvocations: 1},
			Output:           axiom.TokenTally{KnownSum: 20, ReportedInvocations: 1},
			Total:            axiom.TokenTally{KnownSum: 30, ReportedInvocations: 1},
		},
		CreatedAt: now, StartedAt: now, EndedAt: now,
		FinalMessageID: "msg-1",
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("RunSnapshot should marshal to JSON: %v", err)
	}
	var decoded axiom.RunSnapshot
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("RunSnapshot should unmarshal from JSON: %v", err)
	}
	if !reflect.DeepEqual(snapshot, decoded) {
		t.Errorf("JSON round trip changed the snapshot:\n got %+v\nwant %+v", decoded, snapshot)
	}
}

func TestSessionSnapshotSerializationRoundTrip(t *testing.T) {
	snapshot := axiom.SessionSnapshot{
		ID: "sess-1", AgentID: "agent-1", Revision: 2,
		History: []axiom.Message{
			{ID: "msg-1", RunID: "run-1", Role: axiom.MessageRoleUser, Text: "hi"},
		},
		FailureNotices: []axiom.RunFailureNotice{
			{
				RunID: "run-0", AfterMessageID: "msg-0",
				Status:              axiom.RunStatusFailed,
				Failure:             &axiom.RunError{Code: axiom.ErrorInternal, Message: "boom"},
				IncompleteToolBatch: true,
			},
		},
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("SessionSnapshot should marshal to JSON: %v", err)
	}
	var decoded axiom.SessionSnapshot
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("SessionSnapshot should unmarshal from JSON: %v", err)
	}
	if !reflect.DeepEqual(snapshot, decoded) {
		t.Errorf("JSON round trip changed the snapshot:\n got %+v\nwant %+v", decoded, snapshot)
	}
}
