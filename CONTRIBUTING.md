# Contributing to Axiom

[简体中文](docs/zh-CN/contributing.md) · [Home](README.md)

Axiom is an independent execution kernel. We welcome small, reviewed contributions from humans and AI-assisted developers. English is the canonical design language.

## Before you start

Read [architecture](docs/architecture.md), [execution specification](docs/spec.md), [roadmap](docs/roadmap.md) and [AGENTS.md](AGENTS.md). The specification describes proposed behavior, not a shipped API. Check the existing issues and dependencies. Follow the [accepted Go engineering decision](docs/decisions/0001-go.md). Implementation must be authorized by the maintainer and respect issue dependencies.

For a bug or small change, open or claim an issue with reproducible behavior and a bounded scope. For a new public contract or architectural change, open a design discussion first, propose alternatives and obtain maintainer agreement before implementation. Keep business-specific features and concrete integrations outside the kernel.

## Engineering principles

Axiom is a production-oriented execution kernel, not a demo or proof of concept. Early releases deliberately limit features, not the quality of the mechanisms they implement. Prioritize correctness, isolation, reliability, resource bounds, maintainability and real integration; explicitly document unsupported operational guarantees. This is a design standard, not a claim that the current version is production-ready.

**Eliminate complexity through design rather than adding code to manage complexity that could have been avoided.** Revisit identity, ownership, transaction boundaries and dependencies when they create unnecessary coordination, duplicated state or corrective branches. Prefer coherent root-cause corrections over accumulating patches; avoid speculative abstractions and unmeasured optimization. Explain the trade-offs in design reviews.

Keep components cohesive. Prefer component-prefixed implementation and test filenames within a Go package; split packages only when actual dependency boundaries justify it. See [AGENTS.md](AGENTS.md#engineering-principles).

## Coding conventions

Follow the coding conventions in [AGENTS.md](AGENTS.md). Use English for identifiers, comments, GoDoc, developer-facing errors/logs, and by default for commits, issues and PRs. Use idiomatic Go documentation and gofmt.

## Bilingual documentation

New proposals and ADRs default to English only unless the maintainer requests a translation. Existing bilingual pairs remain intact; accepted changes to the public contracts must still be reflected in both versions of the applicable specification.

For paired English and Simplified Chinese documents, follow [the bilingual documentation rules in AGENTS.md](AGENTS.md#bilingual-documentation). English is canonical, but Chinese must be a complete, semantically equivalent translation, including technical details, code, diagrams, decisions and acceptance criteria. Update both versions in the same PR. Explicitly identify translation lag and obtain maintainer approval for any exception before merge.

## Workflow

1. Pick an unclaimed, unblocked issue. Comment that you intend to work on it and wait for coordination when ownership is unclear. The maintainer can assign it.
2. Fork if you do not have write access, or create a feature branch from the latest main (e.g. `feat/issue-12-event-stream`). Use a separate worktree when multiple agents share one local checkout.
3. Implement only the agreed scope. Write deterministic tests and update documentation when behavior changes. Do not introduce network-dependent unit tests, API keys or production credentials.
4. Run the required local checks in ADR 0001 once code exists. Report actual commands, Go versions and results; explicitly state anything not run. GitHub Actions is not required; do not add its workflows.
5. Open a PR against main. Link the issue; use `Closes #N` only if the entire issue is resolved. Summarize design decisions, compatibility, test evidence and limitations. Request review.
6. Address review feedback in the same PR. The maintainer decides whether to merge after review and local verification evidence. All changes must go through a PR; do not push directly to main. Do not self-merge without maintainer authorization.

When parallel work touches the same contract, coordinate through the issue and land the shared contract first. Do not rely on a chat transcript as the sole source of a design decision.

## AI-assisted contributions

Use the same workflow as any contributor. Read AGENTS.md, the linked specification and the assigned issue. Disclose material AI assistance in the PR, verify generated changes, and take responsibility for correctness, security and licensing. Never fabricate test results or claim features that have not been implemented. Do not paste private information, secrets or unauthorized third-party code into the project or an AI service.

## Licensing

Contributions intentionally submitted for inclusion are under the repository's Apache-2.0 license, subject to its terms (including Section 5), unless explicitly agreed otherwise. You must have the right to submit them. Preserve applicable copyright, license and attribution notices for third-party material. Do not add incompatible dependencies or material of unclear provenance. A separate CLA or DCO is not required by the current project workflow.

## Review priorities

Kernel boundaries, deterministic tests, state invariants, cancellation, streaming, error paths, security, public API compatibility and accurate documentation. Favor a small complete mechanism over speculative abstractions.
