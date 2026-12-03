package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	openai "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/packages/ssestream"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/model"
)

// maxToolCallArgumentsBytes bounds the arguments accumulated for one
// tool call. It matches the engine's parameter limit, so no call the
// engine could accept is affected, while a provider cannot make the
// adapter hold unbounded argument text.
const maxToolCallArgumentsBytes = 1 << 20

// stream is the private, pull-based event stream of one model
// invocation. It owns the SDK decoder and the invocation's
// normalization state; the Model never shares mutable per-invocation
// state and the stream runs no background goroutine.
//
// Completion rule: exactly one completed event is emitted, only
// after both a valid finish observation and the actual terminal
// [DONE] marker have been seen, with any trailing usage frame
// collected first. A clean end of the body without the marker is
// premature termination (io.EOF, which the engine classifies as a
// protocol error), even when a finish reason was already observed.
// A malformed chunk, inconsistent tool-call identity, unknown finish
// reason, or invalid terminal framing returns an error matching
// model.ErrProtocol. Transport failures and provider rejections are
// ordinary errors.
//
// Next is serial: the engine calls it from one goroutine. Close is
// safe from any goroutine and unblocks a blocked Next by closing the
// response body.
type stream struct {
	mu sync.Mutex

	decoder ssestream.Decoder
	// pending holds normalized events from the last decoded chunk
	// that Next has not returned yet. A chunk may produce several
	// events, so the queue is bounded by one chunk's events.
	pending []model.Event
	// calls resolves wire tool-call indices to per-call state.
	calls map[int64]*toolCallState
	// callIDs is the set of wire call IDs already announced, so a
	// reused ID is rejected instead of silently merged.
	callIDs map[string]bool
	// finish is the finish reason observed in the final content
	// chunk, if any.
	finish model.FinishReason
	// hasFinish reports whether a finish reason was observed.
	hasFinish bool
	// usage is the latest usage reported by the provider, nil when
	// none was reported. The trailing usage frame, when present,
	// arrives before [DONE] and wins.
	usage *domain.Usage
	// done reports that the terminal marker was seen and the
	// completed event was enqueued.
	done bool
	// completed reports that the completed event was returned.
	completed bool
	// closed reports that Close was called.
	closed bool
	// failed holds the first terminal error Next returned, so the
	// stream stays terminal instead of emitting events from a
	// stream that already produced an error.
	failed error
}

// toolCallState accumulates one tool call's identity and argument
// fragments across interleaved chunks.
type toolCallState struct {
	id   string
	name string
	args bytes.Buffer
}

// Compile-time assertion that stream implements the model port.
var _ model.Stream = (*stream)(nil)

// newStream builds a stream over a decoded provider response.
func newStream(decoder ssestream.Decoder) *stream {
	return &stream{
		decoder: decoder,
		calls:   make(map[int64]*toolCallState),
		callIDs: make(map[string]bool),
	}
}

// Next returns the next normalized model event, or an error. A
// non-nil error means no usable event was returned. After the
// completed event, Next returns io.EOF.
func (s *stream) Next(ctx context.Context) (model.Event, error) {
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return model.Event{}, errStreamClosed
		}
		if s.failed != nil {
			err := s.failed
			s.mu.Unlock()
			return model.Event{}, err
		}
		if len(s.pending) > 0 {
			// Check context before returning queued data: a
			// queued event is not proof the invocation is
			// still live.
			if err := ctx.Err(); err != nil {
				s.mu.Unlock()
				return model.Event{}, err
			}
			ev := s.pending[0]
			s.pending = s.pending[1:]
			if ev.Kind == model.ModelEventCompleted {
				s.completed = true
			}
			s.mu.Unlock()
			return ev, nil
		}
		if s.completed {
			s.mu.Unlock()
			return model.Event{}, io.EOF
		}
		s.mu.Unlock()

		// The blocking read runs outside the lock so Close can
		// proceed concurrently and unblock it.
		if !s.decoder.Next() {
			if err := s.decoder.Err(); err != nil {
				s.mu.Lock()
				s.failed = fmt.Errorf("openai: stream read failed: %w", err)
				err = s.failed
				s.mu.Unlock()
				return model.Event{}, err
			}
			// Clean end without the terminal marker: premature
			// termination, even after a finish reason.
			s.mu.Lock()
			s.failed = io.EOF
			s.mu.Unlock()
			return model.Event{}, io.EOF
		}
		event := s.decoder.Event()
		s.mu.Lock()
		err := s.processEventLocked(event)
		if err != nil {
			s.failed = err
		}
		s.mu.Unlock()
		if err != nil {
			return model.Event{}, err
		}
	}
}

// Close releases the stream. It is idempotent and does not wait for
// remote work: closing the response body unblocks any Next that is
// waiting on the provider.
func (s *stream) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	return s.decoder.Close()
}

// processEventLocked normalizes one decoded SSE event. It runs under
// the state lock and never blocks.
func (s *stream) processEventLocked(event ssestream.Event) error {
	if s.closed {
		return errStreamClosed
	}
	if s.done {
		return fmt.Errorf("openai: event after terminal marker: %w", model.ErrProtocol)
	}
	if isTerminalMarker(event.Data) {
		if !s.hasFinish {
			return fmt.Errorf("openai: terminal marker without a finish reason: %w", model.ErrProtocol)
		}
		s.pending = append(s.pending, model.Event{
			Kind:         model.ModelEventCompleted,
			FinishReason: s.finish,
			Usage:        s.usage,
		})
		s.done = true
		return nil
	}
	// An in-band provider error is a provider error, not a chunk:
	// the typed SDK stream treats an event carrying an "error"
	// field the same way. The provider's message is not forwarded.
	var probe struct {
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(event.Data, &probe); err == nil && probe.Error != nil {
		return errors.New("openai: provider returned a stream error")
	}
	var chunk openai.ChatCompletionChunk
	if err := json.Unmarshal(event.Data, &chunk); err != nil {
		return fmt.Errorf("openai: malformed stream chunk: %w", model.ErrProtocol)
	}
	return s.processChunkLocked(&chunk)
}

// isTerminalMarker reports whether the event data is the complete
// [DONE] marker. The decoder appends one newline per data line, so
// a marker event carries exactly "[DONE]\n". Marker-like text, such
// as "[DONE] " or a JSON object mentioning [DONE], is not the marker.
func isTerminalMarker(data []byte) bool {
	return string(bytes.TrimSuffix(data, []byte("\n"))) == "[DONE]"
}

// processChunkLocked normalizes one Chat Completions chunk.
func (s *stream) processChunkLocked(chunk *openai.ChatCompletionChunk) error {
	usage, reported, err := normalizeUsage(chunk)
	if err != nil {
		return err
	}
	if usage != nil {
		s.usage = usage
	}
	if len(chunk.Choices) == 0 {
		// The only legitimate choiceless chunk is the trailing
		// usage frame, which arrives before [DONE] when usage
		// was requested. A choiceless chunk without usage
		// carries nothing.
		if !reported {
			return fmt.Errorf("openai: chunk without choices or usage: %w", model.ErrProtocol)
		}
		return nil
	}
	if len(chunk.Choices) > 1 {
		return fmt.Errorf("openai: multiple choices in one chunk: %w", model.ErrProtocol)
	}
	choice := &chunk.Choices[0]
	if choice.Index != 0 {
		return fmt.Errorf("openai: unexpected choice index: %w", model.ErrProtocol)
	}
	if s.hasFinish {
		// Content after the finish reason is malformed: the
		// final chunk carries the last fragment together with
		// its finish reason, and nothing follows it except the
		// trailing usage frame.
		return fmt.Errorf("openai: content after finish reason: %w", model.ErrProtocol)
	}
	if choice.JSON.FinishReason.Valid() {
		reason := model.FinishReason(choice.FinishReason)
		if !reason.Valid() {
			return fmt.Errorf("openai: unknown finish reason: %w", model.ErrProtocol)
		}
		s.finish = reason
		s.hasFinish = true
	}
	delta := &choice.Delta
	if delta.JSON.Audio.Valid() {
		return fmt.Errorf("openai: audio delta is not supported: %w", model.ErrProtocol)
	}
	if delta.JSON.FunctionCall.Valid() {
		return fmt.Errorf("openai: deprecated function_call delta is not supported: %w", model.ErrProtocol)
	}
	if delta.Content != "" {
		s.pending = append(s.pending, model.Event{
			Kind:      model.ModelEventTextDelta,
			TextDelta: delta.Content,
		})
	}
	if delta.Refusal != "" {
		// A refusal is the model's answer text: surface it as
		// text so the response is not silently emptied.
		s.pending = append(s.pending, model.Event{
			Kind:      model.ModelEventTextDelta,
			TextDelta: delta.Refusal,
		})
	}
	for i := range delta.ToolCalls {
		if err := s.processToolCallDeltaLocked(&delta.ToolCalls[i]); err != nil {
			return err
		}
	}
	return nil
}

// processToolCallDeltaLocked normalizes one tool-call fragment. Wire
// indices resolve to per-call state, so interleaved fragments of
// several calls keep their arguments separate. One tool_call_start is
// emitted per call, before its arguments.
func (s *stream) processToolCallDeltaLocked(tc *openai.ChatCompletionChunkChoiceDeltaToolCall) error {
	if !tc.JSON.Index.Valid() {
		return fmt.Errorf("openai: tool call delta without an index: %w", model.ErrProtocol)
	}
	if tc.Index < 0 {
		return fmt.Errorf("openai: tool call delta with a negative index: %w", model.ErrProtocol)
	}
	if tc.Type != "" && tc.Type != "function" {
		return fmt.Errorf("openai: unsupported tool call type: %w", model.ErrProtocol)
	}
	state, ok := s.calls[tc.Index]
	if !ok {
		// The first fragment for a wire index must carry the
		// call's identity: an ID and a name. Identity arriving
		// late is rejected rather than staged, so no ambiguous
		// arguments are ever emitted.
		if tc.ID == "" {
			return fmt.Errorf("openai: first tool call fragment without an ID: %w", model.ErrProtocol)
		}
		if tc.Function.Name == "" {
			return fmt.Errorf("openai: first tool call fragment without a name: %w", model.ErrProtocol)
		}
		if s.callIDs[tc.ID] {
			return fmt.Errorf("openai: duplicate tool call ID: %w", model.ErrProtocol)
		}
		state = &toolCallState{id: tc.ID, name: tc.Function.Name}
		s.calls[tc.Index] = state
		s.callIDs[tc.ID] = true
		s.pending = append(s.pending, model.Event{
			Kind:     model.ModelEventToolCallStart,
			CallID:   tc.ID,
			ToolName: tc.Function.Name,
		})
	} else {
		if tc.ID != "" && tc.ID != state.id {
			return fmt.Errorf("openai: conflicting tool call ID: %w", model.ErrProtocol)
		}
		if tc.Function.Name != "" && tc.Function.Name != state.name {
			return fmt.Errorf("openai: conflicting tool call name: %w", model.ErrProtocol)
		}
	}
	if tc.Function.Arguments != "" {
		if state.args.Len()+len(tc.Function.Arguments) > maxToolCallArgumentsBytes {
			return errors.New("openai: tool call arguments exceed the supported size")
		}
		state.args.WriteString(tc.Function.Arguments)
		s.pending = append(s.pending, model.Event{
			Kind:           model.ModelEventToolArgumentsDelta,
			CallID:         state.id,
			ArgumentsDelta: tc.Function.Arguments,
		})
	}
	return nil
}

// normalizeUsage converts a chunk's reported usage to domain usage.
// It returns the usage, whether this chunk reported any count, and
// an error for a malformed frame. Field presence comes from the
// SDK's metadata: a field that is absent, null, or wrongly typed is
// not reported, which is distinct from an explicitly reported zero.
// A negative reported count is invalid usage, a protocol error.
func normalizeUsage(chunk *openai.ChatCompletionChunk) (*domain.Usage, bool, error) {
	if !chunk.JSON.Usage.Valid() {
		return nil, false, nil
	}
	usage := &domain.Usage{}
	reported := false
	set := func(field **int64, present bool, value int64) error {
		if !present {
			return nil
		}
		if value < 0 {
			return fmt.Errorf("openai: negative token count: %w", model.ErrProtocol)
		}
		v := value
		*field = &v
		reported = true
		return nil
	}
	if err := set(&usage.InputTokens, chunk.Usage.JSON.PromptTokens.Valid(), chunk.Usage.PromptTokens); err != nil {
		return nil, false, err
	}
	if err := set(&usage.OutputTokens, chunk.Usage.JSON.CompletionTokens.Valid(), chunk.Usage.CompletionTokens); err != nil {
		return nil, false, err
	}
	if err := set(&usage.TotalTokens, chunk.Usage.JSON.TotalTokens.Valid(), chunk.Usage.TotalTokens); err != nil {
		return nil, false, err
	}
	if !reported {
		return nil, false, nil
	}
	return usage, true, nil
}
