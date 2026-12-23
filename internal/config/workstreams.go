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
// grants authority. Each external action requires its own permission.
type Workstream struct {
	Acceptance   RegressionPolicy `yaml:"acceptance,omitempty" json:"acceptance,omitzero"`
	Delivery     DeliveryPolicy   `yaml:"delivery,omitempty" json:"delivery,omitzero"`
	Regression   RegressionPolicy `yaml:"regression,omitempty" json:"regression,omitzero"`
	Investigator string           `yaml:"investigator,omitempty" json:"investigator,omitempty"`
	RunnerLabel  string           `yaml:"runner_label,omitempty" json:"runner_label,omitempty"`
	Name         string           `yaml:"name" json:"name"`
	Repo         string           `yaml:"repo" json:"repo"`
	Objective    string           `yaml:"objective" json:"objective"`
	Mode         string           `yaml:"mode" json:"mode"`
	Every        time.Duration    `yaml:"every" json:"every_ns"`
}

// DeliveryPolicy can only narrow existing shipping permissions on PRs
// handed off by the repository's trusted jobs.
type DeliveryPolicy struct {
	Repair       bool   `yaml:"repair" json:"repair"`
	Merge        bool   `yaml:"merge" json:"merge"`
	PolicyBlob   string `yaml:"policy_blob" json:"policy_blob"`
	InternalOnly bool   `yaml:"internal_only" json:"internal_only"`
}

func (p DeliveryPolicy) Enabled() bool { return p.Repair || p.Merge }

// RegressionPolicy pins the reviewed workflow file and the exact test.
// Name is a public, non-sensitive identifier suitable for an issue title.
type RegressionPolicy struct {
	Name         string `yaml:"name" json:"name"`
	WorkflowID   int64  `yaml:"workflow_id" json:"workflow_id"`
	WorkflowPath string `yaml:"workflow_path" json:"workflow_path"`
	WorkflowBlob string `yaml:"workflow_blob" json:"workflow_blob"`
	Job          string `yaml:"job" json:"job"`
	Step         string `yaml:"step" json:"step"`
	File         bool   `yaml:"file" json:"file"`
	Close        bool   `yaml:"close" json:"close"`
}

func (p RegressionPolicy) pinned() bool {
	return streamName.MatchString(p.Name) && p.WorkflowID > 0 &&
		workflowFile.MatchString(p.WorkflowPath) && blobSHA.MatchString(p.WorkflowBlob) &&
		strings.TrimSpace(p.Job) != "" && strings.TrimSpace(p.Step) != ""
}

func (p RegressionPolicy) Valid() bool { return p.pinned() && (p.File || p.Close) }

func (w Workstream) Finite() bool {
	return w.Mode == "observe" && w.Acceptance.pinned() && !w.Acceptance.File && !w.Acceptance.Close
}

var workflowFile = regexp.MustCompile(`^\.github/workflows/[a-zA-Z0-9_-][a-zA-Z0-9_.-]*\.ya?ml$`)
var blobSHA = regexp.MustCompile("^[a-f0-9]{40}$")

func (w Workstream) CanInvestigate() bool {
	return w.Mode == "observe" || w.Mode == "maintain" && (w.Regression.Valid() || w.Delivery.Enabled())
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
		if w.Acceptance != (RegressionPolicy{}) && (c.GitHub.App == nil || !w.Finite()) {
			return fmt.Errorf("workstreams.%s: acceptance requires observe mode, a pinned read-only workflow and a GitHub App", w.Name)
		}
		switch w.Mode {
		case "observe":
			if w.Regression != (RegressionPolicy{}) || w.Delivery != (DeliveryPolicy{}) {
				return fmt.Errorf("workstreams.%s: observe forbids write policies", w.Name)
			}
		case "maintain":
			if c.GitHub.App == nil || !w.CanInvestigate() || (w.Regression != (RegressionPolicy{}) && !w.Regression.Valid()) {
				return fmt.Errorf("workstreams.%s: maintain requires a GitHub App and explicit regression or delivery permissions", w.Name)
			}
			if w.Delivery != (DeliveryPolicy{}) && (!w.Delivery.Enabled() || w.Delivery.Merge && !blobSHA.MatchString(w.Delivery.PolicyBlob)) {
				return fmt.Errorf("workstreams.%s: delivery requires explicit permissions and a pinned default branch policy_blob for merge", w.Name)
			}
		default:
			return fmt.Errorf("workstreams.%s: mode must be observe or maintain", w.Name)
		}
		if w.Every < 5*time.Minute || w.Every > 24*time.Hour {
			return fmt.Errorf("workstreams.%s: every must be between 5m and 24h", w.Name)
		}
		names[w.Name] = true
		repos[strings.ToLower(w.Repo)] = true
	}
	return nil
}
