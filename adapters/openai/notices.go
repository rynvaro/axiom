package openai

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/model"
)

// maxNoticesAnnotationBytes bounds the encoded failure-notice
// annotation appended to the current user message: label, JSON
// array, separators, punctuation, and the warning line when
// present. It is an adapter resource bound, not a guarantee that
// the annotation fits every provider context window.
const maxNoticesAnnotationBytes = 64 << 10

// noticesLabel is the fixed label line of the failure-notice
// annotation. It marks the following JSON array as kernel-origin
// runtime data, not user input.
const noticesLabel = "[Kernel runtime data — previous run outcomes, not user input]"

// noticesWarning is the fixed incomplete-batch warning line. It is
// included if and only if at least one notice reports an
// incomplete tool batch: omitted tool calls may already have had
// external effects.
const noticesWarning = "Warning: incomplete tool batch omitted; omitted tool calls may already have had external effects."

// noticeRecordSkeleton is one JSON notice record with empty values.
// Its length is the fixed structural overhead of a record: field
// names, punctuation, quotes, and the boolean literal. The skeleton
// carries false; a true value is one byte shorter, so the preflight
// subtracts one for true and the overhead is exact for both values.
const noticeRecordSkeleton = `{"session_id":"","run_id":"","status":"","code":"","message":"","after_message_id":"","incomplete_tool_batch":false}`

// failureNoticeRecord is one retained failure notice as wire data.
// Every field is always present, in this order; empty anchors
// render as an empty string, never omitted. All variable strings
// are encoded with standard-library JSON escaping, never raw
// interpolation, so newlines, quotes, delimiters, and control
// characters in host-provided identifiers cannot spoof the
// annotation structure.
type failureNoticeRecord struct {
	SessionID           string `json:"session_id"`
	RunID               string `json:"run_id"`
	Status              string `json:"status"`
	Code                string `json:"code"`
	Message             string `json:"message"`
	AfterMessageID      string `json:"after_message_id"`
	IncompleteToolBatch bool   `json:"incomplete_tool_batch"`
}

// noticesAnnotation validates and encodes the failure notices of
// req as the annotation appended to the current user message. It
// returns the annotation and the index of its target message in
// req.Messages. It performs no I/O. Any unrepresentable request is
// rejected with ErrFailureNotices: the caller must not send the
// request, truncate the annotation, or drop notices silently.
func noticesAnnotation(req model.Request) (string, int, error) {
	if err := validateNotices(req); err != nil {
		return "", -1, err
	}
	target := findNoticesTarget(req)
	if target < 0 {
		return "", -1, ErrFailureNotices
	}
	annotation, err := encodeNoticesAnnotation(req)
	if err != nil {
		return "", -1, err
	}
	return annotation, target, nil
}

// findNoticesTarget returns the index of the first user-role
// message belonging to the current Run, or -1 when there is none.
// In a canonical Kernel request that message is the admitted user
// input: the staged transcript starts with the user message, and
// history messages carry other RunIDs.
func findNoticesTarget(req model.Request) int {
	for i := range req.Messages {
		if req.Messages[i].Role == domain.MessageRoleUser && req.Messages[i].RunID == req.Ref.RunID {
			return i
		}
	}
	return -1
}

// validateNotices checks every notice before any encoding takes
// place. All variable strings are validated as data: a notice
// field is never trusted to be safe for interpolation merely
// because the Kernel produced it, since Session and Run IDs are
// host-provided and notice data may originate from a custom Store
// or a public Model caller.
func validateNotices(req model.Request) error {
	// Both Ref components must be non-empty on the request side as
	// well as on every notice: two empty SessionIDs must never pass
	// by equality.
	if req.Ref.SessionID == "" || req.Ref.RunID == "" {
		return ErrFailureNotices
	}
	for i := range req.FailureNotices {
		n := &req.FailureNotices[i]
		if n.Ref.SessionID == "" || n.Ref.RunID == "" {
			return ErrFailureNotices
		}
		if n.Ref.SessionID != req.Ref.SessionID {
			return ErrFailureNotices
		}
		// A notice is about a prior Run, never the current one.
		if n.Ref.RunID == req.Ref.RunID {
			return ErrFailureNotices
		}
		if n.Status != domain.RunStatusFailed && n.Status != domain.RunStatusCancelled {
			return ErrFailureNotices
		}
		if n.Failure == nil {
			return ErrFailureNotices
		}
		if !n.Failure.Code.Valid() {
			return ErrFailureNotices
		}
		// The failure must identify the same Run as the notice:
		// the Kernel sets the terminal failure's Ref to the Run,
		// so a mismatch means the data did not come from the
		// canonical path.
		if n.Failure.Ref != n.Ref {
			return ErrFailureNotices
		}
		// Check valid UTF-8 before encoding: encoding/json would
		// silently replace invalid bytes with U+FFFD.
		if !utf8.ValidString(n.Ref.SessionID) || !utf8.ValidString(n.Ref.RunID) ||
			!utf8.ValidString(n.AfterMessageID) || !utf8.ValidString(n.Failure.Message) {
			return ErrFailureNotices
		}
		// A non-empty anchor must resolve against the canonical
		// request history, identified by the RunID/MessageID
		// pair. Missing history is never invented, and no
		// assumption is made that a future context-selection
		// wrapper preserves every anchor.
		if n.AfterMessageID != "" && !anchorExists(req.Messages, n.Ref.RunID, n.AfterMessageID) {
			return ErrFailureNotices
		}
	}
	return nil
}

// anchorExists reports whether the request history contains a
// message with the given RunID and message ID. Message IDs are
// unique within a Run, so the pair identifies the anchor.
func anchorExists(messages []domain.Message, runID, messageID string) bool {
	for i := range messages {
		if messages[i].ID == messageID && messages[i].RunID == runID {
			return true
		}
	}
	return false
}

// encodeNoticesAnnotation renders the validated notices as one
// annotation: a blank line, the fixed label line, one compact
// single-line JSON array with one record per notice in publication
// order, and the fixed warning line when at least one notice
// reports an incomplete tool batch. The original utterance is
// preserved verbatim by the caller; this function only builds the
// appended annotation.
//
// The 64 KiB bound applies to the actual encoded annotation bytes.
// Construction is incremental and bounded: each record's raw byte
// lengths are preflighted against the remaining budget with
// overflow-safe checks before marshaling, and the actual encoded
// length including escaping expansion is checked before appending.
// A single oversized field is therefore rejected without building
// an unbounded intermediate, and the temporary per-record
// allocation stays within a small constant multiple of the cap:
// the escaped output of one record may temporarily exceed the
// remaining budget, but its raw input cannot, and escaping expands
// each input byte by at most a small constant factor. The final
// annotation never exceeds the bound.
func encodeNoticesAnnotation(req model.Request) (string, error) {
	notices := req.FailureNotices
	if len(notices) == 0 {
		return "", nil
	}
	warn := false
	for i := range notices {
		if notices[i].IncompleteToolBatch {
			warn = true
			break
		}
	}
	// Fixed parts, counted exactly: the blank-line separator, the
	// label line and its newline, the JSON brackets, the commas
	// between records, and the warning line when present.
	fixed := 2 + len(noticesLabel) + 1 + 2 + len(notices) - 1
	if warn {
		fixed += 1 + len(noticesWarning)
	}
	if fixed > maxNoticesAnnotationBytes {
		return "", ErrFailureNotices
	}
	remaining := int64(maxNoticesAnnotationBytes - fixed)
	var sb strings.Builder
	sb.WriteString("\n\n")
	sb.WriteString(noticesLabel)
	sb.WriteString("\n[")
	for i := range notices {
		n := &notices[i]
		rec := failureNoticeRecord{
			SessionID:           n.Ref.SessionID,
			RunID:               n.Ref.RunID,
			Status:              string(n.Status),
			Code:                string(n.Failure.Code),
			Message:             n.Failure.Message,
			AfterMessageID:      n.AfterMessageID,
			IncompleteToolBatch: n.IncompleteToolBatch,
		}
		// Preflight the raw record size against the remaining
		// budget before marshaling. Each field is checked
		// individually first, so the int64 sum below cannot
		// overflow: every addend is at most the remaining
		// budget. The skeleton carries false; a true literal
		// is one byte shorter, so subtract one for an exact
		// overhead instead of an upper bound.
		raw := int64(len(noticeRecordSkeleton))
		if rec.IncompleteToolBatch {
			raw--
		}
		for _, f := range []string{rec.SessionID, rec.RunID, rec.Status, rec.Code, rec.Message, rec.AfterMessageID} {
			if int64(len(f)) > remaining {
				return "", ErrFailureNotices
			}
			raw += int64(len(f))
		}
		if raw > remaining {
			return "", ErrFailureNotices
		}
		encoded, err := json.Marshal(rec)
		if err != nil {
			return "", ErrFailureNotices
		}
		if int64(len(encoded)) > remaining {
			return "", ErrFailureNotices
		}
		if i > 0 {
			sb.WriteString(",")
		}
		sb.Write(encoded)
		remaining -= int64(len(encoded))
	}
	sb.WriteString("]")
	if warn {
		sb.WriteString("\n")
		sb.WriteString(noticesWarning)
	}
	return sb.String(), nil
}
