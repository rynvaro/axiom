package execution

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/tool"
)

// executeBatch executes one assembled tool-call batch serially, in
// declared order, producing exactly one correlated tool result per
// call before the next model round. It returns nil to continue the
// loop, or a runFailure the loop must end the Run with: the context
// outcome, a step-budget exhaustion, a storage failure, or a fatal
// invariant failure. Unexecuted calls get no tool message and no
// fabricated result; the batch is excluded from the next model
// context as one unit, and the terminal snapshot records the partial
// batch as-is.
func (r *runState) executeBatch(resp *modelResponse) *runFailure {
	for _, call := range resp.calls {
		if failure := r.executeCall(resp, call); failure != nil {
			return failure
		}
	}
	return nil
}

// executeCall executes one tool call. A rejected call (unknown or
// disallowed tool, invalid arguments) never invokes an executor and
// emits no tool.started event: its failed attempt and correlated
// result are committed together in one write. An executed call
// commits its step start first, then its outcome. Every attempted
// call consumes one step, including rejected calls.
func (r *runState) executeCall(resp *modelResponse, call domain.ToolCall) *runFailure {
	if err := r.ctx.Err(); err != nil {
		return ctxRunFailure(r)
	}
	if len(r.working.Steps) >= r.config.Limits.MaxSteps {
		return &runFailure{status: domain.RunStatusFailed, failure: limitExceededError(r.ref)}
	}
	binding, allowed := r.byName[call.Name]
	if !allowed {
		return r.commitRejected(resp, call, "tool call rejected: tool is not allowed")
	}
	if err := binding.validator.ValidateArguments(call.Arguments); err != nil {
		// Any validation error, including a resource-limit
		// rejection, is a normal tool_rejected result: the executor
		// is never invoked for the call.
		return r.commitRejected(resp, call, "tool call rejected: invalid arguments")
	}
	stepID, ordinal := r.nextStepID()
	// Persist the tool step start before invoking the executor.
	next := r.working.Clone()
	next.Steps = append(next.Steps, domain.Step{
		ID:          stepID,
		Ordinal:     ordinal,
		Kind:        domain.StepKindTool,
		Status:      domain.StepStatusRunning,
		Attempt:     1,
		ModelStepID: resp.stepID,
		ToolCallID:  call.ID,
		StartedAt:   time.Now().UTC(),
	})
	next.Phase = domain.RunPhaseExecutingTool
	if _, err := r.commit(r.ctx, next); err != nil {
		return r.afterCommitError()
	}
	// Recheck context before initiating external work.
	if err := r.ctx.Err(); err != nil {
		return ctxRunFailure(r)
	}
	r.emitToolStarted(stepID, call.ID)
	invCtx, cancel := r.invocationCtx()
	defer cancel()
	text, err := binding.executor.Execute(invCtx, call)
	// The Run context ended: the Run deadline or cancellation
	// outcome wins regardless of the executor error or apparent
	// success. The committed Running step is finalized by the
	// terminal commit.
	if r.ctx.Err() != nil {
		return ctxRunFailure(r)
	}
	result, fatal := mapExecutorError(r.ref, invCtx, err, resp.stepID, stepID, call.ID, text)
	if fatal != nil {
		// A fatal invariant failure ends the Run at once, with no
		// fabricated tool result for this call and no further calls
		// in the batch. The committed Running step is finalized as
		// Failed by the terminal commit.
		return fatal
	}
	next = r.working.Clone()
	completeStep(&next, stepID, result.Failure)
	next.Transcript = append(next.Transcript, toolMessage(r.ref, r.nextMessageID(), resp.stepID, result))
	next.Phase = domain.RunPhaseCommitting
	if _, err := r.commit(r.ctx, next); err != nil {
		return r.afterCommitError()
	}
	if result.Failure == nil {
		r.emitToolCompleted(stepID, call.ID)
	} else {
		r.emitToolFailed(stepID, call.ID, result.Failure)
	}
	return nil
}

// commitRejected commits one rejected tool call: its failed step and
// its correlated tool_rejected result together, without a
// tool.started event. The step still consumes the Run's step budget.
func (r *runState) commitRejected(resp *modelResponse, call domain.ToolCall, message string) *runFailure {
	stepID, ordinal := r.nextStepID()
	failure := &domain.RunError{
		Code:       domain.ErrorToolRejected,
		Message:    message,
		Ref:        r.ref,
		StepID:     stepID,
		ToolCallID: call.ID,
	}
	result := &domain.ToolResult{
		ModelStepID: resp.stepID,
		CallID:      call.ID,
		Failure:     failure,
	}
	next := r.working.Clone()
	next.Steps = append(next.Steps, domain.Step{
		ID:          stepID,
		Ordinal:     ordinal,
		Kind:        domain.StepKindTool,
		Status:      domain.StepStatusFailed,
		Attempt:     1,
		ModelStepID: resp.stepID,
		ToolCallID:  call.ID,
		StartedAt:   time.Now().UTC(),
		EndedAt:     time.Now().UTC(),
		Failure:     failure,
	})
	next.Transcript = append(next.Transcript, toolMessage(r.ref, r.nextMessageID(), resp.stepID, result))
	next.Phase = domain.RunPhaseCommitting
	if _, err := r.commit(r.ctx, next); err != nil {
		return r.afterCommitError()
	}
	r.emitToolFailed(stepID, call.ID, failure)
	return nil
}

// toolMessage builds the tool message carrying one correlated tool
// result: the next message ID, the originating model step, and the
// result. Tool output lives only in the result.
func toolMessage(ref domain.RunRef, msgID, modelStepID string, result *domain.ToolResult) domain.Message {
	return domain.Message{
		ID:          msgID,
		RunID:       ref.RunID,
		Role:        domain.MessageRoleTool,
		ModelStepID: modelStepID,
		ToolResult:  result,
	}
}

// mapExecutorError maps one executor outcome to the tool result for
// the call, or to a fatal Run failure, with the Run context known to
// be alive. The caller checks the Run context first: when it ended,
// the Run deadline or cancellation outcome wins regardless of the
// executor error or apparent success. The remaining order is the
// specification's: (1) the tool invariant sentinel is a fatal
// internal error; (2) the invocation context ended: the call did
// not complete, so any returned text is discarded and the result is
// an ordinary tool error, distinguishing a timeout from other
// invocation cancellation; (3) a valid tool.PublicError adopts its
// authorized message as the tool error message; (4) any other
// non-nil error is an ordinary tool error with the fixed message
// "tool execution failed", even when it wraps context errors while
// the contexts remain active; (5) nil error with both contexts live
// is a success, and the returned text is the result. Tool error
// messages are fixed safe values, except for a validated PublicError
// message: any other executor-supplied error text is never surfaced
// to the model or the event stream. Every failure carries the
// complete correlation identity: the RunRef, the failing tool step,
// and the tool call. The result itself still carries the model step
// ID, which identifies the model step that produced the call.
func mapExecutorError(ref domain.RunRef, invCtx context.Context, err error, modelStepID, stepID, callID, text string) (*domain.ToolResult, *runFailure) {
	if errors.Is(err, tool.ErrToolInvariant) {
		return nil, &runFailure{
			status: domain.RunStatusFailed,
			failure: &domain.RunError{
				Code:       domain.ErrorInternal,
				Message:    "tool execution invariant violated",
				Ref:        ref,
				StepID:     stepID,
				ToolCallID: callID,
			},
		}
	}
	if invCtx.Err() != nil {
		// The invocation context ended before or during the call,
		// so a (text, nil) return cannot be trusted: the call may
		// have timed out while its side effect was still in
		// flight. Discard the text and report a tool error.
		message := "tool invocation cancelled"
		if errors.Is(invCtx.Err(), context.DeadlineExceeded) {
			message = "tool invocation timed out"
		}
		return &domain.ToolResult{
			ModelStepID: modelStepID,
			CallID:      callID,
			Failure: &domain.RunError{
				Code:       domain.ErrorTool,
				Message:    message,
				Ref:        ref,
				StepID:     stepID,
				ToolCallID: callID,
			},
		}, nil
	}
	if err == nil {
		return &domain.ToolResult{ModelStepID: modelStepID, CallID: callID, Text: text}, nil
	}
	// A valid PublicError adopts its authorized message. Only the
	// first errors.As match governs: an invalid first match falls
	// back to the generic message without scanning further. The
	// match is a concrete pointer, so a direct nil comparison
	// detects a typed nil; no reflection-based nil check is needed.
	var publicErr *tool.PublicError
	if errors.As(err, &publicErr) && publicErr != nil {
		if message, ok := publicErrorMessage(publicErr.Message); ok {
			return &domain.ToolResult{
				ModelStepID: modelStepID,
				CallID:      callID,
				Failure: &domain.RunError{
					Code:       domain.ErrorTool,
					Message:    message,
					Ref:        ref,
					StepID:     stepID,
					ToolCallID: callID,
				},
			}, nil
		}
	}
	return &domain.ToolResult{
		ModelStepID: modelStepID,
		CallID:      callID,
		Failure: &domain.RunError{
			Code:       domain.ErrorTool,
			Message:    "tool execution failed",
			Ref:        ref,
			StepID:     stepID,
			ToolCallID: callID,
		},
	}, nil
}

// maxPublicErrorBytes bounds a tool.PublicError message: at most
// 4096 UTF-8 bytes. The engine currently bounds no other tool
// result text; this cap bounds the transcript, Session history,
// events, and the next model request with one number.
const maxPublicErrorBytes = 4096

// publicErrorMessage validates a PublicError message: nonblank,
// valid UTF-8, and at most maxPublicErrorBytes bytes. It returns
// the message verbatim when valid. Nonblank means the message
// contains at least one non-whitespace rune.
func publicErrorMessage(message string) (string, bool) {
	if len(message) == 0 || len(message) > maxPublicErrorBytes {
		return "", false
	}
	if !utf8.ValidString(message) {
		return "", false
	}
	if strings.TrimSpace(message) == "" {
		return "", false
	}
	return message, true
}
