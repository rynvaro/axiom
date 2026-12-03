package openai

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/model"
)

// capturedRequest records one provider request the test server saw.
type capturedRequest struct {
	method  string
	path    string
	auth    string
	headers http.Header
	body    []byte
}

// requestRecorder counts provider requests and records them. It is
// the test server's handler state.
type requestRecorder struct {
	mu       sync.Mutex
	requests []capturedRequest
}

func (r *requestRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests)
}

func (r *requestRecorder) last() (capturedRequest, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.requests) == 0 {
		return capturedRequest{}, false
	}
	return r.requests[len(r.requests)-1], true
}

// serve records the request and answers with status and body.
func (r *requestRecorder) serve(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.requests = append(r.requests, capturedRequest{
			method:  req.Method,
			path:    req.URL.Path,
			auth:    req.Header.Get("Authorization"),
			headers: req.Header.Clone(),
			body:    raw,
		})
		r.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

// newTestModel builds a Model pointed at the test server.
func newTestModel(t *testing.T, serverURL string) *Model {
	t.Helper()
	m, err := New(Config{BaseURL: serverURL, APIKey: "test-key"})
	if err != nil {
		t.Fatalf("New() = %v, want nil", err)
	}
	return m
}

func TestModelRejectsFailureNotices(t *testing.T) {
	recorder := &requestRecorder{}
	server := httptest.NewServer(recorder.serve(200, "data: [DONE]\n\n"))
	defer server.Close()
	m := newTestModel(t, server.URL)
	_, err := m.Stream(context.Background(), model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
		FailureNotices: []domain.RunFailureNotice{
			{Ref: domain.RunRef{SessionID: "s", RunID: "r"}},
		},
	})
	if !errors.Is(err, ErrFailureNotices) {
		t.Fatalf("Stream() = %v, want %v", err, ErrFailureNotices)
	}
	if got := recorder.count(); got != 0 {
		t.Fatalf("provider requests = %d, want 0", got)
	}
}

func TestModelRejectsEmptyModelRef(t *testing.T) {
	recorder := &requestRecorder{}
	server := httptest.NewServer(recorder.serve(200, "data: [DONE]\n\n"))
	defer server.Close()
	m := newTestModel(t, server.URL)
	for _, ref := range []string{"", "   "} {
		_, err := m.Stream(context.Background(), model.Request{
			ModelRef: ref,
			Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
		})
		if !errors.Is(err, ErrEmptyModelRef) {
			t.Fatalf("Stream(ModelRef=%q) = %v, want %v", ref, err, ErrEmptyModelRef)
		}
	}
	if got := recorder.count(); got != 0 {
		t.Fatalf("provider requests = %d, want 0", got)
	}
}

func TestModelNon2xxIsSafeError(t *testing.T) {
	recorder := &requestRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.ReadAll(req.Body)
		recorder.mu.Lock()
		recorder.requests = append(recorder.requests, capturedRequest{method: req.Method, path: req.URL.Path})
		recorder.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(401)
		_, _ = w.Write([]byte(`{"error":{"message":"Incorrect API key provided.","type":"invalid_request_error","code":"invalid_api_key"}}`))
	}))
	defer server.Close()
	m := newTestModel(t, server.URL)
	_, err := m.Stream(context.Background(), model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	if err == nil {
		t.Fatal("Stream() = nil error, want an error")
	}
	if got := err.Error(); got != "openai: provider request failed with status 401" {
		t.Errorf("Stream() error = %q, want the status-only message", got)
	}
}

func TestModelRetriesDisabled(t *testing.T) {
	recorder := &requestRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.ReadAll(req.Body)
		recorder.mu.Lock()
		recorder.requests = append(recorder.requests, capturedRequest{})
		recorder.mu.Unlock()
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`{"error":{"message":"boom","type":"server_error"}}`))
	}))
	defer server.Close()
	m := newTestModel(t, server.URL)
	_, _ = m.Stream(context.Background(), model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	if got := recorder.count(); got != 1 {
		t.Fatalf("provider requests = %d, want exactly 1", got)
	}
}

func TestModelErrorBodyOverLimit(t *testing.T) {
	// A large error body must fail with the input-limit error,
	// not a provider error: the budget is enforced by response
	// middleware before the SDK reads the error body, so the
	// bound cannot be bypassed by a non-2xx response. No body
	// bytes or SDK diagnostics leak into the error.
	requestDone := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer close(requestDone)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(500)
		flusher, _ := w.(http.Flusher)
		chunk := strings.Repeat("x", 1<<20)
		for i := 0; i < 20; i++ {
			if _, err := w.Write([]byte(chunk)); err != nil {
				return
			}
			flusher.Flush()
			select {
			case <-req.Context().Done():
				return
			default:
			}
		}
	}))
	defer server.Close()
	m := newTestModel(t, server.URL)
	_, err := m.Stream(context.Background(), model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	if !errors.Is(err, errInputLimit) {
		t.Fatalf("Stream() = %v, want %v", err, errInputLimit)
	}
	// The request was released: the server stopped serving it
	// instead of writing the rest of the over-limit body.
	waitFor(t, requestDone, "the provider request to end")
}

func TestModelBaseURLPathPrefix(t *testing.T) {
	recorder := &requestRecorder{}
	server := httptest.NewServer(recorder.serve(200, "data: [DONE]\n\n"))
	defer server.Close()
	m, err := New(Config{BaseURL: server.URL + "/v1", APIKey: "test-key"})
	if err != nil {
		t.Fatalf("New() = %v, want nil", err)
	}
	_, _ = m.Stream(context.Background(), model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	last, ok := recorder.last()
	if !ok {
		t.Fatal("no provider request recorded")
	}
	if last.path != "/v1/chat/completions" {
		t.Errorf("request path = %q, want /v1/chat/completions", last.path)
	}
	if last.method != "POST" {
		t.Errorf("request method = %q, want POST", last.method)
	}
	if last.auth != "Bearer test-key" {
		t.Errorf("Authorization = %q, want Bearer test-key", last.auth)
	}
}

func TestModelIgnoresAmbientEnvironment(t *testing.T) {
	// Every environment variable the SDK's NewClient would read
	// is set to a distinctive value pointing elsewhere. The
	// adapter never calls NewClient, so none of them may reach
	// the local endpoint: not the base URL, not the key, not the
	// organization, project, webhook secret, admin key, or
	// custom headers.
	t.Setenv("OPENAI_BASE_URL", "https://env.example.invalid/v9")
	t.Setenv("OPENAI_API_KEY", "env-api-key")
	t.Setenv("OPENAI_ADMIN_KEY", "env-admin-key")
	t.Setenv("OPENAI_ORG_ID", "env-org")
	t.Setenv("OPENAI_PROJECT_ID", "env-project")
	t.Setenv("OPENAI_WEBHOOK_SECRET", "env-webhook")
	t.Setenv("OPENAI_CUSTOM_HEADERS", "X-Env-Custom: env-custom-value\nX-Env-Other: env-other-value")

	recorder := &requestRecorder{}
	server := httptest.NewServer(recorder.serve(200, "data: [DONE]\n\n"))
	defer server.Close()
	m := newTestModel(t, server.URL)
	_, _ = m.Stream(context.Background(), model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	if got := recorder.count(); got != 1 {
		t.Fatalf("provider requests = %d, want 1 at the configured endpoint", got)
	}
	last, _ := recorder.last()
	if last.path != "/chat/completions" {
		t.Errorf("request path = %q, want /chat/completions at the configured endpoint", last.path)
	}
	if last.auth != "Bearer test-key" {
		t.Errorf("Authorization = %q, want Bearer test-key", last.auth)
	}
	for _, secret := range []string{"env-api-key", "env-admin-key", "env-org", "env-project", "env-webhook", "env-custom-value", "env-other-value"} {
		for name, values := range last.headers {
			for _, value := range values {
				if strings.Contains(value, secret) {
					t.Errorf("header %s = %q, contains ambient value %q", name, value, secret)
				}
			}
		}
	}
	if got := last.headers.Get("X-Env-Custom"); got != "" {
		t.Errorf("X-Env-Custom = %q, want it absent", got)
	}
	if got := last.headers.Get("OpenAI-Organization"); got != "" {
		t.Errorf("OpenAI-Organization = %q, want it absent", got)
	}
	if got := last.headers.Get("OpenAI-Project"); got != "" {
		t.Errorf("OpenAI-Project = %q, want it absent", got)
	}
}

func TestModelEmptyAPIKeyIgnoresAmbientKey(t *testing.T) {
	// An empty configured key sends no Authorization header even
	// when the process environment carries one.
	t.Setenv("OPENAI_API_KEY", "env-api-key")
	recorder := &requestRecorder{}
	server := httptest.NewServer(recorder.serve(200, "data: [DONE]\n\n"))
	defer server.Close()
	m, err := New(Config{BaseURL: server.URL})
	if err != nil {
		t.Fatalf("New() = %v, want nil", err)
	}
	_, _ = m.Stream(context.Background(), model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	last, ok := recorder.last()
	if !ok {
		t.Fatal("no provider request recorded")
	}
	if last.auth != "" {
		t.Errorf("Authorization = %q, want it absent for an empty configured key", last.auth)
	}
}

func TestModelEmptyAPIKeySendsNoAuth(t *testing.T) {
	recorder := &requestRecorder{}
	server := httptest.NewServer(recorder.serve(200, "data: [DONE]\n\n"))
	defer server.Close()
	m, err := New(Config{BaseURL: server.URL})
	if err != nil {
		t.Fatalf("New() = %v, want nil", err)
	}
	_, _ = m.Stream(context.Background(), model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	last, ok := recorder.last()
	if !ok {
		t.Fatal("no provider request recorded")
	}
	if last.auth != "" {
		t.Errorf("Authorization = %q, want it absent for an empty API key", last.auth)
	}
}
