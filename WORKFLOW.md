# Machinist Delivery Workflow

Follow these steps for manual or interactive code changes in Machinist. Headless factory pipelines handle these steps in code.

1. **Branch and implement:** Branch from `origin/main` (`feat/...`, `fix/...`, or `rsi/...`). Keep changes minimal, add tests, and keep SQLite and PostgreSQL behavior aligned in `internal/tickets` and `internal/controlplane`.
2. **Run `just check`:** Run `just check` until it exits 0. If you edit `internal/controlplane/web/`, rebuild and commit `internal/controlplane/web/dist`. After committing, verify `git status --porcelain --untracked-files=all -- internal/controlplane/web/dist` prints nothing. Never weaken tests or gates to get green.
3. **Verify visual changes:** For UI or site changes, check the affected view and browser console on desktop and mobile. Use `just local` for the control plane. Include desktop and mobile screenshots or video in the PR description using PR attachments or links outside git. Redact private data. If a headless run cannot verify the change, record `Not verified:` and add the missing evidence before merge.
4. **Fresh read-only review:** Commit your changes, then run one fresh read-only reviewer (subagent or separate CLI) on `git diff origin/main...HEAD` using the [code-review skill](.agents/skills/code-review/SKILL.md) plus `AGENTS.md`, `PRINCIPLES.md`, and `SECURITY.md` with no author context. Fix confirmed P1/P2 bugs and re-run `just check`.
5. **Open a PR:** Push the branch and open a ready-for-review PR with a Conventional Commit title using [.github/PULL_REQUEST_TEMPLATE.md](.github/PULL_REQUEST_TEMPLATE.md).
6. **Watch CI and merge:** For your own ready PRs, follow the standing authorization in [AGENTS.md](AGENTS.md) unless the user requests a hold. Watch required checks (`gh pr checks --watch`), address review feedback and resolve threads. Require `Linux checks`, `macOS checks`, `PostgreSQL 16 tests`, and `check`. Once required checks and reviews pass on the reviewed head, squash-merge with `gh pr merge <number> --squash --match-head-commit <reviewed-sha>` and verify the merge. Never force-push shared history. Never push directly to `main`, bypass branch protection, or infer production deploy authority from merge authority.

Pin workflow actions to full commit SHAs with version comments. Keep credentials, private repository data, local `.machinist/` state and personal paths out of logs, tests, fixtures and commits.

## Verify one critical journey: merge decisions and history

Use `just verify-merge-journey` before expanding work on job or gate behavior. It reuses the existing end-to-end and UI tests, rather than adding another test suite. Run `npm ci` in `internal/controlplane/web` first if its locked dependencies are not installed.

| Fixture | Expected runtime and visible result |
| --- | --- |
| Eligible low-risk job, checks pass | Real local runner finishes; fake GitHub confirms one merge. Jobs shows Done; detail shows Approved / Low, the actual reason, merged PR and attempt history. |
| High-risk job | No fake merge; PR stays open. Jobs shows Needs you; detail shows Human review / High, reason and held merge step. |
| Approved gate, CI fails | No fake merge; job fails, even if the runner's steps passed. The Failed filter opens bounded history; the original job shows failure reason and attempt history. |

The Go tests launch a disposable loopback control plane and runner, local Git remote, fake model and GitHub commands, and clean up after each test. No production configuration, credentials, external jobs or model spend are needed. If OS process inspection is blocked (for example `/bin/ps` denied by a sandbox), report the environment blocker; don't weaken runner cleanup or mark the journey passed.

The UI tests assert DOM behavior, not browser layout. For a visual change, use a fresh isolated real browser with a disposable synthetic fixture (reuse `internal/e2e/startWith` from the test package or an equivalent local fixture, never the installed or staging instance). Open Jobs, select the matching card or Failed filter, follow its job link, and assert the state, gate decision/risk/reason, exact job ID, PR state and History. Check desktop and mobile, no page errors or document overflow. Capture the views and close the browser/fixture. Report model and GitHub effects as simulated, and attach verified screenshots only outside Git. Keep `just check` and independent review before delivery.
