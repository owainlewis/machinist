package tickets

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestDialectRebind(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "basic placeholders",
			in:   "SELECT * FROM tickets WHERE id=? AND state=?",
			want: "SELECT * FROM tickets WHERE id=$1 AND state=$2",
		},
		{
			name: "preserves question mark inside single quotes and escaped quotes",
			in:   "SELECT 'don''t?' FROM t WHERE a=? AND b='a?b' AND c=?",
			want: "SELECT 'don''t?' FROM t WHERE a=$1 AND b='a?b' AND c=$2",
		},
		{
			name: "preserves question marks in line and block comments",
			in:   "SELECT ? -- why?\n/* what? */ FROM t WHERE x=?",
			want: "SELECT $1 -- why?\n/* what? */ FROM t WHERE x=$2",
		},
		{
			name: "no placeholders unchanged",
			in:   "SELECT 1",
			want: "SELECT 1",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := dialectSQLite.rebind(tc.in); got != tc.in {
				t.Fatalf("sqlite rebind mutated query: %q", got)
			}
			if got := dialectPostgres.rebind(tc.in); got != tc.want {
				t.Fatalf("postgres rebind =\n%q\nwant:\n%q", got, tc.want)
			}
		})
	}
	if dialectSQLite.forUpdate() != "" {
		t.Fatalf("sqlite forUpdate = %q, want empty", dialectSQLite.forUpdate())
	}
	if dialectPostgres.forUpdate() != " FOR UPDATE" {
		t.Fatalf("postgres forUpdate = %q, want FOR UPDATE", dialectPostgres.forUpdate())
	}
	if boolToInt(false) != 0 || boolToInt(true) != 1 {
		t.Fatalf("boolToInt unexpected results")
	}
	if !isUniqueViolation(errors.New("constraint failed: UNIQUE constraint failed: tokens.name")) {
		t.Fatal("expected sqlite unique violation match")
	}
	if !isUniqueViolation(errors.New("ERROR: duplicate key value violates unique constraint (SQLSTATE 23505)")) {
		t.Fatal("expected postgres unique violation match")
	}
	if isUniqueViolation(nil) || isUniqueViolation(errors.New("other error")) {
		t.Fatal("unexpected unique violation match")
	}

	sqliteScheduleErr := errors.New("constraint failed: UNIQUE constraint failed: tickets.source (2067)")
	sqliteIssueErr := errors.New("constraint failed: UNIQUE constraint failed: tickets.repo, tickets.issue_number (2067)")
	sqliteSourceKeyErr := errors.New("constraint failed: UNIQUE constraint failed: ticket_entries.source_key (2067)")
	pgScheduleErr := fmt.Errorf("update ticket: %w", &pgconn.PgError{
		Code:           "23505",
		TableName:      "tickets",
		ConstraintName: "one_active_ticket_per_schedule",
	})
	pgIssueErr := fmt.Errorf("update ticket: %w", &pgconn.PgError{
		Code:           "23505",
		TableName:      "tickets",
		ConstraintName: "one_active_ticket_per_issue",
	})
	pgSourceKeyErr := fmt.Errorf("insert entry: %w", &pgconn.PgError{
		Code:           "23505",
		TableName:      "ticket_entries",
		ConstraintName: "ticket_entries_source_key_key",
	})
	pgOtherErr := &pgconn.PgError{
		Code:           "23505",
		TableName:      "tokens",
		ConstraintName: "one_active_token_per_name",
	}
	pgWrongCodeIssueErr := &pgconn.PgError{
		Code:           "23503",
		TableName:      "tickets",
		ConstraintName: "one_active_ticket_per_issue",
	}

	for _, err := range []error{
		sqliteScheduleErr,
		pgScheduleErr,
		errors.New(`ERROR: duplicate key value violates unique constraint "one_active_ticket_per_schedule" (SQLSTATE 23505)`),
	} {
		if !isScheduleActiveUniqueViolation(err) {
			t.Fatalf("expected schedule unique violation match for %v", err)
		}
		if isIssueActiveUniqueViolation(err) {
			t.Fatalf("schedule unique violation misclassified as issue: %v", err)
		}
		if isSourceKeyUniqueViolation(err) {
			t.Fatalf("schedule unique violation misclassified as source_key: %v", err)
		}
	}
	for _, err := range []error{
		sqliteIssueErr,
		pgIssueErr,
		errors.New(`ERROR: duplicate key value violates unique constraint "one_active_ticket_per_issue" (SQLSTATE 23505)`),
	} {
		if !isIssueActiveUniqueViolation(err) {
			t.Fatalf("expected issue unique violation match for %v", err)
		}
		if isScheduleActiveUniqueViolation(err) {
			t.Fatalf("issue unique violation misclassified as schedule: %v", err)
		}
		if isSourceKeyUniqueViolation(err) {
			t.Fatalf("issue unique violation misclassified as source_key: %v", err)
		}
	}
	for _, err := range []error{
		sqliteSourceKeyErr,
		pgSourceKeyErr,
		errors.New(`ERROR: duplicate key value violates unique constraint "ticket_entries_source_key_key" (SQLSTATE 23505)`),
	} {
		if !isSourceKeyUniqueViolation(err) {
			t.Fatalf("expected source_key unique violation match for %v", err)
		}
		if isScheduleActiveUniqueViolation(err) {
			t.Fatalf("source_key unique violation misclassified as schedule: %v", err)
		}
		if isIssueActiveUniqueViolation(err) {
			t.Fatalf("source_key unique violation misclassified as issue: %v", err)
		}
	}
	for _, err := range []error{
		nil,
		errors.New("other error"),
		errors.New("tickets.repo, tickets.issue_number"),
		errors.New("one_active_ticket_per_issue"),
		pgOtherErr,
		pgWrongCodeIssueErr,
	} {
		if isScheduleActiveUniqueViolation(err) || isIssueActiveUniqueViolation(err) || isSourceKeyUniqueViolation(err) {
			t.Fatalf("unexpected constraint match for %v", err)
		}
	}

	// Verify real database error produced by violating one_active_ticket_per_issue
	// is classified as isIssueActiveUniqueViolation without false positives.
	store := openStore(t)
	ctx := t.Context()
	req1 := request("dialect:issue:1")
	req1.Source = "github"
	req1.IssueNumber = 19
	t1, created, err := store.CreateTicket(ctx, req1)
	if err != nil || !created {
		t.Fatalf("create t1: created=%v err=%v", created, err)
	}
	if _, _, err := store.Apply(ctx, t1.ID, StateWorking, Transition{State: StateFailed}); err != nil {
		t.Fatal(err)
	}
	req2 := request("dialect:issue:2")
	req2.Source = "github"
	req2.IssueNumber = 19
	if _, created, err := store.CreateTicket(ctx, req2); err != nil || !created {
		t.Fatalf("create t2: created=%v err=%v", created, err)
	}
	_, rawErr := store.q().ExecContext(ctx, `UPDATE tickets SET state=? WHERE id=?`, StateWorking, t1.ID)
	if !isIssueActiveUniqueViolation(rawErr) {
		t.Fatalf("real one_active_ticket_per_issue error not classified: %v", rawErr)
	}
	if isScheduleActiveUniqueViolation(rawErr) || isSourceKeyUniqueViolation(rawErr) {
		t.Fatalf("real one_active_ticket_per_issue error misclassified: %v", rawErr)
	}
}

func TestSQLiteSeqBackfillPreservesOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// Create legacy tickets/runs tables without seq column and insert rows with identical timestamps.
	now := stamp(time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC))
	if _, err := db.Exec(`
		CREATE TABLE tickets (
			id TEXT PRIMARY KEY, source TEXT NOT NULL, repo TEXT NOT NULL, issue_number INTEGER, title TEXT NOT NULL,
			state TEXT NOT NULL, agent TEXT NOT NULL, pr_number INTEGER, created_by TEXT NOT NULL, human_commits INTEGER,
			merged_at TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL
		);
		CREATE TABLE runs (
			id TEXT PRIMARY KEY, ticket_id TEXT NOT NULL, kind TEXT NOT NULL, reviewer TEXT NOT NULL DEFAULT '',
			harness TEXT NOT NULL, runner TEXT NOT NULL DEFAULT '', status TEXT NOT NULL, lease_expires_at TEXT,
			tokens INTEGER, cost REAL, report TEXT, queued_at TEXT, started_at TEXT, ended_at TEXT
		);
		INSERT INTO tickets(id,source,repo,title,state,agent,created_by,created_at,updated_at) VALUES
			('t_first','schedule:nightly','org/repo','first','done','default','sched','` + now + `','` + now + `'),
			('t_second','schedule:nightly','org/repo','second','working','default','sched','` + now + `','` + now + `');
		INSERT INTO runs(id,ticket_id,kind,harness,status,queued_at) VALUES
			('run_1','t_second','agent','codex','failed','` + now + `'),
			('run_2','t_second','agent','codex','queued','` + now + `');
	`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()

	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open legacy db: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	latest, err := store.LatestTicketBySource(ctx, "schedule:nightly")
	if err != nil {
		t.Fatalf("LatestTicketBySource: %v", err)
	}
	if latest.ID != "t_second" {
		t.Fatalf("LatestTicketBySource = %s, want t_second", latest.ID)
	}
	runs, err := store.Runs(ctx, "t_second")
	if err != nil {
		t.Fatalf("Runs: %v", err)
	}
	if len(runs) != 2 || runs[0].ID != "run_1" || runs[1].ID != "run_2" {
		t.Fatalf("Runs order = %+v, want [run_1, run_2]", runs)
	}
	// New ticket inserted after upgrade must get seq > backfilled rows.
	third, created, err := store.CreateTicket(ctx, NewTicket{
		Source:    "api",
		Repo:      "org/repo",
		Title:     "third",
		Body:      "do thing",
		Agent:     "default",
		CreatedBy: "alice",
		SourceKey: "req:third",
	})
	if err != nil || !created {
		t.Fatalf("CreateTicket: %v (created=%v)", err, created)
	}
	queued, err := store.QueuedTickets(ctx)
	if err != nil {
		t.Fatalf("QueuedTickets: %v", err)
	}
	if len(queued) != 2 || queued[0].ID != "t_second" || queued[1].ID != third.ID {
		t.Fatalf("QueuedTickets order = %+v, want [t_second, %s]", queued, third.ID)
	}
}

func TestOpenReconcilesDuplicateWorkingScheduledTickets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dup_schedule.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	now := stamp(time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC))
	if _, err := db.Exec(`
		CREATE TABLE tickets (
			id TEXT PRIMARY KEY, source TEXT NOT NULL, repo TEXT NOT NULL, issue_number INTEGER, title TEXT NOT NULL,
			state TEXT NOT NULL, agent TEXT NOT NULL, pr_number INTEGER, created_by TEXT NOT NULL, human_commits INTEGER,
			merged_at TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL
		);
		CREATE TABLE runs (
			id TEXT PRIMARY KEY, ticket_id TEXT NOT NULL, kind TEXT NOT NULL, reviewer TEXT NOT NULL DEFAULT '',
			harness TEXT NOT NULL, runner TEXT NOT NULL DEFAULT '', status TEXT NOT NULL, lease_expires_at TEXT,
			tokens INTEGER, cost REAL, report TEXT, queued_at TEXT, started_at TEXT, ended_at TEXT
		);
		INSERT INTO tickets(id,source,repo,title,state,agent,created_by,created_at,updated_at) VALUES
			('t_old','schedule:nightly','org/repo','old','working','default','sched','` + now + `','` + now + `'),
			('t_new','schedule:nightly','org/repo','new','working','default','sched','` + now + `','` + now + `');
		INSERT INTO runs(id,ticket_id,kind,harness,status,queued_at) VALUES
			('run_old','t_old','agent','codex','queued','` + now + `');
	`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()

	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open db with duplicate working schedules: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	oldTicket, err := store.Ticket(ctx, "t_old")
	if err != nil || oldTicket.State != StateCancelled {
		t.Fatalf("t_old = (%+v, %v), want cancelled", oldTicket, err)
	}
	oldRun, err := store.Run(ctx, "run_old")
	if err != nil || oldRun.Status != RunCancelled {
		t.Fatalf("run_old = (%+v, %v), want cancelled", oldRun, err)
	}
	newTicket, err := store.Ticket(ctx, "t_new")
	if err != nil || newTicket.State != StateWorking {
		t.Fatalf("t_new = (%+v, %v), want working", newTicket, err)
	}
	// Rerunning the older ticket while t_new is working must return ErrStillWorking.
	if _, err := store.Rerun(ctx, "t_old", "alice"); !errors.Is(err, ErrStillWorking) {
		t.Fatalf("Rerun while another schedule ticket is working: err = %v, want ErrStillWorking", err)
	}
}
