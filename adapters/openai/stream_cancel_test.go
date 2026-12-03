package openai

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/rynvaro/axiom/domain"
	"github.com/rynvaro/axiom/model"
)

// readGateTransport wraps a RoundTripper so a test can observe when
// the response body is first read: the gate closes on entry to the
// first Read, which is where a blocked decoder read waits. Waiting
// on it proves the Next goroutine is actually blocked in the read
// before the test cancels anything; without it, a cancellation
// could land before the read starts and the test would prove
// nothing about the blocked-read path.
type readGateTransport struct {
	base        http.RoundTripper
	readStarted chan struct{}
	once        sync.Once
}

func (t *readGateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.base.RoundTrip(req)
	if err != nil {
		return res, err
	}
	res.Body = &readGateBody{body: res.Body, gate: t}
	return res, nil
}

type readGateBody struct {
	body io.ReadCloser
	gate *readGateTransport
}

func (b *readGateBody) Read(p []byte) (int, error) {
	b.gate.once.Do(func() { close(b.gate.readStarted) })
	return b.body.Read(p)
}

func (b *readGateBody) Close() error { return b.body.Close() }

// newGatedTestModel builds a Model whose transport signals when the
// response body is first read, and returns the gate with it.
func newGatedTestModel(t *testing.T, serverURL string) (*Model, *readGateTransport) {
	t.Helper()
	gate := &readGateTransport{base: http.DefaultTransport, readStarted: make(chan struct{})}
	m, err := New(Config{BaseURL: serverURL, APIKey: "test-key", HTTPClient: &http.Client{Transport: gate}})
	if err != nil {
		t.Fatalf("New() = %v, want nil", err)
	}
	return m, gate
}

// blockingServer serves one SSE response that never writes a chunk:
// the handler holds the request open until its context ends, which
// proves whether the client released the request. requestReceived
// closes when the handler starts; requestDone closes when the
// request context ends.
type blockingServer struct {
	server          *httptest.Server
	requestReceived chan struct{}
	requestDone     chan struct{}
	once            sync.Once
}

func newBlockingServer(t *testing.T) *blockingServer {
	return newBlockingServerWithChunk(t, "")
}

// newChunkHangServer serves one SSE chunk and then holds the
// request open until its context ends: the chunk is delivered, but
// the body never terminates, so the test controls when the stream
// ends.
func newChunkHangServer(t *testing.T, chunk string) *blockingServer {
	return newBlockingServerWithChunk(t, chunk)
}

func newBlockingServerWithChunk(t *testing.T, chunk string) *blockingServer {
	t.Helper()
	b := &blockingServer{
		requestReceived: make(chan struct{}),
		requestDone:     make(chan struct{}),
	}
	b.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b.once.Do(func() { close(b.requestReceived) })
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if chunk != "" {
			_, _ = w.Write([]byte(chunk))
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-req.Context().Done()
		close(b.requestDone)
	}))
	t.Cleanup(b.server.Close)
	return b
}

// waitFor fails the test if ch does not close within the bound. The
// bound only guards against a hung test; the gate itself is the
// channel, not a sleep.
func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// waitNextErr fails the test if the Next call does not return within
// the bound, and returns its error otherwise.
func waitNextErr(t *testing.T, errCh <-chan error, what string) error {
	t.Helper()
	select {
	case err := <-errCh:
		return err
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		return nil
	}
}

func TestStreamNextAlreadyCancelled(t *testing.T) {
	body := chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, `"stop"`) + doneFrame
	s := startTestStream(t, context.Background(), body)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Next(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Next() with a cancelled context = %v, want context.Canceled", err)
	}
	// The cancelled read is terminal: no events are returned
	// afterwards, even with a live context.
	if _, err := s.Next(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("Next() after cancellation = %v, want context.Canceled", err)
	}
}

func TestStreamNextIndependentCancellation(t *testing.T) {
	b := newBlockingServer(t)
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	m, gate := newGatedTestModel(t, b.server.URL)
	s, err := m.Stream(parent, model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	if err != nil {
		t.Fatalf("Stream() = %v, want nil", err)
	}
	defer func() { _ = s.Close() }()

	nextCtx, cancelNext := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := s.Next(nextCtx)
		errCh <- err
	}()
	waitFor(t, gate.readStarted, "the decoder read to start")
	cancelNext()
	if err := waitNextErr(t, errCh, "Next() to return after its context was cancelled"); !errors.Is(err, context.Canceled) {
		t.Errorf("Next() = %v, want context.Canceled", err)
	}
	// Only the Next context was cancelled: the invocation's parent
	// context is still live. The bridge cancelled the
	// per-invocation context, not the parent.
	if err := parent.Err(); err != nil {
		t.Errorf("parent context = %v, want live", err)
	}
	// The provider request was actually released.
	waitFor(t, b.requestDone, "the provider request to end")
	// A later Next with a live context still reports the terminal
	// error, not a replayed event.
	if _, err := s.Next(context.Background()); !errors.Is(err, context.Canceled) {
		t.Errorf("Next() after cancellation = %v, want context.Canceled", err)
	}
}

func TestStreamNextCancelledWithQueuedEvents(t *testing.T) {
	// One chunk produces two events: the first Next returns the
	// text delta and leaves the tool-call start queued.
	body := chunkNoUsage("chatcmpl-1", `{"content":"hi","tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"add","arguments":""}}]}`, "null") + doneFrame
	s := startTestStream(t, context.Background(), body)
	ev, err := s.Next(context.Background())
	if err != nil || ev.Kind != model.ModelEventTextDelta {
		t.Fatalf("first Next() = %#v, %v, want a text delta", ev, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Next(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Next() with a cancelled context = %v, want context.Canceled, not the queued event", err)
	}
	// The queued event is not replayed with a live context.
	if _, err := s.Next(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("Next() after cancellation = %v, want context.Canceled", err)
	}
}

func TestStreamInvocationCancellation(t *testing.T) {
	b := newBlockingServer(t)
	parent, cancelParent := context.WithCancel(context.Background())
	m, gate := newGatedTestModel(t, b.server.URL)
	s, err := m.Stream(parent, model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	if err != nil {
		t.Fatalf("Stream() = %v, want nil", err)
	}
	defer func() { _ = s.Close() }()

	// The Next context is live and distinct from the invocation
	// context: only the parent is cancelled.
	errCh := make(chan error, 1)
	go func() {
		_, err := s.Next(context.Background())
		errCh <- err
	}()
	waitFor(t, gate.readStarted, "the decoder read to start")
	cancelParent()
	if err := waitNextErr(t, errCh, "Next() to return after the invocation context was cancelled"); !errors.Is(err, context.Canceled) {
		t.Errorf("Next() = %v, want context.Canceled", err)
	}
	waitFor(t, b.requestDone, "the provider request to end")
	if _, err := s.Next(context.Background()); !errors.Is(err, context.Canceled) {
		t.Errorf("Next() after invocation cancellation = %v, want context.Canceled", err)
	}
}

func TestStreamConcurrentClose(t *testing.T) {
	b := newBlockingServer(t)
	m, gate := newGatedTestModel(t, b.server.URL)
	s, err := m.Stream(context.Background(), model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	if err != nil {
		t.Fatalf("Stream() = %v, want nil", err)
	}
	defer func() { _ = s.Close() }()
	errCh := make(chan error, 1)
	go func() {
		_, err := s.Next(context.Background())
		errCh <- err
	}()
	waitFor(t, gate.readStarted, "the decoder read to start")
	if err := s.Close(); err != nil {
		t.Fatalf("Close() = %v, want nil", err)
	}
	if err := waitNextErr(t, errCh, "Next() to return after Close"); !errors.Is(err, errStreamClosed) {
		t.Errorf("Next() = %v, want errStreamClosed", err)
	}
	if err := s.Close(); err != nil {
		t.Errorf("second Close() = %v, want nil", err)
	}
	if _, err := s.Next(context.Background()); !errors.Is(err, errStreamClosed) {
		t.Errorf("Next() after Close = %v, want errStreamClosed", err)
	}
	waitFor(t, b.requestDone, "the provider request to end")
}

func TestStreamCloseReleasesRequest(t *testing.T) {
	b := newBlockingServer(t)
	m := newTestModel(t, b.server.URL)
	s, err := m.Stream(context.Background(), model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	if err != nil {
		t.Fatalf("Stream() = %v, want nil", err)
	}
	defer func() { _ = s.Close() }()
	waitFor(t, b.requestReceived, "the provider request")
	if err := s.Close(); err != nil {
		t.Fatalf("Close() = %v, want nil", err)
	}
	// The server observes the request context ending: Close
	// released the provider request, it did not merely stop
	// reading locally.
	waitFor(t, b.requestDone, "the provider request to end")
}

func TestStreamParentCancellationWithQueuedEvents(t *testing.T) {
	// One chunk produces two events: the first Next returns the
	// text delta and leaves the tool-call start queued. Cancelling
	// the invocation's parent context must end the invocation, so
	// the queued event is never returned — not even to a Next
	// call with a live context.
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	body := chunkNoUsage("chatcmpl-1", `{"content":"hi","tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"add","arguments":""}}]}`, "null") + doneFrame
	s := startTestStream(t, parent, body)
	ev, err := s.Next(context.Background())
	if err != nil || ev.Kind != model.ModelEventTextDelta {
		t.Fatalf("first Next() = %#v, %v, want a text delta", ev, err)
	}
	cancelParent()
	if _, err := s.Next(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("Next() after parent cancellation = %v, want context.Canceled, not the queued event", err)
	}
	if _, err := s.Next(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("Next() after cancellation = %v, want context.Canceled", err)
	}
}

func TestStreamAlreadyCancelledNextReleasesLiveRequest(t *testing.T) {
	// A Next call with an already-cancelled context is terminal
	// even before any read starts, and it must end the live
	// provider request: the request ends before any caller Close.
	b := newBlockingServer(t)
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	m := newTestModel(t, b.server.URL)
	s, err := m.Stream(parent, model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	if err != nil {
		t.Fatalf("Stream() = %v, want nil", err)
	}
	defer func() { _ = s.Close() }()
	waitFor(t, b.requestReceived, "the provider request")
	ctx, cancelNext := context.WithCancel(context.Background())
	cancelNext()
	if _, err := s.Next(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Next() with a cancelled context = %v, want context.Canceled", err)
	}
	// No Close was called yet: the terminal failure itself
	// cancelled the invocation and released the request.
	waitFor(t, b.requestDone, "the provider request to end")
	if _, err := s.Next(context.Background()); !errors.Is(err, context.Canceled) {
		t.Errorf("Next() after cancellation = %v, want context.Canceled", err)
	}
}

func TestStreamQueuedEventsCancelledNextReleasesLiveRequest(t *testing.T) {
	// One chunk produces two events and the body then hangs: the
	// first Next returns the text delta and leaves the tool-call
	// start queued. A cancelled Next must not return the queued
	// event, and the terminal failure must end the live provider
	// request before any caller Close.
	b := newChunkHangServer(t, chunkNoUsage("chatcmpl-1", `{"content":"hi","tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"add","arguments":""}}]}`, "null"))
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	m := newTestModel(t, b.server.URL)
	s, err := m.Stream(parent, model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	if err != nil {
		t.Fatalf("Stream() = %v, want nil", err)
	}
	defer func() { _ = s.Close() }()
	ev, err := s.Next(context.Background())
	if err != nil || ev.Kind != model.ModelEventTextDelta {
		t.Fatalf("first Next() = %#v, %v, want a text delta", ev, err)
	}
	ctx, cancelNext := context.WithCancel(context.Background())
	cancelNext()
	if _, err := s.Next(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Next() with a cancelled context = %v, want context.Canceled, not the queued event", err)
	}
	waitFor(t, b.requestDone, "the provider request to end")
	if _, err := s.Next(context.Background()); !errors.Is(err, context.Canceled) {
		t.Errorf("Next() after cancellation = %v, want context.Canceled", err)
	}
}

func TestStreamNextDeadline(t *testing.T) {
	// A Next context with its own deadline ends the blocked read
	// with the deadline error, not a generic cancellation: the
	// actual Next reason is preserved. Only the invocation is
	// cancelled, not the parent.
	b := newBlockingServer(t)
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	m, gate := newGatedTestModel(t, b.server.URL)
	s, err := m.Stream(parent, model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	if err != nil {
		t.Fatalf("Stream() = %v, want nil", err)
	}
	defer func() { _ = s.Close() }()
	nextCtx, cancelNext := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelNext()
	errCh := make(chan error, 1)
	go func() {
		_, err := s.Next(nextCtx)
		errCh <- err
	}()
	waitFor(t, gate.readStarted, "the decoder read to start")
	if err := waitNextErr(t, errCh, "Next() to return after its deadline"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Next() = %v, want context.DeadlineExceeded", err)
	}
	if err := parent.Err(); err != nil {
		t.Errorf("parent context = %v, want live", err)
	}
	waitFor(t, b.requestDone, "the provider request to end")
	if _, err := s.Next(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Next() after the deadline = %v, want context.DeadlineExceeded", err)
	}
}

func TestStreamCancelledBeforeCleanDecoderEnd(t *testing.T) {
	// The body ends cleanly without [DONE] — a premature EOF on
	// its own — but the invocation is cancelled first: the
	// cancellation wins over the EOF at the pre-read boundary.
	body := chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, `"stop"`)
	ctx, cancel := context.WithCancel(context.Background())
	s := startTestStream(t, ctx, body)
	cancel()
	if _, err := s.Next(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("Next() = %v, want context.Canceled, not a premature EOF", err)
	}
}

func TestStreamCancellationAtCleanDecoderEnd(t *testing.T) {
	// The server delivers the final chunk (finish observed, no
	// [DONE]) and then holds the body open. The first Next returns
	// the text delta; cancelling the parent must end the
	// invocation with the cancellation, not the premature EOF the
	// clean decoder end would otherwise produce, and the provider
	// request must end.
	b := newChunkHangServer(t, chunkNoUsage("chatcmpl-1", `{"content":"hi"}`, `"stop"`))
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	m := newTestModel(t, b.server.URL)
	s, err := m.Stream(parent, model.Request{
		ModelRef: "gpt-4o-mini",
		Messages: []domain.Message{{ID: "m1", Role: domain.MessageRoleUser, Text: "Hi."}},
	})
	if err != nil {
		t.Fatalf("Stream() = %v, want nil", err)
	}
	defer func() { _ = s.Close() }()
	ev, err := s.Next(context.Background())
	if err != nil || ev.Kind != model.ModelEventTextDelta {
		t.Fatalf("first Next() = %#v, %v, want a text delta", ev, err)
	}
	cancelParent()
	if _, err := s.Next(context.Background()); !errors.Is(err, context.Canceled) {
		t.Fatalf("Next() after parent cancellation = %v, want context.Canceled, not a premature EOF", err)
	}
	waitFor(t, b.requestDone, "the provider request to end")
}
