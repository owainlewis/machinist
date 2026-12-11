# Machinist Engineering & Product Principles

This document sets the quality bar for every change to Machinist, whether authored by a human or an autonomous Recursive Self-Improvement (RSI) loop.

It complements [VISION.md](VISION.md) (product boundaries), [SECURITY.md](SECURITY.md) (trust model), [ARCHITECTURE.md](ARCHITECTURE.md) (system contracts), and [AGENTS.md](AGENTS.md) (workspace and Linear rules). When a proposed change conflicts with `VISION.md`, `SECURITY.md`, or this document, reject the change.

## 1. Core Principles

Inspired by Google engineering and product discipline, adapted for a headless coding-agent job runner:

1. **Focus on the operator and team, and all else will follow.**
   Every change must improve a real user outcome: higher run reliability, clearer job and step visibility, safer approval gates and auto-merge, smoother first-run onboarding, sharper web/CLI ergonomics, or stronger runner isolation. Never optimize for vanity metrics or internal aesthetics alone.

2. **Fast, responsive, and resource-efficient.**
   Speed and low overhead are core features. Keep `bin/machinist` lean, SQLite and PostgreSQL queries indexed and lock-light, runner polling and event streaming responsive (~1 s live updates without polling storms or wasted allocations), and the embedded React UI snappy on real job histories. Measure before optimizing, and never trade away clarity for unmeasured micro-optimizations.

3. **Do one thing extraordinarily well.**
   Respect the product boundaries in `VISION.md`: Machinist is a job runner for existing headless coding agents (`claude`, `codex`, `pi`, `agy`) configured through plain git-tracked files (`config.yaml`, `runner.yaml`, `factory/`) and straight-line pipelines. Never build a coding agent, a visual workflow editor, a general-purpose DAG/loop/branch workflow engine, mid-step interactive Q&A, or a replacement issue tracker or code host.

4. **Simplicity beats cleverness.**
   Complexity compounds faster than features. Prefer deleting dead code, collapsing duplication, and tightening state invariants over adding interfaces with one implementation, speculative config knobs, or new dependencies. Keep `go.mod` and `internal/controlplane/web/package.json` minimal; adding a dependency requires a clear, non-trivial justification over the standard library and existing packages.

5. **Fail closed, isolate cleanly, explain clearly.**
   Security, auth, and merge boundaries must never fail open. Every non-public route enforces token or session auth and 3-role RBAC (`admin`, `member`, `viewer`), runner tokens stay scoped to their own runs, GitHub App tokens stay short-lived and single-repo, model and tracker credentials never cross the control-plane/runner boundary, Docker (`--cap-drop=ALL`, `runsc`) and Kubernetes (gVisor + egress proxy) sandboxes hold, and missing or invalid `review.json` / `merge-gate.json` or failed gate checkpoints fail closed. Every user-facing error must state what failed, why, and the exact fix or next command.

6. **Test behavior hermetically, not trivia.**
   Every bug fix ships with a regression test that fails without the fix. Tests must be deterministic, race-clean (`go test -race ./...`), cross-platform (Linux and macOS), and completely hermetic (local fakes and temp dirs; zero live GitHub, Linear, or LLM API calls), with PostgreSQL 16 parity for storage and control-plane changes. Prioritize high-risk invariants: ticket/run state transitions, lease expiry and `leader_leases` failover, gate checkpoint capture/restore, `trigger:`/`on_merge:` idempotency, PR Steward and merge-gate decisions, RBAC/token scoping, live reload, and UI state transitions.

7. **Small, atomic, high-readability changes.**
   Follow strict PR discipline: one cohesive problem per PR, small reviewable diff, zero unrelated edits, Conventional Commit messages, clean `gofmt`, `go vet`, and `staticcheck`, and `internal/controlplane/web/dist` rebuilt and committed whenever frontend source changes. Split oversized files only when clear domain boundaries reduce cognitive load; never fragment code into shallow pass-through wrappers.

8. **Onboarding, operations, and docs are part of the product.**
   A team should go from install (`install.sh`) to a running control plane, runner, and first pull request (`machinist init` -> `machinist token create` -> `machinist start` -> `machinist runner start`) in minutes with zero guesswork. Setup checks, CLI `--help`, error guidance, `README.md`, `ARCHITECTURE.md`, and `docs/` must stay accurate, concise, and synchronized with actual behavior in the same PR.

9. **Measure, verify, and leave receipts.**
   Prove every claim. Performance and query work reports before/after numbers or benchmarks. Bug fixes include reproduction tests. UI changes verify real rendering (`npm test`, `npm run build`, and browser checks for interactive flows). Never guess, fabricate metrics, or weaken a check, timeout, sandbox constraint, or assertion to make CI pass.

## 2. Hard Invariants

No PR may violate these non-negotiable constraints:

- `just check` passes cleanly:
  - Python deployment and release safety suites (`scripts`, `deploy/kubernetes`, `deploy/cloudrun`).
  - Frontend and site tests and builds (`internal/controlplane/web` and `.github/site`).
  - `just format-check` (`gofmt -l`), `go vet ./...`, and `just staticcheck` (`honnef.co/go/tools/cmd/staticcheck@v0.8.2`).
  - `go test -race ./...` and `go build ./...`.
- Tracked embedded frontend assets in `internal/controlplane/web/dist` match `npm run build` with zero git diff.
- Both SQLite and PostgreSQL storage backends remain behaviorally consistent for any `internal/tickets` schema or query change.
- Workflow actions in `.github/workflows/` remain pinned to full commit SHAs with version comments.
- Required GitHub Actions checks pass (`Linux checks`, `macOS checks`, `PostgreSQL 16 tests`, and `check`) before merge.
- No secrets, tokens, private repository data, local `.machinist/` state, or personal paths in code, tests, fixtures, logs, or commits.
- No `VISION.md` out-of-scope feature or `SECURITY.md` trust-boundary regression is introduced.

## 3. Anti-Fluff & Complexity Gate

Autonomous improvement loops degrade when they run out of obvious wins and start churning code for activity's sake. Every PR must pass this gate before it is opened:

### Required (all 5 must be true)
1. **Concrete problem:** You can name a specific defect, reliability gap, bottleneck, UX paper cut, onboarding gap, missing behavioral test, security edge case, or measurable complexity hotspot.
2. **Proportional diff:** The change is the smallest clean solution; no drive-by reformatting or speculative scaffolding.
3. **Net improvement:** The codebase is measurably faster, safer, clearer, better tested, or smaller after the PR than before.
4. **Verified proof:** Local checks and targeted tests prove the change works on both happy and failure paths.
5. **Independent revertability:** The PR is self-contained and safe to revert without breaking unrelated subsystems.

### Automatic Rejections (never open a PR for these)
- Cosmetic-only renames, comment rewording, or import reshuffling with no behavioral or clarity payoff.
- Splitting a function or file into tiny wrappers that obscure control flow without reducing complexity.
- Adding generic abstractions, plugin hooks, or config knobs for hypothetical future needs.
- Tautological or coverage-padding tests that assert trivial getters or mirror implementation lines instead of user-visible or state-machine contracts.
- Adding dependencies to `go.mod` or `internal/controlplane/web/package.json` for logic easily written in a few dozen lines of standard Go or JavaScript.
- Bundling unrelated fixes, refactors, and doc rewrites into a single megadiff.
- Rewriting working code just to match a different stylistic preference.
- Weakening `staticcheck`, `go vet`, `-race`, deployment safety tests, timeouts, sandboxes, or test assertions to make a check green.

### Stop Rule (Diminishing Returns)
If an audit finds no remaining change that clearly passes the 5-part Required gate above, **stop the loop and report the audit summary**. Shipping zero PRs is better than shipping one fluff PR.

## 4. Product & Engineering Improvement Pillars

Use these pillars to prioritize high-leverage work in descending impact order:

1. **Correctness & Reliability:** Job/run state machine edge cases, SQLite and PostgreSQL parity, lease expiry and `leader_leases` failover, gate checkpoint capture/restore, `trigger:`/`on_merge:` idempotency, PR Steward retry and conflict handling, merge-gate fail-closed behavior, process supervision and idle timeouts, graceful shutdown, and Linux/macOS parity.
2. **Security & Trust Boundaries:** Token scoping (operator, runner, and MCP `read`/`run`), 3-role RBAC enforcement, GitHub OAuth and session hardening, short-lived per-repo GitHub App tokens, runner env allowlisting, Docker/gVisor and Kubernetes egress-proxy isolation, and preventing leaks of `gate.details`, prompts, or credentials in webhooks and trackers.
3. **Speed & Resource Efficiency:** SQLite/PostgreSQL query and index performance (`internal/tickets`), control-plane API and stats latency, bounded HTTP and database timeouts, runner event streaming and polling overhead, embedded frontend bundle size and render throughput, and test suite runtime.
4. **UX & Craft (Web UI + CLI + API/MCP):** First-run setup checks, Jobs board and list clarity, live step log readability, approval gate controls, Automations/Runners/Settings flows, crisp CLI `--help` and error messages, `POST /machinist/run` and `POST /mcp` contracts, keyboard shortcuts, and responsive layout.
5. **Onboarding, Deployments & Documentation:** `install.sh`, `machinist init`, `README.md`, `ARCHITECTURE.md`, `docs/` guides, VM/Docker/Kubernetes/Cloud Run deployment manifests and safety tests, and runnable examples verified against the binary.
6. **Test Coverage Depth:** Closing real gaps in `internal/tickets/`, `internal/engine/`, `internal/controlplane/`, `internal/factory/`, `internal/sources/`, `internal/ship/`, `internal/runner/`, `internal/agentrunner/`, `internal/dockerrunner/`, `internal/kuberunner/`, and `internal/controlplane/web/src/` with fast, hermetic, race-clean tests.
7. **Structural Simplicity:** Paying down hotspots (such as large monolith files in `internal/tickets/store.go`, `internal/factory/factory.go`, `internal/controlplane/mcp_http.go`, `internal/controlplane/tickets_http.go`, `internal/engine/engine.go`, and `internal/controlplane/web/src/settings-pages.jsx`), removing dead code, and tightening types so invalid states become unrepresentable.

## 5. RSI Pull Request Protocol

Every PR created by an autonomous RSI loop (see [RSI.md](RSI.md) and [WORKFLOW.md](WORKFLOW.md)) must:

1. Branch from up-to-date `origin/main` using `rsi/<short-kebab-slug>`.
2. Carry the GitHub label `RSI` (create it once if missing).
3. Use a Conventional Commit title and follow `.github/PULL_REQUEST_TEMPLATE.md` with:
   - **Problem:** concrete user or engineering issue observed.
   - **Changes:** minimal summary of what changed and why.
   - **Verification:** exact commands run (`just check`, targeted tests, benchmarks, independent review verdict, and `Not verified:` for anything skipped).
   - **Risks:** blast radius, `VISION.md` / `SECURITY.md` / Anti-Fluff confirmation, and rollback command (`git revert <merge-sha>`).
4. Pass `just check` and a fresh read-only diff review of `git diff origin/main...HEAD` (per [WORKFLOW.md](WORKFLOW.md#4-run-a-fresh-read-only-review)) before pushing, fixing every confirmed P1 and P2 issue.
5. Wait for all required GitHub Actions checks (`Linux checks`, `macOS checks`, `PostgreSQL 16 tests`, and `check`) and review threads to pass. Leave the PR open for human review unless squash-merge is explicitly authorized with branch protection and independent review satisfied.
6. Never push directly to `main`, never force-push shared history, never bypass branch protection, never merge a PR with failing or pending checks, and never infer production deploy authority from merge authority.
