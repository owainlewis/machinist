package tickets

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/owainlewis/machinist/internal/config"
)

var completionSchema = []string{`CREATE TABLE IF NOT EXISTS workstream_completions (
 name TEXT NOT NULL REFERENCES workstreams(name), revision TEXT NOT NULL, evidence TEXT NOT NULL,
 snapshot TEXT NOT NULL,prs INTEGER NOT NULL,issues INTEGER NOT NULL,
 PRIMARY KEY(name,revision))`}

type CompletionEvidence struct {
	At    time.Time `json:"at"`
	Proof Proof     `json:"proof"`
}

// Called after the scan has locked the workstream and revoked its claim.
// Do not accept a proof while earlier actions could still affect the target.
func (s *Store) finishObjective(ctx context.Context, q querier, w config.Workstream, e *StreamEvent, proof Proof) error {
	if !w.Finite() || proof.SHA == "" || proof.Branch == "" || proof.Runs[0] <= 0 || proof.Runs[1] <= 0 || proof.Runs[0] == proof.Runs[1] || proof.Attempts[0] <= 0 || proof.Attempts[1] <= 0 {
		return ErrStreamChanged
	}
	if _, err := q.ExecContext(ctx, "DELETE FROM workstream_backlogs WHERE name=?", w.Name); err != nil {
		return err
	}
	// A merge with unresolved attribution is a terminal observation.
	// Only outstanding requests (result empty) can still be settled.
	var pending bool
	err := q.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM workstream_investigations i JOIN tickets t ON t.id=i.ticket_id WHERE i.name=?
 AND (t.state IN (?,?) OR EXISTS(SELECT 1 FROM runs r WHERE r.ticket_id=i.ticket_id AND r.status=?)))
 OR EXISTS(SELECT 1 FROM workstream_regressions WHERE name=? AND status NOT IN ('closed','external','dismissed'))
 OR EXISTS(SELECT 1 FROM workstream_delivery WHERE name=? AND action='merge' AND result='')
 OR EXISTS(`+activeRepairs+`)`, w.Name, StateWorking, StateWaiting, RunRunning, w.Name, w.Name, w.Name, EntryCI, EntryCI, EntryRequest, EntryComment, EntryReview).Scan(&pending)
	if err != nil {
		return err
	}
	if pending {
		e.Kind = "settling"
		return nil
	}
	e.Kind = "completed"
	e.Completion = &CompletionEvidence{At: e.At, Proof: proof}
	raw, err := json.Marshal(e.Completion)
	if err != nil {
		return err
	}
	if _, err = q.ExecContext(ctx, "INSERT INTO workstream_completions(name,revision,evidence,snapshot,prs,issues) SELECT name,revision,?,snapshot,prs,issues FROM workstreams WHERE name=?", string(raw), w.Name); err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, "UPDATE workstreams SET paused=1,next_due='' WHERE name=?", w.Name)
	return err
}

func (s *Store) readCompletion(ctx context.Context, view *Workstream, detail bool, snapshot *string) error {
	var raw string
	err := s.q().QueryRowContext(ctx, "SELECT evidence,prs,issues,CASE WHEN ? THEN snapshot ELSE '[]' END FROM workstream_completions WHERE name=? AND revision=?", detail, view.Name, view.RevisionID).Scan(&raw, &view.PRs, &view.Issues, snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = json.Unmarshal([]byte(raw), &view.Completion); err != nil {
		return err
	}
	view.LastError = ""
	view.LastSuccess = &view.Completion.At
	view.Stale = false
	view.Paused = true
	view.Queued = false
	view.Scanning = false
	view.NextDue = nil
	return nil
}
