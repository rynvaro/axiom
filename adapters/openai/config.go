package openai

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

// defaultBaseURL is the OpenAI API endpoint used when Config.BaseURL
// is empty. The SDK appends the API path to it.
const defaultBaseURL = "https://api.openai.com/v1"

// Config configures one reusable Model. A Model built from a Config
// is safe for concurrent use; each Stream invocation owns its own
// protocol and lifecycle state.
type Config struct {
	// BaseURL is the base URL of a Chat Completions endpoint, such as
	// "https://api.openai.com/v1" or a compatible local endpoint. An
	// empty value selects the default OpenAI endpoint. A path prefix
	// is preserved: "https://example.invalid/v1" reaches
	// "https://example.invalid/v1/chat/completions".
	BaseURL string
	// APIKey is the bearer token sent as the Authorization header. An
	// empty value sends no Authorization header, which suits local
	// endpoints without authentication. The key is never logged.
	APIKey string
	// HTTPClient is the transport used for provider requests. A nil
	// value selects the SDK default. A provided client must be safe
	// for concurrent use and must honor request context cancellation;
	// it is how tests inject a deterministic local transport.
	HTTPClient *http.Client
	// DisableUsage opts out of requesting streamed usage. By default
	// the adapter requests usage (stream_options.include_usage) and
	// reports the provider's numbers, or nil when the provider
	// reports none. Disable it only for providers that reject the
	// option. Unknown usage is preserved, never fabricated as zero.
	DisableUsage bool
}

// effectiveBaseURL returns the base URL the client is built with.
func (c Config) effectiveBaseURL() string {
	if c.BaseURL == "" {
		return defaultBaseURL
	}
	return c.BaseURL
}

// validate reports whether the configuration can build a client.
// It fails fast in New so a bad endpoint is a construction error,
// not a request-time surprise.
func (c Config) validate() error {
	u, err := url.Parse(c.effectiveBaseURL())
	if err != nil {
		return fmt.Errorf("openai: invalid base URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("openai: base URL scheme must be http or https: %q", c.effectiveBaseURL())
	}
	if u.Host == "" {
		return errors.New("openai: base URL has no host")
	}
	return nil
}
