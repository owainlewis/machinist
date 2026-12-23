package config

import (
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

func TestWorkstreamValidation(t *testing.T) {
	var cfg Config
	if err := yaml.Unmarshal([]byte(`github:
  repositories: [owner/repo]
workstreams:
  - name: maintain
    repo: owner/repo
    objective: Keep the queue healthy
    every: 1h
    mode: observe
`), &cfg); err != nil {
		t.Fatal(err)
	}
	if err := cfg.ValidateWorkstreams(); err != nil {
		t.Fatal(err)
	}
	original := cfg.Workstreams[0]
	for _, change := range []func(*Workstream){
		func(w *Workstream) { w.Name = "../bad" },
		func(w *Workstream) { w.Repo = "other/repo" },
		func(w *Workstream) { w.Mode = "merge" },
		func(w *Workstream) { w.Investigator = "codex" },
		func(w *Workstream) { w.RunnerLabel = "isolated" },
		func(w *Workstream) { w.Investigator = "bad\nmodel: unsafe"; w.RunnerLabel = "isolated" },
		func(w *Workstream) { w.Every = time.Second },
		func(w *Workstream) { w.Objective = " " },
	} {
		current := original
		change(&current)
		cfg.Workstreams = []Workstream{current}
		if err := cfg.ValidateWorkstreams(); err == nil {
			t.Fatalf("accepted %+v", current)
		}
	}
	cfg.Workstreams = []Workstream{original, original}
	if err := cfg.ValidateWorkstreams(); err == nil {
		t.Fatal("duplicate definition accepted")
	}
}

func TestRegressionAuthority(t *testing.T) {
	var c Config
	c.GitHub.Repositories = []string{"owner/repo"}
	w := Workstream{Name: "maintain", Repo: "owner/repo", Objective: "Protect main", Mode: "maintain", Every: time.Hour, Regression: RegressionPolicy{Name: "unit", WorkflowID: 1, WorkflowPath: ".github/workflows/unit.yml", WorkflowBlob: "0123456789012345678901234567890123456789", Job: "test", Step: "unit", File: true}}
	c.Workstreams = []Workstream{w}
	if c.ValidateWorkstreams() == nil {
		t.Fatal("accepted without an App")
	}
	c.GitHub.App = &GitHubApp{}
	if err := c.ValidateWorkstreams(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Workstream){
		func(w *Workstream) { w.Mode = "observe" },
		func(w *Workstream) { w.Regression.File = false },
		func(w *Workstream) { w.Regression.WorkflowBlob = "latest" },
		func(w *Workstream) { w.Regression.WorkflowPath = ".github/workflows/../test.yml" },
		func(w *Workstream) { w.Regression.Name = "@someone" },
		func(w *Workstream) { w.Regression.Step = " " },
	} {
		invalid := w
		change(&invalid)
		c.Workstreams[0] = invalid
		if c.ValidateWorkstreams() == nil || invalid.Revision() == w.Revision() {
			t.Fatalf("invalid permission change: %+v", invalid)
		}
	}
}
