package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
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
	if err := s.startObservation(ctx); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	s.log = &log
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
	body := map[string]any{"revision": w.Revision(), "sequence": 0}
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
	if !strings.Contains(log.String(), "rate limit") || strings.Contains(log.String(), "private details") {
		t.Fatal("expected a scrubbed log of the rate limit")
	}
	if err := json.Unmarshal(data, &view); err != nil || calls != 2 || !view.Stale || view.PRs != 1 || view.LastError != "GitHub rate limit reached" || strings.Contains(string(data), "private details") {
		t.Fatalf("failed scan: %s, %v", data, err)
	}
	body["sequence"] = view.Sequence
	call(http.MethodPost, "/maintain/scan", f.token, body, 204)
	s.schedule.Observe(ctx)
	if err := json.Unmarshal(call(http.MethodGet, "/maintain", read, nil, 200), &view); err != nil {
		t.Fatal(err)
	}
	body["sequence"] = view.Sequence
	call(http.MethodPost, "/maintain/pause", f.token, body, 204)
	body["sequence"] = 0
	call(http.MethodPost, "/maintain/resume", f.token, body, 409)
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

func TestWorkstreamStandbyPauseAndReplay(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	s := f.server
	w := config.Workstream{Name: "maintain", Repo: "owner/repo", Objective: "Triage", Mode: "observe", Every: time.Hour}
	defs := []config.Workstream{w}
	s.config.Workstreams = defs
	if err := s.startObservation(ctx); err != nil {
		t.Fatal(err)
	}
	control := func(action string, seq int, want int) {
		t.Helper()
		response, _ := f.call(t, "POST", "/api/v1/workstreams/maintain/"+action, f.token, map[string]any{"revision": w.Revision(), "sequence": seq})
		if response.StatusCode != want {
			t.Fatalf("%s returned %d", action, response.StatusCode)
		}
	}
	control("resume", 0, 204)
	started, stopped := make(chan struct{}), make(chan struct{})
	s.observeQueue = func(read context.Context, _ string) ([]ghclient.QueueItem, error) {
		close(started)
		<-read.Done()
		close(stopped)
		return nil, read.Err()
	}
	testCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); s.observeDue(testCtx) }()
	select {
	case <-started:
	case <-testCtx.Done():
		t.Fatal("scan did not start")
	}
	if _, err := New(testConfig(), f.store, testFactory(), "standby", io.Discard); err != nil {
		t.Fatal(err)
	}
	if v, err := f.store.Workstream(ctx, w, false); err != nil || !v.Scanning || v.Paused {
		t.Fatalf("standby disrupted leader: %+v %v", v, err)
	}
	control("pause", 1, 204)
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("paused observer still running")
	}
	<-done
	control("resume", 0, 409)
	if err := s.store.ConfigureWorkstreams(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.store.ConfigureWorkstreams(ctx, defs); err != nil {
		t.Fatal(err)
	}
	control("resume", 2, 409)
}

func TestWorkstreamGitHubTokenFallback(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	w := config.Workstream{Name: "maintain", Repo: "owner/repo", Objective: "Triage", Mode: "observe", Every: time.Hour}
	if err := f.store.ConfigureWorkstreams(ctx, []config.Workstream{w}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.ControlWorkstream(ctx, w, "resume", 0); err != nil {
		t.Fatal(err)
	}
	claim, err := f.store.ClaimScan(ctx, w)
	if err != nil {
		t.Fatal(err)
	}
	path := t.TempDir()
	t.Setenv("PATH", path)
	t.Setenv("GH_TOKEN", " ")
	t.Setenv("GITHUB_TOKEN", " test-observer ")
	script := `#!/bin/sh
test "$GH_TOKEN" = test-observer || exit 1
echo '{"data":{"repository":{"queue":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}}}}'
`
	if err := os.WriteFile(filepath.Join(path, "gh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.server.readQueue(ctx, w, claim); err != nil {
		t.Fatal(err)
	}
}

func TestWorkstreamReloadFollowsLeadership(t *testing.T) {
	f := newReloadFixture(t)
	ctx := t.Context()
	s := f.server
	base, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, f.configPath, string(base)+"\nworkstreams:\n  - name: maintain\n    repo: owner/alpha\n    every: 1h\n    mode: observe\n    objective: Triage\n")
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	w := s.state().config.Workstreams[0]
	if _, err := s.store.Workstream(ctx, w, false); err == nil {
		t.Fatal("standby applied definitions")
	}
	s.observeDue(ctx)
	if err := s.store.ControlWorkstream(ctx, w, "resume", 0); err != nil {
		t.Fatal(err)
	}
	claim, err := s.store.ClaimScan(ctx, w)
	if err != nil {
		t.Fatal(err)
	}
	s.app = fakeApp{}
	t.Setenv("GH_TOKEN", "not-a-fallback")
	if _, err := s.readQueue(ctx, w, claim); !errors.Is(err, errObservationAuth) {
		t.Fatalf("non-minting app: %v", err)
	}
	configured, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, f.configPath, string(base))
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	writeFile(t, f.configPath, string(configured))
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	s.observeDue(ctx)
	if err := s.store.CheckScan(ctx, w, claim); !errors.Is(err, tickets.ErrStreamChanged) {
		t.Fatalf("restored stale claim: %v", err)
	}
	if v, err := s.store.Workstream(ctx, w, false); err != nil || !v.Paused {
		t.Fatalf("restored active: %+v %v", v, err)
	}
	if err := s.store.ControlWorkstream(ctx, w, "resume", 1); !errors.Is(err, tickets.ErrStreamChanged) {
		t.Fatalf("replayed old activation: %v", err)
	}
	// Simulate lease loss while the scheduler is draining.
	expired, cancel := context.WithCancel(ctx)
	s.schedulerLease = expired
	cancel()
	writeFile(t, f.configPath, string(base))
	if _, err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.Workstream(ctx, w, false); err != nil {
		t.Fatal("expired scheduler retired a definition")
	}
	s.observeDue(ctx)
	if _, err := s.store.Workstream(ctx, w, false); err == nil {
		t.Fatal("active scheduler failed to retire definition")
	}
}

func TestWorkstreamRemotePauseDuringRead(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	s := f.server
	var log bytes.Buffer
	s.log = &log
	w := config.Workstream{Name: "maintain", Repo: "owner/repo", Objective: "Triage", Mode: "observe", Every: time.Hour}
	s.config.Workstreams = []config.Workstream{w}
	s.observeQueue = func(ctx context.Context, _ string) ([]ghclient.QueueItem, error) {
		// Pause on a different replica, without a local context cancellation.
		if err := s.store.ControlWorkstream(ctx, w, "pause", 1); err != nil {
			t.Fatal(err)
		}
		return nil, tickets.ErrStreamChanged
	}
	if err := s.startObservation(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.store.ControlWorkstream(ctx, w, "resume", 0); err != nil {
		t.Fatal(err)
	}
	if err := s.observeOne(ctx, w); !errors.Is(err, tickets.ErrStreamChanged) {
		t.Fatalf("paused scan returned %v", err)
	}
	if strings.Contains(log.String(), "GitHub queue unavailable") {
		t.Fatal("remote pause was logged as a GitHub outage")
	}
	v, err := s.store.Workstream(ctx, w, true)
	if err != nil || !v.Paused || v.LastError != "" || v.History[0].Kind != "pause" {
		t.Fatalf("remote pause: %+v %v", v, err)
	}
}

func TestManagedWorkstreamAPI(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	if err := f.store.AddProject(ctx, "owner/repo", "alice"); err != nil {
		t.Fatal(err)
	}
	call := func(method, path, token string, body any, want int) []byte {
		t.Helper()
		resp, data := f.call(t, method, "/api/v1/"+path, token, body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s = %d want %d: %s", method, path, resp.StatusCode, want, data)
		}
		return data
	}
	input := map[string]any{"title": "Support", "objective": "Triage issues", "automations": []string{}}
	call("POST", "workstreams", f.token, map[string]any{"title": "Empty", "automations": []string{}}, 400)
	call("PUT", "workstreams/from-file", f.token, input, 409)
	call("DELETE", "workstreams/from-file", f.token, input, 409)
	var w tickets.ManagedStream
	if err := json.Unmarshal(call("POST", "workstreams", f.token, input, 201), &w); err != nil {
		t.Fatal(err)
	}
	path := "workstreams/" + w.Name
	if err := json.Unmarshal(call("GET", path, f.token, nil, 200), &w); err != nil {
		t.Fatal(err)
	}
	if !w.Paused || w.Sequence != 1 || w.Title != "Support" {
		t.Fatal(w)
	}
	for _, scope := range []string{tickets.ScopeRead, tickets.ScopeRun} {
		token, err := f.store.CreateScopedToken(ctx, scope, tickets.RoleOperator, scope)
		if err != nil {
			t.Fatal(err)
		}
		call("GET", path, token, nil, 200)
		call("POST", "workstreams", token, input, 403)
		call("PUT", path, token, input, 403)
		call("POST", path+"/automations?sequence=1", token, input, 403)
		call("POST", path+"/resume", token, input, 403)
		call("DELETE", path, token, input, 403)
	}
	a := map[string]string{"name": "issues", "repo": "owner/repo", "pipeline": "default", "prompt": "Triage"}
	a["schedule"] = "0 9 * * *"
	call("POST", path+"/automations?sequence=1", f.token, a, 201)
	var statuses struct {
		Automations []struct {
			Name      string `json:"name"`
			UpdatedAt string `json:"updated_at"`
		} `json:"automations"`
	}
	if err := json.Unmarshal(call("GET", "automations", f.token, nil, 200), &statuses); err != nil {
		t.Fatal(err)
	}
	var version string
	for _, entry := range statuses.Automations {
		if entry.Name == "issues" {
			version = entry.UpdatedAt
		}
	}
	if version == "" {
		t.Fatal("automation version missing")
	}
	a["name"] = "stale"
	call("POST", path+"/automations?sequence=1", f.token, a, 409)
	call("POST", "automations/issues/run", f.token, nil, 409)
	call("POST", path+"/resume", f.token, map[string]int{"sequence": 2}, 204)
	call("POST", "automations/issues/run", f.token, nil, 201)
	call("POST", path+"/pause", f.token, map[string]int{"sequence": 3}, 204)
	call("PUT", path, f.token, input, 409)
	input["sequence"] = 4
	input["title"] = "Customer support"
	input["automations"] = []string{"issues"}
	call("PUT", path, f.token, input, 204)
	call("DELETE", path, f.token, map[string]int{"sequence": 5}, 204)
	a["expected_updated_at"] = version
	a["prompt"] = "stale edit"
	call("PUT", "automations/issues", f.token, a, 409)
	saved, err := f.store.Automation(ctx, "issues")
	if err != nil || saved.Schedule != "" {
		t.Fatal("detach restored previous schedule", saved, err)
	}
	call("GET", path, f.token, nil, 404)
}
