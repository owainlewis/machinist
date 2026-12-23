package tickets

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
)

// App workstreams group saved automations. They cannot configure privileged
// repository policies or turn an ordinary job into an isolated investigation.
var managedStreamSchema = []string{
	`CREATE TABLE IF NOT EXISTS automation_workstreams (
 id TEXT PRIMARY KEY, title TEXT NOT NULL, objective TEXT NOT NULL,
 paused INTEGER NOT NULL DEFAULT 1, sequence BIGINT NOT NULL DEFAULT 1)`,
	`CREATE TABLE IF NOT EXISTS workstream_members (
 automation TEXT PRIMARY KEY REFERENCES automations(name),
 stream TEXT NOT NULL REFERENCES automation_workstreams(id) ON DELETE CASCADE)`,
	`CREATE INDEX IF NOT EXISTS idx_members_stream ON workstream_members(stream)`,
	`CREATE TABLE IF NOT EXISTS workstream_jobs (
 ticket TEXT PRIMARY KEY REFERENCES tickets(id) ON DELETE CASCADE,
 stream TEXT NOT NULL)`,
	`CREATE INDEX IF NOT EXISTS idx_jobs_stream ON workstream_jobs(stream,ticket)`,
}

var (
	ErrManagedConflict  = errors.New("workstream or automation changed. Refresh and try again")
	ErrManagedPaused    = errors.New("workstream is paused. Resume it before starting a new job")
	ErrLinkedAutomation = errors.New("unlink this automation from its workstream first")
	ErrManagedInput     = errors.New("provide a name (up to 120 bytes) and goal (up to 4096 bytes)")
)

type ManagedStream struct {
	Name        string   `json:"name"`
	Title       string   `json:"title"`
	Objective   string   `json:"objective"`
	Paused      bool     `json:"paused"`
	Sequence    int64    `json:"sequence"`
	Automations []string `json:"automations"`
	Jobs        int      `json:"jobs"`
	Succeeded   int      `json:"succeeded"`
	Failed      int      `json:"failed"`
}

func (s *Store) ManagedStreams(ctx context.Context, id string) ([]ManagedStream, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT w.id,w.title,w.objective,w.paused,w.sequence,m.automation,
 COALESCE(j.total,0),COALESCE(j.succeeded,0),COALESCE(j.failed,0)
 FROM automation_workstreams w LEFT JOIN workstream_members m ON m.stream=w.id
 LEFT JOIN (SELECT j.stream, COUNT(*) AS total, SUM(CASE WHEN t.state='done' THEN 1 ELSE 0 END) AS succeeded,
 SUM(CASE WHEN t.state='failed' THEN 1 ELSE 0 END) AS failed FROM workstream_jobs j JOIN tickets t ON t.id=j.ticket
 WHERE (?='' OR j.stream=?) GROUP BY j.stream) j ON j.stream=w.id
 WHERE (?='' OR w.id=?) ORDER BY w.title,w.id,m.automation`, id, id, id, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ManagedStream{}
	for rows.Next() {
		var w ManagedStream
		var member sql.NullString
		var paused int
		if err := rows.Scan(&w.Name, &w.Title, &w.Objective, &paused, &w.Sequence, &member, &w.Jobs, &w.Succeeded, &w.Failed); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].Name != w.Name {
			w.Paused = paused != 0
			w.Automations = []string{}
			out = append(out, w)
		}
		if member.Valid {
			last := &out[len(out)-1]
			last.Automations = append(last.Automations, member.String)
		}
	}
	return out, rows.Err()
}

// SaveManagedStream applies an optimistic edit to the goal and its whole
// membership in one transaction. Clearing a schedule on detach avoids silently
// enabling an automation that was paused by its parent.
func (s *Store) SaveManagedStream(ctx context.Context, w ManagedStream, action string) (string, error) {
	if action == "create" || action == "edit" {
		w.Title = strings.TrimSpace(w.Title)
		w.Objective = strings.TrimSpace(w.Objective)
		if w.Title == "" || len(w.Title) > 120 || w.Objective == "" || len(w.Objective) > 4096 || strings.ContainsRune(w.Title+w.Objective, 0) {
			return "", ErrManagedInput
		}
	}
	if action == "create" {
		key, err := randomHex(8)
		if err != nil {
			return "", err
		}
		w.Name = "ws." + key
	}
	err := s.inTx(ctx, func(q querier) error {
		switch action {
		case "create":
			if _, err := q.ExecContext(ctx, `INSERT INTO automation_workstreams(id,title,objective) VALUES(?,?,?)`, w.Name, w.Title, w.Objective); err != nil {
				return err
			}
		case "edit", "delete", "pause", "resume":
			var result sql.Result
			var err error
			switch action {
			case "edit":
				result, err = q.ExecContext(ctx, `UPDATE automation_workstreams SET title=?,objective=?,sequence=sequence+1 WHERE id=? AND sequence=?`, w.Title, w.Objective, w.Name, w.Sequence)
			case "delete":
				w.Automations = nil
				result, err = q.ExecContext(ctx, `UPDATE automation_workstreams SET paused=1 WHERE id=? AND sequence=?`, w.Name, w.Sequence)
			default:
				paused := 0
				if action == "pause" {
					paused = 1
				}
				result, err = q.ExecContext(ctx, `UPDATE automation_workstreams SET paused=?,sequence=sequence+1 WHERE id=? AND sequence=? AND paused<>?`, paused, w.Name, w.Sequence, paused)
			}
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrManagedConflict
			}
			if action == "pause" || action == "resume" {
				return nil
			}
		default:
			return ErrManagedConflict
		}
		rows, err := q.QueryContext(ctx, "SELECT automation FROM workstream_members WHERE stream=? ORDER BY automation", w.Name)
		if err != nil {
			return err
		}
		var old []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return err
			}
			old = append(old, name)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, name := range old {
			if slices.Contains(w.Automations, name) {
				continue
			}
			var previous string
			if err := q.QueryRowContext(ctx, "SELECT updated_at FROM automations WHERE name=?"+s.forUpdate(), name).Scan(&previous); err != nil {
				return err
			}
			version := nextAutomationVersion(s.now(), parseTimeOrZero(previous))
			if _, err := q.ExecContext(ctx, `UPDATE automations SET schedule='',timezone='',updated_at=? WHERE name=?`, version, name); err != nil {
				return err
			}
			if _, err := q.ExecContext(ctx, `DELETE FROM workstream_members WHERE stream=? AND automation=?`, w.Name, name); err != nil {
				return err
			}
		}
		if action == "delete" {
			_, err = q.ExecContext(ctx, "DELETE FROM automation_workstreams WHERE id=?", w.Name)
			return err
		}
		slices.Sort(w.Automations)
		for _, name := range slices.Compact(w.Automations) {
			if slices.Contains(old, name) {
				continue
			}
			var found string
			err := q.QueryRowContext(ctx, "SELECT name FROM automations WHERE name=?"+s.forUpdate(), name).Scan(&found)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrManagedConflict
			}
			if err != nil {
				return err
			}
			if _, err := q.ExecContext(ctx, `INSERT INTO workstream_members(stream,automation) VALUES(?,?)`, w.Name, name); err != nil {
				return err
			}
		}
		return nil
	})
	if isUniqueViolation(err) {
		return "", ErrManagedConflict
	}
	return w.Name, err
}

// Lock the parent before the saved automation, as in SaveManagedStream. Reject
// stale scheduler snapshots, including an occurrence read before a detach.
func (s *Store) automationOwner(ctx context.Context, q querier, name, expected string, version time.Time) (string, error) {
	var id string
	var paused int
	err := q.QueryRowContext(ctx, `SELECT id,paused FROM automation_workstreams WHERE id=(SELECT stream FROM workstream_members WHERE automation=?)`+s.forUpdate(), name).Scan(&id, &paused)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if paused != 0 {
		return "", ErrManagedPaused
	}
	var updated string
	err = q.QueryRowContext(ctx, `SELECT updated_at FROM automations WHERE name=?`+s.forUpdate(), name).Scan(&updated)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrManagedConflict
	}
	if err != nil {
		return "", err
	}
	var current string
	if err := q.QueryRowContext(ctx, `SELECT COALESCE((SELECT stream FROM workstream_members WHERE automation=?),'')`, name).Scan(&current); err != nil {
		return "", err
	}
	if current != expected || current != id || !parseTimeOrZero(updated).Equal(version) {
		return "", ErrManagedConflict
	}
	return id, nil
}

func streamFilter(id string) (string, string) {
	if strings.HasPrefix(id, "ws.") {
		return "id IN (SELECT ticket FROM workstream_jobs WHERE stream=?)", id
	}
	return "source=?", streamPrefix + id
}
