# Documentation

Start with the [quick start](../README.md#quick-start).

See [Machinist terminology](../TERMINOLOGY.md) for the names used across the app, CLI and API.

## Use Machinist

| Guide | Use it to |
| --- | --- |
| [Run API](run-api.md) | Start and follow jobs from any system |
| [MCP](mcp.md) | Let a bot run and watch jobs over Model Context Protocol |
| [GitHub Issues](github-issues.md) | Start a job by labeling a GitHub issue |
| [Linear](linear.md) | Start a job by assigning a Linear issue to Machinist |
| [Factory readiness](factory-standard.md) | Prove the delivery loop and measure outcomes before expanding autonomy |
| [Factory files](factory.md) | Write pipelines, configure gates, triggers, merge gate and PR Steward, and add automations |
| [Pipeline recipes](pipelines.md) | Copy-paste pipelines for cross-model review, approval gates, deploys, inputs and observe mode |
| [Merge policies](merge-policies.md) | Configure risk-based auto-merge and starter policies |

## Run it

| Guide | Use it to |
| --- | --- |
| [Configuration](configuration.md) | Look up every setting (including live reload, webhooks and PR Steward) |
| [Runners](runners.md) | Add local, Docker (with optional gVisor), and Kubernetes runners |
| [Credentials](credentials.md) | Choose the credentials steps get |
| [GitHub App](github-app.md) | Give each run a short-lived token for its own repository |
| [VM deployment](vm-deployment.md) | Run the control plane and a runner on a VM |
| [Cloud Run deployment](cloud-run.md) | Run the control plane on Google Cloud Run with PostgreSQL and Secret Manager |
| [Continuous deployment](local-factory/continuous-deployment.md) | Release to GKE |
| [Architecture](../ARCHITECTURE.md) | See how the pieces fit |
| [Security](../SECURITY.md) | Understand what a step can do |

## Build it

| Guide | Use it to |
| --- | --- |
| [Development](development.md) | Build, test and contribute |
| [Vision](../VISION.md) | See what Machinist is for and the design principles behind it |
| [Workstreams](designs/workstreams.md) | Proposed design for autonomous execution, starting with Project Maintainer |
| [Design](designs/generic-runner.md) | Read the design: one API, pipelines of steps, runners |
| [Identity & access control](designs/identity-and-access.md) | Read Spec 1 (v1): GitHub OAuth, DB invites, 3-role RBAC, and public hardening |
| [PostgreSQL storage](designs/postgresql-storage.md) | Read Spec 2: PostgreSQL backend, lock-free claiming, migrations, and leader leases |
| [Cloud Run packaging](designs/cloud-run-packaging.md) | Read Spec 3: Cloud Run runtime, baked-config container image, and Secret Manager deploy |
| [Production Cloud Run & auth](designs/production-cloud-run.md) | Read the parent architecture for Cloud Run, PostgreSQL, baked config, and public auth |
| [Job sources](designs/issue-sources.md) | See where jobs come from and how a new tracker plugs in |
| [Gates, inputs & triggers](designs/gates-and-triggers.md) | Read the engineering spec for human approval gates, pipeline inputs, and linked job triggers |
| [Egress & credential proxy](designs/egress-credential-proxy.md) | Read the design for a host-side egress and credential-injection proxy for Docker runners |
| [Earlier design](designs/machinist-redesign.md) | Read the GitHub-first design the code still follows |
| [Examples](../examples/README.md) | See the files `machinist init` installs |
