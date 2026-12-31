package dockerrunner

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/runner"
)

func TestSandboxRunsStepsAndWritesResultAtomic(t *testing.T) {
	t.Setenv("GH_TOKEN", "fixture-token")
	t.Setenv("CUSTOM_VAR", "kept")

	exchange := t.TempDir()
	work := t.TempDir()
	home := t.TempDir()

	req := runner.RunRequest{
		RunID:         fixtureRun,
		TicketID:      "t_1",
		Repository:    "owner/repo",
		Branch:        "machinist/t_1",
		Steps:         []runner.Step{{Name: "hello", Run: "echo sandbox-ok"}},
		TimeoutMillis: 10_000,
		GitName:       "bot",
		GitEmail:      "bot@example.test",
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(exchange, "request.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := Sandbox(t.Context(), exchange, work, home); err != nil {
		t.Fatalf("Sandbox: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(exchange, "result.json"))
	if err != nil {
		t.Fatalf("read result.json: %v", err)
	}
	var got runner.RunResult
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode result.json: %v", err)
	}
	if got.State != runner.StateSucceeded {
		t.Fatalf("result = %+v, want succeeded", got)
	}
	if _, err := os.Stat(filepath.Join(exchange, "result.json.tmp")); !os.IsNotExist(err) {
		t.Fatalf("temporary result file was not renamed away: %v", err)
	}
}

func TestSandboxFailureModesAndStepEnvironment(t *testing.T) {
	// Missing request.json.
	if err := Sandbox(t.Context(), t.TempDir(), t.TempDir(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "read sandbox request") {
		t.Fatalf("missing request error = %v", err)
	}

	// Malformed JSON request.
	badExchange := t.TempDir()
	if err := os.WriteFile(filepath.Join(badExchange, "request.json"), []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Sandbox(t.Context(), badExchange, t.TempDir(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "decode sandbox request") {
		t.Fatalf("invalid json error = %v", err)
	}

	// Cancelled context maps failure to StateCancelled. Pass a regular file under
	// t.TempDir() as root so PrepareWorkspace fails hermetically even as root.
	t.Setenv("GH_TOKEN", "")
	notADir := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(notADir, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cancelledRes := runRequest(ctx, runner.SandboxStep{RunRequest: runner.RunRequest{
		RunID:       fixtureRun,
		GitHubToken: "invalid-not-needed",
		Repository:  "owner/repo",
	}}, t.TempDir(), notADir, t.TempDir())
	if cancelledRes.State != runner.StateCancelled {
		t.Fatalf("cancelled runRequest state = %q, want cancelled (err=%q)", cancelledRes.State, cancelledRes.Error)
	}

	// stepEnvironment drops HOME, GH_TOKEN, GITHUB_TOKEN while preserving safe variables.
	filtered := stepEnvironment([]string{
		"HOME=/root",
		"GH_TOKEN=secret",
		"GITHUB_TOKEN=secret2",
		"KEEP_ME=1",
	})
	joined := strings.Join(filtered, "\n")
	if strings.Contains(joined, "HOME=") || strings.Contains(joined, "GH_TOKEN=") || strings.Contains(joined, "GITHUB_TOKEN=") {
		t.Fatalf("stepEnvironment leaked stripped env: %v", filtered)
	}
	if !strings.Contains(joined, "KEEP_ME=1") {
		t.Fatalf("stepEnvironment dropped safe env: %v", filtered)
	}

	// writeResultAtomic fails cleanly when parent directory does not exist.
	if err := writeResultAtomic(filepath.Join(t.TempDir(), "missing", "result.json"), []byte("{}")); err == nil {
		t.Fatal("expected writeResultAtomic error on missing directory")
	}
}

func TestLimitedWriterAndCappedBuffer(t *testing.T) {
	var dst bytes.Buffer
	lw := &limitedWriter{writer: &dst, remaining: 5}
	if n, err := lw.Write([]byte("abc")); err != nil || n != 3 {
		t.Fatalf("Write(abc) = (%d, %v)", n, err)
	}
	if _, err := lw.Write([]byte("def")); err == nil || !strings.Contains(err.Error(), "limit exceeded") {
		t.Fatalf("expected limit exceeded error, got %v", err)
	}
	if dst.String() != "abc" {
		t.Fatalf("dst = %q, want abc", dst.String())
	}

	cb := &cappedBuffer{limit: 5}
	if n, err := cb.Write([]byte("hello")); err != nil || n != 5 {
		t.Fatalf("cappedBuffer Write(hello) = (%d, %v)", n, err)
	}
	if n, err := cb.Write([]byte(" world")); err != nil || n != 6 {
		t.Fatalf("cappedBuffer Write( world) = (%d, %v)", n, err)
	}
	if got := cb.String(); got != "hello" {
		t.Fatalf("cappedBuffer = %q, want hello", got)
	}
}
