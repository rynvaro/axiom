package kernel_test

import (
	"context"
	"testing"

	"github.com/rynvaro/axiom"
	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/event"
	"github.com/rynvaro/axiom/model"
	"github.com/rynvaro/axiom/store"
	"github.com/rynvaro/axiom/tool"
)

// Minimal test doubles that exist only to prove the public port interfaces
// are implementable and callable as documented. They carry no behavior;
// the deterministic fake model, store, and registry implementations
// belong to issues #5-#8.
type fakeModel struct{}

func (fakeModel) Stream(ctx context.Context, req model.Request) (model.Stream, error) {
	return fakeModelStream{}, nil
}

type fakeModelStream struct{}

func (fakeModelStream) Next(ctx context.Context) (model.Event, error) {
	return model.Event{Kind: model.ModelEventCompleted, FinishReason: model.FinishReasonStop}, nil
}

func (fakeModelStream) Close() error { return nil }

type fakeRegistry struct{}

func (fakeRegistry) Resolve(name string) (domain.ToolDefinition, tool.Executor, bool) {
	return domain.ToolDefinition{}, nil, false
}

type fakeExecutor struct{}

func (fakeExecutor) Execute(ctx context.Context, call domain.ToolCall) (string, error) {
	return "", nil
}

type fakeStore struct{}

func (fakeStore) BeginRun(ctx context.Context, initial domain.RunSnapshot) (domain.SessionSnapshot, domain.RunSnapshot, error) {
	return domain.SessionSnapshot{}, domain.RunSnapshot{}, nil
}

func (fakeStore) CommitRun(ctx context.Context, change store.Commit) (domain.RunSnapshot, error) {
	return domain.RunSnapshot{}, nil
}

func (fakeStore) LoadRun(ctx context.Context, ref domain.RunRef) (domain.RunSnapshot, error) {
	return domain.RunSnapshot{}, nil
}

func (fakeStore) LoadSession(ctx context.Context, sessionID string) (domain.SessionSnapshot, error) {
	return domain.SessionSnapshot{}, nil
}

func (fakeStore) AbortRun(ctx context.Context, ref domain.RunRef) error { return nil }

type fakeHandle struct{}

func (fakeHandle) Ref() domain.RunRef {
	return domain.RunRef{SessionID: "sess-1", RunID: "run-1"}
}

func (fakeHandle) Events() event.Stream { return fakeEventStream{} }

func (fakeHandle) Wait(ctx context.Context) (domain.RunResult, error) {
	return domain.RunResult{Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-1"}, Status: domain.RunStatusCompleted}, nil
}

func (fakeHandle) Cancel() bool { return false }

type fakeEventStream struct{}

func (fakeEventStream) Next(ctx context.Context) (event.Event, error) {
	return event.Event{}, nil
}

func (fakeEventStream) Close() error { return nil }

// Compile-time assertions that the doubles satisfy the port interfaces.
var (
	_ model.Model     = fakeModel{}
	_ model.Stream    = fakeModelStream{}
	_ tool.Registry   = fakeRegistry{}
	_ tool.Executor   = fakeExecutor{}
	_ store.Store     = fakeStore{}
	_ axiom.RunHandle = fakeHandle{}
	_ event.Stream    = fakeEventStream{}
)

func TestPortInterfacesAreCallable(t *testing.T) {
	ctx := context.Background()
	var modelPort model.Model = fakeModel{}
	stream, err := modelPort.Stream(ctx, model.Request{Ref: domain.RunRef{SessionID: "sess-1", RunID: "run-1"}, ModelRef: "fake-model"})
	if err != nil {
		t.Fatalf("fake Model.Stream should not fail: %v", err)
	}
	ev, err := stream.Next(ctx)
	if err != nil {
		t.Fatalf("fake ModelStream.Next should not fail: %v", err)
	}
	if ev.Kind != model.ModelEventCompleted || ev.FinishReason != model.FinishReasonStop {
		t.Errorf("fake model event = %+v, want completed/stop", ev)
	}
	if err := stream.Close(); err != nil {
		t.Errorf("fake ModelStream.Close should not fail: %v", err)
	}

	var registry tool.Registry = fakeRegistry{}
	if _, _, ok := registry.Resolve("unknown"); ok {
		t.Error("fake registry should not resolve an unknown tool")
	}
	var executor tool.Executor = fakeExecutor{}
	if _, err := executor.Execute(ctx, domain.ToolCall{ID: "c", Name: "t"}); err != nil {
		t.Errorf("fake executor should not fail: %v", err)
	}

	var storePort store.Store = fakeStore{}
	if _, _, err := storePort.BeginRun(ctx, domain.RunSnapshot{}); err != nil {
		t.Errorf("fake Store.BeginRun should not fail: %v", err)
	}
	if err := storePort.AbortRun(ctx, domain.RunRef{SessionID: "sess-1", RunID: "run-1"}); err != nil {
		t.Errorf("fake Store.AbortRun should not fail: %v", err)
	}

	var handle axiom.RunHandle = fakeHandle{}
	if handle.Ref().RunID != "run-1" {
		t.Errorf("fake handle Ref = %+v, want run-1", handle.Ref())
	}
	result, err := handle.Wait(ctx)
	if err != nil || result.Status != domain.RunStatusCompleted {
		t.Errorf("fake handle Wait = %+v, %v; want completed result", result, err)
	}
	if handle.Cancel() {
		t.Error("fake handle Cancel should report not accepted")
	}
	if _, err := handle.Events().Next(ctx); err != nil {
		t.Errorf("fake EventStream.Next should not fail: %v", err)
	}
}
