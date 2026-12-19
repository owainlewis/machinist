package runner

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
)

func TestGateSavesCheckpointWithDetailsAndResumesOnFreshWorkspace(t *testing.T) {
	bare := initBareRemote(t)
	req1 := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "spec", Run: `
echo "spec commit content" > spec-code.txt
git add spec-code.txt
git commit -m "Add spec scaffolding"
echo "uncommitted draft" > draft.txt
printf 'Chose linear gates.\n' > "$MACHINIST_DIR/assumptions.md"
printf '# Feature Spec\n\nBuild the widget.\n' > "$MACHINIST_DIR/spec.md"
`},
		Step{
			Name: "approve-spec",
			Gate: &Gate{
				Message:       "Build this spec?",
				TimeoutMillis: (72 * time.Hour).Milliseconds(),
				Details:       "spec.md",
			},
		},
		Step{Name: "implement", Run: `echo "must not run before approval" >&2; exit 99`},
	)

	res1, _ := run(t, req1)
	if res1.State != StateWaiting {
		t.Fatalf("res1.State = %q, want %q (err=%q)", res1.State, StateWaiting, res1.Error)
	}
	if res1.GateStep != "approve-spec" {
		t.Fatalf("res1.GateStep = %q, want approve-spec", res1.GateStep)
	}
	if res1.GateDetails != "# Feature Spec\n\nBuild the widget." {
		t.Fatalf("res1.GateDetails = %q", res1.GateDetails)
	}
	if res1.Checkpoint == nil {
		t.Fatal("expected non-nil checkpoint at gate")
	}
	if res1.Checkpoint.BaseSHA == "" || res1.Checkpoint.HeadSHA == "" || res1.Checkpoint.BaseRef != "origin/HEAD" {
		t.Fatalf("checkpoint refs = %+v", res1.Checkpoint)
	}
	if len(res1.Checkpoint.Patch) == 0 || !bytes.Contains(res1.Checkpoint.Patch, []byte("Add spec scaffolding")) {
		t.Fatalf("checkpoint patch missing commit: %q", string(res1.Checkpoint.Patch))
	}
	if len(res1.Checkpoint.Worktree) == 0 || !bytes.Contains(res1.Checkpoint.Worktree, []byte("uncommitted draft")) {
		t.Fatalf("checkpoint worktree missing draft.txt: %q", string(res1.Checkpoint.Worktree))
	}
	if res1.Checkpoint.ControlFiles["assumptions.md"] != "Chose linear gates.\n" {
		t.Fatalf("assumptions.md = %q", res1.Checkpoint.ControlFiles["assumptions.md"])
	}
	if res1.Checkpoint.ControlFiles["spec.md"] != "# Feature Spec\n\nBuild the widget.\n" {
		t.Fatalf("spec.md = %q", res1.Checkpoint.ControlFiles["spec.md"])
	}
	if len(res1.Stages) != 4 ||
		res1.Stages[0].State != string(StateSucceeded) ||
		res1.Stages[1].State != string(StateSucceeded) ||
		res1.Stages[2].Kind != "gate" || res1.Stages[2].State != protocol.StageWaiting ||
		res1.Stages[3].State != protocol.StageSkipped {
		t.Fatalf("stages = %+v", res1.Stages)
	}

	// Resume on a brand new workspace from implement (the step after the gate).
	req2 := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "spec", Run: `echo "spec must be skipped on resume" >&2; exit 99`},
		Step{
			Name: "approve-spec",
			Gate: &Gate{Message: "Build this spec?", Details: "spec.md"},
		},
		Step{Name: "implement", Run: `
test "$(git rev-list --count origin/HEAD..HEAD)" = "1"
grep -q "spec commit content" spec-code.txt
grep -q "uncommitted draft" draft.txt
grep -q "Chose linear gates." "$MACHINIST_DIR/assumptions.md"
grep -q "Build the widget." "$MACHINIST_DIR/spec.md"
printf 'Implemented after approval.\n' > "$MACHINIST_DIR/result.md"
`},
	)
	req2.ResumeFromStep = "implement"
	req2.Checkpoint = res1.Checkpoint

	res2, _ := run(t, req2)
	if res2.State != StateSucceeded {
		t.Fatalf("res2 = %+v", res2)
	}
	if res2.Report == nil || res2.Report.Summary != "Implemented after approval." {
		t.Fatalf("res2.Report = %+v", res2.Report)
	}
	if res2.Stages[0].State != string(StateSucceeded) ||
		res2.Stages[1].State != protocol.StageSkipped || res2.Stages[1].Outcome != protocol.StageOutcomeResumed ||
		res2.Stages[2].State != protocol.StageSkipped || res2.Stages[2].Outcome != protocol.StageOutcomeResumed ||
		res2.Stages[3].State != string(StateSucceeded) {
		t.Fatalf("res2.Stages = %+v", res2.Stages)
	}
}

func TestGateCheckpointPinsBaseSHAWhenOriginAdvancesAndShallowCloned(t *testing.T) {
	bare := initBareRemote(t)

	// Record the initial base commit on bare origin/main.
	probe := t.TempDir()
	runTestGit(t, probe, "clone", "--quiet", bare, ".")
	initialBaseSHA := runTestGit(t, probe, "rev-parse", "HEAD")

	// Run 1: modify README.md in a commit and pause at gate.
	req1 := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "spec", Run: `
printf 'agent spec version\n' > README.md
git add README.md
git commit -m "Agent modifies README"
printf 'Spec details\n' > "$MACHINIST_DIR/spec.md"
`},
		Step{Name: "approve", Gate: &Gate{Message: "Approve?", Details: "spec.md"}},
		Step{Name: "implement", Run: `true`},
	)
	res1, _ := run(t, req1)
	if res1.State != StateWaiting || res1.Checkpoint == nil {
		t.Fatalf("res1 = %+v", res1)
	}
	if res1.Checkpoint.BaseSHA != initialBaseSHA {
		t.Fatalf("BaseSHA = %q, want %q", res1.Checkpoint.BaseSHA, initialBaseSHA)
	}

	// While waiting at the gate, someone pushes a conflicting commit to origin/main.
	advancer := t.TempDir()
	runTestGit(t, advancer, "clone", "--quiet", bare, ".")
	if err := os.WriteFile(filepath.Join(advancer, "README.md"), []byte("upstream conflicting change on main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, advancer, "add", "README.md")
	runTestGit(t, advancer, "commit", "-m", "Upstream conflicting change")
	runTestGit(t, advancer, "push", "origin", "main")

	// Run 2: resume in a fresh SHALLOW clone (--depth=1) that only has the new
	// origin/main commit and does not initially contain initialBaseSHA.
	// Use file:// URL so git honours --depth=1 on a local bare repo.
	shallowCheckout := `git clone --quiet --depth=1 'file://` + bare + `' . && git switch -c "$MACHINIST_BRANCH"`
	req2 := stepsRequest(
		Step{Name: "checkout", Run: shallowCheckout},
		Step{Name: "spec", Run: `exit 99`},
		Step{Name: "approve", Gate: &Gate{Message: "Approve?", Details: "spec.md"}},
		Step{Name: "implement", Run: `
test "$(git rev-parse HEAD~1)" = "` + initialBaseSHA + `"
grep -q "agent spec version" README.md
grep -q "Spec details" "$MACHINIST_DIR/spec.md"
printf 'Restored pinned base cleanly.\n' > "$MACHINIST_DIR/result.md"
`},
	)
	req2.ResumeFromStep = "implement"
	req2.Checkpoint = res1.Checkpoint

	res2, _ := run(t, req2)
	if res2.State != StateSucceeded {
		t.Fatalf("res2 = %+v", res2)
	}
	if res2.Report == nil || res2.Report.Summary != "Restored pinned base cleanly." {
		t.Fatalf("res2.Report = %+v", res2.Report)
	}
}

func TestGateMultiGateCheckpointPinsMergeBaseWhenOriginAdvancesWithConflict(t *testing.T) {
	bare := initBareRemote(t)

	probe := t.TempDir()
	runTestGit(t, probe, "clone", "--quiet", bare, ".")
	initialBaseSHA := runTestGit(t, probe, "rev-parse", "HEAD")

	steps := func(failSpec, failImpl bool) []Step {
		specRun := `
printf 'agent spec version\n' > README.md
git add README.md
git commit -m "Agent spec commit"
printf 'Spec details\n' > "$MACHINIST_DIR/spec.md"
`
		if failSpec {
			specRun = `exit 99`
		}
		implRun := `
grep -q "Spec details" "$MACHINIST_DIR/spec.md"
printf 'agent impl version\n' > README.md
git add README.md
git commit -m "Agent impl commit"
printf 'Impl details\n' > "$MACHINIST_DIR/impl.md"
`
		if failImpl {
			implRun = `exit 99`
		}
		return []Step{
			{Name: "checkout", Run: checkoutScript(bare)},
			{Name: "spec", Run: specRun},
			{Name: "approve-spec", Gate: &Gate{Message: "Approve spec?", Details: "spec.md"}},
			{Name: "implement", Run: implRun},
			{Name: "approve-prod", Gate: &Gate{Message: "Approve prod?", Details: "impl.md"}},
			{Name: "deploy", Run: `
test "$(git rev-parse HEAD~2)" = "` + initialBaseSHA + `"
test "$(git log -1 --format=%s)" = "Agent impl commit"
test "$(git log -1 --skip=1 --format=%s)" = "Agent spec commit"
test "$(cat README.md)" = "agent impl version"
grep -q "Impl details" "$MACHINIST_DIR/impl.md"
printf 'Deployed multi-gate cleanly.\n' > "$MACHINIST_DIR/result.md"
`},
		}
	}

	// Run 1: pause at the first gate.
	res1, _ := run(t, stepsRequest(steps(false, false)...))
	if res1.State != StateWaiting || res1.GateStep != "approve-spec" || res1.Checkpoint == nil {
		t.Fatalf("res1 = %+v", res1)
	}
	if res1.Checkpoint.BaseSHA != initialBaseSHA {
		t.Fatalf("res1.Checkpoint.BaseSHA = %q, want %q", res1.Checkpoint.BaseSHA, initialBaseSHA)
	}

	// While waiting at the first gate, origin/main advances with a conflicting commit on README.md.
	advancer := t.TempDir()
	runTestGit(t, advancer, "clone", "--quiet", bare, ".")
	if err := os.WriteFile(filepath.Join(advancer, "README.md"), []byte("upstream conflicting change on main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, advancer, "add", "README.md")
	runTestGit(t, advancer, "commit", "-m", "Upstream conflicting change")
	runTestGit(t, advancer, "push", "origin", "main")
	advancedMainSHA := runTestGit(t, advancer, "rev-parse", "HEAD")
	if advancedMainSHA == initialBaseSHA {
		t.Fatal("expected origin/main to advance")
	}

	// Run 2: resume from implement on a fresh workspace where origin/HEAD is now advancedMainSHA,
	// commit additional work, and pause at the second gate.
	req2 := stepsRequest(steps(true, false)...)
	req2.ResumeFromStep = "implement"
	req2.Checkpoint = res1.Checkpoint

	res2, _ := run(t, req2)
	if res2.State != StateWaiting || res2.GateStep != "approve-prod" || res2.Checkpoint == nil {
		t.Fatalf("res2 = %+v", res2)
	}
	if res2.Checkpoint.BaseSHA != initialBaseSHA {
		t.Fatalf("res2.Checkpoint.BaseSHA = %q, want merge-base %q (not advanced origin/HEAD %q)", res2.Checkpoint.BaseSHA, initialBaseSHA, advancedMainSHA)
	}

	// Run 3: resume from deploy on another fresh workspace; restoreCheckpoint must reset
	// to initialBaseSHA and apply both commits without conflicting with advancedMainSHA.
	req3 := stepsRequest(steps(true, true)...)
	req3.ResumeFromStep = "deploy"
	req3.Checkpoint = res2.Checkpoint

	res3, _ := run(t, req3)
	if res3.State != StateSucceeded {
		t.Fatalf("res3 = %+v", res3)
	}
	if res3.Report == nil || res3.Report.Summary != "Deployed multi-gate cleanly." {
		t.Fatalf("res3.Report = %+v", res3.Report)
	}
}

func TestGateCheckpointEmptyPatchPinsHeadSHA(t *testing.T) {
	bare := initBareRemote(t)

	// Push a second commit to bare so there is an older commit behind origin/HEAD.
	advancer := t.TempDir()
	runTestGit(t, advancer, "clone", "--quiet", bare, ".")
	olderSHA := runTestGit(t, advancer, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(advancer, "README.md"), []byte("newer main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, advancer, "add", "README.md")
	runTestGit(t, advancer, "commit", "-m", "Advance main")
	runTestGit(t, advancer, "push", "origin", "main")

	// Checkout detaches at olderSHA (like deploy.yaml with MACHINIST_MERGE_SHA),
	// makes no commits (Patch is empty), writes an uncommitted marker, and pauses at gate.
	req1 := stepsRequest(
		Step{Name: "checkout", Run: `git clone --quiet '` + bare + `' . && git checkout --detach '` + olderSHA + `'`},
		Step{Name: "staging", Run: `echo "staged" > marker.txt`},
		Step{Name: "approve-prod", Gate: &Gate{Message: "Promote?"}},
		Step{Name: "prod", Run: `true`},
	)
	res1, _ := run(t, req1)
	if res1.State != StateWaiting || res1.Checkpoint == nil {
		t.Fatalf("res1 = %+v", res1)
	}
	if len(res1.Checkpoint.Patch) != 0 {
		t.Fatalf("expected empty patch, got %d bytes", len(res1.Checkpoint.Patch))
	}
	if res1.Checkpoint.BaseSHA != olderSHA || res1.Checkpoint.HeadSHA != olderSHA {
		t.Fatalf("checkpoint BaseSHA=%q HeadSHA=%q, want %q", res1.Checkpoint.BaseSHA, res1.Checkpoint.HeadSHA, olderSHA)
	}

	// Resume on fresh checkout starting at newer origin/main -> restoreCheckpoint must
	// reset to olderSHA and restore marker.txt.
	req2 := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "staging", Run: `exit 99`},
		Step{Name: "approve-prod", Gate: &Gate{Message: "Promote?"}},
		Step{Name: "prod", Run: `
test "$(git rev-parse HEAD)" = "` + olderSHA + `"
grep -q "^hello$" README.md
grep -q "staged" marker.txt
printf 'Deployed pinned commit.\n' > "$MACHINIST_DIR/result.md"
`},
	)
	req2.ResumeFromStep = "prod"
	req2.Checkpoint = res1.Checkpoint

	res2, _ := run(t, req2)
	if res2.State != StateSucceeded {
		t.Fatalf("res2 = %+v", res2)
	}
}

func TestRestoreCheckpointFallsBackToBaseRefForLegacyCheckpoints(t *testing.T) {
	bare := initBareRemote(t)
	req1 := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "work", Run: `
echo "legacy work" > legacy.txt
git add legacy.txt
git commit -m "Legacy commit"
`},
		Step{Name: "approve", Gate: &Gate{Message: "Go?"}},
		Step{Name: "finish", Run: `true`},
	)
	res1, _ := run(t, req1)
	if res1.State != StateWaiting || res1.Checkpoint == nil {
		t.Fatalf("res1 = %+v", res1)
	}
	// Simulate a legacy checkpoint from before BaseSHA existed.
	res1.Checkpoint.BaseSHA = ""

	req2 := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "work", Run: `exit 99`},
		Step{Name: "approve", Gate: &Gate{Message: "Go?"}},
		Step{Name: "finish", Run: `
grep -q "legacy work" legacy.txt
printf 'Legacy restored.\n' > "$MACHINIST_DIR/result.md"
`},
	)
	req2.ResumeFromStep = "finish"
	req2.Checkpoint = res1.Checkpoint

	res2, _ := run(t, req2)
	if res2.State != StateSucceeded {
		t.Fatalf("res2 = %+v", res2)
	}
}

func TestGateFailsClosedWhenCheckpointExceedsMaxPatchBytes(t *testing.T) {
	bare := initBareRemote(t)
	req := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "huge", Run: `dd if=/dev/urandom of=blob.bin bs=1048576 count=5 2>/dev/null`},
		Step{Name: "approve", Gate: &Gate{Message: "Approve huge workspace?"}},
		Step{Name: "finish", Run: `true`},
	)

	res, _ := run(t, req)
	if res.State != StateFailed || res.FailedStep != "approve" {
		t.Fatalf("res = %+v, want failed at approve", res)
	}
	if !strings.Contains(res.Error, "limit") {
		t.Fatalf("res.Error = %q, want explicit size limit message", res.Error)
	}
	if res.Checkpoint != nil {
		t.Fatalf("expected nil checkpoint on oversize failure, got %+v", res.Checkpoint)
	}
	if res.Stages[2].State != string(StateFailed) || res.Stages[3].State != protocol.StageSkipped {
		t.Fatalf("stages = %+v", res.Stages)
	}
}

func TestGateDetailsValidationAndOptionalMissingFile(t *testing.T) {
	t.Run("missing details file succeeds with empty details", func(t *testing.T) {
		req := stepsRequest(
			Step{Name: "prep", Run: `true`},
			Step{Name: "approve", Gate: &Gate{Message: "Continue?", Details: "optional.md"}},
			Step{Name: "finish", Run: `true`},
		)
		res, _ := run(t, req)
		if res.State != StateWaiting || res.GateStep != "approve" || res.GateDetails != "" {
			t.Fatalf("res = %+v", res)
		}
	})

	t.Run("symlink details file fails closed", func(t *testing.T) {
		req := stepsRequest(
			Step{Name: "prep", Run: `ln -s /etc/hosts "$MACHINIST_DIR/spec.md"`},
			Step{Name: "approve", Gate: &Gate{Message: "Continue?", Details: "spec.md"}},
			Step{Name: "finish", Run: `true`},
		)
		res, _ := run(t, req)
		if res.State != StateFailed || res.FailedStep != "approve" || !strings.Contains(res.Error, "not a regular file") {
			t.Fatalf("res = %+v", res)
		}
	})

	t.Run("oversize details file fails closed", func(t *testing.T) {
		req := stepsRequest(
			Step{Name: "prep", Run: `dd if=/dev/zero bs=1024 count=70 2>/dev/null | tr '\0' 'a' > "$MACHINIST_DIR/spec.md"`},
			Step{Name: "approve", Gate: &Gate{Message: "Continue?", Details: "spec.md"}},
			Step{Name: "finish", Run: `true`},
		)
		res, _ := run(t, req)
		if res.State != StateFailed || res.FailedStep != "approve" || !strings.Contains(res.Error, "larger than") {
			t.Fatalf("res = %+v", res)
		}
	})

	t.Run("restoreCheckpoint ignores unsafe control filenames", func(t *testing.T) {
		root := t.TempDir()
		ws, err := PrepareWorkspace(WorkspaceOptions{
			Request: RunRequest{RunID: testRunID, TicketID: "t_1", Preset: "p", Branch: "b", GitName: "bot", GitEmail: "bot@example.test"},
			Root:    root,
			Home:    filepath.Join(root, "home"),
		})
		if err != nil {
			t.Fatal(err)
		}
		cp := &protocol.Checkpoint{
			FailedStep: "approve",
			ControlFiles: map[string]string{
				"spec.md":     "safe spec\n",
				"../evil.txt": "escape",
				".hidden":     "secret",
				"sub/a.txt":   "nested",
			},
		}
		if err := restoreCheckpoint(t.Context(), ws, cp, nil, nil); err != nil {
			t.Fatalf("restoreCheckpoint: %v", err)
		}
		if body, err := os.ReadFile(filepath.Join(ws.Control, "spec.md")); err != nil || string(body) != "safe spec\n" {
			t.Fatalf("spec.md = (%q, %v)", string(body), err)
		}
		if _, err := os.Stat(filepath.Join(root, "evil.txt")); !os.IsNotExist(err) {
			t.Fatalf("unsafe ../evil.txt was written: %v", err)
		}
		if _, err := os.Stat(filepath.Join(ws.Control, ".hidden")); !os.IsNotExist(err) {
			t.Fatalf("unsafe .hidden was written: %v", err)
		}
	})
}
