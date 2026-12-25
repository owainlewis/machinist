# Engineering Spec: Retrying a failed run

* **Author:** (agent)
* **Status:** Accepted — the store and engine subtasks land alongside this note
* **Date:** 2026-12-25
* **Issues:** `docs/plans/retry-failed-runs-with-backoff.md` (VISION.md "Next" item 1); subtasks: tickets store, engine, docs
* **Baseline:** Machinist `main` (`b82ac9ee`, with workspace checkpoints, seeded rerun from a step, and lost-runner retries already shipped)

--------------------------------------------------------------------------------

## Summary

A run that ends with no report is an accident, not a decision. The harness crashed, `git` could
not reach the repository, the runner died, or the run hit its deadline before `result.md` was
written. Machinist now retries such a run on its own: after 30s, then 60s, resuming from the
failed step's checkpoint, inside the attempt cap it already had. A job only goes to `failed` —
and only then tells a person — when the attempts are used up.

A run that *did* write `result.md` and reported `failed:` or `no_change` is not retried. That is
the agent saying it cannot do the work, and a second and third attempt spends tokens on the same
answer.

## 1. Which failures retry, and which go to a person

The end of every run lands in `decide` (`internal/engine/engine.go`), which reads the run status
and the report. The rule is one question: **is there a report?**

| How the run ended | Report | What happens |
| --- | --- | --- |
| Runner lost (`RunInterrupted`) | none | Requeue at once, as today |
| Step failed, harness crashed, `checkout` error, run timed out | none | Retry: stay `working`, set `retry_after` |
| Automation reached a `gate:` with no `timeout` | none | Ends the run; the retry rule then applies |
| Run succeeded and wrote `result.md` (`failed:` or `no_change`) | present | `failed`, handed to a person — no retry |
| Run succeeded and opened a pull request | present | `pr_ready` or `done`, as today |

This is the same classification as [the fixer](failure-fixer.md) §2: infra-shaped failures are
mechanical and retryable, semantic failures need judgement. The difference is that the retry is
the control plane's own loop, so it costs no agent tokens to decide.

## 2. The backoff

30s for the first retry, 60s for the second, computed from the attempts already spent. That
matches the `deliverBackoff` precedent in `internal/engine/outbox.go`: long enough for a transient
GitHub or CI blip to clear, short enough that a job still finishes inside a shift.

The deadline lives on the ticket as `retry_after`, not in memory, and is enforced in the SQL of
`Store.TicketsAwaitingRun`: a working ticket whose `retry_after` is still in the future is simply
not listed. The engine ticks every second, so a due retry queues on the next tick. A control-plane
restart never loses a pending retry.

`retry_after` is cleared when a run is queued for the ticket and when a human reply or rerun
moves it.

## 3. The cap

There is no new counter. `maxAttempts = 3` and `Store.TurnsSinceHuman` already bound the
lost-runner retries, and a retry counts as one of those attempts. A job therefore runs at most
three times, whatever the cause, and a human rerun rearms the budget because it adds an input
entry — the same semantics `fixer_attempts` has.

When the attempts are used up, the failure message names what actually happened: how many
attempts ran, which step failed, and the last error. The old wording, "because the runner was
lost each time", is only true for lost runners.

## 4. Resume, not restart

A failing step already captures a checkpoint (`internal/runner/workspace.go`,
`internal/runner/loop.go`), and `run_checkpoints` is what lets a person rerun from a specific
step. The retry uses the same machinery: the transition keeps the ticket `working` and sets
`resume_from_step` to the failed step and `resume_checkpoint_run` to the ticket's latest
checkpoint, so the next `QueueRun` resumes where the run stopped. For loop steps the step path
(`review-loop#2:check`) is the resume point.

If there is no checkpoint — a failure before `checkout`, or a failed snapshot — the retry starts
from the top of the pipeline. There is nothing to resume from, and the attempt cap still bounds
it.

## 5. The timeline entry, and why it is not a human touch

Each retry writes one `ticket_entries` row of a new kind, `retry`, authored by `machinist`:

> run 7 failed at step `checkout`; retrying in 30s from that checkpoint (attempt 2 of 3)

It must not use `AddInput` or `TouchRerun`, and `retry` is deliberately not one of the kinds
`turnsSinceHuman` counts (`request`, `comment`, `review`, `ci`). Otherwise every retry would
rearm its own budget and the job would retry forever. It also leaves `fixer_attempts` alone, so
the fixer still gets its one shot.

While retrying, the ticket stays `working` and `needsPerson` is false, so `notify.webhook` stays
quiet. A person hears about the job only when the attempts are exhausted — the same contract PR
Steward has with its bounded requeues.

## 6. Guardrail: retries cannot burn unlimited tokens

Two things bound the cost:

1. **A hard cap.** Three runs per job, shared with lost-runner retries. There is no config knob
   for the count or the backoff; adding one would touch config, reload, the settings UI and these
   docs for no operational need.
2. **Only report-less runs retry.** A run that produced `result.md` has already spent its tokens
   and stated its outcome, so it is escalated rather than re-run. The worst case is three runs of
   a pipeline that was going to run anyway, not an unbounded loop.

## 7. Out of scope

- Adaptive or longer backoff, and per-pipeline retry counts.
- Fixing the failure rather than repeating it — that is the fixer's job
  ([the fixer](failure-fixer.md)), and the two attempt budgets are separate.
- The web UI. The job page already lists every run and why it ended; a pending `retry_after` is
  visible as the job sitting in **Queued**.
