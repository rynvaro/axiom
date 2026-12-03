// Package openai adapts the OpenAI-compatible Chat Completions API to
// the Axiom model port (model.Model / model.Stream).
//
// It is the first real model integration for the Kernel and keeps the
// Kernel provider-neutral: the engine never imports this package or
// the OpenAI SDK. The adapter uses the official SDK
// (github.com/openai/openai-go/v3) only through its public request
// entry point and its public SSE decoder, so the terminal [DONE]
// marker stays observable: completion requires both a valid finish
// observation and the actual terminal marker. A clean end of the
// stream without the marker is premature termination, never a
// successful completion.
//
// Compatibility profile (initial version): single-choice text and
// function tools over Chat Completions, streamed usage by default,
// no automatic retries. The client is built from exactly the
// agreed configuration: the SDK's environment defaults are never
// read, so nothing outside Config contributes authentication or
// headers. Wire fields the adapter consumes are strictly validated
// from their raw JSON text before use, and each invocation is
// bounded (total input, per-call arguments, call count). Sessions
// carrying failure notices cannot continue through this adapter:
// Chat Completions has no compliant representation for them, so such
// requests are rejected before any provider request is made. See
// README.md for the full contract, configuration, and limitations.
package openai
