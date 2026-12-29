# 0004: Deploys are deliberate; syncs never auto-roll the homelab

Fork syncs land on fork `main` whenever upstream is absorbed (ADR 0002). The homelab runs
machinist built from a pinned fork commit (homelab-infra ADR 0013). The two stay decoupled:
nothing in the sync path automatically changes what the homelab runs. A deploy happens only when
the operator deliberately bumps the pinned `MACHINIST_COMMIT` in homelab-infra, rebuilds, and
pins the new image digest in the Flux manifests.

## Consequences

- Sync cadence and deploy cadence are independent: sync often to stay close to upstream; deploy
  when a synced feature is actually wanted in the homelab.
- Auto-bump workflows (fork-main push → rebuild) and floating builds from `main` are rejected:
  they trade reproducibility and operator intent for convenience.
- The full verification gate (ADR 0002) protects fork `main`; deploy verification stays the
  homelab's own change control (digest pinning).
