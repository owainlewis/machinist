---
name: self-improvement
description: Select and verify a bounded Machinist RSI improvement for a scheduled tick or an explicitly requested multi-PR session.
---

# Self-improvement

Read RSI.md for mode, limits and publication authority. Follow WORKFLOW.md, PRINCIPLES.md, VISION.md and SECURITY.md. Scheduled jobs leave publishing to the pipeline.

## Selection

Inspect recent RSI work and rotate through the areas below. Choose a high or medium impact candidate only if all five conditions hold.

1. Identify a concrete defect, bottleneck, usability problem, missing behavioral test or measurable complexity cost.
2. Limit the diff to the smallest complete fix.
3. Show a measurable improvement in behavior, safety, performance, coverage or maintainability.
4. Verify success and failure paths locally before publication.
5. Ensure the change can be reverted independently.

Reject cosmetic churn, speculative scaffolding, implementation-only tests and coverage padding. Never weaken timeouts, tests, assertions, isolation or checks to get a pass.

If no candidate qualifies, leave zero commits, report the audit and stop. For a scheduled tick write the summary to `$MACHINIST_DIR/result.md`. Otherwise follow the selected mode in RSI.md and report verification evidence and rollback steps.

## Improvement areas

Use these pillars to prioritize high-leverage work in descending impact order:

1. **Correctness & Reliability:** Job/run state machine edge cases, SQLite and PostgreSQL parity, lease expiry and `leader_leases` failover, gate checkpoint capture/restore, `trigger:`/`on_merge:` idempotency, PR Steward retry and conflict handling, merge-gate fail-closed behavior, process supervision and idle timeouts, graceful shutdown, and Linux/macOS parity.
2. **Security & Trust Boundaries:** Token scoping (operator, runner, and MCP `read`/`run`), 3-role RBAC enforcement, GitHub OAuth and session hardening, short-lived per-repo GitHub App tokens, runner env allowlisting, Docker/gVisor and Kubernetes egress-proxy isolation, and preventing leaks of `gate.details`, prompts, or credentials in webhooks and trackers.
3. **Speed & Resource Efficiency:** SQLite/PostgreSQL query and index performance (`internal/tickets`), control-plane API and stats latency, bounded HTTP and database timeouts, runner event streaming and polling overhead, embedded frontend bundle size and render throughput, and test suite runtime.
4. **UX & Craft (Web UI + CLI + API/MCP):** First-run setup checks, Jobs board and list clarity, live step log readability, approval gate controls, Automations/Runners/Settings flows, crisp CLI `--help` and error messages, `POST /machinist/run` and `POST /mcp` contracts, keyboard shortcuts, and responsive layout.
5. **Onboarding, Deployments & Documentation:** `install.sh`, `machinist init`, `README.md`, `ARCHITECTURE.md`, `docs/` guides, VM/Docker/Kubernetes/Cloud Run deployment manifests and safety tests, and runnable examples verified against the binary.
6. **Test Coverage Depth:** Closing real gaps in `internal/tickets/`, `internal/engine/`, `internal/controlplane/`, `internal/factory/`, `internal/sources/`, `internal/ship/`, `internal/runner/`, `internal/agentrunner/`, `internal/dockerrunner/`, `internal/kuberunner/`, and `internal/controlplane/web/src/` with fast, hermetic, race-clean tests.
7. **Structural Simplicity:** Paying down hotspots (such as large monolith files in `internal/tickets/store.go`, `internal/factory/factory.go`, `internal/controlplane/mcp_http.go`, `internal/controlplane/tickets_http.go`, `internal/engine/engine.go`, and `internal/controlplane/web/src/settings-pages.jsx`), removing dead code, and tightening types so invalid states become unrepresentable.
