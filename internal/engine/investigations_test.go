package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestInvestigationRunner(t *testing.T) {
	e := newEngine(t)
	ctx := t.Context()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	e.Store.SetClock(e.now)
	e.GitHubToken = func(context.Context, string) (string, error) { t.Fatal("minted a token"); return "", nil }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	w := config.Workstream{Name: "triage", Repo: "org/demo", Objective: "Keep the backlog small", Mode: "observe", Every: time.Hour, Investigator: "codex", RunnerLabel: "sandbox"}
	must(e.Store.ConfigureWorkstreams(ctx, []config.Workstream{w}))
	must(e.Store.ControlWorkstream(ctx, w, "resume", 0))
	claim, err := e.Store.ClaimScan(ctx, w)
	must(err)
	items := []ghclient.QueueItem{}
	for i := 1; i <= 4; i++ {
		items = append(items, ghclient.QueueItem{Kind: "issue", Title: "Cache regression", UpdatedAt: now, Number: i})
	}
	must(e.Store.FinishScan(ctx, w, claim, items, ""))
	must(e.Store.AdmitInvestigations(ctx, w))
	must(e.Tick(ctx))
	offers := []string{"codex", protocol.InvestigationHarness}
	defs := []config.Workstream{w}
	labels := []string{"sandbox"}
	for _, tc := range []struct {
		h, l []string
		p    bool
	}{{offers[:1], labels, true}, {offers, nil, true}, {offers, labels, false}, {offers[1:], labels, true}} {
		r, err := e.AssignInvestigation(ctx, "unsafe", protocol.PollRequest{Harnesses: tc.h, Labels: tc.l, Probed: tc.p}, defs)
		must(err)
		if r != nil {
			t.Fatal("unsafe placement")
		}
	}
	poll := protocol.PollRequest{Harnesses: offers, Labels: labels, Probed: true}
	changed := w
	changed.Objective = "other"
	for _, local := range [][]config.Workstream{nil, {changed}} {
		r, err := e.AssignInvestigation(ctx, "replica", poll, local)
		must(err)
		if r != nil {
			t.Fatal("stale replica claimed an investigation")
		}
	}
	pull := func() *runner.RunRequest {
		t.Helper()
		r, err := e.AssignInvestigation(ctx, "worker", poll, defs)
		must(err)
		if r == nil || r.GitHubToken != "" || r.Repository != "" || len(r.Steps) != 1 || r.Steps[0].Run != "machinist agent triage" || !strings.Contains(r.Prompt, w.Objective) || !strings.Contains(r.Prompt, w.Revision()) || !strings.Contains(r.Prompt, "Cache regression") {
			t.Fatalf("request: %+v", r)
		}
		if token, err := e.RunToken(ctx, r.RunID); token != "" || !errors.Is(err, ErrNoGitHubApp) {
			t.Fatal("refresh allowed")
		}
		if token, err := runner.RunToken(*r, "forbidden"); token != "" || err != nil {
			t.Fatal("host fallback allowed")
		}
		return r
	}
	a, b, c := pull(), pull(), pull()
	ok := protocol.Completion{State: tickets.RunSucceeded, Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Wait: Compare with #2 before reproducing."}}
	must(e.Complete(ctx, b.RunID, ok))
	bad := ok
	bad.Ship = &protocol.Ship{}
	bad.Triggers = []protocol.TriggerRequest{{Step: "triage", Preset: "default"}}
	must(e.Complete(ctx, c.RunID, bad))
	if time.Duration(a.TimeoutMillis)*time.Millisecond >= tickets.InvestigationLease {
		t.Fatal("runner could overlap a new claim")
	}
	for range 2 {
		now = now.Add(30 * time.Second)
		if stop, err := e.Heartbeat(ctx, a.RunID); stop || err != nil {
			t.Fatalf("early heartbeat %v %v", stop, err)
		}
	}
	now = now.Add(tickets.InvestigationRuntime - time.Minute)
	must(e.Tick(ctx))
	if r, err := e.AssignInvestigation(ctx, "another", poll, defs); err != nil || r != nil {
		t.Fatal("reassigned during teardown")
	}
	now = now.Add(tickets.InvestigationLease - tickets.InvestigationRuntime + time.Second)
	if _, err := e.Heartbeat(ctx, a.RunID); !errors.Is(err, tickets.ErrRunNotActive) {
		t.Fatalf("late heartbeat: %v", err)
	}
	if err := e.Complete(ctx, a.RunID, ok); !errors.Is(err, tickets.ErrRunNotActive) {
		t.Fatalf("late result before sweep: %v", err)
	}
	if err := e.Complete(ctx, a.RunID, protocol.Completion{State: tickets.RunTimedOut}); !errors.Is(err, tickets.ErrRunNotActive) {
		t.Fatalf("late timeout before sweep: %v", err)
	}
	must(e.Tick(ctx))
	retry := pull()
	if retry.TicketID != a.TicketID || retry.RunID == a.RunID {
		t.Fatal("lost lease did not retry")
	}
	if err = e.Complete(ctx, a.RunID, ok); !errors.Is(err, tickets.ErrRunNotActive) {
		t.Fatal("accepted stale result")
	}
	// Lose the second runner before a heartbeat. No leader sweeps until
	// after the absolute deadline, but the lease expired first.
	now = now.Add(tickets.InvestigationTimeout + time.Second)
	must(e.Tick(ctx))
	lost, err := e.Store.Run(ctx, retry.RunID)
	must(err)
	if lost.Status != tickets.RunInterrupted {
		t.Fatalf("late sweep: %s", lost.Status)
	}
	retry = pull()
	if retry.TicketID != a.TicketID {
		t.Fatal("lost assignment after leader change")
	}
	for elapsed := time.Duration(0); elapsed < tickets.InvestigationTimeout; elapsed += time.Second * 30 {
		cancel, err := e.Heartbeat(ctx, retry.RunID)
		must(err)
		if cancel {
			t.Fatal("early cancel")
		}
		now = now.Add(30 * time.Second)
	}
	cancel, err := e.Heartbeat(ctx, retry.RunID)
	must(err)
	if !cancel {
		t.Fatal("heartbeat extended deadline")
	}
	must(e.Tick(ctx))
	expired, err := e.Store.Run(ctx, retry.RunID)
	must(err)
	if expired.Status != tickets.RunTimedOut {
		t.Fatalf("expected timeout, got %s", expired.Status)
	}
	if err = e.Complete(ctx, retry.RunID, ok); !errors.Is(err, tickets.ErrRunNotActive) {
		t.Fatal("late result accepted after timeout")
	}
	if again, err := e.AssignInvestigation(ctx, "worker", poll, defs); err != nil || again != nil {
		t.Fatal("retried expired investigation")
	}
	must(e.Store.AdmitInvestigations(ctx, w))
	must(e.Tick(ctx))
	last := pull()
	v, err := e.Store.Workstream(ctx, w, true)
	must(err)
	if v.Totals.Recommendations != 1 || v.Totals.Failed != 2 || v.Totals.Active != 1 {
		t.Fatalf("totals: %+v", v.Totals)
	}
	must(e.Store.ControlWorkstream(ctx, w, "pause", v.Sequence))
	stop, err := e.Heartbeat(ctx, last.RunID)
	must(err)
	if !stop {
		t.Fatal("pause did not stop active run")
	}
	must(e.Complete(ctx, last.RunID, ok))
	ticket, err := e.Store.Ticket(ctx, last.TicketID)
	must(err)
	if ticket.State != tickets.StateCancelled {
		t.Fatal("late result after pause")
	}
}

func TestInvestigationPoolRejectsCheckout(t *testing.T) {
	e := newEngine(t)
	ctx := t.Context()
	newTicket(t, e, "api")
	if err := e.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if req, err := e.Assign(ctx, "dedicated", []string{"steps", protocol.InvestigationHarness, "codex"}, nil, true); err != nil || req != nil {
		t.Fatalf("claimed ordinary job: %+v, %v", req, err)
	}
	if req := assignRun(t, e); req.Repository != "owner/repo" {
		t.Fatalf("normal job %+v", req)
	}
}
