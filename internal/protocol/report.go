package protocol

import (
	"errors"
	"fmt"
	"strings"
)

const (
	OutcomePRReady  = "pr_ready"
	OutcomeNoChange = "no_change"
	OutcomeFailed   = "failed"
	// OutcomeInterrupted means the run stopped before it reached a result
	// because it was restarted or cancelled. It is not a failure.
	OutcomeInterrupted = "interrupted"
	// OutcomeSplit means the run stopped because the job covered more than one
	// change and was split into separate jobs. It is not a failure.
	OutcomeSplit = "split"
	// OutcomeNoChangeNeeded means the agent answered the job with a question
	// rather than a change, so nothing was changed and nothing failed.
	OutcomeNoChangeNeeded = "no_change_needed"
	// OutcomeMerged is never reported by a runner. The control plane records
	// it on a run whose pull request had merged by the time the run ended.
	OutcomeMerged = "merged"
)

// Report is the one result of every run. A run never asks a person anything.
type Report struct {
	Outcome    string `json:"outcome"`
	Summary    string `json:"summary"`
	FailedStep string `json:"failed_step,omitempty"`
}

func (r Report) Validate() error {
	switch r.Outcome {
	case OutcomePRReady, OutcomeNoChange, OutcomeNoChangeNeeded, OutcomeInterrupted, OutcomeSplit, OutcomeFailed:
	default:
		return fmt.Errorf("report outcome %q is not one of pr_ready, no_change, no_change_needed, interrupted, split or failed", r.Outcome)
	}
	if strings.TrimSpace(r.Summary) == "" {
		return errors.New("report summary is empty")
	}
	return nil
}

// IsFailure reports whether the outcome is a real failure. A run that was
// interrupted, split into separate jobs, or answered with a question
// (OutcomeNoChangeNeeded) stopped without failing, so callers must not count
// it as one.
func IsFailure(outcome string) bool { return outcome == OutcomeFailed }
