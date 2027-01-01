# Architecture

Machinist has one Go control plane with an embedded React UI, and any number of runners.

## Words we use

See [Machinist terminology](TERMINOLOGY.md) for the shared vocabulary and legacy names.

## Control plane and UI

The control plane stores jobs, runs, automations, users, tokens, and pipelines in SQLite or
PostgreSQL (`DATABASE_URL`). It never runs a step. Runners dial out to the control plane, so a
runner behind a firewall needs no inbound route. On Cloud Run, a database `leader_leases` table
ensures only one control-plane revision runs periodic background loops during rolling deploys.

The UI has five top-level sections:

- **Dashboard:** counts (including waiting approval gates), rates, tokens, and cost from
  `GET /api/v1/stats`.
- **Jobs:** a 4-column board (**Queued**, **Running**, **Review**, **Done**) and a paginated
  list. Auto-merging pull requests waiting on CI stay in **Running** as `Waiting for CI`; jobs
  paused at an approval gate (`waiting`, with a `Gate` badge) and pull requests waiting for a
  person (`Needs you`) appear in **Review**. Board cards display each job's pipeline badge.
- **Automations:** saved and scheduled jobs from the database or `factory/automations/`, with
  optional cron schedules, pipeline `vars`, `runs_on`, and harness or model overrides.
- **Runners:** online runners, their labels and harnesses, busy slots, and queue wait times.
- **Settings:** setup checks, projects, GitHub App, Linear, tokens, team and invites (3-role
  RBAC: `admin`, `member`, `viewer`, with optional GitHub OAuth), pipelines and agents, and
  account. A new install opens on Settings overview until every required check passes.

A project is a repository Machinist works on: listed in `github.repositories` or added in
Settings (stored in the `projects` table, active with no restart). Edits to `config.yaml` or
`factory/` apply live via `machinist reload` (`POST /api/v1/reload`).

A job page shows each step's state (including `waiting` on a gate and `Held` on `merge` when
waiting for a person), a **Gate** panel with the gate's message, safe `<pre>` details, and
**Approve** / **Deny** controls (for `admin`/`member` roles), parent and direct child job links,
any merge-gate verdict, and live output for every run. **Run again** adds an entry to the job and
queues a new run on the same branch (and failed runs with a saved checkpoint can resume from a
specific step). The **New job** form renders fields for any declared pipeline inputs and sends
`POST /machinist/run`. Jobs start from the web app, [run API](docs/run-api.md),
[MCP](docs/mcp.md) (`POST /mcp`), automations, linked triggers (`trigger:` / `on_merge:`),
[GitHub Issues](docs/github-issues.md), or [Linear](docs/linear.md).

```mermaid
flowchart LR
    Assign[Web app, Run API, MCP] --> Intake
    Schedule[Automations, GitHub Issues & Linear] --> Intake
    Intake --> Store[(SQLite or PostgreSQL)]
    Store --> Engine[Job engine & PR Steward]
    Engine --> Queue[Run queue]
    Local[Local runner] -->|poll, heartbeat, events, complete| Queue
    Docker[Docker / gVisor runner] -->|poll, heartbeat, events, complete| Queue
    Kube[Kubernetes runner] -->|poll, heartbeat, events, complete| Queue
    Local --> Steps[Pipeline steps in an empty workspace]
    Docker --> Container[Hardened container / runsc per step]
    Kube --> Job[gVisor Job per run]
    Steps --> GitHub[GitHub: branch, PR, comments]
    Container --> GitHub
    Job --> GitHub
```

## Jobs and runs

A job has one pipeline, resolved pipeline `vars` (exposed as `MACHINIST_INPUT_<NAME>`), and one fixed
branch, `machinist/<job id>`. A fresh run starts at the first step in an empty workspace. Steps
run headless without mid-step Q&A; when an agent guesses, it writes each guess to `assumptions.md`,
and the publish step puts them in the pull request.

Between runs, Machinist keeps what a step pushed to Git, the job log, and (when a run fails
after `checkout` or pauses at a `gate:` step) a **workspace checkpoint** in `run_checkpoints`
(`BaseSHA`, commits beyond `BaseSHA`, uncommitted worktree diff, and `$MACHINIST_DIR` control
files). For a failed job, the job detail endpoint can include the latest failed
run's saved review verdict, summary and open findings to anyone already authorized
to read the job (including read-only viewers). It omits accepted,
missing, invalid and inherited reviews whose freshness cannot be established. Older checkpoints are
pruned after completion, so a resumed run may not show review details; a full fresh run can.
The endpoint never returns the checkpoint itself.

**Human approval gates (`gate:` steps):** When a runner reaches a `gate:` step, it reads any
configured `details` file (up to `64 KiB`), captures a checkpoint (failing closed if over `4 MiB`
or if git snapshotting fails), reports `RunWaiting` to the control plane, frees its runner slot,
and deletes the workspace. The control plane stores the checkpoint and gate metadata, subtracts
elapsed execution time from the job's running-time timeout budget (`remaining_timeout_ms`), and
moves the ticket to `waiting` (or fails it immediately if the job came from an automation and the
gate has no `timeout:`). Approving (via web UI, Run API, or MCP with `run` scope) atomically
moves the ticket back to `working` with `resume_from_step` set to the step after the gate and
queues a run on any online runner matching `runs_on` and harnesses; that runner checks out the
repo, restores the checkpoint against the pinned `BaseSHA`, and continues. Denying, cancelling,
or passing `gate_timeout_at` (swept in `Engine.Tick` under `leader_leases`) transitions `waiting`
to `cancelled`.

**Linked job triggers (`trigger:` steps and `on_merge:`):** A `trigger:` step runs inside the
runner without calling back to the control plane (preserving sandbox isolation on Docker and
Kubernetes runners). The runner attaches triggered pipelines to its run completion report (whether
the run finishes or pauses at a gate), and the control plane creates each child job idempotently
via `sources.Intake` (`source: trigger`, `parent_ticket_id`, and `MACHINIST_PARENT_JOB_ID`).
Top-level `on_merge:` rules fire once idempotently in the control plane whenever a non-cancelled
parent job's pull request merges (via auto-merge, human merge, or already-merged at run
completion), passing the landed merge commit SHA as `MACHINIST_MERGE_SHA`. Load-time validation
checks target pipelines, required inputs, and cycles across the combined `trigger` + `on_merge`
graph after `extends` expansion.

The runner turns the steps' outcome into one report. If any step fails, the run fails. If a gate
is reached, the job enters `waiting`. Otherwise the report is `no_change`, with `result.md` as
its summary. After a completed run, the control plane checks the branch for a pull request: an
open pull request puts the job in `pr_ready`, and a merged one puts it in `verifying` (and fires any
`on_merge` triggers).

`github.auto_merge` reaches every step as `MACHINIST_AUTO_MERGE`. The default pipeline ends with
`merge-gate` and `machinist merge --without-review --require-gate` (`internal/ship`). That step posts the merge
gate's verdict on the pull request, saves its `decision`, `risk`, and `reason` on the job,
hands the pull request to the control plane, and ends right away so the runner does not wait on
CI.

Every minute, `engine.CheckPRs` checks each watched pull request. The default pipeline leaves
it open for a person because `--without-review` only requests CI observation. Auto-merge
requires `github.auto_merge`, an accepted review bound to the live head and base commits,
and approval from any configured merge gate. The control plane checks the target branch's
active rulesets and classic protection before merging. Required checks must exist and pass,
and GitHub must enforce up-to-date checks. Pull requests that require a merge queue or
fall behind their base stay open. Any branch update needs a fresh review. The merge
request names the reviewed head commit.

For an unheld pull request, **PR Steward** can requeue failed checks and merge conflicts
on the same branch up to `github.steward_retries` times (default `2`). A hold disables
these retries. Without a retry, failed CI fails the job and conflicts stay open for a person.
When `notify.webhook` is set, the engine sends
a Slack-compatible JSON post (with a link from `server.public_url` and, for gates, the static
`gate.message` — never `gate.details`, prompts, or agent output) when a job pauses at a gate,
needs a person, or fails. See [Factory files](docs/factory.md#pipelines).

| Internal state | Meaning |
| --- | --- |
| `working` | A run is queued or running |
| `waiting` | Paused at a human approval gate with a saved checkpoint; runner slot is free until approved, denied, cancelled, or timed out |
| `pr_ready` | A pull request is open and no run is active |
| `done` | Finished with no open pull request |
| `failed` | A step failed, a gate checkpoint could not be saved, an automation hit a gate without a timeout, the pipeline is gone, or the runner was lost three times |
| `cancelled` | Someone cancelled or denied the job, or a gate timed out. Its pull request stays open |

A run whose runner is lost is retried up to three times in all. Each run has a deadline from
the pipeline's `timeout` or `server.run_timeout`. A step that prints nothing for its
`idle_timeout` (15 minutes by default) is stopped so a hung agent frees its slot. Machinist
records tokens and cost reported by agents, but does not enforce a spend cap. Use your model
provider's spend limits.

The full state table is in the
[earlier design](docs/designs/machinist-redesign.md#ticket-states), and every row has a test.

## Intake

Work comes from the web app (**New job** and **Automations**), the [run API](docs/run-api.md)
(`POST /machinist/run`), [MCP](docs/mcp.md) (`POST /mcp`, using bearer tokens with `read`,
`submit` or `run` scope), automation schedules, linked child triggers (`trigger:` steps and `on_merge:`),
[GitHub Issues](docs/github-issues.md), and [Linear](docs/linear.md). Each job records its source (`web`, `api`, `mcp`, `schedule`,
`trigger`, `github`, or `linear`) and a link to the original issue or parent job when there is one; see
[job sources](docs/designs/issue-sources.md).

GitHub dependency checks store a per-issue retry cursor under `github-blocked`
before the assignment cursor advances. Polls re-read the current issue and label
actor before retrying. No issue content is saved in these cursors.

A tracker such as Linear implements `sources.Tracker`. `sources.Poller` polls every minute,
starts jobs through the same intake, and reports each milestone back once (In Progress with a
comment, an approval-gate comment with the static gate message and job link, the pull request
link, merge commit, Done after verification, a comment on close, the result when there is no pull request, or the
failure). A reply on the issue from an allowed user after a job ends runs that job again with
the reply in its log; replies left while a job is `working` or `waiting` at a gate are deferred
until it ends. Removing Machinist or moving the issue out of started states cancels a `working`
or `waiting` job, or a `pr_ready` job still watching CI. Sent updates live in `tracker_reports`.
The poller saves its read position as a cursor.

The request source key identifies retries. An active work key also deduplicates intake
for the same issue across sources. A changed payload digest rejects conflicting requests. Machinist does not
read GitHub pull request comments (when [GitHub Issues](docs/github-issues.md) intake is enabled,
it does read follow-up comments from `allowed_users` on labeled issues). Every minute `engine.CheckPRs` checks GitHub for the pull request on each
`pr_ready` job's branch. Closing a pull request ends the job. A merge fires any
`on_merge` triggers (passing `MACHINIST_MERGE_SHA`) and starts `verifying`. The control
plane reads live branch protection and checks the landed SHA. A pass records the CI URL
and verification time atomically with `done`. A failure records the URL and reason with
`failed`. The tracker reports these changes on its next poll.

Dashboard time-to-merge stats come only from stored timestamps (`pr_opened_at`,
`first_review_at`, `human_reviews`, and `human_touches`). Bot reviews are skipped. Each human
reply or **Run again** adds a row to `human_touches`. Running a merged job again clears these
times so its next pull request is measured fresh.

Only the control plane posts Machinist's own messages, from stored rows. A crash between
posting and recording can post a message twice.

## Runners

A runner holds a runner token and polls only when it has a free slot. Four routes connect it to
the control plane: poll, heartbeat, events, and complete. The last three check that the run
belongs to that runner's token. A fifth route, `github-token`, gives a local runner a fresh
GitHub App token before each step. Operator tokens cannot call runner routes. Each run has a
10-minute lease stored in the database and renewed by heartbeats, so runs outlive control-plane
restarts and a lost runner's job moves to another runner when the lease expires. A runner
stops execution after nine minutes without a successful heartbeat. A local runner stops
before the next step if the control plane rejects token refresh. Transient refresh errors
can reuse the previous token while the run is active. Failed completion reports leave the
run files in place unless the control plane says the run is stopped or unknown.

Before polling after a restart, Docker and Kubernetes runners remove their own orphaned
sandboxes and report confirmed removals as cancelled. Docker scopes cleanup by data
directory. Kubernetes scopes it by namespace and a label derived from the control plane
URL, data directory and runner token. Give each daemon its own token and stop it before
starting its replacement. A token change or an older Job without these labels leaves
the Job outside the sweep.

A local runner recovers each run left in its data directory before polling. It stops
processes with recorded owner markers across all runs before reporting cancellations,
so a slow report cannot delay stopping another run. A shared lock
inherited by each step blocks cleanup if its marker is invisible but the lock is still held.
Recovery retains the run record for the next start when stopping, reporting or workspace
cleanup fails. Runs with events but no owner records are left for operator inspection
after upgrades. This is best-effort cleanup. A process that drops both the marker and the
inherited file descriptor cannot be identified. The normal lease timeout still applies.

Each poll reports the runner kind (`local`, `docker`, `docker (runsc)`, or `kubernetes`), its
slot count, and its harnesses. Runs are queued for the `steps` harness. A local runner checks
`PATH` at startup for `agy`, `claude`, `codex`, and `pi`. A Docker runner probes its image (or
uses `docker.harnesses`). The control plane assigns a run only to a runner that has every
harness the pipeline's agents need (`Factory.Needs`, `engine.HasAll`). Agents with a custom
`command` and runs whose pipeline is gone are not matched. A Kubernetes runner leaves harness
choice to its image and takes any run. Settings flags pipelines that no online runner can run.

Step output streams to the control plane about once a second across local, Docker, and
Kubernetes runners. Inside a step, `machinist agent` turns the harness stream into readable
lines and writes tokens and cost to `usage.json`. The control plane tracks each running run's
current step, start time, and latest action line so the Jobs board can show live progress.

| Runner | Where steps run | Limits |
| --- | --- | --- |
| Local | Processes with a private home and allowlisted env | OS user and GitHub login |
| Docker | One hardened container per step (`--cap-drop=ALL`, `no-new-privileges`, CPU/memory/PIDs caps, optional `runtime: runsc` gVisor) | Container sandbox, optional network/proxy, and GitHub login |
| Kubernetes | One gVisor Job per run, through an egress proxy | Job sandbox, proxy allowlist, and GitHub login |

## Credentials and the GitHub login

Docker passes the bot's token only to trusted checkout, publish and merge commands.
It mounts factory assets read-only and gives review and merge-gate steps a read-only
workspace. The host verifies the job branch, base commit and clean worktree before and
after review and keeps the binding outside the containers. Local and single-Pod
Kubernetes runs can open pull requests and watch checks but cannot attest a review.

Steps with GitHub access use `gh` and `git` directly with the bot's token. With a
[GitHub App](docs/github-app.md), the control plane holds the private key and mints a 1-hour token scoped to that run's
repository alone. A local runner fetches a new token before each step; a Kubernetes pod keeps
its first token for the whole run. The control plane uses cached tokens from the same app for
its own GitHub calls. Runs commit as the app's bot account (`<app-slug>[bot]`). Model and
tracker credentials stay on runners, never on the control plane. Branch protection and token
permissions are what limit a step.

## Configuration

Machinist runs from one directory, normally a git repository. `config.yaml`, `runner.yaml`, and
`factory/` (`factory.yaml`, agents, prompts, scripts, automations; directory-based `factory/pipelines/` and legacy `factory/presets/` are also supported) are committed there. `.machinist/`
holds the SQLite database, tokens, and workspaces, and git ignores it. Commands read the config
in the current directory unless `--config` names one, and relative paths resolve from the
config file's directory. Secrets come from the environment or secret files, never from
`config.yaml`. Every run carries `agents/`, `prompts/`, and `scripts/` to the runner. A step
with `agent: <name>` runs `machinist agent <name>`, which builds the command for `claude`,
`codex`, `pi`, or `agy` and formats its stream.

## Packages

```text
internal/cli           CLI commands (init, start, reload, runner, token, invite, user, factory, update, agent, ship)
internal/config        YAML configuration loading and validation for control plane and runners
internal/tickets       jobs (tickets), runs, automations, users, sessions, invites, tokens, leases, in SQLite or PostgreSQL
internal/engine        job state machine, run queue, leases, PR Steward, webhooks and posted messages
internal/ship          merge-gate evaluation, check watcher and merge handoff
internal/sources       schedules, GitHub Issues and Linear pollers, and the single intake path
internal/ghclient      gh CLI wrapper, with no shell
internal/githubapp     short-lived, one-repository tokens and bot identity from a GitHub App
internal/githubauth    process-scoped GitHub credential environment for runners
internal/factory       loads pipelines (and legacy presets), agents, prompts, scripts, automations and manifests
internal/controlplane  HTTP routes, GitHub OAuth, 3-role RBAC, leader leases, MCP endpoint, live reload and embedded UI
internal/agentrunner   runner daemon and local, Docker and Kubernetes executors
internal/dockerrunner  hardened Docker / gVisor container execution and live event streaming
internal/kuberunner    gVisor Jobs, egress proxy, live event streaming and in-Job sandbox
internal/runner        workspaces, steps, process supervision and the event log
internal/harness       agent files and Claude Code, Codex, Pi and agy commands and stream formatters
internal/protocol      wire types shared between control plane and runners
internal/triggers      cron schedule parsing
internal/updater       self-update for stable and nightly releases
```
