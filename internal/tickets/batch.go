package tickets

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/owainlewis/machinist/internal/protocol"
)

const batchChunkSize = 250

func uniqueNonEmpty(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func inPlaceholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// RunsByTicketIDs loads runs (with their stages, oldest first) for each ticket
// ID in a batched set of queries instead of one pair of queries per ticket.
func (s *Store) RunsByTicketIDs(ctx context.Context, ticketIDs []string) (map[string][]Run, error) {
	ids := uniqueNonEmpty(ticketIDs)
	out := make(map[string][]Run, len(ids))
	if len(ids) == 0 {
		return out, nil
	}

	var allRuns []Run
	for start := 0; start < len(ids); start += batchChunkSize {
		chunk := ids[start:min(start+batchChunkSize, len(ids))]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := s.q().QueryContext(ctx, `SELECT `+runColumns+` FROM runs WHERE ticket_id IN (`+inPlaceholders(len(chunk))+`) ORDER BY seq, id`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			run, err := scanRun(rows)
			if err != nil {
				_ = rows.Close()
				return nil, err
			}
			allRuns = append(allRuns, run)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}

	if len(allRuns) == 0 {
		return out, nil
	}

	runIDs := make([]string, len(allRuns))
	for i, r := range allRuns {
		runIDs[i] = r.ID
	}
	byRun := make(map[string][]protocol.StageResult, len(allRuns))
	for start := 0; start < len(runIDs); start += batchChunkSize {
		chunk := runIDs[start:min(start+batchChunkSize, len(runIDs))]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		stages, err := s.q().QueryContext(ctx, `SELECT run,name,kind,state,outcome,tokens,cost,cost_unknown,duration_millis,error,agents FROM run_stages WHERE run IN (`+inPlaceholders(len(chunk))+`) ORDER BY run,position`, args...)
		if err != nil {
			return nil, err
		}
		for stages.Next() {
			var runID string
			var stage protocol.StageResult
			var tokens sql.NullInt64
			var cost sql.NullFloat64
			var costUnknown int
			var agents string
			if err := stages.Scan(&runID, &stage.Name, &stage.Kind, &stage.State, &stage.Outcome, &tokens, &cost, &costUnknown, &stage.DurationMillis, &stage.Error, &agents); err != nil {
				_ = stages.Close()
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
			byRun[runID] = append(byRun[runID], stage)
		}
		if err := stages.Err(); err != nil {
			_ = stages.Close()
			return nil, err
		}
		if err := stages.Close(); err != nil {
			return nil, err
		}
	}

	for i := range allRuns {
		allRuns[i].Stages = byRun[allRuns[i].ID]
		tid := allRuns[i].TicketID
		out[tid] = append(out[tid], allRuns[i])
	}
	return out, nil
}

// RequestKeysByTicketIDs loads the initial request source_key for each ticket
// ID in batched queries.
func (s *Store) RequestKeysByTicketIDs(ctx context.Context, ticketIDs []string) (map[string]string, error) {
	ids := uniqueNonEmpty(ticketIDs)
	out := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	for start := 0; start < len(ids); start += batchChunkSize {
		chunk := ids[start:min(start+batchChunkSize, len(ids))]
		args := make([]any, 0, len(chunk)+1)
		for _, id := range chunk {
			args = append(args, id)
		}
		args = append(args, EntryRequest)
		rows, err := s.q().QueryContext(ctx, `SELECT ticket_id,source_key FROM ticket_entries WHERE ticket_id IN (`+inPlaceholders(len(chunk))+`) AND kind=? AND source_key IS NOT NULL ORDER BY id ASC`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var tid, key string
			if err := rows.Scan(&tid, &key); err != nil {
				_ = rows.Close()
				return nil, err
			}
			if _, exists := out[tid]; !exists {
				out[tid] = key
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// CurrentStepsByTicketIDs loads the active step name for each running ticket
// ID in batched queries.
func (s *Store) CurrentStepsByTicketIDs(ctx context.Context, ticketIDs []string) (map[string]string, error) {
	ids := uniqueNonEmpty(ticketIDs)
	out := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	for start := 0; start < len(ids); start += batchChunkSize {
		chunk := ids[start:min(start+batchChunkSize, len(ids))]
		args := make([]any, 0, len(chunk)+1)
		for _, id := range chunk {
			args = append(args, id)
		}
		args = append(args, RunRunning)
		rows, err := s.q().QueryContext(ctx, `SELECT r.ticket_id,p.step FROM runs r JOIN run_progress p ON p.run=r.id WHERE r.ticket_id IN (`+inPlaceholders(len(chunk))+`) AND r.status=? ORDER BY r.seq DESC, r.id DESC`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var tid, step string
			if err := rows.Scan(&tid, &step); err != nil {
				_ = rows.Close()
				return nil, err
			}
			if _, exists := out[tid]; !exists {
				out[tid] = sanitizePostgresText(step)
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// LatestMessagesByTicketIDs loads the newest outbound message body for each
// ticket ID in batched queries.
func (s *Store) LatestMessagesByTicketIDs(ctx context.Context, ticketIDs []string) (map[string]string, error) {
	ids := uniqueNonEmpty(ticketIDs)
	out := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	for start := 0; start < len(ids); start += batchChunkSize {
		chunk := ids[start:min(start+batchChunkSize, len(ids))]
		args := make([]any, 0, len(chunk)+1)
		for _, id := range chunk {
			args = append(args, id)
		}
		args = append(args, EntryMessage)
		rows, err := s.q().QueryContext(ctx, `SELECT ticket_id,body FROM ticket_entries WHERE ticket_id IN (`+inPlaceholders(len(chunk))+`) AND kind=? ORDER BY id DESC`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var tid, body string
			if err := rows.Scan(&tid, &body); err != nil {
				_ = rows.Close()
				return nil, err
			}
			if _, exists := out[tid]; !exists {
				out[tid] = body
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return out, nil
}
