package controlplane

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestStepsFitInATokenSkipsTriggers(t *testing.T) {
	preset := factory.Preset{
		Name:    "release",
		Timeout: 2 * time.Hour,
		Steps: []runner.Step{
			{Name: "build", Run: "build.sh", TimeoutMillis: (30 * time.Minute).Milliseconds()},
			{Name: "trigger-deploy", Trigger: &runner.Trigger{Preset: "deploy", Vars: map[string]string{"environment": "staging"}}},
		},
	}
	if err := stepsFitInAToken("release", preset, 2*time.Hour); err != nil {
		t.Fatalf("stepsFitInAToken rejected preset with trigger step: %v", err)
	}
}

func TestPresetsEqualComparesTriggerValues(t *testing.T) {
	makePreset := func(trigger *runner.Trigger) factory.Preset {
		return factory.Preset{
			Name:        "release",
			Description: "Release.",
			Steps: []runner.Step{
				{Name: "build", Run: "build.sh"},
				{Name: "deploy", Trigger: trigger},
			},
		}
	}

	a := makePreset(&runner.Trigger{Preset: "deploy", Vars: map[string]string{"environment": "staging"}})
	b := makePreset(&runner.Trigger{Preset: "deploy", Vars: map[string]string{"environment": "staging"}})
	if !presetsEqual(a, b) {
		t.Fatal("distinct *runner.Trigger pointers with equal values should compare equal")
	}

	c := makePreset(&runner.Trigger{Preset: "deploy-v2", Vars: map[string]string{"environment": "staging"}})
	if presetsEqual(a, c) {
		t.Fatal("presetsEqual failed to detect trigger preset change")
	}

	d := makePreset(&runner.Trigger{Preset: "deploy", Vars: map[string]string{"environment": "production"}})
	if presetsEqual(a, d) {
		t.Fatal("presetsEqual failed to detect trigger vars change")
	}

	e := makePreset(nil)
	if presetsEqual(a, e) {
		t.Fatal("presetsEqual failed to detect trigger vs nil difference")
	}

	omA := factory.Preset{
		Name:        "feature",
		Description: "Feature.",
		OnMerge: []factory.TriggerSpec{
			{Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
		},
		Steps: []runner.Step{{Name: "build", Run: "build.sh"}},
	}
	omB := factory.Preset{
		Name:        "feature",
		Description: "Feature.",
		OnMerge: []factory.TriggerSpec{
			{Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
		},
		Steps: []runner.Step{{Name: "build", Run: "build.sh"}},
	}
	if !presetsEqual(omA, omB) {
		t.Fatal("equal OnMerge slices should compare equal")
	}
	omDiffPreset := omB
	omDiffPreset.OnMerge = []factory.TriggerSpec{{Preset: "deploy-v2", Vars: map[string]string{"environment": "staging"}}}
	if presetsEqual(omA, omDiffPreset) {
		t.Fatal("presetsEqual failed to detect OnMerge preset change")
	}
	omDiffVars := omB
	omDiffVars.OnMerge = []factory.TriggerSpec{{Preset: "deploy", Vars: map[string]string{"environment": "production"}}}
	if presetsEqual(omA, omDiffVars) {
		t.Fatal("presetsEqual failed to detect OnMerge vars change")
	}
	omEmpty := omB
	omEmpty.OnMerge = nil
	if presetsEqual(omA, omEmpty) {
		t.Fatal("presetsEqual failed to detect OnMerge removal")
	}
}

func TestListPresetsIncludesTriggerOnStepView(t *testing.T) {
	loaded := &factory.Factory{
		Presets: map[string]factory.Preset{
			"release": {
				Name:        "release",
				Description: "Release.",
				OnMerge: []factory.TriggerSpec{
					{Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
				},
				Steps: []runner.Step{
					{Name: "build", Run: "build.sh"},
					{Name: "start-deploy", Trigger: &runner.Trigger{Preset: "deploy", Vars: map[string]string{"environment": "staging"}}},
				},
			},
		},
	}
	srv := &Server{
		presets: presetViews(loaded),
		factory: loaded,
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/presets", nil)
	rec := httptest.NewRecorder()
	srv.listPresets(rec, req, "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Presets []presetView `json:"presets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	triggerStep := resp.Presets[0].Steps[1]
	if triggerStep.Name != "start-deploy" || triggerStep.Trigger == nil || triggerStep.Trigger.Preset != "deploy" || triggerStep.Trigger.Vars["environment"] != "staging" {
		t.Fatalf("triggerStep = %+v", triggerStep)
	}
	if len(resp.Presets[0].OnMerge) != 1 || resp.Presets[0].OnMerge[0].Preset != "deploy" || resp.Presets[0].OnMerge[0].Vars["environment"] != "staging" {
		t.Fatalf("onMerge = %+v", resp.Presets[0].OnMerge)
	}
}

func TestTriggerParentChildHTTPAndMCP(t *testing.T) {
	defaultEnv := "dev"
	fac := &factory.Factory{
		Presets: map[string]factory.Preset{
			"default": {
				Name:        "default",
				Description: "Parent preset.",
				Inputs: map[string]factory.Input{
					"environment": {Description: "Env", Default: &defaultEnv},
				},
				Steps: []runner.Step{
					{Name: "build", Run: "true"},
					{Name: "start-deploy", Trigger: &runner.Trigger{Preset: "deploy", Vars: map[string]string{"environment": "staging"}}},
				},
			},
			"deploy": {
				Name:        "deploy",
				Description: "Deploy preset.",
				Inputs: map[string]factory.Input{
					"environment": {Description: "Target env"},
				},
				Steps: []runner.Step{
					{Name: "deploy", Run: "true"},
				},
			},
		},
		Files: map[string]string{},
	}

	f := newFixture(t)
	f.server.factory = fac
	f.server.engine.Factory = fac
	f.server.intake.Update("default", []string{"owner/repo"}, fac.Preset)

	// Start parent job via POST /machinist/run.
	resp, body := f.call(t, http.MethodPost, "/machinist/run", f.token, map[string]any{
		"key":    "trigger-http-parent",
		"preset": "default",
		"vars":   map[string]string{"repo": "owner/repo", "environment": "dev"},
		"prompt": "Ship trigger test",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("start parent status = %d: %s", resp.StatusCode, body)
	}
	var parentJob job
	if err := json.Unmarshal(body, &parentJob); err != nil {
		t.Fatal(err)
	}

	// Queue, assign, and complete parent run with trigger handoff.
	if _, err := f.store.QueueRun(t.Context(), parentJob.ID, protocol.StepsHarness); err != nil {
		t.Fatal(err)
	}
	runReq, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || runReq == nil {
		t.Fatalf("Assign = %+v, err = %v", runReq, err)
	}
	// A run that produced nothing but a report now fails (no pull request
	// attached); seed one so the run ends pr_ready and its trigger fires.
	f.github.SetBranchPR("machinist/"+parentJob.ID, 7, "OPEN", false)
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+runReq.RunID+"/complete", f.token, protocol.Completion{
		State:  tickets.RunSucceeded,
		Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Built."},
		Triggers: []protocol.TriggerRequest{
			{Step: "start-deploy", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
		},
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete status = %d: %s", resp.StatusCode, body)
	}

	// 1. Check GET /api/v1/tickets/{parent} includes children.
	resp, body = f.call(t, http.MethodGet, "/api/v1/tickets/"+parentJob.ID, f.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET ticket parent status = %d: %s", resp.StatusCode, body)
	}
	var parentTicketDetail struct {
		Ticket   tickets.Ticket `json:"ticket"`
		ParentID string         `json:"parent_id"`
		Children []childJobView `json:"children"`
	}
	if err := json.Unmarshal(body, &parentTicketDetail); err != nil {
		t.Fatal(err)
	}
	if parentTicketDetail.ParentID != "" {
		t.Fatalf("parent should have empty parent_id, got %q", parentTicketDetail.ParentID)
	}
	if len(parentTicketDetail.Children) != 1 {
		t.Fatalf("parent ticket children = %+v, want 1", parentTicketDetail.Children)
	}
	child := parentTicketDetail.Children[0]
	if child.Preset != "deploy" || child.State != JobQueued || child.Title != "Ship trigger test" {
		t.Fatalf("child view = %+v", child)
	}

	// 2. Check GET /api/v1/tickets/{child} includes parent_id and ticket.parent_ticket_id.
	resp, body = f.call(t, http.MethodGet, "/api/v1/tickets/"+child.ID, f.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET ticket child status = %d: %s", resp.StatusCode, body)
	}
	var childTicketDetail struct {
		Ticket   tickets.Ticket `json:"ticket"`
		ParentID string         `json:"parent_id"`
		Children []childJobView `json:"children"`
	}
	if err := json.Unmarshal(body, &childTicketDetail); err != nil {
		t.Fatal(err)
	}
	if childTicketDetail.ParentID != parentJob.ID || childTicketDetail.Ticket.ParentTicketID != parentJob.ID {
		t.Fatalf("child parent link = (%q, %q), want %q", childTicketDetail.ParentID, childTicketDetail.Ticket.ParentTicketID, parentJob.ID)
	}
	if childTicketDetail.Ticket.Origin != tickets.OriginTrigger || childTicketDetail.Ticket.Vars["environment"] != "staging" {
		t.Fatalf("child ticket = %+v", childTicketDetail.Ticket)
	}

	// 3. Check GET /machinist/jobs/{parent} and GET /machinist/jobs/{child}.
	resp, body = f.call(t, http.MethodGet, "/machinist/jobs/"+parentJob.ID, f.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET job parent status = %d: %s", resp.StatusCode, body)
	}
	var gotParentJob job
	if err := json.Unmarshal(body, &gotParentJob); err != nil {
		t.Fatal(err)
	}
	if len(gotParentJob.Children) != 1 || gotParentJob.Children[0].ID != child.ID || gotParentJob.Children[0].Preset != "deploy" {
		t.Fatalf("GET /machinist/jobs/{parent} children = %+v", gotParentJob.Children)
	}

	resp, body = f.call(t, http.MethodGet, "/machinist/jobs/"+child.ID, f.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET job child status = %d: %s", resp.StatusCode, body)
	}
	var gotChildJob job
	if err := json.Unmarshal(body, &gotChildJob); err != nil {
		t.Fatal(err)
	}
	if gotChildJob.ParentID != parentJob.ID || gotChildJob.Source != tickets.OriginTrigger {
		t.Fatalf("GET /machinist/jobs/{child} = %+v", gotChildJob)
	}

	// 4. Check MCP get_job on parent and child.
	mcpParentDetail := decodeMCPToolJSON[mcpJobDetail](t, f.mcpTool(t, f.token, "get_job", map[string]any{"id": parentJob.ID}))
	if len(mcpParentDetail.Children) != 1 || mcpParentDetail.Children[0].ID != child.ID || mcpParentDetail.Children[0].Preset != "deploy" || mcpParentDetail.Children[0].State != JobQueued {
		t.Fatalf("MCP get_job parent children = %+v", mcpParentDetail.Children)
	}

	mcpChildDetail := decodeMCPToolJSON[mcpJobDetail](t, f.mcpTool(t, f.token, "get_job", map[string]any{"id": child.ID}))
	if mcpChildDetail.ParentID != parentJob.ID || mcpChildDetail.Source != tickets.OriginTrigger {
		t.Fatalf("MCP get_job child = %+v", mcpChildDetail)
	}
}

func TestReloadRejectsTriggerCycle(t *testing.T) {
	f := newReloadFixture(t)
	presetsDir := filepath.Join(f.factoryDir, "presets")
	if err := os.WriteFile(filepath.Join(presetsDir, "a.yaml"), []byte("description: A.\nsteps:\n  - name: to-b\n    trigger: b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(presetsDir, "b.yaml"), []byte("description: B.\nsteps:\n  - name: to-a\n    trigger: a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := f.server.Reload(t.Context())
	if err == nil || !strings.Contains(err.Error(), "trigger cycle") {
		t.Fatalf("Reload() err = %v, want trigger cycle error", err)
	}
}

func TestReloadRejectsCombinedTriggerAndOnMergeCycle(t *testing.T) {
	f := newReloadFixture(t)
	presetsDir := filepath.Join(f.factoryDir, "presets")
	if err := os.WriteFile(filepath.Join(presetsDir, "a.yaml"), []byte("description: A.\non_merge:\n  preset: b\nsteps:\n  - name: work\n    run: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(presetsDir, "b.yaml"), []byte("description: B.\nsteps:\n  - name: to-a\n    trigger: a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := f.server.Reload(t.Context())
	if err == nil || !strings.Contains(err.Error(), "trigger cycle") {
		t.Fatalf("Reload() err = %v, want trigger cycle error", err)
	}
}

func TestMidRunReloadPreservesInFlightTriggerViaHTTP(t *testing.T) {
	rf := newReloadFixture(t)
	runnerToken := rf.newToken(t, "runner-1", tickets.RoleRunner)

	// Install parent preset with a trigger step and child deploy preset.
	presetsDir := filepath.Join(rf.factoryDir, "presets")
	writeFile(t, filepath.Join(presetsDir, "deploy.yaml"), "description: Deploy.\ninputs:\n  env:\n    description: Target env\nsteps:\n  - name: deploy\n    run: echo deploy\n")
	writeFile(t, filepath.Join(presetsDir, "default.yaml"), "description: Default with trigger.\nsteps:\n  - name: build\n    run: echo build\n  - name: start-deploy\n    trigger:\n      preset: deploy\n      vars:\n        env: staging\n")
	if status, _, errMsg := rf.postReload(t, rf.token); status != http.StatusOK {
		t.Fatalf("initial reload = %d %q", status, errMsg)
	}

	// Start parent job and assign run to runner.
	resp, body := rf.call(t, http.MethodPost, "/machinist/run", rf.token, map[string]any{
		"key":    "mid-run-http-trigger",
		"preset": "default",
		"vars":   map[string]string{"repo": "owner/alpha"},
		"prompt": "Ship with mid-run reload",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("run = %d: %s", resp.StatusCode, body)
	}
	var parent job
	if err := json.Unmarshal(body, &parent); err != nil {
		t.Fatal(err)
	}
	if err := rf.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	resp, body = rf.call(t, http.MethodPost, "/api/v1/runners/poll", runnerToken, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("poll = %d: %s", resp.StatusCode, body)
	}
	var runReq runner.RunRequest
	if err := json.Unmarshal(body, &runReq); err != nil {
		t.Fatal(err)
	}

	// Reload mid-run: remove the trigger step from default.yaml.
	writeFile(t, filepath.Join(presetsDir, "default.yaml"), "description: Default without trigger.\nsteps:\n  - name: build\n    run: echo build-v2\n")
	if status, _, errMsg := rf.postReload(t, rf.token); status != http.StatusOK {
		t.Fatalf("mid-run reload = %d %q", status, errMsg)
	}

	// Complete the in-flight run with its pre-reload trigger step. A seeded
	// pull request keeps the run out of the new no-op failure and lets the
	// trigger fire.
	rf.github.SetBranchPR("machinist/"+parent.ID, 7, "OPEN", false)
	if resp, body := rf.call(t, http.MethodPost, "/api/v1/runs/"+runReq.RunID+"/complete", runnerToken, protocol.Completion{
		State:  tickets.RunSucceeded,
		Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Built."},
		Triggers: []protocol.TriggerRequest{
			{Step: "start-deploy", Preset: "deploy", Vars: map[string]string{"env": "staging"}},
		},
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete = %d: %s", resp.StatusCode, body)
	}

	children, err := rf.store.ChildTickets(t.Context(), parent.ID)
	if err != nil || len(children) != 1 || children[0].Agent != "deploy" || children[0].Vars["env"] != "staging" {
		t.Fatalf("children after mid-run reload = %+v (err=%v), want 1 deploy child", children, err)
	}
}

func TestOnMergeControlPlaneFakeGHCapturesMergeSHA(t *testing.T) {
	fac := &factory.Factory{
		Presets: map[string]factory.Preset{
			"default": {
				Name:        "default",
				Description: "Feature with on_merge.",
				OnMerge: []factory.TriggerSpec{
					{Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
				},
				Steps: []runner.Step{
					{Name: "build", Run: "true"},
				},
			},
			"deploy": {
				Name:        "deploy",
				Description: "Deploy preset.",
				Inputs: map[string]factory.Input{
					"environment": {Description: "Target env"},
				},
				Steps: []runner.Step{
					{Name: "deploy", Run: "true"},
				},
			},
		},
		Files: map[string]string{},
	}

	f := newFixture(t)
	f.server.factory = fac
	f.server.engine.Factory = fac
	f.server.engine.AutoMerge = true
	f.server.intake.Update("default", []string{"owner/repo"}, fac.Preset)

	// Start parent job and hand over PR #7 to control-plane auto-merge via fakegh.
	resp, body := f.call(t, http.MethodPost, "/machinist/run", f.token, map[string]any{
		"key":    "on-merge-e2e-auto",
		"preset": "default",
		"vars":   map[string]string{"repo": "owner/repo"},
		"prompt": "Auto-merge deploy test",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("start parent status = %d: %s", resp.StatusCode, body)
	}
	var parentJob job
	if err := json.Unmarshal(body, &parentJob); err != nil {
		t.Fatal(err)
	}
	parentTicket, err := f.store.Ticket(t.Context(), parentJob.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.github.SetBranchPR(parentTicket.Branch(), 7, "OPEN", false)
	f.github.SetMergeSHA(7, "e2eautomerge1234567890")

	if _, err := f.store.QueueRun(t.Context(), parentJob.ID, protocol.StepsHarness); err != nil {
		t.Fatal(err)
	}
	runReq, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || runReq == nil {
		t.Fatalf("Assign = %+v, err = %v", runReq, err)
	}
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+runReq.RunID+"/complete", f.token, protocol.Completion{
		State:  tickets.RunSucceeded,
		Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Opened PR #7."},
		Ship:   &protocol.Ship{Verdict: ship.Accepted, Head: "fakehead"},
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete status = %d: %s", resp.StatusCode, body)
	}

	// CheckPRs auto-merges via ghclient.MergePR -> pr view --json mergeCommit -> fires on_merge with MergeSHA.
	if err := f.server.engine.CheckPRs(t.Context()); err != nil {
		t.Fatalf("CheckPRs: %v", err)
	}
	children, err := f.store.ChildTickets(t.Context(), parentJob.ID)
	if err != nil || len(children) != 1 {
		t.Fatalf("children = %+v (err=%v), want 1", children, err)
	}
	if children[0].MergeSHA != "e2eautomerge1234567890" || children[0].Agent != "deploy" || children[0].Vars["environment"] != "staging" {
		t.Fatalf("auto-merged child = %+v", children[0])
	}

	// GET /api/v1/tickets/{parent} reports trigger_origin="on_merge" and planned pending steps.
	resp, body = f.call(t, http.MethodGet, "/api/v1/tickets/"+parentJob.ID, f.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET parent ticket status = %d: %s", resp.StatusCode, body)
	}
	var detail struct {
		Children []childJobView `json:"children"`
	}
	if err := json.Unmarshal(body, &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Children) != 1 {
		t.Fatalf("children = %+v, want 1", detail.Children)
	}
	if detail.Children[0].TriggerOrigin != "on_merge" {
		t.Fatalf("child TriggerOrigin = %q, want on_merge", detail.Children[0].TriggerOrigin)
	}
	if len(detail.Children[0].Steps) != 1 || detail.Children[0].Steps[0].Name != "deploy" || detail.Children[0].Steps[0].State != "pending" {
		t.Fatalf("child Steps = %+v, want [{deploy pending}]", detail.Children[0].Steps)
	}
}

func TestChildJobViewsEnrichedLifecycle(t *testing.T) {
	fac := &factory.Factory{
		Presets: map[string]factory.Preset{
			"default": {
				Name:        "default",
				Description: "Parent preset.",
				Steps: []runner.Step{
					{Name: "build", Run: "true"},
					{Name: "start-deploy", Trigger: &runner.Trigger{Preset: "deploy"}},
				},
			},
			"deploy": {
				Name:        "deploy",
				Description: "Gated deploy preset.",
				Steps: []runner.Step{
					{Name: "checkout", Run: "true"},
					{Name: "stage", Run: "true"},
					{Name: "approve-prod", Gate: &runner.Gate{Message: "Promote to production?"}},
					{Name: "prod", Run: "true"},
				},
			},
		},
		Files: map[string]string{},
	}

	f := newFixture(t)
	f.server.factory = fac
	f.server.engine.Factory = fac
	f.server.intake.Update("default", []string{"owner/repo"}, fac.Preset)

	deployToken1, err := f.store.CreateToken(t.Context(), "vm-deploy-1", tickets.RoleAll)
	if err != nil {
		t.Fatal(err)
	}
	deployToken2, err := f.store.CreateToken(t.Context(), "vm-deploy-2", tickets.RoleAll)
	if err != nil {
		t.Fatal(err)
	}

	// Start and complete parent job, triggering deploy child.
	resp, body := f.call(t, http.MethodPost, "/machinist/run", f.token, map[string]any{
		"key":    "enriched-child-parent",
		"preset": "default",
		"vars":   map[string]string{"repo": "owner/repo"},
		"prompt": "Release v2",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("start parent status = %d: %s", resp.StatusCode, body)
	}
	var parentJob job
	if err := json.Unmarshal(body, &parentJob); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.QueueRun(t.Context(), parentJob.ID, protocol.StepsHarness); err != nil {
		t.Fatal(err)
	}
	parentReq, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || parentReq == nil {
		t.Fatalf("Assign parent = %+v, err = %v", parentReq, err)
	}
	// A seeded pull request keeps the parent run out of the new no-op
	// failure so its trigger fires and the child exists to be enriched.
	f.github.SetBranchPR("machinist/"+parentJob.ID, 7, "OPEN", false)
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+parentReq.RunID+"/complete", f.token, protocol.Completion{
		State:    tickets.RunSucceeded,
		Report:   &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Built."},
		Triggers: []protocol.TriggerRequest{{Step: "start-deploy", Preset: "deploy"}},
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete parent status = %d: %s", resp.StatusCode, body)
	}

	fetchChild := func(t *testing.T) childJobView {
		t.Helper()
		resp, body := f.call(t, http.MethodGet, "/api/v1/tickets/"+parentJob.ID, f.token, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET parent ticket status = %d: %s", resp.StatusCode, body)
		}
		var detail struct {
			Children []childJobView `json:"children"`
		}
		if err := json.Unmarshal(body, &detail); err != nil {
			t.Fatal(err)
		}
		if len(detail.Children) != 1 {
			t.Fatalf("children = %+v, want 1", detail.Children)
		}
		return detail.Children[0]
	}

	// 1. Queued: trigger_origin is the step name, steps are all pending, runner empty.
	child := fetchChild(t)
	if child.Preset != "deploy" || child.State != JobQueued || child.Title != "Release v2" || child.TriggerOrigin != "start-deploy" || child.Runner != "" {
		t.Fatalf("queued child = %+v", child)
	}
	if len(child.Steps) != 4 || child.Steps[0].State != "pending" || child.Steps[3].State != "pending" {
		t.Fatalf("queued child steps = %+v", child.Steps)
	}

	// 2. Running: runner is assigned and live started step events drive step states.
	if _, err := f.store.QueueRun(t.Context(), child.ID, protocol.StepsHarness); err != nil {
		t.Fatal(err)
	}
	childReq1, err := f.server.engine.Assign(t.Context(), "vm-deploy-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || childReq1 == nil {
		t.Fatalf("Assign child run 1 = %+v, err = %v", childReq1, err)
	}
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+childReq1.RunID+"/events", deployToken1, protocol.RunEventBatch{
		Events: []json.RawMessage{
			json.RawMessage(`{"sequence":1,"time":"2026-11-29T10:00:00Z","type":"step.started","message":"name=checkout"}`),
			json.RawMessage(`{"sequence":2,"time":"2026-11-29T10:00:02Z","type":"step.started","message":"name=stage"}`),
		},
	}); resp.StatusCode != http.StatusOK {
		t.Fatalf("events status = %d: %s", resp.StatusCode, body)
	}
	child = fetchChild(t)
	if child.State != JobRunning || child.Runner != "vm-deploy-1" {
		t.Fatalf("running child = %+v", child)
	}
	wantRunning := []string{"succeeded", "running", "pending", "pending"}
	for i, want := range wantRunning {
		if child.Steps[i].State != want {
			t.Fatalf("running step[%d] (%s) = %q, want %q (all=%+v)", i, child.Steps[i].Name, child.Steps[i].State, want, child.Steps)
		}
	}

	// 3. Waiting at gate: exposes gate_step, gate_message, pre-gate durations, and pending post-gate step.
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+childReq1.RunID+"/complete", deployToken1, protocol.Completion{
		State:      tickets.RunWaiting,
		GateStep:   "approve-prod",
		Checkpoint: &protocol.Checkpoint{Patch: []byte("stage-patch")},
		Stages: []protocol.StageResult{
			{Name: "checkout", Kind: "step", State: "succeeded", DurationMillis: 2000},
			{Name: "stage", Kind: "step", State: "succeeded", DurationMillis: 5000},
			{Name: "approve-prod", Kind: "gate", State: protocol.StageWaiting},
			{Name: "prod", Kind: "step", State: protocol.StageSkipped},
		},
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete child waiting status = %d: %s", resp.StatusCode, body)
	}
	child = fetchChild(t)
	if child.State != JobWaiting || child.GateStep != "approve-prod" || child.GateMessage != "Promote to production?" || child.Runner != "vm-deploy-1" {
		t.Fatalf("waiting child = %+v", child)
	}
	wantWaiting := []childStepView{
		{Name: "checkout", State: "succeeded", DurationMillis: 2000},
		{Name: "stage", State: "succeeded", DurationMillis: 5000},
		{Name: "approve-prod", State: "waiting"},
		{Name: "prod", State: "pending"},
	}
	if !slices.Equal(child.Steps, wantWaiting) {
		t.Fatalf("waiting child steps = %+v, want %+v", child.Steps, wantWaiting)
	}

	// 4. Approve gate, resume on a second runner, and finish: steps stitch cleanly with approved gate and summary.
	if resp, body := f.call(t, http.MethodPost, "/api/v1/tickets/"+child.ID+"/approve", f.token, map[string]string{"reason": "Ship it"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("approve child gate status = %d: %s", resp.StatusCode, body)
	}
	if _, err := f.store.QueueRun(t.Context(), child.ID, protocol.StepsHarness); err != nil {
		t.Fatal(err)
	}
	childReq2, err := f.server.engine.Assign(t.Context(), "vm-deploy-2", []string{protocol.StepsHarness}, nil, false)
	if err != nil || childReq2 == nil {
		t.Fatalf("Assign child run 2 = %+v, err = %v", childReq2, err)
	}
	// The child's finishing run needs a landed pull request too, or it ends
	// failed instead of done (the child view shows pr_ready as needs_you).
	f.github.SetBranchPR("machinist/"+child.ID, 8, "MERGED", false)
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+childReq2.RunID+"/complete", deployToken2, protocol.Completion{
		State:  tickets.RunSucceeded,
		Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Promoted to production."},
		Stages: []protocol.StageResult{
			{Name: "checkout", Kind: "step", State: "succeeded", DurationMillis: 1000},
			{Name: "stage", Kind: "step", State: protocol.StageSkipped, Outcome: protocol.StageOutcomeResumed},
			{Name: "approve-prod", Kind: "gate", State: protocol.StageSkipped, Outcome: protocol.StageOutcomeResumed},
			{Name: "prod", Kind: "step", State: "succeeded", DurationMillis: 3000},
		},
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete child run 2 status = %d: %s", resp.StatusCode, body)
	}
	child = fetchChild(t)
	if child.State != JobDone || child.Runner != "vm-deploy-2" || child.Summary != "Promoted to production." || child.GateMessage != "" {
		t.Fatalf("done child = %+v", child)
	}
	wantDone := []childStepView{
		{Name: "checkout", State: "succeeded", DurationMillis: 2000},
		{Name: "stage", State: "succeeded", DurationMillis: 5000},
		{Name: "approve-prod", State: "approved"},
		{Name: "prod", State: "succeeded", DurationMillis: 3000},
	}
	if !slices.Equal(child.Steps, wantDone) {
		t.Fatalf("done child steps = %+v, want %+v", child.Steps, wantDone)
	}
}

func TestChildJobViewsDeniedGateAndFailureSummary(t *testing.T) {
	fac := &factory.Factory{
		Presets: map[string]factory.Preset{
			"default": {
				Name:        "default",
				Description: "Parent preset.",
				Steps: []runner.Step{
					{Name: "trigger-a", Trigger: &runner.Trigger{Preset: "gated"}},
					{Name: "trigger-b", Trigger: &runner.Trigger{Preset: "simple"}},
				},
			},
			"gated": {
				Name:        "gated",
				Description: "Gated child.",
				Steps: []runner.Step{
					{Name: "plan", Run: "true"},
					{Name: "approve", Gate: &runner.Gate{Message: "Proceed?"}},
					{Name: "apply", Run: "true"},
				},
			},
			"simple": {
				Name:        "simple",
				Description: "Simple child.",
				Steps: []runner.Step{
					{Name: "check", Run: "true"},
				},
			},
		},
		Files: map[string]string{},
	}

	f := newFixture(t)
	f.server.factory = fac
	f.server.engine.Factory = fac
	f.server.intake.Update("default", []string{"owner/repo"}, fac.Preset)

	resp, body := f.call(t, http.MethodPost, "/machinist/run", f.token, map[string]any{
		"key":    "child-denied-failed-parent",
		"preset": "default",
		"vars":   map[string]string{"repo": "owner/repo"},
		"prompt": "Check denied and failed children",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("start parent status = %d: %s", resp.StatusCode, body)
	}
	var parentJob job
	if err := json.Unmarshal(body, &parentJob); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.QueueRun(t.Context(), parentJob.ID, protocol.StepsHarness); err != nil {
		t.Fatal(err)
	}
	parentReq, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || parentReq == nil {
		t.Fatalf("Assign parent = %+v, err = %v", parentReq, err)
	}
	// A seeded pull request keeps the parent out of the new no-op failure so
	// its two triggers fire.
	f.github.SetBranchPR("machinist/"+parentJob.ID, 7, "OPEN", false)
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+parentReq.RunID+"/complete", f.token, protocol.Completion{
		State:  tickets.RunSucceeded,
		Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Triggered children."},
		Triggers: []protocol.TriggerRequest{
			{Step: "trigger-a", Preset: "gated"},
			{Step: "trigger-b", Preset: "simple"},
		},
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete parent status = %d: %s", resp.StatusCode, body)
	}

	children, err := f.store.ChildTickets(t.Context(), parentJob.ID)
	if err != nil || len(children) != 2 {
		t.Fatalf("ChildTickets = %+v (err=%v), want 2", children, err)
	}
	gatedID, simpleID := children[0].ID, children[1].ID

	// Pause gated child at gate, then deny it.
	if _, err := f.store.QueueRun(t.Context(), gatedID, protocol.StepsHarness); err != nil {
		t.Fatal(err)
	}
	gatedReq, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || gatedReq == nil {
		t.Fatalf("Assign gated = %+v, err = %v", gatedReq, err)
	}
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+gatedReq.RunID+"/complete", f.token, protocol.Completion{
		State:      tickets.RunWaiting,
		GateStep:   "approve",
		Checkpoint: &protocol.Checkpoint{Patch: []byte("p")},
		Stages: []protocol.StageResult{
			{Name: "plan", Kind: "step", State: "succeeded", DurationMillis: 1500},
			{Name: "approve", Kind: "gate", State: protocol.StageWaiting},
			{Name: "apply", Kind: "step", State: protocol.StageSkipped},
		},
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete gated waiting status = %d: %s", resp.StatusCode, body)
	}
	if resp, body := f.call(t, http.MethodPost, "/api/v1/tickets/"+gatedID+"/deny", f.token, map[string]string{"reason": "Freeze active"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("deny gated status = %d: %s", resp.StatusCode, body)
	}

	// Fail simple child without a report so Summary falls back to LatestMessage.
	if _, err := f.store.QueueRun(t.Context(), simpleID, protocol.StepsHarness); err != nil {
		t.Fatal(err)
	}
	simpleReq, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || simpleReq == nil {
		t.Fatalf("Assign simple = %+v, err = %v", simpleReq, err)
	}
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+simpleReq.RunID+"/complete", f.token, protocol.Completion{
		State: tickets.RunFailed,
		Error: "step check: exit status 1",
		// The report makes this a reported failure, so the child job ends failed
		// at once rather than retrying; this test is about the child job view.
		Report: &protocol.Report{Outcome: protocol.OutcomeFailed, Summary: "step check: exit status 1"},
		Stages: []protocol.StageResult{
			{Name: "check", Kind: "step", State: "failed", DurationMillis: 900, Error: "exit status 1"},
		},
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete simple failed status = %d: %s", resp.StatusCode, body)
	}

	resp, body = f.call(t, http.MethodGet, "/api/v1/tickets/"+parentJob.ID, f.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET parent ticket status = %d: %s", resp.StatusCode, body)
	}
	var detail struct {
		Children []childJobView `json:"children"`
	}
	if err := json.Unmarshal(body, &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Children) != 2 {
		t.Fatalf("children = %+v, want 2", detail.Children)
	}

	denied := detail.Children[0]
	if denied.State != JobCancelled || denied.TriggerOrigin != "trigger-a" || denied.GateMessage != "" || !strings.Contains(denied.Summary, "Freeze active") {
		t.Fatalf("denied child = %+v", denied)
	}
	wantDeniedSteps := []childStepView{
		{Name: "plan", State: "succeeded", DurationMillis: 1500},
		{Name: "approve", State: "denied"},
		{Name: "apply", State: "skipped"},
	}
	if !slices.Equal(denied.Steps, wantDeniedSteps) {
		t.Fatalf("denied child steps = %+v, want %+v", denied.Steps, wantDeniedSteps)
	}

	failed := detail.Children[1]
	if failed.State != JobFailed || failed.TriggerOrigin != "trigger-b" || !strings.Contains(failed.Summary, "exit status 1") {
		t.Fatalf("failed child = %+v", failed)
	}
	if len(failed.Steps) != 1 || failed.Steps[0].Name != "check" || failed.Steps[0].State != "failed" || failed.Steps[0].Error != "exit status 1" {
		t.Fatalf("failed child steps = %+v", failed.Steps)
	}
}

func TestBuildChildStepsApprovedThenCancelledKeepsPostGateStepsSkipped(t *testing.T) {
	preset := []stepView{
		{Name: "plan"},
		{Name: "approve"},
		{Name: "apply"},
	}
	runs := []tickets.Run{
		{
			ID:     "run_1",
			Status: tickets.RunWaiting,
			Stages: []protocol.StageResult{
				{Name: "plan", Kind: "step", State: "succeeded", DurationMillis: 1200},
				{Name: "approve", Kind: "gate", State: protocol.StageWaiting},
				{Name: "apply", Kind: "step", State: protocol.StageSkipped},
			},
		},
	}

	resumingChild := tickets.Ticket{
		State: tickets.StateWorking,
		Gate:  &tickets.Gate{Step: "approve", Decision: tickets.GateDecisionApproved},
	}
	wantResuming := []childStepView{
		{Name: "plan", State: "succeeded", DurationMillis: 1200},
		{Name: "approve", State: "approved"},
		{Name: "apply", State: "pending"},
	}
	if got := buildChildSteps(preset, resumingChild, runs, nil, JobQueued); !slices.Equal(got, wantResuming) {
		t.Fatalf("resuming child steps = %+v, want %+v", got, wantResuming)
	}

	cancelledChild := tickets.Ticket{
		State: tickets.StateCancelled,
		Gate:  &tickets.Gate{Step: "approve", Decision: tickets.GateDecisionApproved},
	}
	wantCancelled := []childStepView{
		{Name: "plan", State: "succeeded", DurationMillis: 1200},
		{Name: "approve", State: "approved"},
		{Name: "apply", State: "skipped"},
	}
	if got := buildChildSteps(preset, cancelledChild, runs, nil, JobCancelled); !slices.Equal(got, wantCancelled) {
		t.Fatalf("cancelled-after-approval child steps = %+v, want %+v", got, wantCancelled)
	}
}

func TestReloadAndHTTPRejectEmptyInheritedTriggerAndOnMergeInputs(t *testing.T) {
	rf := newReloadFixture(t)
	presetsDir := filepath.Join(rf.factoryDir, "presets")
	automationsDir := filepath.Join(rf.factoryDir, "automations")
	if err := os.MkdirAll(automationsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(presetsDir, "deploy.yaml"), `description: Deploy target.
inputs:
  environment:
    description: Required target environment
steps:
  - name: deploy
    run: echo deploy
`)

	// 1. Reload rejects empty inherited default for trigger step.
	writeFile(t, filepath.Join(presetsDir, "default.yaml"), `description: Default with empty inherited default.
inputs:
  environment:
    default: ""
steps:
  - name: build
    run: echo build
  - name: kick-deploy
    trigger: deploy
`)
	if status, _, errMsg := rf.postReload(t, rf.token); status != http.StatusBadRequest || !strings.Contains(errMsg, "requires non-empty input") {
		t.Fatalf("reload with empty inherited trigger default = (%d, %q), want 400 requires non-empty input", status, errMsg)
	}

	// 2. Reload rejects empty inherited default for on_merge rule.
	writeFile(t, filepath.Join(presetsDir, "default.yaml"), `description: Default with empty inherited on_merge default.
inputs:
  environment:
    default: ""
on_merge:
  preset: deploy
steps:
  - name: build
    run: echo build
`)
	if status, _, errMsg := rf.postReload(t, rf.token); status != http.StatusBadRequest || !strings.Contains(errMsg, "requires non-empty input") {
		t.Fatalf("reload with empty inherited on_merge default = (%d, %q), want 400 requires non-empty input", status, errMsg)
	}

	// 3. Reload accepts optional parent inputs with non-empty defaults (trigger, on_merge, extends, chained).
	writeFile(t, filepath.Join(presetsDir, "default.yaml"), `description: Default with trigger and on_merge inheriting staging.
inputs:
  environment:
    default: staging
  notes:
    default: ""
on_merge:
  preset: deploy
steps:
  - name: build
    run: echo build
  - name: kick-deploy
    trigger: deploy
`)
	writeFile(t, filepath.Join(presetsDir, "extended.yaml"), `extends: default
`)
	writeFile(t, filepath.Join(presetsDir, "chained.yaml"), `description: Chained entry preset.
inputs:
  environment:
    default: dev
steps:
  - name: kick-default
    trigger: default
`)
	if status, _, errMsg := rf.postReload(t, rf.token); status != http.StatusOK {
		t.Fatalf("reload with valid non-empty defaults = (%d, %q), want 200", status, errMsg)
	}

	// 4. Reload rejects file automation that overrides inherited required input to "".
	badAutoPath := filepath.Join(automationsDir, "bad.md")
	writeFile(t, badAutoPath, "---\nrepo: owner/alpha\npreset: default\nvars:\n  environment: \"\"\n---\nRun bad deploy.\n")
	if status, _, errMsg := rf.postReload(t, rf.token); status != http.StatusBadRequest || !strings.Contains(errMsg, "must not be empty") {
		t.Fatalf("reload with empty file automation var = (%d, %q), want 400 must not be empty", status, errMsg)
	}
	if err := os.Remove(badAutoPath); err != nil {
		t.Fatal(err)
	}

	// 5. POST /machinist/run rejects empty caller override on default (both explicit and omitted),
	//    extended, and chained presets.
	for _, presetName := range []string{"", "default", "extended", "chained"} {
		resp, body := rf.call(t, http.MethodPost, "/machinist/run", rf.token, map[string]any{
			"key":    "empty-override-" + presetName,
			"preset": presetName,
			"vars":   map[string]string{"repo": "owner/alpha", "environment": ""},
			"prompt": "Empty override should be rejected",
		})
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "must not be empty") {
			t.Fatalf("POST /machinist/run (%q, env=\"\") = (%d, %s), want 400 must not be empty", presetName, resp.StatusCode, body)
		}
	}

	// 6. MCP run_job rejects empty caller override.
	mcpResult := rf.mcpTool(t, rf.token, "run_job", map[string]any{
		"repo":   "owner/alpha",
		"preset": "default",
		"vars":   map[string]string{"environment": ""},
		"prompt": "Empty MCP override should fail",
	})
	if !mcpResult.IsError || !strings.Contains(mcpResult.Content[0].Text, "must not be empty") {
		t.Fatalf("MCP run_job(env=\"\") = %+v, want error containing must not be empty", mcpResult)
	}

	// 7. UI automation create rejects empty caller override; valid creation succeeds;
	//    UI automation update rejects empty override; POST /api/v1/automations/{name}/run rejects empty override.
	resp, body := rf.call(t, http.MethodPost, "/api/v1/automations", rf.token, map[string]any{
		"name":   "deploy-auto",
		"repo":   "owner/alpha",
		"preset": "default",
		"prompt": "Deploy nightly",
		"vars":   map[string]string{"environment": ""},
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "must not be empty") {
		t.Fatalf("POST /api/v1/automations (env=\"\") = (%d, %s), want 400 must not be empty", resp.StatusCode, body)
	}

	resp, body = rf.call(t, http.MethodPost, "/api/v1/automations", rf.token, map[string]any{
		"name":   "deploy-auto",
		"repo":   "owner/alpha",
		"preset": "default",
		"prompt": "Deploy nightly",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/automations (default) = (%d, %s), want 201", resp.StatusCode, body)
	}

	resp, body = rf.call(t, http.MethodPut, "/api/v1/automations/deploy-auto", rf.token, map[string]any{
		"repo":   "owner/alpha",
		"preset": "default",
		"prompt": "Deploy nightly",
		"vars":   map[string]string{"environment": ""},
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "must not be empty") {
		t.Fatalf("PUT /api/v1/automations/deploy-auto (env=\"\") = (%d, %s), want 400 must not be empty", resp.StatusCode, body)
	}

	resp, body = rf.call(t, http.MethodPost, "/api/v1/automations/deploy-auto/run", rf.token, map[string]any{
		"vars": map[string]string{"environment": ""},
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "must not be empty") {
		t.Fatalf("POST /api/v1/automations/deploy-auto/run (env=\"\") = (%d, %s), want 400 must not be empty", resp.StatusCode, body)
	}

	// 8. Submitting default (without empty override) creates the parent job and delivers the child trigger.
	runnerToken := rf.newToken(t, "runner-inherited", tickets.RoleRunner)
	resp, body = rf.call(t, http.MethodPost, "/machinist/run", rf.token, map[string]any{
		"key":    "valid-default-inherited",
		"preset": "default",
		"vars":   map[string]string{"repo": "owner/alpha", "notes": ""},
		"prompt": "Ship with inherited default",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /machinist/run (default) = (%d, %s), want 201", resp.StatusCode, body)
	}
	var parent job
	if err := json.Unmarshal(body, &parent); err != nil {
		t.Fatal(err)
	}
	if err := rf.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	resp, body = rf.call(t, http.MethodPost, "/api/v1/runners/poll", runnerToken, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("poll = (%d, %s)", resp.StatusCode, body)
	}
	var runReq runner.RunRequest
	if err := json.Unmarshal(body, &runReq); err != nil {
		t.Fatal(err)
	}
	// A seeded pull request keeps the run out of the new no-op failure and
	// lets the trigger fire.
	rf.github.SetBranchPR("machinist/"+parent.ID, 7, "OPEN", false)
	if resp, body := rf.call(t, http.MethodPost, "/api/v1/runs/"+runReq.RunID+"/complete", runnerToken, protocol.Completion{
		State:  tickets.RunSucceeded,
		Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Done."},
		Triggers: []protocol.TriggerRequest{
			{Step: "kick-deploy", Preset: "deploy"},
		},
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete = (%d, %s)", resp.StatusCode, body)
	}
	children, err := rf.store.ChildTickets(t.Context(), parent.ID)
	if err != nil || len(children) != 1 || children[0].Agent != "deploy" || children[0].Vars["environment"] != "staging" {
		t.Fatalf("children = %+v (err=%v), want 1 deploy child with environment=staging", children, err)
	}

	// 9. Running the automation without an empty override succeeds with the non-empty default.
	resp, body = rf.call(t, http.MethodPost, "/api/v1/automations/deploy-auto/run", rf.token, map[string]any{})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/automations/deploy-auto/run (default) = (%d, %s), want 201", resp.StatusCode, body)
	}
	var autoTicket tickets.Ticket
	if err := json.Unmarshal(body, &autoTicket); err != nil {
		t.Fatal(err)
	}
	if autoTicket.Vars["environment"] != "staging" {
		t.Fatalf("automation ticket vars = %+v, want environment=staging", autoTicket.Vars)
	}
}
