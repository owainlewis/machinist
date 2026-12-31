package engine_test

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/engine"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/sources"
	"github.com/owainlewis/machinist/internal/tickets"
)

type onMergeFakePull struct {
	pr       ship.PullRequest
	checks   []ship.Check
	mergeSHA string
	merged   []string
}

func (f *onMergeFakePull) PullRequest(context.Context) (ship.PullRequest, error) { return f.pr, nil }
func (f *onMergeFakePull) Checks(context.Context) ([]ship.Check, error)          { return f.checks, nil }
func (f *onMergeFakePull) UpdateBranch(context.Context) error                    { return nil }
func (f *onMergeFakePull) Merge(_ context.Context, head string) (string, error) {
	f.merged = append(f.merged, head)
	return f.mergeSHA, nil
}

type onMergeTestEnv struct {
	store  *tickets.Store
	intake *sources.Intake
	eng    *engine.Engine
	pr     *engine.PR
	pull   *onMergeFakePull
}

func newOnMergeTestEnv(t *testing.T) *onMergeTestEnv {
	t.Helper()
	store, err := tickets.Open(filepath.Join(t.TempDir(), "machinist.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	fac := &factory.Factory{
		Presets: map[string]factory.Preset{
			"feature": {
				Name:        "feature",
				Description: "Feature preset that deploys on merge.",
				Inputs: map[string]factory.Input{
					"environment": {Description: "Env", Default: strPtr("dev")},
					"region":      {Description: "Region", Default: strPtr("us-east-1")},
					"parent_only": {Description: "Parent only", Default: strPtr("keep-out")},
				},
				OnMerge: []factory.TriggerSpec{
					{Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
				},
				Steps: []runner.Step{
					{Name: "work", Run: "true"},
				},
			},
			"multi": {
				Name:        "multi",
				Description: "Multi-target on_merge preset.",
				Inputs: map[string]factory.Input{
					"region": {Description: "Region", Default: strPtr("us-east-1")},
				},
				OnMerge: []factory.TriggerSpec{
					{Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
					{Preset: "deploy", Vars: map[string]string{"environment": "production"}},
					{Preset: "notify"},
				},
				Steps: []runner.Step{
					{Name: "work", Run: "true"},
				},
			},
			"deploy": {
				Name:        "deploy",
				Description: "Deploy preset.",
				Inputs: map[string]factory.Input{
					"environment": {Description: "Required env"},
					"region":      {Description: "Optional region", Default: strPtr("eu-west-1")},
					"tag":         {Description: "Optional tag", Default: strPtr("latest")},
				},
				Steps: []runner.Step{
					{Name: "check-env", Run: `printf "%s|%s|%s" "$MACHINIST_PARENT_JOB_ID" "$MACHINIST_MERGE_SHA" "$MACHINIST_INPUT_ENVIRONMENT" > "$MACHINIST_DIR/result.md"`},
				},
			},
			"notify": {
				Name:        "notify",
				Description: "Notify release preset.",
				Steps: []runner.Step{
					{Name: "notify", Run: "true"},
				},
			},
		},
		Files: map[string]string{},
	}

	intake := &sources.Intake{
		Store:         store,
		DefaultPreset: "feature",
		Repositories:  []string{"owner/repo"},
		Presets:       fac.Preset,
	}

	env := &onMergeTestEnv{
		store:  store,
		intake: intake,
		pull: &onMergeFakePull{
			pr: ship.PullRequest{
				Number:           42,
				URL:              "https://github.com/owner/repo/pull/42",
				State:            "OPEN",
				MergeStateStatus: "CLEAN",
				HeadRefOid:       "headsha1", BaseRefOid: "base", BaseRefName: "main",
			},
			checks:   []ship.Check{{Name: "test", Bucket: "pass"}},
			mergeSHA: "automerge1111111111111111111111111111111",
		},
	}

	env.eng = engine.New(engine.Options{
		Store:      store,
		Factory:    fac,
		RunTimeout: 30 * time.Minute,
		Handle:     "machinist-bot",
		AutoMerge:  true,
		PublicURL:  "https://machinist.example.com",
		FindPR: func(context.Context, string, string) (*engine.PR, error) {
			if env.pr == nil {
				return nil, nil
			}
			copied := *env.pr
			return &copied, nil
		},
		CommitChecks: func(context.Context, string, string) ([]ship.Check, error) {
			return []ship.Check{{Name: "test", Bucket: "pass"}}, nil
		},
		PullRequests: func(string, int) ship.GitHub {
			return env.pull
		},
		Trigger: func(ctx context.Context, req engine.TriggerRequest) (tickets.Ticket, bool, error) {
			return intake.Trigger(ctx, sources.TriggerRequest{
				Key:            req.Key,
				Preset:         req.Preset,
				Repo:           req.Repo,
				Prompt:         req.Prompt,
				Vars:           req.Vars,
				ParentTicketID: req.ParentTicketID,
				MergeSHA:       req.MergeSHA,
				SourceURL:      req.SourceURL,
				By:             req.By,
			})
		},
	})
	return env
}

func (e *onMergeTestEnv) startParent(t *testing.T, key, preset string, vars map[string]string, prompt string) (tickets.Ticket, *runner.RunRequest) {
	t.Helper()
	ctx := t.Context()
	fullVars := map[string]string{"repo": "owner/repo"}
	maps.Copy(fullVars, vars)
	parent, created, err := e.intake.Run(ctx, sources.RunRequest{
		Key:    key,
		Preset: preset,
		Vars:   fullVars,
		Prompt: prompt,
		Origin: tickets.OriginAPI,
	}, "alice")
	if err != nil || !created {
		t.Fatalf("intake.Run(%s): created=%v err=%v", key, created, err)
	}
	if err := e.eng.Tick(ctx); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	req, err := e.eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || req == nil || req.TicketID != parent.ID {
		t.Fatalf("Assign = %+v, err = %v", req, err)
	}
	return parent, req
}

func TestOnMergeAutoMergeFiresOnceAndInjectsMergeSHA(t *testing.T) {
	env := newOnMergeTestEnv(t)
	ctx := t.Context()

	parent, req := env.startParent(t, "auto-merge-1", "feature", map[string]string{
		"environment": "dev",
		"region":      "ap-south-1",
		"parent_only": "ignore-me",
	}, "Ship billing v2\n\nFull prompt details.")

	// Run completes with an open PR handed over to control-plane auto-merge.
	env.pr = &engine.PR{Number: 42}
	if err := env.eng.Complete(ctx, req.RunID, protocol.Completion{
		State:  tickets.RunSucceeded,
		Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Opened PR #42."},
		Ship:   &protocol.Ship{Verdict: ship.Accepted, Head: "headsha1", ReviewHeadSHA: "headsha1", ReviewBaseSHA: "base"},
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	// Open PR must not fire on_merge yet.
	children, err := env.store.ChildTickets(ctx, parent.ID)
	if err != nil || len(children) != 0 {
		t.Fatalf("open PR fired on_merge early: %+v (err=%v)", children, err)
	}

	// CheckPRs auto-merges via lookAt and fires on_merge once with MergeSHA.
	if err := env.eng.CheckPRs(ctx); err != nil {
		t.Fatalf("CheckPRs auto-merge: %v", err)
	}

	children, err = env.store.ChildTickets(ctx, parent.ID)
	if err != nil || len(children) != 1 {
		t.Fatalf("children after auto-merge = %+v (err=%v), want 1", children, err)
	}
	child := children[0]
	if child.Origin != tickets.OriginTrigger || child.Source != tickets.OriginTrigger {
		t.Fatalf("child origin/source = %q/%q, want trigger/trigger", child.Origin, child.Source)
	}
	if child.ParentTicketID != parent.ID {
		t.Fatalf("child.ParentTicketID = %q, want %q", child.ParentTicketID, parent.ID)
	}
	if child.SourceURL != "https://machinist.example.com/#/jobs/"+parent.ID {
		t.Fatalf("child.SourceURL = %q", child.SourceURL)
	}
	if child.Repo != "owner/repo" || child.Agent != "deploy" || child.Title != "Ship billing v2" {
		t.Fatalf("child metadata = %+v", child)
	}
	if child.MergeSHA != env.pull.mergeSHA {
		t.Fatalf("child.MergeSHA = %q, want %q", child.MergeSHA, env.pull.mergeSHA)
	}
	wantVars := map[string]string{"environment": "staging", "region": "ap-south-1", "tag": "latest"}
	if !maps.Equal(child.Vars, wantVars) {
		t.Fatalf("child.Vars = %+v, want %+v", child.Vars, wantVars)
	}
	entries, err := env.store.Entries(ctx, child.ID)
	if err != nil || len(entries) == 0 || entries[0].Body != "Ship billing v2\n\nFull prompt details." {
		t.Fatalf("child prompt entries = %+v (err=%v)", entries, err)
	}

	// Duplicate CheckPRs polls and duplicate Intake.Trigger retries do not create duplicates.
	env.pr = &engine.PR{Number: 42, Merged: true, MergeSHA: env.pull.mergeSHA, ChangedAt: time.Now().UTC()}
	if err := env.eng.CheckPRs(ctx); err != nil {
		t.Fatalf("second CheckPRs: %v", err)
	}
	dup, created, err := env.intake.Trigger(ctx, sources.TriggerRequest{
		Key:            "on_merge:" + parent.ID + ":0:deploy",
		Preset:         "deploy",
		Repo:           "owner/repo",
		Prompt:         "Ship billing v2\n\nFull prompt details.",
		Vars:           wantVars,
		ParentTicketID: parent.ID,
		MergeSHA:       env.pull.mergeSHA,
	})
	if err != nil || created || dup.ID != child.ID {
		t.Fatalf("idempotent Trigger = (%s, %v, %v), want (%s, false, nil)", dup.ID, created, err, child.ID)
	}
	children, err = env.store.ChildTickets(ctx, parent.ID)
	if err != nil || len(children) != 1 {
		t.Fatalf("children after duplicate poll/retry = %d, want 1 (err=%v)", len(children), err)
	}

	// Assign the child run and execute it in a real workspace to verify MACHINIST_MERGE_SHA injection.
	if err := env.eng.Tick(ctx); err != nil {
		t.Fatalf("Tick child: %v", err)
	}
	childReq, err := env.eng.Assign(ctx, "runner-deploy", []string{protocol.StepsHarness}, nil, false)
	if err != nil || childReq == nil || childReq.TicketID != child.ID {
		t.Fatalf("Assign child = %+v, err = %v", childReq, err)
	}
	if childReq.MergeSHA != env.pull.mergeSHA || childReq.ParentTicketID != parent.ID {
		t.Fatalf("childReq MergeSHA=%q ParentTicketID=%q", childReq.MergeSHA, childReq.ParentTicketID)
	}
	ws, err := runner.PrepareWorkspace(runner.WorkspaceOptions{
		Request:     *childReq,
		Root:        t.TempDir(),
		Home:        t.TempDir(),
		GitHubToken: "test-token",
	})
	if err != nil {
		t.Fatalf("PrepareWorkspace: %v", err)
	}
	res := runner.RunSteps(ctx, *childReq, ws, t.TempDir())
	if res.State != runner.StateSucceeded || res.Report == nil {
		t.Fatalf("RunSteps = %+v", res)
	}
	wantSummary := parent.ID + "|" + env.pull.mergeSHA + "|staging"
	if res.Report.Summary != wantSummary {
		t.Fatalf("step saw %q, want %q", res.Report.Summary, wantSummary)
	}
}

func TestOnMergeAutoMergeFallsBackToFindPRWhenLookMergeSHAEmpty(t *testing.T) {
	env := newOnMergeTestEnv(t)
	ctx := t.Context()

	parent, req := env.startParent(t, "auto-merge-fallback", "feature", nil, "Fallback SHA test")
	env.pr = &engine.PR{Number: 42}
	if err := env.eng.Complete(ctx, req.RunID, protocol.Completion{
		State:  tickets.RunSucceeded,
		Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Opened PR #42."},
		Ship:   &protocol.Ship{Verdict: ship.Accepted, Head: "headsha1", ReviewHeadSHA: "headsha1", ReviewBaseSHA: "base"},
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	// Simulate MergePR succeeding without mergeCommit lookup, then FindPR returning MergeSHA.
	env.pull.mergeSHA = ""
	calls := 0
	env.eng.FindPR = func(context.Context, string, string) (*engine.PR, error) {
		calls++
		if calls == 1 {
			return &engine.PR{Number: 42}, nil
		}
		return &engine.PR{Number: 42, Merged: true, MergeSHA: "fallbacksha2222222222222222222222222222"}, nil
	}
	if err := env.eng.CheckPRs(ctx); err != nil {
		t.Fatalf("CheckPRs: %v", err)
	}
	children, err := env.store.ChildTickets(ctx, parent.ID)
	if err != nil || len(children) != 1 || children[0].MergeSHA != "fallbacksha2222222222222222222222222222" {
		t.Fatalf("children = %+v (err=%v)", children, err)
	}
}

func TestOnMergeHumanMergeViaCheckPRsFiresOnce(t *testing.T) {
	env := newOnMergeTestEnv(t)
	ctx := t.Context()

	parent, req := env.startParent(t, "human-merge-1", "feature", map[string]string{"region": "eu-central-1"}, "Fix checkout race")

	env.pr = &engine.PR{Number: 42}
	if err := env.eng.Complete(ctx, req.RunID, protocol.Completion{
		State:  tickets.RunSucceeded,
		Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Left open for review."},
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	// Still open -> no child.
	if err := env.eng.CheckPRs(ctx); err != nil {
		t.Fatalf("CheckPRs open: %v", err)
	}
	if children, err := env.store.ChildTickets(ctx, parent.ID); err != nil || len(children) != 0 {
		t.Fatalf("open PR children = %+v (err=%v)", children, err)
	}

	// Human merges the PR -> CheckPRs detects it and fires on_merge once.
	const humanSHA = "humanmerge333333333333333333333333333333"
	env.pr = &engine.PR{Number: 42, Merged: true, MergeSHA: humanSHA, ChangedAt: time.Now().UTC()}
	if err := env.eng.CheckPRs(ctx); err != nil {
		t.Fatalf("CheckPRs merged: %v", err)
	}
	// Repeat poll -> still only 1 child.
	if err := env.eng.CheckPRs(ctx); err != nil {
		t.Fatalf("CheckPRs repeat: %v", err)
	}

	children, err := env.store.ChildTickets(ctx, parent.ID)
	if err != nil || len(children) != 1 {
		t.Fatalf("children = %+v (err=%v), want 1", children, err)
	}
	if children[0].MergeSHA != humanSHA || children[0].Vars["region"] != "eu-central-1" || children[0].Vars["environment"] != "staging" {
		t.Fatalf("child = %+v", children[0])
	}
}

func TestOnMergeAlreadyMergedOnCompleteFiresOnce(t *testing.T) {
	env := newOnMergeTestEnv(t)
	ctx := t.Context()

	parent, req := env.startParent(t, "complete-merged-1", "feature", nil, "Quick hotfix")

	const alreadySHA = "alreadymerged444444444444444444444444444"
	env.pr = &engine.PR{Number: 42, Merged: true, MergeSHA: alreadySHA, ChangedAt: time.Now().UTC()}
	if err := env.eng.Complete(ctx, req.RunID, protocol.Completion{
		State:  tickets.RunSucceeded,
		Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Merged #42."},
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	children, err := env.store.ChildTickets(ctx, parent.ID)
	if err != nil || len(children) != 1 {
		t.Fatalf("children = %+v (err=%v), want 1", children, err)
	}
	if children[0].MergeSHA != alreadySHA || children[0].ParentTicketID != parent.ID || children[0].Origin != tickets.OriginTrigger {
		t.Fatalf("child = %+v", children[0])
	}
}

func TestOnMergeMultiTargetCreatesOneChildPerEntry(t *testing.T) {
	env := newOnMergeTestEnv(t)
	ctx := t.Context()

	parent, req := env.startParent(t, "multi-target-1", "multi", map[string]string{"region": "us-west-2"}, "Multi deploy change")

	env.pr = &engine.PR{Number: 42}
	if err := env.eng.Complete(ctx, req.RunID, protocol.Completion{
		State:  tickets.RunSucceeded,
		Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Opened PR #42."},
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	const multiSHA = "multisha55555555555555555555555555555555"
	env.pr = &engine.PR{Number: 42, Merged: true, MergeSHA: multiSHA, ChangedAt: time.Now().UTC()}
	if err := env.eng.CheckPRs(ctx); err != nil {
		t.Fatalf("CheckPRs: %v", err)
	}

	children, err := env.store.ChildTickets(ctx, parent.ID)
	if err != nil || len(children) != 3 {
		t.Fatalf("children count = %d (err=%v), want 3", len(children), err)
	}

	// Verify each entry's preset, vars, parent link, merge SHA, and idempotent source key.
	if children[0].Agent != "deploy" || children[0].Vars["environment"] != "staging" || children[0].Vars["region"] != "us-west-2" || children[0].MergeSHA != multiSHA {
		t.Fatalf("child[0] = %+v", children[0])
	}
	if children[1].Agent != "deploy" || children[1].Vars["environment"] != "production" || children[1].Vars["region"] != "us-west-2" || children[1].MergeSHA != multiSHA {
		t.Fatalf("child[1] = %+v", children[1])
	}
	if children[2].Agent != "notify" || len(children[2].Vars) != 0 || children[2].MergeSHA != multiSHA {
		t.Fatalf("child[2] = %+v", children[2])
	}
	for idx, wantPreset := range []string{"deploy", "deploy", "notify"} {
		key := "on_merge:" + parent.ID + ":" + string(rune('0'+idx)) + ":" + wantPreset
		got, err := env.store.TicketBySourceKey(ctx, key)
		if err != nil || got.ID != children[idx].ID {
			t.Fatalf("TicketBySourceKey(%q) = %+v, err=%v (want %s)", key, got, err, children[idx].ID)
		}
	}
}

func TestOnMergeDoesNotFireWhenNotMergedOrCancelled(t *testing.T) {
	t.Run("no PR opened", func(t *testing.T) {
		env := newOnMergeTestEnv(t)
		ctx := t.Context()
		parent, req := env.startParent(t, "no-pr", "feature", nil, "Docs check only")
		env.pr = nil
		if err := env.eng.Complete(ctx, req.RunID, protocol.Completion{
			State:  tickets.RunSucceeded,
			Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "No changes needed."},
		}); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		if children, err := env.store.ChildTickets(ctx, parent.ID); err != nil || len(children) != 0 {
			t.Fatalf("no-PR job started children: %+v (err=%v)", children, err)
		}
	})

	t.Run("closed without merging", func(t *testing.T) {
		env := newOnMergeTestEnv(t)
		ctx := t.Context()
		parent, req := env.startParent(t, "closed-pr", "feature", nil, "Abandon PR")
		env.pr = &engine.PR{Number: 42}
		if err := env.eng.Complete(ctx, req.RunID, protocol.Completion{
			State:  tickets.RunSucceeded,
			Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Opened PR #42."},
		}); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		env.pr = &engine.PR{Number: 42, Closed: true, ChangedAt: time.Now().UTC()}
		if err := env.eng.CheckPRs(ctx); err != nil {
			t.Fatalf("CheckPRs: %v", err)
		}
		if children, err := env.store.ChildTickets(ctx, parent.ID); err != nil || len(children) != 0 {
			t.Fatalf("closed PR started children: %+v (err=%v)", children, err)
		}
	})

	t.Run("cancelled parent whose PR later merges", func(t *testing.T) {
		env := newOnMergeTestEnv(t)
		ctx := t.Context()
		parent, req := env.startParent(t, "cancelled-pr", "feature", nil, "Cancel before merge")
		env.pr = &engine.PR{Number: 42}
		if err := env.eng.Complete(ctx, req.RunID, protocol.Completion{
			State:  tickets.RunSucceeded,
			Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Opened PR #42."},
		}); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		if _, err := env.store.Cancel(ctx, parent.ID, "alice"); err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		env.pr = &engine.PR{Number: 42, Merged: true, MergeSHA: "cancelledsha6666666666666666666666666666", ChangedAt: time.Now().UTC()}
		if err := env.eng.CheckPRs(ctx); err != nil {
			t.Fatalf("CheckPRs: %v", err)
		}
		got, err := env.store.Ticket(ctx, parent.ID)
		if err != nil || got.State != tickets.StateCancelled || got.PRState != tickets.PRMerged {
			t.Fatalf("cancelled parent after merge = %+v (err=%v)", got, err)
		}
		if children, err := env.store.ChildTickets(ctx, parent.ID); err != nil || len(children) != 0 {
			t.Fatalf("cancelled parent started children: %+v (err=%v)", children, err)
		}
	})

	t.Run("cancelled while running before Complete sees merged PR", func(t *testing.T) {
		env := newOnMergeTestEnv(t)
		ctx := t.Context()
		parent, req := env.startParent(t, "cancelled-running", "feature", nil, "Cancel mid-run")
		if _, err := env.store.Cancel(ctx, parent.ID, "alice"); err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		env.pr = &engine.PR{Number: 42, Merged: true, MergeSHA: "cancelledrunsha777777777777777777777777", ChangedAt: time.Now().UTC()}
		if err := env.eng.Complete(ctx, req.RunID, protocol.Completion{
			State:  tickets.RunSucceeded,
			Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Merged."},
		}); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		if children, err := env.store.ChildTickets(ctx, parent.ID); err != nil || len(children) != 0 {
			t.Fatalf("cancelled-while-running parent started children: %+v (err=%v)", children, err)
		}
	})

	t.Run("failed run on Complete with merged PR does not fire on_merge", func(t *testing.T) {
		env := newOnMergeTestEnv(t)
		ctx := t.Context()
		parent, req := env.startParent(t, "failed-complete", "feature", nil, "Run fails")
		env.pr = &engine.PR{Number: 42, Merged: true, MergeSHA: "failedsha8888888888888888888888888888888", ChangedAt: time.Now().UTC()}
		if err := env.eng.Complete(ctx, req.RunID, protocol.Completion{
			State: tickets.RunFailed,
			Error: "tests failed",
		}); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		if children, err := env.store.ChildTickets(ctx, parent.ID); err != nil || len(children) != 0 {
			t.Fatalf("failed run on Complete started children: %+v (err=%v)", children, err)
		}
	})

	t.Run("non-on_merge child run does not set MACHINIST_MERGE_SHA", func(t *testing.T) {
		env := newOnMergeTestEnv(t)
		_, req := env.startParent(t, "no-sha-env", "deploy", map[string]string{"environment": "staging"}, "Manual deploy")
		if req.MergeSHA != "" {
			t.Fatalf("manual deploy req.MergeSHA = %q, want empty", req.MergeSHA)
		}
		ws, err := runner.PrepareWorkspace(runner.WorkspaceOptions{
			Request:     *req,
			Root:        t.TempDir(),
			Home:        t.TempDir(),
			GitHubToken: "test-token",
		})
		if err != nil {
			t.Fatalf("PrepareWorkspace: %v", err)
		}
		for _, entry := range ws.Environment {
			if strings.HasPrefix(entry, "MACHINIST_MERGE_SHA=") {
				t.Fatalf("unexpected MACHINIST_MERGE_SHA in env: %s", entry)
			}
		}
	})
}

func TestOnMergeTransientFailureAndRestartRecovery(t *testing.T) {
	t.Run("SetShipping auto-merge partial failure recovers without duplicates", func(t *testing.T) {
		env := newOnMergeTestEnv(t)
		ctx := t.Context()

		parent, req := env.startParent(t, "onmerge-ship-retry", "multi", map[string]string{"region": "us-west-2"}, "Multi retry ship")
		env.pr = &engine.PR{Number: 42}
		if err := env.eng.Complete(ctx, req.RunID, protocol.Completion{
			State:  tickets.RunSucceeded,
			Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Opened PR #42."},
			Ship:   &protocol.Ship{Verdict: ship.Accepted, Head: "headsha1", ReviewHeadSHA: "headsha1", ReviewBaseSHA: "base"},
		}); err != nil {
			t.Fatalf("Complete: %v", err)
		}

		// Fail the first target transiently while allowing targets 1 and 2 to succeed.
		baseTrigger := env.eng.Trigger
		var failedOnce bool
		env.eng.Trigger = func(ctx context.Context, req engine.TriggerRequest) (tickets.Ticket, bool, error) {
			if !failedOnce && strings.Contains(req.Key, ":0:") {
				failedOnce = true
				return tickets.Ticket{}, false, errors.New("transient store failure")
			}
			return baseTrigger(ctx, req)
		}

		if err := env.eng.CheckPRs(ctx); err != nil {
			t.Fatalf("CheckPRs auto-merge: %v", err)
		}

		// Targets 1 and 2 were created immediately; target 0 is still pending.
		children, err := env.store.ChildTickets(ctx, parent.ID)
		if err != nil || len(children) != 2 {
			t.Fatalf("children after partial failure = %d (err=%v), want 2", len(children), err)
		}

		// Leader Tick retries pending triggers and creates target 0 without duplicating 1 or 2.
		if err := env.eng.Tick(ctx); err != nil {
			t.Fatalf("Tick recovery: %v", err)
		}
		children, err = env.store.ChildTickets(ctx, parent.ID)
		if err != nil || len(children) != 3 {
			t.Fatalf("children after Tick recovery = %d (err=%v), want 3", len(children), err)
		}
		for _, child := range children {
			if child.MergeSHA != env.pull.mergeSHA {
				t.Fatalf("child %s MergeSHA = %q, want %q", child.ID, child.MergeSHA, env.pull.mergeSHA)
			}
		}

		// Another Tick must not re-fire anything.
		if err := env.eng.Tick(ctx); err != nil {
			t.Fatalf("second Tick: %v", err)
		}
		children, err = env.store.ChildTickets(ctx, parent.ID)
		if err != nil || len(children) != 3 {
			t.Fatalf("children after second Tick = %d (err=%v), want 3", len(children), err)
		}
	})

	t.Run("SetPRState human merge recovers across restart", func(t *testing.T) {
		env := newOnMergeTestEnv(t)
		ctx := t.Context()

		parent, req := env.startParent(t, "onmerge-prstate-retry", "feature", map[string]string{"region": "eu-central-1"}, "Human merge retry")
		env.pr = &engine.PR{Number: 42}
		if err := env.eng.Complete(ctx, req.RunID, protocol.Completion{
			State:  tickets.RunSucceeded,
			Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Opened PR #42."},
		}); err != nil {
			t.Fatalf("Complete: %v", err)
		}

		baseTrigger := env.eng.Trigger
		env.eng.Trigger = func(context.Context, engine.TriggerRequest) (tickets.Ticket, bool, error) {
			return tickets.Ticket{}, false, context.Canceled
		}

		const sha = "humanretry111111111111111111111111111111"
		env.pr = &engine.PR{Number: 42, Merged: true, MergeSHA: sha, ChangedAt: time.Now().UTC()}
		if err := env.eng.CheckPRs(ctx); err != nil {
			t.Fatalf("CheckPRs merged: %v", err)
		}
		if children, err := env.store.ChildTickets(ctx, parent.ID); err != nil || len(children) != 0 {
			t.Fatalf("children after cancelled Trigger = %+v (err=%v), want 0", children, err)
		}

		// Restarted engine recovers via Tick.
		restarted := engine.New(engine.Options{
			Store:      env.store,
			Factory:    env.eng.Factory,
			RunTimeout: 30 * time.Minute,
			Handle:     "machinist-bot",
			PublicURL:  "https://machinist.example.com",
			Trigger:    baseTrigger,
		})
		if err := restarted.Tick(ctx); err != nil {
			t.Fatalf("restarted Tick: %v", err)
		}
		children, err := env.store.ChildTickets(ctx, parent.ID)
		if err != nil || len(children) != 1 || children[0].MergeSHA != sha {
			t.Fatalf("children after restart = %+v (err=%v), want 1 with SHA %s", children, err, sha)
		}
	})

	t.Run("CompleteRun already merged recovers via Tick", func(t *testing.T) {
		env := newOnMergeTestEnv(t)
		ctx := t.Context()

		parent, req := env.startParent(t, "onmerge-complete-retry", "feature", nil, "Complete merged retry")
		baseTrigger := env.eng.Trigger
		env.eng.Trigger = func(context.Context, engine.TriggerRequest) (tickets.Ticket, bool, error) {
			return tickets.Ticket{}, false, errors.New("db hiccup")
		}

		const sha = "completeretry222222222222222222222222222"
		env.pr = &engine.PR{Number: 42, Merged: true, MergeSHA: sha, ChangedAt: time.Now().UTC()}
		if err := env.eng.Complete(ctx, req.RunID, protocol.Completion{
			State:  tickets.RunSucceeded,
			Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Merged #42."},
		}); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		if children, err := env.store.ChildTickets(ctx, parent.ID); err != nil || len(children) != 0 {
			t.Fatalf("children after failed delivery = %+v (err=%v), want 0", children, err)
		}

		env.eng.Trigger = baseTrigger
		if err := env.eng.Tick(ctx); err != nil {
			t.Fatalf("Tick recovery: %v", err)
		}
		children, err := env.store.ChildTickets(ctx, parent.ID)
		if err != nil || len(children) != 1 || children[0].MergeSHA != sha {
			t.Fatalf("children after Tick = %+v (err=%v), want 1 with SHA %s", children, err, sha)
		}
	})
}

func TestOnMergeInheritedNonEmptyDefaultRejectsEmptyAndDeliversDefault(t *testing.T) {
	ctx := t.Context()
	store, err := tickets.Open(filepath.Join(t.TempDir(), "machinist.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	fac := &factory.Factory{
		Presets: map[string]factory.Preset{
			"feature": {
				Name:        "feature",
				Description: "Feature preset inheriting environment to on_merge deploy.",
				Inputs: map[string]factory.Input{
					"environment": {Description: "Env", Default: strPtr("staging")},
				},
				OnMerge: []factory.TriggerSpec{
					{Preset: "deploy"},
				},
				Steps: []runner.Step{
					{Name: "work", Run: "true"},
				},
			},
			"deploy": {
				Name:        "deploy",
				Description: "Deploy preset requiring environment.",
				Inputs: map[string]factory.Input{
					"environment": {Description: "Required env"},
				},
				Steps: []runner.Step{
					{Name: "deploy", Run: "true"},
				},
			},
		},
		Files: map[string]string{},
	}

	intake := &sources.Intake{
		Store:         store,
		DefaultPreset: "feature",
		Repositories:  []string{"owner/repo"},
		Presets:       fac.Preset,
	}

	// Empty caller override for inherited required input is rejected up front instead
	// of producing a parent job that silently drops its on_merge child.
	if _, _, err := intake.Run(ctx, sources.RunRequest{
		Key:    "onmerge-empty-env",
		Preset: "feature",
		Vars:   map[string]string{"repo": "owner/repo", "environment": ""},
		Prompt: "Empty env should fail",
	}, "alice"); !errors.Is(err, sources.ErrInvalidRequest) {
		t.Fatalf("Run with empty inherited input err = %v, want ErrInvalidRequest", err)
	}

	// Default value is preserved and delivered cleanly to the on_merge child.
	parent, _, err := intake.Run(ctx, sources.RunRequest{
		Key:    "onmerge-default-env",
		Preset: "feature",
		Vars:   map[string]string{"repo": "owner/repo"},
		Prompt: "Default env should trigger deploy",
	}, "alice")
	if err != nil {
		t.Fatalf("Run with default env: %v", err)
	}
	if _, err := store.QueueRun(ctx, parent.ID, protocol.StepsHarness); err != nil {
		t.Fatal(err)
	}
	const sha = "def1111111111111111111111111111111111111"
	eng := engine.New(engine.Options{
		Store:      store,
		Factory:    fac,
		RunTimeout: 30 * time.Minute,
		Handle:     "machinist-bot",
		FindPR: func(context.Context, string, string) (*engine.PR, error) {
			return &engine.PR{Number: 12, Merged: true, MergeSHA: sha, ChangedAt: time.Now().UTC()}, nil
		},
		Trigger: func(ctx context.Context, req engine.TriggerRequest) (tickets.Ticket, bool, error) {
			tk, created, err := intake.Trigger(ctx, sources.TriggerRequest{
				Key:            req.Key,
				Preset:         req.Preset,
				Repo:           req.Repo,
				Prompt:         req.Prompt,
				Vars:           req.Vars,
				ParentTicketID: req.ParentTicketID,
				MergeSHA:       req.MergeSHA,
				SourceURL:      req.SourceURL,
				By:             req.By,
			})
			if errors.Is(err, sources.ErrInvalidRequest) {
				return tk, created, errors.Join(engine.ErrPermanentTrigger, err)
			}
			return tk, created, err
		},
	})
	req, err := eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || req == nil {
		t.Fatalf("Assign = (%+v, %v)", req, err)
	}
	if err := eng.Complete(ctx, req.RunID, protocol.Completion{
		State:  tickets.RunSucceeded,
		Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Merged."},
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	children, err := store.ChildTickets(ctx, parent.ID)
	if err != nil || len(children) != 1 || children[0].Agent != "deploy" || children[0].Vars["environment"] != "staging" {
		t.Fatalf("children = %+v (err=%v), want 1 deploy child with environment=staging", children, err)
	}
}

func (f *onMergeFakePull) BranchProtection(context.Context, string) (ship.Protection, error) {
	return ship.Protection{Protected: true, Strict: true, RequiredChecks: []string{"test"}}, nil
}
