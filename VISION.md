# Vision

Machinist is a job runner for coding agents. Think of a CI job where each step runs a coding
agent headless on a machine you control. Teams assign work from one place, see every run step
by step, and get pull requests instead of steering interactive sessions.

## Core principles

- **One place for the team.** A single control plane tracks every queued, running, waiting,
  and finished job across repositories.
- **Any trigger.** Start jobs from the web app, a schedule, GitHub Issues, Linear, MCP, or
  the HTTP API. Every caller uses its own revocable token.
- **Any agent.** Machinist is not a coding agent. Small adapters run existing headless CLIs
  such as Claude Code, Codex, Antigravity, or Pi.
- **Any host.** Runners are lightweight daemons on a laptop, Linux VM, Docker container, or
  Kubernetes cluster. Runners poll outbound for work, so they need no open inbound ports.
- **Headless runs.** Steps do not pause mid-step to ask questions. An agent completes the work,
  lists its assumptions in the pull request, and pauses only at explicit approval gates between
  steps.
- **Narrow credentials.** Each run gets a short-lived GitHub token scoped to its own
  repository. Model keys stay on runners, and branch protection remains the real enforcement
  boundary.

## Design rules

- **Configuration lives in git.** Pipelines, agents, prompts, scripts, and merge policies are
  plain files reviewed and changed through pull requests.
- **Straight-line pipelines.** Steps run in order in one workspace and stop on the first
  failure. There are no loops, branches, or parallel graphs inside a pipeline; approval gates
  and downstream job triggers handle handoffs between runs.
- **Jobs ship themselves.** By default, a job implements the change, opens a pull request,
  scores risk against your merge policy, and merges once checks pass. Teams that want a person
  to merge every change turn auto-merge off.
- **Minimal defaults.** Ship one working default pipeline and let each team define the jobs
  it actually runs.
- **Simple over clever.** Fewer settings, fewer abstractions, short docs.

## Out of scope

- Building a coding agent.
- A visual workflow editor or general-purpose workflow engine.
- Replacing your issue tracker or code host.
