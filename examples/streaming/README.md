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

Representative transcript, captured from a run of the real binary
against a local scripted endpoint (not a live provider):

```text
Axiom streaming. One Run; live events are provisional, the final answer comes from Wait.
[live] run.started
[live] model.started step-1
[live] model.completed step-1
[live] message.completed msg-2 (tool call: calculator call_demo_0)
[live] tool.started step-2 call_demo_0
[live] tool.completed step-2 call_demo_0
[live] model.started step-3
[live] message.delta msg-4 "12 + 30 = "
[live] message.delta msg-4 "42."
[live] model.completed step-3
[live] message.completed msg-4 "12 + 30 = 42."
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
- Every live line carries the correlation IDs the event already
  has: a `message.delta` shares the preassigned MessageID of its
  later `message.completed`, model and tool lines carry the
  StepID, and the announcement carries call IDs alongside tool
  names. The same wire CallID may legally recur in a later model
  invocation, so correlate fragments by MessageID and repeated
  calls by StepID, not by CallID alone.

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
  observe the terminal result. That is the public `Wait`
  contract. This host is one-shot: if its `Wait` returns an
  error, the host reports the error and exits; the deferred
  lifetime-context cancellation then asks the Run to stop, and
  no later `Wait` happens in this host. Cancellation is
  cooperative — a request, not evidence the Run reached a
  terminal state — so the host never claims the Run is known
  terminal or that it leaves it running.

Ending observation — cancelling the observation context,
explicitly closing the stream, or overflowing the bounded event
buffer — is never represented as Run cancellation. The host
reports it (`observation ended: ...`) and still consults `Wait`.
`Cancel` is called only when host policy intends to cancel the
Run; this example has no such policy and never calls it. The Run
is bounded by its own timeout instead.

Ending observation and detaching are not the same thing.
Cancelling the observation context only cancels one `Next` read:
queued events stay queued and the stream stays usable. The host
permanently abandons observation, so once observation ends it
detaches explicitly with `Close`, which discards buffered
events; without it, events would keep accumulating in the
bounded buffer while the host waits. `Close` is idempotent
after EOF, close, or overflow, and never cancels or pauses the
Run.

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

## Live verification

A live run against DeepSeek (`https://api.deepseek.com`, model
`deepseek-chat`, default prompt `What is 12 + 30?`) was performed
for PR #43 with a temporary key supplied for the check. The first
attempt failed on the second model invocation, after the tool
round trip completed: the Run ended `model_error` and the host
honestly reported `Run failed: model_error` with no fabricated
`final:`. The cause of that failure was not established. The
identical request was retried once and passed, with the deltas
arriving incrementally as separate fragments before the
authoritative `final:` line. OpenAI itself was not live-verified.

The transcript below was captured verbatim from that passing
live run, with the binary at `fd6c48f8` — before the
correlation-ID format change. Its lines therefore do not show
the MessageID/StepID the current format adds; the
representative transcript above shows the current format.

```text
Axiom streaming. One Run; live events are provisional, the final answer comes from Wait.
[live] run.started
[live] model.started
[live] model.completed
[live] message.completed (tool call: calculator)
[live] tool.started call_00_Kn3ap1Ouq1J50Fd0JLWR1234
[live] tool.completed call_00_Kn3ap1Ouq1J50Fd0JLWR1234
[live] model.started
[live] message.delta "12"
[live] message.delta " +"
[live] message.delta " "
[live] message.delta "30"
[live] message.delta " ="
[live] message.delta " "
[live] message.delta "42"
[live] model.completed
[live] message.completed "12 + 30 = 42"
[live] run.completed
final: 12 + 30 = 42
```

## Limitations

- No persistence: each process run is one Run backed by the
  in-memory store; nothing is kept across restarts.
- No multi-turn conversation: one prompt, one Run. Multi-turn
  use is the subject of the separate Chat example.
- Token usage is requested from the provider by default but not
  printed by this example.
- Live verification against a real provider is optional and is
  not part of the default test suite; see [Live
  verification](#live-verification) for the DeepSeek run
  reported for PR #43. OpenAI itself was not live-verified.

## Source

[main.go](main.go) contains the runnable host, its configuration
and the calculator tool. [main_test.go](main_test.go) drives the
real adapter, the public Kernel and the example's output against
a local fixture server: a gate proving a delta line is written
before the invocation completes, incremental deltas and event
correlation (including an intermediate text + tool call round),
observation cancellation and closure while the Run is still
active, stream overflow, the failed-Run path, and the wait-expiry
shutdown. See the
[adapter profile](../../adapters/openai/README.md) and
[execution specification](../../docs/spec.md) for details.
