package controlplane

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func getPipelineSource(t *testing.T, rf *reloadFixture, name string) map[string]any {
	t.Helper()
	resp, body := rf.call(t, http.MethodGet, "/api/v1/pipelines/"+name+"/source", rf.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET source %q status = %d: %s", name, resp.StatusCode, body)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

func TestPipelineSourceRoundTrip(t *testing.T) {
	rf := newReloadFixture(t)

	// Create a pipeline with a gate and an on_merge edge.
	create := map[string]any{
		"name": "review-flow",
		"pipeline": map[string]any{
			"description": "Implement, gate, publish.",
			"timeout":     "45m",
			"steps": []map[string]any{
				{"name": "checkout", "run": "checkout.sh"},
				{"name": "implement", "agent": "implement"},
				{"name": "approval", "gate": map[string]any{"message": "Ship it?"}},
				{"name": "publish", "run": "publish.sh"},
			},
			"on_merge": []map[string]any{{"preset": "legacy"}},
		},
	}
	resp, body := rf.call(t, http.MethodPost, "/api/v1/pipelines", rf.token, create)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/pipelines status = %d: %s", resp.StatusCode, body)
	}
	path := filepath.Join(rf.factoryDir, "pipelines", "review-flow.yaml")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("pipeline file was not written: %v", err)
	}

	// The live plane knows about it without a manual reload.
	resp, body = rf.call(t, http.MethodGet, "/api/v1/pipelines", rf.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/pipelines status = %d: %s", resp.StatusCode, body)
	}
	var listed struct {
		Pipelines []presetView `json:"pipelines"`
	}
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, pipeline := range listed.Pipelines {
		if pipeline.Name == "review-flow" {
			found = true
			if len(pipeline.Steps) != 4 {
				t.Fatalf("review-flow steps = %+v", pipeline.Steps)
			}
		}
	}
	if !found {
		t.Fatal("review-flow missing from GET /api/v1/pipelines")
	}

	// Reuse a step from another pipeline: read legacy's source, append its
	// step, and save.
	legacy := getPipelineSource(t, rf, "legacy")
	legacyPipeline, ok := legacy["pipeline"].(map[string]any)
	if !ok {
		t.Fatalf("legacy source = %+v", legacy)
	}
	legacySteps := legacyPipeline["steps"].([]any)

	current := getPipelineSource(t, rf, "review-flow")
	pipeline := current["pipeline"].(map[string]any)
	steps := append(pipeline["steps"].([]any), legacySteps[0])
	pipeline["steps"] = steps
	resp, body = rf.call(t, http.MethodPut, "/api/v1/pipelines/review-flow", rf.token, map[string]any{"pipeline": pipeline})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT status = %d: %s", resp.StatusCode, body)
	}
	updated := getPipelineSource(t, rf, "review-flow")
	updatedSteps := updated["pipeline"].(map[string]any)["steps"].([]any)
	if len(updatedSteps) != 5 {
		t.Fatalf("steps after reuse = %+v", updatedSteps)
	}
	step := updatedSteps[4].(map[string]any)
	if step["name"] != "legacy-step" || step["run"] != "echo legacy-run" {
		t.Fatalf("reused step = %+v", step)
	}

	// A bad edit is rejected and leaves the file untouched.
	pipeline["steps"] = updatedSteps
	pipeline["timeout"] = "not-a-duration"
	resp, _ = rf.call(t, http.MethodPut, "/api/v1/pipelines/review-flow", rf.token, map[string]any{"pipeline": pipeline})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad duration PUT status = %d", resp.StatusCode)
	}
	after := getPipelineSource(t, rf, "review-flow")
	if got := after["pipeline"].(map[string]any)["timeout"]; got != "45m" {
		t.Fatalf("file changed after rejected edit: timeout = %v", got)
	}

	// The default pipeline cannot be deleted, and the file stays.
	resp, _ = rf.call(t, http.MethodDelete, "/api/v1/pipelines/default", rf.token, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("DELETE default status = %d", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(rf.factoryDir, "presets", "default.yaml")); err != nil {
		t.Fatalf("default.yaml was removed: %v", err)
	}

	// Deleting the new pipeline works.
	resp, _ = rf.call(t, http.MethodDelete, "/api/v1/pipelines/review-flow", rf.token, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE review-flow status = %d", resp.StatusCode)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("pipeline file still exists: %v", err)
	}
}

func TestPipelineCreateValidation(t *testing.T) {
	rf := newReloadFixture(t)

	for name, body := range map[string]any{
		"Bad Name":  map[string]any{"name": "Bad Name", "pipeline": map[string]any{"steps": []any{map[string]any{"name": "work", "run": "true"}}}},
		"no steps":  map[string]any{"name": "empty", "pipeline": map[string]any{"steps": []any{}}},
		"duplicate": map[string]any{"name": "default", "pipeline": map[string]any{"steps": []any{map[string]any{"name": "work", "run": "true"}}}},
	} {
		resp, _ := rf.call(t, http.MethodPost, "/api/v1/pipelines", rf.token, body)
		if resp.StatusCode == http.StatusCreated {
			t.Fatalf("%s: create succeeded, want rejection", name)
		}
	}
}
