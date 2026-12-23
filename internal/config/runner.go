package config

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	defaultRunnerData  = StateDir + "/runner"
	defaultRunnerToken = StateDir + "/runner.token"
)

var (
	environmentName    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	runnerLabelPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
)

// NormalizeLabels trims, lowercases, validates, deduplicates, and sorts runner
// or runs_on labels. Empty input returns nil.
func NormalizeLabels(labels []string) ([]string, error) {
	if len(labels) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(labels))
	normalized := make([]string, 0, len(labels))
	for _, raw := range labels {
		label := strings.ToLower(strings.TrimSpace(raw))
		if !runnerLabelPattern.MatchString(label) {
			return nil, fmt.Errorf("invalid label %q: must start with a letter or digit and contain only letters, digits, dots, hyphens and underscores", raw)
		}
		if _, ok := seen[label]; ok {
			continue
		}
		seen[label] = struct{}{}
		normalized = append(normalized, label)
	}
	slices.Sort(normalized)
	return normalized, nil
}

// Runner is the configuration of one machine or cluster that runs steps.
type Runner struct {
	Investigations bool        `yaml:"investigations"`
	Kubernetes     *Kubernetes `yaml:"kubernetes"`
	Docker         *Docker     `yaml:"docker"`
	// Env names the variables passed from the runner's own environment to
	// every step, such as ANTHROPIC_API_KEY or LINEAR_API_KEY.
	Env []string `yaml:"env"`
	// Labels are optional host tags this runner advertises (e.g. macos, gpu, vpc)
	// so presets and jobs can target specific hosts with runs_on.
	Labels []string `yaml:"labels"`
	// Login gives steps the OS user's home, so a tool can use an existing login.
	Login         bool   `yaml:"login"`
	ControlPlane  string `yaml:"control_plane"`
	TokenFile     string `yaml:"token_file"`
	DataDirectory string `yaml:"data_directory"`
	Slots         int    `yaml:"slots"`
	configDir     string
}

func LoadRunner(path string) (Runner, error) {
	if path == "" {
		defaultPath, err := defaultConfigPath("runner.yaml")
		if err != nil {
			return Runner{}, err
		}
		path = defaultPath
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return Runner{}, fmt.Errorf("resolve runner config: %w", err)
	}
	runner := Runner{}
	if err := decodeFile(absPath, &runner); err != nil {
		return Runner{}, err
	}
	runner.configDir = filepath.Dir(absPath)
	return applyRunnerDefaults(runner)
}

// Token reads the bearer token this runner presents to the control plane.
func (r Runner) Token() (string, error) { return readToken(r.TokenFile) }

// Kind says where this runner's runs happen.
func (r Runner) Kind() string {
	if r.Kubernetes != nil {
		return "kubernetes"
	}
	if r.Docker != nil {
		if r.Docker.Runtime != "" {
			return fmt.Sprintf("docker (%s)", r.Docker.Runtime)
		}
		return "docker"
	}
	return "local"
}

// Harnesses lists what this runner runs: a preset's steps.
func (r Runner) Harnesses() []string { return []string{"steps"} }

// EffectiveEnv returns the deduplicated list of environment variable names
// forwarded from the runner host to steps, combining top-level env and
// docker.env when configured.
func (r Runner) EffectiveEnv() []string {
	if r.Docker == nil || len(r.Docker.Env) == 0 {
		return append([]string(nil), r.Env...)
	}
	seen := make(map[string]struct{}, len(r.Env)+len(r.Docker.Env))
	merged := make([]string, 0, len(r.Env)+len(r.Docker.Env))
	for _, list := range [][]string{r.Env, r.Docker.Env} {
		for _, name := range list {
			if _, ok := seen[name]; ok {
				continue
			}
			seen[name] = struct{}{}
			merged = append(merged, name)
		}
	}
	return merged
}

func applyRunnerDefaults(runner Runner) (Runner, error) {
	runner.ControlPlane = strings.TrimSpace(runner.ControlPlane)
	address, err := url.Parse(runner.ControlPlane)
	if err != nil || (address.Scheme != "http" && address.Scheme != "https") || address.Host == "" {
		return Runner{}, fmt.Errorf("control_plane: %q must be an http or https URL (for example, http://127.0.0.1:7331)", runner.ControlPlane)
	}
	if runner.TokenFile == "" {
		runner.TokenFile = filepath.FromSlash(defaultRunnerToken)
	}
	runner.TokenFile, err = resolveConfigPath(runner.TokenFile, runner.configDir)
	if err != nil {
		return Runner{}, fmt.Errorf("resolve token_file: %w", err)
	}
	if runner.Slots == 0 {
		runner.Slots = 1
	}
	if runner.Slots < 0 {
		return Runner{}, errors.New("slots must be positive")
	}
	if runner.DataDirectory == "" {
		runner.DataDirectory = filepath.FromSlash(defaultRunnerData)
	}
	runner.DataDirectory, err = resolveConfigPath(runner.DataDirectory, runner.configDir)
	if err != nil {
		return Runner{}, fmt.Errorf("resolve data_directory: %w", err)
	}
	for _, name := range runner.Env {
		if !environmentName.MatchString(name) {
			return Runner{}, fmt.Errorf("env: invalid environment variable name %q", name)
		}
	}
	runner.Labels, err = NormalizeLabels(runner.Labels)
	if err != nil {
		return Runner{}, fmt.Errorf("labels: %w", err)
	}
	if runner.Kubernetes != nil && runner.Docker != nil {
		return Runner{}, errors.New("cannot configure both docker and kubernetes")
	}
	if runner.Login && runner.Kubernetes != nil {
		return Runner{}, errors.New("login: Kubernetes runners do not support login")
	}
	if runner.Login && runner.Docker != nil {
		return Runner{}, errors.New("login: Docker runners do not support login")
	}
	if runner.Docker != nil {
		runner.Docker.applyDefaults()
		if err := runner.Docker.Validate(); err != nil {
			return Runner{}, err
		}
	}
	if runner.Kubernetes != nil {
		if runner.Kubernetes.Kubeconfig != "" {
			runner.Kubernetes.Kubeconfig, err = resolveConfigPath(runner.Kubernetes.Kubeconfig, runner.configDir)
			if err != nil {
				return Runner{}, fmt.Errorf("resolve kubernetes.kubeconfig: %w", err)
			}
		}
		if err := runner.Kubernetes.Validate(); err != nil {
			return Runner{}, err
		}
	}
	if runner.Investigations && !runner.CanInvestigate() {
		return Runner{}, errors.New("investigations: use a labelled Docker runner with a dedicated network, credential-free egress proxy and only model API keys in env")
	}
	return runner, nil
}

// CanInvestigate also applies to programmatically constructed runners.
func (r Runner) CanInvestigate() bool {
	if !r.Investigations || r.Docker == nil || r.Kubernetes != nil || r.Login || len(r.Labels) == 0 {
		return false
	}
	// Require an operator-provisioned isolated network. The proxy is its
	// only route to model endpoints. Never accept host or default networking.
	if slices.Contains([]string{"", "host", "bridge", "default", "none"}, strings.ToLower(strings.TrimSpace(r.Docker.Network))) || !dockerNamePattern.MatchString(r.Docker.Network) || r.Docker.ProxyURL == "" {
		return false
	}
	proxy, err := url.Parse(r.Docker.ProxyURL)
	if err != nil || proxy.User != nil || proxy.RawQuery != "" || proxy.Fragment != "" || proxy.Host == "" || (proxy.Scheme != "http" && proxy.Scheme != "https") {
		return false
	}
	for _, name := range r.EffectiveEnv() {
		switch name {
		case "ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GEMINI_API_KEY", "GOOGLE_API_KEY":
		default:
			return false
		}
	}
	return true
}
