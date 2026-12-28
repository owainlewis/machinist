# Factory files

The factory is a directory of plain files on the control plane, normally `factory/` beside
`config.yaml`, in the same git repository. It is read at startup and reloaded on demand with
`machinist reload` — a restart is no longer needed after changing pipelines, agents, prompts,
scripts, automations, or reloadable `config.yaml` settings. An invalid factory stops startup,
or during `machinist reload` leaves the running control plane unchanged and reports the
problem. Runs already queued or running keep the job they started with.

Run `machinist factory validate` before starting or reloading. It reads the local
configuration (use `--config path/to/config.yaml` to select another file), checks the
factory files, and verifies the default pipeline and automation references against
that configuration. It exits nonzero on an error without opening the database,
calling integrations or running steps. It does not check live service access.

For a standalone factory in CI, run `machinist factory validate ./factory`. This skips
`config.yaml` and checks only the factory files. It needs no credentials and cannot
verify deployment-specific settings such as the repository list.

Only `server.listen`, `server.public_url`, `server.trusted_proxy_hops`, `server.database`,
`server.tls_cert`, `server.tls_key`, `auth.*`, and `notify.webhook` in `config.yaml` (plus
process environment variables such as `GH_TOKEN` and `LINEAR_*`) still need a control plane
restart; `machinist reload` names any of those settings when they differ and does not apply
them.

```text
factory/
  factory.yaml              all pipelines in one versioned file (default)
  agents/<name>.md          an agent: its harness, its model and its prompt
  scorers/<name>.md         optional post-completion scorer rubrics (opt-in)
  prompts/<name>.md         text every agent shares, such as rules.md
  scripts/<name>            shell scripts that steps run
  automations/<name>.md     YAML front matter and a prompt
  manifest.yaml             hashes of the shipped files as last installed
```

Keep what an agent is told in `agents/`, shell in `scripts/`, and pipelines to a short list
of steps that call them.

`machinist init` creates `factory/factory.yaml` with `schema_version: "1"`, optional `name` and
`description` display metadata, and a non-empty `pipelines:` mapping starting with `default`.
`factory/factory.yaml` also accepts optional `agent_defaults` (`harness` and optional `model`) to
fill missing `harness` and `model` settings across `agents/*.md` (`agent_defaults.model` requires
`agent_defaults.harness`). Each entry under `pipelines:` uses the same pipeline syntax as
standalone files in `pipelines/`.
Do not mix `factory/factory.yaml` with pipeline files in `pipelines/` or `presets/` (empty
directories are harmless). Re-running `machinist init`, checking for updates, and running
`machinist factory upgrade` respect the installed layout and never create competing pipeline files.

> [!NOTE]
> For backwards compatibility, Machinist still accepts directory-based `factory/pipelines/<name>.yaml`
> and legacy `factory/presets/<name>.yaml` (duplicate names across both directories are rejected)
> as well as `preset:` aliases in `trigger:`, `on_merge:`, and automation front matter.

## Upgrading shipped factory files

`machinist init` records the SHA-256 hash of each shipped file in `factory/manifest.yaml`.
When a newer Machinist binary ships updated factory files, the control plane warns at
startup and on the Settings page which files are out of date.

Run `machinist factory upgrade` from the configuration directory to apply them:

- Unedited files that match an older shipped hash are updated in place (respecting whether the
  factory uses `factory/factory.yaml`, `factory/pipelines/`, or legacy `factory/presets/`).
- Missing shipped files are created without introducing a second pipeline layout.
- Files your team has edited are never overwritten; Machinist prints a diff against the
  shipped version instead. Pass `--force` to overwrite edited files with the shipped copies.
- `factory/factory.yaml` is tracked as one unit: editing any pipeline or adding another pipeline
  in `factory/factory.yaml` opts the whole file out of automatic replacement rather than attempting
  to merge YAML edits.

Commit the updated files and `factory/manifest.yaml`, then run `machinist reload` (no restart needed).

## Migrating to `factory.yaml`

Migration is strictly opt-in: startup, `machinist init`, and `machinist factory upgrade` never
migrate a directory-based factory automatically.

To preview consolidating `factory/pipelines/*.yaml` and/or `factory/presets/*.yaml` into a single
`factory/factory.yaml` without changing any files:

```sh
machinist factory migrate            # uses config.yaml (or --config)
machinist factory migrate ./factory  # standalone factory directory
```

Preview verifies equivalent resolved behavior (steps, inheritance, inputs, gates, triggers,
routing, and automations) and refuses conflicts or invalid inputs without touching the factory.
Pass `--apply` to perform the switch:

```sh
machinist factory migrate --apply
```

Applying the migration:

- Copies all original `pipelines/*.yaml`, `presets/*.yaml`, and `manifest.yaml` (if present) into
  `factory/.migration-backup/` outside factory discovery (override with `--backup-dir`).
- Writes `factory/factory.yaml`, removes the migrated directory pipeline files from discovery,
  updates `factory/manifest.yaml` upgrade tracking, and re-validates the migrated factory.
- Is safe to repeat once consolidated (already-consolidated factories exit cleanly with no changes).

To recover or downgrade to an older Machinist binary that does not read `factory/factory.yaml`,
restore the original directory layout from the backup using the commands printed by
`machinist factory migrate` (also saved in `factory/.migration-backup/RESTORE.txt`), then run
`machinist factory validate` and `machinist reload`. Once you have verified the migration and
committed `factory/factory.yaml`, remove the backup directory and keep it out of git.

## Pipelines

A pipeline is a list of shell steps. A job names one pipeline, and every job of that pipeline runs
the same steps in the same order. `default_pipeline` in `config.yaml` (or its legacy alias
`default_preset`) picks the pipeline for jobs that do not name one.

```yaml
# factory/factory.yaml
schema_version: "1"

pipelines:
  default:
    description: Clone the repository, run Claude Code on the prompt and open one pull request.
    timeout: 60m          # all steps together; optional
    runs_on: [macos]      # optional; require runner labels (omit to match any runner)

    steps:
      - name: checkout
        timeout: 5m       # this step; optional
        run: checkout.sh

      - name: implement
        agent: implement   # runs factory/agents/implement.md

      - name: test
        idle_timeout: 30m # stop it after this long with no output; optional
        run: go test ./...
```

`description` is required: one sentence on what a job on this pipeline does. The New job form
shows it, with the steps, under the pipeline picker.

A step has one of `run`, `agent`, `gate`, or `trigger`. `run` is shell; use `run: |` for more
than one line. `agent` names a file in `agents/`, and the step runs `machinist agent <name>`.
`gate` pauses the job for human approval, and `trigger` starts a downstream pipeline as a linked
child job.

Each command step runs with `sh -e` in one workspace on one runner. The workspace starts empty,
so cloning the repository is a step like any other. Steps run in order. The first command
that fails ends its step and the job, and the steps after it are skipped. There are no
branches, loops or parallel steps. To review and then fix, write the review step and then
the fix step.

Each step is a new process. Steps hand work on through files in the workspace.

A step that prints nothing for its `idle_timeout`, 15 minutes unless the step sets one, is
stopped and the job fails saying so. So a hung agent frees its runner slot instead of
holding it until the run's deadline. An agent prints a line for each message and action,
so only a single tool call that long stays quiet; give such a step a longer `idle_timeout`.
A step that hits either timeout gets SIGTERM and five seconds to exit cleanly before it is
killed. Usage a harness reported before then is kept; one that reports cost only when it
finishes, such as Claude Code, shows none.

Claude Code can stop background subagents after ten minutes of waiting and still exit
successfully. For Claude agents, `machinist agent` sets
[`CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS`](https://code.claude.com/docs/en/env-vars) to
`0` unless the step environment already supplies a value. Claude Code 2.1.182 and later
then wait for background work, subject to Machinist's idle and execution timeouts.
This setting does not apply to direct shell calls to `claude`. A successful exit alone
cannot prove a change was made. Check required outputs in a shell step before publishing.

### Extending pipelines and overriding harness or model

To run the same steps on another harness or model without copying agent prompts or
scripts, set `extends`, `harness` and `model` in a pipeline:

```yaml
# pipelines.neon in factory/factory.yaml (or factory/pipelines/neon.yaml)
description: Default steps on Antigravity (Gemini 4 Neon).
extends: default
harness: agy
model: gemini-4-neon-high
```

`extends` inherits the base pipeline's steps, `timeout`, `harness`, `model`, `runs_on`, `inputs`,
`on_merge` and (when omitted) `description`. Set `runs_on:` on the child pipeline to replace the
inherited host labels (or `runs_on: []` to clear them and match any runner). Set `on_merge:` on
the child pipeline to replace the inherited merge triggers (or `on_merge: []` to clear them).
Child `inputs:` merge with inherited inputs (see [Pipeline inputs](#pipeline-inputs)). You can chain
`extends` across pipelines, override individual steps by name, and insert new steps with `before:`
or `after:` — for example, to add a cross-model review and revise loop using the shipped `review.sh`
and `revise.sh`:

```yaml
# pipelines.neon-opus-review in factory/factory.yaml (or factory/pipelines/neon-opus-review.yaml)
description: Default steps on Antigravity with Claude Opus review.
extends: neon

steps:
  - name: review
    after: implement
    timeout: 15m
    harness: claude
    model: opus
    run: review.sh
  - name: revise
    after: implement
    run: revise.sh
  - name: merge
    run: machinist merge --require-gate
```

To insert new steps at a specific point in an inherited pipeline, add `before: <step>` or
`after: <step>` to each new step:

```yaml
# pipelines.feature in factory/factory.yaml (or factory/pipelines/feature.yaml)
description: Write a spec, wait for approval, then run the default steps.
extends: default

steps:
  - name: spec
    before: implement
    agent: spec
  - name: approve-spec
    before: implement
    gate:
      message: Build this spec?
      details: spec.md
      timeout: 72h
```

Step placement rules in `extends`:

- `before:` and `after:` are mutually exclusive and only allowed on pipelines that use `extends`.
- They can only be used on **new** steps (not when overriding an existing step by name) and must
  name a step that exists in the base pipeline.
- Multiple new steps targeting the same anchor are inserted in declaration order, so `spec` and
  `approve-spec` above land in order directly before `implement` (and consecutive `after: checkout`
  steps land in order directly after `checkout`).

Override precedence is **job > step > pipeline > `agents/<name>.md` front matter > `factory.yaml` `agent_defaults`**:

- In consolidated factories (`factory/factory.yaml`), optional `agent_defaults` (`harness` and
  optional `model`) fills missing agent settings last. Every agent must still resolve to an
  effective harness or validation fails. The control plane materializes effective `agent_defaults`
  into each run's shipped `agents/<name>.md` files so separate runners do not need `factory.yaml`.
- Pipeline-level `harness` and `model` apply to every agent invoked inside the pipeline, whether
  the step uses `agent: <name>` or a shell script such as `review.sh`, `revise.sh` or
  `publish.sh`.
- Step-level `harness` and `model` override the pipeline for that step alone. Job-level `harness`
  and `model` overrides (from the New job form, Run API, MCP or automations) apply on top of the
  step. The runner passes the effective step override as `MACHINIST_HARNESS` and `MACHINIST_MODEL`,
  which `machinist agent` reads.
- **Harness switches:** Changing `harness` at any higher layer (job, step, pipeline, or an agent
  file switching away from `agent_defaults.harness`) without setting `model` drops any `model`
  inherited from the previous harness, and switching away from an agent's effective harness also
  clears any custom `command:` in the agent file, so a model name or binary from one harness is
  never passed to another. Setting the same `harness` without a `model` keeps the lower layer's
  `model` (and agent `command:`) for that harness.
- When extending a pipeline, a step in `steps:` whose `name` matches a base step updates that
  step in place: command steps keep their `run`/`agent` and timeouts unless replaced; gate
  overrides merge `message`, `timeout` and `details` onto an inherited gate; trigger overrides
  merge `vars` when keeping the same target pipeline or replace them when changing `pipeline`. A
  new step name must include `run`, `agent`, `gate`, or `trigger`, and is inserted at its
  `before:`/`after:` anchor or appended at the end.

The web app, runner routing and Dashboard model metrics all resolve and report the effective
`harness` and `model` for every step.

### Pipeline inputs

A pipeline can declare named string parameters beyond `repo` under `inputs:`:

```yaml
# pipelines.deploy in factory/factory.yaml (or factory/pipelines/deploy.yaml)
description: Deploy the merged main branch to staging, then to production after approval.
runs_on: [deploy]
inputs:
  environment:
    description: Where to deploy first
    default: staging
  release_tag:
    description: Release tag to stamp
```

Rules for pipeline inputs:

- **Naming:** Input names must match `^[a-z][a-z0-9_]*$` (lowercase letters, digits and
  underscores, starting with a letter). `repo` is reserved and cannot be declared in `inputs:`.
- **Required vs optional:** An input with no `default:` is **required** — callers must supply a
  non-empty value, or the request fails with `400 Bad Request`. An input with `default:` (including
  an explicit empty string `default: ""`) is optional and falls back to its default when omitted.
  Passing an undeclared input name also returns `400 Bad Request`.
- **Value limits:** Every default and runtime value must be valid UTF-8, contain no NUL bytes,
  and be at most `1024` bytes (`1 KiB`).
- **Environment variables:** Each declared input is injected into every step as
  `MACHINIST_INPUT_<UPPER(NAME)>` (for example `environment` becomes `MACHINIST_INPUT_ENVIRONMENT`),
  keeping a separate prefix from built-in `MACHINIST_*` variables.
- **Inheritance:** A pipeline using `extends:` inherits its base pipeline's `inputs:` and can add new
  inputs or override the `description` or `default` of an inherited input.
- **Non-interactive entrypoints:** Pipelines configured as `server.default_pipeline`,
  `linear.pipeline`, or `github_issues.pipeline` (or their legacy `preset` aliases) cannot declare
  required inputs (inputs without a `default:`), because issue trackers
  ([GitHub Issues](github-issues.md) and [Linear](linear.md)) cannot supply custom `vars`.
- **Where inputs are supplied:**
  - **Web app:** The **New job** form renders one field per declared input on the selected pipeline
    (pre-filled with defaults and marking required fields). Non-empty inputs are displayed on the
    job page.
  - **Run API & MCP:** Pass pipeline inputs in `vars` on `POST /machinist/run` (alongside `repo`) or
    on the MCP `run_job` tool (where `repo` stays a top-level argument).
  - **Automations:** File automations (`factory/automations/*.md`) accept an optional `vars:` YAML
    map in front matter (validated at load/reload time). UI/database automations store `vars` on the
    automation and accept per-run `vars` overrides when triggered via the UI or
    `POST /api/v1/automations/<name>/run`.
  - **Triggers:** `trigger:` steps and `on_merge:` pass matching parent inputs and explicit `vars:`
    to child pipelines.

### Approval gates

A `gate:` step pauses a job between steps so a person can review work (such as a spec or staging
smoke test) before continuing, without holding a runner slot while waiting.

Short form:

```yaml
- name: approve-production
  gate: Promote to production?
```

Full mapping form:

```yaml
- name: approve-production
  gate:
    message: Promote to production?
    timeout: 24h
    details: smoke-test.md
```

Gate fields and syntax rules:

- `gate` is mutually exclusive with `run`, `agent`, and `trigger`. Gate steps cannot set
  step-level `timeout`, `idle_timeout`, `harness`, or `model` (put `timeout` inside `gate:`).
- `message` is required: a non-empty UTF-8 string (trimmed, no NUL bytes, at most `1024` bytes).
- `timeout` is optional: a positive Go duration such as `24h` or `72h`. When omitted on a manual,
  Run API, MCP, GitHub Issues, or Linear job, the job waits until someone approves, denies, or
  cancels it.
- `details` is optional: a single safe filename inside `$MACHINIST_DIR` matching
  `^[A-Za-z0-9][A-Za-z0-9_.-]*$` (no `/`, no `..`, no symlinks), read as a regular file up to
  `64 KiB`. If the file was not written, `details` is empty; if it is non-regular or over
  `64 KiB`, the run fails.

Load-time placement rules (checked after `extends` expansion):

- A gate cannot be the **first** step of a pipeline.
- A gate cannot be the **last** step of a pipeline.
- If the pipeline has a `checkout` step, every gate must appear **after** `checkout`.

How pause and resume work:

1. **Checkpoint and pause:** When a runner reaches a `gate` step, it reads any configured
   `details` file and captures a workspace checkpoint containing the pinned base commit SHA,
   commits beyond that base, uncommitted worktree changes, Machinist control files, and the
   `details` file. Unlike failure checkpoints, if a gate checkpoint exceeds `4 MiB` or the git
   snapshot fails, the run fails immediately instead of parking an unresumable job. Otherwise the
   runner frees its slot, deletes its workspace, and the control plane moves the job to `waiting`.
2. **Notifications and visibility:** Waiting jobs appear in the Board's **Review** column with a
   `Gate` badge, increment the Dashboard's waiting count, and show a **Gate** panel on the job
   page (displaying `message`, `details` in a safe `<pre>` block, timeout info, and **Approve** /
   **Deny** controls with an optional reason). If `notify.webhook` is set, Machinist posts an alert
   with the static `gate.message` and job URL (never `details`). Jobs started from
   [GitHub Issues](github-issues.md) or [Linear](linear.md) also post a comment on the originating
   issue.
3. **Approve:** Approving (via the web UI, `POST /machinist/jobs/{id}/approve`, or MCP
   `approve_job`) requires `run` scope (`admin`/`member` users or `full`/`run` tokens). The control
   plane moves the job back to `working` and queues a resumed run starting at the step after the
   gate. Any online runner matching the pipeline's `runs_on` and harnesses runs `checkout`, restores
   the checkpoint against the exact pinned commit SHA so upstream pushes to `main` never swap the
   approved code, and continues from the next step. A job's overall timeout counts **running time
   only** — time spent waiting does not consume the timeout budget.
4. **Deny, timeout, or cancel:** Denying (with an optional reason), cancelling, or passing
   `gate.timeout` (swept automatically by the control plane) transitions the job from `waiting` to
   `cancelled` and queues no further runs.
5. **Automations and gates:** A job started by an automation can pause at a gate **only** when the
   gate declares a `timeout:` (so a scheduled job cannot block its schedule indefinitely). If an
   automated job reaches a gate with no `timeout:`, the control plane fails the job immediately.

### Triggers and `on_merge`

A pipeline can start downstream pipelines as independent, linked child jobs — either mid-pipeline with a
`trigger:` step, or automatically when its pull request merges with top-level `on_merge:`.

Step trigger (short and mapping forms):

```yaml
- name: start-tests
  trigger: gpu-tests

- name: start-deploy
  trigger:
    pipeline: deploy
    vars:
      environment: staging
```

Top-level `on_merge` (accepts a single mapping or a list of mappings; legacy `preset:` is also accepted as an alias for `pipeline:`):

```yaml
on_merge:
  pipeline: deploy
  vars:
    environment: staging
```

```yaml
on_merge:
  - pipeline: deploy
    vars:
      environment: staging
  - pipeline: notify-release
```

How triggers work:

- **Syntax rules:** `trigger` is mutually exclusive with `run`, `agent`, and `gate`, and cannot set
  `timeout`, `idle_timeout`, `harness`, or `model`.
- **What the child job receives:** Each triggered child job inherits the parent's `repo` and
  initial `prompt`, records `source: trigger` and `parent_id` (plus `source_url` linking to the
  parent job when `server.public_url` is set), and receives any parent `vars` whose names are
  declared in the child pipeline's `inputs:`, overlaid with the trigger's explicit `vars:`. Steps in
  the child job receive:
  - `MACHINIST_PARENT_JOB_ID`: the parent job's ID.
  - `MACHINIST_MERGE_SHA` (for `on_merge` triggers): the merge commit SHA landed on the base
    branch (works for merge commits, squash merges, and rebase merges).
- **Independent execution & credential isolation:** The child runs with its own `runs_on`,
  `timeout`, `harness`/`model`, and `steps` (for example, keeping deploy credentials only on
  `runs_on: [deploy]` runners). It can be inspected, rerun, or cancelled independently; cancelling
  a parent does not cancel already-started children.
- **Sandbox-safe execution:** `trigger` steps do not call back to the control plane mid-run, so
  they work identically on local, Docker, and Kubernetes runners with no network access inside
  sandboxes. The runner records triggered pipelines and reports them to the control plane when the
  run finishes or pauses at a gate, and the control plane creates each child idempotently.
- **When `on_merge` fires:** Fires once idempotently when the parent job's pull request transitions
  to merged (whether auto-merged by Machinist, merged by a person, or already merged when a run
  completes). It does not fire if the pull request stays open, closes without merging, was never
  opened, or if the parent job was `cancelled`.
- **Load-time checks and cycle detection:** Checked at factory load and reload after `extends`
  expansion: every target pipeline must exist, `vars` cannot set reserved `repo` or undeclared child
  inputs, every required child input must be supplied via `vars:` or declared on the parent pipeline,
  and the combined graph of `trigger` steps and `on_merge` edges must contain no cycles (a cycle
  such as `A -> B -> A` fails factory load/reload).
- **Parent/child links and reruns:** The parent's job page lists its direct children (ID, pipeline,
  state, link), the child's job page links back to its parent, and Board cards display each job's
  pipeline badge. Rerunning a parent from scratch can fire its `trigger` steps again; resuming after
  a gate skips earlier steps and does not re-fire pre-gate triggers.

### Worked example: Issue to production

`machinist init` continues to install only the `default` pipeline in `factory/factory.yaml`. To build an end-to-end
issue-to-production workflow with spec approval, PR auto-merge, and staged deploys on dedicated
deploy runners, add two pipelines under `pipelines:` in `factory/factory.yaml` (or as files in
`factory/pipelines/` if using the directory layout), plus `factory/agents/spec.md` and deploy
scripts in `factory/scripts/`:

#### `feature` pipeline

```yaml
description: Write a spec and wait for approval, then build it with the default steps and deploy once it merges.
extends: default
on_merge:
  pipeline: deploy

steps:
  - name: spec
    before: implement
    agent: spec            # factory/agents/spec.md writes $MACHINIST_DIR/spec.md
  - name: approve-spec
    before: implement
    gate:
      message: Build this spec?
      details: spec.md
      timeout: 72h
```

#### `deploy` pipeline

```yaml
description: Deploy a merged commit to staging, test it, and promote it to production after approval.
runs_on: [deploy]
inputs:
  environment:
    description: Initial deployment environment
    default: staging

steps:
  - name: checkout
    run: |
      checkout.sh
      git checkout --detach "${MACHINIST_MERGE_SHA:-origin/HEAD}"
  - name: deploy-staging
    run: deploy.sh "$MACHINIST_INPUT_ENVIRONMENT"
  - name: smoke-staging
    run: smoke-test.sh "$MACHINIST_INPUT_ENVIRONMENT" > "$MACHINIST_DIR/smoke.md"
  - name: approve-production
    gate:
      message: Promote to production?
      details: smoke.md
      timeout: 24h
  - name: deploy-production
    run: deploy.sh production
  - name: smoke-production
    run: smoke-test.sh production
```

How a job flows through these two pipelines:

1. Start a `feature` job from [GitHub Issues](github-issues.md), [Linear](linear.md), the web
   app, Run API, or MCP. It checks out the repo, runs
   `spec` to write `$MACHINIST_DIR/spec.md`, saves a checkpoint, frees its runner slot, and pauses
   at `approve-spec`.
2. A reviewer reads `spec.md` in the job's Gate panel and clicks **Approve**. Machinist resumes on
   any matching runner at `implement`, runs `publish`, `merge-gate`, and `merge`, and opens (or
   auto-merges) the pull request.
3. Once the pull request merges, `on_merge` starts a linked `deploy` child job with
   `MACHINIST_PARENT_JOB_ID` and `MACHINIST_MERGE_SHA` set. Only a runner advertising the `deploy`
   label claims it.
4. `deploy` checks out the exact merged commit, deploys and smoke-tests `staging`, writes
   `$MACHINIST_DIR/smoke.md`, and pauses at `approve-production`. Approving promotes that exact
   pinned commit to `production` and runs production smoke tests.

### Agents

An agent file says which harness runs it, which model to ask for, and what to tell it:

```markdown
---
harness: codex        # agy, claude, codex or pi (optional when factory.yaml sets agent_defaults.harness)
model: gpt-5-codex    # optional; inherits agent_defaults.model for the same harness, or the harness's default
command: /opt/codex   # optional; the program to run, if it is not on PATH
codex_sandbox: workspace-write # optional; native Codex workspace sandbox, approval never
---
Review the change on this branch...
```

When `factory/factory.yaml` sets `agent_defaults.harness`, an agent file may omit `harness:` (or
omit front matter altogether) to inherit `agent_defaults`, or set a different `harness:` to
override it without inheriting an incompatible `agent_defaults.model`. Without an effective
harness from either the agent file or `agent_defaults`, validation fails.

`machinist agent <name>` gives the agent a system prompt in three parts: where it is
working (the repository, the branch and the control directory), then `prompts/rules.md`
if there is one, then the agent file's prompt. The job's prompt is the work. It runs the
harness headless, prints its progress as it goes, and records the tokens and cost the harness
reports. The step fails when the agent exits non-zero.

For Codex, opt in to `codex_sandbox: workspace-write` in an agent file to use native
`codex -a never exec --sandbox workspace-write` rather than the legacy bypass invocation.
Omitting the field preserves existing behavior. The only supported value is `workspace-write`;
other harnesses and cross-harness overrides are rejected rather than silently dropping the explicit
sandbox choice. Model overrides still work. Keep the runner itself isolated and its signed-in
account deliberately scoped; a filesystem sandbox is not a substitute for runner isolation.
A custom `command:` remains an operator-trusted executable and receives the same selected flags.

| Harness | Runs |
| --- | --- |
| `claude` | `claude --print --output-format stream-json` with the system prompt appended to Claude Code's own |
| `codex` | `codex exec --json`, with the system prompt first in the message, since Codex takes no separate one |
| `pi` | `pi --print --mode json --no-session` with the system prompt appended to Pi's own |
| `agy` | Google's Antigravity CLI: `agy --print <prompt> --output-format stream-json --dangerously-skip-permissions`, with the system prompt first in the prompt, since agy takes no separate one. Gemini models such as `gemini-4-neon-high`. agy reports tokens but no cost |

The web app shows which agent runs each step, on which harness and model: on the New job
form, on the job page, and on running jobs on the board and the Runners page.
Machinist reads this from the step's `agent:` or from `machinist agent <name>` in its command
or in a script from `scripts/` that it runs. Once a step has run, it shows what actually ran,
which `machinist agent` records.

Each harness must be installed and signed in on the runner. To use a different agent for a
step, change `harness` in its file. To change what a step asks for, edit its prompt.

The shipped agents:

| Agent | Step |
| --- | --- |
| `implement` | Inspect relevant code and outline a brief plan, make the change with tests (a failing test first for a bug), run the repository's own checks without claiming a check passed unless it ran, self-review the diff before finishing, and commit. Never push, open a pull request or merge |
| `review` | Shipped for opt-in review pipelines (such as `cross-model-review.yaml`): review the branch without changing it, run the checks, and write `review.json`: a verdict of `accepted`, `revision_needed` or `human_decision_needed`, and findings marked unambiguous or not |
| `revise` | Shipped for opt-in review pipelines: fix the unambiguous findings and mark them addressed. `scripts/revise.sh` runs it only when the verdict is `revision_needed`, then runs `review` again |
| `publish` | Open one ready pull request with a summary, testing, optional review (only when `review.json` exists), and assumptions. It never pushes or merges. `scripts/publish.sh` pushes the branch first with `machinist push`, and runs it only when the branch has commits |
| `merge-gate` | Judge the final diff against `.machinist/merge-policy.md` from `origin/HEAD` (or `prompts/merge-policy.md`), without changing files or GitHub credentials, and write `merge-gate.json` (`approve` + `low` risk, or `human_review`). `scripts/merge-gate.sh` skips branches with no commits or unaccepted reviews |

When you opt into a separate review step (see [`cross-model-review.yaml`](../examples/pipelines/cross-model-review.yaml)),
it is worth most from a different model family than the one that wrote the change. If Codex or agy
is on your runners, set `harness: codex` or `harness: agy` on the `review` step or in `agents/review.md`.

The last step, `machinist merge`, is code, not an agent. The default pipeline runs
`machinist merge --without-review --require-gate`. It reads `review.json` (when present) and
`merge-gate.json`, posts the merge gate judgment as a comment on the pull request, hands the
pull request to the control plane and ends at once, so the run is over and its runner slot is
free while CI runs. The result says whether the pull request will merge or stays open, and
why. The job is `pr_ready` while the control plane watches the checks, about once a minute.
It merges the pull request with `gh pr merge` when all of these hold, and otherwise leaves it
open for a person:

- `github.auto_merge` is on. The control plane checks its own setting, whatever a step says.
- When a pipeline requires a review step (`machinist merge --require-gate`, without
  `--without-review`), `review.json` must be valid with verdict `accepted` (a missing review
  leaves the pull request open). The default single-agent pipeline passes `--without-review`,
  so no `review.json` is required.
- `merge-gate.json` (required by `--require-gate` in the default pipeline, and enforced whenever present) is valid with `decision: "approve"` and `risk: "low"`. Medium- or high-risk changes stay open for human review with the judgment commented on the pull request.
- Every check on the pull request passed. The control plane waits for them, and for checks
  to start, up to two and a half minutes, before it treats the repository as having none. A
  failed check fails the job, even when the pull request would have stayed open anyway.

- The pull request's head is still the commit the merge step saw, or the one
  the control plane's own branch update made from it. A commit pushed after the run
  leaves the pull request open for a person.

When the merge step hands over a pull request whose `review.json` verdict is `accepted`, the
control plane sets the commit status `machinist/review` (success) on the head the step saw,
only when it is the commit `scripts/review.sh` or `scripts/revise.sh` recorded in
`reviewed-head` before reviewing. Custom review scripts must record it the same way, or no
status is set. Run tokens cannot set statuses; the control plane's token needs **Commit
statuses: Read and write**, and without it jobs run as before with no status.

Make `machinist/review` a required status check in branch protection and an unreviewed commit
cannot merge, also when a person merges. This includes the commit made by the control plane's
own branch update, so such a pull request then waits for a new review. The verdict and the
recorded commit are written inside the run, so this guards against commits nobody reviewed,
not against a malicious step.

The merge names the head commit whose checks passed, so GitHub refuses any other. A branch
that fell behind its base is updated, up to three times, and every check must pass again on
the new head. It merges with the first of a merge commit, a squash and a rebase that the
repository allows, so squash-only and rebase-only repositories work without a setting. With a
GitHub App the control plane merges with the app's token, and otherwise with its own
`GH_TOKEN`, so that token needs to be able to merge.

### PR Steward

When a watched pull request fails a CI check (for example, a compile or test failure after a
parallel pull request merged) or hits a merge conflict (`DIRTY` merge state or a conflicting
branch update), **PR Steward** automatically shepherds the pull request back to green instead
of immediately failing or abandoning it:

- Up to `github.steward_retries` times per job (default `2`, `0` disables, max `5`, persisted
  in the database across control-plane restarts), the control plane clears the old check watch,
  records a timeline entry naming the failed check or conflict, and requeues a follow-up run on
  the **same branch**.
- The follow-up prompt tells the agent to fetch `origin`, merge the job's target base ref (`origin/<base_branch>` when `base_branch` is set, or `origin/HEAD` otherwise), resolve any
  conflicts, inspect and fix the failing check, run local checks, and commit on the branch so
  the run pushes the update and re-runs `merge-gate` (and `review`, when configured).
- **Safety guardrails:** PR Steward never runs if a person pushed commits to the branch after
  the last run's head commit, or if the pull request was already merged or closed.
- **Metrics:** Automatic steward retries are not counted as human `reruns` touches in Dashboard
  metrics. Once `github.steward_retries` is exhausted, Machinist falls back to marking the job
  `failed` (on CI failure) or leaving the pull request open (on merge conflict) and notifies
  a person.

In opt-in review pipelines (such as [`cross-model-review.yaml`](../examples/pipelines/cross-model-review.yaml)),
the reviser does not judge its own fixes. `scripts/review.sh` removes any `review.json`
before the review runs, and fails the step if the review writes none. `scripts/revise.sh`
keeps the first review as `first-review.json` and runs the review again on the fixed branch,
and only that verdict counts. When the first review accepted the change, no revise agent
runs.

`machinist verdict` prints the verdict, for scripts like these. `machinist gate` validates and prints `merge-gate.json`.

### Merge gate and policy

The default pipeline runs a read-only `merge-gate` step (`scripts/merge-gate.sh`) after `publish` and before `merge`:

- **Blast-radius judgment:** Code quality and tests are verified in `implement` (and any opt-in `review` step), and CI runs before merge. `agents/merge-gate.md` (pinned to `haiku` by default for low cost and latency) inspects `git diff "${MACHINIST_BASE_REF:-origin/HEAD}...HEAD"` and decides whether the change is reversible, low-risk work (`decision: "approve"`, `risk: "low"`) or needs a person (`decision: "human_review"`, `risk: "medium"` or `"high"`).
- **Default policy:** `prompts/merge-policy.md` approves normal, reversible engineering work (features, UI updates, bug fixes, refactors, tests, documentation) and requires human review for high-blast-radius or hard-to-revert changes (database migrations/schema changes, auth/session/token/secrets logic, billing or breaking public APIs, CI/deployment/dependency upgrades, or weakening tests/safety checks).
- **Per-repository override (security invariant):** Commit `.machinist/merge-policy.md` to a repository's default branch to override `prompts/merge-policy.md` for that repository. The agent **always** reads it from the repository's default branch via `git show origin/HEAD:.machinist/merge-policy.md` — never from the working tree, the PR branch, or a custom target `base_branch` (`$MACHINIST_BASE_REF`) — so neither a pull request nor a target feature branch can weaken its own merge policy. See [Merge policies](merge-policies.md) for copy-paste starter policies (`conservative`, `balanced`, `fast-startup`, `strict-fintech`).
- **Credential isolation & deterministic tripwire:** `scripts/merge-gate.sh` unsets `GH_TOKEN` and `GITHUB_TOKEN` before running the judge agent, skips branches with no commits or unaccepted reviews, and runs `machinist gate --tripwire` so plain Go code forces `human_review` (`high` risk) for workflow files (`.github/workflows/`), merge-policy edits, SQL migrations, or newly skipped tests — regardless of what the model returned.
- **PR comments, outcome labels & observe mode:** `machinist merge` posts the Merge Gate judgment as a comment on the pull request via `gh pr comment` and applies an outcome label (`merge-gate:auto-merge`, `merge-gate:human-review`, `merge-gate:tripwire`, or `merge-gate:observe`). Setting `github.auto_merge: false` acts as **observe mode**: the gate still evaluates every pull request and comments its judgment without merging anything.
- **Opting out:** In a custom pipeline without a `merge-gate` step, use `machinist merge --without-review` (or `machinist merge` if you include a `review` step), without `--require-gate`.

`machinist push` pushes the job's branch. When GitHub rejects the push, for example because
the token cannot change workflow files, the step fails with GitHub's answer. The job fails,
says why, and the merge step never runs. A job whose branch has no commits pushes nothing
and is done without a pull request.

The runner removes the workspace when the run ends, so a rejected push first saves the
change: `git format-patch` of the commits beyond `$MACHINIST_BASE_REF` (defaulting to `origin/HEAD`), written to `change.patch` in
the control directory. `format-patch` skips merge commits, so when the branch has one, for
example where the job merged the base branch in to resolve a conflict, the patch is one commit
of everything the branch changed since it forked from `$MACHINIST_BASE_REF`, resolution included.
The control plane keeps it with the run, and the job page links to it. Download it and apply
it with `git am`, then push it yourself, without running the agent again. Any step can leave `change.patch` the same way. A patch over 4 MiB is not kept.

When any step fails, the job's result is the step's error and the last line the step wrote
to stderr.

### Prompts and scripts

Every run carries the factory's `agents/`, `prompts/` and `scripts/` to the runner, so they
work on any runner, local or Kubernetes. They are written under `$MACHINIST_DIR`, and
`$MACHINIST_DIR/scripts` is first on `PATH`, so a step runs a script by its file name.
Together they must be under 4 MiB.

`prompts/rules.md` holds the rules for every agent: run headless, record guesses in
`assumptions.md`, follow the repository's instructions. `scripts/checkout.sh` clones the
repository and switches to the job's branch.

### Live output from an agent

`machinist agent` turns each harness's event stream into one line per message or action
as it happens:

```
Claude Code started with <model>
▸ Read internal/server.go
▸ Run go test ./...
Finished after 12 turns in 3m10s, $0.42
```

Lines that start with `▸` are actions. The job page shows the latest one as what a running
job is doing. `machinist agent` also records the tokens and cost the agent reports, so the
job page and the dashboard can count them. The runner collects usage at the end of
a step. The [Run API](run-api.md) adds it to the job totals when the run ends. A zero
token count during a long build does not tell you whether the agent is idle. Check
the latest action and step log for progress.

If Claude reports tokens without a price, the step shows “cost not reported”, just
as it does for Codex and agy. An explicit zero price counts as a known cost. A
partial total ends in `+`. An agent
with no `model:` shows the model its harness said it started with. To run some other command from
a `run` step with the same live lines, wrap it: `machinist agent-log -- <command>`. Output
that is not Claude Code's stream passes through unchanged.

Step names are letters, digits, hyphens and underscores, and are unique in a pipeline.

### What a step gets

| Variable | Value |
| --- | --- |
| `MACHINIST_REPO` | The job's repository, as `owner/name` |
| `MACHINIST_BRANCH` | `machinist/<job id>`, the branch for the job's work |
| `MACHINIST_BASE_BRANCH` | The job's optional target base branch (e.g. `develop`, `release/1.2`), or empty when targeting the repository's default branch |
| `MACHINIST_BASE_REF` | `origin/<base_branch>` when `base_branch` is set, otherwise `origin/HEAD` |
| `MACHINIST_JOB_ID` | The job's ID |
| `MACHINIST_PRESET` | The pipeline's name |
| `MACHINIST_DIR` | The control directory, outside the workspace |
| `MACHINIST_INPUT_<NAME>` | Value of each declared pipeline input (`<NAME>` upper-cased), such as `MACHINIST_INPUT_ENVIRONMENT` |
| `MACHINIST_PARENT_JOB_ID` | The parent job's ID, when the job was started by a `trigger` step or `on_merge` |
| `MACHINIST_MERGE_SHA` | The merge commit SHA landed on the base branch, when the job was started by `on_merge` |
| `MACHINIST_HARNESS` | Effective harness override for the step, when set by the pipeline, step or job; read by `machinist agent` |
| `MACHINIST_MODEL` | Effective model override for the step, when set by the pipeline, step or job; read by `machinist agent` |
| `MACHINIST_AUTO_MERGE` | `"true"` or `"false"`, from `github.auto_merge` in `config.yaml` |
| `GH_TOKEN` | The runner's GitHub token, for `gh` and `git` |
| `GIT_AUTHOR_*`, `GIT_COMMITTER_*` | The bot's name and email |

A step also gets the variables in the runner's `env` list. See
[Runners](runners.md#what-steps-can-use).

The prompt is the job's request. It is on stdin and
in `$MACHINIST_DIR/prompt.md`. A step need not read it.

### Control files

Steps talk to Machinist through files in `$MACHINIST_DIR`. It is outside the workspace,
so a commit never picks them up. Each file must be a regular file of at most 64 KiB.

| File | Effect |
| --- | --- |
| `result.md` | When every step passes, its text is the job's result. Without it the result is "Every step passed." |

Steps run headless and nothing can answer a question mid-step (use a [`gate:` step](#approval-gates)
when a job should pause between steps for human approval). `prompts/rules.md` tells the agent to
make the smallest reasonable choice and list each one in `assumptions.md` in the control directory.
The publish step adds that list to the pull request under **Assumptions**.

After a job ends, Machinist looks for an open pull request on `MACHINIST_BRANCH` and records
its number on the job.

`init` installs one pipeline, `default`: `checkout`, `implement`, `publish`, `merge-gate`, and
`merge`. A job that names no pipeline uses it. Add a pipeline only when a job needs different
steps, such as a cross-model review step, separate test, approval gate, or deploy step. See
[Pipeline recipes](pipelines.md) for copy-paste starter pipelines.

## Automations

Automations can be created directly on the **Automations** page in the web app (stored in the control plane database) or checked into `factory/automations/<name>.md`:

```markdown
---
schedule: "0 9 * * 1-5"   # optional; omit for manual-only
timezone: UTC
repo: owner/name
base_branch: develop      # optional; defaults to the repository's default branch
pipeline: default         # legacy alias: preset
harness: codex            # optional; agy, claude, codex or pi
model: gpt-5-codex        # optional
runs_on: [linux, gpu]     # optional; overrides the pipeline's runs_on
vars:                     # optional; pipeline input values (validated against pipeline inputs)
  environment: staging
---
The prompt goes here.
```

Quote `schedule`, because a cron line can start with `*`. Omit `schedule` (and `timezone`) for a manual automation that runs only when triggered by hand or via API.

`repo` must be in `github.repositories` (or added in Settings → Projects for UI-managed automations), `pipeline` (or its legacy alias `preset`) must name a pipeline, and `vars` (when present) must satisfy that pipeline's declared `inputs:`. Missed scheduled runs collapse into one, and no job starts while the automation's last one is active (including while `waiting` at a gate). An automated job can pause at a `gate:` step only if that gate sets a `timeout:` so it cannot stall its schedule indefinitely; reaching a gate with no `timeout:` fails the automated job immediately. To run one now, open **Automations** in the web app, or call `POST /api/v1/automations/<name>/run` with a token and an optional JSON body (`prompt`, `repo`, `pipeline`, `harness`, `model`, `runs_on`, `vars`) to override fields for that run only. Every run appears as a normal job on the **Jobs** page.

## Editor schema

Consolidated `factory/factory.yaml` files have an offline JSON Schema at
[`docs/schemas/factory.v1.schema.json`](schemas/factory.v1.schema.json). Point your editor's YAML
language server at the local file for autocomplete and structural validation without network calls:

```yaml
# yaml-language-server: $schema=../docs/schemas/factory.v1.schema.json
schema_version: "1"
```

Cross-file references (agents, scorers, pipeline inheritance, and automations) are checked offline
by `machinist factory validate` and on live reload via `machinist reload`.

## Post-completion scorers

Post-completion scoring is **off by default**. Teams using the consolidated `factory/factory.yaml`
layout can opt in per pipeline by adding a Markdown rubric under `factory/scorers/<id>.md` and
referencing its file stem in `scorers: [<id>]` (at most one scorer per pipeline). Child pipelines
inherit `scorers:` from their parent unless they override it or set `scorers: []` to disable
scoring. Directory-based `factory/pipelines/*.yaml` layouts cannot opt in.

See [`examples/scorers/`](../examples/scorers/) for a complete working example (`quality.md` and
`factory.yaml`).

```markdown
---
name: Request fit
harness: codex
model: gpt-5-codex        # optional; never inherits builder overrides
sampling_rate: 25         # integer 0..100, default 100; 0 disables calls
passing_score: 2          # score >= passing_score passes
labels:
  - {value: missed, score: 0}
  - {value: partial, score: 1}
  - {value: met, score: 2}
---
Compare the original request with the completed diff and explain the label in one sentence.
```

How sampled scoring works:

- **Frozen per run.** Machinist freezes the opt-in choice and exact rubric bytes (with SHA-256
  digest) when the parent run starts, before live reloads can edit or remove the rubric.
- **Stable sampling.** Sampling is deterministic per `(run_id, scorer_id)`. `sampling_rate: 0` or
  sampled-out runs incur zero GitHub commit fetches and zero harness calls.
- **Pinned post-merge evidence.** Scoring runs only after a job durably merges (`state=done`,
  `pr_state=merged`, latest agent run `succeeded`, not cancelled). The control plane fetches the
  pinned single-parent commit diff (`<= 64 KiB`, non-empty, non-binary) and sends it with the
  original request entry (`<= 64 KiB`) as untrusted evidence. Missing, stale, ambiguous
  (multi-parent), binary, or oversized evidence skips scoring with zero harness calls.
- **Structured reply & bounded execution.** The scorer runs with its own independent timeout and
  writes one bounded JSON object `{"label":"<declared-label>","reason":"<one sentence>"}` to
  `$MACHINIST_DIR/result.md`. Machinist derives `score` and `passed`.
- **Isolated observations, no gating or retries.** Observations persist separately from parent job
  and run status (with parent run ID, commit SHA, rubric revision, model, duration, reported
  tokens, and cost — leaving unknown cost unknown). Invalid output, timeout, cancellation, or
  scorer storage failures never change job or merge outcomes and never trigger automatic retries.
- **Read API & retention.** Observations are readable by authenticated callers with `read` access
  (`viewer`, `member`, `admin`, and read/run/operator tokens; runner tokens are denied) via
  `GET /api/v1/tickets/{id}/scores`, `GET /machinist/jobs/{id}/scores`, and the `scores` field on
  job detail responses (omitted when no observations exist). Deleting a job removes its scorer
  snapshots and observations; blob retention (`PruneRunBlobs`) prunes aged rubric snapshots once no
  active scorer evaluation references them while retaining compact observation records.

### Trust implications

Under the v1 trusted-runner model (see [SECURITY.md](../SECURITY.md#trust-model)), a scorer runs on
your trusted runner like any other agent step:

- A scorer step has writable ephemeral workspace, control, home, and temp directories (or the OS
  user's real `$HOME` on local runners with `login: true`), outbound network access (subject to
  Docker or Kubernetes egress proxy allowlists), and the runner's configured `env:` model
  credentials.
- A prompt cannot enforce read-only behavior. Use trusted factories only.
- Because the control plane collects the bounded commit diff and dispatches scorer runs with an
  empty `repository` and no `github_token`, GitHub App deployments pass no repository token to
  scorer runs. However, if a runner host or Kubernetes Secret exposes `GH_TOKEN` or host CLI
  credentials (`login: true`), a scorer step runs under the same trust boundary as other steps on
  that runner.
- Teams needing stronger scorer isolation should leave scoring disabled.
