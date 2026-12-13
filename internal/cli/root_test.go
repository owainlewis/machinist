package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	machinistexamples "github.com/owainlewis/machinist/examples"
	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/githubapp"
	"github.com/owainlewis/machinist/internal/tickets"
)

// inTempDirectory runs the test from an empty directory, with an empty home.
func inTempDirectory(t *testing.T) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	directory := t.TempDir()
	t.Chdir(directory)
	return directory
}

func TestInitInstallsDefaultConfiguration(t *testing.T) {
	directory := inTempDirectory(t)
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &stdout, &stderr, "test")
	if exitCode != 0 {
		t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
	}
	installed := regularFiles(t, directory)
	for _, name := range []string{
		"config.yaml", "runner.yaml", ".machinist/runner.token", ".gitignore",
		"factory/factory.yaml", "factory/prompts/rules.md", "factory/prompts/merge-policy.md", "factory/agents/implement.md", "factory/agents/review.md", "factory/agents/revise.md", "factory/agents/publish.md", "factory/agents/merge-gate.md", "factory/scripts/checkout.sh", "factory/scripts/review.sh", "factory/scripts/revise.sh", "factory/scripts/publish.sh", "factory/scripts/merge-gate.sh",
	} {
		if !slices.Contains(installed, name) {
			t.Fatalf("%s is missing from %q", name, installed)
		}
	}
	for _, name := range installed {
		if strings.HasPrefix(name, "factory/pipelines/") {
			t.Fatalf("fresh init should not create directory factory/pipelines file: %s", name)
		}
		if strings.HasPrefix(name, "factory/presets/") {
			t.Fatalf("fresh init should not create legacy factory/presets file: %s", name)
		}
	}
	for _, legacyDir := range []string{"pipelines", "presets"} {
		if _, err := os.Stat(filepath.Join(directory, "factory", legacyDir)); !os.IsNotExist(err) {
			t.Fatalf("fresh init should not create factory/%s directory: err=%v", legacyDir, err)
		}
	}
	assertStarterFactoryAndTokenWork(t, directory)
	for _, args := range [][]string{{"factory", "validate"}, {"factory", "validate", filepath.Join(directory, "factory")}} {
		var valOut, valErr bytes.Buffer
		if code := Execute(t.Context(), args, strings.NewReader(""), &valOut, &valErr, "test"); code != 0 {
			t.Fatalf("args %v exit=%d stderr=%q", args, code, valErr.String())
		}
	}

	// Repeating init is safe and idempotent.
	var reinitOut, reinitErr bytes.Buffer
	if code := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &reinitOut, &reinitErr, "test"); code != 0 {
		t.Fatalf("re-init exit=%d stderr=%q", code, reinitErr.String())
	}
	if !strings.Contains(reinitOut.String(), "kept factory/factory.yaml") {
		t.Fatalf("re-init stdout missing kept factory/factory.yaml:\n%s", reinitOut.String())
	}
	for _, legacyDir := range []string{"pipelines", "presets"} {
		if _, err := os.Stat(filepath.Join(directory, "factory", legacyDir)); !os.IsNotExist(err) {
			t.Fatalf("re-init created factory/%s directory: err=%v", legacyDir, err)
		}
	}
	want, err := machinistexamples.Files.ReadFile("config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "config.yaml")
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("installed config.yaml does not match its default")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode for %s = %o, want 600", path, info.Mode().Perm())
	}
	state := filepath.Join(directory, ".machinist")
	if info, err := os.Stat(state); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("state directory = %v, err = %v, want mode 700", info, err)
	}
	if ignore, err := os.ReadFile(filepath.Join(directory, ".gitignore")); err != nil || string(ignore) != "/.machinist/\n" {
		t.Fatalf(".gitignore = %q, err = %v", ignore, err)
	}
	if _, err := os.Stat(filepath.Join(state, "tickets.db")); err != nil {
		t.Fatalf("database is not in the state directory: %v", err)
	}
	if _, err := config.LoadConfig(path); err != nil {
		t.Fatalf("load installed configuration: %v", err)
	}
	wantRunner, err := machinistexamples.Files.ReadFile("runner.yaml")
	if err != nil {
		t.Fatal(err)
	}
	gotRunner, err := os.ReadFile(filepath.Join(directory, "runner.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotRunner, wantRunner) {
		t.Fatal("installed runner.yaml does not match its default")
	}
	for _, wantText := range []string{
		"created config.yaml",
		"Set github.handle and repositories in config.yaml",
		`machinist token create "$USER"`,
		"GH_TOKEN=$(gh auth token) machinist start",
		"GH_TOKEN=$(gh auth token) machinist runner start",
	} {
		if !strings.Contains(stdout.String(), wantText) {
			t.Fatalf("stdout missing %q:\n%s", wantText, stdout.String())
		}
	}
}

func TestInitFlagsPrePopulateConfigAndRunner(t *testing.T) {
	t.Run("all flags produce ready-to-run files and copy-paste next steps", func(t *testing.T) {
		directory := inTempDirectory(t)
		var stdout, stderr bytes.Buffer

		exitCode := Execute(t.Context(), []string{"init", "--repo", "owner/name", "--handle", "bot", "--login"}, strings.NewReader(""), &stdout, &stderr, "test")
		if exitCode != 0 {
			t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
		}
		cfg, err := config.LoadConfig(filepath.Join(directory, "config.yaml"))
		if err != nil {
			t.Fatalf("load config.yaml: %v", err)
		}
		if cfg.GitHub.Handle != "bot" {
			t.Fatalf("handle = %q, want bot", cfg.GitHub.Handle)
		}
		if !slices.Equal(cfg.GitHub.Repositories, []string{"owner/name"}) {
			t.Fatalf("repositories = %v, want [owner/name]", cfg.GitHub.Repositories)
		}
		runnerCfg, err := config.LoadRunner(filepath.Join(directory, "runner.yaml"))
		if err != nil {
			t.Fatalf("load runner.yaml: %v", err)
		}
		if !runnerCfg.Login || len(runnerCfg.Env) != 0 {
			t.Fatalf("runner login = %v, env = %v, want login=true and empty env", runnerCfg.Login, runnerCfg.Env)
		}
		out := stdout.String()
		for _, wantText := range []string{
			"1. Create an operator token to sign in:",
			`machinist token create "$USER"`,
			"2. Start the control plane:",
			"GH_TOKEN=$(gh auth token) machinist start",
			"3. In another terminal, start the local runner:",
			"GH_TOKEN=$(gh auth token) machinist runner start",
		} {
			if !strings.Contains(out, wantText) {
				t.Fatalf("stdout missing %q:\n%s", wantText, out)
			}
		}
		if strings.Contains(out, "Set github.handle") || strings.Contains(out, "ANTHROPIC_API_KEY") {
			t.Fatalf("ready-to-run init should not ask user to edit config/runner:\n%s", out)
		}
	})

	t.Run("repeatable repo deduplicates case-insensitively and preserves order", func(t *testing.T) {
		directory := inTempDirectory(t)
		var stdout, stderr bytes.Buffer

		exitCode := Execute(t.Context(), []string{"init", "--repo", "owner/one", "--repo", "owner/two", "--repo", "OWNER/ONE"}, strings.NewReader(""), &stdout, &stderr, "test")
		if exitCode != 0 {
			t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
		}
		cfg, err := config.LoadConfig(filepath.Join(directory, "config.yaml"))
		if err != nil {
			t.Fatalf("load config.yaml: %v", err)
		}
		if !slices.Equal(cfg.GitHub.Repositories, []string{"owner/one", "owner/two"}) {
			t.Fatalf("repositories = %v, want [owner/one owner/two]", cfg.GitHub.Repositories)
		}
		if !strings.Contains(stdout.String(), "Set github.handle in config.yaml") {
			t.Fatalf("stdout = %q", stdout.String())
		}
	})

	t.Run("named directory includes cd step", func(t *testing.T) {
		inTempDirectory(t)
		var stdout, stderr bytes.Buffer

		exitCode := Execute(t.Context(), []string{"init", "my-machinist", "--repo", "owner/name", "--handle", "bot", "--login"}, strings.NewReader(""), &stdout, &stderr, "test")
		if exitCode != 0 {
			t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
		}
		if !strings.Contains(stdout.String(), "1. Enter the configuration directory:\n       cd my-machinist\n") {
			t.Fatalf("stdout missing cd step:\n%s", stdout.String())
		}
	})

	t.Run("invalid flags fail before creating files", func(t *testing.T) {
		for _, test := range []struct {
			name string
			args []string
			want string
		}{
			{name: "bad repo format", args: []string{"init", "--repo", "not-a-repo"}, want: "invalid --repo"},
			{name: "repo with dotdot", args: []string{"init", "--repo", "owner/a..b"}, want: "invalid --repo"},
			{name: "empty handle", args: []string{"init", "--handle", ""}, want: "invalid --handle"},
			{name: "handle with spaces", args: []string{"init", "--handle", "bad handle"}, want: "invalid --handle"},
			{name: "handle with slash", args: []string{"init", "--handle", "owner/bot"}, want: "invalid --handle"},
		} {
			t.Run(test.name, func(t *testing.T) {
				directory := inTempDirectory(t)
				var stderr bytes.Buffer
				exitCode := Execute(t.Context(), test.args, strings.NewReader(""), &bytes.Buffer{}, &stderr, "test")
				if exitCode != 2 || !strings.Contains(stderr.String(), test.want) {
					t.Fatalf("exit code = %d, stderr = %q, want substring %q", exitCode, stderr.String(), test.want)
				}
				if _, err := os.Stat(filepath.Join(directory, "config.yaml")); !os.IsNotExist(err) {
					t.Fatalf("init created config.yaml despite invalid flag: err = %v", err)
				}
			})
		}
	})
}

func TestInitLeavesLegacyFactoryDirectoryUntouched(t *testing.T) {
	directory := inTempDirectory(t)
	home := os.Getenv("HOME")
	legacyDirectory := filepath.Join(home, ".factory")
	if err := os.Mkdir(legacyDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	legacyPath := filepath.Join(legacyDirectory, "config.yaml")
	legacyBody := []byte("incompatible legacy configuration\n")
	if err := os.WriteFile(legacyPath, legacyBody, 0o600); err != nil {
		t.Fatal(err)
	}

	var stderr bytes.Buffer
	if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &bytes.Buffer{}, &stderr, "test"); exitCode != 0 {
		t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
	}
	got, err := os.ReadFile(legacyPath)
	if err != nil {
		t.Fatalf("read legacy configuration: %v", err)
	}
	if !bytes.Equal(got, legacyBody) {
		t.Fatalf("legacy configuration changed: %q", got)
	}
	if _, err := os.Stat(filepath.Join(directory, "config.yaml")); err != nil {
		t.Fatalf("Machinist configuration was not created: %v", err)
	}
}

func TestInitKeepsExistingFilesAndRestoresMissingDefaults(t *testing.T) {
	directory := inTempDirectory(t)
	if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "test"); exitCode != 0 {
		t.Fatalf("first init exit code = %d", exitCode)
	}
	path := filepath.Join(directory, "config.yaml")
	if err := os.WriteFile(path, []byte("custom config\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout bytes.Buffer
	if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &stdout, &bytes.Buffer{}, "test"); exitCode != 0 {
		t.Fatalf("second init exit code = %d", exitCode)
	}
	if got, _ := os.ReadFile(path); string(got) != "custom config\n" {
		t.Fatalf("init changed the existing file: %q", got)
	}
	if !strings.Contains(stdout.String(), "kept config.yaml") {
		t.Fatalf("stdout = %q", stdout.String())
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &stdout, &bytes.Buffer{}, "test"); exitCode != 0 {
		t.Fatalf("third init exit code = %d", exitCode)
	}
	if !strings.Contains(stdout.String(), "created config.yaml") {
		t.Fatalf("missing default not restored: %q", stdout.String())
	}
}

func assertStarterFactoryAndTokenWork(t *testing.T, directory string) {
	t.Helper()
	loaded, err := factory.Load(filepath.Join(directory, "factory"))
	if err != nil {
		t.Fatal(err)
	}
	if err := loaded.Validate("default", nil); err != nil {
		t.Fatal(err)
	}
	if loaded.SchemaVersion != factory.FactorySchemaVersion {
		t.Fatalf("SchemaVersion = %q, want %q", loaded.SchemaVersion, factory.FactorySchemaVersion)
	}
	if len(loaded.Presets["default"].Steps) != 5 || len(loaded.Presets) != 1 || len(loaded.Automations) != 0 {
		t.Fatalf("factory = %+v", loaded)
	}
	// A GitHub App token lasts an hour, and the control plane refuses a preset
	// that could outlive it.
	if timeout := loaded.Presets["default"].Timeout; timeout == 0 || timeout > githubapp.TokenLifetime {
		t.Fatalf("default preset timeout = %s, want at most %s", timeout, githubapp.TokenLifetime)
	}
	machinistConfig, err := config.LoadConfig(filepath.Join(directory, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := tickets.Open(machinistConfig.Server.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	token, err := os.ReadFile(filepath.Join(directory, ".machinist", "runner.token"))
	if err != nil {
		t.Fatal(err)
	}
	if name, role, err := store.TokenName(t.Context(), strings.TrimSpace(string(token))); err != nil || name != "local" || role != tickets.RoleRunner {
		t.Fatalf("name = %q, err = %v", name, err)
	}
	info, err := os.Stat(filepath.Join(directory, ".machinist", "runner.token"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("info = %v, err = %v", info, err)
	}
	if _, err := config.LoadRunner(filepath.Join(directory, "runner.yaml")); err != nil {
		t.Fatal(err)
	}
}

func TestInitReplacesALostRunnerToken(t *testing.T) {
	directory := inTempDirectory(t)
	for range 2 {
		if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "test"); exitCode != 0 {
			t.Fatalf("exit code = %d", exitCode)
		}
		if err := os.Remove(filepath.Join(directory, ".machinist", "runner.token")); err != nil {
			t.Fatal(err)
		}
	}
	if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "test"); exitCode != 0 {
		t.Fatalf("exit code = %d", exitCode)
	}
	assertStarterFactoryAndTokenWork(t, directory)
}

func regularFiles(t *testing.T, root string) []string {
	t.Helper()
	files := []string{}
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(relative))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

func TestInitRejectsExistingNonFile(t *testing.T) {
	for _, test := range []struct {
		name  string
		setup func(*testing.T, string)
	}{
		{name: "directory", setup: func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "symlink", setup: func(t *testing.T, path string) {
			target := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(target, []byte("custom\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "broken symlink", setup: func(t *testing.T, path string) {
			if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), path); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := inTempDirectory(t)
			test.setup(t, filepath.Join(directory, "config.yaml"))

			var stdout bytes.Buffer
			var stderr bytes.Buffer
			exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &stdout, &stderr, "test")
			if exitCode != 2 || !strings.Contains(stderr.String(), "config.yaml already exists and is not a regular file") {
				t.Fatalf("exit code = %d, stdout = %q, stderr = %q", exitCode, stdout.String(), stderr.String())
			}
			if strings.Contains(stdout.String(), "configuration is ready") {
				t.Fatalf("init reported success for an unusable configuration: %q", stdout.String())
			}
		})
	}
}

func TestInitRejectsSymlinkedSetupDirectories(t *testing.T) {
	for _, name := range []string{".machinist"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(inTempDirectory(t), name)
			external := t.TempDir()
			if err := os.Symlink(external, path); err != nil {
				t.Fatal(err)
			}

			var stdout bytes.Buffer
			var stderr bytes.Buffer
			exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &stdout, &stderr, "test")
			if exitCode != 2 || !strings.Contains(stderr.String(), "already exists and is not a directory") {
				t.Fatalf("exit code = %d, stdout = %q, stderr = %q", exitCode, stdout.String(), stderr.String())
			}
			entries, err := os.ReadDir(external)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("init wrote outside its setup directory: %#v", entries)
			}
		})
	}
}

func TestInitWritesToTheNamedDirectory(t *testing.T) {
	working := inTempDirectory(t)
	var stdout bytes.Buffer
	if exitCode := Execute(t.Context(), []string{"init", "deploy/machinist"}, strings.NewReader(""), &stdout, &bytes.Buffer{}, "test"); exitCode != 0 {
		t.Fatalf("exit code = %d, stdout = %q", exitCode, stdout.String())
	}
	directory := filepath.Join(working, "deploy", "machinist")
	assertStarterFactoryAndTokenWork(t, directory)
	if _, err := os.Stat(filepath.Join(working, "config.yaml")); err == nil {
		t.Fatal("init wrote to the current directory instead of the named one")
	}
}

func TestInitAddsTheStateDirectoryToAnExistingGitignoreOnce(t *testing.T) {
	directory := inTempDirectory(t)
	path := filepath.Join(directory, ".gitignore")
	if err := os.WriteFile(path, []byte("node_modules"), 0o644); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "test"); exitCode != 0 {
			t.Fatalf("exit code = %d", exitCode)
		}
	}
	if got, _ := os.ReadFile(path); string(got) != "node_modules\n/.machinist/\n" {
		t.Fatalf(".gitignore = %q", got)
	}
}

func TestCommandsReadConfigurationFromTheCurrentDirectory(t *testing.T) {
	inTempDirectory(t)
	if exitCode := Execute(t.Context(), []string{"init"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "test"); exitCode != 0 {
		t.Fatalf("init exit code = %d", exitCode)
	}
	var stdout, stderr bytes.Buffer
	if exitCode := Execute(t.Context(), []string{"token", "create", "someone"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 0 {
		t.Fatalf("token create exit code = %d, stderr = %q", exitCode, stderr.String())
	}
}

func TestCommandsExplainAMissingConfiguration(t *testing.T) {
	inTempDirectory(t)
	old := filepath.Join(os.Getenv("HOME"), ".machinist")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "config.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	exitCode := Execute(t.Context(), []string{"token", "create", "someone"}, strings.NewReader(""), &bytes.Buffer{}, &stderr, "test")
	if exitCode == 0 || !strings.Contains(stderr.String(), "no config.yaml in") || !strings.Contains(stderr.String(), "machinist init") || !strings.Contains(stderr.String(), "Older versions kept it in "+old) {
		t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
	}
}

func TestVersion(t *testing.T) {
	var stdout bytes.Buffer
	if exitCode := Execute(t.Context(), []string{"version"}, strings.NewReader(""), &stdout, &bytes.Buffer{}, "v1.2.3"); exitCode != 0 {
		t.Fatalf("exit code = %d", exitCode)
	}
	if stdout.String() != "v1.2.3\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestRemovedCommandsAreUnknown(t *testing.T) {
	for _, name := range []string{"run", "submit", "worker"} {
		var stderr bytes.Buffer
		if exitCode := Execute(t.Context(), []string{name}, strings.NewReader(""), &bytes.Buffer{}, &stderr, "test"); exitCode != 2 || !strings.Contains(stderr.String(), "unknown command") {
			t.Fatalf("%s: exit code = %d, stderr = %q", name, exitCode, stderr.String())
		}
	}
}

func TestKubernetesCommandReadsRunnerConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runner.yaml")
	if err := os.WriteFile(path, []byte("executors:\n  codex:\n    command: [codex]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	exitCode := Execute(t.Context(), []string{"kubernetes", "install", "--config=" + path}, strings.NewReader(""), &bytes.Buffer{}, &stderr, "test")
	if exitCode != 2 || !strings.Contains(stderr.String(), "unknown key executors") {
		t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
	}
}

func TestUpdateCommandFlagsAndUpgradeAlias(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if exitCode := Execute(t.Context(), []string{"upgrade", "--help"}, strings.NewReader(""), &stdout, &stderr, "test"); exitCode != 0 {
		t.Fatalf("upgrade --help exit code = %d, stderr = %q", exitCode, stderr.String())
	}
	if !strings.Contains(stdout.String(), "--nightly") || !strings.Contains(stdout.String(), "--channel") {
		t.Fatalf("upgrade --help stdout = %q", stdout.String())
	}

	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{
			name: "nightly conflicts with channel stable",
			args: []string{"update", "--nightly", "--channel=stable"},
			want: "cannot combine --nightly with --channel=stable",
		},
		{
			name: "upgrade nightly conflicts with version",
			args: []string{"upgrade", "--nightly", "--version=v0.5.0"},
			want: "cannot combine --version with --nightly",
		},
		{
			name: "channel nightly conflicts with version",
			args: []string{"update", "--channel=nightly", "--version=v0.5.0"},
			want: "cannot combine --version with --nightly",
		},
		{
			name: "invalid channel",
			args: []string{"update", "--channel=beta"},
			want: "invalid release channel",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var errOut bytes.Buffer
			exitCode := Execute(t.Context(), test.args, strings.NewReader(""), &bytes.Buffer{}, &errOut, "test")
			if exitCode != 2 || !strings.Contains(errOut.String(), test.want) {
				t.Fatalf("exit code = %d, stderr = %q, want substring %q", exitCode, errOut.String(), test.want)
			}
		})
	}
}
