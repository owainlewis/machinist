# Legacy PostgreSQL migration check

A release-only compatibility check. It starts with two pinned historical source
trees, creates two disposable empty databases, seeds synthetic standalone
file/DB automations and completed runner history via their actual HTTP/store
APIs, then runs the candidate against the same databases. It verifies schema
versions and preservation of schedule/timezone/identity/history through
edit, manual run and restart. The scheduler then exercises two exact due
occurrences with its existing fake clock, verifies repeat-poll deduplication,
keeps manual-only inactive and verifies all prior ticket IDs and states. It checks that optional scorer tables exist and
no managed-Workstream tables exist. This is intentionally not a release or
production deployment command.

Run against a fresh loopback-only PostgreSQL 16 test container with a disposable
role `machinist_ci` and known fixture password `machinist_ci`:

```sh
docker run --rm --name machinist-compat-test -p 127.0.0.1:5432:5432 \
  -e POSTGRES_USER=machinist_ci -e POSTGRES_PASSWORD=machinist_ci \
  -e POSTGRES_DB=postgres postgres:16-alpine
# In another terminal, after ready:
bash scripts/compat/legacy-pg.sh "$PWD" "$(git rev-parse HEAD)" 5432 16
```

The loopback endpoint must be the disposable test instance above, never a tunnel
to a real database. The script does not accept a DB URL or real credentials,
requires the fixture-only role, creates uniquely named databases rather than
using an existing application DB, and removes only databases it created.
Any assertion failure fails the check. The optional major 15 argument exists
for local preliminary evidence and does **not** satisfy a PG16 release gate.

The path-triggered GitHub Actions workflow uses an ephemeral postgres:16-alpine
service, read-only checkout and pinned Go 1.26.6; each run checks the exact PR
head. The workflow activates when these compat test files change, not on every
PR. Once present on default branch, use workflow_dispatch for future release
candidates. A PR run does not deploy, create tags, or publish anything.
