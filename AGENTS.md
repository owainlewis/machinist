# Working in Machinist

Follow [PRINCIPLES.md](PRINCIPLES.md) for design and review. Reject changes that violate these principles, [product scope](VISION.md) or [security boundaries](SECURITY.md). Use [TERMINOLOGY.md](TERMINOLOGY.md) for user-facing names and update it when domain concepts change. Consult [ARCHITECTURE.md](ARCHITECTURE.md) when a change crosses components.

Never create, edit or delete files under `.claude/` or `.github/`. Only the repository owner changes them ([CODEOWNERS](.github/CODEOWNERS)). If a task needs a change there, stop and tell the user.

Track tasks in Linear (ENG team, Machinist project, Default template). Autonomous RSI ticks need no advance ticket.

| Task | Instructions |
| --- | --- |
| Specify a feature or split work into Linear issues | [plan-feature](.agents/skills/plan-feature/SKILL.md) |
| Review a diff | [code-review](.agents/skills/code-review/SKILL.md) |
| Run a scheduled or bounded autonomous improvement | [self-improvement](.agents/skills/self-improvement/SKILL.md) |

For delivery, follow [WORKFLOW.md](WORKFLOW.md) and run `just check` before pushing or opening a PR. Use the repository workflow over external process skills. For interactive work in this repository, you have standing authorization to squash-merge your own ready PRs once required CI and reviews pass and all review threads are resolved; follow [WORKFLOW.md](WORKFLOW.md) through merge without asking again unless the user requests a hold. All RSI sessions and headless jobs retain their own merge policies.
