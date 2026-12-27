package config

import (
	"maps"
	"path/filepath"
	"strings"
	"testing"
)

const runnerBase = "control_plane: http://10.0.0.5:7331\ntoken_file: runner.token\n"

func loadRunnerBody(t *testing.T, body string) (Runner, string, error) {
	t.Helper()
	directory := t.TempDir()
	path := filepath.Join(directory, "runner.yaml")
	writeTestFile(t, path, body)
	runner, err := LoadRunner(path)
	return runner, directory, err
}

func TestLoadRunnerResolvesPathsAndListsHarnesses(t *testing.T) {
	runner, directory, err := loadRunnerBody(t, runnerBase+`data_directory: data
slots: 2
env: [ANTHROPIC_API_KEY, OPENAI_API_KEY]

kubernetes:
  context: prod-cluster
  namespace: machinist
  kubeconfig: cluster/config
  image: ghcr.io/owainlewis/machinist-runner@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
  proxy_url: http://egress-proxy:3128
  secret: agent-credentials
  allowed_hosts: [proxy.golang.org]
`)
	if err != nil {
		t.Fatal(err)
	}
	if runner.TokenFile != filepath.Join(directory, "runner.token") || runner.DataDirectory != filepath.Join(directory, "data") || runner.Slots != 2 {
		t.Fatalf("runner = %+v", runner)
	}
	if runner.Kubernetes.Kubeconfig != filepath.Join(directory, "cluster", "config") || runner.Kubernetes.Secret != "agent-credentials" || runner.Kubernetes.AllowedHosts[0] != "proxy.golang.org" {
		t.Fatalf("kubernetes = %+v", runner.Kubernetes)
	}
	if runner.Kind() != "kubernetes" || (Runner{}).Kind() != "local" {
		t.Fatalf("kind = %q", runner.Kind())
	}
	if got := strings.Join(runner.Harnesses(), ",") + " " + strings.Join(runner.Env, ","); got != "steps ANTHROPIC_API_KEY,OPENAI_API_KEY" {
		t.Fatalf("harnesses = %q", got)
	}
}

func TestLoadRunnerDefaultsSlotsTokenAndDataDirectory(t *testing.T) {
	runner, directory, err := loadRunnerBody(t, "control_plane: http://10.0.0.5:7331\n")
	if err != nil {
		t.Fatal(err)
	}
	if runner.Slots != 1 || runner.DataDirectory != filepath.Join(directory, ".machinist", "runner") || runner.TokenFile != filepath.Join(directory, ".machinist", "runner.token") {
		t.Fatalf("runner = %+v", runner)
	}
}

func TestRunnerTokenReadsTrimmedFile(t *testing.T) {
	runner, directory, err := loadRunnerBody(t, runnerBase+"login: true\n")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(directory, "runner.token"), " secret-token\n")
	token, err := runner.Token()
	if err != nil || token != "secret-token" {
		t.Fatalf("token = %q, err = %v", token, err)
	}
}

func TestLoadRunnerNamesOldKeys(t *testing.T) {
	for _, test := range []struct{ body, key string }{
		{runnerBase + "executors:\n  codex:\n    command: [codex]\n", "executors"},
		{runnerBase + "repositories:\n  app:\n    path: /srv/app\n", "repositories"},
		{runnerBase + "name: worker\n", "name on line 3"},
		{runnerBase + "kubernetes:\n  auth_secret: old\n", "auth_secret on line 4"},
		{runnerBase + "credentials:\n  claude:\n    login: true\n", "credentials"},
	} {
		if _, _, err := loadRunnerBody(t, test.body); err == nil || !strings.Contains(err.Error(), "unknown key "+test.key) {
			t.Fatalf("%q: error = %v", test.body, err)
		}
	}
}

func TestLoadRunnerRejectsInvalidConfiguration(t *testing.T) {
	for _, test := range []struct{ body, want string }{
		{"token_file: t\n", "control_plane"},
		{"control_plane: 10.0.0.5:7331\ntoken_file: t\n", "control_plane"},
		{runnerBase + "slots: -1\n", "slots"},
		{runnerBase + "env: [BAD=NAME]\n", "invalid environment variable"},
		{runnerBase + "login: true\nkubernetes:\n  secret: s\n", "do not support login"},
		{runnerBase + "login: true\ndocker:\n  image: ghcr.io/owainlewis/machinist-runner:latest\n", "do not support login"},
		{runnerBase + "kubernetes:\n  secret: s\ndocker:\n  image: ghcr.io/owainlewis/machinist-runner:latest\n", "cannot configure both docker and kubernetes"},
		{runnerBase + "docker: {}\n", "image is required"},
		{runnerBase + "docker:\n  image: --evil\n", "invalid image"},
		{runnerBase + "docker:\n  image: img:latest\n  runtime: --bad\n", "invalid runtime"},
		{runnerBase + "docker:\n  image: img:latest\n  network: \"bad net\"\n", "invalid network"},
		{runnerBase + "docker:\n  image: img:latest\n  proxy_url: ftp://proxy:3128\n", "proxy_url"},
		{runnerBase + "docker:\n  image: img:latest\n  memory: 4tb\n", "invalid memory limit"},
		{runnerBase + "docker:\n  image: img:latest\n  cpus: -1\n", "cpus must be positive"},
		{runnerBase + "docker:\n  image: img:latest\n  pids_limit: -5\n", "pids_limit must be positive"},
		{runnerBase + "docker:\n  image: img:latest\n  env: [BAD=VAR]\n", "invalid environment variable"},
		{runnerBase + "docker:\n  image: img:latest\n  harnesses: [unknown]\n", "unknown harness"},
		{runnerBase + "kubernetes:\n  namespace: machinist\n  secret: s\n  image: ghcr.io/o/r@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n  proxy_url: http://proxy:3128\n", "kubernetes.context"},
		{runnerBase + "kubernetes:\n  context: c\n  namespace: BAD_NS\n  secret: s\n  image: ghcr.io/o/r@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n  proxy_url: http://proxy:3128\n", "kubernetes.namespace"},
		{runnerBase + "kubernetes:\n  context: c\n  namespace: machinist\n  secret: BAD_SECRET\n  image: ghcr.io/o/r@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n  proxy_url: http://proxy:3128\n", "kubernetes.secret"},
		{runnerBase + "kubernetes:\n  context: c\n  namespace: machinist\n  secret: s\n  image: ghcr.io/o/r:latest\n  proxy_url: http://proxy:3128\n", "kubernetes.image"},
		{runnerBase + "kubernetes:\n  context: c\n  namespace: machinist\n  secret: s\n  image: ghcr.io/o/r@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n  proxy_url: http://proxy:8080\n", "kubernetes.proxy_url"},
		{runnerBase + "kubernetes:\n  context: c\n  namespace: machinist\n  secret: s\n  image: ghcr.io/o/r@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n  proxy_url: http://proxy:3128\n  allowed_hosts: [\"https://bad\"]\n", "kubernetes.allowed_hosts"},
	} {
		if _, _, err := loadRunnerBody(t, test.body); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("%q: error = %v, want %q", test.body, err, test.want)
		}
	}
}

func TestLoadRunnerDockerDefaultsAndOptions(t *testing.T) {
	runner, _, err := loadRunnerBody(t, runnerBase+`docker:
  image: ghcr.io/owainlewis/machinist-runner:latest
`)
	if err != nil {
		t.Fatal(err)
	}
	if runner.Kind() != "docker" {
		t.Fatalf("kind = %q, want docker", runner.Kind())
	}
	if runner.Docker.Memory != "4g" || runner.Docker.CPUs != 2 || runner.Docker.PIDsLimit != 512 || runner.Docker.Runtime != "" {
		t.Fatalf("docker defaults = %+v", runner.Docker)
	}

	gvisor, _, err := loadRunnerBody(t, runnerBase+`env: [ANTHROPIC_API_KEY]
docker:
  image: ghcr.io/owainlewis/machinist-runner:latest
  runtime: runsc
  network: machinist-egress
  proxy_url: http://egress:3128
  memory: 8g
  cpus: 4.5
  pids_limit: 1024
  env: [ANTHROPIC_API_KEY, OPENAI_API_KEY]
  harnesses: [codex, claude, codex]
`)
	if err != nil {
		t.Fatal(err)
	}
	if gvisor.Kind() != "docker (runsc)" {
		t.Fatalf("kind = %q, want docker (runsc)", gvisor.Kind())
	}
	if gvisor.Docker.Memory != "8g" || gvisor.Docker.CPUs != 4.5 || gvisor.Docker.PIDsLimit != 1024 || gvisor.Docker.Network != "machinist-egress" || gvisor.Docker.ProxyURL != "http://egress:3128" {
		t.Fatalf("docker = %+v", gvisor.Docker)
	}
	if got := strings.Join(gvisor.EffectiveEnv(), ","); got != "ANTHROPIC_API_KEY,OPENAI_API_KEY" {
		t.Fatalf("effective env = %q", got)
	}
	if got := strings.Join(gvisor.Docker.Harnesses, ","); got != "claude,codex" {
		t.Fatalf("harnesses = %q", got)
	}
}

func TestLoadRunnerNormalizesAndValidatesLabels(t *testing.T) {
	runner, _, err := loadRunnerBody(t, runnerBase+"labels: [\"  MacOS-15 \", gpu, macos-15, x86_64.v2]\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(runner.Labels, ","); got != "gpu,macos-15,x86_64.v2" {
		t.Fatalf("labels = %q, want gpu,macos-15,x86_64.v2", got)
	}

	empty, _, err := loadRunnerBody(t, runnerBase+"labels: []\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(empty.Labels) != 0 {
		t.Fatalf("empty labels = %v", empty.Labels)
	}

	for _, bad := range []string{
		"labels: [\"\"]\n",
		"labels: [\"   \"]\n",
		"labels: [-leading-dash]\n",
		"labels: [.leading-dot]\n",
		"labels: [_leading_under]\n",
		"labels: [\"has space\"]\n",
		"labels: [\"bad/slash\"]\n",
		"labels: [\"bad,comma\"]\n",
	} {
		if _, _, err := loadRunnerBody(t, runnerBase+bad); err == nil || !strings.Contains(err.Error(), "invalid label") {
			t.Fatalf("%q: err = %v, want invalid label", bad, err)
		}
	}
}

const validKubeConfig = runnerBase + `kubernetes:
  context: prod-cluster
  namespace: machinist
  secret: agent-credentials
  image: ghcr.io/owainlewis/machinist-runner@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
  proxy_url: http://egress-proxy:3128
`

func TestLoadRunnerKubernetesRuntimeClassName(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra string
		want  string
	}{
		{"omitted defaults to gvisor", "", "gvisor"},
		{"empty string selects runc", "  runtime_class_name: \"\"\n", ""},
		{"explicit gvisor preserved", "  runtime_class_name: gvisor\n", "gvisor"},
		{"custom runtime class preserved", "  runtime_class_name: kata\n", "kata"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner, _, err := loadRunnerBody(t, validKubeConfig+tc.extra)
			if err != nil {
				t.Fatalf("LoadRunner() error = %v", err)
			}
			if got := runner.Kubernetes.EffectiveRuntimeClassName(); got != tc.want {
				t.Fatalf("EffectiveRuntimeClassName() = %q, want %q", got, tc.want)
			}
		})
	}

	for _, bad := range []string{"\"   \"", "BAD_CLASS", "--evil", "has space"} {
		if _, _, err := loadRunnerBody(t, validKubeConfig+"  runtime_class_name: "+bad+"\n"); err == nil || !strings.Contains(err.Error(), "kubernetes.runtime_class_name") {
			t.Fatalf("runtime_class_name %q: err = %v, want kubernetes.runtime_class_name", bad, err)
		}
	}
}

func TestLoadRunnerKubernetesResourcesAndWorkspaceSizeLimit(t *testing.T) {
	defaults, _, err := loadRunnerBody(t, validKubeConfig)
	if err != nil {
		t.Fatalf("LoadRunner() error = %v", err)
	}
	wantDefaultReq := map[string]string{"cpu": "1", "memory": "4Gi", "ephemeral-storage": "8Gi"}
	wantDefaultLim := map[string]string{"cpu": "2", "memory": "4Gi", "ephemeral-storage": "8Gi"}
	if !maps.Equal(defaults.Kubernetes.EffectiveRequests(), wantDefaultReq) {
		t.Fatalf("default requests = %v, want %v", defaults.Kubernetes.EffectiveRequests(), wantDefaultReq)
	}
	if !maps.Equal(defaults.Kubernetes.EffectiveLimits(), wantDefaultLim) {
		t.Fatalf("default limits = %v, want %v", defaults.Kubernetes.EffectiveLimits(), wantDefaultLim)
	}
	if got := defaults.Kubernetes.EffectiveWorkspaceSizeLimit(); got != "2Gi" {
		t.Fatalf("default workspace_size_limit = %q, want 2Gi", got)
	}

	custom, _, err := loadRunnerBody(t, validKubeConfig+`  workspace_size_limit: 10Gi
  resources:
    requests:
      cpu: 500m
      memory: 1Gi
    limits:
      cpu: "2"
      memory: 4Gi
      ephemeral_storage: 12Gi
`)
	if err != nil {
		t.Fatalf("LoadRunner() custom error = %v", err)
	}
	wantCustomReq := map[string]string{"cpu": "500m", "memory": "1Gi", "ephemeral-storage": "8Gi"}
	wantCustomLim := map[string]string{"cpu": "2", "memory": "4Gi", "ephemeral-storage": "12Gi"}
	if !maps.Equal(custom.Kubernetes.EffectiveRequests(), wantCustomReq) {
		t.Fatalf("custom requests = %v, want %v", custom.Kubernetes.EffectiveRequests(), wantCustomReq)
	}
	if !maps.Equal(custom.Kubernetes.EffectiveLimits(), wantCustomLim) {
		t.Fatalf("custom limits = %v, want %v", custom.Kubernetes.EffectiveLimits(), wantCustomLim)
	}
	if got := custom.Kubernetes.EffectiveWorkspaceSizeLimit(); got != "10Gi" {
		t.Fatalf("custom workspace_size_limit = %q, want 10Gi", got)
	}

	for _, bad := range []string{"0", "0m", "-500m", "4tb", "bad"} {
		for _, tc := range []struct {
			name  string
			extra string
			want  string
		}{
			{"workspace", "  workspace_size_limit: " + bad + "\n", "kubernetes.workspace_size_limit"},
			{"req cpu", "  resources:\n    requests:\n      cpu: " + bad + "\n", "kubernetes.resources.requests.cpu"},
			{"req memory", "  resources:\n    requests:\n      memory: " + bad + "\n", "kubernetes.resources.requests.memory"},
			{"req ephemeral_storage", "  resources:\n    requests:\n      ephemeral_storage: " + bad + "\n", "kubernetes.resources.requests.ephemeral_storage"},
			{"lim cpu", "  resources:\n    limits:\n      cpu: " + bad + "\n", "kubernetes.resources.limits.cpu"},
			{"lim memory", "  resources:\n    limits:\n      memory: " + bad + "\n", "kubernetes.resources.limits.memory"},
			{"lim ephemeral_storage", "  resources:\n    limits:\n      ephemeral_storage: " + bad + "\n", "kubernetes.resources.limits.ephemeral_storage"},
		} {
			if _, _, err := loadRunnerBody(t, validKubeConfig+tc.extra); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s %q: err = %v, want %q", tc.name, bad, err, tc.want)
			}
		}
	}

	for _, tc := range []struct {
		name  string
		extra string
		want  string
	}{
		{"equal cpu units", "  resources:\n    requests:\n      cpu: 1000m\n    limits:\n      cpu: \"1\"\n", ""},
		{"equal memory units", "  resources:\n    requests:\n      memory: 1024Mi\n    limits:\n      memory: 1Gi\n", ""},
		{"cpu req exceeds default limit", "  resources:\n    requests:\n      cpu: \"3\"\n", "kubernetes.resources.requests.cpu"},
		{"cpu req exceeds explicit limit", "  resources:\n    requests:\n      cpu: 1500m\n    limits:\n      cpu: \"1\"\n", "kubernetes.resources.requests.cpu"},
		{"memory req exceeds default limit", "  resources:\n    requests:\n      memory: 8Gi\n", "kubernetes.resources.requests.memory"},
		{"memory req exceeds explicit limit", "  resources:\n    requests:\n      memory: 2048Mi\n    limits:\n      memory: 1Gi\n", "kubernetes.resources.requests.memory"},
		{"ephemeral req exceeds default limit", "  resources:\n    requests:\n      ephemeral_storage: 16Gi\n", "kubernetes.resources.requests.ephemeral_storage"},
		{"ephemeral limit below default req", "  resources:\n    limits:\n      ephemeral_storage: 4Gi\n", "kubernetes.resources.requests.ephemeral_storage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := loadRunnerBody(t, validKubeConfig+tc.extra)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}
