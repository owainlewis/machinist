package runner

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
)

// Gate pauses a run between steps for human approval.
type Gate struct {
	Message       string `json:"message"`
	TimeoutMillis int64  `json:"timeout_millis,omitempty"`
	Details       string `json:"details,omitempty"`
}

// Trigger starts a downstream preset as a linked child job when this step runs.
type Trigger struct {
	Preset string            `json:"preset"`
	Vars   map[string]string `json:"vars,omitempty"`
}

// LoopOnExhaust decides what happens when a loop reaches max_iterations
// without its break condition being met.
const (
	// LoopExhaustFail fails the job at the loop step (the default).
	LoopExhaustFail = "fail"
	// LoopExhaustContinue runs the steps after the loop.
	LoopExhaustContinue = "continue"
)

// LoopBreak is the condition that ends a loop early. After each iteration the
// runner reads File from the control directory, parses it as JSON, and stops
// the loop when the field Key equals Value.
type LoopBreak struct {
	// File is the control file to read, for example review.json.
	File string `json:"file"`
	// Key is the top-level JSON string field to compare, for example verdict.
	Key string `json:"key"`
	// Value is the string the field must equal to end the loop.
	Value string `json:"value"`
}

// LoopSpec repeats a group of steps until BreakWhen is met or the retries are
// exhausted. Steps run in order, up to MaxIterations times. OnExhaust is
// LoopExhaustFail or LoopExhaustContinue.
type LoopSpec struct {
	MaxIterations int       `json:"max_iterations"`
	BreakWhen     LoopBreak `json:"break_when"`
	OnExhaust     string    `json:"on_exhaust"`
	Steps         []Step    `json:"steps"`
}

// Step is one shell command, approval gate, or downstream trigger of a preset.
// A command step runs with sh -c in the job's workspace. TimeoutMillis of zero
// means the rest of the run's time. IdleTimeoutMillis of zero means
// DefaultIdleTimeout.
type Step struct {
	Name              string    `json:"name"`
	Run               string    `json:"run,omitempty"`
	Gate              *Gate     `json:"gate,omitempty"`
	Trigger           *Trigger  `json:"trigger,omitempty"`
	Loop              *LoopSpec `json:"loop,omitempty"`
	TimeoutMillis     int64     `json:"timeout_millis,omitempty"`
	IdleTimeoutMillis int64     `json:"idle_timeout_millis,omitempty"`
	Harness           string    `json:"harness,omitempty"`
	Model             string    `json:"model,omitempty"`
}

// IsLoop reports whether this step repeats a group of child steps.
func (s Step) IsLoop() bool { return s.Loop != nil }

// DefaultIdleTimeout stops a step that has printed nothing for this long. An
// agent prints a line for every message and action, so only a hung one, or a
// single tool call this long, stays quiet for it.
const DefaultIdleTimeout = 15 * time.Minute

// RunRequest is everything a runner needs to start one run. It carries no
// secrets. The steps run in order in one empty workspace.
type RunRequest struct {
	RunID          string            `json:"run_id"`
	TicketID       string            `json:"ticket_id"`
	ParentTicketID string            `json:"parent_ticket_id,omitempty"`
	MergeSHA       string            `json:"merge_sha,omitempty"`
	Preset         string            `json:"preset"`
	Repository     string            `json:"repository"`
	Branch         string            `json:"branch"`
	BaseBranch     string            `json:"base_branch,omitempty"`
	Vars           map[string]string `json:"vars,omitempty"`
	Inputs         map[string]string `json:"inputs,omitempty"`
	Prompt         string            `json:"prompt"`
	// Files are the factory's prompts and scripts, by path such as
	// prompts/plan.md. They are written to the control directory.
	Files         map[string]string `json:"files,omitempty"`
	Steps         []Step            `json:"steps"`
	TimeoutMillis int64             `json:"timeout_millis"`
	GitName       string            `json:"git_name"`
	GitEmail      string            `json:"git_email"`
	// GitHubToken is a short-lived token for Repository alone, when the
	// control plane has a GitHub App. Without it, the runner uses GH_TOKEN.
	GitHubToken string `json:"github_token,omitempty"`
	// RefreshToken, when set, asks the control plane for a new GitHubToken.
	// A local runner sets it, and each step starts with a fresh token, so no
	// step outlives the hour a token lasts. It is never sent.
	RefreshToken func(ctx context.Context) (string, error) `json:"-"`
	// ResumeFromStep, when set, runs checkout (if present), restores
	// Checkpoint, skips earlier steps, and executes from this step onward.
	ResumeFromStep string               `json:"resume_from_step,omitempty"`
	Checkpoint     *protocol.Checkpoint `json:"checkpoint,omitempty"`
	// SeedControlFiles are control files a person or a fixer supplied to the
	// rerun that queued this run. Unlike Files, they are written after the
	// checkpoint is restored, so they win over the restored versions. They only
	// apply to a run that restores a checkpoint, that is ResumeFromStep.
	SeedControlFiles map[string]string `json:"seed_control_files,omitempty"`
}

// RunResult is what one run produced, on either runner type.
type RunResult struct {
	State  State
	Report *protocol.Report
	Error  string
	Stages []protocol.StageResult
	// Patch is the change a step saved in protocol.PatchFile, because it
	// could not push it.
	Patch []byte `json:",omitempty"`
	// Ship is what the merge step left in protocol.ShipFile, for the control
	// plane to see the pull request through its checks.
	Ship *protocol.Ship `json:",omitempty"`
	// FailedStep names the step that failed or timed out, when any.
	FailedStep string `json:"failed_step,omitempty"`
	// GateStep names the gate step that paused the run, when State is StateWaiting.
	GateStep string `json:"gate_step,omitempty"`
	// GateDetails holds the optional details file body read at a gate step.
	GateDetails string `json:"gate_details,omitempty"`
	// Checkpoint holds workspace commits, uncommitted changes and control files
	// captured when a step after checkout fails or pauses at a gate.
	Checkpoint *protocol.Checkpoint `json:"checkpoint,omitempty"`
	// Triggers lists downstream presets recorded by trigger steps during the run.
	Triggers []protocol.TriggerRequest `json:"triggers,omitempty"`
}

// ValidRunID reports whether value has the form run_ and 24 hex characters.
func ValidRunID(value string) bool {
	if len(value) != len("run_")+24 || !strings.HasPrefix(value, "run_") {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(value, "run_"))
	return err == nil
}

// ErrNoGitHubToken means a run has no token of its own and the runner has no
// GH_TOKEN to fall back on.
var ErrNoGitHubToken = errors.New("no GitHub token: give the control plane a GitHub App (github.app), or set GH_TOKEN on the runner")

// RunToken is the token a run's steps use: the run's own, or else fallback,
// the runner's GH_TOKEN.
func RunToken(request RunRequest, fallback string) (string, error) {
	if request.GitHubToken != "" {
		return request.GitHubToken, nil
	}
	if fallback != "" {
		return fallback, nil
	}
	return "", ErrNoGitHubToken
}
