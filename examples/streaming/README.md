# Streaming example

[Axiom](../../README.md)

A focused single-Run example using the public Kernel API: a small
host composes the real OpenAI-compatible adapter with the Kernel,
starts one bounded Run, consumes its live events incrementally
while the Run is in flight, and then reports the authoritative
terminal result from `Wait`. Live text is provisional; only the
`Wait` result is the final answer.

## Configuration

The host reads its configuration from the environment and passes
it explicitly to the adapter and the Kernel. The adapter itself
never reads ambient SDK environment variables, so nothing outside
these three variables contributes authentication, endpoints, or
model selection to a request.

| Variable | Meaning |
| --- | --- |
| `OPENAI_BASE_URL` | Chat Completions endpoint. Empty selects the OpenAI default (`https://api.openai.com/v1`). A path prefix is preserved: `https://example.invalid/v1` reaches `https://example.invalid/v1/chat/completions`. |
| `OPENAI_API_KEY` | Bearer token sent as the `Authorization` header. Empty sends no header, which suits local endpoints without authentication. Never hardcode a key; the example never logs it. |
| `OPENAI_MODEL` | Required. The model reference, frozen into the Run as `ModelRef`. An empty or whitespace-only value is rejected before any provider request is made. |

Only endpoints conforming to the supported profile can be
configured; the example does not claim every OpenAI-compatible
endpoint works. The host leaves the adapter's default of
requesting streamed usage; the `DisableUsage` opt-out is
documented in the [adapter profile](../../adapters/openai/README.md),
which also defines the supported protocol, resource limits, and
error behavior the example relies on.

## Run

Requires Go 1.26 or later. Clone the repository and run from its
root. First-time toolchain and dependency downloads may require
network access.

```sh
git clone https://github.com/rynvaro/axiom.git
cd axiom
export OPENAI_API_KEY="sk-..."   # required by endpoints that authenticate; never commit it
OPENAI_MODEL=gpt-4o-mini go run ./examples/streaming
```

The Run prompt defaults to `What is 12 + 30?` and may be
overridden with one positional argument:

```sh
OPENAI_MODEL=gpt-4o-mini go run ./examples/streaming "What is 7 + 8?"
```

## Output

Representative transcript from a run of the real binary against
a local scripted endpoint (not a live provider):

```text
Axiom streaming. One Run; live events are provisional, the final answer comes from Wait.
[live] run.started
[live] model.started
[live] model.completed
[live] message.completed (tool call: calculator)
[live] tool.started call_demo_0
[live] tool.completed call_demo_0
[live] model.started
[live] message.delta "12 + 30 = "
[live] message.delta "42."
[live] model.completed
[live] message.completed "12 + 30 = 42."
[live] run.completed
final: 12 + 30 = 42.
```

Each `[live]` line is one event delivered by `Next` while the
Run was in flight. The two `message.delta` lines are the answer
arriving in fragments, before the invocation completed. The
`final:` line is printed only after `Wait` returns the terminal
result.

## Provisional versus authoritative

- Live text is provisional. A `message.delta` is a fragment of
  the message being assembled in the current model round; it
  shares the preassigned ID of the later `message.completed`,
  but it is not a committed message. Text may also belong to an
  intermediate invocation (for example, text emitted before a
  tool call in the same round). Never present live text as the
  answer.
- The `final:` line comes from `Wait`, never from observation.
  A nil `Wait` error does not imply success: the host checks the
  terminal Run status and final message before printing an
  answer. A failed Run prints `Run failed: <code>: <message>`
  and never a fabricated answer.
- Tool arguments are never rendered as assistant text. The live
  output names the tool and its call ID; the arguments stay in
  the committed snapshot.

## The three contexts

The host keeps three contexts distinct:

- The Run (lifetime) context bounds the Run itself. It is the
  context passed to `Start`; ending it cancels the Run. The Run
  also has its own timeout.
- The observation context is passed to `Next`. Ending it stops
  observation with a context error; the Run continues, and `Wait`
  stays independently usable afterwards to obtain the
  authoritative result.
- The wait context bounds the final `Wait`. Ending it interrupts
  the wait only; the Run continues, and a later `Wait` can still
  observe the terminal result.

Ending observation — cancelling the observation context,
explicitly closing the stream, or overflowing the bounded event
buffer — is never represented as Run cancellation. The host
reports it (`observation ended: ...`) and still consults `Wait`.
`Cancel` is called only when host policy intends to cancel the
Run; this example has no such policy and never calls it. The Run
is bounded by its own timeout instead.

## Stream limits

- The live stream is bounded (256 events) and serves a single
  consumer. A slow consumer is detached by overflow; buffered
  events are discarded, the Run continues, and `Wait` remains
  authoritative.
- There is no replay: events delivered once are not delivered
  again, and events emitted while the consumer is detached are
  lost to observation. The committed snapshot (`GetRun`) and
  `Wait` are the authoritative sources after the fact.
- `model.Stream.Next` (the provider-invocation port) is not the
  public observation interface: the host consumes only
  `handle.Events().Next`, and never reads the adapter stream
  directly.

## Limitations

- No persistence: each process run is one Run backed by the
  in-memory store; nothing is kept across restarts.
- No multi-turn conversation: one prompt, one Run. Multi-turn
  use is the subject of the separate Chat example.
- Token usage is requested from the provider by default but not
  printed by this example.
- Live verification against a real provider is optional and is
  not part of the default test suite. No live run of this
  example has been reported. The DeepSeek smoke check reported
  in PR #38 covered the adapter's text streaming and a
  calculator tool round trip, not this example; OpenAI itself
  was not live-verified.

## Source

[main.go](main.go) contains the runnable host, its configuration
and the calculator tool. [main_test.go](main_test.go) drives the
real adapter, the public Kernel and the example's output against
a local fixture server: a gate proving a delta reaches the
consumer before the invocation completes, incremental deltas and
event correlation, observation cancellation and closure, stream
overflow, and the failed-Run path. See the
[adapter profile](../../adapters/openai/README.md) and
[execution specification](../../docs/spec.md) for details.
