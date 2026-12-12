package tickets

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
)

// maxAction bounds the action a running job shows. maxPartial bounds the
// unfinished line kept between output events.
const (
	maxAction  = 200
	maxPartial = 4 << 10
	// Legacy partials contain only bytes after the last newline, so even
	// literal base64 output cannot be mistaken for an encoded row.
	partialBase64Prefix = "\nbase64:"
)

var actionPrefixBytes = []byte(harness.ActionPrefix)

// progress is where a running run has got to: the step it is on, when that
// step started, and the last action the step's agent named. partial is the
// step's raw stdout bytes after its last newline, because an output event ends
// wherever a pipe read ended, not at the end of a line or UTF-8 rune boundary.
type progress struct {
	step, stepStartedAt, action string
	partial                     []byte
	changed                     bool
}

// note moves progress on by one stored event. Only a step's start and its
// stdout can change it.
func (p *progress) note(event protocol.RunEvent) {
	switch {
	case event.Type == "step.started":
		step, _ := strings.CutPrefix(event.Message, "name=")
		p.step = sanitizePostgresText(step)
		p.stepStartedAt = sanitizePostgresText(event.Time)
		p.action, p.partial, p.changed = "", nil, true
	case event.Type == "process.output" && event.Encoding == "base64" && (event.Stream == "" || event.Stream == "stdout"):
		data, err := base64.StdEncoding.DecodeString(event.Data)
		if err != nil {
			return
		}
		buf := data
		if len(p.partial) > 0 {
			buf = make([]byte, len(p.partial)+len(data))
			copy(buf, p.partial)
			copy(buf[len(p.partial):], data)
		}
		end := bytes.LastIndexByte(buf, '\n')
		if end >= 0 {
			if action := lastAction(buf[:end+1]); action != "" {
				p.action = action
			}
		}
		rem := buf[end+1:]
		if len(rem) == 0 || len(rem) > maxPartial {
			p.partial = nil
		} else {
			p.partial = append([]byte(nil), rem...)
		}
		p.changed = true
	}
}

// isPostgresText reports whether b is valid UTF-8 without NUL bytes, which
// PostgreSQL TEXT columns reject with SQLSTATE 22021.
func isPostgresText(b []byte) bool {
	return utf8.Valid(b) && bytes.IndexByte(b, 0) < 0
}

// sanitizePostgresText returns a PostgreSQL TEXT-safe string by replacing
// invalid UTF-8 sequences and stripping NUL bytes. Already-safe strings are
// returned unchanged without allocation.
func sanitizePostgresText(s string) string {
	if utf8.ValidString(s) && strings.IndexByte(s, 0) < 0 {
		return s
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, string(utf8.RuneError))
	}
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "")
	}
	return s
}

// encodePartial encodes raw partial stdout bytes into ASCII for safe storage in
// the run_progress.partial TEXT column on both SQLite and PostgreSQL.
func encodePartial(partial []byte) string {
	if len(partial) == 0 {
		return ""
	}
	return partialBase64Prefix + base64.StdEncoding.EncodeToString(partial)
}

// decodePartial decodes a stored run_progress.partial value, falling back to
// the literal bytes for rows persisted by earlier versions before base64 framing.
func decodePartial(stored string) []byte {
	if stored == "" {
		return nil
	}
	if encoded, ok := strings.CutPrefix(stored, partialBase64Prefix); ok {
		if decoded, err := base64.StdEncoding.DecodeString(encoded); err == nil {
			return decoded
		}
	}
	return []byte(stored)
}

// lastAction is the last line in data that names an action with valid, NUL-free UTF-8.
func lastAction(data []byte) string {
	found := ""
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		line = bytes.TrimRight(line, "\r")
		rest, ok := bytes.CutPrefix(line, actionPrefixBytes)
		if !ok || !isPostgresText(rest) {
			continue
		}
		if trimmed := strings.TrimSpace(string(rest)); trimmed != "" {
			found = trimmed
		}
	}
	if runes := []rune(found); len(runes) > maxAction {
		found = string(runes[:maxAction-1]) + "…"
	}
	return found
}

func loadProgress(ctx context.Context, tx querier, runID string) (progress, error) {
	var p progress
	var started sql.NullString
	var partial string
	err := tx.QueryRowContext(ctx, `SELECT step,step_started_at,action,partial FROM run_progress WHERE run=?`, runID).Scan(&p.step, &started, &p.action, &partial)
	if err == sql.ErrNoRows {
		return progress{}, nil
	}
	if err != nil {
		return progress{}, err
	}
	p.stepStartedAt = started.String
	p.partial = decodePartial(partial)
	return p, nil
}

func saveProgress(ctx context.Context, tx querier, runID string, p progress) error {
	if !p.changed {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO run_progress(run,step,step_started_at,action,partial) VALUES(?,?,?,?,?)
  ON CONFLICT(run) DO UPDATE SET step=excluded.step,step_started_at=excluded.step_started_at,action=excluded.action,partial=excluded.partial`,
		runID, sanitizePostgresText(p.step), nullable(sanitizePostgresText(p.stepStartedAt)), sanitizePostgresText(p.action), encodePartial(p.partial))
	return err
}

func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// RequestKey is the source key of the request that made a ticket, or empty when
// it has none.
func (s *Store) RequestKey(ctx context.Context, ticketID string) (string, error) {
	var key string
	err := s.q().QueryRowContext(ctx, `SELECT source_key FROM ticket_entries WHERE ticket_id=? AND kind=? AND source_key IS NOT NULL ORDER BY id LIMIT 1`, ticketID, EntryRequest).Scan(&key)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return key, err
}

// CurrentStep is the step a running run of the ticket is on, or empty when no
// run is running or it has not started a step.
func (s *Store) CurrentStep(ctx context.Context, ticketID string) (string, error) {
	var step string
	err := s.q().QueryRowContext(ctx, `SELECT p.step FROM runs r JOIN run_progress p ON p.run=r.id WHERE r.ticket_id=? AND r.status=? ORDER BY r.seq DESC, r.id DESC LIMIT 1`, ticketID, RunRunning).Scan(&step)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return sanitizePostgresText(step), err
}

// RunProgress is where a run is (or got to): the current or last step name,
// when that step started, and the latest action line its agent reported.
type RunProgress struct {
	Step          string
	StepStartedAt *time.Time
	Action        string
}

// RunProgress returns the recorded progress of a run, or the zero value when
// none has been recorded yet.
func (s *Store) RunProgress(ctx context.Context, runID string) (RunProgress, error) {
	var p RunProgress
	var started sql.NullString
	err := s.q().QueryRowContext(ctx, `SELECT step,step_started_at,action FROM run_progress WHERE run=?`, runID).Scan(&p.Step, &started, &p.Action)
	if err == sql.ErrNoRows {
		return RunProgress{}, nil
	}
	p.Step = sanitizePostgresText(p.Step)
	p.Action = sanitizePostgresText(p.Action)
	p.StepStartedAt = parseTime(started)
	return p, err
}

// EventStepName extracts the step name from a step.started or legacy
// stage.started run event.
func EventStepName(event protocol.RunEvent) (string, bool) {
	switch event.Type {
	case "step.started":
		if name, ok := strings.CutPrefix(event.Message, "name="); ok && name != "" {
			return name, true
		}
		return "step", true
	case "stage.started":
		rest, ok := strings.CutPrefix(event.Message, "name=")
		if !ok {
			return "stage", true
		}
		if idx := strings.LastIndex(rest, " kind="); idx >= 0 {
			rest = rest[:idx]
		}
		if rest == "" {
			return "stage", true
		}
		return rest, true
	default:
		return "", false
	}
}

// RunStartedSteps returns the names of the steps that have started in a run,
// in order.
func (s *Store) RunStartedSteps(ctx context.Context, runID string) ([]string, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT body FROM run_activity_events WHERE run=? AND event_type IN ('step.started', 'stage.started', '') AND (event_type <> '' OR body LIKE '%"step.started"%' OR body LIKE '%"stage.started"%') ORDER BY sequence`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var steps []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var event protocol.RunEvent
		if json.Unmarshal([]byte(body), &event) != nil {
			continue
		}
		if name, ok := EventStepName(event); ok {
			steps = append(steps, name)
		}
	}
	return steps, rows.Err()
}

// RunStepAt returns the step name that was active at sequence atSeq (inclusive),
// or empty when no step had started by then.
func (s *Store) RunStepAt(ctx context.Context, runID string, atSeq int64) (string, error) {
	if atSeq <= 0 {
		return "", nil
	}
	rows, err := s.q().QueryContext(ctx, `SELECT body FROM run_activity_events WHERE run=? AND sequence<=? AND event_type IN ('step.started', 'stage.started', '') AND (event_type <> '' OR body LIKE '%"step.started"%' OR body LIKE '%"stage.started"%') ORDER BY sequence DESC`, runID, atSeq)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return "", err
		}
		var event protocol.RunEvent
		if json.Unmarshal([]byte(body), &event) != nil {
			continue
		}
		if name, ok := EventStepName(event); ok {
			return name, nil
		}
	}
	return "", rows.Err()
}
