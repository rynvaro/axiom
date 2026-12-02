package main

import (
	"testing"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/model"
)

func TestReadCalculatorResult(t *testing.T) {
	for _, tc := range []struct {
		name    string
		change  func(*domain.Message)
		omit    bool
		wantErr bool
	}{
		{name: "matching result"},
		{name: "wrong call", change: func(m *domain.Message) { m.ToolResult.CallID = "other" }, wantErr: true},
		{name: "wrong step", change: func(m *domain.Message) { m.ModelStepID = "other"; m.ToolResult.ModelStepID = "other" }, wantErr: true},
		{name: "wrong run", change: func(m *domain.Message) { m.RunID = "other" }, wantErr: true},
		{name: "failed result", change: func(m *domain.Message) { m.ToolResult.Failure = &domain.RunError{Code: domain.ErrorTool}; m.ToolResult.Text = "" }, wantErr: true},
		{name: "missing result", omit: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := model.Request{
				Ref: domain.RunRef{SessionID: "s1", RunID: "r1"},
				Messages: []domain.Message{
					{
						ID: "m1", RunID: "r1", Role: domain.MessageRoleAssistant, ModelStepID: "step-1",
						ToolCalls: []domain.ToolCall{{ID: "call-1", Name: "calculator", Arguments: `{"a":12,"b":30}`}},
					},
				},
			}
			if !tc.omit {
				msg := domain.Message{
					ID: "m2", RunID: "r1", Role: domain.MessageRoleTool, ModelStepID: "step-1",
					ToolResult: &domain.ToolResult{ModelStepID: "step-1", CallID: "call-1", Text: "42"},
				}
				if tc.change != nil {
					tc.change(&msg)
				}
				req.Messages = append(req.Messages, msg)
			}
			a, b, result, err := readCalculatorResult(req)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected invalid result to be rejected")
				}
				return
			}
			if err != nil || a != 12 || b != 30 || result != "42" {
				t.Fatalf("calculator result = %v, %v, %q, %v; want 12, 30, 42, nil", a, b, result, err)
			}
		})
	}
}
