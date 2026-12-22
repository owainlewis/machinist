package controlplane

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestWorkstreamAccessAndScheduler(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	s := f.server
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	f.store.SetClock(func() time.Time { return now })
	w := config.Workstream{Name: "maintain", Repo: "owner/repo", Objective: "Resolve bugs", Mode: "observe", Every: time.Hour}
	s.config.Workstreams = []config.Workstream{w}
	s.config.GitHub.Repositories = []string{w.Repo}
	if err := s.prepareWorkstreams(ctx, s.config.Workstreams); err != nil {
		t.Fatal(err)
	}
	calls := 0
	s.observeQueue = func(_ context.Context, repo string) ([]ghclient.QueueItem, error) {
		if repo != w.Repo {
			t.Errorf("repo = %s", repo)
		}
		calls++
		if calls == 2 {
			return nil, &ghclient.Error{Kind: ghclient.ErrorRateLimit, Detail: "private details"}
		}
		return []ghclient.QueueItem{{Kind: "pr", Title: "Investigate", Number: 20, Head: "abc", UpdatedAt: now}}, nil
	}
	read, err := f.store.CreateScopedToken(ctx, "viewer", tickets.RoleOperator, tickets.ScopeRead)
	if err != nil {
		t.Fatal(err)
	}
	runner, err := f.store.CreateToken(ctx, "agent", tickets.RoleRunner)
	if err != nil {
		t.Fatal(err)
	}
	member, err := f.store.CreateScopedToken(ctx, "member", tickets.RoleOperator, tickets.ScopeRun)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, token string, body any, want int) []byte {
		t.Helper()
		resp, data := f.call(t, method, "/api/v1/workstreams"+path, token, body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, resp.StatusCode, want, data)
		}
		return data
	}
	body := map[string]string{"revision": w.Revision()}
	call(http.MethodGet, "", read, nil, 200)
	call(http.MethodGet, "/maintain", runner, nil, 403)
	call(http.MethodGet, "/unknown", read, nil, 404)
	for _, user := range []string{runner, read, member} {
		call(http.MethodPost, "/maintain/resume", user, body, 403)
	}
	call(http.MethodPost, "/maintain/resume", f.token, map[string]string{"revision": "old"}, 409)
	s.schedule.Observe(ctx)
	if calls != 0 {
		t.Fatal("started before opt-in")
	}
	call(http.MethodPost, "/maintain/resume", f.token, body, 204)
	s.schedule.Observe(ctx)
	s.schedule.Observe(ctx)
	if calls != 1 {
		t.Fatalf("observations = %d", calls)
	}
	now = now.Add(time.Hour)
	s.schedule.Observe(ctx)
	data := call(http.MethodGet, "/maintain", read, nil, 200)
	var view tickets.Workstream
	if err := json.Unmarshal(data, &view); err != nil || calls != 2 || !view.Stale || view.PRs != 1 || view.LastError != "GitHub rate limit reached" || strings.Contains(string(data), "private details") {
		t.Fatalf("failed scan: %s, %v", data, err)
	}
	call(http.MethodPost, "/maintain/scan", f.token, body, 204)
	s.schedule.Observe(ctx)
	call(http.MethodPost, "/maintain/pause", f.token, body, 204)
	now = now.Add(24 * time.Hour)
	s.schedule.Observe(ctx)
	if calls != 3 {
		t.Fatalf("expected three observations, got %d", calls)
	}
	page, err := f.store.ListTicketsPage(ctx, tickets.TicketFilter{})
	if err != nil || page.Total != 0 {
		t.Fatalf("observation created a job: %d, %v", page.Total, err)
	}
}
