package axiom_test

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/rynvaro/axiom"
)

func validLimits() axiom.RunLimits {
	return axiom.RunLimits{MaxSteps: 5, Timeout: time.Minute}
}

func validAgent() axiom.AgentDefinition {
	return axiom.AgentDefinition{
		ID: "agent-1", Instructions: "Be helpful.",
		ModelRef: "fake-model", DefaultLimits: validLimits(),
	}
}

func TestRunLimitsValidate(t *testing.T) {
	cases := []struct {
		name    string
		limits  axiom.RunLimits
		wantErr bool
	}{
		{"valid", validLimits(), false},
		{"valid with invocation timeout", axiom.RunLimits{MaxSteps: 1, Timeout: time.Second, InvocationTimeout: time.Second}, false},
		{"zero max steps", axiom.RunLimits{MaxSteps: 0, Timeout: time.Minute}, true},
		{"negative max steps", axiom.RunLimits{MaxSteps: -1, Timeout: time.Minute}, true},
		{"zero timeout", axiom.RunLimits{MaxSteps: 5, Timeout: 0}, true},
		{"negative timeout", axiom.RunLimits{MaxSteps: 5, Timeout: -time.Second}, true},
		{"negative invocation timeout", axiom.RunLimits{MaxSteps: 5, Timeout: time.Minute, InvocationTimeout: -time.Second}, true},
	}
	for _, c := range cases {
		err := c.limits.Validate()
		if c.wantErr && err == nil {
			t.Errorf("%s: expected an error", c.name)
		}
		if !c.wantErr && err != nil {
			t.Errorf("%s: unexpected error: %v", c.name, err)
		}
		if err != nil {
			var runErr *axiom.RunError
			if !errors.As(err, &runErr) || runErr.Code != axiom.ErrorInvalidInput {
				t.Errorf("%s: error should be an invalid_input RunError, got %v", c.name, err)
			}
		}
	}
}

func TestAgentDefinitionValidate(t *testing.T) {
	agent := validAgent()
	if err := agent.Validate(); err != nil {
		t.Errorf("valid agent should validate: %v", err)
	}
	agent.ID = ""
	if err := agent.Validate(); err == nil {
		t.Error("agent with empty ID should not validate")
	}
	agent = validAgent()
	agent.DefaultLimits.MaxSteps = 0
	if err := agent.Validate(); err == nil {
		t.Error("agent with invalid limits should not validate")
	}
	agent = validAgent()
	agent.FailureHistoryPolicy = axiom.FailureHistoryPolicy(7)
	if err := agent.Validate(); err == nil {
		t.Error("agent with unknown policy should not validate")
	}
	agent = validAgent()
	agent.AllowedTools = []string{"calculator", ""}
	if err := agent.Validate(); err == nil {
		t.Error("agent with an empty allowed tool name should not validate")
	}
}

func TestRunRequestValidate(t *testing.T) {
	req := axiom.RunRequest{SessionID: "sess-1", Agent: validAgent(), Input: "hi"}
	if err := req.Validate(); err != nil {
		t.Errorf("valid request should validate: %v", err)
	}
	req.SessionID = ""
	if err := req.Validate(); err == nil {
		t.Error("request with empty SessionID should not validate")
	}
	req = axiom.RunRequest{SessionID: "sess-1", Agent: validAgent(), Input: "hi"}
	req.Limits = &axiom.RunLimits{MaxSteps: 0, Timeout: time.Minute}
	if err := req.Validate(); err == nil {
		t.Error("request with invalid Limits override should not validate")
	}
	req = axiom.RunRequest{SessionID: "sess-1", Agent: validAgent(), Input: "hi"}
	unknown := axiom.FailureHistoryPolicy(9)
	req.FailureHistoryPolicy = &unknown
	if err := req.Validate(); err == nil {
		t.Error("request with unknown policy override should not validate")
	}
	// An explicit Isolate override is valid even though it equals the
	// zero value: explicitness is what matters, not the value.
	req = axiom.RunRequest{SessionID: "sess-1", Agent: validAgent(), Input: "hi"}
	isolate := axiom.FailureHistoryIsolate
	req.FailureHistoryPolicy = &isolate
	if err := req.Validate(); err != nil {
		t.Errorf("request with explicit Isolate override should validate: %v", err)
	}
}

func TestToolDefinitionValidate(t *testing.T) {
	valid := axiom.ToolDefinition{
		Name:        "calculator",
		Description: "Adds numbers.",
		InputSchema: []byte(`{"type":"object","properties":{"a":{"type":"number"}},"required":["a"]}`),
	}
	if err := valid.Validate(); err != nil {
		t.Errorf("valid tool definition should validate: %v", err)
	}
	withDialect := valid
	withDialect.InputSchema = []byte(`{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object"}`)
	if err := withDialect.Validate(); err != nil {
		t.Errorf("tool definition with the 2020-12 $schema should validate: %v", err)
	}
	cases := []struct {
		name string
		tool axiom.ToolDefinition
	}{
		{"empty name", axiom.ToolDefinition{InputSchema: []byte(`{"type":"object"}`)}},
		{"empty schema", axiom.ToolDefinition{Name: "calculator"}},
		{"malformed JSON", axiom.ToolDefinition{Name: "calculator", InputSchema: []byte(`{`)}},
		{"non-object root", axiom.ToolDefinition{Name: "calculator", InputSchema: []byte(`[]`)}},
		{"missing type", axiom.ToolDefinition{Name: "calculator", InputSchema: []byte(`{"properties":{}}`)}},
		{"wrong type", axiom.ToolDefinition{Name: "calculator", InputSchema: []byte(`{"type":"string"}`)}},
		{"wrong dialect", axiom.ToolDefinition{Name: "calculator", InputSchema: []byte(`{"$schema":"http://json-schema.org/draft-07/schema#","type":"object"}`)}},
	}
	for _, c := range cases {
		if err := c.tool.Validate(); err == nil {
			t.Errorf("%s: expected an error", c.name)
		}
	}
}

func TestStepValidate(t *testing.T) {
	model := axiom.Step{ID: "step-1", Ordinal: 1, Kind: axiom.StepKindModel, Status: axiom.StepStatusRunning, Attempt: 1}
	if err := model.Validate(); err != nil {
		t.Errorf("valid model step should validate: %v", err)
	}
	tool := axiom.Step{
		ID: "step-2", Ordinal: 2, Kind: axiom.StepKindTool,
		Status: axiom.StepStatusRunning, Attempt: 1,
		ModelStepID: "step-1", ToolCallID: "call-1",
	}
	if err := tool.Validate(); err != nil {
		t.Errorf("valid tool step should validate: %v", err)
	}
	cases := []struct {
		name string
		step axiom.Step
	}{
		{"empty ID", axiom.Step{Ordinal: 1, Kind: axiom.StepKindModel, Status: axiom.StepStatusRunning, Attempt: 1}},
		{"ordinal zero", axiom.Step{ID: "s", Kind: axiom.StepKindModel, Status: axiom.StepStatusRunning, Attempt: 1}},
		{"unknown kind", axiom.Step{ID: "s", Ordinal: 1, Kind: "other", Status: axiom.StepStatusRunning, Attempt: 1}},
		{"unknown status", axiom.Step{ID: "s", Ordinal: 1, Kind: axiom.StepKindModel, Status: "done", Attempt: 1}},
		{"attempt zero", axiom.Step{ID: "s", Ordinal: 1, Kind: axiom.StepKindModel, Status: axiom.StepStatusRunning, Attempt: 0}},
		{"attempt two", axiom.Step{ID: "s", Ordinal: 1, Kind: axiom.StepKindModel, Status: axiom.StepStatusRunning, Attempt: 2}},
		{"model step with parent IDs", axiom.Step{ID: "s", Ordinal: 1, Kind: axiom.StepKindModel, Status: axiom.StepStatusRunning, Attempt: 1, ModelStepID: "s0"}},
		{"tool step without parent IDs", axiom.Step{ID: "s", Ordinal: 1, Kind: axiom.StepKindTool, Status: axiom.StepStatusRunning, Attempt: 1}},
		{"tool step without call ID", axiom.Step{ID: "s", Ordinal: 1, Kind: axiom.StepKindTool, Status: axiom.StepStatusRunning, Attempt: 1, ModelStepID: "s0"}},
	}
	for _, c := range cases {
		if err := c.step.Validate(); err == nil {
			t.Errorf("%s: expected an error", c.name)
		}
	}
}

func TestMessageValidate(t *testing.T) {
	valid := []axiom.Message{
		{ID: "m1", RunID: "run-1", Role: axiom.MessageRoleUser, Text: "hi"},
		{ID: "m2", RunID: "run-1", Role: axiom.MessageRoleAssistant, ModelStepID: "step-1", Text: "hello"},
		{ID: "m3", RunID: "run-1", Role: axiom.MessageRoleAssistant, ModelStepID: "step-1", ToolCalls: []axiom.ToolCall{{ID: "call-1", Name: "calculator", Arguments: "{}"}}},
		{ID: "m4", RunID: "run-1", Role: axiom.MessageRoleAssistant, ModelStepID: "step-1", Text: "   "},
		// The same call ID in a different model step is fine: uniqueness
		// is required only within one assistant message.
		{ID: "m7", RunID: "run-1", Role: axiom.MessageRoleAssistant, ModelStepID: "step-2", ToolCalls: []axiom.ToolCall{{ID: "call-1", Name: "calculator", Arguments: "{}"}}},
		{
			ID: "m5", RunID: "run-1", Role: axiom.MessageRoleTool, ModelStepID: "step-1",
			ToolResult: &axiom.ToolResult{ModelStepID: "step-1", CallID: "call-1", Text: "2"},
		},
		{
			ID: "m6", RunID: "run-1", Role: axiom.MessageRoleTool, ModelStepID: "step-1",
			ToolResult: &axiom.ToolResult{
				ModelStepID: "step-1", CallID: "call-1",
				Failure: &axiom.RunError{Code: axiom.ErrorTool, Message: "failed"},
			},
		},
		{
			// A nested Failure ToolCallID that matches the result's
			// CallID is valid; an empty nested ID is also allowed.
			ID: "m8", RunID: "run-1", Role: axiom.MessageRoleTool, ModelStepID: "step-1",
			ToolResult: &axiom.ToolResult{
				ModelStepID: "step-1", CallID: "call-1",
				Failure: &axiom.RunError{Code: axiom.ErrorTool, Message: "failed", ToolCallID: "call-1"},
			},
		},
	}
	for i, msg := range valid {
		if err := msg.Validate(); err != nil {
			t.Errorf("valid message %d (%s) should validate: %v", i, msg.Role, err)
		}
	}
	invalid := []struct {
		name string
		msg  axiom.Message
	}{
		{"empty ID", axiom.Message{RunID: "run-1", Role: axiom.MessageRoleUser, Text: "hi"}},
		{"empty RunID", axiom.Message{ID: "m", Role: axiom.MessageRoleUser, Text: "hi"}},
		{"unknown role", axiom.Message{ID: "m", RunID: "run-1", Role: "narrator", Text: "hi"}},
		{"user with tool calls", axiom.Message{ID: "m", RunID: "run-1", Role: axiom.MessageRoleUser, Text: "hi", ToolCalls: []axiom.ToolCall{{ID: "c", Name: "t"}}}},
		{"user with tool result", axiom.Message{ID: "m", RunID: "run-1", Role: axiom.MessageRoleUser, Text: "hi", ToolResult: &axiom.ToolResult{ModelStepID: "s", CallID: "c"}}},
		{"assistant with tool result", axiom.Message{ID: "m", RunID: "run-1", Role: axiom.MessageRoleAssistant, ModelStepID: "s", Text: "hi", ToolResult: &axiom.ToolResult{ModelStepID: "s", CallID: "c"}}},
		{"assistant without model step", axiom.Message{ID: "m", RunID: "run-1", Role: axiom.MessageRoleAssistant, Text: "hi"}},
		{"assistant empty response", axiom.Message{ID: "m", RunID: "run-1", Role: axiom.MessageRoleAssistant, ModelStepID: "s"}},
		{"assistant empty call", axiom.Message{ID: "m", RunID: "run-1", Role: axiom.MessageRoleAssistant, ModelStepID: "s", ToolCalls: []axiom.ToolCall{{Name: "t"}}}},
		{"assistant duplicate call ID", axiom.Message{ID: "m", RunID: "run-1", Role: axiom.MessageRoleAssistant, ModelStepID: "s", ToolCalls: []axiom.ToolCall{{ID: "c", Name: "t1"}, {ID: "c", Name: "t2"}}}},
		{"tool with text", axiom.Message{ID: "m", RunID: "run-1", Role: axiom.MessageRoleTool, ModelStepID: "s", Text: "2", ToolResult: &axiom.ToolResult{ModelStepID: "s", CallID: "c"}}},
		{"tool without result", axiom.Message{ID: "m", RunID: "run-1", Role: axiom.MessageRoleTool, ModelStepID: "s"}},
		{"tool step mismatch", axiom.Message{ID: "m", RunID: "run-1", Role: axiom.MessageRoleTool, ModelStepID: "s1", ToolResult: &axiom.ToolResult{ModelStepID: "s2", CallID: "c"}}},
		{"tool error with text", axiom.Message{ID: "m", RunID: "run-1", Role: axiom.MessageRoleTool, ModelStepID: "s", ToolResult: &axiom.ToolResult{ModelStepID: "s", CallID: "c", Text: "partial", Failure: &axiom.RunError{Code: axiom.ErrorTool, Message: "failed"}}}},
		{"tool unknown failure code", axiom.Message{ID: "m", RunID: "run-1", Role: axiom.MessageRoleTool, ModelStepID: "s", ToolResult: &axiom.ToolResult{ModelStepID: "s", CallID: "c", Failure: &axiom.RunError{Code: "bogus", Message: "failed"}}}},
		{"tool failure call ID mismatch", axiom.Message{ID: "m", RunID: "run-1", Role: axiom.MessageRoleTool, ModelStepID: "s", ToolResult: &axiom.ToolResult{ModelStepID: "s", CallID: "call-1", Failure: &axiom.RunError{Code: axiom.ErrorTool, Message: "failed", ToolCallID: "call-2"}}}},
	}
	for _, c := range invalid {
		if err := c.msg.Validate(); err == nil {
			t.Errorf("%s: expected an error", c.name)
		}
	}
}

func TestRunConfigValidate(t *testing.T) {
	cfg := axiom.RunConfig{
		AgentID: "agent-1", Instructions: "Be helpful.", ModelRef: "fake-model",
		Tools:  []axiom.ToolDefinition{{Name: "calculator", InputSchema: []byte(`{"type":"object"}`)}},
		Limits: validLimits(),
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("valid run config should validate: %v", err)
	}
	cfg.AgentID = ""
	if err := cfg.Validate(); err == nil {
		t.Error("run config with empty AgentID should not validate")
	}
	cfg = axiom.RunConfig{
		AgentID: "agent-1", Limits: validLimits(),
		Tools: []axiom.ToolDefinition{{Name: "", InputSchema: []byte(`{"type":"object"}`)}},
	}
	if err := cfg.Validate(); err == nil {
		t.Error("run config with an invalid tool definition should not validate")
	}
}

func int64ptr(v int64) *int64 { return &v }

func TestUsageSummaryAdd(t *testing.T) {
	var summary axiom.UsageSummary
	// A failed attempt reports no usage but still counts as one model
	// invocation.
	if err := summary.Add(nil); err != nil {
		t.Fatalf("Add(nil) should not fail: %v", err)
	}
	if summary.ModelInvocations != 1 {
		t.Errorf("ModelInvocations = %d, want 1", summary.ModelInvocations)
	}
	if summary.Input.ReportedInvocations != 0 || summary.Input.KnownSum != 0 {
		t.Error("Add(nil) must not change any tally")
	}
	// A completed invocation reports all three dimensions.
	if err := summary.Add(&axiom.Usage{InputTokens: int64ptr(10), OutputTokens: int64ptr(20), TotalTokens: int64ptr(30)}); err != nil {
		t.Fatalf("Add with values should not fail: %v", err)
	}
	if summary.ModelInvocations != 2 {
		t.Errorf("ModelInvocations = %d, want 2", summary.ModelInvocations)
	}
	if summary.Input.KnownSum != 10 || summary.Input.ReportedInvocations != 1 {
		t.Errorf("input tally = %+v, want KnownSum 10 and 1 report", summary.Input)
	}
	if summary.Total.KnownSum != 30 || summary.Total.ReportedInvocations != 1 {
		t.Errorf("total tally = %+v, want KnownSum 30 and 1 report", summary.Total)
	}
	// Zero is a reported value, distinct from unknown: it increments the
	// report count without changing the sum.
	if err := summary.Add(&axiom.Usage{InputTokens: int64ptr(0)}); err != nil {
		t.Fatalf("Add with zero should not fail: %v", err)
	}
	if summary.Input.KnownSum != 10 || summary.Input.ReportedInvocations != 2 {
		t.Errorf("input tally after zero report = %+v, want KnownSum 10 and 2 reports", summary.Input)
	}
	if summary.Output.ReportedInvocations != 1 {
		t.Errorf("output tally should be untouched by a partial report, got %+v", summary.Output)
	}
}

func TestUsageSummaryAddRejectsInvalidValues(t *testing.T) {
	var summary axiom.UsageSummary
	if err := summary.Add(&axiom.Usage{InputTokens: int64ptr(5)}); err != nil {
		t.Fatalf("setup Add should not fail: %v", err)
	}
	before := summary
	// A negative value is a protocol error: the attempt is counted, but
	// all token tallies are left unchanged.
	err := summary.Add(&axiom.Usage{InputTokens: int64ptr(-1), OutputTokens: int64ptr(7)})
	if err == nil {
		t.Fatal("Add with a negative value should fail")
	}
	var runErr *axiom.RunError
	if !errors.As(err, &runErr) || runErr.Code != axiom.ErrorProtocol {
		t.Errorf("negative usage should be a protocol_error RunError, got %v", err)
	}
	if summary.ModelInvocations != before.ModelInvocations+1 {
		t.Errorf("a failed Add must still count the attempt: ModelInvocations = %d, want %d", summary.ModelInvocations, before.ModelInvocations+1)
	}
	if summary.Input != before.Input || summary.Output != before.Output || summary.Total != before.Total {
		t.Errorf("a failed Add must leave all tallies unchanged:\n got %+v\nwant %+v", summary, before)
	}
	// An overflowing value is a protocol error with the same semantics.
	summary = axiom.UsageSummary{Input: axiom.TokenTally{KnownSum: math.MaxInt64 - 1, ReportedInvocations: 1}}
	before = summary
	err = summary.Add(&axiom.Usage{InputTokens: int64ptr(2)})
	if err == nil {
		t.Fatal("Add with an overflowing value should fail")
	}
	if !errors.As(err, &runErr) || runErr.Code != axiom.ErrorProtocol {
		t.Errorf("overflowing usage should be a protocol_error RunError, got %v", err)
	}
	if summary.ModelInvocations != before.ModelInvocations+1 {
		t.Errorf("an overflowing Add must still count the attempt: ModelInvocations = %d, want %d", summary.ModelInvocations, before.ModelInvocations+1)
	}
	if summary.Input != before.Input || summary.Output != before.Output || summary.Total != before.Total {
		t.Errorf("an overflowing Add must leave all tallies unchanged:\n got %+v\nwant %+v", summary, before)
	}
}

// TestUsageSummaryAddCountsAttemptOnInvalidReport is the regression test
// for the review finding that an invalid report used to leave
// ModelInvocations unchanged: after one valid report and one invalid
// report, ReportedInvocations must stay below ModelInvocations, so the
// known subtotal is never mistaken for an exact total.
func TestUsageSummaryAddCountsAttemptOnInvalidReport(t *testing.T) {
	var summary axiom.UsageSummary
	if err := summary.Add(&axiom.Usage{InputTokens: int64ptr(5)}); err != nil {
		t.Fatalf("setup Add should not fail: %v", err)
	}
	if err := summary.Add(&axiom.Usage{InputTokens: int64ptr(-1)}); err == nil {
		t.Fatal("Add with a negative value should fail")
	}
	if summary.ModelInvocations != 2 {
		t.Errorf("ModelInvocations = %d, want 2 (one valid, one invalid attempt)", summary.ModelInvocations)
	}
	if summary.Input.KnownSum != 5 || summary.Input.ReportedInvocations != 1 {
		t.Errorf("input tally = %+v, want KnownSum 5 and 1 report", summary.Input)
	}
	if summary.Input.ReportedInvocations == summary.ModelInvocations {
		t.Error("ReportedInvocations must not equal ModelInvocations while an invalid report was discarded")
	}
}

func TestUsageSummaryAddCounterOverflow(t *testing.T) {
	// An invocation counter at its maximum cannot count another
	// attempt; the overflow is a protocol error and nothing changes.
	summary := axiom.UsageSummary{ModelInvocations: math.MaxInt}
	if err := summary.Add(nil); err == nil {
		t.Fatal("Add at the invocation counter maximum should fail")
	} else {
		var runErr *axiom.RunError
		if !errors.As(err, &runErr) || runErr.Code != axiom.ErrorProtocol {
			t.Errorf("counter overflow should be a protocol_error RunError, got %v", err)
		}
	}
	if summary.ModelInvocations != math.MaxInt {
		t.Errorf("ModelInvocations = %d, want %d (unchanged)", summary.ModelInvocations, math.MaxInt)
	}
	// A report counter at its maximum rejects the report, but the
	// attempt itself is still counted and other tallies are untouched.
	summary = axiom.UsageSummary{Input: axiom.TokenTally{KnownSum: 5, ReportedInvocations: math.MaxInt}}
	if err := summary.Add(&axiom.Usage{InputTokens: int64ptr(1)}); err == nil {
		t.Fatal("Add with a report counter at its maximum should fail")
	}
	if summary.ModelInvocations != 1 {
		t.Errorf("ModelInvocations = %d, want 1", summary.ModelInvocations)
	}
	if summary.Input.KnownSum != 5 || summary.Input.ReportedInvocations != math.MaxInt {
		t.Errorf("input tally = %+v, want KnownSum 5 and %d reports (unchanged)", summary.Input, math.MaxInt)
	}
}
