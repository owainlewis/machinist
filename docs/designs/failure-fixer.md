# Design: the fixer — automatic triage and recovery of failed jobs

Status: draft · Author: (agent) · Baseline: fork `feat/failure-fixer` off
`fix/visible-checkpoint-failures` (`be37b23`, seeded rerun + checkpoint
visibility both landed) · Scope: control-plane store/API (small), workspace
factory files + poller (bulk)

## Problem

Failed jobs cost millions of tokens and are only found by polling. The last
~100 tickets in `tickets.db` cluster into three failure classes:

1. **Infra / transient** — checkout timeout, `couldn't find remote ref`,
   git ref-lock races on push, push-merge non-fast-forward. A plain rerun
   fixes these; no agent tokens needed.
2. **Agent forgot its artifact** — "the planning step did not write plan.md"
   (×2), "the review step wrote no review.json" (×3, ~40M tokens burned). The
   work exists in the run transcript; the artifact exists nowhere. A plain
   rerun re-spends the whole step; the fix is to write the artifact from the
   transcript and resume from the step *after* the failure.
3. **Semantic** — review demands something revise cannot deliver. Needs a
   human.

Today a failed job waits for a person to poll `GET /machinist/jobs`, read the
stage error, and decide. `notify.webhook` exists but is unwired (§7 of the
operational notes), so failures are invisible by default.

## Goal

An automation ("the fixer") that, within minutes of a job failing:

- classifies the failure into **retry-as-is**, **artifact-recovery**, or
  **human**, and
- acts on the first two without agent tokens (retry) or with a bounded,
  one-shot agent job (artifact recovery), and
- leaves a full decision trail in the original ticket's log, and
- never merges, never pushes to main, never reruns a human-class failure,
  and never acts on itself (no recursion).

Non-goals (v1): fixing semantic failures, cross-job diagnosis, loops of
fixer attempts, wiring `notify.webhook` to a chat channel, fixing jobs whose
transcript was truncated.

## What exists and is built on

| Piece | Where | Role in the fixer |
| --- | --- | --- |
| Failure evidence: stage error (last stderr line, 300 chars) | `run_stages.error`, `internal/runner/workspace.go:325` | Primary classification signal |
| Full transcripts, base64 chunks | `GET /api/v1/runs/{runID}/events`, `run_activity_events`, 30d retention | Artifact recovery source; truncation detection |
| Truncation signal | `process.output_truncated` event, 32 MiB cap (`internal/runner/events.go:15,68`) | Forces human class |
| Checkpoint: commits, worktree, control files | `internal/runner/checkpoint.go`, `run_checkpoints`, 30d retention here | Makes seeded rerun possible |
| Seeded rerun | `POST /machinist/jobs/{id}/rerun` `{"from_step", "control_files"}` (`be37b23`) | Recovery execution |
| Guard diagnostics | `factory/scripts/guard-fail.sh`, `require-plan.sh`, `require-commit.sh`; result.md promoted on failure | Names the missing artifact in the stage error |
| Retry bookkeeping precedent | `steward_retries` (`internal/tickets/pulls.go:237`) | Pattern for a fixer attempt counter |
| Poll pattern | `check-jobs.sh` in the workspace | Trigger mechanism |

## 1. Trigger: a poller, not a webhook, not an engine hook

**Decision: a poller.** A Python script `fixer.py` in the workspace, run every
5 minutes by a systemd user timer (or cron), that pages
`GET /machinist/jobs` for `state == "failed"` tickets and triages each one.
It is the same shape as `check-jobs.sh`, which already works on this machine.

Why not the alternatives:

- **`notify.webhook` + local listener.** The webhook fires, but this machine
  has no HTTP endpoint a listener can attach to; we would have to build, run
  and supervise a daemon purely to receive an event that a 5-minute poll
  already delivers. The webhook payload also carries no stage error or
  transcript — the listener would re-fetch everything anyway. Revisit only if
  failure-to-response latency under 5 minutes ever matters; it does not, when
  runs take hours and cost millions of tokens.
- **Engine-side hook.** Classification rules and recovery scripts change per
  deployment and must not require a control-plane rebuild and restart cycle.
  An in-engine hook also runs on every control-plane replica (leader election
  or double-fire concerns) for logic that belongs in the operator's
  workspace, which is already git-tracked and restart-free.

Consequences accepted: up to 5 minutes of detection latency; the poller must
be idempotent across ticks (handled by the claim rule in §4).

## 2. Classification: concrete decision rules

For each failed ticket the poller fetches:

- `GET /machinist/jobs/{id}` → pipeline, `runs[]`, latest failed run's
  `stages[]` (name, state, error), `fixer_attempts` (new, §4);
- `GET /api/v1/runs/{runID}/events` → the failing run's transcript.

Rules, first match wins. **The default is human: anything the rules do not
recognise is never auto-fixed.**

| # | Condition | Class | Action |
| --- | --- | --- | --- |
| 0 | Ticket's pipeline is `fixer`, or `fixer_attempts >= 1`, or the job has no failed run with stages | *skip* | — |
| 1 | Transcript contains a `process.output_truncated` event | **human** | Log "transcript truncated; auto-recovery unsafe". Never auto-fix on a truncated transcript. |
| 2 | Failing stage `error` matches the infra pattern set (below) | **retry-as-is** | Plain `POST .../rerun` (no `from_step`). |
| 3 | Failing stage `error` matches a named-artifact diagnostic (below) **and** the run has a checkpoint | **artifact-recovery** | Submit one fixer job (§3), which seeds the rerun. |
| 4 | Anything else (incl. semantic review demands, unknown errors, no checkpoint) | **human** | Log the evidence; a person decides. |

**Infra patterns** (case-insensitive, matched against `run_stages.error`;
this list is deliberately a starting set — an unmatched pattern degrades to
human, never to a wrong auto-fix):

- `checkout`/`git clone` step failed with `context deadline exceeded`,
  `timed out`, `timeout after`
- `couldn't find remote ref`
- `failed to push some refs`, `non-fast-forward`, `stale info`
- `unable to create.*lock`, `ref-lock`, `another git process seems to be running`
- `connection refused`, `connection reset`, `tls handshake`, `unexpected EOF`,
  `502`, `503`, `504` (transient network / API blips)

**Artifact diagnostics** (the strings real failures left in `run_stages.error`,
verified against `tickets.db`):

- `no plan.md in <dir>` / `the plan step produced no plan.md` (the
  `require-plan` guard and `write-plan.sh`) → artifact `plan.md`, resume at
  the failed step. The engine rejects `from_step` *after* the failed step
  (`tickets_http.go`: "cannot resume from step X after failed step Y"), and
  that is exactly right here: the failed step (`require-plan`, `write-plan`)
  is the step that *consumes* `$MACHINIST_DIR/plan.md`, and the seeded file
  is written into `$MACHINIST_DIR` before it runs, so the resumed step
  succeeds on the recovered artifact.
- `the review step wrote no review.json` **when the failed step is `revise`**
  (2 of the 3 observed cases) → artifact `review.json`, resume at `revise`:
  `machinist verdict` reads `$MACHINIST_DIR/review.json`, which the seed
  supplies.
- The same message when the failed step is **`review` itself** is **human**:
  `review.sh` deletes any `review.json` before re-running the agent, so a
  seed cannot survive the resumed step; only a re-run of the agent can
  produce the file, which is a retry decision for a person, not a seeding
  one.
- The mapping table lives in `fixer.py` and is data, not code; a new guard
  diagnostic is a new row, and an unmapped diagnostic is human by default.

The checkpoint requirement in rule 3 is load-bearing: without a checkpoint
there is no `from_step` resume (`store.RerunFromStep` returns
`ErrNoCheckpoint`), so artifact-recovery is impossible and the class degrades
to human.

## 3. Recovery

### retry-as-is

`POST /machinist/jobs/{id}/rerun` with an empty body — the existing plain
rerun. No agent tokens. The ticket log gets a fixer comment naming the matched
pattern. If the rerun fails again, rule 0 (`fixer_attempts >= 1`) keeps the
fixer away and the job waits for a human, exactly as decision 4 of 2026-12-09
demands for loops.

### artifact-recovery — the fixer job

The fixer submits **one** job on a new `fixer` pipeline
(`pull_request: false`, so it can end `done` without a PR), with vars naming
the original job, the run, the artifact and the resume step:

```yaml
# factory/pipelines/fixer.yaml (workspace)
description: Recover a missing artifact from a failed run's transcript and seed a rerun. Never opens a PR.
pull_request: false
timeout: 45m            # token budget: one attempt, hard-capped wall clock
steps:
  - name: checkout
    timeout: 20m
    run: checkout.sh
  - name: recover        # agent: reads the transcript, writes the artifact
    agent: fixer
    timeout: 20m
  - name: seed-rerun     # script: posts the seeded rerun for the original job
    timeout: 5m
    run: fixer-seed-rerun.sh
```

- **`factory/agents/fixer.md`** is told, via the job prompt assembled from
  vars: the run ID, the control-plane URL, the artifact name, and the
  instruction — *fetch `GET /api/v1/runs/<runID>/events` with
  `MACHINIST_FIXER_TOKEN`, decode the `process.output` chunks, find the work
  the failed step produced but did not write to disk, and write it verbatim
  to `recovered/<artifact>` in the workspace. Do not improve, summarise or
  regenerate it; recovery means reproducing what the transcript contains. If
  the transcript does not contain the artifact, write nothing and exit 1.*
- **`fixer-seed-rerun.sh`** reads `recovered/<artifact>`, verifies it is
  non-empty, and posts
  `POST /machinist/jobs/<original>/rerun {"from_step": "<the failed step>",
  "control_files": {"<artifact>": "<content>"}}`. The engine writes the
  control file into the restored `$MACHINIST_DIR` before the resumed step
  (`be37b23`), and the resumed step — the one that failed for want of the
  artifact — consumes it: `require-plan` finds its `plan.md`, `write-plan`
  finds its `plan.md`, `revise`'s verdict finds its `review.json`. (Resume
  *after* the failed step is rejected by the engine and is not needed: the
  artifact belongs to the step that failed to produce or find it.) The rerun
  then runs the *original* pipeline; the fixer job itself ends `done` after
  seeding.
- **Credentials.** One dedicated operator-scope token named `fixer`, stored
  as `.machinist/fixer.token` (never committed), handed to every fixer step
  through `runner.yaml`'s `env:` block as `MACHINIST_FIXER_TOKEN` plus
  `MACHINIST_CONTROL_PLANE`. The token is used only against this machine's
  control plane; it grants the same rights a human operator token has today,
  which is the honest cost of reusing the rerun API rather than inventing a
  narrower one in v1. Revoking it disables the fixer completely — a clean
  kill switch.

### who executes what

| Action | Executor | Credentials |
| --- | --- | --- |
| Poll + classify + retry-as-is + escalation notes | `fixer.py` on this machine | operator token (read + rerun + note) |
| Artifact recovery | agent job on the `fixer` pipeline, run by the normal runner | `fixer` token (events read + seeded rerun), `GH_TOKEN` as any job |
| Resumed original run | normal runner, normal pipeline | unchanged |

## 4. Guardrails

1. **Max one fixer attempt per ticket.** New column
   `tickets.fixer_attempts INTEGER NOT NULL DEFAULT 0`. The poller claims the
   ticket through `POST /machinist/jobs/{id}/fixer-claim`, a conditional
   update (`UPDATE tickets SET fixer_attempts=fixer_attempts+1 WHERE id=? AND
   fixer_attempts=0`, 409 when already taken), before acting, so two
   overlapping ticks cannot double-fire; if the action itself fails, the
   poller releases the claim (`{"release":true}`) and an escalation note is
   logged. Reset to 0 **only on a human rerun**, in the same statement that
   resets `steward_retries` (`store.go`): the fixer's own rerun keeps the claim,
   otherwise it re-arms itself each poll and reruns a permanently broken job
   forever. A human rerun still clears it, so a person who fixed the cause can
   let the fixer try once more. **Not reusing `steward_retries`**: it counts PR-Steward
   CI requeues on a live PR; conflating the two counters would let a CI
   retry consume the fixer's one attempt and vice versa. The pattern is
   copied, the column is new.
2. **The fixer never merges and never pushes to main.** The `fixer` pipeline
   has no publish/merge steps and declares `pull_request: false`. The only
   writes it makes are: one rerun POST on the *original* job (a legitimate
   operator action the poller is allowed to take on the job's behalf) and log
   notes. A seeded rerun re-runs the original pipeline from mid-flight; if
   the original pipeline merges, that is the original job's own reviewed
   behaviour, reached only through its own review/merge gates.
3. **Human class is never rerun.** Rules 1 and 4 in §2 produce log notes and
   nothing else. There is no code path from classification to rerun except
   rules 2 and 3.
4. **No recursion.** A failed job on the `fixer` pipeline is skipped by rule
   0 and instead gets an escalation note posted to the *original* ticket
   (the fixer job's vars name it), leaving the original job untouched. The
   fixer pipeline is also excluded from any future auto-rerun by the same
   rule.
5. **Token budget.** The fixer pipeline's `timeout: 45m` caps wall clock; the
   recover agent's own `timeout: 20m` and the pipeline-level `run_timeout`
   bound the spend. One attempt only (guardrail 1). For contrast: the failure
   class it exists for burned ~40M tokens.
6. **The fixer failing leaves the original job untouched.** The poller never
   mutates the original ticket except the claim counter and log notes; the
   only state change to the original job happens inside the seeded rerun, and
   only after the recovered artifact exists and is verified non-empty.

## 5. Observability

Every fixer decision lands in the original ticket's log as a `comment` entry
author `fixer`, so the job history explains itself:

- retry: `fixer: retrying (infra: <matched pattern>) — attempt 1/1`
- recovery submitted: `fixer: artifact-recovery — <artifact> missing, run
  <id>, submitting fixer job <fixer-key>`
- seeded rerun (posted by `fixer-seed-rerun.sh`): `fixer: seeded rerun of
  <original> from <step> with <artifact>`
- human: `fixer: needs a human — <class reason + the stage error line>`
- fixer job failed: `fixer: recovery failed on <fixer-key>; original job
  <id> untouched, needs a human`

Mechanism: a new store method `AddNote(ctx, ticketID, author, body)` inserting
a `ticket_entries` row (`kind='comment'`, same table the rerun comments use),
exposed as `POST /machinist/jobs/{id}/notes` (operator scope) — three lines of
handler next to the existing rerun handler. `fixer_attempts` is surfaced on
the job view (`GET /machinist/jobs/{id}`) like `steward_retries` is today.

## Slices

Each slice is independently reviewable and testable:

1. **Store + API (control plane).** `fixer_attempts` column (addColumns /
   postgres migration), reset on human rerun only, surfaced on the ticket view;
   `AddNote` + `POST /machinist/jobs/{id}/notes`. Tests: claim-once
   semantics, reset on rerun, note appears in the ticket log.
2. **`fixer` pipeline + agent + scripts (workspace).** `fixer.yaml`,
   `agents/fixer.md`, `fixer-seed-rerun.sh`, `fixer.token` handling in
   `runner.yaml`. Proof: a hand-submitted fixer job seeds a rerun correctly.
3. **Poller (workspace).** `fixer.py` with the §2 rules as a pure, testable
   classification function (`--self-test` with
   fixture stage-errors, including the truncated-transcript case), claim
   logic, note posting, systemd timer unit.
4. **End-to-end proofs.** Two synthetic cases (§6).

## Testing / end-to-end proof

1. **Artifact-recovery, happy path.** A synthetic pipeline
   `fixer-e2e-missing-plan` whose plan step prints a plan to stdout (so it
   lands in the transcript) but never writes `plan.md`, followed by the
   existing `require-plan` guard and a `verify-plan` step. Submit → fails at
   the guard → poller classifies artifact-recovery → fixer job extracts the
   plan from the transcript → seeded rerun from `require-plan` with the
   recovered `plan.md` → guard and verify pass → job `done`, with every fixer
   decision visible in the ticket log.
2. **Fixer failing escalates.** A synthetic fixer-targeted job whose
   recovery cannot succeed (e.g. artifact absent from the transcript, or a
   fixer job pointed at a bogus repo): the fixer job ends failed, the
   original job's state is byte-identical to before, and its log carries the
   escalation note. No further poller ticks touch it (`fixer_attempts=1`).
3. **Truncation degrades to human.** Fixture transcript containing
   `process.output_truncated` + an artifact-shaped stage error → classifier
   returns human (unit-level, in the poller self-test).

## Out of scope (v1)

- Semantic-failure repair (class human by definition).
- More than one fixer attempt per ticket; adaptive retry backoff.
- Wiring `notify.webhook` to a chat channel (the poller replaces the need).
- A narrower fixer API token (reuses operator rights; revoke-to-disable).
- Recovering artifacts from truncated transcripts (human by design).

## Proof (2026-12-11, this machine)

1. **Artifact-recovery, happy path** — `fixer-e2e-1` (`t_35ef64e88bb4806d`,
   pipeline `fixer-e2e-missing-plan`) failed at `require-plan` with
   "the plan step produced no plan.md". The poller classified
   artifact-recovery, claimed the job, and submitted `fixer-t_35ef64e88bb4806d`
   on the `fixer` pipeline; the recover agent extracted the plan from the run
   transcript and seeded a rerun from `require-plan` with the recovered
   `plan.md`. The resumed run skipped `plan`, passed `require-plan` and
   `verify-plan`, and the job ended `done`. The second job
   `fixer-e2e-2` was recovered by the systemd timer's own tick — the whole
   loop runs unattended.
2. **Fixer failing escalates** — a fixer job seeded with a non-existent
   `from_step` (`fixer-broken-1`) failed at its seed step. The poller claimed
   the fixer job, posted "fixer: recovery failed on fixer-broken-1; original
   job untouched, needs a human" to the target ticket, and the target's state,
   run count and `updated_at` were byte-identical afterwards.
3. **Backlog behaviour** — the first timer tick triaged the pre-existing
   failed tickets: every unknown failure (including the historical "review
   step wrote no review.json" cases, whose failed step is `review` itself)
   became a human note; nothing was rerun or recovered that the rules did not
   recognise.

---

*Drafted without EGM (tool not present on this machine); reviewed inline
against the fork's `docs/designs/` conventions.*