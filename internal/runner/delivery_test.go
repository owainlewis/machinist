package runner

import "testing"

func TestRunnerBindsDeliveryProofToReviewedCommit(t *testing.T) {
	bare := initBareRemote(t)
	for _, mutation := range []string{"same", "after review", "during review", "replaced gate", "workflow change", "dirty", "pre-existing", "symlink", "pipe"} {
		t.Run(mutation, func(t *testing.T) {
			edit := `echo changed >> README.md
git commit -qam change`
			review := `echo '{"verdict":"accepted"}' > "$MACHINIST_DIR/review.json"`
			before := "true"
			after := "true"
			reason := "safe"
			switch mutation {
			case "dirty":
				before = "echo dirty >> README.md"
			case "pre-existing":
				before = review
			case "workflow change":
				before = `mkdir -p .github/workflows && echo changed > .github/workflows/build.yml && git add . && git commit -qm change`
			case "symlink":
				review = `echo '{"verdict":"accepted"}' > "$MACHINIST_DIR/old" && ln -s old "$MACHINIST_DIR/review.json"`
			case "pipe":
				review = `mkfifo "$MACHINIST_DIR/review.json"`
			case "after review":
				after = edit
			case "during review":
				review += "\n" + edit
			case "replaced gate":
				reason = "different"
			}
			req := stepsRequest(
				Step{Name: "checkout", Run: checkoutScript(bare)},
				Step{Name: "setup", Run: `mkdir -p .machinist
echo policy > .machinist/merge-policy.md
git add .machinist/merge-policy.md
git commit -qm policy
git update-ref refs/remotes/origin/main HEAD`},
				Step{Name: "change", Run: before},
				Step{Name: "review", Run: review},
				Step{Name: "publish", Run: after},
				Step{Name: "merge-gate", Run: `echo '{"decision":"approve","risk":"low","reason":"safe"}' > "$MACHINIST_DIR/merge-gate.json"`},
				Step{Name: "merge", Run: `printf '{"head":"%s","reviewed_base":"%s","policy_blob":"%s","verdict":"accepted","merge_gate_decision":"approve","merge_gate_risk":"low","merge_gate_reason":"` + reason + `"}' "$(git rev-parse HEAD)" "$(git rev-parse origin/HEAD)" "$(git rev-parse origin/HEAD:.machinist/merge-policy.md)" > "$MACHINIST_DIR/ship.json"`},
			)
			result, _ := run(t, req)
			if result.State != StateSucceeded || result.Ship == nil || (result.Ship.PolicyBlob != "") != (mutation == "same") {
				t.Fatalf("state=%s proof=%+v error=%s", result.State, result.Ship, result.Error)
			}
		})
	}
}
