package factory

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestLoadPipelinesDirectoryAndLegacyPresetsFallback(t *testing.T) {
	t.Run("pipelines directory only", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"pipelines/default.yaml": defaultPreset,
			"pipelines/fast.yaml":    "description: Fast pipeline.\nextends: default\n",
			"automations/nightly.md": "---\nschedule: \"0 6 * * 1\"\ntimezone: UTC\nrepo: owner/repo\npipeline: fast\n---\nCheck the repo.\n",
		})
		loaded, err := Load(dir)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if p, ok := loaded.Pipeline("default"); !ok || p.Name != "default" {
			t.Fatalf("Pipeline(default) = %+v, %v", p, ok)
		}
		if p, ok := loaded.Pipeline("fast"); !ok || p.Extends != "default" {
			t.Fatalf("Pipeline(fast) = %+v, %v", p, ok)
		}
		if len(loaded.Automations) != 1 || loaded.Automations[0].Preset != "fast" {
			t.Fatalf("Automations = %+v", loaded.Automations)
		}
		if err := loaded.Validate("default", []string{"owner/repo"}); err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
	})

	t.Run("merges disjoint pipelines and legacy presets including extends", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"presets/default.yaml": defaultPreset,
			"pipelines/fast.yaml":  "description: Fast pipeline extending legacy preset.\nextends: default\n",
		})
		loaded, err := Load(dir)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if _, ok := loaded.Pipeline("default"); !ok {
			t.Fatal("missing default pipeline from presets/")
		}
		fast, ok := loaded.Pipeline("fast")
		if !ok || fast.Extends != "default" || len(fast.Steps) != 2 {
			t.Fatalf("fast = %+v, ok=%v", fast, ok)
		}
	})

	t.Run("rejects duplicate name defined in both pipelines and presets", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"pipelines/default.yaml": defaultPreset,
			"presets/default.yaml":   defaultPreset,
		})
		_, err := Load(dir)
		if err == nil || !strings.Contains(err.Error(), `duplicate pipeline "default"`) || !strings.Contains(err.Error(), "pipelines/default.yaml") || !strings.Contains(err.Error(), "presets/default.yaml") {
			t.Fatalf("Load() err = %v, want duplicate pipeline error naming both files", err)
		}
	})

	t.Run("rejects TOML file in pipelines directory", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"pipelines/old.toml": "[[steps]]\nname = \"b\"\nrun = \"true\"\n",
		})
		_, err := Load(dir)
		if err == nil || !strings.Contains(err.Error(), "is TOML, and Machinist now reads YAML") {
			t.Fatalf("Load() err = %v, want TOML error", err)
		}
	})
}

func TestTriggerOnMergeAndAutomationPipelineAliasesAndConflicts(t *testing.T) {
	t.Run("accepts pipeline key in trigger, on_merge, and automation front matter", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"pipelines/deploy.yaml": `description: Deploy target.
inputs:
  environment:
    description: Target env
steps:
  - name: deploy
    run: echo deploy
`,
			"pipelines/notify.yaml": `description: Notify target.
steps:
  - name: notify
    run: echo notify
`,
			"pipelines/default.yaml": `description: Default pipeline using pipeline key.
on_merge:
  - pipeline: deploy
    vars:
      environment: staging
  - preset: notify
steps:
  - name: build
    run: echo build
  - name: trigger-deploy
    trigger:
      pipeline: deploy
      vars:
        environment: prod
`,
			"automations/nightly.md": `---
schedule: "0 6 * * *"
timezone: UTC
repo: owner/repo
pipeline: default
---
Run nightly pipeline.
`,
		})
		loaded, err := Load(dir)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		def := loaded.Presets["default"]
		if len(def.OnMerge) != 2 || def.OnMerge[0].Preset != "deploy" || def.OnMerge[1].Preset != "notify" {
			t.Fatalf("OnMerge = %+v", def.OnMerge)
		}
		if got := def.Steps[1].Trigger; got == nil || got.Preset != "deploy" || got.Vars["environment"] != "prod" {
			t.Fatalf("Trigger = %+v", got)
		}
		if len(loaded.Automations) != 1 || loaded.Automations[0].Preset != "default" {
			t.Fatalf("Automations = %+v", loaded.Automations)
		}
	})

	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{
			name: "trigger sets both pipeline and preset (different values)",
			files: map[string]string{
				"pipelines/target.yaml": "description: Target.\nsteps:\n  - name: work\n    run: true\n",
				"pipelines/default.yaml": `description: Bad.
steps:
  - name: kick
    trigger:
      pipeline: target
      preset: other
`,
			},
			want: "trigger cannot set both pipeline and preset",
		},
		{
			name: "trigger sets both preset and pipeline (same value)",
			files: map[string]string{
				"pipelines/target.yaml": "description: Target.\nsteps:\n  - name: work\n    run: true\n",
				"pipelines/default.yaml": `description: Bad.
steps:
  - name: kick
    trigger:
      preset: target
      pipeline: target
`,
			},
			want: "trigger cannot set both pipeline and preset",
		},
		{
			name: "on_merge sets both pipeline and preset",
			files: map[string]string{
				"pipelines/target.yaml": "description: Target.\nsteps:\n  - name: work\n    run: true\n",
				"pipelines/default.yaml": `description: Bad.
on_merge:
  pipeline: target
  preset: target
steps:
  - name: work
    run: true
`,
			},
			want: "on_merge cannot set both pipeline and preset",
		},
		{
			name: "automation front matter sets both pipeline and preset",
			files: map[string]string{
				"pipelines/default.yaml": "description: Default.\nsteps:\n  - name: work\n    run: true\n",
				"automations/nightly.md": "---\nrepo: owner/repo\npipeline: default\npreset: default\n---\nGo.\n",
			},
			want: "cannot set both pipeline and preset",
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
}

func TestShippedCheckAndUpgradeSupportPipelinesAndLegacyPresets(t *testing.T) {
	// Shipped() exposes the single authoritative starter pipeline in factory.yaml.
	shipped := Shipped()
	if _, err := fs.Stat(shipped, FactoryFileName); err != nil {
		t.Fatalf("Shipped() missing %s: %v", FactoryFileName, err)
	}
	if _, err := fs.Stat(shipped, "pipelines/default.yaml"); err == nil {
		t.Fatal("Shipped() should not duplicate pipelines/default.yaml alongside factory.yaml")
	}
	if _, err := fs.Stat(shipped, "presets/default.yaml"); err == nil {
		t.Fatal("Shipped() should not expose legacy presets/default.yaml alongside factory.yaml")
	}

	// Verify the single starter factory.yaml derives the exact previous
	// pipelines/default.yaml bytes and resolves to the identical default pipeline.
	shippedFactoryYAML, err := fs.ReadFile(shipped, FactoryFileName)
	if err != nil {
		t.Fatal(err)
	}
	derivedDefault, ok, err := extractDirectoryDefaultPipeline(shippedFactoryYAML)
	if err != nil || !ok {
		t.Fatalf("extractDirectoryDefaultPipeline = (ok=%v, err=%v)", ok, err)
	}
	const wantPreviousDefaultHash = "sha256:dd9a04320eaed39d416537c745a922fa83d09b69a76b03ecc662504741357c60"
	if gotHash := HashBytes(derivedDefault); gotHash != wantPreviousDefaultHash {
		t.Fatalf("derived pipelines/default.yaml hash = %s, want %s\nbody:\n%s", gotHash, wantPreviousDefaultHash, derivedDefault)
	}
	consolidatedDir := t.TempDir()
	if err := os.CopyFS(consolidatedDir, shipped); err != nil {
		t.Fatal(err)
	}
	directoryDir := t.TempDir()
	if err := os.CopyFS(directoryDir, shipped); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(directoryDir, FactoryFileName)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(directoryDir, "pipelines"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directoryDir, "pipelines", "default.yaml"), derivedDefault, 0o600); err != nil {
		t.Fatal(err)
	}
	consLoaded, err := Load(consolidatedDir)
	if err != nil {
		t.Fatalf("Load(consolidated starter): %v", err)
	}
	dirLoaded, err := Load(directoryDir)
	if err != nil {
		t.Fatalf("Load(directory starter): %v", err)
	}
	if consLoaded.SchemaVersion != FactorySchemaVersion {
		t.Fatalf("SchemaVersion = %q, want %q", consLoaded.SchemaVersion, FactorySchemaVersion)
	}
	consDefault, ok1 := consLoaded.Pipeline("default")
	dirDefault, ok2 := dirLoaded.Pipeline("default")
	if !ok1 || !ok2 {
		t.Fatalf("default pipeline ok = (%v, %v)", ok1, ok2)
	}
	if consDefault.Description != dirDefault.Description || consDefault.Timeout != dirDefault.Timeout || len(consDefault.Steps) != len(dirDefault.Steps) {
		t.Fatalf("starter mismatch:\nconsolidated = %+v\ndirectory    = %+v", consDefault, dirDefault)
	}
	for i := range consDefault.Steps {
		if consDefault.Steps[i] != dirDefault.Steps[i] {
			t.Fatalf("step %d mismatch:\nconsolidated = %+v\ndirectory    = %+v", i, consDefault.Steps[i], dirDefault.Steps[i])
		}
	}

	// Legacy factory/presets/ installation checked and upgraded against shipped pipelines/default.yaml.
	shippedV1 := fstest.MapFS{
		"pipelines/default.yaml": {Data: []byte("description: V1.\nsteps:\n  - name: work\n    run: true\n")},
		"scripts/publish.sh":     {Data: []byte("#!/bin/sh\necho v1\n")},
	}
	shippedV2 := fstest.MapFS{
		"pipelines/default.yaml": {Data: []byte("description: V2.\nsteps:\n  - name: work\n    run: true\n")},
		"scripts/publish.sh":     {Data: []byte("#!/bin/sh\necho v2\n")},
	}

	dir := writeFiles(t, map[string]string{
		"presets/default.yaml": string(shippedV1["pipelines/default.yaml"].Data),
		"scripts/publish.sh":   string(shippedV1["scripts/publish.sh"].Data),
	})
	if err := WriteManifest(dir, Manifest{Files: map[string]string{
		"presets/default.yaml": HashBytes(shippedV1["pipelines/default.yaml"].Data),
		"scripts/publish.sh":   HashBytes(shippedV1["scripts/publish.sh"].Data),
	}}); err != nil {
		t.Fatal(err)
	}

	// Against v1, legacy presets/default.yaml is current (0 updates).
	updates, err := CheckAgainst(dir, shippedV1)
	if err != nil || len(updates) != 0 {
		t.Fatalf("CheckAgainst(v1) = %+v, err = %v", updates, err)
	}

	// Against v2, legacy presets/default.yaml is reported outdated (not pipelines/default.yaml missing).
	updates, err = CheckAgainst(dir, shippedV2)
	if err != nil {
		t.Fatal(err)
	}
	if len(updates) != 2 || updates[0] != (FileUpdate{Path: "presets/default.yaml", Status: FileOutdated}) || updates[1] != (FileUpdate{Path: "scripts/publish.sh", Status: FileOutdated}) {
		t.Fatalf("CheckAgainst(v2) = %+v", updates)
	}

	// Upgrading updates presets/default.yaml in place and does not create a duplicate pipelines/default.yaml.
	result, err := UpgradeAgainst(dir, shippedV2, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Entries) != 2 || result.Entries[0].Path != "presets/default.yaml" || result.Entries[0].Action != ActionUpdated {
		t.Fatalf("UpgradeAgainst(v2) entries = %+v", result.Entries)
	}
	if _, err := os.Stat(filepath.Join(dir, "pipelines", "default.yaml")); err == nil {
		t.Fatal("UpgradeAgainst created duplicate pipelines/default.yaml alongside presets/default.yaml")
	}
	gotBody, err := os.ReadFile(filepath.Join(dir, "presets", "default.yaml"))
	if err != nil || string(gotBody) != string(shippedV2["pipelines/default.yaml"].Data) {
		t.Fatalf("presets/default.yaml = %q, err = %v", gotBody, err)
	}
	remaining, err := CheckAgainst(dir, shippedV2)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("CheckAgainst(v2 after upgrade) = %+v, err = %v", remaining, err)
	}
}
