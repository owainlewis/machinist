package examples_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/factory"
	"go.yaml.in/yaml/v3"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("expected go.mod at %s: %v", root, err)
	}
	return root
}

func TestExampleConfigsAndFactoryLoad(t *testing.T) {
	root := repoRoot(t)

	// Control plane example configs.
	for _, tc := range []struct {
		rel   string
		check func(t *testing.T, cfg config.Config)
	}{
		{
			rel: filepath.Join("examples", "config.yaml"),
			check: func(t *testing.T, cfg config.Config) {
				if cfg.Server.DefaultPipeline != "default" || cfg.Server.EffectiveDefaultPipeline() != "default" {
					t.Fatalf("DefaultPipeline = %q (effective %q), want default", cfg.Server.DefaultPipeline, cfg.Server.EffectiveDefaultPipeline())
				}
				if !cfg.GitHub.AutoMerges() {
					t.Fatalf("AutoMerges = false, want true")
				}
				if cfg.GitHub.StewardRetryLimit() != config.DefaultStewardRetries {
					t.Fatalf("StewardRetryLimit = %d, want %d", cfg.GitHub.StewardRetryLimit(), config.DefaultStewardRetries)
				}
			},
		},
		{
			rel: filepath.Join("deploy", "cloudrun", "config.example.yaml"),
			check: func(t *testing.T, cfg config.Config) {
				if !cfg.Auth.GitHub.Enabled {
					t.Fatalf("Auth.GitHub.Enabled = false, want true")
				}
				if cfg.Server.TrustedProxyHops != 1 {
					t.Fatalf("TrustedProxyHops = %d, want 1", cfg.Server.TrustedProxyHops)
				}
				if cfg.GitHub.App == nil || cfg.GitHub.App.ID <= 0 {
					t.Fatalf("GitHub.App = %+v, want non-nil with positive ID", cfg.GitHub.App)
				}
			},
		},
	} {
		t.Run(tc.rel, func(t *testing.T) {
			cfg, err := config.LoadConfig(filepath.Join(root, tc.rel))
			if err != nil {
				t.Fatalf("LoadConfig(%s): %v", tc.rel, err)
			}
			tc.check(t, cfg)
		})
	}

	// Runner example config.
	t.Run("examples/runner.yaml", func(t *testing.T) {
		runnerCfg, err := config.LoadRunner(filepath.Join(root, "examples", "runner.yaml"))
		if err != nil {
			t.Fatalf("LoadRunner(examples/runner.yaml): %v", err)
		}
		if runnerCfg.Kind() != "local" {
			t.Fatalf("Kind = %q, want local", runnerCfg.Kind())
		}
		if runnerCfg.Slots <= 0 {
			t.Fatalf("Slots = %d, want > 0", runnerCfg.Slots)
		}
	})

	// Starter factory pipelines, agents, prompts, and scripts.
	t.Run("examples/factory", func(t *testing.T) {
		factoryDir := filepath.Join(root, "examples", "factory")
		layout, err := factory.DetectLayout(factoryDir)
		if err != nil {
			t.Fatalf("DetectLayout(examples/factory): %v", err)
		}
		if layout != factory.LayoutConsolidated {
			t.Fatalf("layout = %v, want LayoutConsolidated", layout)
		}
		loaded, err := factory.Load(factoryDir)
		if err != nil {
			t.Fatalf("factory.Load(examples/factory): %v", err)
		}
		if loaded.SchemaVersion != factory.FactorySchemaVersion {
			t.Fatalf("SchemaVersion = %q, want %q", loaded.SchemaVersion, factory.FactorySchemaVersion)
		}
		if len(loaded.Presets) != 1 {
			t.Fatalf("shipped pipeline count = %d, want 1 (default only)", len(loaded.Presets))
		}
		pipeline, ok := loaded.Pipeline("default")
		if !ok {
			t.Fatalf("default pipeline missing from examples/factory")
		}
		wantSteps := []string{"checkout", "implement", "publish", "merge-gate", "merge"}
		gotSteps := make([]string, 0, len(pipeline.Steps))
		for _, step := range pipeline.Steps {
			gotSteps = append(gotSteps, step.Name)
		}
		if !slices.Equal(gotSteps, wantSteps) {
			t.Fatalf("default pipeline steps = %v, want %v", gotSteps, wantSteps)
		}
		mergeStep := pipeline.Steps[len(pipeline.Steps)-1]
		if mergeStep.Run != "machinist merge --without-review --require-gate" {
			t.Fatalf("default merge step run = %q, want machinist merge --without-review --require-gate", mergeStep.Run)
		}
		for _, agent := range []string{"implement", "review", "revise", "publish", "merge-gate"} {
			if _, ok := loaded.Agents[agent]; !ok {
				t.Fatalf("agent %q missing from examples/factory/agents", agent)
			}
		}
		if len(loaded.Scorers) != 0 || len(pipeline.Scorers) != 0 {
			t.Fatalf("starter examples/factory must keep scoring off by default: factory.Scorers=%v default.Scorers=%v", loaded.Scorers, pipeline.Scorers)
		}
		for _, script := range []string{"checkout.sh", "review.sh", "revise.sh", "publish.sh", "merge-gate.sh"} {
			if _, err := os.Stat(filepath.Join(root, "examples", "factory", "scripts", script)); err != nil {
				t.Fatalf("script %q missing from examples/factory/scripts: %v", script, err)
			}
		}
	})

	// Opt-in post-completion scorer example.
	t.Run("examples/scorers", func(t *testing.T) {
		tmpFactory := t.TempDir()
		if err := os.CopyFS(tmpFactory, os.DirFS(filepath.Join(root, "examples", "factory"))); err != nil {
			t.Fatalf("copy examples/factory: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(tmpFactory, factory.ScorersDir), 0o700); err != nil {
			t.Fatal(err)
		}
		rubric, err := os.ReadFile(filepath.Join(root, "examples", "scorers", "quality.md"))
		if err != nil {
			t.Fatalf("read examples/scorers/quality.md: %v", err)
		}
		if err := os.WriteFile(filepath.Join(tmpFactory, factory.ScorersDir, "quality.md"), rubric, 0o600); err != nil {
			t.Fatal(err)
		}
		factoryYAML, err := os.ReadFile(filepath.Join(root, "examples", "scorers", "factory.yaml"))
		if err != nil {
			t.Fatalf("read examples/scorers/factory.yaml: %v", err)
		}
		if err := os.WriteFile(filepath.Join(tmpFactory, factory.FactoryFileName), factoryYAML, 0o600); err != nil {
			t.Fatal(err)
		}
		loaded, err := factory.Load(tmpFactory)
		if err != nil {
			t.Fatalf("factory.Load(examples/scorers): %v", err)
		}
		if err := loaded.Validate("default", nil); err != nil {
			t.Fatalf("Validate(examples/scorers): %v", err)
		}
		if def, ok := loaded.Pipeline("default"); !ok || !slices.Equal(def.Scorers, []string{"quality"}) {
			t.Fatalf("default scorers = %v (ok=%v), want [quality]", def.Scorers, ok)
		}
		if off, ok := loaded.Pipeline("unscored"); !ok || len(off.Scorers) != 0 {
			t.Fatalf("unscored scorers = %v (ok=%v), want empty", off.Scorers, ok)
		}
		if q, ok := loaded.Scorers["quality"]; !ok || q.SamplingRate != 25 || q.PassingScore != 2 || q.Harness != "codex" {
			t.Fatalf("loaded quality scorer = %+v (ok=%v)", q, ok)
		}
	})

	// Starter merge policy templates.
	t.Run("examples/merge-policies", func(t *testing.T) {
		matches, err := filepath.Glob(filepath.Join(root, "examples", "merge-policies", "*.md"))
		if err != nil {
			t.Fatalf("glob merge policies: %v", err)
		}
		if len(matches) == 0 {
			t.Fatalf("no merge policy templates found in examples/merge-policies")
		}
		for _, path := range matches {
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			if strings.TrimSpace(string(body)) == "" {
				t.Fatalf("%s is empty", path)
			}
		}
	})

	// Starter automation recipes.
	t.Run("examples/automations", func(t *testing.T) {
		matches, err := filepath.Glob(filepath.Join(root, "examples", "automations", "*.md"))
		if err != nil {
			t.Fatalf("glob automations: %v", err)
		}
		if len(matches) == 0 {
			t.Fatal("no automation recipes found in examples/automations")
		}
		tmpFactory := t.TempDir()
		if err := os.CopyFS(tmpFactory, os.DirFS(filepath.Join(root, "examples", "factory"))); err != nil {
			t.Fatalf("copy examples/factory: %v", err)
		}
		pipelineFiles, err := filepath.Glob(filepath.Join(root, "examples", "pipelines", "*.yaml"))
		if err != nil {
			t.Fatalf("glob pipelines: %v", err)
		}
		for _, src := range pipelineFiles {
			body, err := os.ReadFile(src)
			if err != nil {
				t.Fatalf("read %s: %v", src, err)
			}
			name := strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))
			addPipelineToFactoryYAML(t, tmpFactory, name, string(body))
		}
		agentFiles, err := filepath.Glob(filepath.Join(root, "examples", "pipelines", "agents", "*.md"))
		if err != nil {
			t.Fatalf("glob pipeline agents: %v", err)
		}
		for _, src := range agentFiles {
			body, err := os.ReadFile(src)
			if err != nil {
				t.Fatalf("read %s: %v", src, err)
			}
			dst := filepath.Join(tmpFactory, "agents", filepath.Base(src))
			if err := os.WriteFile(dst, body, 0o644); err != nil {
				t.Fatalf("write %s: %v", dst, err)
			}
		}
		autoDir := filepath.Join(tmpFactory, "automations")
		if err := os.MkdirAll(autoDir, 0o755); err != nil {
			t.Fatalf("mkdir automations: %v", err)
		}
		for _, src := range matches {
			body, err := os.ReadFile(src)
			if err != nil {
				t.Fatalf("read %s: %v", src, err)
			}
			dst := filepath.Join(autoDir, filepath.Base(src))
			if err := os.WriteFile(dst, body, 0o644); err != nil {
				t.Fatalf("write %s: %v", dst, err)
			}
		}
		loaded, err := factory.Load(tmpFactory)
		if err != nil {
			t.Fatalf("factory.Load(examples/automations): %v", err)
		}
		if err := loaded.Validate("default", []string{"owainlewis/machinist"}); err != nil {
			t.Fatalf("factory.Validate(examples/automations): %v", err)
		}
		var rsi *factory.Automation
		for i := range loaded.Automations {
			if loaded.Automations[i].Name == "rsi-nightly" {
				rsi = &loaded.Automations[i]
				break
			}
		}
		if rsi == nil {
			t.Fatal("rsi-nightly automation missing from loaded examples/automations")
		}
		if rsi.Cron == nil || rsi.Repo != "owainlewis/machinist" || rsi.Preset != "rsi-observe" || strings.TrimSpace(rsi.Prompt) == "" {
			t.Fatalf("unexpected rsi-nightly automation: %+v", *rsi)
		}
	})
}

func assertStarterFactoryShipsSingleDefault(t *testing.T, root string) {
	t.Helper()
	factoryDir := filepath.Join(root, "examples", "factory")
	if _, err := os.Stat(filepath.Join(factoryDir, factory.FactoryFileName)); err != nil {
		t.Fatalf("examples/factory missing %s: %v", factory.FactoryFileName, err)
	}
	for _, legacyDir := range []string{"pipelines", "presets"} {
		if _, err := os.Stat(filepath.Join(factoryDir, legacyDir)); !os.IsNotExist(err) {
			t.Fatalf("examples/factory should not ship %s/ alongside %s (err=%v)", legacyDir, factory.FactoryFileName, err)
		}
	}
	loaded, err := factory.Load(factoryDir)
	if err != nil {
		t.Fatalf("factory.Load(examples/factory): %v", err)
	}
	if len(loaded.Presets) != 1 {
		t.Fatalf("shipped pipelines = %d, want only default", len(loaded.Presets))
	}
	if _, ok := loaded.Pipeline("default"); !ok {
		t.Fatal("shipped factory.yaml missing default pipeline")
	}
}

func addPipelineToFactoryYAML(t *testing.T, factoryDir, name, pipelineYAML string) {
	t.Helper()
	path := filepath.Join(factoryDir, factory.FactoryFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc, item yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	if err := yaml.Unmarshal([]byte(pipelineYAML), &item); err != nil {
		t.Fatalf("parse pipeline %s: %v", name, err)
	}
	root := doc.Content[0]
	var pipelines *yaml.Node
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value == "pipelines" {
			pipelines = root.Content[i+1]
			break
		}
	}
	if pipelines == nil || pipelines.Kind != yaml.MappingNode {
		t.Fatalf("%s missing pipelines mapping", path)
	}
	pipelines.Content = append(pipelines.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name},
		item.Content[0],
	)
	updated, err := yaml.Marshal(&doc)
	if err != nil {
		t.Fatalf("encode %s: %v", path, err)
	}
	if err := os.WriteFile(path, updated, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestWorkedExamplePipelinesLoad(t *testing.T) {
	root := repoRoot(t)

	// Verify examples/factory still ships only the default pipeline in factory.yaml.
	assertStarterFactoryShipsSingleDefault(t, root)

	raw, err := os.ReadFile(filepath.Join(root, "docs", "factory.md"))
	if err != nil {
		t.Fatalf("read docs/factory.md: %v", err)
	}
	doc := string(raw)

	featureYAML := extractYAMLBlockAfterHeading(t, doc, "#### `feature` pipeline")
	deployYAML := extractYAMLBlockAfterHeading(t, doc, "#### `deploy` pipeline")

	tmpFactory := t.TempDir()
	if err := os.CopyFS(tmpFactory, os.DirFS(filepath.Join(root, "examples", "factory"))); err != nil {
		t.Fatalf("copy examples/factory: %v", err)
	}
	specAgent := "---\nharness: claude\n---\nWrite $MACHINIST_DIR/spec.md.\n"
	if err := os.WriteFile(filepath.Join(tmpFactory, "agents", "spec.md"), []byte(specAgent), 0o644); err != nil {
		t.Fatalf("write spec agent: %v", err)
	}
	addPipelineToFactoryYAML(t, tmpFactory, "feature", featureYAML)
	addPipelineToFactoryYAML(t, tmpFactory, "deploy", deployYAML)

	loaded, err := factory.Load(tmpFactory)
	if err != nil {
		t.Fatalf("factory.Load(worked example): %v", err)
	}

	feature, ok := loaded.Pipeline("feature")
	if !ok {
		t.Fatal("feature pipeline missing")
	}
	wantFeatureSteps := []string{"checkout", "spec", "approve-spec", "implement", "publish", "merge-gate", "merge"}
	gotFeatureSteps := make([]string, 0, len(feature.Steps))
	for _, s := range feature.Steps {
		gotFeatureSteps = append(gotFeatureSteps, s.Name)
	}
	if !slices.Equal(gotFeatureSteps, wantFeatureSteps) {
		t.Fatalf("feature steps = %v, want %v", gotFeatureSteps, wantFeatureSteps)
	}
	if len(feature.OnMerge) != 1 || feature.OnMerge[0].Preset != "deploy" {
		t.Fatalf("feature.OnMerge = %+v, want [{Preset:deploy}]", feature.OnMerge)
	}
	if feature.Steps[2].Gate == nil || feature.Steps[2].Gate.Details != "spec.md" {
		t.Fatalf("approve-spec gate = %+v, want details=spec.md", feature.Steps[2].Gate)
	}

	deploy, ok := loaded.Pipeline("deploy")
	if !ok {
		t.Fatal("deploy pipeline missing")
	}
	if !slices.Equal(deploy.RunsOn, []string{"deploy"}) {
		t.Fatalf("deploy.RunsOn = %v, want [deploy]", deploy.RunsOn)
	}
	envInput, ok := deploy.Inputs["environment"]
	if !ok || envInput.Default == nil || *envInput.Default != "staging" {
		t.Fatalf("deploy.Inputs[environment] = %+v, want default=staging", envInput)
	}
	wantDeploySteps := []string{"checkout", "deploy-staging", "smoke-staging", "approve-production", "deploy-production", "smoke-production"}
	gotDeploySteps := make([]string, 0, len(deploy.Steps))
	for _, s := range deploy.Steps {
		gotDeploySteps = append(gotDeploySteps, s.Name)
	}
	if !slices.Equal(gotDeploySteps, wantDeploySteps) {
		t.Fatalf("deploy steps = %v, want %v", gotDeploySteps, wantDeploySteps)
	}
	if deploy.Steps[3].Gate == nil || deploy.Steps[3].Gate.Details != "smoke.md" {
		t.Fatalf("approve-production gate = %+v, want details=smoke.md", deploy.Steps[3].Gate)
	}
}

func TestPipelineGalleryLoads(t *testing.T) {
	root := repoRoot(t)

	// Verify examples/factory still ships only the default pipeline in factory.yaml (machinist init stays minimal).
	assertStarterFactoryShipsSingleDefault(t, root)

	pipelineFiles, err := filepath.Glob(filepath.Join(root, "examples", "pipelines", "*.yaml"))
	if err != nil {
		t.Fatalf("glob gallery pipelines: %v", err)
	}
	if len(pipelineFiles) == 0 {
		t.Fatal("no pipeline recipes found in examples/pipelines")
	}

	tmpFactory := t.TempDir()
	if err := os.CopyFS(tmpFactory, os.DirFS(filepath.Join(root, "examples", "factory"))); err != nil {
		t.Fatalf("copy examples/factory: %v", err)
	}
	agentFiles, err := filepath.Glob(filepath.Join(root, "examples", "pipelines", "agents", "*.md"))
	if err != nil {
		t.Fatalf("glob gallery agents: %v", err)
	}
	for _, src := range agentFiles {
		body, err := os.ReadFile(src)
		if err != nil {
			t.Fatalf("read %s: %v", src, err)
		}
		dst := filepath.Join(tmpFactory, "agents", filepath.Base(src))
		if err := os.WriteFile(dst, body, 0o644); err != nil {
			t.Fatalf("write %s: %v", dst, err)
		}
	}
	for _, src := range pipelineFiles {
		body, err := os.ReadFile(src)
		if err != nil {
			t.Fatalf("read %s: %v", src, err)
		}
		name := strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))
		addPipelineToFactoryYAML(t, tmpFactory, name, string(body))
	}

	loaded, err := factory.Load(tmpFactory)
	if err != nil {
		t.Fatalf("factory.Load(pipeline gallery): %v", err)
	}

	verify, ok := loaded.Pipeline("verify-before-publish")
	if !ok || len(verify.Steps) < 4 || verify.Steps[1].Name != "implement" ||
		verify.Steps[2].Run != "go test ./..." || verify.Steps[3].Name != "publish" {
		t.Fatalf("expected Go tests between implementation and publication, got %+v", verify.Steps)
	}

	// Cross-model review recipe.
	crossModel, ok := loaded.Pipeline("cross-model-review")
	if !ok {
		t.Fatal("cross-model-review pipeline missing")
	}
	if crossModel.Extends != "default" {
		t.Fatalf("cross-model-review.Extends = %q, want default", crossModel.Extends)
	}
	wantCrossModelSteps := []string{"checkout", "implement", "review", "revise", "publish", "merge-gate", "merge"}
	gotCrossModelSteps := make([]string, 0, len(crossModel.Steps))
	for _, s := range crossModel.Steps {
		gotCrossModelSteps = append(gotCrossModelSteps, s.Name)
	}
	if !slices.Equal(gotCrossModelSteps, wantCrossModelSteps) {
		t.Fatalf("cross-model-review steps = %v, want %v", gotCrossModelSteps, wantCrossModelSteps)
	}
	var foundCodexReview, foundRevise bool
	for _, s := range crossModel.Steps {
		if s.Name == "review" && s.Harness == "codex" && s.Model == "gpt-5-codex" && s.Run == "review.sh" {
			foundCodexReview = true
		}
		if s.Name == "revise" && s.Run == "revise.sh" {
			foundRevise = true
		}
	}
	if !foundCodexReview || !foundRevise {
		t.Fatalf("cross-model-review review/revise steps unexpected: %+v", crossModel.Steps)
	}
	crossMerge := crossModel.Steps[len(crossModel.Steps)-1]
	if crossMerge.Name != "merge" || crossMerge.Run != "machinist merge --require-gate" {
		t.Fatalf("cross-model-review merge step = %+v, want machinist merge --require-gate", crossMerge)
	}

	// Spec with approval gate recipe.
	specBuild, ok := loaded.Pipeline("spec-and-build")
	if !ok {
		t.Fatal("spec-and-build pipeline missing")
	}
	wantSpecSteps := []string{"checkout", "spec", "approve-spec", "implement", "publish", "merge-gate", "merge"}
	gotSpecSteps := make([]string, 0, len(specBuild.Steps))
	for _, s := range specBuild.Steps {
		gotSpecSteps = append(gotSpecSteps, s.Name)
	}
	if !slices.Equal(gotSpecSteps, wantSpecSteps) {
		t.Fatalf("spec-and-build steps = %v, want %v", gotSpecSteps, wantSpecSteps)
	}
	if specBuild.Steps[2].Gate == nil || specBuild.Steps[2].Gate.Details != "spec.md" {
		t.Fatalf("spec-and-build approve-spec gate = %+v, want details=spec.md", specBuild.Steps[2].Gate)
	}

	// on_merge staged deploy recipes.
	shipDeploy, ok := loaded.Pipeline("ship-and-deploy")
	if !ok {
		t.Fatal("ship-and-deploy pipeline missing")
	}
	if len(shipDeploy.OnMerge) != 1 || shipDeploy.OnMerge[0].Preset != "staged-deploy" {
		t.Fatalf("ship-and-deploy.OnMerge = %+v, want [{Preset:staged-deploy}]", shipDeploy.OnMerge)
	}
	stagedDeploy, ok := loaded.Pipeline("staged-deploy")
	if !ok {
		t.Fatal("staged-deploy pipeline missing")
	}
	if !slices.Equal(stagedDeploy.RunsOn, []string{"deploy"}) {
		t.Fatalf("staged-deploy.RunsOn = %v, want [deploy]", stagedDeploy.RunsOn)
	}
	if envInput, ok := stagedDeploy.Inputs["environment"]; !ok || envInput.Default == nil || *envInput.Default != "staging" {
		t.Fatalf("staged-deploy.Inputs[environment] = %+v, want default=staging", envInput)
	}

	// Parameterized inputs + trigger recipe.
	releaseCut, ok := loaded.Pipeline("release-cut")
	if !ok {
		t.Fatal("release-cut pipeline missing")
	}
	if !slices.Equal(releaseCut.RequiredInputs(), []string{"release_tag"}) {
		t.Fatalf("release-cut.RequiredInputs() = %v, want [release_tag]", releaseCut.RequiredInputs())
	}
	lastStep := releaseCut.Steps[len(releaseCut.Steps)-1]
	if lastStep.Trigger == nil || lastStep.Trigger.Preset != "staged-deploy" {
		t.Fatalf("release-cut last step trigger = %+v, want staged-deploy", lastStep.Trigger)
	}

	// PR-only / observe recipe.
	prOnly, ok := loaded.Pipeline("pr-only-observe")
	if !ok {
		t.Fatal("pr-only-observe pipeline missing")
	}
	if prOnly.Extends != "default" {
		t.Fatalf("pr-only-observe.Extends = %q, want default", prOnly.Extends)
	}
	mergeStep := prOnly.Steps[len(prOnly.Steps)-1]
	if mergeStep.Name != "merge" || !strings.Contains(mergeStep.Run, "MACHINIST_AUTO_MERGE=false") || !strings.Contains(mergeStep.Run, "--without-review") || !strings.Contains(mergeStep.Run, "--require-gate") {
		t.Fatalf("pr-only-observe merge step = %+v, want MACHINIST_AUTO_MERGE=false with --without-review --require-gate", mergeStep)
	}

	// RSI observe recipe.
	rsiObserve, ok := loaded.Pipeline("rsi-observe")
	if !ok {
		t.Fatal("rsi-observe pipeline missing")
	}
	if rsiObserve.Extends != "default" {
		t.Fatalf("rsi-observe.Extends = %q, want default", rsiObserve.Extends)
	}
	wantRSISteps := []string{"checkout", "implement", "review", "revise", "publish", "label-rsi", "merge-gate", "merge"}
	gotRSISteps := make([]string, 0, len(rsiObserve.Steps))
	for _, s := range rsiObserve.Steps {
		gotRSISteps = append(gotRSISteps, s.Name)
	}
	if !slices.Equal(gotRSISteps, wantRSISteps) {
		t.Fatalf("rsi-observe steps = %v, want %v", gotRSISteps, wantRSISteps)
	}
	rsiMerge := rsiObserve.Steps[len(rsiObserve.Steps)-1]
	if rsiMerge.Name != "merge" || !strings.Contains(rsiMerge.Run, "MACHINIST_AUTO_MERGE=false") || !strings.Contains(rsiMerge.Run, "--require-gate") {
		t.Fatalf("rsi-observe merge step = %+v, want MACHINIST_AUTO_MERGE=false with --require-gate", rsiMerge)
	}

	// Verify standalone recipes also load cleanly on their own without needing
	// unrelated gallery pipelines.
	for _, tc := range []struct {
		pipeline string
		agents   []string
	}{
		{pipeline: "cross-model-review.yaml"},
		{pipeline: "spec-and-build.yaml", agents: []string{"spec.md"}},
		{pipeline: "staged-deploy.yaml"},
		{pipeline: "pr-only-observe.yaml"},
		{pipeline: "rsi-observe.yaml"},
	} {
		t.Run("standalone/"+tc.pipeline, func(t *testing.T) {
			soloDir := t.TempDir()
			if err := os.CopyFS(soloDir, os.DirFS(filepath.Join(root, "examples", "factory"))); err != nil {
				t.Fatalf("copy examples/factory: %v", err)
			}
			for _, ag := range tc.agents {
				body, err := os.ReadFile(filepath.Join(root, "examples", "pipelines", "agents", ag))
				if err != nil {
					t.Fatalf("read agent %s: %v", ag, err)
				}
				if err := os.WriteFile(filepath.Join(soloDir, "agents", ag), body, 0o644); err != nil {
					t.Fatalf("write agent %s: %v", ag, err)
				}
			}
			body, err := os.ReadFile(filepath.Join(root, "examples", "pipelines", tc.pipeline))
			if err != nil {
				t.Fatalf("read pipeline %s: %v", tc.pipeline, err)
			}
			name := strings.TrimSuffix(tc.pipeline, filepath.Ext(tc.pipeline))
			addPipelineToFactoryYAML(t, soloDir, name, string(body))
			if _, err := factory.Load(soloDir); err != nil {
				t.Fatalf("factory.Load(%s): %v", tc.pipeline, err)
			}
		})
	}

	// Every gallery pipeline file must be linked from docs/pipelines.md.
	galleryDoc, err := os.ReadFile(filepath.Join(root, "docs", "pipelines.md"))
	if err != nil {
		t.Fatalf("read docs/pipelines.md: %v", err)
	}
	docText := string(galleryDoc)
	for _, path := range pipelineFiles {
		ref := "../examples/pipelines/" + filepath.Base(path)
		if !strings.Contains(docText, ref) {
			t.Errorf("docs/pipelines.md does not link gallery pipeline %s", ref)
		}
	}
}

func extractYAMLBlockAfterHeading(t *testing.T, doc, heading string) string {
	t.Helper()
	_, after, ok := strings.Cut(doc, heading)
	if !ok {
		t.Fatalf("heading %q not found in docs/factory.md", heading)
	}
	_, block, ok := strings.Cut(after, "```yaml\n")
	if !ok {
		t.Fatalf("yaml code block not found after %q", heading)
	}
	body, _, ok := strings.Cut(block, "\n```")
	if !ok {
		t.Fatalf("unterminated yaml code block after %q", heading)
	}
	return body + "\n"
}

var (
	markdownLinkPattern = regexp.MustCompile(`\[[^\]]*\]\(([^)]+)\)`)
	htmlAttrPattern     = regexp.MustCompile(`(?:href|src|srcset)="([^"]+)"`)
	htmlAnchorPattern   = regexp.MustCompile(`<a\s+[^>]*id=["']([^"']+)["']`)
	headingPattern      = regexp.MustCompile(`^#{1,6}\s+(.*)$`)
	htmlTagPattern      = regexp.MustCompile(`<[^>]+>`)
)

func TestAllDocLinksResolve(t *testing.T) {
	root := repoRoot(t)

	var mdFiles []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", "node_modules", "dist", ".machinist":
				return filepath.SkipDir
			}
			return nil
		}
		if strings.EqualFold(filepath.Ext(entry.Name()), ".md") {
			mdFiles = append(mdFiles, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk markdown files: %v", err)
	}
	if len(mdFiles) == 0 {
		t.Fatal("found no markdown files")
	}

	anchorsByFile := make(map[string]map[string]bool, len(mdFiles))
	contentsByFile := make(map[string]string, len(mdFiles))
	for _, path := range mdFiles {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		cleaned := stripFencedCodeBlocks(string(raw))
		contentsByFile[path] = cleaned
		anchorsByFile[path] = collectAnchors(cleaned)
	}

	for _, path := range mdFiles {
		relPath, _ := filepath.Rel(root, path)
		cleaned := contentsByFile[path]

		var refs []string
		for _, match := range markdownLinkPattern.FindAllStringSubmatch(cleaned, -1) {
			refs = append(refs, strings.TrimSpace(match[1]))
		}
		for _, match := range htmlAttrPattern.FindAllStringSubmatch(cleaned, -1) {
			refs = append(refs, strings.TrimSpace(match[1]))
		}

		for _, ref := range refs {
			// Strip optional Markdown link title: [text](path "title").
			if idx := strings.IndexAny(ref, " \t"); idx >= 0 {
				ref = ref[:idx]
			}
			if ref == "" || strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") || strings.HasPrefix(ref, "mailto:") {
				continue
			}

			filePart, fragment, hasFragment := strings.Cut(ref, "#")
			targetPath := path
			if filePart != "" {
				targetPath = filepath.Clean(filepath.Join(filepath.Dir(path), filepath.FromSlash(filePart)))
				if _, err := os.Stat(targetPath); err != nil {
					t.Errorf("%s: broken link %q (resolved %s): %v", relPath, ref, targetPath, err)
					continue
				}
			}

			if hasFragment && fragment != "" {
				if anchors, ok := anchorsByFile[targetPath]; ok && !anchors[fragment] {
					t.Errorf("%s: broken anchor %q in %s", relPath, ref, targetPath)
				}
			}
		}
	}
}

func stripFencedCodeBlocks(body string) string {
	var out strings.Builder
	inFence := false
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if !inFence {
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

func collectAnchors(cleaned string) map[string]bool {
	anchors := map[string]bool{}
	counts := map[string]int{}
	for _, line := range strings.Split(cleaned, "\n") {
		if m := headingPattern.FindStringSubmatch(line); m != nil {
			base := githubSlug(m[1])
			if base != "" {
				if n := counts[base]; n == 0 {
					anchors[base] = true
				} else {
					anchors[base+"-"+itoa(n)] = true
				}
				counts[base]++
			}
		}
		for _, m := range htmlAnchorPattern.FindAllStringSubmatch(line, -1) {
			anchors[m[1]] = true
		}
	}
	return anchors
}

func githubSlug(heading string) string {
	s := htmlTagPattern.ReplaceAllString(strings.TrimSpace(heading), "")
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-':
			b.WriteRune(r)
		case unicode.IsSpace(r):
			b.WriteByte('-')
		}
	}
	return b.String()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
