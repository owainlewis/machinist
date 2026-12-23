package tickets

import (
	"context"
	"time"

	"github.com/owainlewis/machinist/internal/config"
)

// GitHub issues and PRs share the same number space. Number zero records
// the last successful sample of the default branch.
var qualitySchema = []string{`CREATE TABLE IF NOT EXISTS workstream_quality (
 name TEXT NOT NULL REFERENCES workstreams(name), number INTEGER NOT NULL,
 result TEXT NOT NULL, checked TEXT NOT NULL, evidence TEXT NOT NULL,
 PRIMARY KEY(name,number))`}

const qualityLookback = 90 * 24 * time.Hour
const ClosureWindow = 30 * 24 * time.Hour

type Quality struct {
	Pending     []int      `json:"pending,omitempty"`
	Unavailable []int      `json:"unavailable,omitempty"`
	Stable      []int      `json:"stable,omitempty"`
	Reopened    []int      `json:"reopened,omitempty"`
	Reverts     []Revert   `json:"reverts,omitempty"`
	Merges      int        `json:"merges"`
	Sampled     *time.Time `json:"sampled,omitempty"`
}
type Revert struct {
	Number int    `json:"number"`
	SHA    string `json:"sha"`
}

type QualityPlan struct {
	AsOf time.Time
	Quality
	// Only the next few mature closures are checked on this scan.
	Due    []Regression
	Landed map[string]int
}

// Use confirmation time to select the cohort. An unreadable event timeline
// never qualifies a closure for the denominator. Retry gaps in oldest-first
// order so one very busy issue cannot monopolize every scan.
func (s *Store) QualityPlan(ctx context.Context, w config.Workstream) (QualityPlan, error) {
	var p QualityPlan
	now := s.now()
	p.AsOf = now
	start := stamp(now.Add(-qualityLookback))
	rows, err := s.q().QueryContext(ctx, `SELECT r.number,r.actor,r.updated,COALESCE(q.result,'') FROM workstream_regressions r
 LEFT JOIN workstream_quality q ON q.name=r.name AND q.number=r.number
 WHERE r.name=? AND r.updated>=? AND r.status='closed'
 ORDER BY COALESCE(q.checked,''),r.updated,r.number`, w.Name, start)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var r Regression
		var updated, result string
		if err := rows.Scan(&r.Number, &r.Actor, &updated, &result); err != nil {
			return p, err
		}
		r.Updated = parseTimeOrZero(updated)
		switch {
		case r.Updated.Add(ClosureWindow).After(now):
			p.Pending = append(p.Pending, r.Number)
		case result == "stable":
			p.Stable = append(p.Stable, r.Number)
		case result == "reopened":
			p.Reopened = append(p.Reopened, r.Number)
		default:
			p.Unavailable = append(p.Unavailable, r.Number)
			if len(p.Due) < 3 {
				p.Due = append(p.Due, r)
			}
		}
	}
	if err = rows.Err(); err != nil {
		return p, err
	}
	p.Landed = map[string]int{}
	rows, err = s.q().QueryContext(ctx, `SELECT DISTINCT d.number,d.landed,COALESCE(q.evidence,'') FROM workstream_delivery d
 LEFT JOIN workstream_quality q ON q.name=d.name AND q.number=d.number AND q.result='revert'
 WHERE d.name=? AND d.confirmed>=? AND d.action='merge' AND d.result IN ('merged','approved_merge') AND d.landed<>''
 ORDER BY d.number,d.landed`, w.Name, start)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	last := 0
	for rows.Next() {
		var number int
		var landed, evidence string
		if err = rows.Scan(&number, &landed, &evidence); err != nil {
			return p, err
		}
		if number == last {
			continue
		}
		last = number
		p.Merges++
		if evidence != "" {
			p.Reverts = append(p.Reverts, Revert{number, evidence})
		} else {
			p.Landed[landed] = number
		}
	}
	if err = rows.Err(); err != nil {
		return p, err
	}
	if p.Merges > 0 {
		var sample string
		err = s.q().QueryRowContext(ctx, `SELECT COALESCE(MAX(checked),'') FROM workstream_quality WHERE name=? AND number=0`, w.Name).Scan(&sample)
		if err != nil {
			return p, err
		}
		if sample != "" {
			v := parseTimeOrZero(sample)
			p.Sampled = &v
		}
	}
	return p, nil
}

func (s *Store) RecordClosureQuality(ctx context.Context, w config.Workstream, claim string, number int, result string) error {
	return s.recordQuality(ctx, s.q(), w, claim, number, result, "")
}

func (s *Store) RecordRevertSample(ctx context.Context, w config.Workstream, claim string, found []Revert) error {
	return s.inTx(ctx, func(q querier) error {
		for _, r := range found {
			if err := s.recordQuality(ctx, q, w, claim, r.Number, "revert", r.SHA); err != nil {
				return err
			}
		}
		return s.recordQuality(ctx, q, w, claim, 0, "sample", "")
	})
}
func (s *Store) recordQuality(ctx context.Context, q querier, w config.Workstream, claim string, number int, result, evidence string) error {
	if claim == "" || w.Mode != "maintain" {
		return ErrStreamChanged
	}
	now := stamp(s.now())
	r, err := q.ExecContext(ctx, `INSERT INTO workstream_quality(name,number,result,checked,evidence)
 SELECT name,?,?,?,? FROM workstreams WHERE name=? AND revision=? AND paused=0 AND claim=? AND expires>?
 ON CONFLICT(name,number) DO UPDATE SET result=excluded.result,checked=excluded.checked,evidence=excluded.evidence`, number, result, now, evidence, w.Name, w.Revision(), claim, now)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrStreamChanged
	}
	return nil
}
