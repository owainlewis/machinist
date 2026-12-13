package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	machinistexamples "github.com/owainlewis/machinist/examples"
	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/githubauth"
	"github.com/owainlewis/machinist/internal/tickets"
	"github.com/spf13/cobra"
)

const (
	starterFactory  = "factory"
	runnerTokenFile = config.StateDir + "/runner.token"
	localRunnerName = "local"
	gitignoreFile   = ".gitignore"
	gitignoreEntry  = "/" + config.StateDir + "/"
)

var (
	initialFiles = []string{
		"config.yaml",
		"runner.yaml",
	}
	initHandlePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
)

type initOptions struct {
	repos  []string
	handle string
	login  bool
}

func newInitCommand(options *commandOptions) *cobra.Command {
	var initOpts initOptions
	command := &cobra.Command{
		Use:   "init [directory]",
		Short: "Create the default Machinist configuration in a directory, the current one by default",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			directory := "."
			if len(args) == 1 {
				directory = args[0]
			}
			validated, err := validateInitOptions(initOpts, command.Flags().Changed("handle"))
			if err != nil {
				return err
			}
			return initializeMachinist(command.Context(), directory, validated, options.stdout)
		},
	}
	command.Flags().StringSliceVar(&initOpts.repos, "repo", nil, "GitHub repository to allow, as owner/name (repeatable)")
	command.Flags().StringVar(&initOpts.handle, "handle", "", "GitHub login that commits and comments are made under")
	command.Flags().BoolVar(&initOpts.login, "login", false, "configure runner.yaml with env: [] and login: true to use a local CLI login")
	return command
}

func validateInitOptions(opts initOptions, handleChanged bool) (initOptions, error) {
	cleaned := initOptions{login: opts.login}
	handle := strings.TrimSpace(opts.handle)
	if handleChanged || handle != "" {
		if !initHandlePattern.MatchString(handle) {
			return initOptions{}, fmt.Errorf("invalid --handle %q: expected a GitHub login", opts.handle)
		}
		cleaned.handle = handle
	}
	if len(opts.repos) > 0 {
		repos := make([]string, 0, len(opts.repos))
		for _, raw := range opts.repos {
			repo := strings.TrimSpace(raw)
			if !githubauth.ValidRepositoryName(repo) || strings.Contains(repo, "..") {
				return initOptions{}, fmt.Errorf("invalid --repo %q: expected owner/name", raw)
			}
			if slices.ContainsFunc(repos, func(existing string) bool { return strings.EqualFold(existing, repo) }) {
				continue
			}
			repos = append(repos, repo)
		}
		cleaned.repos = repos
	}
	return cleaned, nil
}

// initializeMachinist writes the configuration and factory, which belong in
// git, and the state directory, which does not.
func initializeMachinist(ctx context.Context, rawDirectory string, initOpts initOptions, output io.Writer) error {
	directory, err := filepath.Abs(rawDirectory)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", rawDirectory, err)
	}
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return fmt.Errorf("create directory %s: %w", directory, err)
	}
	if err := ensureDirectory(filepath.Join(directory, config.StateDir)); err != nil {
		return err
	}
	if err := ignoreStateDirectory(directory, output); err != nil {
		return err
	}

	keptFiles := map[string]bool{}
	for _, name := range initialFiles {
		body, err := machinistexamples.Files.ReadFile(name)
		if err != nil {
			return fmt.Errorf("read default %s: %w", name, err)
		}
		body, err = customizeInitialFile(name, body, initOpts)
		if err != nil {
			return err
		}
		created, err := installFile(directory, name, body, output)
		if err != nil {
			return err
		}
		if !created {
			keptFiles[name] = true
		}
	}
	if err := installFactory(directory, output); err != nil {
		return err
	}
	if err := installRunnerToken(ctx, directory, output); err != nil {
		return err
	}
	if keptFiles["config.yaml"] && (initOpts.handle != "" || len(initOpts.repos) > 0) {
		fmt.Fprintln(output, "note: config.yaml already existed, so --handle/--repo flags were not applied")
	}
	if keptFiles["runner.yaml"] && initOpts.login {
		fmt.Fprintln(output, "note: runner.yaml already existed, so --login was not applied")
	}
	fmt.Fprintf(output, "Machinist configuration is ready in %s\n", directory)
	fmt.Fprintf(output, "Commit config.yaml, runner.yaml and factory/. %s/ holds the database and tokens and stays out of git.\n", config.StateDir)
	printInitNextSteps(output, rawDirectory, directory, initOpts, keptFiles)
	return nil
}

func customizeInitialFile(name string, body []byte, opts initOptions) ([]byte, error) {
	switch name {
	case "config.yaml":
		return customizeInitConfig(body, opts)
	case "runner.yaml":
		return customizeInitRunner(body, opts)
	default:
		return body, nil
	}
}

func customizeInitConfig(body []byte, opts initOptions) ([]byte, error) {
	if opts.handle != "" {
		target := []byte("\n  handle: machinist-bot\n")
		if !bytes.Contains(body, target) {
			return nil, errors.New("customize config.yaml: default github.handle placeholder not found")
		}
		body = bytes.Replace(body, target, []byte("\n  handle: "+opts.handle+"\n"), 1)
	}
	if len(opts.repos) > 0 {
		target := []byte("\n  repositories: []\n")
		if !bytes.Contains(body, target) {
			return nil, errors.New("customize config.yaml: default github.repositories placeholder not found")
		}
		body = bytes.Replace(body, target, []byte("\n  repositories: ["+strings.Join(opts.repos, ", ")+"]\n"), 1)
	}
	return body, nil
}

func customizeInitRunner(body []byte, opts initOptions) ([]byte, error) {
	if !opts.login {
		return body, nil
	}
	envTarget := []byte("\nenv: [ANTHROPIC_API_KEY]\n")
	if !bytes.Contains(body, envTarget) {
		return nil, errors.New("customize runner.yaml: default env placeholder not found")
	}
	body = bytes.Replace(body, envTarget, []byte("\nenv: []\n"), 1)
	loginTarget := []byte("\n# login: true\n")
	if !bytes.Contains(body, loginTarget) {
		return nil, errors.New("customize runner.yaml: default login placeholder not found")
	}
	body = bytes.Replace(body, loginTarget, []byte("\nlogin: true\n"), 1)
	return body, nil
}

func printInitNextSteps(output io.Writer, rawDirectory, directory string, opts initOptions, keptFiles map[string]bool) {
	fmt.Fprintln(output, "\nNext steps:")
	step := 1
	cwd, cwdErr := os.Getwd()
	sameDir := rawDirectory == "." || (cwdErr == nil && filepath.Clean(cwd) == filepath.Clean(directory))
	if !sameDir {
		target := rawDirectory
		if strings.ContainsAny(target, " \t'\"\\") {
			target = fmt.Sprintf("%q", target)
		}
		fmt.Fprintf(output, "  %d. Enter the configuration directory:\n       cd %s\n", step, target)
		step++
	}
	effectiveOpts := opts
	if keptFiles["config.yaml"] {
		effectiveOpts.handle = ""
		effectiveOpts.repos = nil
	}
	if keptFiles["runner.yaml"] {
		effectiveOpts.login = false
	}
	if note := initConfigStepNote(effectiveOpts); note != "" {
		fmt.Fprintf(output, "  %d. %s\n", step, note)
		step++
	}
	fmt.Fprintf(output, "  %d. Create an operator token to sign in:\n       machinist token create \"$USER\"\n", step)
	step++
	fmt.Fprintf(output, "  %d. Start the control plane:\n       GH_TOKEN=$(gh auth token) machinist start\n", step)
	step++
	fmt.Fprintf(output, "  %d. In another terminal, start the local runner:\n       GH_TOKEN=$(gh auth token) machinist runner start\n", step)
}

func initConfigStepNote(opts initOptions) string {
	needHandle := opts.handle == ""
	needRepo := len(opts.repos) == 0
	needRunner := !opts.login

	var configPart string
	switch {
	case needHandle && needRepo:
		configPart = "Set github.handle and repositories in config.yaml"
	case needHandle:
		configPart = "Set github.handle in config.yaml"
	case needRepo:
		configPart = "Set github.repositories in config.yaml"
	}
	switch {
	case configPart != "" && needRunner:
		return configPart + ", and configure env (or set env: [] and login: true) in runner.yaml."
	case configPart != "":
		return configPart + "."
	case needRunner:
		return "Export ANTHROPIC_API_KEY for the runner, or set env: [] and login: true in runner.yaml to use a local CLI login."
	default:
		return ""
	}
}

// ignoreStateDirectory adds the state directory to .gitignore, so the database
// and tokens are never committed with the configuration.
func ignoreStateDirectory(directory string, output io.Writer) error {
	path := filepath.Join(directory, gitignoreFile)
	body, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read %s: %w", gitignoreFile, err)
	}
	for _, line := range strings.Split(string(body), "\n") {
		switch strings.TrimSpace(line) {
		case gitignoreEntry, strings.TrimPrefix(gitignoreEntry, "/"), strings.Trim(gitignoreEntry, "/"), "/" + config.StateDir:
			return nil
		}
	}
	if len(body) > 0 && !strings.HasSuffix(string(body), "\n") {
		body = append(body, '\n')
	}
	body = append(body, gitignoreEntry+"\n"...)
	if err := os.WriteFile(path, body, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", gitignoreFile, err)
	}
	fmt.Fprintf(output, "added %s to %s\n", gitignoreEntry, gitignoreFile)
	return nil
}

// installFactory copies the starter factory without replacing the team's files
// and records the shipped file hashes in factory/manifest.yaml.
func installFactory(directory string, output io.Writer) error {
	factoryDir := filepath.Join(directory, starterFactory)
	if err := ensureDirectory(factoryDir); err != nil {
		return err
	}
	layout, err := factory.DetectLayout(factoryDir)
	if err != nil {
		return err
	}
	shipped := factory.Shipped()
	keptConsolidated := false
	if err := fs.WalkDir(shipped, ".", func(rel string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if rel == "." || rel == "pipelines" || rel == "presets" {
				// Avoid creating an empty factory/pipelines or factory/presets
				// directory on legacy or consolidated installations; parent
				// directories are created when a file is actually installed.
				return nil
			}
			return ensureDirectory(filepath.Join(factoryDir, filepath.FromSlash(rel)))
		}
		// Never introduce competing directory pipeline files into a consolidated factory.
		if layout == factory.LayoutConsolidated && (strings.HasPrefix(rel, "pipelines/") || strings.HasPrefix(rel, "presets/")) {
			if !keptConsolidated {
				fmt.Fprintf(output, "kept %s/%s\n", starterFactory, factory.FactoryFileName)
				keptConsolidated = true
			}
			return nil
		}
		// Never introduce a competing factory.yaml into a directory-layout factory.
		if layout == factory.LayoutDirectory && rel == factory.FactoryFileName {
			for _, existingRel := range []string{"pipelines/default.yaml", "presets/default.yaml"} {
				existingPath := filepath.Join(factoryDir, filepath.FromSlash(existingRel))
				if info, statErr := os.Lstat(existingPath); statErr == nil {
					if !info.Mode().IsRegular() {
						return fmt.Errorf("%s/%s already exists and is not a regular file", starterFactory, existingRel)
					}
					fmt.Fprintf(output, "kept %s/%s\n", starterFactory, existingRel)
				} else if !errors.Is(statErr, fs.ErrNotExist) {
					return fmt.Errorf("inspect existing %s/%s: %w", starterFactory, existingRel, statErr)
				}
			}
			return nil
		}
		// If this is a legacy factory/presets/ installation, keep the existing
		// preset file instead of creating a conflicting factory/pipelines/ copy.
		if rest, ok := strings.CutPrefix(rel, "pipelines/"); ok {
			targetPath := filepath.Join(factoryDir, filepath.FromSlash(rel))
			if _, statErr := os.Lstat(targetPath); errors.Is(statErr, fs.ErrNotExist) {
				legacyRel := "presets/" + rest
				legacyPath := filepath.Join(factoryDir, filepath.FromSlash(legacyRel))
				if info, legacyErr := os.Lstat(legacyPath); legacyErr == nil {
					if !info.Mode().IsRegular() {
						return fmt.Errorf("%s/%s already exists and is not a regular file", starterFactory, legacyRel)
					}
					fmt.Fprintf(output, "kept %s/%s\n", starterFactory, legacyRel)
					return nil
				} else if !errors.Is(legacyErr, fs.ErrNotExist) {
					return fmt.Errorf("inspect existing %s/%s: %w", starterFactory, legacyRel, legacyErr)
				}
			} else if statErr != nil {
				return fmt.Errorf("inspect existing %s/%s: %w", starterFactory, rel, statErr)
			}
		}
		parent := filepath.Dir(filepath.Join(factoryDir, filepath.FromSlash(rel)))
		if err := ensureDirectory(parent); err != nil {
			return err
		}
		body, err := fs.ReadFile(shipped, rel)
		if err != nil {
			return fmt.Errorf("read default %s/%s: %w", starterFactory, rel, err)
		}
		installRel := starterFactory + "/" + rel
		if _, err := installFile(directory, installRel, body, output); err != nil {
			return err
		}
		// Scripts are executable, so they can be run by hand too.
		if strings.HasPrefix(rel, "scripts/") {
			return os.Chmod(filepath.Join(directory, filepath.FromSlash(installRel)), 0o700)
		}
		return nil
	}); err != nil {
		return err
	}
	written, err := factory.InitManifest(factoryDir)
	if err != nil {
		return err
	}
	if written {
		fmt.Fprintf(output, "created %s/%s\n", starterFactory, factory.ManifestName)
	}
	return nil
}

// installRunnerToken makes the token the local runner starts with. A token named
// local whose file was lost can never be read again, so it is replaced.
func installRunnerToken(ctx context.Context, directory string, output io.Writer) error {
	path := filepath.Join(directory, runnerTokenFile)
	if _, err := os.Lstat(path); err == nil {
		fmt.Fprintf(output, "kept %s\n", runnerTokenFile)
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("inspect existing %s: %w", runnerTokenFile, err)
	}
	machinistConfig, err := config.LoadConfig(filepath.Join(directory, "config.yaml"))
	if err != nil {
		return err
	}
	store, err := tickets.Open(machinistConfig.Server.Database)
	if err != nil {
		return err
	}
	defer store.Close()
	token, err := store.CreateToken(ctx, localRunnerName, tickets.RoleRunner)
	if errors.Is(err, tickets.ErrTokenExists) {
		if err = store.RevokeToken(ctx, localRunnerName); err == nil {
			token, err = store.CreateToken(ctx, localRunnerName, tickets.RoleRunner)
		}
	}
	if err != nil {
		return fmt.Errorf("create runner token: %w", err)
	}
	_, err = installFile(directory, runnerTokenFile, []byte(token+"\n"), output)
	return err
}

func installFile(root, name string, body []byte, output io.Writer) (bool, error) {
	path := filepath.Join(root, filepath.FromSlash(name))
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		info, statErr := os.Lstat(path)
		if statErr != nil {
			return false, fmt.Errorf("inspect existing %s: %w", name, statErr)
		}
		if !info.Mode().IsRegular() {
			return false, fmt.Errorf("%s already exists and is not a regular file", name)
		}
		fmt.Fprintf(output, "kept %s\n", name)
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("create %s: %w", name, err)
	}
	written, writeErr := file.Write(body)
	if writeErr == nil && written != len(body) {
		writeErr = io.ErrShortWrite
	}
	if closeErr := file.Close(); writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		_ = os.Remove(path)
		return false, fmt.Errorf("write %s: %w", name, writeErr)
	}
	fmt.Fprintf(output, "created %s\n", name)
	return true, nil
}

func ensureDirectory(path string) error {
	err := os.Mkdir(path, 0o700)
	if err == nil {
		return nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("create directory %s: %w", path, err)
	}
	info, statErr := os.Lstat(path)
	if statErr != nil {
		return fmt.Errorf("inspect existing directory %s: %w", path, statErr)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s already exists and is not a directory", path)
	}
	return nil
}
