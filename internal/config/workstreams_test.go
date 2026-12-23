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
