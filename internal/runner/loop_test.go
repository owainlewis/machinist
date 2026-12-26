package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
)

func loopStep(name string, maxIterations int, onExhaust string, children ...Step) Step {
	return Step{Name: name, Loop: &LoopSpec{
		MaxIterations: maxIterations,
		BreakWhen:     LoopBreak{File: "review.json", Key: "verdict", Value: "accepted"},
		OnExhaust:     onExhaust,
		Steps:         children,
	}}
}

func readEventNames(t *testing.T, dataDirectory, runID string) []string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(dataDirectory, "runs", runID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		var event Event
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == "step.started" {
			names = append(names, strings.TrimPrefix(event.Message, "name="))
		}
	}
	return names
}

func stageNames(result RunResult) []string {
	var names []string
	for _, stage := range result.Stages {
		names = append(names, stage.Name)
	}
	return names
}

func TestLoopBreaksOnTheFirstIteration(t *testing.T) {
	result, workspace := run(t, stepsRequest(
		Step{Name: "checkout", Run: "true"},
		loopStep("review-loop", 5, LoopExhaustFail,
			Step{Name: "check", Run: `printf '{"verdict":"accepted"}' > "$MACHINIST_DIR/review.json"`},
		),
	))
	if result.State != StateSucceeded {
		t.Fatalf("result = %+v", result)
	}
	// The loop ran exactly one iteration: the counter shows one check.
	body, err := os.ReadFile(filepath.Join(workspace.Control, "review.json"))
	if err != nil || string(body) != `{"verdict":"accepted"}` {
		t.Fatalf("review.json = %q, err = %v", body, err)
	}
	if got := strings.Join(stageNames(result), ","); got != "checkout,review-loop#1:check" {
		t.Fatalf("stages = %s", got)
	}
}

func TestLoopBreaksOnTheThirdIterationWithMaxFive(t *testing.T) {
	result, workspace := run(t, stepsRequest(
		loopStep("review-loop", 5, LoopExhaustFail,
			Step{Name: "review", Run: `n=$(cat "$MACHINIST_DIR/n" 2>/dev/null || echo 0); echo $((n+1)) > "$MACHINIST_DIR/n"`},
			Step{Name: "revise", Run: `echo revised >> "$MACHINIST_DIR/log"`},
			Step{Name: "check", Run: `n=$(cat "$MACHINIST_DIR/n"); if [ "$n" -ge 3 ]; then printf '{"verdict":"accepted"}' > "$MACHINIST_DIR/review.json"; fi; true`},
		),
	))
	if result.State != StateSucceeded {
		t.Fatalf("result = %+v", result)
	}
	n, err := os.ReadFile(filepath.Join(workspace.Control, "n"))
	if err != nil || strings.TrimSpace(string(n)) != "3" {
		t.Fatalf("iterations = %q, err = %v", n, err)
	}
	var want []string
	for i := 1; i <= 3; i++ {
		want = append(want, "review-loop#"+strconv.Itoa(i)+":review", "review-loop#"+strconv.Itoa(i)+":revise", "review-loop#"+strconv.Itoa(i)+":check")
	}
	if got := strings.Join(stageNames(result), ","); got != strings.Join(want, ",") {
		t.Fatalf("stages = %s, want %s", got, strings.Join(want, ","))
	}
}

func TestLoopExhaustFailFailsTheJob(t *testing.T) {
	result, _ := run(t, stepsRequest(
		loopStep("review-loop", 2, LoopExhaustFail,
			Step{Name: "check", Run: `printf '{"verdict":"revision_needed"}' > "$MACHINIST_DIR/review.json"`},
		),
	))
	if result.State != StateFailed {
		t.Fatalf("result = %+v", result)
	}
	if result.FailedStep != "review-loop" {
		t.Fatalf("FailedStep = %q", result.FailedStep)
	}
	if !strings.Contains(result.Error, "review-loop exhausted 2 iterations without review.json verdict accepted") {
		t.Fatalf("error = %q", result.Error)
	}
}

func TestLoopExhaustContinueRunsTheStepsAfterTheLoop(t *testing.T) {
	result, _ := run(t, stepsRequest(
		loopStep("review-loop", 2, LoopExhaustContinue,
			Step{Name: "check", Run: "true"},
		),
		Step{Name: "after", Run: `echo done > "$MACHINIST_DIR/after"`},
	))
	if result.State != StateSucceeded {
		t.Fatalf("result = %+v", result)
	}
	if got := strings.Join(stageNames(result), ","); got != "review-loop#1:check,review-loop#2:check,after" {
		t.Fatalf("stages = %s", got)
	}
}

func TestLoopChildFailureAbortsTheJob(t *testing.T) {
	result, workspace := run(t, stepsRequest(
		Step{Name: "checkout", Run: "true"},
		loopStep("review-loop", 3, LoopExhaustFail,
			Step{Name: "bad", Run: "exit 3"},
			Step{Name: "never", Run: `echo reached > "$MACHINIST_DIR/reached"`},
		),
	))
	if result.State != StateFailed {
		t.Fatalf("result = %+v", result)
	}
	if result.FailedStep != "review-loop#1:bad" {
		t.Fatalf("FailedStep = %q", result.FailedStep)
	}
	if _, err := os.Stat(filepath.Join(workspace.Control, "reached")); err == nil {
		t.Fatal("the sibling step after the failing child ran")
	}
	if got := strings.Join(stageNames(result), ","); got != "checkout,review-loop#1:bad" {
		t.Fatalf("stages = %s", got)
	}
}

func TestLoopChildFailureSurfacesCheckpointCaptureFailure(t *testing.T) {
	bare := initBareRemote(t)
	result, _ := run(t, stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		loopStep("review-loop", 3, LoopExhaustFail,
			Step{Name: "bad", Run: `head -c 4194400 /dev/zero | tr '\0' a > huge.txt; exit 3`},
		),
	))
	if result.State != StateFailed || result.FailedStep != "review-loop#1:bad" {
		t.Fatalf("result = %+v", result)
	}
	if result.Checkpoint != nil {
		t.Fatalf("expected no checkpoint when capture fails, got %d bytes", result.Checkpoint.SizeBytes())
	}
	if got := result.Stages[1].Error; !strings.Contains(got, "checkpoint capture failed") {
		t.Fatalf("stage error does not mention the capture failure: %q", got)
	}
}

func TestLoopStepPathsLandInTheEventLog(t *testing.T) {
	dataDirectory := t.TempDir()
	workspace := prepare(t, stepsRequest(
		loopStep("review-loop", 1, LoopExhaustContinue,
			Step{Name: "check", Run: "true"},
		),
	))
	result := RunSteps(t.Context(), stepsRequest(
		loopStep("review-loop", 1, LoopExhaustContinue,
			Step{Name: "check", Run: "true"},
		),
	), workspace, dataDirectory)
	if result.State != StateSucceeded {
		t.Fatalf("result = %+v", result)
	}
	names := readEventNames(t, dataDirectory, testRunID)
	joined := strings.Join(names, ",")
	if !strings.Contains(joined, "review-loop#1:check") {
		t.Fatalf("event log step names = %s", joined)
	}
}

func TestLoopSkippedStepsStaySkipped(t *testing.T) {
	result, _ := run(t, stepsRequest(
		loopStep("review-loop", 1, LoopExhaustFail,
			Step{Name: "check", Run: "printf '{}'"},
		),
		Step{Name: "after", Run: "true"},
	))
	// on_exhaust fail ends the job at the loop; "after" is skipped, not run.
	if result.State != StateFailed {
		t.Fatalf("result = %+v", result)
	}
	var after *protocol.StageResult
	for i := range result.Stages {
		if result.Stages[i].Name == "after" {
			after = &result.Stages[i]
		}
	}
	if after == nil || after.State != protocol.StageSkipped {
		t.Fatalf("after = %+v", after)
	}
}

// loopStepWithBreak is loopStep with a custom break_when file.
func loopStepWithBreak(name string, maxIterations int, onExhaust string, breakFile string, children ...Step) Step {
	step := loopStep(name, maxIterations, onExhaust, children...)
	step.Loop.BreakWhen.File = breakFile
	return step
}

func TestLoopResumeAfterGateKeepsItsBreakCondition(t *testing.T) {
	bare := initBareRemote(t)
	request := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		loopStep("rev", 3, LoopExhaustFail,
			Step{Name: "seed", Run: `printf '{"verdict":"accepted"}' > "$MACHINIST_DIR/review.json"`},
			Step{Name: "approve", Gate: &Gate{Message: "Ship?"}},
		),
		Step{Name: "publish", Run: `printf 'shipped\n' > "$MACHINIST_DIR/result.md"`},
	)

	first, _ := run(t, request)
	if first.State != StateWaiting || first.GateStep != "rev#1:approve" {
		t.Fatalf("first run = %+v", first)
	}

	// The control plane resumes a loop gate at the first child of the next
	// iteration. The restored break file must end the loop right there.
	resumed := request
	resumed.ResumeFromStep = "rev#2:seed"
	resumed.Checkpoint = first.Checkpoint
	second, _ := run(t, resumed)
	if second.State != StateSucceeded {
		t.Fatalf("resumed run = %+v", second)
	}
	want := "checkout,rev#1:seed,rev#1:approve,publish"
	if got := strings.Join(stageNames(second), ","); got != want {
		t.Fatalf("resumed stages = %s, want %s", got, want)
	}
	for _, stage := range second.Stages {
		if stage.State == protocol.StageSkipped && stage.Outcome != protocol.StageOutcomeResumed {
			t.Fatalf("resumed stage %s outcome = %q, want resumed", stage.Name, stage.Outcome)
		}
	}
}

func TestLoopResumeAfterLastChildGateEndsTheLoop(t *testing.T) {
	bare := initBareRemote(t)
	request := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		loopStep("rev", 2, LoopExhaustFail,
			Step{Name: "work", Run: `printf '{"verdict":"accepted"}' > "$MACHINIST_DIR/review.json"`},
			Step{Name: "revise", Run: `echo revised >> "$MACHINIST_DIR/log"`},
			Step{Name: "approve", Gate: &Gate{Message: "Ship?"}},
		),
		Step{Name: "publish", Run: `printf 'shipped\n' > "$MACHINIST_DIR/result.md"`},
	)

	first, _ := run(t, request)
	if first.State != StateWaiting || first.GateStep != "rev#1:approve" {
		t.Fatalf("first run = %+v", first)
	}

	resumed := request
	resumed.ResumeFromStep = "rev#2:work"
	resumed.Checkpoint = first.Checkpoint
	second, secondWorkspace := run(t, resumed)
	if second.State != StateSucceeded {
		t.Fatalf("resumed run = %+v", second)
	}
	for _, stage := range second.Stages {
		if strings.HasPrefix(stage.Name, "rev#2:") {
			t.Fatalf("resumed run executed second iteration stage %s", stage.Name)
		}
	}
	want := "checkout,rev#1:work,rev#1:revise,rev#1:approve,publish"
	if got := strings.Join(stageNames(second), ","); got != want {
		t.Fatalf("resumed stages = %s, want %s", got, want)
	}
	if body, err := os.ReadFile(filepath.Join(secondWorkspace.Control, "log")); err == nil && strings.Contains(string(body), "revised") {
		t.Fatalf("the loop ran a second iteration: log = %q", body)
	}
}

func TestLoopGatePauseCheckpointContainsTheCustomBreakFile(t *testing.T) {
	bare := initBareRemote(t)
	result, _ := run(t, stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		loopStepWithBreak("rev", 3, LoopExhaustFail, "verdict.json",
			Step{Name: "seed", Run: `printf '{"verdict":"accepted"}' > "$MACHINIST_DIR/verdict.json"`},
			Step{Name: "approve", Gate: &Gate{Message: "Ship?"}},
		),
	))
	if result.State != StateWaiting || result.GateStep != "rev#1:approve" {
		t.Fatalf("result = %+v", result)
	}
	if result.Checkpoint == nil {
		t.Fatal("result has no checkpoint")
	}
	if body := result.Checkpoint.ControlFiles["verdict.json"]; body != `{"verdict":"accepted"}` {
		t.Fatalf("checkpoint verdict.json = %q, control files = %v", body, result.Checkpoint.ControlFiles)
	}
}

func TestLoopChildFailureCheckpointContainsTheCustomBreakFile(t *testing.T) {
	result, _ := run(t, stepsRequest(
		Step{Name: "checkout", Run: "true"},
		loopStepWithBreak("rev", 3, LoopExhaustFail, "verdict.json",
			Step{Name: "seed", Run: `printf '{"verdict":"accepted"}' > "$MACHINIST_DIR/verdict.json"`},
			Step{Name: "bad", Run: "exit 3"},
		),
	))
	if result.State != StateFailed || result.FailedStep != "rev#1:bad" {
		t.Fatalf("result = %+v", result)
	}
	if result.Checkpoint == nil {
		t.Fatal("failed loop child has no checkpoint")
	}
	if body := result.Checkpoint.ControlFiles["verdict.json"]; body != `{"verdict":"accepted"}` {
		t.Fatalf("checkpoint verdict.json = %q, control files = %v", body, result.Checkpoint.ControlFiles)
	}
}

func TestParseStepPath(t *testing.T) {
	for _, tc := range []struct {
		name      string
		loop      string
		iteration int
		child     string
		ok        bool
	}{
		{"review-loop#2:check", "review-loop", 2, "check", true},
		{"rev#1:approve-spec", "rev", 1, "approve-spec", true},
		{"approve", "", 0, "", false},
		{"rev#0:check", "", 0, "", false},
		{"rev:x:check", "", 0, "", false},
		{"rev#2:", "", 0, "", false},
		{"#1:check", "", 0, "", false},
		{"rev#2", "", 0, "", false},
	} {
		loop, iteration, child, ok := ParseStepPath(tc.name)
		if loop != tc.loop || iteration != tc.iteration || child != tc.child || ok != tc.ok {
			t.Errorf("ParseStepPath(%q) = (%q, %d, %q, %v)", tc.name, loop, iteration, child, ok)
		}
	}
}

func TestStepIndexResolvesLoopPaths(t *testing.T) {
	steps := []Step{
		{Name: "checkout", Run: "true"},
		{Name: "rev", Loop: &LoopSpec{MaxIterations: 3, Steps: []Step{
			{Name: "work", Run: "true"},
			{Name: "approve", Gate: &Gate{}},
		}}},
		{Name: "publish", Run: "true"},
	}
	for name, want := range map[string]int{
		"checkout":       0,
		"rev":            1,
		"rev#2:approve":  1,
		"rev#3:work":     1,
		"rev#4:work":     -1, // beyond max iterations
		"rev#2:missing":  -1,
		"missing#1:work": -1,
		"missing":        -1,
		"approve":        -1, // children are not top-level steps
		"publish":        2,
	} {
		if got := StepIndex(steps, name); got != want {
			t.Errorf("StepIndex(%q) = %d, want %d", name, got, want)
		}
	}
}

func TestLoopGatePausesAtStepPathAndResumesInSameIteration(t *testing.T) {
	bare := initBareRemote(t)
	request := func(workRun, prepRun, finishRun string) RunRequest {
		return stepsRequest(
			Step{Name: "checkout", Run: checkoutScript(bare)},
			Step{Name: "prep", Run: prepRun},
			loopStep("rev", 2, LoopExhaustContinue,
				Step{Name: "work", Run: workRun},
				Step{Name: "approve", Gate: &Gate{Message: "Go?"}},
				Step{Name: "finish", Run: finishRun},
			),
		)
	}
	res1, _ := run(t, request(`printf 'work\n' > work.txt`, "true", `printf '{"verdict":"accepted"}' > "$MACHINIST_DIR/review.json"`))
	if res1.State != StateWaiting || res1.GateStep != "rev#1:approve" {
		t.Fatalf("res1 = %+v", res1)
	}
	if res1.Checkpoint == nil || res1.Checkpoint.FailedStep != "rev#1:approve" {
		t.Fatalf("res1 checkpoint = %+v", res1.Checkpoint)
	}
	// Unexecuted loop children get no entry; the loop pauses at its gate.
	want1 := []string{"checkout", "prep", "rev#1:work", "rev#1:approve"}
	if got := strings.Join(stageNames(res1), ","); got != strings.Join(want1, ",") {
		t.Fatalf("res1 stages = %s, want %s", got, strings.Join(want1, ","))
	}
	if res1.Stages[3].State != protocol.StageWaiting {
		t.Fatalf("res1 stages = %+v", res1.Stages)
	}

	// Resume at the child after the gate, in the same iteration: earlier
	// steps are skipped as resumed, the checkpoint is restored before the
	// resumed child, and the loop ends when the break condition is met.
	resumed := request(
		`echo "work must be skipped" >&2; exit 99`,
		`echo "prep must be skipped" >&2; exit 99`,
		`grep -q "work" work.txt || exit 99; printf 'done\n' > "$MACHINIST_DIR/result.md"; printf '{"verdict":"accepted"}' > "$MACHINIST_DIR/review.json"`,
	)
	resumed.ResumeFromStep = "rev#1:finish"
	resumed.Checkpoint = res1.Checkpoint
	res2, _ := run(t, resumed)
	if res2.State != StateSucceeded {
		t.Fatalf("res2 = %+v", res2)
	}
	if res2.Report == nil || res2.Report.Summary != "done" {
		t.Fatalf("res2.Report = %+v", res2.Report)
	}
	want2States := map[string]string{
		"checkout":      string(StateSucceeded),
		"prep":          protocol.StageSkipped,
		"rev#1:work":    protocol.StageSkipped,
		"rev#1:approve": protocol.StageSkipped,
		"rev#1:finish":  string(StateSucceeded),
	}
	if len(res2.Stages) != len(want2States) {
		t.Fatalf("res2 stages = %+v", res2.Stages)
	}
	for _, stage := range res2.Stages {
		if stage.State != want2States[stage.Name] {
			t.Fatalf("res2 stage %s state = %q, want %q", stage.Name, stage.State, want2States[stage.Name])
		}
		if stage.State == protocol.StageSkipped && stage.Name != "checkout" && stage.Outcome != protocol.StageOutcomeResumed {
			t.Fatalf("res2 stage %s outcome = %q, want resumed", stage.Name, stage.Outcome)
		}
	}
}
