package openai

import (
	"context"
	"errors"
	"fmt"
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
		client:       openai.NewClient(opts...),
		disableUsage: cfg.DisableUsage,
	}, nil
}

// Stream starts one model invocation for req and returns its event
// stream. Requests carrying failure notices, or naming no model, are
// rejected before any provider request is made.
//
// The request is executed through the SDK's public lower-level
// entry point with the raw response as the destination, and the
// response body is decoded with the SDK's public SSE decoder. This
// keeps the terminal [DONE] marker observable: the stream only
// completes after both a valid finish observation and the marker.
// See the stream implementation for the exact completion rule.
func (m *Model) Stream(ctx context.Context, req model.Request) (model.Stream, error) {
	if ctx == nil {
		return nil, errors.New("openai: nil context")
	}
	if len(req.FailureNotices) > 0 {
		return nil, ErrFailureNotices
	}
	if strings.TrimSpace(req.ModelRef) == "" {
		return nil, ErrEmptyModelRef
	}
	params, err := buildParams(req, m.disableUsage)
	if err != nil {
		return nil, err
	}
	var raw *http.Response
	err = m.client.Post(ctx, "chat/completions", params, &raw, option.WithJSONSet("stream", true))
	if err != nil {
		var apiErr *openai.Error
		if errors.As(err, &apiErr) {
			return nil, newProviderError(apiErr.StatusCode)
		}
		return nil, fmt.Errorf("openai: provider request failed: %w", err)
	}
	if raw == nil {
		return nil, errors.New("openai: provider returned no response")
	}
	decoder := ssestream.NewDecoder(raw)
	if decoder == nil {
		_ = raw.Body.Close()
		return nil, errors.New("openai: provider returned an unreadable response")
	}
	return newStream(decoder), nil
}
