# OpenAI adapter

An adapter from the OpenAI-compatible Chat Completions API to the
Axiom model port (`model.Model` / `model.Stream`). It is the first
real model integration for the Kernel. The Kernel stays
provider-neutral: it never imports this package or the OpenAI SDK.

The adapter uses the official SDK (`github.com/openai/openai-go/v3`,
pinned in `go.mod`) only through its public request entry point
(`Client.Post` with a raw `*http.Response` destination) and its
public SSE decoder (`packages/ssestream.NewDecoder`). The typed SDK
stream hides the terminal marker, so the adapter reads the decoder
directly and keeps the marker observable.

## Configuration

```go
import (
    "net/http"

    openai "github.com/rynvaro/axiom/adapters/openai"
)

model, err := openai.New(openai.Config{
    BaseURL:      "https://api.openai.com/v1", // empty selects the default
    APIKey:       "sk-...",                    // empty sends no Authorization header
    HTTPClient:   &http.Client{},              // nil selects the SDK default
    DisableUsage: false,                      // true opts out of streamed usage
})
```

- **BaseURL.** The base URL of a Chat Completions endpoint. A path
  prefix is preserved: `https://example.invalid/v1` reaches
  `https://example.invalid/v1/chat/completions`. An empty value
  selects `https://api.openai.com/v1`. The value must be an
  `http` or `https` URL with a host; `New` rejects anything else.
- **APIKey.** The bearer token sent as the `Authorization` header.
  An empty value sends no header, which suits local endpoints
  without authentication. The key is never logged.
- **HTTPClient.** The transport for provider requests. It must be
  safe for concurrent use and honor request context cancellation.
  Tests inject a deterministic local transport this way.
- **DisableUsage.** By default the adapter requests streamed usage
  (`stream_options.include_usage`) and reports the provider's
  numbers on the completed event, or `nil` when the provider
  reports none. Disable it only for providers that reject the
  option. Unknown usage is preserved, never fabricated as zero.

The returned `Model` is reusable and safe for concurrent use. Each
`Stream` invocation owns its own protocol and lifecycle state. The
adapter runs no background goroutine and performs no automatic
retry, fallback, or replay: SDK retries are disabled explicitly
(`WithMaxRetries(0)`), so a provider failure is reported once.

## Supported protocol

- **API:** Chat Completions (`POST chat/completions`, `stream: true`).
  The Responses API is not used.
- **Profile:** single-choice text and function tools. The request
  never sets `n`, so the provider returns one choice; a chunk with
  several choices, or a choice index other than 0, is a protocol
  error.
- **Messages:** ordered system, user, assistant, and tool messages
  are preserved. Assistant text and tool calls travel together;
  tool results keep their call correlation. A failed tool result is
  rendered as explicitly failed content in its tool message
  (`Tool call failed: <code>: <message>`), never a fabricated
  success.
- **Tools:** function tools only. The tool name, description, and
  JSON Schema parameters pass through; an empty schema is omitted.
  The call identity is scoped to its model response: the wire call
  ID is the `CallID` within the response.
- **Streaming:** incremental text arrives as `text_delta` events.
  Tool-call arguments arrive as fragments, resolved per wire index,
  so interleaved calls keep their arguments separate. One
  `tool_call_start` is emitted per call, before its arguments. A
  refusal delta is surfaced as text, so the response is not silently
  emptied.
- **Finish reasons:** `stop`, `tool_calls`, `length`, and
  `content_filter` map to the model contract. `length` and
  `content_filter` are unsuccessful completions that fail the Run.
  Any other reason is a protocol error.
- **Usage:** reported on the completed event only, once. Field
  presence is tracked: a count that is absent, `null`, or wrongly
  typed is not reported, which is distinct from an explicitly
  reported zero. The trailing usage frame (empty choices, usage
  populated) is collected before completion; if no usage is ever
  reported, the completed event carries `nil`. The total is used
  only when the provider reported it and is never derived from
  input and output.

## Completion rule

Exactly one `completed` event is emitted, only after **both** a
valid finish observation **and** the actual terminal `[DONE]`
marker have been seen, with any trailing usage frame collected
first. The marker is recognized as the complete event
(`[DONE]`, not a substring or prefix match); marker-like text is
not the marker, and an unterminated frame does not count.

A clean end of the stream without the marker is premature
termination, even after a finish reason was observed: the stream
ends with `io.EOF`, which the engine classifies as a protocol
error. A transport error stays an error, and cancellation takes
precedence.

## Errors

| Condition | Adapter signal | Engine classification |
| --- | --- | --- |
| Transport failure, provider HTTP rejection, in-band provider stream error | ordinary error (provider messages are not forwarded) | `model_error` |
| Malformed chunk, inconsistent tool-call identity or index, unknown finish reason, invalid terminal framing, negative usage | error matching `model.ErrProtocol` | `protocol_error` |
| Clean end without `[DONE]` | `io.EOF` | `protocol_error` |
| Non-empty `FailureNotices`, empty `ModelRef` | rejected before any provider request | `model_error` |
| Context cancelled or invocation timed out | context error | context outcome wins |

The adapter's own error text is diagnostic only: the engine maps
Stream and Next errors to fixed safe messages and discards the
adapter's text. A direct caller can inspect the adapter error
itself.

## Limitations

- **Failure notices are fail-closed.** Chat Completions has no
  compliant representation for kernel-origin failure notices, so a
  request carrying any is rejected before any provider request is
  made, with `ErrFailureNotices`. Sessions with published failure
  notices cannot continue through this adapter until a compliant
  representation is agreed. This is not a silent dropping policy.
  Note that the default failure history policy (`Isolate`) publishes
  no notice at all, so a failed Run does not block the next Run
  unless the agent opts into `Retain`.
- **Single choice, function tools only.** Multiple choices,
  non-function tool types, audio deltas, and the deprecated
  `function_call` delta are rejected as protocol errors.
- **No retries.** A failed invocation is reported once; the host
  decides whether to retry at the Run level.
- **Resource bounds.** The SDK decoder bounds one SSE line
  (about 32 MiB). One tool call's accumulated arguments are bounded
  at 1 MiB, matching the engine's parameter limit; larger arguments
  fail the invocation as an ordinary error.
- **No compatibility claim for untested providers.** The adapter
  is verified against deterministic local fixtures, not against
  every OpenAI-compatible endpoint. A provider that deviates from
  the Chat Completions streaming contract (missing `[DONE]`,
  non-standard finish reasons, unexpected choices) fails the
  invocation instead of being silently accepted.

## Tests

The default suite needs no credentials and no network:

```sh
go test ./adapters/openai/ ./tests/integration/openai/
```

`adapters/openai/` holds the unit and fixture tests (request
mapping, streaming normalization, usage presence, failure
notices, cancellation, close, error classification).
`tests/integration/openai/` drives the real adapter through the
public Kernel (`NewKernel` / `Start` / `Wait`) against a local
test server: a text Run, a tool round trip, a malformed stream
failing the Run, and a retained failure notice blocking the next
Run.

## Live verification

Live verification is optional and is never part of the default
suite. To check against a real endpoint, build a `Model` with
your own API key and base URL, start a Run through the public
Kernel, and observe the completed Run. Credentials are supplied
by the operator and are never committed. Report live results
separately from the deterministic suite; a live check that was
not run is reported as not run, not as passed.
