package sources

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestTitleIsTheFirstLineCutToFit(t *testing.T) {
	if got := title("  Fix the login  \n\nDetails"); got != "Fix the login" {
		t.Fatalf("title = %q", got)
	}
	long := title(strings.Repeat("é", 200))
	if utf8.RuneCountInString(long) != maxTitleRunes || !strings.HasSuffix(long, "…") {
		t.Fatalf("title = %q", long)
	}
}

func TestRunValidatesAndStoresHarnessAndModel(t *testing.T) {
	intake, _ := newIntake(t)
	intake.Presets = func(name string) (factory.Preset, bool) {
		return factory.Preset{Name: name}, name == "default"
	}

	// Valid harness and model are trimmed and stored on the ticket.
	ticket, created, err := intake.Run(t.Context(), RunRequest{
		Key:     "k-override",
		Preset:  "default",
		Vars:    map[string]string{"repo": "owner/repo"},
		Prompt:  "Use codex for this task",
		Harness: "  codex ",
		Model:   "  gpt-5-codex  ",
	}, "alice")
	if err != nil || !created {
		t.Fatalf("created = %v, err = %v", created, err)
	}
	if ticket.Harness != "codex" || ticket.Model != "gpt-5-codex" {
		t.Fatalf("ticket harness/model = (%q, %q), want (codex, gpt-5-codex)", ticket.Harness, ticket.Model)
	}

	// Empty harness and model use preset defaults.
	plain, created, err := intake.Run(t.Context(), RunRequest{
		Key:    "k-default",
		Preset: "default",
		Vars:   map[string]string{"repo": "owner/repo"},
		Prompt: "Use preset defaults",
	}, "alice")
	if err != nil || !created {
		t.Fatalf("created = %v, err = %v", created, err)
	}
	if plain.Harness != "" || plain.Model != "" {
		t.Fatalf("plain ticket harness/model = (%q, %q), want empty", plain.Harness, plain.Model)
	}

	// Model-only override without harness is accepted.
	modelOnly, created, err := intake.Run(t.Context(), RunRequest{
		Key:    "k-model-only",
		Preset: "default",
		Vars:   map[string]string{"repo": "owner/repo"},
		Prompt: "Override model only",
		Model:  " opus ",
	}, "alice")
	if err != nil || !created || modelOnly.Harness != "" || modelOnly.Model != "opus" {
		t.Fatalf("modelOnly = %+v, created = %v, err = %v", modelOnly, created, err)
	}

	// Invalid harness is rejected as ErrInvalidRequest.
	_, _, err = intake.Run(t.Context(), RunRequest{
		Key:     "k-bad-harness",
		Preset:  "default",
		Vars:    map[string]string{"repo": "owner/repo"},
		Prompt:  "Try unknown harness",
		Harness: "cursor",
	}, "alice")
	if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "harness must be one of") {
		t.Fatalf("invalid harness err = %v, want ErrInvalidRequest", err)
	}
}

func TestRunAndScheduleRejectEmptyInheritedRequiredInputs(t *testing.T) {
	dir := t.TempDir()
	presetsDir := filepath.Join(dir, "presets")
	if err := os.MkdirAll(presetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"deploy.yaml": `description: Deploy target.
inputs:
  environment:
    description: Required target environment
steps:
  - name: deploy
    run: true
`,
		"trigger-parent.yaml": `description: Parent with trigger step.
inputs:
  environment:
    default: staging
  notes:
    default: ""
steps:
  - name: build
    run: true
  - name: kick
    trigger: deploy
`,
		"onmerge-parent.yaml": `description: Parent with on_merge rule.
inputs:
  environment:
    default: staging
on_merge:
  preset: deploy
steps:
  - name: build
    run: true
`,
		"extended-parent.yaml": `extends: onmerge-parent
`,
		"chained-parent.yaml": `description: Chained parent triggering onmerge-parent.
inputs:
  environment:
    default: dev
steps:
  - name: kick
    trigger: onmerge-parent
`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(presetsDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	loaded, err := factory.Load(dir)
	if err != nil {
		t.Fatalf("factory.Load: %v", err)
	}

	intake, _ := newIntake(t)
	intake.Update("trigger-parent", []string{"owner/repo"}, loaded.Preset)

	for _, presetName := range []string{"trigger-parent", "onmerge-parent", "extended-parent", "chained-parent"} {
		t.Run("Run rejects empty "+presetName, func(t *testing.T) {
			_, _, err := intake.Run(t.Context(), RunRequest{
				Key:    "empty-" + presetName,
				Preset: presetName,
				Vars:   map[string]string{"repo": "owner/repo", "environment": ""},
				Prompt: "Should fail validation",
			}, "alice")
			if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "must not be empty") {
				t.Fatalf("Run(%s, environment=\"\") err = %v, want ErrInvalidRequest must not be empty", presetName, err)
			}
		})

		t.Run("Run accepts default "+presetName, func(t *testing.T) {
			tk, created, err := intake.Run(t.Context(), RunRequest{
				Key:    "default-" + presetName,
				Preset: presetName,
				Vars:   map[string]string{"repo": "owner/repo"},
				Prompt: "Use non-empty default",
			}, "alice")
			if err != nil || !created {
				t.Fatalf("Run(%s, default) = (%+v, %v, %v)", presetName, tk, created, err)
			}
			if tk.Vars["environment"] == "" {
				t.Fatalf("Run(%s, default) resolved empty environment: %+v", presetName, tk.Vars)
			}
		})
	}

	// Optional input not inherited by any required downstream input still allows "".
	tk, created, err := intake.Run(t.Context(), RunRequest{
		Key:    "empty-notes-ok",
		Preset: "trigger-parent",
		Vars:   map[string]string{"repo": "owner/repo", "notes": ""},
		Prompt: "Empty optional notes is fine",
	}, "alice")
	if err != nil || !created || tk.Vars["environment"] != "staging" || tk.Vars["notes"] != "" {
		t.Fatalf("Run(notes=\"\") = (%+v, %v, %v)", tk, created, err)
	}

	// Schedule.RunNow rejects empty override for inherited required input.
	schedule := NewSchedule(intake.Store, []factory.Automation{{
		Name:   "nightly",
		Repo:   "owner/repo",
		Preset: "trigger-parent",
		Prompt: "Run nightly",
	}}, nil)
	schedule.Intake = intake
	if _, _, err := schedule.RunNow(t.Context(), "nightly", "alice", RunOverrides{
		Vars:         map[string]string{"environment": ""},
		OverrideVars: true,
	}); !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "must not be empty") {
		t.Fatalf("Schedule.RunNow(environment=\"\") err = %v, want ErrInvalidRequest must not be empty", err)
	}
}

func TestRunAndScheduleRejectCodexSandboxCrossHarnessOverrides(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		path := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("agents/implement.md", "---\nharness: codex\nmodel: gpt-5-codex\ncodex_sandbox: workspace-write\n---\nImplement safely.\n")
	write("agents/review.md", "---\nharness: claude\n---\nReview.\n")
	write("scripts/work.sh", "#!/bin/sh\nmachinist agent implement\n")
	write("pipelines/sandboxed.yaml", "description: Sandboxed.\nsteps:\n  - name: implement\n    run: work.sh\n")
	write("pipelines/plain.yaml", "description: Plain.\nsteps:\n  - name: review\n    agent: review\n")

	loaded, err := factory.Load(dir)
	if err != nil {
		t.Fatalf("factory.Load: %v", err)
	}

	intake, _ := newIntake(t)
	intake.Update("sandboxed", []string{"owner/repo"}, loaded.Preset)

	// Cross-harness override on sandboxed pipeline (explicit and default) is rejected.
	for _, tc := range []struct {
		name     string
		pipeline string
	}{
		{"explicit sandboxed", "sandboxed"},
		{"default sandboxed", ""},
	} {
		t.Run("Run rejects claude on "+tc.name, func(t *testing.T) {
			_, _, err := intake.Run(t.Context(), RunRequest{
				Key:      "cross-" + tc.name,
				Pipeline: tc.pipeline,
				Vars:     map[string]string{"repo": "owner/repo"},
				Prompt:   "Do work",
				Harness:  "claude",
			}, "alice")
			if !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "codex_sandbox") {
				t.Fatalf("Run err = %v, want ErrInvalidRequest mentioning codex_sandbox", err)
			}
		})
	}

	// Same-harness (codex), model-only, and cross-harness on plain pipeline succeed.
	for _, tc := range []struct {
		key, pipeline, harnessName, model string
	}{
		{"same-codex", "sandboxed", "codex", "gpt-5.1-codex"},
		{"model-only", "sandboxed", "", "gpt-5.1-codex"},
		{"plain-claude", "plain", "claude", ""},
		{"plain-codex", "plain", "codex", ""},
	} {
		if tk, created, err := intake.Run(t.Context(), RunRequest{
			Key:      tc.key,
			Pipeline: tc.pipeline,
			Vars:     map[string]string{"repo": "owner/repo"},
			Prompt:   "Do work",
			Harness:  tc.harnessName,
			Model:    tc.model,
		}, "alice"); err != nil || !created || tk.Harness != tc.harnessName || tk.Model != tc.model {
			t.Fatalf("Run(%s) = (%+v, %v, %v)", tc.key, tk, created, err)
		}
	}

	// Schedule.RunNow rejects cross-harness override and inherited claude harness when switching to sandboxed pipeline.
	schedule := NewSchedule(intake.Store, []factory.Automation{
		{Name: "sandbox-auto", Repo: "owner/repo", Preset: "sandboxed", Prompt: "Run sandboxed"},
		{Name: "plain-claude-auto", Repo: "owner/repo", Preset: "plain", Harness: "claude", Prompt: "Run plain"},
	}, nil)
	schedule.Intake = intake

	if _, _, err := schedule.RunNow(t.Context(), "sandbox-auto", "alice", RunOverrides{
		Harness:         "claude",
		OverrideHarness: true,
	}); !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "codex_sandbox") {
		t.Fatalf("Schedule.RunNow(harness=claude) err = %v, want ErrInvalidRequest mentioning codex_sandbox", err)
	}
	if _, _, err := schedule.RunNow(t.Context(), "plain-claude-auto", "alice", RunOverrides{
		Preset: "sandboxed",
	}); !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "codex_sandbox") {
		t.Fatalf("Schedule.RunNow(switch to sandboxed inheriting claude) err = %v, want ErrInvalidRequest mentioning codex_sandbox", err)
	}
	// Clearing or setting codex harness when switching pipeline succeeds.
	if _, created, err := schedule.RunNow(t.Context(), "plain-claude-auto", "alice", RunOverrides{
		Preset:          "sandboxed",
		Harness:         "codex",
		OverrideHarness: true,
		Model:           "gpt-5.1-codex",
		OverrideModel:   true,
	}); err != nil || !created {
		t.Fatalf("Schedule.RunNow(switch to sandboxed with codex) = (created=%v, err=%v)", created, err)
	}

	// Schedule.Poll rejects a DB-stored automation whose saved harness conflicts after a factory change.
	if _, err := intake.Store.CreateAutomation(t.Context(), tickets.Automation{
		Name:     "stale-db-auto",
		Repo:     "owner/repo",
		Preset:   "sandboxed",
		Harness:  "claude",
		Prompt:   "Saved before sandbox was added",
		Schedule: "0 9 * * *",
		Timezone: "UTC",
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	schedule.now = func() time.Time { return now }
	if err := schedule.Poll(t.Context()); err != nil {
		t.Fatalf("initial Poll err = %v", err)
	}
	now = time.Date(2026, 3, 1, 9, 0, 10, 0, time.UTC)
	if err := schedule.Poll(t.Context()); !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "codex_sandbox") {
		t.Fatalf("due Poll for stale conflicting automation err = %v, want ErrInvalidRequest mentioning codex_sandbox", err)
	}
}
