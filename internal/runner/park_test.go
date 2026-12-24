package runner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func parkRequest(run string) RunRequest {
	return RunRequest{
		RunID:         "run_0123456789abcdef01234567",
		TicketID:      "t_park",
		Preset:        "build",
		Branch:        "machinist/t_park",
		Prompt:        "Build",
		TimeoutMillis: 30_000,
		GitName:       "bot",
		GitEmail:      "bot@example.com",
		Steps:         []Step{{Name: "agent", Run: run}, {Name: "finish", Run: `echo done > "$MACHINIST_DIR/result.md"`}},
	}
}

func runParked(t *testing.T, run string) RunResult {
	t.Helper()
	root := t.TempDir()
	req := parkRequest(run)
	ws, err := PrepareWorkspace(WorkspaceOptions{Request: req, Root: root, Home: filepath.Join(root, "home")})
	if err != nil {
		t.Fatalf("PrepareWorkspace: %v", err)
	}
	return RunSteps(t.Context(), req, ws, t.TempDir())
}

// A step that exits 75 with a retry time (an agent at its usage limit) is run
// again after that time instead of failing the job; the run carries on.
func TestRunStepsParksAndRetriesAStepThatAsksToRetryLater(t *testing.T) {
	start := time.Now()
	res := runParked(t, `n=$(cat "$MACHINIST_DIR/tries" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$MACHINIST_DIR/tries"
if [ $n -lt 3 ]; then echo $(( $(date +%s) + 1 )) > "$MACHINIST_DIR/retry-at"; exit 75; fi
cp "$MACHINIST_DIR/tries" tries.txt`)
	if res.State != StateSucceeded {
		t.Fatalf("State = %s, want succeeded (error=%q)", res.State, res.Error)
	}
	if elapsed := time.Since(start); elapsed < time.Second {
		t.Fatalf("finished after %s: the step was not parked", elapsed)
	}
}

// Exit 75 without a retry time, or any other failure, still fails the step.
func TestRunStepsFailsA75WithoutRetryTime(t *testing.T) {
	res := runParked(t, `exit 75`)
	if res.State != StateFailed || res.FailedStep != "agent" {
		t.Fatalf("State = %s, FailedStep = %q, want failed at agent", res.State, res.FailedStep)
	}
}

func TestParkUntilClampsAndRejectsPastDeadline(t *testing.T) {
	control := t.TempDir()
	write := func(v string) { _ = os.WriteFile(filepath.Join(control, ParkFile), []byte(v), 0o600) }
	write("not-a-time")
	if _, ok := parkUntil(control, time.Now().Add(time.Hour)); ok {
		t.Fatal("parked on an unreadable retry time")
	}
	write("9999999999")
	if until, ok := parkUntil(control, time.Now().Add(24*time.Hour)); !ok || until.After(time.Now().Add(maxPark+time.Minute)) {
		t.Fatalf("until = %s, ok = %v: not clamped to maxPark", until, ok)
	}
	write("9999999999")
	if _, ok := parkUntil(control, time.Now().Add(time.Hour)); ok {
		t.Fatal("parked past the run's deadline")
	}
	if _, err := os.Stat(filepath.Join(control, ParkFile)); !os.IsNotExist(err) {
		t.Fatal("retry-at was not consumed")
	}
}

// Cancelling a parked run ends the wait at once and reports the run cancelled.
func TestRunStepsCancelsAParkedStep(t *testing.T) {
	root := t.TempDir()
	req := parkRequest(`echo $(( $(date +%s) + 20 )) > "$MACHINIST_DIR/retry-at"; exit 75`)
	ws, err := PrepareWorkspace(WorkspaceOptions{Request: req, Root: root, Home: filepath.Join(root, "home")})
	if err != nil {
		t.Fatalf("PrepareWorkspace: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	start := time.Now()
	res := RunSteps(ctx, req, ws, t.TempDir())
	if res.State != StateCancelled || time.Since(start) > 10*time.Second {
		t.Fatalf("State = %s after %s, want cancelled at once", res.State, time.Since(start))
	}
}
