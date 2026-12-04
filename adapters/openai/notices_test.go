package openai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/model"
)

// noticesRequest builds a request with one retained failure notice
// about a prior Run (r1) and a current user message (r2). The
// history carries the anchor message m1.
func noticesRequest() model.Request {
	return model.Request{
		Ref:      domain.RunRef{SessionID: "s1", RunID: "r2"},
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{
			{ID: "m0", RunID: "r2", Role: domain.MessageRoleSystem, Text: "Be helpful."},
			{ID: "m1", RunID: "r1", Role: domain.MessageRoleUser, Text: "Hi."},
			{ID: "m2", RunID: "r2", Role: domain.MessageRoleUser, Text: "Hi again."},
		},
		FailureNotices: []domain.RunFailureNotice{
			{
				Ref:            domain.RunRef{SessionID: "s1", RunID: "r1"},
				AfterMessageID: "m1",
				Status:         domain.RunStatusFailed,
				Failure: &domain.RunError{
					Code:    domain.ErrorModel,
					Message: "model invocation failed",
					Ref:     domain.RunRef{SessionID: "s1", RunID: "r1"},
				},
			},
		},
	}
}

// wireUserContent returns the content of the nth wire message.
func wireUserContent(t *testing.T, params any, n int) string {
	t.Helper()
	body := marshalParams(t, params)
	messages, ok := body["messages"].([]any)
	if !ok || n >= len(messages) {
		t.Fatalf("messages = %v, want at least %d", body["messages"], n+1)
	}
	msg, ok := messages[n].(map[string]any)
	if !ok {
		t.Fatalf("message %d = %v, want an object", n, messages[n])
	}
	content, _ := msg["content"].(string)
	return content
}

func TestNoticesAnnotationExact(t *testing.T) {
	req := noticesRequest()
	// One incomplete notice: the warning line must be present.
	req.FailureNotices[0].IncompleteToolBatch = true
	params, err := buildParams(req, false)
	if err != nil {
		t.Fatalf("buildParams() = %v, want nil", err)
	}
	// The request itself must be unchanged: the annotation belongs
	// to the derived wire request only, never to canonical history.
	if got := req.Messages[2].Text; got != "Hi again." {
		t.Errorf("request message text = %q, want it unchanged", got)
	}
	want := "Hi again.\n\n" + noticesLabel + "\n" +
		`[{"session_id":"s1","run_id":"r1","status":"failed","code":"model_error","message":"model invocation failed","after_message_id":"m1","incomplete_tool_batch":true}]` + "\n" +
		noticesWarning
	if got := wireUserContent(t, params, 2); got != want {
		t.Errorf("wire content = %q, want %q", got, want)
	}
	// History messages travel unchanged.
	if got := wireUserContent(t, params, 1); got != "Hi." {
		t.Errorf("history content = %q, want it unchanged", got)
	}

	// A complete notice with an empty anchor: no warning line, and
	// the anchor field stays present as an empty string.
	req.FailureNotices[0].IncompleteToolBatch = false
	req.FailureNotices[0].AfterMessageID = ""
	params, err = buildParams(req, false)
	if err != nil {
		t.Fatalf("buildParams() = %v, want nil", err)
	}
	want = "Hi again.\n\n" + noticesLabel + "\n" +
		`[{"session_id":"s1","run_id":"r1","status":"failed","code":"model_error","message":"model invocation failed","after_message_id":"","incomplete_tool_batch":false}]`
	if got := wireUserContent(t, params, 2); got != want {
		t.Errorf("wire content = %q, want %q", got, want)
	}
}

func TestNoticesAnnotationMultiple(t *testing.T) {
	req := noticesRequest()
	req.FailureNotices = append(req.FailureNotices, domain.RunFailureNotice{
		Ref:            domain.RunRef{SessionID: "s1", RunID: "r0"},
		AfterMessageID: "",
		Status:         domain.RunStatusCancelled,
		Failure: &domain.RunError{
			Code:    domain.ErrorCancelled,
			Message: "run cancelled",
			Ref:     domain.RunRef{SessionID: "s1", RunID: "r0"},
		},
	})
	params, err := buildParams(req, false)
	if err != nil {
		t.Fatalf("buildParams() = %v, want nil", err)
	}
	content := wireUserContent(t, params, 2)
	lines := strings.Split(content, "\n")
	if len(lines) != 4 {
		t.Fatalf("wire content has %d lines, want 4 (utterance, blank, label, JSON)", len(lines))
	}
	var records []failureNoticeRecord
	if err := json.Unmarshal([]byte(lines[3]), &records); err != nil {
		t.Fatalf("JSON line = %v, want a parseable array", err)
	}
	if len(records) != 2 {
		t.Fatalf("records = %d, want 2 in publication order", len(records))
	}
	if records[0].RunID != "r1" || records[1].RunID != "r0" {
		t.Errorf("record order = %q/%q, want r1/r0", records[0].RunID, records[1].RunID)
	}
	if records[1].Status != "cancelled" || records[1].Code != "cancelled" {
		t.Errorf("second record = %+v, want cancelled/cancelled", records[1])
	}
}

func TestNoticesAnnotationValidation(t *testing.T) {
	valid := func() model.Request { return noticesRequest() }
	cases := []struct {
		name   string
		mutate func(*model.Request)
	}{
		{
			name: "no target user message",
			mutate: func(req *model.Request) {
				req.Messages = req.Messages[:2]
			},
		},
		{
			name: "target has another RunID",
			mutate: func(req *model.Request) {
				req.Messages[2].RunID = "r9"
			},
		},
		{
			name: "empty request SessionID",
			mutate: func(req *model.Request) {
				req.Ref.SessionID = ""
			},
		},
		{
			name: "two empty SessionIDs do not pass by equality",
			mutate: func(req *model.Request) {
				req.Ref.SessionID = ""
				req.FailureNotices[0].Ref.SessionID = ""
			},
		},
		{
			name: "empty request RunID",
			mutate: func(req *model.Request) {
				req.Ref.RunID = ""
			},
		},
		{
			name: "empty notice SessionID",
			mutate: func(req *model.Request) {
				req.FailureNotices[0].Ref.SessionID = ""
			},
		},
		{
			name: "empty notice RunID",
			mutate: func(req *model.Request) {
				req.FailureNotices[0].Ref.RunID = ""
			},
		},
		{
			name: "cross-session notice",
			mutate: func(req *model.Request) {
				req.FailureNotices[0].Ref.SessionID = "s2"
				req.FailureNotices[0].Failure.Ref.SessionID = "s2"
			},
		},
		{
			name: "notice about the current Run",
			mutate: func(req *model.Request) {
				req.FailureNotices[0].Ref.RunID = "r2"
				req.FailureNotices[0].Failure.Ref.RunID = "r2"
			},
		},
		{
			name: "unknown status",
			mutate: func(req *model.Request) {
				req.FailureNotices[0].Status = domain.RunStatusCompleted
			},
		},
		{
			name: "nil failure",
			mutate: func(req *model.Request) {
				req.FailureNotices[0].Failure = nil
			},
		},
		{
			name: "unrecognized error code",
			mutate: func(req *model.Request) {
				req.FailureNotices[0].Failure.Code = "bogus_code"
			},
		},
		{
			name: "failure Ref mismatch",
			mutate: func(req *model.Request) {
				req.FailureNotices[0].Failure.Ref.RunID = "rX"
			},
		},
		{
			name: "anchor absent from history",
			mutate: func(req *model.Request) {
				req.FailureNotices[0].AfterMessageID = "mX"
			},
		},
		{
			name: "anchor with the wrong RunID",
			mutate: func(req *model.Request) {
				req.Messages[1].RunID = "r9"
			},
		},
		{
			name: "invalid UTF-8 in SessionID",
			mutate: func(req *model.Request) {
				// Keep both sides equal so the failure is the
				// UTF-8 check, not the same-session check.
				req.Ref.SessionID = "s\xff"
				req.FailureNotices[0].Ref.SessionID = "s\xff"
				req.FailureNotices[0].Failure.Ref.SessionID = "s\xff"
			},
		},
		{
			name: "invalid UTF-8 in message",
			mutate: func(req *model.Request) {
				req.FailureNotices[0].Failure.Message = "bad\xff"
			},
		},
		{
			name: "invalid UTF-8 in anchor",
			mutate: func(req *model.Request) {
				req.FailureNotices[0].AfterMessageID = "m\xff"
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := valid()
			tc.mutate(&req)
			if _, err := buildParams(req, false); !errors.Is(err, ErrFailureNotices) {
				t.Fatalf("buildParams() = %v, want %v", err, ErrFailureNotices)
			}
		})
	}
}

func TestNoticesAnnotationEscaping(t *testing.T) {
	// Hostile content in every variable string: newlines, the
	// label literal itself, quotes, backslashes, and control
	// characters. The anchor message carries the hostile ID so
	// anchor resolution still succeeds.
	hostileID := "s\n" + noticesLabel + "\nX"
	hostileRun := "r\"1\\"
	hostileMsg := "boom \"quoted\" \\ \n \x01  end"
	hostileAnchor := "m\n1"
	req := model.Request{
		Ref:      domain.RunRef{SessionID: hostileID, RunID: "r2"},
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{
			{ID: hostileAnchor, RunID: hostileRun, Role: domain.MessageRoleUser, Text: "Hi."},
			{ID: "m2", RunID: "r2", Role: domain.MessageRoleUser, Text: "Hi again."},
		},
		FailureNotices: []domain.RunFailureNotice{
			{
				Ref:            domain.RunRef{SessionID: hostileID, RunID: hostileRun},
				AfterMessageID: hostileAnchor,
				Status:         domain.RunStatusFailed,
				Failure: &domain.RunError{
					Code:    domain.ErrorModel,
					Message: hostileMsg,
					Ref:     domain.RunRef{SessionID: hostileID, RunID: hostileRun},
				},
			},
		},
	}
	annotation, _, err := noticesAnnotation(req)
	if err != nil {
		t.Fatalf("noticesAnnotation() = %v, want nil", err)
	}
	// The label appears on exactly one line: field content cannot
	// spoof a second label line, because newlines inside values
	// are JSON-escaped.
	lines := strings.Split(annotation, "\n")
	labelLines := 0
	var jsonLine string
	for _, line := range lines {
		if line == noticesLabel {
			labelLines++
		}
		if strings.HasPrefix(line, "[{") {
			jsonLine = line
		}
	}
	if labelLines != 1 {
		t.Fatalf("label lines = %d, want exactly 1", labelLines)
	}
	if jsonLine == "" {
		t.Fatalf("no JSON array line in %q", annotation)
	}
	var records []failureNoticeRecord
	if err := json.Unmarshal([]byte(jsonLine), &records); err != nil {
		t.Fatalf("JSON line = %v, want a parseable array", err)
	}
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	rec := records[0]
	if rec.SessionID != hostileID || rec.RunID != hostileRun || rec.Message != hostileMsg || rec.AfterMessageID != hostileAnchor {
		t.Errorf("record = %+v, want the hostile values round-tripped exactly", rec)
	}
}

func TestNoticesAnnotationSizeBoundary(t *testing.T) {
	// The empty-message annotation length is the fixed base: the
	// record grows 1:1 with plain ASCII message bytes, so a
	// message of cap-base bytes lands exactly on the cap.
	empty := noticesRequest()
	empty.FailureNotices[0].Failure.Message = ""
	base, _, err := noticesAnnotation(empty)
	if err != nil {
		t.Fatalf("noticesAnnotation() = %v, want nil", err)
	}
	if got := len(base); got >= maxNoticesAnnotationBytes {
		t.Fatalf("base annotation = %d bytes, want it under the cap", got)
	}
	exact := func(n int) model.Request {
		req := noticesRequest()
		req.FailureNotices[0].Failure.Message = strings.Repeat("a", n)
		return req
	}
	n := maxNoticesAnnotationBytes - len(base)
	annotation, _, err := noticesAnnotation(exact(n))
	if err != nil {
		t.Fatalf("noticesAnnotation(exact cap) = %v, want nil", err)
	}
	if got := len(annotation); got != maxNoticesAnnotationBytes {
		t.Fatalf("annotation = %d bytes, want exactly the %d cap", got, maxNoticesAnnotationBytes)
	}
	// One byte over the cap is rejected.
	if _, _, err := noticesAnnotation(exact(n + 1)); !errors.Is(err, ErrFailureNotices) {
		t.Fatalf("noticesAnnotation(cap+1) = %v, want %v", err, ErrFailureNotices)
	}
	// Escape expansion alone pushes the total over the cap while
	// the raw input still fits: newlines encode as two bytes each.
	// x newlines fit raw (base+x <= cap) but encode past it.
	x := (maxNoticesAnnotationBytes-len(base))/2 + 1
	req := noticesRequest()
	req.FailureNotices[0].Failure.Message = strings.Repeat("\n", x)
	if got := len(base) + x; got > maxNoticesAnnotationBytes {
		t.Fatalf("test setup: raw total %d exceeds the cap", got)
	}
	if _, _, err := noticesAnnotation(req); !errors.Is(err, ErrFailureNotices) {
		t.Fatalf("noticesAnnotation(escape expansion) = %v, want %v", err, ErrFailureNotices)
	}
	// A single oversized field is rejected by preflight, without
	// building an unbounded intermediate.
	req.FailureNotices[0].Failure.Message = strings.Repeat("a", 1<<20)
	if _, _, err := noticesAnnotation(req); !errors.Is(err, ErrFailureNotices) {
		t.Fatalf("noticesAnnotation(1 MiB field) = %v, want %v", err, ErrFailureNotices)
	}
	// The same boundary with an incomplete batch: the record
	// carries true (one byte shorter than false) and the warning
	// line is present. The exact cap must still be accepted, and
	// cap+1 rejected; using the false skeleton as the overhead
	// for a true record would reject the exact cap.
	trueReq := func(n int) model.Request {
		req := noticesRequest()
		req.FailureNotices[0].IncompleteToolBatch = true
		req.FailureNotices[0].Failure.Message = strings.Repeat("a", n)
		return req
	}
	trueBaseReq := noticesRequest()
	trueBaseReq.FailureNotices[0].IncompleteToolBatch = true
	trueBaseReq.FailureNotices[0].Failure.Message = ""
	trueBase, _, err := noticesAnnotation(trueBaseReq)
	if err != nil {
		t.Fatalf("noticesAnnotation(true base) = %v, want nil", err)
	}
	if got := len(trueBase); got >= maxNoticesAnnotationBytes {
		t.Fatalf("true base annotation = %d bytes, want it under the cap", got)
	}
	m := maxNoticesAnnotationBytes - len(trueBase)
	annotation, _, err = noticesAnnotation(trueReq(m))
	if err != nil {
		t.Fatalf("noticesAnnotation(true exact cap) = %v, want nil", err)
	}
	if got := len(annotation); got != maxNoticesAnnotationBytes {
		t.Fatalf("true annotation = %d bytes, want exactly the %d cap", got, maxNoticesAnnotationBytes)
	}
	if _, _, err := noticesAnnotation(trueReq(m + 1)); !errors.Is(err, ErrFailureNotices) {
		t.Fatalf("noticesAnnotation(true cap+1) = %v, want %v", err, ErrFailureNotices)
	}
	// Multiple records, mixed true and false: the exact cap must
	// be accepted and cap+1 rejected. The second notice has an
	// empty anchor and a distinct prior RunID.
	multi := noticesRequest()
	multi.FailureNotices[0].IncompleteToolBatch = true
	multi.FailureNotices[0].Failure.Message = ""
	multi.FailureNotices = append(multi.FailureNotices, domain.RunFailureNotice{
		Ref:            domain.RunRef{SessionID: "s1", RunID: "r1b"},
		AfterMessageID: "",
		Status:         domain.RunStatusCancelled,
		Failure: &domain.RunError{
			Code:    domain.ErrorModel,
			Message: "",
			Ref:     domain.RunRef{SessionID: "s1", RunID: "r1b"},
		},
	})
	multiBase, _, err := noticesAnnotation(multi)
	if err != nil {
		t.Fatalf("noticesAnnotation(multi base) = %v, want nil", err)
	}
	if got := len(multiBase); got >= maxNoticesAnnotationBytes {
		t.Fatalf("multi base annotation = %d bytes, want it under the cap", got)
	}
	k := maxNoticesAnnotationBytes - len(multiBase)
	multi.FailureNotices[0].Failure.Message = strings.Repeat("a", k)
	annotation, _, err = noticesAnnotation(multi)
	if err != nil {
		t.Fatalf("noticesAnnotation(multi exact cap) = %v, want nil", err)
	}
	if got := len(annotation); got != maxNoticesAnnotationBytes {
		t.Fatalf("multi annotation = %d bytes, want exactly the %d cap", got, maxNoticesAnnotationBytes)
	}
	multi.FailureNotices[0].Failure.Message = strings.Repeat("a", k+1)
	if _, _, err := noticesAnnotation(multi); !errors.Is(err, ErrFailureNotices) {
		t.Fatalf("noticesAnnotation(multi cap+1) = %v, want %v", err, ErrFailureNotices)
	}
}

func TestModelRendersFailureNotices(t *testing.T) {
	recorder := &requestRecorder{}
	server := httptest.NewServer(recorder.serve(200, chunkNoUsage("chatcmpl-1", `{"content":"Hello there."}`, `"stop"`)+doneFrame))
	defer server.Close()
	m := newTestModel(t, server.URL)
	req := noticesRequest()
	s, err := m.Stream(context.Background(), req)
	if err != nil {
		t.Fatalf("Stream() = %v, want nil", err)
	}
	defer func() { _ = s.Close() }()
	// Drain to the completed event: the invocation works end to
	// end with the annotation in place.
	completed := false
	for {
		ev, err := s.Next(context.Background())
		if err != nil {
			break
		}
		if ev.Kind == model.ModelEventCompleted {
			completed = true
		}
	}
	if !completed {
		t.Fatal("no completed event, want one")
	}
	if got := recorder.count(); got != 1 {
		t.Fatalf("provider requests = %d, want 1", got)
	}
	last, ok := recorder.last()
	if !ok {
		t.Fatal("no provider request recorded")
	}
	var body map[string]any
	if err := json.Unmarshal(last.body, &body); err != nil {
		t.Fatalf("request body = %v, want JSON", err)
	}
	messages, ok := body["messages"].([]any)
	if !ok || len(messages) != 3 {
		t.Fatalf("messages = %v, want 3", body["messages"])
	}
	content, _ := messages[2].(map[string]any)["content"].(string)
	if !strings.HasPrefix(content, "Hi again.\n\n"+noticesLabel+"\n") {
		t.Fatalf("wire content = %q, want the utterance verbatim plus the annotation", content)
	}
	jsonLine := strings.Split(content, "\n")[3]
	var records []failureNoticeRecord
	if err := json.Unmarshal([]byte(jsonLine), &records); err != nil {
		t.Fatalf("JSON line = %v, want a parseable array", err)
	}
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	rec := records[0]
	if rec.SessionID != "s1" || rec.RunID != "r1" || rec.Status != "failed" ||
		rec.Code != "model_error" || rec.Message != "model invocation failed" ||
		rec.AfterMessageID != "m1" || rec.IncompleteToolBatch {
		t.Errorf("record = %+v, want the s1/r1 failed notice", rec)
	}
	// The history message travels unchanged.
	history, _ := messages[1].(map[string]any)["content"].(string)
	if history != "Hi." {
		t.Errorf("history content = %q, want it unchanged", history)
	}
}

func TestModelRejectsUnrepresentableNotices(t *testing.T) {
	cases := []struct {
		name string
		req  model.Request
	}{
		{
			name: "malformed notice",
			req: model.Request{
				ModelRef: "gpt-4o-mini",
				Messages: []domain.Message{{ID: "m1", RunID: "r2", Role: domain.MessageRoleUser, Text: "Hi."}},
				Ref:      domain.RunRef{SessionID: "s", RunID: "r2"},
				FailureNotices: []domain.RunFailureNotice{
					{Ref: domain.RunRef{SessionID: "s", RunID: "r"}},
				},
			},
		},
		{
			name: "no target user message",
			req: model.Request{
				ModelRef: "gpt-4o-mini",
				Messages: []domain.Message{{ID: "m1", RunID: "r2", Role: domain.MessageRoleSystem, Text: "Hi."}},
				Ref:      domain.RunRef{SessionID: "s", RunID: "r2"},
				FailureNotices: []domain.RunFailureNotice{
					{
						Ref:    domain.RunRef{SessionID: "s", RunID: "r1"},
						Status: domain.RunStatusFailed,
						Failure: &domain.RunError{
							Code: domain.ErrorModel, Message: "boom",
							Ref: domain.RunRef{SessionID: "s", RunID: "r1"},
						},
					},
				},
			},
		},
		{
			name: "oversized annotation",
			req: func() model.Request {
				req := noticesRequest()
				req.FailureNotices[0].Failure.Message = strings.Repeat("a", 1<<20)
				return req
			}(),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := &requestRecorder{}
			server := httptest.NewServer(recorder.serve(200, "data: [DONE]\n\n"))
			defer server.Close()
			m := newTestModel(t, server.URL)
			if _, err := m.Stream(context.Background(), tc.req); !errors.Is(err, ErrFailureNotices) {
				t.Fatalf("Stream() = %v, want %v", err, ErrFailureNotices)
			}
			if got := recorder.count(); got != 0 {
				t.Fatalf("provider requests = %d, want 0 (rejection before any I/O)", got)
			}
		})
	}
}

func TestBuildParamsWithoutNoticesUnchanged(t *testing.T) {
	params, err := buildParams(baseRequest(), false)
	if err != nil {
		t.Fatalf("buildParams() = %v, want nil", err)
	}
	if got := wireUserContent(t, params, 1); got != "Hello." {
		t.Errorf("wire content = %q, want it unchanged without notices", got)
	}
}
