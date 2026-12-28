package factory

import (
	"slices"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/runner"
)

const (
	sandboxAgentMD = "---\nharness: codex\nmodel: gpt-5-codex\ncodex_sandbox: workspace-write\n---\nImplement safely.\n"
	plainAgentMD   = "---\nharness: claude\nmodel: sonnet\n---\nReview changes.\n"
)

func TestLoadRejectsCrossHarnessOverridesOnCodexSandboxAgents(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
	}{
		{
			name: "directory pipeline-level harness override via agent step",
			files: map[string]string{
				"agents/implement.md": sandboxAgentMD,
				"pipelines/default.yaml": `description: Sandboxed pipeline overridden at pipeline level.
harness: claude
steps:
  - name: implement
    agent: implement
`,
			},
		},
		{
			name: "directory step-level harness override via agent step",
			files: map[string]string{
				"agents/implement.md": sandboxAgentMD,
				"presets/default.yaml": `description: Sandboxed step overridden at step level.
steps:
  - name: implement
    agent: implement
    harness: claude
`,
			},
		},
		{
			name: "directory step-level harness override via run command",
			files: map[string]string{
				"agents/implement.md": sandboxAgentMD,
				"pipelines/default.yaml": `description: Sandboxed agent invoked directly in run.
steps:
  - name: implement
    run: machinist agent implement
    harness: agy
`,
			},
		},
		{
			name: "directory script-invoked agent with pipeline harness override",
			files: map[string]string{
				"agents/implement.md": sandboxAgentMD,
				"scripts/work.sh":     "#!/bin/sh\nmachinist agent implement\n",
				"pipelines/default.yaml": `description: Script invokes sandboxed agent.
harness: pi
steps:
  - name: implement
    run: work.sh
`,
			},
		},
		{
			name: "directory script-invoked agent with step harness override",
			files: map[string]string{
				"agents/implement.md": sandboxAgentMD,
				"scripts/work.sh":     "#!/bin/sh\nmachinist agent implement\n",
				"pipelines/default.yaml": `description: Script invokes sandboxed agent with step harness override.
steps:
  - name: implement
    run: ./work.sh
    harness: claude
`,
			},
		},
		{
			name: "directory extends overrides pipeline harness",
			files: map[string]string{
				"agents/implement.md": sandboxAgentMD,
				"pipelines/base.yaml": `description: Base sandboxed pipeline.
steps:
  - name: implement
    agent: implement
`,
				"pipelines/child.yaml": `extends: base
harness: claude
`,
			},
		},
		{
			name: "directory extends overrides step harness",
			files: map[string]string{
				"agents/implement.md": sandboxAgentMD,
				"pipelines/base.yaml": `description: Base sandboxed pipeline.
steps:
  - name: implement
    agent: implement
`,
				"pipelines/child.yaml": `extends: base
steps:
  - name: implement
    harness: claude
`,
			},
		},
		{
			name: "directory extends inherits non-codex pipeline harness onto added sandboxed step",
			files: map[string]string{
				"agents/implement.md": sandboxAgentMD,
				"agents/review.md":    plainAgentMD,
				"pipelines/base.yaml": `description: Base claude pipeline.
harness: claude
steps:
  - name: review
    agent: review
`,
				"pipelines/child.yaml": `extends: base
steps:
  - name: implement
    before: review
    agent: implement
`,
			},
		},
		{
			name: "consolidated factory.yaml pipeline-level override",
			files: map[string]string{
				"agents/implement.md": sandboxAgentMD,
				"factory.yaml": `schema_version: "1"
pipelines:
  default:
    description: Consolidated sandboxed pipeline.
    harness: claude
    steps:
      - name: implement
        agent: implement
`,
			},
		},
		{
			name: "consolidated factory.yaml agent_defaults plus extends and script override",
			files: map[string]string{
				"agents/implement.md": "---\ncodex_sandbox: workspace-write\n---\nImplement with defaults.\n",
				"scripts/work.sh":     "#!/bin/sh\nmachinist agent implement\n",
				"factory.yaml": `schema_version: "1"
agent_defaults:
  harness: codex
  model: gpt-5-codex
pipelines:
  base:
    description: Base pipeline.
    steps:
      - name: implement
        run: work.sh
  child:
    extends: base
    harness: claude
`,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeFiles(t, tc.files))
			if err == nil {
				t.Fatalf("Load() succeeded, want error mentioning codex_sandbox")
			}
			if !strings.Contains(err.Error(), "codex_sandbox") {
				t.Fatalf("Load() err = %q, want codex_sandbox", err.Error())
			}
		})
	}
}

func TestLoadAndValidateAcceptValidOverridesOnCodexSandboxAgents(t *testing.T) {
	files := map[string]string{
		"agents/implement.md": sandboxAgentMD,
		"agents/review.md":    plainAgentMD,
		"scripts/work.sh":     "#!/bin/sh\nmachinist agent implement\n",
		"pipelines/same-harness.yaml": `description: Same harness and model override.
harness: codex
model: gpt-5.1-codex
steps:
  - name: implement
    agent: implement
  - name: review
    agent: review
    harness: claude
`,
		"pipelines/model-only.yaml": `description: Model-only override on sandboxed script step.
model: gpt-5.1-codex
steps:
  - name: implement
    run: work.sh
  - name: review
    agent: review
    harness: agy
`,
		"pipelines/explicit-step-codex.yaml": `description: Pipeline overrides to claude while sandboxed step explicitly stays codex.
harness: claude
steps:
  - name: implement
    agent: implement
    harness: codex
    model: gpt-5.1-codex
  - name: review
    agent: review
`,
		"pipelines/plain.yaml": `description: Pipeline with no sandboxed agents.
harness: agy
steps:
  - name: review
    agent: review
`,
		"automations/same-harness.md": `---
repo: owner/repo
pipeline: model-only
harness: codex
model: gpt-5.2-codex
---
Run with codex.
`,
		"automations/model-only.md": `---
repo: owner/repo
pipeline: same-harness
model: gpt-5.2-codex
---
Run with model only.
`,
		"automations/plain-override.md": `---
repo: owner/repo
pipeline: plain
harness: pi
---
Run plain pipeline on pi.
`,
	}

	loaded, err := Load(writeFiles(t, files))
	if err != nil {
		t.Fatalf("Load() unexpected err = %v", err)
	}
	if err := loaded.Validate("same-harness", []string{"owner/repo"}); err != nil {
		t.Fatalf("Validate() unexpected err = %v", err)
	}

	// Verify codex_sandbox agent stays on codex with overridden model.
	p := loaded.Presets["same-harness"]
	implAgents := loaded.StepAgents(p.EffectiveStep(p.Steps[0]))
	if len(implAgents) != 1 || implAgents[0].Harness != "codex" || implAgents[0].Model != "gpt-5.1-codex" {
		t.Fatalf("same-harness implement agents = %+v", implAgents)
	}
	if loaded.Agents["implement"].CodexSandbox != "workspace-write" {
		t.Fatalf("implement CodexSandbox = %q, want workspace-write", loaded.Agents["implement"].CodexSandbox)
	}
	if got := loaded.Needs(p); !slices.Equal(got, []string{"claude", "codex"}) {
		t.Fatalf("same-harness Needs = %v, want [claude codex]", got)
	}
	// Direct Presets map access also enforces ValidateOverride without needing Factory.Preset.
	if err := p.ValidateOverride("claude", ""); err == nil || !strings.Contains(err.Error(), "codex_sandbox") {
		t.Fatalf("direct Presets[\"same-harness\"].ValidateOverride(claude) = %v, want codex_sandbox error", err)
	}
	if err := p.ValidateOverride("codex", "gpt-5.2-codex"); err != nil {
		t.Fatalf("direct Presets[\"same-harness\"].ValidateOverride(codex) = %v", err)
	}
}

func TestValidateAutomationsRejectsCrossHarnessOverrideOnCodexSandbox(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"agents/implement.md": sandboxAgentMD,
		"scripts/work.sh":     "#!/bin/sh\nmachinist agent implement\n",
		"pipelines/default.yaml": `description: Sandboxed pipeline.
steps:
  - name: implement
    run: work.sh
`,
		"automations/nightly.md": `---
repo: owner/repo
pipeline: default
harness: claude
---
Run nightly.
`,
	})

	loaded, err := Load(dir)
	if err != nil {
		t.Fatalf("Load() unexpected err = %v", err)
	}
	if err := loaded.ValidateAutomations(); err == nil || !strings.Contains(err.Error(), "codex_sandbox") {
		t.Fatalf("ValidateAutomations() err = %v, want codex_sandbox error", err)
	}
	if err := loaded.Validate("default", []string{"owner/repo"}); err == nil || !strings.Contains(err.Error(), "codex_sandbox") {
		t.Fatalf("Validate() err = %v, want codex_sandbox error", err)
	}
}

func TestNeedsAndStepAgentsNeverMaskConflictingCodexSandboxOverride(t *testing.T) {
	f := &Factory{
		Files: map[string]string{
			"scripts/work.sh": "#!/bin/sh\nmachinist agent implement\n",
		},
		Agents: map[string]harness.Agent{
			"implement": {Name: "implement", Harness: "codex", Model: "gpt-5-codex", CodexSandbox: "workspace-write"},
			"review":    {Name: "review", Harness: "claude", Model: "sonnet"},
		},
	}
	preset := Preset{
		Name: "default",
		Steps: []runner.Step{
			{Name: "implement", Run: "work.sh"},
			{Name: "review", Run: "machinist agent review"},
		},
	}

	conflicting := preset.WithOverride("claude", "")
	if got := f.Needs(conflicting); slices.Contains(got, "codex") {
		t.Fatalf("Needs(conflicting) = %v; must not report codex for conflicting cross-harness override", got)
	}
	if got := f.StepAgents(conflicting.EffectiveStep(conflicting.Steps[0])); len(got) != 0 {
		t.Fatalf("StepAgents(conflicting sandbox step) = %+v; must not present conflicting override as codex", got)
	}
	// Non-sandbox step still resolves cleanly to claude.
	if got := f.StepAgents(conflicting.EffectiveStep(conflicting.Steps[1])); len(got) != 1 || got[0].Harness != "claude" {
		t.Fatalf("StepAgents(non-sandbox step) = %+v, want claude", got)
	}

	// Same-harness override still resolves to codex.
	same := preset.WithOverride("codex", "gpt-5.1-codex")
	if got := f.Needs(same); !slices.Equal(got, []string{"codex"}) {
		t.Fatalf("Needs(same) = %v, want [codex]", got)
	}
	if got := f.StepAgents(same.EffectiveStep(same.Steps[0])); len(got) != 1 || got[0].Harness != "codex" || got[0].Model != "gpt-5.1-codex" {
		t.Fatalf("StepAgents(same) = %+v, want codex/gpt-5.1-codex", got)
	}
}

func TestMigratePreservesCodexSandboxFactoryEquivalence(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"agents/implement.md": sandboxAgentMD,
		"scripts/work.sh":     "#!/bin/sh\nmachinist agent implement\n",
		"pipelines/default.yaml": `description: Sandboxed pipeline.
steps:
  - name: implement
    run: work.sh
`,
		"automations/nightly.md": `---
repo: owner/repo
pipeline: default
harness: codex
---
Run nightly.
`,
	})
	res, err := Migrate(dir, MigrateOptions{})
	if err != nil {
		t.Fatalf("Migrate preview err = %v", err)
	}
	if len(res.Pipelines) != 1 || res.Pipelines[0] != "default" {
		t.Fatalf("Migrate preview pipelines = %v, want [default]", res.Pipelines)
	}
}
