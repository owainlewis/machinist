# Examples

`machinist init [directory]` copies these files to the current directory, or the one named:

- `config.yaml` configures the control plane.
- `runner.yaml` configures a local runner.
- `factory/agents/` holds the agents (`implement`, `review`, `revise`, `publish`, and
  `merge-gate`). Each file names its harness (`agy`, `claude`, `codex`, or `pi`), an optional
  model, and the agent's prompt.
- `factory/prompts/` holds shared prompts (`rules.md` for every agent, and `merge-policy.md`
  for `merge-gate`).
- `factory/scripts/` holds shell scripts on `PATH`.
- `factory/factory.yaml` holds every pipeline in one versioned file, starting with the `default`
  pipeline: `checkout`, `implement`, `publish`, `merge-gate`, and `merge`. When `github.auto_merge`
  is `true`, low-risk approved pull requests merge once their checks pass. (`review`, `revise`, and
  their scripts also ship in `factory/` for opt-in review pipelines such as
  `pipelines/cross-model-review.yaml`.) To run the same steps on another harness or model without
  copying agents or scripts, add an entry under `pipelines:` in `factory/factory.yaml` with
  `extends: default` and pipeline-level or per-step `harness:` and `model:` overrides:

  ```yaml
  pipelines:
    neon:
      description: Default steps on Antigravity (Gemini 4 Neon).
      extends: default
      harness: agy
      model: gemini-4-neon-high
  ```

`merge-policies/` holds starter `.machinist/merge-policy.md` templates (`conservative`,
`balanced`, `fast-startup`, and `strict-fintech`). See [Merge policies](../docs/merge-policies.md).

`pipelines/` holds copy-paste pipeline recipes (cross-model review, spec with approval gate,
`on_merge` staged deploy, parameterized `inputs` with `trigger`, PR-only observe mode, and
`rsi-observe.yaml` for reviewed PR-only RSI runs).
They are not installed by `machinist init`; add the ones you want under `pipelines:` in
`factory/factory.yaml` (or copy them into `factory/pipelines/` if using the directory layout) and
run `machinist reload`. See [Pipeline recipes](../docs/pipelines.md).

`automations/` holds copy-paste scheduled automation recipes (such as `rsi-nightly.md`, which runs
one bounded RSI tick per weekday via `rsi-observe.yaml` against `RSI.md` and `principles.md`). Add
the pipeline under `pipelines:` in `factory/factory.yaml` (or copy it into `factory/pipelines/`)
and copy the automation into `factory/automations/`, then run `machinist reload`. See
[Automations](../docs/factory.md#automations).

`scorers/` holds an opt-in post-completion scorer example (`quality.md` and `factory.yaml`).
Scoring is off by default in `examples/factory/`. Copy `scorers/quality.md` into
`factory/scorers/quality.md`, add `scorers: [quality]` to a pipeline in `factory/factory.yaml`,
validate with `machinist factory validate`, and run `machinist reload`. Review the
[scorer trust implications](../docs/factory.md#post-completion-scorers) before enabling.
