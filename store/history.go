package store

import (
	"fmt"

	"github.com/rynvaro/axiom/domain"
)

// TerminalHistory computes the terminal publication of a Run: the
// messages to append to the Session history and, for a failed or
// cancelled Run under the retain policy, the typed failure notice. It
// is a pure function: it reads only the supplied Run snapshot and never
// touches storage, so the Store and any future adapter share the same
// publication rules.
//
// Completed publishes the entire transcript, validated: every message
// must belong to this Run, pass Message.Validate, and be fully
// correlated. Failed or Cancelled under Isolate publishes nothing.
// Under Retain it publishes the longest valid committed prefix plus one
// notice anchored at the last retained message of this Run, or empty
// when nothing is retained. An incomplete tool-call batch and
// everything after it are excluded, and no fabricated results are
// published. A non-terminal Run, an unknown failure-history policy, or
// (for Completed) an invalid transcript is an error.
//
// The returned messages and notice are independent copies of the Run's
// data; the caller may retain them.
func TerminalHistory(run domain.RunSnapshot) (messages []domain.Message, notice *domain.RunFailureNotice, err error) {
	// Work on a private copy so the returned values never alias the
	// caller's Run.
	run = run.Clone()
	if run.Ref.SessionID == "" || run.Ref.RunID == "" {
		return nil, nil, &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: TerminalHistory requires a Run Ref"}
	}
	if !run.Config.FailureHistoryPolicy.Valid() {
		return nil, nil, &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: TerminalHistory requires a known failure history policy"}
	}
	if !run.Status.IsTerminal() {
		return nil, nil, &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: TerminalHistory requires a terminal Run"}
	}
	switch run.Status {
	case domain.RunStatusCompleted:
		if len(run.Transcript) == 0 {
			return nil, nil, &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: TerminalHistory requires a non-empty transcript for a completed Run"}
		}
		prefix, _, problem := scanTranscript(run.Transcript, run.Ref.RunID)
		if problem != "" {
			return nil, nil, &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: completed transcript is invalid: " + problem}
		}
		return prefix, nil, nil
	case domain.RunStatusFailed, domain.RunStatusCancelled:
		if run.Config.FailureHistoryPolicy != domain.FailureHistoryRetain {
			return nil, nil, nil
		}
		prefix, incomplete, _ := scanTranscript(run.Transcript, run.Ref.RunID)
		return prefix, terminalNotice(&run, prefix, incomplete), nil
	default:
		return nil, nil, &domain.RunError{Code: domain.ErrorInvalidInput, Message: "store: TerminalHistory requires a terminal Run"}
	}
}

// scanTranscript returns the longest valid committed transcript prefix
// for the given Run, whether an incomplete tool-call batch was omitted,
// and a description of the first problem, or empty when the whole
// transcript is valid.
//
// A message is retained only when it belongs to this Run, passes
// Message.Validate, and is fully correlated: a tool-call batch is
// retained only when every call has exactly one result in the whole
// transcript, positioned after its call, and the results are the
// consecutive messages immediately following the assistant message,
// one result per call, in declared call order. Message IDs are unique
// within the Run: a repeated ID ends the prefix, and a repeated ID
// inside a tool-call batch excludes the whole batch. A dangling or
// unrelated tool result, a duplicate result, a result that does not
// follow its call, or any other malformed entry ends the prefix, and
// everything after it is excluded.
//
// incomplete is true when the omitted remainder contains tool activity:
// omitted tool calls may already have had external effects, and no
// fabricated results were published for them.
func scanTranscript(transcript []domain.Message, runID string) (prefix []domain.Message, incomplete bool, problem string) {
	truncate := func(at int, cause string) ([]domain.Message, bool, string) {
		omittedToolActivity := false
		for _, msg := range transcript[at:] {
			if len(msg.ToolCalls) > 0 || msg.ToolResult != nil {
				omittedToolActivity = true
				break
			}
		}
		return prefix, omittedToolActivity, cause
	}
	// Index tool results by their originating model Step and call, so a
	// call is complete only when it has exactly one result in the whole
	// transcript, positioned after its call. A duplicate or misplaced
	// result invalidates the whole batch, not just the extra message.
	results := make(map[resultKey][]int, len(transcript))
	for i, msg := range transcript {
		if msg.Role == domain.MessageRoleTool && msg.ToolResult != nil {
			key := resultKey{msg.ToolResult.ModelStepID, msg.ToolResult.CallID}
			results[key] = append(results[key], i)
		}
	}
	// Message IDs are unique within the Run: a repeated ID ends the
	// prefix, and a repeated ID inside a tool-call batch excludes the
	// whole batch. Reuse of the same ID in another Run is unaffected,
	// because the scan only ever sees this Run's transcript.
	seenIDs := make(map[string]bool, len(transcript))
	for i := 0; i < len(transcript); i++ {
		msg := transcript[i]
		if msg.RunID != runID {
			return truncate(i, fmt.Sprintf("message %q belongs to another Run", msg.ID))
		}
		if err := msg.Validate(); err != nil {
			return truncate(i, fmt.Sprintf("message %q is invalid: %v", msg.ID, err))
		}
		if seenIDs[msg.ID] {
			return truncate(i, fmt.Sprintf("message ID %q is repeated in this Run", msg.ID))
		}
		switch msg.Role {
		case domain.MessageRoleUser:
			prefix = append(prefix, msg)
			seenIDs[msg.ID] = true
		case domain.MessageRoleAssistant:
			if len(msg.ToolCalls) == 0 {
				prefix = append(prefix, msg)
				seenIDs[msg.ID] = true
				continue
			}
			for _, call := range msg.ToolCalls {
				positions, ok := results[resultKey{msg.ModelStepID, call.ID}]
				if !ok || len(positions) != 1 || positions[0] <= i {
					return truncate(i, fmt.Sprintf("tool call %q has no single result after its call", call.ID))
				}
			}
			// The results must also be the consecutive messages
			// immediately following this one, in declared call
			// order: the result at position i+1+k answers
			// msg.ToolCalls[k]. An interleaved, unrelated, or
			// out-of-order result means the batch is not cleanly
			// correlated, and nothing from it is published.
			end := i + 1 + len(msg.ToolCalls)
			if end > len(transcript) {
				return truncate(i, fmt.Sprintf("tool-call batch of message %q has no complete set of results", msg.ID))
			}
			seenIDs[msg.ID] = true
			for j := i + 1; j < end; j++ {
				next := transcript[j]
				if next.RunID != runID {
					return truncate(i, fmt.Sprintf("tool result %q belongs to another Run", next.ID))
				}
				if err := next.Validate(); err != nil {
					return truncate(i, fmt.Sprintf("tool result %q is invalid: %v", next.ID, err))
				}
				call := msg.ToolCalls[j-i-1]
				if next.Role != domain.MessageRoleTool || next.ToolResult == nil || next.ToolResult.ModelStepID != msg.ModelStepID || next.ToolResult.CallID != call.ID {
					return truncate(i, fmt.Sprintf("tool-call batch of message %q has no complete set of results in declared order", msg.ID))
				}
				if seenIDs[next.ID] {
					return truncate(i, fmt.Sprintf("tool result %q repeats a Message ID in this Run", next.ID))
				}
				// Record each result's ID immediately, so a second
				// result in the same batch with the same ID is
				// caught here instead of passing as unseen.
				seenIDs[next.ID] = true
			}
			prefix = append(prefix, msg)
			prefix = append(prefix, transcript[i+1:end]...)
			i = end - 1
		default:
			// A tool message outside its batch, or any other role,
			// cannot be retained without its originating call.
			return truncate(i, fmt.Sprintf("tool message %q has no originating call in this Run", msg.ID))
		}
	}
	return prefix, false, ""
}

// resultKey identifies one tool result by its originating model Step
// and ToolCall ID.
type resultKey struct {
	modelStepID string
	callID      string
}

// terminalNotice builds the failure notice for a failed or cancelled
// Run under the retain policy. AfterMessageID anchors the notice at
// the last retained message of this Run, or is empty when nothing was
// retained; it never refers to a message from another Run. Failure is
// a copy of the Run's terminal error, with Ref set to this Run.
func terminalNotice(run *domain.RunSnapshot, prefix []domain.Message, incomplete bool) *domain.RunFailureNotice {
	after := ""
	if len(prefix) > 0 {
		after = prefix[len(prefix)-1].ID
	}
	return &domain.RunFailureNotice{
		Ref:                 run.Ref,
		AfterMessageID:      after,
		Status:              run.Status,
		Failure:             terminalFailure(run),
		IncompleteToolBatch: incomplete,
	}
}

// terminalFailure returns a copy of the Run's terminal error, with Ref
// set to the Run. A failed or cancelled Run without one gets a
// synthesized safe error, so a published notice is never missing its
// reason.
func terminalFailure(run *domain.RunSnapshot) *domain.RunError {
	if run.Failure != nil {
		failure := run.Failure.Clone()
		failure.Ref = run.Ref
		return failure
	}
	if run.Status == domain.RunStatusCancelled {
		return &domain.RunError{Code: domain.ErrorCancelled, Message: "run cancelled", Ref: run.Ref}
	}
	return &domain.RunError{Code: domain.ErrorInternal, Message: "unexplained internal failure", Ref: run.Ref}
}
