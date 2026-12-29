# Machinist Fork Context

Strictly a domain glossary for the cachemoney/machinist fork. Not an implementation guide.

## Upstream
The canonical machinist repository (owainlewis/machinist) whose main is the source of truth this fork tracks.

**Avoid:** origin, parent repo

## Fork
The user's machinist copy (cachemoney/machinist) that carries fork-only work — the opencode harness, kuberunner configuration, CI tooling — on top of upstream history.

**Avoid:** downstream, clone

## Upstream sync
Bringing upstream's main changes into the fork as a merge commit that passes the full verification gate, while preserving fork-only work. The relationship is one-way: upstream feeds the fork, never the reverse.

**Avoid:** pull, rebase, squash-import

## Harness
One coding agent's command line in machinist's harness registry (agy, claude, codex, opencode, pi); each harness runs a step's prompt and reports usage.

**Avoid:** agent, runner, model

## Deploy
The deliberate act of advancing the homelab's machinist to a chosen fork commit. Never an automatic consequence of a sync.

**Avoid:** rollout, release, auto-deploy

## dist
The committed build output of the control plane web UI: content-hashed bundles regenerated from source, never hand-merged.

**Avoid:** frontend assets, web build, static files
