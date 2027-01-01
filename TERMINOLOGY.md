# Machinist terminology

Use these names in the app, CLI help, API descriptions, examples and docs. Keep exact
identifiers when referring to existing commands, fields or stored values.

A team defines a **pipeline** once. A request creates a **job** that uses that pipeline.
A **runner** claims a **run** of the job and executes its **steps**. If the team retries
the job, the job keeps its ID and gets a new run.

## Proposed workstreams

The [workstreams design](docs/designs/workstreams.md) uses these terms. They describe
the proposal and introduce no supported configuration keys.

| Term | Meaning |
| --- | --- |
| Workstream | A responsibility the team delegates over time, with a stable identity, scope, policy, jobs and history. Project Maintainer is the first example. |
| Objective | The outcome a workstream must achieve or maintain, together with the evidence that demonstrates success. Use this term for the workstream's goal. |
| Loop | An automation that checks a workstream's current state, acts when needed and uses the outcome on the next check. |
| Foreman | An optional agent role that evaluates evidence and proposes what to do next. |

Use **job** for each assignment on the board. A workstream retains context across
jobs. A **workspace** remains the working directory of a single run.

## What the team defines

| Term | Meaning |
| --- | --- |
| Factory | The team's collection of pipelines, agents, prompts, scripts and file-based automations. See [Factory files](docs/factory.md). |
| Pipeline | An ordered list of steps. A failed step stops the run. |
| Step | One operation in a pipeline. Use the specific name where helpful, such as shell step (`run:`), agent step (`agent:`), approval gate (`gate:`) or trigger step (`trigger:`). |
| Agent | A configured role, such as `implement` or `review`, defined in `agents/<name>.md`. |
| Harness | The program that runs an agent, such as Claude Code, Codex, Pi or Antigravity. |
| Model | The language model the harness uses. An agent can leave this choice to the harness. |
| Prompt | Instructions or context sent to an agent. Distinguish the job prompt supplied by the caller from the agent's standing instructions. |
| Automation | A saved job definition that can run on demand or on a schedule. |

## What happens during execution

| Term | Meaning |
| --- | --- |
| Control plane | The service that accepts work, queues runs and records their progress and outcomes. |
| Runner | The daemon that asks the control plane for work and executes steps. Use **host** for the machine running the daemon and **sandbox** for an isolated execution environment. |
| Job | One request for work with a pipeline and a job branch (`machinist/<job-id>`). An issue in Linear or GitHub can be the source of a job. |
| Run | One attempt to execute a job. A run can start at the first step or continue from a checkpoint. |
| Workspace | The working directory shared by the steps of a run. |
| Checkpoint | Saved workspace state that allows a later run to resume work. |
| Subagent | An agent invoked by another agent within a harness. A subagent does not automatically get a Machinist job or run ID. |
| Child job | A separate, linked job created through a trigger step or an `on_merge:` rule. |

## Decisions and delivery

- **Approval gate** pauses a job between steps for a person to approve or deny it.
  Approval queues a new run that continues after the gate.
- **Review** evaluates a change and can request revisions. A review verdict and a merge
  decision answer different questions.
- **Merge gate** assesses the pull request against the team's merge policy. A low-risk
  verdict alone does not authorize a merge. See [Merge policies](docs/merge-policies.md).
- **Verifying** means a pull request has merged and the job is waiting for required checks on the merge commit. The Jobs board shows **Waiting for CI**.
- **PR Steward** can requeue work to address failed checks or merge conflicts within
  the configured retry limit.

## Naming rules

- Use **job** in product copy. Reserve `ticket` for existing internal names such as
  `internal/tickets` and `parent_ticket_id`. Use **issue** for a tracker item.
- Use **pipeline** in new examples and UI labels. Preserve `preset` where documenting
  a [legacy alias](docs/factory.md).
- Use **agent** for the role and **runner** for the daemon. When discussing Open Factory
  Spec, qualify its term **worker**. A foreman is a coordinating role an agent can play.
  Neither term introduces a separate Machinist resource.
- In proposals, use **scorer** for an evaluator that measures completed work and
  **benchmark** for a repeatable comparison across tasks. These are proposed terms,
  not supported configuration keys.
