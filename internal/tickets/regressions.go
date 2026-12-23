package tickets

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/config"
)

// Keep ownership after closure, pauses and definition changes. One outstanding
// incident per repository includes the gap between POST and learning its number.
var regressionSchema = []string{
	`CREATE TABLE IF NOT EXISTS workstream_regressions (
 marker TEXT PRIMARY KEY, name TEXT NOT NULL REFERENCES workstreams(name), repo TEXT NOT NULL,
 actor TEXT NOT NULL, failed TEXT NOT NULL, number INTEGER NOT NULL, status TEXT NOT NULL,
 updated TEXT NOT NULL, data TEXT NOT NULL, UNIQUE(repo,failed))`,
	`CREATE UNIQUE INDEX IF NOT EXISTS active_regression ON workstream_regressions(repo) WHERE status <> 'closed'`,
	`CREATE UNIQUE INDEX IF NOT EXISTS owned_regression ON workstream_regressions(repo,number) WHERE number>0`,
}

type Proof struct {
	Branch   string   `json:"branch"`
	SHA      string   `json:"sha"`
	Runs     [2]int64 `json:"runs"`
	Attempts [2]int   `json:"attempts"`
}

type Regression struct {
	Marker   string                  `json:"marker"`
	Actor    string                  `json:"actor"`
	Check    config.RegressionPolicy `json:"check"`
	Failed   Proof                   `json:"failed"`
	Verified *Proof                  `json:"verified,omitempty"`
	Number   int                     `json:"number,omitempty"`
	Status   string                  `json:"status"`
	Updated  time.Time               `json:"updated"`
}

func (s *Store) Regressions(ctx context.Context, w config.Workstream) ([]Regression, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT data FROM workstream_regressions WHERE name=? ORDER BY CASE WHEN status='closed' THEN 1 ELSE 0 END, updated DESC LIMIT 50`, w.Name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var incidents []Regression
	for rows.Next() {
		var raw string
		var r Regression
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			return nil, err
		}
		incidents = append(incidents, r)
	}
	return incidents, rows.Err()
}

// ManagedRegression gates tracker side effects before routing and comments.
// While filing, defer assignments from the same bot (or an unknown author).
func (s *Store) ManagedRegression(ctx context.Context, repo string, number int, author string) (bool, error) {
	return managedRegression(ctx, s.q(), repo, number, author)
}

func managedRegression(ctx context.Context, q querier, repo string, number int, author string) (bool, error) {
	var found int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM workstream_regressions WHERE repo=? AND (number=? OR (number=0 AND (?='' OR lower(actor)=?))) LIMIT 1`, strings.ToLower(repo), number, author, strings.ToLower(author)).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// RecordRegression atomically fences the active scan, records intent or
// confirmation and advances the event sequence. Never hold SQL locks over HTTP.
func (s *Store) RecordRegression(ctx context.Context, w config.Workstream, claim string, r Regression, next string) (Regression, error) {
	if w.Mode != "maintain" || !w.Regression.Valid() || claim == "" || r.Actor == "" {
		return r, ErrStreamChanged
	}
	prev := r.Status
	switch prev + "->" + next {
	case "->filing":
		if !w.Regression.File || r.Number != 0 || r.Failed.SHA == "" {
			return r, ErrStreamChanged
		}
		marker, err := randomHex(16)
		if err != nil {
			return r, err
		}
		r.Marker = marker
		r.Check = w.Regression
	case "filing->open":
		if r.Number <= 0 {
			return r, ErrStreamChanged
		}
	case "open->closing":
		check := r.Check
		check.File, check.Close = w.Regression.File, w.Regression.Close
		if !check.Close || check != w.Regression || r.Verified == nil || r.Verified.Branch != r.Failed.Branch || r.Verified.SHA == r.Failed.SHA {
			return r, ErrStreamChanged
		}
	case "open->held", "closing->held", "closing->closed":
	default:
		return r, ErrStreamChanged
	}
	r.Status = next
	r.Updated = s.now()
	raw, err := json.Marshal(r)
	if err != nil {
		return r, err
	}
	repo := strings.ToLower(w.Repo)
	err = s.inTx(ctx, func(q querier) error {
		result, err := q.ExecContext(ctx, `UPDATE workstreams SET sequence=sequence+1 WHERE name=? AND revision=? AND claim=? AND paused=0 AND expires>?`, w.Name, w.Revision(), claim, stamp(s.now()))
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return ErrStreamChanged
		}
		if prev == "" {
			result, err = q.ExecContext(ctx, `INSERT INTO workstream_regressions(marker,name,repo,actor,failed,number,status,updated,data) VALUES(?,?,?,?,?,0,?,?,?) ON CONFLICT DO NOTHING`, r.Marker, w.Name, repo, r.Actor, r.Failed.SHA, next, stamp(r.Updated), string(raw))
		} else {
			result, err = q.ExecContext(ctx, `UPDATE workstream_regressions SET data=?,number=?,status=?,updated=? WHERE marker=? AND name=? AND repo=? AND status=? AND (number=0 OR number=?)`, string(raw), r.Number, next, stamp(r.Updated), r.Marker, w.Name, repo, prev, r.Number)
		}
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return ErrStreamChanged
		}
		return streamEvent(ctx, q, w, StreamEvent{Kind: "regression_" + next, At: r.Updated, Regression: &r})
	})
	return r, err
}
