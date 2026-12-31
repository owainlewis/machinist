package e2e

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/tickets"
)

func seedCustomBaseBranch(t *testing.T, remote string) {
	t.Helper()
	seed := t.TempDir()
	git(t, seed, "clone", "--quiet", remote, ".")
	// Commit a strict merge policy on the default branch (main / origin/HEAD).
	writeFile(t, filepath.Join(seed, ".machinist", "merge-policy.md"), "STRICT_DEFAULT_BRANCH_POLICY\n", 0o644)
	git(t, seed, "add", ".machinist/merge-policy.md")
	git(t, seed, "commit", "--quiet", "-m", "Add default branch merge policy")
	git(t, seed, "push", "--quiet", "origin", "main")

	// Create custom target branch feature/batch with a weakened policy, a workflow
	// file already on the target branch, and a marker file.
	git(t, seed, "switch", "--quiet", "-c", "feature/batch")
	writeFile(t, filepath.Join(seed, ".machinist", "merge-policy.md"), "WEAK_FEATURE_BRANCH_POLICY\n", 0o644)
	writeFile(t, filepath.Join(seed, ".github", "workflows", "batch.yml"), "name: batch\n", 0o644)
	writeFile(t, filepath.Join(seed, "batch.txt"), "from feature/batch\n", 0o644)
	git(t, seed, "add", ".")
	git(t, seed, "commit", "--quiet", "-m", "Feature batch base commits")
	git(t, seed, "push", "--quiet", "-u", "origin", "feature/batch")
}

func customBaseClaudeScript(output string) string {
	return `#!/bin/sh
set -e
case "$*" in
*"Your step is to open the pull request"*)
  cat > /dev/null
  echo "## Summary" > "$MACHINIST_DIR/body.md"
  if [ -n "${MACHINIST_BASE_BRANCH:-}" ]; then
    gh pr create --head "$MACHINIST_BRANCH" --base "$MACHINIST_BASE_BRANCH" --title "Targeted change" --body-file "$MACHINIST_DIR/body.md" > /dev/null
  else
    gh pr create --head "$MACHINIST_BRANCH" --title "Targeted change" --body-file "$MACHINIST_DIR/body.md" > /dev/null
  fi
  echo "Opened: $(gh pr view "$MACHINIST_BRANCH")" > "$MACHINIST_DIR/result.md"
  exit 0;;
*"Your step is to judge whether this change is safe to auto-merge"*)
  cat > /dev/null
  printf '%s' "$*" > ` + output + `/merge-gate-args
  git show origin/HEAD:.machinist/merge-policy.md > ` + output + `/policy-from-origin-head
  cat .machinist/merge-policy.md > ` + output + `/policy-from-worktree
  git diff --name-only "${MACHINIST_BASE_REF:-origin/HEAD}...HEAD" > ` + output + `/diff-names
  echo '{"decision":"approve","risk":"low","reason":"Low-risk change against target base branch."}' > "$MACHINIST_DIR/merge-gate.json"
  exit 0;;
esac
` + fakeLaterSteps(output) + `cat > /dev/null
printf '%s|%s\n' "$MACHINIST_BASE_BRANCH" "$MACHINIST_BASE_REF" > ` + output + `/base-env
test -f batch.txt
if [ -f work.txt ]; then
  echo "rerun" >> work.txt
  git add work.txt
  git commit --quiet -m "Second work commit"
else
  echo "work" > work.txt
  git add work.txt
  git commit --quiet -m "First work commit"
fi
echo '{"type":"result","subtype":"success","num_turns":1,"duration_ms":100,"total_cost_usd":0.05,"usage":{"input_tokens":10,"output_tokens":5}}'
`
}

func TestEndToEndCustomBaseBranchCheckoutPublishMergeGateAndRerun(t *testing.T) {
	s := startWith(t, options{docker: true, claude: customBaseClaudeScript, factory: installReviewPipeline, github: "  auto_merge: true\n"})
	seedCustomBaseBranch(t, s.remote)

	status, body := s.call(t, http.MethodPost, "/machinist/run", map[string]any{
		"key":         "e2e:custom-base",
		"preset":      "with-review",
		"base_branch": "feature/batch",
		"vars":        map[string]string{"repo": "owner/repo"},
		"prompt":      "Add work on feature/batch",
	})
	if status != http.StatusCreated {
		t.Fatalf("POST /machinist/run status = %d: %s", status, body)
	}
	var started struct {
		ID         string `json:"id"`
		BaseBranch string `json:"base_branch"`
	}
	if err := json.Unmarshal(body, &started); err != nil {
		t.Fatalf("decode run response: %v", err)
	}
	if started.BaseBranch != "feature/batch" {
		t.Fatalf("started.BaseBranch = %q, want feature/batch", started.BaseBranch)
	}

	done := s.waitForState(t, started.ID, tickets.StateDone)
	if done.PRState != tickets.PRMerged || done.BaseBranch != "feature/batch" {
		t.Fatalf("done ticket = %+v", done)
	}

	// Verify step environment variables.
	baseEnv, err := os.ReadFile(filepath.Join(s.output, "base-env"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(baseEnv)) != "feature/batch|origin/feature/batch" {
		t.Fatalf("base-env = %q, want feature/batch|origin/feature/batch", baseEnv)
	}

	// Verify merge-gate security invariant: policy comes from origin/HEAD (main),
	// even while the working tree / feature branch has a weakened policy, and the
	// diff is computed against origin/feature/batch (only work.txt, NOT batch.yml).
	originHeadPolicy, err := os.ReadFile(filepath.Join(s.output, "policy-from-origin-head"))
	if err != nil {
		t.Fatal(err)
	}
	worktreePolicy, err := os.ReadFile(filepath.Join(s.output, "policy-from-worktree"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(originHeadPolicy)) != "STRICT_DEFAULT_BRANCH_POLICY" {
		t.Fatalf("policy-from-origin-head = %q", originHeadPolicy)
	}
	if strings.TrimSpace(string(worktreePolicy)) != "WEAK_FEATURE_BRANCH_POLICY" {
		t.Fatalf("policy-from-worktree = %q", worktreePolicy)
	}
	diffNames, err := os.ReadFile(filepath.Join(s.output, "diff-names"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(diffNames)) != "work.txt" {
		t.Fatalf("merge-gate diff names = %q, want work.txt only", diffNames)
	}
	mergeGateArgs, err := os.ReadFile(filepath.Join(s.output, "merge-gate-args"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mergeGateArgs), "origin/HEAD:.machinist/merge-policy.md") ||
		!strings.Contains(string(mergeGateArgs), "${MACHINIST_BASE_REF:-origin/HEAD}...HEAD") {
		t.Fatalf("merge-gate prompt missing expected policy/diff instructions:\n%s", mergeGateArgs)
	}

	// Verify gh pr create passed --base feature/batch.
	calls := s.github.Calls()
	if !strings.Contains(strings.Join(calls, " "), "rules/branches/feature%2Fbatch") {
		t.Fatalf("custom base rules were not checked: %v", calls)
	}
	if !slices.ContainsFunc(calls, func(line string) bool {
		return strings.Contains(line, "pr create") && strings.Contains(line, "--base feature/batch")
	}) {
		t.Fatalf("gh calls missing --base feature/batch:\n%s", strings.Join(calls, "\n"))
	}

	// Verify the pushed branch forked from feature/batch (has batch.txt + work.txt, 1 commit ahead of feature/batch).
	branch := "machinist/" + started.ID
	ahead := git(t, s.remote, "rev-list", "--count", "refs/heads/feature/batch..refs/heads/"+branch)
	if ahead != "1" {
		t.Fatalf("commits ahead of feature/batch = %q, want 1", ahead)
	}

	// Rerun on the same job: checkout switches to existing machinist/<id> branch,
	// preserving work.txt and adding a second commit on top of it.
	status, body = s.call(t, http.MethodPost, "/machinist/jobs/"+started.ID+"/rerun", nil)
	if status != http.StatusOK {
		t.Fatalf("rerun status = %d: %s", status, body)
	}
	s.waitForState(t, started.ID, tickets.StateDone)
	aheadAfterRerun := git(t, s.remote, "rev-list", "--count", "refs/heads/feature/batch..refs/heads/"+branch)
	if aheadAfterRerun != "2" {
		t.Fatalf("commits ahead of feature/batch after rerun = %q, want 2", aheadAfterRerun)
	}
}

func TestEndToEndMissingRemoteBaseBranchFailsCheckoutClearly(t *testing.T) {
	s := startWith(t, options{claude: customBaseClaudeScript})

	status, body := s.call(t, http.MethodPost, "/machinist/run", map[string]any{
		"key":         "e2e:missing-base",
		"base_branch": "does-not-exist",
		"vars":        map[string]string{"repo": "owner/repo"},
		"prompt":      "Try missing base branch",
	})
	if status != http.StatusCreated {
		t.Fatalf("POST /machinist/run status = %d: %s", status, body)
	}
	var started struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &started); err != nil {
		t.Fatal(err)
	}

	failed := s.waitForState(t, started.ID, tickets.StateFailed)
	runs, err := s.store.Runs(t.Context(), failed.ID)
	if err != nil || len(runs) == 0 {
		t.Fatalf("runs = %+v, err = %v", runs, err)
	}
	lastRun := runs[len(runs)-1]
	if lastRun.FailedStep != "checkout" {
		t.Fatalf("FailedStep = %q, want checkout (run=%+v)", lastRun.FailedStep, lastRun)
	}
	latestMsg, err := s.store.LatestMessage(t.Context(), failed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(latestMsg, "does-not-exist") || !strings.Contains(latestMsg, "does not exist on origin") {
		t.Fatalf("failure message = %q, want clear missing base branch message", latestMsg)
	}
}
