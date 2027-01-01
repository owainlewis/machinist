// Package tickets stores tickets, their log, their runs and API tokens.
package tickets

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/protocol"
	_ "modernc.org/sqlite"
)

const (
	StateWorking   = "working"
	StateWaiting   = "waiting"
	StatePRReady   = "pr_ready"
	StateVerifying = "verifying"
	StateDone      = "done"
	StateFailed    = "failed"
	StateCancelled = "cancelled"

	// Gate decisions recorded when a waiting gate resolves.
	GateDecisionApproved = "approved"
	GateDecisionDenied   = "denied"
	GateDecisionTimedOut = "timed_out"

	// A pull request's state, as Machinist last read it from GitHub.
	PROpen   = "open"
	PRMerged = "merged"
	PRClosed = "closed"

	RunKindAgent = "agent"

	RunQueued      = "queued"
	RunRunning     = "running"
	RunWaiting     = "waiting"
	RunSucceeded   = "succeeded"
	RunFailed      = "failed"
	RunCancelled   = "cancelled"
	RunTimedOut    = "timed_out"
	RunInterrupted = "interrupted"

	EntryRequest = "request"
	EntryComment = "comment"
	EntryReview  = "review"
	EntryCI      = "ci"
	EntryReport  = "report"
	EntryMessage = "message"

	authorMachinist = "machinist"

	sourceSchedulePrefix = "schedule:"
)

var (
	ErrNotFound          = errors.New("not found")
	ErrRunNotActive      = errors.New("run is not active")
	ErrTicketEnded       = errors.New("ticket has ended")
	ErrNotWorking        = errors.New("ticket is not working")
	ErrNotWaiting        = errors.New("ticket is not waiting at a gate")
	ErrTokenExists       = errors.New("an active token with this name exists")
	ErrAutomationExists  = errors.New("an automation with this name already exists")
	ErrNoCheckpoint      = errors.New("no saved checkpoint is available to resume from")
	ErrInvalidResumeStep = errors.New("invalid resume step")
)

const schema = `PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON;
CREATE TABLE IF NOT EXISTS tickets (
  id TEXT PRIMARY KEY, source TEXT NOT NULL, repo TEXT NOT NULL, base_branch TEXT NOT NULL DEFAULT '', issue_number INTEGER, title TEXT NOT NULL,
  state TEXT NOT NULL, agent TEXT NOT NULL, harness TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '',
  runs_on TEXT NOT NULL DEFAULT '', vars TEXT NOT NULL DEFAULT '',
  pr_number INTEGER, previous_pr_number INTEGER NOT NULL DEFAULT 0, created_by TEXT NOT NULL, human_commits INTEGER,
  merged_at TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL, pr_state TEXT, pr_state_at TEXT,
  origin TEXT NOT NULL DEFAULT '', source_url TEXT NOT NULL DEFAULT '', shipping TEXT,
  merge_gate_decision TEXT NOT NULL DEFAULT '', merge_gate_risk TEXT NOT NULL DEFAULT '', merge_gate_reason TEXT NOT NULL DEFAULT '',
  steward_retries INTEGER NOT NULL DEFAULT 0, resume_from_step TEXT NOT NULL DEFAULT '', resume_checkpoint_run TEXT NOT NULL DEFAULT '',
  gate_step TEXT NOT NULL DEFAULT '', gate_message TEXT NOT NULL DEFAULT '', gate_details TEXT NOT NULL DEFAULT '',
  gate_waiting_since TEXT, gate_timeout_at TEXT, gate_decided_by TEXT NOT NULL DEFAULT '', gate_decided_at TEXT,
  gate_decision TEXT NOT NULL DEFAULT '', gate_reason TEXT NOT NULL DEFAULT '', remaining_timeout_ms BIGINT,
  parent_ticket_id TEXT NOT NULL DEFAULT '', merge_sha TEXT NOT NULL DEFAULT '',
  work_key TEXT NOT NULL DEFAULT '', payload_digest TEXT NOT NULL DEFAULT '', reviewed_head_sha TEXT NOT NULL DEFAULT '', reviewed_base_sha TEXT NOT NULL DEFAULT '', main_ci_url TEXT NOT NULL DEFAULT '', main_verified_at TEXT,
  seq INTEGER NOT NULL DEFAULT 0);
CREATE UNIQUE INDEX IF NOT EXISTS one_active_ticket_per_issue ON tickets(repo, issue_number)
  WHERE issue_number IS NOT NULL AND state IN ('working','waiting','needs_you','pr_ready','verifying');
CREATE INDEX IF NOT EXISTS tickets_created_at ON tickets(created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS tickets_updated_at ON tickets(updated_at DESC, id DESC);
CREATE TABLE IF NOT EXISTS ticket_entries (
  id INTEGER PRIMARY KEY AUTOINCREMENT, ticket_id TEXT NOT NULL, kind TEXT NOT NULL, author TEXT NOT NULL,
  body TEXT NOT NULL, source_key TEXT UNIQUE, created_at TEXT NOT NULL, consumed_by_run TEXT, posted_at TEXT);
CREATE INDEX IF NOT EXISTS ticket_entries_ticket ON ticket_entries(ticket_id, id);
CREATE TABLE IF NOT EXISTS runs (
  id TEXT PRIMARY KEY, ticket_id TEXT NOT NULL, kind TEXT NOT NULL, reviewer TEXT NOT NULL DEFAULT '', harness TEXT NOT NULL, runner TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL, lease_expires_at TEXT, tokens INTEGER, cost REAL, report TEXT, failed_step TEXT NOT NULL DEFAULT '',
  resume_from_step TEXT NOT NULL DEFAULT '', checkpoint_run_id TEXT NOT NULL DEFAULT '', queued_at TEXT, started_at TEXT, ended_at TEXT,
  cancel_requested_at TEXT, seq INTEGER NOT NULL DEFAULT 0);
CREATE UNIQUE INDEX IF NOT EXISTS one_active_agent_run ON runs(ticket_id) WHERE kind='agent' AND status IN ('queued','running');
CREATE INDEX IF NOT EXISTS runs_status ON runs(status);
CREATE INDEX IF NOT EXISTS runs_ticket_status ON runs(ticket_id, status);
CREATE TABLE IF NOT EXISTS tokens (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, token_hash TEXT NOT NULL UNIQUE, created_at TEXT NOT NULL, last_used_at TEXT, revoked_at TEXT,
  role TEXT NOT NULL DEFAULT '', prefix TEXT NOT NULL DEFAULT '', scope TEXT NOT NULL DEFAULT '');
CREATE UNIQUE INDEX IF NOT EXISTS one_active_token_per_name ON tokens(name) WHERE revoked_at IS NULL;
CREATE TABLE IF NOT EXISTS runners (
  name TEXT PRIMARY KEY, kind TEXT NOT NULL DEFAULT '', harnesses TEXT NOT NULL DEFAULT '', labels TEXT NOT NULL DEFAULT '', slots INTEGER NOT NULL DEFAULT 1, last_contact TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS source_cursors (source TEXT NOT NULL, repo TEXT NOT NULL, cursor TEXT NOT NULL, PRIMARY KEY(source, repo));
CREATE TABLE IF NOT EXISTS tracker_reports (ticket_id TEXT NOT NULL, kind TEXT NOT NULL, reported_at TEXT NOT NULL, PRIMARY KEY(ticket_id, kind));
CREATE TABLE IF NOT EXISTS ignored_source_keys (key TEXT PRIMARY KEY, created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS run_activity_events (run TEXT NOT NULL, sequence INTEGER NOT NULL, body TEXT NOT NULL, event_type TEXT NOT NULL DEFAULT '', PRIMARY KEY(run, sequence));
CREATE TABLE IF NOT EXISTS run_progress (run TEXT PRIMARY KEY, step TEXT NOT NULL DEFAULT '', step_started_at TEXT, action TEXT NOT NULL DEFAULT '', partial TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS run_stages (
  run TEXT NOT NULL, position INTEGER NOT NULL, name TEXT NOT NULL, kind TEXT NOT NULL, state TEXT NOT NULL, outcome TEXT NOT NULL DEFAULT '',
  tokens INTEGER, cost REAL, duration_millis INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '', agents TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(run, position));
CREATE TABLE IF NOT EXISTS projects (repo TEXT PRIMARY KEY COLLATE NOCASE, added_by TEXT NOT NULL, added_at TEXT NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS idx_projects_repo_lower ON projects(LOWER(repo));
CREATE TABLE IF NOT EXISTS run_patches (run TEXT PRIMARY KEY, body BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS run_checkpoints (
  run TEXT PRIMARY KEY,
  failed_step TEXT NOT NULL DEFAULT '',
  head_sha TEXT NOT NULL DEFAULT '',
  base_ref TEXT NOT NULL DEFAULT '',
  base_sha TEXT NOT NULL DEFAULT '',
  patch BLOB,
  worktree BLOB,
  control_files TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS human_touches (ticket_id TEXT NOT NULL, kind TEXT NOT NULL, author TEXT NOT NULL, at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS human_touches_ticket ON human_touches(ticket_id, at);
CREATE TABLE IF NOT EXISTS auth_state (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  bootstrapped_at TEXT);
INSERT INTO auth_state (id, bootstrapped_at) VALUES (1, NULL) ON CONFLICT (id) DO NOTHING;
CREATE TABLE IF NOT EXISTS users (
  id TEXT PRIMARY KEY,
  role TEXT NOT NULL CHECK (role IN ('admin', 'member', 'viewer')),
  github_id TEXT UNIQUE CHECK (github_id IS NULL OR github_id != ''),
  github_login TEXT NOT NULL DEFAULT '',
  email TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT '',
  avatar_url TEXT NOT NULL DEFAULT '',
  invited_by TEXT NOT NULL DEFAULT '',
  disabled_at TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS invites (
  id TEXT PRIMARY KEY,
  role TEXT NOT NULL CHECK (role IN ('admin', 'member', 'viewer')),
  github_login TEXT NOT NULL DEFAULT '',
  email TEXT NOT NULL DEFAULT '',
  token_hash TEXT NOT NULL UNIQUE,
  created_by TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  accepted_by TEXT REFERENCES users(id),
  accepted_at TEXT,
  revoked_at TEXT,
  created_at TEXT NOT NULL,
  CHECK (github_login != '' OR email != ''));
CREATE INDEX IF NOT EXISTS idx_invites_github_login ON invites(github_login) WHERE accepted_at IS NULL AND revoked_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_invites_email ON invites(email) WHERE accepted_at IS NULL AND revoked_at IS NULL;
CREATE TABLE IF NOT EXISTS sessions (
  id TEXT PRIMARY KEY,
  token_hash TEXT NOT NULL UNIQUE,
  auth_method TEXT NOT NULL CHECK (auth_method IN ('github', 'token')),
  user_id TEXT REFERENCES users(id),
  token_id TEXT REFERENCES tokens(id),
  user_agent TEXT NOT NULL DEFAULT '',
  ip_address TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  last_seen_at TEXT NOT NULL,
  idle_expires_at TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  revoked_at TEXT,
  CHECK (
    (auth_method = 'github' AND user_id IS NOT NULL AND token_id IS NULL) OR
    (auth_method = 'token' AND token_id IS NOT NULL AND user_id IS NULL)
  ));
CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id, revoked_at);
CREATE INDEX IF NOT EXISTS idx_sessions_token ON sessions(token_id, revoked_at);
CREATE TABLE IF NOT EXISTS oauth_transactions (
  id_hash TEXT PRIMARY KEY,
  provider TEXT NOT NULL CHECK (provider IN ('github')),
  state TEXT NOT NULL,
  pkce_verifier TEXT NOT NULL,
  return_to TEXT NOT NULL DEFAULT '/',
  invite_id TEXT REFERENCES invites(id),
  expires_at TEXT NOT NULL,
  created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS schema_migrations (
  version INTEGER PRIMARY KEY,
  applied_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS leader_leases (
  name TEXT PRIMARY KEY,
  holder_id TEXT NOT NULL,
  lease_expires_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS automations (
  name TEXT PRIMARY KEY,
  repo TEXT NOT NULL,
  base_branch TEXT NOT NULL DEFAULT '',
  preset TEXT NOT NULL,
  prompt TEXT NOT NULL,
  schedule TEXT NOT NULL DEFAULT '',
  timezone TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  runs_on TEXT NOT NULL DEFAULT '',
  vars TEXT NOT NULL DEFAULT '',
  created_by TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS pending_triggers (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  source_key TEXT NOT NULL UNIQUE,
  parent_ticket_id TEXT NOT NULL,
  preset TEXT NOT NULL,
  repo TEXT NOT NULL,
  prompt TEXT NOT NULL,
  vars TEXT NOT NULL DEFAULT '',
  merge_sha TEXT NOT NULL DEFAULT '',
  source_url TEXT NOT NULL DEFAULT '',
  created_by TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  delivered_at TEXT);
CREATE INDEX IF NOT EXISTS idx_pending_triggers_undelivered ON pending_triggers(id) WHERE delivered_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_pending_triggers_parent ON pending_triggers(parent_ticket_id);
CREATE TABLE IF NOT EXISTS run_scorer_snapshots (
  run_id TEXT PRIMARY KEY,
  ticket_id TEXT NOT NULL,
  scorer_id TEXT NOT NULL,
  scorer_name TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL,
  model TEXT NOT NULL DEFAULT '',
  sampling_rate INTEGER NOT NULL,
  passing_score INTEGER NOT NULL,
  rubric_raw TEXT NOT NULL,
  rubric_digest TEXT NOT NULL,
  created_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_run_scorer_snapshots_ticket ON run_scorer_snapshots(ticket_id);
CREATE TABLE IF NOT EXISTS scorer_observations (
  id TEXT PRIMARY KEY,
  ticket_id TEXT NOT NULL,
  parent_run_id TEXT NOT NULL,
  scorer_id TEXT NOT NULL,
  scorer_name TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  commit_sha TEXT NOT NULL DEFAULT '',
  rubric_revision TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  runner TEXT NOT NULL DEFAULT '',
  label TEXT NOT NULL DEFAULT '',
  score INTEGER,
  passing_score INTEGER,
  passed INTEGER,
  reason TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  duration_millis INTEGER NOT NULL DEFAULT 0,
  tokens INTEGER,
  cost REAL,
  cost_unknown INTEGER NOT NULL DEFAULT 0,
  lease_expires_at TEXT,
  cancel_requested_at TEXT,
  queued_at TEXT NOT NULL,
  started_at TEXT,
  ended_at TEXT,
  seq INTEGER NOT NULL DEFAULT 0);
CREATE UNIQUE INDEX IF NOT EXISTS idx_scorer_observations_run_scorer ON scorer_observations(parent_run_id, scorer_id);
CREATE INDEX IF NOT EXISTS idx_scorer_observations_ticket ON scorer_observations(ticket_id, seq, id);
CREATE INDEX IF NOT EXISTS idx_scorer_observations_status ON scorer_observations(status, seq, id);
CREATE INDEX IF NOT EXISTS idx_scorer_observations_seq ON scorer_observations(seq DESC);`

type Store struct {
	db      *sql.DB
	dialect dbDialect
	now     func() time.Time
}

type Ticket struct {
	ID string `json:"id"`
	// Source is where in Machinist the ticket came in: api, run, a tracker's
	// name, or schedule:<automation>. Origin is what the API calls its source.
	Source string `json:"intake"`
	// Origin is where the job came from: web, api, schedule, or a tracker's
	// name such as linear.
	Origin string `json:"source"`
	// SourceURL links to the issue or message the job came from, if any.
	SourceURL   string            `json:"source_url,omitempty"`
	Repo        string            `json:"repo"`
	BaseBranch  string            `json:"base_branch,omitempty"`
	IssueNumber int               `json:"issue_number,omitempty"`
	Title       string            `json:"title"`
	State       string            `json:"state"`
	Agent       string            `json:"agent"`
	Harness     string            `json:"harness,omitempty"`
	Model       string            `json:"model,omitempty"`
	RunsOn      []string          `json:"runs_on,omitempty"`
	Vars        map[string]string `json:"vars,omitempty"`
	PRNumber    int               `json:"pr_number,omitempty"`
	// PreviousPRNumber is the highest pull request number that merged or closed
	// before a rerun or reply cleared it, so later runs on the reused branch do
	// not re-attach historical pull requests.
	PreviousPRNumber int        `json:"-"`
	CreatedBy        string     `json:"created_by"`
	HumanCommits     *int       `json:"human_commits,omitempty"`
	MergedAt         *time.Time `json:"merged_at,omitempty"`
	// PRState is open, merged or closed, and PRStateAt is when Machinist saw
	// it change. Both are empty until the job has a pull request.
	PRState   string     `json:"pr_state,omitempty"`
	PRStateAt *time.Time `json:"pr_state_at,omitempty"`
	// MergeGateDecision, MergeGateRisk and MergeGateReason record the merge
	// gate's judgment when the merge-gate step ran. All three are empty when
	// no merge gate ran.
	MergeGateDecision string `json:"merge_gate_decision,omitempty"`
	MergeGateRisk     string `json:"merge_gate_risk,omitempty"`
	MergeGateReason   string `json:"merge_gate_reason,omitempty"`
	// StewardRetries is how many times PR Steward has automatically requeued
	// this job after a failing check or merge conflict.
	StewardRetries int       `json:"steward_retries,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	// Shipping is what the control plane keeps while it waits for the pull
	// request's checks, to merge it or report a failed one. It is empty when
	// nothing waits. Exposed in JSON so the UI can distinguish PRs waiting on
	// CI to auto-merge from PRs held for human review.
	Shipping string `json:"shipping,omitempty"`
	// Gate holds the active approval gate while the ticket is waiting, or the
	// most recent gate decision history once resolved.
	Gate *Gate `json:"gate,omitempty"`
	// RemainingTimeoutMillis tracks the remaining run-timeout budget across a
	// gate pause, excluding time spent waiting. Nil means the full timeout applies.
	RemainingTimeoutMillis *int64 `json:"-"`
	// ParentTicketID is the parent ticket that triggered this child job, if any.
	ParentTicketID  string     `json:"parent_ticket_id,omitempty"`
	WorkKey         string     `json:"work_key,omitempty"`
	PayloadDigest   string     `json:"-"`
	ReviewedHeadSHA string     `json:"reviewed_head_sha,omitempty"`
	ReviewedBaseSHA string     `json:"reviewed_base_sha,omitempty"`
	MainCIURL       string     `json:"main_ci_url,omitempty"`
	MainVerifiedAt  *time.Time `json:"main_verified_at,omitempty"`
	// MergeSHA identifies the landed commit or the parent commit supplied to an on_merge child.
	MergeSHA string `json:"merge_sha,omitempty"`
}

// Gate is the persisted approval-gate state and decision history on a ticket.
type Gate struct {
	Step         string     `json:"step,omitempty"`
	Message      string     `json:"message,omitempty"`
	Details      string     `json:"details,omitempty"`
	WaitingSince *time.Time `json:"waiting_since,omitempty"`
	TimeoutAt    *time.Time `json:"timeout_at,omitempty"`
	DecidedBy    string     `json:"decided_by,omitempty"`
	DecidedAt    *time.Time `json:"decided_at,omitempty"`
	Decision     string     `json:"decision,omitempty"`
	Reason       string     `json:"reason,omitempty"`
}

func (g Gate) isEmpty() bool {
	return g.Step == "" && g.Message == "" && g.Details == "" &&
		g.WaitingSince == nil && g.TimeoutAt == nil &&
		g.DecidedBy == "" && g.DecidedAt == nil && g.Decision == "" && g.Reason == ""
}

// Branch is the one branch every run of this ticket works on.
func (t Ticket) Branch() string { return "machinist/" + t.ID }

// DefaultTicketLimit is how many tickets a list returns when no limit is given.
// MaxTicketLimit is the largest page size a caller can ask for.
// DefaultBoardDoneLimit is how many finished jobs the Board's Done column shows.
const (
	DefaultTicketLimit    = 200
	MaxTicketLimit        = 200
	DefaultBoardDoneLimit = 20
	maxListedTickets      = DefaultTicketLimit
)

// Automation reports whether the ticket came from a schedule. Such a ticket
// never waits for a person.
func (t Ticket) Automation() bool { return strings.HasPrefix(t.Source, sourceSchedulePrefix) }

type Entry struct {
	ID            int64      `json:"id"`
	TicketID      string     `json:"ticket_id"`
	Kind          string     `json:"kind"`
	Author        string     `json:"author"`
	Body          string     `json:"body"`
	CreatedAt     time.Time  `json:"created_at"`
	ConsumedByRun string     `json:"consumed_by_run,omitempty"`
	PostedAt      *time.Time `json:"posted_at,omitempty"`
}

// Run is one run of a ticket. Stages is filled only by Runs.
type Run struct {
	ID       string                 `json:"id"`
	TicketID string                 `json:"ticket_id"`
	Kind     string                 `json:"kind"`
	Reviewer string                 `json:"reviewer,omitempty"`
	Harness  string                 `json:"harness"`
	Runner   string                 `json:"runner,omitempty"`
	Status   string                 `json:"status"`
	Tokens   *int64                 `json:"tokens,omitempty"`
	Cost     *float64               `json:"cost,omitempty"`
	Report   *protocol.Report       `json:"report,omitempty"`
	Stages   []protocol.StageResult `json:"stages,omitempty"`
	// Patch says the run saved its change as a patch, which RunPatch reads.
	Patch bool `json:"patch,omitempty"`
	// Checkpoint says the run saved a workspace checkpoint for resuming from a failed step.
	Checkpoint bool `json:"checkpoint,omitempty"`
	// FailedStep names the step that failed or timed out in this run, if any.
	FailedStep string `json:"failed_step,omitempty"`
	// ResumeFromStep names the step this run resumed from, if it was a checkpoint retry.
	ResumeFromStep string `json:"resume_from_step,omitempty"`
	// CheckpointRunID is the earlier run whose checkpoint this run resumes from.
	CheckpointRunID string `json:"-"`
	// CancelRequested says someone cancelled the run while it was running.
	// It stops at its next heartbeat and its result never moves the ticket.
	CancelRequested bool       `json:"cancel_requested,omitempty"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
	EndedAt         *time.Time `json:"ended_at,omitempty"`
}

// NewTicket is one piece of intake. SourceKey makes it idempotent.
type NewTicket struct {
	// LinearIdentifier is supplied only by the authorized assignment poller.
	LinearIdentifier string
	Source           string
	// Origin is where the job came from, such as web or linear. Empty works
	// it out from Source and SourceKey.
	Origin string
	// SourceURL links to the original issue or message. Anything but an http
	// or https URL is dropped.
	SourceURL      string
	Repo           string
	BaseBranch     string
	IssueNumber    int
	Title          string
	Body           string
	Agent          string
	Harness        string
	Model          string
	RunsOn         []string
	Vars           map[string]string
	ParentTicketID string
	MergeSHA       string
	CreatedBy      string
	SourceKey      string
}

// Input is new text for an existing ticket. SourceKey makes it idempotent.
type Input struct {
	Kind      string
	Author    string
	Body      string
	SourceKey string
}

// FirstPR is what happens the first time a ticket has a PR.
type FirstPR struct {
	Link string
}

// Transition is the result of one row of the ticket state table.
type Transition struct {
	MergeEvidence
	State    string
	Message  string
	Report   string
	PRNumber int
	FirstPR  *FirstPR
	// MergedAt is set when the run merged its own pull request, so the job
	// counts as merged without waiting for the pull request watcher.
	MergedAt *time.Time
	// Shipping, on a move to pr_ready, starts the wait for the pull request's
	// checks. Every other move ends any wait.
	Shipping string
	// PROpenedAt is when GitHub says the pull request was opened. It is kept
	// from the first time the job has a pull request.
	PROpenedAt *time.Time
	// Reviews, when set, are the people's reviews of a pull request that merged.
	Reviews *Reviews
	// MergeGate, when set, records the merge gate's judgment on the ticket.
	MergeGate *MergeGate
	// Gate, when set on a move to waiting, persists the active gate metadata.
	Gate *Gate
	// RemainingTimeoutMillis, when set, records the remaining run-timeout
	// budget (in milliseconds) across a gate pause.
	RemainingTimeoutMillis *int64
	// Triggers, when set, are persisted in the same transaction as the state
	// transition for durable child-job creation.
	Triggers []PendingTrigger
}

// MergeGate is the merge gate's persisted judgment on a ticket's pull request.
type MergeGate struct {
	Decision string
	Risk     string
	Reason   string
}

// Reviews are the reviews people submitted on a pull request. Bots' reviews
// are left out.
type Reviews struct {
	Count int
	First *time.Time
}

// A human touch is a time a person had to step in on a job.
const (
	TouchReply = "reply"
	TouchRerun = "rerun"
)

// RunCompletion is what a runner reported when a run ended.
type RunCompletion struct {
	RunID  string
	Status string
	Report *protocol.Report
	Tokens *int64
	Cost   *float64
	Stages []protocol.StageResult
	// Patch is the change the run saved because it could not push it.
	Patch []byte
	// FailedStep names the step that failed or timed out, if any.
	FailedStep string
	// Checkpoint is the workspace snapshot captured when a step after checkout failed.
	Checkpoint *protocol.Checkpoint
}

// Claim is a run given to a runner, with the ticket and log it works from.
// QueuedUpdatedAt is the ticket's UpdatedAt just before ClaimRun updated it.
type Claim struct {
	Run             Run
	Ticket          Ticket
	Entries         []Entry
	QueuedUpdatedAt time.Time
}

type querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func Open(path string) (*Store, error) {
	if config.IsPostgresURL(path) {
		return openPostgres(path)
	}
	return openSQLite(path)
}

func openSQLite(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxIdleTime(0)
	db.SetConnMaxLifetime(0)
	if _, err = db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "run_stages", "agents TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "tokens", "role TEXT NOT NULL DEFAULT ''", "prefix TEXT NOT NULL DEFAULT ''", "scope TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "tickets", "pr_state TEXT", "pr_state_at TEXT", "shipping TEXT"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "tickets", "origin TEXT NOT NULL DEFAULT ''", "source_url TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, err
	}
	if err = backfillOrigins(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("record where existing jobs came from: %w", err)
	}
	if err = addColumns(db, "tickets", "pr_opened_at TEXT", "first_review_at TEXT", "human_reviews INTEGER"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "run_stages", "cost_unknown INTEGER NOT NULL DEFAULT 0"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "runners", "probed INTEGER NOT NULL DEFAULT 0", "labels TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "runs", "cancel_requested_at TEXT"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "tickets", "merge_gate_decision TEXT NOT NULL DEFAULT ''", "merge_gate_risk TEXT NOT NULL DEFAULT ''", "merge_gate_reason TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "tickets", "steward_retries INTEGER NOT NULL DEFAULT 0"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "tickets", "seq INTEGER NOT NULL DEFAULT 0"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "runs", "seq INTEGER NOT NULL DEFAULT 0"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "tickets", "harness TEXT NOT NULL DEFAULT ''", "model TEXT NOT NULL DEFAULT ''", "runs_on TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "automations", "runs_on TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "tickets", "resume_from_step TEXT NOT NULL DEFAULT ''", "resume_checkpoint_run TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "runs", "failed_step TEXT NOT NULL DEFAULT ''", "resume_from_step TEXT NOT NULL DEFAULT ''", "checkpoint_run_id TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "run_checkpoints", "base_ref TEXT NOT NULL DEFAULT ''", "base_sha TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "tickets", "vars TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "automations", "vars TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "tickets", "previous_pr_number INTEGER NOT NULL DEFAULT 0"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "tickets",
		"gate_step TEXT NOT NULL DEFAULT ''",
		"gate_message TEXT NOT NULL DEFAULT ''",
		"gate_details TEXT NOT NULL DEFAULT ''",
		"gate_waiting_since TEXT",
		"gate_timeout_at TEXT",
		"gate_decided_by TEXT NOT NULL DEFAULT ''",
		"gate_decided_at TEXT",
		"gate_decision TEXT NOT NULL DEFAULT ''",
		"gate_reason TEXT NOT NULL DEFAULT ''",
		"remaining_timeout_ms BIGINT",
	); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "tickets",
		"parent_ticket_id TEXT NOT NULL DEFAULT ''",
		"merge_sha TEXT NOT NULL DEFAULT ''",
		"work_key TEXT NOT NULL DEFAULT ''",
		"payload_digest TEXT NOT NULL DEFAULT ''",
		"reviewed_head_sha TEXT NOT NULL DEFAULT ''",
		"reviewed_base_sha TEXT NOT NULL DEFAULT ''",
		"main_ci_url TEXT NOT NULL DEFAULT ''",
		"main_verified_at TEXT",
	); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "tickets", "base_branch TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "automations", "base_branch TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, err
	}
	if err = addColumns(db, "run_activity_events", "event_type TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, err
	}
	// Backfill monotonic seq for upgraded SQLite databases, reconcile any
	// pre-existing duplicate working scheduled tickets before creating the
	// partial unique index, and install seq indexes (including leading seq
	// indexes so SQLite MAX(seq) lookups stay O(log N)).
	// Reviewer runs are gone. Cancel any a database from before still queues.
	// Jobs no longer wait for answers, so one left waiting has failed.
	for _, statement := range []string{
		`UPDATE tickets SET seq = rowid WHERE seq = 0`,
		`UPDATE runs SET seq = rowid WHERE seq = 0`,
		`CREATE INDEX IF NOT EXISTS idx_tickets_seq ON tickets(seq DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_runs_seq ON runs(seq DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_runs_queued_seq ON runs(status, kind, seq, id)`,
		`CREATE INDEX IF NOT EXISTS idx_tickets_source_seq ON tickets(source, seq DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_tickets_parent ON tickets(parent_ticket_id) WHERE parent_ticket_id <> ''`,
		`CREATE INDEX IF NOT EXISTS idx_ticket_entries_unposted ON ticket_entries(id) WHERE kind='message' AND posted_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_tickets_state_created ON tickets(state, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_tickets_gate_timeout ON tickets(gate_timeout_at, id) WHERE state='waiting' AND gate_timeout_at IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_tickets_open_prs ON tickets(created_at) WHERE pr_number IS NOT NULL AND pr_number > 0 AND (pr_state IS NULL OR pr_state = '' OR pr_state = 'open')`,
		`CREATE INDEX IF NOT EXISTS idx_runs_ended_at ON runs(ended_at) WHERE ended_at IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_tickets_repo_created ON tickets(repo, created_at DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_tickets_merged_at ON tickets(merged_at) WHERE merged_at IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_run_activity_events_step_started ON run_activity_events(run, sequence) WHERE event_type IN ('step.started', 'stage.started', '')`,
		`UPDATE runs SET status='cancelled' WHERE status='queued' AND ticket_id IN (
			SELECT t.id FROM tickets t
			WHERE t.source LIKE 'schedule:%' AND t.state='working'
			  AND EXISTS (
				SELECT 1 FROM tickets newer
				WHERE newer.source = t.source AND newer.state='working' AND newer.seq > t.seq
			  )
		)`,
		`UPDATE tickets SET state='cancelled'
		 WHERE source LIKE 'schedule:%' AND state='working'
		   AND EXISTS (
			SELECT 1 FROM tickets newer
			WHERE newer.source = tickets.source AND newer.state='working' AND newer.seq > tickets.seq
		   )`,
		`CREATE UNIQUE INDEX IF NOT EXISTS one_active_ticket_per_work ON tickets(work_key) WHERE work_key <> '' AND state IN ('working','waiting','needs_you','pr_ready','verifying')`,
		`DROP INDEX IF EXISTS one_active_ticket_per_issue`,
		`CREATE UNIQUE INDEX one_active_ticket_per_issue ON tickets(repo, issue_number) WHERE issue_number IS NOT NULL AND state IN ('working','waiting','needs_you','pr_ready','verifying')`,
		`DROP INDEX IF EXISTS one_active_ticket_per_schedule`,
		`CREATE UNIQUE INDEX one_active_ticket_per_schedule ON tickets(source) WHERE source LIKE 'schedule:%' AND state IN ('working','waiting')`,
		`UPDATE runs SET status='cancelled' WHERE status='queued' AND kind<>'agent'`,
		`UPDATE tickets SET state='failed' WHERE state='needs_you'`,
	} {
		if _, err = db.Exec(statement); err != nil {
			db.Close()
			return nil, err
		}
	}
	if err = os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, dialect: dialectSQLite, now: time.Now}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// SetClock replaces the store's clock. Tests use it.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

func (s *Store) inTx(ctx context.Context, work func(querier) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := work(txQuerier{tx: tx, dialect: s.dialect}); err != nil {
		return err
	}
	return tx.Commit()
}

func randomHex(bytes int) (string, error) {
	buffer := make([]byte, bytes)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return hex.EncodeToString(buffer), nil
}

// stamp has a fixed width, so stored times compare correctly as text.
func stamp(value time.Time) string { return value.UTC().Format("2006-01-02T15:04:05.000000000Z") }

func parseTime(value sql.NullString) *time.Time {
	if !value.Valid {
		return nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, value.String)
	if err != nil {
		return nil
	}
	return &parsed
}

func parseTimeOrZero(value string) time.Time {
	if parsed := parseTime(sql.NullString{String: value, Valid: true}); parsed != nil {
		return *parsed
	}
	return time.Time{}
}

func nullableInt(value int) any {
	if value == 0 {
		return nil
	}
	return value
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func splitLabels(raw string) []string {
	if raw == "" {
		return nil
	}
	return strings.Split(raw, ",")
}

func encodeVars(vars map[string]string) (string, error) {
	if len(vars) == 0 {
		return "", nil
	}
	encoded, err := json.Marshal(vars)
	if err != nil {
		return "", fmt.Errorf("encode vars: %w", err)
	}
	return string(encoded), nil
}

func decodeVars(raw string) (map[string]string, error) {
	if raw == "" {
		return nil, nil
	}
	var vars map[string]string
	if err := json.Unmarshal([]byte(raw), &vars); err != nil {
		return nil, fmt.Errorf("decode stored vars: %w", err)
	}
	if len(vars) == 0 {
		return nil, nil
	}
	return vars, nil
}

const ticketColumns = `id,source,origin,source_url,repo,COALESCE(base_branch,''),issue_number,title,state,agent,COALESCE(harness,''),COALESCE(model,''),COALESCE(runs_on,''),COALESCE(vars,''),pr_number,COALESCE(previous_pr_number,0),created_by,human_commits,merged_at,created_at,updated_at,COALESCE(pr_state,''),pr_state_at,COALESCE(shipping,''),COALESCE(merge_gate_decision,''),COALESCE(merge_gate_risk,''),COALESCE(merge_gate_reason,''),COALESCE(steward_retries,0),COALESCE(gate_step,''),COALESCE(gate_message,''),COALESCE(gate_details,''),gate_waiting_since,gate_timeout_at,COALESCE(gate_decided_by,''),gate_decided_at,COALESCE(gate_decision,''),COALESCE(gate_reason,''),remaining_timeout_ms,COALESCE(parent_ticket_id,''),COALESCE(merge_sha,''),work_key,payload_digest,reviewed_head_sha,reviewed_base_sha,main_ci_url,main_verified_at`

const ticketColumnsT = `t.id,t.source,t.origin,t.source_url,t.repo,COALESCE(t.base_branch,''),t.issue_number,t.title,t.state,t.agent,COALESCE(t.harness,''),COALESCE(t.model,''),COALESCE(t.runs_on,''),COALESCE(t.vars,''),t.pr_number,COALESCE(t.previous_pr_number,0),t.created_by,t.human_commits,t.merged_at,t.created_at,t.updated_at,COALESCE(t.pr_state,''),t.pr_state_at,COALESCE(t.shipping,''),COALESCE(t.merge_gate_decision,''),COALESCE(t.merge_gate_risk,''),COALESCE(t.merge_gate_reason,''),COALESCE(t.steward_retries,0),COALESCE(t.gate_step,''),COALESCE(t.gate_message,''),COALESCE(t.gate_details,''),t.gate_waiting_since,t.gate_timeout_at,COALESCE(t.gate_decided_by,''),t.gate_decided_at,COALESCE(t.gate_decision,''),COALESCE(t.gate_reason,''),t.remaining_timeout_ms,COALESCE(t.parent_ticket_id,''),COALESCE(t.merge_sha,''),t.work_key,t.payload_digest,t.reviewed_head_sha,t.reviewed_base_sha,t.main_ci_url,t.main_verified_at`

type scanner interface{ Scan(...any) error }

func scanTicketWithPrefix(row scanner, prefix ...any) (Ticket, error) {
	var ticket Ticket
	var issue, pr, commits, remainingTimeout sql.NullInt64
	var verified, merged, prStateAt, gateWaitingSince, gateTimeoutAt, gateDecidedAt sql.NullString
	var runsOn, rawVars, created, updated string
	var gate Gate
	dest := make([]any, 0, len(prefix)+46)
	dest = append(dest, prefix...)
	dest = append(dest, &ticket.ID, &ticket.Source, &ticket.Origin, &ticket.SourceURL, &ticket.Repo, &ticket.BaseBranch, &issue, &ticket.Title, &ticket.State, &ticket.Agent, &ticket.Harness, &ticket.Model, &runsOn, &rawVars, &pr, &ticket.PreviousPRNumber, &ticket.CreatedBy, &commits, &merged, &created, &updated, &ticket.PRState, &prStateAt, &ticket.Shipping, &ticket.MergeGateDecision, &ticket.MergeGateRisk, &ticket.MergeGateReason, &ticket.StewardRetries, &gate.Step, &gate.Message, &gate.Details, &gateWaitingSince, &gateTimeoutAt, &gate.DecidedBy, &gateDecidedAt, &gate.Decision, &gate.Reason, &remainingTimeout, &ticket.ParentTicketID, &ticket.MergeSHA, &ticket.WorkKey, &ticket.PayloadDigest, &ticket.ReviewedHeadSHA, &ticket.ReviewedBaseSHA, &ticket.MainCIURL, &verified)
	if err := row.Scan(dest...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Ticket{}, ErrNotFound
		}
		return Ticket{}, err
	}
	ticket.RunsOn = splitLabels(runsOn)
	var err error
	if ticket.Vars, err = decodeVars(rawVars); err != nil {
		return Ticket{}, err
	}
	ticket.IssueNumber, ticket.PRNumber = int(issue.Int64), int(pr.Int64)
	if commits.Valid {
		count := int(commits.Int64)
		ticket.HumanCommits = &count
	}
	ticket.MainVerifiedAt = parseTime(verified)
	ticket.MergedAt = parseTime(merged)
	ticket.PRStateAt = parseTime(prStateAt)
	ticket.CreatedAt = parseTimeOrZero(created)
	ticket.UpdatedAt = parseTimeOrZero(updated)
	gate.WaitingSince = parseTime(gateWaitingSince)
	gate.TimeoutAt = parseTime(gateTimeoutAt)
	gate.DecidedAt = parseTime(gateDecidedAt)
	if !gate.isEmpty() {
		ticket.Gate = &gate
	}
	if remainingTimeout.Valid {
		ms := remainingTimeout.Int64
		ticket.RemainingTimeoutMillis = &ms
	}
	return ticket, nil
}

func scanTicket(row scanner) (Ticket, error) {
	return scanTicketWithPrefix(row)
}

func loadTicket(ctx context.Context, q querier, id string) (Ticket, error) {
	return scanTicket(q.QueryRowContext(ctx, `SELECT `+ticketColumns+` FROM tickets WHERE id=?`, id))
}

func (s *Store) loadTicketForUpdate(ctx context.Context, q querier, id string) (Ticket, error) {
	return scanTicket(q.QueryRowContext(ctx, `SELECT `+ticketColumns+` FROM tickets WHERE id=?`+s.forUpdate(), id))
}

func (s *Store) Ticket(ctx context.Context, id string) (Ticket, error) {
	return loadTicket(ctx, s.q(), id)
}

// ChildTickets lists direct child tickets triggered by parentID, oldest first.
func (s *Store) ChildTickets(ctx context.Context, parentID string) ([]Ticket, error) {
	if parentID == "" {
		return []Ticket{}, nil
	}
	rows, err := s.q().QueryContext(ctx, `SELECT `+ticketColumns+` FROM tickets WHERE parent_ticket_id=? ORDER BY seq ASC, id ASC`, parentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	children := []Ticket{}
	for rows.Next() {
		ticket, err := scanTicket(rows)
		if err != nil {
			return nil, err
		}
		children = append(children, ticket)
	}
	return children, rows.Err()
}

const runColumns = `id,ticket_id,kind,reviewer,harness,runner,status,tokens,cost,report,started_at,ended_at,
  EXISTS(SELECT 1 FROM run_patches WHERE run_patches.run=runs.id),
  EXISTS(SELECT 1 FROM run_checkpoints WHERE run_checkpoints.run=runs.id),
  COALESCE(failed_step,''),COALESCE(resume_from_step,''),COALESCE(checkpoint_run_id,''),
  cancel_requested_at IS NOT NULL`

func scanRun(row scanner) (Run, error) {
	var run Run
	var tokens sql.NullInt64
	var cost sql.NullFloat64
	var report, started, ended sql.NullString
	if err := row.Scan(&run.ID, &run.TicketID, &run.Kind, &run.Reviewer, &run.Harness, &run.Runner, &run.Status, &tokens, &cost, &report, &started, &ended, &run.Patch, &run.Checkpoint, &run.FailedStep, &run.ResumeFromStep, &run.CheckpointRunID, &run.CancelRequested); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Run{}, ErrNotFound
		}
		return Run{}, err
	}
	if tokens.Valid {
		run.Tokens = &tokens.Int64
	}
	if cost.Valid {
		run.Cost = &cost.Float64
	}
	if report.Valid {
		run.Report = &protocol.Report{}
		if err := json.Unmarshal([]byte(report.String), run.Report); err != nil {
			return Run{}, fmt.Errorf("decode stored report: %w", err)
		}
	}
	run.StartedAt, run.EndedAt = parseTime(started), parseTime(ended)
	return run, nil
}

func loadRun(ctx context.Context, q querier, id string) (Run, error) {
	return scanRun(q.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runs WHERE id=?`, id))
}

func (s *Store) loadRunForUpdate(ctx context.Context, q querier, id string) (Run, error) {
	return scanRun(q.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runs WHERE id=?`+s.forUpdate(), id))
}

func (s *Store) Run(ctx context.Context, id string) (Run, error) { return loadRun(ctx, s.q(), id) }

// RunPatch is the change a run saved as a patch. ErrNotFound means it saved none.
func (s *Store) RunPatch(ctx context.Context, runID string) ([]byte, error) {
	var body []byte
	err := s.q().QueryRowContext(ctx, `SELECT body FROM run_patches WHERE run=?`, runID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return body, err
}

func loadRunCheckpoint(ctx context.Context, q querier, runID string) (*protocol.Checkpoint, error) {
	var cp protocol.Checkpoint
	var controlJSON string
	err := q.QueryRowContext(ctx, `SELECT COALESCE(failed_step,''),COALESCE(head_sha,''),COALESCE(base_ref,''),COALESCE(base_sha,''),patch,worktree,COALESCE(control_files,'') FROM run_checkpoints WHERE run=?`, runID).
		Scan(&cp.FailedStep, &cp.HeadSHA, &cp.BaseRef, &cp.BaseSHA, &cp.Patch, &cp.Worktree, &controlJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if controlJSON != "" {
		if err := json.Unmarshal([]byte(controlJSON), &cp.ControlFiles); err != nil {
			return nil, fmt.Errorf("decode stored checkpoint control files: %w", err)
		}
	}
	return &cp, nil
}

// CheckpointControlFile reads one control file without loading the patch or worktree.
func (s *Store) CheckpointControlFile(ctx context.Context, runID, name string) (string, error) {
	var raw string
	err := s.q().QueryRowContext(ctx, `SELECT control_files FROM run_checkpoints WHERE run=?`, runID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	var files map[string]string
	if err := json.Unmarshal([]byte(raw), &files); err != nil {
		return "", err
	}
	return files[name], nil
}

// RunCheckpoint returns the workspace checkpoint saved by a failed run, or
// ErrNotFound when the run saved none.
func (s *Store) RunCheckpoint(ctx context.Context, runID string) (*protocol.Checkpoint, error) {
	return loadRunCheckpoint(ctx, s.q(), runID)
}

func latestCheckpoint(ctx context.Context, q querier, ticketID string) (string, *protocol.Checkpoint, error) {
	var runID, status string
	err := q.QueryRowContext(ctx, `SELECT id,status FROM runs WHERE ticket_id=? ORDER BY seq DESC, id DESC LIMIT 1`, ticketID).Scan(&runID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrNoCheckpoint
	}
	if err != nil {
		return "", nil, err
	}
	if status != RunFailed && status != RunTimedOut && status != RunWaiting {
		return "", nil, ErrNoCheckpoint
	}
	cp, err := loadRunCheckpoint(ctx, q, runID)
	if errors.Is(err, ErrNotFound) {
		return "", nil, ErrNoCheckpoint
	}
	if err != nil {
		return "", nil, err
	}
	return runID, cp, nil
}

// LatestCheckpoint returns the run ID and saved checkpoint of a ticket's
// latest run when that run failed or timed out and saved a checkpoint.
func (s *Store) LatestCheckpoint(ctx context.Context, ticketID string) (string, *protocol.Checkpoint, error) {
	return latestCheckpoint(ctx, s.q(), ticketID)
}

// Runs lists a ticket's runs with their stages, oldest first.
func (s *Store) Runs(ctx context.Context, ticketID string) ([]Run, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT `+runColumns+` FROM runs WHERE ticket_id=? ORDER BY seq, id`, ticketID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := []Run{}
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	stages, err := s.q().QueryContext(ctx, `SELECT run,name,kind,state,outcome,tokens,cost,cost_unknown,duration_millis,error,agents FROM run_stages
	  WHERE run IN (SELECT id FROM runs WHERE ticket_id=?) ORDER BY run,position`, ticketID)
	if err != nil {
		return nil, err
	}
	defer stages.Close()
	byRun := map[string][]protocol.StageResult{}
	for stages.Next() {
		var run string
		var stage protocol.StageResult
		var tokens sql.NullInt64
		var cost sql.NullFloat64
		var costUnknown int
		var agents string
		if err := stages.Scan(&run, &stage.Name, &stage.Kind, &stage.State, &stage.Outcome, &tokens, &cost, &costUnknown, &stage.DurationMillis, &stage.Error, &agents); err != nil {
			return nil, err
		}
		stage.CostUnknown = costUnknown != 0
		if agents != "" {
			// A stage's agents are a display aid, so an unreadable list shows none.
			_ = json.Unmarshal([]byte(agents), &stage.Agents)
		}
		if tokens.Valid {
			stage.Tokens = &tokens.Int64
		}
		if cost.Valid {
			stage.Cost = &cost.Float64
		}
		byRun[run] = append(byRun[run], stage)
	}
	for index := range runs {
		runs[index].Stages = byRun[runs[index].ID]
	}
	return runs, stages.Err()
}

func loadEntries(ctx context.Context, q querier, ticketID string) ([]Entry, error) {
	rows, err := q.QueryContext(ctx, `SELECT id,ticket_id,kind,author,body,created_at,consumed_by_run,posted_at FROM ticket_entries WHERE ticket_id=? AND kind<>'alias' ORDER BY id`, ticketID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := []Entry{}
	for rows.Next() {
		var entry Entry
		var created string
		var consumed, posted sql.NullString
		if err := rows.Scan(&entry.ID, &entry.TicketID, &entry.Kind, &entry.Author, &entry.Body, &created, &consumed, &posted); err != nil {
			return nil, err
		}
		entry.CreatedAt = parseTimeOrZero(created)
		entry.ConsumedByRun = consumed.String
		entry.PostedAt = parseTime(posted)
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

// Entries lists a ticket's log, oldest first.
func (s *Store) Entries(ctx context.Context, ticketID string) ([]Entry, error) {
	return loadEntries(ctx, s.q(), ticketID)
}

func insertEntry(ctx context.Context, q querier, ticketID, kind, author, body string, sourceKey any, now time.Time) error {
	_, err := q.ExecContext(ctx, `INSERT INTO ticket_entries(ticket_id,kind,author,body,source_key,created_at) VALUES(?,?,?,?,?,?)`, ticketID, kind, author, body, sourceKey, stamp(now))
	return err
}

// insertMessage adds an outbound message. Only jobs that came from an issue
// post comments back to GitHub; for all other jobs, the message is marked
// handled and shows only in Machinist.
func insertMessage(ctx context.Context, q querier, ticket Ticket, body string, sourceKey any, now time.Time) error {
	var posted any
	if ticket.IssueNumber == 0 {
		posted = stamp(now)
	}
	_, err := q.ExecContext(ctx, `INSERT INTO ticket_entries(ticket_id,kind,author,body,source_key,created_at,posted_at) VALUES(?,?,?,?,?,?,?)`, ticket.ID, EntryMessage, authorMachinist, body, sourceKey, stamp(now), posted)
	return err
}

func ticketForSourceKey(ctx context.Context, q querier, key string) (Ticket, error) {
	var id string
	if err := q.QueryRowContext(ctx, `SELECT ticket_id FROM ticket_entries WHERE source_key=?`, key).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Ticket{}, ErrNotFound
		}
		return Ticket{}, err
	}
	return loadTicket(ctx, q, id)
}

// Prefer the immutable ID if both spellings were admitted before Linear linked them.
func activeWork(ctx context.Context, q querier, key, alias string) (Ticket, error) {
	return scanTicket(q.QueryRowContext(ctx, `SELECT `+ticketColumns+` FROM tickets
 WHERE work_key <> '' AND work_key IN (?,?) AND state IN ('working','waiting','needs_you','pr_ready','verifying')
 ORDER BY CASE WHEN work_key=? THEN 0 ELSE 1 END LIMIT 1`, key, alias, key))
}

func (s *Store) findExistingTicket(ctx context.Context, q querier, request NewTicket, id intakeIdentity) (Ticket, error) {
	existing, err := ticketForSourceKey(ctx, q, request.SourceKey)
	if err == nil {
		return id.match(existing)
	}
	if !errors.Is(err, ErrNotFound) {
		return Ticket{}, err
	}
	if id.key != "" {
		existing, err = activeWork(ctx, q, id.key, id.alias)
		if err == nil {
			return id.match(existing)
		}
		if !errors.Is(err, ErrNotFound) {
			return Ticket{}, err
		}
		// Before v15, a tracker request had only its source key.
		existing, err = ticketForSourceKey(ctx, q, id.key)
		if err == nil && activeState(existing.State) && existing.WorkKey == "" {
			return id.match(existing)
		}
		if err != nil && !errors.Is(err, ErrNotFound) {
			return Ticket{}, err
		}
		if strings.HasPrefix(id.key, "linear:") {
			existing, err = ticketForSourceKey(ctx, q, "identifier:"+id.key)
			// The identifier is recorded once, on the first assignment. Its
			// immutable ID can now belong to a later active job.
			if err == nil && !activeState(existing.State) && existing.WorkKey != "" {
				existing, err = activeWork(ctx, q, existing.WorkKey, "")
			}
			if err == nil && activeState(existing.State) {
				return id.match(existing)
			}
			if err != nil && !errors.Is(err, ErrNotFound) {
				return Ticket{}, err
			}
		}
	}
	if request.IssueNumber != 0 {
		existing, err = scanTicket(q.QueryRowContext(ctx, `SELECT `+ticketColumns+` FROM tickets WHERE repo=? AND issue_number=? AND state IN ('working','waiting','needs_you','pr_ready','verifying')`, request.Repo, request.IssueNumber))
		if err == nil {
			return id.match(existing)
		}
		if !errors.Is(err, ErrNotFound) {
			return existing, err
		}
	}
	if strings.HasPrefix(request.Source, sourceSchedulePrefix) {
		// Only a working or gated run holds its schedule.
		existing, err = scanTicket(q.QueryRowContext(ctx, `SELECT `+ticketColumns+` FROM tickets WHERE source=? AND state IN (?,?) LIMIT 1`, request.Source, StateWorking, StateWaiting))
		if err == nil || !errors.Is(err, ErrNotFound) {
			return existing, err
		}
	}
	return Ticket{}, ErrNotFound
}

// CreateTicket returns the existing ticket for a repeated source key or for an
// issue that already has an active ticket. The bool reports whether it created one.
func (s *Store) CreateTicket(ctx context.Context, request NewTicket) (Ticket, bool, error) {
	if request.Source == "" || request.Repo == "" || request.Body == "" || request.Agent == "" || request.SourceKey == "" {
		return Ticket{}, false, errors.New("source, repo, body, agent and source key are required")
	}
	if err := protocol.ValidateBaseBranch(request.BaseBranch); err != nil {
		return Ticket{}, false, err
	}
	runsOn, err := config.NormalizeLabels(request.RunsOn)
	if err != nil {
		return Ticket{}, false, fmt.Errorf("runs_on: %w", err)
	}
	encodedVars, err := encodeVars(request.Vars)
	if err != nil {
		return Ticket{}, false, err
	}
	id, err := randomHex(8)
	if err != nil {
		return Ticket{}, false, err
	}
	id = "t_" + id
	var ticket Ticket
	created := false
	identity := identityFor(request, encodedVars, runsOn)
	create := func(tx querier) error {
		if err := s.lockLinearKeys(ctx, tx, identity); err != nil {
			return err
		}
		existing, err := s.findExistingTicket(ctx, tx, request, identity)
		if err == nil {
			ticket = existing
			if identity.alias != "" && existing.WorkKey == identity.alias && identity.key != identity.alias {
				if _, err = tx.ExecContext(ctx, `UPDATE tickets SET work_key=? WHERE id=?`, identity.key, existing.ID); err != nil {
					return err
				}
				ticket.WorkKey = identity.key
			}
			return s.recordAliases(ctx, tx, request, identity, ticket.ID, false)
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		now := s.now()
		origin := request.Origin
		if origin == "" {
			origin = originOf(request.Source, request.SourceKey)
		}
		insertQuery := `INSERT INTO tickets(id,source,origin,source_url,repo,base_branch,issue_number,title,state,agent,harness,model,runs_on,vars,parent_ticket_id,merge_sha,work_key,payload_digest,created_by,created_at,updated_at,seq) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,(SELECT COALESCE(MAX(seq),0)+1 FROM tickets))`
		if s.dialect == dialectPostgres {
			insertQuery = `INSERT INTO tickets(id,source,origin,source_url,repo,base_branch,issue_number,title,state,agent,harness,model,runs_on,vars,parent_ticket_id,merge_sha,work_key,payload_digest,created_by,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
		}
		if _, err = tx.ExecContext(ctx, insertQuery, id, request.Source, origin, SourceURL(request.SourceURL), request.Repo, request.BaseBranch, nullableInt(request.IssueNumber), request.Title, StateWorking, request.Agent, request.Harness, request.Model, strings.Join(runsOn, ","), encodedVars, request.ParentTicketID, request.MergeSHA, identity.key, identity.digest, request.CreatedBy, stamp(now), stamp(now)); err != nil {
			return err
		}
		if err = insertEntry(ctx, tx, id, EntryRequest, request.CreatedBy, request.Body, request.SourceKey, now); err != nil {
			return err
		}
		if request.IssueNumber != 0 {
			if err = insertEntry(ctx, tx, id, EntryMessage, authorMachinist, "Working on this as ticket "+id+".", nil, now); err != nil {
				return err
			}
		}
		if err = s.recordAliases(ctx, tx, request, identity, id, true); err != nil {
			return err
		}
		created = true
		ticket, err = loadTicket(ctx, tx, id)
		return err
	}
	err = s.inTx(ctx, create)
	if isUniqueViolation(err) {
		// Another transaction won the source or work key. Re-read and compare
		// its digest inside a fresh transaction after the failed insert rolled back.
		created = false
		err = s.inTx(ctx, create)
	}
	return ticket, created, err
}

func hasOtherWorkingScheduleTicket(ctx context.Context, q querier, ticket Ticket) (bool, error) {
	if !ticket.Automation() {
		return false, nil
	}
	var otherWorking int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM tickets WHERE source=? AND state IN (?,?) AND id<>?`, ticket.Source, StateWorking, StateWaiting, ticket.ID).Scan(&otherWorking); err != nil {
		return false, err
	}
	return otherWorking > 0, nil
}

func hasOtherActiveIssueTicket(ctx context.Context, q querier, ticket Ticket) (bool, error) {
	if ticket.IssueNumber == 0 && ticket.WorkKey == "" {
		return false, nil
	}
	var otherActive int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM tickets
 WHERE ((work_key<>'' AND work_key=?) OR (repo=? AND issue_number=?))
 AND state IN ('working','waiting','needs_you','pr_ready','verifying') AND id<>?`, ticket.WorkKey, ticket.Repo, nullableInt(ticket.IssueNumber), ticket.ID).Scan(&otherActive); err != nil {
		return false, err
	}
	return otherActive > 0, nil
}

// AddInput appends new text to an active ticket and applies its state row. The
// bool reports whether the entry was added. It returns ErrStillWorking when
// moving a scheduled ticket from pr_ready to working would conflict with
// another working ticket for the same schedule.
func (s *Store) AddInput(ctx context.Context, ticketID string, input Input) (Ticket, bool, error) {
	var ticket Ticket
	added := false
	err := s.inTx(ctx, func(tx querier) error {
		var err error
		if ticket, err = s.loadTicketForUpdate(ctx, tx, ticketID); err != nil {
			return err
		}
		if !activeState(ticket.State) || ticket.State == StateVerifying {
			return nil
		}
		if input.SourceKey != "" {
			if _, err = ticketForSourceKey(ctx, tx, input.SourceKey); err == nil {
				return nil
			} else if !errors.Is(err, ErrNotFound) {
				return err
			}
		}
		if ticket.State == StatePRReady {
			otherWorking, err := hasOtherWorkingScheduleTicket(ctx, tx, ticket)
			if err != nil {
				return err
			}
			if otherWorking {
				return ErrStillWorking
			}
		}
		now := s.now()
		if err = insertEntry(ctx, tx, ticketID, input.Kind, input.Author, input.Body, nullableString(input.SourceKey), now); err != nil {
			return err
		}
		if ticket.State == StatePRReady {
			if _, err = tx.ExecContext(ctx, `UPDATE tickets SET state=?,shipping=NULL,reviewed_head_sha='',reviewed_base_sha='',merge_gate_decision='',merge_gate_risk='',merge_gate_reason='',resume_from_step='',resume_checkpoint_run='',updated_at=? WHERE id=?`, StateWorking, stamp(now), ticketID); err != nil {
				return err
			}
		} else {
			if _, err = tx.ExecContext(ctx, `UPDATE tickets SET state=?,shipping=NULL,updated_at=? WHERE id=?`, ticket.State, stamp(now), ticketID); err != nil {
				return err
			}
		}
		ticket, err = loadTicket(ctx, tx, ticketID)
		if err != nil {
			return err
		}
		added = true
		return nil
	})
	if err != nil {
		if isScheduleActiveUniqueViolation(err) {
			return Ticket{}, false, ErrStillWorking
		}
		if input.SourceKey != "" && isSourceKeyUniqueViolation(err) {
			if _, keyErr := ticketForSourceKey(ctx, s.q(), input.SourceKey); keyErr == nil {
				if existing, lookupErr := s.Ticket(ctx, ticketID); lookupErr == nil {
					return existing, false, nil
				}
			}
		}
		return Ticket{}, false, err
	}
	return ticket, added, nil
}

// TicketBySourceKey finds the ticket that a piece of intake went to.
func (s *Store) TicketBySourceKey(ctx context.Context, key string) (Ticket, error) {
	return ticketForSourceKey(ctx, s.q(), key)
}

// TicketFilter picks the tickets a list shows. An empty field matches all.
type TicketFilter struct {
	State string
	// States, when non-empty, matches tickets in any of these states, including
	// "running" and "queued" which distinguish working tickets held by a runner.
	States []string
	Repo   string
	// Repos, when non-empty, matches tickets in any of these repos. It combines
	// with Repo: both set means a ticket may match either. Blank entries are
	// ignored and matching is exact, like Repo.
	Repos []string
	// Source is where the jobs came from, such as web or linear.
	Source string
	// Sort orders results: "" or "created" puts newest created first;
	// "updated" puts most recently updated first.
	Sort string
	// Limit caps one page. Zero uses DefaultTicketLimit.
	Limit int
	// Offset skips the first Offset matching tickets.
	Offset int
}

// TicketCounts counts jobs in each UI quick filter within the current repo and source.
type TicketCounts struct {
	Queued      int `json:"queued"`
	Running     int `json:"running"`
	Waiting     int `json:"waiting"`
	Done        int `json:"done"`
	Failed      int `json:"failed"`
	NeedsPerson int `json:"needs_person"`
	Cancelled   int `json:"cancelled"`
}

// TicketPage is one page of tickets, with the total matching count and
// whether more tickets follow this page.
type TicketPage struct {
	Tickets   []Ticket     `json:"tickets"`
	Total     int          `json:"total"`
	Limit     int          `json:"limit"`
	Offset    int          `json:"offset"`
	HasMore   bool         `json:"has_more"`
	DoneTotal *int         `json:"done_total,omitempty"`
	DoneLimit *int         `json:"done_limit,omitempty"`
	Counts    TicketCounts `json:"counts"`
	Sources   []string     `json:"sources"`
	// Repos lists every repo that has jobs, ignoring the repo filter so a
	// picker can offer repos that are not currently selected.
	Repos []string `json:"repos"`
}

// MaxFilterRepos caps the distinct repos one filter may select, so the
// number of bound SQL arguments stays far below the SQLite and PostgreSQL limits.
const MaxFilterRepos = 100

// FilterRepoCount returns how many distinct, non-blank repos a filter selects.
func FilterRepoCount(filter TicketFilter) int { return len(filterRepos(filter)) }

// filterRepos returns the distinct, non-blank repos a filter selects, in the
// order given, merging the single Repo field with Repos.
func filterRepos(filter TicketFilter) []string {
	repos := make([]string, 0, len(filter.Repos)+1)
	seen := map[string]bool{}
	for _, repo := range append([]string{filter.Repo}, filter.Repos...) {
		repo = strings.TrimSpace(repo)
		if repo == "" || seen[repo] {
			continue
		}
		seen[repo] = true
		repos = append(repos, repo)
	}
	return repos
}

// ticketRepoClause returns an SQL condition and arguments matching any of repos. It
// is always parameterised; an empty list returns an empty condition.
func ticketRepoClause(repos []string) (string, []any) {
	if len(repos) == 0 {
		return "", nil
	}
	args := make([]any, len(repos))
	for i, repo := range repos {
		args[i] = repo
	}
	return "repo IN (" + strings.TrimSuffix(strings.Repeat("?,", len(repos)), ",") + ")", args
}

const runningTicketExpr = `EXISTS(SELECT 1 FROM runs WHERE runs.ticket_id=tickets.id AND runs.status='running')`

func ticketWhere(filter TicketFilter) (string, []any) {
	clauses := []string{}
	args := []any{}
	states := make([]string, 0, len(filter.States)+1)
	if filter.State != "" {
		states = append(states, filter.State)
	}
	states = append(states, filter.States...)
	if len(states) > 0 {
		parts := make([]string, 0, len(states))
		for _, state := range states {
			switch state {
			case "running":
				parts = append(parts, `(state='working' AND `+runningTicketExpr+`)`)
			case "queued":
				parts = append(parts, `(state='working' AND NOT `+runningTicketExpr+`)`)
			default:
				parts = append(parts, `state=?`)
				args = append(args, state)
			}
		}
		clauses = append(clauses, "("+strings.Join(parts, " OR ")+")")
	}
	if clause, repoArgs := ticketRepoClause(filterRepos(filter)); clause != "" {
		clauses = append(clauses, clause)
		args = append(args, repoArgs...)
	}
	if filter.Source != "" {
		clauses = append(clauses, "origin=?")
		args = append(args, filter.Source)
	}
	if len(clauses) == 0 {
		return "1=1", args
	}
	return strings.Join(clauses, " AND "), args
}

func scanTickets(rows *sql.Rows) ([]Ticket, error) {
	found := []Ticket{}
	for rows.Next() {
		ticket, err := scanTicket(rows)
		if err != nil {
			return nil, err
		}
		found = append(found, ticket)
	}
	return found, rows.Err()
}

func ticketSummary(ctx context.Context, q querier, repos []string, source string) (TicketCounts, []string, []string, error) {
	var counts TicketCounts
	repoSQL, repoArgs := ticketRepoClause(repos)
	if repoSQL == "" {
		repoSQL = "1=1"
	}
	rows, err := q.QueryContext(ctx, `SELECT state,`+runningTicketExpr+`,COUNT(*) FROM tickets
  WHERE `+repoSQL+` AND (?='' OR origin=?) GROUP BY 1,2`, append(append([]any{}, repoArgs...), source, source)...)
	if err != nil {
		return counts, nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		var running bool
		var n int
		if err := rows.Scan(&state, &running, &n); err != nil {
			return counts, nil, nil, err
		}
		switch state {
		case StateWorking:
			if running {
				counts.Running += n
			} else {
				counts.Queued += n
			}
		case StateWaiting:
			counts.Waiting += n
			counts.NeedsPerson += n
		case StateVerifying:
			counts.Running += n
		case StatePRReady:
			counts.Done += n
			counts.NeedsPerson += n
		case StateDone:
			counts.Done += n
		case StateCancelled:
			counts.Cancelled += n
		default:
			counts.Failed += n
		}
	}
	if err := rows.Err(); err != nil {
		return counts, nil, nil, err
	}

	sourceRows, err := q.QueryContext(ctx, `SELECT DISTINCT origin FROM tickets WHERE origin<>'' AND `+repoSQL+` ORDER BY origin`, repoArgs...)
	if err != nil {
		return counts, nil, nil, err
	}
	defer sourceRows.Close()
	sources := []string{}
	for sourceRows.Next() {
		var origin string
		if err := sourceRows.Scan(&origin); err != nil {
			return counts, nil, nil, err
		}
		sources = append(sources, origin)
	}
	if err := sourceRows.Err(); err != nil {
		return counts, nil, nil, err
	}

	repoRows, err := q.QueryContext(ctx, `SELECT DISTINCT repo FROM tickets WHERE repo<>'' ORDER BY repo`)
	if err != nil {
		return counts, nil, nil, err
	}
	defer repoRows.Close()
	allRepos := []string{}
	for repoRows.Next() {
		var repo string
		if err := repoRows.Scan(&repo); err != nil {
			return counts, nil, nil, err
		}
		allRepos = append(allRepos, repo)
	}
	return counts, sources, allRepos, repoRows.Err()
}

// ListTicketsPage lists one page of tickets matching the filter, with total
// matching count, filter counts, and available sources.
func (s *Store) ListTicketsPage(ctx context.Context, filter TicketFilter) (TicketPage, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = DefaultTicketLimit
	}
	if limit > MaxTicketLimit {
		limit = MaxTicketLimit
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	orderBy := "created_at DESC, id DESC"
	if filter.Sort == "updated" {
		orderBy = "updated_at DESC, id DESC"
	}

	where, args := ticketWhere(filter)
	var page TicketPage
	err := s.inTxReadOnly(ctx, func(tx querier) error {
		var total int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tickets WHERE `+where, args...).Scan(&total); err != nil {
			return err
		}

		pageArgs := append(append([]any{}, args...), limit, offset)
		rows, err := tx.QueryContext(ctx, `SELECT `+ticketColumns+` FROM tickets WHERE `+where+` ORDER BY `+orderBy+` LIMIT ? OFFSET ?`, pageArgs...)
		if err != nil {
			return err
		}
		found, err := scanTickets(rows)
		rows.Close()
		if err != nil {
			return err
		}

		counts, sources, repos, err := ticketSummary(ctx, tx, filterRepos(filter), filter.Source)
		if err != nil {
			return err
		}
		page = TicketPage{
			Tickets: found,
			Total:   total,
			Limit:   limit,
			Offset:  offset,
			HasMore: offset+len(found) < total,
			Counts:  counts,
			Sources: sources,
			Repos:   repos,
		}
		return nil
	})
	if err != nil {
		return TicketPage{}, err
	}
	return page, nil
}

// ListBoardTickets returns every matching active (queued, running, waiting, verifying, or
// in-review) ticket uncapped, plus at most doneLimit of the most recently
// updated finished tickets.
func (s *Store) ListBoardTickets(ctx context.Context, filter TicketFilter, doneLimit int) (TicketPage, error) {
	if doneLimit <= 0 {
		doneLimit = DefaultBoardDoneLimit
	}
	if doneLimit > MaxTicketLimit {
		doneLimit = MaxTicketLimit
	}

	where, args := ticketWhere(filter)
	var page TicketPage
	err := s.inTxReadOnly(ctx, func(tx querier) error {
		activeRows, err := tx.QueryContext(ctx, `SELECT `+ticketColumns+` FROM tickets WHERE state IN ('working','waiting','needs_you','pr_ready','verifying') AND (`+where+`) ORDER BY created_at ASC, id ASC`, args...)
		if err != nil {
			return err
		}
		active, err := scanTickets(activeRows)
		activeRows.Close()
		if err != nil {
			return err
		}

		var doneTotal int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tickets WHERE state NOT IN ('working','waiting','needs_you','pr_ready','verifying') AND (`+where+`)`, args...).Scan(&doneTotal); err != nil {
			return err
		}

		doneArgs := append(append([]any{}, args...), doneLimit)
		doneRows, err := tx.QueryContext(ctx, `SELECT `+ticketColumns+` FROM tickets WHERE state NOT IN ('working','waiting','needs_you','pr_ready','verifying') AND (`+where+`) ORDER BY updated_at DESC, id DESC LIMIT ?`, doneArgs...)
		if err != nil {
			return err
		}
		done, err := scanTickets(doneRows)
		doneRows.Close()
		if err != nil {
			return err
		}

		counts, sources, repos, err := ticketSummary(ctx, tx, filterRepos(filter), filter.Source)
		if err != nil {
			return err
		}

		combined := make([]Ticket, 0, len(active)+len(done))
		combined = append(combined, active...)
		combined = append(combined, done...)
		page = TicketPage{
			Tickets:   combined,
			Total:     len(active) + doneTotal,
			Limit:     doneLimit,
			Offset:    0,
			HasMore:   doneTotal > len(done),
			DoneTotal: &doneTotal,
			DoneLimit: &doneLimit,
			Counts:    counts,
			Sources:   sources,
			Repos:     repos,
		}
		return nil
	})
	if err != nil {
		return TicketPage{}, err
	}
	return page, nil
}

// ListTickets lists the newest tickets that match the filter, newest first.
func (s *Store) ListTickets(ctx context.Context, filter TicketFilter) ([]Ticket, error) {
	page, err := s.ListTicketsPage(ctx, filter)
	if err != nil {
		return nil, err
	}
	return page.Tickets, nil
}

// LatestMessage returns the newest thing Machinist said on a ticket.
func (s *Store) LatestMessage(ctx context.Context, ticketID string) (string, error) {
	var body string
	err := s.q().QueryRowContext(ctx, `SELECT body FROM ticket_entries WHERE ticket_id=? AND kind=? ORDER BY id DESC LIMIT 1`, ticketID, EntryMessage).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return body, err
}

// LatestTicketBySource returns the newest ticket from a source.
func (s *Store) LatestTicketBySource(ctx context.Context, source string) (Ticket, error) {
	return scanTicket(s.q().QueryRowContext(ctx, `SELECT `+ticketColumns+` FROM tickets WHERE source=? ORDER BY seq DESC, id DESC LIMIT 1`, source))
}

func activeState(state string) bool {
	return state == StateWorking || state == StateWaiting || state == StatePRReady || state == StateVerifying
}

// ApproveGate approves a ticket waiting at a human approval gate, records the
// decision and a human timeline comment (resetting TurnsSinceHuman), and moves
// the ticket back to StateWorking to resume from nextStep using the saved
// checkpoint. It returns ErrNotWaiting when the ticket is not waiting,
// ErrInvalidResumeStep when nextStep is empty, or ErrNoCheckpoint when no
// resumable checkpoint exists.
func (s *Store) ApproveGate(ctx context.Context, ticketID, by, reason, nextStep string) (Ticket, error) {
	nextStep = strings.TrimSpace(nextStep)
	if nextStep == "" {
		return Ticket{}, ErrInvalidResumeStep
	}
	by = strings.TrimSpace(by)
	reason = strings.TrimSpace(reason)

	var updated Ticket
	err := s.inTx(ctx, func(tx querier) error {
		ticket, err := s.loadTicketForUpdate(ctx, tx, ticketID)
		if err != nil {
			return err
		}
		if ticket.State != StateWaiting {
			return ErrNotWaiting
		}
		checkpointRunID, _, err := latestCheckpoint(ctx, tx, ticketID)
		if err != nil {
			return err
		}
		now := s.now()
		comment := "Approved gate."
		if ticket.Gate != nil && ticket.Gate.Step != "" {
			comment = fmt.Sprintf("Approved gate %q.", ticket.Gate.Step)
		}
		if reason != "" {
			if ticket.Gate != nil && ticket.Gate.Step != "" {
				comment = fmt.Sprintf("Approved gate %q: %s", ticket.Gate.Step, reason)
			} else {
				comment = "Approved gate: " + reason
			}
		}
		if err = insertEntry(ctx, tx, ticketID, EntryComment, by, comment, nil, now); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE tickets SET
			state=?,resume_from_step=?,resume_checkpoint_run=?,
			gate_step='',gate_message='',gate_details='',gate_waiting_since=NULL,gate_timeout_at=NULL,
			gate_decided_by=?,gate_decided_at=?,gate_decision=?,gate_reason=?,
			updated_at=? WHERE id=?`,
			StateWorking, nextStep, checkpointRunID,
			by, stamp(now), GateDecisionApproved, reason,
			stamp(now), ticketID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM tracker_reports WHERE ticket_id=? AND kind=?`, ticketID, ReportGate); err != nil {
			return err
		}
		updated, err = loadTicket(ctx, tx, ticketID)
		return err
	})
	return updated, err
}

// DenyGate denies a ticket waiting at a human approval gate, recording the
// decision and transitioning the ticket to StateCancelled.
func (s *Store) DenyGate(ctx context.Context, ticketID, by, reason string) (Ticket, error) {
	by = strings.TrimSpace(by)
	reason = strings.TrimSpace(reason)

	var updated Ticket
	err := s.inTx(ctx, func(tx querier) error {
		ticket, err := s.loadTicketForUpdate(ctx, tx, ticketID)
		if err != nil {
			return err
		}
		if ticket.State != StateWaiting {
			return ErrNotWaiting
		}
		now := s.now()
		message := "Denied."
		if by != "" {
			message = fmt.Sprintf("Denied by %s.", by)
			if reason != "" {
				message = fmt.Sprintf("Denied by %s: %s", by, reason)
			}
		} else if reason != "" {
			message = "Denied: " + reason
		}
		if err = cancelQueuedRuns(ctx, tx, ticketID, now); err != nil {
			return err
		}
		if err = applyTransition(ctx, tx, ticket, Transition{State: StateCancelled, Message: message}, now, true); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE tickets SET gate_decided_by=?,gate_decided_at=?,gate_decision=?,gate_reason=? WHERE id=?`,
			by, stamp(now), GateDecisionDenied, reason, ticketID); err != nil {
			return err
		}
		updated, err = loadTicket(ctx, tx, ticketID)
		return err
	})
	return updated, err
}

// ExpireGates finds waiting tickets whose gate_timeout_at is at or before now
// and atomically transitions each to StateCancelled with gate_decision="timed_out".
func (s *Store) ExpireGates(ctx context.Context, now time.Time) ([]Ticket, error) {
	if now.IsZero() {
		now = s.now()
	}
	rows, err := s.q().QueryContext(ctx, `SELECT id FROM tickets WHERE state=? AND gate_timeout_at IS NOT NULL AND gate_timeout_at<=? ORDER BY gate_timeout_at ASC, id ASC`, StateWaiting, stamp(now))
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}

	var expired []Ticket
	for _, id := range ids {
		var transitioned *Ticket
		err := s.inTx(ctx, func(tx querier) error {
			ticket, err := s.loadTicketForUpdate(ctx, tx, id)
			if errors.Is(err, ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if ticket.State != StateWaiting || ticket.Gate == nil || ticket.Gate.TimeoutAt == nil || ticket.Gate.TimeoutAt.After(now) {
				return nil
			}
			message := "Gate timed out."
			if ticket.Gate.WaitingSince != nil {
				if d := ticket.Gate.TimeoutAt.Sub(*ticket.Gate.WaitingSince); d > 0 {
					message = fmt.Sprintf("Gate timed out after %s.", formatGateDuration(d))
				}
			}
			if err = cancelQueuedRuns(ctx, tx, id, now); err != nil {
				return err
			}
			if err = applyTransition(ctx, tx, ticket, Transition{State: StateCancelled, Message: message}, now, true); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE tickets SET gate_decided_by='',gate_decided_at=?,gate_decision=?,gate_reason='' WHERE id=?`,
				stamp(now), GateDecisionTimedOut, id); err != nil {
				return err
			}
			loaded, err := loadTicket(ctx, tx, id)
			if err != nil {
				return err
			}
			transitioned = &loaded
			return nil
		})
		if err != nil {
			return expired, err
		}
		if transitioned != nil {
			expired = append(expired, *transitioned)
		}
	}
	return expired, nil
}

func formatGateDuration(d time.Duration) string {
	if d < time.Second {
		return d.String()
	}
	d = d.Round(time.Second)
	h := d / time.Hour
	m := (d % time.Hour) / time.Minute
	s := (d % time.Minute) / time.Second
	var b strings.Builder
	if h > 0 {
		fmt.Fprintf(&b, "%dh", h)
	}
	if m > 0 {
		fmt.Fprintf(&b, "%dm", m)
	}
	if s > 0 || b.Len() == 0 {
		fmt.Fprintf(&b, "%ds", s)
	}
	return b.String()
}

// Cancel ends a ticket. A queued run stops here. A running run is marked, and
// told to stop by its next heartbeat. The mark keeps it cancelled even if the
// ticket runs again before then, so its result never lands on the new run.
func (s *Store) Cancel(ctx context.Context, ticketID, by string) (Ticket, error) {
	var ticket Ticket
	err := s.inTx(ctx, func(tx querier) error {
		var err error
		if ticket, err = s.loadTicketForUpdate(ctx, tx, ticketID); err != nil {
			return err
		}
		if !activeState(ticket.State) {
			return ErrTicketEnded
		}
		now := s.now()
		if err = cancelQueuedRuns(ctx, tx, ticketID, now); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE runs SET cancel_requested_at=? WHERE ticket_id=? AND status=? AND cancel_requested_at IS NULL`, stamp(now), ticketID, RunRunning); err != nil {
			return err
		}
		if err = applyTransition(ctx, tx, ticket, Transition{State: StateCancelled, Message: "Cancelled by " + by}, now, true); err != nil {
			return err
		}
		ticket, err = loadTicket(ctx, tx, ticketID)
		return err
	})
	return ticket, err
}

// DeleteTicket permanently removes a ticket and every row belonging to it or
// its runs. It returns ErrNotFound when the ticket does not exist and
// ErrStillWorking when the ticket is still working or has a queued or running
// run.
func (s *Store) DeleteTicket(ctx context.Context, ticketID string) error {
	return s.inTx(ctx, func(tx querier) error {
		ticket, err := s.loadTicketForUpdate(ctx, tx, ticketID)
		if err != nil {
			return err
		}
		if ticket.State == StateWorking || ticket.State == StateWaiting || ticket.State == StateVerifying {
			return ErrStillWorking
		}
		var active int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM runs WHERE ticket_id=? AND status IN (?,?)`, ticketID, RunQueued, RunRunning).Scan(&active); err != nil {
			return err
		}
		if active > 0 {
			return ErrStillWorking
		}
		// Scheduled occurrences use the newest ticket's creation time as their
		// position. Preserve that position when deleting history, in the same
		// transaction, so deleting history cannot rewind the schedule.
		if ticket.Automation() {
			if _, err := tx.ExecContext(ctx, `INSERT INTO source_cursors(source,repo,cursor) VALUES(?,?,?) ON CONFLICT(source,repo) DO UPDATE SET cursor=excluded.cursor WHERE source_cursors.cursor < excluded.cursor`, "schedule", strings.TrimPrefix(ticket.Source, sourceSchedulePrefix), stamp(ticket.CreatedAt)); err != nil {
				return err
			}
		}
		for _, stmt := range []string{
			`DELETE FROM run_activity_events WHERE run IN (SELECT id FROM runs WHERE ticket_id=?)`,
			`DELETE FROM run_progress WHERE run IN (SELECT id FROM runs WHERE ticket_id=?)`,
			`DELETE FROM run_stages WHERE run IN (SELECT id FROM runs WHERE ticket_id=?)`,
			`DELETE FROM run_patches WHERE run IN (SELECT id FROM runs WHERE ticket_id=?)`,
			`DELETE FROM run_checkpoints WHERE run IN (SELECT id FROM runs WHERE ticket_id=?)`,
			`DELETE FROM runs WHERE ticket_id=?`,
			`DELETE FROM ticket_entries WHERE ticket_id=?`,
			`DELETE FROM tracker_reports WHERE ticket_id=?`,
			`DELETE FROM human_touches WHERE ticket_id=?`,
			`DELETE FROM pending_triggers WHERE parent_ticket_id=?`,
			`DELETE FROM run_scorer_snapshots WHERE ticket_id=?`,
			`DELETE FROM scorer_observations WHERE ticket_id=?`,
			`DELETE FROM tickets WHERE id=?`,
		} {
			if _, err = tx.ExecContext(ctx, stmt, ticketID); err != nil {
				return err
			}
		}
		return nil
	})
}

// ErrStillWorking means a ticket has a run going or about to, so it cannot run again yet.
var ErrStillWorking = errors.New("the job is still running")

// Rerun starts a ticket's preset again from the first step, on the same branch.
// It works on any ticket with nothing running: done, failed, cancelled, or with
// its pull request open. A cancelled run that has not stopped yet still counts
// as running. The request is logged as a comment from by, so the
// next run sees it and the lost-runner count starts again.
func (s *Store) Rerun(ctx context.Context, ticketID, by string) (Ticket, error) {
	return s.reply(ctx, ticketID, by, TouchRerun, []Comment{{Body: "Run the job again."}}, "")
}

// RerunFromStep resumes a failed job from fromStep using the checkpoint saved
// by its latest failed run. It returns ErrNoCheckpoint when the latest run has
// no saved checkpoint, or ErrStillWorking when a run is still active.
func (s *Store) RerunFromStep(ctx context.Context, ticketID, by, fromStep string) (Ticket, error) {
	fromStep = strings.TrimSpace(fromStep)
	if fromStep == "" {
		return Ticket{}, ErrInvalidResumeStep
	}
	return s.reply(ctx, ticketID, by, TouchRerun, []Comment{{Body: fmt.Sprintf("Retry from step %s.", fromStep)}}, fromStep)
}

// Comment is one comment to add to a ticket's log. Key, when set, is unique:
// a comment whose key is already stored is never added twice.
type Comment struct {
	Body string
	Key  string
}

// Reply adds comments to an ended ticket and runs it again on the same
// branch. The new run's prompt is the whole log, so it sees them. It returns
// ErrStillWorking while any run of the ticket is queued or running.
func (s *Store) Reply(ctx context.Context, ticketID, by string, comments []Comment) (Ticket, error) {
	return s.reply(ctx, ticketID, by, TouchReply, comments, "")
}

// reply runs a ticket again and records it as one human touch of kind. When
// fromStep is non-empty, the next run resumes from the latest failed run's
// saved checkpoint starting at fromStep.
func (s *Store) reply(ctx context.Context, ticketID, by, kind string, comments []Comment, fromStep string) (Ticket, error) {
	var ticket Ticket
	err := s.inTx(ctx, func(tx querier) error {
		var err error
		if ticket, err = s.loadTicketForUpdate(ctx, tx, ticketID); err != nil {
			return err
		}
		if ticket.State == StateWorking || ticket.State == StateWaiting || ticket.State == StateVerifying {
			return ErrStillWorking
		}
		otherWorking, err := hasOtherWorkingScheduleTicket(ctx, tx, ticket)
		if err != nil {
			return err
		}
		if otherWorking {
			return ErrStillWorking
		}
		otherActiveIssue, err := hasOtherActiveIssueTicket(ctx, tx, ticket)
		if err != nil {
			return err
		}
		if otherActiveIssue {
			return ErrStillWorking
		}
		var active int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM runs WHERE ticket_id=? AND status IN (?,?)`, ticketID, RunQueued, RunRunning).Scan(&active); err != nil {
			return err
		}
		if active > 0 {
			return ErrStillWorking
		}
		checkpointRunID := ""
		if fromStep != "" {
			checkpointRunID, _, err = latestCheckpoint(ctx, tx, ticketID)
			if err != nil {
				return err
			}
		}
		now := s.now()
		for _, comment := range comments {
			var key any
			if comment.Key != "" {
				key = comment.Key
			}
			if err = insertEntry(ctx, tx, ticketID, EntryComment, by, comment.Body, key, now); err != nil {
				return err
			}
		}
		// The new run's pull request is followed afresh, and its tracker is told
		// again that it started and how it ends. A pull request that merged or
		// closed is finished with, so the new run opens and counts its own. An
		// open one stays, so the new run keeps working on it.
		if _, err = tx.ExecContext(ctx, `UPDATE tickets SET state=?,pr_state=NULL,pr_state_at=NULL,shipping=NULL,reviewed_head_sha='',reviewed_base_sha='',merge_gate_decision='',merge_gate_risk='',merge_gate_reason='',steward_retries=0,resume_from_step=?,resume_checkpoint_run=?,gate_step='',gate_message='',gate_details='',gate_waiting_since=NULL,gate_timeout_at=NULL,gate_decided_by='',gate_decided_at=NULL,gate_decision='',gate_reason='',remaining_timeout_ms=NULL,updated_at=? WHERE id=?`, StateWorking, fromStep, checkpointRunID, stamp(now), ticketID); err != nil {
			return err
		}
		if ticket.MergedAt != nil || ticket.PRState == PRMerged || ticket.PRState == PRClosed {
			previousPR := max(ticket.PreviousPRNumber, ticket.PRNumber)
			if _, err = tx.ExecContext(ctx, `UPDATE tickets SET previous_pr_number=?,pr_number=NULL,merged_at=NULL,
 merge_sha=COALESCE((SELECT p.merge_sha FROM pending_triggers p JOIN ticket_entries e ON e.source_key=p.source_key WHERE e.ticket_id=tickets.id AND e.kind='request'),''),
 main_verified_at=NULL,main_ci_url='',pr_opened_at=NULL,first_review_at=NULL,human_reviews=NULL WHERE id=?`, previousPR, ticketID); err != nil {
				return err
			}
			// Drop touches from the finished pull request so the next pull
			// request starts with its own count, just like reviews.
			if _, err = tx.ExecContext(ctx, `DELETE FROM human_touches WHERE ticket_id=?`, ticketID); err != nil {
				return err
			}
			// The tracker was told about the old pull request; it is told about
			// the new one too.
			if _, err = tx.ExecContext(ctx, `DELETE FROM tracker_reports WHERE ticket_id=? AND kind=?`, ticketID, ReportPR); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO human_touches(ticket_id,kind,author,at) VALUES(?,?,?,?)`, ticketID, kind, by, stamp(now)); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM tracker_reports WHERE ticket_id=? AND kind IN (?,?,?,?,?,?,?)`, ticketID, ReportVerifying, ReportStarted, ReportGate, ReportFailed, ReportMerged, ReportClosed, ReportFinished); err != nil {
			return err
		}
		ticket, err = loadTicket(ctx, tx, ticketID)
		return err
	})
	if err != nil && (isScheduleActiveUniqueViolation(err) || isIssueActiveUniqueViolation(err)) {
		return Ticket{}, ErrStillWorking
	}
	return ticket, err
}

func cancelQueuedRuns(ctx context.Context, q querier, ticketID string, now time.Time) error {
	_, err := q.ExecContext(ctx, `UPDATE runs SET status=?,ended_at=? WHERE ticket_id=? AND status=?`, RunCancelled, stamp(now), ticketID, RunQueued)
	return err
}

func (s *Store) queueRun(ctx context.Context, q querier, ticketID, kind, reviewer, harness, resumeFromStep, checkpointRunID string, now time.Time) (string, error) {
	id, err := randomHex(12)
	if err != nil {
		return "", err
	}
	id = "run_" + id
	insertQuery := `INSERT INTO runs(id,ticket_id,kind,reviewer,harness,status,resume_from_step,checkpoint_run_id,queued_at,seq) VALUES(?,?,?,?,?,?,?,?,?,(SELECT COALESCE(MAX(seq),0)+1 FROM runs))`
	if s.dialect == dialectPostgres {
		insertQuery = `INSERT INTO runs(id,ticket_id,kind,reviewer,harness,status,resume_from_step,checkpoint_run_id,queued_at) VALUES(?,?,?,?,?,?,?,?,?)`
	}
	_, err = q.ExecContext(ctx, insertQuery, id, ticketID, kind, reviewer, harness, RunQueued, resumeFromStep, checkpointRunID, stamp(now))
	return id, err
}

func terminalRunStatus(status string) bool {
	return status == RunSucceeded || status == RunFailed || status == RunTimedOut || status == RunWaiting
}

func deleteTicketCheckpoints(ctx context.Context, q querier, ticketID, keepRunID string) error {
	if keepRunID == "" {
		_, err := q.ExecContext(ctx, `DELETE FROM run_checkpoints WHERE run IN (SELECT id FROM runs WHERE ticket_id=?)`, ticketID)
		return err
	}
	_, err := q.ExecContext(ctx, `DELETE FROM run_checkpoints WHERE run IN (SELECT id FROM runs WHERE ticket_id=? AND id<>?)`, ticketID, keepRunID)
	return err
}

func applyTransition(ctx context.Context, q querier, ticket Ticket, transition Transition, now time.Time, clearResume bool) error {
	var shipping any
	if transition.State == StatePRReady {
		shipping = nullableString(transition.Shipping)
	}
	if clearResume || transition.State != StateWorking {
		if _, err := q.ExecContext(ctx, `UPDATE tickets SET state=?,pr_number=COALESCE(?,pr_number),shipping=?,resume_from_step='',resume_checkpoint_run='',updated_at=? WHERE id=?`, transition.State, nullableInt(transition.PRNumber), shipping, stamp(now), ticket.ID); err != nil {
			return err
		}
	} else {
		if _, err := q.ExecContext(ctx, `UPDATE tickets SET state=?,pr_number=COALESCE(?,pr_number),shipping=?,updated_at=? WHERE id=?`, transition.State, nullableInt(transition.PRNumber), shipping, stamp(now), ticket.ID); err != nil {
			return err
		}
	}
	if transition.State == StateWaiting {
		var step, message, details string
		waitingSince := stamp(now)
		var timeoutAt any
		if transition.Gate != nil {
			step = transition.Gate.Step
			message = transition.Gate.Message
			details = transition.Gate.Details
			if transition.Gate.WaitingSince != nil {
				waitingSince = stamp(*transition.Gate.WaitingSince)
			}
			if transition.Gate.TimeoutAt != nil {
				timeoutAt = stamp(*transition.Gate.TimeoutAt)
			}
		}
		if _, err := q.ExecContext(ctx, `UPDATE tickets SET gate_step=?,gate_message=?,gate_details=?,gate_waiting_since=?,gate_timeout_at=?,gate_decided_by='',gate_decided_at=NULL,gate_decision='',gate_reason=? WHERE id=?`,
			step, message, details, waitingSince, timeoutAt, "", ticket.ID); err != nil {
			return err
		}
	} else {
		if ticket.State == StateWaiting {
			if _, err := q.ExecContext(ctx, `UPDATE tickets SET gate_step='',gate_message='',gate_details='',gate_waiting_since=NULL,gate_timeout_at=NULL WHERE id=?`, ticket.ID); err != nil {
				return err
			}
		}
		if clearResume || transition.State != StateWorking {
			if _, err := q.ExecContext(ctx, `UPDATE tickets SET remaining_timeout_ms=NULL WHERE id=?`, ticket.ID); err != nil {
				return err
			}
		}
	}
	if transition.RemainingTimeoutMillis != nil {
		if _, err := q.ExecContext(ctx, `UPDATE tickets SET remaining_timeout_ms=? WHERE id=?`, *transition.RemainingTimeoutMillis, ticket.ID); err != nil {
			return err
		}
	}
	// A job that ends with an open pull request is watched until it merges or
	// closes.
	if transition.State == StatePRReady {
		if _, err := q.ExecContext(ctx, `UPDATE tickets SET pr_state=?,pr_state_at=?,reviewed_head_sha=?,reviewed_base_sha=? WHERE id=?`, PROpen, stamp(now), transition.ReviewedHeadSHA, transition.ReviewedBaseSHA, ticket.ID); err != nil {
			return err
		}
	}
	if transition.PRNumber != 0 {
		opened := now
		if transition.PROpenedAt != nil {
			opened = *transition.PROpenedAt
		}
		if _, err := q.ExecContext(ctx, `UPDATE tickets SET pr_opened_at=COALESCE(pr_opened_at,?) WHERE id=?`, stamp(opened), ticket.ID); err != nil {
			return err
		}
	}
	if transition.MergedAt != nil {
		if err := saveMerge(ctx, q, ticket.ID, transition.MergeEvidence); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `UPDATE tickets SET pr_state=?,pr_state_at=?,merged_at=COALESCE(merged_at,?) WHERE id=?`, PRMerged, stamp(now), stamp(*transition.MergedAt), ticket.ID); err != nil {
			return err
		}
	}
	if err := setReviews(ctx, q, ticket.ID, transition.Reviews); err != nil {
		return err
	}
	if transition.MergeGate != nil {
		if _, err := q.ExecContext(ctx, `UPDATE tickets SET merge_gate_decision=?,merge_gate_risk=?,merge_gate_reason=? WHERE id=?`,
			transition.MergeGate.Decision, transition.MergeGate.Risk, transition.MergeGate.Reason, ticket.ID); err != nil {
			return err
		}
	}
	if transition.Report != "" {
		if err := insertEntry(ctx, q, ticket.ID, EntryReport, ticket.Agent, transition.Report, nil, now); err != nil {
			return err
		}
	}
	// The PR link goes first, so the result stays the newest thing Machinist said.
	if transition.FirstPR != nil && transition.FirstPR.Link != "" {
		if err := insertMessage(ctx, q, ticket, transition.FirstPR.Link, nil, now); err != nil {
			return err
		}
	}
	if transition.Message != "" {
		if err := insertMessage(ctx, q, ticket, transition.Message, nil, now); err != nil {
			return err
		}
	}
	if transition.State == StateDone || transition.State == StateCancelled {
		if err := deleteTicketCheckpoints(ctx, q, ticket.ID, ""); err != nil {
			return err
		}
	}
	if len(transition.Triggers) > 0 {
		if err := insertPendingTriggers(ctx, q, transition.Triggers, now); err != nil {
			return err
		}
	}
	return nil
}

// Apply moves a ticket that is still in the expected state. It returns the
// updated ticket and true if the transition was applied.
func (s *Store) Apply(ctx context.Context, ticketID, from string, transition Transition) (Ticket, bool, error) {
	var updated Ticket
	var applied bool
	err := s.inTx(ctx, func(tx querier) error {
		ticket, err := s.loadTicketForUpdate(ctx, tx, ticketID)
		if err != nil || ticket.State != from {
			return err
		}
		if err = applyTransition(ctx, tx, ticket, transition, s.now(), false); err != nil {
			return err
		}
		updated, err = loadTicket(ctx, tx, ticketID)
		if err != nil {
			return err
		}
		applied = true
		return nil
	})
	if err != nil {
		return Ticket{}, false, err
	}
	return updated, applied, nil
}

// QueuedTickets returns working tickets that do not currently have a running
// agent run (either awaiting QueueRun or already queued).
func (s *Store) QueuedTickets(ctx context.Context) ([]Ticket, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT `+ticketColumns+` FROM tickets WHERE state=? AND NOT EXISTS (SELECT 1 FROM runs WHERE runs.ticket_id=tickets.id AND runs.kind=? AND runs.status=?) ORDER BY seq, id`, StateWorking, RunKindAgent, RunRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTickets(rows)
}

// TicketsAwaitingRun lists working tickets with no queued or running agent run.
func (s *Store) TicketsAwaitingRun(ctx context.Context) ([]Ticket, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT `+ticketColumns+` FROM tickets t WHERE state=? AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.ticket_id=t.id AND r.kind=? AND r.status IN (?,?)) ORDER BY created_at`, StateWorking, RunKindAgent, RunQueued, RunRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tickets := []Ticket{}
	for rows.Next() {
		ticket, err := scanTicket(rows)
		if err != nil {
			return nil, err
		}
		tickets = append(tickets, ticket)
	}
	return tickets, rows.Err()
}

// turnsSinceHuman counts agent runs since the last input entry (human input or
// automatic PR Steward requeue). Input not yet given to a run means none have
// happened since.
func turnsSinceHuman(ctx context.Context, q querier, ticketID string) (int, error) {
	var consumed sql.NullString
	err := q.QueryRowContext(ctx, `SELECT consumed_by_run FROM ticket_entries WHERE ticket_id=? AND kind IN (?,?,?,?) ORDER BY id DESC LIMIT 1`, ticketID, EntryRequest, EntryComment, EntryReview, EntryCI).Scan(&consumed)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil || !consumed.Valid {
		return 0, err
	}
	var count int
	err = q.QueryRowContext(ctx, `SELECT COUNT(*) FROM runs WHERE ticket_id=? AND kind=? AND seq>=(SELECT seq FROM runs WHERE id=?)`, ticketID, RunKindAgent, consumed.String).Scan(&count)
	return count, err
}

// TurnsSinceHuman counts agent runs since the last human input.
func (s *Store) TurnsSinceHuman(ctx context.Context, ticketID string) (int, error) {
	return turnsSinceHuman(ctx, s.q(), ticketID)
}

// LastReport returns the text of the ticket's newest agent report.
func (s *Store) LastReport(ctx context.Context, ticketID string) (string, error) {
	var body string
	err := s.q().QueryRowContext(ctx, `SELECT body FROM ticket_entries WHERE ticket_id=? AND kind=? ORDER BY id DESC LIMIT 1`, ticketID, EntryReport).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return body, err
}

// QueueRun adds an agent run for a working ticket. The state is read in the same
// transaction, so a ticket that was cancelled or merged a moment ago gets no run.
func (s *Store) QueueRun(ctx context.Context, ticketID, harness string) (Run, error) {
	var run Run
	err := s.inTx(ctx, func(tx querier) error {
		ticket, err := s.loadTicketForUpdate(ctx, tx, ticketID)
		if err != nil {
			return err
		}
		if ticket.State != StateWorking {
			return ErrNotWorking
		}
		var resumeFromStep, checkpointRunID string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(resume_from_step,''),COALESCE(resume_checkpoint_run,'') FROM tickets WHERE id=?`, ticketID).Scan(&resumeFromStep, &checkpointRunID); err != nil {
			return err
		}
		id, err := s.queueRun(ctx, tx, ticketID, RunKindAgent, "", harness, resumeFromStep, checkpointRunID, s.now())
		if err != nil {
			return err
		}
		run, err = loadRun(ctx, tx, id)
		return err
	})
	return run, err
}

type claimCandidate struct {
	ID       string
	TicketID string
	Kind     string
	Ticket   Ticket
}

// firstAccepted returns the first queued run whose ticket accept allows, or
// ErrNotFound. When accept is non-nil it joins tickets in the same query to
// avoid N+1 per-candidate ticket lookups.
func firstAccepted(ctx context.Context, q querier, placeholders string, arguments []any, accept func(Ticket) bool) (claimCandidate, error) {
	if accept == nil {
		var candidate claimCandidate
		query := `SELECT id,ticket_id,kind FROM runs WHERE status=? AND kind='agent' AND harness IN (` + placeholders + `) ORDER BY seq ASC, id ASC LIMIT 1`
		if err := q.QueryRowContext(ctx, query, arguments...).Scan(&candidate.ID, &candidate.TicketID, &candidate.Kind); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return claimCandidate{}, ErrNotFound
			}
			return claimCandidate{}, err
		}
		return candidate, nil
	}
	query := `SELECT r.id,r.ticket_id,r.kind,` + ticketColumnsT + ` FROM runs r JOIN tickets t ON t.id=r.ticket_id WHERE r.status=? AND r.kind='agent' AND r.harness IN (` + placeholders + `) ORDER BY r.seq ASC, r.id ASC`
	// Page through the queue, so runs this runner cannot take never hide a
	// run it can behind them.
	for offset := 0; ; offset += claimPage {
		rows, err := q.QueryContext(ctx, query+fmt.Sprintf(" LIMIT %d OFFSET %d", claimPage, offset), arguments...)
		if err != nil {
			return claimCandidate{}, err
		}
		count := 0
		var matched claimCandidate
		found := false
		for rows.Next() {
			count++
			var candidate claimCandidate
			ticket, err := scanTicketWithPrefix(rows, &candidate.ID, &candidate.TicketID, &candidate.Kind)
			if err != nil {
				_ = rows.Close()
				return claimCandidate{}, err
			}
			if !found && accept(ticket) {
				candidate.Ticket = ticket
				matched = candidate
				found = true
				break
			}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return claimCandidate{}, err
		}
		if found {
			return matched, nil
		}
		if count < claimPage {
			return claimCandidate{}, ErrNotFound
		}
	}
}

// claimPage is how many queued runs a claim reads at a time.
var claimPage = 500

const maxClaimRetries = 32

var errClaimContended = errors.New("claim contended")

// ClaimRun gives the oldest queued run for these harnesses whose ticket accept
// allows to a runner, and marks waiting input as read by it. A nil accept
// allows every ticket. It returns nil when no such run is queued.
func (s *Store) ClaimRun(ctx context.Context, runner string, harnesses []string, leaseUntil time.Time, accept func(Ticket) bool) (*Claim, error) {
	if len(harnesses) == 0 {
		return nil, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(harnesses)), ",")
	arguments := []any{RunQueued}
	for _, harness := range harnesses {
		arguments = append(arguments, harness)
	}

	for range maxClaimRetries {
		candidate, err := firstAccepted(ctx, s.q(), placeholders, arguments, accept)
		if errors.Is(err, ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		var claim *Claim
		err = s.inTx(ctx, func(tx querier) error {
			// Global lock order: tickets FOR UPDATE before updating runs.
			before, err := s.loadTicketForUpdate(ctx, tx, candidate.TicketID)
			if errors.Is(err, ErrNotFound) {
				return errClaimContended
			}
			if err != nil {
				return err
			}
			now := s.now()
			res, err := tx.ExecContext(ctx, `UPDATE runs SET status=?,runner=?,lease_expires_at=?,started_at=? WHERE id=? AND status=?`, RunRunning, runner, stamp(leaseUntil), stamp(now), candidate.ID, RunQueued)
			if err != nil {
				return err
			}
			affected, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if affected == 0 {
				return errClaimContended
			}
			// The ticket moves from queued to running, so it has changed.
			if _, err = tx.ExecContext(ctx, `UPDATE tickets SET updated_at=? WHERE id=?`, stamp(now), candidate.TicketID); err != nil {
				return err
			}
			if candidate.Kind == RunKindAgent {
				if _, err = tx.ExecContext(ctx, `UPDATE ticket_entries SET consumed_by_run=? WHERE ticket_id=? AND consumed_by_run IS NULL AND kind IN (?,?,?,?)`, candidate.ID, candidate.TicketID, EntryRequest, EntryComment, EntryReview, EntryCI); err != nil {
					return err
				}
			}
			run, err := loadRun(ctx, tx, candidate.ID)
			if err != nil {
				return err
			}
			ticket, err := loadTicket(ctx, tx, candidate.TicketID)
			if err != nil {
				return err
			}
			entries, err := loadEntries(ctx, tx, candidate.TicketID)
			if err != nil {
				return err
			}
			claim = &Claim{Run: run, Ticket: ticket, Entries: entries, QueuedUpdatedAt: before.UpdatedAt}
			return nil
		})
		if errors.Is(err, errClaimContended) {
			continue
		}
		return claim, err
	}
	return nil, nil
}

// RenewLease extends a running run's lease and reports whether it should stop.
func (s *Store) RenewLease(ctx context.Context, runID string, leaseUntil time.Time) (bool, error) {
	cancel := false
	err := s.inTx(ctx, func(tx querier) error {
		var ticketID string
		if err := tx.QueryRowContext(ctx, `SELECT ticket_id FROM runs WHERE id=?`, runID).Scan(&ticketID); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		// Global lock order: tickets FOR UPDATE -> runs FOR UPDATE.
		ticket, err := s.loadTicketForUpdate(ctx, tx, ticketID)
		if err != nil {
			return err
		}
		run, err := s.loadRunForUpdate(ctx, tx, runID)
		if err != nil {
			return err
		}
		if run.Status != RunRunning {
			return ErrRunNotActive
		}
		cancel = run.CancelRequested || !activeState(ticket.State) || (run.Kind == RunKindAgent && ticket.State != StateWorking)
		_, err = tx.ExecContext(ctx, `UPDATE runs SET lease_expires_at=? WHERE id=?`, stamp(leaseUntil), runID)
		return err
	})
	return cancel, err
}

// ExpireLeases marks running runs whose lease has passed as interrupted.
func (s *Store) ExpireLeases(ctx context.Context) (int64, error) {
	now := stamp(s.now())
	result, err := s.q().ExecContext(ctx, `UPDATE runs SET status=?,ended_at=? WHERE status=? AND lease_expires_at<=?`, RunInterrupted, now, RunRunning, now)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// CompleteRun records a run's end. For an agent run on a working ticket, decide
// picks the next state. Input that arrived during the run returns a ticket with
// an open pull request to working. It returns the updated ticket and true when
// a transition was applied.
func (s *Store) CompleteRun(ctx context.Context, completion RunCompletion, decide func(Ticket, string) Transition) (Ticket, bool, error) {
	var updated Ticket
	var transitioned bool
	err := s.inTx(ctx, func(tx querier) error {
		var ticketID string
		if err := tx.QueryRowContext(ctx, `SELECT ticket_id FROM runs WHERE id=?`, completion.RunID).Scan(&ticketID); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		// Global lock order: tickets FOR UPDATE -> runs FOR UPDATE.
		ticket, err := s.loadTicketForUpdate(ctx, tx, ticketID)
		if err != nil {
			return err
		}
		run, err := s.loadRunForUpdate(ctx, tx, completion.RunID)
		if err != nil {
			return err
		}
		if run.Status != RunRunning {
			return ErrRunNotActive
		}
		status := completion.Status
		if run.CancelRequested {
			// Someone cancelled this run. Whatever it reports, it never moves
			// the ticket, which may already be running again.
			status = RunCancelled
		}
		isTurn := run.Kind == RunKindAgent && ticket.State == StateWorking && !run.CancelRequested
		if isTurn && status == RunCancelled {
			// Nobody cancelled this ticket, so its runner stopped. Treat it like a lost lease.
			status = RunInterrupted
		}
		var report any
		if completion.Report != nil {
			body, err := json.Marshal(completion.Report)
			if err != nil {
				return err
			}
			report = string(body)
		}
		now := s.now()
		res, err := tx.ExecContext(ctx, `UPDATE runs SET status=?,tokens=?,cost=?,report=?,failed_step=?,ended_at=? WHERE id=? AND status=?`, status, completion.Tokens, completion.Cost, report, completion.FailedStep, stamp(now), run.ID, RunRunning)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return ErrRunNotActive
		}
		if len(completion.Patch) > 0 {
			if _, err = tx.ExecContext(ctx, `INSERT INTO run_patches(run,body) VALUES(?,?)`, run.ID, completion.Patch); err != nil {
				return err
			}
		}
		if completion.Checkpoint != nil && !run.CancelRequested {
			controlJSON := ""
			if len(completion.Checkpoint.ControlFiles) > 0 {
				body, err := json.Marshal(completion.Checkpoint.ControlFiles)
				if err != nil {
					return err
				}
				controlJSON = string(body)
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO run_checkpoints(run,failed_step,head_sha,base_ref,base_sha,patch,worktree,control_files) VALUES(?,?,?,?,?,?,?,?)`,
				run.ID, completion.Checkpoint.FailedStep, completion.Checkpoint.HeadSHA, completion.Checkpoint.BaseRef, completion.Checkpoint.BaseSHA, completion.Checkpoint.Patch, completion.Checkpoint.Worktree, controlJSON); err != nil {
				return err
			}
		}
		for position, stage := range completion.Stages {
			agents := ""
			if len(stage.Agents) > 0 {
				body, err := json.Marshal(stage.Agents)
				if err != nil {
					return err
				}
				agents = string(body)
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO run_stages(run,position,name,kind,state,outcome,tokens,cost,cost_unknown,duration_millis,error,agents) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
				run.ID, position, stage.Name, stage.Kind, stage.State, stage.Outcome, stage.Tokens, stage.Cost, boolToInt(stage.CostUnknown), stage.DurationMillis, stage.Error, agents); err != nil {
				return err
			}
		}
		if !isTurn {
			return nil
		}
		transition := decide(ticket, status)
		if transition.State == StatePRReady {
			var waiting int
			if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM ticket_entries WHERE ticket_id=? AND consumed_by_run IS NULL AND kind IN (?,?,?,?)`, ticket.ID, EntryRequest, EntryComment, EntryReview, EntryCI).Scan(&waiting); err != nil {
				return err
			}
			if waiting > 0 {
				transition.State = StateWorking
				transition.MergeGate = nil
			}
		}
		if err = applyTransition(ctx, tx, ticket, transition, now, terminalRunStatus(status)); err != nil {
			return err
		}
		if transition.State != StateDone && transition.State != StateCancelled {
			if (status == RunWaiting && transition.State == StateWaiting) ||
				((status == RunFailed || status == RunTimedOut) && transition.State == StateFailed) {
				if err = deleteTicketCheckpoints(ctx, tx, ticket.ID, run.ID); err != nil {
					return err
				}
			} else if terminalRunStatus(status) || transition.State != StateWorking {
				if err = deleteTicketCheckpoints(ctx, tx, ticket.ID, ""); err != nil {
					return err
				}
			}
		}
		updated, err = loadTicket(ctx, tx, ticket.ID)
		if err != nil {
			return err
		}
		transitioned = true
		return nil
	})
	if err != nil {
		return Ticket{}, false, err
	}
	return updated, transitioned, nil
}

// IngestRunEvents stores a run's activity in order and returns the highest
// stored sequence. Repeats of stored events are accepted.
func (s *Store) IngestRunEvents(ctx context.Context, runID string, events []json.RawMessage) (int64, error) {
	if len(events) > protocol.MaxRunEventBatch {
		return 0, errors.New("event batch too large")
	}
	var cursor int64
	err := s.inTx(ctx, func(tx querier) error {
		run, err := s.loadRunForUpdate(ctx, tx, runID)
		if err != nil {
			return err
		}
		if run.Status != RunRunning {
			return ErrRunNotActive
		}
		if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(sequence),0) FROM run_activity_events WHERE run=?`, runID).Scan(&cursor); err != nil {
			return err
		}
		now, err := loadProgress(ctx, tx, runID)
		if err != nil {
			return err
		}
		startCursor := cursor
		type pendingEvent struct {
			sequence  int64
			body      string
			eventType string
		}
		pending := make([]pendingEvent, 0, len(events))
		for _, raw := range events {
			var event protocol.RunEvent
			if len(raw) > 128<<10 || json.Unmarshal(raw, &event) != nil || event.Sequence < 1 || event.Type == "" {
				return errors.New("invalid run event")
			}
			if event.Sequence <= cursor {
				var previous string
				if event.Sequence > startCursor {
					previous = pending[event.Sequence-startCursor-1].body
				} else if err = tx.QueryRowContext(ctx, `SELECT body FROM run_activity_events WHERE run=? AND sequence=?`, runID, event.Sequence).Scan(&previous); err != nil {
					return err
				}
				var left, right any
				if err := json.Unmarshal([]byte(previous), &left); err != nil {
					return fmt.Errorf("stored event sequence %d invalid JSON: %w", event.Sequence, err)
				}
				if err := json.Unmarshal(raw, &right); err != nil {
					return errors.New("invalid run event")
				}
				a, err := json.Marshal(left)
				if err != nil {
					return fmt.Errorf("normalize stored event %d: %w", event.Sequence, err)
				}
				b, err := json.Marshal(right)
				if err != nil {
					return errors.New("invalid run event")
				}
				if !bytes.Equal(a, b) {
					return errors.New("event sequence payload conflict")
				}
				continue
			}
			if event.Sequence != cursor+1 {
				return fmt.Errorf("event sequence gap after %d", cursor)
			}
			pending = append(pending, pendingEvent{sequence: event.Sequence, body: string(raw), eventType: event.Type})
			cursor = event.Sequence
			now.note(event)
		}
		if len(pending) > 0 {
			var sb strings.Builder
			sb.WriteString(`INSERT INTO run_activity_events(run,sequence,body,event_type) VALUES `)
			args := make([]any, 0, len(pending)*4)
			for i, ev := range pending {
				if i > 0 {
					sb.WriteByte(',')
				}
				sb.WriteString(`(?,?,?,?)`)
				args = append(args, runID, ev.sequence, ev.body, ev.eventType)
			}
			if _, err = tx.ExecContext(ctx, sb.String(), args...); err != nil {
				return err
			}
		}
		return saveProgress(ctx, tx, runID, now)
	})
	return cursor, err
}

// RunEvents returns one page of a run's activity after a cursor.
func (s *Store) RunEvents(ctx context.Context, runID string, after int64) (protocol.RunEventPage, error) {
	page := protocol.RunEventPage{Cursor: after, Events: []json.RawMessage{}}
	rows, err := s.q().QueryContext(ctx, `SELECT sequence,body FROM run_activity_events WHERE run=? AND sequence>? ORDER BY sequence LIMIT 128`, runID, after)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var body string
		if err = rows.Scan(&page.Cursor, &body); err != nil {
			return page, err
		}
		page.Events = append(page.Events, json.RawMessage(body))
	}
	return page, rows.Err()
}

// ActiveTicketFor finds the active ticket on an issue or PR number.
func (s *Store) ActiveTicketFor(ctx context.Context, repo string, number int) (Ticket, error) {
	return scanTicket(s.q().QueryRowContext(ctx, `SELECT `+ticketColumns+` FROM tickets WHERE repo=? AND (issue_number=? OR pr_number=?) AND state IN ('working','waiting','needs_you','pr_ready','verifying') ORDER BY created_at DESC LIMIT 1`, repo, number, number))
}

// Cursor returns a source's stored position. The bool is false on first use.
func (s *Store) Cursor(ctx context.Context, source, repo string) (time.Time, bool, error) {
	var value string
	err := s.q().QueryRowContext(ctx, `SELECT cursor FROM source_cursors WHERE source=? AND repo=?`, source, repo).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	return parsed, err == nil, err
}

// SetCursor stores a source's position.
func (s *Store) SetCursor(ctx context.Context, source, repo string, value time.Time) error {
	_, err := s.q().ExecContext(ctx, `INSERT INTO source_cursors(source,repo,cursor) VALUES(?,?,?) ON CONFLICT(source,repo) DO UPDATE SET cursor=excluded.cursor`, source, repo, stamp(value))
	return err
}

// Outbound is one message waiting to be posted.
type Outbound struct {
	EntryID int64
	Repo    string
	Number  int
	Body    string
}

// UnpostedMessages lists messages to post on GitHub, oldest first. Only jobs
// that came from an issue post comments to GitHub.
func (s *Store) UnpostedMessages(ctx context.Context) ([]Outbound, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT e.id,t.repo,t.issue_number,e.body FROM ticket_entries e JOIN tickets t ON t.id=e.ticket_id WHERE e.kind=? AND e.posted_at IS NULL AND t.issue_number IS NOT NULL ORDER BY e.id`, EntryMessage)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := []Outbound{}
	for rows.Next() {
		var message Outbound
		if err := rows.Scan(&message.EntryID, &message.Repo, &message.Number, &message.Body); err != nil {
			return nil, err
		}
		messages = append(messages, message)
	}
	return messages, rows.Err()
}

// MarkPosted records that a message reached GitHub.
func (s *Store) MarkPosted(ctx context.Context, entryID int64) error {
	_, err := s.q().ExecContext(ctx, `UPDATE ticket_entries SET posted_at=? WHERE id=?`, stamp(s.now()), entryID)
	return err
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// The roles a token can have. A runner token polls for runs and reports on
// its own. An operator token is for people: the web app, the API and the CLI.
// A token from before roles has RoleAll and can do both.
const (
	RoleAll      = ""
	RoleOperator = "operator"
	RoleRunner   = "runner"
)

// The scopes an operator token can be limited to. ScopeAll (empty) keeps full
// operator access, including sign-in, settings and token management. ScopeRead
// can read jobs, automations and output. ScopeSubmit adds job submission and
// cancellation. ScopeRun also permits gate decisions, reruns and automation edits.
const (
	ScopeAll    = ""
	ScopeRead   = "read"
	ScopeSubmit = "submit"
	ScopeRun    = "run"
)

// ValidTokenScope includes full operator access (the empty scope).
func ValidTokenScope(scope string) bool {
	switch scope {
	case ScopeAll, ScopeRead, ScopeSubmit, ScopeRun:
		return true
	default:
		return false
	}
}

// Allows reports whether a token with this role may act as want.
func Allows(role, want string) bool { return role == RoleAll || role == want }

// AllowsScope reports whether a token with role and scope may perform an
// operator action requiring wantScope.
func AllowsScope(role, scope, wantScope string) bool {
	if !Allows(role, RoleOperator) {
		return false
	}
	if scope == ScopeAll {
		return true
	}
	switch wantScope {
	case ScopeRead:
		return scope == ScopeRead || scope == ScopeSubmit || scope == ScopeRun
	case ScopeSubmit:
		return scope == ScopeSubmit || scope == ScopeRun
	case ScopeRun:
		return scope == ScopeRun
	default:
		return false
	}
}

// TokenPrefix starts every new API token so a person can recognise it in a
// config file or clipboard. tokenPrefixDisplayLength keeps TokenPrefix plus
// four hex characters (16 bits of the 256-bit secret) so rows can be matched
// to tokens without weakening them.
const (
	TokenPrefix              = "mch_"
	tokenPrefixDisplayLength = len(TokenPrefix) + 4
)

func newToken() (token, prefix string, err error) {
	secret, err := randomHex(32)
	if err != nil {
		return "", "", err
	}
	token = TokenPrefix + secret
	return token, token[:tokenPrefixDisplayLength], nil
}

// CreateToken stores a new token with a role and full scope, returning its
// only plaintext copy.
func (s *Store) CreateToken(ctx context.Context, name, role string) (string, error) {
	return s.CreateScopedToken(ctx, name, role, ScopeAll)
}

// CreateScopedToken stores a new token with a role and optional scope,
// returning its only plaintext copy.
func (s *Store) CreateScopedToken(ctx context.Context, name, role, scope string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("token name is required")
	}
	if strings.Contains(name, "/") {
		return "", errors.New("token name cannot contain /")
	}
	switch role {
	case RoleAll, RoleOperator, RoleRunner:
	default:
		return "", fmt.Errorf("unknown token role %q", role)
	}
	if !ValidTokenScope(scope) {
		return "", fmt.Errorf("unknown token scope %q; must be read, submit or run", scope)
	}
	if scope != ScopeAll && role != RoleOperator {
		return "", fmt.Errorf("scope %q can only be set on an operator token", scope)
	}
	id, err := randomHex(8)
	if err != nil {
		return "", err
	}
	token, prefix, err := newToken()
	if err != nil {
		return "", err
	}
	err = s.inTx(ctx, func(tx querier) error {
		var taken int
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tokens WHERE name=? AND revoked_at IS NULL`, name).Scan(&taken)
		if err != nil {
			return err
		}
		if taken > 0 {
			return ErrTokenExists
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO tokens(id,name,token_hash,created_at,role,prefix,scope) VALUES(?,?,?,?,?,?,?)`, id, name, hashToken(token), stamp(s.now()), role, prefix, scope)
		return err
	})
	if err != nil {
		if isUniqueViolation(err) {
			return "", ErrTokenExists
		}
		return "", err
	}
	return token, nil
}

// RegenerateToken atomically revokes an active token and creates a new one
// with the same name, role and scope, returning its only plaintext copy.
func (s *Store) RegenerateToken(ctx context.Context, name string) (string, error) {
	token, _, err := s.RegenerateTokenWithID(ctx, name)
	return token, err
}

// RegenerateTokenWithID atomically revokes an active token (and any browser
// sessions backed by it) and creates a new one with the same name, role and
// scope, returning its plaintext copy and new token ID.
func (s *Store) RegenerateTokenWithID(ctx context.Context, name string) (string, string, error) {
	id, err := randomHex(8)
	if err != nil {
		return "", "", err
	}
	token, prefix, err := newToken()
	if err != nil {
		return "", "", err
	}
	err = s.inTx(ctx, func(tx querier) error {
		var oldID, role, scope string
		err := tx.QueryRowContext(ctx, `SELECT id,role,scope FROM tokens WHERE name=? AND revoked_at IS NULL`+s.forUpdate(), name).Scan(&oldID, &role, &scope)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		now := stamp(s.now())
		if _, err := tx.ExecContext(ctx, `UPDATE tokens SET revoked_at=? WHERE id=? AND revoked_at IS NULL`, now, oldID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE sessions SET revoked_at=? WHERE token_id=? AND revoked_at IS NULL`, now, oldID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM runners WHERE name=?`, name); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO tokens(id,name,token_hash,created_at,role,prefix,scope) VALUES(?,?,?,?,?,?,?)`, id, name, hashToken(token), now, role, prefix, scope)
		return err
	})
	if err != nil {
		return "", "", err
	}
	return token, id, nil
}

// TokenInfo describes a token without revealing it.
type TokenInfo struct {
	Name       string
	Role       string
	Scope      string
	Prefix     string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
}

// ListTokens returns every token, oldest first.
func (s *Store) ListTokens(ctx context.Context) ([]TokenInfo, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT name,role,scope,prefix,created_at,last_used_at,revoked_at FROM tokens ORDER BY created_at,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tokens := []TokenInfo{}
	for rows.Next() {
		var info TokenInfo
		var created string
		var used, revoked sql.NullString
		if err := rows.Scan(&info.Name, &info.Role, &info.Scope, &info.Prefix, &created, &used, &revoked); err != nil {
			return nil, err
		}
		info.CreatedAt = parseTimeOrZero(created)
		info.LastUsedAt, info.RevokedAt = parseTime(used), parseTime(revoked)
		tokens = append(tokens, info)
	}
	return tokens, rows.Err()
}

// RevokeToken ends an active token. Its sign-ins end with it, and a runner
// that used it leaves the fleet.
func (s *Store) RevokeToken(ctx context.Context, name string) error {
	return s.inTx(ctx, func(tx querier) error {
		var id string
		err := tx.QueryRowContext(ctx, `SELECT id FROM tokens WHERE name=? AND revoked_at IS NULL`+s.forUpdate(), name).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		now := stamp(s.now())
		if _, err := tx.ExecContext(ctx, `UPDATE tokens SET revoked_at=? WHERE id=? AND revoked_at IS NULL`, now, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE sessions SET revoked_at=? WHERE token_id=? AND revoked_at IS NULL`, now, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM runners WHERE name=?`, name)
		return err
	})
}

// DeleteToken removes a token record completely. Short-lived CLI commands such
// as machinist reload use it to clean up one-shot tokens without cluttering
// machinist token list.
func (s *Store) DeleteToken(ctx context.Context, name string) error {
	return s.inTx(ctx, func(tx querier) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE token_id IN (SELECT id FROM tokens WHERE name=?)`, name); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM tokens WHERE name=?`, name)
		return err
	})
}

// HasActiveRoleAllToken reports whether any active pre-role (RoleAll) token exists.
func (s *Store) HasActiveRoleAllToken(ctx context.Context) (bool, error) {
	var found bool
	err := s.q().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tokens WHERE role=? AND revoked_at IS NULL)`, RoleAll).Scan(&found)
	return found, err
}

// tokenUseInterval is how stale last_used_at may get before a request
// records a new use. Every authenticated request calls Authenticate, so writing
// each time would turn the web UI's polling and runner heartbeats into
// writes that compete with run event ingestion.
const tokenUseInterval = time.Minute

// TokenAuth is the identity and permissions of an authenticated token.
type TokenAuth struct {
	ID    string
	Name  string
	Role  string
	Scope string
}

// Authenticate returns the ID, name, role and scope of a valid token and
// records its use, at most once per tokenUseInterval.
func (s *Store) Authenticate(ctx context.Context, token string) (TokenAuth, error) {
	now := s.now()
	hash := hashToken(token)
	// Stamps are fixed-width UTC, so they compare as strings.
	cutoff := stamp(now.Add(-tokenUseInterval))
	var auth TokenAuth
	var stale bool
	err := s.q().QueryRowContext(ctx, `SELECT id,name,role,scope,(last_used_at IS NULL OR last_used_at<?) FROM tokens WHERE token_hash=? AND revoked_at IS NULL`, cutoff, hash).Scan(&auth.ID, &auth.Name, &auth.Role, &auth.Scope, &stale)
	if errors.Is(err, sql.ErrNoRows) {
		return TokenAuth{}, ErrNotFound
	}
	if err != nil || !stale {
		return auth, err
	}
	// The guard repeats the staleness check so that concurrent requests
	// write once between them.
	_, err = s.q().ExecContext(ctx, `UPDATE tokens SET last_used_at=? WHERE token_hash=? AND revoked_at IS NULL AND (last_used_at IS NULL OR last_used_at<?)`, stamp(now), hash, cutoff)
	return auth, err
}

// TokenName returns the name and role of a valid token and records its use,
// at most once per tokenUseInterval.
func (s *Store) TokenName(ctx context.Context, token string) (name, role string, err error) {
	auth, err := s.Authenticate(ctx, token)
	return auth.Name, auth.Role, err
}

// addColumns adds columns that a database from an older Machinist lacks.
func addColumns(db *sql.DB, table string, columns ...string) error {
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		have[name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, column := range columns {
		name, _, _ := strings.Cut(column, " ")
		if have[name] {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column); err != nil {
			return err
		}
	}
	return nil
}

// CursorKeys lists the work still tracked by per-item cursors, oldest first.
func (s *Store) CursorKeys(ctx context.Context, source string) ([]string, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT repo FROM source_cursors WHERE source=? ORDER BY cursor,repo`, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func (s *Store) DeleteCursor(ctx context.Context, source, key string) error {
	_, err := s.q().ExecContext(ctx, `DELETE FROM source_cursors WHERE source=? AND repo=?`, source, key)
	return err
}
