package controlplane

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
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
}

func TestListPresetsIncludesTriggerOnStepView(t *testing.T) {
	loaded := &factory.Factory{
		Presets: map[string]factory.Preset{
			"release": {
				Name:        "release",
				Description: "Release.",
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
