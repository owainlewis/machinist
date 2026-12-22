# Vision

Machinist is infrastructure for autonomous agents. Give it a responsibility, define what
good work looks like and set limits on what it may do. It should keep working day and
night, across hundreds of jobs, without anyone having to start or supervise each one.

Our first test is operating software. A team should be able to put a maintainer on
every repository it owns. While the team is away, agents triage issues, reproduce and
file bugs, repair failing changes, merge eligible pull requests and verify fixes before
closing issues. In the morning the team can see what changed, what proved it worked
and which decisions still need a person.

## Autonomy and quality

- **Own the outcome.** A [workstream](docs/designs/workstreams.md) carries one
  responsibility over time. A migration ends when its acceptance checks pass.
  Repository maintenance continues for as long as the team wants it. Either can span
  months, survive restarts and pass between agents.
- **Act on evidence.** Check what changed before starting work. Reuse an existing
  job when the problem is already being handled. Leave a healthy queue alone.
- **Finish within policy.** Routine work should go from discovery through verification
  without human intervention. Require evidence for the exact change being shipped.
  Stop when authority, evidence or budget runs out. A person decides exceptions
  and changes the rules.
- **Make work visible.** One board shows what is queued, running, being verified or
  waiting for a person. Keep the decisions and results behind every card. Measure
  autonomous outcomes alongside regressions, reverts and reopened issues.
- **Keep the core useful beyond software.** A workstream could also keep a research
  catalogue current. The source, permitted actions and proof of success change.
  The same jobs, runners and history should serve both.

## Design rules

- One control plane owns job state. Runners on machines the team controls pull work
  over outbound connections, report progress and release capacity between runs.
  Closing the web app must never stop the factory.
- Use existing headless harnesses such as Claude Code, Codex, Antigravity and Pi.
  Prefer a script for a known check. Use an agent when a decision needs judgement.
- Keep standalone jobs and automations useful. The web app, schedules, trackers,
  MCP and the HTTP API all feed the same queue.
- Keep pipelines, prompts, scripts and policies in Git. Steps run in order in one
  workspace and stop on failure. Repeat work between jobs. Pause for human approval
  only at explicit gates between steps.
- Use revocable identities and narrow credentials. Keep model keys on runners and
  GitHub App keys on the control plane. Scope installation tokens to one repository.
  Respect the team's choice to disable merging. On repositories accepting outside
  PRs, automatic merging requires branch protection with human review.

## Boundaries

Machinist coordinates existing agents. Building a coding agent, replacing issue
trackers or code hosts, and building a visual editor or general-purpose workflow
engine are outside its scope. Keep one working default pipeline and add machinery
only when a real responsibility demands it.
