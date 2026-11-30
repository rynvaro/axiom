package axiom_test

import (
	"context"
	"testing"

	"github.com/rynvaro/axiom"
)

// Minimal test doubles that exist only to prove the public port interfaces
// are implementable and callable as documented. They carry no behavior;
// the deterministic fake model, store, and registry implementations
// belong to issues #5-#8.
type fakeModel struct{}

func (fakeModel) Stream(ctx context.Context, req axiom.ModelRequest) (axiom.ModelStream, error) {
	return fakeModelStream{}, nil
}

type fakeModelStream struct{}

func (fakeModelStream) Next(ctx context.Context) (axiom.ModelEvent, error) {
	return axiom.ModelEvent{Kind: axiom.ModelEventCompleted, FinishReason: axiom.FinishReasonStop}, nil
}

func (fakeModelStream) Close() error { return nil }

type fakeRegistry struct{}

func (fakeRegistry) Resolve(name string) (axiom.ToolDefinition, axiom.ToolExecutor, bool) {
	return axiom.ToolDefinition{}, nil, false
}

type fakeExecutor struct{}

func (fakeExecutor) Execute(ctx context.Context, call axiom.ToolCall) (string, error) {
	return "", nil
}

type fakeStore struct{}

func (fakeStore) BeginRun(ctx context.Context, initial axiom.RunSnapshot) (axiom.SessionSnapshot, axiom.RunSnapshot, error) {
	return axiom.SessionSnapshot{}, axiom.RunSnapshot{}, nil
}

func (fakeStore) CommitRun(ctx context.Context, change axiom.RunCommit) (axiom.RunSnapshot, error) {
	return axiom.RunSnapshot{}, nil
}

func (fakeStore) LoadRun(ctx context.Context, runID string) (axiom.RunSnapshot, error) {
	return axiom.RunSnapshot{}, nil
}

func (fakeStore) LoadSession(ctx context.Context, sessionID string) (axiom.SessionSnapshot, error) {
	return axiom.SessionSnapshot{}, nil
}

func (fakeStore) AbortRun(ctx context.Context, sessionID, runID string) error { return nil }

type fakeHandle struct{}

func (fakeHandle) ID() string { return "run-1" }

func (fakeHandle) Events() axiom.EventStream { return fakeEventStream{} }

func (fakeHandle) Wait(ctx context.Context) (axiom.RunResult, error) {
	return axiom.RunResult{RunID: "run-1", Status: axiom.RunStatusCompleted}, nil
}

func (fakeHandle) Cancel() bool { return false }

type fakeEventStream struct{}

func (fakeEventStream) Next(ctx context.Context) (axiom.Event, error) {
	return axiom.Event{}, nil
}

func (fakeEventStream) Close() error { return nil }

// Compile-time assertions that the doubles satisfy the port interfaces.
var (
	_ axiom.Model        = fakeModel{}
	_ axiom.ModelStream  = fakeModelStream{}
	_ axiom.ToolRegistry = fakeRegistry{}
	_ axiom.ToolExecutor = fakeExecutor{}
	_ axiom.Store        = fakeStore{}
	_ axiom.RunHandle    = fakeHandle{}
	_ axiom.EventStream  = fakeEventStream{}
)

func TestPortInterfacesAreCallable(t *testing.T) {
	ctx := context.Background()
	var model axiom.Model = fakeModel{}
	stream, err := model.Stream(ctx, axiom.ModelRequest{ModelRef: "fake-model"})
	if err != nil {
		t.Fatalf("fake Model.Stream should not fail: %v", err)
	}
	event, err := stream.Next(ctx)
	if err != nil {
		t.Fatalf("fake ModelStream.Next should not fail: %v", err)
	}
	if event.Kind != axiom.ModelEventCompleted || event.FinishReason != axiom.FinishReasonStop {
		t.Errorf("fake model event = %+v, want completed/stop", event)
	}
	if err := stream.Close(); err != nil {
		t.Errorf("fake ModelStream.Close should not fail: %v", err)
	}

	var registry axiom.ToolRegistry = fakeRegistry{}
	if _, _, ok := registry.Resolve("unknown"); ok {
		t.Error("fake registry should not resolve an unknown tool")
	}
	var executor axiom.ToolExecutor = fakeExecutor{}
	if _, err := executor.Execute(ctx, axiom.ToolCall{ID: "c", Name: "t"}); err != nil {
		t.Errorf("fake executor should not fail: %v", err)
	}

	var store axiom.Store = fakeStore{}
	if _, _, err := store.BeginRun(ctx, axiom.RunSnapshot{}); err != nil {
		t.Errorf("fake Store.BeginRun should not fail: %v", err)
	}
	if err := store.AbortRun(ctx, "sess-1", "run-1"); err != nil {
		t.Errorf("fake Store.AbortRun should not fail: %v", err)
	}

	var handle axiom.RunHandle = fakeHandle{}
	if handle.ID() != "run-1" {
		t.Errorf("fake handle ID = %q, want run-1", handle.ID())
	}
	result, err := handle.Wait(ctx)
	if err != nil || result.Status != axiom.RunStatusCompleted {
		t.Errorf("fake handle Wait = %+v, %v; want completed result", result, err)
	}
	if handle.Cancel() {
		t.Error("fake handle Cancel should report not accepted")
	}
	if _, err := handle.Events().Next(ctx); err != nil {
		t.Errorf("fake EventStream.Next should not fail: %v", err)
	}
}
