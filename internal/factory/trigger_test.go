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

func TestOnMergeParsingInheritanceValidationAndCycles(t *testing.T) {
	t.Run("single mapping, list, parent inputs, extends inheritance and replacement", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"presets/deploy.yaml": `description: Deploy a merged commit.
inputs:
  environment:
    description: Target environment
  region:
    description: Optional region
    default: us-east-1
steps:
  - name: deploy
    run: echo deploy
`,
			"presets/notify.yaml": `description: Notify release channel.
steps:
  - name: notify
    run: echo notify
`,
			"presets/single.yaml": `description: Single on_merge mapping.
inputs:
  environment:
    description: Inherited env
    default: staging
on_merge:
  preset: deploy
steps:
  - name: build
    run: echo build
`,
			"presets/multi.yaml": `description: Multi-target on_merge list.
on_merge:
  - preset: deploy
    vars:
      environment: staging
  - preset: deploy
    vars:
      environment: production
      region: eu-west-1
  - preset: notify
steps:
  - name: build
    run: echo build
`,
			"presets/child-inherit.yaml": `extends: single
`,
			"presets/child-replace.yaml": `extends: multi
on_merge:
  preset: notify
`,
			"presets/child-clear-list.yaml": `extends: single
on_merge: []
`,
			"presets/child-clear-null.yaml": `extends: single
on_merge: null
`,
		})

		loaded, err := Load(dir)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}

		single := loaded.Presets["single"]
		if len(single.OnMerge) != 1 || single.OnMerge[0].Preset != "deploy" || len(single.OnMerge[0].Vars) != 0 {
			t.Fatalf("single.OnMerge = %+v", single.OnMerge)
		}

		multi := loaded.Presets["multi"]
		if len(multi.OnMerge) != 3 {
			t.Fatalf("multi.OnMerge len = %d, want 3", len(multi.OnMerge))
		}
		if multi.OnMerge[0].Preset != "deploy" || !maps.Equal(multi.OnMerge[0].Vars, map[string]string{"environment": "staging"}) {
			t.Fatalf("multi.OnMerge[0] = %+v", multi.OnMerge[0])
		}
		if multi.OnMerge[1].Preset != "deploy" || !maps.Equal(multi.OnMerge[1].Vars, map[string]string{"environment": "production", "region": "eu-west-1"}) {
			t.Fatalf("multi.OnMerge[1] = %+v", multi.OnMerge[1])
		}
		if multi.OnMerge[2].Preset != "notify" || len(multi.OnMerge[2].Vars) != 0 {
			t.Fatalf("multi.OnMerge[2] = %+v", multi.OnMerge[2])
		}

		// WithOverride clones OnMerge so mutations cannot alias.
		overridden := multi.WithOverride("claude", "sonnet")
		overridden.OnMerge[0].Vars["environment"] = "mutated"
		if multi.OnMerge[0].Vars["environment"] != "staging" {
			t.Fatalf("WithOverride aliased OnMerge vars map")
		}

		// extends inherits parent's on_merge when omitted.
		inherited := loaded.Presets["child-inherit"]
		if len(inherited.OnMerge) != 1 || inherited.OnMerge[0].Preset != "deploy" {
			t.Fatalf("child-inherit.OnMerge = %+v", inherited.OnMerge)
		}

		// extends replaces parent's on_merge when set.
		replaced := loaded.Presets["child-replace"]
		if len(replaced.OnMerge) != 1 || replaced.OnMerge[0].Preset != "notify" {
			t.Fatalf("child-replace.OnMerge = %+v", replaced.OnMerge)
		}

		// extends clears parent's on_merge with [] or null.
		if got := loaded.Presets["child-clear-list"].OnMerge; len(got) != 0 {
			t.Fatalf("child-clear-list.OnMerge = %+v, want empty", got)
		}
		if got := loaded.Presets["child-clear-null"].OnMerge; len(got) != 0 {
			t.Fatalf("child-clear-null.OnMerge = %+v, want empty", got)
		}
	})

	t.Run("validation errors and combined cycles", func(t *testing.T) {
		baseFiles := func(extra map[string]string) map[string]string {
			files := map[string]string{
				"presets/target.yaml": `description: Target preset.
inputs:
  environment:
    description: Required env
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
				name: "scalar on_merge rejected",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\non_merge: target\nsteps:\n  - name: a\n    run: true\n",
				}),
				want: "on_merge must be a mapping or list of mappings",
			},
			{
				name: "non-mapping list entry rejected",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\non_merge:\n  - target\nsteps:\n  - name: a\n    run: true\n",
				}),
				want: "on_merge entry must be a mapping",
			},
			{
				name: "missing preset in on_merge mapping",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\non_merge:\n  vars:\n    environment: prod\nsteps:\n  - name: a\n    run: true\n",
				}),
				want: "on_merge preset is required",
			},
			{
				name: "unknown key inside on_merge mapping",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\non_merge:\n  preset: target\n  extra: nope\nsteps:\n  - name: a\n    run: true\n",
				}),
				want: "unknown key on_merge.extra",
			},
			{
				name: "missing target preset",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\non_merge:\n  preset: does-not-exist\nsteps:\n  - name: a\n    run: true\n",
				}),
				want: `on_merge references unknown preset "does-not-exist"`,
			},
			{
				name: "missing required input",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\non_merge:\n  preset: target\nsteps:\n  - name: a\n    run: true\n",
				}),
				want: `requires input "environment"`,
			},
			{
				name: "empty required input in on_merge vars",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\non_merge:\n  preset: target\n  vars:\n    environment: \"\"\nsteps:\n  - name: a\n    run: true\n",
				}),
				want: `requires non-empty input "environment"`,
			},
			{
				name: "unknown input in on_merge vars",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\non_merge:\n  preset: target\n  vars:\n    environment: prod\n    bogus: val\nsteps:\n  - name: a\n    run: true\n",
				}),
				want: `on_merge var "bogus" is not an input of preset "target"`,
			},
			{
				name: "reserved repo in on_merge vars",
				files: baseFiles(map[string]string{
					"presets/default.yaml": "description: Bad.\non_merge:\n  preset: target\n  vars:\n    environment: prod\n    repo: owner/other\nsteps:\n  - name: a\n    run: true\n",
				}),
				want: `on_merge var "repo" is reserved`,
			},
			{
				name: "on_merge self cycle",
				files: map[string]string{
					"presets/a.yaml": "description: Self cycle.\non_merge:\n  preset: a\nsteps:\n  - name: work\n    run: true\n",
				},
				want: "trigger cycle: a -> a",
			},
			{
				name: "on_merge two-preset cycle",
				files: map[string]string{
					"presets/a.yaml": "description: A.\non_merge:\n  preset: b\nsteps:\n  - name: work\n    run: true\n",
					"presets/b.yaml": "description: B.\non_merge:\n  preset: a\nsteps:\n  - name: work\n    run: true\n",
				},
				want: "trigger cycle: a -> b -> a",
			},
			{
				name: "combined trigger step and on_merge cycle",
				files: map[string]string{
					"presets/a.yaml": "description: A.\nsteps:\n  - name: go-b\n    trigger: b\n",
					"presets/b.yaml": "description: B.\non_merge:\n  preset: a\nsteps:\n  - name: work\n    run: true\n",
				},
				want: "trigger cycle: a -> b -> a",
			},
			{
				name: "combined on_merge and trigger step cycle via extends",
				files: map[string]string{
					"presets/base.yaml":  "description: Base.\non_merge:\n  preset: b\nsteps:\n  - name: work\n    run: true\n",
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
