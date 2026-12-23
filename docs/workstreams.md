# Workstreams

A workstream groups work around a goal. For example, a project maintainer
might triage issues hourly, review incoming pull requests every morning and
check dependencies weekly. Each automation keeps its own prompt, schedule,
repository and pipeline. The goal describes the intent for the team. It does
not modify prompts or grant permissions.

## Manage a workstream in the app

1. As an admin, open **Workstreams** and choose **New workstream**.
2. Give it a name and a goal. Select any unlinked automations saved in the
   app. A saved automation can belong to one workstream at a time.
3. Choose **Create workstream**. New workstreams start paused. You can add
   more with **New automation**, or link existing ones with **Edit workstream**.
4. Choose **Resume** to allow manual and scheduled runs. Each occurrence
   uses the normal job queue. **Open board** shows only this workstream's jobs.

Pausing blocks new automation runs. It leaves existing jobs alone, including
their normal retries and approval gates. Missed scheduled occurrences coalesce
on resume. Unlinking an automation or confirming deletion of its workstream
keeps the automation and clears its schedule so it cannot restart by itself.
Re-enable a schedule from **Workstreams → All automations**. Existing jobs
stay on the board. Results count retained jobs from the time they were created,
including jobs from automations subsequently unlinked.

The workstreams API lists both kinds of workstream. Admins can send a name
(`title`), goal (`objective`) and array of saved automation names (`automations`)
to `POST /api/v1/workstreams`. Use the returned `name` as the stable ID.
Send the current `sequence` on `PUT` with all three fields, on `DELETE`,
or to `POST /api/v1/workstreams/{name}/pause` or `/resume`. Add a new
automation atomically with `POST /api/v1/workstreams/{name}/automations?sequence=N`
and the normal automation body. A stale write returns 409. Refresh before
trying again. Read access permits viewing jobs and goals.

## Project Maintainer from configuration

The built-in Project Maintainer has a reviewed repository policy. Edit or
remove its definition in `config.yaml` and reload. The web app can control
checks but cannot change that policy. File-based automations also stay in Git.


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

## Supervise owned pull requests

A delivery policy narrows what the existing PR watcher and PR Steward may do
on a connected repository. It can run independently of the regression check.
Use a GitHub App and trusted pipelines. Only enroll repositories whose
protected default branch and App permissions you control.

```yaml
mode: maintain
delivery:
  repair: true
  merge: true
  policy_blob: "0123456789abcdef0123456789abcdef01234567"
  internal_only: false
```

**Enrollment persists under the original workstream name.** This applies to every job shipping a PR on that
repository, including existing watches. Removing the definition or switching
off delivery holds automatic writes. Restore the policy and resume to permit
new actions. Repositories never enrolled in delivery retain normal behavior.
Existing jobs remain independently owned. Observe-only investigations never
receive repository tokens. A repair uses the existing trusted job and runner
credentials. Pausing requests cancellation and cannot recall an in-flight
push or revoke a token already delivered.

The active definition needs a recent complete scan. The controller verifies
the App authored the PR on the job's exact branch and head in the target
repository. Contributor PRs stay advisory. A repair is subject to the existing
steward retry budget and can run once per head. Automatic branch updates
are held because they change the reviewed revision.

For merge, set `github.auto_merge: true` explicitly and pin the Git blob ID of
`.machinist/merge-policy.md` on the default branch. Use trusted steps named `review` and `merge-gate` that write fresh
`review.json` and `merge-gate.json` files in the same run. Commit before
review. Keep the checkout clean and unchanged during both steps and run
`machinist merge --require-gate` on that head. Skipping the steps on
checkpoint resume cannot restore merge authority. The updated runner checks the head and deterministic tripwire.
A missing proof, denied gate or verdict other than accepted and low-risk
approval stops shipping. A changed base requires a fresh review.

Give the App read access to administration, checks, statuses, pull requests
and contents. Only the merge request uses a separate Contents write token.
Require classic branch protection with enforcement for admins, strict
required status checks, conversation resolution and stale approval dismissal.
The controller checks all visible checks, review threads and latest reviews.
Missing data or more than 100 entries in a connection holds the merge.
Require at least one current human approval from a reviewer with push access.
Only set `internal_only: true` for a team-controlled repository without
external contributors. That assertion permits a policy without required human
review only if GitHub confirms a private repository with forks disabled,
no existing forks and no protected-branch review requirement.

The controller submits a squash merge for the exact head. It never requests
a branch deletion or queues an eventual merge. A durable reservation prevents
repeat requests. A later scan reconciles an unconfirmed result against the
GitHub merge actor and commit. History distinguishes external actions, merges
with human approval, merges without that approval and uncertain outcomes.

## Check the quality of recent outcomes

The detail API reports a rolling 90 days of confirmed outcomes under
`quality`. The clock starts at confirmation, even when a response was lost.
A closure stays pending for 30 days. On a later scan Machinist checks the
issue events for the original App closure and any reopen in the first 30
days after that event. Closing again does not erase a reopen. Only complete
histories enter the denominator. Missing records, unreadable timelines and
multiple pages stay unavailable and are retried, up to three issues per scan.
There is no rate until at least one full observation is available.

When recent Machinist merges exist, scans sample the latest 100 commits on
the default branch. An explicit `This reverts commit <full SHA>.` line
or its mainline merge variant naming a confirmed merge links that PR to the source commit. A marker is
evidence of an announced revert. It cannot prove a change was undone.
Handwritten rollbacks, gaps between samples and missing markers can go
undetected. The last sample time is reported separately and no revert rate
is inferred. Both checks use repository-scoped observation access. They
cannot create jobs, change a gate or write to GitHub.

## Verify a finite objective

An ongoing Project Maintainer keeps checking even when the queue is empty.
To finish a migration when its acceptance test passes, configure a separate
observe-mode definition on a connected repository. Keep the same one-workstream
limit per repository. Use a GitHub App with observation access and read access
to Actions. The workflow must run on a schedule on the default branch.

```yaml
workstreams:
  - name: retire-v1
    repo: example/project
    mode: observe
    every: 1h
    objective: Verify all services have moved to API v2.
    acceptance:
      name: all-services-v2
      workflow_id: 123456
      workflow_path: .github/workflows/migration.yml
      workflow_blob: "0123456789abcdef0123456789abcdef01234567"
      job: migration
      step: check-services
```

Replace the example identifiers with the reviewed workflow and its Git blob
ID. The workflow is responsible for checking every service. The controller
requires the named step and job to succeed in the two most recent distinct
scheduled runs for the current default-branch commit. It checks the branch
again after reading the evidence. This grants no write permissions.

If jobs or earlier external actions are still outstanding, the workstream
stops admitting investigations on a passing scan and tests acceptance again
on the next scan. Resolve outstanding actions under the original policy before
changing responsibilities. Completion stops scheduling and preserves the
proof, UTC time, revision and queue snapshot. The API sets `paused` and
returns `completion` with links available in the web app. A completed
revision cannot resume. Change the reviewed objective or check for a new
revision, then activate it separately.
