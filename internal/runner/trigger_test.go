package runner

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
)

func TestRunStepsTriggerStepAndParentEnv(t *testing.T) {
	t.Run("trigger step records TriggerRequest, logs intent, and continues", func(t *testing.T) {
		root := t.TempDir()
		data := t.TempDir()
		runID := "run_0123456789abcdef01234567"

		req := RunRequest{
			RunID:         runID,
			TicketID:      "t_parent",
			Preset:        "build",
			Branch:        "machinist/t_parent",
			Prompt:        "Build and test",
			TimeoutMillis: 30_000,
			GitName:       "bot",
			GitEmail:      "bot@example.com",
			Steps: []Step{
				{Name: "build", Run: "echo built > built.txt"},
				{
					Name: "start-tests",
					Trigger: &Trigger{
						Preset: "gpu-tests",
						Vars:   map[string]string{"environment": "staging", "suite": "smoke"},
					},
				},
				{Name: "finish", Run: `test -f built.txt && echo done > "$MACHINIST_DIR/result.md"`},
			},
		}

		ws, err := PrepareWorkspace(WorkspaceOptions{
			Request: req,
			Root:    root,
			Home:    filepath.Join(root, "home"),
		})
		if err != nil {
			t.Fatalf("PrepareWorkspace: %v", err)
		}

		res := RunSteps(t.Context(), req, ws, data)
		if res.State != StateSucceeded {
			t.Fatalf("State = %s, want succeeded (error=%q)", res.State, res.Error)
		}
		if len(res.Triggers) != 1 {
			t.Fatalf("Triggers = %+v, want 1 trigger", res.Triggers)
		}
		got := res.Triggers[0]
		if got.Step != "start-tests" || got.Preset != "gpu-tests" || !maps.Equal(got.Vars, map[string]string{"environment": "staging", "suite": "smoke"}) {
			t.Fatalf("TriggerRequest = %+v", got)
		}
		if len(res.Stages) != 3 {
			t.Fatalf("Stages = %+v, want 3 stages", res.Stages)
		}
		if res.Stages[1].Name != "start-tests" || res.Stages[1].Kind != "trigger" || res.Stages[1].State != string(StateSucceeded) {
			t.Fatalf("trigger stage = %+v", res.Stages[1])
		}
		if res.Stages[2].State != string(StateSucceeded) {
			t.Fatalf("finish stage = %+v", res.Stages[2])
		}

		// Verify event log captured step.started and trigger intent.
		eventsRaw, err := os.ReadFile(filepath.Join(data, "runs", runID, "events.jsonl"))
		if err != nil {
			t.Fatalf("read events.jsonl: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(string(eventsRaw)), "\n")
		var sawStart, sawTrigger bool
		for _, line := range lines {
			var ev Event
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				t.Fatalf("decode event %q: %v", line, err)
			}
			if ev.Type == "step.started" && ev.Message == "name=start-tests" {
				sawStart = true
			}
			if ev.Type == "step.trigger" && strings.Contains(ev.Message, "gpu-tests") && strings.Contains(ev.Message, "environment=staging") {
				sawTrigger = true
			}
		}
		if !sawStart || !sawTrigger {
			t.Fatalf("expected step.started and step.trigger events, sawStart=%v sawTrigger=%v\n%s", sawStart, sawTrigger, string(eventsRaw))
		}
	})

	t.Run("trigger before gate is reported on waiting run and skipped on resume", func(t *testing.T) {
		root := t.TempDir()
		data := t.TempDir()
		runID := "run_abcdef0123456789abcdef01"

		req := RunRequest{
			RunID:         runID,
			TicketID:      "t_parent",
			Preset:        "pipeline",
			Branch:        "machinist/t_parent",
			Prompt:        "Pipeline",
			TimeoutMillis: 30_000,
			GitName:       "bot",
			GitEmail:      "bot@example.com",
			Steps: []Step{
				{Name: "prep", Run: "echo ok"},
				{Name: "notify", Trigger: &Trigger{Preset: "audit"}},
				{Name: "approve", Gate: &Gate{Message: "Continue?"}},
				{Name: "finish", Run: "echo finished"},
			},
		}
		ws, err := PrepareWorkspace(WorkspaceOptions{
			Request: req,
			Root:    root,
			Home:    filepath.Join(root, "home"),
		})
		if err != nil {
			t.Fatalf("PrepareWorkspace: %v", err)
		}

		res := RunSteps(t.Context(), req, ws, data)
		if res.State != StateWaiting || res.GateStep != "approve" {
			t.Fatalf("waiting result = %+v", res)
		}
		if len(res.Triggers) != 1 || res.Triggers[0].Step != "notify" || res.Triggers[0].Preset != "audit" {
			t.Fatalf("waiting triggers = %+v, want [notify -> audit]", res.Triggers)
		}

		// Resuming from finish skips notify and does not re-emit the trigger.
		resumeRoot := t.TempDir()
		resumeReq := req
		resumeReq.RunID = "run_fedcba9876543210fedcba98"
		resumeReq.ResumeFromStep = "finish"
		resumeReq.Checkpoint = res.Checkpoint
		ws2, err := PrepareWorkspace(WorkspaceOptions{
			Request: resumeReq,
			Root:    resumeRoot,
			Home:    filepath.Join(resumeRoot, "home"),
		})
		if err != nil {
			t.Fatalf("PrepareWorkspace resume: %v", err)
		}
		res2 := RunSteps(t.Context(), resumeReq, ws2, data)
		if res2.State != StateSucceeded {
			t.Fatalf("resumed State = %s, err = %q", res2.State, res2.Error)
		}
		if len(res2.Triggers) != 0 {
			t.Fatalf("resumed run should not re-fire pre-gate triggers, got %+v", res2.Triggers)
		}
		if res2.Stages[1].State != protocol.StageSkipped || res2.Stages[1].Outcome != protocol.StageOutcomeResumed {
			t.Fatalf("resumed trigger stage = %+v", res2.Stages[1])
		}
	})

	t.Run("child run receives MACHINIST_PARENT_JOB_ID and MACHINIST_MERGE_SHA", func(t *testing.T) {
		root := t.TempDir()
		data := t.TempDir()
		req := RunRequest{
			RunID:          "run_111122223333444455556666",
			TicketID:       "t_child",
			ParentTicketID: "t_parent_123",
			MergeSHA:       "abc123def456",
			Preset:         "deploy",
			Branch:         "machinist/t_child",
			Prompt:         "Deploy",
			TimeoutMillis:  30_000,
			GitName:        "bot",
			GitEmail:       "bot@example.com",
			Steps: []Step{
				{Name: "check-env", Run: `printf "%s|%s" "$MACHINIST_PARENT_JOB_ID" "$MACHINIST_MERGE_SHA" > "$MACHINIST_DIR/result.md"`},
			},
		}
		ws, err := PrepareWorkspace(WorkspaceOptions{
			Request: req,
			Root:    root,
			Home:    filepath.Join(root, "home"),
		})
		if err != nil {
			t.Fatalf("PrepareWorkspace: %v", err)
		}
		res := RunSteps(t.Context(), req, ws, data)
		if res.State != StateSucceeded {
			t.Fatalf("State = %s, err = %q", res.State, res.Error)
		}
		if res.Report == nil || res.Report.Summary != "t_parent_123|abc123def456" {
			t.Fatalf("Report = %+v, want t_parent_123|abc123def456", res.Report)
		}
	})
}
