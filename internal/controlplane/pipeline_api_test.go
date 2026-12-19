package controlplane

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/sources"
	"github.com/owainlewis/machinist/internal/tickets"
)

func multiPipelineFactory() *factory.Factory {
	return &factory.Factory{
		Presets: map[string]factory.Preset{
			"default": {
				Name:        "default",
				Description: "Default pipeline.",
				OnMerge:     []factory.TriggerSpec{{Preset: "deploy"}},
				Steps: []runner.Step{
					{Name: "work", Run: "true"},
					{Name: "trigger-deploy", Trigger: &runner.Trigger{Preset: "deploy"}},
				},
			},
			"fast": {
				Name:        "fast",
				Description: "Fast pipeline.",
				Steps:       []runner.Step{{Name: "work", Run: "true"}},
			},
			"deploy": {
				Name:        "deploy",
				Description: "Deploy pipeline.",
				Steps:       []runner.Step{{Name: "deploy", Run: "true"}},
			},
		},
		Files: map[string]string{},
	}
}

func (f *fixture) useMultiPipelineFactory() {
	fac := multiPipelineFactory()
	f.server.factory = fac
	f.server.presets = presetViews(fac)
	f.server.engine.Factory = fac
	f.server.intake.Update("default", []string{"owner/repo"}, fac.Preset)
}

func TestPipelinesEndpointMatchesPresetsAndExposesTriggerPipelines(t *testing.T) {
	f := newFixture(t)
	f.useMultiPipelineFactory()

	respPipelines, bodyPipelines := f.call(t, http.MethodGet, "/api/v1/pipelines", f.token, nil)
	if respPipelines.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/pipelines status = %d: %s", respPipelines.StatusCode, bodyPipelines)
	}
	respPresets, bodyPresets := f.call(t, http.MethodGet, "/api/v1/presets", f.token, nil)
	if respPresets.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/presets status = %d: %s", respPresets.StatusCode, bodyPresets)
	}
	if string(bodyPipelines) != string(bodyPresets) {
		t.Fatalf("/api/v1/pipelines body != /api/v1/presets body:\npipelines=%s\npresets=%s", bodyPipelines, bodyPresets)
	}

	var payload struct {
		Default   string       `json:"default"`
		Pipelines []presetView `json:"pipelines"`
		Presets   []presetView `json:"presets"`
	}
	if err := json.Unmarshal(bodyPipelines, &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if payload.Default != "default" || len(payload.Pipelines) != 3 || len(payload.Presets) != 3 {
		t.Fatalf("payload = %+v", payload)
	}
	def := payload.Pipelines[0]
	if def.Name != "default" || len(def.OnMerge) != 1 || def.OnMerge[0].Pipeline != "deploy" || def.OnMerge[0].Preset != "deploy" {
		t.Fatalf("default on_merge = %+v", def.OnMerge)
	}
	if trig := def.Steps[1].Trigger; trig == nil || trig.Pipeline != "deploy" || trig.Preset != "deploy" {
		t.Fatalf("default trigger step = %+v", trig)
	}
}

func TestRunAndJobsEndpointsPipelineAliasesAndConflicts(t *testing.T) {
	f := newFixture(t)
	f.useMultiPipelineFactory()

	// POST /machinist/run with primary `pipeline` parameter.
	resp, body := f.call(t, http.MethodPost, "/machinist/run", f.token, map[string]any{
		"key":      "run-with-pipeline",
		"pipeline": "fast",
		"vars":     map[string]string{"repo": "owner/repo"},
		"prompt":   "Run on fast pipeline",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("run with pipeline status = %d: %s", resp.StatusCode, body)
	}
	created := decodeJob(t, body)
	if created.Pipeline != "fast" || created.Preset != "fast" {
		t.Fatalf("created job = %+v, want pipeline=fast preset=fast", created)
	}

	// POST /machinist/run with matching pipeline and preset succeeds.
	resp, body = f.call(t, http.MethodPost, "/machinist/run", f.token, map[string]any{
		"key":      "run-with-matching-both",
		"pipeline": "fast",
		"preset":   "fast",
		"vars":     map[string]string{"repo": "owner/repo"},
		"prompt":   "Run with matching both",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("run with matching both status = %d: %s", resp.StatusCode, body)
	}

	// POST /machinist/run with conflicting pipeline and preset returns 400.
	resp, body = f.call(t, http.MethodPost, "/machinist/run", f.token, map[string]any{
		"key":      "run-conflict",
		"pipeline": "fast",
		"preset":   "default",
		"vars":     map[string]string{"repo": "owner/repo"},
		"prompt":   "Conflicting request",
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "conflicting pipeline") {
		t.Fatalf("run conflict status = %d: %s", resp.StatusCode, body)
	}

	// GET /machinist/jobs and GET /machinist/jobs/{id} include both pipeline and preset.
	resp, body = f.call(t, http.MethodGet, "/machinist/jobs", f.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list jobs status = %d: %s", resp.StatusCode, body)
	}
	var list struct {
		Jobs []job `json:"jobs"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Jobs) != 2 {
		t.Fatalf("list jobs = %+v, err=%v", list, err)
	}
	for _, j := range list.Jobs {
		if j.Pipeline != "fast" || j.Preset != "fast" {
			t.Fatalf("listed job = %+v, want pipeline=fast preset=fast", j)
		}
	}

	got := f.getJob(t, created.ID)
	if got.Pipeline != "fast" || got.Preset != "fast" {
		t.Fatalf("getJob = %+v, want pipeline=fast preset=fast", got)
	}
}

func TestTicketsEndpointPipelineAliasesConflictsAndChildPipeline(t *testing.T) {
	f := newFixture(t)
	f.useMultiPipelineFactory()

	// POST /api/v1/tickets with `pipeline`.
	resp, body := f.call(t, http.MethodPost, "/api/v1/tickets", f.token, map[string]any{
		"request_id": "tk-pipeline",
		"repo":       "owner/repo",
		"pipeline":   "fast",
		"title":      "Ticket with pipeline",
		"body":       "Do it",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/tickets pipeline status = %d: %s", resp.StatusCode, body)
	}
	if tk := decodeTicket(t, body); tk.Agent != "fast" {
		t.Fatalf("ticket.Agent = %q, want fast", tk.Agent)
	}

	// POST /api/v1/tickets with legacy `preset`.
	resp, body = f.call(t, http.MethodPost, "/api/v1/tickets", f.token, map[string]any{
		"request_id": "tk-preset",
		"repo":       "owner/repo",
		"preset":     "fast",
		"title":      "Ticket with preset",
		"body":       "Do it",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/tickets preset status = %d: %s", resp.StatusCode, body)
	}
	if tk := decodeTicket(t, body); tk.Agent != "fast" {
		t.Fatalf("ticket.Agent = %q, want fast", tk.Agent)
	}

	// POST /api/v1/tickets with conflicting pipeline and preset returns 400.
	resp, body = f.call(t, http.MethodPost, "/api/v1/tickets", f.token, map[string]any{
		"request_id": "tk-conflict",
		"repo":       "owner/repo",
		"pipeline":   "fast",
		"preset":     "default",
		"title":      "Conflicting",
		"body":       "Do it",
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "conflicting pipeline") {
		t.Fatalf("POST /api/v1/tickets conflict status = %d: %s", resp.StatusCode, body)
	}

	// POST /api/v1/tickets with unknown pipeline returns 400.
	resp, body = f.call(t, http.MethodPost, "/api/v1/tickets", f.token, map[string]any{
		"request_id": "tk-unknown",
		"repo":       "owner/repo",
		"pipeline":   "nonexistent",
		"title":      "Unknown",
		"body":       "Do it",
	})
	var errBody struct {
		Error string `json:"error"`
	}
	if resp.StatusCode != http.StatusBadRequest || json.Unmarshal(body, &errBody) != nil || !strings.Contains(errBody.Error, `pipeline "nonexistent" does not exist`) {
		t.Fatalf("POST /api/v1/tickets unknown status = %d: %s", resp.StatusCode, body)
	}

	// Trigger a child job and verify GET /api/v1/tickets/{id} returns children[].pipeline alongside children[].preset.
	parentResp, parentBody := f.call(t, http.MethodPost, "/machinist/run", f.token, map[string]any{
		"key":      "parent-child-pipeline",
		"pipeline": "default",
		"vars":     map[string]string{"repo": "owner/repo"},
		"prompt":   "Parent job",
	})
	if parentResp.StatusCode != http.StatusCreated {
		t.Fatalf("parent run status = %d: %s", parentResp.StatusCode, parentBody)
	}
	parent := decodeJob(t, parentBody)
	if _, err := f.store.QueueRun(t.Context(), parent.ID, protocol.StepsHarness); err != nil {
		t.Fatal(err)
	}
	runReq, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || runReq == nil {
		t.Fatalf("Assign = %+v, err = %v", runReq, err)
	}
	// A seeded pull request keeps the run out of the new no-op failure and
	// lets the trigger fire, which is what this test is about.
	f.github.SetBranchPR("machinist/"+parent.ID, 7, "OPEN", false)
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+runReq.RunID+"/complete", f.token, protocol.Completion{
		State:    tickets.RunSucceeded,
		Report:   &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Done."},
		Triggers: []protocol.TriggerRequest{{Step: "trigger-deploy", Preset: "deploy"}},
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete status = %d: %s", resp.StatusCode, body)
	}

	resp, body = f.call(t, http.MethodGet, "/api/v1/tickets/"+parent.ID, f.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/tickets/{id} status = %d: %s", resp.StatusCode, body)
	}
	var detail struct {
		Children []childJobView `json:"children"`
	}
	if err := json.Unmarshal(body, &detail); err != nil || len(detail.Children) != 1 {
		t.Fatalf("detail = %+v, err = %v", detail, err)
	}
	if detail.Children[0].Pipeline != "deploy" || detail.Children[0].Preset != "deploy" {
		t.Fatalf("child = %+v, want pipeline=deploy preset=deploy", detail.Children[0])
	}
}

func TestAutomationsEndpointsPipelineAliasesConflictsAndViews(t *testing.T) {
	f := newFixture(t)
	f.useMultiPipelineFactory()

	// POST /api/v1/automations with `pipeline`.
	resp, body := f.call(t, http.MethodPost, "/api/v1/automations", f.token, map[string]any{
		"name":     "nightly-fast",
		"repo":     "owner/repo",
		"pipeline": "fast",
		"prompt":   "Run fast checks.",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/automations status = %d: %s", resp.StatusCode, body)
	}
	var created tickets.Automation
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatal(err)
	}
	if created.Pipeline != "fast" || created.Preset != "fast" {
		t.Fatalf("created automation = %+v, want pipeline=fast preset=fast", created)
	}

	// POST /api/v1/automations rejects conflicting pipeline and preset.
	resp, body = f.call(t, http.MethodPost, "/api/v1/automations", f.token, map[string]any{
		"name":     "nightly-conflict",
		"repo":     "owner/repo",
		"pipeline": "fast",
		"preset":   "default",
		"prompt":   "Conflict.",
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "conflicting pipeline") {
		t.Fatalf("POST automation conflict = %d: %s", resp.StatusCode, body)
	}

	// PUT /api/v1/automations/{name} with `pipeline` updates automation and rejects conflict.
	resp, body = f.call(t, http.MethodPut, "/api/v1/automations/nightly-fast", f.token, map[string]any{
		"repo":     "owner/repo",
		"pipeline": "default",
		"prompt":   "Run default checks.",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/v1/automations status = %d: %s", resp.StatusCode, body)
	}
	var updated tickets.Automation
	if err := json.Unmarshal(body, &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Pipeline != "default" || updated.Preset != "default" {
		t.Fatalf("updated automation = %+v, want pipeline=default preset=default", updated)
	}

	resp, body = f.call(t, http.MethodPut, "/api/v1/automations/nightly-fast", f.token, map[string]any{
		"repo":     "owner/repo",
		"pipeline": "fast",
		"preset":   "default",
		"prompt":   "Conflict.",
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "conflicting pipeline") {
		t.Fatalf("PUT automation conflict = %d: %s", resp.StatusCode, body)
	}

	// GET /api/v1/automations includes pipeline, preset, and agent.
	resp, body = f.call(t, http.MethodGet, "/api/v1/automations", f.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/automations status = %d: %s", resp.StatusCode, body)
	}
	var listed struct {
		Automations []sources.AutomationStatus `json:"automations"`
	}
	if err := json.Unmarshal(body, &listed); err != nil || len(listed.Automations) != 1 {
		t.Fatalf("listed automations = %+v, err = %v", listed, err)
	}
	if a := listed.Automations[0]; a.Pipeline != "default" || a.Preset != "default" || a.Agent != "default" {
		t.Fatalf("listed automation = %+v", a)
	}

	// POST /api/v1/automations/{name}/run accepts `pipeline` override and rejects conflicting values.
	resp, body = f.call(t, http.MethodPost, "/api/v1/automations/nightly-fast/run", f.token, map[string]any{
		"pipeline": "fast",
		"preset":   "default",
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "conflicting pipeline") {
		t.Fatalf("run automation conflict = %d: %s", resp.StatusCode, body)
	}

	resp, body = f.call(t, http.MethodPost, "/api/v1/automations/nightly-fast/run", f.token, map[string]any{
		"pipeline": "fast",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("run automation with pipeline override = %d: %s", resp.StatusCode, body)
	}
	if tk := decodeTicket(t, body); tk.Agent != "fast" {
		t.Fatalf("run automation ticket.Agent = %q, want fast", tk.Agent)
	}
}

func TestMCPPipelineAliasesConflictsAndViews(t *testing.T) {
	f := newFixture(t)
	f.useMultiPipelineFactory()

	// Seed an automation for list_automations.
	if _, err := f.store.CreateAutomation(t.Context(), tickets.Automation{
		Name:     "nightly",
		Repo:     "owner/repo",
		Pipeline: "fast",
		Prompt:   "Check.",
	}); err != nil {
		t.Fatal(err)
	}

	// tools/list documents pipeline as primary parameter and keeps preset alias.
	tool, ok := findMCPTool("run_job")
	if !ok {
		t.Fatal("run_job tool missing")
	}
	props := tool.InputSchema["properties"].(map[string]any)
	if _, hasPipeline := props["pipeline"]; !hasPipeline {
		t.Fatal("run_job schema missing pipeline property")
	}
	if _, hasPreset := props["preset"]; !hasPreset {
		t.Fatal("run_job schema missing legacy preset property")
	}

	// run_job with pipeline succeeds and returns both pipeline and preset.
	res := f.mcpTool(t, f.token, "run_job", map[string]any{
		"repo":     "owner/repo",
		"prompt":   "Run via MCP pipeline",
		"pipeline": "fast",
	})
	if res.IsError {
		t.Fatalf("run_job with pipeline failed: %s", res.Content[0].Text)
	}
	ran := decodeMCPToolJSON[mcpRunJobResult](t, res)
	if ran.Pipeline != "fast" || ran.Preset != "fast" {
		t.Fatalf("run_job result = pipeline:%q preset:%q", ran.Pipeline, ran.Preset)
	}

	// run_job with legacy preset alias still works.
	res = f.mcpTool(t, f.token, "run_job", map[string]any{
		"repo":   "owner/repo",
		"prompt": "Run via MCP preset",
		"preset": "fast",
	})
	if res.IsError {
		t.Fatalf("run_job with preset failed: %s", res.Content[0].Text)
	}

	// run_job with conflicting pipeline and preset fails cleanly.
	res = f.mcpTool(t, f.token, "run_job", map[string]any{
		"repo":     "owner/repo",
		"prompt":   "Conflict",
		"pipeline": "fast",
		"preset":   "default",
	})
	if !res.IsError || !strings.Contains(res.Content[0].Text, "conflicting pipeline") {
		t.Fatalf("run_job conflict = %+v, want conflicting pipeline error", res)
	}

	// list_jobs includes pipeline and preset.
	listRes := decodeMCPToolJSON[struct {
		Jobs []mcpJobSummary `json:"jobs"`
	}](t, f.mcpTool(t, f.token, "list_jobs", nil))
	if len(listRes.Jobs) < 2 || listRes.Jobs[0].Pipeline != "fast" || listRes.Jobs[0].Preset != "fast" {
		t.Fatalf("list_jobs = %+v", listRes.Jobs)
	}

	// get_job includes pipeline and preset.
	getRes := decodeMCPToolJSON[mcpJobDetail](t, f.mcpTool(t, f.token, "get_job", map[string]any{"id": ran.ID}))
	if getRes.Pipeline != "fast" || getRes.Preset != "fast" {
		t.Fatalf("get_job = pipeline:%q preset:%q", getRes.Pipeline, getRes.Preset)
	}

	// list_automations includes pipeline and preset.
	autoRes := decodeMCPToolJSON[struct {
		Automations []mcpAutomation `json:"automations"`
	}](t, f.mcpTool(t, f.token, "list_automations", nil))
	if len(autoRes.Automations) != 1 || autoRes.Automations[0].Pipeline != "fast" || autoRes.Automations[0].Preset != "fast" {
		t.Fatalf("list_automations = %+v", autoRes.Automations)
	}
}

func TestSettingsEndpointsIncludePipelineAlongsidePreset(t *testing.T) {
	f := newFixture(t)
	f.connect(t)
	f.server.config.Server.DefaultPipeline = "fast"
	f.server.config.GitHubIssues = config.GitHubIssues{
		AllowedUsers: []string{"alice"},
		Pipeline:     "issues-pipe",
		Token:        "ghp_test",
	}
	f.server.githubIssues = &sources.Poller{}
	f.server.config.Linear = config.Linear{
		AppUserID:    "app-1",
		AllowedUsers: []string{"u1"},
		Pipeline:     "linear-pipe",
		Teams:        map[string]string{"ENG": "owner/repo"},
	}
	f.server.linear = &sources.Poller{}

	status, body := f.get(t, "/api/v1/settings/github")
	gh := decodeAs[GitHubSettings](t, status, http.StatusOK, body)
	if gh.GitHubIssues.Pipeline != "issues-pipe" || gh.GitHubIssues.Preset != "issues-pipe" {
		t.Fatalf("github_issues settings = %+v", gh.GitHubIssues)
	}

	status, body = f.get(t, "/api/v1/settings/linear")
	lin := decodeAs[LinearSettings](t, status, http.StatusOK, body)
	if lin.Pipeline != "linear-pipe" || lin.Preset != "linear-pipe" {
		t.Fatalf("linear settings = %+v", lin)
	}
}
