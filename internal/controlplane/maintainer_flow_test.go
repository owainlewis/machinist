package controlplane

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/tickets"
)

// Exercise the same authentication, poll, board, MCP and completion routes as
// the live app, using a deterministic GitHub queue and no external writes.
func TestMaintainerFullFlow(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	s := f.server
	w := config.Workstream{Name: "maintain", Repo: "owner/repo", Objective: "Resolve bugs", Mode: "observe", Every: time.Hour, Investigator: "codex", RunnerLabel: "isolated"}
	// newFixture starts only the HTTP handler. There are no client calls,
	// scheduler ticks or background workers until we drive them below.
	s.config.Workstreams = []config.Workstream{w}
	s.config.GitHub.Repositories = []string{w.Repo}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.observeQueue = func(context.Context, string) ([]ghclient.QueueItem, error) {
		return []ghclient.QueueItem{{Kind: "issue", Title: "Missing events", Number: 77, UpdatedAt: now}, {Kind: "pr", Title: "Check events", Number: 78, Head: "123", Checks: "FAILURE", UpdatedAt: now}}, nil
	}
	if err := s.startObservation(ctx); err != nil {
		t.Fatal(err)
	}
	tok, err := f.store.CreateToken(ctx, "isolated", tickets.RoleRunner)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, token string, body any, status int, result any) {
		t.Helper()
		res, data := f.call(t, method, path, token, body)
		if res.StatusCode != status {
			t.Fatalf("%s %d %s", path, res.StatusCode, data)
		}
		if result != nil {
			if err := json.Unmarshal(data, result); err != nil {
				t.Fatal(err)
			}
		}
	}
	call("POST", "/api/v1/workstreams/maintain/resume", f.token, map[string]any{"revision": w.Revision(), "sequence": 0}, 204, nil)
	s.schedule.Observe(ctx)
	if err = s.engine.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	_, _, err = f.store.CreateTicket(ctx, tickets.NewTicket{Source: "api", Repo: w.Repo, Title: "Missing events", Body: "Independent", Agent: "default", CreatedBy: "operator", SourceKey: "standalone"})
	if err != nil {
		t.Fatal(err)
	}
	var page tickets.TicketPage
	call("GET", "/api/v1/tickets?view=board&workstream=maintain&q=events", f.token, nil, 200, &page)
	if page.Counts.Queued != 2 || len(page.Tickets) != 2 {
		t.Fatalf("board %+v", page)
	}
	call("POST", "/api/v1/runners/poll", tok, protocol.PollRequest{Kind: "local", Probed: true, Harnesses: []string{"steps", "codex"}, Labels: []string{"isolated"}}, 204, nil)
	call("POST", "/api/v1/runners/poll", tok, protocol.PollRequest{Kind: "local", Probed: true, Harnesses: []string{protocol.InvestigationHarness, "codex"}, Labels: []string{"isolated"}}, 400, nil)
	call("POST", "/api/v1/runners/poll", tok, protocol.PollRequest{Kind: "docker (runsc)", Probed: true, Harnesses: []string{"steps", protocol.InvestigationHarness, "codex"}, Labels: []string{"isolated"}}, 400, nil)
	for range 2 {
		var r runner.RunRequest
		call("POST", "/api/v1/runners/poll", tok, protocol.PollRequest{Kind: "docker (runsc)", Probed: true, Harnesses: []string{protocol.InvestigationHarness, "codex"}, Labels: []string{"isolated"}}, 200, &r)
		if r.GitHubToken != "" || r.Repository != "" || r.RunID == "" {
			t.Fatal("unsafe request")
		}
		var current job
		call("GET", "/machinist/jobs/"+r.TicketID, f.token, nil, 200, &current)
		detail := decodeMCPToolJSON[mcpJobDetail](t, f.mcpTool(t, f.token, "get_job", map[string]any{"id": r.TicketID}))
		if detail.Workstream != w.Name || detail.State != current.Progress || current.Progress != "running" || current.Workstream != w.Name {
			t.Fatalf("state mismatch %s %s %s", detail.Workstream, current.Progress, detail.State)
		}
		call("POST", "/api/v1/runs/"+r.RunID+"/complete", tok, protocol.Completion{State: tickets.RunSucceeded, Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Wait: Confirm the failure."}}, 204, nil)
	}
	call("GET", "/api/v1/tickets?view=board&workstream=maintain&q=missing", f.token, nil, 200, &page)
	if len(page.Tickets) != 1 || page.Tickets[0].Workstream != w.Name || page.Counts.Succeeded != 2 {
		t.Fatalf("job filter or counts: %+v", page)
	}
	s.schedule.Observe(ctx)
	var stream tickets.Workstream
	call("GET", "/api/v1/workstreams/maintain", f.token, nil, 200, &stream)
	if stream.Totals.Recommendations != 2 || stream.Totals.Active != 0 {
		t.Fatalf("totals: %+v", stream.Totals)
	}
}
