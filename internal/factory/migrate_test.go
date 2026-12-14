package factory

import (
	"bytes"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/owainlewis/machinist/internal/harness"
)

type fileSnapshot struct {
	mode fs.FileMode
	body []byte
	link string
	dir  bool
}

func snapshotTree(t *testing.T, root string) map[string]fileSnapshot {
	t.Helper()
	snap := map[string]fileSnapshot{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			snap[rel] = fileSnapshot{mode: info.Mode(), link: target}
			return nil
		}
		if info.IsDir() {
			snap[rel] = fileSnapshot{mode: info.Mode().Perm(), dir: true}
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		snap[rel] = fileSnapshot{mode: info.Mode().Perm(), body: body}
		return nil
	})
	if err != nil {
		t.Fatalf("snapshotTree(%s): %v", root, err)
	}
	return snap
}

func assertTreeUnchanged(t *testing.T, root string, before map[string]fileSnapshot) {
	t.Helper()
	after := snapshotTree(t, root)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("filesystem changed unexpectedly:\nbefore keys = %v\nafter keys  = %v",
			slices.Sorted(maps.Keys(before)), slices.Sorted(maps.Keys(after)))
	}
}

func TestMigratePreviewMakesNoChanges(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{
			name: "pipelines only",
			files: map[string]string{
				"agents/implement.md":    "---\nharness: claude\n---\nImplement.\n",
				"pipelines/default.yaml": "description: Default.\nsteps:\n  - name: implement\n    agent: implement\n",
				"pipelines/fast.yaml":    "description: Fast.\nextends: default\nharness: codex\n",
			},
			want: []string{"default", "fast"},
		},
		{
			name: "presets only",
			files: map[string]string{
				"agents/implement.md":  "---\nharness: claude\n---\nImplement.\n",
				"presets/default.yaml": "description: Legacy default.\nsteps:\n  - name: implement\n    agent: implement\n",
			},
			want: []string{"default"},
		},
		{
			name: "combined pipelines and presets",
			files: map[string]string{
				"agents/implement.md":    "---\nharness: claude\n---\nImplement.\n",
				"pipelines/default.yaml": "description: Default.\nsteps:\n  - name: implement\n    agent: implement\n",
				"presets/legacy.yaml":    "description: Legacy.\nextends: default\n",
			},
			want: []string{"default", "legacy"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeFiles(t, tc.files)
			before := snapshotTree(t, dir)

			res, err := Migrate(dir, MigrateOptions{Apply: false})
			if err != nil {
				t.Fatalf("Migrate(preview) error = %v", err)
			}
			assertTreeUnchanged(t, dir, before)

			if res.Applied || res.AlreadyConsolidated {
				t.Fatalf("preview result flags = (Applied:%v, AlreadyConsolidated:%v), want (false, false)", res.Applied, res.AlreadyConsolidated)
			}
			if !slices.Equal(res.Pipelines, tc.want) {
				t.Fatalf("Pipelines = %v, want %v", res.Pipelines, tc.want)
			}
			if len(res.ProposedYAML) == 0 || !strings.Contains(string(res.ProposedYAML), `schema_version: "1"`) {
				t.Fatalf("unexpected ProposedYAML:\n%s", res.ProposedYAML)
			}
			if len(res.RestoreCommands) < 2 {
				t.Fatalf("RestoreCommands = %v, want rm + cp commands", res.RestoreCommands)
			}
			if res.Loaded == nil || res.Loaded.Layout != LayoutConsolidated {
				t.Fatalf("Loaded = %+v, want consolidated factory", res.Loaded)
			}
		})
	}
}

func TestMigrateSupportsBothLayoutsAndCombinationsPreservingBehavior(t *testing.T) {
	sharedFiles := map[string]string{
		"agents/implement.md":  "---\nharness: claude\nmodel: sonnet\n---\nImplement the change.\n",
		"agents/review.md":     "---\nharness: codex\nmodel: gpt-5-codex\n---\nReview the change.\n",
		"agents/spec.md":       "---\nharness: claude\n---\nWrite a spec.\n",
		"prompts/rules.md":     "Follow repository rules.\n",
		"scripts/checkout.sh":  "#!/bin/sh\necho checkout\n",
		"scripts/review.sh":    "#!/bin/sh\nmachinist agent review\n",
		"scripts/deploy.sh":    "#!/bin/sh\necho deploy \"$1\"\n",
		"automations/daily.md": "---\nschedule: \"0 9 * * 1-5\"\ntimezone: UTC\nrepo: owner/repo\npipeline: feature\nvars:\n  release_tag: v1.0.0\n---\nShip daily feature.\n",
		"automations/old.md":   "---\nrepo: owner/repo\npreset: deploy\nvars:\n  release_tag: v2.0.0\n---\nShip legacy deploy.\n",
	}

	dirFiles := maps.Clone(sharedFiles)
	// Non-pipeline file inside pipelines/ must be preserved untouched.
	dirFiles["pipelines/README.md"] = "Team pipeline notes.\n"
	dirFiles["pipelines/default.yaml"] = `# Team default pipeline
---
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
    timeout: &shared 5m
    idle_timeout: *shared
    run: checkout.sh
  - name: implement
    idle_timeout: 20m
    agent: implement
  - name: audit
    run: |
      # run review script
      review.sh
...
`
	dirFiles["presets/deploy.yaml"] = `# Legacy preset in presets/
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
    timeout: &shared 7m
    idle_timeout: *shared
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
	dirFiles["pipelines/notify.yaml"] = `description: Notify after deploy.
inputs:
  release_tag:
    description: Release tag
steps:
  - name: notify
    run: echo "$MACHINIST_INPUT_RELEASE_TAG"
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
	// Scalar-like pipeline names must stay quoted strings under pipelines:.
	dirFiles["presets/true.yaml"] = "description: Boolean-like name.\nextends: deploy\non_merge: []\n"
	dirFiles["pipelines/123.yaml"] = "description: Numeric-like name.\nsteps:\n  - name: work\n    run: echo 123\n"
	dirFiles["presets/null.yaml"] = "description: Null-like name.\nsteps:\n  - name: work\n    run: echo null\n"

	dir := writeFiles(t, dirFiles)
	beforeLoaded, err := Load(dir)
	if err != nil {
		t.Fatalf("Load(before) = %v", err)
	}
	if err := beforeLoaded.Validate("default", []string{"owner/repo"}); err != nil {
		t.Fatalf("Validate(before) = %v", err)
	}

	res, err := Migrate(dir, MigrateOptions{
		Apply: true,
		Validate: func(f *Factory) error {
			return f.Validate("default", []string{"owner/repo"})
		},
	})
	if err != nil {
		t.Fatalf("Migrate(apply) = %v", err)
	}
	if !res.Applied || res.AlreadyConsolidated {
		t.Fatalf("res flags = (Applied:%v, AlreadyConsolidated:%v), want (true, false)", res.Applied, res.AlreadyConsolidated)
	}
	// default is placed first, followed by sorted names.
	wantOrder := []string{"default", "123", "deploy", "feature", "notify", "null", "true"}
	if !slices.Equal(res.Pipelines, wantOrder) {
		t.Fatalf("Pipelines = %v, want %v", res.Pipelines, wantOrder)
	}

	// Verify migrated factory on disk matches pre-migration behavior exactly.
	afterLoaded, err := Load(dir)
	if err != nil {
		t.Fatalf("Load(after) = %v", err)
	}
	if afterLoaded.Layout != LayoutConsolidated || afterLoaded.SchemaVersion != FactorySchemaVersion {
		t.Fatalf("after layout/version = (%v, %q), want (consolidated, 1)", afterLoaded.Layout, afterLoaded.SchemaVersion)
	}
	if err := compareFactoriesEquivalent(beforeLoaded, afterLoaded); err != nil {
		t.Fatalf("compareFactoriesEquivalent: %v", err)
	}
	if err := afterLoaded.Validate("default", []string{"owner/repo"}); err != nil {
		t.Fatalf("Validate(after) = %v", err)
	}

	// Non-pipeline file in pipelines/ survived; empty presets/ was pruned.
	if got, err := os.ReadFile(filepath.Join(dir, "pipelines", "README.md")); err != nil || string(got) != "Team pipeline notes.\n" {
		t.Fatalf("pipelines/README.md = (%q, %v)", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "presets")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected empty presets/ to be removed, stat err = %v", err)
	}

	// Originals preserved byte-for-byte outside discovery.
	for _, rel := range []string{
		"pipelines/default.yaml",
		"pipelines/notify.yaml",
		"pipelines/feature.yaml",
		"pipelines/123.yaml",
		"presets/deploy.yaml",
		"presets/true.yaml",
		"presets/null.yaml",
	} {
		got, err := os.ReadFile(filepath.Join(res.BackupDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("backup missing %s: %v", rel, err)
		}
		if string(got) != dirFiles[rel] {
			t.Fatalf("backup %s content mismatch", rel)
		}
	}
	if note, err := os.ReadFile(filepath.Join(res.BackupDir, "RESTORE.txt")); err != nil || !strings.Contains(string(note), "downgrading to an older Machinist binary") {
		t.Fatalf("backup RESTORE.txt = (%q, %v)", note, err)
	}

	// Repeating migration (both preview and apply) is safe and makes no changes.
	afterSnap := snapshotTree(t, dir)
	for _, applyAgain := range []bool{false, true} {
		repeat, err := Migrate(dir, MigrateOptions{Apply: applyAgain})
		if err != nil {
			t.Fatalf("repeat Migrate(apply=%v) error = %v", applyAgain, err)
		}
		if !repeat.AlreadyConsolidated || repeat.Applied || !repeat.BackupExists {
			t.Fatalf("repeat(apply=%v) = %+v, want AlreadyConsolidated=true Applied=false BackupExists=true", applyAgain, repeat)
		}
		if len(repeat.RestoreCommands) == 0 {
			t.Fatalf("repeat(apply=%v) missing RestoreCommands", applyAgain)
		}
		assertTreeUnchanged(t, dir, afterSnap)
	}
}

func TestMigrateRejectsConflictsAndInvalidInputsWithoutChanges(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T) (dir string, opts MigrateOptions)
		want  string
	}{
		{
			name: "empty factory",
			setup: func(t *testing.T) (string, MigrateOptions) {
				return writeFiles(t, map[string]string{"agents/a.md": "---\nharness: claude\n---\nA.\n"}), MigrateOptions{Apply: true}
			},
			want: "has no directory pipeline files",
		},
		{
			name: "mixed layout conflict",
			setup: func(t *testing.T) (string, MigrateOptions) {
				return writeFiles(t, map[string]string{
					"factory.yaml":           "schema_version: \"1\"\npipelines:\n  default:\n    description: D.\n    steps:\n      - name: work\n        run: true\n",
					"pipelines/default.yaml": "description: D.\nsteps:\n  - name: work\n    run: true\n",
				}), MigrateOptions{Apply: true}
			},
			want: "cannot mix factory.yaml with directory pipeline definitions",
		},
		{
			name: "duplicate pipeline across pipelines and presets",
			setup: func(t *testing.T) (string, MigrateOptions) {
				return writeFiles(t, map[string]string{
					"pipelines/deploy.yaml": "description: A.\nsteps:\n  - name: work\n    run: true\n",
					"presets/deploy.yaml":   "description: B.\nsteps:\n  - name: work\n    run: true\n",
				}), MigrateOptions{Apply: true}
			},
			want: `duplicate pipeline "deploy"`,
		},
		{
			name: "legacy toml pipeline file",
			setup: func(t *testing.T) (string, MigrateOptions) {
				return writeFiles(t, map[string]string{
					"presets/default.toml": "description = \"old\"\n",
				}), MigrateOptions{Apply: true}
			},
			want: "TOML",
		},
		{
			name: "duplicate YAML keys in source pipeline",
			setup: func(t *testing.T) (string, MigrateOptions) {
				return writeFiles(t, map[string]string{
					"pipelines/default.yaml": "description: First.\ntimeout: 10m\ntimeout: 20m\nsteps:\n  - name: work\n    run: true\n",
				}), MigrateOptions{Apply: true}
			},
			want: `mapping key "timeout" already defined`,
		},
		{
			name: "unknown key in source pipeline",
			setup: func(t *testing.T) (string, MigrateOptions) {
				return writeFiles(t, map[string]string{
					"pipelines/default.yaml": "description: D.\nbogus: true\nsteps:\n  - name: work\n    run: true\n",
				}), MigrateOptions{Apply: true}
			},
			want: "unknown key bogus",
		},
		{
			name: "missing agent reference",
			setup: func(t *testing.T) (string, MigrateOptions) {
				return writeFiles(t, map[string]string{
					"pipelines/default.yaml": "description: D.\nsteps:\n  - name: impl\n    agent: ghost\n",
				}), MigrateOptions{Apply: true}
			},
			want: `agent "ghost" is not in agents/`,
		},
		{
			name: "extends cycle",
			setup: func(t *testing.T) (string, MigrateOptions) {
				return writeFiles(t, map[string]string{
					"pipelines/a.yaml": "extends: b\n",
					"presets/b.yaml":   "extends: a\n",
				}), MigrateOptions{Apply: true}
			},
			want: "extends cycle",
		},
		{
			name: "symlinked pipeline file",
			setup: func(t *testing.T) (string, MigrateOptions) {
				dir := writeFiles(t, map[string]string{
					"pipelines/default.yaml": "description: D.\nsteps:\n  - name: work\n    run: true\n",
				})
				ext := filepath.Join(t.TempDir(), "ext.yaml")
				if err := os.WriteFile(ext, []byte("description: E.\nsteps:\n  - name: work\n    run: true\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(ext, filepath.Join(dir, "pipelines", "link.yaml")); err != nil {
					t.Fatal(err)
				}
				return dir, MigrateOptions{Apply: true}
			},
			want: "must be a regular file",
		},
		{
			name: "symlinked pipelines directory",
			setup: func(t *testing.T) (string, MigrateOptions) {
				dir := t.TempDir()
				ext := writeFiles(t, map[string]string{
					"default.yaml": "description: D.\nsteps:\n  - name: work\n    run: true\n",
				})
				if err := os.Symlink(ext, filepath.Join(dir, "pipelines")); err != nil {
					t.Fatal(err)
				}
				return dir, MigrateOptions{Apply: true}
			},
			want: "not a real directory",
		},
		{
			name: "existing backup directory conflict",
			setup: func(t *testing.T) (string, MigrateOptions) {
				return writeFiles(t, map[string]string{
					"pipelines/default.yaml":            "description: D.\nsteps:\n  - name: work\n    run: true\n",
					MigrationBackupDir + "/existing.md": "keep me\n",
				}), MigrateOptions{Apply: true}
			},
			want: "already exists; originals",
		},
		{
			name: "backup dir inside discovered pipelines directory",
			setup: func(t *testing.T) (string, MigrateOptions) {
				dir := writeFiles(t, map[string]string{
					"pipelines/default.yaml": "description: D.\nsteps:\n  - name: work\n    run: true\n",
				})
				return dir, MigrateOptions{Apply: true, BackupDir: filepath.Join(dir, "pipelines", "backup")}
			},
			want: "outside discovered factory directory pipelines/",
		},
		{
			name: "backup dir equal to factory directory",
			setup: func(t *testing.T) (string, MigrateOptions) {
				dir := writeFiles(t, map[string]string{
					"pipelines/default.yaml": "description: D.\nsteps:\n  - name: work\n    run: true\n",
				})
				return dir, MigrateOptions{Apply: true, BackupDir: dir}
			},
			want: "must not be the factory directory itself",
		},
		{
			name: "invalid already-consolidated factory fails closed",
			setup: func(t *testing.T) (string, MigrateOptions) {
				return writeFiles(t, map[string]string{
					"factory.yaml": "schema_version: \"99\"\npipelines:\n  default:\n    description: D.\n    steps:\n      - name: work\n        run: true\n",
				}), MigrateOptions{Apply: true}
			},
			want: `unsupported schema_version "99"`,
		},
		{
			name: "failing config validation aborts before writes",
			setup: func(t *testing.T) (string, MigrateOptions) {
				dir := writeFiles(t, map[string]string{
					"pipelines/build.yaml": "description: Build.\nsteps:\n  - name: work\n    run: true\n",
				})
				return dir, MigrateOptions{
					Apply: true,
					Validate: func(f *Factory) error {
						return f.Validate("default", nil)
					},
				}
			},
			want: `default_pipeline "default" is not in the factory`,
		},
		{
			name: "combined factory.yaml exceeding 1 MiB fails closed before writes",
			setup: func(t *testing.T) (string, MigrateOptions) {
				padding := strings.Repeat("a", 600*1024)
				body := "description: Large pipeline.\nsteps:\n  - name: work\n    run: |\n      echo " + padding + "\n"
				dir := writeFiles(t, map[string]string{
					"pipelines/one.yaml": body,
					"pipelines/two.yaml": body,
				})
				return dir, MigrateOptions{Apply: true}
			},
			want: "exceeding the",
		},
		{
			name: "mixed layout with unrelated backup dir does not misreport interrupted migration",
			setup: func(t *testing.T) (string, MigrateOptions) {
				unrelatedBackup := t.TempDir()
				dir := writeFiles(t, map[string]string{
					"factory.yaml":           "schema_version: \"1\"\npipelines:\n  default:\n    description: D.\n    steps:\n      - name: work\n        run: true\n",
					"pipelines/default.yaml": "description: D.\nsteps:\n  - name: work\n    run: true\n",
				})
				return dir, MigrateOptions{Apply: false, BackupDir: unrelatedBackup}
			},
			want: "cannot mix factory.yaml with directory pipeline definitions",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, opts := tc.setup(t)
			before := snapshotTree(t, dir)

			_, err := Migrate(dir, opts)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Migrate() err = %v, want substring %q", err, tc.want)
			}
			if tc.name == "mixed layout with unrelated backup dir does not misreport interrupted migration" && strings.Contains(err.Error(), "previous migration appears interrupted") {
				t.Fatalf("unexpected false-positive interrupted migration error: %v", err)
			}
			assertTreeUnchanged(t, dir, before)
		})
	}

	t.Run("already consolidated factory with unrelated backup dir reports BackupExists=false", func(t *testing.T) {
		unrelatedBackup := t.TempDir()
		dir := writeFiles(t, map[string]string{
			"factory.yaml": "schema_version: \"1\"\npipelines:\n  default:\n    description: D.\n    steps:\n      - name: work\n        run: true\n",
		})
		res, err := Migrate(dir, MigrateOptions{Apply: false, BackupDir: unrelatedBackup})
		if err != nil {
			t.Fatalf("Migrate() err = %v", err)
		}
		if !res.AlreadyConsolidated || res.BackupExists || len(res.RestoreCommands) != 0 {
			t.Fatalf("res = %+v, want AlreadyConsolidated=true BackupExists=false RestoreCommands=empty", res)
		}
	})
}

func TestMigrateInterruptedWritesLeaveOriginalsRecoverable(t *testing.T) {
	makeDir := func(t *testing.T) (string, map[string]string) {
		t.Helper()
		files := map[string]string{
			"agents/implement.md":    "---\nharness: claude\n---\nImplement.\n",
			"pipelines/default.yaml": "description: Default.\nsteps:\n  - name: implement\n    agent: implement\n",
			"presets/deploy.yaml":    "description: Deploy.\nextends: default\n",
			"manifest.yaml":          "files:\n  pipelines/default.yaml: sha256:oldhash\n",
		}
		return writeFiles(t, files), files
	}

	t.Run("interrupted before backup rename leaves factory untouched", func(t *testing.T) {
		dir, _ := makeDir(t)
		before := snapshotTree(t, dir)
		_, err := migrateWithHooks(dir, MigrateOptions{Apply: true}, migrateHooks{
			beforeBackupRename: func(_, _ string) error { return errors.New("simulated disk full") },
		})
		if err == nil || !strings.Contains(err.Error(), "simulated disk full") {
			t.Fatalf("err = %v, want simulated disk full", err)
		}
		assertTreeUnchanged(t, dir, before)
	})

	t.Run("interrupted before factory.yaml write preserves untouched originals and backup", func(t *testing.T) {
		dir, files := makeDir(t)
		_, err := migrateWithHooks(dir, MigrateOptions{Apply: true}, migrateHooks{
			beforeFactoryWrite: func(string) error { return errors.New("simulated write failure") },
		})
		if err == nil || !strings.Contains(err.Error(), "original pipeline files are untouched") {
			t.Fatalf("err = %v, want untouched-originals guidance", err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, FactoryFileName)); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("factory.yaml should not exist after failed Phase 2, err=%v", statErr)
		}
		// Original factory still loads cleanly.
		loaded, loadErr := Load(dir)
		if loadErr != nil || loaded.Layout != LayoutDirectory || len(loaded.Presets) != 2 {
			t.Fatalf("Load after Phase 2 failure = (%+v, %v)", loaded, loadErr)
		}
		// Backup contains exact originals.
		backupDir := filepath.Join(dir, MigrationBackupDir)
		for _, rel := range []string{"pipelines/default.yaml", "presets/deploy.yaml", "manifest.yaml"} {
			got, readErr := os.ReadFile(filepath.Join(backupDir, filepath.FromSlash(rel)))
			if readErr != nil || string(got) != files[rel] {
				t.Fatalf("backup %s = (%q, %v)", rel, got, readErr)
			}
		}
	})

	t.Run("interrupted mid-delete fails closed and restores all originals from backup", func(t *testing.T) {
		dir, files := makeDir(t)
		_, err := migrateWithHooks(dir, MigrateOptions{Apply: true}, migrateHooks{
			beforeRemoveSource: func(index int, _ string) error {
				if index == 1 {
					return errors.New("simulated crash mid-delete")
				}
				return nil
			},
		})
		if err == nil || !strings.Contains(err.Error(), "migration interrupted") || !strings.Contains(err.Error(), "To restore the original directory layout") {
			t.Fatalf("err = %v, want interrupted recovery guidance", err)
		}

		// Runtime loader MUST fail closed on the partial mixed state.
		if _, loadErr := Load(dir); loadErr == nil || !strings.Contains(loadErr.Error(), "cannot mix factory.yaml") {
			t.Fatalf("Load on interrupted state = %v, want fail-closed mixed layout error", loadErr)
		}

		// Re-running Migrate detects the interrupted migration and prints restore commands.
		_, retryErr := Migrate(dir, MigrateOptions{Apply: false})
		if retryErr == nil || !strings.Contains(retryErr.Error(), "previous migration appears interrupted") || !strings.Contains(retryErr.Error(), MigrationBackupDir) {
			t.Fatalf("retry Migrate err = %v, want interrupted detection", retryErr)
		}

		// Executing restore commands from backup recovers every original file byte-for-byte.
		backupDir := filepath.Join(dir, MigrationBackupDir)
		restoreCmds := formatRestoreCommands(dir, backupDir, true, true, true)
		runShellCommands(t, restoreCmds)

		if _, statErr := os.Stat(filepath.Join(dir, FactoryFileName)); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("factory.yaml still present after restore: %v", statErr)
		}
		for _, rel := range []string{"pipelines/default.yaml", "presets/deploy.yaml", "manifest.yaml"} {
			got, readErr := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
			if readErr != nil || string(got) != files[rel] {
				t.Fatalf("restored %s = (%q, %v), want %q", rel, got, readErr, files[rel])
			}
		}
		loaded, loadErr := Load(dir)
		if loadErr != nil || loaded.Layout != LayoutDirectory || len(loaded.Presets) != 2 {
			t.Fatalf("Load after restore = (%+v, %v)", loaded, loadErr)
		}
	})

	t.Run("interrupted before manifest update is detected on retry and leaves originals recoverable", func(t *testing.T) {
		dir, files := makeDir(t)
		_, err := migrateWithHooks(dir, MigrateOptions{Apply: true}, migrateHooks{
			beforeManifestWrite: func(string) error { return errors.New("simulated manifest error") },
		})
		if err == nil || !strings.Contains(err.Error(), "migration interrupted") || !strings.Contains(err.Error(), "manifest.yaml") {
			t.Fatalf("err = %v, want manifest interruption guidance", err)
		}
		// Re-running Migrate must detect the interrupted manifest update rather than reporting AlreadyConsolidated.
		_, retryErr := Migrate(dir, MigrateOptions{Apply: false})
		if retryErr == nil || !strings.Contains(retryErr.Error(), "previous migration appears interrupted before manifest.yaml was updated") {
			t.Fatalf("retry Migrate err = %v, want interrupted manifest detection", retryErr)
		}
		backupDir := filepath.Join(dir, MigrationBackupDir)
		runShellCommands(t, formatRestoreCommands(dir, backupDir, true, true, true))
		for _, rel := range []string{"pipelines/default.yaml", "presets/deploy.yaml", "manifest.yaml"} {
			got, readErr := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
			if readErr != nil || string(got) != files[rel] {
				t.Fatalf("restored %s = (%q, %v)", rel, got, readErr)
			}
		}
	})
}

func TestMigrateUpgradeTrackingAcrossAllManifestStates(t *testing.T) {
	shippedV1Factory := `# Every pipeline in this factory lives in this file.
schema_version: "1"

pipelines:
  default:
    description: Shipped v1 default.
    steps:
      - name: work
        run: echo v1
`
	shippedV2Factory := `# Every pipeline in this factory lives in this file.
schema_version: "1"

pipelines:
  default:
    description: Shipped v2 default.
    steps:
      - name: work
        run: echo v2
`
	shippedV1 := fstest.MapFS{
		"factory.yaml":     {Data: []byte(shippedV1Factory)},
		"scripts/check.sh": {Data: []byte("#!/bin/sh\necho check\n")},
	}
	shippedV2 := fstest.MapFS{
		"factory.yaml":     {Data: []byte(shippedV2Factory)},
		"scripts/check.sh": {Data: []byte("#!/bin/sh\necho check\n")},
	}

	derivedV1, ok, err := extractDirectoryDefaultPipeline([]byte(shippedV1Factory))
	if err != nil || !ok {
		t.Fatalf("extractDirectoryDefaultPipeline(v1) = (%v, %v)", ok, err)
	}

	t.Run("untouched current starter stays FileCurrent and auto-upgrades on v2", func(t *testing.T) {
		for _, subdir := range []string{"pipelines", "presets"} {
			t.Run(subdir, func(t *testing.T) {
				rel := subdir + "/default.yaml"
				dir := writeFiles(t, map[string]string{
					rel:                string(derivedV1),
					"scripts/check.sh": "#!/bin/sh\necho check\n",
				})
				if err := WriteManifest(dir, Manifest{Files: map[string]string{
					rel:                HashBytes(derivedV1),
					"scripts/check.sh": HashBytes([]byte("#!/bin/sh\necho check\n")),
				}}); err != nil {
					t.Fatal(err)
				}

				res, err := Migrate(dir, MigrateOptions{Apply: true, Shipped: shippedV1})
				if err != nil {
					t.Fatalf("Migrate = %v", err)
				}
				if !bytes.Equal(res.ProposedYAML, []byte(shippedV1Factory)) {
					t.Fatalf("expected exact shipped factory.yaml for untouched starter:\n%s", res.ProposedYAML)
				}

				updatesV1, err := CheckAgainst(dir, shippedV1)
				if err != nil || len(updatesV1) != 0 {
					t.Fatalf("CheckAgainst(v1) = (%+v, %v), want none", updatesV1, err)
				}
				updatesV2, err := CheckAgainst(dir, shippedV2)
				if err != nil || !slices.Equal(updatesV2, []FileUpdate{{Path: FactoryFileName, Status: FileOutdated}}) {
					t.Fatalf("CheckAgainst(v2) = (%+v, %v), want factory.yaml outdated", updatesV2, err)
				}
				upRes, err := UpgradeAgainst(dir, shippedV2, false)
				if err != nil || len(upRes.Entries) != 1 || upRes.Entries[0].Action != ActionUpdated {
					t.Fatalf("UpgradeAgainst(v2) = (%+v, %v), want updated", upRes, err)
				}
				if got, _ := os.ReadFile(filepath.Join(dir, FactoryFileName)); string(got) != shippedV2Factory {
					t.Fatalf("upgraded factory.yaml = %q, want v2", got)
				}
			})
		}
	})

	t.Run("current starter plus custom pipeline stays FileCustomized on v1 and FileEdited on v2", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"pipelines/default.yaml": string(derivedV1),
			"pipelines/custom.yaml":  "description: Team custom.\nsteps:\n  - name: work\n    run: echo custom\n",
			"scripts/check.sh":       "#!/bin/sh\necho check\n",
		})
		if err := WriteManifest(dir, Manifest{Files: map[string]string{
			"pipelines/default.yaml": HashBytes(derivedV1),
			"scripts/check.sh":       HashBytes([]byte("#!/bin/sh\necho check\n")),
		}}); err != nil {
			t.Fatal(err)
		}

		if _, err := Migrate(dir, MigrateOptions{Apply: true, Shipped: shippedV1}); err != nil {
			t.Fatalf("Migrate = %v", err)
		}
		if updates, err := CheckAgainst(dir, shippedV1); err != nil || len(updates) != 0 {
			t.Fatalf("CheckAgainst(v1) = (%+v, %v), want none (FileCustomized)", updates, err)
		}
		// Forced upgrade on v1 must NOT overwrite customized factory.yaml.
		if upRes, err := UpgradeAgainst(dir, shippedV1, true); err != nil || len(upRes.Entries) != 0 {
			t.Fatalf("UpgradeAgainst(v1, force=true) = (%+v, %v), want no-op", upRes, err)
		}
		// On v2, Check reports FileEdited and safe upgrade skips with a diff, preserving custom pipeline.
		updatesV2, err := CheckAgainst(dir, shippedV2)
		if err != nil || !slices.Equal(updatesV2, []FileUpdate{{Path: FactoryFileName, Status: FileEdited}}) {
			t.Fatalf("CheckAgainst(v2) = (%+v, %v), want factory.yaml edited", updatesV2, err)
		}
		upV2, err := UpgradeAgainst(dir, shippedV2, false)
		if err != nil || len(upV2.Entries) != 1 || upV2.Entries[0].Action != ActionSkipped || upV2.Entries[0].Diff == "" {
			t.Fatalf("UpgradeAgainst(v2) = (%+v, %v), want skipped with diff", upV2, err)
		}
		loaded, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := loaded.Pipeline("custom"); !ok {
			t.Fatal("custom pipeline was lost")
		}
	})

	t.Run("sole outdated default stays FileOutdated and auto-upgrades", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"presets/default.yaml": string(derivedV1),
			"scripts/check.sh":     "#!/bin/sh\necho check\n",
		})
		if err := WriteManifest(dir, Manifest{Files: map[string]string{
			"presets/default.yaml": HashBytes(derivedV1),
			"scripts/check.sh":     HashBytes([]byte("#!/bin/sh\necho check\n")),
		}}); err != nil {
			t.Fatal(err)
		}

		// Migrate while binary already ships v2: preserves v1 behavior AND tracks as FileOutdated.
		if _, err := Migrate(dir, MigrateOptions{Apply: true, Shipped: shippedV2}); err != nil {
			t.Fatalf("Migrate = %v", err)
		}
		loaded, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if def, _ := loaded.Pipeline("default"); def.Steps[0].Run != "echo v1" {
			t.Fatalf("migration silently upgraded default pipeline: %+v", def)
		}
		updates, err := CheckAgainst(dir, shippedV2)
		if err != nil || !slices.Equal(updates, []FileUpdate{{Path: FactoryFileName, Status: FileOutdated}}) {
			t.Fatalf("CheckAgainst(v2) = (%+v, %v), want FileOutdated", updates, err)
		}
		upRes, err := UpgradeAgainst(dir, shippedV2, false)
		if err != nil || len(upRes.Entries) != 1 || upRes.Entries[0].Action != ActionUpdated {
			t.Fatalf("UpgradeAgainst(v2) = (%+v, %v), want updated", upRes, err)
		}
	})

	t.Run("outdated default plus custom pipeline becomes FileEdited so upgrade never wipes custom", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"pipelines/default.yaml": string(derivedV1),
			"pipelines/custom.yaml":  "description: Keep me.\nsteps:\n  - name: keep\n    run: echo keep\n",
			"scripts/check.sh":       "#!/bin/sh\necho check\n",
		})
		if err := WriteManifest(dir, Manifest{Files: map[string]string{
			"pipelines/default.yaml": HashBytes(derivedV1),
			"scripts/check.sh":       HashBytes([]byte("#!/bin/sh\necho check\n")),
		}}); err != nil {
			t.Fatal(err)
		}

		if _, err := Migrate(dir, MigrateOptions{Apply: true, Shipped: shippedV2}); err != nil {
			t.Fatalf("Migrate = %v", err)
		}
		updates, err := CheckAgainst(dir, shippedV2)
		if err != nil || !slices.Equal(updates, []FileUpdate{{Path: FactoryFileName, Status: FileEdited}}) {
			t.Fatalf("CheckAgainst(v2) = (%+v, %v), want FileEdited", updates, err)
		}
		upRes, err := UpgradeAgainst(dir, shippedV2, false)
		if err != nil || len(upRes.Entries) != 1 || upRes.Entries[0].Action != ActionSkipped {
			t.Fatalf("UpgradeAgainst(v2) = (%+v, %v), want skipped", upRes, err)
		}
		loaded, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := loaded.Pipeline("custom"); !ok {
			t.Fatal("custom pipeline was lost on upgrade")
		}
	})

	t.Run("edited default against older manifest stays FileEdited", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"pipelines/default.yaml": "description: Team edited default.\nsteps:\n  - name: work\n    run: echo custom-edit\n",
			"scripts/check.sh":       "#!/bin/sh\necho check\n",
		})
		if err := WriteManifest(dir, Manifest{Files: map[string]string{
			"pipelines/default.yaml": HashBytes(derivedV1),
			"scripts/check.sh":       HashBytes([]byte("#!/bin/sh\necho check\n")),
		}}); err != nil {
			t.Fatal(err)
		}
		if _, err := Migrate(dir, MigrateOptions{Apply: true, Shipped: shippedV2}); err != nil {
			t.Fatalf("Migrate = %v", err)
		}
		updates, err := CheckAgainst(dir, shippedV2)
		if err != nil || !slices.Equal(updates, []FileUpdate{{Path: FactoryFileName, Status: FileEdited}}) {
			t.Fatalf("CheckAgainst(v2) = (%+v, %v), want FileEdited", updates, err)
		}
		upRes, err := UpgradeAgainst(dir, shippedV2, false)
		if err != nil || len(upRes.Entries) != 1 || upRes.Entries[0].Action != ActionSkipped || upRes.Entries[0].Diff == "" {
			t.Fatalf("UpgradeAgainst(v2) = (%+v, %v), want skipped with diff", upRes, err)
		}
	})

	t.Run("stale factory.yaml manifest entry is cleared so edited default stays FileEdited", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"pipelines/default.yaml": "description: Team edited default.\nsteps:\n  - name: work\n    run: echo custom-edit\n",
			"scripts/check.sh":       "#!/bin/sh\necho check\n",
		})
		if err := WriteManifest(dir, Manifest{Files: map[string]string{
			FactoryFileName:          HashBytes([]byte(shippedV2Factory)),
			"pipelines/default.yaml": HashBytes(derivedV1),
			"scripts/check.sh":       HashBytes([]byte("#!/bin/sh\necho check\n")),
		}}); err != nil {
			t.Fatal(err)
		}
		res, err := Migrate(dir, MigrateOptions{Apply: true, Shipped: shippedV2})
		if err != nil {
			t.Fatalf("Migrate = %v", err)
		}
		if !res.ManifestUpdated || res.ManifestFactoryTracked {
			t.Fatalf("manifest flags = (Updated:%v, Tracked:%v), want (true, false)", res.ManifestUpdated, res.ManifestFactoryTracked)
		}
		if !slices.Contains(res.ManifestRemovedKeys, FactoryFileName) {
			t.Fatalf("ManifestRemovedKeys = %v, want %s included", res.ManifestRemovedKeys, FactoryFileName)
		}
		updates, err := CheckAgainst(dir, shippedV2)
		if err != nil || !slices.Equal(updates, []FileUpdate{{Path: FactoryFileName, Status: FileEdited}}) {
			t.Fatalf("CheckAgainst(v2) = (%+v, %v), want FileEdited (not hidden as FileCustomized)", updates, err)
		}
	})

	t.Run("custom-only factory without default stays FileCustomized with no warning", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"pipelines/custom.yaml": "description: Custom only.\nsteps:\n  - name: work\n    run: true\n",
			"scripts/check.sh":      "#!/bin/sh\necho check\n",
		})
		if err := WriteManifest(dir, Manifest{Files: map[string]string{
			"scripts/check.sh": HashBytes([]byte("#!/bin/sh\necho check\n")),
		}}); err != nil {
			t.Fatal(err)
		}
		if _, err := Migrate(dir, MigrateOptions{Apply: true, Shipped: shippedV1}); err != nil {
			t.Fatalf("Migrate = %v", err)
		}
		if updates, err := CheckAgainst(dir, shippedV1); err != nil || len(updates) != 0 {
			t.Fatalf("CheckAgainst(v1) = (%+v, %v), want none", updates, err)
		}
	})

	t.Run("factory without manifest does not create one", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"pipelines/custom.yaml": "description: Custom.\nsteps:\n  - name: work\n    run: true\n",
		})
		res, err := Migrate(dir, MigrateOptions{Apply: true, Shipped: shippedV1})
		if err != nil {
			t.Fatalf("Migrate = %v", err)
		}
		if res.ManifestExisted || res.ManifestUpdated {
			t.Fatalf("manifest flags = (%v, %v), want (false, false)", res.ManifestExisted, res.ManifestUpdated)
		}
		if _, err := os.Stat(filepath.Join(dir, ManifestName)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("unexpected manifest.yaml created: %v", err)
		}
	})
}

func TestMigrateRestorationForOlderBinary(t *testing.T) {
	shippedFactory, err := fs.ReadFile(Shipped(), FactoryFileName)
	if err != nil {
		t.Fatal(err)
	}
	derivedDefault, ok, err := extractDirectoryDefaultPipeline(shippedFactory)
	if err != nil || !ok {
		t.Fatalf("extractDirectoryDefaultPipeline = (%v, %v)", ok, err)
	}

	// Build a realistic directory-layout factory (with spaces in path to test shell quoting too).
	root := filepath.Join(t.TempDir(), "my team factory")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	// Populate shipped agents/prompts/scripts so Check() is clean.
	shippedFiles, err := readShippedFiles(Shipped())
	if err != nil {
		t.Fatal(err)
	}
	manifest := Manifest{Files: map[string]string{}}
	for rel, body := range shippedFiles {
		if rel == FactoryFileName {
			continue
		}
		target := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			t.Fatal(err)
		}
		mode := fs.FileMode(0o600)
		if strings.HasPrefix(rel, "scripts/") {
			mode = 0o700
		}
		if err := os.WriteFile(target, body, mode); err != nil {
			t.Fatal(err)
		}
		manifest.Files[rel] = HashBytes(body)
	}
	originals := map[string]string{
		"pipelines/default.yaml": string(derivedDefault),
		"pipelines/review.yaml":  "description: Review pipeline.\nextends: default\nharness: codex\n",
		"pipelines/README.md":    "Notes.\n",
		"presets/legacy.yaml":    "description: Legacy preset.\nextends: default\n",
	}
	for rel, body := range originals {
		target := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	manifest.Files["pipelines/default.yaml"] = HashBytes(derivedDefault)
	if err := WriteManifest(root, manifest); err != nil {
		t.Fatal(err)
	}
	origManifestBytes, err := os.ReadFile(filepath.Join(root, ManifestName))
	if err != nil {
		t.Fatal(err)
	}

	preLoaded, err := Load(root)
	if err != nil {
		t.Fatalf("Load(pre) = %v", err)
	}
	preUpdates, err := Check(root)
	if err != nil || len(preUpdates) != 0 {
		t.Fatalf("Check(pre) = (%+v, %v), want none", preUpdates, err)
	}

	// Apply migration.
	res, err := Migrate(root, MigrateOptions{Apply: true})
	if err != nil {
		t.Fatalf("Migrate(apply) = %v", err)
	}

	// Simulate an older binary that cannot read factory.yaml (only reads pipelines/ and presets/).
	if _, err := loadAsOlderBinary(root); err == nil {
		t.Fatal("older binary unexpectedly succeeded on consolidated factory without restoration")
	}

	// Restore using the exact shell commands reported by Migrate.
	runShellCommands(t, res.RestoreCommands)

	// Verify factory.yaml is removed and all originals + manifest are restored byte-for-byte.
	if _, err := os.Stat(filepath.Join(root, FactoryFileName)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("factory.yaml still exists after restore: %v", err)
	}
	for rel, want := range originals {
		got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil || string(got) != want {
			t.Fatalf("restored %s = (%q, %v), want %q", rel, got, err, want)
		}
	}
	gotManifestBytes, err := os.ReadFile(filepath.Join(root, ManifestName))
	if err != nil || !bytes.Equal(gotManifestBytes, origManifestBytes) {
		t.Fatalf("restored manifest.yaml mismatch: err=%v", err)
	}

	// Both the current binary and the simulated older binary load the restored factory cleanly.
	postRestoreLoaded, err := Load(root)
	if err != nil {
		t.Fatalf("Load(restored) = %v", err)
	}
	if postRestoreLoaded.Layout != LayoutDirectory {
		t.Fatalf("restored layout = %v, want LayoutDirectory", postRestoreLoaded.Layout)
	}
	if err := compareFactoriesEquivalent(preLoaded, postRestoreLoaded); err != nil {
		t.Fatalf("restored factory differs from pre-migration: %v", err)
	}
	if updates, err := Check(root); err != nil || len(updates) != 0 {
		t.Fatalf("Check(restored) = (%+v, %v), want none", updates, err)
	}
	olderPresets, err := loadAsOlderBinary(root)
	if err != nil {
		t.Fatalf("older binary failed to load restored factory: %v", err)
	}
	if !reflect.DeepEqual(olderPresets, preLoaded.Presets) {
		t.Fatalf("older binary resolved presets differ from pre-migration")
	}

	// Leading-dash relative factory path also restores cleanly via "--" operand separator.
	t.Run("leading-dash relative factory path restores cleanly", func(t *testing.T) {
		parent := t.TempDir()
		relFactory := "-team-factory"
		absFactory := filepath.Join(parent, relFactory)
		if err := os.MkdirAll(filepath.Join(absFactory, "pipelines"), 0o700); err != nil {
			t.Fatal(err)
		}
		wantBody := "description: Dash path.\nsteps:\n  - name: work\n    run: true\n"
		if err := os.WriteFile(filepath.Join(absFactory, "pipelines", "default.yaml"), []byte(wantBody), 0o600); err != nil {
			t.Fatal(err)
		}
		oldWD, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(parent); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chdir(oldWD) })

		dashRes, err := Migrate(relFactory, MigrateOptions{Apply: true})
		if err != nil {
			t.Fatalf("Migrate(%q) = %v", relFactory, err)
		}
		runShellCommands(t, dashRes.RestoreCommands)
		if got, err := os.ReadFile(filepath.Join(relFactory, "pipelines", "default.yaml")); err != nil || string(got) != wantBody {
			t.Fatalf("restored %s/pipelines/default.yaml = (%q, %v)", relFactory, got, err)
		}
	})
}

// loadAsOlderBinary simulates a pre-factory.yaml Machinist binary that reads
// only pipelines/*.yaml and presets/*.yaml and fails if factory.yaml is present
// or no directory pipelines exist.
func loadAsOlderBinary(directory string) (map[string]Preset, error) {
	if _, err := os.Stat(filepath.Join(directory, FactoryFileName)); err == nil {
		return nil, errors.New("older binary does not support factory.yaml")
	}
	loadedAgents, err := Load(directory)
	if err != nil {
		return nil, err
	}
	raw := map[string]rawPreset{}
	for _, subdir := range []string{"pipelines", "presets"} {
		if err := eachFile(filepath.Join(directory, subdir), "*.yaml", func(name, body string) error {
			preset, err := parsePreset(name, body, loadedAgents.Agents)
			if err != nil {
				return err
			}
			raw[name] = preset
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if len(raw) == 0 {
		return nil, errors.New("older binary found no pipelines in pipelines/ or presets/")
	}
	return resolvePresets(raw)
}

func TestMigrateValidatesExistingScorersBeforeApply(t *testing.T) {
	t.Run("invalid scorer fails before modifying files", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"pipelines/default.yaml": "description: Run work.\nsteps:\n  - name: work\n    run: true\n",
			"scorers/broken.md":      "not valid scorer front matter\n",
		})
		before := snapshotTree(t, dir)

		for _, apply := range []bool{false, true} {
			if _, err := Migrate(dir, MigrateOptions{Apply: apply}); err == nil || !strings.Contains(err.Error(), "must start with --- YAML front matter") {
				t.Fatalf("Migrate(Apply=%v) = %v, want scorer front matter error", apply, err)
			}
			assertTreeUnchanged(t, dir, before)
		}
	})

	t.Run("valid scorer is loaded and verified on preview and apply", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{
			"pipelines/default.yaml": "description: Run work.\nsteps:\n  - name: work\n    run: true\n",
			"scorers/quality.md": `---
name: Change quality
harness: claude
sampling_rate: 25
passing_score: 70
labels:
  - value: fail
    score: 0
  - value: pass
    score: 100
---
Evaluate whether the merged change meets the request.
`,
		})
		before := snapshotTree(t, dir)

		preview, err := Migrate(dir, MigrateOptions{Apply: false})
		if err != nil {
			t.Fatalf("Migrate preview: %v", err)
		}
		assertTreeUnchanged(t, dir, before)
		if _, ok := preview.Loaded.Scorers["quality"]; !ok {
			t.Fatalf("preview.Loaded.Scorers = %v, want quality scorer", preview.Loaded.Scorers)
		}

		applied, err := Migrate(dir, MigrateOptions{Apply: true})
		if err != nil {
			t.Fatalf("Migrate apply: %v", err)
		}
		if _, ok := applied.Loaded.Scorers["quality"]; !ok {
			t.Fatalf("applied.Loaded.Scorers = %v, want quality scorer", applied.Loaded.Scorers)
		}
	})
}

func runShellCommands(t *testing.T, cmds []string) {
	t.Helper()
	script := strings.Join(cmds, "\n")
	cmd := exec.Command("sh", "-e", "-c", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("restore shell script failed: %v\nscript:\n%s\noutput:\n%s", err, script, out)
	}
}

func TestMigratePreservesAgentDefaultsInvariants(t *testing.T) {
	t.Run("does not inject agent_defaults from shipped factory.yaml", func(t *testing.T) {
		shippedWithDefaults := `schema_version: "1"
agent_defaults:
  harness: claude
  model: sonnet
pipelines:
  default:
    description: Starter default.
    steps:
      - name: work
        agent: coder
`
		shippedFS := fstest.MapFS{
			FactoryFileName: &fstest.MapFile{Data: []byte(shippedWithDefaults)},
		}
		derivedDefault, ok, err := extractDirectoryDefaultPipeline([]byte(shippedWithDefaults))
		if err != nil || !ok {
			t.Fatalf("extractDirectoryDefaultPipeline = (ok=%v, err=%v)", ok, err)
		}

		root := writeFiles(t, map[string]string{
			"agents/coder.md":        "---\nharness: claude\n---\nCode.\n",
			"pipelines/default.yaml": string(derivedDefault),
		})
		res, err := Migrate(root, MigrateOptions{Apply: true, Shipped: shippedFS})
		if err != nil {
			t.Fatalf("Migrate = %v", err)
		}
		if res.Loaded.AgentDefaults != (harness.AgentDefaults{}) {
			t.Fatalf("migrated AgentDefaults = %+v, want empty", res.Loaded.AgentDefaults)
		}
		if got := res.Loaded.Agents["coder"]; got.Harness != "claude" || got.Model != "" {
			t.Fatalf("migrated coder agent = %+v, want claude with empty model", got)
		}
		if strings.Contains(string(res.ProposedYAML), "agent_defaults") {
			t.Fatalf("generated factory.yaml unexpectedly contains agent_defaults:\n%s", res.ProposedYAML)
		}
	})

	t.Run("already consolidated factory with agent_defaults validates cleanly", func(t *testing.T) {
		root := writeFiles(t, map[string]string{
			FactoryFileName: `schema_version: "1"
agent_defaults:
  harness: codex
  model: gpt-5-codex
pipelines:
  default:
    description: Uses agent defaults.
    steps:
      - name: work
        agent: coder
`,
			"agents/coder.md": "Write code.\n",
		})
		res, err := Migrate(root, MigrateOptions{})
		if err != nil {
			t.Fatalf("Migrate = %v", err)
		}
		if !res.AlreadyConsolidated {
			t.Fatalf("AlreadyConsolidated = false, want true")
		}
		wantDefaults := harness.AgentDefaults{Harness: "codex", Model: "gpt-5-codex"}
		if res.Loaded.AgentDefaults != wantDefaults {
			t.Fatalf("AgentDefaults = %+v, want %+v", res.Loaded.AgentDefaults, wantDefaults)
		}
		if got := res.Loaded.Agents["coder"]; got.Harness != "codex" || got.Model != "gpt-5-codex" {
			t.Fatalf("coder agent = %+v, want codex/gpt-5-codex", got)
		}
	})
}
