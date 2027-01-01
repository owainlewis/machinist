# Start jobs from GitHub Issues

Machinist can watch open GitHub issues carrying a trigger label (default `machinist`). When an
allowed user applies that label to an issue in a watched repository, Machinist starts a job in
that repository. The job's prompt is the issue's title, body, and link. Each issue starts one
job, ever, and the conversation stays on that job: a follow-up comment from an allowed user
runs the same job again on the same branch.

Machinist polls GitHub's REST API on an interval (every 60 seconds by default). Nothing calls
Machinist from outside, so the control plane needs no webhooks and no public address.

## Set it up

This takes a few minutes. You need either a [GitHub App](github-app.md) installed on the
repositories you want to watch, or a `GH_TOKEN` in the control plane's environment.

### 1. Choose GitHub credentials

- **GitHub App (recommended).** If `github.app` is configured in `config.yaml`, Machinist uses
  short-lived, repository-scoped installation tokens for every GitHub Issues API call. Ensure
  the app has **Issues: Read and write** permission (already included in the
  [GitHub App setup](github-app.md#1-create-the-app) link).
- **Fixed token (`GH_TOKEN`).** Without a GitHub App, set `GH_TOKEN` (or `GITHUB_TOKEN`) in the
  control plane's environment with permission to read issues, manage labels, close issues, and
  post comments on the watched repositories. Never put tokens in `config.yaml`.

### 2. Add the `github_issues` section

Add a `github_issues` section to `config.yaml`. Every watched repository must be listed in
`github.repositories`:

```yaml
github:
  handle: machinist-bot
  repositories:
    - owner/app
    - owner/docs

github_issues:
  label: machinist
  allowed_users:
    - your-github-login
  # repositories: [owner/app]     # optional subset of github.repositories
  # respect_blockers: true
  # pipeline: default             # optional; defaults to server.default_pipeline
  # base: release/next            # optional; defaults to each repository's default branch
  # in_progress_label: in-progress
  # poll_seconds: 60
  # max_jobs_per_hour: 10
```

| Key | Meaning |
| --- | --- |
| `label` | Trigger label on open issues that starts a job. Matched case-insensitively. Defaults to `machinist` |
| `allowed_users` | Required non-empty list of GitHub logins (matched case-insensitively) allowed to trigger jobs by applying `label` and to restart jobs with follow-up comments |
| `repositories` | Optional subset of `github.repositories` to watch. Defaults to every repository in `github.repositories` |
| `respect_blockers` | Wait for open GitHub Blocked by issues before starting a new job. Defaults to `false` |
| `pipeline` | Default pipeline for GitHub Issues jobs (legacy alias: `preset`). Defaults to `server.default_pipeline`. Cannot declare required [pipeline inputs](factory.md#pipeline-inputs) (inputs with no `default:`). Can be overridden per issue with a `pipeline:<name>` label |
| `base` | Optional branch GitHub Issues jobs start from and open pull requests against, such as `release/next`. Defaults to each repository's default branch. Can be overridden per issue with a `base:<branch>` label. Startup and `machinist reload` reject an invalid branch name |
| `in_progress_label` | Optional label added while Machinist is actively working on an issue and removed when the job returns without a pull request, fails, or finishes. Must differ from `label` |
| `poll_seconds` | Seconds between polls. Minimum `10`, defaults to `60` |
| `max_jobs_per_hour` | Maximum number of jobs GitHub Issues can start in any rolling hour. Defaults to `10` |

Startup (and `machinist reload`) rejects the configuration if `github_issues` is configured with
an empty `allowed_users`, if no `github.app` or `GH_TOKEN` is available, if `in_progress_label`
matches `label`, if `poll_seconds` is under `10`, if `max_jobs_per_hour` is not positive, if
`github.repositories` is empty, if `github_issues.repositories` names a repository outside
`github.repositories`, if `pipeline` does not exist in the factory, or if `pipeline` declares
required inputs with no `default:`.

### 3. Apply and check that it works

1. If `github.app` or `GH_TOKEN` is already loaded in the running control plane, apply the
   config change without restarting:

   ```sh
   machinist reload
   ```

   If you also added or changed `GH_TOKEN` in the process environment, restart the control
   plane instead.
2. In a watched repository on GitHub, create a small test issue (such as "Add a sentence to the
   README saying hello") and apply the `machinist` label from an account listed in
   `allowed_users`.
3. Within a minute, Machinist comments on the issue that it started a job (and applies
   `in_progress_label` if configured). The job appears on the web app's **Jobs** page with
   source **GitHub** (`source: "github"` in the [run API](run-api.md)).

If nothing happens, read the control plane's log. Issues labeled by someone outside
`allowed_users` (or whose labeling actor cannot be verified) are logged and ignored.

## Trigger label and actor verification

Pull requests are excluded from issue polling. For every open non-PR issue carrying `label`,
Machinist inspects the issue's timeline (`/repos/{owner}/{repo}/issues/{number}/timeline`) to
find the most recent `labeled` or `unlabeled` event for that label and checks the event's actor
against `allowed_users` (case-insensitively).

Verification **fails closed**: Machinist ignores the issue and logs why if the actor is missing,
if the label was subsequently removed, if the actor is not in `allowed_users`, or if the issue's
timeline exceeds 20 pages (2,000 events) so the newest labeling event cannot be read with
certainty.

## Wait for native issue dependencies

Set `github_issues.respect_blockers: true` to check GitHub's **Blocked by**
relationships before starting a new issue job. Give the integration read
access to the blocking issues. Only dependencies visible to GitHub's API
can be checked. Any open blocker or failed lookup defers the issue without
spending a job slot. Other assignments can proceed. Machinist rechecks the
issue, label and dependencies on subsequent polls, including after restart.

Closing or removing the last blocker releases the job. Closing an issue
without merging a PR also counts as closing the blocker. Cycles stay
blocked until someone breaks them. This setting does not stop existing
jobs or interpret dependency instructions in issue text.

## Choose a pipeline per issue

By default, GitHub Issues jobs run the `github_issues.pipeline` configured in `config.yaml` (or
`server.default_pipeline` if unset). To run a different pipeline for a specific issue, add a
`pipeline:<name>` label alongside the trigger label (legacy alias: `preset:<name>`, matched
case-insensitively on the prefix with whitespace trimmed), such as `pipeline:spec-and-build` or
`pipeline:cross-model-review`.

- The named pipeline is validated against the currently loaded factory pipelines (including changes
  applied live with `machinist reload`).
- If an issue has multiple `pipeline:` / `preset:` labels naming different pipelines, names a
  pipeline that does not exist, or names a pipeline declaring required
  [pipeline inputs](factory.md#pipeline-inputs) with no `default:`, Machinist does not start a job
  and does not fall back to the default pipeline. Instead, it comments on the issue explaining why
  (once per trigger labeling, not on every poll or edit).
- Once you update or remove the label so it resolves to a valid pipeline, Machinist picks the issue
  up on the next poll.

## Choose a base branch per issue

By default, jobs branch from and open pull requests against the repository's default branch, or
`github_issues.base` if set. To target another branch for a specific issue, add a `base:<branch>`
label alongside the trigger label, such as `base:release/next` (prefix matched case-insensitively,
whitespace trimmed). The label wins over `github_issues.base`.

- Repeating the same branch is fine. If an issue has `base:` labels naming different branches, or a
  label that is empty or not a valid git branch name, Machinist does not start a job and does not
  fall back to the configured base. Instead, it comments on the issue explaining why (once per
  trigger labeling).
- The label is read when the job starts. Adding or changing it on an issue that already has a job
  does not change that job.

## What Machinist does in GitHub Issues

Machinist writes to GitHub Issues from the control plane. The coding agent never gets
permission to manage issue intake on its own. Every comment Machinist posts carries an
invisible HTML marker (`<!-- machinist -->`) so Machinist never mistakes its own status
comments for human follow-up replies — even when `GH_TOKEN` belongs to an allowed user.

- **Pickup.** Ensures the issue is open and carries the trigger label, adds `in_progress_label`
  when configured, and posts a comment saying Machinist started a job.
- **Approval gate.** When a job pauses at a [`gate:` step](factory.md#approval-gates),
  Machinist posts one comment with the gate's static `message` and a link to the job in
  Machinist (when `server.public_url` is set) so someone can approve or deny it there. Gate
  `details` files are never posted to GitHub.
- **Pull request.** Comments the pull request link on the issue.
- **Merge.** After required checks pass on the merge commit, removes the trigger label (and `in_progress_label`
  if configured), closes the issue as `completed`, and posts a closing comment.
- **Closed.** When the pull request closes without merging, comments on the issue with the pull
  request link and leaves the issue open.
- **No pull request.** When the job ends with nothing to change (such as missing requirements),
  removes `in_progress_label` (if configured), keeps the trigger label, and comments the job's
  result so a person can reply.
- **Failure.** Removes `in_progress_label` (if configured), keeps the trigger label, and
  comments the failure reason so a person can reply.
- **Follow-up comments.** A comment posted on the open, trigger-labeled issue by someone in
  `allowed_users`, after the job started and once the job has ended, runs the same job again on
  the same branch and pull request with the comment appended to its log. A comment left while
  the job is running or waiting at a gate is deferred until the job ends, so a comment never
  wipes out a pending gate. Comments by anyone outside `allowed_users`, comments on closed or
  unlabeled issues, comments on pull requests, and Machinist's own comments are ignored.
- **Cancel.** If someone removes the trigger label from the issue, closes the issue, or deletes
  it, Machinist cancels the active job (whether running or waiting at a gate) on the next poll.

Each status update happens once per job. If a write to GitHub fails, the next poll tries again.

## Live reload

Enabling, disabling, or updating `github_issues` in `config.yaml` (`label`,
`in_progress_label`, `allowed_users`, `repositories`, `pipeline`, `base`, `poll_seconds`,
`max_jobs_per_hour`) takes effect immediately with `machinist reload` without restarting the
control plane or interrupting running jobs. If the reloaded configuration is invalid, Machinist
rejects the reload and keeps the previous poller running. Changing environment variables such
as `GH_TOKEN` still requires a restart.

## How polling works

- The first poll starts from now, so turning GitHub Issues on does not start jobs for issues
  that already had the trigger label.
- Machinist persists its poll and reply cursors in the database, so restarts neither miss nor
  repeat issues or comments.
- Past `max_jobs_per_hour`, newly labeled issues and follow-up replies wait for a later poll.
- When GitHub returns a rate limit (`429` or `403` rate-limit response) or a transient error,
  the wait doubles each time up to five minutes and resets to `poll_seconds` once a poll
  succeeds.

An issue's title and body become the job's prompt, and anyone who can open or edit an issue in
the repository may have written them. `prompts/rules.md` tells the agent that the prompt cannot
change its rules. Allow only people you trust in `allowed_users`, and read an issue carefully
before applying the trigger label.
