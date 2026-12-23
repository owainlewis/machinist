package tickets

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/ghclient"
)

var workstreamSchema = []string{
	`CREATE TABLE IF NOT EXISTS workstreams (
 name TEXT PRIMARY KEY, repo TEXT NOT NULL, revision TEXT NOT NULL, paused INTEGER NOT NULL DEFAULT 1,
 next_due TEXT NOT NULL DEFAULT '', last_success TEXT NOT NULL DEFAULT '', last_error TEXT NOT NULL DEFAULT '',
 claim TEXT NOT NULL DEFAULT '', expires TEXT NOT NULL DEFAULT '', snapshot TEXT NOT NULL DEFAULT '[]',
 prs INTEGER NOT NULL DEFAULT 0, issues INTEGER NOT NULL DEFAULT 0, sequence BIGINT NOT NULL DEFAULT 0)`,
	`CREATE TABLE IF NOT EXISTS workstream_history (
 name TEXT NOT NULL REFERENCES workstreams(name), sequence BIGINT NOT NULL, event TEXT NOT NULL,
 PRIMARY KEY(name, sequence))`,
}

var ErrStreamChanged = errors.New("workstream changed, paused, or busy")

type Observation struct {
	ghclient.QueueItem
	Decision string `json:"decision"`
}
type StreamEvent struct {
	Completion *CompletionEvidence `json:"completion,omitempty"`
	Delivery   *Delivery           `json:"delivery,omitempty"`
	Regression *Regression         `json:"regression,omitempty"`
	At         time.Time           `json:"at"`
	Kind       string              `json:"kind"`
	Revision   string              `json:"revision"`
	Objective  string              `json:"objective,omitempty"`
	Error      string              `json:"error,omitempty"`
	Changed    []Observation       `json:"changed,omitempty"`
	Removed    []int               `json:"removed,omitempty"`
	Unchanged  int                 `json:"unchanged,omitempty"`
}
type Workstream struct {
	Completion     *CompletionEvidence  `json:"completion,omitempty"`
	Quality        *Quality             `json:"quality,omitempty"`
	Outcomes       *MonthlyOutcomes     `json:"outcomes,omitempty"`
	Regressions    []Regression         `json:"regressions,omitempty"`
	Sequence       int64                `json:"sequence"`
	Investigations []Investigation      `json:"investigations,omitempty"`
	Totals         *InvestigationTotals `json:"totals,omitempty"`
	config.Workstream
	RevisionID  string        `json:"revision"`
	Paused      bool          `json:"paused"`
	Queued      bool          `json:"queued"`
	Scanning    bool          `json:"scanning"`
	Stale       bool          `json:"stale"`
	NextDue     *time.Time    `json:"next_due,omitempty"`
	LastSuccess *time.Time    `json:"last_success,omitempty"`
	LastError   string        `json:"last_error,omitempty"`
	PRs         int           `json:"open_prs"`
	Issues      int           `json:"open_issues"`
	Items       []Observation `json:"items,omitempty"`
	History     []StreamEvent `json:"history,omitempty"`
}

func streamEvent(ctx context.Context, q querier, w config.Workstream, e StreamEvent) error {
	e.Revision = w.Revision()
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO workstream_history(name,sequence,event) SELECT name,sequence,? FROM workstreams WHERE name=?`, string(b), w.Name)
	return err
}

// ConfigureWorkstreams binds each stable name to a single repository. Only
// explicit admin acknowledgement activates a new or changed definition.
func (s *Store) ConfigureWorkstreams(ctx context.Context, defs []config.Workstream) error {
	return s.inTx(ctx, func(q querier) error {
		// Retire missing definitions, including when the last one is removed.
		// Clearing their revision fences old claims and prevents a removed
		// definition from silently resuming when restored.
		rows, err := q.QueryContext(ctx, "SELECT name,revision FROM workstreams WHERE revision<>'' ORDER BY name")
		if err != nil {
			return err
		}
		removed := map[string]string{}
		for rows.Next() {
			var name, revision string
			if err := rows.Scan(&name, &revision); err != nil {
				rows.Close()
				return err
			}
			removed[name] = revision
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, w := range defs {
			delete(removed, w.Name)
			result, err := q.ExecContext(ctx, `INSERT INTO workstreams(name,repo,revision) VALUES(?,?,?)
   ON CONFLICT(name) DO UPDATE SET revision=excluded.revision, paused=1,last_success='',claim='',expires='',next_due='',sequence=workstreams.sequence+1
   WHERE workstreams.repo=excluded.repo AND workstreams.revision<>excluded.revision`, w.Name, w.Repo, w.Revision())
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if n == 0 {
				var repo string
				if err := q.QueryRowContext(ctx, "SELECT repo FROM workstreams WHERE name=?", w.Name).Scan(&repo); err != nil {
					return err
				}
				if repo != w.Repo {
					return fmt.Errorf("workstreams.%s: cannot change repository", w.Name)
				}
				continue
			}
			if err := s.cancelSuperseded(ctx, q, w.Name, nil); err != nil {
				return err
			}
			if w.Delivery.Enabled() {
				if _, err := q.ExecContext(ctx, `INSERT INTO delivery_repositories(repo,name) VALUES(?,?) ON CONFLICT(repo) DO NOTHING`, strings.ToLower(w.Repo), w.Name); err != nil {
					return err
				}
			}
			if err := streamEvent(ctx, q, w, StreamEvent{Kind: "configured", At: s.now(), Objective: w.Objective}); err != nil {
				return err
			}
		}
		for name, revision := range removed {
			if _, err := q.ExecContext(ctx, "UPDATE workstreams SET revision='', paused=1, claim='',expires='',next_due='' WHERE name=? AND revision=?", name, revision); err != nil {
				return err
			}
			if err := s.cancelSuperseded(ctx, q, name, nil); err != nil {
				return err
			}
		}
		return validateOwners(ctx, q, defs)
	})
}

// ControlWorkstream invalidates outstanding claims on pause. A manual check
// advances the next due time and is coalesced by the same scheduler.
func (s *Store) ControlWorkstream(ctx context.Context, w config.Workstream, action string, sequence int64) error {
	now := s.now()
	var query string
	var args []any
	switch action {
	case "dismiss-filing":
		query = "sequence=sequence+1 WHERE paused=1"
	case "pause":
		query = "paused=1,claim='',expires='',next_due='',sequence=sequence+1 WHERE paused=0"
	case "resume":
		query = "paused=0,next_due=?,sequence=sequence+1 WHERE paused=1"
		args = []any{stamp(now)}
		if w.Finite() {
			query += " AND NOT EXISTS(SELECT 1 FROM workstream_completions WHERE name=? AND revision=?)"
			args = append(args, w.Name, w.Revision())
		}
	case "scan":
		query = "next_due=?,sequence=sequence+1 WHERE paused=0 AND expires<=? AND next_due>?"
		args = []any{stamp(now), stamp(now), stamp(now)}
	default:
		return ErrStreamChanged
	}
	return s.inTx(ctx, func(q querier) error {
		result, err := q.ExecContext(ctx, "UPDATE workstreams SET "+query+" AND name=? AND revision=? AND sequence=?", append(args, w.Name, w.Revision(), sequence)...)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrStreamChanged
		}
		if action == "dismiss-filing" {
			return dismissFiling(ctx, q, w, now)
		}
		if action == "pause" {
			if err := s.cancelSuperseded(ctx, q, w.Name, nil); err != nil {
				return err
			}
		}
		return streamEvent(ctx, q, w, StreamEvent{Kind: action, At: now})
	})
}

const ScanTimeout = 3 * time.Minute

func (s *Store) ClaimScan(ctx context.Context, w config.Workstream) (string, error) {
	now := s.now()
	token, err := randomHex(16)
	if err != nil {
		return "", err
	}
	result, err := s.q().ExecContext(ctx, `UPDATE workstreams SET claim=?,expires=? WHERE name=? AND revision=? AND paused=0 AND next_due<=? AND expires<=?`, token, stamp(now.Add(ScanTimeout)), w.Name, w.Revision(), stamp(now), stamp(now))
	if err != nil {
		return "", err
	}
	n, err := result.RowsAffected()
	if n == 0 || err != nil {
		return "", err
	}
	return token, nil
}

func recommendation(item ghclient.QueueItem) string {
	switch {
	case item.Kind == "issue":
		return "Check for duplicates and reproduce"
	case item.Draft:
		return "Wait for a ready pull request"
	case item.Checks == "FAILURE" || item.Checks == "ERROR":
		return "Investigate failing checks"
	case item.Checks == "PENDING" || item.Checks == "EXPECTED":
		return "Wait for checks"
	default:
		return "Review changes and required checks"
	}
}

func reconcile(previous []Observation, items []ghclient.QueueItem, e *StreamEvent) []Observation {
	known := make(map[int]Observation, len(previous))
	for _, old := range previous {
		known[old.Number] = old
	}
	next := make([]Observation, 0, len(items))
	for _, item := range items {
		item.UpdatedAt = item.UpdatedAt.UTC()
		current := Observation{QueueItem: item, Decision: recommendation(item)}
		next = append(next, current)
		if known[item.Number] == current {
			e.Unchanged++
		} else {
			e.Changed = append(e.Changed, current)
		}
		delete(known, item.Number)
	}
	for _, old := range previous {
		if _, ok := known[old.Number]; ok {
			e.Removed = append(e.Removed, old.Number)
		}
	}
	return next
}

// FinishScan fences stale leaders and commits the complete snapshot and its
// decision log together. Failed observations never retire previous items.
func (s *Store) FinishScan(ctx context.Context, w config.Workstream, claim string, items []ghclient.QueueItem, failure string) error {
	return s.FinishObservation(ctx, w, claim, items, failure, nil)
}

func (s *Store) FinishObservation(ctx context.Context, w config.Workstream, claim string, items []ghclient.QueueItem, failure string, acceptance *Proof) error {
	if claim == "" {
		return ErrStreamChanged
	}
	return s.inTx(ctx, func(q querier) error {
		now := s.now()
		e := StreamEvent{At: now, Kind: "observed"}
		retry := w.Every
		if failure != "" {
			e.Kind = "incomplete"
			e.Error = failure
			retry = min(retry, 15*time.Minute)
		}
		var raw string
		err := q.QueryRowContext(ctx, `UPDATE workstreams SET claim='', expires='', sequence=sequence+1, next_due=?, last_error=?
   WHERE name=? AND revision=? AND claim=? AND paused=0 AND expires>? RETURNING snapshot`, stamp(now.Add(retry)), failure, w.Name, w.Revision(), claim, stamp(now)).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrStreamChanged
		}
		if err != nil {
			return err
		}
		if failure == "" {
			var previous []Observation
			if err = json.Unmarshal([]byte(raw), &previous); err != nil {
				return err
			}
			observed := reconcile(previous, items, &e)
			if w.Investigator != "" {
				if err := s.cancelSuperseded(ctx, q, w.Name, observed); err != nil {
					return err
				}
				if _, err := q.ExecContext(ctx, "INSERT INTO workstream_backlogs(name) VALUES(?) ON CONFLICT(name) DO NOTHING", w.Name); err != nil {
					return err
				}
			}
			snapshot, err := json.Marshal(observed)
			if err != nil {
				return err
			}
			prs := 0
			for _, item := range items {
				if item.Kind == "pr" {
					prs++
				}
			}
			if _, err = q.ExecContext(ctx, "UPDATE workstreams SET snapshot=?,last_success=?,prs=?,issues=? WHERE name=?", string(snapshot), stamp(now), prs, len(items)-prs, w.Name); err != nil {
				return err
			}
		}
		if failure == "" && acceptance != nil {
			if err := s.finishObjective(ctx, q, w, &e, *acceptance); err != nil {
				return err
			}
		}
		return streamEvent(ctx, q, w, e)
	})
}

func (s *Store) Workstream(ctx context.Context, w config.Workstream, detail bool) (Workstream, error) {
	view := Workstream{Workstream: w, RevisionID: w.Revision()}
	var snapshot string
	var paused int
	var sequence int64
	var next, last, expiry sql.NullString
	err := s.q().QueryRowContext(ctx, `SELECT paused,next_due,last_success,last_error,expires,CASE WHEN ? THEN snapshot ELSE '[]' END,sequence,prs,issues
 FROM workstreams WHERE name=? AND revision=?`, detail, w.Name, w.Revision()).Scan(&paused, &next, &last, &view.LastError, &expiry, &snapshot, &sequence, &view.PRs, &view.Issues)
	if err != nil {
		return view, err
	}
	view.Sequence = sequence
	view.Paused = paused != 0
	view.NextDue, view.LastSuccess = parseTime(next), parseTime(last)
	now := s.now()
	view.Scanning = parseTimeOrZero(expiry.String).After(now)
	view.Queued = !view.Paused && !view.Scanning && view.NextDue != nil && !view.NextDue.After(now)
	view.Stale = view.LastError != "" || view.LastSuccess == nil || now.After(view.LastSuccess.Add(w.Every+ScanTimeout))
	if w.Finite() {
		if err = s.readCompletion(ctx, &view, detail, &snapshot); err != nil {
			return view, err
		}
	}
	if err = json.Unmarshal([]byte(snapshot), &view.Items); err != nil {
		return view, err
	}
	if w.Investigator != "" {
		if err := s.readInvestigations(ctx, &view, detail); err != nil {
			return view, err
		}
	}
	if !detail {
		view.Items = nil
		return view, nil
	}
	if p, err := s.QualityPlan(ctx, w); err != nil {
		return view, err
	} else if p.Merges+len(p.Pending)+len(p.Unavailable)+len(p.Stable)+len(p.Reopened) > 0 {
		view.Quality = &p.Quality
	}
	view.Outcomes, err = s.monthlyOutcomes(ctx, w, now)
	if err != nil {
		return view, err
	}
	view.Regressions, err = s.Regressions(ctx, w)
	if err != nil {
		return view, err
	}
	rows, err := s.q().QueryContext(ctx, "SELECT event FROM workstream_history WHERE name=? AND sequence<=? ORDER BY sequence DESC LIMIT 50", w.Name, sequence)
	if err != nil {
		return view, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		var event StreamEvent
		if err := rows.Scan(&raw); err != nil {
			return view, err
		}
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			return view, err
		}
		view.History = append(view.History, event)
	}
	return view, rows.Err()
}

// ValidateBindings is safe on standby processes. Only the active scheduler
// reconciles definitions with the durable state.
func (s *Store) ValidateBindings(ctx context.Context, defs []config.Workstream) error {
	for _, w := range defs {
		var repo string
		err := s.q().QueryRowContext(ctx, "SELECT repo FROM workstreams WHERE name=?", w.Name).Scan(&repo)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if repo != w.Repo {
			return fmt.Errorf("workstreams.%s: cannot change repository", w.Name)
		}
	}
	return validateOwners(ctx, s.q(), defs)
}

// CheckScan fences subsequent pages even when another replica receives pause.
func (s *Store) CheckScan(ctx context.Context, w config.Workstream, claim string) error {
	var valid int
	err := s.q().QueryRowContext(ctx, "SELECT 1 FROM workstreams WHERE name=? AND revision=? AND paused=0 AND claim=? AND expires>?", w.Name, w.Revision(), claim, stamp(s.now())).Scan(&valid)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrStreamChanged
	}
	return err
}
