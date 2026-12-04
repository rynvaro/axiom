package openai

import (
	"context"
	"errors"
	"net/http"
	"strings"

	openai "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/ssestream"

	"github.com/rynvaro/axiom/model"
)

// Model is a reusable, concurrency-safe adapter for one Chat
// Completions endpoint. Its configuration and SDK client are fixed at
// construction; each Stream invocation owns its own protocol and
// lifecycle state. The Model never shares mutable per-invocation
// state and runs no background goroutine.
type Model struct {
	client       openai.Client
	disableUsage bool
}

// Compile-time assertion that Model implements the model port.
var _ model.Model = (*Model)(nil)

// New builds a Model from cfg. The SDK client is initialized once;
// automatic retries are disabled explicitly, so a provider failure
// is reported once and never retried, replayed, or fallen back at
// the adapter layer. An empty API key sends no Authorization header.
//
// The client is constructed from exactly the agreed options: the
// SDK's NewClient reads ambient process environment
// (OPENAI_API_KEY, OPENAI_ADMIN_KEY, OPENAI_ORG_ID,
// OPENAI_PROJECT_ID, OPENAI_WEBHOOK_SECRET, OPENAI_BASE_URL,
// OPENAI_CUSTOM_HEADERS) into its defaults, and the SDK exposes no
// public opt-out for that behavior (the marker is internal to the
// SDK), so NewClient is never called. Nothing outside Config
// contributes authentication or headers to a request.
func New(cfg Config) (*Model, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	opts := []option.RequestOption{
		option.WithBaseURL(cfg.effectiveBaseURL()),
		option.WithAPIKey(cfg.APIKey),
		option.WithMaxRetries(0),
	}
	if cfg.HTTPClient != nil {
		opts = append(opts, option.WithHTTPClient(cfg.HTTPClient))
	}
	return &Model{
		client:       openai.Client{Options: opts},
		disableUsage: cfg.DisableUsage,
	}, nil
}

// budgetMiddleware enforces the per-invocation input budget at the
// SDK's public response middleware boundary. The middleware wraps
// the response body before the SDK reads it, so the single budget
// covers both error bodies — which the SDK reads fully for status
// >= 400 before returning an API error — and SSE bodies, which the
// decoder reads. It is built fresh per Stream call and retries are
// disabled, so one response is bounded by one counter; no second
// wrapper is applied after Post returns.
func budgetMiddleware() option.Middleware {
	return func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
		res, err := next(req)
		if err != nil || res == nil || res.Body == nil {
			return res, err
		}
		res.Body = &limitedBody{reader: &limitedReader{r: res.Body}, body: res.Body}
		return res, nil
	}
}

// Stream starts one model invocation for req and returns its event
// stream. Requests naming no model are rejected before any provider
// request is made. Requests carrying failure notices that cannot be
// represented are likewise rejected, with ErrFailureNotices;
// representable notices are rendered as a labeled annotation on the
// current user message (see buildParams).
//
// The request is executed through the SDK's public lower-level
// entry point with the raw response as the destination, and the
// response body is decoded with the SDK's public SSE decoder. This
// keeps the terminal [DONE] marker observable: the stream only
// completes after both a valid finish observation and the marker.
// See the stream implementation for the exact completion rule. The
// per-invocation input budget is enforced by SDK response
// middleware, so it bounds error bodies as well as SSE bodies.
func (m *Model) Stream(ctx context.Context, req model.Request) (model.Stream, error) {
	if ctx == nil {
		return nil, errors.New("openai: nil context")
	}
	if strings.TrimSpace(req.ModelRef) == "" {
		return nil, ErrEmptyModelRef
	}
	params, err := buildParams(req, m.disableUsage)
	if err != nil {
		return nil, err
	}
	// The stream owns a per-invocation context derived from the
	// caller's: cancelling it aborts the provider request, which
	// is how an independent Next context ends a blocked read.
	// The cancel function travels with the stream; every error
	// path below releases it here.
	invCtx, cancel := context.WithCancel(ctx)
	var raw *http.Response
	err = m.client.Post(invCtx, "chat/completions", params, &raw,
		option.WithJSONSet("stream", true),
		option.WithMiddleware(budgetMiddleware()),
	)
	if err != nil {
		cancel()
		// The budget error is mapped explicitly: it names the
		// bound, and the SDK returns it unwrapped from its
		// error-body read, so no body bytes or SDK diagnostics
		// leak through it.
		if errors.Is(err, errInputLimit) {
			return nil, errInputLimit
		}
		var apiErr *openai.Error
		if errors.As(err, &apiErr) {
			return nil, newProviderError(apiErr.StatusCode)
		}
		// A transport failure is reported as a fixed error: the
		// wrapped error can carry the request URL or transport
		// diagnostics. A context error is returned honestly, so
		// the caller can tell cancellation from failure.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, errors.New("openai: provider request failed")
	}
	if raw == nil {
		cancel()
		return nil, errors.New("openai: provider returned no response")
	}
	if raw.Body == nil {
		cancel()
		return nil, errors.New("openai: provider returned no response body")
	}
	// The response body is already bounded by the per-invocation
	// budget middleware applied to this Post call; no second
	// wrapper is applied here.
	decoder := ssestream.NewDecoder(raw)
	if decoder == nil {
		cancel()
		_ = raw.Body.Close()
		return nil, errors.New("openai: provider returned an unreadable response")
	}
	return newStream(invCtx, cancel, decoder), nil
}
