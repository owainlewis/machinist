# Plan: a loop paused at a gate must keep its break condition

## What and why (one paragraph)

`docs/factory.md` and `docs/pipelines.md` both promise that "a `gate:` inside a loop
pauses the job exactly like a top-level gate, and approving it resumes at the right
point of the right iteration". That promise is false: when a run resumes inside a
`loop:` step, the loop's break condition is lost, so the resumed run re-runs every
remaining iteration instead of ending the loop. The repo's own plans are finished
(`docs/designs/loop-steps-plan.md` marks slices 1–6 done; the only unchecked box is a
deploy/sandbox step a coding job cannot do; the failure-fixer poller lives in the
operator workspace, not the repo), so per rule 2 of the job prompt the next logical
step is this untested, documented-but-wrong behaviour. `control/research.md` contains
the repro (real e2e runs on HEAD `b82ac9ee`) and `control/proposed-patch.diff` the
validated shape of the fix; the split below implements it red-green.

## Two root causes (both reproduced with the e2e harness)

1. **Restore ordering.** `runLoopStep` (`internal/runner/loop.go:107-125`) restores the
   checkpoint lazily, right before the *resumed child*. `loopBreakMet` is evaluated at
   the end of each iteration (`loop.go:162`). When a gate pauses at the end of
   iteration 1, the control-plane resume target is the first child of iteration 2
   (`internal/controlplane/tickets_http.go:789`, `nextStepAfterLoopGate`), so the
   restore happens *after* iteration 1's children are marked resumed — and iteration 1
   never gets its break check against the restored control files.
2. **Capture scope.** `captureCheckpoint` only persists
   `protocol.CheckpointControlFiles` (`internal/protocol/protocol.go:73-80`:
   review.json, first-review.json, assumptions.md, merge-gate.json) plus a gate's
   `details` file. A loop's `break_when.file` is arbitrary (docs: "A missing file …
   keeps the loop going"), so a custom break file such as `verdict.json` is never
   saved in the checkpoint at all. Observed: `res1.Checkpoint = {"failed_step":
   "rev#1:approve"}` with no `control_files`.

## Design decisions

- **Restore once, at the top of the loop step.** Mirror what a top-level resume
  already does (`internal/runner/workspace.go:248-256`) and delete the `restored`
  flag and its branch. Restoring before the break check of the resumed iteration is
  equivalent to restoring before every break check, and it is one fewer moving part.
  Restore failure fails the job at the loop step, the same error shape the lazy
  branch produced.
- **Capture only the break file, not every control file.** Checkpoints are size-capped
  (`protocol.MaxPatchBytes`) and the existing design deliberately lists a few files.
  `readCheckpointControlFiles` already skips empty names (`checkpoint.go:232-234`)
  and missing files (`checkpoint.go:240-245`), so passing an optional
  `loop.BreakWhen.File` is harmless for loops without one.
- **Variadic extra files on `pauseAtGate`.** `captureCheckpoint` is already variadic;
  `pauseAtGate` gains `extraControlFiles ...string` appended *outside* the
  `if step.Gate.Details != ""` block (inside it the break file would be silently
  dropped when the gate has no details file). Existing call sites keep working
  unchanged.
- **No change to resume-target computation.** `nextStepAfterLoopGate` already returns
  the right sibling/iteration; only the runner's state is wrong.
- **Red-green per repo convention.** Tests are written first and must fail on HEAD
  before the fix lands. `AGENTS.md` requires a `docs/designs/` spec only for
  multi-ticket features; this is a single bug fix with tests, so no new spec.
- **Commit style:** `fix: <one-line symptom>` with a `Symptom / Root cause / Fix` body
  (see `32517ada`, `6f063540`). No CHANGELOG entry — recent fix PRs do not touch it.
  Never push to main.

## Subtasks

1. **Fix the loop-gate resume and write the runner tests for it** (files:
   `internal/runner/loop.go`, `internal/runner/workspace.go`, `internal/runner/loop_test.go`).
   Tests first, then the ~15-line fix. Independent of 3.
2. **End-to-end proof** (files: `internal/e2e/loop_gate_test.go` only). **after 1**,
   because the test only passes with the fix in place.
3. **Docs** (files: `docs/factory.md`, `docs/pipelines.md`). Runs in parallel with 1.

Ordering rationale: 1 and 3 touch disjoint files and can start immediately. 2 is a
new package with its own harness, but it asserts behaviour 1 creates, so it waits.

## Verification

- `go build ./...`
- `go test ./internal/runner ./internal/engine ./internal/controlplane ./internal/tickets`
  (`go test ./internal/runner` ≈ 16 s; full suite on HEAD is green — verified).
- Subtask 2 additionally: `go test ./internal/e2e` (≈ 115 s).
- `just check` (frontend + format-check + vet + staticcheck + race tests + build) before
  the PR; the frontend is untouched.

## Resolved (auto) — questions I could not ask a human

- Resolved (auto): is a loop "exhausted" when its last iteration's gate is approved?
  `nextStepAfterLoopGate` resumes at the step *after* the loop, so the loop is marked
  skipped and `on_exhaust: fail` never fires. Read as intended (the human ended the
  loop); out of scope for this fix, and named as a follow-up in result.md.
- Resolved (auto): capture only the break file, not all control files — checkpoint size
  caps and the existing explicit allow-list.
- Resolved (auto): restore at the start of the loop step rather than before each break
  check — equivalent, simpler, matches the top-level resume path.
- Resolved (auto): nested loops are unsupported (docs say so), so the extra capture does
  not need recursion.
- Resolved (auto): `break_when` always has a file name in practice (factory defaults at
  `internal/factory/factory.go:1122`, `1551`), and an empty name is skipped by
  `readCheckpointControlFiles`, so both cases are safe.
- Resolved (auto): no CHANGELOG entry, matching this fork's recent fix PRs.

## Sources read and gaps

Read: README, AGENTS.md, CLAUDE.md, ARCHITECTURE.md, `docs/factory.md` §Loop steps
(307-368), `docs/pipelines.md` §Iterative review loop (109-141),
`docs/designs/loop-steps-plan.md`, `docs/designs/failure-fixer.md`,
`internal/runner/loop.go`, `internal/runner/loop_test.go` (10 tests; the only gate test,
`TestLoopGatePausesAtStepPathAndResumesInSameIteration` at line 262, writes the break
file *after* the gate, so it never exercises the bug), `internal/runner/checkpoint.go`,
`internal/runner/workspace.go`, `internal/protocol/protocol.go`,
`internal/controlplane/tickets_http.go`, `internal/e2e/run_test.go` helpers.
The Obsidian vault was not searched for this task beyond the repo plans: the job's
subject is a repo bug and `research.md` already distilled the reading. No source was
unreadable.

## plan.json

```json
{
  "task": "fix-loop-gate-resume-loses-break-condition",
  "repo": "MorenoS96/machinist",
  "summary": "A loop step that pauses at a gate loses its break condition on resume, so the resumed run re-runs every remaining iteration instead of ending the loop. Two causes: the checkpoint is restored lazily, after the resumed iteration's break check would have run, and the loop's custom break_when.file is never captured in the checkpoint. Fix both, write the missing runner tests first (red-green), add an end-to-end test, and state the behaviour in the docs.",
  "open_questions": [],
  "subtasks": [
    {
      "id": 1,
      "title": "Make a loop resume keep its break condition, with runner tests written first",
      "prompt": "Bug: when a run resumes inside a loop: step after a gate pause (or after a failed loop child), the loop's break condition is lost, so the resumed run re-runs every remaining iteration instead of ending the loop. Work only in internal/runner/ (loop.go, workspace.go, loop_test.go). Do NOT touch internal/engine, internal/controlplane, internal/tickets, the web UI, docs, or nextStepAfterLoopGate.\n\nContext. docs/factory.md 'How a loop runs' promises that a gate: child pauses the job exactly like a top-level gate and approving it resumes at the right point of the right iteration. In internal/runner/loop.go, runLoopStep restores the checkpoint lazily, only right before the resumed child (the `restored := resume == nil` flag and the `if resume != nil && !restored && iteration == resume.iteration && childIdx == resume.childIdx { restoreCheckpoint(...) }` block), while loopBreakMet(workspace.Control, loop.BreakWhen) is evaluated at the end of each iteration. Because the control plane resumes at the first child of the NEXT iteration after a loop-internal gate, the restored control files are never present when the resumed iteration's break check runs. Separately, captureCheckpoint (internal/runner/checkpoint.go) only persists protocol.CheckpointControlFiles plus the gate's details file, so an arbitrary break_when.file (e.g. verdict.json) is never saved in the checkpoint at all.\n\nStep 1 — write the tests first, in internal/runner/loop_test.go, using the helpers already in that file (initBareRemote(t), checkoutScript(bare), stepsRequest(...Step), run(t, req) (RunResult, Workspace), stageNames(result), loopStep(name, max, onExhaust, children...)). Add four cases, each of which must FAIL on HEAD before you change any non-test code:\n  (a) A loop (max_iterations 3, on_exhaust fail) whose first child writes the break file (review.json with {\"verdict\":\"accepted\"}) and whose second child is a gate: the run pauses at rev#1:approve; after a resume at the step path the gate pauses at (the first child of iteration 2, i.e. rev#2:seed), the loop ends and the run succeeds with no second iteration executed — the stage list must contain only checkout, rev#1:<child> entries and any step after the loop.\n  (b) A gate that is the LAST child of the iteration: the pause resumes at the first child of the next iteration and the loop must end immediately (no rev#2:* stages).\n  (c) The pause checkpoint contains the custom break_when file: give the loop break_when file verdict.json key verdict value accepted, have a child write it before the gate, and assert the checkpoint's ControlFiles includes verdict.json with the accepted body.\n  (d) A failing loop child's checkpoint contains the custom break_when file too.\nRun `go test ./internal/runner` and confirm the new tests fail (red) before proceeding.\n\nStep 2 — the fix, in the two files:\n  - In runLoopStep, when resume != nil, restore the checkpoint once at the top of the step (before the iteration loop), failing the job at the loop step with 'restore checkpoint: %v' on error, and delete the `restored` flag and its lazy branch entirely.\n  - Pass loop.BreakWhen.File as an extra control file for captures inside the loop: pauseAtGate(ctx, request, childStep, workspace, log, loop.BreakWhen.File) and out.runActionChild(..., deadline, loop.BreakWhen.File), which passes it to captureCheckpoint(workspace, request.Branch, request.BaseBranch, childStep.Name, breakFile).\n  - Give pauseAtGate (internal/runner/workspace.go) a variadic extraControlFiles ...string parameter and append it to extraFiles OUTSIDE the `if step.Gate.Details != \"\"` block, so a gate without a details file still captures the break file. All existing callers keep working unchanged.\n\nStep 3 — green: `go build ./...` and `go test ./internal/runner ./internal/engine ./internal/controlplane ./internal/tickets` must pass, and ideally `just test` (go test -race ./...). The full suite is green on HEAD, so any failure is yours.\n\nCommit on the task branch with this repo's style: subject `fix: <one-line symptom>` and a body with `Symptom:` / `Root cause:` / `Fix:` sections (see commits 32517ada and 6f063540). Never push to main. In the commit body note that a loop whose last-iteration gate is approved is treated as ended (on_exhaust never fires) — that is intended and out of scope."
    },
    {
      "id": 2,
      "title": "End-to-end test: approve a loop gate and the job finishes with one iteration",
      "after": 1,
      "prompt": "Add one end-to-end test that proves the loop-gate fix for a real job. Put it in a new file internal/e2e/loop_gate_test.go and touch nothing else.\n\nUse the existing e2e harness in internal/e2e/run_test.go exactly as other tests do: startWith(t, options{factory: func(t, dir) {...}}) to build the system, writeFile for fixture files, s.store.CreateTicket, s.waitForState(t, id, state), s.call(t, method, path, body) for HTTP (gate approval is POST /api/v1/tickets/<id>/approve), and stepStates(run) to compare stage states.\n\nThe job: a pipeline with a checkout step, a loop: step (max_iterations 3, on_exhaust fail, break_when file review.json / verdict / accepted) whose children are (1) a command that writes {\"verdict\":\"accepted\"} to $MACHINIST_DIR/review.json, (2) a gate: step, then a step after the loop. The run pauses at the gate (StateWaiting, gate step named by its step path, e.g. rev#1:approve). Approve the gate. Assert the ticket reaches done and that the run's step list contains only the first iteration's children (rev#1:*) plus the step after the loop, and NO rev#2:* or rev#3:* entries. This is the behaviour the docs promise and the fix makes true; without the fix the loop re-runs iterations 2 and 3.\n\nDo not add new fixtures, helpers, or factories. Verify with `go test ./internal/e2e` (about 115 s) plus `go build ./...`; `go test ./internal/runner ./internal/engine ./internal/controlplane ./internal/tickets` should still be green. If subtask 1's fix is not present in your checkout, say so in result.md rather than weakening the test. Commit with the repo's `fix:`/`test:` subject style and a Symptom / Root cause / Fix body."
    },
    {
      "id": 3,
      "title": "State in the docs that the break file is saved in the checkpoint",
      "prompt": "One documentation change, in docs/factory.md and docs/pipelines.md only. Do not touch any Go file.\n\nIn docs/factory.md, section 'Loop steps' -> 'How a loop runs' (the numbered list around line 330-360), make items 2 and 3 true as written by adding one sentence stating that the loop's `break_when` file is saved in the checkpoint when a child fails or a `gate:` child pauses the job, so approving the gate resumes with the break condition intact and the loop does not re-run iterations it already completed. Match the surrounding voice: short, declarative, second person-free, no headings added.\n\nIn docs/pipelines.md, section 'Iterative review loop' (around lines 109-141), where it says a gate inside a loop pauses the job like any other and approving it resumes at the right point of the right iteration, add the same fact in one sentence and keep the existing link to factory.md#loop-steps.\n\nVerify by reading the edited sections in context and running `go build ./...` (no code changes). Commit with subject `docs: <what the docs now say>`."
    }
  ]
}
```
