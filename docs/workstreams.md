# Project Maintainer

A workstream gives Machinist a lasting responsibility for a repository. In
**observe** mode the control plane periodically reads the open pull requests
and issues and records a suggested next step for each one. By default the scan uses no model. Optional investigations run in isolated
containers. Neither makes changes to GitHub. No workstream exists by default.

## Define the responsibility

Keep the definition in the reviewed `config.yaml` beside the factory files.
Choose a repository explicitly listed in `github.repositories`. Use a GitHub App
with read access to issues, pull requests, contents, commit statuses and checks or a dedicated
fine-grained token for that repository. For a [GitHub App](github-app.md) each scan requests a fresh installation token
scoped to one repository with read access only. A configured `GH_TOKEN` or `GITHUB_TOKEN` keeps its
existing permissions. Only metadata is queried.

```yaml
workstreams:
  - name: maintain-example
    repo: example/project
    objective: Keep incoming issues triaged and pull requests moving.
    mode: observe
    every: 1h
```

Use a unique, stable name starting with a lowercase letter, up to 63 lowercase
letters, numbers, underscores or hyphens. Pick an interval from 5 minutes to
24 hours. Each repository has at most one maintainer. A name stays bound to its
original repository even after removal.

Run `machinist reload` after editing. A new or changed definition starts paused.
The objective is recorded with the revision. The built-in triage rules use PR
draft status, head revision and the check rollup. The objective grants no
permissions. A recommendation never authorizes a merge.

## Read and control

Use the same operator authentication as for jobs. Read access permits
`GET /api/v1/workstreams` and `GET /api/v1/workstreams/{name}`. The list shows
last success, next due time, errors and counts from the last successful scan.
The detail includes all current items and the most recent 50 history events.
Read the current `revision` and `sequence` before each action.

An admin or full operator can send `POST /api/v1/workstreams/{name}/resume`,
`/pause` or `/scan` with a JSON body containing the current `revision` and numeric `sequence`.
Success returns 204. A stale revision, invalid transition or duplicate request
returns 409. Resume makes a check due at the next scheduler poll. Scan brings
the next check forward. Pause invalidates outstanding scans. Removing a
definition stops observation and preserves history. Restoring it requires
resuming again.

The scheduler checks due work every 30 seconds by default, even with the
browser closed. It coalesces missed checks. A lost leader's scan expires in
three minutes. A failed read retries after the shorter of the configured
interval and 15 minutes. Scans that encounter missing pages, duplicate
subjects, changing totals or more than 50,000 items of one kind fail without
publishing partial results. A repository with no successful scan has unknown
coverage. A stale count should never be interpreted as an empty queue.

A removed item means it left the open queue. Its disappearance alone does
not establish that Machinist merged a PR or resolved a bug.

## Opt in to isolated investigations

Add `investigator: codex` and `runner_label: isolated` to a workstream.
The other supported harnesses are `claude`, `pi` and `agy`. Restart or reload the
control plane and review the changed definition before resuming it. Keep these
fields absent for scans alone.

Set `investigations: true` and `labels: [isolated]` in the trusted Docker
runner's `runner.yaml`. This pool takes only investigations. A failed image
probe leaves the runner idle. Configure a clean image, a dedicated `docker.network`
and a credential-free `docker.proxy_url`. Restrict that network outside
Machinist to allow only the model provider through the proxy. Block access to
the host, cloud metadata, GitHub and internal services. A network name cannot
prove these firewall rules. Never opt in a runner with baked-in credentials,
personal logins or a writable checkout. Runner capabilities are self-reported.
Use separate deployments across trust boundaries. The agent can read any model
keys you forward. The only allowed environment names are `OPENAI_API_KEY`,
`ANTHROPIC_API_KEY`, `GEMINI_API_KEY` and `GOOGLE_API_KEY`. Apply provider
spend caps and check that the chosen image supports the configured provider.

A complete scan can admit one job per issue update or failing non-draft PR
head and check result. The scheduler drains the snapshot between scans, up to
three active jobs and ten new jobs per rolling hour. Pause, removal and definition
changes cancel queued work and signal running jobs to stop. A later scan retires
jobs whose evidence has changed. Unchanged evidence stays suppressed even after
cancellation or job deletion. A failed read prevents new admissions. Existing
jobs may finish against the last complete snapshot.

Runners receive the objective, revision, subject metadata and up to eight related
titles. They receive no repository checkout, GitHub token, tracker credentials
or arbitrary factory files. Recommendations are internal leads. A title match
cannot establish a duplicate or a successful reproduction. Jobs time out after
two minutes of silence or six minutes of execution per attempt. The nine-minute
lease allows shutdown before replacement. A ten-minute server deadline bounds
reporting even with heartbeats. A lost runner can be
retried up to the existing three-attempt limit. A heartbeat cannot extend that
deadline. An unmatched job is marked overdue after 15 minutes and remains queued
until a matching runner arrives or it is cancelled.

Workstream detail lists active jobs first, then recent jobs, up to 50. Totals
cover retained jobs. A completed recommendation does not count as a merge or
issue resolution. Filter `GET /api/v1/tickets?workstream=maintain-example`
to page through matching jobs. The run API exposes `workstream` and `progress`
alongside the existing `state`. Progress uses the same CI and human-review
distinction as MCP.

## Delegate a regression check

Only use a scheduled GitHub Actions test reviewed for public reporting. Do
not select a security check, a check that depends on mutable third-party
code, or one that could disclose confidential information. Give the App
Actions read and Issues write in addition to the observation permissions.
Keep the stable repository, objective and interval. Replace the mode and
add a policy like this inside its workstream definition.

```yaml
mode: maintain
regression:
  name: parser-tests
  workflow_id: 123456
  workflow_path: .github/workflows/parser.yml
  workflow_blob: "0123456789abcdef0123456789abcdef01234567"
  job: Test parser
  step: Run tests
  file: true
  close: false
```

Use your workflow ID, the Git blob SHA of the reviewed YAML, and exact
job and step names. Choose a public identifier for `name`. File and close
default to false. Enable at least one or stay in observe mode. Changes
pause the workstream until a full operator resumes it. This mode never
starts workflows or grants write access to the investigating agent.

The latest two distinct scheduled runs on the current default branch head
must both fail at that step. A matching identifier in an open issue or PR
title suppresses filing. The report contains only the public identifier,
commit, run and attempt IDs and an ownership marker. Only one incident can
be active per repository. Tracker assignments on owned issues are ignored.

With `close: true`, the same check must pass twice on a later descendant.
Comments, changed content, labels, issue events or a different author stop
closure. Only the App's own issue can be closed. History stores the failed
and passing evidence. The detail API includes the last 50 `regressions`.
`filing` and `closing` are intents. Only `open` and `closed` confirm writes. An `external` closure releases the
incident without crediting the workstream for resolving it.
A lost response triggers read-only reconciliation on subsequent scans.
A missing report or `held` decision requires operator investigation. A held
incident suspends further issue writes for that repository. GitHub issue
updates have no transaction with a local pause or branch read. Pausing
prevents new requests and cannot recall a request already sent.

A new workflow pin places the existing report on hold. Resolve the old
issue manually. A later scan observes the external closure and releases
the slot. For an unconfirmed filing, pause and check GitHub for the exact
report, including closed issues. Only if the report is missing, a full
operator may send `POST /api/v1/workstreams/{name}/dismiss-filing` with the
paused revision and sequence. This records a dismissal and never retries
the same failed revision. It sends no request to GitHub. Resume separately.

Keep the original workstream name while a report is outstanding. A second
name for that repository cannot take over a pending incident.
