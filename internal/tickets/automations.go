package tickets

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/protocol"
)

// Automation is an automation created in the web app or API. Automations in
// factory/automations/*.md live on disk, not here.
type Automation struct {
	WorkstreamID     string            `json:"workstream_id,omitempty"`
	WorkstreamPaused bool              `json:"workstream_paused,omitempty"`
	Name             string            `json:"name"`
	Repo             string            `json:"repo"`
	BaseBranch       string            `json:"base_branch,omitempty"`
	Pipeline         string            `json:"pipeline"`
	Preset           string            `json:"preset"`
	Prompt           string            `json:"prompt"`
	Schedule         string            `json:"schedule,omitempty"`
	Timezone         string            `json:"timezone,omitempty"`
	Harness          string            `json:"harness,omitempty"`
	Model            string            `json:"model,omitempty"`
	RunsOn           []string          `json:"runs_on,omitempty"`
	Vars             map[string]string `json:"vars,omitempty"`
	CreatedBy        string            `json:"created_by,omitempty"`
	CreatedAt        time.Time         `json:"created_at"`
	UpdatedAt        time.Time         `json:"updated_at"`
}

const automationColumns = `name,repo,COALESCE(base_branch,''),preset,prompt,schedule,timezone,harness,model,COALESCE(runs_on,''),COALESCE(vars,''),created_by,created_at,updated_at,
 COALESCE((SELECT stream FROM workstream_members WHERE automation=automations.name),''),
 COALESCE((SELECT w.paused FROM automation_workstreams w JOIN workstream_members m ON m.stream=w.id WHERE m.automation=automations.name),0)`

func scanAutomation(row scanner) (Automation, error) {
	var a Automation
	var paused int
	var runsOn, rawVars, created, updated string
	if err := row.Scan(&a.Name, &a.Repo, &a.BaseBranch, &a.Preset, &a.Prompt, &a.Schedule, &a.Timezone, &a.Harness, &a.Model, &runsOn, &rawVars, &a.CreatedBy, &created, &updated, &a.WorkstreamID, &paused); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Automation{}, ErrNotFound
		}
		return Automation{}, err
	}
	a.WorkstreamPaused = paused != 0
	a.Pipeline = a.Preset
	a.RunsOn = splitLabels(runsOn)
	var err error
	if a.Vars, err = decodeVars(rawVars); err != nil {
		return Automation{}, err
	}
	if at, err := time.Parse(time.RFC3339Nano, created); err == nil {
		a.CreatedAt = at
	}
	if at, err := time.Parse(time.RFC3339Nano, updated); err == nil {
		a.UpdatedAt = at
	}
	return a, nil
}

// Automations lists the UI-managed automations, ordered by name.
func (s *Store) Automations(ctx context.Context) ([]Automation, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT `+automationColumns+` FROM automations ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Automation{}
	for rows.Next() {
		a, err := scanAutomation(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	return list, rows.Err()
}

// Automation returns one UI-managed automation by name.
func (s *Store) Automation(ctx context.Context, name string) (Automation, error) {
	return scanAutomation(s.q().QueryRowContext(ctx, `SELECT `+automationColumns+` FROM automations WHERE name=?`, name))
}

// CreateAutomation saves a new UI-managed automation. It returns
// ErrAutomationExists when an automation with the same name already exists.
func (s *Store) CreateAutomation(ctx context.Context, a Automation) (Automation, error) {
	return s.CreateStreamAutomation(ctx, a, "", 0)
}

// CreateStreamAutomation commits the schedule and membership together, so
// even the first occurrence is governed by the workstream's pause state.
func (s *Store) CreateStreamAutomation(ctx context.Context, a Automation, stream string, sequence int64) (Automation, error) {
	if err := protocol.ValidateBaseBranch(a.BaseBranch); err != nil {
		return Automation{}, err
	}
	pipeline := a.Pipeline
	if pipeline == "" {
		pipeline = a.Preset
	}
	runsOn, err := config.NormalizeLabels(a.RunsOn)
	if err != nil {
		return Automation{}, fmt.Errorf("runs_on: %w", err)
	}
	encodedVars, err := encodeVars(a.Vars)
	if err != nil {
		return Automation{}, err
	}
	now := stamp(s.now())
	err = s.inTx(ctx, func(q querier) error {
		if stream != "" {
			result, err := q.ExecContext(ctx, `UPDATE automation_workstreams SET sequence=sequence+1 WHERE id=? AND sequence=?`, stream, sequence)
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
		}
		_, err := q.ExecContext(ctx,
			`INSERT INTO automations(name,repo,base_branch,preset,prompt,schedule,timezone,harness,model,runs_on,vars,created_by,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			a.Name, a.Repo, a.BaseBranch, pipeline, a.Prompt, a.Schedule, a.Timezone, a.Harness, a.Model, strings.Join(runsOn, ","), encodedVars, a.CreatedBy, now, now)
		if err == nil && stream != "" {
			_, err = q.ExecContext(ctx, `INSERT INTO workstream_members(stream,automation) VALUES(?,?)`, stream, a.Name)
		}
		return err
	})
	if err != nil {
		if isUniqueViolation(err) {
			return Automation{}, ErrAutomationExists
		}
		return Automation{}, err
	}
	return s.Automation(ctx, a.Name)
}

// A detach and the preceding edit may share a clock tick.
func nextAutomationVersion(now, previous time.Time) string {
	if !now.After(previous) {
		now = previous.Add(time.Nanosecond)
	}
	return stamp(now)
}

// UpdateAutomation updates an existing UI-managed automation by name.
func (s *Store) UpdateAutomation(ctx context.Context, a Automation) (Automation, error) {
	if err := protocol.ValidateBaseBranch(a.BaseBranch); err != nil {
		return Automation{}, err
	}
	pipeline := a.Pipeline
	if pipeline == "" {
		pipeline = a.Preset
	}
	runsOn, err := config.NormalizeLabels(a.RunsOn)
	if err != nil {
		return Automation{}, fmt.Errorf("runs_on: %w", err)
	}
	encodedVars, err := encodeVars(a.Vars)
	if err != nil {
		return Automation{}, err
	}
	now := nextAutomationVersion(s.now(), a.UpdatedAt)
	// Older clients omit the version. Both app editors supply it so an
	// in-flight save cannot restart a schedule cleared by a workstream edit.
	expected := ""
	if !a.UpdatedAt.IsZero() {
		expected = stamp(a.UpdatedAt)
	}
	result, err := s.q().ExecContext(ctx,
		`UPDATE automations SET repo=?,base_branch=?,preset=?,prompt=?,schedule=?,timezone=?,harness=?,model=?,runs_on=?,vars=?,updated_at=? WHERE name=? AND (?='' OR updated_at=?)`,
		a.Repo, a.BaseBranch, pipeline, a.Prompt, a.Schedule, a.Timezone, a.Harness, a.Model, strings.Join(runsOn, ","), encodedVars, now, a.Name, expected, expected)
	if err != nil {
		return Automation{}, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return Automation{}, err
	}
	if affected == 0 {
		if expected != "" {
			return Automation{}, ErrManagedConflict
		}
		return Automation{}, ErrNotFound
	}
	return s.Automation(ctx, a.Name)
}

// DeleteAutomation deletes a UI-managed automation by name. It reports whether
// a row was removed.
func (s *Store) DeleteAutomation(ctx context.Context, name string) (bool, error) {
	result, err := s.q().ExecContext(ctx, `DELETE FROM automations WHERE name=? AND NOT EXISTS (SELECT 1 FROM workstream_members WHERE automation=?)`, name, name)
	if err != nil {
		return false, err
	}
	removed, err := result.RowsAffected()
	if err == nil && removed == 0 {
		if _, lookupErr := s.Automation(ctx, name); lookupErr == nil {
			return false, ErrLinkedAutomation
		} else if !errors.Is(lookupErr, ErrNotFound) {
			return false, lookupErr
		}
	}
	return removed > 0, err
}
