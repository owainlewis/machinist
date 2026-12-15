# Machinist engineering principles

## Scope

- Keep one observable outcome, its tests and its documentation in one reversible change. Split when outcomes can ship independently or risks need separate review.
- Preserve public CLI flags, HTTP and MCP contracts and configuration formats unless the task explicitly changes them.
- A new operator should reach a first PR from the documented setup alone. When setup changes, update the examples and CLI help together. Errors should name the failure, its cause and the next action.

## Design

- Accept local duplication until the shared behavior is clear. A single-implementation interface should protect a real boundary or enable isolated testing.
- Add configuration only when a second behavior is needed. Justify new dependencies against the standard library and existing packages.
- Split files along domain boundaries. Avoid pass-through wrappers that only shorten a file.
- Fail closed on auth, role checks, sandbox isolation, merge decisions, and missing or invalid review, gate, or checkpoint data.
- Keep SQLite and PostgreSQL behavior equivalent. Keep queries indexed and transactions short. Target live updates within about a second without increasing polling load.

## Verification

- Reproduce each bug with a regression test that fails without the fix. Test observable transitions, including retries and recovery, even when the happy path already has coverage.
- Use temporary directories and local fakes. Tests must be deterministic and race-clean on Linux and macOS, with no live GitHub, Linear or model calls.
- Support performance claims with comparable before and after measurements. Reject unmeasured optimizations that make the code harder to follow.
