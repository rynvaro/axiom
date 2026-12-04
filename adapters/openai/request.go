package openai

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	openai "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/shared"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/model"
)

// buildParams converts one normalized model request to Chat
// Completions parameters. It is stateless and performs no I/O, so a
// conversion failure is reported before any provider request is made.
//
// The mapping preserves ordered messages, assistant text and tool
// calls, tool results and schemas, and call/result correlation. The
// call identity is scoped to its model response: the wire call ID is
// used as the CallID within this response, and the engine correlates
// the assistant call with its result by that ID. The Kernel alone
// owns history assembly and tool execution.
//
// When the request carries failure notices, they are rendered as a
// labeled, JSON-escaped annotation appended to the current user
// message (see noticesAnnotation): the original utterance is
// preserved verbatim and no new message is created. A request
// whose notices cannot be represented is rejected with
// ErrFailureNotices before any provider request is made.
func buildParams(req model.Request, disableUsage bool) (openai.ChatCompletionNewParams, error) {
	params := openai.ChatCompletionNewParams{
		Model: openai.ChatModel(req.ModelRef),
	}
	if !disableUsage {
		params.StreamOptions = openai.ChatCompletionStreamOptionsParam{
			IncludeUsage: param.NewOpt(true),
		}
	}
	annotation := ""
	target := -1
	if len(req.FailureNotices) > 0 {
		var err error
		annotation, target, err = noticesAnnotation(req)
		if err != nil {
			return openai.ChatCompletionNewParams{}, err
		}
	}
	messages := make([]openai.ChatCompletionMessageParamUnion, 0, len(req.Messages))
	for i := range req.Messages {
		msg := &req.Messages[i]
		if i == target {
			// Copy before appending: the request owns its
			// messages, and the annotation belongs to the
			// derived wire request only, never to canonical
			// history.
			annotated := *msg
			annotated.Text = msg.Text + annotation
			msg = &annotated
		}
		converted, err := convertMessage(msg)
		if err != nil {
			return openai.ChatCompletionNewParams{}, err
		}
		messages = append(messages, converted)
	}
	params.Messages = messages
	tools := make([]openai.ChatCompletionToolUnionParam, 0, len(req.Tools))
	for i := range req.Tools {
		tool, err := convertTool(&req.Tools[i])
		if err != nil {
			return openai.ChatCompletionNewParams{}, err
		}
		tools = append(tools, tool)
	}
	params.Tools = tools
	return params, nil
}

// convertMessage maps one ordered domain message to its Chat
// Completions form. Tool output is data, never a privileged
// instruction: a tool message carries exactly one result, and a
// failed result is rendered as explicitly failed content, never a
// fabricated success.
func convertMessage(msg *domain.Message) (openai.ChatCompletionMessageParamUnion, error) {
	switch msg.Role {
	case domain.MessageRoleSystem:
		return openai.SystemMessage(msg.Text), nil
	case domain.MessageRoleUser:
		return openai.UserMessage(msg.Text), nil
	case domain.MessageRoleAssistant:
		assistant := openai.ChatCompletionAssistantMessageParam{}
		// Always set the content string, even when empty, so a
		// tool-calls-only message carries an explicit empty
		// content instead of an unset union.
		assistant.Content.OfString = param.NewOpt(msg.Text)
		for i := range msg.ToolCalls {
			call := &msg.ToolCalls[i]
			if call.ID == "" || call.Name == "" {
				return openai.ChatCompletionMessageParamUnion{}, errors.New("openai: assistant tool call without an ID or name")
			}
			assistant.ToolCalls = append(assistant.ToolCalls, openai.ChatCompletionMessageToolCallUnionParam{
				OfFunction: &openai.ChatCompletionMessageFunctionToolCallParam{
					ID: call.ID,
					Function: openai.ChatCompletionMessageFunctionToolCallFunctionParam{
						Name:      call.Name,
						Arguments: call.Arguments,
					},
				},
			})
		}
		return openai.ChatCompletionMessageParamUnion{OfAssistant: &assistant}, nil
	case domain.MessageRoleTool:
		if msg.ToolResult == nil {
			return openai.ChatCompletionMessageParamUnion{}, errors.New("openai: tool message without a result")
		}
		content := msg.ToolResult.Text
		if msg.ToolResult.Failure != nil {
			// The failure carries a safe code and message; render
			// it as explicitly failed content so the model sees a
			// failure, not an answer.
			content = "Tool call failed: " + msg.ToolResult.Failure.Error()
		}
		return openai.ToolMessage(content, msg.ToolResult.CallID), nil
	default:
		return openai.ChatCompletionMessageParamUnion{}, fmt.Errorf("openai: unsupported message role %q", msg.Role)
	}
}

// decodeSchema decodes a tool input schema losslessly. Numbers
// decode as json.Number first, then convert to json.RawMessage, so
// the exact literal the registry validated reaches the provider:
// decoding straight into map[string]any would round numbers
// through float64 (9007199254740993 becomes 9007199254740992),
// and the SDK's parameter encoder quotes json.Number values as
// strings, so only raw literals survive the wire encoding
// unchanged.
func decodeSchema(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var schema map[string]any
	if err := dec.Decode(&schema); err != nil {
		return nil, err
	}
	return losslessNumbers(schema).(map[string]any), nil
}

// losslessNumbers walks a decoded JSON value and replaces every
// json.Number with the json.RawMessage of the same literal, so the
// SDK encoder emits the number unchanged instead of rounding or
// quoting it. Maps, slices, and all other values pass through
// untouched.
func losslessNumbers(v any) any {
	switch t := v.(type) {
	case json.Number:
		return json.RawMessage(string(t))
	case map[string]any:
		for key, value := range t {
			t[key] = losslessNumbers(value)
		}
		return t
	case []any:
		for i, value := range t {
			t[i] = losslessNumbers(value)
		}
		return t
	default:
		return v
	}
}

// convertTool maps one tool definition to a function tool. The input
// schema is passed through as a JSON Schema object; an empty schema
// is omitted, which defines a function with an empty parameter list.
// The registry guarantees a valid schema, so an unparsable schema
// here is a contract violation reported before any I/O.
func convertTool(def *domain.ToolDefinition) (openai.ChatCompletionToolUnionParam, error) {
	if def.Name == "" {
		return openai.ChatCompletionToolUnionParam{}, errors.New("openai: tool definition without a name")
	}
	fn := shared.FunctionDefinitionParam{Name: def.Name}
	if def.Description != "" {
		fn.Description = param.NewOpt(def.Description)
	}
	if len(def.InputSchema) != 0 {
		schema, err := decodeSchema(def.InputSchema)
		if err != nil {
			return openai.ChatCompletionToolUnionParam{}, fmt.Errorf("openai: tool %q has an invalid input schema: %w", def.Name, err)
		}
		fn.Parameters = shared.FunctionParameters(schema)
	}
	return openai.ChatCompletionFunctionTool(fn), nil
}
