package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigPipelineAliasesAndConflicts(t *testing.T) {
	write := func(t *testing.T, body string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	t.Run("server.default_pipeline, linear.pipeline, and github_issues.pipeline", func(t *testing.T) {
		path := write(t, `server:
  default_pipeline: fast

github:
  handle: machinist-bot
  repositories:
    - owner/repo

github_issues:
  allowed_users: [alice]
  pipeline: issues-fast

linear:
  app_user_id: app-1
  allowed_users: [user-1]
  pipeline: linear-fast
  teams:
    ENG: owner/repo
`)
		cfg, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("LoadConfig() error = %v", err)
		}
		if cfg.Server.DefaultPipeline != "fast" || cfg.Server.DefaultPreset != "fast" || cfg.Server.EffectiveDefaultPipeline() != "fast" {
			t.Fatalf("Server default = pipeline:%q preset:%q effective:%q", cfg.Server.DefaultPipeline, cfg.Server.DefaultPreset, cfg.Server.EffectiveDefaultPipeline())
		}
		if cfg.Linear.Pipeline != "linear-fast" || cfg.Linear.Preset != "linear-fast" || cfg.Linear.EffectivePipeline() != "linear-fast" {
			t.Fatalf("Linear = pipeline:%q preset:%q effective:%q", cfg.Linear.Pipeline, cfg.Linear.Preset, cfg.Linear.EffectivePipeline())
		}
		if cfg.GitHubIssues.Pipeline != "issues-fast" || cfg.GitHubIssues.Preset != "issues-fast" || cfg.GitHubIssues.EffectivePipeline() != "issues-fast" {
			t.Fatalf("GitHubIssues = pipeline:%q preset:%q effective:%q", cfg.GitHubIssues.Pipeline, cfg.GitHubIssues.Preset, cfg.GitHubIssues.EffectivePipeline())
		}
	})

	t.Run("legacy preset keys resolve through accessors", func(t *testing.T) {
		path := write(t, `server:
  default_preset: legacy-default

github:
  handle: machinist-bot
  repositories:
    - owner/repo

github_issues:
  allowed_users: [alice]
  preset: legacy-issues

linear:
  app_user_id: app-1
  allowed_users: [user-1]
  preset: legacy-linear
  teams:
    ENG: owner/repo
`)
		cfg, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("LoadConfig() error = %v", err)
		}
		if cfg.Server.EffectiveDefaultPipeline() != "legacy-default" || cfg.Server.DefaultPipeline != "legacy-default" {
			t.Fatalf("Server = %+v", cfg.Server)
		}
		if cfg.Linear.EffectivePipeline() != "legacy-linear" || cfg.Linear.Pipeline != "legacy-linear" {
			t.Fatalf("Linear = %+v", cfg.Linear)
		}
		if cfg.GitHubIssues.EffectivePipeline() != "legacy-issues" || cfg.GitHubIssues.Pipeline != "legacy-issues" {
			t.Fatalf("GitHubIssues = %+v", cfg.GitHubIssues)
		}
	})

	t.Run("rejects setting both primary and alias keys in the same section", func(t *testing.T) {
		cases := []struct {
			name string
			yaml string
			want string
		}{
			{
				name: "server both default_pipeline and default_preset",
				yaml: "server:\n  default_pipeline: fast\n  default_preset: default\n",
				want: "cannot set both default_pipeline and default_preset",
			},
			{
				name: "linear both pipeline and preset",
				yaml: "linear:\n  app_user_id: app-1\n  allowed_users: [u1]\n  pipeline: fast\n  preset: default\n  teams:\n    ENG: owner/repo\n",
				want: "linear: cannot set both pipeline and preset",
			},
			{
				name: "github_issues both pipeline and preset",
				yaml: "github:\n  repositories: [owner/repo]\ngithub_issues:\n  allowed_users: [alice]\n  pipeline: fast\n  preset: default\n",
				want: "github_issues: cannot set both pipeline and preset",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := LoadConfig(write(t, tc.yaml))
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("LoadConfig() err = %v, want substring %q", err, tc.want)
				}
			})
		}
	})

	t.Run("direct struct accessors resolve cleanly", func(t *testing.T) {
		if got := (Server{}).EffectiveDefaultPipeline(); got != "default" {
			t.Fatalf("empty Server.EffectiveDefaultPipeline() = %q, want default", got)
		}
		if got := (Server{DefaultPreset: "a"}).EffectiveDefaultPipeline(); got != "a" {
			t.Fatalf("Server{DefaultPreset:a} = %q", got)
		}
		if got := (Server{DefaultPipeline: "b"}).EffectiveDefaultPipeline(); got != "b" {
			t.Fatalf("Server{DefaultPipeline:b} = %q", got)
		}
		if got := (Linear{Preset: "lp"}).EffectivePipeline(); got != "lp" {
			t.Fatalf("Linear{Preset:lp} = %q", got)
		}
		if got := (Linear{Pipeline: "lpipe"}).EffectivePipeline(); got != "lpipe" {
			t.Fatalf("Linear{Pipeline:lpipe} = %q", got)
		}
		if got := (GitHubIssues{Preset: "gp"}).EffectivePipeline(); got != "gp" {
			t.Fatalf("GitHubIssues{Preset:gp} = %q", got)
		}
		if got := (GitHubIssues{Pipeline: "gpipe"}).EffectivePipeline(); got != "gpipe" {
			t.Fatalf("GitHubIssues{Pipeline:gpipe} = %q", got)
		}
	})
}
