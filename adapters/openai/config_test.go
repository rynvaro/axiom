package openai

import (
	"strings"
	"testing"
)

func TestConfigDefaults(t *testing.T) {
	cfg := Config{}
	if got := cfg.effectiveBaseURL(); got != defaultBaseURL {
		t.Fatalf("effectiveBaseURL() = %q, want %q", got, defaultBaseURL)
	}
	if err := cfg.validate(); err != nil {
		t.Fatalf("validate() = %v, want nil", err)
	}
}

func TestConfigBaseURL(t *testing.T) {
	cases := []struct {
		name    string
		baseURL string
		wantErr bool
	}{
		{"https", "https://api.openai.com/v1", false},
		{"http", "http://localhost:8080/v1", false},
		{"path prefix", "https://example.invalid/custom/v1", false},
		{"trailing slash", "https://example.invalid/v1/", false},
		{"no scheme", "api.openai.com/v1", true},
		{"wrong scheme", "ftp://example.invalid/v1", true},
		{"no host", "https:///v1", true},
		{"unparsable", "https://exa mple.invalid/", true},
		{"user info", "https://user:pass@example.invalid/v1", true},
		{"query", "https://example.invalid/v1?token=secret", true},
		{"fragment", "https://example.invalid/v1#frag", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Config{BaseURL: tc.baseURL}.validate()
			if tc.wantErr && err == nil {
				t.Fatalf("validate() = nil, want an error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("validate() = %v, want nil", err)
			}
		})
	}
}

func TestConfigValidationNeverEchoesURL(t *testing.T) {
	// Validation errors are fixed strings: a URL carrying user
	// info or other sensitive parts must not leak into an error.
	// The secrets below are distinctive values that cannot
	// collide with the fixed message wording.
	cases := []struct {
		baseURL string
		secrets []string
	}{
		{"https://alice:s3cr3t-pass@example.invalid/v1", []string{"alice", "s3cr3t-pass", "example.invalid"}},
		{"https://example.invalid/v1?token=s3cr3t-token", []string{"s3cr3t-token", "example.invalid"}},
		{"https://example.invalid/v1#s3cr3t-frag", []string{"s3cr3t-frag", "example.invalid"}},
		{"https://exa mple.invalid/", []string{"exa mple", "example.invalid"}},
		{"ftp://example.invalid/v1", []string{"example.invalid"}},
	}
	for _, tc := range cases {
		err := Config{BaseURL: tc.baseURL}.validate()
		if err == nil {
			t.Fatalf("validate(%q) = nil, want an error", tc.baseURL)
		}
		for _, secret := range tc.secrets {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("validate(%q) error = %q, contains %q", tc.baseURL, err, secret)
			}
		}
	}
}

func TestNewRejectsInvalidConfig(t *testing.T) {
	if _, err := New(Config{BaseURL: "notaurl"}); err == nil {
		t.Fatal("New() = nil error, want an error")
	}
	if _, err := New(Config{}); err != nil {
		t.Fatalf("New(Config{}) = %v, want nil", err)
	}
}
