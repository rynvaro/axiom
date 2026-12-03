package openai

import (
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

func TestNewRejectsInvalidConfig(t *testing.T) {
	if _, err := New(Config{BaseURL: "notaurl"}); err == nil {
		t.Fatal("New() = nil error, want an error")
	}
	if _, err := New(Config{}); err != nil {
		t.Fatalf("New(Config{}) = %v, want nil", err)
	}
}
