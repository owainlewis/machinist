package tickets

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/ghclient"
)

func TestInvestigationAdmission(t *testing.T) {
	ctx := t.Context()
	s := openStore(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	w := config.Workstream{Name: "maintain", Repo: "owner/repo", Objective: "Keep CI green", Every: time.Hour, Mode: "observe", RunnerLabel: "sandbox", Investigator: "codex"}
	view := func() Workstream { t.Helper(); v, err := s.Workstream(ctx, w, true); must(err); return v }
	scan := func(items []ghclient.QueueItem, failure string) {
		t.Helper()
		token, err := s.ClaimScan(ctx, w)
		must(err)
		must(s.FinishScan(ctx, w, token, items, failure))
	}
	must(s.ConfigureWorkstreams(ctx, []config.Workstream{w}))
	must(s.ControlWorkstream(ctx, w, "resume", view().Sequence))
	items := []ghclient.QueueItem{{Kind: "pr", Number: 1, Head: "one", Checks: "FAILURE", Title: "Build", UpdatedAt: now}, {Kind: "pr", Number: 2, Draft: true, Checks: "FAILURE", UpdatedAt: now}, {Kind: "pr", Number: 3, Checks: "SUCCESS", UpdatedAt: now}}
	for i := 4; i <= 14; i++ {
		items = append(items, ghclient.QueueItem{Kind: "issue", Number: i, Title: "Report", UpdatedAt: now})
	}
	scan(nil, "rate limited")
	must(s.AdmitInvestigations(ctx, w))
	if len(view().Investigations) != 0 {
		t.Fatal("admitted from incomplete scan")
	}
	must(s.ControlWorkstream(ctx, w, "scan", view().Sequence))
	scan(items, "")
	errs := make(chan error, 4)
	for range 4 {
		go func() { errs <- s.AdmitInvestigations(ctx, w) }()
	}
	for range 4 {
		must(<-errs)
	}
	if v := view(); len(v.Investigations) != 3 || v.Totals.Active != 3 {
		t.Fatalf("initial admissions: %+v", v.Investigations)
	}
	_, _, err := s.CreateTicket(ctx, request("standalone"))
	must(err)
	bad := request("bad")
	bad.Source = streamPrefix + w.Name
	if _, _, err = s.CreateTicket(ctx, bad); err == nil {
		t.Fatal("accepted reserved source")
	}
	page, err := s.ListBoardTickets(ctx, TicketFilter{Workstream: w.Name}, 10)
	must(err)
	if page.Counts.Queued != 3 || len(page.Tickets) != 3 || page.Tickets[0].Workstream != w.Name {
		t.Fatalf("board: %+v", page)
	}
	now = now.Add(QueueDeadline)
	if !strings.HasPrefix(view().Investigations[0].WaitingFor, "Overdue") {
		t.Fatal("no queue warning")
	}
	for range 4 {
		for _, job := range view().Investigations {
			if job.State != StateWorking {
				continue
			}
			_, err = s.Cancel(ctx, job.ID, "test")
			must(err)
			if _, err = s.Rerun(ctx, job.ID, "test"); !errors.Is(err, ErrTicketEnded) {
				t.Fatalf("rerun: %v", err)
			}
		}
		must(s.AdmitInvestigations(ctx, w))
	}
	if v := view(); len(v.Investigations) != 10 || v.Totals.Cancelled != 10 {
		t.Fatalf("hourly bound: %+v", v.Totals)
	}
	now = now.Add(50 * time.Minute)
	items[0].UpdatedAt = now
	scan(items, "")
	must(s.AdmitInvestigations(ctx, w))
	if v := view(); len(v.Investigations) != 12 || v.Totals.Active != 2 {
		t.Fatalf("duplicate evidence: %+v", v.Totals)
	}
	now = now.Add(time.Hour)
	items[0].Head = "new"
	scan(items[:1], "")
	must(s.AdmitInvestigations(ctx, w))
	if v := view(); v.Totals.Cancelled != 12 || v.Totals.Active != 1 || v.Investigations[0].Number != 1 {
		t.Fatalf("new head: %+v", v.Totals)
	}
	must(s.ConfigureWorkstreams(ctx, nil))
	must(s.ConfigureWorkstreams(ctx, []config.Workstream{w}))
	if v := view(); !v.Paused || v.Totals.Cancelled != 13 {
		t.Fatalf("retirement: %+v", v.Totals)
	}
}
