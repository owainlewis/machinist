# 0001: The fork is a one-way downstream consumer of upstream

## Context & Decision

`cachemoney/machinist` is a fork of `owainlewis/machinist` that carries fork-only features on top
of upstream history: the opencode agent harness, configurable kuberunner (runtimeClassName, Job
resources, workspace size), and CI tooling (mise Go pin, pre-commit hooks, harness parity test).

Decided 2026-12-29 in the grill-with-docs session: the fork tracks upstream **permanently and in
one direction only**. The fork will always sync changes from upstream, and new features are added
to the fork. Fork work is never contributed back upstream.

Alternatives considered:

- Upstream the fork features and run stock upstream `main` — rejected: the fork exists to carry
  its own harness and infrastructure work.
- Stop tracking upstream — rejected: the fork wants upstream's ongoing development (e.g.
  codex_sandbox, factory validation fixes) and would drift into an expensive rebase later.

## Consequences

- Upstream is a change feed. Every sync must import upstream commits and re-integrate the fork's
  features on top; semantic overlap between fork features and upstream changes (opencode harness
  vs. upstream harness/registry work) is the fork's alone to absorb. Syncs must be verified, not
  just merged.
- The fork's delivery pace is its own: no upstream review ever gates fork features.
- The cost of absorbing upstream grows with divergence and shrinks with frequent, disciplined
  syncs — sync early, sync often.
- Per-sync mechanics and ceremony: see ADR 0002 (merge commits through the full verification
  gate) and ADR 0003 (dist re-derived, never merged).
