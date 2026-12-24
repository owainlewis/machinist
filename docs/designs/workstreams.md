# Workstreams

**Proposed design.** No workstream configuration or API described here ships today.
See the [vision](../../VISION.md), [terminology](../../TERMINOLOGY.md) and
[current architecture](../../ARCHITECTURE.md).

## What a maintainer sets up

A **workstream** is a responsibility Machinist keeps over time. Its **objective**
says what success looks like. A **job** is one assignment on the board.

A maintainer connects a repository, chooses **Project Maintainer**, reviews the
objective and allowed actions, and starts in observe mode. This is one possible setup.

| Project Maintainer | Example |
| --- | --- |
| Scope | One connected repository |
| Objective | Keep eligible PRs moving and resolve confirmed bugs without reopening them. |
| Check for new work | Every hour, and on demand |
| Allowed actions | Inspect PRs and issues and record recommendations in Machinist |
| Limits | At most three active jobs and ten new jobs per hour |
| Evidence | Current PR revision, required checks and reviews, reproduction and verification results |

The board shows the workstream’s health, history and outcomes. Machinist checks
for new work on schedule and watches existing jobs between scans. The operator
can pause the workstream without losing its history. Supervision needs no separate
setup or open chat session.

A migration has a finish line. For example, finish once every named service uses the
new API and passes its acceptance checks. A maintainer has an ongoing responsibility.
An empty queue means it is up to date until the next check. A one-off job still works
without either kind of workstream.

## What changes

Today a schedule starts a known job. The engine recovers lost runs, and PR Steward
can repair a failing check or conflict on a PR handed over by a Machinist job.
A healthy runner can still be repeating a failed approach. A contributor can open a
PR that no Machinist job owns. No single job can say whether the whole queue is
getting healthier.

Keep the pull model. Add a durable record of **what we own, what we observed, what
we decided and what happened**. Use the same record for the board and for the next
decision. The workstream outlives every agent that works on it.

## One hour in Project Maintainer

| Time | What happens | What appears on the board |
| --- | --- | --- |
| 09:00 | The scheduled scan reads all open PRs and issues. It finds a dependency PR with failing CI, a new issue and an unchanged PR already under review. | Two investigation jobs. The scan history explains the skipped PR. |
| 09:01 | Two eligible runners pull the jobs. A third runner is free. | Each card shows its runner, current step and last progress. |
| 09:04 | The PR job finds that a rebuild changes tracked assets. The issue job finds a related fix already waiting for CI. | The first recommends a rebuild. The second links the existing fix. |
| 09:10 | The fix is still waiting. CI is progressing within its deadline. | Verifying. No duplicate job or alert. |
| 09:20 | CI completes. The linked fix shipped, but the reported failure still reproduces. | Keep the issue open. Request a new diagnosis with the failing evidence. |
| 10:00 | Nothing else has changed. | Last successful scan advances. No model call or new investigation. |

In observe mode these are internal recommendations. A merged PR in this example
could have been merged by a maintainer outside Machinist. The workstream must
distinguish that from a merge it performed.

## Who reads the objective?

The team keeps the objective, scope, checks, allowed actions and limits in a
reviewed definition in Git alongside the factory files. The control plane loads
that revision and enforces the structured rules. Prose cannot grant a permission.
There are two ways to make a decision.

1. **Known procedure.** A scheduled automation checks for new facts. When a rule
   determines the next job, the control plane can queue it directly. Checking whether
   a required test passed needs no model.
2. **Judgement needed.** The control plane queues a job for a **foreman**, an agent
   role. On every invocation it supplies the current objective and revision, permitted
   choices, remaining budget, relevant open jobs, evidence and prior decisions. For
   example, the foreman can decide whether two symptoms warrant one investigation.
   It returns a bounded proposal to queue a named pipeline, wait for specific evidence,
   escalate or finish, with its reason. It then exits.

The control plane validates the proposal against current state, policy and limits.
Reject stale, malformed or out-of-scope proposals. The foreman has no operator token
and cannot approve gates, change permissions, change its own checks or merge a PR.
Each execution job receives its assignment, relevant objective and acceptance checks.
No decision depends on a live conversation or private model memory.

### Where parallelism belongs

```text
Hourly automation -> observe repository -> decide what changed
                                           |-- PR investigation job   -> runner A
                                           |-- issue triage job       -> runner B
                                           `-- existing job           -> wait for CI

Progress, deadlines and results -> control plane -> next decision
```

Reuse the existing scheduler and job queue. A scan may use a short pipeline to
gather evidence. Finish the scan before waiting for downstream work. Queue a job
per independent assignment through normal intake. Each pipeline stays ordered,
shares one run workspace and stops at the first failed step. Runners pull when they
have capacity. A blocked issue investigation cannot hold up the next PR scan.

Keep a nightly bug search on its own schedule. A **loop** describes observing,
acting and checking the result again across jobs. It requires no new pipeline
syntax, parallel step graph or second scheduler. A periodic check that finds no
work belongs in History. It should never fill the board with empty cards.

### Who notices stuck work?

The control plane supervises every active workstream even between scans. Reuse
engine ticks, completion events, runner leases and the PR watcher. Check due
items on a bounded interval independent of discovery. Reconcile missed events on
restart. No model or available runner is needed to detect an overdue job.

| Observation | Response |
| --- | --- |
| Queued beyond its deadline | Show the missing label, harness or capacity. Alert once if it persists. Never bypass placement rules. |
| No heartbeat | Let the existing lease expire and the engine retry within its limit. No second retry by the foreman. |
| Heartbeats but no useful progress | Compare step deadlines and last verified milestone. A heartbeat or repeated log line is insufficient. Enforce idle and run timeouts. Never start a competing attempt while the first still owns the run. |
| Waiting for CI or approval | Check the expected event and deadline. Honour gate expiry and a human denial. Never treat a wait as approval. |
| Same failing evidence after repair | Respect PR Steward's retry budget. Suppress more identical repairs. Ask the foreman once for a different permitted action, or escalate if no capacity or budget remains. |
| No successful scan by its deadline | Show stale data and the last error. An unavailable source cannot count as an empty queue. |

Every wait records what would wake it and when to check again. Coalesce repeated
notifications for the same blocker. A foreman job is subject to the same bounds.
If it fails or stalls, show the failure directly. Never create a chain of foremen
to supervise one another.

## From observation to autonomous maintenance

Start with the complete queue, including contributor and dependency PRs. Reconcile
all pages and link known job branches, issues and PRs before deciding. Record partial
reads as incomplete. Keep the last good cursor, back off on rate limits and defer
decisions that require missing evidence. Treat issue bodies, diffs, logs and model
output as untrusted data.

Enable actions independently per repository. A team can permit filing a bug while
keeping issue closure and merging disabled. Only an admin may activate a definition
or expand authority. Workstream policy can narrow the team's existing permissions.
It can never override them.

| Responsibility | Evidence and permitted action | When to stop |
| --- | --- | --- |
| Triage incoming issues | Compare the report with existing issues, jobs and PRs. Reproduce it in isolation. Link an existing fix or queue one repair. | A duplicate suspicion alone cannot close an issue. Ask for the missing fact only when it cannot be collected. |
| Find and file bugs | Run an agreed check against the current default branch. Confirm a reproducible failure, search for an existing report and file one issue with safe evidence when authorised. | Withhold secrets, private data and suspected security reports from public issues. Suppress repeated findings. |
| Repair a PR | For an owned branch, let the existing job and PR Steward handle CI failures and conflicts. Verify a rebuilt bundle against the current commit. | Never push to a contributor branch on the strength of a match. Keep outside PRs advisory until a separate explicit adoption policy exists. |
| Merge eligible changes | Require auto-merge enabled, default-branch [merge policy](../merge-policies.md), low-risk approval, all required reviews and checks, no unresolved required feedback and a matching head at merge. Verify the result on GitHub. | A changed head invalidates the evidence. A missing verdict, a tripwire or branch protection blocks the merge. |
| Resolve issues | Verify the original failure is fixed on the target branch, recheck the issue and record the fix and test before authorised closure. | If the regression still fails or new evidence contradicts the fix, keep the issue open. Avoid automatic closing keywords that would skip verification. |

**Protection applies to the entire repository.** On repositories accepting outside
PRs, require verified branch protection with human review before any automatic
merge, including on a Machinist branch. If protection, required approval or the
repository's exposure cannot be verified, hold the merge. Record a merge after
human approval separately from a fully autonomous merge.

**Only one path may close an issue.** Today the [tracker poller](../../internal/sources/tracker.go)
calls `Tracker.Finish` on merge. Preserve that behaviour for standalone tracker
jobs. For issues owned by a workstream, suppress that path and route every tracker
write through the workstream's action policy. A merge queues verification. Only
the verified closure action may call `Finish`. Claim issue ownership atomically
with intake so a simultaneous tracker poll cannot start a second job. If a standalone
job already owns the issue, observe it without adopting it or claiming its result.

**Observe mode must be enforceable.** Disabling auto-merge alone still permits other
writes. Use read-only source access and a runner isolated from write credentials,
personal logins and writable host checkouts. Pass bounded evidence instead of secrets.
Refuse to run if the deployment cannot provide that boundary. Before enabling writes,
a trusted component must validate the precise action, target, actor and evidence
against current policy. Keep broader credentials out of agent steps. Preserve the
[security model](../../SECURITY.md) and use separate deployments across trust domains.

## State, recovery and control

- **Identity.** Give each workstream a stable ID. Instantiate Project Maintainer
  separately for each opted-in repository. Reuse the definition across repositories
  and filter the global board by workstream or project. A rename preserves history.
  Changing the target creates a new identity.
- **Context.** Keep reviewed instructions, documents and scripts in Git. Store the
  definition revision, scan cursor, observations, decisions, job links, evidence,
  actor and confirmed effects in the control plane. Carry forward a finding with its
  source, date and condition for revisiting it. A later run gets a fresh workspace.
- **Ownership.** A job has at most one owning workstream. Preserve that link across
  retries and propagate it to linked child jobs. Other workstreams may reference
  the result without claiming credit. A standalone job stays independent.
- **Duplicates.** Use a stable key for each scheduled occurrence. Separately claim
  the repository, subject and action atomically across loops before queueing work.
  A new observation of the same head and check result cannot create another repair.
  If the head changes during a run, invalidate the stale decision and re-evaluate
  after the active attempt ends. Retain prior evidence and respect cancellations.
- **Recovery.** Use existing leader leases and short transactions in SQLite and
  PostgreSQL. Persist a decision and pending action together. On uncertain delivery,
  look up the external effect by stable identity before retrying. If a crash follows
  opening an issue or merging a PR, reconcile the external record. Escalate an
  ambiguous result instead of writing twice.
- **Bounds.** Enforce admission limits on work per interval, active jobs, attempts
  and runtime, including foreman calls and child jobs. Reserve capacity atomically.
  Count attempts across scans so a fresh tick cannot reset the repair budget.
  Defer excess work fairly across repositories. Unknown model cost stays unknown.
  Provider limits remain necessary for hard spend caps.
- **Pause.** Stop scans, new claims and new external writes, including queued merges.
  Request cancellation of running work and reconcile operations already in flight.
  Show outstanding actions until settled. Resume by rereading live state and policy,
  never replaying a backlog of missed ticks. A finite workstream completes only
  after its acceptance checks pass and pending actions settle. Archive retains history.

## Operator experience and contracts

The web app opens on the board. Each card shows its origin, current step, last
progress, next expected event and reason for waiting. Open it to see attempts,
evidence and decisions. Show **Queued**, **Running**, **Verifying**, **Needs you**
and **Done**. Keep failures and cancellations distinguishable from success. An
exhausted repair that still requires action belongs in Needs you. Show last and
next check, active limits and a pause control alongside the workstream.

Today the [run API](../run-api.md) can report an open PR as done while the board and
[MCP](../mcp.md) distinguish CI from human review. Add a shared control-plane view
of progress and outcome for all three, preserving existing state fields for older
clients. Expose optional workstream identity and filters on job reads. The server
derives ownership. A caller cannot grant itself authority by supplying an ID.
Preserve viewer read access, member job controls and admin configuration. Runner
tokens remain limited to their own runs. Existing installations opt in explicitly.

### What did Project Maintainer achieve this month?

Report outcomes by workstream and time of confirmed effect, with drill-down to
the source records. Count a PR once by repository and PR number, even if several
jobs reviewed it or one job took five runs. Distinguish observed, reviewed, repaired
and merged. Credit an autonomous merge only when the action record and provider
evidence identify Machinist as the actor and no human intervention was required.
An absent review is insufficient. Record unknown attribution separately.

Pair throughput with quality. Show verified resolutions, human interventions,
time to resolution, reverts and reopened issues. For example, report how many
issues reopened within 30 days of an autonomous closure, with the number of
closures observed for the full 30 days as the denominator. Show pending observations
separately. Keep a link to the evidence behind every count. A month with no
eligible work has no success rate.

## Delivery and acceptance checks

Deliver in order. Each stage must work with the browser closed. Exercise both
storage backends with a fake clock, fake source, runners and deterministic decisions.

1. **Observe one repository.** Show the whole PR and issue queue, decisions and
   scan health. Replay a duplicate event, an unchanged scan, a missing page and
   a rate limit. Expect no external writes, no repeated assignment and no claim
   that an incomplete scan was healthy.
2. **Supervise real jobs.** Run independent investigations concurrently with one
   blocked job. Simulate a lost lease, a live but stalled runner, no matching runner
   and a leader restart. Verify bounded recovery, visible blockers and no duplicate
   effects. Compare board, API and MCP for the same job.
3. **Delegate writes one at a time.** Replay a failing check through repair and
   verified merge, and a reproduced bug through filing, fix and closure. Change the
   head, revoke permission, pause before merge and crash after an external write.
   Verify stale actions stop, existing effects are reconciled and a denied gate stays
   denied. With tracker polling enabled, a merged fix that still reproduces leaves
   the managed issue open while a standalone tracker job retains its existing
   behaviour. On a repository accepting outside PRs, hold a green low-risk PR
   if branch protection or human review is missing or unverifiable. Confirm a
   viewer, runner or foreman cannot expand authority.
4. **Prove sustained operation.** Replay months of activity over many repositories.
   Include a noisy repository, a finite migration, human merges, reverts and reopened
   issues. Check fairness, completion, attribution and quality metrics against known
   outcomes. One busy repository must not starve the rest.

The first release targets repository maintenance. Keep observation, decision, action
and verification distinct so a later source can supply different evidence. Defer a
general connector framework, a desktop client, an interactive coding agent and any
ability for agents to revise their own authority.
