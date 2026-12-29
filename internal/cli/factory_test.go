package cli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	machinistexamples "github.com/owainlewis/machinist/examples"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/fakegh"
)

func TestInitWritesFactoryManifestAndFactoryIsCurrent(t *testing.T) {
	directory := inTempDirectory(t)
	var stdout, stderr bytes.Buffer
	if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 0 {
		t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
	}
	factoryDir := filepath.Join(directory, "factory")
	info, err := os.Stat(filepath.Join(factoryDir, factory.ManifestName))
	if err != nil {
		t.Fatalf("manifest missing: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("manifest mode = %o, want 600", info.Mode().Perm())
	}
	updates, err := factory.Check(factoryDir)
	if err != nil || len(updates) != 0 {
		t.Fatalf("updates = %+v, err = %v", updates, err)
	}
}

func TestStartWarnsAboutOutdatedFactoryFilesAndNamesUpgradeCommand(t *testing.T) {
	fakegh.Install(t, "machinist-bot")
	directory := inTempDirectory(t)
	if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "test"); exitCode != 0 {
		t.Fatalf("init exit code = %d", exitCode)
	}
	writeConfigFile(t, directory, "config.yaml", "server:\n  listen: 127.0.0.1:0\n  database: .machinist/tickets.db\n  factory: factory\n\ngithub:\n  handle: machinist-bot\n")

	// Freshly initialized factory emits no factory warning.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	freshStderr := &cancelOnListen{cancel: cancel}
	if exitCode := Execute(ctx, []string{"start"}, strings.NewReader(""), &bytes.Buffer{}, freshStderr, "test"); exitCode != 0 {
		t.Fatalf("fresh start exit = %d, stderr = %q", exitCode, freshStderr.body.String())
	}
	if strings.Contains(freshStderr.body.String(), "factory file") {
		t.Fatalf("unexpected factory warning on fresh install: %q", freshStderr.body.String())
	}

	// Simulate an older shipped version: unedited publish.sh, edited publish.md, missing revise.sh.
	factoryDir := filepath.Join(directory, "factory")
	manifest, _, err := factory.LoadManifest(factoryDir)
	if err != nil {
		t.Fatal(err)
	}
	oldScript := []byte("#!/bin/sh\necho old publish\n")
	if err := os.WriteFile(filepath.Join(factoryDir, "scripts", "publish.sh"), oldScript, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest.Files["scripts/publish.sh"] = factory.HashBytes(oldScript)

	if err := os.WriteFile(filepath.Join(factoryDir, "agents", "publish.md"), []byte("---\nharness: claude\n---\nTeam custom publish.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest.Files["agents/publish.md"] = factory.HashBytes([]byte("---\nharness: claude\n---\nOlder shipped publish.\n"))

	if err := os.Remove(filepath.Join(factoryDir, "scripts", "revise.sh")); err != nil {
		t.Fatal(err)
	}
	if err := factory.WriteManifest(factoryDir, manifest); err != nil {
		t.Fatal(err)
	}

	ctx2, cancel2 := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel2()
	staleStderr := &cancelOnListen{cancel: cancel2}
	if exitCode := Execute(ctx2, []string{"start"}, strings.NewReader(""), &bytes.Buffer{}, staleStderr, "test"); exitCode != 0 {
		t.Fatalf("stale start exit = %d, stderr = %q", exitCode, staleStderr.body.String())
	}
	output := staleStderr.body.String()
	for _, want := range []string{
		"machinist: warning:",
		"agents/publish.md (edited)",
		"scripts/publish.sh",
		"scripts/revise.sh (missing)",
		"machinist factory upgrade",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("start stderr missing %q:\n%s", want, output)
		}
	}
}

func TestFactoryUpgradeCLIHandlesUneditedEditedMissingAndForce(t *testing.T) {
	directory := inTempDirectory(t)
	if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "test"); exitCode != 0 {
		t.Fatalf("init exit code = %d", exitCode)
	}

	factoryDir := filepath.Join(directory, "factory")
	manifest, _, err := factory.LoadManifest(factoryDir)
	if err != nil {
		t.Fatal(err)
	}
	// 1. Unedited older shipped file.
	oldScript := []byte("#!/bin/sh\necho old publish\n")
	if err := os.WriteFile(filepath.Join(factoryDir, "scripts", "publish.sh"), oldScript, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest.Files["scripts/publish.sh"] = factory.HashBytes(oldScript)

	// 2. Edited file based on an older shipped version.
	editedPublish := "---\nharness: claude\n---\nTeam custom publish prompt.\n"
	if err := os.WriteFile(filepath.Join(factoryDir, "agents", "publish.md"), []byte(editedPublish), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest.Files["agents/publish.md"] = factory.HashBytes([]byte("---\nharness: claude\n---\nOlder shipped publish.\n"))

	// 3. Customized file based on the current shipped version (must stay untouched even with --force).
	customizedReview := "---\nharness: codex\n---\nTeam custom review prompt.\n"
	if err := os.WriteFile(filepath.Join(factoryDir, "agents", "review.md"), []byte(customizedReview), 0o600); err != nil {
		t.Fatal(err)
	}

	// 4. Missing shipped file.
	if err := os.Remove(filepath.Join(factoryDir, "scripts", "revise.sh")); err != nil {
		t.Fatal(err)
	}
	if err := factory.WriteManifest(factoryDir, manifest); err != nil {
		t.Fatal(err)
	}

	// Run upgrade without --force.
	var stdout, stderr bytes.Buffer
	if exitCode := Execute(t.Context(), []string{"factory", "upgrade"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 0 {
		t.Fatalf("upgrade exit = %d, stderr = %q", exitCode, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{
		"updated scripts/publish.sh",
		"created scripts/revise.sh",
		"skipped agents/publish.md",
		"--- agents/publish.md (installed)",
		"+++ agents/publish.md (shipped)",
		"-Team custom publish prompt.",
		"--force",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("upgrade output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "agents/review.md") {
		t.Fatalf("upgrade should not touch customized current file:\n%s", out)
	}

	// Verify unedited and missing files match shipped, and edited file was NOT overwritten.
	wantPublishScript, _ := machinistexamples.Files.ReadFile("factory/scripts/publish.sh")
	wantReviseScript, _ := machinistexamples.Files.ReadFile("factory/scripts/revise.sh")
	wantPublishAgent, _ := machinistexamples.Files.ReadFile("factory/agents/publish.md")

	if got, _ := os.ReadFile(filepath.Join(factoryDir, "scripts", "publish.sh")); !bytes.Equal(got, wantPublishScript) {
		t.Fatalf("scripts/publish.sh was not updated")
	}
	if info, err := os.Stat(filepath.Join(factoryDir, "scripts", "publish.sh")); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("scripts/publish.sh mode = %v, err = %v", info, err)
	}
	if got, _ := os.ReadFile(filepath.Join(factoryDir, "scripts", "revise.sh")); !bytes.Equal(got, wantReviseScript) {
		t.Fatalf("scripts/revise.sh was not created")
	}
	if info, err := os.Stat(filepath.Join(factoryDir, "scripts", "revise.sh")); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("scripts/revise.sh mode = %v, err = %v", info, err)
	}
	if got, _ := os.ReadFile(filepath.Join(factoryDir, "agents", "publish.md")); string(got) != editedPublish {
		t.Fatalf("agents/publish.md was overwritten without --force: %q", got)
	}

	// Run upgrade with --force.
	stdout.Reset()
	stderr.Reset()
	if exitCode := Execute(t.Context(), []string{"factory", "upgrade", "--force"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 0 {
		t.Fatalf("forced upgrade exit = %d, stderr = %q", exitCode, stderr.String())
	}
	if !strings.Contains(stdout.String(), "updated agents/publish.md") {
		t.Fatalf("forced upgrade output = %q", stdout.String())
	}
	if got, _ := os.ReadFile(filepath.Join(factoryDir, "agents", "publish.md")); !bytes.Equal(got, wantPublishAgent) {
		t.Fatalf("agents/publish.md was not overwritten with --force")
	}
	if got, _ := os.ReadFile(filepath.Join(factoryDir, "agents", "review.md")); string(got) != customizedReview {
		t.Fatalf("customized agents/review.md was overwritten by --force: %q", got)
	}

	// Third run reports up to date.
	stdout.Reset()
	stderr.Reset()
	if exitCode := Execute(t.Context(), []string{"factory", "upgrade"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 0 {
		t.Fatalf("third upgrade exit = %d, stderr = %q", exitCode, stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != "factory is up to date" {
		t.Fatalf("third upgrade output = %q", stdout.String())
	}
}

func TestInitAndUpgradePreserveDirectoryLayouts(t *testing.T) {
	for _, dirName := range []string{"pipelines", "presets"} {
		otherDir := "presets"
		if dirName == "presets" {
			otherDir = "pipelines"
		}
		relPath := dirName + "/default.yaml"

		t.Run(dirName, func(t *testing.T) {
			directory := inTempDirectory(t)
			if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "test"); exitCode != 0 {
				t.Fatalf("init exit code = %d", exitCode)
			}

			// Set up an existing directory-layout factory with an older unedited default.yaml.
			factoryDir := filepath.Join(directory, "factory")
			oldDefault := []byte("description: Older shipped default.\nsteps:\n  - name: work\n    run: echo old\n")
			if err := os.Remove(filepath.Join(factoryDir, factory.FactoryFileName)); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(factoryDir, dirName), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(factoryDir, filepath.FromSlash(relPath)), oldDefault, 0o600); err != nil {
				t.Fatal(err)
			}
			manifest, _, err := factory.LoadManifest(factoryDir)
			if err != nil {
				t.Fatal(err)
			}
			delete(manifest.Files, factory.FactoryFileName)
			manifest.Files[relPath] = factory.HashBytes(oldDefault)
			if err := factory.WriteManifest(factoryDir, manifest); err != nil {
				t.Fatal(err)
			}

			// Re-running init keeps factory/<dirName>/default.yaml and does not create factory.yaml or the other directory.
			var stdout, stderr bytes.Buffer
			if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 0 {
				t.Fatalf("re-init exit = %d, stderr = %q", exitCode, stderr.String())
			}
			if !strings.Contains(stdout.String(), "kept factory/"+relPath) {
				t.Fatalf("re-init stdout missing kept factory/%s:\n%s", relPath, stdout.String())
			}
			if _, err := os.Stat(filepath.Join(factoryDir, factory.FactoryFileName)); err == nil {
				t.Fatal("re-init created competing factory/factory.yaml")
			}
			if _, err := os.Stat(filepath.Join(factoryDir, otherDir, "default.yaml")); err == nil {
				t.Fatalf("re-init created competing factory/%s/default.yaml", otherDir)
			}
			if _, err := factory.Load(factoryDir); err != nil {
				t.Fatalf("factory.Load after re-init failed: %v", err)
			}

			// Running factory upgrade updates <dirName>/default.yaml in place without creating factory.yaml or the other directory.
			stdout.Reset()
			stderr.Reset()
			if exitCode := Execute(t.Context(), []string{"factory", "upgrade"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 0 {
				t.Fatalf("upgrade exit = %d, stderr = %q", exitCode, stderr.String())
			}
			if !strings.Contains(stdout.String(), "updated "+relPath) {
				t.Fatalf("upgrade stdout = %q, want updated %s", stdout.String(), relPath)
			}
			if strings.Contains(stdout.String(), factory.FactoryFileName) {
				t.Fatalf("upgrade stdout unexpectedly mentioned factory.yaml:\n%s", stdout.String())
			}
			if _, err := os.Stat(filepath.Join(factoryDir, factory.FactoryFileName)); err == nil {
				t.Fatal("upgrade created competing factory/factory.yaml")
			}
			if _, err := os.Stat(filepath.Join(factoryDir, otherDir, "default.yaml")); err == nil {
				t.Fatalf("upgrade created competing factory/%s/default.yaml", otherDir)
			}
			loaded, err := factory.Load(factoryDir)
			if err != nil {
				t.Fatalf("factory.Load after upgrade failed: %v", err)
			}
			def, ok := loaded.Pipeline("default")
			if !ok || len(def.Steps) != 5 || def.Steps[4].Run != "machinist merge --without-review --require-gate" {
				t.Fatalf("upgraded %s default pipeline = %+v, ok=%v", relPath, def, ok)
			}
			updates, err := factory.Check(factoryDir)
			if err != nil || len(updates) != 0 {
				t.Fatalf("Check after upgrade = %+v, err = %v", updates, err)
			}

			// Editing on top of the current version (customized) stays untouched even with --force.
			customized := "description: Team customized default.\nsteps:\n  - name: work\n    run: echo custom\n"
			if err := os.WriteFile(filepath.Join(factoryDir, filepath.FromSlash(relPath)), []byte(customized), 0o600); err != nil {
				t.Fatal(err)
			}
			stdout.Reset()
			stderr.Reset()
			if exitCode := Execute(t.Context(), []string{"factory", "upgrade", "--force"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 0 {
				t.Fatalf("customized forced upgrade exit = %d, stderr = %q", exitCode, stderr.String())
			}
			if strings.TrimSpace(stdout.String()) != "factory is up to date" {
				t.Fatalf("customized forced upgrade stdout = %q, want factory is up to date", stdout.String())
			}
			if got, _ := os.ReadFile(filepath.Join(factoryDir, filepath.FromSlash(relPath))); string(got) != customized {
				t.Fatalf("customized %s overwritten: %q", relPath, got)
			}

			// Editing against an older manifest hash shows a diff without overwriting until --force.
			manifest, _, err = factory.LoadManifest(factoryDir)
			if err != nil {
				t.Fatal(err)
			}
			manifest.Files[relPath] = factory.HashBytes(oldDefault)
			if err := factory.WriteManifest(factoryDir, manifest); err != nil {
				t.Fatal(err)
			}
			stdout.Reset()
			stderr.Reset()
			if exitCode := Execute(t.Context(), []string{"factory", "upgrade"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 0 {
				t.Fatalf("edited upgrade exit = %d, stderr = %q", exitCode, stderr.String())
			}
			out := stdout.String()
			for _, want := range []string{
				"skipped " + relPath,
				"--- " + relPath + " (installed)",
				"+++ " + relPath + " (shipped)",
				"-    run: echo custom",
			} {
				if !strings.Contains(out, want) {
					t.Fatalf("edited upgrade stdout missing %q:\n%s", want, out)
				}
			}
			if got, _ := os.ReadFile(filepath.Join(factoryDir, filepath.FromSlash(relPath))); string(got) != customized {
				t.Fatalf("edited %s overwritten without --force: %q", relPath, got)
			}
		})

		t.Run(dirName+"/re-init restores missing sole manifest-tracked default without creating factory.yaml", func(t *testing.T) {
			for _, emptyDirPresent := range []bool{false, true} {
				caseName := "without-subdir"
				if emptyDirPresent {
					caseName = "with-empty-subdir"
				}
				t.Run(caseName, func(t *testing.T) {
					directory := inTempDirectory(t)
					if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "test"); exitCode != 0 {
						t.Fatalf("init exit code = %d", exitCode)
					}

					// Compute the exact starter default content produced by factory.Upgrade for comparison.
					upgradeRefDir := t.TempDir()
					if err := os.MkdirAll(filepath.Join(upgradeRefDir, dirName), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := factory.WriteManifest(upgradeRefDir, factory.Manifest{Files: map[string]string{
						relPath: factory.HashBytes([]byte("old default\n")),
					}}); err != nil {
						t.Fatal(err)
					}
					if _, err := factory.Upgrade(upgradeRefDir, false); err != nil {
						t.Fatalf("reference Upgrade failed: %v", err)
					}
					wantDefault, err := os.ReadFile(filepath.Join(upgradeRefDir, filepath.FromSlash(relPath)))
					if err != nil {
						t.Fatalf("read reference %s: %v", relPath, err)
					}

					// Convert to a directory-layout factory whose sole manifest-tracked default pipeline is missing.
					factoryDir := filepath.Join(directory, "factory")
					if err := os.Remove(filepath.Join(factoryDir, factory.FactoryFileName)); err != nil {
						t.Fatal(err)
					}
					if emptyDirPresent {
						if err := os.MkdirAll(filepath.Join(factoryDir, dirName), 0o700); err != nil {
							t.Fatal(err)
						}
					}
					manifest, _, err := factory.LoadManifest(factoryDir)
					if err != nil {
						t.Fatal(err)
					}
					delete(manifest.Files, factory.FactoryFileName)
					manifest.Files[relPath] = factory.HashBytes([]byte("description: Older shipped default.\nsteps:\n  - name: work\n    run: echo old\n"))
					if err := factory.WriteManifest(factoryDir, manifest); err != nil {
						t.Fatal(err)
					}

					var stdout, stderr bytes.Buffer
					if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 0 {
						t.Fatalf("re-init exit = %d, stderr = %q", exitCode, stderr.String())
					}
					out := stdout.String()
					if !strings.Contains(out, "created factory/"+relPath) {
						t.Fatalf("re-init stdout missing created factory/%s:\n%s", relPath, out)
					}
					if strings.Contains(out, "created factory/"+factory.FactoryFileName) {
						t.Fatalf("re-init unexpectedly created factory/factory.yaml:\n%s", out)
					}
					if strings.Contains(out, "created factory/"+factory.ManifestName) {
						t.Fatalf("re-init unexpectedly rewrote factory/manifest.yaml:\n%s", out)
					}
					if _, err := os.Stat(filepath.Join(factoryDir, factory.FactoryFileName)); err == nil {
						t.Fatal("re-init created competing factory/factory.yaml")
					}
					if _, err := os.Stat(filepath.Join(factoryDir, otherDir)); err == nil {
						t.Fatalf("re-init created competing factory/%s directory", otherDir)
					}
					gotDefault, err := os.ReadFile(filepath.Join(factoryDir, filepath.FromSlash(relPath)))
					if err != nil {
						t.Fatalf("restored factory/%s missing: %v", relPath, err)
					}
					if !bytes.Equal(gotDefault, wantDefault) {
						t.Fatalf("restored factory/%s = %q, want %q", relPath, gotDefault, wantDefault)
					}
					updatedManifest, exists, err := factory.LoadManifest(factoryDir)
					if err != nil || !exists {
						t.Fatalf("LoadManifest after re-init: exists=%v err=%v", exists, err)
					}
					if _, hasFactory := updatedManifest.Files[factory.FactoryFileName]; hasFactory {
						t.Fatalf("manifest unexpectedly gained %s entry: %+v", factory.FactoryFileName, updatedManifest.Files)
					}
					if _, hasOther := updatedManifest.Files[otherDir+"/default.yaml"]; hasOther {
						t.Fatalf("manifest unexpectedly gained %s/default.yaml entry: %+v", otherDir, updatedManifest.Files)
					}
					if updatedManifest.Files[relPath] == "" {
						t.Fatalf("manifest missing %s entry: %+v", relPath, updatedManifest.Files)
					}
					loaded, err := factory.Load(factoryDir)
					if err != nil {
						t.Fatalf("factory.Load after re-init failed: %v", err)
					}
					def, ok := loaded.Pipeline("default")
					if !ok || len(def.Steps) != 5 || def.Steps[4].Run != "machinist merge --without-review --require-gate" {
						t.Fatalf("restored %s default pipeline = %+v, ok=%v", relPath, def, ok)
					}
					updates, err := factory.Check(factoryDir)
					if err != nil || len(updates) != 0 {
						t.Fatalf("factory.Check after re-init = %+v, err = %v", updates, err)
					}
				})
			}
		})
	}

	t.Run("custom-only directory layout re-init creates neither factory.yaml nor default.yaml", func(t *testing.T) {
		directory := inTempDirectory(t)
		if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "test"); exitCode != 0 {
			t.Fatalf("init exit code = %d", exitCode)
		}
		factoryDir := filepath.Join(directory, "factory")
		if err := os.Remove(filepath.Join(factoryDir, factory.FactoryFileName)); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(factoryDir, "pipelines"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(factoryDir, "pipelines", "custom.yaml"), []byte("description: Custom only.\nsteps:\n  - name: work\n    run: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 0 {
			t.Fatalf("re-init exit = %d, stderr = %q", exitCode, stderr.String())
		}
		if _, err := os.Stat(filepath.Join(factoryDir, factory.FactoryFileName)); err == nil {
			t.Fatal("re-init created competing factory/factory.yaml")
		}
		if _, err := os.Stat(filepath.Join(factoryDir, "pipelines", "default.yaml")); err == nil {
			t.Fatal("re-init created unwanted factory/pipelines/default.yaml")
		}
		if strings.Contains(stdout.String(), "kept factory/pipelines/default.yaml") || strings.Contains(stdout.String(), "kept factory/presets/default.yaml") {
			t.Fatalf("re-init printed unexpected kept default line:\n%s", stdout.String())
		}
	})

	t.Run("non-regular directory default.yaml fails closed on re-init", func(t *testing.T) {
		for _, dirName := range []string{"pipelines", "presets"} {
			t.Run(dirName, func(t *testing.T) {
				directory := inTempDirectory(t)
				if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "test"); exitCode != 0 {
					t.Fatalf("init exit code = %d", exitCode)
				}
				factoryDir := filepath.Join(directory, "factory")
				if err := os.Remove(filepath.Join(factoryDir, factory.FactoryFileName)); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(factoryDir, dirName), 0o700); err != nil {
					t.Fatal(err)
				}
				target := filepath.Join(t.TempDir(), "other.yaml")
				if err := os.WriteFile(target, []byte("description: External.\nsteps:\n  - name: work\n    run: true\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, filepath.Join(factoryDir, dirName, "default.yaml")); err != nil {
					t.Fatal(err)
				}
				var stdout, stderr bytes.Buffer
				if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 2 || !strings.Contains(stderr.String(), "not a regular file") {
					t.Fatalf("re-init symlink exit=%d stderr=%q", exitCode, stderr.String())
				}
			})
		}
	})

	t.Run("mixed layout and non-regular manifest or factory.yaml fail closed on re-init", func(t *testing.T) {
		t.Run("mixed layout", func(t *testing.T) {
			directory := inTempDirectory(t)
			if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "test"); exitCode != 0 {
				t.Fatalf("init exit code = %d", exitCode)
			}
			factoryDir := filepath.Join(directory, "factory")
			writeConfigFile(t, factoryDir, "pipelines/default.yaml", "description: Extra.\nsteps:\n  - name: work\n    run: true\n")
			var stdout, stderr bytes.Buffer
			if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 2 || !strings.Contains(stderr.String(), "cannot mix factory.yaml") {
				t.Fatalf("re-init mixed exit=%d stderr=%q", exitCode, stderr.String())
			}
		})

		t.Run("non-regular manifest.yaml", func(t *testing.T) {
			directory := inTempDirectory(t)
			if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "test"); exitCode != 0 {
				t.Fatalf("init exit code = %d", exitCode)
			}
			factoryDir := filepath.Join(directory, "factory")
			if err := os.Remove(filepath.Join(factoryDir, factory.ManifestName)); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(t.TempDir(), "manifest.yaml")
			if err := os.WriteFile(target, []byte("files: {}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(factoryDir, factory.ManifestName)); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 2 || !strings.Contains(stderr.String(), "not a regular file") {
				t.Fatalf("re-init symlink manifest exit=%d stderr=%q", exitCode, stderr.String())
			}
		})

		t.Run("non-regular factory.yaml", func(t *testing.T) {
			directory := inTempDirectory(t)
			if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "test"); exitCode != 0 {
				t.Fatalf("init exit code = %d", exitCode)
			}
			factoryDir := filepath.Join(directory, "factory")
			if err := os.Remove(filepath.Join(factoryDir, factory.FactoryFileName)); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(t.TempDir(), "factory.yaml")
			if err := os.WriteFile(target, []byte("schema_version: \"1\"\npipelines:\n  default:\n    steps:\n      - name: work\n        run: true\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(factoryDir, factory.FactoryFileName)); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 2 || !strings.Contains(stderr.String(), "not a regular file") {
				t.Fatalf("re-init symlink factory.yaml exit=%d stderr=%q", exitCode, stderr.String())
			}
		})
	})
}

func TestFactoryValidateOffline(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "team")
	writeConfigFile(t, root, "pipelines/build.yaml", "description: Run checks.\nsteps:\n  - name: verify\n    run: exit 1\n")
	validate := func(want string, args ...string) {
		t.Helper()
		var out, stderr bytes.Buffer
		code := Execute(t.Context(), append([]string{"factory", "validate"}, args...), strings.NewReader(""), &out, &stderr, "test")
		if want == "" {
			if code != 0 || !strings.Contains(out.String(), root) {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), stderr.String())
			}
		} else if code == 0 || !strings.Contains(stderr.String(), want) {
			t.Fatalf("want failure containing %q, exit %d, stderr %q", want, code, stderr.String())
		}
	}
	validate("", root)
	cfg := writeConfigFile(t, dir, "config.yaml", "server:\n  factory: team\n  database: unused.db\n  default_pipeline: build\ngithub:\n  handle: bot\n")
	validate("", "--config", cfg)
	if _, err := os.Stat(filepath.Join(dir, "unused.db")); !os.IsNotExist(err) {
		t.Fatalf("unexpected database: %v", err)
	}
	validate("default_pipeline", "--config", writeConfigFile(t, dir, "other.yaml", "server:\n  factory: team\ngithub:\n  handle: bot\n"))
	validate("--config", root, "--config", cfg)
	automation := "automations/test.md"
	writeConfigFile(t, root, automation, "---\nrepo: owner/repo\npipeline: missing\n---\nTest.\n")
	validate("missing", root)
	writeConfigFile(t, root, automation, "---\nrepo: owner/repo\npipeline: build\nvars:\n  unexpected: value\n---\nTest.\n")
	validate("unexpected", root)
	writeConfigFile(t, root, automation, "---\nrepo: owner/repo\npipeline: build\n---\nTest.\n")
	validate("", root)
	validate("github.repositories", "--config", cfg)
	writeConfigFile(t, root, "agents/review.md", "---\nharness: claude\ntypo: true\n---\nReview.\n")
	validate("review", root)
	validate("typo", "--config", cfg)
}

func TestInitAndUpgradePreserveConsolidatedFactoryLayout(t *testing.T) {
	directory := inTempDirectory(t)
	if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "test"); exitCode != 0 {
		t.Fatalf("init exit code = %d", exitCode)
	}

	factoryDir := filepath.Join(directory, "factory")
	// Customize factory.yaml on top of the current shipped version and add an empty pipelines/ dir.
	if err := os.MkdirAll(filepath.Join(factoryDir, "pipelines"), 0o700); err != nil {
		t.Fatal(err)
	}
	localFactory := `schema_version: "1"
name: team-factory
description: Consolidated team pipelines.
pipelines:
  default:
    description: Local custom default pipeline.
    steps:
      - name: checkout
        run: checkout.sh
      - name: work
        run: echo local-edit
`
	if err := os.WriteFile(filepath.Join(factoryDir, factory.FactoryFileName), []byte(localFactory), 0o600); err != nil {
		t.Fatal(err)
	}
	// Make one shared script outdated so upgrade has real work to do.
	oldScript := []byte("#!/bin/sh\necho old publish\n")
	if err := os.WriteFile(filepath.Join(factoryDir, "scripts", "publish.sh"), oldScript, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest, _, err := factory.LoadManifest(factoryDir)
	if err != nil {
		t.Fatal(err)
	}
	manifest.Files["scripts/publish.sh"] = factory.HashBytes(oldScript)
	if err := factory.WriteManifest(factoryDir, manifest); err != nil {
		t.Fatal(err)
	}

	// Re-running init keeps factory/factory.yaml untouched and does not recreate factory/pipelines/default.yaml.
	var stdout, stderr bytes.Buffer
	if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 0 {
		t.Fatalf("re-init exit = %d, stderr = %q", exitCode, stderr.String())
	}
	if !strings.Contains(stdout.String(), "kept factory/factory.yaml") {
		t.Fatalf("re-init stdout missing kept factory/factory.yaml:\n%s", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(factoryDir, "pipelines", "default.yaml")); err == nil {
		t.Fatal("re-init created competing factory/pipelines/default.yaml")
	}
	if got, err := os.ReadFile(filepath.Join(factoryDir, factory.FactoryFileName)); err != nil || string(got) != localFactory {
		t.Fatalf("re-init modified factory.yaml: err=%v, got=%q", err, got)
	}
	if _, err := factory.Load(factoryDir); err != nil {
		t.Fatalf("factory.Load after re-init failed: %v", err)
	}

	// Upgrading (safe and forced) upgrades scripts/publish.sh without creating pipelines/default.yaml or touching customized factory.yaml.
	stdout.Reset()
	stderr.Reset()
	if exitCode := Execute(t.Context(), []string{"factory", "upgrade"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 0 {
		t.Fatalf("upgrade exit = %d, stderr = %q", exitCode, stderr.String())
	}
	if !strings.Contains(stdout.String(), "updated scripts/publish.sh") {
		t.Fatalf("upgrade stdout = %q, want updated scripts/publish.sh", stdout.String())
	}
	if strings.Contains(stdout.String(), "pipelines/default.yaml") {
		t.Fatalf("upgrade stdout unexpectedly mentioned pipelines/default.yaml:\n%s", stdout.String())
	}
	stdout.Reset()
	stderr.Reset()
	if exitCode := Execute(t.Context(), []string{"factory", "upgrade", "--force"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 0 {
		t.Fatalf("forced upgrade exit = %d, stderr = %q", exitCode, stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != "factory is up to date" {
		t.Fatalf("forced upgrade stdout = %q, want factory is up to date", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(factoryDir, "pipelines", "default.yaml")); err == nil {
		t.Fatal("upgrade created competing factory/pipelines/default.yaml")
	}
	if got, err := os.ReadFile(filepath.Join(factoryDir, factory.FactoryFileName)); err != nil || string(got) != localFactory {
		t.Fatalf("upgrade modified customized factory.yaml: err=%v, got=%q", err, got)
	}
	updates, err := factory.Check(factoryDir)
	if err != nil || len(updates) != 0 {
		t.Fatalf("Check after upgrade = %+v, err = %v", updates, err)
	}

	// When factory.yaml was edited against an older shipped version, upgrade treats it as one unit and prints a diff without overwriting.
	manifest, _, err = factory.LoadManifest(factoryDir)
	if err != nil {
		t.Fatal(err)
	}
	manifest.Files[factory.FactoryFileName] = factory.HashBytes([]byte("schema_version: \"1\"\npipelines:\n  default:\n    description: Older.\n    steps:\n      - name: work\n        run: true\n"))
	if err := factory.WriteManifest(factoryDir, manifest); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if exitCode := Execute(t.Context(), []string{"factory", "upgrade"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 0 {
		t.Fatalf("edited factory.yaml upgrade exit = %d, stderr = %q", exitCode, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{
		"skipped factory.yaml",
		"--- factory.yaml (installed)",
		"+++ factory.yaml (shipped)",
		"-        run: echo local-edit",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("edited factory.yaml upgrade stdout missing %q:\n%s", want, out)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(factoryDir, factory.FactoryFileName)); string(got) != localFactory {
		t.Fatalf("edited factory.yaml overwritten without --force: %q", got)
	}
}

func TestConsolidatedFactoryValidateAndStartAgree(t *testing.T) {
	fakegh.Install(t, "machinist-bot")
	directory := inTempDirectory(t)
	if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "test"); exitCode != 0 {
		t.Fatalf("init exit code = %d", exitCode)
	}
	writeConfigFile(t, directory, "config.yaml", "server:\n  listen: 127.0.0.1:0\n  database: .machinist/tickets.db\n  factory: factory\n\ngithub:\n  handle: machinist-bot\n")

	factoryDir := filepath.Join(directory, "factory")
	validConsolidated := `schema_version: "1"
name: acme
description: Acme engineering factory.
pipelines:
  default:
    description: Default consolidated pipeline.
    steps:
      - name: checkout
        run: checkout.sh
      - name: implement
        agent: implement
`
	if err := os.WriteFile(filepath.Join(factoryDir, factory.FactoryFileName), []byte(validConsolidated), 0o600); err != nil {
		t.Fatal(err)
	}

	// Both standalone validate, config validate, and start succeed with no missing-starter warning.
	for _, args := range [][]string{{"factory", "validate", factoryDir}, {"factory", "validate"}} {
		var stdout, stderr bytes.Buffer
		if code := Execute(t.Context(), args, strings.NewReader(""), &stdout, &stderr, "test"); code != 0 {
			t.Fatalf("args %v exit=%d stderr=%q", args, code, stderr.String())
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	startStderr := &cancelOnListen{cancel: cancel}
	if code := Execute(ctx, []string{"start"}, strings.NewReader(""), &bytes.Buffer{}, startStderr, "test"); code != 0 {
		t.Fatalf("start exit=%d stderr=%q", code, startStderr.body.String())
	}
	if strings.Contains(startStderr.body.String(), "factory file") {
		t.Fatalf("unexpected outdated factory warning for consolidated factory: %q", startStderr.body.String())
	}

	// Invalid cases fail consistently in validate and start.
	for _, tc := range []struct {
		name  string
		setup func()
		clean func()
		want  string
	}{
		{
			name: "unsupported schema_version",
			setup: func() {
				writeConfigFile(t, factoryDir, factory.FactoryFileName, "schema_version: \"2\"\npipelines:\n  default:\n    description: Bad.\n    steps:\n      - name: work\n        run: true\n")
			},
			clean: func() {
				writeConfigFile(t, factoryDir, factory.FactoryFileName, validConsolidated)
			},
			want: `unsupported schema_version "2"`,
		},
		{
			name: "mixed consolidated and directory pipeline",
			setup: func() {
				writeConfigFile(t, factoryDir, "pipelines/extra.yaml", "description: Extra.\nsteps:\n  - name: work\n    run: true\n")
			},
			clean: func() {
				_ = os.Remove(filepath.Join(factoryDir, "pipelines", "extra.yaml"))
			},
			want: "cannot mix factory.yaml with directory pipeline definitions (pipelines/extra.yaml)",
		},
		{
			name: "missing referenced scorer rejected",
			setup: func() {
				writeConfigFile(t, factoryDir, factory.FactoryFileName, "schema_version: \"1\"\npipelines:\n  default:\n    description: Test.\n    scorers: [quality]\n    steps:\n      - name: work\n        run: true\n")
			},
			clean: func() {
				writeConfigFile(t, factoryDir, factory.FactoryFileName, validConsolidated)
			},
			want: `scorer "quality" is not in scorers/`,
		},
		{
			name: "agent missing effective harness when agent_defaults omitted",
			setup: func() {
				writeConfigFile(t, factoryDir, "agents/defaulted.md", "---\nmodel: gpt-5-codex\n---\nMissing harness.\n")
			},
			clean: func() {
				_ = os.Remove(filepath.Join(factoryDir, "agents", "defaulted.md"))
			},
			want: "harness must be one of agy, claude, codex, opencode, pi",
		},
		{
			name: "agent_defaults model without harness",
			setup: func() {
				writeConfigFile(t, factoryDir, factory.FactoryFileName, "schema_version: \"1\"\nagent_defaults:\n  model: gpt-5-codex\npipelines:\n  default:\n    description: Bad.\n    steps:\n      - name: work\n        run: true\n")
			},
			clean: func() {
				writeConfigFile(t, factoryDir, factory.FactoryFileName, validConsolidated)
			},
			want: "agent_defaults.model requires agent_defaults.harness",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.setup()
			defer tc.clean()
			for _, args := range [][]string{{"factory", "validate", factoryDir}, {"factory", "validate"}, {"start"}} {
				var out, errBuf bytes.Buffer
				code := Execute(t.Context(), args, strings.NewReader(""), &out, &errBuf, "test")
				if code == 0 || !strings.Contains(errBuf.String(), tc.want) {
					t.Fatalf("args %v exit=%d stderr=%q, want substring %q", args, code, errBuf.String(), tc.want)
				}
			}
		})
	}

	// Adding agent_defaults.harness makes an agent without harness pass both validate modes and startup.
	writeConfigFile(t, factoryDir, "agents/defaulted.md", "---\n---\nUses factory defaults.\n")
	writeConfigFile(t, factoryDir, factory.FactoryFileName, `schema_version: "1"
name: acme
agent_defaults:
  harness: codex
  model: gpt-5-codex
pipelines:
  default:
    description: Default consolidated pipeline with agent defaults.
    steps:
      - name: work
        agent: defaulted
`)
	for _, args := range [][]string{{"factory", "validate", factoryDir}, {"factory", "validate"}} {
		var stdout, stderr bytes.Buffer
		if code := Execute(t.Context(), args, strings.NewReader(""), &stdout, &stderr, "test"); code != 0 {
			t.Fatalf("args %v exit=%d stderr=%q", args, code, stderr.String())
		}
	}
}

func TestFactoryMigrateCLIEndToEndPreviewApplyValidateUpgradeAndRestore(t *testing.T) {
	fakegh.Install(t, "machinist-bot")
	directory := inTempDirectory(t)
	if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "test"); exitCode != 0 {
		t.Fatalf("init exit code = %d", exitCode)
	}
	writeConfigFile(t, directory, "config.yaml", "server:\n  listen: 127.0.0.1:0\n  database: .machinist/tickets.db\n  factory: factory\n\ngithub:\n  handle: machinist-bot\n  repositories: [owner/repo]\n")

	// Convert the fresh factory into a realistic directory layout combining pipelines/ and presets/.
	factoryDir := filepath.Join(directory, "factory")
	if err := os.Remove(filepath.Join(factoryDir, factory.FactoryFileName)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(factoryDir, "pipelines"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(factoryDir, "presets"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Derive current shipped pipelines/default.yaml via Upgrade on a clean directory-tracked manifest.
	manifest, _, err := factory.LoadManifest(factoryDir)
	if err != nil {
		t.Fatal(err)
	}
	delete(manifest.Files, factory.FactoryFileName)
	manifest.Files["pipelines/default.yaml"] = factory.HashBytes([]byte("old\n"))
	if err := factory.WriteManifest(factoryDir, manifest); err != nil {
		t.Fatal(err)
	}
	if _, err := factory.Upgrade(factoryDir, false); err != nil {
		t.Fatalf("prepare directory default.yaml: %v", err)
	}
	origDefaultBytes, err := os.ReadFile(filepath.Join(factoryDir, "pipelines", "default.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	origReview := "description: Default with review.\nextends: default\nharness: codex\n"
	origLegacy := "description: Legacy preset.\nextends: default\n"
	writeConfigFile(t, factoryDir, "pipelines/review.yaml", origReview)
	writeConfigFile(t, factoryDir, "presets/legacy.yaml", origLegacy)
	writeConfigFile(t, factoryDir, "automations/daily.md", "---\nrepo: owner/repo\npipeline: review\n---\nRun daily check.\n")
	origManifestBytes, err := os.ReadFile(filepath.Join(factoryDir, factory.ManifestName))
	if err != nil {
		t.Fatal(err)
	}

	// Out-of-scope check: init, upgrade, and start must NOT implicitly migrate.
	for _, args := range [][]string{{"init"}, {"factory", "upgrade"}} {
		var out, errBuf bytes.Buffer
		if code := Execute(t.Context(), args, strings.NewReader(""), &out, &errBuf, "test"); code != 0 {
			t.Fatalf("%v exit=%d stderr=%q", args, code, errBuf.String())
		}
		if layout, err := factory.DetectLayout(factoryDir); err != nil || layout != factory.LayoutDirectory {
			t.Fatalf("after %v layout=(%v, %v), want LayoutDirectory", args, layout, err)
		}
	}
	{
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		stderr := &cancelOnListen{cancel: cancel}
		if code := Execute(ctx, []string{"start"}, strings.NewReader(""), &bytes.Buffer{}, stderr, "test"); code != 0 {
			t.Fatalf("start before migrate exit=%d stderr=%q", code, stderr.body.String())
		}
		if layout, err := factory.DetectLayout(factoryDir); err != nil || layout != factory.LayoutDirectory {
			t.Fatalf("after start layout=(%v, %v), want LayoutDirectory", layout, err)
		}
	}

	// Mixing [directory] and --config fails closed.
	{
		var out, errBuf bytes.Buffer
		if code := Execute(t.Context(), []string{"factory", "migrate", factoryDir, "--config", filepath.Join(directory, "config.yaml")}, strings.NewReader(""), &out, &errBuf, "test"); code != 2 || !strings.Contains(errBuf.String(), "not both") {
			t.Fatalf("migrate dir+--config exit=%d stderr=%q", code, errBuf.String())
		}
	}

	// Preview via config.yaml makes no changes and explains recovery/downgrade + --apply.
	{
		var out, errBuf bytes.Buffer
		if code := Execute(t.Context(), []string{"factory", "migrate"}, strings.NewReader(""), &out, &errBuf, "test"); code != 0 {
			t.Fatalf("migrate preview exit=%d stderr=%q", code, errBuf.String())
		}
		preview := out.String()
		for _, want := range []string{
			"Migration preview",
			"pipelines/default.yaml",
			"pipelines/review.yaml",
			"presets/legacy.yaml",
			factory.MigrationBackupDir,
			`schema_version: "1"`,
			"Recovery and downgrade:",
			"older Machinist binary",
			"Preview only; no files were changed.",
			"machinist factory migrate --apply",
		} {
			if !strings.Contains(preview, want) {
				t.Fatalf("preview output missing %q:\n%s", want, preview)
			}
		}
		if _, err := os.Stat(filepath.Join(factoryDir, factory.FactoryFileName)); err == nil {
			t.Fatal("preview created factory.yaml")
		}
		if _, err := os.Stat(filepath.Join(factoryDir, factory.MigrationBackupDir)); err == nil {
			t.Fatal("preview created backup dir")
		}
	}

	// Standalone preview also succeeds with no changes.
	{
		var out, errBuf bytes.Buffer
		if code := Execute(t.Context(), []string{"factory", "migrate", factoryDir}, strings.NewReader(""), &out, &errBuf, "test"); code != 0 {
			t.Fatalf("standalone migrate preview exit=%d stderr=%q", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "Preview only; no files were changed.") {
			t.Fatalf("standalone preview output:\n%s", out.String())
		}
	}

	// Apply migration explicitly.
	var applyOut bytes.Buffer
	{
		var errBuf bytes.Buffer
		if code := Execute(t.Context(), []string{"factory", "migrate", "--apply"}, strings.NewReader(""), &applyOut, &errBuf, "test"); code != 0 {
			t.Fatalf("migrate --apply exit=%d stderr=%q", code, errBuf.String())
		}
		out := applyOut.String()
		for _, want := range []string{
			"Migrated 3 pipelines",
			"Originals preserved in:",
			"Validated:",
			"Recovery and downgrade:",
			"machinist factory validate",
			"machinist reload",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("apply output missing %q:\n%s", want, out)
			}
		}
	}

	// Validate migrated factory (both config and standalone), verify upgrade tracking and startup.
	for _, args := range [][]string{{"factory", "validate"}, {"factory", "validate", factoryDir}} {
		var out, errBuf bytes.Buffer
		if code := Execute(t.Context(), args, strings.NewReader(""), &out, &errBuf, "test"); code != 0 {
			t.Fatalf("%v exit=%d stderr=%q", args, code, errBuf.String())
		}
	}
	{
		var out, errBuf bytes.Buffer
		if code := Execute(t.Context(), []string{"factory", "upgrade"}, strings.NewReader(""), &out, &errBuf, "test"); code != 0 {
			t.Fatalf("upgrade after migrate exit=%d stderr=%q", code, errBuf.String())
		}
		if strings.TrimSpace(out.String()) != "factory is up to date" {
			t.Fatalf("upgrade after migrate stdout = %q, want factory is up to date", out.String())
		}
	}
	{
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		stderr := &cancelOnListen{cancel: cancel}
		if code := Execute(ctx, []string{"start"}, strings.NewReader(""), &bytes.Buffer{}, stderr, "test"); code != 0 {
			t.Fatalf("start after migrate exit=%d stderr=%q", code, stderr.body.String())
		}
		if strings.Contains(stderr.body.String(), "factory file") {
			t.Fatalf("unexpected outdated warning after migrate: %q", stderr.body.String())
		}
	}

	// Repeating migration (preview and --apply) is safe and reports already consolidated.
	for _, args := range [][]string{{"factory", "migrate"}, {"factory", "migrate", "--apply"}} {
		var out, errBuf bytes.Buffer
		if code := Execute(t.Context(), args, strings.NewReader(""), &out, &errBuf, "test"); code != 0 {
			t.Fatalf("repeat %v exit=%d stderr=%q", args, code, errBuf.String())
		}
		if !strings.Contains(out.String(), "already consolidated") || !strings.Contains(out.String(), factory.MigrationBackupDir) {
			t.Fatalf("repeat %v stdout = %q", args, out.String())
		}
	}

	// Restore using the exact shell commands printed under "Recovery and downgrade:".
	var restoreCmds []string
	inRecovery := false
	for _, line := range strings.Split(applyOut.String(), "\n") {
		if strings.HasPrefix(line, "Recovery and downgrade:") {
			inRecovery = true
			continue
		}
		if inRecovery && strings.HasPrefix(line, "    ") {
			restoreCmds = append(restoreCmds, strings.TrimSpace(line))
		}
	}
	if len(restoreCmds) < 4 {
		t.Fatalf("extracted restore commands = %v, want rm + pipelines + presets + manifest\nfull output:\n%s", restoreCmds, applyOut.String())
	}
	restoreCmd := exec.Command("sh", "-e", "-c", strings.Join(restoreCmds, "\n"))
	restoreCmd.Dir = directory
	if out, err := restoreCmd.CombinedOutput(); err != nil {
		t.Fatalf("restore script failed: %v\ncommands:\n%s\noutput:\n%s", err, strings.Join(restoreCmds, "\n"), out)
	}

	// Verify restored directory layout matches originals and validates cleanly.
	if layout, err := factory.DetectLayout(factoryDir); err != nil || layout != factory.LayoutDirectory {
		t.Fatalf("restored layout = (%v, %v), want LayoutDirectory", layout, err)
	}
	if got, err := os.ReadFile(filepath.Join(factoryDir, "pipelines", "default.yaml")); err != nil || !bytes.Equal(got, origDefaultBytes) {
		t.Fatalf("restored pipelines/default.yaml mismatch: err=%v", err)
	}
	if got, err := os.ReadFile(filepath.Join(factoryDir, "pipelines", "review.yaml")); err != nil || string(got) != origReview {
		t.Fatalf("restored pipelines/review.yaml = (%q, %v)", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(factoryDir, "presets", "legacy.yaml")); err != nil || string(got) != origLegacy {
		t.Fatalf("restored presets/legacy.yaml = (%q, %v)", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(factoryDir, factory.ManifestName)); err != nil || !bytes.Equal(got, origManifestBytes) {
		t.Fatalf("restored manifest.yaml mismatch: err=%v", err)
	}
	var valOut, valErr bytes.Buffer
	if code := Execute(t.Context(), []string{"factory", "validate"}, strings.NewReader(""), &valOut, &valErr, "test"); code != 0 {
		t.Fatalf("validate after restore exit=%d stderr=%q", code, valErr.String())
	}
	if updates, err := factory.Check(factoryDir); err != nil || len(updates) != 0 {
		t.Fatalf("Check after restore = (%+v, %v), want none", updates, err)
	}
}

func TestFactoryMigrateCLICustomBackupDirAndConfigValidationErrors(t *testing.T) {
	directory := inTempDirectory(t)
	factoryDir := filepath.Join(directory, "factory")
	writeConfigFile(t, factoryDir, "pipelines/build.yaml", "description: Build.\nsteps:\n  - name: work\n    run: true\n")
	writeConfigFile(t, factoryDir, "automations/ci.md", "---\nrepo: owner/other\npipeline: build\n---\nRun CI.\n")
	writeConfigFile(t, directory, "config.yaml", "server:\n  factory: factory\n  default_pipeline: build\ngithub:\n  handle: bot\n  repositories: [owner/repo]\n")

	// Config validation fails because automation repo is not in github.repositories; --apply must make zero changes.
	var out, errBuf bytes.Buffer
	if code := Execute(t.Context(), []string{"factory", "migrate", "--apply"}, strings.NewReader(""), &out, &errBuf, "test"); code != 2 || !strings.Contains(errBuf.String(), "github.repositories") {
		t.Fatalf("invalid config migrate exit=%d stderr=%q", code, errBuf.String())
	}
	if _, err := os.Stat(filepath.Join(factoryDir, factory.FactoryFileName)); err == nil {
		t.Fatal("failed config validation still created factory.yaml")
	}

	// Fix config and migrate with custom --backup-dir inside .machinist/.
	writeConfigFile(t, directory, "config.yaml", "server:\n  factory: factory\n  default_pipeline: build\ngithub:\n  handle: bot\n  repositories: [owner/repo, owner/other]\n")
	customBackup := filepath.Join(directory, ".machinist", "factory-backup")
	out.Reset()
	errBuf.Reset()
	if code := Execute(t.Context(), []string{"factory", "migrate", "--backup-dir", customBackup, "--apply"}, strings.NewReader(""), &out, &errBuf, "test"); code != 0 {
		t.Fatalf("custom backup migrate exit=%d stderr=%q", code, errBuf.String())
	}
	if _, err := os.Stat(filepath.Join(customBackup, "pipelines", "build.yaml")); err != nil {
		t.Fatalf("custom backup missing pipelines/build.yaml: %v", err)
	}
	if _, err := os.Stat(filepath.Join(factoryDir, factory.MigrationBackupDir)); err == nil {
		t.Fatal("default backup dir should not be created when --backup-dir is set")
	}
}

func TestFactoryValidateRejectsCodexSandboxCrossHarnessOverrides(t *testing.T) {
	sandboxAgent := "---\nharness: codex\nmodel: gpt-5-codex\ncodex_sandbox: workspace-write\n---\nImplement safely.\n"

	for _, tc := range []struct {
		name  string
		files map[string]string
	}{
		{
			name: "pipeline harness override",
			files: map[string]string{
				"agents/implement.md":    sandboxAgent,
				"pipelines/default.yaml": "description: Default.\nharness: claude\nsteps:\n  - name: implement\n    agent: implement\n",
			},
		},
		{
			name: "script step harness override",
			files: map[string]string{
				"agents/implement.md":    sandboxAgent,
				"scripts/work.sh":        "#!/bin/sh\nmachinist agent implement\n",
				"pipelines/default.yaml": "description: Default.\nsteps:\n  - name: implement\n    run: work.sh\n    harness: agy\n",
			},
		},
		{
			name: "file automation harness override",
			files: map[string]string{
				"agents/implement.md":    sandboxAgent,
				"pipelines/default.yaml": "description: Default.\nsteps:\n  - name: implement\n    agent: implement\n",
				"automations/nightly.md": "---\nrepo: owner/repo\npipeline: default\nharness: claude\n---\nRun nightly.\n",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			directory := inTempDirectory(t)
			factoryDir := filepath.Join(directory, "factory")
			for rel, body := range tc.files {
				writeConfigFile(t, factoryDir, rel, body)
			}
			writeConfigFile(t, directory, "config.yaml", "server:\n  factory: factory\n  default_pipeline: default\ngithub:\n  handle: bot\n  repositories: [owner/repo]\n")

			// Directory mode fails closed.
			var out, errBuf bytes.Buffer
			if code := Execute(t.Context(), []string{"factory", "validate", factoryDir}, strings.NewReader(""), &out, &errBuf, "test"); code == 0 || !strings.Contains(errBuf.String(), "codex_sandbox") {
				t.Fatalf("validate dir exit=%d stderr=%q, want non-zero with codex_sandbox", code, errBuf.String())
			}

			// Config mode fails closed.
			out.Reset()
			errBuf.Reset()
			if code := Execute(t.Context(), []string{"factory", "validate"}, strings.NewReader(""), &out, &errBuf, "test"); code == 0 || !strings.Contains(errBuf.String(), "codex_sandbox") {
				t.Fatalf("validate config exit=%d stderr=%q, want non-zero with codex_sandbox", code, errBuf.String())
			}
		})
	}

	// Valid same-harness and model-only overrides pass validate.
	directory := inTempDirectory(t)
	factoryDir := filepath.Join(directory, "factory")
	writeConfigFile(t, factoryDir, "agents/implement.md", sandboxAgent)
	writeConfigFile(t, factoryDir, "pipelines/default.yaml", "description: Default.\nharness: codex\nmodel: gpt-5.1-codex\nsteps:\n  - name: implement\n    agent: implement\n")
	writeConfigFile(t, factoryDir, "automations/nightly.md", "---\nrepo: owner/repo\npipeline: default\nmodel: gpt-5.2-codex\n---\nRun nightly.\n")
	writeConfigFile(t, directory, "config.yaml", "server:\n  factory: factory\n  default_pipeline: default\ngithub:\n  handle: bot\n  repositories: [owner/repo]\n")

	var out, errBuf bytes.Buffer
	if code := Execute(t.Context(), []string{"factory", "validate"}, strings.NewReader(""), &out, &errBuf, "test"); code != 0 {
		t.Fatalf("valid sandbox factory validate exit=%d stderr=%q", code, errBuf.String())
	}
}
