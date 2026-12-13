# A simpler Machinist factory

**Proposed.** This is a delivery plan, not supported configuration. See the
[current factory guide](../factory.md) for what works today.

A user should be able to open one file, see every pipeline and follow each
reference to the instructions or script that runs. The same definition should
explain what the app shows. Quality measurement is optional.

## Design principle

Prefer the smallest design a maintainer can explain from the files. Keep one
execution model, one place to resolve each setting and one owner for each
piece of configuration. Each increment must be useful on its own. If a
convenience needs a parallel parser, scheduler or policy system, stop and
revisit the convenience. Remove temporary paths when their purpose ends.

Borrow the entry point, editor support and scoring concepts from
[Open Factory Spec v0.1](https://github.com/warpdotdev/open-factory-spec/blob/main/SPEC.md).
This is Machinist's own schema. Keep our [terminology](../../TERMINOLOGY.md)
and straight-line pipelines. Leave delegation to prompts and native
subagents. No Foreman resource, graph engine or managed skill registry.

## 1. One place for pipelines

The proposed `factory/factory.yaml` below shows two pipelines after the
defaults increment. The first increment works without `agent_defaults`.
The example assumes an existing implement agent and checkout script. It
demonstrates local work only. The shipped pipeline keeps its publish, gate
and merge behavior. An explicit harness in the implement agent (Claude in
the current starter) wins over the example Codex default.

```yaml
schema_version: "1"
name: gradientwork
description: Engineering jobs for Gradientwork
agent_defaults:
  harness: codex

pipelines:
  default:
    steps:
      - name: checkout
        run: checkout.sh
      - name: implement
        agent: implement
  quick-fix:
    extends: default
    timeout: 15m
```

- Require version "1" and a nonempty mapping of pipelines. Use the existing
  pipeline name rules. Name and description are optional display metadata.
  Reject duplicate keys, unknown fields and unsupported versions with a file,
  field and actionable error. Do not silently fall back on parse failure.
- Each mapping value has today's pipeline semantics, including inheritance,
  overrides, approvals and triggers. Resolve into the same pipeline model.
  Keep the default pipeline and repository access in `config.yaml`, machine
  settings in `runner.yaml` and resource discovery in the current directories.
  `manifest.yaml` remains generated upgrade bookkeeping.
- Without the new file, preserve all current `pipelines/` and `presets/`
  behavior, including existing duplicate checks. Reject a consolidated file
  alongside any directory pipeline definitions, naming both sources. Empty
  directories are harmless. Never choose a winner by load order.
- Startup, offline validation and reload must agree. A rejected reload
  preserves the active factory. Equivalent inputs yield the same resolved
  steps, routing and job behavior with no storage or runner protocol change.

### Upgrades and adoption

Ship reading and safe maintenance together. Re-running init, checking for
updates and upgrading must respect the installed layout, even for factories
created before this release. Never recreate a second layout, silently replace
edits or report a missing starter just because its layout differs.

New installs use the consolidated starter only after both layouts pass those
checks. Keep one source for starter behavior. Track the consolidated file as
one unit. If customized, show the proposed diff and leave the file alone.
Editing one pipeline therefore opts the whole file out of automatic
replacement. Accept that trade-off to avoid a YAML merge engine.

Offer explicit `machinist factory migrate` for existing users. Preview by
default. Require explicit apply, preserve originals outside discovery and
show how to restore them. Validate equivalence before switching. Refuse
collisions and unsupported input without loss. On interruption provide a
recoverable state and clear instructions. Never run migration on upgrade.
An older binary needs the original layout restored before downgrade.

## 2. Make configuration easy to author

- Optional `agent_defaults` contains only harness and model. It fills missing
  agent settings. Preserve existing job overrides and the ordering of step,
  pipeline and agent settings above these defaults. A different harness must
  not inherit an incompatible model or command. Agents still need an
  effective harness. Resolve consistently for routing, display, direct agent
  steps and scripts calling `machinist agent`. Do not rely on a factory file
  being present on the runner.
- Publish a versioned JSON Schema for the consolidated YAML with an editor
  example. Check shared valid and invalid fixtures against the loader and
  schema. Keep cross-file and inheritance checks in `machinist factory validate`.
  Do not require a network call for validation.

## 3. Make the factory visible

Give the existing pipeline and agent inspector a read-only Factory entry.
Show identity, effective pipelines and ordered steps, linked agents and
automations, and where to edit them. Use the loaded factory and existing
access rules. Preserve existing Settings links. No separate inventory,
in-browser editor or new permissions. Show scorer references when supported.

## 4. Measure completed work

This proposal revises the isolation requirement in the
[earlier scorer design](scorers.md). For v1, operators may explicitly trust
a scorer like any other agent on their runner. It can have write access,
credentials and network access under the [existing trust model](../../SECURITY.md).
A prompt cannot enforce read-only behavior. Use trusted factories only.
Teams needing stronger isolation should leave scoring disabled.

Proposed pipeline field: `scorers: [quality]`. Omitted means off. Start with
one scorer per pipeline. An omitted field on a child inherits its parent,
and `[]` disables it. Do not introduce a general step output language.

Example `factory/scorers/quality.md`:

```markdown
---
name: Request fit
harness: codex
sampling_rate: 25
passing_score: 2
labels:
  - {value: missed, score: 0}
  - {value: partial, score: 1}
  - {value: met, score: 2}
---
Compare the original request with the completed diff.
Choose missed for a forbidden change or a wholly missed request,
met for full coverage with regression tests, otherwise partial.
Explain the choice in one sentence.
```

The file stem is the reference. Require an explicit scorer harness and allow
an optional model. Never inherit a builder override. Only consolidated
factories can opt in. Freeze the opt-in and rubric with the run before
reloads can change them. If this evidence is unavailable, skip scoring.
Require a nonempty rubric, unique label values and integer scores. A label
passes when `score >= passing_score`. Require at least one passing label
and one below the threshold. Sampling
is an integer percentage, default 100. Zero disables calls. Validate
references and reject invalid definitions before any work starts.

```json
{"label":"partial","reason":"The API accepts the name but the browser still disables Add."}
```

This contract replaces the earlier scalar reference, numeric response and
abstention format. Accept only a declared label and a bounded, nonempty
plain-text reason.
Machinist derives the score and whether it meets the threshold. Neither
feeds a gate, retry, trigger or success decision.

1. **Prove the execution boundary first.** Use a disposable factory and
   fake harness. Start with successfully merged jobs with a known request
   and verified immutable diff. Skip missing or ambiguous evidence. Reuse
   existing runner and harness capabilities. Score after the parent result
   is durable, outside its transaction and timeout. An ordinary final step
   can fail the run. Creating an `on_merge` trigger currently shares the
   parent's transaction. Do not assume either provides this boundary.
   If this requires a new service or scheduler, pause runtime work and
   record the smallest alternative. Do not expose inert settings.
2. **Deliver one working path.** Make a stable sampling decision per run
   and scorer. Pin the rubric and change, bound time and output and avoid
   duplicate calls on redelivery. Record failures separately, including
   timeout and malformed output. No automatic retries. Disabled factories
   incur no calls. Do not change existing job or merge behavior.
3. **Show the evidence.** Persist the result against its run with commit,
   rubric revision, model, duration and reported usage and cost. Preserve
   unknown cost. Apply job retention and visibility rules. Show the label,
   reason, score, threshold result and usage on the job page. Distinguish
   unavailable results from low scores. Hide scoring when disabled.

## Delivery checks and stopping points

Release the configuration and inspector independently of scoring. Keep
unshipped examples in this design until supported. For each change run
`just check` and focused tests, review the diff independently and verify CI.
Exercise upgrades on untouched and edited factories. Test storage on SQLite
and PostgreSQL, and verify any UI on desktop and mobile across applicable
roles. Test scorer failures with a fake harness and compare parent outcomes
with scoring disabled. Never rely on live model calls for acceptance.

Leave benchmarks in ENG-367 until historical examples and blinded human
judgments demonstrate useful scores at acceptable cost. Defer aggregate
dashboards, automatic optimization and OFS import or export.
