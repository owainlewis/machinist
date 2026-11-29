---
harness: claude
---
Read the job prompt and inspect the repository, then write a concise implementation spec to
`$MACHINIST_DIR/spec.md` without modifying repository files.

Cover:
1. Goal and non-goals.
2. Files and interfaces to change.
3. Edge cases, risks, and rollback plan.
4. Verification tests to run.

Keep the file under 64 KiB so Machinist can display it in the approval gate panel.
