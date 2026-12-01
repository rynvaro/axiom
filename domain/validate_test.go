package domain_test

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/rynvaro/axiom/domain"
)

func validLimits() domain.RunLimits {
	return domain.RunLimits{MaxSteps: 5, Timeout: time.Minute}
}

func validAgent() domain.AgentDefinition {
	return domain.AgentDefinition{
		ID: "agent-1", Instructions: "Be helpful.",
		ModelRef: "fake-model", DefaultLimits: validLimits(),
	}
}

func TestRunLimitsValidate(t *testing.T) {
	cases := []struct {
		name    string
		limits  domain.RunLimits
		wantErr bool
	}{
		{"valid", validLimits(), false},
		{"valid with invocation timeout", domain.RunLimits{MaxSteps: 1, Timeout: time.Second, InvocationTimeout: time.Second}, false},
		{"zero max steps", domain.RunLimits{MaxSteps: 0, Timeout: time.Minute}, true},
		{"negative max steps", domain.RunLimits{MaxSteps: -1, Timeout: time.Minute}, true},
		{"zero timeout", domain.RunLimits{MaxSteps: 5, Timeout: 0}, true},
		{"negative timeout", domain.RunLimits{MaxSteps: 5, Timeout: -time.Second}, true},
		{"negative invocation timeout", domain.RunLimits{MaxSteps: 5, Timeout: time.Minute, InvocationTimeout: -time.Second}, true},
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
			var runErr *domain.RunError
			if !errors.As(err, &runErr) || runErr.Code != domain.ErrorInvalidInput {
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
	agent.FailureHistoryPolicy = domain.FailureHistoryPolicy(7)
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
	req := domain.RunRequest{SessionID: "sess-1", Agent: validAgent(), Input: "hi"}
	if err := req.Validate(); err != nil {
		t.Errorf("valid request should validate: %v", err)
	}
	req.SessionID = ""
	if err := req.Validate(); err == nil {
		t.Error("request with empty SessionID should not validate")
	}
	req = domain.RunRequest{SessionID: "sess-1", Agent: validAgent(), Input: "hi"}
	req.Limits = &domain.RunLimits{MaxSteps: 0, Timeout: time.Minute}
	if err := req.Validate(); err == nil {
		t.Error("request with invalid Limits override should not validate")
	}
	req = domain.RunRequest{SessionID: "sess-1", Agent: validAgent(), Input: "hi"}
	unknown := domain.FailureHistoryPolicy(9)
	req.FailureHistoryPolicy = &unknown
	if err := req.Validate(); err == nil {
		t.Error("request with unknown policy override should not validate")
	}
	// An explicit Isolate override is valid even though it equals the
	// zero value: explicitness is what matters, not the value.
	req = domain.RunRequest{SessionID: "sess-1", Agent: validAgent(), Input: "hi"}
	isolate := domain.FailureHistoryIsolate
	req.FailureHistoryPolicy = &isolate
	if err := req.Validate(); err != nil {
		t.Errorf("request with explicit Isolate override should validate: %v", err)
	}
}

func TestToolDefinitionValidate(t *testing.T) {
	valid := domain.ToolDefinition{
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
		tool domain.ToolDefinition
	}{
		{"empty name", domain.ToolDefinition{InputSchema: []byte(`{"type":"object"}`)}},
		{"empty schema", domain.ToolDefinition{Name: "calculator"}},
		{"malformed JSON", domain.ToolDefinition{Name: "calculator", InputSchema: []byte(`{`)}},
		{"non-object root", domain.ToolDefinition{Name: "calculator", InputSchema: []byte(`[]`)}},
		{"missing type", domain.ToolDefinition{Name: "calculator", InputSchema: []byte(`{"properties":{}}`)}},
		{"wrong type", domain.ToolDefinition{Name: "calculator", InputSchema: []byte(`{"type":"string"}`)}},
		{"wrong dialect", domain.ToolDefinition{Name: "calculator", InputSchema: []byte(`{"$schema":"http://json-schema.org/draft-07/schema#","type":"object"}`)}},
	}
	for _, c := range cases {
		if err := c.tool.Validate(); err == nil {
			t.Errorf("%s: expected an error", c.name)
		}
	}
}

func TestStepValidate(t *testing.T) {
	model := domain.Step{ID: "step-1", Ordinal: 1, Kind: domain.StepKindModel, Status: domain.StepStatusRunning, Attempt: 1}
	if err := model.Validate(); err != nil {
		t.Errorf("valid model step should validate: %v", err)
	}
	tool := domain.Step{
		ID: "step-2", Ordinal: 2, Kind: domain.StepKindTool,
		Status: domain.StepStatusRunning, Attempt: 1,
		ModelStepID: "step-1", ToolCallID: "call-1",
	}
	if err := tool.Validate(); err != nil {
		t.Errorf("valid tool step should validate: %v", err)
	}
	cases := []struct {
		name string
		step domain.Step
	}{
		{"empty ID", domain.Step{Ordinal: 1, Kind: domain.StepKindModel, Status: domain.StepStatusRunning, Attempt: 1}},
		{"ordinal zero", domain.Step{ID: "s", Kind: domain.StepKindModel, Status: domain.StepStatusRunning, Attempt: 1}},
		{"unknown kind", domain.Step{ID: "s", Ordinal: 1, Kind: "other", Status: domain.StepStatusRunning, Attempt: 1}},
		{"unknown status", domain.Step{ID: "s", Ordinal: 1, Kind: domain.StepKindModel, Status: "done", Attempt: 1}},
		{"attempt zero", domain.Step{ID: "s", Ordinal: 1, Kind: domain.StepKindModel, Status: domain.StepStatusRunning, Attempt: 0}},
		{"attempt two", domain.Step{ID: "s", Ordinal: 1, Kind: domain.StepKindModel, Status: domain.StepStatusRunning, Attempt: 2}},
		{"model step with parent IDs", domain.Step{ID: "s", Ordinal: 1, Kind: domain.StepKindModel, Status: domain.StepStatusRunning, Attempt: 1, ModelStepID: "s0"}},
		{"tool step without parent IDs", domain.Step{ID: "s", Ordinal: 1, Kind: domain.StepKindTool, Status: domain.StepStatusRunning, Attempt: 1}},
		{"tool step without call ID", domain.Step{ID: "s", Ordinal: 1, Kind: domain.StepKindTool, Status: domain.StepStatusRunning, Attempt: 1, ModelStepID: "s0"}},
	}
	for _, c := range cases {
		if err := c.step.Validate(); err == nil {
			t.Errorf("%s: expected an error", c.name)
		}
	}
}

func TestMessageValidate(t *testing.T) {
	valid := []domain.Message{
		{ID: "m1", RunID: "run-1", Role: domain.MessageRoleUser, Text: "hi"},
		{ID: "m2", RunID: "run-1", Role: domain.MessageRoleAssistant, ModelStepID: "step-1", Text: "hello"},
		{ID: "m3", RunID: "run-1", Role: domain.MessageRoleAssistant, ModelStepID: "step-1", ToolCalls: []domain.ToolCall{{ID: "call-1", Name: "calculator", Arguments: "{}"}}},
		{ID: "m4", RunID: "run-1", Role: domain.MessageRoleAssistant, ModelStepID: "step-1", Text: "   "},
		// The same call ID in a different model step is fine: uniqueness
		// is required only within one assistant message.
		{ID: "m7", RunID: "run-1", Role: domain.MessageRoleAssistant, ModelStepID: "step-2", ToolCalls: []domain.ToolCall{{ID: "call-1", Name: "calculator", Arguments: "{}"}}},
		{
			ID: "m5", RunID: "run-1", Role: domain.MessageRoleTool, ModelStepID: "step-1",
			ToolResult: &domain.ToolResult{ModelStepID: "step-1", CallID: "call-1", Text: "2"},
		},
		{
			ID: "m6", RunID: "run-1", Role: domain.MessageRoleTool, ModelStepID: "step-1",
			ToolResult: &domain.ToolResult{
				ModelStepID: "step-1", CallID: "call-1",
				Failure: &domain.RunError{Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-1"}, Code: domain.ErrorTool, Message: "failed"},
			},
		},
		{
			// A nested Failure ToolCallID that matches the result's
			// CallID is valid; an empty nested ID is also allowed.
			ID: "m8", RunID: "run-1", Role: domain.MessageRoleTool, ModelStepID: "step-1",
			ToolResult: &domain.ToolResult{
				ModelStepID: "step-1", CallID: "call-1",
				Failure: &domain.RunError{Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-1"}, Code: domain.ErrorTool, Message: "failed", ToolCallID: "call-1"},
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
		msg  domain.Message
	}{
		{"empty ID", domain.Message{RunID: "run-1", Role: domain.MessageRoleUser, Text: "hi"}},
		{"empty RunID", domain.Message{ID: "m", Role: domain.MessageRoleUser, Text: "hi"}},
		{"unknown role", domain.Message{ID: "m", RunID: "run-1", Role: "narrator", Text: "hi"}},
		{"user with tool calls", domain.Message{ID: "m", RunID: "run-1", Role: domain.MessageRoleUser, Text: "hi", ToolCalls: []domain.ToolCall{{ID: "c", Name: "t"}}}},
		{"user with tool result", domain.Message{ID: "m", RunID: "run-1", Role: domain.MessageRoleUser, Text: "hi", ToolResult: &domain.ToolResult{ModelStepID: "s", CallID: "c"}}},
		{"assistant with tool result", domain.Message{ID: "m", RunID: "run-1", Role: domain.MessageRoleAssistant, ModelStepID: "s", Text: "hi", ToolResult: &domain.ToolResult{ModelStepID: "s", CallID: "c"}}},
		{"assistant without model step", domain.Message{ID: "m", RunID: "run-1", Role: domain.MessageRoleAssistant, Text: "hi"}},
		{"assistant empty response", domain.Message{ID: "m", RunID: "run-1", Role: domain.MessageRoleAssistant, ModelStepID: "s"}},
		{"assistant empty call", domain.Message{ID: "m", RunID: "run-1", Role: domain.MessageRoleAssistant, ModelStepID: "s", ToolCalls: []domain.ToolCall{{Name: "t"}}}},
		{"assistant duplicate call ID", domain.Message{ID: "m", RunID: "run-1", Role: domain.MessageRoleAssistant, ModelStepID: "s", ToolCalls: []domain.ToolCall{{ID: "c", Name: "t1"}, {ID: "c", Name: "t2"}}}},
		{"tool with text", domain.Message{ID: "m", RunID: "run-1", Role: domain.MessageRoleTool, ModelStepID: "s", Text: "2", ToolResult: &domain.ToolResult{ModelStepID: "s", CallID: "c"}}},
		{"tool without result", domain.Message{ID: "m", RunID: "run-1", Role: domain.MessageRoleTool, ModelStepID: "s"}},
		{"tool step mismatch", domain.Message{ID: "m", RunID: "run-1", Role: domain.MessageRoleTool, ModelStepID: "s1", ToolResult: &domain.ToolResult{ModelStepID: "s2", CallID: "c"}}},
		{"tool error with text", domain.Message{ID: "m", RunID: "run-1", Role: domain.MessageRoleTool, ModelStepID: "s", ToolResult: &domain.ToolResult{ModelStepID: "s", CallID: "c", Text: "partial", Failure: &domain.RunError{Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-1"}, Code: domain.ErrorTool, Message: "failed"}}}},
		{"tool unknown failure code", domain.Message{ID: "m", RunID: "run-1", Role: domain.MessageRoleTool, ModelStepID: "s", ToolResult: &domain.ToolResult{ModelStepID: "s", CallID: "c", Failure: &domain.RunError{Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-1"}, Code: "bogus", Message: "failed"}}}},
		{"tool failure call ID mismatch", domain.Message{ID: "m", RunID: "run-1", Role: domain.MessageRoleTool, ModelStepID: "s", ToolResult: &domain.ToolResult{ModelStepID: "s", CallID: "call-1", Failure: &domain.RunError{Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-1"}, Code: domain.ErrorTool, Message: "failed", ToolCallID: "call-2"}}}},
	}
	for _, c := range invalid {
		if err := c.msg.Validate(); err == nil {
			t.Errorf("%s: expected an error", c.name)
		}
	}
}

func TestRunConfigValidate(t *testing.T) {
	cfg := domain.RunConfig{
		AgentID: "agent-1", Instructions: "Be helpful.", ModelRef: "fake-model",
		Tools:  []domain.ToolDefinition{{Name: "calculator", InputSchema: []byte(`{"type":"object"}`)}},
		Limits: validLimits(),
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("valid run config should validate: %v", err)
	}
	cfg.AgentID = ""
	if err := cfg.Validate(); err == nil {
		t.Error("run config with empty AgentID should not validate")
	}
	cfg = domain.RunConfig{
		AgentID: "agent-1", Limits: validLimits(),
		Tools: []domain.ToolDefinition{{Name: "", InputSchema: []byte(`{"type":"object"}`)}},
	}
	if err := cfg.Validate(); err == nil {
		t.Error("run config with an invalid tool definition should not validate")
	}
}

func int64ptr(v int64) *int64 { return &v }

func TestUsageSummaryAdd(t *testing.T) {
	var summary domain.UsageSummary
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
	if err := summary.Add(&domain.Usage{InputTokens: int64ptr(10), OutputTokens: int64ptr(20), TotalTokens: int64ptr(30)}); err != nil {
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
	if err := summary.Add(&domain.Usage{InputTokens: int64ptr(0)}); err != nil {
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
	var summary domain.UsageSummary
	if err := summary.Add(&domain.Usage{InputTokens: int64ptr(5)}); err != nil {
		t.Fatalf("setup Add should not fail: %v", err)
	}
	before := summary
	// A negative value is a protocol error: the attempt is counted, but
	// all token tallies are left unchanged.
	err := summary.Add(&domain.Usage{InputTokens: int64ptr(-1), OutputTokens: int64ptr(7)})
	if err == nil {
		t.Fatal("Add with a negative value should fail")
	}
	var runErr *domain.RunError
	if !errors.As(err, &runErr) || runErr.Code != domain.ErrorProtocol {
		t.Errorf("negative usage should be a protocol_error RunError, got %v", err)
	}
	if summary.ModelInvocations != before.ModelInvocations+1 {
		t.Errorf("a failed Add must still count the attempt: ModelInvocations = %d, want %d", summary.ModelInvocations, before.ModelInvocations+1)
	}
	if summary.Input != before.Input || summary.Output != before.Output || summary.Total != before.Total {
		t.Errorf("a failed Add must leave all tallies unchanged:\n got %+v\nwant %+v", summary, before)
	}
	// An overflowing value is a protocol error with the same semantics.
	summary = domain.UsageSummary{Input: domain.TokenTally{KnownSum: math.MaxInt64 - 1, ReportedInvocations: 1}}
	before = summary
	err = summary.Add(&domain.Usage{InputTokens: int64ptr(2)})
	if err == nil {
		t.Fatal("Add with an overflowing value should fail")
	}
	if !errors.As(err, &runErr) || runErr.Code != domain.ErrorProtocol {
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
	var summary domain.UsageSummary
	if err := summary.Add(&domain.Usage{InputTokens: int64ptr(5)}); err != nil {
		t.Fatalf("setup Add should not fail: %v", err)
	}
	if err := summary.Add(&domain.Usage{InputTokens: int64ptr(-1)}); err == nil {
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
	summary := domain.UsageSummary{ModelInvocations: math.MaxInt}
	if err := summary.Add(nil); err == nil {
		t.Fatal("Add at the invocation counter maximum should fail")
	} else {
		var runErr *domain.RunError
		if !errors.As(err, &runErr) || runErr.Code != domain.ErrorProtocol {
			t.Errorf("counter overflow should be a protocol_error RunError, got %v", err)
		}
	}
	if summary.ModelInvocations != math.MaxInt {
		t.Errorf("ModelInvocations = %d, want %d (unchanged)", summary.ModelInvocations, math.MaxInt)
	}
	// A report counter at its maximum rejects the report, but the
	// attempt itself is still counted and other tallies are untouched.
	summary = domain.UsageSummary{Input: domain.TokenTally{KnownSum: 5, ReportedInvocations: math.MaxInt}}
	if err := summary.Add(&domain.Usage{InputTokens: int64ptr(1)}); err == nil {
		t.Fatal("Add with a report counter at its maximum should fail")
	}
	if summary.ModelInvocations != 1 {
		t.Errorf("ModelInvocations = %d, want 1", summary.ModelInvocations)
	}
	if summary.Input.KnownSum != 5 || summary.Input.ReportedInvocations != math.MaxInt {
		t.Errorf("input tally = %+v, want KnownSum 5 and %d reports (unchanged)", summary.Input, math.MaxInt)
	}
}
