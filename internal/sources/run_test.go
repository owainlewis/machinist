package sources

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/owainlewis/machinist/internal/factory"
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
