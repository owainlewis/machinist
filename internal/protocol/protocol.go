package protocol

import "regexp"

var validControlFileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// ValidControlFileName reports whether name is a safe single-segment filename
// inside $MACHINIST_DIR (no slashes, no leading dot, no path traversal).
func ValidControlFileName(name string) bool { return validControlFileName.MatchString(name) }

// StepsHarness is the one kind of run: a preset's steps. A runner that does not
// offer it is an older runner that cannot run steps.
const StepsHarness = "steps"

// PollRequest offers the harnesses this runner can run. Kind and Slots say
// where it runs and how many runs it does at once, for the fleet page.
type PollRequest struct {
	// Harnesses is "steps" and, when Probed, every agent harness the runner
	// found installed, such as "claude".
	Harnesses []string `json:"harnesses"`
	// Labels are optional host tags configured on this runner (e.g. macos, gpu).
	Labels []string `json:"labels,omitempty"`
	// Probed says the runner looked for its harnesses. The control plane then
	// gives it only jobs whose agents it can run. A runner that did not look,
	// such as a Kubernetes runner or one from before this, takes any job.
	Probed bool   `json:"probed,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Slots  int    `json:"slots,omitempty"`
}

type HeartbeatResponse struct {
	Cancel bool `json:"cancel"`
}

// Completion ends a run. Error says why a run has no report. Patch is the
// change a step saved when it could not push it, so it can be recovered
// without running the job again.
type Completion struct {
	State  string        `json:"state"`
	Report *Report       `json:"report,omitempty"`
	Tokens *int64        `json:"tokens,omitempty"`
	Cost   *float64      `json:"cost,omitempty"`
	Error  string        `json:"error,omitempty"`
	Stages []StageResult `json:"stages,omitempty"`
	Patch  []byte        `json:"patch,omitempty"`
	// Ship asks the control plane to see the job's pull request through its
	// checks, and to merge it when Ship allows. The runner is free once the
	// run ends, so no runner waits on CI.
	Ship *Ship `json:"ship,omitempty"`
	// FailedStep names the step that failed or timed out, when any.
	FailedStep string `json:"failed_step,omitempty"`
	// GateStep names the gate step that paused the run, when State is waiting.
	GateStep string `json:"gate_step,omitempty"`
	// GateDetails holds the optional details file body read at a gate step.
	GateDetails string `json:"gate_details,omitempty"`
	// Checkpoint carries workspace commits, uncommitted changes and control
	// files saved when a step after checkout fails or pauses at a gate, so the
	// job can resume from a later step.
	Checkpoint *Checkpoint `json:"checkpoint,omitempty"`
	// Triggers lists downstream presets recorded by trigger steps during the run.
	Triggers []TriggerRequest `json:"triggers,omitempty"`
}

// TriggerRequest records a downstream preset triggered by a trigger step during
// a run. The control plane creates the linked child job when the run completes
// or pauses at a gate, so sandboxed runners never call the API mid-run.
type TriggerRequest struct {
	Step   string            `json:"step"`
	Preset string            `json:"preset"`
	Vars   map[string]string `json:"vars,omitempty"`
}

// CheckpointControlFiles lists the $MACHINIST_DIR control files persisted in a
// failure checkpoint and restored when retrying from a step.
var CheckpointControlFiles = []string{
	"review.json",
	"first-review.json",
	"assumptions.md",
	"merge-gate.json",
}

// Checkpoint is the workspace state saved when a step after checkout fails or
// pauses at a gate, bounded to MaxPatchBytes in total payload size.
type Checkpoint struct {
	FailedStep   string            `json:"failed_step"`
	HeadSHA      string            `json:"head_sha,omitempty"`
	BaseRef      string            `json:"base_ref,omitempty"`
	BaseSHA      string            `json:"base_sha,omitempty"`
	Patch        []byte            `json:"patch,omitempty"`
	Worktree     []byte            `json:"worktree,omitempty"`
	ControlFiles map[string]string `json:"control_files,omitempty"`
}

// SizeBytes returns the total payload size of the checkpoint in bytes.
func (c *Checkpoint) SizeBytes() int {
	if c == nil {
		return 0
	}
	total := len(c.FailedStep) + len(c.HeadSHA) + len(c.BaseRef) + len(c.BaseSHA) + len(c.Patch) + len(c.Worktree)
	for name, body := range c.ControlFiles {
		total += len(name) + len(body)
	}
	return total
}

// UnisolatedReview explains why a shared execution environment cannot attest review.
const UnisolatedReview = "human review required: this runner cannot isolate review from implementation"

// DiscardUnverifiedReview prevents a process sharing its runner's trust boundary
// from attesting the commits it claims to have reviewed.
func (s *Ship) DiscardUnverifiedReview() {
	if s == nil {
		return
	}
	s.ReviewHeadSHA, s.ReviewBaseSHA = "", ""
	if s.Hold == "" && !s.WithoutReview && s.Verdict == "accepted" {
		s.Hold = UnisolatedReview
	}
}

// ShipFile is where machinist merge leaves the Ship for the control plane, in
// the control directory.
const ShipFile = "ship.json"

// Ship is what the merge step found, which decides whether the control plane
// may merge the pull request once its checks pass. The control plane also
// requires github.auto_merge, whatever a step says.
type Ship struct {
	// Verdict is the verdict in review.json, or empty when there was none.
	Verdict string `json:"verdict,omitempty"`
	// WithoutReview records a PR-only handoff. It never authorizes a merge.
	WithoutReview bool `json:"without_review,omitempty"`
	// Hold says why the pull request must stay open, such as an invalid
	// review.json. Its checks are still watched, so a failed one fails the job.
	Hold string `json:"hold,omitempty"`
	// Head is the pull request's head commit at handoff. The review must
	// independently identify both commits it evaluated.
	Head          string `json:"head,omitempty"`
	ReviewHeadSHA string `json:"review_head_sha,omitempty"`
	ReviewBaseSHA string `json:"review_base_sha,omitempty"`
	// MergeGateDecision, MergeGateRisk and MergeGateReason carry the judgment
	// from merge-gate.json when the merge-gate step produced a valid verdict.
	MergeGateDecision string `json:"merge_gate_decision,omitempty"`
	MergeGateRisk     string `json:"merge_gate_risk,omitempty"`
	MergeGateReason   string `json:"merge_gate_reason,omitempty"`
}

const (
	// PatchFile is where a step leaves the job's change, in the control
	// directory, when it could not push it. machinist push writes it.
	PatchFile = "change.patch"
	// MaxPatchBytes caps a saved patch. A larger one is not kept.
	MaxPatchBytes = 4 << 20
	// MaxControlFileBytes caps a single control file read from $MACHINIST_DIR
	// (such as result.md or a gate's details file).
	MaxControlFileBytes = 64 << 10
)

// GitHubToken is a new token for a run's repository, for a runner whose run
// outlasts the one it started with.
type GitHubToken struct {
	Token string `json:"token"`
}

// StageSkipped is the state of a stage that never ran, because an earlier
// stage ended the run or was skipped when resuming from a checkpoint.
// StageWaiting is the state of a gate stage that paused the run for approval.
const (
	StageSkipped        = "skipped"
	StageWaiting        = "waiting"
	StageOutcomeResumed = "resumed"
)

// StageResult is what one stage of a run produced. State is a runner state or
// StageSkipped. Outcome is the report outcome of an agent stage.
type StageResult struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	State   string   `json:"state"`
	Outcome string   `json:"outcome,omitempty"`
	Tokens  *int64   `json:"tokens,omitempty"`
	Cost    *float64 `json:"cost,omitempty"`
	// CostUnknown is true when an agent in the step reports no cost, so Cost,
	// when set, is only part of what the step spent.
	CostUnknown    bool   `json:"cost_unknown,omitempty"`
	DurationMillis int64  `json:"duration_millis,omitempty"`
	Error          string `json:"error,omitempty"`
	// Agents are the factory agents the step ran, in order.
	Agents []Agent `json:"agents,omitempty"`
}

// Agent names one of the factory's agents and what runs it. Model is empty
// when the agent uses its harness's default.
type Agent struct {
	Name    string `json:"name"`
	Harness string `json:"harness"`
	Model   string `json:"model,omitempty"`
}

// Totals adds up the tokens and cost the stages reported. It returns nil for
// each that no stage reported.
func Totals(stages []StageResult) (*int64, *float64) {
	var tokens *int64
	var cost *float64
	for _, stage := range stages {
		if stage.Tokens != nil {
			if tokens == nil {
				tokens = new(int64)
			}
			*tokens += *stage.Tokens
		}
		if stage.Cost != nil {
			if cost == nil {
				cost = new(float64)
			}
			*cost += *stage.Cost
		}
	}
	return tokens, cost
}
