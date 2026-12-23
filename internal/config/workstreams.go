package config

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Workstream defines an explicitly enrolled repository. The objective never
// grants authority. Only read-only Project Maintainer is accepted.
type Workstream struct {
	Investigator string        `yaml:"investigator,omitempty" json:"investigator,omitempty"`
	RunnerLabel  string        `yaml:"runner_label,omitempty" json:"runner_label,omitempty"`
	Name         string        `yaml:"name" json:"name"`
	Repo         string        `yaml:"repo" json:"repo"`
	Objective    string        `yaml:"objective" json:"objective"`
	Mode         string        `yaml:"mode" json:"mode"`
	Every        time.Duration `yaml:"every" json:"every_ns"`
}

var streamName = regexp.MustCompile("^[a-z][a-z0-9_-]{0,62}$")

func (w Workstream) Revision() string {
	b, _ := json.Marshal(w)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func (c Config) ValidateWorkstreams() error {
	names, repos := map[string]bool{}, map[string]bool{}
	for _, w := range c.Workstreams {
		if !streamName.MatchString(w.Name) || names[w.Name] {
			return fmt.Errorf("workstreams: invalid or duplicate name %q", w.Name)
		}
		if !validGitHubRepo(w.Repo) || !slices.Contains(c.GitHub.Repositories, w.Repo) || repos[strings.ToLower(w.Repo)] {
			return fmt.Errorf("workstreams.%s: expected a unique repository listed in github.repositories", w.Name)
		}
		if strings.TrimSpace(w.Objective) == "" || len(w.Objective) > 4096 || strings.ContainsRune(w.Objective, 0) {
			return fmt.Errorf("workstreams.%s: objective must contain 1 to 4096 bytes of text", w.Name)
		}
		if w.Investigator != "" || w.RunnerLabel != "" {
			if !slices.Contains([]string{"claude", "codex", "pi", "agy"}, w.Investigator) {
				return fmt.Errorf("workstreams.%s: specify a supported investigator harness", w.Name)
			}
			labels, err := NormalizeLabels([]string{w.RunnerLabel})
			if err != nil || len(labels) != 1 || labels[0] != w.RunnerLabel {
				return fmt.Errorf("workstreams.%s: investigator requires a lowercase runner_label", w.Name)
			}
		}
		if w.Mode != "observe" {
			return fmt.Errorf("workstreams.%s: mode must be observe", w.Name)
		}
		if w.Every < 5*time.Minute || w.Every > 24*time.Hour {
			return fmt.Errorf("workstreams.%s: every must be between 5m and 24h", w.Name)
		}
		names[w.Name] = true
		repos[strings.ToLower(w.Repo)] = true
	}
	return nil
}
