# Vision

Machinist is a job runner for coding agents. A job is a prompt, an agent and a host. You
run it by clicking **Run**, on a schedule, or from a trigger, and the whole team sees every
run, step by step.

Think of a Jenkins job, but each step is an agent working headless. "Triage open PRs" is a
file in your repository. It runs Codex on your VM every weekday at 9, and anyone can click
**Run** to start it now with a different prompt.

## What we are building

- **Saved jobs.** A saved job is a file in git with a prompt, a repository, an agent, a host
  and an optional schedule. The web app lists them, each with a **Run** button and its
  last result. Run takes the saved prompt or an edited one for that run.
- **Any trigger.** The **Run** button, a schedule, assigning a Linear issue, `curl` against
  the run API, or a bot through MCP. Every caller has its own revocable token.
- **One-off jobs.** The New job form takes a repository and a prompt and runs the defaults.
- **Any agent.** Claude Code, Codex, Antigravity, Pi or any other command. Each agent has a
  small adapter script that takes the prompt and runs headless. Machinist is not an agent.
- **Any host.** A runner is a small daemon on a laptop, a VM or Kubernetes. It asks the
  control plane for work, so it needs no inbound route. Runners carry labels such as `vm`,
  and report which agents they have. A job runs only where its host label and agent match.
- **One place for the team.** One control plane holds every job and run. Anyone signed in
  sees the dashboard, what is queued and running, what each running agent is doing right
  now, and the result.
- **Headless runs.** Steps run headless and never stop mid-step to ask a question. An agent
  does the work, lists its assumptions, and ends with a result a person reviews (a pull request,
  comments or a report) — or pauses between steps at an explicit approval gate.
- **Narrow credentials.** Each run gets GitHub tokens for its own repository that expire
  after an hour. Model and tracker keys stay on runners.

## Design rules

- **Files in git are the source of truth.** `config.yaml`, pipelines, agents, prompts, and
  scripts change by pull request. Automations can live in `factory/automations/` or be created
  in the web app.
- **Ship no example jobs.** Machinist installs one pipeline, `default`, and no saved jobs.
  Each team writes the jobs it uses.
- **A pipeline is a straight list of steps.** Steps run in order in one workspace, and the first
  that fails ends the run. There are no loops, branches or parallel steps inside a pipeline; a
  `gate` step can pause between steps for human approval, and a `trigger` step or `on_merge`
  rule can start a downstream pipeline as a linked child job.
- **Jobs ship themselves.** The default pipeline implements the change, opens a pull request,
  runs a read-only `merge-gate` against your merge policy, waits for CI checks, and merges
  low-risk changes automatically (opt-in pipelines add a second-agent review step). A team that
  wants a person to merge sets `auto_merge: false`. How it ships is a prompt in the factory that a team edits. Branch
  protection and the GitHub token's permissions are the real limits on a step.
- **Runs that fail retry themselves.** A run that ends with no report is retried with backoff,
  from the failed step's checkpoint, up to the three-attempt cap.
- **Simple over clever.** Fewer settings, fewer pipelines, short docs.

## What is not in scope

- An agent. Adapters run agents that already exist.
- A visual workflow editor or a general workflow engine.
- A tracker or code host.

## Where it is

Built and merged:

- The run API, pipelines, local, Docker (hardened defaults + 1-line gVisor `runtime: runsc`) and
  Kubernetes runners, schedules, and headless jobs.
- YAML configuration in the repository, created by `machinist init`, with live reload via
  `machinist reload` (no control-plane restart needed for factory, repository, or Linear edits).
- One-off jobs with the `default` pipeline, the **New job** form, and a top-level
  **Automations** section (file-backed or database-backed, with optional cron schedules and
  one-off prompt, harness, or model overrides).
- PostgreSQL (`DATABASE_URL`), database-backed `leader_leases`, Cloud Run packaging, GitHub
  OAuth sign-in, database invites, and 3-role RBAC (`admin`, `member`, `viewer`).
- An **MCP server** (`POST /mcp`) so bots and team assistants can list jobs and automations,
  run jobs (with optional pipeline `vars`), follow status and output, approve or deny gates, and
  cancel jobs using scoped bearer tokens (`read` and `run`), each revocable on its own.
- The web app: Dashboard (including waiting gate count), Jobs (4-column board or paginated list
  with `Waiting for CI`, `Needs you`, `Gate`, pipeline, and merge-gate risk badges), Automations,
  each job's step view (with the Gate panel, parent/child job links, merge-gate verdict, `Held`
  state on `merge`, and **Run again** / rerun from a step), Runners, and Settings (projects,
  GitHub App, Linear, tokens, team, pipelines, agents, and account).
- Pipeline inputs (`inputs:` exposed as `MACHINIST_INPUT_<NAME>` across the Run API, New job form,
  file and UI automations, MCP, and triggers) and `extends` step placement (`before:` / `after:`).
- Workspace checkpoints (`run_checkpoints`) for resuming failed runs from a specific step and for
  pausing and resuming cleanly across human approval gates without holding a runner slot.
- Human approval gates (`gate:` steps with `message`, optional `timeout`, and `$MACHINIST_DIR`
  `details`), deciding gates from the web UI, Run API, or MCP, gate webhook alerts, and Linear
  gate comments.
- Linked job triggers (`trigger:` steps and top-level `on_merge:` passing `MACHINIST_PARENT_JOB_ID`
  and `MACHINIST_MERGE_SHA`) with load-time cycle detection, parent/child job links, and sandbox-safe
  runner handoff across local, Docker, and Kubernetes runners.
- Runner labels and `runs_on:` routing so jobs (and triggered downstream pipelines such as deploys)
  run only on runners advertising the required labels.
- Live runs across local, Docker, and Kubernetes runners. Each step's agent messages and
  actions stream to the job page as they happen. The board shows the current step and elapsed
  time, and each step records its agent, harness, model, tokens and cost. A failed job says
  why it failed.
- Short-lived, one-repository tokens from a GitHub App. A local runner takes a new one
  before each step.
- Tokens with roles and scopes: operator tokens (full, `run`, or `read` scope) and runner
  tokens (restricted to taking work and reporting on their own runs).
- Agent files: each step names an agent in `factory/agents/`, which picks its harness
  (Claude Code, Codex, Pi or Antigravity), its model and its prompt.
- Harness matching. Runners report which harnesses they have, and a job goes only to a
  runner that has the agents it needs.
- Jobs that ship themselves: the default pipeline implements, opens a pull request, and runs a
  read-only `merge-gate` that triages blast radius against `factory/prompts/merge-policy.md` or
  a repository's `.machinist/merge-policy.md` (with observe mode when `github.auto_merge: false`,
  and opt-in pipelines for second-model review). **PR Steward** automatically requeues bounded
  fix/rebase runs (`github.steward_retries`) when CI checks fail or parallel merges introduce a
  branch conflict.
- Linear. Delegating an issue to the Machinist app starts a job in the repository its project
  or team maps to. Machinist moves the issue as the job goes, and stops the job when the
  issue is unassigned or leaves In Progress.
- Webhook notifications (`notify.webhook` and `server.public_url`) posting concise
  Slack-compatible alerts when a job pauses at an approval gate, needs a person, or fails.
- Runs that stall stop, and runs that fail retry themselves. A step that prints nothing for its
  `idle_timeout` is stopped, and a run that ends with no report — a lost runner, a failed step, a
  timeout with no `result.md` — is retried after 30s, then 60s, from the failed step's checkpoint,
  at most three times in all. The job is only declared `failed`, and only told to a person, once
  those attempts are used up.

## Next

In this order. Each ships on its own.

Nothing queued. The last item, **retry a failed run**, shipped: a run that ends with no report is
retried with backoff instead of failing the job, see
[retry failed runs](docs/designs/retry-failed-runs.md).
