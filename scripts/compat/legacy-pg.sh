#!/usr/bin/env bash
# Intended only for a fresh ephemeral CI PostgreSQL service. No real credentials/data.
set -euo pipefail
usage() { echo 'usage: legacy-pg.sh <candidate checkout> <expected candidate SHA> [fixture port] [expected PG major]' >&2; exit 2; }
[[ $# -ge 2 && $# -le 4 ]] || usage
candidate=$(cd "$1" && pwd -P)
expected=$2
port=${3:-5432}
major=${4:-16}
[[ "$expected" =~ ^[0-9a-f]{40}$ && "$port" =~ ^[0-9]{1,5}$ && "$major" =~ ^(15|16)$ ]] || usage
test "$(git -C "$candidate" rev-parse HEAD)" = "$expected"
# This script never accepts a connection URL or inherits database credentials.
# Dedicated, publicly known fixture-only identity on a loopback-only service.
fixture_url="postgres://machinist_ci:machinist_ci@127.0.0.1:$port/postgres?sslmode=disable"
export PGCONNECT_TIMEOUT=5
unset PGHOST PGHOSTADDR PGPORT PGUSER PGPASSWORD PGSERVICE PGSERVICEFILE PGOPTIONS PGDATABASE PGSSLMODE PGSSLROOTCERT DATABASE_URL TEST_POSTGRES_URL GH_TOKEN GITHUB_TOKEN OPENAI_API_KEY ANTHROPIC_API_KEY GOOGLE_API_KEY GEMINI_API_KEY
tmp=$(mktemp -d)
dbs=()
cleanup() {
  local status=$?
  for db in ${dbs[@]+"${dbs[@]}"}; do
    psql "$fixture_url" -X -qAt -v ON_ERROR_STOP=1 -c "DROP DATABASE $db" >/dev/null || status=1
  done
  rm -rf -- "$tmp"
  exit "$status"
}
trap cleanup EXIT
version=$(psql "$fixture_url" -X -qAt -v ON_ERROR_STOP=1 -c "SELECT current_setting('server_version_num')")
test "$((version / 10000))" -eq "$major"
identity=$(psql "$fixture_url" -X -qAt -v ON_ERROR_STOP=1 -c "SELECT current_user || ':' || current_database()")
test "$identity" = "machinist_ci:postgres"
echo "PostgreSQL major=$major; candidate=$expected"
# Only copy exact git tree objects. Never mutate caller checkout nor execute source from mutable refs.
mkdir -p "$tmp/rc"
git -C "$candidate" archive "$expected" | tar -x -C "$tmp/rc"
fixture="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/legacy_upgrade_test.go.txt"
cp "$fixture" "$tmp/rc/internal/controlplane/independent_legacy_upgrade_test.go"
# Use a test in the scheduler's own package to set its existing private clock.
# This adds no fixture methods or changes to application source.
cat > "$tmp/rc/internal/sources/independent_legacy_poll_test.go" <<'GOFIXTURE'
package sources

import (
 "net/url"
 "os"
 "regexp"
 "testing"
 "time"

 "github.com/owainlewis/machinist/internal/factory"
 "github.com/owainlewis/machinist/internal/tickets"
 "github.com/owainlewis/machinist/internal/triggers"
)

func TestIndependentLegacyDuePoll(t *testing.T) {
 ctx := t.Context()
 raw := os.Getenv("COMPAT_DB")
 parsed, err := url.Parse(raw)
 if err != nil || parsed.Scheme != "postgres" || parsed.Hostname() != "127.0.0.1" ||
  parsed.User == nil || parsed.User.Username() != "machinist_ci" ||
  !regexp.MustCompile(`^/compat_fixture_[a-f0-9]{16}$`).MatchString(parsed.Path) ||
  parsed.RawQuery != "sslmode=disable" {
  t.Fatal("refusing non-fixture database")
 }
 password, ok := parsed.User.Password()
 if !ok || password != "machinist_ci" {t.Fatal("fixture credentials required")}
 must := func(err error) {t.Helper(); if err != nil {t.Fatal(err)}}
 store, err := tickets.Open(raw)
 must(err)
 t.Cleanup(func(){_ = store.Close()})
 cron, err := triggers.ParseCron("15 9 * * 1-5", "Europe/London")
 must(err)
 schedule := NewSchedule(store, []factory.Automation{{Name:"file-weekday",Repo:"owner/repo",Preset:"default",Prompt:"File routine",Cron:cron}}, nil)
 // The seed/edit fixture creates historical work on Sunday 20 December.
 // Monday is due at 09:15 UTC for London, 13:00 UTC for New York.
 now := time.Date(2026,12,21,13,30,0,0,time.UTC)
 schedule.now = func() time.Time {return now}
 store.SetClock(schedule.now)
 page := func() tickets.TicketPage {
  t.Helper()
  p,err:=store.ListTicketsPage(ctx,tickets.TicketFilter{Limit:100});must(err)
  if p.HasMore {t.Fatal("fixture contains unexpected history")}
  return p
 }
 before:=page()
 if before.Total!=6 {t.Fatalf("expected three original and three manual tickets, got %d",before.Total)}
 manualBefore,err:=store.LatestTicketBySource(ctx,"schedule:db-manual");must(err)
 must(schedule.Poll(ctx))
 after:=page()
 if after.Total!=before.Total+2 {t.Fatalf("due poll admitted %d tickets, want two",after.Total-before.Total)}
 for _, key:=range []string{"schedule:file-weekday:2026-12-21T09:15:00Z","schedule:db-weekday:2026-12-21T13:00:00Z"} {
  tk,err:=store.TicketBySourceKey(ctx,key);must(err)
  if tk.State!=tickets.StateWorking || !tk.CreatedAt.Equal(now) || tk.Origin!=tickets.OriginSchedule {t.Fatalf("wrong scheduled ticket for %s",key)}
 }
 must(schedule.Poll(ctx))
 if got:=page().Total;got!=after.Total {t.Fatalf("repeat due poll duplicated a ticket: %d -> %d",after.Total,got)}
 manualAfter,err:=store.LatestTicketBySource(ctx,"schedule:db-manual");must(err)
 if manualBefore.ID!=manualAfter.ID {t.Fatal("manual-only automation ran on schedule")}
 for _,historical:=range before.Tickets {
  got,err:=store.Ticket(ctx,historical.ID);must(err)
  if got.State!=historical.State||!got.CreatedAt.Equal(historical.CreatedAt) {t.Fatalf("prior history changed: %s",historical.ID)}
 }
 t.Log("Two exact due occurrences admitted once; repeated poll deduplicated; manual-only inactive; all six prior tickets preserved")
}
GOFIXTURE

git init -q "$tmp/old"
for item in "public-v11:e2f9f9de1b8aab805d31a9d5d104b9da83aa6f0c:11" "production-v14:74380042771c3abf4a3bb065d5a294cd9df519ac:14"; do
 IFS=: read -r label sha schema <<<"$item"
 mkdir -p "$tmp/$label"
 if git -C "$candidate" cat-file -e "$sha^{commit}" 2>/dev/null; then
   git -C "$candidate" archive "$sha" | tar -x -C "$tmp/$label"
 else
   GIT_TERMINAL_PROMPT=0 git -C "$tmp/old" -c credential.helper= fetch --depth=1 --no-tags -q https://github.com/owainlewis/machinist.git "$sha"
   test "$(git -C "$tmp/old" rev-parse FETCH_HEAD)" = "$sha"
   git -C "$tmp/old" archive "$sha" | tar -x -C "$tmp/$label"
 fi
 cp "$fixture" "$tmp/$label/internal/controlplane/independent_legacy_upgrade_test.go"
 # Created by this process, not by user; never select a pre-existing database.
 db="compat_fixture_$(python3 -c 'import secrets;print(secrets.token_hex(8))')"
 [[ "$db" =~ ^compat_fixture_[a-f0-9]{16}$ ]]
 psql "$fixture_url" -X -qAt -v ON_ERROR_STOP=1 -c "CREATE DATABASE $db" >/dev/null
 dbs+=("$db")
 ds="postgres://machinist_ci:machinist_ci@127.0.0.1:$port/$db?sslmode=disable"
 snap="$tmp/$label-snapshot.json"
 query(){ psql "$ds" -X -qAt -v ON_ERROR_STOP=1 -c "$1"; }
 run_fixture() {
   local checkout=$1 mode=$2
   (cd "$checkout"; COMPAT_DB="$ds" COMPAT_MODE="$mode" COMPAT_SNAPSHOT="$snap" go test -v ./internal/controlplane -run '^TestIndependentLegacyUpgrade$' -count=1)
 }
 printf '\n=== %s %s schema v%s ===\n' "$label" "$sha" "$schema"
 run_fixture "$tmp/$label" seed
 test "$(query 'SELECT max(version) FROM schema_migrations')" = "$schema"
 test "$(query 'SELECT count(*) FROM automations')" = 2
 test "$(query 'SELECT count(*) FROM runs')" = 3
 run_fixture "$tmp/rc" verify
 test "$(query 'SELECT max(version) FROM schema_migrations')" = 15
 test "$(query 'SELECT count(*) FROM automations')" = 2
 test "$(query 'SELECT count(*) FROM runs')" = 3
 test "$(query "SELECT count(*) FROM information_schema.tables WHERE table_schema='public' AND table_name IN ('workstream_members','automation_workstreams')")" = 0
 test "$(query "SELECT count(*) FROM information_schema.tables WHERE table_schema='public' AND table_name IN ('run_scorer_snapshots','scorer_observations')")" = 2
 test "$(query "SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND table_name='run_activity_events' AND column_name='event_type'")" = 1
 test "$(query "SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND table_name='tickets' AND column_name IN ('work_key','payload_digest','reviewed_head_sha','reviewed_base_sha','main_ci_url','main_verified_at')")" = 6
 test "$(query "SELECT count(*) FROM tickets WHERE payload_digest='' AND main_verified_at IS NULL")" = 3
 run_fixture "$tmp/rc" observe
 (cd "$tmp/rc"; COMPAT_DB="$ds" go test -v ./internal/sources -run '^TestIndependentLegacyDuePoll$' -count=1)
 test "$(query 'SELECT count(*) FROM runs')" = 3
 echo "PASS $label -> candidate schema15 (preserved state, no managed-workstream tables)"
done
