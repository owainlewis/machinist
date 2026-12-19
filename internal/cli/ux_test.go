package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRootHelpGroupsCommands(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Execute(t.Context(), []string{"--help"}, strings.NewReader(""), &stdout, &stderr, "test")
	if code != 0 {
		t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
	}
	out := stdout.String()
	for _, heading := range []string{"Core Commands:", "Administration Commands:", "Pipeline Step Helpers:"} {
		if !strings.Contains(out, heading) {
			t.Fatalf("root --help missing group heading %q:\n%s", heading, out)
		}
	}
}

func TestKubernetesInstallErrorsWhenSectionMissing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runner.yaml")
	content := "control_plane: http://127.0.0.1:7331\ntoken_file: runner.token\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := Execute(t.Context(), []string{"kubernetes", "install", "--config=" + path}, strings.NewReader(""), &stdout, &stderr, "test")
	if code != 2 {
		t.Fatalf("exit code = %d, want 2 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "no kubernetes: section configured") {
		t.Fatalf("stderr = %q, want missing kubernetes section guidance", stderr.String())
	}
}

func TestInviteCreateValidatesTargetFlagsBeforeConfig(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "neither flag", args: []string{"invite", "create"}},
		{name: "both flags", args: []string{"invite", "create", "--github", "alice", "--email", "alice@example.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := Execute(t.Context(), tc.args, strings.NewReader(""), &stdout, &stderr, "test")
			if code != 2 {
				t.Fatalf("exit code = %d, want 2 (stderr=%q)", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), "specify exactly one of --github or --email") {
				t.Fatalf("stderr = %q, want clear flag validation error", stderr.String())
			}
		})
	}
}

func TestMergeHelpUsesPipelinesTerminology(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Execute(t.Context(), []string{"merge", "--help"}, strings.NewReader(""), &stdout, &stderr, "test")
	if code != 0 {
		t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "for pipelines with no review step") {
		t.Fatalf("merge --help = %q, want updated pipelines terminology", out)
	}
}

func TestKubernetesInstallPrintsWithoutACluster(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runner.yaml")
	content := "control_plane: http://127.0.0.1:7331\ntoken_file: runner.token\nkubernetes:\n  context: absent\n  namespace: machinist-runners\n  secret: machinist-agent\n  image: example.test/runner@sha256:" + strings.Repeat("a", 64) + "\n  proxy_url: http://machinist-egress:3128\n  allowed_hosts: [git.example.test]\n  private_networks: [10.21.2.3/32]\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := Execute(t.Context(), []string{"kubernetes", "install", "--print", "--config=" + path}, strings.NewReader(""), &stdout, &stderr, "test")
	if code != 0 || !strings.Contains(stdout.String(), "--allow-network=10.21.2.3/32") || !strings.Contains(stdout.String(), "cidr: 10.21.2.3/32") {
		t.Fatalf("exit code = %d, stdout = %s, stderr = %s", code, stdout.String(), stderr.String())
	}
}
