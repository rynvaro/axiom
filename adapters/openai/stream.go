package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sync"

	openai "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/packages/ssestream"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/model"
)

// maxToolCallArgumentsBytes bounds the arguments accumulated for one
// tool call. It matches the engine's parameter limit, so no call the
// engine could accept is affected, while a provider cannot make the
// adapter hold unbounded argument text. Only the accumulated byte
// count is retained: the adapter emits each fragment as an event
// and the engine assembles the text, so the bytes themselves are
// never stored here.
const maxToolCallArgumentsBytes = 1 << 20

// maxInputBytes bounds the total response body bytes read in one
// invocation: error bodies and SSE text, tool-call arguments, and
// framing together. The SDK decoder bounds one SSE line (about
// 32 MiB), but a single SSE event may span arbitrarily many lines
// and a stream may carry arbitrarily many events, so the line bound
// alone cannot bound an invocation. The budget is enforced by SDK
// response middleware, before the SDK's own error-body read, so a
// large or endless non-2xx body cannot bypass it.
// The per-call argument bound and the call count are independent
// limits, not a decomposition of this one: 64 calls of 1 MiB of
// arguments each would be 64 MiB, so a response that hits every
// per-call maximum is rejected by this cumulative bound first.
const maxInputBytes = 16 << 20

// maxToolCalls bounds the number of tool calls announced in one
// invocation. It bounds per-call state and the events one chunk can
// enqueue, far above the handful of parallel calls a response
// legitimately carries.
const maxToolCalls = 64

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
// safe from any goroutine and unblocks a blocked Next by cancelling
// the invocation context and closing the response body.
//
// Cancellation: the stream owns a per-invocation context derived
// from the context passed to Stream. A Next context distinct from
// it is bridged to invocation cancellation, so cancelling a Next
// read aborts the provider request. A cancelled read is terminal:
// the invocation ends and the stream never replays queued events.
// Both contexts are checked at every boundary where Next could
// return data or start a read — draining queued events, before
// blocking, and after the read returns — so cancellation wins over
// queued events, transport errors, protocol errors, and a clean
// decoder end. Any terminal failure cancels the owned invocation
// context, releasing the provider request even on nonblocking
// paths; Close stays idempotent and responsible for resource
// release.
type stream struct {
	mu sync.Mutex

	decoder ssestream.Decoder
	// ctx is the per-invocation context the stream owns, a child
	// of the context passed to Stream.
	ctx context.Context
	// cancel aborts the invocation context. It is called by
	// Close and by the Next-context bridge; it is idempotent.
	cancel context.CancelFunc
	// pending holds normalized events from the last decoded chunk
	// that Next has not returned yet. A chunk may produce several
	// events, so the queue is bounded by one chunk's events: at
	// most one text and one refusal delta plus two events per
	// tool-call fragment, over at most maxToolCalls calls.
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
	// usage is the usage accumulated from reported usage frames,
	// nil when none was reported. The trailing usage frame, when
	// present, arrives before [DONE]. A later frame may only
	// repeat identical values or add fields not yet reported; a
	// conflicting value is a protocol error, so a prior frame is
	// never silently replaced by a conflicting or partial report.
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

// toolCallState accumulates one tool call's identity and the byte
// count of its argument fragments across interleaved chunks. The
// argument text itself is emitted as events and assembled by the
// engine, so only the count is kept here, to enforce the per-call
// bound without retaining a duplicate copy.
type toolCallState struct {
	id      string
	name    string
	argsLen int
}

// Compile-time assertion that stream implements the model port.
var _ model.Stream = (*stream)(nil)

// newStream builds a stream over a decoded provider response. ctx
// is the per-invocation context the response body is bound to and
// cancel aborts it; both are owned by the stream from here on.
func newStream(ctx context.Context, cancel context.CancelFunc, decoder ssestream.Decoder) *stream {
	return &stream{
		ctx:     ctx,
		cancel:  cancel,
		decoder: decoder,
		calls:   make(map[int64]*toolCallState),
		callIDs: make(map[string]bool),
	}
}

// limitedReader counts the bytes read from the provider body and
// fails once the per-invocation input budget is exceeded. The
// failure is reported to the decoder as errInputLimit, never as a
// fabricated clean EOF.
type limitedReader struct {
	r io.Reader
	n int64
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.n >= maxInputBytes {
		return 0, errInputLimit
	}
	if int64(len(p)) > maxInputBytes-l.n {
		p = p[:maxInputBytes-l.n]
	}
	n, err := l.r.Read(p)
	l.n += int64(n)
	return n, err
}

// limitedBody is a response body that counts the bytes read through
// it. Close delegates to the underlying body.
type limitedBody struct {
	reader *limitedReader
	body   io.ReadCloser
}

func (b *limitedBody) Read(p []byte) (int, error) { return b.reader.Read(p) }
func (b *limitedBody) Close() error               { return b.body.Close() }

// Next returns the next normalized model event, or an error. A
// non-nil error means no usable event was returned. After the
// completed event, Next returns io.EOF. A cancelled Next read is
// terminal: the error is sticky and no queued event is returned
// afterwards. Cancellation of either the Next context or the
// invocation's parent context wins over queued events and over the
// read result, and a terminal failure cancels the invocation,
// releasing the provider request.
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
			// A queued event is not proof the invocation is
			// still live: check both the Next context and
			// the owned invocation context before returning
			// queued data. A cancelled read ends the
			// invocation, so the error is terminal.
			if err := s.contextErrLocked(ctx); err != nil {
				s.mu.Unlock()
				return model.Event{}, s.fail(err)
			}
			ev := s.pending[0]
			// Release the popped queue slot so the stream
			// retains no alias to a returned event.
			s.pending[0] = model.Event{}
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
		// Check both contexts before blocking: an
		// already-cancelled context must not initiate a read.
		if err := s.contextErrLocked(ctx); err != nil {
			s.mu.Unlock()
			return model.Event{}, s.fail(err)
		}
		s.mu.Unlock()

		// The blocking read runs outside the lock so Close can
		// proceed concurrently and unblock it.
		//
		// Bridge a distinct Next context to invocation
		// cancellation: when the Next context ends, the
		// invocation context is cancelled, which aborts the
		// provider read. The bridge is removed when the read
		// returns, so a later Next call with a different
		// context is unaffected.
		//
		// Linearization: stop() only reports whether the
		// bridge callback was prevented from starting; it
		// says nothing about whether either context ended.
		// A cancellation can land concurrently with the
		// read, and an already-running callback is not a
		// successfully detached one. The contexts are
		// therefore checked explicitly after the read
		// returns, whatever stop() reports, before the read
		// result is used: a cancelled context wins over a
		// decoded event, a transport error, or a clean
		// decoder end.
		stop := context.AfterFunc(ctx, s.cancel)
		ok := s.decoder.Next()
		stop()
		if err := s.terminalErr(ctx); err != nil {
			return model.Event{}, s.fail(err)
		}
		if !ok {
			if err := s.decoder.Err(); err != nil {
				return model.Event{}, s.failRead(ctx, err)
			}
			// Clean end without the terminal marker: premature
			// termination, even after a finish reason.
			return model.Event{}, s.fail(io.EOF)
		}
		event := s.decoder.Event()
		s.mu.Lock()
		err := s.processEventLocked(event)
		if err != nil {
			s.failed = err
		}
		s.mu.Unlock()
		if err != nil {
			return model.Event{}, s.fail(err)
		}
	}
}

// contextErrLocked reports the context error that ends the
// invocation right now, if any: the Next context's own error
// first, then the owned invocation context's error. The caller
// must hold s.mu; the closed state is checked separately at the
// top of Next.
func (s *stream) contextErrLocked(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.ctx.Err()
}

// terminalErr reports the terminal error that applies right now,
// if any: the Next context's own error first (its deadline or
// cancellation is the caller's reason), then a closed stream,
// then the owned invocation context's error (parent cancellation
// or deadline, or a bridge cancellation from an earlier Next
// context). It returns nil when the stream may proceed. It is
// used after a blocking read, where the stream lock is not held.
func (s *stream) terminalErr(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return errStreamClosed
	}
	return s.ctx.Err()
}

// fail records the first terminal error and returns it. Later Next
// calls return the same error instead of emitting events from a
// stream that already produced an error. A terminal failure ends
// the invocation: fail also cancels the owned invocation context,
// so the provider request is released even when the failure is
// observed on a nonblocking path, where no read is waiting to be
// unblocked. Cancel is idempotent; Close calls it as well.
func (s *stream) fail(err error) error {
	s.mu.Lock()
	if s.failed == nil {
		s.failed = err
	}
	err = s.failed
	s.mu.Unlock()
	s.cancel()
	return err
}

// failRead classifies a failed decoder read. Honest context errors
// win: a cancelled Next context, a closed stream, or a cancelled
// invocation context is reported as such, not as a transport
// failure. The input-budget error is reported unchanged. Anything
// else is a transport failure with a fixed message: the wrapped
// error can carry the request URL or transport diagnostics.
func (s *stream) failRead(ctx context.Context, err error) error {
	if cerr := ctx.Err(); cerr != nil {
		return s.fail(cerr)
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return s.fail(errStreamClosed)
	}
	if cerr := s.ctx.Err(); cerr != nil {
		return s.fail(cerr)
	}
	if errors.Is(err, errInputLimit) {
		return s.fail(errInputLimit)
	}
	return s.fail(errors.New("openai: stream read failed"))
}

// Close releases the stream. It is idempotent and does not wait for
// remote work: cancelling the invocation context aborts the provider
// request, and closing the response body unblocks any Next that is
// waiting on the provider.
func (s *stream) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	s.cancel()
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
		completed := model.Event{
			Kind:         model.ModelEventCompleted,
			FinishReason: s.finish,
			Usage:        s.usage,
		}
		// Transfer ownership of the accumulated usage to the
		// completed event: the stream retains no alias to the
		// Usage it returns, as the model.Stream contract
		// requires. No usage frame can arrive after the
		// terminal marker, so nothing is lost.
		s.usage = nil
		s.pending = append(s.pending, completed)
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

// processChunkLocked normalizes one Chat Completions chunk. The
// chunk's consumed fields are strictly validated first (see
// strict.go): the SDK's decoded values coerce malformed wire data,
// so no decoded value is trusted before its shape is established.
func (s *stream) processChunkLocked(chunk *openai.ChatCompletionChunk) error {
	if err := validateChunk(chunk); err != nil {
		return err
	}
	usage, reported := normalizeUsage(chunk)
	if reported {
		if err := s.mergeUsageLocked(usage); err != nil {
			return err
		}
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

// mergeUsageLocked merges a newly reported usage frame into the
// accumulated usage. A later frame may repeat identical values or
// add fields not yet reported; a different value for an
// already-reported field is a protocol error, so a prior frame is
// never silently replaced by a conflicting or partial report.
func (s *stream) mergeUsageLocked(frame *domain.Usage) error {
	if s.usage == nil {
		s.usage = frame
		return nil
	}
	merge := func(dst **int64, src *int64) error {
		if src == nil {
			return nil
		}
		if *dst != nil && **dst != *src {
			return fmt.Errorf("openai: conflicting usage report: %w", model.ErrProtocol)
		}
		*dst = src
		return nil
	}
	if err := merge(&s.usage.InputTokens, frame.InputTokens); err != nil {
		return err
	}
	if err := merge(&s.usage.OutputTokens, frame.OutputTokens); err != nil {
		return err
	}
	if err := merge(&s.usage.TotalTokens, frame.TotalTokens); err != nil {
		return err
	}
	return nil
}

// processToolCallDeltaLocked normalizes one tool-call fragment. Wire
// indices resolve to per-call state, so interleaved fragments of
// several calls keep their arguments separate. One tool_call_start is
// emitted per call, before its arguments. The wire index is mapped
// to the invocation-local Ordinal: arrival order is preserved (no
// reorder buffer, no ascending-arrival requirement) and the Kernel
// derives execution order from Ordinal at completion, so a gap in
// the indices is forwarded and fails there.
func (s *stream) processToolCallDeltaLocked(tc *openai.ChatCompletionChunkChoiceDeltaToolCall) error {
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
		if len(s.calls) >= maxToolCalls {
			return errTooManyToolCalls
		}
		if tc.Index > int64(math.MaxInt) {
			return fmt.Errorf("openai: tool call index out of range: %w", model.ErrProtocol)
		}
		state = &toolCallState{id: tc.ID, name: tc.Function.Name}
		s.calls[tc.Index] = state
		s.callIDs[tc.ID] = true
		s.pending = append(s.pending, model.Event{
			Kind:     model.ModelEventToolCallStart,
			CallID:   tc.ID,
			ToolName: tc.Function.Name,
			Ordinal:  int(tc.Index),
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
		if state.argsLen+len(tc.Function.Arguments) > maxToolCallArgumentsBytes {
			return errors.New("openai: tool call arguments exceed the supported size")
		}
		state.argsLen += len(tc.Function.Arguments)
		s.pending = append(s.pending, model.Event{
			Kind:           model.ModelEventToolArgumentsDelta,
			CallID:         state.id,
			ArgumentsDelta: tc.Function.Arguments,
		})
	}
	return nil
}

// normalizeUsage converts a chunk's reported usage to domain usage.
// It returns the usage and whether this chunk reported any count.
// Field presence comes from the SDK's metadata, which is trustworthy
// here because validateChunk already established the shape of every
// reported count: a field that is absent or null is not reported,
// which is distinct from an explicitly reported zero, while a
// present field with the wrong shape is a protocol error, rejected
// by validateChunk before this runs. No total is inferred.
func normalizeUsage(chunk *openai.ChatCompletionChunk) (*domain.Usage, bool) {
	if !chunk.JSON.Usage.Valid() {
		return nil, false
	}
	usage := &domain.Usage{}
	reported := false
	set := func(field **int64, present bool, value int64) {
		if !present {
			return
		}
		v := value
		*field = &v
		reported = true
	}
	set(&usage.InputTokens, chunk.Usage.JSON.PromptTokens.Valid(), chunk.Usage.PromptTokens)
	set(&usage.OutputTokens, chunk.Usage.JSON.CompletionTokens.Valid(), chunk.Usage.CompletionTokens)
	set(&usage.TotalTokens, chunk.Usage.JSON.TotalTokens.Valid(), chunk.Usage.TotalTokens)
	if !reported {
		return nil, false
	}
	return usage, true
}
