package axiom

import "bytes"

// The clone methods in this file implement the copy rule of the execution
// specification: mutable slices, byte slices, and pointer fields that
// cross a boundary are copied, never shared. Snapshots returned to a
// caller are independent copies, so a caller mutating a returned snapshot
// can never corrupt stored state, and a later store write can never
// change a snapshot already handed out.
//
// The methods are unexported: copying is an internal kernel mechanism.
// Public snapshots are treated as read-only views; the store and the
// engine, which live in this package, are the only callers that need to
// produce copies.

func (t ToolDefinition) clone() ToolDefinition {
	if t.InputSchema != nil {
		t.InputSchema = bytes.Clone(t.InputSchema)
	}
	return t
}

func (c RunConfig) clone() RunConfig {
	if c.Tools != nil {
		tools := make([]ToolDefinition, len(c.Tools))
		for i, tool := range c.Tools {
			tools[i] = tool.clone()
		}
		c.Tools = tools
	}
	return c
}

func (s Step) clone() Step {
	s.Failure = s.Failure.Clone()
	return s
}

func (m Message) clone() Message {
	if m.ToolCalls != nil {
		calls := make([]ToolCall, len(m.ToolCalls))
		copy(calls, m.ToolCalls)
		m.ToolCalls = calls
	}
	if m.ToolResult != nil {
		result := m.ToolResult.clone()
		m.ToolResult = &result
	}
	return m
}

func (r ToolResult) clone() ToolResult {
	r.Failure = r.Failure.Clone()
	return r
}

func (n RunFailureNotice) clone() RunFailureNotice {
	n.Failure = n.Failure.Clone()
	return n
}

// clone returns a deep copy of s. History messages and failure notices
// are copied, so mutating the copy never affects the original.
func (s SessionSnapshot) clone() SessionSnapshot {
	if s.History != nil {
		history := make([]Message, len(s.History))
		for i, msg := range s.History {
			history[i] = msg.clone()
		}
		s.History = history
	}
	if s.FailureNotices != nil {
		notices := make([]RunFailureNotice, len(s.FailureNotices))
		for i, notice := range s.FailureNotices {
			notices[i] = notice.clone()
		}
		s.FailureNotices = notices
	}
	return s
}

// clone returns a deep copy of r. Configuration, steps, transcript, and
// the terminal error are copied, so mutating the copy never affects the
// original.
func (r RunSnapshot) clone() RunSnapshot {
	r.Config = r.Config.clone()
	if r.Steps != nil {
		steps := make([]Step, len(r.Steps))
		for i, step := range r.Steps {
			steps[i] = step.clone()
		}
		r.Steps = steps
	}
	if r.Transcript != nil {
		transcript := make([]Message, len(r.Transcript))
		for i, msg := range r.Transcript {
			transcript[i] = msg.clone()
		}
		r.Transcript = transcript
	}
	r.Failure = r.Failure.Clone()
	return r
}
