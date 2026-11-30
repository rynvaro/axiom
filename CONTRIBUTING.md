# Contributing to Axiom

[简体中文](docs/zh-CN/contributing.md) · [Home](README.md)

Axiom is an independent execution kernel. We welcome small, reviewed contributions from humans and AI-assisted developers. English is the canonical design language.

## Before you start

Read [architecture](docs/architecture.md), [execution specification](docs/spec.md), [roadmap](docs/roadmap.md) and [AGENTS.md](AGENTS.md). The specification describes proposed behavior, not a shipped API. Check the existing issues and dependencies. Follow the [accepted Go engineering decision](docs/decisions/0001-go.md). Implementation must be authorized by the maintainer and respect issue dependencies.

For a bug or small change, open or claim an issue with reproducible behavior and a bounded scope. For a new public contract or architectural change, open a design discussion first, propose alternatives and obtain maintainer agreement before implementation. Keep business-specific features and concrete integrations outside the kernel.

## Workflow

1. Pick an unclaimed, unblocked issue. Comment that you intend to work on it and wait for coordination when ownership is unclear. The maintainer can assign it.
2. Fork if you do not have write access, or create a feature branch from the latest main (e.g. `feat/issue-12-event-stream`). Use a separate worktree when multiple agents share one local checkout.
3. Implement only the agreed scope. Write deterministic tests and update documentation when behavior changes. Do not introduce network-dependent unit tests, API keys or production credentials.
4. Run the repository's formatter, linter and tests once they exist. Report actual commands and results; explicitly state anything not run.
5. Open a PR against main. Link the issue; use `Closes #N` only if the entire issue is resolved. Summarize design decisions, compatibility, test evidence and limitations. Request review.
6. Address review feedback in the same PR. The maintainer decides whether to merge after review and applicable CI checks. Do not self-merge or push implementation directly to main unless explicitly authorized.

When parallel work touches the same contract, coordinate through the issue and land the shared contract first. Do not rely on a chat transcript as the sole source of a design decision.

## AI-assisted contributions

Use the same workflow as any contributor. Read AGENTS.md, the linked specification and the assigned issue. Disclose material AI assistance in the PR, verify generated changes, and take responsibility for correctness, security and licensing. Never fabricate test results or claim features that have not been implemented. Do not paste private information, secrets or unauthorized third-party code into the project or an AI service.

## Licensing

Contributions intentionally submitted for inclusion are under the repository's Apache-2.0 license, subject to its terms (including Section 5), unless explicitly agreed otherwise. You must have the right to submit them. Preserve applicable copyright, license and attribution notices for third-party material. Do not add incompatible dependencies or material of unclear provenance. A separate CLA or DCO is not required by the current project workflow.

## Review priorities

Kernel boundaries, deterministic tests, state invariants, cancellation, streaming, error paths, security, public API compatibility and accurate documentation. Favor a small complete mechanism over speculative abstractions.
