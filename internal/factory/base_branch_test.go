package factory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileAutomationBaseBranchParsingAndValidation(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("pipelines/default.yaml", "description: Test pipeline.\nsteps:\n  - name: work\n    run: echo ok\n")
	write("automations/release-audit.md", `---
repo: owner/repo
pipeline: default
base_branch: release/1.2
---
Audit the release branch.
`)

	loaded, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(loaded.Automations) != 1 || loaded.Automations[0].BaseBranch != "release/1.2" {
		t.Fatalf("automations = %+v", loaded.Automations)
	}

	// Invalid base_branch fails factory loading cleanly.
	write("automations/bad-branch.md", `---
repo: owner/repo
pipeline: default
base_branch: -bad
---
Should fail.
`)
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "base_branch") {
		t.Fatalf("Load error = %v, want base_branch validation error", err)
	}
}
