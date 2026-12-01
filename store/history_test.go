package store

import (
	"testing"

	"github.com/rynvaro/axiom/domain"
)

func historyRun(status domain.RunStatus, policy domain.FailureHistoryPolicy, transcript []domain.Message) domain.RunSnapshot {
	return domain.RunSnapshot{
		Ref:        domain.RunRef{SessionID: "sess-1", RunID: "run-1"},
		Config:     domain.RunConfig{AgentID: "agent-1", FailureHistoryPolicy: policy},
		Status:     status,
		Transcript: transcript,
		Failure:    &domain.RunError{Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-1"}, Code: domain.ErrorModel, Message: "boom"},
	}
}

func userMsg(id, runID string) domain.Message {
	return domain.Message{ID: id, RunID: runID, Role: domain.MessageRoleUser, Text: "hi"}
}

func assistantTextMsg(id, runID, stepID string) domain.Message {
	return domain.Message{ID: id, RunID: runID, Role: domain.MessageRoleAssistant, ModelStepID: stepID, Text: "answer"}
}

func assistantCallsMsg(id, runID, stepID string, calls []domain.ToolCall) domain.Message {
	return domain.Message{ID: id, RunID: runID, Role: domain.MessageRoleAssistant, ModelStepID: stepID, ToolCalls: calls}
}

func toolMsg(id, runID, stepID, callID, text string) domain.Message {
	return domain.Message{ID: id, RunID: runID, Role: domain.MessageRoleTool, ModelStepID: stepID, ToolResult: &domain.ToolResult{ModelStepID: stepID, CallID: callID, Text: text}}
}

func messageIDs(msgs []domain.Message) []string {
	ids := make([]string, len(msgs))
	for i, m := range msgs {
		ids[i] = m.ID
	}
	return ids
}

func equalIDs(t *testing.T, got []domain.Message, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("messages = %v, want %v", messageIDs(got), want)
		return
	}
	for i, id := range want {
		if got[i].ID != id {
			t.Errorf("messages = %v, want %v", messageIDs(got), want)
			return
		}
	}
}

func TestTerminalHistoryCompleted(t *testing.T) {
	transcript := []domain.Message{
		userMsg("m1", "run-1"),
		assistantTextMsg("m2", "run-1", "step-1"),
		assistantCallsMsg("m3", "run-1", "step-2", []domain.ToolCall{{ID: "c1", Name: "calculator", Arguments: "{}"}, {ID: "c2", Name: "calculator", Arguments: "{}"}}),
		toolMsg("m4", "run-1", "step-2", "c1", "2"),
		toolMsg("m5", "run-1", "step-2", "c2", "3"),
		assistantTextMsg("m6", "run-1", "step-3"),
	}
	msgs, notice, err := TerminalHistory(historyRun(domain.RunStatusCompleted, domain.FailureHistoryIsolate, transcript))
	if err != nil {
		t.Fatalf("TerminalHistory should not fail: %v", err)
	}
	if notice != nil {
		t.Errorf("completed Run should publish no notice, got %+v", notice)
	}
	equalIDs(t, msgs, []string{"m1", "m2", "m3", "m4", "m5", "m6"})
}

func TestTerminalHistoryCompletedRejectsInvalidTranscript(t *testing.T) {
	cases := []struct {
		name       string
		transcript []domain.Message
	}{
		{"empty transcript", nil},
		{"incomplete batch", []domain.Message{
			userMsg("m1", "run-1"),
			assistantCallsMsg("m2", "run-1", "step-1", []domain.ToolCall{{ID: "c1", Name: "calculator"}}),
		}},
		{"dangling tool message", []domain.Message{
			userMsg("m1", "run-1"),
			toolMsg("m2", "run-1", "step-1", "c1", "2"),
		}},
		{"duplicate result", []domain.Message{
			userMsg("m1", "run-1"),
			assistantCallsMsg("m2", "run-1", "step-1", []domain.ToolCall{{ID: "c1", Name: "calculator"}}),
			toolMsg("m3", "run-1", "step-1", "c1", "2"),
			toolMsg("m4", "run-1", "step-1", "c1", "2"),
		}},
		{"message from another Run", []domain.Message{
			userMsg("m1", "run-1"),
			assistantTextMsg("m2", "run-2", "step-1"),
		}},
		{"unrelated result in the batch window", []domain.Message{
			userMsg("m1", "run-1"),
			assistantCallsMsg("m2", "run-1", "step-1", []domain.ToolCall{{ID: "c1", Name: "calculator"}}),
			toolMsg("m3", "run-1", "step-1", "c9", "2"),
		}},
		{"reversed tool results", []domain.Message{
			userMsg("m1", "run-1"),
			assistantCallsMsg("m2", "run-1", "step-1", []domain.ToolCall{{ID: "c1", Name: "calculator"}, {ID: "c2", Name: "calculator"}}),
			toolMsg("m3", "run-1", "step-1", "c2", "3"),
			toolMsg("m4", "run-1", "step-1", "c1", "2"),
		}},
		{"duplicate message ID", []domain.Message{
			userMsg("m1", "run-1"),
			assistantTextMsg("m1", "run-1", "step-1"),
		}},
		{"duplicate message ID inside a tool batch", []domain.Message{
			userMsg("m1", "run-1"),
			assistantCallsMsg("m2", "run-1", "step-1", []domain.ToolCall{{ID: "c1", Name: "calculator"}}),
			toolMsg("m1", "run-1", "step-1", "c1", "2"),
		}},
		{"duplicate result Message ID in one batch", []domain.Message{
			userMsg("m1", "run-1"),
			assistantCallsMsg("m2", "run-1", "step-1", []domain.ToolCall{{ID: "c1", Name: "calculator"}, {ID: "c2", Name: "calculator"}}),
			toolMsg("m3", "run-1", "step-1", "c1", "2"),
			toolMsg("m3", "run-1", "step-1", "c2", "3"),
		}},
	}
	for _, c := range cases {
		if _, _, err := TerminalHistory(historyRun(domain.RunStatusCompleted, domain.FailureHistoryIsolate, c.transcript)); err == nil {
			t.Errorf("%s: expected an error", c.name)
		}
	}
}

func TestTerminalHistoryNonTerminalAndBadPolicy(t *testing.T) {
	if _, _, err := TerminalHistory(historyRun(domain.RunStatusRunning, domain.FailureHistoryIsolate, nil)); err == nil {
		t.Error("non-terminal Run: expected an error")
	}
	run := historyRun(domain.RunStatusFailed, domain.FailureHistoryPolicy(99), nil)
	if _, _, err := TerminalHistory(run); err == nil {
		t.Error("unknown policy: expected an error")
	}
	run = historyRun(domain.RunStatusFailed, domain.FailureHistoryIsolate, nil)
	run.Ref = domain.RunRef{}
	if _, _, err := TerminalHistory(run); err == nil {
		t.Error("empty Ref: expected an error")
	}
}

func TestTerminalHistoryIsolatePublishesNothing(t *testing.T) {
	for _, status := range []domain.RunStatus{domain.RunStatusFailed, domain.RunStatusCancelled} {
		msgs, notice, err := TerminalHistory(historyRun(status, domain.FailureHistoryIsolate, []domain.Message{userMsg("m1", "run-1")}))
		if err != nil {
			t.Fatalf("%s: TerminalHistory should not fail: %v", status, err)
		}
		if len(msgs) != 0 || notice != nil {
			t.Errorf("%s: isolate should publish nothing, got %v / %+v", status, messageIDs(msgs), notice)
		}
	}
}

func TestTerminalHistoryRetainCompletePrefix(t *testing.T) {
	transcript := []domain.Message{
		userMsg("m1", "run-1"),
		assistantTextMsg("m2", "run-1", "step-1"),
		assistantCallsMsg("m3", "run-1", "step-2", []domain.ToolCall{{ID: "c1", Name: "calculator", Arguments: "{}"}, {ID: "c2", Name: "calculator", Arguments: "{}"}}),
		toolMsg("m4", "run-1", "step-2", "c1", "2"),
		toolMsg("m5", "run-1", "step-2", "c2", "3"),
		assistantCallsMsg("m6", "run-1", "step-3", []domain.ToolCall{{ID: "c3", Name: "calculator", Arguments: "{}"}, {ID: "c4", Name: "calculator", Arguments: "{}"}}),
		toolMsg("m7", "run-1", "step-3", "c3", "4"),
	}
	msgs, notice, err := TerminalHistory(historyRun(domain.RunStatusFailed, domain.FailureHistoryRetain, transcript))
	if err != nil {
		t.Fatalf("TerminalHistory should not fail: %v", err)
	}
	// The complete batch is retained; the incomplete batch (c4 has no
	// result) and everything after it are excluded.
	equalIDs(t, msgs, []string{"m1", "m2", "m3", "m4", "m5"})
	if notice == nil {
		t.Fatal("want a failure notice")
	}
	if notice.Ref != (domain.RunRef{SessionID: "sess-1", RunID: "run-1"}) || notice.Status != domain.RunStatusFailed {
		t.Errorf("notice = %+v, want run-1/failed", notice)
	}
	if notice.Failure == nil || notice.Failure.Code != domain.ErrorModel || notice.Failure.Message != "boom" {
		t.Errorf("notice failure = %+v, want model_error/boom", notice.Failure)
	}
	if notice.Failure.Ref != (domain.RunRef{SessionID: "sess-1", RunID: "run-1"}) {
		t.Errorf("notice failure Ref = %+v, want the Run's Ref", notice.Failure.Ref)
	}
	if notice.AfterMessageID != "m5" {
		t.Errorf("notice AfterMessageID = %q, want m5", notice.AfterMessageID)
	}
	if !notice.IncompleteToolBatch {
		t.Error("notice should flag the omitted incomplete tool batch")
	}
}

func TestTerminalHistoryRetainPrefixCases(t *testing.T) {
	cases := []struct {
		name       string
		transcript []domain.Message
		wantIDs    []string
		wantAfter  string
		incomplete bool
	}{
		{
			"user input only",
			[]domain.Message{userMsg("m1", "run-1")},
			[]string{"m1"}, "m1", false,
		},
		{
			"empty prefix: first batch incomplete",
			[]domain.Message{assistantCallsMsg("m1", "run-1", "step-1", []domain.ToolCall{{ID: "c1", Name: "calculator"}})},
			nil, "", true,
		},
		{
			"duplicate results exclude the batch",
			[]domain.Message{
				userMsg("m1", "run-1"),
				assistantCallsMsg("m2", "run-1", "step-1", []domain.ToolCall{{ID: "c1", Name: "calculator"}}),
				toolMsg("m3", "run-1", "step-1", "c1", "2"),
				toolMsg("m4", "run-1", "step-1", "c1", "2"),
			},
			[]string{"m1"}, "m1", true,
		},
		{
			"dangling tool message is never published",
			[]domain.Message{
				userMsg("m1", "run-1"),
				toolMsg("m2", "run-1", "step-1", "c1", "2"),
				assistantTextMsg("m3", "run-1", "step-2"),
			},
			[]string{"m1"}, "m1", true,
		},
		{
			"unrelated result in the batch window excludes the batch",
			[]domain.Message{
				userMsg("m1", "run-1"),
				assistantCallsMsg("m2", "run-1", "step-1", []domain.ToolCall{{ID: "c1", Name: "calculator"}}),
				toolMsg("m3", "run-1", "step-1", "c9", "2"),
			},
			[]string{"m1"}, "m1", true,
		},
		{
			"result from another Run is never published",
			[]domain.Message{
				userMsg("m1", "run-1"),
				assistantCallsMsg("m2", "run-1", "step-1", []domain.ToolCall{{ID: "c1", Name: "calculator"}}),
				toolMsg("m3", "run-2", "step-1", "c1", "2"),
			},
			[]string{"m1"}, "m1", true,
		},
		{
			"interleaved result excludes the batch",
			[]domain.Message{
				userMsg("m1", "run-1"),
				assistantCallsMsg("m2", "run-1", "step-1", []domain.ToolCall{{ID: "c1", Name: "calculator"}, {ID: "c2", Name: "calculator"}}),
				toolMsg("m3", "run-1", "step-1", "c1", "2"),
				assistantTextMsg("m4", "run-1", "step-2"),
				toolMsg("m5", "run-1", "step-1", "c2", "3"),
			},
			[]string{"m1"}, "m1", true,
		},
		{
			"reversed tool results exclude the batch",
			[]domain.Message{
				userMsg("m1", "run-1"),
				assistantCallsMsg("m2", "run-1", "step-1", []domain.ToolCall{{ID: "c1", Name: "calculator"}, {ID: "c2", Name: "calculator"}}),
				toolMsg("m3", "run-1", "step-1", "c2", "3"),
				toolMsg("m4", "run-1", "step-1", "c1", "2"),
			},
			[]string{"m1"}, "m1", true,
		},
		{
			"duplicate message ID truncates the prefix",
			[]domain.Message{
				userMsg("m1", "run-1"),
				assistantTextMsg("m1", "run-1", "step-1"),
				assistantTextMsg("m3", "run-1", "step-2"),
			},
			[]string{"m1"}, "m1", false,
		},
		{
			"duplicate message ID inside a tool batch excludes the batch",
			[]domain.Message{
				userMsg("m1", "run-1"),
				assistantCallsMsg("m2", "run-1", "step-1", []domain.ToolCall{{ID: "c1", Name: "calculator"}}),
				toolMsg("m1", "run-1", "step-1", "c1", "2"),
			},
			[]string{"m1"}, "m1", true,
		},
		{
			"duplicate result Message ID in one batch excludes the batch",
			[]domain.Message{
				userMsg("m1", "run-1"),
				assistantCallsMsg("m2", "run-1", "step-1", []domain.ToolCall{{ID: "c1", Name: "calculator"}, {ID: "c2", Name: "calculator"}}),
				toolMsg("m3", "run-1", "step-1", "c1", "2"),
				toolMsg("m3", "run-1", "step-1", "c2", "3"),
			},
			[]string{"m1"}, "m1", true,
		},
		{
			"tool error result is a valid result",
			[]domain.Message{
				userMsg("m1", "run-1"),
				assistantCallsMsg("m2", "run-1", "step-1", []domain.ToolCall{{ID: "c1", Name: "calculator"}}),
				{ID: "m3", RunID: "run-1", Role: domain.MessageRoleTool, ModelStepID: "step-1", ToolResult: &domain.ToolResult{ModelStepID: "step-1", CallID: "c1", Failure: &domain.RunError{Code: domain.ErrorTool, Message: "failed"}}},
			},
			[]string{"m1", "m2", "m3"}, "m3", false,
		},
	}
	for _, c := range cases {
		msgs, notice, err := TerminalHistory(historyRun(domain.RunStatusFailed, domain.FailureHistoryRetain, c.transcript))
		if err != nil {
			t.Fatalf("%s: TerminalHistory should not fail: %v", c.name, err)
		}
		equalIDs(t, msgs, c.wantIDs)
		if notice == nil {
			t.Fatalf("%s: want a failure notice", c.name)
		}
		if notice.AfterMessageID != c.wantAfter {
			t.Errorf("%s: AfterMessageID = %q, want %q", c.name, notice.AfterMessageID, c.wantAfter)
		}
		if notice.IncompleteToolBatch != c.incomplete {
			t.Errorf("%s: IncompleteToolBatch = %v, want %v", c.name, notice.IncompleteToolBatch, c.incomplete)
		}
	}
}

func TestTerminalHistorySynthesizesFailure(t *testing.T) {
	run := historyRun(domain.RunStatusFailed, domain.FailureHistoryRetain, []domain.Message{userMsg("m1", "run-1")})
	run.Failure = nil
	_, notice, err := TerminalHistory(run)
	if err != nil {
		t.Fatalf("TerminalHistory should not fail: %v", err)
	}
	if notice == nil || notice.Failure == nil {
		t.Fatal("want a notice with a synthesized failure")
	}
	if notice.Failure.Code != domain.ErrorInternal || notice.Failure.Ref != (domain.RunRef{SessionID: "sess-1", RunID: "run-1"}) {
		t.Errorf("synthesized failure = %+v, want internal_error with the Run's Ref", notice.Failure)
	}
	run = historyRun(domain.RunStatusCancelled, domain.FailureHistoryRetain, []domain.Message{userMsg("m1", "run-1")})
	run.Failure = nil
	_, notice, err = TerminalHistory(run)
	if err != nil {
		t.Fatalf("TerminalHistory should not fail: %v", err)
	}
	if notice == nil || notice.Failure == nil || notice.Failure.Code != domain.ErrorCancelled {
		t.Errorf("cancelled notice failure = %+v, want cancelled", notice.Failure)
	}
}

func TestTerminalHistoryReturnsIndependentCopies(t *testing.T) {
	run := historyRun(domain.RunStatusFailed, domain.FailureHistoryRetain, []domain.Message{userMsg("m1", "run-1")})
	msgs, notice, err := TerminalHistory(run)
	if err != nil {
		t.Fatalf("TerminalHistory should not fail: %v", err)
	}
	msgs[0].Text = "changed"
	notice.Failure.Message = "changed"
	if run.Transcript[0].Text != "hi" {
		t.Errorf("input transcript was mutated through the returned messages")
	}
	if run.Failure.Message != "boom" {
		t.Errorf("input failure was mutated through the returned notice")
	}
}
