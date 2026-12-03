// External-consumer compile test for the public API. This file lives in
// package axiom_test, outside every library package, and proves that an
// external host can import the contracts and implement the ports
// (model.Model, tool.Registry/Executor, store.Store, event.Stream,
// axiom.RunHandle) using only the public API. The adapters here are
// minimal fakes; the real adapters arrive with issues #5-#9.
package kernel_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"

	"github.com/rynvaro/axiom"
	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/model"
	"github.com/rynvaro/axiom/store"
	"github.com/rynvaro/axiom/tool"
)

// The ports are implementable from an external package.
var (
	_ model.Model     = (*fakeConsumerModel)(nil)
	_ model.Stream    = (*fakeConsumerModelStream)(nil)
	_ tool.Registry   = (*fakeConsumerRegistry)(nil)
	_ tool.Executor   = (*fakeConsumerExecutor)(nil)
	_ store.Store     = (*fakeConsumerStore)(nil)
	_ event.Stream    = (*fakeConsumerEventStream)(nil)
	_ axiom.RunHandle = (*fakeConsumerRunHandle)(nil)
)

// fakeConsumerModel streams one text delta and a completed event.
type fakeConsumerModel struct{}

func (fakeConsumerModel) Stream(ctx context.Context, req model.Request) (model.Stream, error) {
	if req.Ref.SessionID == "" || req.Ref.RunID == "" {
		return nil, errors.New("request Ref must identify the Run")
	}
	return &fakeConsumerModelStream{events: []model.Event{
		{Kind: model.ModelEventTextDelta, TextDelta: "hello"},
		{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop},
	}}, nil
}

type fakeConsumerModelStream struct {
	events []model.Event
}

func (s *fakeConsumerModelStream) Next(ctx context.Context) (model.Event, error) {
	if len(s.events) == 0 {
		return model.Event{}, io.EOF
	}
	ev := s.events[0]
	s.events = s.events[1:]
	return ev, nil
}

func (s *fakeConsumerModelStream) Close() error { return nil }

// fakeConsumerRegistry resolves a single echo tool.
type fakeConsumerRegistry struct{}

func (fakeConsumerRegistry) Resolve(name string) (domain.ToolDefinition, tool.Executor, bool) {
	if name != "echo" {
		return domain.ToolDefinition{}, nil, false
	}
	return domain.ToolDefinition{
		Name:        "echo",
		Description: "Echoes its arguments.",
		InputSchema: json.RawMessage(`{"type":"object"}`),
	}, fakeConsumerExecutor{}, true
}

type fakeConsumerExecutor struct{}

func (fakeConsumerExecutor) Execute(ctx context.Context, call domain.ToolCall) (string, error) {
	return "echo: " + call.Arguments, nil
}

// fakeConsumerStore is a stub: the real in-memory Store arrives with
// issue #5. It proves the Store port is implementable from outside.
type fakeConsumerStore struct{}

var errConsumerStoreUnimplemented = errors.New("fakeConsumerStore: not implemented")

func (fakeConsumerStore) BeginRun(ctx context.Context, initial domain.RunSnapshot) (domain.SessionSnapshot, domain.RunSnapshot, error) {
	return domain.SessionSnapshot{}, domain.RunSnapshot{}, errConsumerStoreUnimplemented
}

func (fakeConsumerStore) CommitRun(ctx context.Context, change store.Commit) (domain.RunSnapshot, error) {
	return domain.RunSnapshot{}, errConsumerStoreUnimplemented
}

func (fakeConsumerStore) LoadRun(ctx context.Context, ref domain.RunRef) (domain.RunSnapshot, error) {
	return domain.RunSnapshot{}, errConsumerStoreUnimplemented
}

func (fakeConsumerStore) LoadSession(ctx context.Context, sessionID string) (domain.SessionSnapshot, error) {
	return domain.SessionSnapshot{}, errConsumerStoreUnimplemented
}

func (fakeConsumerStore) AbortRun(ctx context.Context, ref domain.RunRef) error {
	return errConsumerStoreUnimplemented
}

// fakeConsumerEventStream yields one run.started event, then EOF.
type fakeConsumerEventStream struct {
	done bool
}

func (s *fakeConsumerEventStream) Next(ctx context.Context) (event.Event, error) {
	if s.done {
		return event.Event{}, io.EOF
	}
	s.done = true
	return event.Event{
		Version: 1, Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-1"},
		Sequence: 1, Type: event.EventRunStarted,
	}, nil
}

func (s *fakeConsumerEventStream) Close() error { return nil }

// fakeConsumerRunHandle returns canned values for one Run.
type fakeConsumerRunHandle struct {
	ref domain.RunRef
}

func (h fakeConsumerRunHandle) Ref() domain.RunRef { return h.ref }

func (h fakeConsumerRunHandle) Events() event.Stream {
	return &fakeConsumerEventStream{}
}

func (h fakeConsumerRunHandle) Wait(ctx context.Context) (domain.RunResult, error) {
	return domain.RunResult{Ref: h.ref, Status: domain.RunStatusCompleted}, nil
}

func (h fakeConsumerRunHandle) Cancel() bool { return true }

func TestExternalConsumerCanUsePublicAPI(t *testing.T) {
	ctx := context.Background()
	ref := domain.RunRef{SessionID: "sess-1", RunID: "run-1"}

	// A model request carries the complete Run Ref and failure notices
	// whose anchor belongs to the same Run the notice identifies.
	req := model.Request{
		Ref:      ref,
		ModelRef: "fake",
		Messages: []domain.Message{
			{ID: "msg-sys", RunID: ref.RunID, Role: domain.MessageRoleSystem, Text: "system"},
			{ID: "msg-0", RunID: "run-0", Role: domain.MessageRoleUser, Text: "hi"},
		},
		Tools: []domain.ToolDefinition{
			{Name: "echo", InputSchema: json.RawMessage(`{"type":"object"}`)},
		},
		FailureNotices: []domain.RunFailureNotice{
			{
				Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-0"}, AfterMessageID: "msg-0",
				Status:  domain.RunStatusFailed,
				Failure: &domain.RunError{Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-0"}, Code: domain.ErrorInternal, Message: "boom"},
			},
		},
	}
	stream, err := fakeConsumerModel{}.Stream(ctx, req)
	if err != nil {
		t.Fatalf("Model.Stream should succeed: %v", err)
	}
	defer stream.Close()
	var last model.Event
	for {
		ev, err := stream.Next(ctx)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("Model stream Next should not fail: %v", err)
		}
		last = ev
	}
	if last.Kind != model.ModelEventCompleted || last.FinishReason != model.FinishReasonStop {
		t.Errorf("last model event = %+v, want completed/stop", last)
	}

	// A tool resolved through the registry executes a validated call.
	def, exec, ok := fakeConsumerRegistry{}.Resolve("echo")
	if !ok || def.Name != "echo" {
		t.Fatalf("Registry.Resolve(echo) should succeed")
	}
	out, err := exec.Execute(ctx, domain.ToolCall{ID: "call-1", Name: "echo", Arguments: `{"x":1}`})
	if err != nil || out != `echo: {"x":1}` {
		t.Errorf("Executor.Execute = %q, %v; want echo output, nil", out, err)
	}
	registry := fakeConsumerRegistry{}
	if _, _, ok := registry.Resolve("missing"); ok {
		t.Errorf("Registry.Resolve(missing) should report not registered")
	}

	// The Store port accepts the Commit envelope from outside.
	_, err = fakeConsumerStore{}.CommitRun(ctx, store.Commit{
		ExpectedRunRevision: 0,
		Next:                domain.RunSnapshot{Ref: ref},
	})
	if !errors.Is(err, errConsumerStoreUnimplemented) {
		t.Errorf("stub CommitRun error = %v, want the stub sentinel", err)
	}

	// The exported snapshot Clone methods copy nested state.
	run := domain.RunSnapshot{Ref: ref, Transcript: []domain.Message{
		{ID: "msg-0", RunID: "run-1", Role: domain.MessageRoleUser, Text: "hi"},
	}}
	clonedRun := run.Clone()
	clonedRun.Transcript[0].Text = "changed"
	if run.Transcript[0].Text != "hi" {
		t.Errorf("RunSnapshot.Clone shared transcript with the original")
	}
	session := domain.SessionSnapshot{ID: "sess-1", History: []domain.Message{
		{ID: "msg-0", RunID: "run-1", Role: domain.MessageRoleUser, Text: "hi"},
	}}
	clonedSession := session.Clone()
	clonedSession.History[0].Text = "changed"
	if session.History[0].Text != "hi" {
		t.Errorf("SessionSnapshot.Clone shared history with the original")
	}

	// A RunHandle is usable from outside: identity, events, result.
	h := fakeConsumerRunHandle{ref: ref}
	if h.Ref() != ref {
		t.Errorf("RunHandle.Ref = %+v, want %+v", h.Ref(), ref)
	}
	ev, err := h.Events().Next(ctx)
	if err != nil || ev.Type != event.EventRunStarted || ev.Ref != ref {
		t.Errorf("RunHandle.Events first event = %+v, %v; want run.started for the Run", ev, err)
	}
	result, err := h.Wait(ctx)
	if err != nil || result.Ref != ref || result.Status != domain.RunStatusCompleted {
		t.Errorf("RunHandle.Wait = %+v, %v; want completed result for the Run", result, err)
	}
	if !h.Cancel() {
		t.Errorf("RunHandle.Cancel should report acceptance")
	}
}
