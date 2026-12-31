package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/tickets"
	_ "modernc.org/sqlite"
)

const (
	testMergeSHA  = "0123456789abcdef0123456789abcdef01234567"
	testParentSHA = "fedcba9876543210fedcba9876543210fedcba98"
)

func scorerFactoryWithRate(t *testing.T, rate int, scorerHarness, scorerModel, rubricBody string) *factory.Factory {
	t.Helper()
	dir := t.TempDir()
	mustWrite := func(rel, body string) {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	modelLine := ""
	if scorerModel != "" {
		modelLine = "model: " + scorerModel + "\n"
	}
	mustWrite("agents/implement.md", "---\nharness: claude\n---\nImplement the change.\n")
	mustWrite("scorers/quality.md", fmt.Sprintf(`---
name: Request fit
harness: %s
%ssampling_rate: %d
passing_score: 2
labels:
  - {value: missed, score: 0}
  - {value: partial, score: 1}
  - {value: met, score: 2}
---
%s
`, scorerHarness, modelLine, rate, rubricBody))
	mustWrite("factory.yaml", `schema_version: "1"
pipelines:
  default:
    description: Scored pipeline.
    scorers: [quality]
    steps:
      - name: implement
        agent: implement
  unscored:
    description: Unscored pipeline.
    steps:
      - name: implement
        agent: implement
  gated:
    description: Gated scored pipeline.
    scorers: [quality]
    steps:
      - name: checkout
        run: echo checkout
      - name: approve
        gate: Ship?
      - name: implement
        agent: implement
`)
	loaded, err := factory.Load(dir)
	if err != nil {
		t.Fatalf("factory.Load: %v", err)
	}
	return loaded
}

func validCommit(sha, parent string) ghclient.Commit {
	return ghclient.Commit{
		SHA:     sha,
		Parents: []ghclient.CommitParent{{SHA: parent}},
		Files: []ghclient.CommitFile{
			{
				Filename:  "allowlist.go",
				Status:    "modified",
				Additions: 2,
				Deletions: 1,
				Changes:   3,
				Patch:     "@@ -1,2 +1,3 @@\n package allowlist\n+func AllowDotGitHub() bool { return true }",
			},
		},
	}
}

func runMergedParentJob(t *testing.T, eng *Engine, key, preset, body, mergeSHA string) (tickets.Ticket, string) {
	t.Helper()
	ctx := t.Context()
	tk, created, err := eng.Store.CreateTicket(ctx, tickets.NewTicket{
		Source:    "api",
		Repo:      "owner/repo",
		Title:     "Accept .github",
		Body:      body,
		Agent:     preset,
		Harness:   "claude",
		Model:     "claude-opus-builder-override",
		CreatedBy: "alice",
		SourceKey: key,
	})
	if err != nil || !created {
		t.Fatalf("CreateTicket: %v (created=%v)", err, created)
	}
	if err := eng.Tick(ctx); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	req, err := eng.Assign(ctx, "runner-builder", []string{protocol.StepsHarness, "claude"}, nil, true)
	if err != nil || req == nil {
		t.Fatalf("Assign parent = (%+v, %v)", req, err)
	}
	pr := &PR{Number: 42, Merged: true, MergeSHA: mergeSHA, ChangedAt: eng.now()}
	prevFindPR := eng.FindPR
	eng.FindPR = func(context.Context, string, string) (*PR, error) { return pr, nil }
	defer func() { eng.FindPR = prevFindPR }()
	if err := eng.Complete(ctx, req.RunID, protocol.Completion{
		State:  tickets.RunSucceeded,
		Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Merged."},
	}); err != nil {
		t.Fatalf("Complete parent: %v", err)
	}
	doneTicket, err := eng.Store.Ticket(ctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if doneTicket.State != tickets.StateVerifying || doneTicket.PRState != tickets.PRMerged {
		t.Fatalf("parent ticket not merged: %+v", doneTicket)
	}
	return doneTicket, req.RunID
}

func TestScorerOptInSamplingAndExecutionLifecycle(t *testing.T) {
	t.Run("scoring off incurs zero calls", func(t *testing.T) {
		store := openStore(t)
		var commitCalls atomic.Int32
		eng := New(Options{
			Store:      store,
			Factory:    scorerFactoryWithRate(t, 100, "codex", "gpt-5-codex", "Compare request and diff."),
			RunTimeout: time.Hour,
			Handle:     "machinist-bot",
			Commit: func(context.Context, string, string) (ghclient.Commit, error) {
				commitCalls.Add(1)
				return validCommit(testMergeSHA, testParentSHA), nil
			},
		})
		tk, _ := runMergedParentJob(t, eng, "off:1", "unscored", "Add feature X.", testMergeSHA)
		if req, err := eng.Assign(t.Context(), "runner-codex", []string{protocol.StepsHarness, "codex"}, nil, true); err != nil || req != nil {
			t.Fatalf("Assign after unscored merge = (%+v, %v), want nil", req, err)
		}
		obs, err := store.ScorerObservationsForTicket(t.Context(), tk.ID)
		if err != nil || len(obs) != 0 || commitCalls.Load() != 0 {
			t.Fatalf("obs=%+v commitCalls=%d err=%v, want none", obs, commitCalls.Load(), err)
		}
	})

	t.Run("sampling_rate 0 incurs zero calls", func(t *testing.T) {
		store := openStore(t)
		var commitCalls atomic.Int32
		eng := New(Options{
			Store:      store,
			Factory:    scorerFactoryWithRate(t, 0, "codex", "gpt-5-codex", "Compare request and diff."),
			RunTimeout: time.Hour,
			Handle:     "machinist-bot",
			Commit: func(context.Context, string, string) (ghclient.Commit, error) {
				commitCalls.Add(1)
				return validCommit(testMergeSHA, testParentSHA), nil
			},
		})
		tk, _ := runMergedParentJob(t, eng, "rate0:1", "default", "Add feature X.", testMergeSHA)
		if req, err := eng.Assign(t.Context(), "runner-codex", []string{protocol.StepsHarness, "codex"}, nil, true); err != nil || req != nil {
			t.Fatalf("Assign with sampling_rate 0 = (%+v, %v), want nil", req, err)
		}
		obs, err := store.ScorerObservationsForTicket(t.Context(), tk.ID)
		if err != nil || len(obs) != 0 || commitCalls.Load() != 0 {
			t.Fatalf("obs=%+v commitCalls=%d err=%v, want none", obs, commitCalls.Load(), err)
		}
	})

	t.Run("sampling_rate 100 scores with pinned evidence, unknown cost stays unknown, builder override never leaks", func(t *testing.T) {
		store := openStore(t)
		fac := scorerFactoryWithRate(t, 100, "codex", "gpt-5-codex", "Compare request and diff.")
		eng := New(Options{
			Store:         store,
			Factory:       fac,
			RunTimeout:    time.Hour,
			ScorerTimeout: 2 * time.Minute,
			Handle:        "machinist-bot",
			Commit: func(context.Context, string, string) (ghclient.Commit, error) {
				return validCommit(testMergeSHA, testParentSHA), nil
			},
		})
		tk, parentRunID := runMergedParentJob(t, eng, "rate100:1", "default", "Accept owner/.github with a regression test.", testMergeSHA)

		// Duplicate delivery of merge hook must not enqueue a second observation.
		eng.enqueueScorerAfterMerge(t.Context(), tk, testMergeSHA)

		// Runner without codex cannot claim scorer run.
		if req, err := eng.Assign(t.Context(), "runner-claude", []string{protocol.StepsHarness, "claude"}, nil, true); err != nil || req != nil {
			t.Fatalf("claude runner claimed codex scorer: (%+v, %v)", req, err)
		}

		// Runner with codex claims repo-less, bounded RunRequest.
		scoreReq, err := eng.Assign(t.Context(), "runner-codex", []string{protocol.StepsHarness, "codex"}, nil, true)
		if err != nil || scoreReq == nil {
			t.Fatalf("Assign scorer = (%+v, %v)", scoreReq, err)
		}
		if scoreReq.Repository != "" || scoreReq.GitHubToken != "" {
			t.Fatalf("scorer RunRequest leaked repo/token: repo=%q token=%q", scoreReq.Repository, scoreReq.GitHubToken)
		}
		if scoreReq.TimeoutMillis != (2 * time.Minute).Milliseconds() {
			t.Fatalf("scorer TimeoutMillis = %d, want %d", scoreReq.TimeoutMillis, (2 * time.Minute).Milliseconds())
		}
		if !strings.Contains(scoreReq.Prompt, "Accept owner/.github with a regression test.") || !strings.Contains(scoreReq.Prompt, testMergeSHA) || !strings.Contains(scoreReq.Prompt, "AllowDotGitHub") {
			t.Fatalf("scorer prompt missing pinned request/diff:\n%s", scoreReq.Prompt)
		}
		agentMD := scoreReq.Files["agents/quality.md"]
		if !strings.Contains(agentMD, "harness: codex\n") || !strings.Contains(agentMD, "model: \"gpt-5-codex\"\n") || strings.Contains(agentMD, "claude-opus-builder-override") {
			t.Fatalf("scorer agent file wrong:\n%s", agentMD)
		}

		// Heartbeat works on scorer run ID and does not cancel.
		if cancel, err := eng.Heartbeat(t.Context(), scoreReq.RunID); err != nil || cancel {
			t.Fatalf("Heartbeat(scorer) = (%v, %v), want (false, nil)", cancel, err)
		}

		// Complete scorer with reported tokens, reported model, and unknown cost (Cost=nil, CostUnknown=true).
		tokens := int64(240)
		completion := protocol.Completion{
			State:  tickets.RunSucceeded,
			Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: `{"label":"met","reason":"Implements .github handling with test."}`},
			Stages: []protocol.StageResult{
				{
					Name:           "score",
					Kind:           "step",
					State:          tickets.RunSucceeded,
					Tokens:         &tokens,
					Cost:           nil,
					CostUnknown:    true,
					DurationMillis: 1450,
					Agents:         []protocol.Agent{{Name: "quality", Harness: "codex", Model: "gpt-5-codex-2026"}},
				},
			},
		}
		if err := eng.Complete(t.Context(), scoreReq.RunID, completion); err != nil {
			t.Fatalf("Complete scorer: %v", err)
		}
		// Duplicate completion returns ErrRunNotActive and preserves first observation.
		if err := eng.Complete(t.Context(), scoreReq.RunID, completion); !errors.Is(err, tickets.ErrRunNotActive) {
			t.Fatalf("duplicate Complete scorer err = %v, want ErrRunNotActive", err)
		}

		obsList, err := store.ScorerObservationsForTicket(t.Context(), tk.ID)
		if err != nil || len(obsList) != 1 {
			t.Fatalf("observations = (%+v, %v), want 1", obsList, err)
		}
		obs := obsList[0]
		if obs.ParentRunID != parentRunID || obs.CommitSHA != testMergeSHA || obs.RubricRevision != fac.Scorers["quality"].Digest {
			t.Fatalf("observation identity mismatch: %+v", obs)
		}
		if obs.Status != tickets.ScorerScored || obs.Label != "met" || obs.Score == nil || *obs.Score != 2 || obs.PassingScore == nil || *obs.PassingScore != 2 || obs.Passed == nil || !*obs.Passed {
			t.Fatalf("observation verdict mismatch: %+v", obs)
		}
		if obs.Model != "gpt-5-codex-2026" || obs.DurationMillis != 1450 || obs.Tokens == nil || *obs.Tokens != 240 || obs.Cost != nil || !obs.CostUnknown {
			t.Fatalf("observation usage/cost mismatch: %+v", obs)
		}
	})

	t.Run("intermediate sampling rate is stable per run and scorer", func(t *testing.T) {
		store := openStore(t)
		var commitCalls atomic.Int32
		eng := New(Options{
			Store:      store,
			Factory:    scorerFactoryWithRate(t, 50, "codex", "", "Compare request and diff."),
			RunTimeout: time.Hour,
			Handle:     "machinist-bot",
			Commit: func(context.Context, string, string) (ghclient.Commit, error) {
				commitCalls.Add(1)
				return validCommit(testMergeSHA, testParentSHA), nil
			},
		})
		var sampledIn, sampledOut int
		for i := range 30 {
			tk, parentRunID := runMergedParentJob(t, eng, fmt.Sprintf("mid:%d", i), "default", fmt.Sprintf("Request %d", i), testMergeSHA)
			wantSampled := factory.ShouldSampleScorer(parentRunID, "quality", 50)
			// Duplicate delivery must keep the same decision.
			eng.enqueueScorerAfterMerge(t.Context(), tk, testMergeSHA)
			obs, err := store.ScorerObservationsForTicket(t.Context(), tk.ID)
			if err != nil {
				t.Fatal(err)
			}
			if wantSampled {
				sampledIn++
				if len(obs) != 1 || obs[0].Status != tickets.ScorerQueued {
					t.Fatalf("run %s expected sampled in, got %+v", parentRunID, obs)
				}
			} else {
				sampledOut++
				if len(obs) != 0 {
					t.Fatalf("run %s expected sampled out with 0 observations, got %+v", parentRunID, obs)
				}
			}
		}
		if sampledIn == 0 || sampledOut == 0 {
			t.Fatalf("expected both sampled-in (%d) and sampled-out (%d) runs at 50%%", sampledIn, sampledOut)
		}
		if commitCalls.Load() != 0 {
			t.Fatalf("expected 0 commit calls before claim, got %d", commitCalls.Load())
		}
	})
}

func TestScorerReloadRestartAndGateResumeFreeze(t *testing.T) {
	t.Run("reload enabling scoring does not opt in already-running job", func(t *testing.T) {
		store := openStore(t)
		facOff := scorerFactoryWithRate(t, 100, "codex", "", "V1.")
		// Remove scorers from default in facOff.
		p := facOff.Presets["default"]
		p.Scorers = nil
		facOff.Presets["default"] = p

		eng := New(Options{
			Store:      store,
			Factory:    facOff,
			RunTimeout: time.Hour,
			Handle:     "machinist-bot",
			Commit: func(context.Context, string, string) (ghclient.Commit, error) {
				return validCommit(testMergeSHA, testParentSHA), nil
			},
		})
		ctx := t.Context()
		tk, _, err := store.CreateTicket(ctx, tickets.NewTicket{
			Source: "api", Repo: "owner/repo", Title: "Before reload", Body: "Body", Agent: "default", CreatedBy: "alice", SourceKey: "reload:off-to-on",
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = eng.Tick(ctx)
		req, err := eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness, "claude"}, nil, true)
		if err != nil || req == nil {
			t.Fatalf("Assign: %v", err)
		}

		// Live reload enables scoring before parent finishes and merges.
		facOn := scorerFactoryWithRate(t, 100, "codex", "", "V2.")
		eng.Reload(nil, facOn, time.Hour, "machinist-bot", true, 0, nil, nil)

		eng.FindPR = func(context.Context, string, string) (*PR, error) {
			return &PR{Number: 11, Merged: true, MergeSHA: testMergeSHA, ChangedAt: eng.now()}, nil
		}
		if err := eng.Complete(ctx, req.RunID, protocol.Completion{
			State:  tickets.RunSucceeded,
			Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Done."},
		}); err != nil {
			t.Fatal(err)
		}
		obs, err := store.ScorerObservationsForTicket(ctx, tk.ID)
		if err != nil || len(obs) != 0 {
			t.Fatalf("job started before reload opted in should have 0 observations, got %+v (err=%v)", obs, err)
		}
	})

	t.Run("reload editing rubric and restart preserve pinned rubric", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "tickets.db")
		store1, err := tickets.Open(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		facV1 := scorerFactoryWithRate(t, 100, "codex", "model-v1", "Rubric V1 instructions.")
		eng1 := New(Options{
			Store:      store1,
			Factory:    facV1,
			RunTimeout: time.Hour,
			Handle:     "machinist-bot",
			Commit: func(context.Context, string, string) (ghclient.Commit, error) {
				return validCommit(testMergeSHA, testParentSHA), nil
			},
		})
		tk, _ := runMergedParentJob(t, eng1, "reload:pin", "default", "Original request.", testMergeSHA)

		// Reload edits rubric to V2 and drops sampling_rate to 0, then restart engine on same DB.
		facV2 := scorerFactoryWithRate(t, 0, "claude", "model-v2", "Rubric V2 instructions.")
		eng1.Reload(nil, facV2, time.Hour, "machinist-bot", true, 0, nil, nil)
		_ = store1.Close()

		store2, err := tickets.Open(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer store2.Close()
		eng2 := New(Options{
			Store:      store2,
			Factory:    facV2,
			RunTimeout: time.Hour,
			Handle:     "machinist-bot",
			Commit: func(context.Context, string, string) (ghclient.Commit, error) {
				return validCommit(testMergeSHA, testParentSHA), nil
			},
		})

		scoreReq, err := eng2.Assign(t.Context(), "runner-codex", []string{protocol.StepsHarness, "codex"}, nil, true)
		if err != nil || scoreReq == nil {
			t.Fatalf("Assign after restart = (%+v, %v)", scoreReq, err)
		}
		agentMD := scoreReq.Files["agents/quality.md"]
		if !strings.Contains(agentMD, "Rubric V1 instructions.") || !strings.Contains(agentMD, "model: \"model-v1\"") {
			t.Fatalf("restarted engine did not use pinned V1 rubric:\n%s", agentMD)
		}
		if err := eng2.Complete(t.Context(), scoreReq.RunID, protocol.Completion{
			State:  tickets.RunSucceeded,
			Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: `{"label":"met","reason":"Pinned V1 verdict."}`},
		}); err != nil {
			t.Fatalf("Complete after restart: %v", err)
		}
		obs, err := store2.ScorerObservationsForTicket(t.Context(), tk.ID)
		if err != nil || len(obs) != 1 || obs[0].Status != tickets.ScorerScored || obs[0].RubricRevision != facV1.Scorers["quality"].Digest {
			t.Fatalf("obs after restart = (%+v, %v), want digest %s", obs, err, facV1.Scorers["quality"].Digest)
		}
	})

	t.Run("gate resume inherits frozen scorer snapshot across reload", func(t *testing.T) {
		store := openStore(t)
		facV1 := scorerFactoryWithRate(t, 100, "codex", "model-v1", "Gate V1 rubric.")
		eng := New(Options{
			Store:      store,
			Factory:    facV1,
			RunTimeout: time.Hour,
			Handle:     "machinist-bot",
			Commit: func(context.Context, string, string) (ghclient.Commit, error) {
				return validCommit(testMergeSHA, testParentSHA), nil
			},
		})
		ctx := t.Context()
		tk, _, err := store.CreateTicket(ctx, tickets.NewTicket{
			Source: "api", Repo: "owner/repo", Title: "Gated", Body: "Gated request.", Agent: "gated", CreatedBy: "alice", SourceKey: "gate:pin",
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = eng.Tick(ctx)
		run1, err := eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness, "claude"}, nil, true)
		if err != nil || run1 == nil {
			t.Fatalf("Assign run1 = (%+v, %v)", run1, err)
		}
		if err := eng.Complete(ctx, run1.RunID, protocol.Completion{
			State:      tickets.RunWaiting,
			GateStep:   "approve",
			Checkpoint: &protocol.Checkpoint{FailedStep: "approve", HeadSHA: testParentSHA},
		}); err != nil {
			t.Fatalf("Complete waiting: %v", err)
		}

		// Reload removes scoring while waiting at gate.
		facV2 := scorerFactoryWithRate(t, 0, "claude", "model-v2", "Gate V2 rubric.")
		p := facV2.Presets["gated"]
		p.Scorers = nil
		facV2.Presets["gated"] = p
		eng.Reload(nil, facV2, time.Hour, "machinist-bot", true, 0, nil, nil)

		if _, err := store.ApproveGate(ctx, tk.ID, "alice", "ship it", "implement"); err != nil {
			t.Fatalf("ApproveGate: %v", err)
		}
		_ = eng.Tick(ctx)
		run2, err := eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness, "claude"}, nil, true)
		if err != nil || run2 == nil {
			t.Fatalf("Assign run2 = (%+v, %v)", run2, err)
		}
		eng.FindPR = func(context.Context, string, string) (*PR, error) {
			return &PR{Number: 12, Merged: true, MergeSHA: testMergeSHA, ChangedAt: eng.now()}, nil
		}
		if err := eng.Complete(ctx, run2.RunID, protocol.Completion{
			State:  tickets.RunSucceeded,
			Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Merged."},
		}); err != nil {
			t.Fatalf("Complete run2: %v", err)
		}
		obs, err := store.ScorerObservationsForTicket(ctx, tk.ID)
		if err != nil || len(obs) != 1 || obs[0].RubricRevision != facV1.Scorers["quality"].Digest {
			t.Fatalf("gate resumed obs = (%+v, %v), want V1 digest %s", obs, err, facV1.Scorers["quality"].Digest)
		}
	})
}

func TestScorerStaleEvidenceInvalidOutputTimeoutCancellationAndStorageFailure(t *testing.T) {
	t.Run("stale and ambiguous evidence skips with zero harness calls", func(t *testing.T) {
		cases := []struct {
			name     string
			mergeSHA string
			commit   func(context.Context, string, string) (ghclient.Commit, error)
			tamper   func(t *testing.T, dbPath, ticketID, runID string)
			wantErr  string
		}{
			{
				name:     "missing merge SHA",
				mergeSHA: "",
				wantErr:  "missing or invalid merge SHA",
			},
			{
				name:     "commit not found",
				mergeSHA: testMergeSHA,
				commit: func(context.Context, string, string) (ghclient.Commit, error) {
					return ghclient.Commit{}, errors.New("HTTP 404")
				},
				wantErr: "merge commit unavailable",
			},
			{
				name:     "mismatched commit SHA",
				mergeSHA: testMergeSHA,
				commit: func(context.Context, string, string) (ghclient.Commit, error) {
					c := validCommit("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", testParentSHA)
					return c, nil
				},
				wantErr: "SHA mismatch",
			},
			{
				name:     "multi-parent merge commit",
				mergeSHA: testMergeSHA,
				commit: func(context.Context, string, string) (ghclient.Commit, error) {
					c := validCommit(testMergeSHA, testParentSHA)
					c.Parents = append(c.Parents, ghclient.CommitParent{SHA: "1111111111111111111111111111111111111111"})
					return c, nil
				},
				wantErr: "ambiguous commit history (2 parents)",
			},
			{
				name:     "empty diff",
				mergeSHA: testMergeSHA,
				commit: func(context.Context, string, string) (ghclient.Commit, error) {
					c := validCommit(testMergeSHA, testParentSHA)
					c.Files = nil
					return c, nil
				},
				wantErr: "empty diff",
			},
			{
				name:     "binary or omitted file diff",
				mergeSHA: testMergeSHA,
				commit: func(context.Context, string, string) (ghclient.Commit, error) {
					c := validCommit(testMergeSHA, testParentSHA)
					c.Files = []ghclient.CommitFile{{Filename: "logo.png", Status: "added", Patch: ""}}
					return c, nil
				},
				wantErr: "binary or omitted file diff",
			},
			{
				name:     "oversized diff",
				mergeSHA: testMergeSHA,
				commit: func(context.Context, string, string) (ghclient.Commit, error) {
					c := validCommit(testMergeSHA, testParentSHA)
					c.Files[0].Patch = strings.Repeat("+a\n", 30000)
					return c, nil
				},
				wantErr: "exceeds 65536 byte cap",
			},
			{
				name:     "missing original request entry",
				mergeSHA: testMergeSHA,
				commit: func(context.Context, string, string) (ghclient.Commit, error) {
					return validCommit(testMergeSHA, testParentSHA), nil
				},
				tamper: func(t *testing.T, dbPath, ticketID, _ string) {
					execSQLite(t, dbPath, `DELETE FROM ticket_entries WHERE ticket_id=? AND kind='request'`, ticketID)
				},
				wantErr: "missing original request entry",
			},
			{
				name:     "tampered pinned rubric digest",
				mergeSHA: testMergeSHA,
				commit: func(context.Context, string, string) (ghclient.Commit, error) {
					return validCommit(testMergeSHA, testParentSHA), nil
				},
				tamper: func(t *testing.T, dbPath, _, runID string) {
					execSQLite(t, dbPath, `UPDATE run_scorer_snapshots SET rubric_raw='tampered' WHERE run_id=?`, runID)
				},
				wantErr: "digest mismatch",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dbPath := filepath.Join(t.TempDir(), "tickets.db")
				store, err := tickets.Open(dbPath)
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				eng := New(Options{
					Store:      store,
					Factory:    scorerFactoryWithRate(t, 100, "codex", "", "Check fit."),
					RunTimeout: time.Hour,
					Handle:     "machinist-bot",
					Commit:     tc.commit,
				})
				tk, parentRunID := runMergedParentJob(t, eng, "stale:"+tc.name, "default", "Original request.", tc.mergeSHA)
				if tc.tamper != nil {
					tc.tamper(t, dbPath, tk.ID, parentRunID)
				}
				// Assign must return nil (never run harness) and mark observation skipped.
				if req, err := eng.Assign(t.Context(), "runner-codex", []string{protocol.StepsHarness, "codex"}, nil, true); err != nil || req != nil {
					t.Fatalf("Assign returned (%+v, %v), want nil", req, err)
				}
				obs, err := store.ScorerObservationsForTicket(t.Context(), tk.ID)
				if err != nil || len(obs) != 1 || obs[0].Status != tickets.ScorerSkipped || !strings.Contains(obs[0].Error, tc.wantErr) {
					t.Fatalf("obs = (%+v, %v), want skipped with %q", obs, err, tc.wantErr)
				}
			})
		}
	})

	t.Run("invalid output, timeout, and cancellation mark unavailable without altering parent", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			completion protocol.Completion
			cancelRun  bool
			wantErr    string
		}{
			{
				name: "malformed json",
				completion: protocol.Completion{
					State:  tickets.RunSucceeded,
					Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "not json"},
				},
				wantErr: "malformed",
			},
			{
				name: "undeclared label",
				completion: protocol.Completion{
					State:  tickets.RunSucceeded,
					Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: `{"label":"invented","reason":"nope"}`},
				},
				wantErr: "not declared",
			},
			{
				name: "oversized reply",
				completion: protocol.Completion{
					State:  tickets.RunSucceeded,
					Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: `{"label":"met","reason":"` + strings.Repeat("x", 5000) + `"}`},
				},
				wantErr: "exceeds 4096 bytes",
			},
			{
				name:       "timeout",
				completion: protocol.Completion{State: tickets.RunTimedOut, Error: "step timed out"},
				wantErr:    "timed out",
			},
			{
				name:       "cancelled",
				completion: protocol.Completion{State: tickets.RunSucceeded, Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: `{"label":"met","reason":"late"}`}},
				cancelRun:  true,
				wantErr:    "cancelled",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				store := openStore(t)
				eng := New(Options{
					Store:      store,
					Factory:    scorerFactoryWithRate(t, 100, "codex", "", "Check fit."),
					RunTimeout: time.Hour,
					Handle:     "machinist-bot",
					Commit: func(context.Context, string, string) (ghclient.Commit, error) {
						return validCommit(testMergeSHA, testParentSHA), nil
					},
				})
				tk, _ := runMergedParentJob(t, eng, "fail:"+tc.name, "default", "Original request.", testMergeSHA)
				beforeTicket, _ := store.Ticket(t.Context(), tk.ID)
				beforeRuns, _ := store.Runs(t.Context(), tk.ID)

				scoreReq, err := eng.Assign(t.Context(), "runner-codex", []string{protocol.StepsHarness, "codex"}, nil, true)
				if err != nil || scoreReq == nil {
					t.Fatalf("Assign scorer = (%+v, %v)", scoreReq, err)
				}
				if tc.cancelRun {
					if _, err := store.CancelScorerObservation(t.Context(), scoreReq.RunID); err != nil {
						t.Fatal(err)
					}
					if stop, err := eng.Heartbeat(t.Context(), scoreReq.RunID); err != nil || !stop {
						t.Fatalf("Heartbeat after cancel = (%v, %v), want (true, nil)", stop, err)
					}
				}
				if err := eng.Complete(t.Context(), scoreReq.RunID, tc.completion); err != nil {
					t.Fatalf("Complete scorer: %v", err)
				}

				// Parent state and runs must be unchanged, and no automatic retry queued.
				afterTicket, _ := store.Ticket(t.Context(), tk.ID)
				afterRuns, _ := store.Runs(t.Context(), tk.ID)
				if afterTicket.State != beforeTicket.State || afterTicket.PRState != beforeTicket.PRState || !afterTicket.UpdatedAt.Equal(beforeTicket.UpdatedAt) || len(afterRuns) != len(beforeRuns) {
					t.Fatalf("parent modified by scorer failure: before=%+v after=%+v", beforeTicket, afterTicket)
				}
				if retryReq, err := eng.Assign(t.Context(), "runner-codex", []string{protocol.StepsHarness, "codex"}, nil, true); err != nil || retryReq != nil {
					t.Fatalf("unexpected automatic retry: (%+v, %v)", retryReq, err)
				}
				obs, err := store.ScorerObservationsForTicket(t.Context(), tk.ID)
				if err != nil || len(obs) != 1 || obs[0].Status != tickets.ScorerUnavailable || !strings.Contains(obs[0].Error, tc.wantErr) {
					t.Fatalf("obs = (%+v, %v), want unavailable containing %q", obs, err, tc.wantErr)
				}
			})
		}
	})

	t.Run("cancelled parent job whose PR merges incurs zero scorer calls", func(t *testing.T) {
		store := openStore(t)
		eng := New(Options{
			Store:      store,
			Factory:    scorerFactoryWithRate(t, 100, "codex", "", "Check fit."),
			RunTimeout: time.Hour,
			Handle:     "machinist-bot",
			FindPR: func(context.Context, string, string) (*PR, error) {
				return &PR{Number: 55, Merged: true, MergeSHA: testMergeSHA, ChangedAt: time.Now().UTC()}, nil
			},
			Commit: func(context.Context, string, string) (ghclient.Commit, error) {
				return validCommit(testMergeSHA, testParentSHA), nil
			},
		})
		ctx := t.Context()
		tk, _, err := store.CreateTicket(ctx, tickets.NewTicket{
			Source: "api", Repo: "owner/repo", Title: "Cancel me", Body: "Request", Agent: "default", CreatedBy: "alice", SourceKey: "cancel:parent",
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = eng.Tick(ctx)
		req, err := eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness, "claude"}, nil, true)
		if err != nil || req == nil {
			t.Fatal(err)
		}
		prevFind := eng.FindPR
		eng.FindPR = func(context.Context, string, string) (*PR, error) { return &PR{Number: 55}, nil }
		if err := eng.Complete(ctx, req.RunID, protocol.Completion{
			State:  tickets.RunSucceeded,
			Report: &protocol.Report{Outcome: protocol.OutcomePRReady, Summary: "Opened PR #55."},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Cancel(ctx, tk.ID, "alice"); err != nil {
			t.Fatal(err)
		}
		eng.FindPR = prevFind
		if err := eng.CheckPRs(ctx); err != nil {
			t.Fatal(err)
		}
		obs, err := store.ScorerObservationsForTicket(ctx, tk.ID)
		if err != nil || len(obs) != 0 {
			t.Fatalf("cancelled parent should have 0 scorer observations, got %+v", obs)
		}
	})

	t.Run("cancelled poll during commit fetch does not strand observation in running", func(t *testing.T) {
		store := openStore(t)
		pollCtx, cancelPoll := context.WithCancel(t.Context())
		eng := New(Options{
			Store:      store,
			Factory:    scorerFactoryWithRate(t, 100, "codex", "", "Check fit."),
			RunTimeout: time.Hour,
			Handle:     "machinist-bot",
			Commit: func(ctx context.Context, _, _ string) (ghclient.Commit, error) {
				cancelPoll()
				<-ctx.Done()
				return ghclient.Commit{}, ctx.Err()
			},
		})
		tk, _ := runMergedParentJob(t, eng, "poll-cancel:1", "default", "Request.", testMergeSHA)
		req, err := eng.Assign(pollCtx, "runner-codex", []string{protocol.StepsHarness, "codex"}, nil, true)
		if err != nil || req != nil {
			t.Fatalf("Assign(cancelled poll) = (%+v, %v), want (nil, nil)", req, err)
		}
		obs, err := store.ScorerObservationsForTicket(t.Context(), tk.ID)
		if err != nil || len(obs) != 1 || obs[0].Status != tickets.ScorerSkipped {
			t.Fatalf("obs after cancelled poll = (%+v, %v), want skipped (not stranded in running)", obs, err)
		}
	})

	t.Run("storage failures on scorer tables never affect parent job or auto-merge", func(t *testing.T) {
		for _, failTable := range []string{"run_scorer_snapshots", "scorer_observations"} {
			t.Run("fail_"+failTable, func(t *testing.T) {
				dbPath := filepath.Join(t.TempDir(), "tickets.db")
				store, err := tickets.Open(dbPath)
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				execSQLite(t, dbPath, fmt.Sprintf(`CREATE TRIGGER fail_%s BEFORE INSERT ON %s BEGIN SELECT RAISE(ABORT, 'simulated scorer storage failure'); END`, failTable, failTable))

				prMerged := false
				eng := New(Options{
					Store:      store,
					Factory:    scorerFactoryWithRate(t, 100, "codex", "", "Check fit."),
					RunTimeout: time.Hour,
					Handle:     "machinist-bot",
					AutoMerge:  true,
					FindPR: func(context.Context, string, string) (*PR, error) {
						return &PR{Number: 77, Merged: prMerged, MergeSHA: testMergeSHA}, nil
					},
					PullRequests: func(string, int) ship.GitHub {
						return &fakeShipGH{mergeSHA: testMergeSHA, onMerge: func() { prMerged = true }}
					},
					Commit: func(context.Context, string, string) (ghclient.Commit, error) {
						return validCommit(testMergeSHA, testParentSHA), nil
					},
				})
				ctx := t.Context()
				tk, _, err := store.CreateTicket(ctx, tickets.NewTicket{
					Source: "api", Repo: "owner/repo", Title: "Ship safely", Body: "Must merge even if scorer storage fails.", Agent: "default", CreatedBy: "alice", SourceKey: "storage-fail:" + failTable,
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := eng.Tick(ctx); err != nil {
					t.Fatal(err)
				}
				req, err := eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness, "claude"}, nil, true)
				if err != nil || req == nil {
					t.Fatalf("Assign parent failed on scorer storage failure: (%+v, %v)", req, err)
				}
				if err := eng.Complete(ctx, req.RunID, protocol.Completion{
					State:  tickets.RunSucceeded,
					Report: &protocol.Report{Outcome: protocol.OutcomePRReady, Summary: "Opened PR #77."},
					Ship:   reviewedShip("head1"),
				}); err != nil {
					t.Fatalf("Complete parent failed: %v", err)
				}
				if err := eng.CheckPRs(ctx); err != nil {
					t.Fatalf("CheckPRs/auto-merge failed on scorer storage failure: %v", err)
				}
				got, err := store.Ticket(ctx, tk.ID)
				if err != nil {
					t.Fatal(err)
				}
				if got.State != tickets.StateVerifying || got.PRState != tickets.PRMerged || got.MergedAt == nil {
					t.Fatalf("parent merge broken by scorer storage failure: %+v", got)
				}
			})
		}
	})
}

type fakeShipGH struct {
	mergeSHA string
	onMerge  func()
}

func (f *fakeShipGH) PullRequest(context.Context) (ship.PullRequest, error) {
	return ship.PullRequest{Number: 77, State: "OPEN", MergeStateStatus: "CLEAN", HeadRefOid: "head1", BaseRefOid: "base", BaseRefName: "main"}, nil
}

func (f *fakeShipGH) Checks(context.Context) ([]ship.Check, error) {
	return []ship.Check{{Name: "test", Bucket: "pass"}}, nil
}

func (f *fakeShipGH) Merge(context.Context, string) (string, error) {
	if f.onMerge != nil {
		f.onMerge()
	}
	return f.mergeSHA, nil
}

func (f *fakeShipGH) UpdateBranch(context.Context) error { return nil }

func openStore(t *testing.T) *tickets.Store {
	t.Helper()
	store, err := tickets.Open(filepath.Join(t.TempDir(), "tickets.db"))
	if err != nil {
		t.Fatalf("tickets.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func execSQLite(t *testing.T, dbPath, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func (f *fakeShipGH) BranchProtection(context.Context, string) (ship.Protection, error) {
	return ship.Protection{Protected: true, Strict: true, RequiredChecks: []string{"test"}}, nil
}
