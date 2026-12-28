# <img src=".github/assets/machinist-mark.svg" alt="" width="34" align="top"> Machinist

**Turn agent-written code into reliably shipped software.**

Machinist is the execution engine for AI software delivery. Coding agents, issue trackers and
scheduled jobs submit work to a shared queue. Your runners execute the pipeline you define
and record what happened, through to a confirmed merge or a change that needs a person.
It runs on your infrastructure and is early-access, open-source software.

```text
Claude Code / Codex / other callers / issue trackers
                         |
                     Job queue
                         |
         Runner: checkout -> implement -> publish
                         |
             Merge policy + GitHub checks
                         |
        Confirmed merge | Waiting | Held | Failed
```

Install on Linux or macOS and [run your first job](#quick-start):

```sh
curl -fsSL https://machinist.sh/install.sh | sh
```

Machinist is not another chat interface. You choose the coding agent, model and host; the
factory defines how work gets verified and delivered. See the
[factory readiness checklist](docs/factory-standard.md) to measure whether it is working.

<a href=".github/assets/machinist-explainer.mp4"><img src=".github/assets/machinist-explainer.png" alt="Watch how Machinist works: a 28-second walkthrough showing a merged pull request, the Jobs board, live agent logs, a human approval gate, spend telemetry, and self-hosted runners." width="100%"></a>

## Install

The install command above installs the latest stable release for Linux or macOS
(`amd64` / `arm64`), verified against the release SHA-256 checksums.

On Windows, run Machinist in Docker instead. See [Run with Docker](docs/docker.md).

To install the latest automated nightly build from `main` instead:

```sh
curl -fsSL https://machinist.sh/install.sh | MACHINIST_CHANNEL=nightly sh
```

Upgrade an existing install in place:

```sh
machinist update            # latest stable release
machinist update --nightly  # latest nightly build (alias: machinist upgrade)
```

<a id="quick-start"></a>

## Quick start

**First job: open a small pull request, inspect the evidence, then decide how to merge.**

This uses the installed binary (or [build from source](docs/development.md)), one local runner,
and a disposable GitHub repository you control. Prepare the repository with an initial commit
and required CI checks on its protected default branch. Start with a dedicated GitHub login
with access limited to that repository, and run the control plane and runner on a trusted
local machine. Local agents can read the credentials and files available to the runner's
OS user; see [Security](SECURITY.md) before using real team repositories.

1. Install Git, the GitHub CLI and Claude Code. Authenticate the GitHub CLI and Claude Code
   first; the starter factory uses Claude Code. Create a separate configuration directory:

   ```sh
   gh auth status
   mkdir my-machinist && cd my-machinist
   git init
   machinist init --repo owner/name --handle "$(gh api user --jq .login)" --login
   ```

   Replace `owner/name` with your disposable repository. In the generated `config.yaml`,
   set `github.auto_merge: false` (observe mode) for the first job. Validate the factory:

   ```sh
   machinist factory validate
   TOKEN=$(machinist token create "$USER")
   echo "$TOKEN"
   ```

   The token is a credential: keep it in your local session, not in screenshots, logs or git.
   Validation checks the configuration and references, not live service access.

2. Start the control plane and runner in two terminals, both from the configuration directory:

   ```sh
   GH_TOKEN=$(gh auth token) machinist start
   ```

   ```sh
   GH_TOKEN=$(gh auth token) machinist runner start
   ```

   The control plane prints `http://127.0.0.1:7331`. The runner logs the harnesses it found.

3. Open that address, sign in with the operator token, and select **New job**. Choose the
   repository and enter a small, checkable request such as:

   > Add a short Getting started section to README.md with the existing test command.
   > Do not change application code or CI. Done when the command is documented correctly
   > and the repository checks pass.

   Select **Start job**. Alternatively submit the same job from the terminal where you created
   `$TOKEN`:

   ```sh
   curl -sS -X POST http://127.0.0.1:7331/machinist/run \
     -H "Authorization: Bearer $TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"key":"first-job","vars":{"repo":"owner/name"},"prompt":"Document the existing test command in README.md. Do not change application code or CI."}'
   ```

4. Open the job from **Jobs**. Inspect its step output, pull request, merge-gate decision and
   reason. Review the actual diff and required checks on GitHub. In observe mode Machinist
   leaves the PR open. If it is acceptable, merge through GitHub and verify the merged state.
   Otherwise correct or close it without merging.

   After that first result, use the [factory readiness checklist](docs/factory-standard.md)
   before turning on automatic merging. With auto-merge enabled and an eligible low-risk
   verdict, Machinist hands off the PR to the control plane; it waits for passing checks and
   confirms the merge, or records why the job needs attention. GitHub branch protection
   still decides what is allowed to merge.

**What was installed?** Commit the configuration and factory files to a repository you
control, not the private state or credentials. Run commands from the configuration directory
(or pass `--config`).

```text
config.yaml          the control plane
runner.yaml          a local runner
factory/factory.yaml the default pipeline
factory/agents/      harness, model and prompt for each agent
factory/prompts/     rules and merge policy
factory/scripts/     shell steps
.machinist/          private database and runner token (gitignored)
```

- `--login` reuses the selected CLI's existing login. For API keys, omit it or set
  `env:` in `runner.yaml` and export only the needed variable names and values in the runner's
  environment. See [Credentials](docs/credentials.md).
- To use Codex, Pi or Antigravity, set `harness` in the starter agent files and ensure the CLI
  is on `PATH`. See [Factory files](docs/factory.md).
- The pull request comes from whoever owns `GH_TOKEN`. Do not grant the optional `workflow`
  scope unless jobs explicitly need to change CI workflows. For a team, prefer a scoped
  [GitHub App](docs/github-app.md): each run receives a time-limited token for its own
  repository instead of a shared GitHub login.

To start jobs by labeling GitHub issues, see the
[GitHub Issues guide](docs/github-issues.md#set-it-up). To start jobs by assigning Linear issues
to Machinist, follow the [Linear setup guide](docs/linear.md#set-it-up). It makes a Linear app
with client credentials, so Machinist gets and renews its own Linear token.

## What you get

- **One place for the team.** One control plane holds every job. Anyone signed in can see
  what each job is doing, step by step, and open its pull request.
- **Runs anywhere.** A runner is a small daemon that asks the control plane for runs. Start
  one on a Mac, a VM, Docker (with optional gVisor), or Kubernetes. The control plane treats
  them all the same.
- **Steps you define.** A pipeline is a list of steps: clone, implement, open a
  pull request, check risk with a merge gate, and merge — or add a second-model review step,
  pause at an explicit approval gate (`gate:`), and chain downstream jobs with `trigger:` and
  `on_merge:`. Each step runs an agent (`claude`, `codex`, `pi`, or `agy`, with its own model
  and prompt) or a shell command. A test step is a check an agent cannot skip. See
  [Pipeline recipes](docs/pipelines.md).
- **Any trigger.** The web app (**New job** and **Automations**),
  [GitHub Issues](docs/github-issues.md), [Linear](docs/linear.md), a schedule, an
  [MCP](docs/mcp.md) bot, or `curl` against the [run API](docs/run-api.md).

<img src=".github/assets/screenshot-job.png" alt="A job started from a Linear issue, running on vm-runner using a cross-model review pipeline. It shows checkout passed, implement running, and review, revise, publish and merge waiting, each step with its model." width="100%">

<img src=".github/assets/screenshot-spending.png" alt="The Spending dashboard: total spend this month, spend over 14 days, cost per merged pull request, tokens, daily spend, and spend by harness and model." width="100%">

**Supported harnesses:** <picture><source media="(prefers-color-scheme: dark)" srcset=".github/assets/harness-claude-dark.svg"><img src=".github/assets/harness-claude-light.svg" alt="Claude logo" height="20" align="top"></picture> Claude Code by Anthropic, <picture><source media="(prefers-color-scheme: dark)" srcset=".github/assets/harness-openai-dark.svg"><img src=".github/assets/harness-openai-light.svg" alt="OpenAI logo" height="20" align="top"></picture> Codex by OpenAI, <picture><source media="(prefers-color-scheme: dark)" srcset=".github/assets/harness-google-dark.svg"><img src=".github/assets/harness-google-light.svg" alt="Google logo" height="20" align="top"></picture> Antigravity by Google, and Pi. Logos belong to their owners. Machinist is not made by or tied to these companies.

## Using it

Jobs start from the web app (**New job** or **Automations**), the [run API](docs/run-api.md),
[MCP](docs/mcp.md), a schedule, [GitHub Issues](docs/github-issues.md),
[Linear](docs/linear.md), or downstream [`trigger:` / `on_merge`](docs/factory.md#triggers-and-on_merge)
pipelines. Steps run headless; a job pauses only when its pipeline defines an explicit
[approval gate](docs/factory.md#approval-gates). When an agent has to guess, it lists each guess
under **Assumptions** in the pull request.

| Page | What it does |
| --- | --- |
| Dashboard | Three views (**Overview**, **Models**, and **Spending**) over 7, 14, or 30 days: time to merge, human touches, waiting gate count, pull requests opened and merged, success rate, run and wait times, per-harness/model comparisons, daily spend, cost per merged pull request, and tokens |
| Jobs | Every job as a 4-column board (**Queued**, **Running**, **Review**, **Closed**) or paginated list, with source (`Web`, `API`, `Schedule`, `Trigger`, `GitHub`, `Linear`), repository, pipeline, pull request, state (`Waiting` with a `Gate` badge for approval gates, `Waiting for CI`, or `Needs you`), and merge-gate risk badge (`Low`, `Medium`, `High`) |
| Automations | Saved and scheduled jobs from the database or `factory/automations/`. Create, edit, and run them on demand, as-is or with one-off prompt, harness, model, `runs_on`, or pipeline input overrides |
| New job | Pick a repository, choose a pipeline (with fields for any declared pipeline `inputs`), write a prompt, and start a job |
| Job | One job: result, **Gate** panel when `Waiting` (showing details and **Approve** / **Deny** controls), merge-gate verdict and reason, parent and triggered child job links, prompt, steps and their status (including `Waiting` and `Held`), and every run with live step output. **Run again** starts an ended job again |
| Runners | Each runner (`local`, `docker`, `docker (runsc)`, or `kubernetes`), its labels, harnesses, busy slots, and queue wait times |
| Settings | Setup checks (`Overview`), projects (repositories), GitHub App and auto-merge mode (`GitHub`), Linear, tokens (including `read` and `run` scopes), team and invites, pipelines and agents, and account |

To stop a job, call `POST /machinist/jobs/{id}/cancel`. To run an ended job again, call
`POST /machinist/jobs/{id}/rerun`. After editing `config.yaml` or `factory/`, run
`machinist reload` to apply changes without restarting the control plane. Set `notify.webhook`
and `server.public_url` in `config.yaml` to send a Slack-compatible webhook when a job needs a
person or fails.

Every job uses the `default` pipeline unless it names another: `checkout`, `implement`,
`publish`, `merge-gate`, and `merge`. When `github.auto_merge` is `true`
(the default), a pull request merges once its checks pass and `merge-gate` marks it `low` risk
(opt-in pipelines such as [`cross-model-review.yaml`](examples/pipelines/cross-model-review.yaml)
add separate `review` and `revise` steps on a second model family). Medium- or high-risk pull
requests stay open in **Review** for a person. Auto-merging pull requests waiting on checks show `Waiting for CI`. If CI fails
or a parallel merge causes a conflict, **PR Steward** starts a fix run on the same branch up to
`github.steward_retries` times (default `2`), without overwriting human commits. Commit
`.machinist/merge-policy.md` to a repository's default branch to override
`factory/prompts/merge-policy.md`. Set `github.auto_merge: false` for **observe mode**:
`merge-gate` still comments its verdict on every pull request, and leaves every pull request
open for a person. See [Merge gate and policy](docs/factory.md#merge-gate-and-policy),
[Merge policies](docs/merge-policies.md), and [Pipeline recipes](docs/pipelines.md). Add a pipeline to
`factory/factory.yaml` only when a job needs different steps (directory-based `factory/pipelines/` and legacy `factory/presets/` remain supported).

### Start jobs from GitHub Issues

1. Configure a [GitHub App](docs/github-app.md) (with **Issues: Read and write**) or set `GH_TOKEN` where the control plane runs.
2. Add a `github_issues` section to `config.yaml` with `allowed_users` (the GitHub logins allowed to trigger jobs) and an optional `label` (defaults to `machinist`), then run `machinist reload`.
3. Apply the `machinist` label to an open GitHub issue in a watched repository. Machinist verifies who applied the label from the issue's timeline and starts a job within a minute.

See the [GitHub Issues guide](docs/github-issues.md#set-it-up) for each step.

### Start jobs from Linear

1. In Linear, create an app called Machinist with client credentials on.
2. Set `LINEAR_CLIENT_ID` and `LINEAR_CLIENT_SECRET` where the control plane runs. In the `linear` section of `config.yaml`, set `app_user_id` (the app's user ID), `projects` or `teams` (Linear project or team to repository) and a non-empty `allowed_users`. Then run `machinist reload` (or restart the control plane if you changed environment variables).
3. Delegate an issue to the Machinist app. Machinist starts a job for it within a minute.

See the [Linear setup guide](docs/linear.md#set-it-up) for each step.

## Testing Machinist itself

```sh
go test ./...
cd internal/controlplane/web && npm ci && npm test
```

The Go tests run whole jobs end to end with fake `claude` and `gh` commands and a local
Git remote. See [Development](docs/development.md).

The default pipeline implements the change (planning briefly, writing tests, running repo checks,
and self-reviewing its diff in `implement`), opens one pull request in `publish`, and runs
`merge-gate` without GitHub credentials to judge risk against `.machinist/merge-policy.md` on the
default branch (or `factory/prompts/merge-policy.md`). Then `machinist merge --without-review --require-gate`
posts the merge-gate comment and hands the pull request to the control plane, so the runner does
not wait on CI. The control plane merges it only when `github.auto_merge` is `true`, `merge-gate`
approved it as `low` risk, and all checks pass (opt-in pipelines such as `cross-model-review.yaml`
also run `review` and `revise` and enforce `review.json`). That merge rule is Go code, not an agent. How
the pull request is written is in `factory/agents/publish.md`. Branch protection still decides
what can merge. See [Security](SECURITY.md).

## How it fits together

One control plane holds jobs, runs, and pipelines, backed by SQLite or PostgreSQL. It never runs
a step. Runners on Macs, VMs, Docker (with optional gVisor), or Kubernetes dial out and ask for
runs. See [Architecture](ARCHITECTURE.md).

## Go deeper

| Guide | What it covers |
| --- | --- |
| [Documentation](docs/README.md) | The full list |
| [Factory readiness](docs/factory-standard.md) | Verify your pipeline, merge boundaries and delivery metrics |
| [Vision](VISION.md) | What Machinist is for and the design principles behind it |
| [Run API](docs/run-api.md) | Starting jobs from any system |
| [MCP](docs/mcp.md) | Letting bots list, run, watch and cancel jobs over MCP |
| [GitHub Issues](docs/github-issues.md) | Starting jobs by labeling GitHub issues |
| [Linear](docs/linear.md) | Starting jobs by delegating or assigning Linear issues |
| [Factory files](docs/factory.md) | Pipelines, agents, gates, triggers, merge gate, PR Steward and automations |
| [Pipeline recipes](docs/pipelines.md) | Copy-paste pipelines for cross-model review, approval gates, deploys, inputs and observe mode |
| [Merge policies](docs/merge-policies.md) | Risk-based merge policies and starter templates |
| [Runners](docs/runners.md) | Adding local, Docker (with optional gVisor), and Kubernetes runners |
| [Credentials](docs/credentials.md) | Which credential to use, and why |
| [Configuration](docs/configuration.md) | Every setting (including auth, PostgreSQL, live reload, webhooks and PR Steward) |
| [Docker](docs/docker.md) | Running on Windows with Docker Compose |
| [VM deployment](docs/vm-deployment.md) | Running and upgrading on a Linux VM |
| [Cloud Run deployment](docs/cloud-run.md) | Running on Google Cloud Run with PostgreSQL |
| [Development](docs/development.md) | Build, test and contribute |

Read [CONTRIBUTING.md](CONTRIBUTING.md) before contributing. Machinist uses the
[MIT License](LICENSE).
