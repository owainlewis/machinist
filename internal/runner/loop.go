package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
)

// ParseStepPath splits a step path — the display name of one executed loop
// child instance, loopName#iteration:childName — into its parts. ok is false
// for bare step names and for malformed paths. Step names cannot contain #
// or :, so the split is unambiguous.
func ParseStepPath(name string) (loop string, iteration int, child string, ok bool) {
	loopName, rest, found := strings.Cut(name, "#")
	if !found || loopName == "" {
		return "", 0, "", false
	}
	iterationText, childName, found := strings.Cut(rest, ":")
	if !found || childName == "" {
		return "", 0, "", false
	}
	iteration, err := strconv.Atoi(iterationText)
	if err != nil || iteration < 1 {
		return "", 0, "", false
	}
	return loopName, iteration, childName, true
}

// StepIndex returns the index of the step named name in steps. A step path
// loopName#i:childName resolves to the index of the loop step that contains
// the child, so a resume target inside a loop points at its loop. A name
// that matches no step returns -1.
func StepIndex(steps []Step, name string) int {
	if loopName, iteration, childName, ok := ParseStepPath(name); ok {
		for index, step := range steps {
			if step.Name != loopName || step.Loop == nil || iteration > step.Loop.MaxIterations {
				continue
			}
			for _, child := range step.Loop.Steps {
				if child.Name == childName {
					return index
				}
			}
		}
		return -1
	}
	return stepIndex(steps, name)
}

// resolveResumeStep resolves a resume target — a bare step name or a loop
// step path — to the top-level step's index and, for a path, the loop
// iteration and child index to resume at. The iteration and child are zero
// and -1 for bare names. index is -1 when the target is not in the preset.
func resolveResumeStep(steps []Step, target string) (index, iteration, child int) {
	if loopName, it, childName, ok := ParseStepPath(target); ok {
		for i, step := range steps {
			if step.Name != loopName || step.Loop == nil || it > step.Loop.MaxIterations {
				continue
			}
			for k, childStep := range step.Loop.Steps {
				if childStep.Name == childName {
					return i, it, k
				}
			}
		}
		return -1, 0, -1
	}
	return stepIndex(steps, target), 0, -1
}

// loopOutcome is what one loop step's execution produced: the stage entries
// of every executed child instance, and either a completed loop or the way
// the run ended at it (a failed or cancelled child, or a gate pause).
type loopOutcome struct {
	entries  []protocol.StageResult
	triggers []protocol.TriggerRequest
	stopped  bool
	state    State
	// failedStep and errorText describe a stopped run; gate holds the pause
	// when a gate child paused it.
	gate       gateOutcome
	report     *protocol.Report
	checkpoint *protocol.Checkpoint
	failedStep string
	errorText  string
}

// loopResume is where a resumed run re-enters a loop: the iteration and
// child index to continue at, and the checkpoint to restore before it.
type loopResume struct {
	iteration  int
	childIdx   int
	checkpoint *protocol.Checkpoint
}

// runLoopStep runs a loop step's children in order, up to MaxIterations
// times, and evaluates the break condition after each full iteration. Every
// executed child instance gets a stage entry named by its step path
// loopName#i:childName, which is also the name in the event log and the
// checkpoint. resume, when set, skips the children before the resume point
// as resumed and restores the checkpoint once, before the first iteration.
func runLoopStep(ctx context.Context, request RunRequest, step Step, index int, workspace Workspace, dataDirectory string, log *eventLog, deadline time.Time, resume *loopResume) loopOutcome {
	out := loopOutcome{}
	loop := step.Loop
	// A resumed run restores its checkpoint once, before the first iteration,
	// so every break check of the resumed loop sees the restored control files.
	if resume != nil {
		if restoreErr := restoreCheckpoint(ctx, workspace, resume.checkpoint, request.SeedControlFiles, log); restoreErr != nil {
			out.stopped = true
			out.state = StateFailed
			out.failedStep = step.Name
			out.errorText = fmt.Sprintf("restore checkpoint: %v", restoreErr)
			return out
		}
	}
	for iteration := 1; iteration <= loop.MaxIterations; iteration++ {
		for childIdx, child := range loop.Steps {
			// The step path is the instance's display name everywhere.
			childStep := child
			childStep.Name = fmt.Sprintf("%s#%d:%s", step.Name, iteration, child.Name)
			if resume != nil && (iteration < resume.iteration || (iteration == resume.iteration && childIdx < resume.childIdx)) {
				out.entries = append(out.entries, skippedStep(childStep, protocol.StageOutcomeResumed))
				continue
			}
			switch {
			case childStep.Gate != nil:
				out.gate = pauseAtGate(ctx, request, childStep, workspace, log, loop.BreakWhen.File)
				out.entries = append(out.entries, out.gate.entry)
				if out.gate.entry.State == string(StateWaiting) {
					out.stopped = true
					return out
				}
				if out.gate.entry.State != string(StateSucceeded) {
					out.stopped = true
					out.state = State(out.gate.entry.State)
					out.failedStep = childStep.Name
					out.errorText = fmt.Sprintf("step %s: %s", childStep.Name, out.gate.entry.Error)
					return out
				}
			case childStep.Trigger != nil:
				entry, trigger := triggerEntry(ctx, request, childStep, log)
				out.entries = append(out.entries, entry)
				if entry.State == string(StateCancelled) {
					out.stopped = true
					out.state = StateCancelled
					out.failedStep = childStep.Name
					out.errorText = fmt.Sprintf("step %s: %s", childStep.Name, entry.Error)
					return out
				}
				out.triggers = append(out.triggers, *trigger)
			default:
				if stopped := out.runActionChild(ctx, request, childStep, index, workspace, dataDirectory, log, deadline, loop.BreakWhen.File); stopped {
					return out
				}
			}
		}
		if loopBreakMet(workspace.Control, loop.BreakWhen) {
			return out
		}
	}
	if loop.OnExhaust == LoopExhaustContinue {
		return out
	}
	entry := protocol.StageResult{
		Name:  step.Name,
		Kind:  "step",
		State: string(StateFailed),
		Error: fmt.Sprintf("loop %s exhausted %d iterations without %s %s %s", step.Name, loop.MaxIterations, loop.BreakWhen.File, loop.BreakWhen.Key, loop.BreakWhen.Value),
	}
	out.entries = append(out.entries, entry)
	out.stopped = true
	out.state = StateFailed
	out.failedStep = step.Name
	out.errorText = entry.Error
	return out
}

// runActionChild runs one loop child that is a command. It reports whether
// the child ended the run: a failure fails the job at the child's step path,
// with the same report and checkpoint capture a top-level failure gets.
func (out *loopOutcome) runActionChild(ctx context.Context, request RunRequest, childStep Step, index int, workspace Workspace, dataDirectory string, log *eventLog, deadline time.Time, breakFile string) bool {
	workspace.Environment = freshToken(ctx, request, workspace.Environment)
	beforeResult, _ := readControlFile(workspace.Control, "result.md")
	stderr := &lastLine{}
	result, err := runStep(ctx, request, childStep, workspace, dataDirectory, log, time.Until(deadline), stderr)
	if result.State == "" {
		result.State = StateFailed
	}
	entry := protocol.StageResult{Name: childStep.Name, Kind: "step", State: string(result.State), DurationMillis: result.DurationMillis}
	stepUsage(workspace.Control, &entry)
	if result.State == StateSucceeded {
		out.entries = append(out.entries, entry)
		return false
	}
	if err != nil {
		entry.Error = err.Error()
	}
	// A failed step's own last word on stderr is usually why it failed.
	if said := stderr.String(); said != "" && result.State == StateFailed {
		entry.Error = strings.TrimPrefix(entry.Error+": "+said, ": ")
	}
	if result.State == StateFailed || result.State == StateTimedOut {
		if summary, readErr := readControlFile(workspace.Control, "result.md"); readErr == nil && summary != "" && summary != beforeResult {
			out.report = &protocol.Report{Outcome: protocol.OutcomeFailed, Summary: summary, FailedStep: childStep.Name}
		}
		if canCheckpointStep(request.Steps, index) {
			if cp, cpErr := captureCheckpoint(workspace, request.Branch, request.BaseBranch, childStep.Name, breakFile); cpErr != nil {
				entry.Error = strings.TrimPrefix(entry.Error+"; checkpoint capture failed: "+cpErr.Error(), "; ")
			} else {
				out.checkpoint = cp
			}
		}
	}
	out.entries = append(out.entries, entry)
	out.stopped = true
	out.state = result.State
	out.failedStep = childStep.Name
	out.errorText = fmt.Sprintf("step %s: %s", childStep.Name, entry.Error)
	return true
}

// loopBreakMet reports whether a loop's break condition is met: the control
// file parses as JSON and its top-level string field Key equals Value. A
// missing file, bad JSON, or another value does not break the loop.
func loopBreakMet(directory string, b LoopBreak) bool {
	body, err := readControlFile(directory, b.File)
	if err != nil || body == "" {
		return false
	}
	var doc map[string]any
	if json.Unmarshal([]byte(body), &doc) != nil {
		return false
	}
	value, _ := doc[b.Key].(string)
	return value == b.Value
}
