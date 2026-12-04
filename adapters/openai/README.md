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
  `http` or `https` URL with a host; a URL carrying user info, a
  query, or a fragment is ambiguous and is rejected. `New` rejects
  anything else, and validation errors never echo the URL.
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

The client is built from exactly the agreed configuration: the
SDK's environment defaults (`OPENAI_API_KEY`, `OPENAI_ADMIN_KEY`,
`OPENAI_ORG_ID`, `OPENAI_PROJECT_ID`, `OPENAI_WEBHOOK_SECRET`,
`OPENAI_BASE_URL`, `OPENAI_CUSTOM_HEADERS`) are never read, so
nothing outside `Config` contributes authentication or headers to
a request. There is no public SDK opt-out for that behavior, so
the adapter never calls the SDK's `NewClient`.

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
- **Failure notices:** retained failure notices are rendered as a
  labeled, JSON-escaped annotation appended to the current user
  message (the first user message of the current Run), after a
  blank line: a fixed label line, one compact JSON array with one
  record per notice in publication order (`session_id`, `run_id`,
  `status`, `code`, `message`, `after_message_id`,
  `incomplete_tool_batch`), and a fixed warning line when a notice
  reports an incomplete tool batch. The original utterance is
  preserved verbatim and no new message is created. Notices are
  validated before encoding (valid UTF-8, complete same-session
  prior RunRef, `failed`/`cancelled` status, recognized error
  code, failure identity, anchor resolvable against the request
  history); anything unrepresentable is rejected with
  `ErrFailureNotices` before any provider request is made. The
  encoded annotation is bounded at 64 KiB. The user role can
  contain instructions, so the label and encoding are a
  representational distinction, not a security guarantee: the
  encoding does not prevent prompt injection and does not validate
  secret safety.
- **Tools:** function tools only. The tool name, description, and
  JSON Schema parameters pass through; an empty schema is omitted.
  Schema numbers are preserved exactly: a value such as
  `9007199254740993` reaches the provider as the same literal, not
  rounded through `float64` or quoted as a string. The call
  identity is scoped to its model response: the wire call ID is
  the `CallID` within the response.
- **Streaming:** incremental text arrives as `text_delta` events.
  Tool-call arguments arrive as fragments, resolved per wire index,
  so interleaved calls keep their arguments separate. One
  `tool_call_start` is emitted per call, before its arguments. The
  wire tool-call index is mapped to the invocation-local `Ordinal`
  on that event: arrival order is preserved (no reorder buffer, no
  ascending-arrival requirement), and the Kernel derives execution
  order from `Ordinal` at completion, so a gap in the indices is
  forwarded and fails there as a protocol error. A refusal delta is
  surfaced as text, so the response is not silently emptied.
- **Wire validation:** fields the adapter consumes are strictly
  validated from their raw JSON text before use. Required indices
  must be present JSON integers; content, refusal, call IDs, names,
  and argument fragments must be strings when present; usage counts
  must be non-negative JSON integers. Audio and `function_call`
  deltas are rejected. The SDK's decoded values coerce malformed
  wire data, so a present-but-malformed field is a protocol error,
  not a silently dropped value.
- **Finish reasons:** `stop`, `tool_calls`, `length`, and
  `content_filter` map to the model contract. `length` and
  `content_filter` are unsuccessful completions that fail the Run.
  Any other reason is a protocol error.
- **Usage:** reported on the completed event only, once. Field
  presence is tracked: a count that is absent or `null` is not
  reported (unknown), which is distinct from an explicitly
  reported zero, while a present count with the wrong shape is a
  protocol error. The trailing usage frame (empty choices, usage
  populated) is collected before completion; if no usage is ever
  reported, the completed event carries `nil`. The total is used
  only when the provider reported it and is never derived from
  input and output. When several usage frames arrive, a later frame
  may repeat identical values or add fields not yet reported; a
  different value for an already-reported field is a protocol
  error, so a prior frame is never silently replaced by a
  conflicting or partial report. The completed event owns its
  usage: the stream retains no alias to the Usage it returns.
- **Cancellation:** each invocation owns a cancellable context. A
  `Next` call honors a context distinct from the invocation
  context: cancelling a `Next` read aborts the provider request,
  and a cancelled read is terminal — no queued event is returned
  afterwards and the stream never replays. Both contexts are
  checked whenever `Next` could return data or start a read —
  draining queued events, before blocking, and after the read
  returns — so cancellation wins over queued events, transport
  errors, protocol errors, and a clean decoder end. Any terminal
  failure cancels the invocation and releases the provider
  request. `Close` cancels and releases the request; it is
  idempotent and unblocks a blocked `Next`.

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
| Malformed chunk, present-but-malformed consumed field, inconsistent tool-call identity or index, unknown finish reason, invalid terminal framing, negative usage, conflicting usage reports | error matching `model.ErrProtocol` | `protocol_error` |
| Clean end without `[DONE]` | `io.EOF` | `protocol_error` |
| Response body beyond 16 MiB (error or SSE body), more than 64 tool calls in one invocation | adapter-local limit error (ordinary error, distinct from `model.ErrProtocol`) | `model_error` |
| `FailureNotices` that cannot be represented (no current user message, failed validation, encoded annotation over 64 KiB) | rejected before any provider request (`ErrFailureNotices`) | `model_error` |
| Empty `ModelRef` | rejected before any provider request | `model_error` |
| Context cancelled or invocation timed out | context error | context outcome wins |

The adapter's own error text is diagnostic only: the engine maps
Stream and Next errors to fixed safe messages and discards the
adapter's text. A direct caller can inspect the adapter error
itself. Transport errors never expose the request URL or
transport diagnostics, and no error carries credentials or raw
provider payloads.

## Limitations

- **Failure notices are annotated, not dropped.** Retained
  failure notices reach the model as a labeled, JSON-escaped
  annotation on the current user message (see above), not as a
  new message and not as user input. A request whose notices
  cannot be represented is rejected before any provider request
  is made, with `ErrFailureNotices`. This is not a silent
  dropping policy. Note that the default failure history policy
  (`Isolate`) publishes no notice at all, so a failed Run does
  not block the next Run unless the agent opts into `Retain`.
- **Single choice, function tools only.** Multiple choices,
  non-function tool types, audio deltas, and the deprecated
  `function_call` delta are rejected as protocol errors.
- **No retries.** A failed invocation is reported once; the host
  decides whether to retry at the Run level.
- **Resource bounds.** Total response body per invocation is
  bounded at 16 MiB, enforced by SDK response middleware before
  the SDK reads the body, so the single budget covers error bodies
  as well as SSE bodies: the SDK decoder bounds one SSE line
  (about 32 MiB), but a single SSE event may span arbitrarily many
  lines and a stream arbitrarily many events, so the line bound
  alone cannot bound an invocation. Exceeding the budget fails the
  invocation with an explicit limit error, not a fabricated clean
  EOF. One tool call's accumulated arguments are bounded at 1 MiB,
  matching the engine's parameter limit; only the accumulated byte
  count is retained (the engine assembles the text), and larger
  arguments fail the invocation as an ordinary error. At most 64
  tool calls are accepted per invocation. The cumulative and
  per-call limits are independent: 64 calls of 1 MiB of arguments
  each would be 64 MiB, so a response that hits every per-call
  maximum is rejected by the cumulative bound first. These are
  adapter-local limits; they are not the Kernel's tool-rejection
  or Run-limit semantics.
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
mapping, exact schema numbers, streaming normalization, strict
wire validation, usage presence and merge, completed Usage
ownership, failure notices, independent `Next` cancellation,
cancellation at queued and decoder-end boundaries, close, resource
limits including the error-body budget, environment isolation,
error classification).
`tests/integration/openai/` drives the real adapter through the
public Kernel (`NewKernel` / `Start` / `Wait`) against a local
test server: a text Run, a tool round trip, reversed tool-call
announcements proving declared execution order and the subsequent
request history, an ordinal gap failing the Run with no tool
execution, a malformed stream failing the Run, and a retained
failure notice annotated on the next Run's user message.

## Live verification

Live verification is optional and is never part of the default
suite. To check against a real endpoint, build a `Model` with
your own API key and base URL, start a Run through the public
Kernel, and observe the completed Run. Credentials are supplied
by the operator and are never committed. Report live results
separately from the deterministic suite; a live check that was
not run is reported as not run, not as passed.
