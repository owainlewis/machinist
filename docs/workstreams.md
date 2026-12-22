# Project Maintainer

A workstream gives Machinist a lasting responsibility for a repository. In
**observe** mode the control plane periodically reads the open pull requests
and issues and records a suggested next step for each one. It uses no model,
runs no pipeline and makes no changes to GitHub. No workstream exists by default.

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
