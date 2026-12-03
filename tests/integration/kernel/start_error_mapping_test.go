package kernel_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/store"
	"github.com/rynvaro/axiom/store/memory"
)

// failBeginRunStore decorates a store.Store: BeginRun always fails
// with err, so tests can exercise Start's host-facing error mapping
// at the admission boundary without reserving a Session.
type failBeginRunStore struct {
	store.Store
	err error
}

// BeginRun implements store.Store.
func (s *failBeginRunStore) BeginRun(ctx context.Context, initial domain.RunSnapshot) (domain.SessionSnapshot, domain.RunSnapshot, error) {
	return domain.SessionSnapshot{}, domain.RunSnapshot{}, s.err
}

// TestStartMapsBeginRunErrors pins Start's host-facing error mapping
// at the admission boundary. Since the A0 extraction (issue #26),
// every error from the private engine's admission passes through the
// Store error mapping at the root Start boundary; previously only
// BeginRun failures did. These tests inject BeginRun failures and
// pin the mapping at the public API: ordinary adapter errors become
// the fixed safe storage_error, RunErrors with a valid code are
// preserved as independent copies, unknown codes become
// storage_error, and context errors pass through unchanged.
func TestStartMapsBeginRunErrors(t *testing.T) {
	preserved := &domain.RunError{
		Code:    domain.ErrorNotFound,
		Message: "no such session",
		Ref:     domain.RunRef{SessionID: "s1", RunID: "r1"},
	}
	cases := []struct {
		name  string
		err   error
		check func(t *testing.T, got error)
	}{
		{
			name: "plain adapter error",
			err:  errors.New("adapter: disk exploded"),
			check: func(t *testing.T, got error) {
				var runErr *domain.RunError
				if !errors.As(got, &runErr) {
					t.Fatalf("Start error = %v, want a *RunError", got)
				}
				if runErr.Code != domain.ErrorStorage {
					t.Errorf("error code = %s, want storage_error", runErr.Code)
				}
				if runErr.Message != "axiom: store operation failed" {
					t.Errorf("error message = %q, want the fixed safe storage message", runErr.Message)
				}
				if strings.Contains(runErr.Message, "disk exploded") {
					t.Errorf("error message leaks adapter detail: %q", runErr.Message)
				}
			},
		},
		{
			name: "valid RunError preserved",
			err:  preserved,
			check: func(t *testing.T, got error) {
				var runErr *domain.RunError
				if !errors.As(got, &runErr) {
					t.Fatalf("Start error = %v, want a *RunError", got)
				}
				if runErr == preserved {
					t.Error("Start returned the injected RunError itself, want an independent copy")
				}
				if runErr.Code != domain.ErrorNotFound || runErr.Message != "no such session" || runErr.Ref != preserved.Ref {
					t.Errorf("RunError = %+v, want code not_found, message %q, ref %v", runErr, "no such session", preserved.Ref)
				}
				runErr.Message = "mutated"
				if preserved.Message != "no such session" {
					t.Error("mutating the returned RunError changed the injected one: not independently owned")
				}
			},
		},
		{
			name: "unknown error code",
			err:  &domain.RunError{Code: domain.ErrorCode("bogus"), Message: "whatever"},
			check: func(t *testing.T, got error) {
				var runErr *domain.RunError
				if !errors.As(got, &runErr) {
					t.Fatalf("Start error = %v, want a *RunError", got)
				}
				if runErr.Code != domain.ErrorStorage {
					t.Errorf("error code = %s, want storage_error", runErr.Code)
				}
				if runErr.Message != "axiom: store operation failed" {
					t.Errorf("error message = %q, want the fixed safe storage message", runErr.Message)
				}
			},
		},
		{
			name: "canceled",
			err:  context.Canceled,
			check: func(t *testing.T, got error) {
				if got != context.Canceled {
					t.Errorf("Start error = %v, want context.Canceled passed through unchanged", got)
				}
				var runErr *domain.RunError
				if errors.As(got, &runErr) {
					t.Errorf("context error was mapped to a RunError: %v", got)
				}
			},
		},
		{
			name: "wrapped canceled",
			err:  fmt.Errorf("begin: %w", context.Canceled),
			check: func(t *testing.T, got error) {
				if !errors.Is(got, context.Canceled) {
					t.Errorf("Start error = %v, want errors.Is context.Canceled", got)
				}
				var runErr *domain.RunError
				if errors.As(got, &runErr) {
					t.Errorf("context error was mapped to a RunError: %v", got)
				}
			},
		},
		{
			name: "deadline exceeded",
			err:  context.DeadlineExceeded,
			check: func(t *testing.T, got error) {
				if got != context.DeadlineExceeded {
					t.Errorf("Start error = %v, want context.DeadlineExceeded passed through unchanged", got)
				}
				var runErr *domain.RunError
				if errors.As(got, &runErr) {
					t.Errorf("context error was mapped to a RunError: %v", got)
				}
			},
		},
		{
			name: "wrapped deadline exceeded",
			err:  fmt.Errorf("begin: %w", context.DeadlineExceeded),
			check: func(t *testing.T, got error) {
				if !errors.Is(got, context.DeadlineExceeded) {
					t.Errorf("Start error = %v, want errors.Is context.DeadlineExceeded", got)
				}
				var runErr *domain.RunError
				if errors.As(got, &runErr) {
					t.Errorf("context error was mapped to a RunError: %v", got)
				}
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mem := memory.New()
			kernel := mustKernel(t,
				newScriptedModel(scriptStopResponse("done", nil)),
				newScriptedRegistry(),
				&failBeginRunStore{Store: mem, err: c.err})
			handle, err := kernel.Start(context.Background(), testRequest(testAgent(), "hi"))
			if handle != nil {
				t.Error("Start should return a nil handle on failed admission")
			}
			if err == nil {
				t.Fatal("Start should fail when BeginRun fails")
			}
			c.check(t, err)
			// No reservation is leaked and nothing executed: the
			// Session must not exist after a failed admission.
			var runErr *domain.RunError
			if _, err := mem.LoadSession(context.Background(), "s1"); !errors.As(err, &runErr) || runErr.Code != domain.ErrorNotFound {
				t.Errorf("LoadSession after a failed Start = %v, want not_found (no reservation)", err)
			}
		})
	}
}
