# MCP

A bot or assistant can connect to Machinist over [Model Context Protocol](https://modelcontextprotocol.io) (Streamable HTTP, JSON-RPC 2.0) at `POST /mcp` on the control plane, using the same bearer tokens as the run API.

## Create a scoped token

Give each caller a separate token. For an external manager, use the CLI to issue `submit`.
Reserve `run` and full operator tokens for people who can decide approval gates.
Existing `run` tokens keep that power. Replace and revoke any held by a manager.

```sh
# Inspect jobs and output, list automations and read stats.
machinist token create watcher --scope read

# Also start and cancel jobs, including jobs waiting at gates.
machinist token create manager --scope submit

# Also approve or deny gates and rerun jobs.
machinist token create alice --scope run
```

The table below shows the minimum scope. A `submit` token calling `approve_job`,
`deny_job` or `rerun_job` gets a tool error and HTTP `403` for individual calls.
Batches report errors per call. Cancelling a job records no gate decision.

Existing unscoped operator tokens keep full access, including MCP. Runner tokens cannot use MCP. Scoped tokens cannot sign in to the web app or manage tokens and projects.

Revoke one token without affecting any other:

```sh
machinist token revoke manager
```

## Connect

Send JSON-RPC 2.0 requests to `POST $MACHINIST_URL/mcp` with `Authorization: Bearer $TOKEN`:

```sh
curl -sS -X POST "$MACHINIST_URL/mcp" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'
```

## Tools

| Tool | Scope | Purpose |
| --- | --- | --- |
| `list_jobs` | `read` | List jobs newest first, optionally filtered by `repo`, `state` (`queued`, `running`, `waiting`, `waiting_for_ci`, `needs_you`, `verifying`, `done`, `failed`, `cancelled`), `source` (including `trigger`) and `limit`; includes optional `base_branch`, `gate`, `parent_id`, and `merge_gate` |
| `list_automations` | `read` | List automations with their optional `base_branch`, schedule, `next_due` and `last_job` |
| `run_job` | `submit` | Uses the [run API retry rules](run-api.md#start-a-job). Conflicting requests return a tool error and HTTP `409` for individual calls. Start a job by `automation` name, or a custom job with `repo` and `prompt` (optional `base_branch` to fork from and target a non-default branch, `pipeline` — legacy alias `preset` — `vars` string map of pipeline inputs, `harness`, `model`, `key`; `repo` stays a top-level argument and is not passed inside `vars`) |
| `get_job` | `read` | Get a job's `state` (including `waiting`, `waiting_for_ci`, `needs_you` and `verifying`), optional `base_branch`, `vars`, `steps`, `current_step`, `latest_action`, `gate` (`step`, `message`, `details`, `waiting_since`, `timeout_at`, plus decision fields once decided), `parent_id`, `children`, `pr_url`, optional `merge_gate` (`decision`, `risk`, `reason`) and summary. Includes `reviewed_head_sha`, `reviewed_base_sha`, `merge_sha`, `main_ci_url` and `main_verified_at` when available |
| `get_job_output` | `read` | Read decoded run output, optionally filtered by `step` or tailed incrementally with `after` |
| `approve_job` | `run` | Approve a job paused at an approval gate (`id`, optional `reason`) so it resumes from the next step |
| `deny_job` | `run` | Deny a job paused at an approval gate (`id`, optional `reason`), cancelling the job |
| `cancel_job` | `submit` | Cancel an active (`queued`, `running`, or `waiting`) job; its pull request stays open |
| `rerun_job` | `run` | Start a new attempt for an ended job (`job_id`) |
| `get_stats` | `read` | Get Dashboard throughput, PR merge rate, cycle time and spend metrics (optional `days`, `repo`) |
