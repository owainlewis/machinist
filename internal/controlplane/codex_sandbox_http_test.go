package controlplane

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/fakegh"
	"github.com/owainlewis/machinist/internal/tickets"
)

func newCodexSandboxFixture(t *testing.T) *reloadFixture {
	t.Helper()
	github := fakegh.Install(t, "machinist-bot")
	dir := t.TempDir()
	factoryDir := filepath.Join(dir, "factory")
	writeFile(t, filepath.Join(factoryDir, "agents", "implement.md"), "---\nharness: codex\nmodel: gpt-5-codex\ncodex_sandbox: workspace-write\n---\nImplement safely.\n")
	writeFile(t, filepath.Join(factoryDir, "agents", "review.md"), "---\nharness: claude\nmodel: sonnet\n---\nReview.\n")
	writeFile(t, filepath.Join(factoryDir, "scripts", "work.sh"), "#!/bin/sh\nmachinist agent implement\n")
	writeFile(t, filepath.Join(factoryDir, "pipelines", "default.yaml"), "description: Sandboxed default.\nsteps:\n  - name: implement\n    agent: implement\n  - name: review\n    agent: review\n")
	writeFile(t, filepath.Join(factoryDir, "pipelines", "scripted.yaml"), "description: Scripted sandboxed pipeline.\nsteps:\n  - name: implement\n    run: work.sh\n")
	writeFile(t, filepath.Join(factoryDir, "pipelines", "plain.yaml"), "description: Non-sandboxed pipeline.\nsteps:\n  - name: review\n    agent: review\n")
	writeFile(t, filepath.Join(factoryDir, "automations", "file-good.md"), "---\nrepo: owner/alpha\npipeline: default\n---\nGood file automation.\n")

	configPath := filepath.Join(dir, "config.yaml")
	writeFile(t, configPath, `server:
  listen: 127.0.0.1:0
  database: .machinist/tickets.db
  factory: factory
  default_pipeline: default
  run_timeout: 30m

github:
  handle: machinist-bot
  repositories:
    - owner/alpha
`)

	loadedCfg, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	loadedFac, err := factory.Load(loadedCfg.Server.Factory)
	if err != nil {
		t.Fatal(err)
	}
	store, err := tickets.Open(loadedCfg.Server.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	server, err := New(loadedCfg, store, loadedFac, "v1.2.3", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	token, err := store.CreateToken(t.Context(), "alice", tickets.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(server.Handler())
	t.Cleanup(web.Close)

	return &reloadFixture{
		fixture:    &fixture{server: server, store: store, http: web, token: token, github: github},
		dir:        dir,
		configPath: configPath,
		factoryDir: factoryDir,
	}
}

func TestReloadRejectsCodexSandboxCrossHarnessConflictsAndKeepsPreviousFactory(t *testing.T) {
	rf := newCodexSandboxFixture(t)

	// Introduce a pipeline-level cross-harness conflict on a sandboxed agent.
	badPipeline := "description: Broken v2.\nharness: claude\nsteps:\n  - name: implement\n    agent: implement\n"
	writeFile(t, filepath.Join(rf.factoryDir, "pipelines", "default.yaml"), badPipeline)

	status, _, errMsg := rf.postReload(t, rf.token)
	if status != http.StatusBadRequest || !strings.Contains(errMsg, "codex_sandbox") {
		t.Fatalf("reload bad pipeline = (%d, %q), want 400 mentioning codex_sandbox", status, errMsg)
	}

	// Previous valid factory remains active.
	if got := rf.server.state().factory.Presets["default"].Description; got != "Sandboxed default." {
		t.Fatalf("active factory changed after failed reload: description = %q", got)
	}
	resp, body := rf.call(t, http.MethodGet, "/api/v1/pipelines", rf.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "Sandboxed default.") {
		t.Fatalf("GET /api/v1/pipelines = %d: %s", resp.StatusCode, body)
	}

	// Restore valid pipeline, then introduce a file-backed automation conflict.
	writeFile(t, filepath.Join(rf.factoryDir, "pipelines", "default.yaml"), "description: Sandboxed default.\nsteps:\n  - name: implement\n    agent: implement\n  - name: review\n    agent: review\n")
	writeFile(t, filepath.Join(rf.factoryDir, "automations", "bad-auto.md"), "---\nrepo: owner/alpha\npipeline: scripted\nharness: claude\n---\nBad automation.\n")

	status, _, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusBadRequest || !strings.Contains(errMsg, "codex_sandbox") {
		t.Fatalf("reload bad automation = (%d, %q), want 400 mentioning codex_sandbox", status, errMsg)
	}
	if rf.server.schedule.HasFileAutomation("bad-auto") {
		t.Fatal("failed reload activated bad-auto")
	}
}

func TestHTTPAndMCPIntakeRejectCodexSandboxCrossHarnessOverrides(t *testing.T) {
	rf := newCodexSandboxFixture(t)

	ticketCount := func() int {
		t.Helper()
		list, err := rf.store.ListTickets(t.Context(), tickets.TicketFilter{})
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	automationCount := func() int {
		t.Helper()
		list, err := rf.store.Automations(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}

	// 1. POST /machinist/run rejects cross-harness override without creating a ticket.
	for _, pipeline := range []string{"default", "scripted", ""} {
		resp, body := rf.call(t, http.MethodPost, "/machinist/run", rf.token, map[string]any{
			"key":      "bad-run-" + pipeline,
			"pipeline": pipeline,
			"vars":     map[string]string{"repo": "owner/alpha"},
			"prompt":   "Do work",
			"harness":  "claude",
		})
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "codex_sandbox") {
			t.Fatalf("POST /machinist/run (pipeline=%q) = %d: %s, want 400 mentioning codex_sandbox", pipeline, resp.StatusCode, body)
		}
	}
	if got := ticketCount(); got != 0 {
		t.Fatalf("rejected /machinist/run created %d tickets", got)
	}

	// Valid overrides on /machinist/run succeed.
	for _, tc := range []struct {
		key, pipeline, harnessName, model string
	}{
		{"ok-codex", "default", "codex", "gpt-5.1-codex"},
		{"ok-model", "scripted", "", "gpt-5.1-codex"},
		{"ok-plain", "plain", "claude", "opus"},
	} {
		resp, body := rf.call(t, http.MethodPost, "/machinist/run", rf.token, map[string]any{
			"key":      tc.key,
			"pipeline": tc.pipeline,
			"vars":     map[string]string{"repo": "owner/alpha"},
			"prompt":   "Valid work",
			"harness":  tc.harnessName,
			"model":    tc.model,
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("POST /machinist/run (%s) = %d: %s, want 201", tc.key, resp.StatusCode, body)
		}
	}
	ticketsAfterValidRuns := ticketCount()

	// 2. POST /api/v1/automations rejects cross-harness override without persisting.
	resp, body := rf.call(t, http.MethodPost, "/api/v1/automations", rf.token, map[string]any{
		"name":     "bad-auto",
		"repo":     "owner/alpha",
		"pipeline": "default",
		"prompt":   "Nightly work",
		"harness":  "claude",
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "codex_sandbox") {
		t.Fatalf("POST /api/v1/automations = %d: %s, want 400 mentioning codex_sandbox", resp.StatusCode, body)
	}
	if got := automationCount(); got != 0 {
		t.Fatalf("rejected POST /api/v1/automations persisted %d automations", got)
	}

	// Create valid automation (same-harness codex + model).
	resp, body = rf.call(t, http.MethodPost, "/api/v1/automations", rf.token, map[string]any{
		"name":     "good-auto",
		"repo":     "owner/alpha",
		"pipeline": "default",
		"prompt":   "Nightly work",
		"harness":  "codex",
		"model":    "gpt-5.1-codex",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/automations (valid) = %d: %s, want 201", resp.StatusCode, body)
	}

	// 3. PUT /api/v1/automations/{name} rejects cross-harness override without mutating saved automation.
	resp, body = rf.call(t, http.MethodPut, "/api/v1/automations/good-auto", rf.token, map[string]any{
		"repo":     "owner/alpha",
		"pipeline": "scripted",
		"prompt":   "Changed prompt",
		"harness":  "claude",
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "codex_sandbox") {
		t.Fatalf("PUT /api/v1/automations/good-auto = %d: %s, want 400 mentioning codex_sandbox", resp.StatusCode, body)
	}
	saved, err := rf.store.Automations(t.Context())
	if err != nil || len(saved) != 1 || saved[0].Harness != "codex" || saved[0].Preset != "default" {
		t.Fatalf("saved automation mutated on rejected PUT: %+v, err=%v", saved, err)
	}

	// Valid PUT (model-only override) succeeds.
	resp, body = rf.call(t, http.MethodPut, "/api/v1/automations/good-auto", rf.token, map[string]any{
		"repo":     "owner/alpha",
		"pipeline": "default",
		"prompt":   "Nightly work updated",
		"model":    "gpt-5.2-codex",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/v1/automations/good-auto (valid) = %d: %s, want 200", resp.StatusCode, body)
	}

	// 4. POST /api/v1/automations/{name}/run rejects cross-harness override without creating a ticket.
	resp, body = rf.call(t, http.MethodPost, "/api/v1/automations/good-auto/run", rf.token, map[string]any{
		"harness": "claude",
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "codex_sandbox") {
		t.Fatalf("POST /api/v1/automations/good-auto/run = %d: %s, want 400 mentioning codex_sandbox", resp.StatusCode, body)
	}
	if got := ticketCount(); got != ticketsAfterValidRuns {
		t.Fatalf("rejected automation run created a ticket (got %d, want %d)", got, ticketsAfterValidRuns)
	}

	// Also reject overriding pipeline to sandboxed while inheriting claude from a plain automation.
	resp, body = rf.call(t, http.MethodPost, "/api/v1/automations", rf.token, map[string]any{
		"name":     "plain-claude",
		"repo":     "owner/alpha",
		"pipeline": "plain",
		"prompt":   "Plain claude work",
		"harness":  "claude",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create plain-claude = %d: %s", resp.StatusCode, body)
	}
	resp, body = rf.call(t, http.MethodPost, "/api/v1/automations/plain-claude/run", rf.token, map[string]any{
		"pipeline": "default",
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "codex_sandbox") {
		t.Fatalf("POST /api/v1/automations/plain-claude/run (switch pipeline) = %d: %s, want 400 mentioning codex_sandbox", resp.StatusCode, body)
	}
	if got := ticketCount(); got != ticketsAfterValidRuns {
		t.Fatalf("rejected pipeline-switch automation run created a ticket")
	}

	// Valid automation run with codex override succeeds.
	resp, body = rf.call(t, http.MethodPost, "/api/v1/automations/good-auto/run", rf.token, map[string]any{
		"harness": "codex",
		"model":   "gpt-5.2-codex",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/automations/good-auto/run (valid) = %d: %s, want 201", resp.StatusCode, body)
	}
	ticketsBeforeMCP := ticketCount()

	// 5. POST /mcp (run_job) rejects both custom job and automation cross-harness overrides.
	res := rf.mcpTool(t, rf.token, "run_job", map[string]any{
		"repo":     "owner/alpha",
		"prompt":   "MCP custom job",
		"pipeline": "default",
		"harness":  "claude",
	})
	if !res.IsError || !strings.Contains(res.Content[0].Text, "codex_sandbox") {
		t.Fatalf("MCP run_job custom = %+v, want IsError mentioning codex_sandbox", res)
	}

	res = rf.mcpTool(t, rf.token, "run_job", map[string]any{
		"automation": "file-good",
		"harness":    "agy",
	})
	if !res.IsError || !strings.Contains(res.Content[0].Text, "codex_sandbox") {
		t.Fatalf("MCP run_job automation = %+v, want IsError mentioning codex_sandbox", res)
	}
	if got := ticketCount(); got != ticketsBeforeMCP {
		t.Fatalf("rejected MCP run_job created tickets (got %d, want %d)", got, ticketsBeforeMCP)
	}

	// Valid MCP run_job with codex and model-only overrides succeed.
	okCustom := rf.mcpTool(t, rf.token, "run_job", map[string]any{
		"repo":     "owner/alpha",
		"prompt":   "MCP valid custom job",
		"pipeline": "default",
		"harness":  "codex",
		"model":    "gpt-5.2-codex",
	})
	if okCustom.IsError {
		t.Fatalf("MCP run_job valid custom failed: %+v", okCustom)
	}
	okAuto := rf.mcpTool(t, rf.token, "run_job", map[string]any{
		"automation": "file-good",
		"model":      "gpt-5.2-codex",
	})
	if okAuto.IsError {
		t.Fatalf("MCP run_job valid automation failed: %+v", okAuto)
	}
}

func TestTicketDetailDoesNotMaskConflictingLegacyHarnessAsCodex(t *testing.T) {
	rf := newCodexSandboxFixture(t)

	// Simulate a legacy ticket stored directly in the DB with a conflicting cross-harness override.
	legacy, _, err := rf.store.CreateTicket(t.Context(), tickets.NewTicket{
		Source:    "run",
		Origin:    tickets.OriginAPI,
		Repo:      "owner/alpha",
		Title:     "Legacy conflicting ticket",
		Body:      "Stored before validation existed",
		Agent:     "default",
		Harness:   "claude",
		CreatedBy: "alice",
		SourceKey: "run:legacy-conflict",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a claude-only online runner and a queued run on the legacy ticket
	// to ensure waiting_for does not falsely claim it is waiting for codex.
	if err := rf.store.RecordRunner(t.Context(), "claude-runner", "local", []string{"claude"}, nil, 1, true); err != nil {
		t.Fatal(err)
	}
	if err := rf.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}

	resp, body := rf.call(t, http.MethodGet, "/api/v1/tickets/"+legacy.ID, rf.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/tickets/%s = %d: %s", legacy.ID, resp.StatusCode, body)
	}
	var detail struct {
		Steps      []stepView `json:"steps"`
		WaitingFor []string   `json:"waiting_for"`
	}
	if err := json.Unmarshal(body, &detail); err != nil {
		t.Fatalf("decode ticket detail: %v", err)
	}
	if len(detail.Steps) != 2 {
		t.Fatalf("steps = %+v, want 2 steps", detail.Steps)
	}
	// Step 0 ("implement") must NOT falsely claim to run on codex.
	for _, ag := range detail.Steps[0].Agents {
		if ag.Harness == "codex" {
			t.Fatalf("implement step masked conflicting claude override as codex: %+v", detail.Steps[0])
		}
	}
	// waiting_for must NOT claim codex is needed.
	for _, h := range detail.WaitingFor {
		if h == "codex" {
			t.Fatalf("waiting_for = %v; must not report codex for conflicting cross-harness override", detail.WaitingFor)
		}
	}
	// Step 1 ("review", non-sandbox) still resolves to claude.
	if len(detail.Steps[1].Agents) != 1 || detail.Steps[1].Agents[0].Harness != "claude" {
		t.Fatalf("review step agents = %+v, want claude", detail.Steps[1].Agents)
	}

	// GET /api/v1/factory reflects the valid factory cleanly.
	fResp, fBody := rf.call(t, http.MethodGet, "/api/v1/factory", rf.token, nil)
	if fResp.StatusCode != http.StatusOK || !strings.Contains(string(fBody), "Sandboxed default.") {
		t.Fatalf("GET /api/v1/factory = %d: %s", fResp.StatusCode, fBody)
	}
}
