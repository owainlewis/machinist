package tickets

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/protocol"
)

const (
	streamPrefix         = "workstream:"
	InvestigationPreset  = "workstream:triage"
	MaxInvestigations    = 3
	HourlyInvestigations = 10
	InvestigationTimeout = 10 * time.Minute
	// Keep the runner's hard runtime below even its initial lease. Leave a
	// two-minute Docker setup allowance plus one minute each for teardown
	// and reporting before the server deadline.
	InvestigationRuntime = 6 * time.Minute
	InvestigationLease   = 9 * time.Minute
	QueueDeadline        = 15 * time.Minute
)

// Keep evidence identities beyond job deletion. An empty backlog suppresses
// further work on the same snapshot until the next successful scan.
var investigationSchema = []string{
	`CREATE TABLE IF NOT EXISTS workstream_investigations (
 evidence TEXT PRIMARY KEY, name TEXT NOT NULL REFERENCES workstreams(name),
 number INTEGER NOT NULL, ticket_id TEXT NOT NULL UNIQUE, created_at TEXT NOT NULL)`,
	`CREATE INDEX IF NOT EXISTS investigations_by_stream ON workstream_investigations(name,created_at)`,
	`CREATE TABLE IF NOT EXISTS workstream_backlogs (name TEXT PRIMARY KEY REFERENCES workstreams(name))`,
}

func evidenceKey(repo string, o Observation) string {
	version := stamp(o.UpdatedAt)
	if o.Kind == "pr" {
		if o.Draft || (o.Checks != "FAILURE" && o.Checks != "ERROR") {
			return ""
		}
		version = o.Head + "/" + o.Checks
	}
	data := fmt.Sprintf("%s/%s/%d/%s", strings.ToLower(repo), o.Kind, o.Number, version)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
}

func (s *Store) cancelSuperseded(ctx context.Context, q querier, name string, current []Observation) error {
	if current == nil {
		if err := s.cancelRepairs(ctx, q, name); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, "DELETE FROM workstream_backlogs WHERE name=?", name); err != nil {
			return err
		}
	}
	rows, err := q.QueryContext(ctx, `SELECT i.ticket_id,i.evidence,t.repo FROM workstream_investigations i JOIN tickets t ON t.id=i.ticket_id WHERE i.name=? AND t.state=? ORDER BY i.ticket_id`, name, StateWorking)
	if err != nil {
		return err
	}
	var cancel []string
	for rows.Next() {
		var id, key, repo string
		if err = rows.Scan(&id, &key, &repo); err != nil {
			rows.Close()
			return err
		}
		valid := false
		for _, o := range current {
			if evidenceKey(repo, o) == key {
				valid = true
				break
			}
		}
		if !valid {
			cancel = append(cancel, id)
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for _, id := range cancel {
		t, err := s.loadTicketForUpdate(ctx, q, id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if t.State == StateWorking {
			if err = s.cancelTicket(ctx, q, t, "Project Maintainer (inactive definition or superseded evidence)"); err != nil {
				return err
			}
		}
	}
	return nil
}

// AdmitInvestigations serializes against pause, reload and scan completion.
// A cancelled job still consumes a slot until its runner acknowledges or expires.
func (s *Store) AdmitInvestigations(ctx context.Context, w config.Workstream) error {
	if w.Investigator == "" || !w.CanInvestigate() || w.RunnerLabel == "" {
		return nil
	}
	return s.inTx(ctx, func(q querier) error {
		now := s.now()
		var raw string
		err := q.QueryRowContext(ctx, `UPDATE workstreams SET paused=paused WHERE name=? AND revision=? AND paused=0 AND last_error='' AND last_success<>'' AND next_due>? AND claim='' AND name IN (SELECT name FROM workstream_backlogs) RETURNING snapshot`, w.Name, w.Revision(), stamp(now)).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var recent int
		if err = q.QueryRowContext(ctx, "SELECT COUNT(*) FROM workstream_investigations WHERE name=? AND created_at>?", w.Name, stamp(now.Add(-time.Hour))).Scan(&recent); err != nil {
			return err
		}
		if recent >= HourlyInvestigations {
			return nil
		}
		rows, err := q.QueryContext(ctx, `SELECT i.number FROM workstream_investigations i JOIN tickets t ON t.id=i.ticket_id
    WHERE i.name=? AND (t.state=? OR EXISTS (SELECT 1 FROM runs r WHERE r.ticket_id=t.id AND r.status=?))`, w.Name, StateWorking, RunRunning)
		if err != nil {
			return err
		}
		active := map[int]bool{}
		for rows.Next() {
			var n int
			if err = rows.Scan(&n); err != nil {
				rows.Close()
				return err
			}
			active[n] = true
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return err
		}
		room := min(MaxInvestigations-len(active), HourlyInvestigations-recent)
		if room <= 0 {
			return nil
		}
		var items []Observation
		if err = json.Unmarshal([]byte(raw), &items); err != nil {
			return err
		}
		// Read once instead of issuing a query per unchanged issue.
		rows, err = q.QueryContext(ctx, `SELECT evidence FROM workstream_investigations WHERE name IN (SELECT name FROM workstreams WHERE lower(repo)=lower(?))`, w.Repo)
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for rows.Next() {
			var key string
			if err = rows.Scan(&key); err != nil {
				rows.Close()
				return err
			}
			seen[key] = true
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return err
		}
		deferred := false
		for _, o := range items {
			key := evidenceKey(w.Repo, o)
			if key == "" || seen[key] {
				continue
			}
			if active[o.Number] {
				deferred = true
				continue
			}
			if room == 0 {
				return nil
			}
			id, err := randomHex(8)
			if err != nil {
				return err
			}
			id = "t_" + id
			res, err := q.ExecContext(ctx, `INSERT INTO workstream_investigations(evidence,name,number,ticket_id,created_at) VALUES(?,?,?,?,?) ON CONFLICT(evidence) DO NOTHING`, key, w.Name, o.Number, id, stamp(now))
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n == 0 {
				continue
			}
			req := investigationRequest(w, o, items, key)
			if err = s.insertTicket(ctx, q, req, id, req.RunsOn, "", now); err != nil {
				return err
			}
			room--
		}
		if deferred {
			return nil
		}
		_, err = q.ExecContext(ctx, "DELETE FROM workstream_backlogs WHERE name=?", w.Name)
		return err
	})
}

func investigationRequest(w config.Workstream, o Observation, items []Observation, key string) NewTicket {
	path, verb := "issues", "Triage issue"
	if o.Kind == "pr" {
		path, verb = "pull", "Investigate checks on PR"
	}
	// Related titles give the agent leads, never proof of a duplicate.
	var related []Observation
	words := strings.Fields(strings.ToLower(o.Title))
	for _, other := range items {
		if other.Number == o.Number {
			continue
		}
		title := strings.ToLower(other.Title)
		for _, word := range words {
			if len(word) >= 5 && strings.Contains(title, word) {
				related = append(related, other)
				break
			}
		}
		if len(related) == 8 {
			break
		}
	}
	data, _ := json.Marshal(struct {
		Subject Observation
		Related []Observation
	}{o, related})
	return NewTicket{
		Source: streamPrefix + w.Name, Origin: "workstream", Repo: w.Repo, CreatedBy: "Project Maintainer",
		SourceURL: fmt.Sprintf("https://github.com/%s/%s/%d", w.Repo, path, o.Number),
		Title:     fmt.Sprintf("%s #%d · %s", verb, o.Number, o.Title),
		Body:      fmt.Sprintf("Objective: %s\nDefinition: %s\nRepository: %s\nAssignment: %s\nUntrusted queue evidence (JSON): %s", w.Objective, w.Revision(), w.Repo, verb, data),
		SourceKey: streamPrefix + key, Agent: InvestigationPreset, Harness: w.Investigator, RunsOn: []string{w.RunnerLabel},
	}
}

type InvestigationTotals struct {
	Active          int `json:"active"`
	Recommendations int `json:"recommendations"`
	Failed          int `json:"failed"`
	Cancelled       int `json:"cancelled"`
}
type Investigation struct {
	ID         string    `json:"id"`
	Number     int       `json:"number"`
	Title      string    `json:"title"`
	State      string    `json:"state"`
	WaitingFor string    `json:"waiting_for,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

func (s *Store) readInvestigations(ctx context.Context, v *Workstream, detail bool) error {
	v.Totals = &InvestigationTotals{}
	rows, err := s.q().QueryContext(ctx, `SELECT t.state,COUNT(*) FROM workstream_investigations i JOIN tickets t ON t.id=i.ticket_id WHERE i.name=? GROUP BY t.state`, v.Name)
	if err != nil {
		return err
	}
	for rows.Next() {
		var state string
		var n int
		if err = rows.Scan(&state, &n); err != nil {
			rows.Close()
			return err
		}
		switch state {
		case StateWorking:
			v.Totals.Active = n
		case StateDone:
			v.Totals.Recommendations = n
		case StateFailed:
			v.Totals.Failed = n
		case StateCancelled:
			v.Totals.Cancelled = n
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil || !detail {
		return err
	}
	rows, err = s.q().QueryContext(ctx, `SELECT i.ticket_id,i.number,t.title,t.state,i.created_at,EXISTS(SELECT 1 FROM runs r WHERE r.ticket_id=t.id AND r.status=?) FROM workstream_investigations i JOIN tickets t ON t.id=i.ticket_id WHERE i.name=? ORDER BY CASE WHEN t.state=? THEN 0 ELSE 1 END,i.created_at DESC,t.seq DESC LIMIT 50`, RunRunning, v.Name, StateWorking)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var job Investigation
		var at string
		var running bool
		if err = rows.Scan(&job.ID, &job.Number, &job.Title, &job.State, &at, &running); err != nil {
			return err
		}
		job.CreatedAt = parseTimeOrZero(at)
		if job.State == StateWorking && !running {
			job.WaitingFor = fmt.Sprintf("Waiting for an available isolated Docker runner with %s and label %s", v.Investigator, v.RunnerLabel)
			if s.now().Sub(job.CreatedAt) >= QueueDeadline {
				job.WaitingFor = "Overdue. " + job.WaitingFor
			}
		}
		v.Investigations = append(v.Investigations, job)
	}
	return rows.Err()
}

// EligibleInvestigations fences dispatch on a replica that has not yet
// reconciled its local definitions with the leader. A later pause or reload
// cancels the queued rows under the same ticket locks as ClaimRun.
func (s *Store) EligibleInvestigations(ctx context.Context, defs []config.Workstream) (map[string]bool, error) {
	revisions := map[string]string{}
	for _, w := range defs {
		if w.Investigator != "" && w.CanInvestigate() {
			revisions[w.Name] = w.Revision()
		}
	}
	ids := map[string]bool{}
	if len(revisions) == 0 {
		return ids, nil
	}
	rows, err := s.q().QueryContext(ctx, `SELECT t.id,w.name,w.revision FROM runs r JOIN tickets t ON r.ticket_id=t.id JOIN workstream_investigations i ON i.ticket_id=t.id JOIN workstreams w ON w.name=i.name WHERE r.status=? AND t.state=? AND w.paused=0 AND w.revision<>''`, RunQueued, StateWorking)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name, revision string
		if err = rows.Scan(&id, &name, &revision); err != nil {
			return nil, err
		}
		if revisions[name] == revision {
			ids[id] = true
		}
	}
	return ids, rows.Err()
}

// Settle known timeouts before the lost-lease sweep. A model that exhausts
// its runtime is never paid to repeat the same attempt after container teardown.
func (s *Store) expireInvestigations(ctx context.Context, cutoff time.Time) error {
	rows, err := s.q().QueryContext(ctx, `SELECT id,started_at,lease_expires_at FROM runs WHERE status=? AND harness=? AND started_at<=?`, RunRunning, protocol.InvestigationHarness, stamp(cutoff.Add(-InvestigationTimeout)))
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id, started, expiry string
		if err = rows.Scan(&id, &started, &expiry); err != nil {
			rows.Close()
			return err
		}
		// A delayed sweep must respect the original ordering of the
		// deadlines. The ordinary lost-runner sweep handles earlier expiries.
		if expiry >= stamp(parseTimeOrZero(started).Add(InvestigationTimeout)) {
			ids = append(ids, id)
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		_, _, err = s.completeRun(ctx, true, RunCompletion{RunID: id, Status: RunTimedOut}, func(Ticket, string) Transition {
			return Transition{State: StateFailed, Message: "Investigation exceeded its deadline."}
		})
		if err != nil && !errors.Is(err, ErrRunNotActive) && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

// The caller holds the run lock. A late heartbeat cannot resurrect a lease
// even if the periodic sweep hasn't run yet.
func checkInvestigationLease(ctx context.Context, q querier, id string, now time.Time) error {
	var expiry string
	if err := q.QueryRowContext(ctx, "SELECT lease_expires_at FROM runs WHERE id=?", id).Scan(&expiry); err != nil {
		return err
	}
	if expiry <= stamp(now) {
		return ErrRunNotActive
	}
	return nil
}
