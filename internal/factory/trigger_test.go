package factory

import (
	"maps"
	"strings"
	"testing"
)

func TestTriggerStepsAndCycleDetection(t *testing.T) {
	t.Run("shorthand, mapping, parent inputs, and extends", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"agents/work.md": "---\nharness: claude\n---\nWork.\n",
			"presets/gpu-tests.yaml": `description: Run GPU test suite.
steps:
  - name: test
    run: echo gpu
`,
			"presets/deploy.yaml": `description: Deploy to an environment.
inputs:
  environment:
    description: Target environment
  release_tag:
    description: Optional tag
    default: ""
steps:
  - name: deploy
    run: echo deploy
`,
			"presets/default.yaml": `description: Build and trigger downstream jobs.
harness: claude
model: sonnet
inputs:
  environment:
    description: Inherited environment
    default: staging
steps:
  - name: build
    run: echo build
  - name: run-gpu
    trigger: gpu-tests
  - name: deploy-default
    trigger:
      preset: deploy
  - name: deploy-explicit
    trigger:
      preset: deploy
      vars:
        environment: production
        release_tag: v1.2.3
`,
			"presets/staging-only.yaml": `extends: default
steps:
  - name: deploy-explicit
    trigger:
      vars:
        environment: staging
  - name: extra-gpu
    after: build
    trigger: gpu-tests
`,
		})

		loaded, err := Load(dir)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}

		def := loaded.Presets["default"]
		if len(def.Steps) != 4 {
			t.Fatalf("default steps = %d, want 4", len(def.Steps))
		}
		if got := def.Steps[1].Trigger; got == nil || got.Preset != "gpu-tests" || len(got.Vars) != 0 {
			t.Fatalf("shorthand trigger = %+v, want preset=gpu-tests", got)
		}
		if def.Steps[1].Harness != "" || def.Steps[1].Model != "" {
			t.Fatalf("trigger step should not inherit harness/model: %+v", def.Steps[1])
		}
		if got := def.Steps[2].Trigger; got == nil || got.Preset != "deploy" || len(got.Vars) != 0 {
			t.Fatalf("parent-input trigger = %+v", got)
		}
		if got := def.Steps[3].Trigger; got == nil || got.Preset != "deploy" || !maps.Equal(got.Vars, map[string]string{"environment": "production", "release_tag": "v1.2.3"}) {
			t.Fatalf("explicit-vars trigger = %+v", got)
		}

		overridden := def.WithOverride("codex", "gpt-5")
		if overridden.Steps[1].Harness != "" || overridden.Steps[1].Model != "" || overridden.Steps[1].Trigger == nil {
			t.Fatalf("WithOverride mutated trigger step: %+v", overridden.Steps[1])
		}
		// Ensure clone isolation between preset and overridden copy.
		overridden.Steps[3].Trigger.Vars["environment"] = "mutated"
		if def.Steps[3].Trigger.Vars["environment"] != "production" {
			t.Fatalf("WithOverride aliased trigger vars map")
		}

		child := loaded.Presets["staging-only"]
		if len(child.Steps) != 5 {
			t.Fatalf("staging-only steps = %d, want 5", len(child.Steps))
		}
		if child.Steps[1].Name != "extra-gpu" || child.Steps[1].Trigger == nil || child.Steps[1].Trigger.Preset != "gpu-tests" {
			t.Fatalf("inserted trigger step = %+v", child.Steps[1])
		}
		if got := child.Steps[4].Trigger; got == nil || got.Preset != "deploy" || got.Vars["environment"] != "staging" || got.Vars["release_tag"] != "v1.2.3" {
			t.Fatalf("merged trigger vars = %+v", got)
		}
	})

	t.Run("validation errors", func(t *testing.T) {
		baseFiles := func(extra map[string]string) map[string]string {
			files := map[string]string{
				"agents/work.md": "---\nharness: claude\n---\nWork.\n",
				"presets/target.yaml": `description: Target preset.
inputs:
  environment:
    description: Required target environment
  region:
    description: Optional region
    default: us-east-1
steps:
  - name: run
    run: true
`,
			}
			maps.Copy(files, extra)
			return files
		}

		cases := []struct {
			name  string
			files map[string]string
			want  string
		}{
			{
				name: "trigger combined with run",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\nsteps:\n  - name: a\n    run: true\n    trigger: target\n",
				}),
				want: "trigger cannot be combined with agent, run, or gate",
			},
			{
				name: "trigger combined with agent",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\nsteps:\n  - name: a\n    agent: work\n    trigger: target\n",
				}),
				want: "trigger cannot be combined with agent, run, or gate",
			},
			{
				name: "trigger combined with gate",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\nsteps:\n  - name: a\n    run: true\n  - name: b\n    gate: Continue?\n    trigger: target\n  - name: c\n    run: true\n",
				}),
				want: "gate cannot be combined with trigger",
			},
			{
				name: "trigger with step timeout",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\nsteps:\n  - name: a\n    trigger: target\n    timeout: 5m\n",
				}),
				want: "trigger steps cannot set timeout or idle_timeout",
			},
			{
				name: "trigger with harness",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\nsteps:\n  - name: a\n    trigger: target\n    harness: claude\n",
				}),
				want: "trigger steps cannot set harness or model",
			},
			{
				name: "unknown key inside trigger mapping",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\nsteps:\n  - name: a\n    trigger:\n      preset: target\n      unknown: yes\n",
				}),
				want: "unknown key trigger.unknown",
			},
			{
				name: "missing target preset",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\nsteps:\n  - name: a\n    trigger: does-not-exist\n",
				}),
				want: `trigger references unknown preset "does-not-exist"`,
			},
			{
				name: "missing required child input",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\nsteps:\n  - name: a\n    trigger: target\n",
				}),
				want: `requires input "environment"`,
			},
			{
				name: "empty required child input in trigger vars",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\nsteps:\n  - name: a\n    trigger:\n      preset: target\n      vars:\n        environment: \"\"\n",
				}),
				want: `requires non-empty input "environment"`,
			},
			{
				name: "unknown child input in trigger vars",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\nsteps:\n  - name: a\n    trigger:\n      preset: target\n      vars:\n        environment: prod\n        bogus: val\n",
				}),
				want: `trigger var "bogus" is not an input of preset "target"`,
			},
			{
				name: "reserved repo in trigger vars",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\nsteps:\n  - name: a\n    trigger:\n      preset: target\n      vars:\n        environment: prod\n        repo: owner/other\n",
				}),
				want: `trigger var "repo" is reserved`,
			},
			{
				name: "oversize trigger var value",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\nsteps:\n  - name: a\n    trigger:\n      preset: target\n      vars:\n        environment: \"" + strings.Repeat("x", MaxInputBytes+1) + "\"\n",
				}),
				want: "at most 1024 bytes",
			},
			{
				name: "NUL byte in trigger var value",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\nsteps:\n  - name: a\n    trigger:\n      preset: target\n      vars:\n        environment: \"prod\\0bad\"\n",
				}),
				want: "must not contain NUL bytes",
			},
			{
				name: "self cycle",
				files: map[string]string{
					"presets/a.yaml": "description: Self cycle.\nsteps:\n  - name: loop\n    trigger: a\n",
				},
				want: "trigger cycle: a -> a",
			},
			{
				name: "two-preset cycle",
				files: map[string]string{
					"presets/a.yaml": "description: A.\nsteps:\n  - name: go-b\n    trigger: b\n",
					"presets/b.yaml": "description: B.\nsteps:\n  - name: go-a\n    trigger: a\n",
				},
				want: "trigger cycle: a -> b -> a",
			},
			{
				name: "cycle through extends",
				files: map[string]string{
					"presets/base.yaml":  "description: Base.\nsteps:\n  - name: go-b\n    trigger: b\n",
					"presets/child.yaml": "extends: base\n",
					"presets/b.yaml":     "description: B.\nsteps:\n  - name: go-child\n    trigger: child\n",
				},
				want: "trigger cycle: b -> child -> b",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := Load(writeFiles(t, tc.files))
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("Load() err = %v, want substring %q", err, tc.want)
				}
			})
		}
	})
}
