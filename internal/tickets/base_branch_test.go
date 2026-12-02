package tickets

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestSQLiteMigrationAddsBaseBranchColumnsWithoutLosingExistingRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// Pre-base_branch schema for tickets and automations.
	legacySchema := `
CREATE TABLE tickets (
  id TEXT PRIMARY KEY, source TEXT NOT NULL, repo TEXT NOT NULL, issue_number INTEGER, title TEXT NOT NULL,
  state TEXT NOT NULL, agent TEXT NOT NULL, pr_number INTEGER, created_by TEXT NOT NULL, human_commits INTEGER,
  merged_at TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
CREATE TABLE automations (
  name TEXT PRIMARY KEY,
  repo TEXT NOT NULL,
  preset TEXT NOT NULL,
  prompt TEXT NOT NULL,
  schedule TEXT NOT NULL DEFAULT '',
  timezone TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  created_by TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
INSERT INTO tickets(id,source,repo,title,state,agent,created_by,created_at,updated_at)
VALUES ('t_legacy1','run','owner/repo','Legacy job','done','default','alice','2026-11-01T00:00:00Z','2026-11-01T00:00:00Z');
INSERT INTO automations(name,repo,preset,prompt,created_by,created_at,updated_at)
VALUES ('legacy-auto','owner/repo','default','Check things','alice','2026-11-01T00:00:00Z','2026-11-01T00:00:00Z');
`
	if _, err := db.Exec(legacySchema); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open legacy sqlite db: %v", err)
	}
	defer store.Close()

	ctx := t.Context()
	legacyTicket, err := store.Ticket(ctx, "t_legacy1")
	if err != nil {
		t.Fatalf("read legacy ticket: %v", err)
	}
	if legacyTicket.Title != "Legacy job" || legacyTicket.BaseBranch != "" {
		t.Fatalf("legacyTicket = %+v", legacyTicket)
	}

	legacyAuto, err := store.Automation(ctx, "legacy-auto")
	if err != nil {
		t.Fatalf("read legacy automation: %v", err)
	}
	if legacyAuto.Repo != "owner/repo" || legacyAuto.BaseBranch != "" {
		t.Fatalf("legacyAuto = %+v", legacyAuto)
	}

	// New tickets and automations persist base_branch cleanly on the migrated DB.
	created, ok, err := store.CreateTicket(ctx, NewTicket{
		Source:     "run",
		Repo:       "owner/repo",
		BaseBranch: "release/1.2",
		Title:      "Targeted job",
		Body:       "Targeted job",
		Agent:      "default",
		CreatedBy:  "alice",
		SourceKey:  "run:targeted",
	})
	if err != nil || !ok {
		t.Fatalf("CreateTicket: ok=%v err=%v", ok, err)
	}
	if created.BaseBranch != "release/1.2" {
		t.Fatalf("created.BaseBranch = %q, want release/1.2", created.BaseBranch)
	}

	createdAuto, err := store.CreateAutomation(ctx, Automation{
		Name:       "release-auto",
		Repo:       "owner/repo",
		BaseBranch: "develop",
		Pipeline:   "default",
		Prompt:     "Run nightly checks",
		CreatedBy:  "alice",
	})
	if err != nil {
		t.Fatalf("CreateAutomation: %v", err)
	}
	if createdAuto.BaseBranch != "develop" {
		t.Fatalf("createdAuto.BaseBranch = %q, want develop", createdAuto.BaseBranch)
	}

	updatedAuto, err := store.UpdateAutomation(ctx, Automation{
		Name:       "release-auto",
		Repo:       "owner/repo",
		BaseBranch: "staging",
		Pipeline:   "default",
		Prompt:     "Run nightly checks",
	})
	if err != nil {
		t.Fatalf("UpdateAutomation: %v", err)
	}
	if updatedAuto.BaseBranch != "staging" {
		t.Fatalf("updatedAuto.BaseBranch = %q, want staging", updatedAuto.BaseBranch)
	}

	// Invalid base_branch is rejected by the store.
	if _, _, err := store.CreateTicket(ctx, NewTicket{
		Source:     "run",
		Repo:       "owner/repo",
		BaseBranch: "-bad",
		Title:      "Bad",
		Body:       "Bad",
		Agent:      "default",
		CreatedBy:  "alice",
		SourceKey:  "run:bad",
	}); err == nil {
		t.Fatal("expected error for invalid ticket base_branch")
	}
	if _, err := store.CreateAutomation(ctx, Automation{
		Name:       "bad-auto",
		Repo:       "owner/repo",
		BaseBranch: "a..b",
		Pipeline:   "default",
		Prompt:     "Bad",
	}); err == nil {
		t.Fatal("expected error for invalid automation base_branch")
	}
}
