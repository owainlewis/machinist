package controlplane

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
)

func TestRunAPIBaseBranchValidationAndPersistence(t *testing.T) {
	f := newFixture(t)
	f.connect(t)

	// Omitted base_branch preserves default behavior and omits base_branch in JSON.
	defaultReq := runRequest("default-base")
	resp, body := f.call(t, http.MethodPost, "/machinist/run", f.token, defaultReq)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("default run status = %d: %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), `"base_branch"`) {
		t.Fatalf("expected base_branch to be omitted when unset, got: %s", body)
	}
	defaultJob := decodeJob(t, body)
	if defaultJob.BaseBranch != "" {
		t.Fatalf("defaultJob.BaseBranch = %q, want empty", defaultJob.BaseBranch)
	}

	// Custom base_branch is persisted, returned in job APIs, and delivered to runners.
	customReq := runRequest("custom-base")
	customReq.BaseBranch = "release/1.2"
	resp, body = f.call(t, http.MethodPost, "/machinist/run", f.token, customReq)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("custom run status = %d: %s", resp.StatusCode, body)
	}
	customJob := decodeJob(t, body)
	if customJob.BaseBranch != "release/1.2" {
		t.Fatalf("customJob.BaseBranch = %q, want release/1.2", customJob.BaseBranch)
	}

	// GET /machinist/jobs/{id} includes base_branch.
	resp, body = f.call(t, http.MethodGet, "/machinist/jobs/"+customJob.ID, f.token, nil)
	if resp.StatusCode != http.StatusOK || decodeJob(t, body).BaseBranch != "release/1.2" {
		t.Fatalf("GET job status = %d: %s", resp.StatusCode, body)
	}

	// GET /api/v1/tickets/{id} includes ticket.base_branch.
	resp, body = f.call(t, http.MethodGet, "/api/v1/tickets/"+customJob.ID, f.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"base_branch":"release/1.2"`) {
		t.Fatalf("GET ticket status = %d: %s", resp.StatusCode, body)
	}

	// Runner poll receives BaseBranch on RunRequest.
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Cancel defaultJob so customJob is claimed first.
	resp, _ = f.call(t, http.MethodPost, "/machinist/jobs/"+defaultJob.ID+"/cancel", f.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cancel default job status = %d", resp.StatusCode)
	}
	resp, body = f.call(t, http.MethodPost, "/api/v1/runners/poll", f.token, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("poll status = %d: %s", resp.StatusCode, body)
	}
	var assigned runner.RunRequest
	if err := json.Unmarshal(body, &assigned); err != nil {
		t.Fatalf("decode RunRequest: %v", err)
	}
	if assigned.TicketID != customJob.ID || assigned.BaseBranch != "release/1.2" {
		t.Fatalf("assigned = {TicketID:%q BaseBranch:%q}, want {%q %q}", assigned.TicketID, assigned.BaseBranch, customJob.ID, "release/1.2")
	}

	// Invalid base_branch values return 400.
	for _, bad := range []string{"-bad", "a..b", "has space", " leading", "ctrl\nchar", "foo.lock", "HEAD", "@"} {
		req := runRequest("bad-" + bad)
		req.BaseBranch = bad
		resp, body := f.call(t, http.MethodPost, "/machinist/run", f.token, req)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("base_branch %q: status = %d, want 400: %s", bad, resp.StatusCode, body)
		}
	}
}

func TestAutomationsAPIBaseBranch(t *testing.T) {
	f := newFixture(t)
	f.connect(t)

	// Invalid base_branch rejected on create.
	resp, body := f.call(t, http.MethodPost, "/api/v1/automations", f.token, map[string]any{
		"name":        "bad-auto",
		"repo":        "owner/repo",
		"base_branch": "-invalid",
		"pipeline":    "default",
		"prompt":      "Run check",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("create invalid base_branch status = %d, want 400: %s", resp.StatusCode, body)
	}

	// Create DB-backed automation with base_branch.
	resp, body = f.call(t, http.MethodPost, "/api/v1/automations", f.token, map[string]any{
		"name":        "staging-audit",
		"repo":        "owner/repo",
		"base_branch": "staging",
		"pipeline":    "default",
		"prompt":      "Audit staging",
	})
	if resp.StatusCode != http.StatusCreated || !strings.Contains(string(body), `"base_branch":"staging"`) {
		t.Fatalf("create automation status = %d: %s", resp.StatusCode, body)
	}

	// Update automation base_branch.
	resp, body = f.call(t, http.MethodPut, "/api/v1/automations/staging-audit", f.token, map[string]any{
		"repo":        "owner/repo",
		"base_branch": "release/2.0",
		"pipeline":    "default",
		"prompt":      "Audit release",
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"base_branch":"release/2.0"`) {
		t.Fatalf("update automation status = %d: %s", resp.StatusCode, body)
	}

	// List automations includes base_branch.
	resp, body = f.call(t, http.MethodGet, "/api/v1/automations", f.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"base_branch":"release/2.0"`) {
		t.Fatalf("list automations status = %d: %s", resp.StatusCode, body)
	}

	// Running automation inherits its saved base_branch.
	resp, body = f.call(t, http.MethodPost, "/api/v1/automations/staging-audit/run", f.token, nil)
	if resp.StatusCode != http.StatusCreated || !strings.Contains(string(body), `"base_branch":"release/2.0"`) {
		t.Fatalf("run automation status = %d: %s", resp.StatusCode, body)
	}

	// Cancel active ticket so we can test per-run base_branch override and validation.
	var firstTicket struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &firstTicket); err != nil {
		t.Fatal(err)
	}
	resp, _ = f.call(t, http.MethodPost, "/api/v1/tickets/"+firstTicket.ID+"/cancel", f.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cancel status = %d", resp.StatusCode)
	}

	// Invalid override rejected with 400.
	resp, body = f.call(t, http.MethodPost, "/api/v1/automations/staging-audit/run", f.token, map[string]any{
		"base_branch": "a..b",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid override status = %d, want 400: %s", resp.StatusCode, body)
	}

	// Valid override replaces base_branch for this run only.
	resp, body = f.call(t, http.MethodPost, "/api/v1/automations/staging-audit/run", f.token, map[string]any{
		"base_branch": "develop",
	})
	if resp.StatusCode != http.StatusCreated || !strings.Contains(string(body), `"base_branch":"develop"`) {
		t.Fatalf("override run status = %d: %s", resp.StatusCode, body)
	}
}

func TestMCPRunJobBaseBranchValidationAndResponses(t *testing.T) {
	f := newFixture(t)
	f.connect(t)

	// Invalid base_branch returns MCP tool error.
	for _, bad := range []string{"-flag", "a..b", "space branch", "tab\tbranch"} {
		result := f.mcpTool(t, f.token, "run_job", map[string]any{
			"repo":        "owner/repo",
			"base_branch": bad,
			"prompt":      "Do work",
		})
		if !result.IsError {
			t.Fatalf("base_branch %q: expected MCP tool error, got %+v", bad, result)
		}
	}

	// Valid custom base_branch succeeds and appears in run_job, get_job, and list_jobs.
	result := f.mcpTool(t, f.token, "run_job", map[string]any{
		"repo":        "owner/repo",
		"base_branch": "develop",
		"prompt":      "Ship to develop",
	})
	if result.IsError {
		t.Fatalf("unexpected MCP error: %+v", result)
	}
	created := decodeMCPToolJSON[mcpRunJobResult](t, result)
	if created.BaseBranch != "develop" {
		t.Fatalf("created.BaseBranch = %q, want develop", created.BaseBranch)
	}

	getResult := f.mcpTool(t, f.token, "get_job", map[string]any{"id": created.ID})
	if getResult.IsError || !strings.Contains(getResult.Content[0].Text, `"base_branch":"develop"`) {
		t.Fatalf("get_job result = %+v", getResult)
	}

	listResult := f.mcpTool(t, f.token, "list_jobs", map[string]any{})
	if listResult.IsError || !strings.Contains(listResult.Content[0].Text, `"base_branch":"develop"`) {
		t.Fatalf("list_jobs result = %+v", listResult)
	}
}
