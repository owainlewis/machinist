# Plan: loop steps — implementation status & handoff

> **Working document.** Update the checkboxes as slices land.
> Repo: `~/Projects/machinist` (fork `MorenoS96/machinist`), branch `web/pipelines-editor`.
> Design rationale: `docs/designs/loop-steps.md`. Operator/skill context: `~/.pi/agent/skills/machinist/SKILL.md`.

## Feature

Pipelines get a `loop:` step kind that repeats a **group of steps** until a break
condition is met or retries are exhausted:

```yaml
- name: review-loop
  loop:
    max_iterations: 5            # required, >= 1
    break_when:                  # optional; defaults below
      file: review.json          # control file a step writes (default review.json)
      key: verdict               # top-level JSON string field (default verdict)
      value: accepted            # value that ends the loop (default accepted)
    on_exhaust: fail             # fail (default) | continue
    steps:
      - { name: review, run: review.sh }
      - { name: revise, run: revise.sh }
      - { name: check,  agent: check }   # check is an agent; writes simple JSON
```

Decisions locked with the user (2026-06-24 session):

- Break signal: the `check` agent writes a **simple JSON object**; loop reads
  `.<key>` and compares to `<value>`. Default `review.json` / `verdict` /
  `accepted` (reuses `internal/ship` constants — no new file format).
- Retry exhaustion: configurable `on_exhaust`, default `fail`.
- Loop body: a **group of steps**, editable in a **nested UI editor**.
- **All step kinds allowed inside a loop, including `gate:` and `trigger:`.**
- v1 out of scope: nested loops, parallel steps inside loops, dynamic
  max_iterations, non-JSON break conditions, overriding a base loop step via
  `extends:` (rejected with a clear error).

## Status

- [x] **Slice 1 — schema + parser** (this branch, uncommitted at time of writing)
- [ ] **Slice 2 — runner execution**
- [ ] **Slice 3 — gate/resume by step path**
- [ ] **Slice 4 — API + MCP job views**
- [ ] **Slice 5 — web UI (editor, round-trip, job rendering)**
- [ ] **Slice 6 — docs** (`docs/pipelines.md` recipe; drop the "no loops"
      line in `docs/factory.md`; workspace `~/Projects/machinist-workspace`
      example pipeline)
- [ ] Rebuild + deploy: `cd internal/controlplane/web && npm run build`,
      `go build -o bin/machinist ./cmd/machinist`,
      `cp bin/machinist ~/.local/bin/machinist` (plane must be stopped),
      `~/Projects/machinist-workspace/start.sh`

## Slice 1 — what exists now (all tests green, `go build ./...` OK)

| File | Change |
|---|---|
| `internal/runner/request.go` | `Step.Loop *LoopSpec`, `LoopSpec{MaxIterations, BreakWhen, OnExhaust, Steps}`, `LoopBreak{File,Key,Value}`, `LoopExhaustFail/Continue`, `Step.IsLoop()` |
| `internal/factory/factory.go` | `loop:` parsing + validation; recursive `parseStepList`/`parseLoop`/`parseActionStep`; named `rawStepYAML` (reused for loop children); `buildRunnerSteps`/`buildGate` recursive (gate position rules skipped inside loop bodies); `EffectiveStep`/`WithOverride`/`cloneLoop`/`applyLoopRunOverride`/`cloneRawLoop` loop-aware (deep clones; overrides reach loop children, gates skipped) |
| `internal/factory/loop_test.go` | happy path, custom break/exhaust, gate child, 11 validation errors, override recursion + no-mutation |
| `docs/designs/loop-steps.md` | design spec |

Key parser invariants (keep them): loop step may only set `name`/`before`/`after`/`loop`;
children parse with the normal rules minus `before`/`after` and nesting; names
unique per list; `break_when.file` validated with `protocol.ValidControlFileName`;
defaults filled in `parseLoop` using `ship.ReviewFile`/`ship.Accepted`.

**Known gap (deliberate):** the runner does not execute loops yet — a pipeline
with a loop currently parses but would run the loop step as an empty command.
Do not ship loop pipelines to a runner before slices 2+3.

## Slice 2 — runner execution (`internal/runner/workspace.go`, tests in `internal/runner/`)

Goal: `RunSteps` executes a loop step; no gate/resume yet (slice 3), but the
step-path naming must be introduced now so slice 3 lands on it.

- [ ] In `RunSteps`, when `step.Loop != nil`: run `step.Loop.Steps` in order,
      up to `MaxIterations` times. After each full iteration (all children
      succeeded), evaluate the break condition and stop the loop if met.
- [ ] **Break evaluation helper** (new, unit-testable, e.g.
      `loopBreakMet(controlDir string, b runner.LoopBreak) (bool, error)`):
      read `b.File` from the control dir, parse JSON, compare the top-level
      string field `b.Key` to `b.Value`. Missing file / bad JSON / other value
      → not met (loop continues). Match → loop ends successfully.
- [ ] **Iteration naming / step paths**: every executed step instance gets a
      unique display name `loopName#i:childName` (i is 1-based). Top-level
      steps keep bare names. This name is what lands in `events.jsonl`
      (`step.started`), stage results, and eventually `GateStep`/`ResumeFromStep`.
- [ ] `results`/`protocol.StageResult`: append one entry **per executed step
      instance** (loop children per iteration), name = the step path. Note
      `run_stages` is keyed by position and pre-sized `len(request.Steps)` —
      grow the slice instead (or pre-size with headroom); check
      `newEventLogForSteps(path, len(request.Steps))` in `internal/runner/events.go`
      — it sizes the event log to the step count; loops need it unbounded or
      generously sized (read how `capacity` is used there first).
- [ ] **Child failure inside a loop**: fail the job immediately (same as today),
      with checkpoint capture if `canCheckpointStep`-equivalent applies (a loop
      always runs after checkout in practice, but keep the guard honest).
- [ ] **Exhaustion**: after `MaxIterations` without a break:
      `on_exhaust: fail` → job fails at the loop step with a clear error
      ("loop review-loop exhausted 5 iterations without review.json verdict
      accepted"); `continue` → log it and proceed to the next step.
- [ ] Break evaluation reads control files; remember `readControlFile` trims —
      for JSON use the raw body (a trimmed JSON still parses, fine, but keep
      one code path).
- [ ] Gate children inside a loop: for slice 2, a gate child should still pause
      the run (State=StateWaiting) — but resume will be broken until slice 3,
      so gate children may be **rejected at runtime with a clear error** in
      slice 2 if implementing pause properly is too entangled; prefer doing it
      properly in slice 3 and leaving a `TODO(slice-3)` if needed. Decide when
      you get there; document the choice.
- [ ] Tests (`internal/runner/workspace_test.go` or new `loop_test.go`):
      - break on iteration 1 (file present from the start? note: check step runs
        inside the iteration, so break is evaluated after the last child),
      - break on iteration 3 with max 5 (fake steps writing the JSON),
      - exhaust + fail, exhaust + continue,
      - child failure aborts the job,
      - step paths appear in stage results / event log.

## Slice 3 — gate/resume by step path (the risky one)

Today everything keys on a **unique step name**: `RunRequest.ResumeFromStep`,
`RunResult.GateStep`, `tickets.runs.resume_from_step`,
`engine.presetStepIndex` (engine.go:~803), `engine.lookupGateIn` (engine.go:~1045),
`controlplane.presetStepIndex` (tickets_http.go:~506), checkpoint
`protocol.Checkpoint.FailedStep`, `run_progress` (keyed by step name).

- [ ] Introduce the step path as the canonical resume key:
      `loopName#i:childName`; bare name for top-level steps (unchanged).
- [ ] `captureCheckpoint(..., failedStep)` — pass the step **path** when the
      pause/failure is inside a loop.
- [ ] `engine.Complete` gate branch (`gateStepName`), `resolveTriggers`
      (engine.go ~826-853, iterates `preset.Steps[minStepIdx:maxStepIdx]` and
      checks `step.Trigger != nil` — must recurse into loop bodies for trigger
      steps and gate-skipped-range computation), `lookupGateIn` (find the gate
      by path; gates are now parseable inside loops via `buildRunnerSteps`).
- [ ] `tickets_http.go` approve/deny: the gate step name stored on the ticket
      becomes a path; `presetStepIndex` there must resolve paths.
- [ ] `run_progress`/`progress.note`: keyed by step name today; the loop child
      path is unique per instance, so existing rows still work — verify the
      UI/API don't assume names match preset step names 1:1 (`stepViews`,
      `presetStepsForTicket`).
- [ ] MCP `get_job` (`internal/controlplane/mcp_http.go`) — gate block + steps.
- [ ] Tests: extend `internal/engine/gate_test.go` (it has ~20 gate cases;
      add: gate inside a loop, approve → resumes at the right iteration's next
      child, deny → job fails, timeout path).

## Slice 4 — API + MCP views

- [ ] `tickets_http.go` `stepViews`/`presetStepView` (lines ~1247-1260): loop
      steps need a view shape (max_iterations, children, break_when,
      on_exhaust) — mirror in `pipelines_http.go` `pipelineSource`
      (**critical:** PUT round-trips through `pipelineSource`; any field not
      added there is silently dropped on save).
- [ ] Job detail: expose per-iteration stage results (paths) so the UI can show
      `iteration i/N`.
- [ ] `mcp_http.go` `buildMCPSteps` — loop shape.

## Slice 5 — web UI (`internal/controlplane/web/src/`)

- [ ] `pipelines.js`: add `loop` to `STEP_KINDS` + `stepKind()` precedence;
      `stepEditorState`/`applyStepEdits` for `loop.*` fields and a nested
      child-step list (add/remove/reorder — reuse `insertStep`/`moveStep`/
      `removeStepAt` logic recursively or a small list component).
- [ ] `step-editor-page.jsx`: loop config form (max_iterations, break_when
      file/key/value, on_exhaust select) + nested child editor.
- [ ] `job-page.jsx` + `step-log.js`: **fix name-keyed Maps** — `byName`,
      `seen`, `planned` and `key={step.name}` in `Run`/`Pipeline` collapse
      repeated names; key by the step path from stage results instead. Render
      a loop node with `iteration i/N` and expandable children.
- [ ] Tests: `pipelines-page.test.js`, `step-editor-page.test.js`,
      `step-log.test.js`, `live-pipelines.test.js` exist — extend each.
- [ ] Rebuild: `npm run build` embeds the UI into Go.

## Slice 6 — docs + workspace

- [ ] `docs/pipelines.md`: "Iterative review loop" recipe (the review-loop
      example above).
- [ ] `docs/factory.md`: remove/replace "There are no branches, loops or
      parallel steps" (~line 85); document the `loop:` block.
- [ ] `docs/run-api.md` + `docs/mcp.md`: new job-detail fields.
- [ ] Optional: convert `~/Projects/machinist-workspace/factory/presets/default.yaml`
      `revise.sh` single re-review into a real loop as the acceptance test
      (that workspace is a separate git repo — commit there too).
- [ ] End-to-end: submit a sandbox job with a loop pipeline against
      `MorenoS96/machinist-sandbox`; watch `events.jsonl` show
      `review-loop#1:check` etc.; kill a run at a loop-internal gate and approve.

## Conventions for the next session

- TDD per slice; `go test ./internal/factory/ ./internal/runner/ ./internal/engine/ ./internal/controlplane/`
  after each; `gofmt -w` before finishing; `npm test` in `internal/controlplane/web`
  for UI slices.
- Branch: keep working on `web/pipelines-editor` (or cut `web/loop-steps` off
  it). **Never push to main.** Commit slice-by-slice.
- The `check` agent for testing: add `factory/agents/check.md` in the workspace
  whose prompt says to write `{"verdict":"accepted"}` (or `revision_needed`) to
  `review.json` in `$MACHINIST_DIR`.
- Ponytail mode: keep slices minimal; no extra options beyond the spec above.