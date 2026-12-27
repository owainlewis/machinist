package factory

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
)

func TestConsolidatedFactoryMatchesDirectoryFactory(t *testing.T) {
	sharedFiles := map[string]string{
		"agents/implement.md":  "---\nharness: claude\nmodel: sonnet\n---\nImplement the change.\n",
		"agents/review.md":     "---\nharness: codex\nmodel: gpt-5-codex\n---\nReview the change.\n",
		"agents/spec.md":       "---\nharness: claude\n---\nWrite a spec.\n",
		"prompts/rules.md":     "Follow repository rules.\n",
		"scripts/checkout.sh":  "#!/bin/sh\necho checkout\n",
		"scripts/review.sh":    "#!/bin/sh\nmachinist agent review\n",
		"scripts/deploy.sh":    "#!/bin/sh\necho deploy \"$1\"\n",
		"automations/daily.md": "---\nschedule: \"0 9 * * 1-5\"\ntimezone: UTC\nrepo: owner/repo\npipeline: feature\nvars:\n  release_tag: v1.0.0\n---\nShip daily feature.\n",
	}

	dirFiles := maps.Clone(sharedFiles)
	dirFiles["pipelines/notify.yaml"] = `description: Notify after deploy.
inputs:
  release_tag:
    description: Release tag
steps:
  - name: notify
    run: echo "$MACHINIST_INPUT_RELEASE_TAG"
`
	dirFiles["presets/deploy.yaml"] = `description: Deploy a merged commit.
timeout: 30m
runs_on: [deploy, linux]
inputs:
  environment:
    description: Target environment
    default: staging
  release_tag:
    description: Release tag
on_merge:
  pipeline: notify
steps:
  - name: checkout
    timeout: 5m
    run: checkout.sh
  - name: deploy-staging
    run: deploy.sh "$MACHINIST_INPUT_ENVIRONMENT"
  - name: approve-prod
    gate:
      message: Promote to production?
      timeout: 24h
      details: smoke.md
  - name: deploy-prod
    run: deploy.sh production
`
	dirFiles["pipelines/default.yaml"] = `description: Default build and implement pipeline.
timeout: 60m
runs_on: [linux]
inputs:
  environment:
    description: Default environment
    default: staging
  note:
    description: Optional note
    default: ""
steps:
  - name: checkout
    timeout: 5m
    run: checkout.sh
  - name: implement
    idle_timeout: 20m
    agent: implement
  - name: audit
    run: review.sh
`
	dirFiles["pipelines/feature.yaml"] = `description: Write a spec, get approval, implement, and deploy.
extends: default
harness: agy
model: gemini-4-neon-high
runs_on: []
inputs:
  environment:
    default: preview
  release_tag:
    description: Release tag to deploy
on_merge:
  - pipeline: deploy
    vars:
      environment: staging
  - preset: notify
steps:
  - name: spec
    before: implement
    agent: spec
  - name: approve-spec
    before: implement
    gate: Build this spec?
  - name: review
    after: implement
    harness: codex
    model: gpt-5-codex
    run: review.sh
  - name: kick-deploy
    after: implement
    trigger:
      pipeline: deploy
      vars:
        environment: preview
`
	dirFiles["pipelines/feature-fast.yaml"] = `description: Fast feature variant overriding gate and trigger.
extends: feature
on_merge: []
steps:
  - name: approve-spec
    gate:
      timeout: 12h
      details: spec.md
  - name: kick-deploy
    trigger:
      vars:
        environment: prod
  - name: kick-notify
    trigger: notify
`

	consolidatedFiles := maps.Clone(sharedFiles)
	consolidatedFiles["factory.yaml"] = `schema_version: "1"
name: gradientwork
description: Engineering jobs for Gradientwork

pipelines:
  notify:
    description: Notify after deploy.
    inputs:
      release_tag:
        description: Release tag
    steps:
      - name: notify
        run: echo "$MACHINIST_INPUT_RELEASE_TAG"

  deploy:
    description: Deploy a merged commit.
    timeout: 30m
    runs_on: [deploy, linux]
    inputs:
      environment:
        description: Target environment
        default: staging
      release_tag:
        description: Release tag
    on_merge:
      pipeline: notify
    steps:
      - name: checkout
        timeout: 5m
        run: checkout.sh
      - name: deploy-staging
        run: deploy.sh "$MACHINIST_INPUT_ENVIRONMENT"
      - name: approve-prod
        gate:
          message: Promote to production?
          timeout: 24h
          details: smoke.md
      - name: deploy-prod
        run: deploy.sh production

  default:
    description: Default build and implement pipeline.
    timeout: 60m
    runs_on: [linux]
    inputs:
      environment:
        description: Default environment
        default: staging
      note:
        description: Optional note
        default: ""
    steps:
      - name: checkout
        timeout: 5m
        run: checkout.sh
      - name: implement
        idle_timeout: 20m
        agent: implement
      - name: audit
        run: review.sh

  feature:
    description: Write a spec, get approval, implement, and deploy.
    extends: default
    harness: agy
    model: gemini-4-neon-high
    runs_on: []
    inputs:
      environment:
        default: preview
      release_tag:
        description: Release tag to deploy
    on_merge:
      - pipeline: deploy
        vars:
          environment: staging
      - preset: notify
    steps:
      - name: spec
        before: implement
        agent: spec
      - name: approve-spec
        before: implement
        gate: Build this spec?
      - name: review
        after: implement
        harness: codex
        model: gpt-5-codex
        run: review.sh
      - name: kick-deploy
        after: implement
        trigger:
          pipeline: deploy
          vars:
            environment: preview

  feature-fast:
    description: Fast feature variant overriding gate and trigger.
    extends: feature
    on_merge: []
    steps:
      - name: approve-spec
        gate:
          timeout: 12h
          details: spec.md
      - name: kick-deploy
        trigger:
          vars:
            environment: prod
      - name: kick-notify
        trigger: notify
`

	dirLoaded, err := Load(writeFiles(t, dirFiles))
	if err != nil {
		t.Fatalf("Load(directory) error = %v", err)
	}
	consLoaded, err := Load(writeFiles(t, consolidatedFiles))
	if err != nil {
		t.Fatalf("Load(consolidated) error = %v", err)
	}

	if consLoaded.SchemaVersion != "1" || consLoaded.Name != "gradientwork" || consLoaded.Description != "Engineering jobs for Gradientwork" {
		t.Fatalf("metadata = (%q, %q, %q)", consLoaded.SchemaVersion, consLoaded.Name, consLoaded.Description)
	}
	if dirLoaded.SchemaVersion != "" || dirLoaded.Name != "" || dirLoaded.Description != "" {
		t.Fatalf("directory metadata = (%q, %q, %q), want empty", dirLoaded.SchemaVersion, dirLoaded.Name, dirLoaded.Description)
	}

	if !reflect.DeepEqual(consLoaded.Presets, dirLoaded.Presets) {
		t.Fatalf("Presets mismatch:\nconsolidated = %#v\ndirectory    = %#v", consLoaded.Presets, dirLoaded.Presets)
	}
	if !reflect.DeepEqual(consLoaded.Agents, dirLoaded.Agents) {
		t.Fatalf("Agents mismatch:\nconsolidated = %#v\ndirectory    = %#v", consLoaded.Agents, dirLoaded.Agents)
	}
	if !reflect.DeepEqual(consLoaded.Files, dirLoaded.Files) {
		t.Fatalf("Files mismatch:\nconsolidated = %#v\ndirectory    = %#v", consLoaded.Files, dirLoaded.Files)
	}
	if !reflect.DeepEqual(consLoaded.Automations, dirLoaded.Automations) {
		t.Fatalf("Automations mismatch:\nconsolidated = %#v\ndirectory    = %#v", consLoaded.Automations, dirLoaded.Automations)
	}

	for _, name := range slices.Sorted(maps.Keys(dirLoaded.Presets)) {
		dirPreset, ok1 := dirLoaded.Pipeline(name)
		consPreset, ok2 := consLoaded.Pipeline(name)
		if !ok1 || !ok2 {
			t.Fatalf("Pipeline(%q) ok = (%v, %v)", name, ok1, ok2)
		}
		if !slices.Equal(consLoaded.Needs(consPreset), dirLoaded.Needs(dirPreset)) {
			t.Fatalf("%s Needs mismatch: %v vs %v", name, consLoaded.Needs(consPreset), dirLoaded.Needs(dirPreset))
		}
		for i := range dirPreset.Steps {
			dirEff := dirPreset.EffectiveStep(dirPreset.Steps[i])
			consEff := consPreset.EffectiveStep(consPreset.Steps[i])
			if !reflect.DeepEqual(consEff, dirEff) {
				t.Fatalf("%s step %d EffectiveStep mismatch: %#v vs %#v", name, i, consEff, dirEff)
			}
			if !reflect.DeepEqual(consLoaded.StepAgents(consEff), dirLoaded.StepAgents(dirEff)) {
				t.Fatalf("%s step %d StepAgents mismatch", name, i)
			}
			if !reflect.DeepEqual(consLoaded.StepScripts(consEff), dirLoaded.StepScripts(dirEff)) {
				t.Fatalf("%s step %d StepScripts mismatch", name, i)
			}
		}
		for _, ov := range []struct{ harness, model string }{
			{"codex", "gpt-5-codex"},
			{"pi", ""},
			{"", "opus"},
		} {
			if !reflect.DeepEqual(consPreset.WithOverride(ov.harness, ov.model), dirPreset.WithOverride(ov.harness, ov.model)) {
				t.Fatalf("%s WithOverride(%q, %q) mismatch", name, ov.harness, ov.model)
			}
		}
	}

	// Verify ResolveVars matches on both valid and error cases.
	for _, tc := range []struct {
		pipeline string
		vars     map[string]string
		wantErr  bool
	}{
		{"feature", map[string]string{"release_tag": "v2.0.0"}, false},
		{"feature", map[string]string{}, true},
		{"feature-fast", map[string]string{"release_tag": "v2.0.0"}, false},
		{"feature-fast", map[string]string{"release_tag": ""}, true},
	} {
		dirGot, dirErr := dirLoaded.Presets[tc.pipeline].ResolveVars(tc.vars)
		consGot, consErr := consLoaded.Presets[tc.pipeline].ResolveVars(tc.vars)
		if (dirErr != nil) != tc.wantErr || (consErr != nil) != tc.wantErr {
			t.Fatalf("%s ResolveVars(%v) err = (%v, %v), wantErr=%v", tc.pipeline, tc.vars, dirErr, consErr, tc.wantErr)
		}
		if !reflect.DeepEqual(consGot, dirGot) {
			t.Fatalf("%s ResolveVars(%v) = %v vs %v", tc.pipeline, tc.vars, consGot, dirGot)
		}
	}

	if err := dirLoaded.Validate("default", []string{"owner/repo"}); err != nil {
		t.Fatalf("dirLoaded.Validate: %v", err)
	}
	if err := consLoaded.Validate("default", []string{"owner/repo"}); err != nil {
		t.Fatalf("consLoaded.Validate: %v", err)
	}
	if err := consLoaded.ValidateAutomations(); err != nil {
		t.Fatalf("consLoaded.ValidateAutomations: %v", err)
	}
}

func TestConsolidatedFactoryOptionalIdentityAndEmptyDirectories(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"factory.yaml": `schema_version: "1"
pipelines:
  default:
    description: Minimal pipeline without factory name or description.
    steps:
      - name: work
        run: echo ok
`,
	})
	// Empty pipelines/ and presets/ directories (plus non-pipeline placeholder) are harmless.
	for _, subdir := range []string{"pipelines", "presets"} {
		if err := os.MkdirAll(filepath.Join(dir, subdir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "pipelines", ".gitkeep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	layout, err := DetectLayout(dir)
	if err != nil {
		t.Fatalf("DetectLayout() error = %v", err)
	}
	if layout != LayoutConsolidated {
		t.Fatalf("DetectLayout() = %v, want LayoutConsolidated", layout)
	}

	loaded, err := Load(dir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if loaded.SchemaVersion != "1" || loaded.Name != "" || loaded.Description != "" {
		t.Fatalf("metadata = (%q, %q, %q), want (1, '', '')", loaded.SchemaVersion, loaded.Name, loaded.Description)
	}
	if p, ok := loaded.Pipeline("default"); !ok || len(p.Steps) != 1 || p.Steps[0].Name != "work" {
		t.Fatalf("default pipeline = %+v, ok=%v", p, ok)
	}
}

func TestConsolidatedFactoryValidationErrors(t *testing.T) {
	validPipeline := "    description: Valid.\n    steps:\n      - name: work\n        run: echo ok\n"
	validYAML := "schema_version: \"1\"\npipelines:\n  default:\n" + validPipeline

	cases := []struct {
		name  string
		files map[string]string
		wants []string
	}{
		{
			name:  "empty factory.yaml",
			files: map[string]string{"factory.yaml": ""},
			wants: []string{"factory.yaml", `schema_version: "1"`, `"pipelines"`},
		},
		{
			name:  "null factory.yaml",
			files: map[string]string{"factory.yaml": "null\n"},
			wants: []string{"factory.yaml", `schema_version: "1"`, `"pipelines"`},
		},
		{
			name:  "non-mapping root",
			files: map[string]string{"factory.yaml": "- a\n- b\n"},
			wants: []string{"factory.yaml", "YAML mapping", `schema_version: "1"`},
		},
		{
			name:  "multiple YAML documents",
			files: map[string]string{"factory.yaml": validYAML + "---\nschema_version: \"1\"\n"},
			wants: []string{"factory.yaml", "only one YAML document", "remove"},
		},
		{
			name:  "YAML syntax error does not fall back",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\npipelines: [\n"},
			wants: []string{"factory.yaml"},
		},
		{
			name:  "missing schema_version",
			files: map[string]string{"factory.yaml": "pipelines:\n  default:\n" + validPipeline},
			wants: []string{"factory.yaml", "schema_version is required", `set schema_version: "1"`},
		},
		{
			name:  "unquoted integer schema_version",
			files: map[string]string{"factory.yaml": "schema_version: 1\npipelines:\n  default:\n" + validPipeline},
			wants: []string{"factory.yaml", "line 1", `schema_version must be the string "1"`, `set schema_version: "1"`},
		},
		{
			name:  "unsupported schema_version",
			files: map[string]string{"factory.yaml": "schema_version: \"2\"\npipelines:\n  default:\n" + validPipeline},
			wants: []string{"factory.yaml", "line 1", `unsupported schema_version "2"`, `set schema_version: "1"`},
		},
		{
			name:  "empty string schema_version",
			files: map[string]string{"factory.yaml": "schema_version: \"\"\npipelines:\n  default:\n" + validPipeline},
			wants: []string{"factory.yaml", `unsupported schema_version ""`, `set schema_version: "1"`},
		},
		{
			name:  "unknown top-level key",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\nscorers:\n  quality: true\npipelines:\n  default:\n" + validPipeline},
			wants: []string{"factory.yaml", "unknown key scorers on line 2", "schema_version, name, description, agent_defaults, pipelines", "remove or rename"},
		},
		{
			name:  "non-mapping agent_defaults",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\nagent_defaults: codex\npipelines:\n  default:\n" + validPipeline},
			wants: []string{"factory.yaml", "line 2", "agent_defaults must be a mapping"},
		},
		{
			name:  "unknown key inside agent_defaults (command is not allowed)",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\nagent_defaults:\n  harness: codex\n  command: /opt/codex\npipelines:\n  default:\n" + validPipeline},
			wants: []string{"factory.yaml", "unknown key agent_defaults.command on line 4", "harness, model", "remove or rename"},
		},
		{
			name:  "duplicate key inside agent_defaults",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\nagent_defaults:\n  harness: codex\n  harness: claude\npipelines:\n  default:\n" + validPipeline},
			wants: []string{"factory.yaml", "line 4", `duplicate key "agent_defaults.harness"`, "line 3", "remove the duplicate key"},
		},
		{
			name:  "invalid harness in agent_defaults",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\nagent_defaults:\n  harness: gemini\npipelines:\n  default:\n" + validPipeline},
			wants: []string{"factory.yaml", "line 3", "agent_defaults.harness must be one of agy, claude, codex, opencode, pi", `not "gemini"`},
		},
		{
			name:  "non-string harness in agent_defaults",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\nagent_defaults:\n  harness: 123\npipelines:\n  default:\n" + validPipeline},
			wants: []string{"factory.yaml", "line 3", "agent_defaults.harness must be a string"},
		},
		{
			name:  "non-string model in agent_defaults",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\nagent_defaults:\n  harness: codex\n  model: [a, b]\npipelines:\n  default:\n" + validPipeline},
			wants: []string{"factory.yaml", "line 4", "agent_defaults.model must be a string"},
		},
		{
			name:  "multiline model in agent_defaults",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\nagent_defaults:\n  harness: codex\n  model: |\n    line1\n    line2\npipelines:\n  default:\n" + validPipeline},
			wants: []string{"factory.yaml", "line 4", "agent_defaults.model must be a single-line string"},
		},
		{
			name:  "agent_defaults model without harness",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\nagent_defaults:\n  model: gpt-5-codex\npipelines:\n  default:\n" + validPipeline},
			wants: []string{"factory.yaml", "line 3", "agent_defaults.model requires agent_defaults.harness"},
		},
		{
			name: "agent missing effective harness with omitted agent_defaults",
			files: map[string]string{
				"factory.yaml":        validYAML,
				"agents/implement.md": "---\nmodel: sonnet\n---\nImplement.\n",
			},
			wants: []string{"agent:", "implement:", "harness must be one of agy, claude, codex, opencode, pi"},
		},
		{
			name: "agent missing effective harness with empty agent_defaults",
			files: map[string]string{
				"factory.yaml":        "schema_version: \"1\"\nagent_defaults: {}\npipelines:\n  default:\n" + validPipeline,
				"agents/implement.md": "---\n---\nImplement.\n",
			},
			wants: []string{"agent:", "implement:", "harness must be one of agy, claude, codex, opencode, pi"},
		},
		{
			name: "agent without front matter rejected when agent_defaults is omitted",
			files: map[string]string{
				"factory.yaml":        validYAML,
				"agents/implement.md": "Implement without front matter.\n",
			},
			wants: []string{"agent:", "implement:", "must start with ---"},
		},
		{
			name:  "non-string name metadata",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\nname: 123\npipelines:\n  default:\n" + validPipeline},
			wants: []string{"factory.yaml", "line 2", "name must be a string"},
		},
		{
			name:  "non-string description metadata",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\ndescription: [one, two]\npipelines:\n  default:\n" + validPipeline},
			wants: []string{"factory.yaml", "line 2", "description must be a string"},
		},
		{
			name:  "missing pipelines key",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\nname: team\n"},
			wants: []string{"factory.yaml", "pipelines is required", "add at least one pipeline"},
		},
		{
			name:  "empty pipelines mapping",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\npipelines: {}\n"},
			wants: []string{"factory.yaml", "pipelines must define at least one pipeline", "add a pipeline"},
		},
		{
			name:  "null pipelines value",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\npipelines:\n"},
			wants: []string{"factory.yaml", "pipelines must define at least one pipeline"},
		},
		{
			name:  "pipelines is a sequence instead of mapping",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\npipelines:\n  - default\n"},
			wants: []string{"factory.yaml", "pipelines must be a mapping", "define each pipeline as a key"},
		},
		{
			name:  "invalid pipeline name with spaces",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\npipelines:\n  bad name:\n" + validPipeline},
			wants: []string{"factory.yaml", "line 3", `invalid pipeline name "bad name"`, "rename"},
		},
		{
			name:  "invalid pipeline name starting with hyphen",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\npipelines:\n  -leading:\n" + validPipeline},
			wants: []string{"factory.yaml", "line 3", `invalid pipeline name "-leading"`, "rename"},
		},
		{
			name:  "non-string integer pipeline key",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\npipelines:\n  123:\n" + validPipeline},
			wants: []string{"factory.yaml", "line 3", `pipeline name "123" must be a string`, "quote or rename"},
		},
		{
			name:  "null pipeline definition",
			files: map[string]string{"factory.yaml": "schema_version: \"1\"\npipelines:\n  default:\n"},
			wants: []string{"factory.yaml", "pipelines.default must be a mapping", "define steps"},
		},
		{
			name: "duplicate top-level key",
			files: map[string]string{"factory.yaml": `schema_version: "1"
schema_version: "1"
pipelines:
  default:
    description: Valid.
    steps:
      - name: work
        run: echo ok
`},
			wants: []string{"factory.yaml", "line 2", `duplicate key "schema_version"`, "line 1", "remove the duplicate key"},
		},
		{
			name: "duplicate pipeline name in pipelines mapping",
			files: map[string]string{"factory.yaml": `schema_version: "1"
pipelines:
  default:
    description: First.
    steps:
      - name: work
        run: echo first
  default:
    description: Second.
    steps:
      - name: work
        run: echo second
`},
			wants: []string{"factory.yaml", "line 8", `duplicate pipeline "default"`, "line 3", "keep only one definition"},
		},
		{
			name: "duplicate key inside pipeline definition",
			files: map[string]string{"factory.yaml": `schema_version: "1"
pipelines:
  default:
    description: Valid.
    timeout: 10m
    timeout: 20m
    steps:
      - name: work
        run: echo ok
`},
			wants: []string{"factory.yaml", "line 6", `duplicate key "pipelines.default.timeout"`, "line 5", "remove the duplicate key"},
		},
		{
			name: "duplicate key inside step mapping",
			files: map[string]string{"factory.yaml": `schema_version: "1"
pipelines:
  default:
    description: Valid.
    steps:
      - name: work
        run: echo 1
        run: echo 2
`},
			wants: []string{"factory.yaml", "line 8", `duplicate key "pipelines.default.steps[0].run"`, "line 7", "remove the duplicate key"},
		},
		{
			name: "unknown key inside pipeline",
			files: map[string]string{"factory.yaml": `schema_version: "1"
pipelines:
  default:
    description: Valid.
    bogus_field: true
    steps:
      - name: work
        run: echo ok
`},
			wants: []string{"factory.yaml", "unknown key bogus_field on line 5", "remove or rename"},
		},
		{
			name: "unknown key inside step",
			files: map[string]string{"factory.yaml": `schema_version: "1"
pipelines:
  default:
    description: Valid.
    steps:
      - name: work
        run: echo ok
        needs: other
`},
			wants: []string{"factory.yaml", "unknown key needs on line 8", "remove or rename"},
		},
		{
			name: "extends cycle inside factory.yaml names source",
			files: map[string]string{"factory.yaml": `schema_version: "1"
pipelines:
  a:
    description: A.
    extends: b
  b:
    description: B.
    extends: a
`},
			wants: []string{"factory.yaml", "extends cycle: a -> b -> a"},
		},
		{
			name: "mixed factory.yaml and pipelines/default.yaml",
			files: map[string]string{
				"factory.yaml":           validYAML,
				"pipelines/default.yaml": "description: Dir.\nsteps:\n  - name: work\n    run: echo dir\n",
			},
			wants: []string{"cannot mix factory.yaml", "pipelines/default.yaml", "remove the directory files", "remove factory.yaml"},
		},
		{
			name: "mixed factory.yaml and presets/legacy.yaml",
			files: map[string]string{
				"factory.yaml":        validYAML,
				"presets/legacy.yaml": "description: Legacy.\nsteps:\n  - name: work\n    run: echo legacy\n",
			},
			wants: []string{"cannot mix factory.yaml", "presets/legacy.yaml", "remove the directory files"},
		},
		{
			name: "mixed factory.yaml and legacy pipelines/*.toml",
			files: map[string]string{
				"factory.yaml":       validYAML,
				"pipelines/old.toml": "[[steps]]\nname = \"work\"\nrun = \"true\"\n",
			},
			wants: []string{"cannot mix factory.yaml", "pipelines/old.toml"},
		},
		{
			name: "mixed factory.yaml with both pipelines/ and presets/ names all sources",
			files: map[string]string{
				"factory.yaml":       validYAML,
				"pipelines/one.yaml": "description: One.\nsteps:\n  - name: work\n    run: true\n",
				"presets/two.yaml":   "description: Two.\nsteps:\n  - name: work\n    run: true\n",
			},
			wants: []string{"cannot mix factory.yaml", "pipelines/one.yaml", "presets/two.yaml"},
		},
		{
			name: "broken factory.yaml alongside pipelines/default.yaml still rejects mixed layout",
			files: map[string]string{
				"factory.yaml":           "not valid yaml: [",
				"pipelines/default.yaml": "description: Dir.\nsteps:\n  - name: work\n    run: echo dir\n",
			},
			wants: []string{"cannot mix factory.yaml", "pipelines/default.yaml"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeFiles(t, tc.files))
			if err == nil {
				t.Fatalf("Load() succeeded, want error containing %v", tc.wants)
			}
			for _, want := range tc.wants {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("Load() error = %q, want substring %q", err.Error(), want)
				}
			}
		})
	}
}

func TestConsolidatedFactoryRejectsNonRegularFactoryFile(t *testing.T) {
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(t.TempDir(), "real.yaml")
		if err := os.WriteFile(target, []byte("schema_version: \"1\"\npipelines:\n  default:\n    description: Ok.\n    steps:\n      - name: work\n        run: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, FactoryFileName)); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "factory.yaml") || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("Load(symlink) error = %v", err)
		}
		if _, err := DetectLayout(dir); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("DetectLayout(symlink) error = %v", err)
		}
	})

	t.Run("directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, FactoryFileName), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "factory.yaml") || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("Load(directory) error = %v", err)
		}
	})
}

func TestConsolidatedLayoutCheckUpgradeAndInitManifest(t *testing.T) {
	t.Run("consolidated factory against directory shipped starter never creates pipelines/default.yaml", func(t *testing.T) {
		shippedV1 := fstest.MapFS{
			"pipelines/default.yaml": {Data: []byte("description: V1.\nsteps:\n  - name: work\n    run: true\n")},
			"scripts/publish.sh":     {Data: []byte("#!/bin/sh\necho v1\n")},
		}
		shippedV2 := fstest.MapFS{
			"pipelines/default.yaml": {Data: []byte("description: V2.\nsteps:\n  - name: work\n    run: true\n")},
			"scripts/publish.sh":     {Data: []byte("#!/bin/sh\necho v2\n")},
			"scripts/new.sh":         {Data: []byte("#!/bin/sh\necho new\n")},
		}
		localFactoryYAML := "schema_version: \"1\"\nname: local-team\npipelines:\n  default:\n    description: Local custom.\n    steps:\n      - name: work\n        run: echo local\n"
		dir := writeFiles(t, map[string]string{
			"factory.yaml":       localFactoryYAML,
			"scripts/publish.sh": string(shippedV1["scripts/publish.sh"].Data),
		})
		// Empty pipelines/ directory must remain harmless.
		if err := os.MkdirAll(filepath.Join(dir, "pipelines"), 0o700); err != nil {
			t.Fatal(err)
		}

		written, err := InitManifestAgainst(dir, shippedV1)
		if err != nil || !written {
			t.Fatalf("InitManifestAgainst = (%v, %v)", written, err)
		}
		manifest, _, err := LoadManifest(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, hasPipeline := manifest.Files["pipelines/default.yaml"]; hasPipeline {
			t.Fatalf("manifest recorded pipelines/default.yaml for consolidated factory: %+v", manifest.Files)
		}

		// Against v1: up to date, must NOT report pipelines/default.yaml missing.
		updates, err := CheckAgainst(dir, shippedV1)
		if err != nil || len(updates) != 0 {
			t.Fatalf("CheckAgainst(v1) = %+v, err=%v", updates, err)
		}

		// Against v2: only scripts/new.sh and scripts/publish.sh need updates.
		updates, err = CheckAgainst(dir, shippedV2)
		if err != nil {
			t.Fatal(err)
		}
		want := []FileUpdate{
			{Path: "scripts/new.sh", Status: FileMissing},
			{Path: "scripts/publish.sh", Status: FileOutdated},
		}
		if !slices.Equal(updates, want) {
			t.Fatalf("CheckAgainst(v2) = %+v, want %+v", updates, want)
		}

		// Upgrade (both safe and forced) must NOT create pipelines/default.yaml or modify factory.yaml.
		for _, force := range []bool{false, true} {
			res, err := UpgradeAgainst(dir, shippedV2, force)
			if err != nil {
				t.Fatalf("UpgradeAgainst(force=%v) err = %v", force, err)
			}
			for _, entry := range res.Entries {
				if strings.HasPrefix(entry.Path, "pipelines/") || entry.Path == FactoryFileName {
					t.Fatalf("UpgradeAgainst(force=%v) touched pipeline file: %+v", force, entry)
				}
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "pipelines", "default.yaml")); err == nil {
			t.Fatal("UpgradeAgainst created competing pipelines/default.yaml")
		}
		gotFactory, err := os.ReadFile(filepath.Join(dir, "factory.yaml"))
		if err != nil || string(gotFactory) != localFactoryYAML {
			t.Fatalf("factory.yaml modified: got %q, err=%v", gotFactory, err)
		}
		gotScript, err := os.ReadFile(filepath.Join(dir, "scripts", "publish.sh"))
		if err != nil || string(gotScript) != string(shippedV2["scripts/publish.sh"].Data) {
			t.Fatalf("scripts/publish.sh not upgraded: got %q, err=%v", gotScript, err)
		}
		if _, err := Load(dir); err != nil {
			t.Fatalf("Load after upgrade failed: %v", err)
		}
	})

	t.Run("consolidated factory tracked as one unit against consolidated shipped starter", func(t *testing.T) {
		shippedV1 := fstest.MapFS{
			"factory.yaml": {Data: []byte("schema_version: \"1\"\npipelines:\n  default:\n    description: V1.\n    steps:\n      - name: work\n        run: echo v1\n")},
		}
		shippedV2 := fstest.MapFS{
			"factory.yaml": {Data: []byte("schema_version: \"1\"\npipelines:\n  default:\n    description: V2.\n    steps:\n      - name: work\n        run: echo v2\n")},
		}

		// Case 1: unedited v1 upgrades cleanly in place to v2.
		uneditedDir := writeFiles(t, map[string]string{
			"factory.yaml": string(shippedV1["factory.yaml"].Data),
		})
		if _, err := InitManifestAgainst(uneditedDir, shippedV1); err != nil {
			t.Fatal(err)
		}
		res, err := UpgradeAgainst(uneditedDir, shippedV2, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Entries) != 1 || res.Entries[0].Path != "factory.yaml" || res.Entries[0].Action != ActionUpdated {
			t.Fatalf("unedited upgrade entries = %+v", res.Entries)
		}
		if got, _ := os.ReadFile(filepath.Join(uneditedDir, "factory.yaml")); string(got) != string(shippedV2["factory.yaml"].Data) {
			t.Fatalf("unedited factory.yaml = %q", got)
		}

		// Case 2: locally edited v1 is skipped with diff on safe upgrade, kept intact.
		editedBody := "schema_version: \"1\"\npipelines:\n  default:\n    description: Team edited.\n    steps:\n      - name: work\n        run: echo team\n"
		editedDir := writeFiles(t, map[string]string{
			"factory.yaml": editedBody,
		})
		if err := WriteManifest(editedDir, Manifest{Files: map[string]string{
			"factory.yaml": HashBytes(shippedV1["factory.yaml"].Data),
		}}); err != nil {
			t.Fatal(err)
		}
		res, err = UpgradeAgainst(editedDir, shippedV2, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Entries) != 1 || res.Entries[0].Path != "factory.yaml" || res.Entries[0].Action != ActionSkipped || !strings.Contains(res.Entries[0].Diff, "-        run: echo team\n") || !strings.Contains(res.Entries[0].Diff, "+        run: echo v2\n") {
			t.Fatalf("edited upgrade entries = %+v", res.Entries)
		}
		if got, _ := os.ReadFile(filepath.Join(editedDir, "factory.yaml")); string(got) != editedBody {
			t.Fatalf("edited factory.yaml was overwritten without --force: %q", got)
		}

		// Case 3: customized on top of current shipped version stays untouched even with --force.
		customizedDir := writeFiles(t, map[string]string{
			"factory.yaml": editedBody,
		})
		if err := WriteManifest(customizedDir, Manifest{Files: map[string]string{
			"factory.yaml": HashBytes(shippedV2["factory.yaml"].Data),
		}}); err != nil {
			t.Fatal(err)
		}
		res, err = UpgradeAgainst(customizedDir, shippedV2, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Entries) != 0 {
			t.Fatalf("customized forced upgrade entries = %+v, want none", res.Entries)
		}
		if got, _ := os.ReadFile(filepath.Join(customizedDir, "factory.yaml")); string(got) != editedBody {
			t.Fatalf("customized factory.yaml was overwritten by --force: %q", got)
		}
	})

	t.Run("directory factories (pipelines/ and presets/) against consolidated shipped starter", func(t *testing.T) {
		shippedV1 := fstest.MapFS{
			"factory.yaml":       {Data: []byte("schema_version: \"1\"\npipelines:\n  default:\n    description: V1.\n    steps:\n      - name: work\n        run: echo v1\n")},
			"scripts/publish.sh": {Data: []byte("#!/bin/sh\necho v1\n")},
		}
		shippedV2 := fstest.MapFS{
			"factory.yaml":       {Data: []byte("schema_version: \"1\"\npipelines:\n  default:\n    description: V2.\n    steps:\n      - name: work\n        run: echo v2\n")},
			"scripts/publish.sh": {Data: []byte("#!/bin/sh\necho v2\n")},
		}
		derivedV1 := "description: V1.\nsteps:\n  - name: work\n    run: echo v1\n"
		derivedV2 := "description: V2.\nsteps:\n  - name: work\n    run: echo v2\n"
		editedDefault := "description: Team edited.\nsteps:\n  - name: work\n    run: echo team\n"

		for _, dirName := range []string{"pipelines", "presets"} {
			otherDir := "presets"
			if dirName == "presets" {
				otherDir = "pipelines"
			}
			relPath := dirName + "/default.yaml"

			t.Run(dirName+"/current", func(t *testing.T) {
				dir := writeFiles(t, map[string]string{
					relPath:              derivedV2,
					"scripts/publish.sh": string(shippedV2["scripts/publish.sh"].Data),
				})
				written, err := InitManifestAgainst(dir, shippedV2)
				if err != nil || !written {
					t.Fatalf("InitManifestAgainst = (%v, %v)", written, err)
				}
				manifest, _, err := LoadManifest(dir)
				if err != nil {
					t.Fatal(err)
				}
				if manifest.Files[relPath] != HashBytes([]byte(derivedV2)) {
					t.Fatalf("manifest[%s] = %q, want %q", relPath, manifest.Files[relPath], HashBytes([]byte(derivedV2)))
				}
				if _, hasFactory := manifest.Files[FactoryFileName]; hasFactory {
					t.Fatalf("manifest recorded factory.yaml for %s layout: %+v", dirName, manifest.Files)
				}
				updates, err := CheckAgainst(dir, shippedV2)
				if err != nil || len(updates) != 0 {
					t.Fatalf("CheckAgainst = %+v, err=%v", updates, err)
				}
				res, err := UpgradeAgainst(dir, shippedV2, false)
				if err != nil || len(res.Entries) != 0 {
					t.Fatalf("UpgradeAgainst = %+v, err=%v", res, err)
				}
				if _, err := os.Stat(filepath.Join(dir, FactoryFileName)); err == nil {
					t.Fatal("created competing factory.yaml")
				}
				if _, err := os.Stat(filepath.Join(dir, otherDir, "default.yaml")); err == nil {
					t.Fatalf("created competing %s/default.yaml", otherDir)
				}
			})

			t.Run(dirName+"/outdated", func(t *testing.T) {
				dir := writeFiles(t, map[string]string{
					relPath:              derivedV1,
					"scripts/publish.sh": string(shippedV1["scripts/publish.sh"].Data),
				})
				if err := WriteManifest(dir, Manifest{Files: map[string]string{
					relPath:              HashBytes([]byte(derivedV1)),
					"scripts/publish.sh": HashBytes(shippedV1["scripts/publish.sh"].Data),
				}}); err != nil {
					t.Fatal(err)
				}
				updates, err := CheckAgainst(dir, shippedV2)
				if err != nil {
					t.Fatal(err)
				}
				want := []FileUpdate{
					{Path: relPath, Status: FileOutdated},
					{Path: "scripts/publish.sh", Status: FileOutdated},
				}
				if !slices.Equal(updates, want) {
					t.Fatalf("CheckAgainst = %+v, want %+v", updates, want)
				}
				res, err := UpgradeAgainst(dir, shippedV2, false)
				if err != nil {
					t.Fatal(err)
				}
				if len(res.Entries) != 2 || res.Entries[0].Path != relPath || res.Entries[0].Action != ActionUpdated {
					t.Fatalf("UpgradeAgainst entries = %+v", res.Entries)
				}
				if got, _ := os.ReadFile(filepath.Join(dir, filepath.FromSlash(relPath))); string(got) != derivedV2 {
					t.Fatalf("%s = %q, want %q", relPath, got, derivedV2)
				}
				if _, err := os.Stat(filepath.Join(dir, FactoryFileName)); err == nil {
					t.Fatal("created competing factory.yaml")
				}
				if _, err := os.Stat(filepath.Join(dir, otherDir, "default.yaml")); err == nil {
					t.Fatalf("created competing %s/default.yaml", otherDir)
				}
				if remaining, err := CheckAgainst(dir, shippedV2); err != nil || len(remaining) != 0 {
					t.Fatalf("remaining updates = %+v, err=%v", remaining, err)
				}
				if _, err := Load(dir); err != nil {
					t.Fatalf("Load after upgrade failed: %v", err)
				}
			})

			t.Run(dirName+"/customized", func(t *testing.T) {
				dir := writeFiles(t, map[string]string{
					relPath:              editedDefault,
					"scripts/publish.sh": string(shippedV2["scripts/publish.sh"].Data),
				})
				if err := WriteManifest(dir, Manifest{Files: map[string]string{
					relPath:              HashBytes([]byte(derivedV2)),
					"scripts/publish.sh": HashBytes(shippedV2["scripts/publish.sh"].Data),
				}}); err != nil {
					t.Fatal(err)
				}
				updates, err := CheckAgainst(dir, shippedV2)
				if err != nil || len(updates) != 0 {
					t.Fatalf("CheckAgainst(customized) = %+v, err=%v", updates, err)
				}
				for _, force := range []bool{false, true} {
					res, err := UpgradeAgainst(dir, shippedV2, force)
					if err != nil || len(res.Entries) != 0 {
						t.Fatalf("UpgradeAgainst(force=%v) = %+v, err=%v", force, res, err)
					}
					if got, _ := os.ReadFile(filepath.Join(dir, filepath.FromSlash(relPath))); string(got) != editedDefault {
						t.Fatalf("%s overwritten with force=%v: %q", relPath, force, got)
					}
				}
				if _, err := os.Stat(filepath.Join(dir, FactoryFileName)); err == nil {
					t.Fatal("created competing factory.yaml")
				}
			})

			t.Run(dirName+"/edited shows diff without overwriting until force", func(t *testing.T) {
				for _, withManifest := range []bool{true, false} {
					name := "with_manifest"
					if !withManifest {
						name = "without_manifest"
					}
					t.Run(name, func(t *testing.T) {
						dir := writeFiles(t, map[string]string{
							relPath:              editedDefault,
							"scripts/publish.sh": string(shippedV1["scripts/publish.sh"].Data),
						})
						if withManifest {
							if err := WriteManifest(dir, Manifest{Files: map[string]string{
								relPath:              HashBytes([]byte(derivedV1)),
								"scripts/publish.sh": HashBytes(shippedV1["scripts/publish.sh"].Data),
							}}); err != nil {
								t.Fatal(err)
							}
						}
						updates, err := CheckAgainst(dir, shippedV2)
						if err != nil {
							t.Fatal(err)
						}
						if !slices.Contains(updates, FileUpdate{Path: relPath, Status: FileEdited}) {
							t.Fatalf("CheckAgainst = %+v, want %s edited", updates, relPath)
						}
						for _, u := range updates {
							if u.Path == FactoryFileName || u.Status == FileMissing {
								t.Fatalf("unexpected missing or factory.yaml update: %+v", updates)
							}
						}

						res, err := UpgradeAgainst(dir, shippedV2, false)
						if err != nil {
							t.Fatal(err)
						}
						var found *UpgradeEntry
						for i := range res.Entries {
							if res.Entries[i].Path == relPath {
								found = &res.Entries[i]
								break
							}
						}
						if found == nil || found.Action != ActionSkipped || found.Status != FileEdited ||
							!strings.Contains(found.Diff, "--- "+relPath+" (installed)\n") ||
							!strings.Contains(found.Diff, "+++ "+relPath+" (shipped)\n") ||
							!strings.Contains(found.Diff, "-    run: echo team\n") ||
							!strings.Contains(found.Diff, "+    run: echo v2\n") {
							t.Fatalf("edited upgrade entry = %+v", found)
						}
						if got, _ := os.ReadFile(filepath.Join(dir, filepath.FromSlash(relPath))); string(got) != editedDefault {
							t.Fatalf("%s was overwritten without --force: %q", relPath, got)
						}
						if _, err := os.Stat(filepath.Join(dir, FactoryFileName)); err == nil {
							t.Fatal("created competing factory.yaml")
						}

						forced, err := UpgradeAgainst(dir, shippedV2, true)
						if err != nil {
							t.Fatal(err)
						}
						if len(forced.Entries) == 0 || forced.Entries[0].Path != relPath || forced.Entries[0].Action != ActionUpdated {
							t.Fatalf("forced entries = %+v", forced.Entries)
						}
						if got, _ := os.ReadFile(filepath.Join(dir, filepath.FromSlash(relPath))); string(got) != derivedV2 {
							t.Fatalf("%s after --force = %q, want %q", relPath, got, derivedV2)
						}
						if _, err := os.Stat(filepath.Join(dir, FactoryFileName)); err == nil {
							t.Fatal("forced upgrade created competing factory.yaml")
						}
						if _, err := os.Stat(filepath.Join(dir, otherDir, "default.yaml")); err == nil {
							t.Fatalf("forced upgrade created competing %s/default.yaml", otherDir)
						}
					})
				}
			})

			t.Run(dirName+"/missing sole default restores directory layout without migrating", func(t *testing.T) {
				dir := writeFiles(t, map[string]string{
					"scripts/publish.sh": string(shippedV2["scripts/publish.sh"].Data),
				})
				if err := WriteManifest(dir, Manifest{Files: map[string]string{
					relPath:              HashBytes([]byte(derivedV1)),
					"scripts/publish.sh": HashBytes(shippedV2["scripts/publish.sh"].Data),
				}}); err != nil {
					t.Fatal(err)
				}
				starterFiles, err := StarterFilesAgainst(dir, shippedV2)
				if err != nil {
					t.Fatal(err)
				}
				if got := string(starterFiles[relPath]); got != derivedV2 {
					t.Fatalf("StarterFilesAgainst(missing sole %s)[%s] = %q, want %q", relPath, relPath, got, derivedV2)
				}
				if _, hasFactory := starterFiles[FactoryFileName]; hasFactory {
					t.Fatalf("StarterFilesAgainst(missing sole %s) unexpectedly included %s", relPath, FactoryFileName)
				}
				if _, hasOther := starterFiles[otherDir+"/default.yaml"]; hasOther {
					t.Fatalf("StarterFilesAgainst(missing sole %s) unexpectedly included %s/default.yaml", relPath, otherDir)
				}
				updates, err := CheckAgainst(dir, shippedV2)
				if err != nil {
					t.Fatal(err)
				}
				want := []FileUpdate{{Path: relPath, Status: FileMissing}}
				if !slices.Equal(updates, want) {
					t.Fatalf("CheckAgainst(missing sole %s) = %+v, want %+v", relPath, updates, want)
				}
				res, err := UpgradeAgainst(dir, shippedV2, false)
				if err != nil {
					t.Fatal(err)
				}
				if len(res.Entries) != 1 || res.Entries[0].Path != relPath || res.Entries[0].Action != ActionCreated {
					t.Fatalf("UpgradeAgainst(missing sole %s) = %+v", relPath, res.Entries)
				}
				if got, _ := os.ReadFile(filepath.Join(dir, filepath.FromSlash(relPath))); string(got) != derivedV2 {
					t.Fatalf("restored %s = %q, want %q", relPath, got, derivedV2)
				}
				if _, err := os.Stat(filepath.Join(dir, FactoryFileName)); err == nil {
					t.Fatal("upgrade silently migrated missing directory default to factory.yaml")
				}
				if _, err := os.Stat(filepath.Join(dir, otherDir, "default.yaml")); err == nil {
					t.Fatalf("upgrade created competing %s/default.yaml", otherDir)
				}
				if _, err := Load(dir); err != nil {
					t.Fatalf("Load after restoring %s failed: %v", relPath, err)
				}
			})

			t.Run(dirName+"/custom only has no false missing warnings", func(t *testing.T) {
				dir := writeFiles(t, map[string]string{
					dirName + "/custom.yaml": "description: Custom only.\nsteps:\n  - name: work\n    run: echo custom\n",
					"scripts/publish.sh":     string(shippedV2["scripts/publish.sh"].Data),
				})
				starterFiles, err := StarterFilesAgainst(dir, shippedV2)
				if err != nil {
					t.Fatal(err)
				}
				if _, hasFactory := starterFiles[FactoryFileName]; hasFactory {
					t.Fatalf("StarterFilesAgainst(custom only) unexpectedly included %s", FactoryFileName)
				}
				if _, hasDefault := starterFiles[relPath]; hasDefault {
					t.Fatalf("StarterFilesAgainst(custom only) unexpectedly included %s", relPath)
				}
				updates, err := CheckAgainst(dir, shippedV2)
				if err != nil || len(updates) != 0 {
					t.Fatalf("CheckAgainst(custom only) = %+v, err=%v", updates, err)
				}
				for _, force := range []bool{false, true} {
					res, err := UpgradeAgainst(dir, shippedV2, force)
					if err != nil || len(res.Entries) != 0 {
						t.Fatalf("UpgradeAgainst(custom only, force=%v) = %+v, err=%v", force, res, err)
					}
				}
				if _, err := os.Stat(filepath.Join(dir, FactoryFileName)); err == nil {
					t.Fatal("created factory.yaml for custom-only directory factory")
				}
				if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(relPath))); err == nil {
					t.Fatalf("created unwanted %s for custom-only directory factory", relPath)
				}
			})
		}
	})

	t.Run("consolidated factory edited as one unit when adding a second pipeline", func(t *testing.T) {
		shippedV1 := fstest.MapFS{
			"factory.yaml": {Data: []byte("schema_version: \"1\"\npipelines:\n  default:\n    description: V1.\n    steps:\n      - name: work\n        run: echo v1\n")},
		}
		shippedV2 := fstest.MapFS{
			"factory.yaml": {Data: []byte("schema_version: \"1\"\npipelines:\n  default:\n    description: V2.\n    steps:\n      - name: work\n        run: echo v2\n")},
		}
		// User kept default as V1 but added a second pipeline: whole file is treated as one unit.
		twoPipelines := "schema_version: \"1\"\npipelines:\n  default:\n    description: V1.\n    steps:\n      - name: work\n        run: echo v1\n  quick-fix:\n    extends: default\n    timeout: 15m\n"
		dir := writeFiles(t, map[string]string{
			"factory.yaml": twoPipelines,
		})
		if err := WriteManifest(dir, Manifest{Files: map[string]string{
			"factory.yaml": HashBytes(shippedV1["factory.yaml"].Data),
		}}); err != nil {
			t.Fatal(err)
		}

		updates, err := CheckAgainst(dir, shippedV2)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(updates, []FileUpdate{{Path: "factory.yaml", Status: FileEdited}}) {
			t.Fatalf("CheckAgainst = %+v, want factory.yaml edited only", updates)
		}
		res, err := UpgradeAgainst(dir, shippedV2, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Entries) != 1 || res.Entries[0].Path != "factory.yaml" || res.Entries[0].Action != ActionSkipped ||
			!strings.Contains(res.Entries[0].Diff, "-  quick-fix:\n") ||
			!strings.Contains(res.Entries[0].Diff, "+        run: echo v2\n") {
			t.Fatalf("UpgradeAgainst entries = %+v", res.Entries)
		}
		if got, _ := os.ReadFile(filepath.Join(dir, "factory.yaml")); string(got) != twoPipelines {
			t.Fatalf("factory.yaml modified without --force: %q", got)
		}
		if _, err := os.Stat(filepath.Join(dir, "pipelines")); err == nil {
			t.Fatal("created pipelines/ directory for consolidated factory")
		}
		if _, err := os.Stat(filepath.Join(dir, "presets")); err == nil {
			t.Fatal("created presets/ directory for consolidated factory")
		}
	})

	t.Run("extractDirectoryDefaultPipeline handles flow mappings and non-mapping default", func(t *testing.T) {
		flowBody := []byte("schema_version: \"1\"\npipelines:\n  default: {\n    description: Flow,\n    steps: [{name: work, run: true}]\n  }\n")
		derived, ok, err := extractDirectoryDefaultPipeline(flowBody)
		if err != nil || !ok {
			t.Fatalf("extractDirectoryDefaultPipeline(flow) = (ok=%v, err=%v)", ok, err)
		}
		dir := writeFiles(t, map[string]string{"pipelines/default.yaml": string(derived)})
		loaded, err := Load(dir)
		if err != nil {
			t.Fatalf("Load(derived flow): %v\nbody:\n%s", err, derived)
		}
		if def, ok := loaded.Pipeline("default"); !ok || def.Description != "Flow" || len(def.Steps) != 1 {
			t.Fatalf("derived flow pipeline = %+v, ok=%v", def, ok)
		}

		if _, ok, err := extractDirectoryDefaultPipeline([]byte("schema_version: \"1\"\npipelines:\n  default: null\n")); err != nil || ok {
			t.Fatalf("extractDirectoryDefaultPipeline(null) = (ok=%v, err=%v), want (false, nil)", ok, err)
		}
	})

	t.Run("mixed layout fails closed in Check, Upgrade, and InitManifest", func(t *testing.T) {
		shipped := fstest.MapFS{
			"pipelines/default.yaml": {Data: []byte("description: V1.\nsteps:\n  - name: work\n    run: true\n")},
		}
		dir := writeFiles(t, map[string]string{
			"factory.yaml":           "schema_version: \"1\"\npipelines:\n  default:\n    description: Cons.\n    steps:\n      - name: work\n        run: true\n",
			"pipelines/default.yaml": "description: Dir.\nsteps:\n  - name: work\n    run: true\n",
		})
		if _, err := CheckAgainst(dir, shipped); err == nil || !strings.Contains(err.Error(), "cannot mix factory.yaml") {
			t.Fatalf("CheckAgainst(mixed) = %v", err)
		}
		if _, err := UpgradeAgainst(dir, shipped, false); err == nil || !strings.Contains(err.Error(), "cannot mix factory.yaml") {
			t.Fatalf("UpgradeAgainst(mixed) = %v", err)
		}
		if _, err := InitManifestAgainst(dir, shipped); err == nil || !strings.Contains(err.Error(), "cannot mix factory.yaml") {
			t.Fatalf("InitManifestAgainst(mixed) = %v", err)
		}
		if _, err := StarterFilesAgainst(dir, shipped); err == nil || !strings.Contains(err.Error(), "cannot mix factory.yaml") {
			t.Fatalf("StarterFilesAgainst(mixed) = %v", err)
		}
	})

	t.Run("StarterFilesAgainst handles fresh, consolidated, non-default manifest, and non-regular files", func(t *testing.T) {
		shipped := fstest.MapFS{
			"factory.yaml":       {Data: []byte("schema_version: \"1\"\npipelines:\n  default:\n    description: Default.\n    steps:\n      - name: work\n        run: true\n")},
			"scripts/publish.sh": {Data: []byte("#!/bin/sh\necho publish\n")},
		}

		// Fresh empty directory installs factory.yaml.
		freshDir := t.TempDir()
		freshFiles, err := StarterFilesAgainst(freshDir, shipped)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := freshFiles[FactoryFileName]; !ok {
			t.Fatalf("StarterFilesAgainst(fresh) missing %s: %+v", FactoryFileName, freshFiles)
		}
		if _, ok := freshFiles["pipelines/default.yaml"]; ok {
			t.Fatalf("StarterFilesAgainst(fresh) unexpectedly included pipelines/default.yaml")
		}

		// Consolidated directory keeps factory.yaml only.
		consDir := writeFiles(t, map[string]string{
			"factory.yaml": string(shipped["factory.yaml"].Data),
		})
		consFiles, err := StarterFilesAgainst(consDir, shipped)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := consFiles[FactoryFileName]; !ok {
			t.Fatalf("StarterFilesAgainst(consolidated) missing %s", FactoryFileName)
		}
		if _, ok := consFiles["pipelines/default.yaml"]; ok {
			t.Fatalf("StarterFilesAgainst(consolidated) unexpectedly included pipelines/default.yaml")
		}

		// Manifest tracking only a non-default directory pipeline preserves directory layout without fabricating default.yaml.
		customTrackedDir := t.TempDir()
		if err := WriteManifest(customTrackedDir, Manifest{Files: map[string]string{
			"pipelines/custom.yaml": HashBytes([]byte("custom\n")),
		}}); err != nil {
			t.Fatal(err)
		}
		customFiles, err := StarterFilesAgainst(customTrackedDir, shipped)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := customFiles[FactoryFileName]; ok {
			t.Fatalf("StarterFilesAgainst(custom tracked) unexpectedly included %s", FactoryFileName)
		}
		if _, ok := customFiles["pipelines/default.yaml"]; ok {
			t.Fatalf("StarterFilesAgainst(custom tracked) unexpectedly included pipelines/default.yaml")
		}

		// Non-regular manifest.yaml fails closed.
		symManifestDir := t.TempDir()
		target := filepath.Join(t.TempDir(), "manifest.yaml")
		if err := os.WriteFile(target, []byte("files: {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(symManifestDir, ManifestName)); err != nil {
			t.Fatal(err)
		}
		if _, err := StarterFilesAgainst(symManifestDir, shipped); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("StarterFilesAgainst(symlink manifest) = %v, want not a regular file", err)
		}
	})
}

func TestConsolidatedAgentDefaultsInheritanceOverridesAndMaterialization(t *testing.T) {
	explicitClaudeBody := "---\nharness: claude\nmodel: opus\ncommand: /opt/claude\n---\nReview with Claude.\n"
	explicitClaudeNoModelBody := "---\nharness: claude\n---\nReview with Claude default model.\n"
	files := map[string]string{
		"agents/implement.md":       "---\n---\nImplement the change.\n",
		"agents/plain.md":           "Plain prompt without front matter.\n",
		"agents/fast.md":            "---\nmodel: gpt-5-mini\n---\nFast Codex agent.\n",
		"agents/same-harness.md":    "---\nharness: codex\n---\nCodex agent omitting model.\n",
		"agents/custom-bin.md":      "---\ncommand: /opt/codex\n---\nCustom Codex binary.\n",
		"agents/review.md":          explicitClaudeNoModelBody,
		"agents/review-pinned.md":   explicitClaudeBody,
		"scripts/multi.sh":          "#!/bin/sh\nmachinist agent implement\nmachinist agent review\n",
		"scripts/custom-wrapper.sh": "#!/bin/sh\nmachinist agent custom-bin\n",
		"factory.yaml": `schema_version: "1"
name: defaults-demo
agent_defaults:
  harness: codex
  model: gpt-5-codex

pipelines:
  default:
    description: Uses factory agent_defaults and explicit agent overrides.
    steps:
      - name: implement
        agent: implement
      - name: plain
        agent: plain
      - name: fast
        agent: fast
      - name: same
        agent: same-harness
      - name: custom
        run: custom-wrapper.sh
      - name: multi
        run: multi.sh
      - name: review-pinned
        agent: review-pinned
  pipeline-model:
    description: Pipeline model override only.
    extends: default
    model: gpt-5-turbo
  pipeline-switch:
    description: Pipeline harness switch clears incompatible model and command.
    extends: default
    harness: agy
  step-overrides:
    description: Step overrides beat pipeline overrides.
    extends: pipeline-switch
    steps:
      - name: implement
        harness: codex
      - name: review-pinned
        harness: claude
      - name: multi
        harness: pi
        model: pi-fast
`,
	}

	loaded, err := Load(writeFiles(t, files))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if loaded.AgentDefaults != (harness.AgentDefaults{Harness: "codex", Model: "gpt-5-codex"}) {
		t.Fatalf("AgentDefaults = %+v", loaded.AgentDefaults)
	}

	// Verify resolved Factory.Agents for every inheritance pattern.
	wantAgents := map[string]harness.Agent{
		"implement":     {Name: "implement", Harness: "codex", Model: "gpt-5-codex", Prompt: "Implement the change."},
		"plain":         {Name: "plain", Harness: "codex", Model: "gpt-5-codex", Prompt: "Plain prompt without front matter."},
		"fast":          {Name: "fast", Harness: "codex", Model: "gpt-5-mini", Prompt: "Fast Codex agent."},
		"same-harness":  {Name: "same-harness", Harness: "codex", Model: "gpt-5-codex", Prompt: "Codex agent omitting model."},
		"custom-bin":    {Name: "custom-bin", Harness: "codex", Model: "gpt-5-codex", Program: "/opt/codex", Prompt: "Custom Codex binary."},
		"review":        {Name: "review", Harness: "claude", Model: "", Prompt: "Review with Claude default model."},
		"review-pinned": {Name: "review-pinned", Harness: "claude", Model: "opus", Program: "/opt/claude", Prompt: "Review with Claude."},
	}
	if !reflect.DeepEqual(loaded.Agents, wantAgents) {
		t.Fatalf("Agents mismatch:\ngot  = %#v\nwant = %#v", loaded.Agents, wantAgents)
	}

	// Unchanged agents keep their exact raw bytes; inheriting agents are
	// materialized so a separate runner can parse every file without factory.yaml.
	if loaded.Files["agents/review.md"] != explicitClaudeNoModelBody {
		t.Fatalf("explicit different-harness agent should keep raw bytes:\ngot:\n%s", loaded.Files["agents/review.md"])
	}
	if loaded.Files["agents/review-pinned.md"] != explicitClaudeBody {
		t.Fatalf("explicit pinned agent should keep raw bytes:\ngot:\n%s", loaded.Files["agents/review-pinned.md"])
	}
	for name, want := range wantAgents {
		body, ok := loaded.Files["agents/"+name+".md"]
		if !ok {
			t.Fatalf("missing Files[agents/%s.md]", name)
		}
		standalone, err := harness.ParseAgent(name, body)
		if err != nil {
			t.Fatalf("standalone ParseAgent(%s) failed: %v\nbody:\n%s", name, err, body)
		}
		if standalone != want {
			t.Fatalf("standalone ParseAgent(%s) = %+v, want %+v", name, standalone, want)
		}
	}

	// Verify routing (Needs) and effective displayed agents (StepAgents) across
	// default, pipeline overrides, extends chains, step overrides, and job overrides.
	def := loaded.Presets["default"]
	// custom-bin and review-pinned declare custom command:, so they are excluded from Needs.
	if got := loaded.Needs(def); !slices.Equal(got, []string{"claude", "codex"}) {
		t.Fatalf("default Needs = %v, want [claude codex]", got)
	}
	if got := loaded.StepAgents(def.EffectiveStep(def.Steps[0])); !slices.Equal(got, []protocol.Agent{{Name: "implement", Harness: "codex", Model: "gpt-5-codex"}}) {
		t.Fatalf("default implement StepAgents = %+v", got)
	}
	if got := loaded.StepAgents(def.EffectiveStep(def.Steps[4])); !slices.Equal(got, []protocol.Agent{{Name: "custom-bin", Harness: "codex", Model: "gpt-5-codex"}}) {
		t.Fatalf("default custom StepAgents = %+v", got)
	}
	if got := loaded.StepAgents(def.EffectiveStep(def.Steps[5])); !slices.Equal(got, []protocol.Agent{
		{Name: "implement", Harness: "codex", Model: "gpt-5-codex"},
		{Name: "review", Harness: "claude", Model: ""},
	}) {
		t.Fatalf("default multi StepAgents = %+v", got)
	}

	// Pipeline model-only override keeps each agent's effective harness and replaces model.
	pipeModel := loaded.Presets["pipeline-model"]
	if got := loaded.StepAgents(pipeModel.EffectiveStep(pipeModel.Steps[0])); !slices.Equal(got, []protocol.Agent{{Name: "implement", Harness: "codex", Model: "gpt-5-turbo"}}) {
		t.Fatalf("pipeline-model implement = %+v", got)
	}
	if got := loaded.StepAgents(pipeModel.EffectiveStep(pipeModel.Steps[5])); !slices.Equal(got, []protocol.Agent{
		{Name: "implement", Harness: "codex", Model: "gpt-5-turbo"},
		{Name: "review", Harness: "claude", Model: "gpt-5-turbo"},
	}) {
		t.Fatalf("pipeline-model multi = %+v", got)
	}

	// Pipeline harness switch clears incompatible model AND custom command (so custom-bin and review-pinned now require agy!).
	pipeSwitch := loaded.Presets["pipeline-switch"]
	if got := loaded.Needs(pipeSwitch); !slices.Equal(got, []string{"agy"}) {
		t.Fatalf("pipeline-switch Needs = %v, want [agy]", got)
	}
	for _, idx := range []int{0, 2, 4, 6} {
		step := pipeSwitch.EffectiveStep(pipeSwitch.Steps[idx])
		agents := loaded.StepAgents(step)
		if len(agents) != 1 || agents[0].Harness != "agy" || agents[0].Model != "" {
			t.Fatalf("pipeline-switch step %s = %+v, want agy with cleared model", step.Name, agents)
		}
		// Verify runner-side ParseAgent + Override clears Program too.
		standalone, err := harness.ParseAgent(agents[0].Name, loaded.Files["agents/"+agents[0].Name+".md"])
		if err != nil {
			t.Fatal(err)
		}
		overridden, err := standalone.Override(step.Harness, step.Model)
		if err != nil {
			t.Fatal(err)
		}
		if overridden.Harness != "agy" || overridden.Model != "" || overridden.Program != "" {
			t.Fatalf("runner override for %s = %+v, want agy with cleared model and program", step.Name, overridden)
		}
	}

	// Step overrides beat pipeline overrides: switching back to codex/claude preserves
	// that harness's effective agent model (from agent_defaults or agent front matter).
	stepOver := loaded.Presets["step-overrides"]
	if got := loaded.StepAgents(stepOver.EffectiveStep(stepOver.Steps[0])); !slices.Equal(got, []protocol.Agent{{Name: "implement", Harness: "codex", Model: "gpt-5-codex"}}) {
		t.Fatalf("step-overrides implement = %+v, want codex/gpt-5-codex", got)
	}
	if got := loaded.StepAgents(stepOver.EffectiveStep(stepOver.Steps[6])); !slices.Equal(got, []protocol.Agent{{Name: "review-pinned", Harness: "claude", Model: "opus"}}) {
		t.Fatalf("step-overrides review-pinned = %+v, want claude/opus", got)
	}
	if got := loaded.StepAgents(stepOver.EffectiveStep(stepOver.Steps[5])); !slices.Equal(got, []protocol.Agent{
		{Name: "implement", Harness: "pi", Model: "pi-fast"},
		{Name: "review", Harness: "pi", Model: "pi-fast"},
	}) {
		t.Fatalf("step-overrides multi = %+v, want pi/pi-fast", got)
	}

	// Job override beats step > pipeline > agent > agent_defaults.
	jobOver := stepOver.WithOverride("claude", "")
	if got := loaded.Needs(jobOver); !slices.Equal(got, []string{"claude"}) {
		t.Fatalf("jobOver Needs = %v, want [claude]", got)
	}
	// implement (resolved codex/gpt-5-codex) switched to claude -> model cleared.
	if got := loaded.StepAgents(jobOver.EffectiveStep(jobOver.Steps[0])); !slices.Equal(got, []protocol.Agent{{Name: "implement", Harness: "claude", Model: ""}}) {
		t.Fatalf("jobOver implement = %+v, want claude with cleared model", got)
	}
	// review-pinned (resolved claude/opus) with job harness=claude -> keeps opus & /opt/claude.
	if got := loaded.StepAgents(jobOver.EffectiveStep(jobOver.Steps[6])); !slices.Equal(got, []protocol.Agent{{Name: "review-pinned", Harness: "claude", Model: "opus"}}) {
		t.Fatalf("jobOver review-pinned = %+v, want claude/opus", got)
	}
	// multi (step override pi/pi-fast) switched by job to claude -> model cleared!
	if got := loaded.StepAgents(jobOver.EffectiveStep(jobOver.Steps[5])); !slices.Equal(got, []protocol.Agent{
		{Name: "implement", Harness: "claude", Model: ""},
		{Name: "review", Harness: "claude", Model: ""},
	}) {
		t.Fatalf("jobOver multi = %+v, want claude with cleared model", got)
	}
}

func TestConsolidatedOmittedOrEmptyAgentDefaultsLeavesExistingBehaviorUnchanged(t *testing.T) {
	shared := map[string]string{
		"agents/implement.md": "---\nharness: claude\nmodel: sonnet\n---\nImplement.\n",
		"agents/review.md":    "---\nharness: codex\n---\nReview.\n",
		"scripts/review.sh":   "#!/bin/sh\nmachinist agent review\n",
	}
	dirFiles := maps.Clone(shared)
	dirFiles["pipelines/default.yaml"] = "description: Default.\nsteps:\n  - name: implement\n    agent: implement\n  - name: review\n    run: review.sh\n"

	dirLoaded, err := Load(writeFiles(t, dirFiles))
	if err != nil {
		t.Fatal(err)
	}

	for name, defaultsYAML := range map[string]string{
		"omitted": "",
		"null":    "agent_defaults:\n",
		"empty":   "agent_defaults: {}\n",
	} {
		t.Run(name, func(t *testing.T) {
			consFiles := maps.Clone(shared)
			consFiles["factory.yaml"] = "schema_version: \"1\"\n" + defaultsYAML + "pipelines:\n  default:\n    description: Default.\n    steps:\n      - name: implement\n        agent: implement\n      - name: review\n        run: review.sh\n"
			consLoaded, err := Load(writeFiles(t, consFiles))
			if err != nil {
				t.Fatalf("Load(%s) error = %v", name, err)
			}
			if consLoaded.AgentDefaults != (harness.AgentDefaults{}) {
				t.Fatalf("AgentDefaults = %+v, want zero", consLoaded.AgentDefaults)
			}
			if !reflect.DeepEqual(consLoaded.Agents, dirLoaded.Agents) {
				t.Fatalf("Agents mismatch:\ngot  = %#v\nwant = %#v", consLoaded.Agents, dirLoaded.Agents)
			}
			if !reflect.DeepEqual(consLoaded.Files, dirLoaded.Files) {
				t.Fatalf("Files mismatch:\ngot  = %#v\nwant = %#v", consLoaded.Files, dirLoaded.Files)
			}
			if !slices.Equal(consLoaded.Needs(consLoaded.Presets["default"]), dirLoaded.Needs(dirLoaded.Presets["default"])) {
				t.Fatalf("Needs mismatch")
			}
		})
	}
}

func TestLoadRecordsLayoutAndPipelineSources(t *testing.T) {
	consDir := writeFiles(t, map[string]string{
		"factory.yaml": `schema_version: "1"
name: gradientwork
description: Engineering jobs
pipelines:
  default:
    description: Default pipeline.
    steps:
      - name: work
        run: true
  quick:
    extends: default
`,
	})
	cons, err := Load(consDir)
	if err != nil {
		t.Fatalf("Load consolidated: %v", err)
	}
	if cons.Layout != LayoutConsolidated || cons.EffectiveLayout() != LayoutConsolidated || cons.Layout.String() != "consolidated" {
		t.Fatalf("cons layout = %v (%q), want consolidated", cons.Layout, cons.Layout.String())
	}
	for _, name := range []string{"default", "quick"} {
		if got := cons.PipelineSource(name); got != "factory.yaml" {
			t.Fatalf("cons.PipelineSource(%q) = %q, want factory.yaml", name, got)
		}
	}
	if got := cons.PipelineSource("missing"); got != "" {
		t.Fatalf("cons.PipelineSource(missing) = %q, want empty", got)
	}

	dirFactory := writeFiles(t, map[string]string{
		"pipelines/default.yaml": "description: Default.\nsteps:\n  - name: work\n    run: true\n",
		"presets/legacy.yaml":    "description: Legacy.\nsteps:\n  - name: work\n    run: true\n",
	})
	dirLoaded, err := Load(dirFactory)
	if err != nil {
		t.Fatalf("Load directory: %v", err)
	}
	if dirLoaded.Layout != LayoutDirectory || dirLoaded.EffectiveLayout() != LayoutDirectory || dirLoaded.Layout.String() != "directory" {
		t.Fatalf("dir layout = %v (%q), want directory", dirLoaded.Layout, dirLoaded.Layout.String())
	}
	if got := dirLoaded.PipelineSource("default"); got != "pipelines/default.yaml" {
		t.Fatalf("dirLoaded.PipelineSource(default) = %q, want pipelines/default.yaml", got)
	}
	if got := dirLoaded.PipelineSource("legacy"); got != "presets/legacy.yaml" {
		t.Fatalf("dirLoaded.PipelineSource(legacy) = %q, want presets/legacy.yaml", got)
	}

	// In-memory Factory values infer layout and pipeline sources gracefully.
	memCons := &Factory{SchemaVersion: FactorySchemaVersion, Presets: map[string]Preset{"default": {Name: "default"}}}
	if memCons.EffectiveLayout() != LayoutConsolidated || memCons.PipelineSource("default") != "factory.yaml" {
		t.Fatalf("memCons layout=%v source=%q", memCons.EffectiveLayout(), memCons.PipelineSource("default"))
	}
	memDir := &Factory{Presets: map[string]Preset{"default": {Name: "default"}}}
	if memDir.EffectiveLayout() != LayoutDirectory || memDir.PipelineSource("default") != "pipelines/default.yaml" {
		t.Fatalf("memDir layout=%v source=%q", memDir.EffectiveLayout(), memDir.PipelineSource("default"))
	}
	var nilFactory *Factory
	if nilFactory.EffectiveLayout() != LayoutNone || nilFactory.EffectiveLayout().String() != "" || nilFactory.PipelineSource("default") != "" {
		t.Fatalf("nilFactory unexpected layout/source")
	}
}
