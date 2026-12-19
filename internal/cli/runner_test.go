package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/dockerrunner"
	"github.com/owainlewis/machinist/internal/fakegh"
	"github.com/owainlewis/machinist/internal/tickets"
)

func writeConfigFile(t *testing.T, directory, name, body string) string {
	t.Helper()
	path := filepath.Join(directory, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeStartConfig(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	writeConfigFile(t, directory, "factory/presets/default.yaml", "description: Test.\nsteps:\n  - name: work\n    run: \"true\"\n")
	return writeConfigFile(t, directory, "config.yaml", "server:\n  listen: 127.0.0.1:0\n  database: tickets.db\n  factory: factory\n\ngithub:\n  handle: machinist-bot\n")
}

type cancelOnListen struct {
	mu     sync.Mutex
	body   bytes.Buffer
	cancel context.CancelFunc
}

func (w *cancelOnListen) Write(body []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.body.Write(body)
	if strings.Contains(w.body.String(), "listening on") {
		w.cancel()
	}
	return len(body), nil
}

func TestStartReportsListeningAfterBindAndStopsOnCancellation(t *testing.T) {
	fakegh.Install(t, "machinist-bot")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	stderr := &cancelOnListen{cancel: cancel}
	exitCode := Execute(ctx, []string{"start", "--config=" + writeStartConfig(t)}, strings.NewReader(""), &bytes.Buffer{}, stderr, "test")
	listening := regexp.MustCompile(`(?m)^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z machinist: control plane listening on http://127\.0\.0\.1:\d+$`)
	if exitCode != 0 || !listening.MatchString(stderr.body.String()) {
		t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.body.String())
	}
}

func writeTestRSAKey(t *testing.T, directory, name string) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	block := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return writeConfigFile(t, directory, name, string(block))
}

func runStartUntilListening(t *testing.T, configPath string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	stderr := &cancelOnListen{cancel: cancel}
	exitCode := Execute(ctx, []string{"start", "--config=" + configPath}, strings.NewReader(""), &bytes.Buffer{}, stderr, "test")
	if exitCode != 0 {
		t.Fatalf("start exit code = %d, stderr = %q", exitCode, stderr.body.String())
	}
	return stderr.body.String()
}

func TestStartStartupDiagnostics(t *testing.T) {
	t.Run("warns about missing operator token and missing GitHub auth", func(t *testing.T) {
		fakegh.Install(t, "machinist-bot")
		t.Setenv("GH_TOKEN", "")
		t.Setenv("GITHUB_TOKEN", "")
		logs := runStartUntilListening(t, writeStartConfig(t))
		for _, want := range []string{
			"control plane listening on http://127.0.0.1:",
			"machinist token create <name>",
			"neither github.app nor GH_TOKEN is configured",
		} {
			if !strings.Contains(logs, want) {
				t.Fatalf("logs missing %q:\n%s", want, logs)
			}
		}
	})

	t.Run("runner token and revoked operator token still hint to create operator token", func(t *testing.T) {
		fakegh.Install(t, "machinist-bot")
		t.Setenv("GH_TOKEN", "fixture")
		configPath := writeStartConfig(t)
		store, err := tickets.Open(filepath.Join(filepath.Dir(configPath), "tickets.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.CreateToken(t.Context(), "local", tickets.RoleRunner); err != nil {
			t.Fatal(err)
		}
		if _, err := store.CreateToken(t.Context(), "old-op", tickets.RoleOperator); err != nil {
			t.Fatal(err)
		}
		if err := store.RevokeToken(t.Context(), "old-op"); err != nil {
			t.Fatal(err)
		}
		store.Close()

		logs := runStartUntilListening(t, configPath)
		if !strings.Contains(logs, "machinist token create <name>") {
			t.Fatalf("expected missing operator token hint:\n%s", logs)
		}
		if strings.Contains(logs, "neither github.app nor GH_TOKEN") {
			t.Fatalf("unexpected GitHub auth warning when GH_TOKEN is set:\n%s", logs)
		}
	})

	t.Run("active operator token and GH_TOKEN suppress hints", func(t *testing.T) {
		fakegh.Install(t, "machinist-bot")
		t.Setenv("GH_TOKEN", "fixture")
		configPath := writeStartConfig(t)
		store, err := tickets.Open(filepath.Join(filepath.Dir(configPath), "tickets.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.CreateToken(t.Context(), "alice", tickets.RoleOperator); err != nil {
			t.Fatal(err)
		}
		store.Close()

		logs := runStartUntilListening(t, configPath)
		if strings.Contains(logs, "machinist token create") {
			t.Fatalf("unexpected missing-token hint:\n%s", logs)
		}
		if strings.Contains(logs, "neither github.app nor GH_TOKEN") {
			t.Fatalf("unexpected GitHub auth warning:\n%s", logs)
		}
	})

	t.Run("github.app suppresses missing GH_TOKEN warning", func(t *testing.T) {
		t.Setenv("GH_TOKEN", "")
		t.Setenv("GITHUB_TOKEN", "")
		directory := t.TempDir()
		writeConfigFile(t, directory, "factory/presets/default.yaml", "description: Test.\nsteps:\n  - name: work\n    run: \"true\"\n")
		writeTestRSAKey(t, directory, "app.pem")
		configPath := writeConfigFile(t, directory, "config.yaml", "server:\n  listen: 127.0.0.1:0\n  database: tickets.db\n  factory: factory\n\ngithub:\n  handle: machinist-bot\n  app:\n    id: 12345\n    private_key_file: app.pem\n")

		logs := runStartUntilListening(t, configPath)
		if strings.Contains(logs, "neither github.app nor GH_TOKEN") {
			t.Fatalf("unexpected GitHub auth warning when github.app is configured:\n%s", logs)
		}
	})

	t.Run("OAuth enabled suppresses missing operator token hint", func(t *testing.T) {
		fakegh.Install(t, "machinist-bot")
		t.Setenv("GH_TOKEN", "fixture")
		t.Setenv("GITHUB_OAUTH_CLIENT_ID", "client-id")
		t.Setenv("GITHUB_OAUTH_CLIENT_SECRET", "client-secret")
		directory := t.TempDir()
		writeConfigFile(t, directory, "factory/presets/default.yaml", "description: Test.\nsteps:\n  - name: work\n    run: \"true\"\n")
		configPath := writeConfigFile(t, directory, "config.yaml", "server:\n  listen: 127.0.0.1:0\n  public_url: http://127.0.0.1:7331\n  database: tickets.db\n  factory: factory\n\nauth:\n  github:\n    enabled: true\n\ngithub:\n  handle: machinist-bot\n")

		logs := runStartUntilListening(t, configPath)
		if strings.Contains(logs, "machinist token create") {
			t.Fatalf("unexpected missing-token hint when OAuth is enabled:\n%s", logs)
		}
	})
}

func TestStartRejectsInvalidFactory(t *testing.T) {
	directory := t.TempDir()
	path := writeConfigFile(t, directory, "config.yaml", "server:\n  factory: missing\n  database: tickets.db\n\ngithub:\n  handle: bot\n")
	var stderr bytes.Buffer
	if exitCode := Execute(t.Context(), []string{"start", "--config=" + path}, strings.NewReader(""), &bytes.Buffer{}, &stderr, "test"); exitCode != 2 || !strings.Contains(stderr.String(), "load factory") {
		t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
	}
}

const runnerConfigBody = "control_plane: http://127.0.0.1:1\ntoken_file: runner.token\nlogin: true\n"

func TestKubernetesRunnerValidatesItsConfiguration(t *testing.T) {
	path := writeConfigFile(t, t.TempDir(), "runner.yaml", "control_plane: http://127.0.0.1:1\ntoken_file: runner.token\nenv: [ANTHROPIC_API_KEY]\n\nkubernetes:\n  secret: s\n")
	var stderr bytes.Buffer
	if exitCode := Execute(t.Context(), []string{"runner", "start", "--config=" + path}, strings.NewReader(""), &bytes.Buffer{}, &stderr, "test"); exitCode != 2 || !strings.Contains(stderr.String(), "explicit context") {
		t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
	}
}

func installFakeDockerCLI(t *testing.T, runtimes string) {
	t.Helper()
	bin := t.TempDir()
	script := `#!/bin/sh
case "$1" in
  info)
    printf '%s' '` + runtimes + `'
    exit 0
    ;;
  run)
    if echo "$*" | grep -q -- "--entrypoint sh"; then
      printf 'claude\n'
      exit 0
    fi
    # Find exchange mount and write a succeeded result.json for runner check.
    exchange=""
    prev=""
    for arg in "$@"; do
      if [ "$prev" = "-v" ]; then
        case "$arg" in
          *:/exchange:rw) exchange="${arg%:/exchange:rw}" ;;
        esac
      fi
      prev="$arg"
    done
    if [ -n "$exchange" ]; then
      printf '{"State":"succeeded"}' > "$exchange/result.json"
    fi
    exit 0
    ;;
  ps)
    exit 0
    ;;
  rm)
    exit 0
    ;;
esac
exit 1
`
	dockerPath := filepath.Join(bin, "docker")
	if err := os.WriteFile(dockerPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestDockerRunnerStartAndCheckValidateRuntimeAndDefaults(t *testing.T) {
	t.Setenv("GH_TOKEN", "fixture")
	t.Setenv("ANTHROPIC_API_KEY", "fixture-key")

	t.Run("missing runsc fails on start and check", func(t *testing.T) {
		installFakeDockerCLI(t, `{"runc":{"path":"runc"}}`)
		dir := t.TempDir()
		writeConfigFile(t, dir, "runner.token", "token\n")
		path := writeConfigFile(t, dir, "runner.yaml", "control_plane: http://127.0.0.1:1\ntoken_file: runner.token\ndocker:\n  image: ghcr.io/owainlewis/machinist-runner:latest\n  runtime: runsc\n  env: [ANTHROPIC_API_KEY]\n")
		for _, args := range [][]string{
			{"runner", "start", "--config=" + path},
			{"runner", "check", "--repo=owner/repo", "--config=" + path},
		} {
			var stderr bytes.Buffer
			if exitCode := Execute(t.Context(), args, strings.NewReader(""), &bytes.Buffer{}, &stderr, "test"); exitCode != 2 || !strings.Contains(stderr.String(), `"runsc" is not installed`) {
				t.Fatalf("args=%v exit=%d stderr=%q", args, exitCode, stderr.String())
			}
		}
	})

	t.Run("vanilla docker starts and checks with linux runc note", func(t *testing.T) {
		installFakeDockerCLI(t, `{"runc":{"path":"runc"}}`)
		dir := t.TempDir()
		writeConfigFile(t, dir, "runner.token", "token\n")
		path := writeConfigFile(t, dir, "runner.yaml", "control_plane: http://127.0.0.1:1\ntoken_file: runner.token\ndocker:\n  image: ghcr.io/owainlewis/machinist-runner:latest\n  env: [ANTHROPIC_API_KEY]\n")

		var stdout, stderr bytes.Buffer
		if exitCode := Execute(t.Context(), []string{"runner", "check", "--repo=owner/repo", "--config=" + path}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 0 {
			t.Fatalf("check exit=%d stdout=%q stderr=%q", exitCode, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), "ok: a step reached owner/repo on GitHub, with 1 variables from env") {
			t.Fatalf("check stdout=%q", stdout.String())
		}
		if runtime.GOOS == "linux" && (!strings.Contains(stderr.String(), "runc") || !strings.Contains(stderr.String(), "runsc")) {
			t.Fatalf("expected Linux runc note in stderr, got %q", stderr.String())
		}

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		startErr := &cancelOnConnect{cancel: cancel}
		if exitCode := Execute(ctx, []string{"runner", "start", "--config=" + path}, strings.NewReader(""), &bytes.Buffer{}, startErr, "test"); exitCode != 0 {
			t.Fatalf("start exit=%d stderr=%q", exitCode, startErr.String())
		}
	})

	t.Run("installed runsc succeeds on check", func(t *testing.T) {
		installFakeDockerCLI(t, `{"runc":{"path":"runc"},"runsc":{"path":"/usr/bin/runsc"}}`)
		dir := t.TempDir()
		writeConfigFile(t, dir, "runner.token", "token\n")
		path := writeConfigFile(t, dir, "runner.yaml", "control_plane: http://127.0.0.1:1\ntoken_file: runner.token\ndocker:\n  image: ghcr.io/owainlewis/machinist-runner:latest\n  runtime: runsc\n  env: [ANTHROPIC_API_KEY]\n")

		var stdout, stderr bytes.Buffer
		if exitCode := Execute(t.Context(), []string{"runner", "check", "--repo=owner/repo", "--config=" + path}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 0 {
			t.Fatalf("check exit=%d stdout=%q stderr=%q", exitCode, stdout.String(), stderr.String())
		}
		if strings.Contains(stderr.String(), "default runtime (runc)") {
			t.Fatalf("unexpected runc note when runsc is configured: %q", stderr.String())
		}
	})
}

func TestDockerRunnerStartSweepsOrphansAndCheckDoesNot(t *testing.T) {
	t.Setenv("GH_TOKEN", "fixture")
	t.Setenv("ANTHROPIC_API_KEY", "fixture-key")

	dir := t.TempDir()
	dataDir := filepath.Join(dir, ".machinist", "runner")
	runnerID := dockerrunner.RunnerID(dataDir)
	logFile := filepath.Join(t.TempDir(), "docker-calls.log")
	orphanMarker := filepath.Join(t.TempDir(), "orphan-present")
	if err := os.WriteFile(orphanMarker, []byte("alive"), 0o600); err != nil {
		t.Fatal(err)
	}

	bin := t.TempDir()
	script := `#!/bin/sh
printf '%s\n' "$*" >> "` + logFile + `"
case "$1" in
  info)
    printf '%s' '{"runc":{"path":"runc"}}'
    exit 0
    ;;
  ps)
    if [ -f "` + orphanMarker + `" ] && echo "$*" | grep -q -- "label=machinist.managed-by=machinist" && echo "$*" | grep -q -- "label=machinist.runner-id=` + runnerID + `"; then
      printf 'machinist-run_111111111111111111111111\n'
    fi
    exit 0
    ;;
  rm)
    if [ "$3" = "machinist-run_111111111111111111111111" ]; then
      rm -f "` + orphanMarker + `"
    fi
    exit 0
    ;;
  run)
    if echo "$*" | grep -q -- "--entrypoint sh"; then
      printf 'claude\n'
      exit 0
    fi
    exchange=""
    prev=""
    for arg in "$@"; do
      if [ "$prev" = "-v" ]; then
        case "$arg" in
          *:/exchange:rw) exchange="${arg%:/exchange:rw}" ;;
        esac
      fi
      prev="$arg"
    done
    if [ -n "$exchange" ]; then
      printf '{"State":"succeeded"}' > "$exchange/result.json"
    fi
    exit 0
    ;;
esac
exit 1
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var (
		mu              sync.Mutex
		sweptBeforePoll bool
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/runners/poll") {
			_, err := os.Stat(orphanMarker)
			mu.Lock()
			sweptBeforePoll = os.IsNotExist(err)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			cancel()
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	writeConfigFile(t, dir, "runner.token", "token\n")
	cfgPath := writeConfigFile(t, dir, "runner.yaml", "control_plane: "+server.URL+"\ntoken_file: runner.token\ndocker:\n  image: ghcr.io/owainlewis/machinist-runner:latest\n  env: [ANTHROPIC_API_KEY]\n")

	// 1. `machinist runner check` must NOT sweep or remove existing containers.
	var checkOut, checkErr bytes.Buffer
	if exitCode := Execute(t.Context(), []string{"runner", "check", "--repo=owner/repo", "--config=" + cfgPath}, strings.NewReader(""), &checkOut, &checkErr, "test"); exitCode != 0 {
		t.Fatalf("check exit=%d stdout=%q stderr=%q", exitCode, checkOut.String(), checkErr.String())
	}
	if _, err := os.Stat(orphanMarker); err != nil {
		t.Fatalf("runner check removed existing orphan container: %v", err)
	}
	callsAfterCheck, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(callsAfterCheck), "\nps ") || strings.HasPrefix(string(callsAfterCheck), "ps ") || strings.Contains(string(callsAfterCheck), "rm -f machinist-run_111111111111111111111111") {
		t.Fatalf("runner check invoked orphan sweep:\n%s", callsAfterCheck)
	}

	// 2. `machinist runner start` sweeps this runner's orphaned containers before polling.
	var startErr bytes.Buffer
	if exitCode := Execute(ctx, []string{"runner", "start", "--config=" + cfgPath}, strings.NewReader(""), &bytes.Buffer{}, &startErr, "test"); exitCode != 0 {
		t.Fatalf("start exit=%d stderr=%q", exitCode, startErr.String())
	}
	mu.Lock()
	gotSwept := sweptBeforePoll
	mu.Unlock()
	if !gotSwept {
		t.Fatal("runner start did not sweep orphan container before first poll")
	}
	if !strings.Contains(startErr.String(), "removed orphaned docker container machinist-run_111111111111111111111111") {
		t.Fatalf("runner start stderr missing sweep log:\n%s", startErr.String())
	}
}

func TestRunnerStartReadsTokenFileAndStopsOnCancellation(t *testing.T) {
	t.Setenv("GH_TOKEN", "fixture")
	directory := t.TempDir()
	path := writeConfigFile(t, directory, "runner.yaml", runnerConfigBody+"\n")
	var stderr bytes.Buffer
	if exitCode := Execute(t.Context(), []string{"runner", "start", "--config=" + path}, strings.NewReader(""), &bytes.Buffer{}, &stderr, "test"); exitCode != 2 || !strings.Contains(stderr.String(), "runner.token") {
		t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
	}
	writeConfigFile(t, directory, "runner.token", "token\n")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	stderr.Reset()
	if exitCode := Execute(ctx, []string{"runner", "start", "--config=" + path}, strings.NewReader(""), &bytes.Buffer{}, &stderr, "test"); exitCode != 0 {
		t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
	}
}

func TestRunnerCheckRequiresRepository(t *testing.T) {
	var stderr bytes.Buffer
	if exitCode := Execute(t.Context(), []string{"runner", "check"}, strings.NewReader(""), &bytes.Buffer{}, &stderr, "test"); exitCode != 2 || !strings.Contains(stderr.String(), "repo") {
		t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
	}
}

// cancelOnConnect lets runner start finish without contacting a control plane.
type cancelOnConnect struct {
	bytes.Buffer
	cancel context.CancelFunc
}

func (w *cancelOnConnect) Write(body []byte) (int, error) {
	n, err := w.Buffer.Write(body)
	if strings.Contains(w.String(), "runner connecting to") {
		w.cancel()
	}
	return n, err
}

func TestRunnerTokenScopeWarning(t *testing.T) {
	const noWorkflowWarning = "machinist: warning: the GitHub token has no workflow scope, so jobs cannot push changes to .github/workflows/; run gh auth refresh -s workflow\n"
	for _, command := range []string{"check", "start"} {
		for _, test := range []struct{ name, scopes, want string }{
			{"wide", "repo, workflow, delete_repo, admin:public_key", "machinist: warning: the GitHub token has extra scopes: delete_repo, admin:public_key; use a token limited to the repositories the bot works on\n"},
			{"narrow", "repo, workflow", ""},
			{"public", "public_repo, workflow", ""},
			{"no-workflow", "repo", noWorkflowWarning},
			{"wide-no-workflow", "repo, delete_repo", "machinist: warning: the GitHub token has extra scopes: delete_repo; use a token limited to the repositories the bot works on\n" + noWorkflowWarning},
			// GitHub App and fine-grained tokens report no scopes.
			{"fine-grained", "", ""},
			{"lookup-failure", "", ""},
		} {
			t.Run(command+"/"+test.name, func(t *testing.T) {
				github := fakegh.Install(t, "bot")
				if test.scopes != "" {
					github.SetScopes(test.scopes)
				}
				token := "ghp_secretNeverPrintThis"
				t.Setenv("GH_TOKEN", token)
				if test.name == "lookup-failure" {
					github.Fail("bad credentials: " + token)
				}
				directory := t.TempDir()
				path := writeConfigFile(t, directory, "runner.yaml", runnerConfigBody)
				writeConfigFile(t, directory, "runner.token", "runner-token\n")
				// Fail git locally so check cannot reach GitHub, and provide a fake
				// claude stub so host PATH differences do not add a zero-harness warning.
				git := writeConfigFile(t, directory, "bin/git", "#!/bin/sh\nexit 1\n")
				if err := os.Chmod(git, 0o700); err != nil {
					t.Fatal(err)
				}
				claude := writeConfigFile(t, directory, "bin/claude", "#!/bin/sh\nexit 0\n")
				if err := os.Chmod(claude, 0o700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", filepath.Dir(git)+string(os.PathListSeparator)+os.Getenv("PATH"))
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				stderr := &cancelOnConnect{cancel: cancel}
				var stdout bytes.Buffer
				args := []string{"runner", command, "--config=" + path}
				if command == "check" {
					args = append(args, "--repo=owner/repo")
				}
				exitCode := Execute(ctx, args, strings.NewReader(""), &stdout, stderr, "test")
				if command == "start" && exitCode != 0 {
					t.Fatalf("exit = %d, stderr = %s", exitCode, stderr.String())
				}
				var warnings string
				for _, line := range strings.Split(stderr.String(), "\n") {
					if strings.Contains(line, "warning:") {
						warnings += line + "\n"
					}
				}
				if warnings != test.want {
					t.Fatalf("warnings = %q, want %q", warnings, test.want)
				}
				if strings.Contains(stderr.String()+stdout.String(), token) {
					t.Fatal("token printed")
				}
			})
		}
	}
}

func TestRunnerStartDiagnosticsAndMissingEnv(t *testing.T) {
	t.Run("logs discovered harnesses and labels on startup", func(t *testing.T) {
		t.Setenv("GH_TOKEN", "fixture")
		directory := t.TempDir()
		bin := filepath.Join(directory, "bin")
		for _, name := range []string{"claude", "codex"} {
			tool := writeConfigFile(t, directory, "bin/"+name, "#!/bin/sh\nexit 0\n")
			if err := os.Chmod(tool, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", bin)
		path := writeConfigFile(t, directory, "runner.yaml", runnerConfigBody+"labels: [macos, gpu]\n")
		writeConfigFile(t, directory, "runner.token", "token\n")

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stderr := &cancelOnConnect{cancel: cancel}
		if exitCode := Execute(ctx, []string{"runner", "start", "--config=" + path}, strings.NewReader(""), &bytes.Buffer{}, stderr, "test"); exitCode != 0 {
			t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
		}
		out := stderr.String()
		if !strings.Contains(out, "machinist: runner harnesses: claude, codex; labels: gpu, macos") {
			t.Fatalf("stderr = %q", out)
		}
		if strings.Contains(out, "no agent harnesses found") {
			t.Fatalf("unexpected zero-harness warning:\n%s", out)
		}
	})

	t.Run("warns when zero harnesses are found on PATH", func(t *testing.T) {
		t.Setenv("GH_TOKEN", "fixture")
		directory := t.TempDir()
		t.Setenv("PATH", t.TempDir())
		path := writeConfigFile(t, directory, "runner.yaml", runnerConfigBody)
		writeConfigFile(t, directory, "runner.token", "token\n")

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stderr := &cancelOnConnect{cancel: cancel}
		if exitCode := Execute(ctx, []string{"runner", "start", "--config=" + path}, strings.NewReader(""), &bytes.Buffer{}, stderr, "test"); exitCode != 0 {
			t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
		}
		out := stderr.String()
		for _, want := range []string{
			"machinist: runner harnesses: none; labels: none",
			"machinist: warning: no agent harnesses found on PATH (checked: agy, claude, codex, pi)",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("stderr missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("missing env variable error is actionable", func(t *testing.T) {
		t.Setenv("ANTHROPIC_API_KEY", "")
		directory := t.TempDir()
		path := writeConfigFile(t, directory, "runner.yaml", "control_plane: http://127.0.0.1:1\ntoken_file: runner.token\nenv: [ANTHROPIC_API_KEY]\n")
		writeConfigFile(t, directory, "runner.token", "token\n")

		var stderr bytes.Buffer
		exitCode := Execute(t.Context(), []string{"runner", "start", "--config=" + path}, strings.NewReader(""), &bytes.Buffer{}, &stderr, "test")
		if exitCode != 2 {
			t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
		}
		for _, want := range []string{"ANTHROPIC_API_KEY", "runner.yaml", "login: true"} {
			if !strings.Contains(stderr.String(), want) {
				t.Fatalf("stderr missing %q:\n%s", want, stderr.String())
			}
		}
	})
}

// A runner does not know its forge before it polls, so only a token that is
// GitHub's goes to GitHub.
func TestRunnerAsksGitHubAboutOnlyGitHubTokens(t *testing.T) {
	for _, test := range []struct {
		name, token string
		asks        bool
	}{
		{"Gitea token", "0123456789abcdef0123456789abcdef01234567", false},
		{"fine-grained GitHub token", "github_pat_abc", false},
		{"classic GitHub token", "ghp_abc", true},
		{"gh's own login", "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			github := fakegh.Install(t, "bot")
			env := map[string]string{"GH_TOKEN": test.token}
			checkTokenScopes(t.Context(), io.Discard, func(name string) string { return env[name] })
			if asked := len(github.Calls()) > 0; asked != test.asks {
				t.Fatalf("asked GitHub = %v, calls = %q", asked, github.Calls())
			}
		})
	}
}
