package tickets

import (
	"errors"
	"os"
	"testing"
	"time"
)

func TestManagedStreams(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { exerciseManagedStreams(t, openStore(t)) })
	t.Run("postgres", func(t *testing.T) {
		url := os.Getenv("TEST_POSTGRES_URL")
		if url == "" {
			t.Skip("TEST_POSTGRES_URL not set")
		}
		exerciseManagedStreams(t, openPostgresTestStore(t, url))
	})
}

func exerciseManagedStreams(t *testing.T, s *Store) {
	ctx := t.Context()
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	a := Automation{Name: "triage", Repo: "owner/repo", Preset: "default", Prompt: "Triage", Schedule: "0 9 * * *", Timezone: "UTC"}
	saved, err := s.CreateAutomation(ctx, a)
	must(err)
	w := ManagedStream{Title: "Project Maintainer", Objective: "Triage", Automations: []string{"triage"}}
	id, err := s.SaveManagedStream(ctx, w, "create")
	must(err)
	if _, err = s.SaveManagedStream(ctx, w, "create"); !errors.Is(err, ErrManagedConflict) {
		t.Fatal("expected exclusive membership", err)
	}
	read := func() ManagedStream {
		t.Helper()
		rows, err := s.ManagedStreams(ctx, "")
		must(err)
		if len(rows) != 1 || rows[0].Name != id {
			t.Fatalf("unexpected streams: %+v", rows)
		}
		return rows[0]
	}
	w = read()
	if !w.Paused || len(w.Automations) != 1 {
		t.Fatal(w)
	}
	a.Name = "repair"
	_, err = s.CreateStreamAutomation(ctx, a, id, w.Sequence)
	must(err)
	if _, err = s.SaveManagedStream(ctx, w, "delete"); !errors.Is(err, ErrManagedConflict) {
		t.Fatal("stale delete", err)
	}
	if _, err = s.DeleteAutomation(ctx, "repair"); !errors.Is(err, ErrLinkedAutomation) {
		t.Fatal("deleted linked automation", err)
	}
	req := NewTicket{Source: "schedule:triage", Agent: "default", Repo: a.Repo, Body: "Triage", SourceKey: "test1", SavedAutomationVersion: &saved.UpdatedAt, SavedAutomationStream: id}
	if _, _, err = s.CreateTicket(ctx, req); !errors.Is(err, ErrManagedPaused) {
		t.Fatal("admitted while paused", err)
	}
	w = read()
	if len(w.Automations) != 2 {
		t.Fatal(w)
	}
	_, err = s.SaveManagedStream(ctx, w, "resume")
	must(err)
	job, created, err := s.CreateTicket(ctx, req)
	must(err)
	if !created || job.Workstream != "" {
		t.Fatal("expected ordinary automation job", job)
	}
	w = read()
	if w.Jobs != 1 || w.Paused {
		t.Fatal(w)
	}
	// Keep the same clock tick across detach, admission and the stale editor save.
	w.Automations = []string{"missing"}
	if _, err = s.SaveManagedStream(ctx, w, "edit"); !errors.Is(err, ErrManagedConflict) {
		t.Fatal("missing automation", err)
	}
	if got := read(); len(got.Automations) != 2 || got.Sequence != w.Sequence {
		t.Fatal("partial update", got)
	}
	w.Title = "New title"
	w.Automations = []string{"repair"}
	_, err = s.SaveManagedStream(ctx, w, "edit")
	must(err)
	if got := read(); got.Title != w.Title || got.Jobs != 1 || len(got.Automations) != 1 {
		t.Fatal(got)
	}
	if _, _, err = s.CreateTicket(ctx, req); !errors.Is(err, ErrManagedConflict) {
		t.Fatal("stale admission", err)
	}
	saved.Prompt = "Updated after unlink"
	if _, err = s.UpdateAutomation(ctx, saved); !errors.Is(err, ErrManagedConflict) {
		t.Fatal("stale edit after unlink", err)
	}
	_, err = s.SaveManagedStream(ctx, read(), "delete")
	must(err)
	for _, name := range []string{"triage", "repair"} {
		detached, err := s.Automation(ctx, name)
		must(err)
		if detached.Schedule != "" || detached.WorkstreamID != "" {
			t.Fatal(detached)
		}
	}
	rows, err := s.ManagedStreams(ctx, "")
	must(err)
	if len(rows) != 0 {
		t.Fatal(rows)
	}
	page, err := s.ListTicketsPage(ctx, TicketFilter{Workstream: id})
	must(err)
	if len(page.Tickets) != 1 || page.Tickets[0].ID != job.ID || page.Counts.Queued != 1 {
		t.Fatal(page)
	}
}
