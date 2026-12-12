---
name: plan-feature
description: Plan a Machinist feature, write a design spec or decompose work into Linear issues with observable acceptance criteria.
---

# Plan a feature

1. Look up the existing task in Linear (ENG, Machinist). Read VISION.md and PRINCIPLES.md, then trace the affected behavior through ARCHITECTURE.md and the code. Check SECURITY.md for changes to trust boundaries.
2. Describe who needs the change, what they can observe today and what should happen instead. Include a failure case and how to verify both outcomes.
3. Prefer one task if one agent can implement and verify the change end to end. Split only for independent delivery or distinct risks. Keep domain logic, storage, adapters, UI and tests for each outcome together where applicable.
4. For multiple tickets, write and review `docs/designs/<feature>/spec.md` before creating issues. Record scope, affected contracts, trade-offs and acceptance checks. Reuse any existing design. For one task, the issue description usually suffices.
5. Return proposed issues with outcomes, acceptance checks and dependencies. When asked to track work, reuse matching issues or use the ENG Default template in the Machinist project. Link the spec and keep task status in Linear.

For example, “Cancel a queued job” includes checking permissions, updating the queue and showing the result. Verify a canceled job cannot be claimed. Canceling an already running job can ship separately because it also requires stopping a process.
