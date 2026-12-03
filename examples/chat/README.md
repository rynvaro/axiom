# Chat example

[Axiom](../../README.md)

An interactive multi-turn example using the public Kernel API: a
small terminal host composes the real OpenAI-compatible adapter
with the Kernel, starts one Run per user turn in a single Session,
and prints the committed final answer (or the terminal failure)
of each turn. Committed history is assembled by the Kernel; the
host keeps no transcript and implements no Agent Loop of its own.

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
| `OPENAI_MODEL` | Required. The model reference, frozen into each Run as `ModelRef`. An empty or whitespace-only value is rejected before any provider request is made. |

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
OPENAI_MODEL=gpt-4o-mini go run ./examples/chat
```

Type one message per line. `exit` or `quit`, Ctrl-D, or Ctrl-C at
the prompt ends the session.

## Output

Representative transcript from a run of the real binary against
a local scripted endpoint (not a live provider):

```text
Axiom chat. Type a message per line; 'exit' or Ctrl-D ends the session. Ctrl-C during a run cancels it.
You: Assistant: 12 + 30 = 42. [used the calculator]
You: Assistant: You're welcome.
You: Bye.
```

The `[used the calculator]` note counts successful calculator
executions from the committed Run snapshot; a rejected tool call
that never ran the executor is not counted. Tool arguments are
never rendered as assistant text.

## Interruption and failure behavior

- Ctrl-C during a Run cancels it through the public `Cancel`;
  the turn ends with the Run's terminal result
  (`Run cancelled.`) and the loop returns to the prompt.
  Repeated Ctrl-C during the same Run only re-requests
  cancellation (Cancel is idempotent) and never exits the loop.
- Ctrl-C at the prompt, `exit` or `quit`, or Ctrl-D (EOF) ends
  the session. EOF during a Run does not interrupt it: the turn
  completes first, and the loop exits when it reads again.
- A failed turn prints `Run failed: <code>: <message>` and never
  a fabricated answer. A nil `Wait` error does not imply success:
  the host checks the terminal Run status and final message
  before printing an answer. A terminal Run failure (failed or
  cancelled) ends the turn and the loop returns to the prompt:
  no Run owns the Session afterwards.
- If waiting for a Run's terminal result is interrupted — the
  wait ends before the terminal result is observed — the host
  requests cancellation of the Run and stops the loop instead of
  starting another turn: the prior Run may still own the
  Session, so a further turn is not safe. The same applies when
  the host's parent context ends while waiting at the prompt:
  the loop stops and reports the context error. The host checks
  parent cancellation deterministically before each prompt and
  on input receipt, so an ended host never starts another turn
  or reports EOF as a clean exit.
- A failed input read (or a line over the 1 MiB bound) is an
  error, not a clean end of input: the loop stops and reports
  it instead of printing `Bye.` and exiting successfully.
- Failed turns publish nothing under the default `Isolate`
  failure-history policy, so the next turn starts clean. The
  adapter rejects published `FailureNotices` before any provider
  request is made; the host never drops notices or silently
  changes this policy.
- Each process run is one session backed by the in-memory store:
  history does not persist across restarts, and sessions never
  share history implicitly.

## Limitations

- No live event display: each turn prints only its committed
  final answer. Incremental output is the subject of the separate
  Streaming example.
- No persistence, no multi-session switching inside one process,
  no memory or retrieval: history is the Kernel's committed
  Session history, bounded only by the Run limits.
- Token usage is requested from the provider by default but not
  printed by this example.
- Live verification against a real provider is optional and is
  not part of the default test suite. A live run against
  DeepSeek was reported in PR #42 (three turns: a calculator
  turn, a follow-up using the committed history, and a plain
  turn); OpenAI itself was not live-verified. The DeepSeek smoke
  check reported in PR #38 covered the adapter's text streaming
  and a calculator tool round trip, not this example.

## Source

[main.go](main.go) contains the runnable host, its configuration
and the calculator tool. [main_test.go](main_test.go) drives the
real adapter, the public Kernel and the example's turn logic
against a local fixture server: history assembly, the tool round
trip, failure isolation, independent sessions, cancellation, and
the interactive loop. See the
[adapter profile](../../adapters/openai/README.md) and
[execution specification](../../docs/spec.md) for details.
