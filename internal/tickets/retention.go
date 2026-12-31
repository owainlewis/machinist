package tickets

import (
	"context"
	"time"
)

const (
	// DefaultBlobRetention is how long finished run_activity_events, run_patches,
	// and run_progress rows are kept for inactive tickets before pruning.
	DefaultBlobRetention = 30 * 24 * time.Hour
	// DefaultCheckpointRetention is how long run_checkpoints rows are kept for
	// finished runs of terminal/non-waiting tickets before pruning.
	DefaultCheckpointRetention = 7 * 24 * time.Hour
)

// RetentionPolicy configures retention TTLs for PruneRunBlobs. Zero or negative
// durations fall back to DefaultBlobRetention and DefaultCheckpointRetention.
type RetentionPolicy struct {
	BlobTTL       time.Duration
	CheckpointTTL time.Duration
}

// PruneResult reports how many rows PruneRunBlobs deleted from each table.
type PruneResult struct {
	ActivityEvents  int64
	Patches         int64
	Progress        int64
	Checkpoints     int64
	ScorerSnapshots int64
}

// Total returns the total number of pruned rows across all blob tables.
func (r PruneResult) Total() int64 {
	return r.ActivityEvents + r.Patches + r.Progress + r.Checkpoints + r.ScorerSnapshots
}

const expiredRunBlobSubquery = `SELECT r.id FROM runs r
  JOIN tickets t ON t.id = r.ticket_id
  WHERE r.status NOT IN (?,?)
    AND r.ended_at IS NOT NULL
    AND r.ended_at < ?
    AND t.state NOT IN (?,?,?,?)
    AND t.gate_waiting_since IS NULL
    AND t.gate_step = ''
    AND NOT EXISTS (
      SELECT 1 FROM runs ar WHERE ar.ticket_id = t.id AND ar.status IN (?,?)
    )`

const expiredCheckpointSubquery = `SELECT r.id FROM runs r
  JOIN tickets t ON t.id = r.ticket_id
  WHERE r.status NOT IN (?,?)
    AND r.ended_at IS NOT NULL
    AND r.ended_at < ?
    AND t.state NOT IN (?,?,?,?)
    AND t.gate_waiting_since IS NULL
    AND t.gate_step = ''
    AND t.resume_checkpoint_run <> r.id
    AND NOT EXISTS (
      SELECT 1 FROM runs ar WHERE ar.ticket_id = t.id AND ar.status IN (?,?)
    )`

const expiredScorerSnapshotSubquery = `SELECT r.id FROM runs r
  JOIN tickets t ON t.id = r.ticket_id
  WHERE r.status NOT IN (?,?)
    AND r.ended_at IS NOT NULL
    AND r.ended_at < ?
    AND t.state NOT IN (?,?,?,?)
    AND t.gate_waiting_since IS NULL
    AND t.gate_step = ''
    AND NOT EXISTS (
      SELECT 1 FROM runs ar WHERE ar.ticket_id = t.id AND ar.status IN (?,?)
    )
    AND NOT EXISTS (
      SELECT 1 FROM scorer_observations so WHERE so.parent_run_id = r.id AND so.status IN (?,?)
    )`

// PruneRunBlobs deletes aged payload blobs (run_activity_events, run_patches,
// run_progress, run_checkpoints, and run_scorer_snapshots) belonging to
// finished runs of inactive tickets while preserving tickets, runs, run_stages,
// scorer_observations, and all rows belonging to active (working, waiting,
// pr_ready, verifying) tickets, tickets with an active gate checkpoint, or runs with an
// active scorer evaluation.
func (s *Store) PruneRunBlobs(ctx context.Context, policy RetentionPolicy) (PruneResult, error) {
	if policy.BlobTTL <= 0 {
		policy.BlobTTL = DefaultBlobRetention
	}
	if policy.CheckpointTTL <= 0 {
		policy.CheckpointTTL = DefaultCheckpointRetention
	}

	now := s.now().UTC()
	blobCutoff := stamp(now.Add(-policy.BlobTTL))
	checkpointCutoff := stamp(now.Add(-policy.CheckpointTTL))

	blobArgs := []any{
		RunQueued, RunRunning,
		blobCutoff,
		StateWorking, StateWaiting, StatePRReady, StateVerifying,
		RunQueued, RunRunning,
	}
	checkpointArgs := []any{
		RunQueued, RunRunning,
		checkpointCutoff,
		StateWorking, StateWaiting, StatePRReady, StateVerifying,
		RunQueued, RunRunning,
	}

	var result PruneResult
	for _, target := range []struct {
		query string
		args  []any
		count *int64
	}{
		{
			query: `DELETE FROM run_activity_events WHERE run IN (` + expiredRunBlobSubquery + `)`,
			args:  blobArgs,
			count: &result.ActivityEvents,
		},
		{
			query: `DELETE FROM run_patches WHERE run IN (` + expiredRunBlobSubquery + `)`,
			args:  blobArgs,
			count: &result.Patches,
		},
		{
			query: `DELETE FROM run_progress WHERE run IN (` + expiredRunBlobSubquery + `)`,
			args:  blobArgs,
			count: &result.Progress,
		},
		{
			query: `DELETE FROM run_checkpoints WHERE run IN (` + expiredCheckpointSubquery + `)`,
			args:  checkpointArgs,
			count: &result.Checkpoints,
		},
		{
			query: `DELETE FROM run_scorer_snapshots WHERE run_id IN (` + expiredScorerSnapshotSubquery + `)`,
			args:  append(append([]any(nil), blobArgs...), ScorerQueued, ScorerRunning),
			count: &result.ScorerSnapshots,
		},
	} {
		res, err := s.q().ExecContext(ctx, target.query, target.args...)
		if err != nil {
			return result, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return result, err
		}
		*target.count = n
	}

	return result, nil
}
