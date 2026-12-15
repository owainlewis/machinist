package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/engine"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/tickets"
)

const testScorerRubricMD = `---
name: Request fit
harness: codex
model: gpt-5-codex
sampling_rate: 100
passing_score: 2
labels:
  - {value: missed, score: 0}
  - {value: partial, score: 1}
  - {value: met, score: 2}
---
Compare the original request with the completed diff and explain the label in one sentence.
`

const (
	testCPMergeSHA  = "0123456789abcdef0123456789abcdef01234567"
	testCPParentSHA = "fedcba9876543210fedcba9876543210fedcba98"
)

func newScoredControlPlane(t *testing.T) (*Server, *httptest.Server, *tickets.Store, string, string) {
	t.Helper()
	dir := t.TempDir()
	factoryDir := filepath.Join(dir, "factory")
	writeScorerTestFiles(t, factoryDir, map[string]string{
		"agents/implement.md": "---\nharness: claude\n---\nImplement the request.\n",
		"scorers/quality.md":  testScorerRubricMD,
		"factory.yaml": `schema_version: "1"
name: scored-cp
pipelines:
  default:
    description: Scored pipeline.
    scorers: [quality]
    steps:
      - name: implement
        agent: implement
  unscored:
    description: Unscored pipeline.
    steps:
      - name: implement
        agent: implement
`,
	})
	cfgPath := filepath.Join(dir, "config.yaml")
	cfgBody := "server:\n  listen: 127.0.0.1:0\n  database: " + filepath.Join(dir, "tickets.db") + "\n  factory: " + factoryDir + "\ngithub:\n  handle: machinist-bot\n  repositories:\n    - owner/repo\n"
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	loaded, err := factory.Load(factoryDir)
	if err != nil {
		t.Fatalf("factory.Load: %v", err)
	}
	store := openTestStore(t)
	srv, err := New(cfg, store, loaded, "test", io.Discard)
	if err != nil {
		t.Fatalf("controlplane.New: %v", err)
	}
	srv.engine.Reviews = nil
	srv.engine.FindPR = func(context.Context, string, string) (*engine.PR, error) {
		return &engine.PR{Number: 19, Merged: true, MergeSHA: testCPMergeSHA, ChangedAt: time.Now().UTC()}, nil
	}
	srv.engine.Commit = func(context.Context, string, string) (ghclient.Commit, error) {
		return ghclient.Commit{
			SHA:     testCPMergeSHA,
			Parents: []ghclient.CommitParent{{SHA: testCPParentSHA}},
			Files: []ghclient.CommitFile{{
				Filename: "main.go",
				Status:   "modified",
				Patch:    "@@ -1 +1,2 @@\n package main\n+// ok",
			}},
		}, nil
	}
	httpSrv := httptest.NewServer(srv.Handler())
	t.Cleanup(httpSrv.Close)
	return srv, httpSrv, store, factoryDir, cfgPath
}

func writeScorerTestFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func doJSONReq(t *testing.T, client *http.Client, method, url, bearer string, cookie *http.Cookie, payload any) (*http.Response, []byte) {
	t.Helper()
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, raw
}

func TestScorerRunnerFlowAndReadPermissions(t *testing.T) {
	srv, httpSrv, store, _, _ := newScoredControlPlane(t)
	ctx := t.Context()

	// Create viewer, member, and admin OAuth users/sessions before creating
	// operator tokens so the first GitHub login bootstraps cleanly.
	roleSessions := map[string]*http.Cookie{}
	for idx, role := range []string{tickets.UserRoleAdmin, tickets.UserRoleMember, tickets.UserRoleViewer} {
		var inviteID string
		if idx > 0 {
			inv, _, err := store.CreateInvite(ctx, role, role+"-user", "", "admin-user")
			if err != nil {
				t.Fatalf("CreateInvite(%s): %v", role, err)
			}
			inviteID = inv.ID
		}
		res, err := store.ResolveGitHubLogin(ctx, tickets.GitHubProfile{
			ID:    "gh-" + role,
			Login: role + "-user",
			Name:  role,
		}, "github:admin-user", inviteID)
		if err != nil {
			t.Fatalf("ResolveGitHubLogin(%s): %v", role, err)
		}
		secret, _, err := store.CreateUserSession(ctx, res.User.ID, "test-agent", "127.0.0.1")
		if err != nil {
			t.Fatalf("CreateUserSession(%s): %v", role, err)
		}
		roleSessions[role] = &http.Cookie{Name: sessionCookie, Value: secret}
	}

	adminToken, err := store.CreateToken(ctx, "admin-tok", tickets.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	readToken, err := store.CreateScopedToken(ctx, "read-tok", tickets.RoleOperator, tickets.ScopeRead)
	if err != nil {
		t.Fatal(err)
	}
	runToken, err := store.CreateScopedToken(ctx, "run-tok", tickets.RoleOperator, tickets.ScopeRun)
	if err != nil {
		t.Fatal(err)
	}
	runnerA, err := store.CreateToken(ctx, "runner-a", tickets.RoleRunner)
	if err != nil {
		t.Fatal(err)
	}
	runnerB, err := store.CreateToken(ctx, "runner-b", tickets.RoleRunner)
	if err != nil {
		t.Fatal(err)
	}

	// Create one scored job and one unscored job.
	resp, body := doJSONReq(t, httpSrv.Client(), http.MethodPost, httpSrv.URL+"/machinist/run", adminToken, nil, map[string]any{
		"key":    "cp-scored-1",
		"preset": "default",
		"vars":   map[string]string{"repo": "owner/repo"},
		"prompt": "Implement feature with test.",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create scored job: %d: %s", resp.StatusCode, body)
	}
	var scoredJob struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &scoredJob); err != nil {
		t.Fatal(err)
	}

	resp, body = doJSONReq(t, httpSrv.Client(), http.MethodPost, httpSrv.URL+"/machinist/run", adminToken, nil, map[string]any{
		"key":    "cp-unscored-1",
		"preset": "unscored",
		"vars":   map[string]string{"repo": "owner/repo"},
		"prompt": "Unscored work.",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create unscored job: %d: %s", resp.StatusCode, body)
	}
	var unscoredJob struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &unscoredJob); err != nil {
		t.Fatal(err)
	}

	// Tick queues runs; runner A executes both parent jobs to merged completion.
	if err := srv.engine.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		resp, body := doJSONReq(t, httpSrv.Client(), http.MethodPost, httpSrv.URL+"/api/v1/runners/poll", runnerA, nil, protocol.PollRequest{
			Harnesses: []string{protocol.StepsHarness, "claude", "codex"},
			Probed:    true,
			Kind:      "local",
			Slots:     1,
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("poll parent: %d: %s", resp.StatusCode, body)
		}
		var req runner.RunRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		resp, body = doJSONReq(t, httpSrv.Client(), http.MethodPost, httpSrv.URL+"/api/v1/runs/"+req.RunID+"/complete", runnerA, nil, protocol.Completion{
			State:  tickets.RunSucceeded,
			Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Merged."},
		})
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("complete parent %s: %d: %s", req.RunID, resp.StatusCode, body)
		}
	}

	// Next poll by runner A claims the single queued scorer evaluation.
	resp, body = doJSONReq(t, httpSrv.Client(), http.MethodPost, httpSrv.URL+"/api/v1/runners/poll", runnerA, nil, protocol.PollRequest{
		Harnesses: []string{protocol.StepsHarness, "claude", "codex"},
		Probed:    true,
		Kind:      "local",
		Slots:     1,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("poll scorer: %d: %s", resp.StatusCode, body)
	}
	var scoreReq runner.RunRequest
	if err := json.Unmarshal(body, &scoreReq); err != nil {
		t.Fatal(err)
	}
	if scoreReq.TicketID != scoredJob.ID || scoreReq.Repository != "" || scoreReq.GitHubToken != "" {
		t.Fatalf("unexpected scorer RunRequest: %+v", scoreReq)
	}

	// Runner B cannot heartbeat, stream events, or complete Runner A's scorer run.
	for _, endpoint := range []string{"/heartbeat", "/events", "/complete"} {
		resp, _ = doJSONReq(t, httpSrv.Client(), http.MethodPost, httpSrv.URL+"/api/v1/runs/"+scoreReq.RunID+endpoint, runnerB, nil, map[string]any{})
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("runner B %s = %d, want 403", endpoint, resp.StatusCode)
		}
	}

	// Runner A cannot mint a GitHub token for a scorer run.
	resp, _ = doJSONReq(t, httpSrv.Client(), http.MethodPost, httpSrv.URL+"/api/v1/runs/"+scoreReq.RunID+"/github-token", runnerA, nil, map[string]any{})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("runner A github-token for scorer = %d, want 404", resp.StatusCode)
	}

	// Runner A can heartbeat and stream events (accepted with cursor, not written to run_activity_events).
	resp, body = doJSONReq(t, httpSrv.Client(), http.MethodPost, httpSrv.URL+"/api/v1/runs/"+scoreReq.RunID+"/heartbeat", runnerA, nil, map[string]any{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("heartbeat scorer = %d: %s", resp.StatusCode, body)
	}
	resp, body = doJSONReq(t, httpSrv.Client(), http.MethodPost, httpSrv.URL+"/api/v1/runs/"+scoreReq.RunID+"/events", runnerA, nil, protocol.RunEventBatch{
		Events: []json.RawMessage{json.RawMessage(`{"sequence":1,"type":"stdout","text":"scoring"}`)},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("events scorer = %d: %s", resp.StatusCode, body)
	}
	var page protocol.RunEventPage
	if err := json.Unmarshal(body, &page); err != nil || page.Cursor != 1 {
		t.Fatalf("events page = (%+v, %v), want cursor 1", page, err)
	}
	if storedPage, err := store.RunEvents(ctx, scoreReq.RunID, 0); err != nil || len(storedPage.Events) != 0 {
		t.Fatalf("scorer events leaked into run_activity_events: %+v err=%v", storedPage, err)
	}

	// Runner A completes scorer with unknown cost.
	tokens := int64(310)
	comp := protocol.Completion{
		State:  tickets.RunSucceeded,
		Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: `{"label":"met","reason":"Matches request with tests."}`},
		Stages: []protocol.StageResult{{
			Name:           "score",
			Kind:           "step",
			State:          tickets.RunSucceeded,
			Tokens:         &tokens,
			Cost:           nil,
			CostUnknown:    true,
			DurationMillis: 880,
			Agents:         []protocol.Agent{{Name: "quality", Harness: "codex", Model: "gpt-5-codex"}},
		}},
	}
	resp, body = doJSONReq(t, httpSrv.Client(), http.MethodPost, httpSrv.URL+"/api/v1/runs/"+scoreReq.RunID+"/complete", runnerA, nil, comp)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete scorer = %d: %s", resp.StatusCode, body)
	}
	// Duplicate completion returns 409 Conflict.
	resp, _ = doJSONReq(t, httpSrv.Client(), http.MethodPost, httpSrv.URL+"/api/v1/runs/"+scoreReq.RunID+"/complete", runnerA, nil, comp)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate complete scorer = %d, want 409", resp.StatusCode)
	}

	// Verify read permissions across endpoints and roles/scopes.
	for _, path := range []string{
		"/api/v1/tickets/" + scoredJob.ID + "/scores",
		"/machinist/jobs/" + scoredJob.ID + "/scores",
	} {
		// Unauthenticated -> 401.
		resp, _ = doJSONReq(t, httpSrv.Client(), http.MethodGet, httpSrv.URL+path, "", nil, nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("GET %s unauth = %d, want 401", path, resp.StatusCode)
		}
		// Runner token -> 403.
		resp, _ = doJSONReq(t, httpSrv.Client(), http.MethodGet, httpSrv.URL+path, runnerA, nil, nil)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("GET %s runner = %d, want 403", path, resp.StatusCode)
		}
		// Read, run, and admin tokens -> 200 with observation.
		for name, tok := range map[string]string{"read": readToken, "run": runToken, "admin": adminToken} {
			resp, body = doJSONReq(t, httpSrv.Client(), http.MethodGet, httpSrv.URL+path, tok, nil, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET %s (%s) = %d: %s", path, name, resp.StatusCode, body)
			}
			var decoded struct {
				Scores []tickets.ScorerObservation `json:"scores"`
			}
			if err := json.Unmarshal(body, &decoded); err != nil || len(decoded.Scores) != 1 || decoded.Scores[0].Status != tickets.ScorerScored || decoded.Scores[0].Cost != nil || !decoded.Scores[0].CostUnknown {
				t.Fatalf("GET %s (%s) body = %s err=%v", path, name, body, err)
			}
		}
		// Viewer, member, and admin OAuth sessions -> 200.
		for role, cookie := range roleSessions {
			resp, body = doJSONReq(t, httpSrv.Client(), http.MethodGet, httpSrv.URL+path, "", cookie, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET %s session(%s) = %d: %s", path, role, resp.StatusCode, body)
			}
		}
	}

	// Non-existent job -> 404.
	resp, _ = doJSONReq(t, httpSrv.Client(), http.MethodGet, httpSrv.URL+"/api/v1/tickets/t_doesnotexist/scores", readToken, nil, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET missing ticket scores = %d, want 404", resp.StatusCode)
	}

	// Unscored job hides "scores" on ticket/job detail responses; scored job includes it.
	resp, body = doJSONReq(t, httpSrv.Client(), http.MethodGet, httpSrv.URL+"/api/v1/tickets/"+unscoredJob.ID, readToken, nil, nil)
	if resp.StatusCode != http.StatusOK || strings.Contains(string(body), `"scores"`) {
		t.Fatalf("unscored ticket should omit scores: status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = doJSONReq(t, httpSrv.Client(), http.MethodGet, httpSrv.URL+"/api/v1/tickets/"+scoredJob.ID, readToken, nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"scores"`) || !strings.Contains(string(body), `"cost_unknown":true`) {
		t.Fatalf("scored ticket missing scores: status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = doJSONReq(t, httpSrv.Client(), http.MethodGet, httpSrv.URL+"/machinist/jobs/"+scoredJob.ID, readToken, nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"scores"`) {
		t.Fatalf("scored job missing scores: status=%d body=%s", resp.StatusCode, body)
	}
}

func TestScorerReloadParityWithValidationAndFactoryView(t *testing.T) {
	srv, httpSrv, store, factoryDir, _ := newScoredControlPlane(t)
	ctx := t.Context()

	adminToken, err := store.CreateToken(ctx, "admin-tok", tickets.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}

	// Initial GET /api/v1/factory exposes scorer reference and metadata.
	resp, body := doJSONReq(t, httpSrv.Client(), http.MethodGet, httpSrv.URL+"/api/v1/factory", adminToken, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/factory = %d: %s", resp.StatusCode, body)
	}
	var view FactoryView
	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Scorers) != 1 || view.Scorers[0].ID != "quality" || view.EditLocations.Scorers != "factory/scorers/" {
		t.Fatalf("FactoryView scorers = %+v edit=%+v", view.Scorers, view.EditLocations)
	}

	// Valid reload editing scorer rubric reports "scorer updated: quality".
	updatedRubric := strings.Replace(testScorerRubricMD, "sampling_rate: 100", "sampling_rate: 50", 1)
	writeScorerTestFiles(t, factoryDir, map[string]string{"scorers/quality.md": updatedRubric})
	result, err := srv.Reload(ctx)
	if err != nil {
		t.Fatalf("Reload(updated scorer): %v", err)
	}
	if !slices.Contains(result.Changed, "scorer updated: quality") {
		t.Fatalf("Changed = %v, want scorer updated: quality", result.Changed)
	}

	// Invalid reload (unknown scorer reference, multiple scorers, invalid rubric) fails
	// with errReloadInvalid and preserves the active factory.
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{
			name: "missing scorer reference",
			files: map[string]string{
				"factory.yaml": "schema_version: \"1\"\npipelines:\n  default:\n    description: Bad.\n    scorers: [missing]\n    steps:\n      - name: implement\n        agent: implement\n",
			},
			want: `scorer "missing" is not in scorers/`,
		},
		{
			name: "multiple scorers rejected",
			files: map[string]string{
				"scorers/extra.md": testScorerRubricMD,
				"factory.yaml":     "schema_version: \"1\"\npipelines:\n  default:\n    description: Bad.\n    scorers: [quality, extra]\n    steps:\n      - name: implement\n        agent: implement\n",
			},
			want: "at most one scorer per pipeline",
		},
		{
			name: "invalid rubric front matter",
			files: map[string]string{
				"scorers/quality.md": "---\nharness: codex\n---\nMissing passing_score and labels.\n",
			},
			want: "passing_score is required",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			origFactory, _ := os.ReadFile(filepath.Join(factoryDir, "factory.yaml"))
			origQuality, _ := os.ReadFile(filepath.Join(factoryDir, "scorers", "quality.md"))
			defer func() {
				_ = os.WriteFile(filepath.Join(factoryDir, "factory.yaml"), origFactory, 0o600)
				_ = os.WriteFile(filepath.Join(factoryDir, "scorers", "quality.md"), origQuality, 0o600)
				_ = os.Remove(filepath.Join(factoryDir, "scorers", "extra.md"))
			}()
			writeScorerTestFiles(t, factoryDir, tc.files)
			resp, body := doJSONReq(t, httpSrv.Client(), http.MethodPost, httpSrv.URL+"/api/v1/reload", adminToken, nil, nil)
			var errResp struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal(body, &errResp)
			if resp.StatusCode != http.StatusBadRequest || !strings.Contains(errResp.Error, tc.want) {
				t.Fatalf("POST /api/v1/reload = %d: %s, want 400 containing %q", resp.StatusCode, body, tc.want)
			}
			// Active factory must remain intact with sampling_rate=50.
			if got := srv.state().factory.Scorers["quality"].SamplingRate; got != 50 {
				t.Fatalf("active factory mutated on failed reload: sampling_rate = %d, want 50", got)
			}
		})
	}
}
