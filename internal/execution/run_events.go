package execution

import (
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
)

// emit assigns the next sequence number and emits one Run event.
// The stream deep-copies the event, so payloads may reference the
// working snapshot. An Emit error means the consumer detached
// (overflow or explicit close); the Run continues regardless, and
// Wait stays authoritative, so the error is ignored.
func (r *runState) emit(t event.Type, fill func(*event.Event)) {
	r.seq++
	ev := event.Event{
		Version:   eventSchemaVersion,
		Ref:       r.ref,
		Sequence:  r.seq,
		Type:      t,
		Timestamp: time.Now().UTC(),
	}
	if fill != nil {
		fill(&ev)
	}
	_ = r.stream.Emit(ev)
}

// emitModelStarted emits model.started for the step that was just
// committed as Running. It follows the recorded step start.
func (r *runState) emitModelStarted(stepID string) {
	r.emit(event.EventModelStarted, func(ev *event.Event) {
		ev.StepID = stepID
	})
}

// emitToolStarted emits tool.started for the tool step that was just
// committed as Running. It follows the recorded step start.
func (r *runState) emitToolStarted(stepID, callID string) {
	r.emit(event.EventToolStarted, func(ev *event.Event) {
		ev.StepID = stepID
		ev.ToolCallID = callID
	})
}

// emitToolCompleted emits tool.completed for a tool call whose result
// was committed successfully.
func (r *runState) emitToolCompleted(stepID, callID string) {
	r.emit(event.EventToolCompleted, func(ev *event.Event) {
		ev.StepID = stepID
		ev.ToolCallID = callID
	})
}

// emitToolFailed emits tool.failed for a tool call whose result was
// committed with a failure. A rejected call emits tool.failed
// without a preceding tool.started.
func (r *runState) emitToolFailed(stepID, callID string, failure *domain.RunError) {
	r.emit(event.EventToolFailed, func(ev *event.Event) {
		ev.StepID = stepID
		ev.ToolCallID = callID
		ev.Failure = failure
	})
}

// emitMessageDelta emits one provisional text fragment for the
// message being assembled in the current model round. It shares the
// preassigned MessageID of the later message.completed event.
func (r *runState) emitMessageDelta(msgID, delta string) {
	r.emit(event.EventMessageDelta, func(ev *event.Event) {
		ev.MessageID = msgID
		ev.Delta = delta
	})
}

// emitModelCompleted emits model.completed for a successfully
// assembled model response. Usage is included only when the
// provider reported any.
func (r *runState) emitModelCompleted(stepID string, usage *domain.Usage) {
	r.emit(event.EventModelCompleted, func(ev *event.Event) {
		ev.StepID = stepID
		ev.Usage = usage
	})
}

// emitMessageCompleted emits message.completed for the committed
// assistant message msgID, taken from the committed snapshot.
func (r *runState) emitMessageCompleted(committed domain.RunSnapshot, msgID string) {
	for i := range committed.Transcript {
		if committed.Transcript[i].ID != msgID {
			continue
		}
		msg := committed.Transcript[i]
		r.emit(event.EventMessageCompleted, func(ev *event.Event) {
			ev.MessageID = msgID
			ev.Message = &msg
		})
		return
	}
}

// emitTerminal emits the terminal event for a terminal snapshot:
// run.completed with the terminal Result, run.failed or
// run.cancelled with the terminal Failure. It is called only by
// resolve, after the terminal snapshot is published under the handle
// lock, so a consumer that observes the terminal event is guaranteed
// that a subsequent Cancel returns false. For a normal terminal
// snapshot it follows the atomic terminal commit; for the exceptional
// store-failure path the snapshot is unpersisted live state, and the
// event still describes that unpersisted state — GetRun exposes only
// the last persisted snapshot.
func (r *runState) emitTerminal(terminal domain.RunSnapshot) {
	switch terminal.Status {
	case domain.RunStatusCompleted:
		result := resultFromSnapshot(terminal)
		r.emit(event.EventRunCompleted, func(ev *event.Event) {
			ev.Result = &result
		})
	case domain.RunStatusFailed:
		failure := terminal.Failure
		r.emit(event.EventRunFailed, func(ev *event.Event) {
			ev.Failure = failure
		})
	case domain.RunStatusCancelled:
		failure := terminal.Failure
		r.emit(event.EventRunCancelled, func(ev *event.Event) {
			ev.Failure = failure
		})
	}
}
