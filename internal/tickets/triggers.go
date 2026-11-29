package tickets

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// PendingTrigger is a durable trigger or on_merge child-job intent recorded in
// the same database transaction as the parent state transition. The leader
// drains undelivered rows idempotently until each child job is created.
type PendingTrigger struct {
	ID             int64
	SourceKey      string
	ParentTicketID string
	Preset         string
	Repo           string
	Prompt         string
	Vars           map[string]string
	MergeSHA       string
	SourceURL      string
	CreatedBy      string
	CreatedAt      time.Time
}

func insertPendingTriggers(ctx context.Context, q querier, triggers []PendingTrigger, now time.Time) error {
	if len(triggers) == 0 {
		return nil
	}
	stamped := stamp(now)
	for _, trigger := range triggers {
		if trigger.SourceKey == "" || trigger.Preset == "" {
			return fmt.Errorf("pending trigger requires source_key and preset")
		}
		encodedVars, err := encodeVars(trigger.Vars)
		if err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx,
			`INSERT INTO pending_triggers(source_key,parent_ticket_id,preset,repo,prompt,vars,merge_sha,source_url,created_by,created_at) VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(source_key) DO NOTHING`,
			trigger.SourceKey, trigger.ParentTicketID, trigger.Preset, trigger.Repo, trigger.Prompt, encodedVars, trigger.MergeSHA, trigger.SourceURL, trigger.CreatedBy, stamped,
		); err != nil {
			return err
		}
	}
	return nil
}

const pendingTriggerColumns = `id,source_key,parent_ticket_id,preset,repo,prompt,COALESCE(vars,''),COALESCE(merge_sha,''),COALESCE(source_url,''),COALESCE(created_by,''),created_at`

func scanPendingTriggers(rows *sql.Rows) ([]PendingTrigger, error) {
	items := []PendingTrigger{}
	for rows.Next() {
		var item PendingTrigger
		var rawVars, created string
		if err := rows.Scan(&item.ID, &item.SourceKey, &item.ParentTicketID, &item.Preset, &item.Repo, &item.Prompt, &rawVars, &item.MergeSHA, &item.SourceURL, &item.CreatedBy, &created); err != nil {
			return nil, err
		}
		vars, err := decodeVars(rawVars)
		if err != nil {
			return nil, err
		}
		item.Vars = vars
		if parsed := parseTime(sql.NullString{String: created, Valid: true}); parsed != nil {
			item.CreatedAt = *parsed
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// PendingTriggers lists all undelivered trigger and on_merge intents, oldest first.
func (s *Store) PendingTriggers(ctx context.Context) ([]PendingTrigger, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT `+pendingTriggerColumns+` FROM pending_triggers WHERE delivered_at IS NULL ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanPendingTriggers(rows)
}

// PendingTriggersForParent lists undelivered trigger and on_merge intents for
// one parent ticket, oldest first.
func (s *Store) PendingTriggersForParent(ctx context.Context, parentTicketID string) ([]PendingTrigger, error) {
	if parentTicketID == "" {
		return []PendingTrigger{}, nil
	}
	rows, err := s.q().QueryContext(ctx, `SELECT `+pendingTriggerColumns+` FROM pending_triggers WHERE delivered_at IS NULL AND parent_ticket_id=? ORDER BY id ASC`, parentTicketID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanPendingTriggers(rows)
}

// MarkTriggerDelivered records that a pending trigger intent has been delivered
// (or permanently dropped) so it is not retried again.
func (s *Store) MarkTriggerDelivered(ctx context.Context, sourceKey string) error {
	if sourceKey == "" {
		return errors.New("source key is required")
	}
	_, err := s.q().ExecContext(ctx, `UPDATE pending_triggers SET delivered_at=? WHERE source_key=? AND delivered_at IS NULL`, stamp(s.now()), sourceKey)
	return err
}
