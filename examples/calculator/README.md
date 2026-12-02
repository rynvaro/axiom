# Calculator example

[简体中文](README.zh-CN.md) · [Axiom](../../README.md)

A minimal offline Run using the public Kernel API: the scripted model requests a calculator call, Axiom validates and executes the tool, then the model consumes the correlated result and streams its answer. No provider integration or API key is required.

## Run

Requires Go 1.26 or later. Clone the repository and run from its root. First-time toolchain and dependency downloads may require network access.

```sh
git clone https://github.com/rynvaro/axiom.git
cd axiom
go run ./examples/calculator
```

With the toolchain and dependencies available locally, verify offline execution:

```sh
GOPROXY=off go run ./examples/calculator
```

## Output

Representative output from the verified example (the Run ID varies):

```text
run 66a42751f4944637e44a45200e892196 started in session s1
[1] run.started
[2] model.started
[3] model.completed (scripted usage: 10 in, 5 out)
[4] message.completed "" (1 tool call)
[5] tool.started call-1
[6] tool.completed call-1
[7] model.started
[8] message.delta "12 + 30 = "
[9] message.delta "42."
[10] model.completed (scripted usage: 10 in, 5 out)
[11] message.completed "12 + 30 = 42."
[12] run.completed
final: 12 + 30 = 42.
scripted usage: 2 model invocations, 20 input tokens, 10 output tokens, 30 total tokens
```

Token counts are scripted data, not measured provider usage.

## Source

[main.go](main.go) contains the runnable program and its local model and tool adapters. [main_test.go](main_test.go) verifies result correlation. See the [public API usage](../../README.md#quick-start) and [execution specification](../../docs/spec.md) for details.
