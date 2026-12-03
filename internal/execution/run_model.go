package execution

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/internal/nilcheck"
	"github.com/rynvaro/axiom/model"
)

// modelResponse is one assembled model response: the complete text,
// the tool calls in declared ordinal order, the reported usage
// (nil when the provider reported none), and the finish reason.
// Fragments are never executed; only a complete, validated response
// reaches this struct.
type modelResponse struct {
	stepID string
	msgID  string
	text   string
	calls  []domain.ToolCall
	usage  *domain.Usage
	finish model.FinishReason
}

// modelRound runs one model round: it checks budget and context,
// persists the model step start, invokes the model, and assembles
// the response. On success it returns the response. On any terminal
// condition it returns a runFailure the loop must end the Run with:
// a model or protocol failure, the context outcome, a step-budget
// exhaustion, or a storage failure.
func (r *runState) modelRound() (*modelResponse, *runFailure) {
	if err := r.ctx.Err(); err != nil {
		return nil, ctxRunFailure(r)
	}
	if len(r.working.Steps) >= r.config.Limits.MaxSteps {
		return nil, &runFailure{status: domain.RunStatusFailed, failure: limitExceededError(r.ref)}
	}
	stepID, ordinal := r.nextStepID()
	msgID := r.nextMessageID()
	// Persist the step start before invoking anything external. A
	// failed step-start commit must not allow external work.
	next := r.working.Clone()
	next.Steps = append(next.Steps, domain.Step{
		ID:        stepID,
		Ordinal:   ordinal,
		Kind:      domain.StepKindModel,
		Status:    domain.StepStatusRunning,
		Attempt:   1,
		StartedAt: time.Now().UTC(),
	})
	next.Phase = domain.RunPhaseCallingModel
	if _, err := r.commit(r.ctx, next); err != nil {
		return nil, r.afterCommitError()
	}
	// Recheck context before initiating external work: the commit may
	// have succeeded while cancellation landed.
	if err := r.ctx.Err(); err != nil {
		return nil, ctxRunFailure(r)
	}
	r.emitModelStarted(stepID)
	req := r.buildRequest()
	invCtx, cancel := r.invocationCtx()
	defer cancel()
	// Recheck context after request assembly, before Stream: the
	// snapshot copies in buildRequest may have taken time, and a
	// Stream call on an already-ended context is wasted work.
	if err := r.ctx.Err(); err != nil {
		return nil, ctxRunFailure(r)
	}
	if invCtx.Err() != nil {
		return nil, modelFailure(r.ref, "model invocation timed out")
	}
	stream, err := r.model.Stream(invCtx, req)
	if err != nil {
		// The invocation was attempted: count it, with no usable usage.
		_ = r.usage.Add(nil)
		if r.ctx.Err() != nil {
			return nil, ctxRunFailure(r)
		}
		if errors.Is(invCtx.Err(), context.DeadlineExceeded) {
			return nil, modelFailure(r.ref, "model invocation timed out")
		}
		if errors.Is(err, model.ErrProtocol) {
			return nil, protocolFailure(r.ref, "model protocol violation")
		}
		return nil, modelFailure(r.ref, "model invocation failed")
	}
	if nilcheck.IsNil(stream) {
		// A successful Stream with no stream is a malformed
		// protocol, not a successful invocation: there is nothing
		// to consume, and a nil dereference must never follow.
		// The invocation was attempted, so it counts.
		_ = r.usage.Add(nil)
		return nil, protocolFailure(r.ref, "model returned no stream")
	}
	return r.consumeModel(stream, invCtx, stepID, msgID)
}

// buildRequest assembles one model request from the frozen Run
// config, the published Session history, and the staged transcript.
// Messages are ordered: the synthesized system message first, then
// the published history, then the staged transcript. The system
// message is synthesized from the frozen config for this request
// only and is never stored. Failure notices pass through in
// publication order, as kernel-origin data, never as messages.
//
// The request values are independently owned: messages and notices
// come from clones of the working and Session snapshots, and tools
// come from fresh PreparedValidator.Definition copies, so the
// adapter receives no alias to frozen or stored state.
func (r *runState) buildRequest() model.Request {
	working := r.working.Clone()
	session := r.session.Clone()
	messages := make([]domain.Message, 0, len(session.History)+len(working.Transcript)+1)
	messages = append(messages, domain.Message{
		ID:    "msg-system",
		RunID: r.ref.RunID,
		Role:  domain.MessageRoleSystem,
		Text:  r.config.Instructions,
	})
	messages = append(messages, session.History...)
	messages = append(messages, working.Transcript...)
	tools := make([]domain.ToolDefinition, 0, len(r.tools))
	for _, binding := range r.tools {
		tools = append(tools, binding.validator.Definition())
	}
	return model.Request{
		Ref:            r.ref,
		ModelRef:       r.config.ModelRef,
		Messages:       messages,
		Tools:          tools,
		FailureNotices: session.FailureNotices,
	}
}

// pendingCall is the per-call state of one announced tool call:
// its declared ordinal, its identity, and the argument fragments
// accumulated so far. Calls are keyed by CallID, so interleaved
// fragments for different calls resolve independently of arrival
// order; the declared order is fixed only at completion, when the
// calls are materialized by Ordinal.
type pendingCall struct {
	ordinal int
	call    domain.ToolCall
	args    *strings.Builder
}

// consumeModel consumes one model stream until its completed event,
// assembling text and tool-argument fragments by CallID. It stops
// consuming at completed and closes the stream; it never reads to
// EOF to detect a second completed or later deltas, and it never
// executes fragments. Usage is added exactly once per attempt: the
// completed event's Usage, or nil when the attempt produced no
// usable usage.
//
// On a malformed stream, an unsuccessful completion, or a transport
// error it returns a runFailure. A Run context end takes precedence
// over apparent success or model failure: when the Run context ended,
// the outcome is the context outcome, not the model error.
func (r *runState) consumeModel(stream model.Stream, invCtx context.Context, stepID, msgID string) (*modelResponse, *runFailure) {
	defer stream.Close()
	resp := &modelResponse{stepID: stepID, msgID: msgID}
	var text strings.Builder
	pending := make(map[string]*pendingCall)
	// ordinals maps a declared ordinal to the CallID that claimed
	// it, so a second distinct call claiming the same ordinal is
	// rejected at announcement.
	ordinals := make(map[int]string)
	for {
		// Check context before initiating each Next, not only
		// after it returns: Stream may return a stream after its
		// invocation context already expired, and cancellation may
		// land while a preceding fragment is processed. The
		// stream's deferred Close is already installed, so
		// returning here still closes it. The invocation was
		// attempted, so it counts once.
		if err := r.ctx.Err(); err != nil {
			_ = r.usage.Add(nil)
			return nil, ctxRunFailure(r)
		}
		if invCtx.Err() != nil {
			_ = r.usage.Add(nil)
			return nil, modelFailure(r.ref, "model invocation timed out")
		}
		ev, err := stream.Next(invCtx)
		if err != nil {
			_ = r.usage.Add(nil)
			if r.ctx.Err() != nil {
				return nil, ctxRunFailure(r)
			}
			if invCtx.Err() != nil {
				// The invocation context ended while the Run is
				// alive: an invocation-only timeout is a fatal
				// model error. It precedes the EOF check: a stream
				// that ends because its context expired is a
				// timeout, not a protocol violation.
				return nil, modelFailure(r.ref, "model invocation timed out")
			}
			if errors.Is(err, io.EOF) {
				return nil, protocolFailure(r.ref, "model stream ended before completed")
			}
			if errors.Is(err, model.ErrProtocol) {
				// The sentinel is checked where the generic model
				// error would otherwise be produced, after the
				// genuine premature EOF branch: an error matching
				// both keeps the EOF diagnostic.
				return nil, protocolFailure(r.ref, "model protocol violation")
			}
			return nil, modelFailure(r.ref, "model invocation failed")
		}
		// A successful return is not proof the invocation is still
		// live: a nonconforming adapter may keep returning events
		// after its context ended. Stop on context end before
		// consuming further work: no partial response is committed
		// and no tools execute. A completed report that arrived
		// with the context end still counts its attempt exactly
		// once, with valid usage preserved, while the context
		// outcome wins.
		if r.ctx.Err() != nil || invCtx.Err() != nil {
			if ev.Kind == model.ModelEventCompleted {
				_ = r.usage.Add(ev.Usage)
			} else {
				_ = r.usage.Add(nil)
			}
			if r.ctx.Err() != nil {
				return nil, ctxRunFailure(r)
			}
			return nil, modelFailure(r.ref, "model invocation timed out")
		}
		switch ev.Kind {
		case model.ModelEventTextDelta:
			text.WriteString(ev.TextDelta)
			r.emitMessageDelta(msgID, ev.TextDelta)
		case model.ModelEventToolCallStart:
			if ev.CallID == "" || ev.ToolName == "" {
				_ = r.usage.Add(nil)
				return nil, protocolFailure(r.ref, "model announced a tool call without an ID or name")
			}
			if _, duplicate := pending[ev.CallID]; duplicate {
				_ = r.usage.Add(nil)
				return nil, protocolFailure(r.ref, "model announced a duplicate tool call ID")
			}
			if ev.Ordinal < 0 {
				_ = r.usage.Add(nil)
				return nil, protocolFailure(r.ref, "model announced a tool call with a negative ordinal")
			}
			if _, duplicate := ordinals[ev.Ordinal]; duplicate {
				_ = r.usage.Add(nil)
				return nil, protocolFailure(r.ref, "model announced two tool calls with the same ordinal")
			}
			// A larger ordinal arriving before smaller ones is
			// valid: arrival order does not determine execution
			// order, and a missing position is only an error at
			// completion, when the dense set is checked.
			ordinals[ev.Ordinal] = ev.CallID
			pending[ev.CallID] = &pendingCall{
				ordinal: ev.Ordinal,
				call:    domain.ToolCall{ID: ev.CallID, Name: ev.ToolName},
				args:    new(strings.Builder),
			}
		case model.ModelEventToolArgumentsDelta:
			call, ok := pending[ev.CallID]
			if !ok {
				_ = r.usage.Add(nil)
				return nil, protocolFailure(r.ref, "model sent arguments for an unannounced tool call")
			}
			call.args.WriteString(ev.ArgumentsDelta)
		case model.ModelEventCompleted:
			resp.finish = ev.FinishReason
			resp.usage = ev.Usage
			if err := r.usage.Add(ev.Usage); err != nil {
				var runErr *domain.RunError
				if errors.As(err, &runErr) {
					// The usage error is about this model step:
					// attach the Run identity and the step, which
					// the usage summary cannot know.
					correlated := runErr.Clone()
					correlated.Ref = r.ref
					correlated.StepID = stepID
					return nil, &runFailure{status: domain.RunStatusFailed, failure: correlated}
				}
				return nil, protocolFailure(r.ref, "model reported invalid usage")
			}
			if !ev.FinishReason.Valid() {
				return nil, protocolFailure(r.ref, "model returned an unknown finish reason")
			}
			switch ev.FinishReason {
			case model.FinishReasonLength, model.FinishReasonContentFilter:
				// Unsuccessful completion: valid reported Usage was
				// counted once above; no partial message is
				// committed, no tools execute, and no
				// model.completed or message.completed is emitted.
				// The reason names the termination, as Proposal
				// 0001 requires, instead of one generic message.
				if ev.FinishReason == model.FinishReasonLength {
					return nil, modelFailure(r.ref, "model invocation ended: output length limit")
				}
				return nil, modelFailure(r.ref, "model invocation ended: content filter")
			case model.FinishReasonStop:
				if len(pending) != 0 || text.Len() == 0 {
					return nil, protocolFailure(r.ref, "model stop response must have text and no tool calls")
				}
			case model.FinishReasonToolCalls:
				if len(pending) == 0 {
					return nil, protocolFailure(r.ref, "model tool_calls response must have at least one call")
				}
				// Materialize the calls in declared ordinal
				// order. The list is allocated from the actual
				// number of announced calls, never from an
				// untrusted ordinal, so a huge ordinal cannot
				// inflate the allocation. Each ordinal is
				// bounds-checked before indexing. Uniqueness
				// was enforced at announcement (one CallID per
				// ordinal), so n distinct in-range ordinals are
				// exactly the dense set 0..n-1; no separate
				// density check is needed. A missing position
				// (for example ordinals {0,2} with n=2) or an
				// out-of-range ordinal fails here, after the
				// completed event's usage was counted above:
				// no tools execute and no partial assistant
				// message is committed.
				n := len(pending)
				ordered := make([]domain.ToolCall, n)
				for _, call := range pending {
					if call.ordinal < 0 || call.ordinal >= n {
						return nil, protocolFailure(r.ref, "model tool_calls response has a missing or out-of-range tool call ordinal")
					}
					call.call.Arguments = call.args.String()
					ordered[call.ordinal] = call.call
				}
				resp.calls = ordered
			}
			resp.text = text.String()
			if err := r.assistantMessage(resp).Validate(); err != nil {
				return nil, protocolFailure(r.ref, "model response is not a valid assistant message")
			}
			return resp, nil
		default:
			_ = r.usage.Add(nil)
			return nil, protocolFailure(r.ref, "model sent an unknown event kind")
		}
	}
}

// assistantMessage builds the assistant message for a validated
// model response: the preassigned message ID, the producing model
// step, the assembled text, and the calls in declared ordinal
// order.
func (r *runState) assistantMessage(resp *modelResponse) domain.Message {
	return domain.Message{
		ID:          resp.msgID,
		RunID:       r.ref.RunID,
		Role:        domain.MessageRoleAssistant,
		Text:        resp.text,
		ModelStepID: resp.stepID,
		ToolCalls:   resp.calls,
	}
}

// commitAssistant commits one assembled model response. For a final
// stop response it performs the single atomic assistant message +
// model step + usage + Completed commit: there is no second terminal
// write. It then emits model.completed, message.completed and
// run.completed in that order and resolves the Run. For a tool_calls
// response it commits the assistant message and emits
// model.completed and message.completed; the loop continues with the
// tool batch.
//
// It returns (true, nil) when the Run resolved terminal, (false,
// nil) to continue with the tool batch, or (false, failure) when the
// Run must end with failure.
func (r *runState) commitAssistant(resp *modelResponse) (bool, *runFailure) {
	if resp.finish == model.FinishReasonStop {
		// The Run context must still be alive: a final answer
		// committed after cancellation would be a completion that
		// lost the race.
		if err := r.ctx.Err(); err != nil {
			return false, ctxRunFailure(r)
		}
		next := r.working.Clone()
		next.Transcript = append(next.Transcript, r.assistantMessage(resp))
		completeStep(&next, resp.stepID, nil)
		next.Status = domain.RunStatusCompleted
		next.Phase = ""
		next.EndedAt = time.Now().UTC()
		next.FinalMessageID = resp.msgID
		committed, err := r.commitFresh(next)
		if err != nil {
			// The final terminal commit itself failed: route
			// directly to the exceptional cleanup path. A second
			// terminal write must never be attempted.
			return false, &runFailure{terminal: true}
		}
		r.emitModelCompleted(resp.stepID, resp.usage)
		r.emitMessageCompleted(committed, resp.msgID)
		result := resultFromSnapshot(committed)
		r.emit(event.EventRunCompleted, func(ev *event.Event) {
			ev.Result = &result
		})
		r.resolve(committed)
		return true, nil
	}
	next := r.working.Clone()
	next.Transcript = append(next.Transcript, r.assistantMessage(resp))
	completeStep(&next, resp.stepID, nil)
	next.Phase = domain.RunPhaseCommitting
	committed, err := r.commit(r.ctx, next)
	if err != nil {
		return false, r.afterCommitError()
	}
	r.emitModelCompleted(resp.stepID, resp.usage)
	r.emitMessageCompleted(committed, resp.msgID)
	return false, nil
}
