package tickets

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

const (
	// ScorerQueued means the evaluation is eligible and waiting for a runner.
	ScorerQueued = "queued"
	// ScorerRunning means a runner has claimed and is executing the scorer.
	ScorerRunning = "running"
	// ScorerScored means the scorer produced a valid structured verdict.
	ScorerScored = "scored"
	// ScorerSkipped means required pinned evidence was missing, stale, or ambiguous
	// so the scorer harness was never called.
	ScorerSkipped = "skipped"
	// ScorerUnavailable means the scorer failed, timed out, was cancelled, lost its
	// lease, or returned invalid/malformed output. Distinct from a low score.
	ScorerUnavailable = "unavailable"
)

// RunScorerSnapshot freezes a pipeline's opted-in scorer definition and exact
// rubric bytes for a parent run before live reloads can alter the factory.
type RunScorerSnapshot struct {
	RunID        string    `json:"run_id"`
	TicketID     string    `json:"ticket_id"`
	ScorerID     string    `json:"scorer_id"`
	ScorerName   string    `json:"scorer_name"`
	Harness      string    `json:"harness"`
	Model        string    `json:"model,omitempty"`
	SamplingRate int       `json:"sampling_rate"`
	PassingScore int       `json:"passing_score"`
	RubricRaw    string    `json:"rubric_raw"`
	RubricDigest string    `json:"rubric_digest"`
	CreatedAt    time.Time `json:"created_at"`
}

// ScorerObservation is one post-completion scorer evaluation persisted
// separately from its parent job and run status.
type ScorerObservation struct {
	ID              string     `json:"id"`
	TicketID        string     `json:"ticket_id"`
	ParentRunID     string     `json:"run_id"`
	ScorerID        string     `json:"scorer_id"`
	ScorerName      string     `json:"scorer_name,omitempty"`
	Status          string     `json:"status"`
	CommitSHA       string     `json:"commit_sha,omitempty"`
	RubricRevision  string     `json:"rubric_revision,omitempty"`
	Harness         string     `json:"harness,omitempty"`
	Model           string     `json:"model,omitempty"`
	Runner          string     `json:"runner,omitempty"`
	Label           string     `json:"label,omitempty"`
	Score           *int       `json:"score,omitempty"`
	PassingScore    *int       `json:"passing_score,omitempty"`
	Passed          *bool      `json:"passed,omitempty"`
	Reason          string     `json:"reason,omitempty"`
	Error           string     `json:"error,omitempty"`
	DurationMillis  int64      `json:"duration_millis,omitempty"`
	Tokens          *int64     `json:"tokens,omitempty"`
	Cost            *float64   `json:"cost,omitempty"`
	CostUnknown     bool       `json:"cost_unknown,omitempty"`
	CancelRequested bool       `json:"-"`
	QueuedAt        time.Time  `json:"queued_at"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
	EndedAt         *time.Time `json:"ended_at,omitempty"`
}

// NewScorerObservation describes a scorer evaluation to enqueue idempotently
// for a (ParentRunID, ScorerID) pair.
type NewScorerObservation struct {
	TicketID       string
	ParentRunID    string
	ScorerID       string
	ScorerName     string
	Status         string // ScorerQueued (default) or ScorerSkipped
	CommitSHA      string
	RubricRevision string
	Harness        string
	Model          string
	PassingScore   *int
	Error          string
}

// ScorerCompletion records the terminal result of a running scorer evaluation.
type ScorerCompletion struct {
	ID             string
	Status         string // ScorerScored, ScorerSkipped, or ScorerUnavailable
	Model          string
	Label          string
	Score          *int
	PassingScore   *int
	Passed         *bool
	Reason         string
	Error          string
	DurationMillis int64
	Tokens         *int64
	Cost           *float64
	CostUnknown    bool
}

const scorerObservationColumns = `id,ticket_id,parent_run_id,scorer_id,scorer_name,status,commit_sha,rubric_revision,harness,model,runner,label,score,passing_score,passed,reason,error,duration_millis,tokens,cost,cost_unknown,cancel_requested_at,queued_at,started_at,ended_at`

func scanScorerObservation(row scanner) (ScorerObservation, error) {
	var (
		obs         ScorerObservation
		score       sql.NullInt64
		passing     sql.NullInt64
		passed      sql.NullInt64
		tokens      sql.NullInt64
		cost        sql.NullFloat64
		costUnknown int
		cancelAt    sql.NullString
		queuedAt    string
		startedAt   sql.NullString
		endedAt     sql.NullString
	)
	err := row.Scan(
		&obs.ID,
		&obs.TicketID,
		&obs.ParentRunID,
		&obs.ScorerID,
		&obs.ScorerName,
		&obs.Status,
		&obs.CommitSHA,
		&obs.RubricRevision,
		&obs.Harness,
		&obs.Model,
		&obs.Runner,
		&obs.Label,
		&score,
		&passing,
		&passed,
		&obs.Reason,
		&obs.Error,
		&obs.DurationMillis,
		&tokens,
		&cost,
		&costUnknown,
		&cancelAt,
		&queuedAt,
		&startedAt,
		&endedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ScorerObservation{}, ErrNotFound
	}
	if err != nil {
		return ScorerObservation{}, err
	}
	if score.Valid {
		v := int(score.Int64)
		obs.Score = &v
	}
	if passing.Valid {
		v := int(passing.Int64)
		obs.PassingScore = &v
	}
	if passed.Valid {
		v := passed.Int64 != 0
		obs.Passed = &v
	}
	if tokens.Valid {
		v := tokens.Int64
		obs.Tokens = &v
	}
	if cost.Valid {
		v := cost.Float64
		obs.Cost = &v
	}
	obs.CostUnknown = costUnknown != 0
	obs.CancelRequested = cancelAt.Valid
	if parsed := parseTime(sql.NullString{String: queuedAt, Valid: queuedAt != ""}); parsed != nil {
		obs.QueuedAt = *parsed
	}
	obs.StartedAt = parseTime(startedAt)
	obs.EndedAt = parseTime(endedAt)
	return obs, nil
}

// SaveScorerSnapshot durably freezes a run's opted-in scorer definition.
// Repeated calls for the same RunID are ignored so frozen rubrics are immutable.
func (s *Store) SaveScorerSnapshot(ctx context.Context, snap RunScorerSnapshot) error {
	now := snap.CreatedAt
	if now.IsZero() {
		now = s.now()
	}
	_, err := s.q().ExecContext(ctx,
		`INSERT INTO run_scorer_snapshots(run_id,ticket_id,scorer_id,scorer_name,harness,model,sampling_rate,passing_score,rubric_raw,rubric_digest,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT (run_id) DO NOTHING`,
		snap.RunID,
		snap.TicketID,
		snap.ScorerID,
		snap.ScorerName,
		snap.Harness,
		snap.Model,
		snap.SamplingRate,
		snap.PassingScore,
		snap.RubricRaw,
		snap.RubricDigest,
		stamp(now),
	)
	return err
}

// ScorerSnapshot loads the frozen scorer snapshot for a parent run, or returns
// ErrNotFound when scoring was not opted in for that run.
func (s *Store) ScorerSnapshot(ctx context.Context, runID string) (RunScorerSnapshot, error) {
	var snap RunScorerSnapshot
	var createdAt string
	err := s.q().QueryRowContext(ctx,
		`SELECT run_id,ticket_id,scorer_id,scorer_name,harness,model,sampling_rate,passing_score,rubric_raw,rubric_digest,created_at FROM run_scorer_snapshots WHERE run_id=?`,
		runID,
	).Scan(
		&snap.RunID,
		&snap.TicketID,
		&snap.ScorerID,
		&snap.ScorerName,
		&snap.Harness,
		&snap.Model,
		&snap.SamplingRate,
		&snap.PassingScore,
		&snap.RubricRaw,
		&snap.RubricDigest,
		&createdAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return RunScorerSnapshot{}, ErrNotFound
	}
	if err != nil {
		return RunScorerSnapshot{}, err
	}
	if parsed := parseTime(sql.NullString{String: createdAt, Valid: createdAt != ""}); parsed != nil {
		snap.CreatedAt = *parsed
	}
	return snap, nil
}

// EnqueueScorerObservation inserts a scorer observation idempotently for
// (ParentRunID, ScorerID). It returns (obs, true, nil) when inserted, or
// (existing, false, nil) on duplicate delivery.
func (s *Store) EnqueueScorerObservation(ctx context.Context, req NewScorerObservation) (ScorerObservation, bool, error) {
	idSuffix, err := randomHex(12)
	if err != nil {
		return ScorerObservation{}, false, err
	}
	id := "run_" + idSuffix
	status := req.Status
	if status == "" {
		status = ScorerQueued
	}
	now := s.now()
	var endedAt any
	if status != ScorerQueued && status != ScorerRunning {
		endedAt = stamp(now)
	}
	var passingScore any
	if req.PassingScore != nil {
		passingScore = *req.PassingScore
	}
	var (
		obs     ScorerObservation
		created bool
	)
	err = s.inTx(ctx, func(tx querier) error {
		insertQuery := `INSERT INTO scorer_observations(id,ticket_id,parent_run_id,scorer_id,scorer_name,status,commit_sha,rubric_revision,harness,model,passing_score,error,queued_at,ended_at,seq) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,(SELECT COALESCE(MAX(seq),0)+1 FROM scorer_observations)) ON CONFLICT (parent_run_id, scorer_id) DO NOTHING`
		if s.dialect == dialectPostgres {
			insertQuery = `INSERT INTO scorer_observations(id,ticket_id,parent_run_id,scorer_id,scorer_name,status,commit_sha,rubric_revision,harness,model,passing_score,error,queued_at,ended_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT (parent_run_id, scorer_id) DO NOTHING`
		}
		res, err := tx.ExecContext(ctx, insertQuery,
			id,
			req.TicketID,
			req.ParentRunID,
			req.ScorerID,
			req.ScorerName,
			status,
			req.CommitSHA,
			req.RubricRevision,
			req.Harness,
			req.Model,
			passingScore,
			req.Error,
			stamp(now),
			endedAt,
		)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		created = affected > 0
		obs, err = scanScorerObservation(tx.QueryRowContext(ctx,
			`SELECT `+scorerObservationColumns+` FROM scorer_observations WHERE parent_run_id=? AND scorer_id=?`,
			req.ParentRunID, req.ScorerID,
		))
		return err
	})
	return obs, created, err
}

// ScorerObservation loads one scorer observation by its evaluation run ID.
func (s *Store) ScorerObservation(ctx context.Context, id string) (ScorerObservation, error) {
	return scanScorerObservation(s.q().QueryRowContext(ctx,
		`SELECT `+scorerObservationColumns+` FROM scorer_observations WHERE id=?`,
		id,
	))
}

// ScorerObservationsForTicket lists scorer observations for a job, oldest first.
func (s *Store) ScorerObservationsForTicket(ctx context.Context, ticketID string) ([]ScorerObservation, error) {
	rows, err := s.q().QueryContext(ctx,
		`SELECT `+scorerObservationColumns+` FROM scorer_observations WHERE ticket_id=? ORDER BY seq ASC, id ASC`,
		ticketID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []ScorerObservation
	for rows.Next() {
		obs, err := scanScorerObservation(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, obs)
	}
	return list, rows.Err()
}

// ScorerObservationsForRun lists scorer observations for a specific parent run.
func (s *Store) ScorerObservationsForRun(ctx context.Context, parentRunID string) ([]ScorerObservation, error) {
	rows, err := s.q().QueryContext(ctx,
		`SELECT `+scorerObservationColumns+` FROM scorer_observations WHERE parent_run_id=? ORDER BY seq ASC, id ASC`,
		parentRunID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []ScorerObservation
	for rows.Next() {
		obs, err := scanScorerObservation(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, obs)
	}
	return list, rows.Err()
}

// ClaimScorerRun claims the oldest queued scorer observation whose harness this
// runner can execute without touching tickets, runs, ticket_entries, or
// pending_triggers. It returns nil when no matching observation is queued.
func (s *Store) ClaimScorerRun(ctx context.Context, runner string, harnesses []string, probed bool, leaseUntil time.Time) (*ScorerObservation, error) {
	if probed && len(harnesses) == 0 {
		return nil, nil
	}
	for range maxClaimRetries {
		var candidateID string
		var query string
		var args []any
		if probed {
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(harnesses)), ",")
			query = `SELECT id FROM scorer_observations WHERE status=? AND harness IN (` + placeholders + `) ORDER BY seq ASC, id ASC LIMIT 1`
			args = make([]any, 0, len(harnesses)+1)
			args = append(args, ScorerQueued)
			for _, h := range harnesses {
				args = append(args, h)
			}
		} else {
			query = `SELECT id FROM scorer_observations WHERE status=? ORDER BY seq ASC, id ASC LIMIT 1`
			args = []any{ScorerQueued}
		}
		err := s.q().QueryRowContext(ctx, query, args...).Scan(&candidateID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		var claimed *ScorerObservation
		err = s.inTx(ctx, func(tx querier) error {
			now := s.now()
			res, err := tx.ExecContext(ctx,
				`UPDATE scorer_observations SET status=?,runner=?,lease_expires_at=?,started_at=? WHERE id=? AND status=?`,
				ScorerRunning, runner, stamp(leaseUntil), stamp(now), candidateID, ScorerQueued,
			)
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
			obs, err := scanScorerObservation(tx.QueryRowContext(ctx,
				`SELECT `+scorerObservationColumns+` FROM scorer_observations WHERE id=?`,
				candidateID,
			))
			if err != nil {
				return err
			}
			claimed = &obs
			return nil
		})
		if errors.Is(err, errClaimContended) {
			continue
		}
		return claimed, err
	}
	return nil, nil
}

// RenewScorerLease extends a running scorer observation's lease and reports
// whether the runner should stop it (because cancellation was requested or its
// parent job was deleted).
func (s *Store) RenewScorerLease(ctx context.Context, id string, leaseUntil time.Time) (bool, error) {
	var cancel bool
	err := s.inTx(ctx, func(tx querier) error {
		obs, err := scanScorerObservation(tx.QueryRowContext(ctx,
			`SELECT `+scorerObservationColumns+` FROM scorer_observations WHERE id=?`+s.forUpdate(),
			id,
		))
		if err != nil {
			return err
		}
		if obs.Status != ScorerRunning {
			return ErrRunNotActive
		}
		var parentExists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tickets WHERE id=?`, obs.TicketID).Scan(&parentExists); err != nil {
			return err
		}
		cancel = obs.CancelRequested || parentExists == 0
		_, err = tx.ExecContext(ctx, `UPDATE scorer_observations SET lease_expires_at=? WHERE id=?`, stamp(leaseUntil), id)
		return err
	})
	return cancel, err
}

// ExpireScorerLeases marks running scorer observations whose lease has expired
// as unavailable with no automatic retries.
func (s *Store) ExpireScorerLeases(ctx context.Context) (int64, error) {
	now := stamp(s.now())
	res, err := s.q().ExecContext(ctx,
		`UPDATE scorer_observations SET status=?,error=?,ended_at=? WHERE status=? AND lease_expires_at<=?`,
		ScorerUnavailable, "scorer runner lease expired", now, ScorerRunning, now,
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// CancelScorerObservation stops a queued scorer observation immediately or
// requests cancellation of a running one so its next heartbeat stops it.
func (s *Store) CancelScorerObservation(ctx context.Context, id string) (ScorerObservation, error) {
	var updated ScorerObservation
	err := s.inTx(ctx, func(tx querier) error {
		obs, err := scanScorerObservation(tx.QueryRowContext(ctx,
			`SELECT `+scorerObservationColumns+` FROM scorer_observations WHERE id=?`+s.forUpdate(),
			id,
		))
		if err != nil {
			return err
		}
		now := stamp(s.now())
		switch obs.Status {
		case ScorerQueued:
			if _, err := tx.ExecContext(ctx,
				`UPDATE scorer_observations SET status=?,error=?,cancel_requested_at=?,ended_at=? WHERE id=? AND status=?`,
				ScorerUnavailable, "scorer run cancelled", now, now, id, ScorerQueued,
			); err != nil {
				return err
			}
		case ScorerRunning:
			if _, err := tx.ExecContext(ctx,
				`UPDATE scorer_observations SET cancel_requested_at=COALESCE(cancel_requested_at,?) WHERE id=? AND status=?`,
				now, id, ScorerRunning,
			); err != nil {
				return err
			}
		default:
			return ErrRunNotActive
		}
		updated, err = scanScorerObservation(tx.QueryRowContext(ctx,
			`SELECT `+scorerObservationColumns+` FROM scorer_observations WHERE id=?`,
			id,
		))
		return err
	})
	return updated, err
}

// CompleteScorerObservation transitions a running scorer observation to a
// terminal state (scored, skipped, or unavailable) without touching parent
// tables. Duplicate completions return ErrRunNotActive.
func (s *Store) CompleteScorerObservation(ctx context.Context, c ScorerCompletion) (ScorerObservation, error) {
	var updated ScorerObservation
	err := s.inTx(ctx, func(tx querier) error {
		obs, err := scanScorerObservation(tx.QueryRowContext(ctx,
			`SELECT `+scorerObservationColumns+` FROM scorer_observations WHERE id=?`+s.forUpdate(),
			c.ID,
		))
		if err != nil {
			return err
		}
		if obs.Status != ScorerRunning {
			return ErrRunNotActive
		}
		status := c.Status
		label := c.Label
		score := c.Score
		passingScore := c.PassingScore
		passed := c.Passed
		reason := c.Reason
		errMsg := c.Error
		if obs.CancelRequested {
			status = ScorerUnavailable
			label = ""
			score = nil
			passed = nil
			reason = ""
			errMsg = "scorer run cancelled"
		}
		model := obs.Model
		if c.Model != "" {
			model = c.Model
		}
		if passingScore == nil {
			passingScore = obs.PassingScore
		}
		now := s.now()
		durationMillis := c.DurationMillis
		if durationMillis <= 0 && obs.StartedAt != nil {
			if d := now.Sub(*obs.StartedAt).Milliseconds(); d > 0 {
				durationMillis = d
			}
		}
		var scoreArg, passingArg, passedArg any
		if score != nil {
			scoreArg = *score
		}
		if passingScore != nil {
			passingArg = *passingScore
		}
		if passed != nil {
			passedArg = boolToInt(*passed)
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE scorer_observations SET status=?,model=?,label=?,score=?,passing_score=?,passed=?,reason=?,error=?,duration_millis=?,tokens=?,cost=?,cost_unknown=?,ended_at=? WHERE id=? AND status=?`,
			status,
			model,
			label,
			scoreArg,
			passingArg,
			passedArg,
			reason,
			errMsg,
			durationMillis,
			c.Tokens,
			c.Cost,
			boolToInt(c.CostUnknown),
			stamp(now),
			c.ID,
			ScorerRunning,
		)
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
		updated, err = scanScorerObservation(tx.QueryRowContext(ctx,
			`SELECT `+scorerObservationColumns+` FROM scorer_observations WHERE id=?`,
			c.ID,
		))
		return err
	})
	return updated, err
}
