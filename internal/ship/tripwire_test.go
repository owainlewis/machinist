package ship

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestCheckTripwireCleanChangePasses(t *testing.T) {
	git := func(_ context.Context, stdout io.Writer, args ...string) (string, error) {
		switch {
		case len(args) >= 4 && args[0] == "diff" && args[1] == "--no-renames" && args[2] == "--name-only" && args[3] == "-z":
			_, _ = io.WriteString(stdout, "pkg/math/multiply.go\x00pkg/math/multiply_test.go\x00")
		case len(args) >= 3 && args[0] == "diff" && args[1] == "--no-renames" && args[2] == "--unified=0":
			_, _ = io.WriteString(stdout, "+++ b/pkg/math/multiply_test.go\n+func TestMultiply(t *testing.T) { os.Exit(1) }\n")
		default:
			t.Fatalf("unexpected git call: %v", args)
		}
		return "", nil
	}
	findings, err := CheckTripwire(t.Context(), git, "origin/main")
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Fatalf("expected no tripwire findings, got %v", findings)
	}
}

func TestCheckTripwireCatchesProtectedPathsAndSkippedTests(t *testing.T) {
	git := func(_ context.Context, stdout io.Writer, args ...string) (string, error) {
		switch {
		case len(args) >= 4 && args[0] == "diff" && args[1] == "--no-renames" && args[2] == "--name-only" && args[3] == "-z":
			_, _ = io.WriteString(stdout, strings.Join([]string{
				".github/workflows/déploy.yml",
				"ci.yml.disabled",
				".machinist/merge-policy.md",
				"db/migrations/004_drop_users.sql",
				"pkg/calc/calc_test.go",
				"web/app.test.js",
				"src/__tests__/widget.js",
				"src/lib.rs",
			}, "\x00")+"\x00")
		case len(args) >= 3 && args[0] == "diff" && args[1] == "--no-renames" && args[2] == "--unified=0":
			_, _ = io.WriteString(stdout, strings.Join([]string{
				"--- a/pkg/calc/calc_test.go",
				"+++ b/pkg/calc/calc_test.go",
				"@@ -10,0 +11 @@",
				"-\t// removed",
				"+\tt.Skip(\"flaky\")",
				"--- a/web/app.test.js",
				"+++ b/web/app.test.js",
				"@@ -5,0 +6 @@",
				"+test.skip('broken', () => {});",
				"+  xit('also skipped', () => {});",
				"--- a/src/__tests__/widget.js",
				"+++ b/src/__tests__/widget.js",
				"@@ -1,0 +2 @@",
				"+describe.skip('widget', () => {});",
				"--- a/src/lib.rs",
				"+++ b/src/lib.rs",
				"@@ -20,0 +21 @@",
				"+#[ignore = \"flaky\"]",
			}, "\n")+"\n")
		default:
			t.Fatalf("unexpected git call: %v", args)
		}
		return "", nil
	}
	findings, err := CheckTripwire(t.Context(), git, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"modifies workflow file .github/workflows/déploy.yml",
		"modifies merge policy .machinist/merge-policy.md",
		"modifies migration db/migrations/004_drop_users.sql",
		"skips tests in pkg/calc/calc_test.go (t.Skip)",
		"skips tests in web/app.test.js (test.skip)",
		"skips tests in web/app.test.js (xit)",
		"skips tests in src/__tests__/widget.js (describe.skip)",
		"skips tests in src/lib.rs (#[ignore])",
	}
	if strings.Join(findings, "\n") != strings.Join(want, "\n") {
		t.Fatalf("findings =\n%s\nwant:\n%s", strings.Join(findings, "\n"), strings.Join(want, "\n"))
	}
}

func TestApplyTripwireOverridesApprovedGateAndPersists(t *testing.T) {
	dir := t.TempDir()
	original := Gate{Decision: GateApprove, Risk: RiskLow, Reason: "Looks tiny."}
	updated, err := ApplyTripwire(dir, original, []string{"modifies workflow file .github/workflows/ship.yml"})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Decision != GateHumanReview || updated.Risk != RiskHigh || !updated.Tripwire {
		t.Fatalf("unexpected overridden gate: %+v", updated)
	}
	reloaded, err := ReadGate(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded != updated {
		t.Fatalf("persisted gate = %+v, want %+v", reloaded, updated)
	}
}

func TestGateLabelAndAutoCreateFallback(t *testing.T) {
	cases := []struct {
		name      string
		gate      Gate
		willMerge bool
		autoMerge bool
		wantLabel string
	}{
		{"tripwire", Gate{Decision: GateHumanReview, Risk: RiskHigh, Tripwire: true}, false, true, "merge-gate:tripwire"},
		{"auto-merge", Gate{Decision: GateApprove, Risk: RiskLow}, true, true, "merge-gate:auto-merge"},
		{"observe", Gate{Decision: GateApprove, Risk: RiskLow}, false, false, "merge-gate:observe"},
		{"human-review", Gate{Decision: GateHumanReview, Risk: RiskMedium}, false, true, "merge-gate:human-review"},
	}
	for _, tc := range cases {
		label, color, desc := GateLabel(tc.gate, tc.willMerge, tc.autoMerge)
		if label != tc.wantLabel || color == "" || desc == "" {
			t.Errorf("%s: GateLabel = (%q, %q, %q), want %q", tc.name, label, color, desc, tc.wantLabel)
		}
	}

	// Verify Merge creates missing label and retries pr edit.
	dir := control(t, accepted)
	writeGate(t, dir, `{"decision":"human_review","risk":"high","reason":"Tripwire: modifies workflow file .github/workflows/ci.yml","tripwire":true}`)
	var calls []string
	editAttempts := 0
	gh := func(_ context.Context, args ...string) ([]byte, string, error) {
		joined := strings.Join(args, " ")
		calls = append(calls, joined)
		if args[0] == "pr" && args[1] == "view" {
			return []byte(`{"number":7,"url":"https://github.com/o/r/pull/7","state":"OPEN","headRefOid":"sha1"}`), "", nil
		}
		if args[0] == "pr" && args[1] == "edit" {
			editAttempts++
			if editAttempts == 1 {
				return nil, "label not found", errors.New("exit status 1")
			}
		}
		return nil, "", nil
	}
	if err := Merge(t.Context(), MergeOptions{Control: dir, Branch: "machinist/t_1", AutoMerge: true, RequireGate: true, GH: gh}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 5 {
		t.Fatalf("expected 5 gh calls (view, comment, edit fail, label create, edit retry), got %q", calls)
	}
	if !strings.Contains(calls[1], "Human review required (tripwire)") {
		t.Fatalf("expected tripwire heading in comment: %q", calls[1])
	}
	if !strings.HasPrefix(calls[3], "label create merge-gate:tripwire ") {
		t.Fatalf("expected label create fallback, got %q", calls[3])
	}
	if calls[4] != "pr edit 7 --add-label merge-gate:tripwire" {
		t.Fatalf("expected retry pr edit, got %q", calls[4])
	}
}

func TestMergeRemovesStaleOutcomeLabelsOnRerun(t *testing.T) {
	dir := control(t, accepted)
	writeGate(t, dir, `{"decision":"human_review","risk":"high","reason":"Tripwire: modifies workflow file .github/workflows/ci.yml","tripwire":true}`)
	var calls []string
	gh := func(_ context.Context, args ...string) ([]byte, string, error) {
		calls = append(calls, strings.Join(args, " "))
		if args[0] == "pr" && args[1] == "view" {
			return []byte(`{"number":7,"url":"https://github.com/o/r/pull/7","state":"OPEN","headRefOid":"sha2","labels":[{"name":"merge-gate:auto-merge"},{"name":"bug"}]}`), "", nil
		}
		return nil, "", nil
	}
	if err := Merge(t.Context(), MergeOptions{Control: dir, Branch: "machinist/t_1", AutoMerge: true, RequireGate: true, GH: gh}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 4 {
		t.Fatalf("expected 4 gh calls (view, comment, add-label, remove-label), got %q", calls)
	}
	if calls[2] != "pr edit 7 --add-label merge-gate:tripwire" {
		t.Fatalf("expected add-label call, got %q", calls[2])
	}
	if calls[3] != "pr edit 7 --remove-label merge-gate:auto-merge" {
		t.Fatalf("expected stale label removal (keeping unrelated 'bug' label), got %q", calls[3])
	}
}
