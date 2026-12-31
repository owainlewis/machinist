# Machinist Recursive Self-Improvement (RSI) Runbook

Use this runbook to run bounded, autonomous improvement work on `owainlewis/machinist`, either as a **scheduled 1-PR Machinist automation** (recommended for steady-state maintenance) or as a **bounded multi-PR goal sprint**.

Use the [self-improvement skill](.agents/skills/self-improvement/SKILL.md) for selection, verification and stopping rules. Every RSI change must follow [WORKFLOW.md](WORKFLOW.md), [PRINCIPLES.md](PRINCIPLES.md), [VISION.md](VISION.md), and [SECURITY.md](SECURITY.md).

## Mode 1: Scheduled 1-PR Machinist automation (recommended)

Use this mode for nightly or weekday scheduled runs inside Machinist:

1. Add [examples/pipelines/rsi-observe.yaml](examples/pipelines/rsi-observe.yaml) as `rsi-observe:` under `pipelines:` in `factory/factory.yaml` (or copy it to `factory/pipelines/rsi-observe.yaml` if using directory-based pipelines) and copy [examples/automations/rsi-nightly.md](examples/automations/rsi-nightly.md) into `factory/automations/rsi-nightly.md`, then run `machinist reload`.
   For existing installations, update the copied prompt to use `PRINCIPLES.md` and the self-improvement skill in place of numbered sections. Preserve local schedule settings and reload.
2. In this pipeline, `checkout` prepares `$MACHINIST_BRANCH` (`machinist/<job-id>`), `implement` stays on `$MACHINIST_BRANCH` and commits **one** improvement locally (or leaves zero commits and writes its audit summary to `$MACHINIST_DIR/result.md` when nothing clears the selection criteria), `review` and `revise` run a fresh read-only review pass, `publish` pushes and opens the PR, `label-rsi` applies the `RSI` label when it has `GH_TOKEN` (skipped on Docker), `merge-gate` evaluates risk locally without GitHub tokens, and `merge` runs with `MACHINIST_AUTO_MERGE=false` so every nightly PR waits for human review.
3. Rotate across the seven [improvement areas](.agents/skills/self-improvement/SKILL.md#improvement-areas).
4. On minimal headless runners that do not install `just` or a browser, run the check commands from `Justfile` directly and skip browser-requiring Web UI changes.

## Mode 2: Bounded multi-PR goal sprint (interactive or agent CLI)

Paste this prompt into an interactive autonomous goal session when running a dedicated improvement push outside Machinist's pipeline:

```text
Improve owainlewis/machinist across the seven pillars in .agents/skills/self-improvement/SKILL.md:
Correctness & Reliability, Security & Trust Boundaries, Speed & Resource Efficiency,
UX & Craft, Onboarding/Deployments/Docs, Test Coverage Depth, and Structural Simplicity.

Authority:
- Branch from origin/main as rsi/<short-kebab-slug>, push branches, and open PRs labeled RSI.
- Merge policy: [LEAVE PRS OPEN FOR HUMAN REVIEW | SQUASH-MERGE ONLY WHEN ALL REQUIRED CI CHECKS, BRANCH PROTECTION, AND AN INDEPENDENT PR REVIEW PASS WITH ALL THREADS RESOLVED].
- Never push directly to main, never force-push main, never bypass branch protection, never run destructive database migrations, and never deploy to production unless a separate deployment and rollback runbook is explicitly authorized.

Hard rails:
- Follow WORKFLOW.md, PRINCIPLES.md, VISION.md, and SECURITY.md on every PR.
- Never weaken tests, staticcheck, go vet, -race, timeouts, sandboxes, or CI gates.
- Preserve all public CLI flags, HTTP/MCP endpoints, config schemas, and SQLite/PostgreSQL compatibility. Log breaking improvements for human review instead of shipping them.
- Circuit breakers: at most 2 fix attempts per PR; stop after [10] PRs are opened (whether merged or left open for review), when no remaining item clears the self-improvement skill selection criteria, or immediately after 2 consecutive failed or abandoned PRs.

Setup before PR 1:
1. Confirm `just check` passes on `origin/main`.
2. Ensure the `RSI` GitHub label exists (`gh label create RSI --color 0E8A16 --description "Recursive self-improvement" 2>/dev/null || true`).
3. Capture baseline coverage, web test count, bundle size, and key benchmarks.
4. Build a prioritized backlog rotating across all seven pillars.

Per-iteration loop:
1. Sync with `origin/main` and cut `rsi/<short-kebab-slug>`.
2. Measure before changing on performance or coverage work; keep performance edits only when after-benchmarks improve.
3. Implement the minimal fix with hermetic tests, then run `just check` plus `go test -race -count=5 <touched-pkg>`.
4. Commit locally, run a fresh read-only diff review per WORKFLOW.md Step 4, fix all confirmed P1 and P2 issues, and re-run `just check`.
5. Open a PR labeled `RSI` following `.github/PULL_REQUEST_TEMPLATE.md` and watch CI and review threads until green.

Final report:
- Every PR with merge commit SHA (or PR URL), pillar, summary, and before/after receipts.
- Ordered per-PR revert commands (`git revert <merge-sha>`, newest first) rather than a commit range.
- Deferred breaking or architectural items for Linear ENG tickets.
```

In each RSI PR, include exact checks, independent review verdict, any `Not verified:` items, affected components, scope and security checks, selection evidence and rollback (`git revert <merge-sha>`).

## Safety and circuit breakers

- **Fail-closed RSI merge policy:** Leave RSI PRs open for human review by default unless squash-merge is explicitly authorized for that session with branch protection, independent review, resolved threads, and all required CI checks passing. Never merge with failing or pending checks.
- **Merge authority is separate from deploy authority:** Never trigger production deploys from an RSI prompt unless explicitly authorized with clean backups, an idle-job check, health verification, and automated rollback. Note that merging to `main` triggers `.github/workflows/deploy-gke.yml` once CI passes, which is why Mode 1 defaults to `rsi-observe` (`MACHINIST_AUTO_MERGE=false`).
- **Operator pause on consecutive failures:** Machinist does not auto-pause failing schedules today. If 2 consecutive scheduled RSI runs fail or close without merge, disable or pause the automation until a human inspects the baseline.
- **No fluff PRs:** Shipping zero PRs on a tick is always better than shipping a cosmetic diff.
