# Pipeline recipes

`machinist init` ships one starter pipeline (`default`) in [`factory.yaml`](../examples/factory/factory.yaml),
so every new install starts simple. When a workflow needs different models, human approval
gates, parameterized inputs, linked deploys, or human-only pull requests, add a recipe under
`pipelines:` in `factory/factory.yaml` (directory-based `factory/pipelines/` and legacy
`factory/presets/` also remain supported) and run `machinist reload`.

Every recipe in [`examples/pipelines/`](../examples/pipelines/) is automatically validated against
`factory.Load` in `go test ./examples/...`.

## Recipe gallery

Pick the closest match and add it under `pipelines:` in `factory/factory.yaml` (or copy it into `factory/pipelines/` if using the directory layout):

| Recipe | Best for | Features used | Extra files needed |
| --- | --- | --- | --- |
| [`verify-before-publish.yaml`](../examples/pipelines/verify-before-publish.yaml) | Requiring Go tests before publish | `extends: default`, `before:`, `run:` | Go toolchain on the runner |
| [`cross-model-review.yaml`](../examples/pipelines/cross-model-review.yaml) | Catching blind spots with a second model family | `extends: default`, `after:`, step `harness` / `model` and `run:` override | None (requires `codex` or `agy` on runners) |
| [`spec-and-build.yaml`](../examples/pipelines/spec-and-build.yaml) | Larger features where a person signs off on the plan first | `extends: default`, `before:`, `gate:` with `details` and `timeout` | Copy [`agents/spec.md`](../examples/pipelines/agents/spec.md) to `factory/agents/spec.md` |
| [`ship-and-deploy.yaml`](../examples/pipelines/ship-and-deploy.yaml) | Automatically deploying once a PR merges | `extends: default`, `on_merge:` with `vars` | Include [`staged-deploy.yaml`](../examples/pipelines/staged-deploy.yaml) too |
| [`staged-deploy.yaml`](../examples/pipelines/staged-deploy.yaml) | Staged rollouts with isolated deploy credentials | `runs_on: [deploy]`, `inputs:`, `MACHINIST_MERGE_SHA`, `gate:` | Your `deploy.sh` and `smoke-test.sh` in `factory/scripts/` |
| [`release-cut.yaml`](../examples/pipelines/release-cut.yaml) | Parameterized release cuts with downstream handoff | Required & optional `inputs:`, `gate:`, `trigger:` step | Include [`staged-deploy.yaml`](../examples/pipelines/staged-deploy.yaml) too |
| [`pr-only-observe.yaml`](../examples/pipelines/pr-only-observe.yaml) | High-sensitivity repos or trial runs that never auto-merge | `extends: default`, step `run:` override (`MACHINIST_AUTO_MERGE=false`) | None |
| [`rsi-observe.yaml`](../examples/pipelines/rsi-observe.yaml) | Scheduled 1-PR recursive self-improvement ticks that never auto-merge | `extends: default`, conditional `review` / `revise`, `label-rsi`, `MACHINIST_AUTO_MERGE=false` | Copy [`automations/rsi-nightly.md`](../examples/automations/rsi-nightly.md) to `factory/automations/` |

See [Factory files](factory.md) for the full pipeline syntax and rules, and
[Merge policies](merge-policies.md) for tuning `.machinist/merge-policy.md`.

## Skills, subagents and required checks

Keep reusable guidance with the repository being changed. For example, commit a
review checklist as `.claude/skills/review/SKILL.md` for [Claude Code](https://code.claude.com/docs/en/skills)
or `.agents/skills/review/SKILL.md` for [Codex](https://developers.openai.com/codex/skills/).
Follow the harness conventions for front matter. The harness discovers skills after
checkout. Machinist does not install them.

Personal skills under `~/.claude/skills/` or `~/.agents/skills/` depend on the home
directory visible to the harness. [Local runners](runners.md#local-runner) use a
private home unless `login: true` shares the runner account's home, including its
credentials. Prefer repository skills over broadening access. Docker and Kubernetes
jobs have their own environments.

For optional feedback, add instructions like these to `agents/implement.md` when
your harness supports headless delegation:

> Ask a subagent to review the diff for missed requirements. Wait for its findings
> before finishing. Fix confirmed problems and rerun the affected tests. If review
> is unavailable, record that in assumptions.md.

A subagent runs inside the step and shares its time budget. Check the harness's
headless behaviour and [idle timeout](factory.md#pipelines). For a separate review
verdict that the merge step checks, use [cross-model review](#cross-model-review).

For a required command, add [verify-before-publish.yaml](../examples/pipelines/verify-before-publish.yaml)
under `pipelines:` in `factory/factory.yaml` (or copy it into `factory/pipelines/`). Replace `go test ./...` with the repository's check if needed.
Run `machinist factory validate`, then `machinist reload` and select the new pipeline.
A failing command stops the run before the publish step. The recipe inherits the
default merge policy. Keep required CI checks in branch protection.

## Cross-model review

**File:** [`examples/pipelines/cross-model-review.yaml`](../examples/pipelines/cross-model-review.yaml)

Extends the single-agent `default` pipeline with `extends: default`, inserts `review` (running
the shipped `review.sh` on a second model family: `harness: codex`, `model: gpt-5-codex`) and
`revise` (`revise.sh`) after `implement`, and overrides `merge` to `machinist merge --require-gate`
so `review.json` is enforced — without duplicating any scripts or agent prompts.

To review with Google Antigravity instead of Codex, change the `review` step to
`harness: agy` and `model: gemini-4-neon-high`. See
[Extending pipelines and overriding harness or model](factory.md#extending-pipelines-and-overriding-harness-or-model).

## Spec with approval gate

**Files:** [`examples/pipelines/spec-and-build.yaml`](../examples/pipelines/spec-and-build.yaml) and
[`examples/pipelines/agents/spec.md`](../examples/pipelines/agents/spec.md)

Uses `extends: default` and `before: implement` to insert two steps in order before any code is
written:

1. `spec` runs `factory/agents/spec.md` to write `$MACHINIST_DIR/spec.md`.
2. `approve-spec` checkpoints the workspace, frees the runner slot, and moves the job to
   `Waiting` (in the Board's **Review** column with a `Gate` badge).

A reviewer reads `spec.md` in the job's **Gate** panel and clicks **Approve** (or calls
`POST /machinist/jobs/{id}/approve`) to resume at `implement`, or **Deny** to cancel. Time spent
waiting never consumes the pipeline's `timeout`, and setting `timeout: 72h` on the gate also makes
the pipeline safe for scheduled automations. See [Approval gates](factory.md#approval-gates).

## `on_merge` staged deploy with `runs_on`

**Files:** [`examples/pipelines/ship-and-deploy.yaml`](../examples/pipelines/ship-and-deploy.yaml)
and [`examples/pipelines/staged-deploy.yaml`](../examples/pipelines/staged-deploy.yaml)

Splits coding and deployment across two pipelines for credential isolation:

- `ship-and-deploy` extends `default` and declares `on_merge: { pipeline: staged-deploy, vars: { environment: staging } }`. Once the pull request merges (auto-merged or merged by a person), Machinist idempotently starts a linked `staged-deploy` child job with `MACHINIST_PARENT_JOB_ID` and `MACHINIST_MERGE_SHA` set.
- `staged-deploy` pins `runs_on: [deploy]` so only dedicated deploy runners holding deployment credentials can claim it. It checks out `${MACHINIST_MERGE_SHA:-origin/HEAD}`, deploys and smoke-tests `$MACHINIST_INPUT_ENVIRONMENT`, pauses at `approve-production` showing `smoke.md`, and promotes that exact pinned commit to production once approved.

Because `staged-deploy` only declares an optional `environment` input (`default: staging`), it
can also be run standalone from **New job**, the [run API](run-api.md), or an automation. See
[Triggers and `on_merge`](factory.md#triggers-and-on_merge).

## Parameterized `inputs` workflow with `trigger`

**Files:** [`examples/pipelines/release-cut.yaml`](../examples/pipelines/release-cut.yaml) and
[`examples/pipelines/staged-deploy.yaml`](../examples/pipelines/staged-deploy.yaml)

Shows how to parameterize a pipeline with both required and optional `inputs:` and chain a
mid-pipeline `trigger:` step:

- `release_tag` has no `default:`, making it **required** (callers must supply it in **New job**, `vars` in `POST /machinist/run`, MCP `run_job`, or an automation's `vars:`; omitting it returns `400`).
- `environment` defaults to `staging`.
- Steps read inputs as `$MACHINIST_INPUT_RELEASE_TAG` and `$MACHINIST_INPUT_ENVIRONMENT`.
- After `approve-release` passes, the `start-deploy` step runs `trigger: staged-deploy`, forwarding matching parent inputs (`environment`) without needing network access from the runner sandbox.

> [!NOTE]
> Pipelines that declare required inputs (inputs with no `default:`) cannot be assigned to
> `server.default_pipeline`, `linear.pipeline`, or `github_issues.pipeline` (or their legacy
> `preset` aliases), because issue trackers cannot prompt for custom inputs.

See [Pipeline inputs](factory.md#pipeline-inputs).

## PR-only / observe workflow

**File:** [`examples/pipelines/pr-only-observe.yaml`](../examples/pipelines/pr-only-observe.yaml)

Extends `default` and overrides the `merge` step with
`MACHINIST_AUTO_MERGE=false machinist merge --without-review --require-gate`. Even when `github.auto_merge: true`
is enabled globally in `config.yaml`, jobs on this pipeline:

1. Run `implement`, `publish`, and `merge-gate` as usual.
2. Post the merge-gate judgment comment and outcome label (`merge-gate:observe`,
   `merge-gate:human-review`, or `merge-gate:tripwire`) on the pull request.
3. Always leave the pull request open in **Review** (`Needs you`) for a person to merge.

Use this recipe for sensitive repositories, new team rollouts, or when you want observe mode
per job instead of turning off `github.auto_merge` globally. If you do not want merge-gate
evaluation or comments at all, define a pipeline whose steps end at `publish`.

## Recursive self-improvement (RSI) observe workflow

**File:** [`examples/pipelines/rsi-observe.yaml`](../examples/pipelines/rsi-observe.yaml) (paired with [`examples/automations/rsi-nightly.md`](../examples/automations/rsi-nightly.md))

Extends `default` for bounded, scheduled Recursive Self-Improvement ticks (see [RSI.md](../RSI.md)):

1. Runs a fresh read-only `review` + `revise` pass when `implement` produces commits (and skips review, publish, labeling, and merge-gate cleanly when the stop rule leaves zero commits and writes an audit summary to `$MACHINIST_DIR/result.md`).
2. After `publish` opens the pull request, `label-rsi` applies the `RSI` label if it has `GH_TOKEN`. Docker runners skip labeling and continue to the merge gate.
3. Overrides `merge` with `MACHINIST_AUTO_MERGE=false machinist merge --require-gate` so scheduled RSI pull requests always wait for human review, even when `github.auto_merge: true`.

## Installing and reloading recipes

Add a recipe as a named entry under `pipelines:` in `factory/factory.yaml` (or, for a directory-layout factory, copy the file into `factory/pipelines/`), then validate and reload:

```sh
machinist factory validate
machinist reload
```

`machinist reload` validates the updated factory and activates the new pipeline immediately
without restarting the control plane or interrupting running jobs.
