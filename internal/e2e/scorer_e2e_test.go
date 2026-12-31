package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/tickets"
)

func TestScorerEndToEndOptInSamplingAndFailureIsolation(t *testing.T) {
	codexBin := t.TempDir()
	codexOut := t.TempDir()
	installFakeCodex(t, codexBin, codexOut)
	t.Setenv("PATH", codexBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	rubric100 := `---
name: Request fit
harness: codex
model: gpt-5-codex
sampling_rate: 100
passing_score: 2
labels:
  - {value: missed, score: 0}
  - {value: partial, score: 1}
  - {value: met, score: 2}
---
Compare the original request with the completed diff and explain in one sentence.
`
	rubric0 := strings.Replace(rubric100, "sampling_rate: 100", "sampling_rate: 0", 1)

	s := startWith(t, options{docker: true,
		claude: builderClaudeWithCodeChange,
		factory: func(t *testing.T, directory string) {
			installReviewPipeline(t, directory)
			writeFile(t, filepath.Join(directory, "scorers", "quality.md"), rubric100, 0o600)
			writeFile(t, filepath.Join(directory, "scorers", "disabled.md"), rubric0, 0o600)
			setPipeline(t, directory, "scored", "description: Default with quality scorer.\nextends: with-review\nscorers: [quality]\n")
			setPipeline(t, directory, "rate0", "description: Default with 0% scorer.\nextends: with-review\nscorers: [disabled]\n")
			setPipeline(t, directory, "optout", "description: Explicitly disables inherited scorer.\nextends: scored\nscorers: []\n")
		},
	})

	runAndMerge := func(key, preset, prompt string, prNum int) (tickets.Ticket, string) {
		t.Helper()
		s.github.SetChecks([]map[string]string{{"name": "test", "bucket": "pending"}})
		status, body := s.call(t, http.MethodPost, "/machinist/run", map[string]any{
			"key":    key,
			"preset": preset,
			"vars":   map[string]string{"repo": "owner/repo"},
			"prompt": prompt,
			"model":  "claude-opus-builder-override",
		})
		var created jobView
		if err := json.Unmarshal(body, &created); err != nil || status != http.StatusCreated {
			t.Fatalf("create job %s: status=%d body=%s err=%v", key, status, body, err)
		}
		openTk := s.waitForState(t, created.ID, tickets.StatePRReady)
		mergeSHA := squashBranchOntoMain(t, s.remote, openTk.Branch(), fmt.Sprintf("%s (#%d)", key, prNum))
		parentSHA := git(t, s.remote, "rev-parse", mergeSHA+"^1")
		patch := gitOutputOrFail(t, s.remote, "diff", "--no-ext-diff", "--no-textconv", "--no-color", parentSHA, mergeSHA)
		s.github.SetCommit(mergeSHA, map[string]any{
			"sha":     mergeSHA,
			"parents": []map[string]string{{"sha": parentSHA}},
			"files": []map[string]any{{
				"filename": "allowlist.go",
				"status":   "modified",
				"patch":    patch,
			}},
		})
		s.github.SetMergeSHA(openTk.PRNumber, mergeSHA)
		s.github.SetChecks([]map[string]string{{"name": "test", "bucket": "pass"}})
		doneTk := s.waitForState(t, created.ID, tickets.StateDone)
		return doneTk, mergeSHA
	}

	// 1. Happy path: opted-in pipeline at 100% runs real scorer daemon end-to-end.
	doneScored, mergeSHA := runAndMerge("e2e-scored-1", "scored", "Accept owner/.github with regression tests.", 7)

	var scoredObs tickets.ScorerObservation
	eventually(t, "scored observation recorded", func() bool {
		status, body := s.call(t, http.MethodGet, "/api/v1/tickets/"+doneScored.ID+"/scores", nil)
		if status != http.StatusOK {
			return false
		}
		var resp struct {
			Scores []tickets.ScorerObservation `json:"scores"`
		}
		if json.Unmarshal(body, &resp) != nil || len(resp.Scores) != 1 {
			return false
		}
		if resp.Scores[0].Status != tickets.ScorerScored {
			return false
		}
		scoredObs = resp.Scores[0]
		return true
	})

	if scoredObs.CommitSHA != mergeSHA || scoredObs.Label != "met" || scoredObs.Score == nil || *scoredObs.Score != 2 || scoredObs.Passed == nil || !*scoredObs.Passed {
		t.Fatalf("unexpected scored observation: %+v", scoredObs)
	}
	if scoredObs.Tokens == nil || *scoredObs.Tokens != 150 || scoredObs.Cost != nil || !scoredObs.CostUnknown {
		t.Fatalf("expected tokens=150 and unknown cost, got %+v", scoredObs)
	}
	if scoredObs.RubricRevision == "" || scoredObs.ParentRunID == "" || scoredObs.Model != "gpt-5-codex" {
		t.Fatalf("missing observation metadata: %+v", scoredObs)
	}
	// Verify scorer received pinned request + diff and NO GH_TOKEN / builder override.
	stdinBytes, err := os.ReadFile(filepath.Join(codexOut, "codex-stdin"))
	if err != nil {
		t.Fatalf("read codex-stdin: %v", err)
	}
	if !strings.Contains(string(stdinBytes), "Accept owner/.github with regression tests.") || !strings.Contains(string(stdinBytes), mergeSHA) {
		t.Fatalf("scorer stdin missing pinned evidence:\n%s", string(stdinBytes))
	}
	envBytes, err := os.ReadFile(filepath.Join(codexOut, "codex-env"))
	if err != nil {
		t.Fatalf("read codex-env: %v", err)
	}
	if strings.Contains(string(envBytes), "\nGH_TOKEN=") || strings.HasPrefix(string(envBytes), "GH_TOKEN=") || strings.Contains(string(envBytes), "GITHUB_TOKEN=") {
		t.Fatalf("scorer env leaked GitHub token:\n%s", string(envBytes))
	}
	callsAfterFirst := codexCallCount(t, codexOut)
	if callsAfterFirst != 1 {
		t.Fatalf("codex calls = %d, want 1", callsAfterFirst)
	}

	// 2. Opt-out (scorers: []) and 0% sampling incur zero codex calls.
	doneOptOut, _ := runAndMerge("e2e-optout-1", "optout", "Opted out change.", 8)
	doneRate0, _ := runAndMerge("e2e-rate0-1", "rate0", "Zero-sampled change.", 9)
	for _, id := range []string{doneOptOut.ID, doneRate0.ID} {
		status, body := s.call(t, http.MethodGet, "/api/v1/tickets/"+id, nil)
		if status != http.StatusOK || strings.Contains(string(body), `"scores"`) {
			t.Fatalf("job %s should hide scores: status=%d body=%s", id, status, body)
		}
	}
	if got := codexCallCount(t, codexOut); got != callsAfterFirst {
		t.Fatalf("codex calls grew to %d after opt-out/rate-0 jobs, want %d", got, callsAfterFirst)
	}

	// 3. Malformed scorer output records unavailable without altering parent outcome or retrying.
	writeFile(t, filepath.Join(codexOut, "codex-mode"), "malformed", 0o600)
	doneMalformed, _ := runAndMerge("e2e-malformed-1", "scored", "Malformed scorer reply test.", 10)
	var badObs tickets.ScorerObservation
	eventually(t, "malformed scorer recorded as unavailable", func() bool {
		status, body := s.call(t, http.MethodGet, "/api/v1/tickets/"+doneMalformed.ID+"/scores", nil)
		if status != http.StatusOK {
			return false
		}
		var resp struct {
			Scores []tickets.ScorerObservation `json:"scores"`
		}
		if json.Unmarshal(body, &resp) != nil || len(resp.Scores) != 1 || resp.Scores[0].Status != tickets.ScorerUnavailable {
			return false
		}
		badObs = resp.Scores[0]
		return true
	})
	if badObs.Score != nil || badObs.Passed != nil || !strings.Contains(badObs.Error, "malformed") {
		t.Fatalf("malformed obs = %+v", badObs)
	}
	parentAfter, err := s.store.Ticket(t.Context(), doneMalformed.ID)
	if err != nil || parentAfter.State != tickets.StateDone || parentAfter.PRState != tickets.PRMerged {
		t.Fatalf("parent altered by malformed scorer output: %+v err=%v", parentAfter, err)
	}
	if got := codexCallCount(t, codexOut); got != callsAfterFirst+1 {
		t.Fatalf("codex calls = %d, want %d (no automatic retries)", got, callsAfterFirst+1)
	}
}

func gitOutputOrFail(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitOutput(dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
