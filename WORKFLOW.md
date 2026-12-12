# Machinist Delivery Workflow

Follow these steps for manual or interactive code changes in Machinist. Headless factory pipelines handle these steps in code.

1. **Branch and implement:** Branch from `origin/main` (`feat/...`, `fix/...`, or `rsi/...`). Keep changes minimal, add tests, and keep SQLite and PostgreSQL behavior aligned in `internal/tickets` and `internal/controlplane`.
2. **Run `just check`:** Run `just check` until it exits 0. If you edit `internal/controlplane/web/`, rebuild and commit `internal/controlplane/web/dist`. After committing, verify `git status --porcelain --untracked-files=all -- internal/controlplane/web/dist` prints nothing. Never weaken tests or gates to get green.
3. **Verify visual changes:** For UI or site changes, check the affected view and browser console on desktop and mobile. Use `just local` for the control plane. Include desktop and mobile screenshots or video in the PR description using PR attachments or links outside git. Redact private data. If a headless run cannot verify the change, record `Not verified:` and add the missing evidence before merge.
4. **Fresh read-only review:** Commit your changes, then run one fresh read-only reviewer (subagent or separate CLI) on `git diff origin/main...HEAD` using the [code-review skill](.agents/skills/code-review/SKILL.md) plus `AGENTS.md`, `PRINCIPLES.md`, and `SECURITY.md` with no author context. Fix confirmed P1/P2 bugs and re-run `just check`.
5. **Open a PR:** Push the branch and open a ready-for-review PR with a Conventional Commit title using [.github/PULL_REQUEST_TEMPLATE.md](.github/PULL_REQUEST_TEMPLATE.md).
6. **Watch CI and merge:** Wait for required checks (`gh pr checks --watch`), resolve review threads, and merge only with explicit authorization. Require Linux checks, macOS checks, PostgreSQL 16 tests and check. Never force-push shared history. Never push directly to `main`, bypass branch protection, or infer production deploy authority from merge authority.

Pin workflow actions to full commit SHAs with version comments. Keep credentials, private repository data, local `.machinist/` state and personal paths out of logs, tests, fixtures and commits.
