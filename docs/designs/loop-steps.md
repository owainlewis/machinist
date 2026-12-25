# Design: loop steps

Status: draft · Author: (agent) · Ticket: ENG-…

## Problem

Pipelines are strictly linear: "There are no branches, loops or parallel
steps." A review→revise cycle can only run once (the shipped `revise.sh` does a
single conditional re-review in shell). Teams want a real iteration: run a group
of steps — e.g. `review → revise → check` — repeatedly until a `check` agent
says the work is ready, or until a bounded number of retries is exhausted.

## Goal

A pipeline can wrap a **group of steps** in a `loop:` block that:

- runs the group up to `max_iterations` times (required, ≥ 1),
- stops early when a break condition is met after an iteration, and
- either fails the job or continues past the loop when the retries are
  exhausted (`on_exhaust`, default `fail`).

Any step kind is allowed inside a loop, including `gate:` and `trigger:`.
Nested loops are not allowed in this design (v1).

## Schema

```yaml
steps:
  - name: review-loop
    loop:
      max_iterations: 5
      break_when:              # optional
        file: review.json      # control file the check step writes (default review.json)
        key: verdict           # top-level JSON string field (default verdict)
        value: accepted        # value the field must equal to end the loop (default accepted)
      on_exhaust: fail         # fail (default) | continue
    steps:
      - name: review
        run: review.sh
      - name: revise
        run: revise.sh
      - name: check
        agent: check
```

A `loop` step may set `name`, `before`, `after`, and `loop`. It may not set
`run`, `agent`, `gate`, `trigger`, `timeout`, `idle_timeout`, `harness`, or
`model` at the loop-step level (those live on the children).

### Break condition

The `check` agent (or any step) writes a simple JSON object to a control file —
by default `review.json`, the same file the review agent and `machinist verdict`
already use. After each iteration the runner reads that file, parses it as
JSON, and compares the configured key's value:

- default: key `verdict`, value `accepted` → the loop ends.
- a file that is missing, not JSON, or whose value does not match → the loop
  continues to the next iteration.

`break_when.file`, `break_when.key`, and `break_when.value` are all
configurable so a non-review check can use its own file, field, and token. The
defaults are `review.json`, `verdict`, and `accepted`.

The break check reads the file as JSON and matches `.<key> == <value>`; a simple
agent output like `{"verdict":"accepted"}` satisfies the default, and extra
fields are ignored.

### Loop exhaustion

`on_exhaust: fail` (default) ends the run at the loop step, consistent with
"a failing step ends the run"; the automatic retry then applies, bounded by
the three-attempt cap. `on_exhaust: continue` records the loop
as finished-without-break and runs the steps after the loop.

## Runtime model

The loop is expanded at execution time, not stored pre-expanded, because the
number of iterations is only known while running.

- `runner.Step` gains `Loop *LoopSpec{ MaxIterations int; BreakWhen BreakWhen;
  OnExhaust string; Steps []Step }`.
- `RunSteps` runs a loop by iterating its child steps. Each iteration is tagged
  with a 1-based iteration number and each child gets a **step path**
  `loopName#i:childName` (e.g. `review-loop#2:check`). Top-level steps keep
  their bare name.
- After each full iteration the break condition is evaluated; if met, the loop
  ends successfully. If iterations reach `max_iterations` without a break,
  `on_exhaust` decides.
- A `gate:` inside a loop pauses the run exactly as today, but the checkpoint
  and resume target the **step path** so resume returns to the right iteration
  and child step.

## Gate / resume: the hard part

Today resume is name-based: `RunRequest.ResumeFromStep`, `presetStepIndex`,
`lookupGateIn`, and `RunResult.GateStep` all key on a step **name**, which is
unique per preset. A loop re-runs the same child names, so names are no longer
unique.

Design: introduce a step **path** = `loopName#iteration:childName`, unique per
executed step instance. The checkpoint records the path; `ResumeFromStep`,
`presetStepIndex`, and `lookupGateIn` resolve by path, falling back to bare
name for non-loop steps (so existing pipelines are unaffected). `run_stages`
(already keyed by position) and `run_progress` (keyed by name) gain iteration
awareness so repeated names do not collapse in the UI.

## UI

- Pipelines step editor: a `loop` step kind with `max_iterations`, `break_when`
  (file/value), `on_exhaust`, and a nested child-step list (add/reorder/remove).
- `pipelines_http.go` `pipelineSource` round-trips the `loop` block (else PUT
  silently drops it).
- Job view: the loop renders as one node showing `iteration i/N` and its child
  steps; `step-log.js` keys steps by path, not bare name, so iterations do not
  collapse.

## Out of scope (v1)

- Nested loops.
- Parallel steps inside a loop.
- Dynamic `max_iterations` (a fixed number per pipeline).
- Break conditions other than a JSON key/value in a control file.

## Rollout

Incremental, each a reviewable slice:

1. Schema + parser (`runner.Step.Loop`, `factory.go`, tests).
2. Runner execution (`RunSteps` loop + break + on_exhaust, tests).
3. Gate/resume by step path + checkpoints (engine, tickets, tests).
4. API + MCP job views expose iterations.
5. Web UI editor + job rendering + `pipelineSource` round-trip.
6. Docs (`docs/pipelines.md` recipe; drop the "no loops" line in `docs/factory.md`).