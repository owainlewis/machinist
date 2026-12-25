package engine_test

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/engine"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/sources"
	"github.com/owainlewis/machinist/internal/tickets"
)

func strPtr(s string) *string { return &s }

func newTriggerTestSetup(t *testing.T) (*tickets.Store, *sources.Intake, *engine.Engine) {
	t.Helper()
	store, err := tickets.Open(filepath.Join(t.TempDir(), "machinist.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	fac := &factory.Factory{
		Presets: map[string]factory.Preset{
			"parent": {
				Name:        "parent",
				Description: "Parent preset.",
				Inputs: map[string]factory.Input{
					"environment": {Description: "Env", Default: strPtr("dev")},
					"region":      {Description: "Region", Default: strPtr("us-east-1")},
					"parent_only": {Description: "Parent only", Default: strPtr("ignore-me")},
				},
				Steps: []runner.Step{
					{Name: "checkout", Run: "true"},
					{Name: "start-deploy", Trigger: &runner.Trigger{Preset: "deploy", Vars: map[string]string{"environment": "staging"}}},
					{Name: "approve", Gate: &runner.Gate{Message: "Continue?", TimeoutMillis: (time.Hour).Milliseconds()}},
					{Name: "finish", Run: "true"},
				},
			},
			"deploy": {
				Name:        "deploy",
				Description: "Child deploy preset.",
				Inputs: map[string]factory.Input{
					"environment": {Description: "Required env"},
					"region":      {Description: "Optional region", Default: strPtr("eu-west-1")},
					"tag":         {Description: "Optional tag", Default: strPtr("latest")},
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
		DefaultPreset: "parent",
		Repositories:  []string{"owner/repo"},
		Presets:       fac.Preset,
	}

	eng := engine.New(engine.Options{
		Store:      store,
		Factory:    fac,
		RunTimeout: 30 * time.Minute,
		Handle:     "machinist-bot",
		PublicURL:  "https://machinist.example.com",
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
	return store, intake, eng
}

func TestTriggerChildCreationIdempotencyGateResumeRerunAndCancel(t *testing.T) {
	store, intake, eng := newTriggerTestSetup(t)
	ctx := t.Context()

	parent, created, err := intake.Run(ctx, sources.RunRequest{
		Key:    "parent-job-1",
		Preset: "parent",
		Vars: map[string]string{
			"repo":        "owner/repo",
			"environment": "dev",
			"region":      "ap-south-1",
			"parent_only": "secret-parent-val",
		},
		Prompt: "Release v2.0\n\nFull release notes here.",
		Origin: tickets.OriginAPI,
	}, "alice")
	if err != nil || !created {
		t.Fatalf("intake.Run parent: created=%v err=%v", created, err)
	}

	// Queue and claim run 1.
	if err := eng.Tick(ctx); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	req1, err := eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || req1 == nil || req1.TicketID != parent.ID {
		t.Fatalf("Assign run 1 = %+v, err = %v", req1, err)
	}

	// Complete run 1 at the gate after executing start-deploy trigger.
	waitCompletion := protocol.Completion{
		State:    tickets.RunWaiting,
		GateStep: "approve",
		Checkpoint: &protocol.Checkpoint{
			FailedStep: "approve",
			HeadSHA:    "1111111",
			BaseRef:    "origin/main",
			BaseSHA:    "0000000",
		},
		Triggers: []protocol.TriggerRequest{
			{Step: "start-deploy", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
		},
		Stages: []protocol.StageResult{
			{Name: "checkout", Kind: "step", State: "succeeded"},
			{Name: "start-deploy", Kind: "trigger", State: "succeeded"},
			{Name: "approve", Kind: "gate", State: protocol.StageWaiting},
			{Name: "finish", Kind: "step", State: protocol.StageSkipped},
		},
	}
	if err := eng.Complete(ctx, req1.RunID, waitCompletion); err != nil {
		t.Fatalf("Complete waiting: %v", err)
	}

	// Verify child job was created with parent's repo, initial prompt, matching parent inputs overlaid with trigger vars.
	children, err := store.ChildTickets(ctx, parent.ID)
	if err != nil {
		t.Fatalf("ChildTickets: %v", err)
	}
	if len(children) != 1 {
		t.Fatalf("children count = %d, want 1", len(children))
	}
	child1 := children[0]
	if child1.Source != "trigger" || child1.Origin != tickets.OriginTrigger {
		t.Fatalf("child1 source/origin = %q/%q, want trigger/trigger", child1.Source, child1.Origin)
	}
	if child1.ParentTicketID != parent.ID {
		t.Fatalf("child1.ParentTicketID = %q, want %q", child1.ParentTicketID, parent.ID)
	}
	if child1.SourceURL != "https://machinist.example.com/#/jobs/"+parent.ID {
		t.Fatalf("child1.SourceURL = %q", child1.SourceURL)
	}
	if child1.Repo != "owner/repo" || child1.Agent != "deploy" || child1.Title != "Release v2.0" {
		t.Fatalf("child1 metadata = %+v", child1)
	}
	wantVars := map[string]string{"environment": "staging", "region": "ap-south-1", "tag": "latest"}
	if !maps.Equal(child1.Vars, wantVars) {
		t.Fatalf("child1.Vars = %+v, want %+v", child1.Vars, wantVars)
	}
	entries, err := store.Entries(ctx, child1.ID)
	if err != nil || len(entries) == 0 || entries[0].Body != "Release v2.0\n\nFull release notes here." {
		t.Fatalf("child1 initial prompt entries = %+v, err = %v", entries, err)
	}

	// Duplicate completion retry returns ErrRunNotActive and does not duplicate child.
	if err := eng.Complete(ctx, req1.RunID, waitCompletion); !errors.Is(err, tickets.ErrRunNotActive) {
		t.Fatalf("duplicate Complete err = %v, want ErrRunNotActive", err)
	}
	// Direct Intake.Trigger retry with same SourceKey is also idempotent.
	dupChild, dupCreated, err := intake.Trigger(ctx, sources.TriggerRequest{
		Key:            "trigger:" + req1.RunID + ":start-deploy",
		Preset:         "deploy",
		Repo:           "owner/repo",
		Prompt:         "Release v2.0",
		Vars:           map[string]string{"environment": "staging"},
		ParentTicketID: parent.ID,
	})
	if err != nil || dupCreated || dupChild.ID != child1.ID {
		t.Fatalf("idempotent Trigger = (%s, %v, %v), want (%s, false, nil)", dupChild.ID, dupCreated, err, child1.ID)
	}

	// Child run assigned to a runner carries ParentTicketID (for MACHINIST_PARENT_JOB_ID).
	if err := eng.Tick(ctx); err != nil {
		t.Fatalf("Tick for child: %v", err)
	}
	childReq, err := eng.Assign(ctx, "runner-child", []string{protocol.StepsHarness}, nil, false)
	if err != nil || childReq == nil || childReq.TicketID != child1.ID {
		t.Fatalf("Assign child = %+v, err = %v", childReq, err)
	}
	if childReq.ParentTicketID != parent.ID {
		t.Fatalf("childReq.ParentTicketID = %q, want %q", childReq.ParentTicketID, parent.ID)
	}

	// Approve gate on parent -> resumed run executes only finish (no triggers) -> still 1 child.
	if _, err := store.ApproveGate(ctx, parent.ID, "alice", "lgtm", "finish"); err != nil {
		t.Fatalf("ApproveGate: %v", err)
	}
	if err := eng.Tick(ctx); err != nil {
		t.Fatalf("Tick after approve: %v", err)
	}
	req2, err := eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || req2 == nil || req2.TicketID != parent.ID || req2.ResumeFromStep != "finish" {
		t.Fatalf("Assign resumed run = %+v, err = %v", req2, err)
	}
	if err := eng.Complete(ctx, req2.RunID, protocol.Completion{
		State:  tickets.RunSucceeded,
		Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Finished."},
	}); err != nil {
		t.Fatalf("Complete resumed run: %v", err)
	}
	children, err = store.ChildTickets(ctx, parent.ID)
	if err != nil || len(children) != 1 {
		t.Fatalf("children after gate resume = %d, want 1 (err=%v)", len(children), err)
	}

	// Full rerun from scratch produces a new runID and creates a second child.
	if _, err := store.Rerun(ctx, parent.ID, "alice"); err != nil {
		t.Fatalf("Rerun: %v", err)
	}
	if err := eng.Tick(ctx); err != nil {
		t.Fatalf("Tick after rerun: %v", err)
	}
	req3, err := eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || req3 == nil || req3.TicketID != parent.ID || req3.RunID == req1.RunID {
		t.Fatalf("Assign rerun = %+v, err = %v", req3, err)
	}
	if err := eng.Complete(ctx, req3.RunID, protocol.Completion{
		State:    tickets.RunWaiting,
		GateStep: "approve",
		Checkpoint: &protocol.Checkpoint{
			FailedStep: "approve",
			HeadSHA:    "2222222",
			BaseRef:    "origin/main",
			BaseSHA:    "0000000",
		},
		Triggers: []protocol.TriggerRequest{
			{Step: "start-deploy", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
		},
	}); err != nil {
		t.Fatalf("Complete rerun: %v", err)
	}
	children, err = store.ChildTickets(ctx, parent.ID)
	if err != nil || len(children) != 2 {
		t.Fatalf("children after full rerun = %d, want 2 (err=%v)", len(children), err)
	}

	// Cancelling the parent leaves existing children untouched (running/working).
	if _, err := store.Cancel(ctx, parent.ID, "alice"); err != nil {
		t.Fatalf("Cancel parent: %v", err)
	}
	child1After, err := store.Ticket(ctx, child1.ID)
	if err != nil || child1After.State != tickets.StateWorking {
		t.Fatalf("child1 state after parent cancel = %q, want working (err=%v)", child1After.State, err)
	}
	child2After, err := store.Ticket(ctx, children[1].ID)
	if err != nil || child2After.State != tickets.StateWorking {
		t.Fatalf("child2 state after parent cancel = %q, want working (err=%v)", child2After.State, err)
	}
}

func TestFailedRunDoesNotFireTriggers(t *testing.T) {
	store, intake, eng := newTriggerTestSetup(t)
	ctx := t.Context()

	parent, _, err := intake.Run(ctx, sources.RunRequest{
		Key:    "parent-fail",
		Preset: "parent",
		Vars:   map[string]string{"repo": "owner/repo"},
		Prompt: "Will fail",
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	req, err := eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || req == nil {
		t.Fatalf("Assign = %+v, %v", req, err)
	}
	if err := eng.Complete(ctx, req.RunID, protocol.Completion{
		State: tickets.RunFailed,
		Error: "step failed",
		Triggers: []protocol.TriggerRequest{
			{Step: "start-deploy", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	children, err := store.ChildTickets(ctx, parent.ID)
	if err != nil || len(children) != 0 {
		t.Fatalf("failed run should not fire triggers, got %+v (err=%v)", children, err)
	}
}

func TestTriggerAuthorizationRejectsForgedUnknownMismatchedAndPostGateTriggers(t *testing.T) {
	store, err := tickets.Open(filepath.Join(t.TempDir(), "machinist.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	fac := &factory.Factory{
		Presets: map[string]factory.Preset{
			"unprivileged": {
				Name:        "unprivileged",
				Description: "Preset without triggers.",
				Steps: []runner.Step{
					{Name: "work", Run: "true"},
				},
			},
			"privileged-deploy": {
				Name:        "privileged-deploy",
				Description: "Privileged deploy preset.",
				RunsOn:      []string{"deploy"},
				Inputs: map[string]factory.Input{
					"environment": {Description: "Env", Default: strPtr("production")},
				},
				Steps: []runner.Step{
					{Name: "deploy", Run: "true"},
				},
			},
			"gated": {
				Name:        "gated",
				Description: "Preset with triggers before and after a gate.",
				Inputs: map[string]factory.Input{
					"region": {Description: "Region", Default: strPtr("us-east-1")},
				},
				Steps: []runner.Step{
					{Name: "checkout", Run: "true"},
					{Name: "pre-trigger", Trigger: &runner.Trigger{Preset: "deploy", Vars: map[string]string{"environment": "staging"}}},
					{Name: "approve", Gate: &runner.Gate{Message: "Promote?", TimeoutMillis: (time.Hour).Milliseconds()}},
					{Name: "post-trigger", Trigger: &runner.Trigger{Preset: "deploy", Vars: map[string]string{"environment": "production"}}},
					{Name: "finish", Run: "true"},
				},
			},
			"two-gates": {
				Name:        "two-gates",
				Description: "Preset with two approval gates.",
				Steps: []runner.Step{
					{Name: "checkout", Run: "true"},
					{Name: "pre-trigger", Trigger: &runner.Trigger{Preset: "deploy", Vars: map[string]string{"environment": "staging"}}},
					{Name: "gate-1", Gate: &runner.Gate{Message: "Gate 1?", TimeoutMillis: (time.Hour).Milliseconds()}},
					{Name: "mid-trigger", Trigger: &runner.Trigger{Preset: "deploy", Vars: map[string]string{"environment": "qa"}}},
					{Name: "gate-2", Gate: &runner.Gate{Message: "Gate 2?", TimeoutMillis: (time.Hour).Milliseconds()}},
					{Name: "finish", Run: "true"},
				},
			},
			"deploy": {
				Name:        "deploy",
				Description: "Deploy preset.",
				Inputs: map[string]factory.Input{
					"environment": {Description: "Target env"},
					"region":      {Description: "Region", Default: strPtr("eu-west-1")},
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
		DefaultPreset: "gated",
		Repositories:  []string{"owner/repo"},
		Presets:       fac.Preset,
	}

	var triggerCalls int
	eng := engine.New(engine.Options{
		Store:      store,
		Factory:    fac,
		RunTimeout: 30 * time.Minute,
		Handle:     "machinist-bot",
		Trigger: func(ctx context.Context, req engine.TriggerRequest) (tickets.Ticket, bool, error) {
			triggerCalls++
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

	startAndAssign := func(t *testing.T, key, preset string) (tickets.Ticket, *runner.RunRequest) {
		t.Helper()
		ctx := t.Context()
		parent, created, err := intake.Run(ctx, sources.RunRequest{
			Key:    key,
			Preset: preset,
			Vars:   map[string]string{"repo": "owner/repo"},
			Prompt: "Test " + key,
		}, "alice")
		if err != nil || !created {
			t.Fatalf("intake.Run(%s): created=%v err=%v", key, created, err)
		}
		if err := eng.Tick(ctx); err != nil {
			t.Fatalf("Tick: %v", err)
		}
		for {
			req, err := eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness}, []string{"deploy"}, false)
			if err != nil {
				t.Fatalf("Assign: %v", err)
			}
			if req == nil {
				t.Fatalf("no run assigned for %s", parent.ID)
			}
			if req.TicketID == parent.ID {
				return parent, req
			}
		}
	}

	t.Run("forged trigger from preset without triggers", func(t *testing.T) {
		parent, req := startAndAssign(t, "forged-no-trigger", "unprivileged")
		if err := eng.Complete(t.Context(), req.RunID, protocol.Completion{
			State:  tickets.RunSucceeded,
			Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Done."},
			Triggers: []protocol.TriggerRequest{
				{Step: "work", Preset: "privileged-deploy", Vars: map[string]string{"environment": "production"}},
				{Step: "fabricated", Preset: "privileged-deploy"},
			},
		}); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		children, err := store.ChildTickets(t.Context(), parent.ID)
		if err != nil || len(children) != 0 {
			t.Fatalf("forged triggers should be rejected, got %+v (err=%v)", children, err)
		}
	})

	t.Run("unknown step and non-trigger step", func(t *testing.T) {
		parent, req := startAndAssign(t, "unknown-step", "gated")
		if err := eng.Complete(t.Context(), req.RunID, protocol.Completion{
			State:    tickets.RunWaiting,
			GateStep: "approve",
			Checkpoint: &protocol.Checkpoint{
				FailedStep: "approve",
				HeadSHA:    "1111111",
				BaseRef:    "origin/main",
			},
			Triggers: []protocol.TriggerRequest{
				{Step: "nonexistent", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
				{Step: "checkout", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
				{Step: "approve", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
			},
		}); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		children, err := store.ChildTickets(t.Context(), parent.ID)
		if err != nil || len(children) != 0 {
			t.Fatalf("unknown/non-trigger steps should be rejected, got %+v (err=%v)", children, err)
		}
	})

	t.Run("mismatched preset and mismatched vars", func(t *testing.T) {
		cases := []struct {
			name string
			trig protocol.TriggerRequest
		}{
			{
				name: "mismatched-preset",
				trig: protocol.TriggerRequest{Step: "pre-trigger", Preset: "privileged-deploy", Vars: map[string]string{"environment": "staging"}},
			},
			{
				name: "mismatched-var-value",
				trig: protocol.TriggerRequest{Step: "pre-trigger", Preset: "deploy", Vars: map[string]string{"environment": "production"}},
			},
			{
				name: "extra-var",
				trig: protocol.TriggerRequest{Step: "pre-trigger", Preset: "deploy", Vars: map[string]string{"environment": "staging", "region": "ap-south-1"}},
			},
			{
				name: "missing-vars",
				trig: protocol.TriggerRequest{Step: "pre-trigger", Preset: "deploy"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				parent, req := startAndAssign(t, "mismatch-"+tc.name, "gated")
				if err := eng.Complete(t.Context(), req.RunID, protocol.Completion{
					State:    tickets.RunWaiting,
					GateStep: "approve",
					Checkpoint: &protocol.Checkpoint{
						FailedStep: "approve",
						HeadSHA:    "1111111",
						BaseRef:    "origin/main",
					},
					Triggers: []protocol.TriggerRequest{tc.trig},
				}); err != nil {
					t.Fatalf("Complete: %v", err)
				}
				children, err := store.ChildTickets(t.Context(), parent.ID)
				if err != nil || len(children) != 0 {
					t.Fatalf("mismatched trigger %+v should be rejected, got %+v (err=%v)", tc.trig, children, err)
				}
			})
		}
	})

	t.Run("post-gate trigger blocked on RunWaiting and pre-resume trigger blocked after approval", func(t *testing.T) {
		ctx := t.Context()
		parent, req1 := startAndAssign(t, "post-gate-wait", "gated")
		if err := eng.Complete(ctx, req1.RunID, protocol.Completion{
			State:    tickets.RunWaiting,
			GateStep: "approve",
			Checkpoint: &protocol.Checkpoint{
				FailedStep: "approve",
				HeadSHA:    "1111111",
				BaseRef:    "origin/main",
			},
			Triggers: []protocol.TriggerRequest{
				{Step: "pre-trigger", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
				{Step: "post-trigger", Preset: "deploy", Vars: map[string]string{"environment": "production"}},
			},
		}); err != nil {
			t.Fatalf("Complete RunWaiting: %v", err)
		}
		children, err := store.ChildTickets(ctx, parent.ID)
		if err != nil || len(children) != 1 {
			t.Fatalf("children after RunWaiting = %+v (err=%v), want 1 (pre-trigger only)", children, err)
		}
		if children[0].Vars["environment"] != "staging" {
			t.Fatalf("child environment = %q, want staging", children[0].Vars["environment"])
		}

		// Approve gate -> resume at post-trigger. Sending both pre-trigger and post-trigger
		// must reject pre-trigger (< ResumeFromStep) and allow post-trigger (>= ResumeFromStep).
		if _, err := store.ApproveGate(ctx, parent.ID, "alice", "approved", "post-trigger"); err != nil {
			t.Fatalf("ApproveGate: %v", err)
		}
		if err := eng.Tick(ctx); err != nil {
			t.Fatalf("Tick: %v", err)
		}
		var req2 *runner.RunRequest
		for {
			assigned, err := eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness}, []string{"deploy"}, false)
			if err != nil || assigned == nil {
				t.Fatalf("Assign resumed run = %+v, err = %v", assigned, err)
			}
			if assigned.TicketID == parent.ID {
				req2 = assigned
				break
			}
		}
		if req2.ResumeFromStep != "post-trigger" {
			t.Fatalf("ResumeFromStep = %q, want post-trigger", req2.ResumeFromStep)
		}
		// The resumed run ends no_change, which only stays out of failed with
		// a pull request attached — and only a non-failed transition fires
		// step triggers. What this subtest probes is trigger authorization.
		eng.FindPR = func(context.Context, string, string) (*engine.PR, error) { return &engine.PR{Number: 42}, nil }
		if err := eng.Complete(ctx, req2.RunID, protocol.Completion{
			State:  tickets.RunSucceeded,
			Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Promoted."},
			Triggers: []protocol.TriggerRequest{
				{Step: "pre-trigger", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
				{Step: "post-trigger", Preset: "deploy", Vars: map[string]string{"environment": "production"}},
			},
		}); err != nil {
			t.Fatalf("Complete resumed run: %v", err)
		}
		children, err = store.ChildTickets(ctx, parent.ID)
		if err != nil || len(children) != 2 {
			t.Fatalf("children after resumed run = %+v (err=%v), want 2", children, err)
		}
		if children[1].Vars["environment"] != "production" {
			t.Fatalf("second child environment = %q, want production", children[1].Vars["environment"])
		}
	})

	t.Run("post-gate trigger blocked when RunSucceeded skips unapproved gate", func(t *testing.T) {
		parent, req := startAndAssign(t, "forged-skip-gate", "gated")
		if err := eng.Complete(t.Context(), req.RunID, protocol.Completion{
			State:  tickets.RunSucceeded,
			Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Done."},
			Triggers: []protocol.TriggerRequest{
				{Step: "post-trigger", Preset: "deploy", Vars: map[string]string{"environment": "production"}},
			},
		}); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		children, err := store.ChildTickets(t.Context(), parent.ID)
		if err != nil || len(children) != 0 {
			t.Fatalf("post-gate trigger on unresumed RunSucceeded should be rejected, got %+v (err=%v)", children, err)
		}
	})

	t.Run("RunWaiting with forged later gate or non-gate step rejects triggers", func(t *testing.T) {
		parent1, req1 := startAndAssign(t, "forged-later-gate", "two-gates")
		if err := eng.Complete(t.Context(), req1.RunID, protocol.Completion{
			State:    tickets.RunWaiting,
			GateStep: "gate-2",
			Checkpoint: &protocol.Checkpoint{
				FailedStep: "gate-2",
				HeadSHA:    "1111111",
				BaseRef:    "origin/main",
			},
			Triggers: []protocol.TriggerRequest{
				{Step: "pre-trigger", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
				{Step: "mid-trigger", Preset: "deploy", Vars: map[string]string{"environment": "qa"}},
			},
		}); err != nil {
			t.Fatalf("Complete two-gates: %v", err)
		}
		children1, err := store.ChildTickets(t.Context(), parent1.ID)
		if err != nil || len(children1) != 0 {
			t.Fatalf("skipped-gate RunWaiting should reject triggers, got %+v (err=%v)", children1, err)
		}

		parent2, req2 := startAndAssign(t, "forged-non-gate", "gated")
		if err := eng.Complete(t.Context(), req2.RunID, protocol.Completion{
			State:    tickets.RunWaiting,
			GateStep: "finish",
			Checkpoint: &protocol.Checkpoint{
				FailedStep: "finish",
				HeadSHA:    "1111111",
				BaseRef:    "origin/main",
			},
			Triggers: []protocol.TriggerRequest{
				{Step: "pre-trigger", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
			},
		}); err != nil {
			t.Fatalf("Complete non-gate: %v", err)
		}
		children2, err := store.ChildTickets(t.Context(), parent2.ID)
		if err != nil || len(children2) != 0 {
			t.Fatalf("non-gate RunWaiting should reject triggers, got %+v (err=%v)", children2, err)
		}
	})

	t.Run("deduplicates repeated trigger step in single completion", func(t *testing.T) {
		parent, req := startAndAssign(t, "dedup-trigger", "gated")
		callsBefore := triggerCalls
		if err := eng.Complete(t.Context(), req.RunID, protocol.Completion{
			State:    tickets.RunWaiting,
			GateStep: "approve",
			Checkpoint: &protocol.Checkpoint{
				FailedStep: "approve",
				HeadSHA:    "1111111",
				BaseRef:    "origin/main",
			},
			Triggers: []protocol.TriggerRequest{
				{Step: "pre-trigger", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
				{Step: "pre-trigger", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
			},
		}); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		if got := triggerCalls - callsBefore; got != 1 {
			t.Fatalf("Trigger callback calls = %d, want 1", got)
		}
		children, err := store.ChildTickets(t.Context(), parent.ID)
		if err != nil || len(children) != 1 {
			t.Fatalf("children = %+v (err=%v), want 1", children, err)
		}
	})
}

func TestRunEndingInFailureDoesNotFireTriggers(t *testing.T) {
	cases := []struct {
		name      string
		report    *protocol.Report
		wantState string
	}{
		{
			name:      "nil report",
			report:    nil,
			wantState: tickets.StateWorking, // retried, so the triggers wait for the retry
		},
		{
			name:      "invalid report",
			report:    &protocol.Report{Outcome: "invalid_outcome", Summary: "bad"},
			wantState: tickets.StateWorking, // retried too
		},
		{
			name:      "failed outcome",
			report:    &protocol.Report{Outcome: protocol.OutcomeFailed, Summary: "Checks failed."},
			wantState: tickets.StateFailed,
		},
		{
			name:      "pr_ready without open PR",
			report:    &protocol.Report{Outcome: protocol.OutcomePRReady, Summary: "Opened PR."},
			wantState: tickets.StateFailed,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, intake, eng := newTriggerTestSetup(t)
			ctx := t.Context()

			parent, _, err := intake.Run(ctx, sources.RunRequest{
				Key:    "parent-succeed-fail-" + tc.name,
				Preset: "parent",
				Vars:   map[string]string{"repo": "owner/repo"},
				Prompt: "Run succeeds but ticket fails",
			}, "alice")
			if err != nil {
				t.Fatal(err)
			}
			if err := eng.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			req, err := eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness}, nil, false)
			if err != nil || req == nil {
				t.Fatalf("Assign = %+v, %v", req, err)
			}
			if err := eng.Complete(ctx, req.RunID, protocol.Completion{
				State:  tickets.RunSucceeded,
				Report: tc.report,
				Triggers: []protocol.TriggerRequest{
					{Step: "start-deploy", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
				},
			}); err != nil {
				t.Fatalf("Complete: %v", err)
			}

			got, err := store.Ticket(ctx, parent.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.State != tc.wantState {
				t.Fatalf("ticket state = %q, want %q", got.State, tc.wantState)
			}
			children, err := store.ChildTickets(ctx, parent.ID)
			if err != nil || len(children) != 0 {
				t.Fatalf("a run that ended in failure must not fire triggers, got %+v (err=%v)", children, err)
			}
		})
	}
}

func TestTriggerTransientFailureAndRestartRecovery(t *testing.T) {
	store, intake, eng := newTriggerTestSetup(t)
	ctx := t.Context()

	// Wrap Trigger so the first two attempts fail transiently (DB hiccup / request cancel),
	// then succeed on the third attempt.
	var attempts int
	baseTrigger := eng.Trigger
	eng.Trigger = func(ctx context.Context, req engine.TriggerRequest) (tickets.Ticket, bool, error) {
		attempts++
		if attempts <= 2 {
			return tickets.Ticket{}, false, errors.New("transient database error")
		}
		return baseTrigger(ctx, req)
	}

	parent, _, err := intake.Run(ctx, sources.RunRequest{
		Key:    "parent-transient",
		Preset: "parent",
		Vars:   map[string]string{"repo": "owner/repo", "region": "ap-south-1"},
		Prompt: "Deploy with retry",
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	req, err := eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || req == nil {
		t.Fatalf("Assign = %+v, err = %v", req, err)
	}

	// Complete succeeds even though immediate trigger delivery fails transiently.
	if err := eng.Complete(ctx, req.RunID, protocol.Completion{
		State:    tickets.RunWaiting,
		GateStep: "approve",
		Checkpoint: &protocol.Checkpoint{
			FailedStep: "approve",
			HeadSHA:    "1111111",
			BaseRef:    "origin/main",
		},
		Triggers: []protocol.TriggerRequest{
			{Step: "start-deploy", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
		},
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	// No child yet after transient failure.
	children, err := store.ChildTickets(ctx, parent.ID)
	if err != nil || len(children) != 0 {
		t.Fatalf("children immediately after transient failure = %+v (err=%v), want 0", children, err)
	}

	// First leader tick retries and fails again (attempt 2).
	if err := eng.Tick(ctx); err == nil {
		t.Fatal("first retry Tick unexpectedly succeeded without reporting trigger failure")
	}
	children, err = store.ChildTickets(ctx, parent.ID)
	if err != nil || len(children) != 0 {
		t.Fatalf("children after second failure = %+v (err=%v), want 0", children, err)
	}

	// Simulate a control-plane restart: brand-new Engine on the same Store.
	restarted := engine.New(engine.Options{
		Store:      store,
		Factory:    eng.Factory,
		RunTimeout: 30 * time.Minute,
		Handle:     "machinist-bot",
		PublicURL:  "https://machinist.example.com",
		Trigger:    baseTrigger,
	})
	if err := restarted.Tick(ctx); err != nil {
		t.Fatalf("restarted Tick: %v", err)
	}

	children, err = store.ChildTickets(ctx, parent.ID)
	if err != nil || len(children) != 1 {
		t.Fatalf("children after restart recovery = %+v (err=%v), want 1", children, err)
	}
	wantVars := map[string]string{"environment": "staging", "region": "ap-south-1", "tag": "latest"}
	if !maps.Equal(children[0].Vars, wantVars) || children[0].ParentTicketID != parent.ID {
		t.Fatalf("recovered child = %+v", children[0])
	}

	// Subsequent ticks must not create duplicates or re-invoke Trigger.
	var extraCalls int
	restarted.Trigger = func(ctx context.Context, req engine.TriggerRequest) (tickets.Ticket, bool, error) {
		extraCalls++
		return baseTrigger(ctx, req)
	}
	if err := restarted.Tick(ctx); err != nil {
		t.Fatalf("subsequent Tick: %v", err)
	}
	if extraCalls != 0 {
		t.Fatalf("subsequent Tick invoked Trigger %d times, want 0", extraCalls)
	}
	children, err = store.ChildTickets(ctx, parent.ID)
	if err != nil || len(children) != 1 {
		t.Fatalf("children after subsequent Tick = %d (err=%v), want 1", len(children), err)
	}
}

func TestTriggerUsesPinnedFactoryAcrossMidRunReload(t *testing.T) {
	store, intake, eng := newTriggerTestSetup(t)
	ctx := t.Context()

	parent, _, err := intake.Run(ctx, sources.RunRequest{
		Key:    "parent-mid-run-reload",
		Preset: "parent",
		Vars:   map[string]string{"repo": "owner/repo", "region": "ap-south-1"},
		Prompt: "Mid-run reload trigger test",
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	req, err := eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || req == nil {
		t.Fatalf("Assign = %+v, err = %v", req, err)
	}

	// Reload factory mid-run: remove the start-deploy trigger step from "parent"
	// (leaving the target "deploy" preset intact).
	reloadedFactory := &factory.Factory{
		Presets: map[string]factory.Preset{
			"parent": {
				Name:        "parent",
				Description: "Updated parent preset without trigger.",
				Steps: []runner.Step{
					{Name: "checkout", Run: "true"},
					{Name: "finish", Run: "true"},
				},
			},
			"deploy": eng.Factory.Presets["deploy"],
		},
		Files: map[string]string{},
	}
	eng.Reload(nil, reloadedFactory, 30*time.Minute, "machinist-bot", false, 0, nil, nil)
	intake.Update("parent", []string{"owner/repo"}, reloadedFactory.Preset)

	// In-flight run completes with the trigger step from its pre-reload preset.
	if err := eng.Complete(ctx, req.RunID, protocol.Completion{
		State:    tickets.RunWaiting,
		GateStep: "approve",
		Checkpoint: &protocol.Checkpoint{
			FailedStep: "approve",
			HeadSHA:    "1111111",
			BaseRef:    "origin/main",
		},
		Triggers: []protocol.TriggerRequest{
			{Step: "start-deploy", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
		},
	}); err != nil {
		t.Fatalf("Complete after mid-run reload: %v", err)
	}

	children, err := store.ChildTickets(ctx, parent.ID)
	if err != nil || len(children) != 1 {
		t.Fatalf("children after mid-run reload = %+v (err=%v), want 1", children, err)
	}
	wantVars := map[string]string{"environment": "staging", "region": "ap-south-1", "tag": "latest"}
	if !maps.Equal(children[0].Vars, wantVars) || children[0].Agent != "deploy" {
		t.Fatalf("child = %+v", children[0])
	}
}

func TestTriggerUsesPinnedFactoryWhenReloadedWhileQueuedOrParentRemoved(t *testing.T) {
	t.Run("reloaded while queued before Assign preserves trigger", func(t *testing.T) {
		store, intake, eng := newTriggerTestSetup(t)
		ctx := t.Context()

		parent, _, err := intake.Run(ctx, sources.RunRequest{
			Key:    "parent-queued-reload",
			Preset: "parent",
			Vars:   map[string]string{"repo": "owner/repo", "region": "ap-south-1"},
			Prompt: "Queued before reload",
		}, "alice")
		if err != nil {
			t.Fatal(err)
		}
		if err := eng.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		queued, err := store.QueuedTickets(ctx)
		if err != nil {
			t.Fatal(err)
		}

		// Reload removes "parent" completely while ticket is still queued.
		reloadedFactory := &factory.Factory{
			Presets: map[string]factory.Preset{
				"deploy": eng.Factory.Presets["deploy"],
			},
			Files: map[string]string{},
		}
		eng.Reload(queued, reloadedFactory, 30*time.Minute, "machinist-bot", false, 0, nil, nil)
		intake.Update("deploy", []string{"owner/repo"}, reloadedFactory.Preset)

		req, err := eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness}, nil, false)
		if err != nil || req == nil || req.TicketID != parent.ID {
			t.Fatalf("Assign = %+v, err = %v", req, err)
		}
		if err := eng.Complete(ctx, req.RunID, protocol.Completion{
			State:    tickets.RunWaiting,
			GateStep: "approve",
			Checkpoint: &protocol.Checkpoint{
				FailedStep: "approve",
				HeadSHA:    "1111111",
				BaseRef:    "origin/main",
			},
			Triggers: []protocol.TriggerRequest{
				{Step: "start-deploy", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
			},
		}); err != nil {
			t.Fatalf("Complete: %v", err)
		}

		children, err := store.ChildTickets(ctx, parent.ID)
		if err != nil || len(children) != 1 || children[0].Agent != "deploy" {
			t.Fatalf("children = %+v (err=%v), want 1 deploy child", children, err)
		}
	})

	t.Run("unpinned run after restart falls back to live factory", func(t *testing.T) {
		store, intake, eng := newTriggerTestSetup(t)
		ctx := t.Context()

		parent, _, err := intake.Run(ctx, sources.RunRequest{
			Key:    "parent-unpinned-restart",
			Preset: "parent",
			Vars:   map[string]string{"repo": "owner/repo"},
			Prompt: "Restart before complete",
		}, "alice")
		if err != nil {
			t.Fatal(err)
		}
		if err := eng.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		req, err := eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness}, nil, false)
		if err != nil || req == nil {
			t.Fatalf("Assign = %+v, err = %v", req, err)
		}

		// Brand-new engine instance has no in-memory pin for req.RunID.
		restarted := engine.New(engine.Options{
			Store:      store,
			Factory:    eng.Factory,
			RunTimeout: 30 * time.Minute,
			Handle:     "machinist-bot",
			PublicURL:  "https://machinist.example.com",
			Trigger:    eng.Trigger,
		})
		if err := restarted.Complete(ctx, req.RunID, protocol.Completion{
			State:    tickets.RunWaiting,
			GateStep: "approve",
			Checkpoint: &protocol.Checkpoint{
				FailedStep: "approve",
				HeadSHA:    "1111111",
				BaseRef:    "origin/main",
			},
			Triggers: []protocol.TriggerRequest{
				{Step: "start-deploy", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
			},
		}); err != nil {
			t.Fatalf("restarted Complete: %v", err)
		}
		children, err := store.ChildTickets(ctx, parent.ID)
		if err != nil || len(children) != 1 {
			t.Fatalf("children = %+v (err=%v), want 1", children, err)
		}
	})
}

func TestDeliverTriggersDropsPermanentErrorAndPreservesIdempotency(t *testing.T) {
	store, intake, eng := newTriggerTestSetup(t)
	ctx := t.Context()

	parent, _, err := intake.Run(ctx, sources.RunRequest{
		Key:    "parent-perm-err",
		Preset: "parent",
		Vars:   map[string]string{"repo": "owner/repo"},
		Prompt: "Permanent error drop",
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	req, err := eng.Assign(ctx, "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || req == nil {
		t.Fatalf("Assign = %+v, err = %v", req, err)
	}

	var calls int
	eng.Trigger = func(context.Context, engine.TriggerRequest) (tickets.Ticket, bool, error) {
		calls++
		return tickets.Ticket{}, false, errors.Join(engine.ErrPermanentTrigger, errors.New("preset removed"))
	}
	if err := eng.Complete(ctx, req.RunID, protocol.Completion{
		State:    tickets.RunWaiting,
		GateStep: "approve",
		Checkpoint: &protocol.Checkpoint{
			FailedStep: "approve",
			HeadSHA:    "1111111",
			BaseRef:    "origin/main",
		},
		Triggers: []protocol.TriggerRequest{
			{Step: "start-deploy", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
		},
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	// Permanent failure was marked delivered; subsequent Tick must not retry it.
	if err := eng.Tick(ctx); err != nil {
		t.Fatalf("Tick after permanent drop: %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls after Tick = %d, want 1 (must not retry permanent failure)", calls)
	}
	pending, err := store.PendingTriggers(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("PendingTriggers = %+v, err = %v", pending, err)
	}
	children, err := store.ChildTickets(ctx, parent.ID)
	if err != nil || len(children) != 0 {
		t.Fatalf("children = %+v, err = %v", children, err)
	}
}
