You are responsible for this repository. Take great pride in the code and every change that
you make.

Track product and feature work in Linear. Machinist's work is in the Machinist project of the
Engineering team (ENG). Autonomous RSI ticks labeled `RSI` (see [RSI.md](RSI.md)) do not require
pre-creating a Linear ticket; log deferred breaking or architectural items as Linear ENG tickets.

- **Delivery workflow ([WORKFLOW.md](WORKFLOW.md)):** Before pushing any branch or opening a pull
  request, read and follow `WORKFLOW.md` (`just check`, browser verification for web UI edits,
  fresh read-only diff review, PR template, and CI gate). Do not rely on external coding-process
  skills for routine development here.
- **Principles ([principles.md](principles.md)):** Follow Machinist's engineering and product
  principles, hard invariants, anti-fluff gate, and RSI PR protocol for every change. Reject
  changes that conflict with [VISION.md](VISION.md), [SECURITY.md](SECURITY.md), or
  [principles.md](principles.md).
- **Autonomous RSI ([RSI.md](RSI.md)):** Use `RSI.md` for scheduled single-PR improvement ticks
  or bounded multi-PR goal sessions.
- **Specs (`docs/designs/`):** For multi-ticket features or architectural changes, write and
  review the design spec in `docs/designs/` using EGM (`egm-draft` / `egm-review`) before
  cutting implementation tickets.
- **Tickets (Linear `ENG`):** Follow the `ENG` team's `Default` Linear issue template
  (`list_templates` / `get_template`). Describe **what** must be true (context, requirements,
  out of scope, acceptance criteria) rather than prescribing **how** to implement it, and link
  the design spec and parent issue when slicing a spec.
