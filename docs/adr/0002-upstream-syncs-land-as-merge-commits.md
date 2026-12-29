# 0002: Upstream syncs land as merge commits

The fork is a standing one-way consumer of upstream (ADR 0001): it will absorb upstream changes
indefinitely while carrying a growing stack of fork-only features. Each sync merges
`upstream/main` into `main` with a true merge commit — upstream SHAs and fork feature commits
never move — rather than rebasing the fork's features onto each new upstream tip.

## Considered Options

- **Merge commit (chosen):** sync #20 costs like sync #1; upstream bisects still work inside the
  fork; fork feature commits stay pinned, so branches and patches referencing them stay valid.
  WORKFLOW.md's "never force-push shared history" stays intact.
- **Rebase per sync:** linear history, but every sync rewrites the fork's published, growing
  feature stack and force-pushes `origin/main` — forbidden by WORKFLOW.md and corrosive to
  anything cloned off the fork.
- **Squash-import per sync:** destroys upstream SHAs, so every later sync gets progressively more
  expensive. Rejected outright.

## Consequences

- Sync PRs are merged with a merge commit, **not** squash — a deliberate, standing deviation from
  the WORKFLOW.md / AGENTS.md squash-merge rule, which exists for feature PRs, not history
  imports. Do not "fix" a sync PR by squashing it.
- Every sync passes the full verification gate: `just check` green, dist rebuilt from merged src
  (ADR 0003), a fresh read-only review of the merge diff scoped to the harness/factory overlap,
  and required CI checks.
