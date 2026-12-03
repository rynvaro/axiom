package openai

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/model"
)

// marshalParams renders converted parameters as the JSON the provider
// receives, so tests assert the wire shape, not SDK internals.
func marshalParams(t *testing.T, params any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("json.Marshal(params) = %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal(params) = %v", err)
	}
	return decoded
}

func baseRequest() model.Request {
	return model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{
			{ID: "m1", Role: domain.MessageRoleSystem, Text: "Be helpful."},
			{ID: "m2", Role: domain.MessageRoleUser, Text: "Hello."},
		},
	}
}

func TestBuildParamsMessages(t *testing.T) {
	params, err := buildParams(baseRequest(), false)
	if err != nil {
		t.Fatalf("buildParams() = %v, want nil", err)
	}
	body := marshalParams(t, params)
	if body["model"] != "gpt-4o-mini" {
		t.Errorf("model = %v, want gpt-4o-mini", body["model"])
	}
	messages, ok := body["messages"].([]any)
	if !ok || len(messages) != 2 {
		t.Fatalf("messages = %v, want 2 messages", body["messages"])
	}
	first := messages[0].(map[string]any)
	if first["role"] != "system" || first["content"] != "Be helpful." {
		t.Errorf("first message = %v, want system/Be helpful.", first)
	}
	second := messages[1].(map[string]any)
	if second["role"] != "user" || second["content"] != "Hello." {
		t.Errorf("second message = %v, want user/Hello.", second)
	}
}

func TestBuildParamsStreamOptions(t *testing.T) {
	withUsage, err := buildParams(baseRequest(), false)
	if err != nil {
		t.Fatalf("buildParams() = %v, want nil", err)
	}
	body := marshalParams(t, withUsage)
	options, ok := body["stream_options"].(map[string]any)
	if !ok || options["include_usage"] != true {
		t.Errorf("stream_options = %v, want include_usage true", body["stream_options"])
	}

	withoutUsage, err := buildParams(baseRequest(), true)
	if err != nil {
		t.Fatalf("buildParams() = %v, want nil", err)
	}
	body = marshalParams(t, withoutUsage)
	if _, ok := body["stream_options"]; ok {
		t.Errorf("stream_options = %v, want it omitted when usage is disabled", body["stream_options"])
	}
}

func TestBuildParamsAssistantWithToolCalls(t *testing.T) {
	req := baseRequest()
	req.Messages = append(req.Messages, domain.Message{
		ID:   "m3",
		Role: domain.MessageRoleAssistant,
		ToolCalls: []domain.ToolCall{
			{ID: "call_1", Name: "add", Arguments: `{"a":1}`},
			{ID: "call_2", Name: "sub", Arguments: `{"a":2}`},
		},
	})
	req.Messages = append(req.Messages, domain.Message{
		ID:   "m4",
		Role: domain.MessageRoleTool,
		ToolResult: &domain.ToolResult{
			CallID: "call_1",
			Text:   "3",
		},
	})
	req.Messages = append(req.Messages, domain.Message{
		ID:   "m5",
		Role: domain.MessageRoleTool,
		ToolResult: &domain.ToolResult{
			CallID:  "call_2",
			Failure: &domain.RunError{Code: domain.ErrorTool, Message: "tool unavailable"},
		},
	})
	params, err := buildParams(req, false)
	if err != nil {
		t.Fatalf("buildParams() = %v, want nil", err)
	}
	body := marshalParams(t, params)
	messages := body["messages"].([]any)

	assistant := messages[2].(map[string]any)
	if assistant["role"] != "assistant" {
		t.Errorf("role = %v, want assistant", assistant["role"])
	}
	calls, ok := assistant["tool_calls"].([]any)
	if !ok || len(calls) != 2 {
		t.Fatalf("tool_calls = %v, want 2 calls", assistant["tool_calls"])
	}
	first := calls[0].(map[string]any)
	if first["id"] != "call_1" || first["type"] != "function" {
		t.Errorf("first call = %v, want id call_1 type function", first)
	}
	fn := first["function"].(map[string]any)
	if fn["name"] != "add" || fn["arguments"] != `{"a":1}` {
		t.Errorf("first function = %v, want add/{\"a\":1}", fn)
	}

	toolOK := messages[3].(map[string]any)
	if toolOK["role"] != "tool" || toolOK["content"] != "3" || toolOK["tool_call_id"] != "call_1" {
		t.Errorf("tool message = %v, want tool/3/call_1", toolOK)
	}

	toolFailed := messages[4].(map[string]any)
	content, _ := toolFailed["content"].(string)
	if toolFailed["role"] != "tool" || toolFailed["tool_call_id"] != "call_2" {
		t.Errorf("failed tool message = %v, want tool/call_2", toolFailed)
	}
	if content == "" || content == "3" {
		t.Errorf("failed tool content = %q, want explicitly failed content", content)
	}
	wantFailed := "Tool call failed: tool_error: tool unavailable"
	if content != wantFailed {
		t.Errorf("failed tool content = %q, want %q", content, wantFailed)
	}
}

func TestBuildParamsTools(t *testing.T) {
	req := baseRequest()
	req.Tools = []domain.ToolDefinition{
		{
			Name:        "add",
			Description: "Add two numbers.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"number"}},"required":["a"]}`),
		},
		{Name: "ping"},
	}
	params, err := buildParams(req, false)
	if err != nil {
		t.Fatalf("buildParams() = %v, want nil", err)
	}
	body := marshalParams(t, params)
	tools, ok := body["tools"].([]any)
	if !ok || len(tools) != 2 {
		t.Fatalf("tools = %v, want 2 tools", body["tools"])
	}
	first := tools[0].(map[string]any)
	if first["type"] != "function" {
		t.Errorf("type = %v, want function", first["type"])
	}
	fn := first["function"].(map[string]any)
	if fn["name"] != "add" || fn["description"] != "Add two numbers." {
		t.Errorf("function = %v, want add/Add two numbers.", fn)
	}
	schema, ok := fn["parameters"].(map[string]any)
	if !ok || schema["type"] != "object" {
		t.Errorf("parameters = %v, want the object schema", fn["parameters"])
	}
	second := tools[1].(map[string]any)
	secondFn := second["function"].(map[string]any)
	if _, ok := secondFn["parameters"]; ok {
		t.Errorf("parameters = %v, want it omitted for an empty schema", secondFn["parameters"])
	}
}

func TestBuildParamsExactSchemaNumbers(t *testing.T) {
	// 9007199254740993 is 2^53+1: it rounds to 9007199254740992
	// through float64, and the SDK's parameter encoder quotes
	// json.Number values as strings, so only a raw literal
	// survives the wire encoding unchanged. The assertion is on
	// the actual request body the server received, not on an
	// intermediate map.
	recorder := &requestRecorder{}
	server := httptest.NewServer(recorder.serve(200, chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, `"stop"`)+doneFrame))
	defer server.Close()
	m := newTestModel(t, server.URL)
	req := baseRequest()
	req.Tools = []domain.ToolDefinition{{
		Name:        "pick",
		Description: "Pick a value.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"v":{"type":"integer","enum":[9007199254740993,1.5,-7]}}}`),
	}}
	s, err := m.Stream(context.Background(), req)
	if err != nil {
		t.Fatalf("Stream() = %v, want nil", err)
	}
	defer func() { _ = s.Close() }()
	last, ok := recorder.last()
	if !ok {
		t.Fatal("no provider request recorded")
	}
	body := string(last.body)
	if !strings.Contains(body, "9007199254740993") {
		t.Errorf("wire body lacks the exact number 9007199254740993: %s", body)
	}
	if strings.Contains(body, "9007199254740992") {
		t.Errorf("wire body contains the rounded number 9007199254740992: %s", body)
	}
	if strings.Contains(body, `"9007199254740993"`) {
		t.Errorf("wire body quotes the number as a string: %s", body)
	}
	if !strings.Contains(body, "1.5") || !strings.Contains(body, "-7") {
		t.Errorf("wire body lacks the other exact numbers: %s", body)
	}
}

func TestBuildParamsErrors(t *testing.T) {
	cases := []struct {
		name string
		req  model.Request
	}{
		{
			name: "invalid role",
			req: model.Request{
				ModelRef: "m",
				Messages: []domain.Message{{ID: "m1", Role: "narrator", Text: "x"}},
			},
		},
		{
			name: "assistant call without ID",
			req: model.Request{
				ModelRef: "m",
				Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleAssistant, ToolCalls: []domain.ToolCall{{Name: "add"}}}},
			},
		},
		{
			name: "assistant call without name",
			req: model.Request{
				ModelRef: "m",
				Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleAssistant, ToolCalls: []domain.ToolCall{{ID: "call_1"}}}},
			},
		},
		{
			name: "tool message without result",
			req: model.Request{
				ModelRef: "m",
				Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleTool}},
			},
		},
		{
			name: "tool without name",
			req: model.Request{
				ModelRef: "m",
				Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "x"}},
				Tools:    []domain.ToolDefinition{{Description: "nameless"}},
			},
		},
		{
			name: "tool with invalid schema",
			req: model.Request{
				ModelRef: "m",
				Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "x"}},
				Tools:    []domain.ToolDefinition{{Name: "add", InputSchema: json.RawMessage(`{invalid`)}},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := buildParams(tc.req, false); err == nil {
				t.Fatal("buildParams() = nil error, want an error")
			}
		})
	}
}
