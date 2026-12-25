# Plan: retry a failed run with backoff

## What and why

`VISION.md` §"Next" lists exactly one unfinished roadmap item:

> 1. **Retry a failed run.** Retry a run that failed with backoff, not only one whose runner
> was lost.

Today only `RunInterrupted` (a lost runner) keeps a job working; every other non-success run —
`RunFailed`, `RunTimedOut`, or a succeeded run that produced no report — immediately moves the
ticket to `failed` and pings a person (`internal/engine/engine.go:1319-1341` `decide`,
`internal/engine/notify.go:104-109`). The other candidate next steps are not finishable in one
job: the failure-fixer's remaining half is a Python poller in the separate
`machinist-workspace` repo, loop-steps slices 1–6 are already implemented and only need a
workspace example pipeline (outside this repo), and the egress credential proxy is a full infra
project (`docs/designs/egress-credential-proxy.md`, status *Proposed*).

So the next step is: **when a run fails in an infra-shaped way, Machinist retries it itself after
a short backoff, resuming from the checkpoint of the failed step, bounded by the attempt cap that
already exists, and only tells a person when the retries are exhausted.**

## Design decisions

1. **Which failures are retried.** Only runs that ended with **no report** (`report == nil`),
   i.e. a harness crash, a git/checkout error, a timeout with no `result.md`. A run that wrote
   `result.md` and reported `failed:`/`no_change` is a semantic decision by the agent; retrying it
   three times would burn tokens for a job the agent has already said it cannot do. This matches
   the classification in `docs/designs/failure-fixer.md` §2 (rule 2 "infra → retry as-is", rule 4
   "anything else → human").
2. **Resume, not restart.** The retry resumes from the failed step's checkpoint when one exists.
   The machinery is already there: a failing step captures a checkpoint
   (`internal/runner/workspace.go:337-342`, `internal/runner/loop.go:211-216`), `runs.failed_step`
   records the step, `QueueRun` copies the ticket's `resume_from_step`/`resume_checkpoint_run` into
   the new run (`internal/tickets/store.go:2262-2284`), and `applyTransition` preserves those
   columns while the ticket stays `working` (`internal/tickets/store.go:2064-2072`). If there is
   no checkpoint, the retry starts from the beginning.
3. **Reuse the existing attempt cap.** `maxAttempts = 3` (`internal/engine/engine.go:27-28`) and
   `Store.TurnsSinceHuman` (`internal/tickets/store.go:2246`) already bound the lost-runner
   retries. A retry counts as one of those attempts, so a job runs at most three times before
   failing — no new counter, no config knob. A human rerun rearms the budget (it inserts an input
   entry), which is the same semantics `fixer_attempts` has.
4. **Backoff: 30s, then 60s.** Exponential, matching the `deliverBackoff = 30 * time.Second`
   precedent in `internal/engine/outbox.go:16`. Long enough to clear a transient GitHub/CI blip,
   short enough that a job still finishes in one shift. No `server.retry_*` config key: the cap is
   already bounded by the existing one.
5. **Persist the delay on the ticket**, not in memory. New nullable `retry_after TEXT` column on
   `tickets`, filtered in the SQL of `Store.TicketsAwaitingRun` (`internal/tickets/store.go:2211`)
   so a not-yet-due ticket is simply not listed. The engine ticks every second
   (`internal/engine/engine.go:24`), so a due retry queues on the next tick. This is restart-safe:
   a control-plane restart never loses a pending retry.
6. **The retry is recorded in the job history, but is not a human touch.** Insert a
   `ticket_entries` row of a new kind `retry` (author `machinist`) saying "run … failed at step
   …; retrying in 30s from that checkpoint (attempt 2 of 3)". It must **not** use
   `AddInput`/`TouchRerun`, must **not** be one of the kinds `turnsSinceHuman` counts
   (`request`, `comment`, `review`, `ci`) — otherwise the retry would reset its own budget and
   retry forever — and must not clear `fixer_attempts`.
7. **No notification while retrying.** The ticket is `working`, `needsPerson` is false. The person
   hears only when the attempts are exhausted, exactly as with PR Steward's automatic requeue
   (`internal/tickets/pulls.go:208-275`).

## Subtasks

| # | Title | Files | Depends on |
|---|---|---|---|
| 1 | Store: the retry delay and the retry record | `internal/tickets/store.go`, `internal/tickets/postgres.go`, `internal/tickets/*_test.go` | — |
| 2 | Engine: decide to retry, and the exhausted-attempts message | `internal/engine/engine.go`, `internal/engine/*_test.go` | 1 |
| 3 | Docs: architecture, factory, pipelines, run API, design note | `ARCHITECTURE.md`, `docs/factory.md`, `docs/pipelines.md`, `docs/run-api.md`, `docs/mcp.md`, `docs/designs/retry-failed-runs.md` | — (parallel) |

Subtasks 1 and 3 can start immediately. 2 needs 1's `retry_after` column and the new
`tickets.Transition` field. Each subtask stays inside its own directory, so they do not collide.
Deliberately **not** in scope: the web UI (`internal/controlplane/web`) — the job page already
lists every run, and a `retry_after` field that is not surfaced in the UI is not a failure.

## Verification

`just check` is the repo's gate (`Justfile`): Python script tests, site/web npm build+test,
`gofmt`, `go vet`, staticcheck, `go test -race ./...`, `go build ./...`. The engine tests use a
real SQLite store in `t.TempDir()` plus a fake clock (`store.SetClock`, `e.now = func() ...`,
see `internal/engine/gate_test.go:23`), which is enough to prove the delay without waiting
30 seconds in real time. Postgres parity is checked in `internal/tickets/postgres_test.go`, which
only runs when `TEST_POSTGRES_URL` is set — the new column must be added to both dialects'
migration lists.

## Resolved (auto)

- **Which failures count as retryable?** Only runs that ended with no report (infra-shaped); a run
  that reported `failed:`/`no_change` stays with a person (grounds: `docs/designs/failure-fixer.md`
  §2 rules 2 and 4, and the token-burn guardrail in `VISION.md`).
- **Shared attempt cap or a separate retry counter?** Shared: reuse `maxAttempts = 3` and
  `TurnsSinceHuman`; a human rerun rearms it (same semantics as `fixer_attempts`,
  `store.go:1986-1998`).
- **Add a config knob for attempts/backoff?** No — bounded by the existing cap; a knob would touch
  config, reload, settings UI and docs for no operational need.
- **Gate-without-timeout failures** (`automationNoTimeout`, `engine.go:699-704`) end up retried
  three times. Accepted: the cap bounds it and the final message names the attempts. Testing this
  path is out of scope; the retry rules are written in terms of "no report", which that path also
  satisfies.
- **Where the delay is enforced:** in `TicketsAwaitingRun`'s SQL, not in memory, so a control-plane
  restart does not lose a pending retry.
- **Backoff length:** 30s then 60s, following `deliverBackoff` in `internal/engine/outbox.go:16`.
- **UI visibility:** skipped; the job page already lists every run and its failure reason.

## Assumptions

- The job is scoped to this repo; the failure-fixer poller and the workspace example pipeline are
  elsewhere and out of scope.
- `CHANGELOG.md` is generated by `scripts/release-notes.sh` at release time — do not hand-edit it.
- Baseline `b82ac9ee` is green (`go test -race ./...`, 1843 tests), so any new failure is ours.
- No live end-to-end Docker run is performed; the behaviour is proven through the engine test
  harness with a fake clock.

## plan.json

```json
{
  "task": "retry-failed-runs-with-backoff",
  "repo": "MorenoS96/machinist",
  "summary": "VISION.md's only remaining roadmap item is 'Retry a failed run'. Today only a lost runner (RunInterrupted) keeps a job working; any other failed or timed-out run ends the job and pages a person. This job makes an infra-shaped failure (a run that produced no report) retry itself after a 30s/60s backoff, resuming from the failed step's checkpoint, bounded by the existing maxAttempts = 3 cap, recorded in the job history without counting as a human touch, and only escalated to a person when the attempts are exhausted.",
  "open_questions": [],
  "subtasks": [
    {
      "id": 1,
      "title": "Store: the retry delay and the retry record",
      "prompt": "Repo MorenoS96/machinist (Go). Work only in internal/tickets/ — do not touch internal/engine/, internal/runner/, docs or the web UI.\n\nGoal: the tickets table can hold a 'retry not before' deadline, and a failed turn can be turned back into a working ticket that resumes from the failed step's checkpoint, without counting as human input.\n\nRequired behaviour:\n1. Add a nullable `retry_after TEXT` column to `tickets`: add it to the CREATE TABLE schema in internal/tickets/store.go (~line 92), to the `addColumns(db, \"tickets\", ...)` migration pattern (see store.go:581-613 for the existing style), and to the Postgres `ALTER TABLE ... ADD COLUMN IF NOT EXISTS` list in internal/tickets/postgres.go (~246-308). Add it to `ticketColumns` and `scanTicket` so it reads back; expose it on `Ticket` as an optional time (follow how `GateTimeoutAt`/`MergedAt` optional timestamps are handled) with a json tag like `retry_after,omitempty`.\n2. Add `RetryAfter *time.Time` (or the equivalent) to `tickets.Transition` so callers can set it, and make `Apply`/`CompleteRun` write it when a transition keeps a ticket in StateWorking. `retry_after` must be cleared to NULL whenever a run is queued for the ticket (Store.QueueRun, store.go:2262) and whenever a human input/rerun moves the ticket (the reply/RerunFromStep paths, store.go:1242 and 1998).\n3. When a run completes failed or timed out and the transition keeps the ticket working, also set `resume_from_step` to the run's `failed_step` and `resume_checkpoint_run` to the latest checkpoint for that ticket (helper `latestCheckpoint`, store.go:960) when one exists — so the next `QueueRun` resumes from that step. Note `applyTransition` (store.go:2064-2072) already preserves resume columns while the state stays StateWorking; it clears them otherwise.\n4. `Store.TicketsAwaitingRun` (store.go:2211) must not return a working ticket whose `retry_after` is still in the future. Filter it in SQL, dialect-safe (stamps are TEXT written by `stamp(s.now())`; compare against the store's clock). Keep the existing ORDER BY.\n5. Record the retry in the timeline: add a new entry kind `EntryRetry = \"retry\"` (next to EntryCI/EntryMessage in store.go:52-61) and insert one row authored by `machinist` describing the failed run, the step, the delay and the attempt number. It must NOT be one of the kinds `turnsSinceHuman` counts (request, comment, review, ci) — verify by reading `TurnsSinceHuman` (store.go:2246, which counts kinds request, comment, review, ci) — and must not reset `fixer_attempts` and must not use TouchRerun.\n\nTests first (write these before the behaviour, following the existing style in internal/tickets/store_test.go and internal/tickets/fixer_test.go): a ticket with a future `retry_after` is not listed by TicketsAwaitingRun but is listed once the fake clock (`store.SetClock`, store.go:717) passes it; queueing clears it; a retry entry does not change TurnsSinceHuman and does not clear fixer_attempts; resume_from_step/resume_checkpoint_run point at the failed step and its checkpoint after the retry transition.\n\nRun `go test -race ./internal/tickets/...` and `just check` (gofmt, go vet, staticcheck, go build). Postgres tests skip unless TEST_POSTGRES_URL is set, but the new column must be added to both dialects. Commit with a Conventional Commit message (`feat:` or `test:`)."
    },
    {
      "id": 2,
      "after": 1,
      "title": "Engine: decide to retry a failed run, and the exhausted-attempts message",
      "prompt": "Repo MorenoS96/machinist (Go). Work only in internal/engine/ — do not touch internal/tickets/, internal/runner/, docs or the web UI. Subtask 1 has already added `retry_after` to the tickets store, a `RetryAfter` field on `tickets.Transition`, the `EntryRetry` timeline kind, and the resume wiring; read internal/tickets/store.go to see the exact names before writing code.\n\nCurrent behaviour: `decide` (internal/engine/engine.go:1319) sends every non-success run except `RunInterrupted` to `StateFailed`; `advance` (engine.go:409-422) only requeues after a lost runner and fails with 'Stopped after 3 attempts, because the runner was lost each time.' (engine.go:414-416) when `TurnsSinceHuman >= maxAttempts`. Both clocks are fakeable in tests: `e.now` and `store.SetClock`.\n\nRequired behaviour:\n1. A run that ends `RunFailed`, `RunTimedOut`, or succeeds-but-produced-no-report, and has no report at all, retries: the ticket stays `StateWorking`, `retry_after` is set to now + backoff, and a timeline entry of kind retry is recorded. Runs that wrote a report (`report != nil`) still fail and go to a person — do not change that.\n2. The backoff is 30s for the first retry and 60s for the second, computed from the number of attempts already spent. Use the existing `maxAttempts = 3` cap and `Store.TurnsSinceHuman`; do not add a config knob and do not add a new counter. The retry must not send a notification (`needsPerson` stays false while the ticket is working) and must not reset fixer_attempts.\n3. When the attempts are exhausted, fail with a message that is true for both causes, e.g. it names how many attempts ran, which step failed and the last error — the current 'because the runner was lost each time' wording must not be used when a step failed.\n4. Keep `RunInterrupted` behaviour unchanged (immediate requeue, no backoff).\n5. The automation-gate-without-timeout path (`automationNoTimeout`, engine.go:699-704) may now be retried up to the cap; that is accepted. Do not special-case it.\n\nTests first, in internal/engine/engine_test.go and internal/engine/checkpoint_test.go, using the existing harness (`newEngine` engine_test.go:18, `newTicket` :33, `assignRun` :42, `state` :64, `succeed` :87) and a fake clock (`store.SetClock` plus `e.now = func() time.Time {...}`, see gate_test.go:23). Assert:\n- a failed run with no report leaves the ticket `working` and `retry_after` set; the next `e.Tick` does not queue a run until the clock passes the deadline, and does queue one after it;\n- the retried run resumes from the failed step: after `e.Complete(..., State: RunFailed, FailedStep: \"review\", Checkpoint: ...)` and a Tick, `e.Assign` returns a request whose `ResumeFromStep` is the failed step and whose `Checkpoint` is the saved one (mirror checkpoint_test.go:60-104, including a loop child step name such as `rev#1:finish`);\n- after the third failed attempt the ticket is `failed`, the message names the attempts, and no notification was sent during the retries;\n- a run that reported `failed:` with a report is NOT retried.\n\nRun `go test -race ./internal/engine/...` and `just check`. Commit with a Conventional Commit message."
    },
    {
      "id": 3,
      "title": "Docs: retry behaviour in architecture, factory, pipelines and the run API",
      "prompt": "Repo MorenoS96/machinist. Docs only — change no Go or JS code. Do not edit CHANGELOG.md (it is generated by scripts/release-notes.sh at release time).\n\nThe behaviour being added: a run that fails without producing a report (harness crash, git/checkout error, timeout with no result.md) is retried automatically after a 30s then 60s backoff, resuming from the failed step's checkpoint, bounded by the existing 3-attempt cap shared with lost-runner retries, recorded in the job timeline as a `retry` entry that is not a human touch, and only escalated to a person once the attempts are exhausted. A run that wrote result.md and reported an outcome is still handed to a person.\n\nUpdate, in place, everywhere the docs currently say the opposite:\n- ARCHITECTURE.md: the job-state table (~line 134) currently defines `failed` as 'A step failed, a gate checkpoint could not be saved, an automation hit a gate without a timeout, the pipeline is gone, or the runner was lost three times' — it must now say the job fails after the retry attempts are exhausted; also check lines 9 and 44 for the same claim.\n- docs/factory.md (~84-86): 'the first command that fails ends its step and the job' — describe the retry and the resume-from-checkpoint behaviour.\n- docs/pipelines.md: add the retry rule where step failure semantics are described.\n- docs/run-api.md and docs/mcp.md: document the new `retry_after` field on the job view (added by the tickets subtask) if those pages list ticket fields.\n- Write a short design note `docs/designs/retry-failed-runs.md` in the style of the existing specs (Engineering Spec header: Author / Status / Date / Issues / Baseline, then Summary and detailed sections; see docs/designs/failure-fixer.md for the shape), covering the classification (infra-shaped failure vs reported outcome), the backoff, the cap, and the guardrail that retries are bounded so they cannot burn unlimited tokens.\n- Check VISION.md's 'Next' list (~line 120) and update it: the 'Retry a failed run' item is now shipped, so it should be removed or marked done — match how completed items are handled elsewhere in that file.\n\nVerify no doc still claims a first failure ends the job: `grep -rn 'first command that fails' ARCHITECTURE.md docs/`. Commit with a Conventional Commit message (`docs:`)."
    }
  ]
}
```
