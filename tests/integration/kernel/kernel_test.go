package kernel_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rynvaro/axiom"
	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/model"
	"github.com/rynvaro/axiom/store"
	"github.com/rynvaro/axiom/store/memory"
	"github.com/rynvaro/axiom/tool"
)

func TestNewKernelRejectsNilDependencies(t *testing.T) {
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), newScriptedExecutor(nil))
	fake := newScriptedModel(scriptStopResponse("done", nil))
	mem := memory.New()

	if _, err := axiom.NewKernel(nil, registry, mem); err == nil {
		t.Error("NewKernel with a nil Model should fail")
	}
	if _, err := axiom.NewKernel(fake, nil, mem); err == nil {
		t.Error("NewKernel with a nil Registry should fail")
	}
	if _, err := axiom.NewKernel(fake, registry, nil); err == nil {
		t.Error("NewKernel with a nil Store should fail")
	}
	// Typed-nil dependencies are rejected too: a nil pointer stored
	// in an interface would fail only at the first call, after a
	// Run was admitted.
	var nilModel *scriptedModel
	if _, err := axiom.NewKernel(nilModel, registry, mem); err == nil {
		t.Error("NewKernel with a typed-nil Model should fail")
	}
	var nilRegistry *scriptedRegistry
	if _, err := axiom.NewKernel(fake, nilRegistry, mem); err == nil {
		t.Error("NewKernel with a typed-nil Registry should fail")
	}
	var nilStore *failingStore
	if _, err := axiom.NewKernel(fake, registry, nilStore); err == nil {
		t.Error("NewKernel with a typed-nil Store should fail")
	}
}

func TestStartRejectsInvalidRequest(t *testing.T) {
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), memory.New())

	cases := map[string]domain.RunRequest{
		"empty session":   {SessionID: "", Agent: testAgent()},
		"empty agent ID":  {SessionID: "s1", Agent: domain.AgentDefinition{ID: ""}},
		"zero MaxSteps":   {SessionID: "s1", Agent: testAgent(), Limits: &domain.RunLimits{MaxSteps: 0, Timeout: time.Second}},
		"zero Timeout":    {SessionID: "s1", Agent: testAgent(), Limits: &domain.RunLimits{MaxSteps: 1, Timeout: 0}},
		"unknown policy":  {SessionID: "s1", Agent: testAgent(), FailureHistoryPolicy: func() *domain.FailureHistoryPolicy { p := domain.FailureHistoryPolicy(99); return &p }()},
		"empty tool name": {SessionID: "s1", Agent: testAgent(""), Input: "hi"},
	}
	for name, req := range cases {
		if _, err := kernel.Start(context.Background(), req); err == nil {
			t.Errorf("Start(%s) should fail", name)
			continue
		} else {
			var runErr *domain.RunError
			if !errors.As(err, &runErr) || runErr.Code != domain.ErrorInvalidInput {
				t.Errorf("Start(%s) = %v, want invalid_input", name, err)
			}
		}
		// No reservation is leaked: the Session must not exist.
		if _, err := kernel.GetRun(context.Background(), domain.RunRef{SessionID: req.SessionID, RunID: "none"}); err == nil {
			t.Errorf("Start(%s): GetRun for an unknown Run should fail", name)
		}
	}
}

func TestStartRejectsUnregisteredAllowedTool(t *testing.T) {
	mem := memory.New()
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), mem)

	_, err := kernel.Start(context.Background(), testRequest(testAgent("calculator"), "hi"))
	var runErr *domain.RunError
	if !errors.As(err, &runErr) || runErr.Code != domain.ErrorInvalidInput {
		t.Fatalf("Start with an unregistered allowed tool = %v, want invalid_input", err)
	}
	if _, err := mem.LoadSession(context.Background(), "s1"); !errors.As(err, &runErr) || runErr.Code != domain.ErrorNotFound {
		t.Errorf("LoadSession after a rejected Start = %v, want not_found (no reservation)", err)
	}
}

func TestStartRejectsInvalidAllowedDefinition(t *testing.T) {
	// A definition outside the Draft 2020-12 subset fails Prepare
	// at admission, before any Session is reserved.
	registry := newScriptedRegistry()
	registry.add("bad", domain.ToolDefinition{
		Name:        "bad",
		InputSchema: []byte(`{"type":"object","$ref":"https://example.invalid/schema"}`),
	}, newScriptedExecutor(nil))
	mem := memory.New()
	kernel := mustKernel(t, newScriptedModel(scriptStopResponse("done", nil)), registry, mem)

	_, err := kernel.Start(context.Background(), testRequest(testAgent("bad"), "hi"))
	var runErr *domain.RunError
	if !errors.As(err, &runErr) || runErr.Code != domain.ErrorInvalidInput {
		t.Fatalf("Start with an invalid allowed definition = %v, want invalid_input", err)
	}
	if _, err := mem.LoadSession(context.Background(), "s1"); !errors.As(err, &runErr) || runErr.Code != domain.ErrorNotFound {
		t.Errorf("LoadSession after a rejected Start = %v, want not_found (no reservation)", err)
	}
}

func TestStartRejectsNilExecutor(t *testing.T) {
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), nil)
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		registry, memory.New())

	_, err := kernel.Start(context.Background(), testRequest(testAgent("calculator"), "hi"))
	var runErr *domain.RunError
	if !errors.As(err, &runErr) || runErr.Code != domain.ErrorInvalidInput {
		t.Fatalf("Start with a nil executor = %v, want invalid_input", err)
	}
}

func TestStartRejectsTypedNilExecutor(t *testing.T) {
	registry := newScriptedRegistry()
	var nilExecutor *scriptedExecutor
	registry.add("calculator", calculatorDef(), nilExecutor)
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		registry, memory.New())

	_, err := kernel.Start(context.Background(), testRequest(testAgent("calculator"), "hi"))
	var runErr *domain.RunError
	if !errors.As(err, &runErr) || runErr.Code != domain.ErrorInvalidInput {
		t.Fatalf("Start with a typed-nil executor = %v, want invalid_input", err)
	}
}

func TestStartRejectsMismatchedDefinitionName(t *testing.T) {
	// A custom Registry that resolves "calculator" to a definition
	// named "other" violates the binding invariant and is rejected
	// before BeginRun.
	registry := newScriptedRegistry()
	registry.add("calculator", toolDef("other"), newScriptedExecutor(nil))
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		registry, memory.New())

	_, err := kernel.Start(context.Background(), testRequest(testAgent("calculator"), "hi"))
	var runErr *domain.RunError
	if !errors.As(err, &runErr) || runErr.Code != domain.ErrorInvalidInput {
		t.Fatalf("Start with a mismatched definition name = %v, want invalid_input", err)
	}
}

func TestStartRejectsDuplicateAllowedTools(t *testing.T) {
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), memory.New())

	_, err := kernel.Start(context.Background(), testRequest(testAgent("calculator", "calculator"), "hi"))
	var runErr *domain.RunError
	if !errors.As(err, &runErr) || runErr.Code != domain.ErrorInvalidInput {
		t.Fatalf("Start with duplicate allowed tools = %v, want invalid_input", err)
	}
}

func TestStartRejectsCompetingStart(t *testing.T) {
	mem := memory.New()
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), newScriptedExecutor(nil))
	gate := newScriptGate()
	fake := newScriptedModel(
		[]scriptStep{scriptGateStep(gate), scriptTextDelta("done"), scriptCompleted(model.FinishReasonStop, nil)},
		scriptStopResponse("again", nil),
	)
	kernel := mustKernel(t, fake, registry, mem)

	first := mustStart(t, kernel, testRequest(testAgent("calculator"), "first"))
	// The first Run is parked at the gate, so its Session is
	// reserved; a competing Start is rejected with session_busy.
	select {
	case <-gate.Entered():
	case <-time.After(testTimeout):
		t.Fatal("first Run did not reach the model gate")
	}
	_, err := kernel.Start(context.Background(), testRequest(testAgent("calculator"), "second"))
	var runErr *domain.RunError
	if !errors.As(err, &runErr) || runErr.Code != domain.ErrorSessionBusy {
		t.Fatalf("competing Start = %v, want session_busy", err)
	}
	gate.Release()
	if result := waitResult(t, first); result.Status != domain.RunStatusCompleted {
		t.Fatalf("first Run status = %v, want completed", result.Status)
	}
	// The reservation is released: a later Start succeeds.
	third := mustStart(t, kernel, testRequest(testAgent("calculator"), "third"))
	if result := waitResult(t, third); result.Status != domain.RunStatusCompleted {
		t.Fatalf("third Run status = %v, want completed", result.Status)
	}
}

func TestIndependentSessionsProgressConcurrently(t *testing.T) {
	mem := memory.New()
	registry := newScriptedRegistry()
	registry.add("calculator", calculatorDef(), newScriptedExecutor(nil))
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("one", nil), scriptStopResponse("two", nil)),
		registry, mem)

	firstReq := testRequest(testAgent("calculator"), "first")
	firstReq.SessionID = "s1"
	secondReq := testRequest(testAgent("calculator"), "second")
	secondReq.SessionID = "s2"
	first := mustStart(t, kernel, firstReq)
	second := mustStart(t, kernel, secondReq)
	// The two Runs share one scripted model, so either Run may
	// consume either script; assert the set of final texts, not
	// which Run got which script.
	finals := make(map[string]bool)
	for _, handle := range []axiom.RunHandle{first, second} {
		result := waitResult(t, handle)
		if result.Status != domain.RunStatusCompleted || result.Final == nil {
			t.Fatalf("Run result = %+v, want completed with a final message", result)
		}
		finals[result.Final.Text] = true
	}
	if !finals["one"] || !finals["two"] {
		t.Errorf("final texts = %v, want {one two}", finals)
	}
}

func TestGetRun(t *testing.T) {
	mem := memory.New()
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), mem)

	ref := domain.RunRef{SessionID: "s1", RunID: "missing"}
	if _, err := kernel.GetRun(context.Background(), ref); err == nil {
		t.Fatal("GetRun for an unknown Run should fail")
	} else {
		var runErr *domain.RunError
		if !errors.As(err, &runErr) || runErr.Code != domain.ErrorNotFound {
			t.Errorf("GetRun for an unknown Run = %v, want not_found", err)
		}
	}

	handle := mustStart(t, kernel, testRequest(testAgent(), "hi"))
	snap, err := kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun should not fail: %v", err)
	}
	if snap.Ref != handle.Ref() {
		t.Errorf("GetRun Ref = %+v, want %+v", snap.Ref, handle.Ref())
	}
	if result := waitResult(t, handle); result.Status != domain.RunStatusCompleted {
		t.Fatalf("Run status = %v, want completed", result.Status)
	}
	snap, err = kernel.GetRun(context.Background(), handle.Ref())
	if err != nil {
		t.Fatalf("GetRun after completion should not fail: %v", err)
	}
	if snap.Status != domain.RunStatusCompleted {
		t.Errorf("GetRun status after completion = %v, want completed", snap.Status)
	}
}

func TestStartWithCancelledContext(t *testing.T) {
	mem := memory.New()
	kernel := mustKernel(t,
		newScriptedModel(scriptStopResponse("done", nil)),
		newScriptedRegistry(), mem)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := kernel.Start(ctx, testRequest(testAgent(), "hi"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Start with a cancelled context = %v, want context.Canceled", err)
	}
	var runErr *domain.RunError
	if _, err := mem.LoadSession(context.Background(), "s1"); !errors.As(err, &runErr) || runErr.Code != domain.ErrorNotFound {
		t.Errorf("LoadSession after a cancelled Start = %v, want not_found (no reservation)", err)
	}
}

func TestStartRejectsOversizedDefinitionSchema(t *testing.T) {
	// A definition whose schema exceeds the resource bound fails
	// Prepare at admission, before any Session is reserved.
	registry := newScriptedRegistry()
	huge := make([]byte, 0, 70*1024)
	huge = append(huge, []byte(`{"type":"object","properties":{"x":{"type":"string","description":"`)...)
	for len(huge) < 70*1024-3 {
		huge = append(huge, 'a')
	}
	huge = append(huge, []byte(`"}}}`)...)
	registry.add("huge", domain.ToolDefinition{Name: "huge", InputSchema: huge}, newScriptedExecutor(nil))
	mem := memory.New()
	kernel := mustKernel(t, newScriptedModel(scriptStopResponse("done", nil)), registry, mem)

	_, err := kernel.Start(context.Background(), testRequest(testAgent("huge"), "hi"))
	var runErr *domain.RunError
	if !errors.As(err, &runErr) || runErr.Code != domain.ErrorInvalidInput {
		t.Fatalf("Start with an oversized definition schema = %v, want invalid_input", err)
	}
	if _, err := mem.LoadSession(context.Background(), "s1"); !errors.As(err, &runErr) || runErr.Code != domain.ErrorNotFound {
		t.Errorf("LoadSession after a rejected Start = %v, want not_found (no reservation)", err)
	}
}

var (
	_ model.Model   = (*scriptedModel)(nil)
	_ tool.Registry = (*scriptedRegistry)(nil)
	_ tool.Executor = (*scriptedExecutor)(nil)
	_ store.Store   = (*failingStore)(nil)
)
