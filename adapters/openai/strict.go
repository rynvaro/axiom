package openai

import (
	"fmt"
	"strconv"

	openai "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/packages/respjson"

	"github.com/rynvaro/axiom/model"
)

// Strict wire validation for the fields this adapter consumes.
//
// The SDK's decoded values coerce malformed wire data instead of
// rejecting it: a float choice index becomes 0, a numeric content
// fragment becomes text, a token count of 1.5 becomes 1, and a count
// beyond int64 range clamps to MaxInt64, all while the field
// metadata still reports Valid. Valid alone therefore cannot
// establish type, so every consumed field is validated here from
// its raw JSON text before the decoded value is used:
//
//   - absent means the raw text is empty; null means it is "null".
//     Both count as unreported for optional fields.
//   - a present integer must parse as a base-10 int64: floats,
//     strings, booleans, and out-of-range values are rejected.
//   - a present string, object, or array must start with the JSON
//     syntax for that shape; the decoded value is only trusted
//     once its shape is established.
//
// A present field with the wrong shape is a protocol error, never
// a silently dropped value. Fields the adapter does not consume
// (ids, timestamps, logprobs, delta roles, usage detail objects)
// are ignored.

// protocolErrorf renders a wire-shape violation as a protocol
// error with a fixed diagnostic.
func protocolErrorf(format string, args ...any) error {
	return fmt.Errorf("openai: "+format+": %w", append(args, model.ErrProtocol)...)
}

// fieldPresent reports whether the raw JSON text is a present,
// non-null value. Absent and null both count as unreported.
func fieldPresent(raw string) bool {
	return raw != "" && raw != respjson.Null
}

// strictInt parses a raw JSON integer. strconv.ParseInt rejects
// floats ("1.5"), quoted numbers (`"10"`), booleans, objects, and
// values outside int64 range, so only a genuine integer literal
// passes.
func strictInt(raw string) (int64, error) {
	return strconv.ParseInt(raw, 10, 64)
}

// isJSONString reports whether the raw JSON value is a string.
func isJSONString(raw string) bool {
	return len(raw) > 0 && raw[0] == '"'
}

// isJSONObject reports whether the raw JSON value is an object.
func isJSONObject(raw string) bool {
	return len(raw) > 0 && raw[0] == '{'
}

// isJSONArray reports whether the raw JSON value is an array.
func isJSONArray(raw string) bool {
	return len(raw) > 0 && raw[0] == '['
}

// validateChunk checks the wire shape of every field this adapter
// consumes in one decoded chunk, before any decoded value is used.
// It does not check semantics the caller owns (the choice index
// must be 0, the finish reason must be known, a tool call's first
// fragment must carry an identity): those run after this, on values
// whose shapes are now established.
func validateChunk(chunk *openai.ChatCompletionChunk) error {
	if raw := chunk.JSON.Choices.Raw(); fieldPresent(raw) && !isJSONArray(raw) {
		return protocolErrorf("choices is not an array")
	}
	if raw := chunk.JSON.Usage.Raw(); fieldPresent(raw) {
		if !isJSONObject(raw) {
			return protocolErrorf("usage is not an object")
		}
		if err := validateUsageCounts(chunk); err != nil {
			return err
		}
	}
	for i := range chunk.Choices {
		if err := validateChoice(&chunk.Choices[i]); err != nil {
			return err
		}
	}
	return nil
}

// validateUsageCounts checks the token counts of a present usage
// object. Each reported count must be a JSON integer in int64 range
// and non-negative; a malformed count is a protocol error, not an
// unknown count. Absent and null counts are unreported, distinct
// from an explicitly reported zero, and no total is inferred.
func validateUsageCounts(chunk *openai.ChatCompletionChunk) error {
	counts := []struct {
		name string
		raw  string
	}{
		{"prompt_tokens", chunk.Usage.JSON.PromptTokens.Raw()},
		{"completion_tokens", chunk.Usage.JSON.CompletionTokens.Raw()},
		{"total_tokens", chunk.Usage.JSON.TotalTokens.Raw()},
	}
	for _, c := range counts {
		if !fieldPresent(c.raw) {
			continue
		}
		value, err := strictInt(c.raw)
		if err != nil {
			return protocolErrorf("usage count %s is not an integer", c.name)
		}
		if value < 0 {
			return protocolErrorf("negative token count")
		}
	}
	return nil
}

// validateChoice checks one choice: a required integer index, an
// optional string finish reason, and a delta whose consumed fields
// have the shapes the profile requires.
func validateChoice(choice *openai.ChatCompletionChunkChoice) error {
	raw := choice.JSON.Index.Raw()
	if !fieldPresent(raw) {
		return protocolErrorf("choice without an index")
	}
	if _, err := strictInt(raw); err != nil {
		return protocolErrorf("choice index is not an integer")
	}
	if raw := choice.JSON.FinishReason.Raw(); fieldPresent(raw) && !isJSONString(raw) {
		return protocolErrorf("finish reason is not a string")
	}
	if raw := choice.JSON.Delta.Raw(); fieldPresent(raw) && !isJSONObject(raw) {
		return protocolErrorf("choice delta is not an object")
	}
	return validateDelta(&choice.Delta)
}

// validateDelta checks the consumed fields of one choice delta.
// Audio and the deprecated function_call delta are outside the
// supported profile: any present value, well-formed or not, is
// rejected rather than ignored.
func validateDelta(delta *openai.ChatCompletionChunkChoiceDelta) error {
	if fieldPresent(delta.JSON.Audio.Raw()) {
		return protocolErrorf("audio delta is not supported")
	}
	if fieldPresent(delta.JSON.FunctionCall.Raw()) {
		return protocolErrorf("deprecated function_call delta is not supported")
	}
	if raw := delta.JSON.Content.Raw(); fieldPresent(raw) && !isJSONString(raw) {
		return protocolErrorf("content delta is not a string")
	}
	if raw := delta.JSON.Refusal.Raw(); fieldPresent(raw) && !isJSONString(raw) {
		return protocolErrorf("refusal delta is not a string")
	}
	if raw := delta.JSON.ToolCalls.Raw(); fieldPresent(raw) {
		if !isJSONArray(raw) {
			return protocolErrorf("tool calls are not an array")
		}
		for i := range delta.ToolCalls {
			if err := validateToolCall(&delta.ToolCalls[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateToolCall checks one tool-call fragment: a required
// integer index and the shapes of the identity fields it may carry.
// Whether the identity is complete is the caller's check: the first
// fragment for a wire index must carry an ID and a name, while later
// fragments may omit either.
func validateToolCall(tc *openai.ChatCompletionChunkChoiceDeltaToolCall) error {
	raw := tc.JSON.Index.Raw()
	if !fieldPresent(raw) {
		return protocolErrorf("tool call delta without an index")
	}
	if _, err := strictInt(raw); err != nil {
		return protocolErrorf("tool call index is not an integer")
	}
	if raw := tc.JSON.ID.Raw(); fieldPresent(raw) && !isJSONString(raw) {
		return protocolErrorf("tool call ID is not a string")
	}
	if raw := tc.JSON.Type.Raw(); fieldPresent(raw) && !isJSONString(raw) {
		return protocolErrorf("tool call type is not a string")
	}
	if raw := tc.JSON.Function.Raw(); fieldPresent(raw) {
		if !isJSONObject(raw) {
			return protocolErrorf("tool call function is not an object")
		}
		if raw := tc.Function.JSON.Name.Raw(); fieldPresent(raw) && !isJSONString(raw) {
			return protocolErrorf("tool call name is not a string")
		}
		if raw := tc.Function.JSON.Arguments.Raw(); fieldPresent(raw) && !isJSONString(raw) {
			return protocolErrorf("tool call arguments are not a string")
		}
	}
	return nil
}
