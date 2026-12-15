package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestInitWarnsWhenFlagsIgnoredOnExistingConfig(t *testing.T) {
	dir := t.TempDir()

	// Initial run creates starter files without flags.
	var firstOut, firstErr bytes.Buffer
	if code := Execute(t.Context(), []string{"init", dir}, strings.NewReader(""), &firstOut, &firstErr, "test"); code != 0 {
		t.Fatalf("first init exit %d: %s", code, firstErr.String())
	}

	// Second run passes --repo, --handle, and --login against existing files.
	var secondOut, secondErr bytes.Buffer
	if code := Execute(t.Context(), []string{"init", "--repo", "acme/app", "--handle", "bot", "--login", dir}, strings.NewReader(""), &secondOut, &secondErr, "test"); code != 0 {
		t.Fatalf("second init exit %d: %s", code, secondErr.String())
	}
	out := secondOut.String()
	if !strings.Contains(out, "note: config.yaml already existed, so --handle/--repo flags were not applied") {
		t.Fatalf("expected note for kept config.yaml, got:\n%s", out)
	}
	if !strings.Contains(out, "note: runner.yaml already existed, so --login was not applied") {
		t.Fatalf("expected note for kept runner.yaml, got:\n%s", out)
	}
	if !strings.Contains(out, "Set github.handle and repositories in config.yaml") {
		t.Fatalf("expected Next steps to still mention config.yaml when it was kept, got:\n%s", out)
	}
}

func TestInitOmitsCDWhenTargetIsWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	var out, errOut bytes.Buffer
	if code := Execute(t.Context(), []string{"init", "./"}, strings.NewReader(""), &out, &errOut, "test"); code != 0 {
		t.Fatalf("init exit %d: %s", code, errOut.String())
	}
	if strings.Contains(out.String(), "cd ./") {
		t.Fatalf("init should not print redundant cd step for cwd, got:\n%s", out.String())
	}
}

func TestInitCommunityRepository(t *testing.T) {
	var out, stderr bytes.Buffer
	if code := Execute(t.Context(), []string{"init", "--repo", "owner/.github", t.TempDir()}, strings.NewReader(""), &out, &stderr, "test"); code != 0 {
		t.Fatalf("init exit %d: %s", code, stderr.String())
	}
}
