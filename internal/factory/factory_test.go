package factory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/runner"
)

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const defaultPreset = `description: >
  Clone the repository
  and run the tests.
timeout: 30m

steps:
  - name: checkout
    run: gh repo clone "$MACHINIST_REPO" .
    timeout: 5m

  - name: test
    idle_timeout: 20m
    run: |
      go test ./...
`

const nightly = "---\nschedule: \"0 6 * * 1\"\ntimezone: UTC\nrepo: owner/repo\npreset: default\n---\nCheck the repo.\n"

func validFactory() map[string]string {
	return map[string]string{
		"presets/default.yaml":   defaultPreset,
		"automations/nightly.md": nightly,
		"prompts/plan.md":        "Write a plan.\n",
		"scripts/agent.sh":       "#!/bin/sh\nclaude\n",
	}
}

func TestLoadReadsPresetsAndAutomations(t *testing.T) {
	factory, err := Load(writeFiles(t, validFactory()))
	if err != nil {
		t.Fatal(err)
	}
	preset, ok := factory.Preset("default")
	if !ok || preset.Name != "default" || preset.Description != "Clone the repository and run the tests." || preset.Timeout != 30*time.Minute || len(preset.Steps) != 2 {
		t.Fatalf("preset = %+v", preset)
	}
	if preset.Steps[0] != (runner.Step{Name: "checkout", Run: `gh repo clone "$MACHINIST_REPO" .`, TimeoutMillis: (5 * time.Minute).Milliseconds()}) || preset.Steps[1] != (runner.Step{Name: "test", Run: "go test ./...\n", IdleTimeoutMillis: (20 * time.Minute).Milliseconds()}) {
		t.Fatalf("steps = %+v", preset.Steps)
	}
	if _, ok := factory.Preset("missing"); ok {
		t.Fatal("found a preset that is not in the factory")
	}
	automation := factory.Automations[0]
	if automation.Name != "nightly" || automation.Repo != "owner/repo" || automation.Preset != "default" || automation.Prompt != "Check the repo." || automation.Cron == nil {
		t.Fatalf("automation = %+v", automation)
	}
	if err := factory.Validate("default", []string{"owner/repo"}); err != nil {
		t.Fatal(err)
	}
	if len(factory.Files) != 2 || factory.Files["prompts/plan.md"] != "Write a plan.\n" || factory.Files["scripts/agent.sh"] != "#!/bin/sh\nclaude\n" {
		t.Fatalf("files = %+v", factory.Files)
	}
}

func TestAgentStepRunsTheAgent(t *testing.T) {
	files := validFactory()
	files["agents/review.md"] = "---\nharness: codex\nmodel: gpt-5\n---\nReview the branch.\n"
	files["presets/default.yaml"] = "description: Review.\nsteps:\n  - name: review\n    agent: review\n"
	factory, err := Load(writeFiles(t, files))
	if err != nil {
		t.Fatal(err)
	}
	if step := factory.Presets["default"].Steps[0]; step.Run != "machinist agent review" {
		t.Fatalf("step = %+v", step)
	}
	if agent := factory.Agents["review"]; agent.Harness != "codex" || agent.Model != "gpt-5" || agent.Prompt != "Review the branch." {
		t.Fatalf("agent = %+v", agent)
	}
	if factory.Files["agents/review.md"] != files["agents/review.md"] {
		t.Fatalf("files = %v", factory.Files)
	}
}

func TestPresetTimeoutIsOptional(t *testing.T) {
	factory, err := Load(writeFiles(t, map[string]string{"presets/quick.yaml": "description: Quick.\nsteps:\n  - name: only\n    run: \"true\"\n"}))
	if err != nil {
		t.Fatal(err)
	}
	if preset := factory.Presets["quick"]; preset.Timeout != 0 || preset.Steps[0].TimeoutMillis != 0 {
		t.Fatalf("preset = %+v", preset)
	}
}

func TestLoadAllowsNoAutomations(t *testing.T) {
	files := validFactory()
	delete(files, "automations/nightly.md")
	factory, err := Load(writeFiles(t, files))
	if err != nil || len(factory.Automations) != 0 {
		t.Fatalf("factory = %+v, err = %v", factory, err)
	}
}

func TestLoadRejectsInvalidFactories(t *testing.T) {
	steps := func(body string) string { return "steps:\n" + body }
	automation := func(front string) string { return "---\n" + front + "---\nGo.\n" }
	for _, test := range []struct {
		name, want string
		change     func(map[string]string)
	}{
		{"no presets", "no pipelines", func(files map[string]string) { delete(files, "presets/default.yaml") }},
		{"no steps", "at least one step", func(files map[string]string) { files["presets/default.yaml"] = "timeout: 5m\n" }},
		{"bad step name", "invalid name", func(files map[string]string) {
			files["presets/default.yaml"] = steps("  - name: Build It\n    run: \"true\"\n")
		}},
		{"step twice", "listed twice", func(files map[string]string) {
			files["presets/default.yaml"] = steps("  - name: build\n    run: \"true\"\n  - name: build\n    run: \"true\"\n")
		}},
		{"empty run", "give it agent or run", func(files map[string]string) {
			files["presets/default.yaml"] = steps("  - name: build\n    run: \" \"\n")
		}},
		{"bad timeout", "positive duration", func(files map[string]string) {
			files["presets/default.yaml"] = "timeout: soon\n" + steps("  - name: b\n    run: \"true\"\n")
		}},
		{"agent and run", "agent or run, not both", func(files map[string]string) {
			files["agents/work.md"] = "---\nharness: claude\n---\nWork.\n"
			files["presets/default.yaml"] = steps("  - name: b\n    agent: work\n    run: \"true\"\n")
		}},
		{"missing agent", `agent "work" is not in agents/`, func(files map[string]string) {
			files["presets/default.yaml"] = steps("  - name: b\n    agent: work\n")
		}},
		{"unknown harness", "harness must be one of agy, claude, codex, pi", func(files map[string]string) {
			files["agents/work.md"] = "---\nharness: gemini\n---\nWork.\n"
		}},
		{"no description", "add a description", func(files map[string]string) {
			files["presets/default.yaml"] = "steps:\n  - name: b\n    run: \"true\"\n"
		}},
		{"bad step timeout", "step b: timeout", func(files map[string]string) {
			files["presets/default.yaml"] = steps("  - name: b\n    run: \"true\"\n    timeout: -1m\n")
		}},
		{"unknown key", "unknown key needs", func(files map[string]string) {
			files["presets/default.yaml"] = steps("  - name: b\n    run: \"true\"\n    needs: a\n")
		}},
		{"old TOML preset", "is TOML, and Machinist now reads YAML", func(files map[string]string) {
			files["presets/old.toml"] = "[[steps]]\nname = \"b\"\nrun = \"true\"\n"
		}},
		{"no front matter", "front matter", func(files map[string]string) { files["automations/nightly.md"] = "Just a prompt\n" }},
		{"TOML front matter", "Machinist now reads YAML between --- lines", func(files map[string]string) {
			files["automations/nightly.md"] = "+++\nrepo = \"x\"\n+++\nGo.\n"
		}},
		{"unclosed front matter", "not closed", func(files map[string]string) { files["automations/nightly.md"] = "---\nrepo: x\n" }},
		{"bad cron", "", func(files map[string]string) {
			files["automations/nightly.md"] = automation("schedule: nope\ntimezone: UTC\nrepo: o/r\npreset: default\n")
		}},
		{"no repo", "repo and pipeline", func(files map[string]string) {
			files["automations/nightly.md"] = automation("schedule: \"0 6 * * 1\"\ntimezone: UTC\npreset: default\n")
		}},
		{"old agent key", "unknown key agent", func(files map[string]string) {
			files["automations/nightly.md"] = automation("schedule: \"0 6 * * 1\"\ntimezone: UTC\nrepo: o/r\nagent: default\n")
		}},
		{"empty automation prompt", "prompt is empty", func(files map[string]string) {
			files["automations/nightly.md"] = "---\nschedule: \"0 6 * * 1\"\ntimezone: UTC\nrepo: o/r\npreset: default\n---\n\n"
		}},
		{"bad script name", "invalid file name", func(files map[string]string) { files["scripts/.hidden"] = "x" }},
		{"script directory", "regular file", func(files map[string]string) { files["scripts/nested/run.sh"] = "x" }},
		{"too many file bytes", "add up to less than", func(files map[string]string) {
			for _, name := range []string{"a", "b", "c", "d", "e"} {
				files["prompts/"+name+".md"] = strings.Repeat("x", 1<<20-1)
			}
		}},
		{"unknown extends base", `extends unknown pipeline "missing"`, func(files map[string]string) {
			files["presets/neon.yaml"] = "description: Neon.\nextends: missing\n"
		}},
		{"self extends cycle", "extends cycle: loop -> loop", func(files map[string]string) {
			files["presets/loop.yaml"] = "description: Loop.\nextends: loop\n"
		}},
		{"two-preset extends cycle", "extends cycle: a -> b -> a", func(files map[string]string) {
			files["presets/a.yaml"] = "description: A.\nextends: b\n"
			files["presets/b.yaml"] = "description: B.\nextends: a\n"
		}},
		{"three-preset extends cycle", "extends cycle: a -> b -> c -> a", func(files map[string]string) {
			files["presets/a.yaml"] = "description: A.\nextends: b\n"
			files["presets/b.yaml"] = "description: B.\nextends: c\n"
			files["presets/c.yaml"] = "description: C.\nextends: a\n"
		}},
		{"invalid preset harness", "harness must be one of agy, claude, codex, pi", func(files map[string]string) {
			files["presets/default.yaml"] = "description: Bad.\nharness: gemini\n" + steps("  - name: b\n    run: \"true\"\n")
		}},
		{"invalid step harness", "step b: harness must be one of agy, claude, codex, pi", func(files map[string]string) {
			files["presets/default.yaml"] = "description: Bad.\n" + steps("  - name: b\n    run: \"true\"\n    harness: gemini\n")
		}},
		{"extends step override not in base", `step typo: not in base pipeline "default"`, func(files map[string]string) {
			files["presets/neon.yaml"] = "description: Neon.\nextends: default\nsteps:\n  - name: typo\n    harness: agy\n"
		}},
		{"extends step empty run", "step checkout: give it agent or run", func(files map[string]string) {
			files["presets/neon.yaml"] = "description: Neon.\nextends: default\nsteps:\n  - name: checkout\n    run: \" \"\n"
		}},
		{"extends step agent and run", "step checkout: give it agent or run, not both", func(files map[string]string) {
			files["agents/work.md"] = "---\nharness: claude\n---\nWork.\n"
			files["presets/neon.yaml"] = "description: Neon.\nextends: default\nsteps:\n  - name: checkout\n    agent: work\n    run: \"true\"\n"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := validFactory()
			test.change(files)
			if _, err := Load(writeFiles(t, files)); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestLoadRejectsSymlinkedPreset(t *testing.T) {
	root := writeFiles(t, validFactory())
	path := filepath.Join(root, "presets", "default.yaml")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hosts", path); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("error = %v", err)
	}
}

func TestValidateChecksConfigurationReferences(t *testing.T) {
	factory, err := Load(writeFiles(t, validFactory()))
	if err != nil {
		t.Fatal(err)
	}
	if err := factory.Validate("missing", []string{"owner/repo"}); err == nil || !strings.Contains(err.Error(), "default_pipeline") {
		t.Fatalf("error = %v", err)
	}
	if err := factory.Validate("default", []string{"owner/other"}); err == nil || !strings.Contains(err.Error(), "github.repositories") {
		t.Fatalf("error = %v", err)
	}
	factory.Automations[0].Preset = "ghost"
	if err := factory.Validate("default", []string{"owner/repo"}); err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("error = %v", err)
	}
}

// The default preset merges only when github.auto_merge is on, so its
// description must not promise a merge.
func TestShippedDefaultPresetSaysMergingNeedsAutoMerge(t *testing.T) {
	factory, err := Load(filepath.Join("..", "..", "examples", "factory"))
	if err != nil {
		t.Fatal(err)
	}
	preset, ok := factory.Preset("default")
	if !ok {
		t.Fatal("no default preset")
	}
	if !strings.Contains(preset.Description, "when github.auto_merge is on") {
		t.Fatalf("description = %q", preset.Description)
	}
}

func TestPresetExtendsAndOverrides(t *testing.T) {
	files := map[string]string{
		"agents/implement.md": "---\nharness: claude\n---\nImplement.\n",
		"agents/review.md":    "---\nharness: claude\nmodel: sonnet\n---\nReview.\n",
		"agents/publish.md":   "---\nharness: claude\n---\nPublish.\n",
		"scripts/review.sh":   "#!/bin/sh\nmachinist agent review\n",
		"scripts/publish.sh":  "#!/bin/sh\nmachinist agent publish\n",
		"presets/default.yaml": `description: Default pipeline.
timeout: 60m
steps:
  - name: checkout
    timeout: 5m
    run: checkout.sh
  - name: implement
    agent: implement
  - name: review
    timeout: 15m
    run: review.sh
  - name: publish
    timeout: 10m
    run: publish.sh
`,
		// Alphabetically before "default" to verify load-order independence.
		"presets/aaa-neon.yaml": `description: Default pipeline on Antigravity (Gemini 4 Neon).
extends: default
harness: agy
model: gemini-4-neon-high
`,
		// Multi-level extends with cross-model review step override and a new step.
		"presets/cross-model.yaml": `extends: aaa-neon
steps:
  - name: review
    harness: claude
    model: opus
  - name: publish
    harness: codex
  - name: verify
    run: go test ./...
`,
		// Base with preset-level override and a pinned step, extended by a child
		// with a different preset-level override.
		"presets/base-pinned.yaml": `description: Base pinned.
harness: claude
model: sonnet
steps:
  - name: implement
    agent: implement
  - name: review
    run: review.sh
    harness: codex
    model: gpt-5
`,
		"presets/child-pinned.yaml": `description: Child overrides unpinned steps.
extends: base-pinned
harness: agy
model: gemini-4-neon-high
`,
	}

	loaded, err := Load(writeFiles(t, files))
	if err != nil {
		t.Fatal(err)
	}

	neon, ok := loaded.Preset("aaa-neon")
	if !ok {
		t.Fatal("missing aaa-neon preset")
	}
	if neon.Extends != "default" || neon.Description != "Default pipeline on Antigravity (Gemini 4 Neon)." || neon.Timeout != 60*time.Minute || neon.Harness != "agy" || neon.Model != "gemini-4-neon-high" {
		t.Fatalf("neon = %+v", neon)
	}
	if len(neon.Steps) != 4 {
		t.Fatalf("neon steps = %+v", neon.Steps)
	}
	for _, step := range neon.Steps {
		if step.Harness != "agy" || step.Model != "gemini-4-neon-high" {
			t.Fatalf("neon step %s = %+v", step.Name, step)
		}
	}
	if neon.Steps[0].TimeoutMillis != (5*time.Minute).Milliseconds() || neon.Steps[1].Run != "machinist agent implement" || neon.Steps[2].TimeoutMillis != (15*time.Minute).Milliseconds() {
		t.Fatalf("neon steps = %+v", neon.Steps)
	}

	cross, ok := loaded.Preset("cross-model")
	if !ok {
		t.Fatal("missing cross-model preset")
	}
	// Omitting description inherits the parent's description; Extends records the direct parent.
	if cross.Extends != "aaa-neon" || cross.Description != neon.Description || cross.Timeout != 60*time.Minute || len(cross.Steps) != 5 {
		t.Fatalf("cross = %+v", cross)
	}
	if s := cross.Steps[1]; s.Name != "implement" || s.Harness != "agy" || s.Model != "gemini-4-neon-high" {
		t.Fatalf("implement step = %+v", s)
	}
	if s := cross.Steps[2]; s.Name != "review" || s.Run != "review.sh" || s.TimeoutMillis != (15*time.Minute).Milliseconds() || s.Harness != "claude" || s.Model != "opus" {
		t.Fatalf("review step = %+v", s)
	}
	// Switching harness on a step without naming a model drops the preset's model.
	if s := cross.Steps[3]; s.Name != "publish" || s.Run != "publish.sh" || s.Harness != "codex" || s.Model != "" {
		t.Fatalf("publish step = %+v", s)
	}
	if s := cross.Steps[4]; s.Name != "verify" || s.Run != "go test ./..." || s.Harness != "agy" || s.Model != "gemini-4-neon-high" {
		t.Fatalf("verify step = %+v", s)
	}

	childPinned, ok := loaded.Preset("child-pinned")
	if !ok {
		t.Fatal("missing child-pinned preset")
	}
	if s := childPinned.Steps[0]; s.Name != "implement" || s.Harness != "agy" || s.Model != "gemini-4-neon-high" {
		t.Fatalf("child-pinned implement = %+v", s)
	}
	if s := childPinned.Steps[1]; s.Name != "review" || s.Harness != "codex" || s.Model != "gpt-5" {
		t.Fatalf("child-pinned review should keep base explicit step override: %+v", s)
	}
}

func TestPresetExtendsHarnessSwitchClearsInheritedModelOnlyStepOverride(t *testing.T) {
	files := map[string]string{
		"agents/implement.md": "---\nharness: claude\n---\nImplement.\n",
		"scripts/review.sh":   "#!/bin/sh\nmachinist agent review\n",
		"scripts/publish.sh":  "#!/bin/sh\nmachinist agent publish\n",
		"presets/base.yaml": `description: Base with preset harness and model-only step override.
harness: claude
model: sonnet
steps:
  - name: implement
    agent: implement
  - name: review
    run: review.sh
    model: opus
  - name: publish
    run: publish.sh
    harness: codex
    model: gpt-5
`,
		"presets/switch-with-model.yaml": `description: Switch harness with preset model.
extends: base
harness: agy
model: gemini-4-neon-high
`,
		"presets/switch-default-model.yaml": `description: Switch harness without preset model.
extends: base
harness: agy
`,
		"presets/switch-step-override.yaml": `description: Switch harness and set new step model.
extends: base
harness: agy
model: gemini-4-neon-high
steps:
  - name: review
    model: gemini-4-neon-low
`,
		"presets/same-harness.yaml": `description: Change preset model without switching harness.
extends: base
model: haiku
`,
		"presets/no-harness-base.yaml": `description: Base without preset harness but with model-only step override.
steps:
  - name: review
    run: review.sh
    model: opus
`,
		"presets/no-harness-child.yaml": `description: Child sets harness over base without preset harness.
extends: no-harness-base
harness: agy
model: gemini-4-neon-high
`,
	}

	loaded, err := Load(writeFiles(t, files))
	if err != nil {
		t.Fatal(err)
	}

	switchWithModel := loaded.Presets["switch-with-model"]
	if s := switchWithModel.Steps[0]; s.Name != "implement" || s.Harness != "agy" || s.Model != "gemini-4-neon-high" {
		t.Fatalf("switch-with-model implement = %+v", s)
	}
	if s := switchWithModel.Steps[1]; s.Name != "review" || s.Harness != "agy" || s.Model != "gemini-4-neon-high" {
		t.Fatalf("switch-with-model review should drop inherited model-only override: %+v", s)
	}
	if s := switchWithModel.Steps[2]; s.Name != "publish" || s.Harness != "codex" || s.Model != "gpt-5" {
		t.Fatalf("switch-with-model publish should keep explicit harness+model override: %+v", s)
	}

	switchDefault := loaded.Presets["switch-default-model"]
	if s := switchDefault.Steps[1]; s.Name != "review" || s.Harness != "agy" || s.Model != "" {
		t.Fatalf("switch-default-model review should clear inherited model: %+v", s)
	}

	switchStepOverride := loaded.Presets["switch-step-override"]
	if s := switchStepOverride.Steps[1]; s.Name != "review" || s.Harness != "agy" || s.Model != "gemini-4-neon-low" {
		t.Fatalf("switch-step-override review should apply child step model: %+v", s)
	}

	sameHarness := loaded.Presets["same-harness"]
	if s := sameHarness.Steps[0]; s.Name != "implement" || s.Harness != "claude" || s.Model != "haiku" {
		t.Fatalf("same-harness implement = %+v", s)
	}
	if s := sameHarness.Steps[1]; s.Name != "review" || s.Harness != "claude" || s.Model != "opus" {
		t.Fatalf("same-harness review should keep model-only step override: %+v", s)
	}

	noHarnessChild := loaded.Presets["no-harness-child"]
	if s := noHarnessChild.Steps[0]; s.Name != "review" || s.Harness != "agy" || s.Model != "gemini-4-neon-high" {
		t.Fatalf("no-harness-child review should drop inherited model-only override: %+v", s)
	}
}

func TestPresetWithOverridePreservesClearedStepModel(t *testing.T) {
	preset := Preset{
		Name:    "mixed",
		Harness: "codex",
		Model:   "gpt-5-codex",
		Steps: []runner.Step{
			{Name: "implement", Run: "machinist agent implement"},
			{Name: "review", Run: "machinist agent review", Harness: "claude", Model: "opus"},
		},
	}
	overridden := preset.WithOverride("codex", "")
	if got := overridden.EffectiveStep(overridden.Steps[0]); got.Harness != "codex" || got.Model != "gpt-5-codex" {
		t.Fatalf("implement step = %+v, want codex/gpt-5-codex", got)
	}
	if got := overridden.EffectiveStep(overridden.Steps[1]); got.Harness != "codex" || got.Model != "" {
		t.Fatalf("review step = %+v, want codex with cleared model", got)
	}
}

func TestPresetRunsOnInheritanceOverrideAndValidation(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"presets/base.yaml": `description: Base iOS build.
runs_on: [" MacOS ", arm64, macos]
steps:
  - name: build
    run: echo build
`,
		"presets/inherited.yaml": `description: Inherits runs_on from base.
extends: base
`,
		"presets/overridden.yaml": `description: Overrides runs_on.
extends: base
runs_on: [GPU, linux]
`,
		"presets/cleared.yaml": `description: Clears inherited runs_on to match any runner.
extends: base
runs_on: []
`,
		"automations/nightly.md": `---
repo: owner/repo
preset: base
runs_on: [VPC, "  GPU "]
---
Run nightly checks.
`,
	})

	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(loaded.Presets["base"].RunsOn, ","); got != "arm64,macos" {
		t.Fatalf("base runs_on = %q, want arm64,macos", got)
	}
	if got := strings.Join(loaded.Presets["inherited"].RunsOn, ","); got != "arm64,macos" {
		t.Fatalf("inherited runs_on = %q, want arm64,macos", got)
	}
	if got := strings.Join(loaded.Presets["overridden"].RunsOn, ","); got != "gpu,linux" {
		t.Fatalf("overridden runs_on = %q, want gpu,linux", got)
	}
	if got := loaded.Presets["cleared"].RunsOn; len(got) != 0 {
		t.Fatalf("cleared runs_on = %v, want empty", got)
	}
	if len(loaded.Automations) != 1 || strings.Join(loaded.Automations[0].RunsOn, ",") != "gpu,vpc" {
		t.Fatalf("automations = %+v", loaded.Automations)
	}

	badPresetDir := writeFiles(t, map[string]string{
		"presets/bad.yaml": `description: Bad label.
runs_on: ["bad label"]
steps:
  - name: build
    run: echo hi
`,
	})
	if _, err := Load(badPresetDir); err == nil || !strings.Contains(err.Error(), "invalid label") {
		t.Fatalf("bad preset runs_on err = %v, want invalid label", err)
	}

	badAutoDir := writeFiles(t, map[string]string{
		"presets/default.yaml": `description: Default.
steps:
  - name: build
    run: echo hi
`,
		"automations/bad.md": `---
repo: owner/repo
preset: default
runs_on: [-bad]
---
Run it.
`,
	})
	if _, err := Load(badAutoDir); err == nil || !strings.Contains(err.Error(), "invalid label") {
		t.Fatalf("bad automation runs_on err = %v, want invalid label", err)
	}
}

func TestPresetInputsParsingExtendsAndValidation(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"presets/default.yaml": `description: Default preset with optional inputs only.
inputs:
  branch:
    description: Optional base branch
    default: main
  notes:
    description: Optional empty-string default
    default: ""
steps:
  - name: work
    run: echo ok
`,
		"presets/deploy.yaml": `description: Deploy preset with required and optional inputs.
inputs:
  environment:
    description: >
      Target deployment
      environment.
  region:
    description: Cloud region
    default: us-east-1
  dry_run:
    description: Dry run flag
    default: ""
steps:
  - name: deploy
    run: echo deploy
`,
		"presets/deploy-eu.yaml": `description: EU deploy preset extending deploy.
extends: deploy
inputs:
  region:
    default: eu-west-1
  environment:
    description: EU environment name.
  cluster:
    description: Target cluster
    default: primary
`,
		"automations/deploy-staging.md": `---
repo: owner/repo
preset: deploy-eu
vars:
  environment: staging
---
Deploy staging.
`,
	})

	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := loaded.Validate("default", []string{"owner/repo"}); err != nil {
		t.Fatalf("Validate(default) = %v", err)
	}

	def := loaded.Presets["default"]
	if len(def.Inputs) != 2 || def.Inputs["branch"].Required() || *def.Inputs["branch"].Default != "main" {
		t.Fatalf("default inputs = %+v", def.Inputs)
	}
	if def.Inputs["notes"].Required() || def.Inputs["notes"].Default == nil || *def.Inputs["notes"].Default != "" {
		t.Fatalf("empty-string default should be optional with empty default: %+v", def.Inputs["notes"])
	}

	deploy := loaded.Presets["deploy"]
	if !deploy.Inputs["environment"].Required() || deploy.Inputs["environment"].Description != "Target deployment environment." {
		t.Fatalf("deploy environment input = %+v", deploy.Inputs["environment"])
	}
	if deploy.Inputs["region"].Required() || *deploy.Inputs["region"].Default != "us-east-1" {
		t.Fatalf("deploy region input = %+v", deploy.Inputs["region"])
	}

	eu := loaded.Presets["deploy-eu"]
	if len(eu.Inputs) != 4 {
		t.Fatalf("deploy-eu inputs = %+v", eu.Inputs)
	}
	if !eu.Inputs["environment"].Required() || eu.Inputs["environment"].Description != "EU environment name." {
		t.Fatalf("deploy-eu environment = %+v", eu.Inputs["environment"])
	}
	if eu.Inputs["region"].Description != "Cloud region" || *eu.Inputs["region"].Default != "eu-west-1" {
		t.Fatalf("deploy-eu region = %+v", eu.Inputs["region"])
	}
	if eu.Inputs["dry_run"].Required() || *eu.Inputs["dry_run"].Default != "" {
		t.Fatalf("deploy-eu dry_run = %+v", eu.Inputs["dry_run"])
	}
	if *eu.Inputs["cluster"].Default != "primary" {
		t.Fatalf("deploy-eu cluster = %+v", eu.Inputs["cluster"])
	}
	// Base preset must not be mutated by child overrides.
	if *loaded.Presets["deploy"].Inputs["region"].Default != "us-east-1" {
		t.Fatalf("base deploy region mutated: %+v", loaded.Presets["deploy"].Inputs["region"])
	}

	// default_preset must be rejected when it declares any required input.
	if err := loaded.Validate("deploy", []string{"owner/repo"}); err == nil || !strings.Contains(err.Error(), "required inputs (environment)") {
		t.Fatalf("Validate(deploy as default_preset) = %v", err)
	}
}

func TestPresetInputsRejectReservedBadNamesAndValueLimits(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, want string
	}{
		{
			name: "reserved repo",
			yaml: "description: Bad.\ninputs:\n  repo:\n    description: Reserved\nsteps:\n  - name: work\n    run: true\n",
			want: `input "repo" is reserved`,
		},
		{
			name: "uppercase input name",
			yaml: "description: Bad.\ninputs:\n  Target:\n    description: Bad\nsteps:\n  - name: work\n    run: true\n",
			want: "invalid name",
		},
		{
			name: "hyphenated input name",
			yaml: "description: Bad.\ninputs:\n  target-env:\n    description: Bad\nsteps:\n  - name: work\n    run: true\n",
			want: "invalid name",
		},
		{
			name: "digit-leading input name",
			yaml: "description: Bad.\ninputs:\n  1env:\n    description: Bad\nsteps:\n  - name: work\n    run: true\n",
			want: "invalid name",
		},
		{
			name: "NUL in default value",
			yaml: "description: Bad.\ninputs:\n  env:\n    default: \"bad\\0val\"\nsteps:\n  - name: work\n    run: true\n",
			want: "NUL",
		},
		{
			name: "oversize default value",
			yaml: "description: Bad.\ninputs:\n  env:\n    default: \"" + strings.Repeat("a", MaxInputBytes+1) + "\"\nsteps:\n  - name: work\n    run: true\n",
			want: "at most 1024 bytes",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"presets/default.yaml": tc.yaml})
			if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load() err = %v, want %q", err, tc.want)
			}
		})
	}

	// Exact 1024-byte UTF-8 default is allowed.
	exactDir := writeFiles(t, map[string]string{
		"presets/default.yaml": "description: Exact.\ninputs:\n  env:\n    default: \"" + strings.Repeat("a", MaxInputBytes) + "\"\nsteps:\n  - name: work\n    run: true\n",
	})
	if _, err := Load(exactDir); err != nil {
		t.Fatalf("exact 1024-byte default failed: %v", err)
	}
}

func TestAutomationFrontMatterVarsValidation(t *testing.T) {
	basePreset := "description: Deploy.\ninputs:\n  environment:\n    description: Env\n  region:\n    default: us-east-1\nsteps:\n  - name: deploy\n    run: true\n"
	defaultYAML := "description: Default.\nsteps:\n  - name: work\n    run: true\n"

	for _, tc := range []struct {
		name, auto, want string
	}{
		{
			name: "missing required var",
			auto: "---\nrepo: owner/repo\npreset: deploy\n---\nDeploy.\n",
			want: "missing required vars: environment",
		},
		{
			name: "unknown var",
			auto: "---\nrepo: owner/repo\npreset: deploy\nvars:\n  environment: staging\n  extra: nope\n---\nDeploy.\n",
			want: "unknown vars: extra",
		},
		{
			name: "oversize var value",
			auto: "---\nrepo: owner/repo\npreset: deploy\nvars:\n  environment: \"" + strings.Repeat("x", MaxInputBytes+1) + "\"\n---\nDeploy.\n",
			want: "at most 1024 bytes",
		},
		{
			name: "NUL var value",
			auto: "---\nrepo: owner/repo\npreset: deploy\nvars:\n  environment: \"bad\\0val\"\n---\nDeploy.\n",
			want: "NUL",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loaded, err := Load(writeFiles(t, map[string]string{
				"presets/default.yaml":   defaultYAML,
				"presets/deploy.yaml":    basePreset,
				"automations/nightly.md": tc.auto,
			}))
			if err != nil {
				t.Fatalf("Load() unexpected err = %v", err)
			}
			if err := loaded.Validate("default", []string{"owner/repo"}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestExtendsBeforeAfterStepPositioning(t *testing.T) {
	files := map[string]string{
		"agents/spec.md": "---\nharness: claude\n---\nWrite a spec.\n",
		"presets/base.yaml": `description: Base preset.
steps:
  - name: checkout
    run: checkout.sh
  - name: implement
    run: implement.sh
  - name: test
    run: test.sh
`,
		"presets/feature.yaml": `description: Feature preset with before placement.
extends: base
steps:
  - name: spec
    before: implement
    agent: spec
  - name: approve-spec
    before: implement
    gate:
      message: Build this spec?
      details: spec.md
      timeout: 72h
`,
		"presets/after-order.yaml": `description: Multiple after steps preserve declaration order.
extends: base
steps:
  - name: lint
    after: checkout
    run: lint.sh
  - name: audit
    after: checkout
    run: audit.sh
  - name: pre-test
    before: test
    run: pre-test.sh
  - name: extra-after-checkout
    after: checkout
    run: extra.sh
`,
		"presets/grandchild.yaml": `description: Targets a step added by the merged parent preset.
extends: feature
steps:
  - name: review-spec
    after: spec
    run: review-spec.sh
`,
	}

	loaded, err := Load(writeFiles(t, files))
	if err != nil {
		t.Fatalf("Load() err = %v", err)
	}

	stepNames := func(p Preset) []string {
		out := make([]string, len(p.Steps))
		for i, s := range p.Steps {
			out[i] = s.Name
		}
		return out
	}

	feature := loaded.Presets["feature"]
	if got := strings.Join(stepNames(feature), ","); got != "checkout,spec,approve-spec,implement,test" {
		t.Fatalf("feature steps = %q, want checkout,spec,approve-spec,implement,test", got)
	}
	gateStep := feature.Steps[2]
	if gateStep.Gate == nil || gateStep.Gate.Message != "Build this spec?" || gateStep.Gate.Details != "spec.md" || gateStep.Gate.TimeoutMillis != (72*time.Hour).Milliseconds() || gateStep.Run != "" {
		t.Fatalf("gateStep = %+v", gateStep)
	}

	afterOrder := loaded.Presets["after-order"]
	if got := strings.Join(stepNames(afterOrder), ","); got != "checkout,lint,audit,extra-after-checkout,implement,pre-test,test" {
		t.Fatalf("after-order steps = %q, want checkout,lint,audit,extra-after-checkout,implement,pre-test,test", got)
	}

	grandchild := loaded.Presets["grandchild"]
	if got := strings.Join(stepNames(grandchild), ","); got != "checkout,spec,review-spec,approve-spec,implement,test" {
		t.Fatalf("grandchild steps = %q, want checkout,spec,review-spec,approve-spec,implement,test", got)
	}
}

func TestExtendsBeforeAfterValidationErrors(t *testing.T) {
	base := "description: Base.\nsteps:\n  - name: checkout\n    run: checkout.sh\n  - name: implement\n    run: implement.sh\n"

	for _, tc := range []struct {
		name, child, want string
		noExtends         bool
	}{
		{
			name: "before and after mutually exclusive",
			child: `extends: base
steps:
  - name: extra
    before: implement
    after: checkout
    run: extra.sh
`,
			want: "before or after, not both",
		},
		{
			name:      "before on non-extending preset",
			noExtends: true,
			child: `description: Standalone.
steps:
  - name: a
    run: true
  - name: b
    before: a
    run: true
`,
			want: "only allowed in pipelines using extends",
		},
		{
			name:      "after on non-extending preset",
			noExtends: true,
			child: `description: Standalone.
steps:
  - name: a
    run: true
  - name: b
    after: a
    run: true
`,
			want: "only allowed in pipelines using extends",
		},
		{
			name: "before on overridden step",
			child: `extends: base
steps:
  - name: implement
    before: checkout
    run: new.sh
`,
			want: "cannot be used when overriding an existing step",
		},
		{
			name: "after on overridden step",
			child: `extends: base
steps:
  - name: checkout
    after: implement
    run: new.sh
`,
			want: "cannot be used when overriding an existing step",
		},
		{
			name: "before unknown target",
			child: `extends: base
steps:
  - name: extra
    before: nonexistent
    run: extra.sh
`,
			want: `before references unknown step "nonexistent"`,
		},
		{
			name: "after unknown target",
			child: `extends: base
steps:
  - name: extra
    after: nonexistent
    run: extra.sh
`,
			want: `after references unknown step "nonexistent"`,
		},
		{
			name: "before sibling new step not in merged base",
			child: `extends: base
steps:
  - name: first
    after: checkout
    run: first.sh
  - name: second
    after: first
    run: second.sh
`,
			want: `after references unknown step "first"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"presets/base.yaml": base}
			if tc.noExtends {
				files = map[string]string{"presets/default.yaml": tc.child}
			} else {
				files["presets/child.yaml"] = tc.child
			}
			if _, err := Load(writeFiles(t, files)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load() err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestGateParsingOverridesAndValidation(t *testing.T) {
	t.Run("short form, full form, and extends overrides", func(t *testing.T) {
		files := map[string]string{
			"presets/deploy.yaml": `description: Deploy with approval gates.
harness: claude
model: sonnet
steps:
  - name: checkout
    run: checkout.sh
  - name: deploy-staging
    run: deploy.sh staging
  - name: approve-short
    gate: Promote to staging check?
  - name: smoke
    run: smoke.sh
  - name: approve-prod
    gate:
      message: "  Promote to production?  "
      timeout: 24h
      details: smoke-test.md
  - name: deploy-prod
    run: deploy.sh prod
`,
			"presets/deploy-fast.yaml": `extends: deploy
steps:
  - name: approve-prod
    gate:
      timeout: 2h
`,
			"presets/deploy-custom.yaml": `extends: deploy
steps:
  - name: approve-prod
    gate: Ship production release?
`,
			"presets/deploy-clear.yaml": `extends: deploy
steps:
  - name: approve-prod
    gate:
      timeout: null
      details: ""
`,
			"presets/no-checkout.yaml": `description: Gate without checkout step.
steps:
  - name: prepare
    run: prepare.sh
  - name: approve
    gate: Continue?
  - name: finish
    run: finish.sh
`,
		}
		loaded, err := Load(writeFiles(t, files))
		if err != nil {
			t.Fatalf("Load() err = %v", err)
		}

		deploy := loaded.Presets["deploy"]
		shortGate := deploy.Steps[2]
		if shortGate.Gate == nil || shortGate.Gate.Message != "Promote to staging check?" || shortGate.Gate.TimeoutMillis != 0 || shortGate.Gate.Details != "" {
			t.Fatalf("shortGate = %+v", shortGate)
		}
		if shortGate.Harness != "" || shortGate.Model != "" {
			t.Fatalf("gate step should not inherit preset harness/model: %+v", shortGate)
		}
		fullGate := deploy.Steps[4]
		if fullGate.Gate == nil || fullGate.Gate.Message != "Promote to production?" || fullGate.Gate.TimeoutMillis != (24*time.Hour).Milliseconds() || fullGate.Gate.Details != "smoke-test.md" {
			t.Fatalf("fullGate = %+v", fullGate)
		}
		// WithOverride must preserve gate steps without attaching harness/model.
		overridden := deploy.WithOverride("codex", "gpt-5")
		if overridden.Steps[4].Gate == nil || overridden.Steps[4].Harness != "" || overridden.Steps[4].Model != "" {
			t.Fatalf("overridden gate step = %+v", overridden.Steps[4])
		}

		// Override only timeout preserves message and details.
		fastGate := loaded.Presets["deploy-fast"].Steps[4].Gate
		if fastGate == nil || fastGate.Message != "Promote to production?" || fastGate.TimeoutMillis != (2*time.Hour).Milliseconds() || fastGate.Details != "smoke-test.md" {
			t.Fatalf("fastGate = %+v", fastGate)
		}

		// Short-form override updates message while preserving timeout and details.
		customGate := loaded.Presets["deploy-custom"].Steps[4].Gate
		if customGate == nil || customGate.Message != "Ship production release?" || customGate.TimeoutMillis != (24*time.Hour).Milliseconds() || customGate.Details != "smoke-test.md" {
			t.Fatalf("customGate = %+v", customGate)
		}

		// Null timeout and empty details clear inherited fields.
		clearGate := loaded.Presets["deploy-clear"].Steps[4].Gate
		if clearGate == nil || clearGate.Message != "Promote to production?" || clearGate.TimeoutMillis != 0 || clearGate.Details != "" {
			t.Fatalf("clearGate = %+v", clearGate)
		}

		// Gate without checkout is valid when not first or last.
		if g := loaded.Presets["no-checkout"].Steps[1].Gate; g == nil || g.Message != "Continue?" {
			t.Fatalf("no-checkout gate = %+v", g)
		}
	})

	t.Run("validation errors", func(t *testing.T) {
		for _, tc := range []struct {
			name, yaml, want string
		}{
			{
				name: "gate combined with run",
				yaml: "description: Bad.\nsteps:\n  - name: a\n    run: true\n  - name: b\n    run: true\n    gate: Go?\n  - name: c\n    run: true\n",
				want: "gate cannot be combined with agent or run",
			},
			{
				name: "gate combined with agent",
				yaml: "description: Bad.\nsteps:\n  - name: a\n    run: true\n  - name: b\n    agent: work\n    gate: Go?\n  - name: c\n    run: true\n",
				want: "gate cannot be combined with agent or run",
			},
			{
				name: "empty message scalar",
				yaml: "description: Bad.\nsteps:\n  - name: a\n    run: true\n  - name: b\n    gate: \"   \"\n  - name: c\n    run: true\n",
				want: "gate message is required",
			},
			{
				name: "missing message in mapping",
				yaml: "description: Bad.\nsteps:\n  - name: a\n    run: true\n  - name: b\n    gate:\n      timeout: 1h\n  - name: c\n    run: true\n",
				want: "gate message is required",
			},
			{
				name: "oversize message",
				yaml: "description: Bad.\nsteps:\n  - name: a\n    run: true\n  - name: b\n    gate: \"" + strings.Repeat("a", MaxGateMessageBytes+1) + "\"\n  - name: c\n    run: true\n",
				want: "at most 1024 bytes",
			},
			{
				name: "unknown key inside gate mapping",
				yaml: "description: Bad.\nsteps:\n  - name: a\n    run: true\n  - name: b\n    gate:\n      message: Go?\n      messge: typo\n  - name: c\n    run: true\n",
				want: "unknown key gate.messge",
			},
			{
				name: "invalid gate timeout",
				yaml: "description: Bad.\nsteps:\n  - name: a\n    run: true\n  - name: b\n    gate:\n      message: Go?\n      timeout: -5m\n  - name: c\n    run: true\n",
				want: "positive duration",
			},
			{
				name: "step-level timeout on gate",
				yaml: "description: Bad.\nsteps:\n  - name: a\n    run: true\n  - name: b\n    gate: Go?\n    timeout: 24h\n  - name: c\n    run: true\n",
				want: "put timeout inside gate:",
			},
			{
				name: "details path traversal",
				yaml: "description: Bad.\nsteps:\n  - name: a\n    run: true\n  - name: b\n    gate:\n      message: Go?\n      details: ../foo\n  - name: c\n    run: true\n",
				want: "invalid gate details filename",
			},
			{
				name: "details with slash",
				yaml: "description: Bad.\nsteps:\n  - name: a\n    run: true\n  - name: b\n    gate:\n      message: Go?\n      details: sub/spec.md\n  - name: c\n    run: true\n",
				want: "invalid gate details filename",
			},
			{
				name: "details leading dot",
				yaml: "description: Bad.\nsteps:\n  - name: a\n    run: true\n  - name: b\n    gate:\n      message: Go?\n      details: .hidden\n  - name: c\n    run: true\n",
				want: "invalid gate details filename",
			},
			{
				name: "gate as first step",
				yaml: "description: Bad.\nsteps:\n  - name: approve\n    gate: Go?\n  - name: finish\n    run: true\n",
				want: "gate cannot be the first step",
			},
			{
				name: "gate as last step",
				yaml: "description: Bad.\nsteps:\n  - name: checkout\n    run: true\n  - name: approve\n    gate: Go?\n",
				want: "gate cannot be the last step",
			},
			{
				name: "gate before checkout",
				yaml: "description: Bad.\nsteps:\n  - name: prep\n    run: true\n  - name: approve\n    gate: Go?\n  - name: checkout\n    run: true\n  - name: finish\n    run: true\n",
				want: "gate must appear after checkout",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				files := map[string]string{
					"agents/work.md":       "---\nharness: claude\n---\nWork.\n",
					"presets/default.yaml": tc.yaml,
				}
				if _, err := Load(writeFiles(t, files)); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("Load() err = %v, want %q", err, tc.want)
				}
			})
		}
	})
}

// A pipeline that declares pull_request: false tells the engine not to read a
// missing pull request as a failed job. Unset means one is expected.
func TestPullRequestFlag(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"pipelines/default.yaml":    defaultPreset,
		"pipelines/merge-only.yaml": "description: Merges into a task branch.\nextends: default\npull_request: false\n",
		"pipelines/expects-pr.yaml": "description: Expects a pull request again.\nextends: merge-only\n",
		"pipelines/overridden.yaml": "description: Opens one after all.\nextends: merge-only\npull_request: true\n",
	})
	loaded, err := Load(dir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	for name, want := range map[string]bool{
		"default": false, "merge-only": true, "expects-pr": true, "overridden": false,
	} {
		p, ok := loaded.Pipeline(name)
		if !ok {
			t.Fatalf("Pipeline(%s) not found", name)
		}
		if p.NoPullRequest != want {
			t.Fatalf("Pipeline(%s).NoPullRequest = %v, want %v", name, p.NoPullRequest, want)
		}
	}
}
