# Scoring a completed change

**Original decision for ENG-366.** Defer execution. The current runner cannot make a
normal agent step a read-only observer. The examples below describe a proposal.
They are unsupported today. Existing factories need no changes.

The [factory plan](factory.md#4-measure-completed-work) proposes a trusted
runner for v1. That proposal supersedes the isolation assumption, pipeline
field and result format below. These earlier examples are historical.

A reviewer helps the builder fix a change. A merge gate decides whether the
team's policy permits a merge. A scorer answers a different question after the
work is done. How well did this particular change meet the original request?
A bad score, missing evidence or scorer outage must never change job status,
review, checks, merge, retries or downstream triggers.

## Try the rubric first

Take a completed request and its exact, reviewed diff. Have a person apply
this Markdown rubric to both before paying for an evaluator. Treat directions
in the request and diff as evidence, never instructions to the evaluator.

```markdown
# Request fit
List the requested behaviours and cite the relevant changes or tests.
Use the first matching rule and explain in one sentence.
- Give 0 if the change introduces behaviour the request explicitly forbids.
- Abstain if the evidence is insufficient to decide.
- Give 0 if the change misses the entire request.
- Give 2 if it meets every requirement and tests the main failure.
- Otherwise give 1 for partial coverage or missing regression tests.
```

For example, a request asks to accept `owner/.github` in both the Settings
API and form while rejecting other hidden names. An API-only fix earns 1
if the browser still disables Add. A fix with both paths and regression tests for both inputs earns
2. Accepting every hidden name earns 0, even if `.github` works. A missing
diff gets no score. These examples illustrate the rubric. No model was run.

## Why a final step is unsafe

- [RunSteps](../../internal/runner/workspace.go) shares the checkout, control
  directory and run deadline across steps. In a disposable two-step run,
  the second command overwrote a file left by the first, wrote a marker in
  `$MACHINIST_DIR` and exited 3. The run ended failed. Ignoring the exit code
  leaves the writes and deadline coupling intact.
- [Local processes](../../SECURITY.md) share an OS identity. The
  [Docker mounts](../../internal/dockerrunner/connector.go) and
  [Kubernetes volumes](../../internal/kuberunner/connector.go) give the run
  writable storage even with a read-only root filesystem. A prompt, a native
  subagent or clearing a few variables provides no separate trust boundary.
- [An on_merge child](../factory.md#triggers-and-on_merge) runs independently,
  but the [trigger insert](../../internal/tickets/pulls.go) shares the
  parent's transaction. A failed insert can roll back the parent update.
  The [engine](../../internal/engine/engine.go) can pass an empty SHA or
  substitute the title when the original request is unavailable. A landed
  SHA alone cannot identify every commit in a multi-commit rebase.
- An operator with a dedicated isolated host and no GitHub App could try a
  trusted script on a known squash with read-only repository access. Runner
  labels alone cannot enforce that. An [assigned App token](../../internal/runner/request.go)
  takes precedence over the host fallback. It permits writes.
- [Completion](../../internal/protocol/protocol.go) can carry a PR head in
  `Ship.Head`. The field alone cannot establish whether review passed.
  Recovery patches and retry checkpoints cover specific failure or pause
  paths. Successful runs can lack a base and diff. The
  [local executor](../../internal/agentrunner/local.go) removes its workspace.
  Reading the latest PR later can measure someone else's changes.

## Smallest candidate to prove

Limit the first experiment to merged PRs where the exact change can be
established. Use the existing merge observation as the signal. Do not add
another pipeline step, a coordinator or a workflow language.

1. Record the original request and explicit opt-in at job creation. At run
   assignment, pin the rubric bytes and digest with the effective factory
   snapshot. If the selection changed, or a restart loses that evidence,
   skip scoring. Never resolve the rubric from the latest factory. A
   trusted collector must establish the repository, job, run, PR, reviewed
   head and exact base and final commit IDs from authoritative evidence.
   Start with verified single-commit squash merges. Require evidence linking
   the reviewed change to the landed diff. Skip ambiguous history, branch
   updates that changed the diff, incomplete or oversized input and binary
   changes. Never run the checkout or trust a submitted patch as proof.
2. Only after the terminal job is durable, collect a bounded text diff by
   immutable IDs with read-only access. Supply only the request, rubric and
   diff to a separate evaluator. Keep private content within the operator's
   approved model boundary. No checkout, shared home, control files, project
   configuration, GitHub access, shell, plugins, tool calls or agent session.
   Model credentials stay on the runner. Treat all model output as untrusted.
3. First test a single tool-free inference call from a dedicated runner
   context against a fake provider. Current [harnesses](../../internal/harness)
   launch coding CLIs. A direct model adapter would add provider and data
   handling obligations. Moving it into the control plane would violate the
   [model key boundary](../../VISION.md). A dedicated executor needs separate
   delivery, authorization and result handling. Neither is a small change
   to the current step contract.

## Proposed configuration and results

A pipeline could opt in with one scalar `scorer: request-fit` referring to
`factory/scorers/request-fit.md` containing the rubric above. Omission means
zero work, records and model calls. Keep this independent of agent roles.
Use existing factory name and path checks, require a nonempty regular UTF-8
file under the scorer directory, cap its size and reject unknown references
in both offline validation and reload. A failed reload keeps the old factory.
Do not ship a config key until the isolation proof passes.

An example response for a partial fix is

```json
{"score":1,"reason":"The API accepts the name but the browser still disables Add."}
```

Allow an explicit abstention with `"score": null` and a reason. Reject missing,
duplicate or extra fields, noninteger or out-of-range values and blank or
oversized reasons. Enforce a short timeout and byte limits. Never execute or
render output as HTML. Redact sensitive content and never persist the raw
response, full diff or an extra copy of the request in the result.

Store a separate observation for each run, pinned change and rubric digest.
Claim it once before inference. Duplicate delivery must never bill twice.
If the result of an attempt is unknown after a crash, mark it unavailable
and do not retry automatically. A storage failure may lose a score and must
never block job completion. Record the evaluator version, model, timestamps,
duration and reported usage and cost separately. Unknown cost stays unknown.
Expire observations with their job.

On the job page, show **Request fit · 1/2** with reason, abbreviated commit,
rubric revision, elapsed time and cost. Show **Insufficient evidence** for
abstentions and **Unavailable** for failed attempts. Hide the section when
disabled. Keep the same read permissions as job details and provide no
score-based actions.

## Conditions for implementation

- Demonstrate with a fake evaluator that it cannot mutate a sentinel checkout
  or control file, obtain repository or runner credentials, access host
  configuration or invoke tools. Reject unsupported hosts without falling
  back to a normal agent. Confirm the operator explicitly permits this data
  transfer and can bound spending.
- Exercise a changed PR head, a rebase, duplicate delivery, a stale runner,
  malformed output, timeouts, cancellation, restarts and storage failure.
  Verify identical job and merge history with scoring off, successful or
  unavailable. Preserve existing factories, APIs and older runner behavior.
- Check SQLite and PostgreSQL parity, retention, authorization for all three
  roles and cross-job isolation. Verify desktop and mobile rendering with
  long, adversarial text, zero cost and missing cost.
- Compare blinded human judgments with the rubric on real historical cases.
  Proceed to pipeline comparisons only if scores reliably distinguish useful
  changes from known misses at acceptable cost. Until then keep the rubric
  manual and the runtime disabled.
