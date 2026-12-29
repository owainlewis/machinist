# Is your software factory ready?

A factory is ready when you can submit a small piece of work and verify its result without
steering an interactive coding session. Start with one repository, one runner, and a small
representative job. Use [observe mode](merge-policies.md) until you have inspected real results.

## The readiness checklist

| Check | What to verify |
| --- | --- |
| Clear inputs | Each job has a repository, a concrete request and an observable result. Resubmitting the same API request key returns the same job, not a second one. |
| Repeatable execution | Commit the config, pipelines, prompts and scripts. Run `machinist factory validate`. Inspect the job's steps, runner and agent/model metadata. Validation alone does not test service access. |
| Independent checks | Configure required repository CI and add explicit shell test steps where useful. An agent's claim that tests passed is not independent evidence. The default pipeline includes self-review and a risk judgment, not independent code review; add the opt-in [cross-model review pipeline](pipelines.md) when needed. |
| Controlled delivery | Verify scoped credentials and branch protection; keep the merge policy on the default branch. In observe mode, all PRs stay open for a person to decide. With auto-merge enabled, the default delivery path needs an approved low-risk gate, passing checks and an unchanged PR head. GitHub must actually permit and confirm the merge. |
| Failure and recovery | Exercise a red required check, a high-risk change and a cancelled or interrupted run on a disposable repository. Inspect the reason, attempt history and actual PR state. PR Steward retries are bounded; a lost runner can restart the job from its first step. Do not assume exactly-once side effects. |
| Evidence and ownership | Record the job ID, pipeline, commit, actual GitHub PR/check result and any human decision. Compare results with the acceptance criteria before expanding job volume or access. |

See [Security](../SECURITY.md), [Merge policies](merge-policies.md), [Runners](runners.md) and
[Pipeline recipes](pipelines.md) for the underlying controls. This is an operator checklist,
not a certification badge or an additional enforcement feature.

## Prove the delivery boundary

After the [quick start](../README.md#quick-start), use a disposable protected repository to
try one low-risk change with green checks and one deliberately failing check. For a
configuration with automatic merging enabled, verify a confirmed GitHub merge in the former
case and no merge while the latter remains red. Test a high-risk verdict too: the PR should
stay open for a person. Keep the submitting client separate from the control plane; reopen
the job later using the same job ID.

To exercise the local implementation without credentials or model spend, the source checkout
has `just verify-merge-journey` (run `npm ci` in `internal/controlplane/web` first).
It uses a real local control plane and runner, a temporary Git remote, fake model and GitHub
commands, and UI tests. These are synthetic pass, hold and failure cases, not evidence of
live model quality, GitHub production access or throughput.

## Measure accepted work, not activity

Start with a representative batch of comparable tasks. Record the baseline and repeat after
one pipeline change. Use the same task mix, repository rules and time window; include failures,
cancelled runs and work returned for human review. Do not adjust the quality bar to get a
higher merge rate.

- **Delivered:** distinct PRs confirmed merged; separate those that still need a person.
- **Speed:** time to merge and run/queue time, rather than how many agents started.
- **Intervention:** human touches per PR, waiting gates and repeated attempts; note why work
  needed help.
- **Cost:** reported spend and tokens, including repeated attempts; use cost per merged PR
  when available. Some harnesses do not report cost; missing values are unknown, not zero.
- **Quality:** check actual diffs, required CI, regressions and rework after merge. A green
  gate is not proof of correctness.

Machinist's Overview, Models and Spending dashboards show recorded activity and spend.
Use job history and GitHub to verify individual outcomes. Record the sample size, configuration,
dates, and unverified results alongside any claimed improvement. A small local fixture is
useful evidence of behavior, not a benchmark against another product.
