package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestTickExpiresTimedOutGates(t *testing.T) {
	e := newEngine(t)
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	e.Store.SetClock(func() time.Time { return now })

	expired := newTicket(t, e, "api-expired")
	future := newTicket(t, e, "api-future")
	noTimeout := newTicket(t, e, "api-no-timeout")

	tExp := now.Add(time.Hour)
	tFuture := now.Add(3 * time.Hour)
	if _, _, err := e.Store.Apply(t.Context(), expired.ID, tickets.StateWorking, tickets.Transition{
		State: tickets.StateWaiting,
		Gate:  &tickets.Gate{Step: "approve", Message: "Go?", TimeoutAt: &tExp},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.Store.Apply(t.Context(), future.ID, tickets.StateWorking, tickets.Transition{
		State: tickets.StateWaiting,
		Gate:  &tickets.Gate{Step: "approve", Message: "Go?", TimeoutAt: &tFuture},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.Store.Apply(t.Context(), noTimeout.ID, tickets.StateWorking, tickets.Transition{
		State: tickets.StateWaiting,
		Gate:  &tickets.Gate{Step: "approve", Message: "Go?"},
	}); err != nil {
		t.Fatal(err)
	}

	now = now.Add(2 * time.Hour)
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}

	gotExpired, err := e.Store.Ticket(t.Context(), expired.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotExpired.State != tickets.StateCancelled || gotExpired.Gate == nil || gotExpired.Gate.Decision != tickets.GateDecisionTimedOut {
		t.Fatalf("expired ticket = %+v", gotExpired)
	}
	if msg := lastMessage(t, e, expired.ID); msg != "Gate timed out after 1h." {
		t.Fatalf("expired message = %q, want %q", msg, "Gate timed out after 1h.")
	}
	if state(t, e, future.ID) != tickets.StateWaiting {
		t.Fatalf("future ticket state = %q, want waiting", state(t, e, future.ID))
	}
	if state(t, e, noTimeout.ID) != tickets.StateWaiting {
		t.Fatalf("noTimeout ticket state = %q, want waiting", state(t, e, noTimeout.ID))
	}

	// No run was queued for any of the waiting or timed-out tickets.
	req, err := e.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || req != nil {
		t.Fatalf("Assign = (%+v, %v), want nil", req, err)
	}
}

func TestCompleteRunWaitingAndAssignUsesRemainingTimeoutBudget(t *testing.T) {
	e := newEngine(t)
	e.Factory = &factory.Factory{Presets: map[string]factory.Preset{
		"default": {
			Name:    "default",
			Timeout: 60 * time.Minute,
			Steps: []runner.Step{
				{Name: "checkout", Run: "checkout.sh"},
				{Name: "spec", Run: "spec.sh"},
				{Name: "implement", Run: "implement.sh"},
			},
		},
	}}
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	e.Store.SetClock(func() time.Time { return now })

	ticket := newTicket(t, e, "api")
	req1 := assignRun(t, e)
	if req1.TimeoutMillis != (60 * time.Minute).Milliseconds() {
		t.Fatalf("req1.TimeoutMillis = %d, want %d", req1.TimeoutMillis, (60 * time.Minute).Milliseconds())
	}

	// Run 1 runs for 15 minutes and pauses at a gate (RunWaiting).
	now = now.Add(15 * time.Minute)
	cp := &protocol.Checkpoint{FailedStep: "approve-spec", HeadSHA: "abc123", BaseRef: "origin/main"}
	if err := e.Complete(t.Context(), req1.RunID, protocol.Completion{
		State:      tickets.RunWaiting,
		Checkpoint: cp,
		Stages: []protocol.StageResult{
			{Name: "checkout", Kind: "step", State: tickets.RunSucceeded},
			{Name: "spec", Kind: "step", State: tickets.RunSucceeded},
		},
	}); err != nil {
		t.Fatalf("Complete(RunWaiting): %v", err)
	}

	paused, err := e.Store.Ticket(t.Context(), ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	if paused.State != tickets.StateWaiting {
		t.Fatalf("state = %q, want waiting", paused.State)
	}
	wantRemaining := (45 * time.Minute).Milliseconds()
	if paused.RemainingTimeoutMillis == nil || *paused.RemainingTimeoutMillis != wantRemaining {
		t.Fatalf("RemainingTimeoutMillis = %v, want %d", paused.RemainingTimeoutMillis, wantRemaining)
	}

	// Wait 5 hours at the gate — wait time does NOT consume run budget.
	now = now.Add(5 * time.Hour)
	if _, err := e.Store.ApproveGate(t.Context(), ticket.ID, "alice", "looks good", "implement"); err != nil {
		t.Fatalf("ApproveGate: %v", err)
	}

	// Resumed run receives remaining 45m budget instead of full 60m preset timeout.
	req2 := assignRun(t, e)
	if req2.TimeoutMillis != wantRemaining {
		t.Fatalf("req2.TimeoutMillis = %d, want %d", req2.TimeoutMillis, wantRemaining)
	}
	if req2.ResumeFromStep != "implement" || req2.Checkpoint == nil || req2.Checkpoint.HeadSHA != "abc123" {
		t.Fatalf("req2 resume = (%q, %+v)", req2.ResumeFromStep, req2.Checkpoint)
	}

	// Run 2 runs for another 20 minutes and hits a second gate -> 25m remaining.
	now = now.Add(20 * time.Minute)
	if err := e.Complete(t.Context(), req2.RunID, protocol.Completion{
		State:      tickets.RunWaiting,
		Checkpoint: &protocol.Checkpoint{FailedStep: "approve-prod", HeadSHA: "def456", BaseRef: "origin/main"},
	}); err != nil {
		t.Fatalf("Complete(second RunWaiting): %v", err)
	}
	if _, err := e.Store.ApproveGate(t.Context(), ticket.ID, "alice", "ship", "implement"); err != nil {
		t.Fatalf("second ApproveGate: %v", err)
	}
	req3 := assignRun(t, e)
	wantRemaining2 := (25 * time.Minute).Milliseconds()
	if req3.TimeoutMillis != wantRemaining2 {
		t.Fatalf("req3.TimeoutMillis = %d, want %d", req3.TimeoutMillis, wantRemaining2)
	}
}

func TestPostGateRunSucceededWithQueuedInputGetsFullTimeout(t *testing.T) {
	t.Run("preset timeout", func(t *testing.T) {
		e := newEngine(t)
		e.Factory = &factory.Factory{Presets: map[string]factory.Preset{
			"default": {
				Name:    "default",
				Timeout: 60 * time.Minute,
				Steps: []runner.Step{
					{Name: "checkout", Run: "checkout.sh"},
					{Name: "spec", Run: "spec.sh"},
					{Name: "approve-spec", Gate: &runner.Gate{Message: "Build this spec?"}},
					{Name: "implement", Run: "implement.sh"},
				},
			},
		}}
		e.FindPR = func(context.Context, string, string) (*PR, error) {
			return &PR{Number: 7}, nil
		}
		now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
		e.now = func() time.Time { return now }
		e.Store.SetClock(func() time.Time { return now })

		ticket := newTicket(t, e, "api")

		// Run 1 runs for 45 minutes and pauses at approve-spec -> 15m remaining.
		req1 := assignRun(t, e)
		if req1.TimeoutMillis != (60 * time.Minute).Milliseconds() {
			t.Fatalf("req1.TimeoutMillis = %d, want %d", req1.TimeoutMillis, (60 * time.Minute).Milliseconds())
		}
		now = now.Add(45 * time.Minute)
		if err := e.Complete(t.Context(), req1.RunID, protocol.Completion{
			State:      tickets.RunWaiting,
			GateStep:   "approve-spec",
			Checkpoint: &protocol.Checkpoint{FailedStep: "approve-spec", HeadSHA: "abc123", BaseRef: "origin/main"},
		}); err != nil {
			t.Fatalf("Complete(RunWaiting): %v", err)
		}

		// Approve gate -> Run 2 resumes at implement with 15m remaining budget.
		if _, err := e.Store.ApproveGate(t.Context(), ticket.ID, "alice", "ship it", "implement"); err != nil {
			t.Fatalf("ApproveGate: %v", err)
		}
		req2 := assignRun(t, e)
		wantRemaining := (15 * time.Minute).Milliseconds()
		if req2.TimeoutMillis != wantRemaining {
			t.Fatalf("req2.TimeoutMillis = %d, want %d", req2.TimeoutMillis, wantRemaining)
		}
		if req2.ResumeFromStep != "implement" {
			t.Fatalf("req2.ResumeFromStep = %q, want %q", req2.ResumeFromStep, "implement")
		}

		// Review feedback arrives while Run 2 is executing, and Run 2 succeeds with an open PR.
		if _, added, err := e.Store.AddInput(t.Context(), ticket.ID, tickets.Input{
			Kind:      tickets.EntryReview,
			Author:    "bob",
			Body:      "Please add a regression test",
			SourceKey: "review:post-gate-followup",
		}); err != nil || !added {
			t.Fatalf("AddInput = (added=%v, err=%v)", added, err)
		}
		now = now.Add(5 * time.Minute)
		if err := e.Complete(t.Context(), req2.RunID, succeed(protocol.OutcomePRReady, "Opened PR #7.")); err != nil {
			t.Fatalf("Complete(RunSucceeded): %v", err)
		}

		got, err := e.Store.Ticket(t.Context(), ticket.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != tickets.StateWorking {
			t.Fatalf("state = %q, want %q", got.State, tickets.StateWorking)
		}
		if got.RemainingTimeoutMillis != nil {
			t.Fatalf("RemainingTimeoutMillis = %d, want nil", *got.RemainingTimeoutMillis)
		}
		if got.Gate == nil || got.Gate.Decision != tickets.GateDecisionApproved || got.Gate.DecidedBy != "alice" || got.Gate.Reason != "ship it" {
			t.Fatalf("gate history = %+v, want preserved approval", got.Gate)
		}

		// Run 3 is a brand-new full follow-up run and receives the full 60m preset timeout.
		req3 := assignRun(t, e)
		wantFull := (60 * time.Minute).Milliseconds()
		if req3.TimeoutMillis != wantFull {
			t.Fatalf("req3.TimeoutMillis = %d, want full preset timeout %d", req3.TimeoutMillis, wantFull)
		}
		if req3.ResumeFromStep != "" || req3.Checkpoint != nil {
			t.Fatalf("req3 resume = (%q, %+v), want empty", req3.ResumeFromStep, req3.Checkpoint)
		}

		// If Run 3 pauses at a gate after 20m, remaining budget is computed from full 60m (40m), not stale 15m.
		now = now.Add(20 * time.Minute)
		if err := e.Complete(t.Context(), req3.RunID, protocol.Completion{
			State:      tickets.RunWaiting,
			GateStep:   "approve-spec",
			Checkpoint: &protocol.Checkpoint{FailedStep: "approve-spec", HeadSHA: "def456", BaseRef: "origin/main"},
		}); err != nil {
			t.Fatalf("Complete(Run 3 RunWaiting): %v", err)
		}
		paused3, err := e.Store.Ticket(t.Context(), ticket.ID)
		if err != nil {
			t.Fatal(err)
		}
		wantAfterRun3 := (40 * time.Minute).Milliseconds()
		if paused3.RemainingTimeoutMillis == nil || *paused3.RemainingTimeoutMillis != wantAfterRun3 {
			t.Fatalf("paused3.RemainingTimeoutMillis = %v, want %d", paused3.RemainingTimeoutMillis, wantAfterRun3)
		}
	})

	t.Run("control-plane default timeout", func(t *testing.T) {
		e := newEngine(t)
		e.RunTimeout = 40 * time.Minute
		e.Factory = &factory.Factory{Presets: map[string]factory.Preset{
			"default": {
				Name: "default",
				Steps: []runner.Step{
					{Name: "checkout", Run: "checkout.sh"},
					{Name: "approve-spec", Gate: &runner.Gate{Message: "Build?"}},
					{Name: "implement", Run: "implement.sh"},
				},
			},
		}}
		e.FindPR = func(context.Context, string, string) (*PR, error) {
			return &PR{Number: 9}, nil
		}
		now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
		e.now = func() time.Time { return now }
		e.Store.SetClock(func() time.Time { return now })

		ticket := newTicket(t, e, "api")
		req1 := assignRun(t, e)
		now = now.Add(30 * time.Minute)
		if err := e.Complete(t.Context(), req1.RunID, protocol.Completion{
			State:      tickets.RunWaiting,
			GateStep:   "approve-spec",
			Checkpoint: &protocol.Checkpoint{FailedStep: "approve-spec", HeadSHA: "abc123"},
		}); err != nil {
			t.Fatalf("Complete(RunWaiting): %v", err)
		}
		if _, err := e.Store.ApproveGate(t.Context(), ticket.ID, "alice", "", "implement"); err != nil {
			t.Fatalf("ApproveGate: %v", err)
		}
		req2 := assignRun(t, e)
		if req2.TimeoutMillis != (10 * time.Minute).Milliseconds() {
			t.Fatalf("req2.TimeoutMillis = %d, want %d", req2.TimeoutMillis, (10 * time.Minute).Milliseconds())
		}
		if _, added, err := e.Store.AddInput(t.Context(), ticket.ID, tickets.Input{
			Kind:      tickets.EntryComment,
			Author:    "bob",
			Body:      "Follow up",
			SourceKey: "comment:default-timeout",
		}); err != nil || !added {
			t.Fatalf("AddInput = (added=%v, err=%v)", added, err)
		}
		if err := e.Complete(t.Context(), req2.RunID, succeed(protocol.OutcomePRReady, "Opened PR #9.")); err != nil {
			t.Fatalf("Complete(RunSucceeded): %v", err)
		}

		req3 := assignRun(t, e)
		wantDefault := (40 * time.Minute).Milliseconds()
		if req3.TimeoutMillis != wantDefault {
			t.Fatalf("req3.TimeoutMillis = %d, want default timeout %d", req3.TimeoutMillis, wantDefault)
		}
		if req3.ResumeFromStep != "" {
			t.Fatalf("req3.ResumeFromStep = %q, want empty", req3.ResumeFromStep)
		}
	})

	t.Run("interrupted post-gate run preserves remaining timeout", func(t *testing.T) {
		e := newEngine(t)
		e.Factory = &factory.Factory{Presets: map[string]factory.Preset{
			"default": {
				Name:    "default",
				Timeout: 60 * time.Minute,
				Steps: []runner.Step{
					{Name: "checkout", Run: "checkout.sh"},
					{Name: "approve-spec", Gate: &runner.Gate{Message: "Build?"}},
					{Name: "implement", Run: "implement.sh"},
				},
			},
		}}
		now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
		e.now = func() time.Time { return now }
		e.Store.SetClock(func() time.Time { return now })

		ticket := newTicket(t, e, "api")
		req1 := assignRun(t, e)
		now = now.Add(45 * time.Minute)
		if err := e.Complete(t.Context(), req1.RunID, protocol.Completion{
			State:      tickets.RunWaiting,
			GateStep:   "approve-spec",
			Checkpoint: &protocol.Checkpoint{FailedStep: "approve-spec", HeadSHA: "abc123"},
		}); err != nil {
			t.Fatalf("Complete(RunWaiting): %v", err)
		}
		if _, err := e.Store.ApproveGate(t.Context(), ticket.ID, "alice", "", "implement"); err != nil {
			t.Fatalf("ApproveGate: %v", err)
		}

		wantRemaining := (15 * time.Minute).Milliseconds()
		req2 := assignRun(t, e)
		if req2.TimeoutMillis != wantRemaining || req2.ResumeFromStep != "implement" {
			t.Fatalf("req2 = (timeout=%d, resume=%q), want (%d, implement)", req2.TimeoutMillis, req2.ResumeFromStep, wantRemaining)
		}

		// Runner shutdown reports RunCancelled on a working ticket -> RunInterrupted.
		if err := e.Complete(t.Context(), req2.RunID, protocol.Completion{State: tickets.RunCancelled}); err != nil {
			t.Fatalf("Complete(RunCancelled): %v", err)
		}
		req3 := assignRun(t, e)
		if req3.TimeoutMillis != wantRemaining || req3.ResumeFromStep != "implement" || req3.Checkpoint == nil || req3.Checkpoint.HeadSHA != "abc123" {
			t.Fatalf("req3 after runner shutdown = (timeout=%d, resume=%q, cp=%+v), want (%d, implement, abc123)", req3.TimeoutMillis, req3.ResumeFromStep, req3.Checkpoint, wantRemaining)
		}

		// Lease expiry marks Run 3 as RunInterrupted -> replacement Run 4 still keeps remaining budget.
		now = now.Add(LeaseDuration + time.Second)
		req4 := assignRun(t, e)
		if req4.TimeoutMillis != wantRemaining || req4.ResumeFromStep != "implement" || req4.Checkpoint == nil || req4.Checkpoint.HeadSHA != "abc123" {
			t.Fatalf("req4 after lease expiry = (timeout=%d, resume=%q, cp=%+v), want (%d, implement, abc123)", req4.TimeoutMillis, req4.ResumeFromStep, req4.Checkpoint, wantRemaining)
		}
	})
}

func TestAssignFailsRunWhenRemainingTimeoutBudgetExhausted(t *testing.T) {
	e := newEngine(t)
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	e.Store.SetClock(func() time.Time { return now })

	ticket := newTicket(t, e, "api")
	req1 := assignRun(t, e)

	// Run consumes entire 1h budget before pausing at gate.
	now = now.Add(65 * time.Minute)
	if err := e.Complete(t.Context(), req1.RunID, protocol.Completion{
		State:      tickets.RunWaiting,
		Checkpoint: &protocol.Checkpoint{FailedStep: "approve", HeadSHA: "abc123"},
	}); err != nil {
		t.Fatalf("Complete(RunWaiting): %v", err)
	}
	paused, err := e.Store.Ticket(t.Context(), ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	if paused.RemainingTimeoutMillis == nil || *paused.RemainingTimeoutMillis != 0 {
		t.Fatalf("RemainingTimeoutMillis = %v, want 0", paused.RemainingTimeoutMillis)
	}

	if _, err := e.Store.ApproveGate(t.Context(), ticket.ID, "alice", "", "work"); err != nil {
		t.Fatalf("ApproveGate: %v", err)
	}
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Assign must fail the run rather than returning a 0ms RunRequest.
	req2, err := e.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || req2 != nil {
		t.Fatalf("Assign with exhausted budget = (%+v, %v), want (nil, nil)", req2, err)
	}
	if got := state(t, e, ticket.ID); got != tickets.StateFailed {
		t.Fatalf("state = %q, want %q", got, tickets.StateFailed)
	}
	if msg := lastMessage(t, e, ticket.ID); msg == "" {
		t.Fatal("expected failure message when budget exhausted")
	}
}

func TestCompleteGatePopulatesMetadataAndFreesRunner(t *testing.T) {
	e := newEngine(t)
	e.Factory = &factory.Factory{Presets: map[string]factory.Preset{
		"default": {
			Name:    "default",
			Timeout: time.Hour,
			Steps: []runner.Step{
				{Name: "checkout", Run: "checkout.sh"},
				{Name: "spec", Run: "spec.sh"},
				{
					Name: "approve-spec",
					Gate: &runner.Gate{
						Message:       "Build this spec?",
						TimeoutMillis: (24 * time.Hour).Milliseconds(),
						Details:       "spec.md",
					},
				},
				{Name: "implement", Run: "implement.sh"},
			},
		},
	}}
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	e.Store.SetClock(func() time.Time { return now })

	ticket := newTicket(t, e, "api")
	req := assignRun(t, e)

	now = now.Add(10 * time.Minute)
	if err := e.Complete(t.Context(), req.RunID, protocol.Completion{
		State:       tickets.RunWaiting,
		GateStep:    "approve-spec",
		GateDetails: "# Spec\nBuild it.",
		Checkpoint: &protocol.Checkpoint{
			FailedStep:   "approve-spec",
			HeadSHA:      "2222222222222222222222222222222222222222",
			BaseRef:      "origin/HEAD",
			BaseSHA:      "1111111111111111111111111111111111111111",
			ControlFiles: map[string]string{"spec.md": "# Spec\nBuild it.\n"},
		},
		Stages: []protocol.StageResult{
			{Name: "checkout", Kind: "step", State: tickets.RunSucceeded},
			{Name: "spec", Kind: "step", State: tickets.RunSucceeded},
			{Name: "approve-spec", Kind: "gate", State: protocol.StageWaiting},
			{Name: "implement", Kind: "step", State: protocol.StageSkipped},
		},
	}); err != nil {
		t.Fatalf("Complete(RunWaiting): %v", err)
	}

	// Runner slot is immediately free: no active run remains and Tick does not re-queue.
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	next, err := e.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || next != nil {
		t.Fatalf("Assign while waiting = (%+v, %v), want nil", next, err)
	}

	got, err := e.Store.Ticket(t.Context(), ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != tickets.StateWaiting || got.Gate == nil {
		t.Fatalf("ticket = %+v", got)
	}
	if got.Gate.Step != "approve-spec" || got.Gate.Message != "Build this spec?" || got.Gate.Details != "# Spec\nBuild it." {
		t.Fatalf("gate = %+v", got.Gate)
	}
	if got.Gate.WaitingSince == nil || !got.Gate.WaitingSince.Equal(now) {
		t.Fatalf("WaitingSince = %v, want %v", got.Gate.WaitingSince, now)
	}
	wantTimeoutAt := now.Add(24 * time.Hour)
	if got.Gate.TimeoutAt == nil || !got.Gate.TimeoutAt.Equal(wantTimeoutAt) {
		t.Fatalf("TimeoutAt = %v, want %v", got.Gate.TimeoutAt, wantTimeoutAt)
	}
	if got.RemainingTimeoutMillis == nil || *got.RemainingTimeoutMillis != (50*time.Minute).Milliseconds() {
		t.Fatalf("RemainingTimeoutMillis = %v, want 50m", got.RemainingTimeoutMillis)
	}
}

func TestAutomationGateRequiresTimeout(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)

	t.Run("automation without gate timeout ends the run and retries it", func(t *testing.T) {
		e := newEngine(t)
		e.Factory = &factory.Factory{Presets: map[string]factory.Preset{
			"deploy": {
				Name:    "deploy",
				Timeout: time.Hour,
				Steps: []runner.Step{
					{Name: "checkout", Run: "checkout.sh"},
					{Name: "staging", Run: "deploy.sh staging"},
					{Name: "approve-prod", Gate: &runner.Gate{Message: "Promote?"}},
					{Name: "prod", Run: "deploy.sh prod"},
				},
			},
		}}
		e.now = func() time.Time { return now }
		e.Store.SetClock(func() time.Time { return now })

		tk, _, err := e.Store.CreateTicket(t.Context(), tickets.NewTicket{
			Source:    "schedule:nightly-deploy",
			Repo:      "owner/repo",
			Title:     "Nightly deploy",
			Body:      "Deploy nightly",
			Agent:     "deploy",
			CreatedBy: "automation",
			SourceKey: "sched:nightly:1",
		})
		if err != nil {
			t.Fatal(err)
		}
		req := assignRun(t, e)
		if err := e.Complete(t.Context(), req.RunID, protocol.Completion{
			State:      tickets.RunWaiting,
			GateStep:   "approve-prod",
			Checkpoint: &protocol.Checkpoint{FailedStep: "approve-prod", HeadSHA: "abc123"},
		}); err != nil {
			t.Fatalf("Complete: %v", err)
		}

		got, err := e.Store.Ticket(t.Context(), tk.ID)
		if err != nil {
			t.Fatal(err)
		}
		// An automated job cannot wait at a gate, so the run ends failed, and a
		// run with no result is retried like any other accident.
		if got.State != tickets.StateWorking {
			t.Fatalf("state = %q, want %q", got.State, tickets.StateWorking)
		}
		if got.RetryAfter == nil || !got.RetryAfter.Equal(now.Add(30*time.Second)) {
			t.Fatalf("retry_after = %v, want %v", got.RetryAfter, now.Add(30*time.Second))
		}
		msg := lastMessage(t, e, tk.ID)
		if !strings.Contains(msg, `gate "approve-prod" has no timeout and cannot pause an automated job`) {
			t.Fatalf("message = %q, want it to name the gate with no timeout", msg)
		}
		runs, err := e.Store.Runs(t.Context(), tk.ID)
		if err != nil || len(runs) != 1 || runs[0].Status != tickets.RunFailed || runs[0].FailedStep != "approve-prod" {
			t.Fatalf("runs = %+v, err = %v", runs, err)
		}
	})

	t.Run("automation without gate timeout stops at the attempt cap", func(t *testing.T) {
		attemptsNow := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
		e := newEngine(t)
		e.Factory = &factory.Factory{Presets: map[string]factory.Preset{
			"deploy": {
				Name:    "deploy",
				Timeout: time.Hour,
				Steps: []runner.Step{
					{Name: "checkout", Run: "checkout.sh"},
					{Name: "approve-prod", Gate: &runner.Gate{Message: "Promote?"}},
					{Name: "prod", Run: "deploy.sh prod"},
				},
			},
		}}
		e.now = func() time.Time { return attemptsNow }
		e.Store.SetClock(func() time.Time { return attemptsNow })

		tk, _, err := e.Store.CreateTicket(t.Context(), tickets.NewTicket{
			Source:    "schedule:nightly-deploy-cap",
			Repo:      "owner/repo",
			Title:     "Nightly deploy",
			Body:      "Deploy nightly",
			Agent:     "deploy",
			CreatedBy: "automation",
			SourceKey: "sched:nightly:cap",
		})
		if err != nil {
			t.Fatal(err)
		}
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			req := assignRun(t, e)
			if err := e.Complete(t.Context(), req.RunID, protocol.Completion{
				State:      tickets.RunWaiting,
				GateStep:   "approve-prod",
				Checkpoint: &protocol.Checkpoint{FailedStep: "approve-prod", HeadSHA: "abc123"},
			}); err != nil {
				t.Fatalf("attempt %d: %v", attempt, err)
			}
			if attempt < maxAttempts && state(t, e, tk.ID) != tickets.StateWorking {
				t.Fatalf("attempt %d: state = %q, want working", attempt, state(t, e, tk.ID))
			}
			attemptsNow = attemptsNow.Add(time.Minute)
		}
		got, err := e.Store.Ticket(t.Context(), tk.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != tickets.StateFailed {
			t.Fatalf("state after %d attempts = %q, want failed", maxAttempts, got.State)
		}
		if msg := lastMessage(t, e, tk.ID); !strings.Contains(msg, fmt.Sprintf("%d attempts", maxAttempts)) || !strings.Contains(msg, "approve-prod") {
			t.Fatalf("message = %q, want it to name the attempts and the gate step", msg)
		}
		if runs, err := e.Store.Runs(t.Context(), tk.ID); err != nil || len(runs) != maxAttempts {
			t.Fatalf("runs = %+v, err = %v, want %d", runs, err, maxAttempts)
		}
	})

	t.Run("automation with gate timeout waits cleanly", func(t *testing.T) {
		e := newEngine(t)
		e.Factory = &factory.Factory{Presets: map[string]factory.Preset{
			"deploy": {
				Name:    "deploy",
				Timeout: time.Hour,
				Steps: []runner.Step{
					{Name: "checkout", Run: "checkout.sh"},
					{Name: "staging", Run: "deploy.sh staging"},
					{
						Name: "approve-prod",
						Gate: &runner.Gate{
							Message:       "Promote?",
							TimeoutMillis: (24 * time.Hour).Milliseconds(),
							Details:       "smoke.md",
						},
					},
					{Name: "prod", Run: "deploy.sh prod"},
				},
			},
		}}
		e.now = func() time.Time { return now }
		e.Store.SetClock(func() time.Time { return now })

		tk, _, err := e.Store.CreateTicket(t.Context(), tickets.NewTicket{
			Source:    "schedule:nightly-deploy",
			Repo:      "owner/repo",
			Title:     "Nightly deploy",
			Body:      "Deploy nightly",
			Agent:     "deploy",
			CreatedBy: "automation",
			SourceKey: "sched:nightly:2",
		})
		if err != nil {
			t.Fatal(err)
		}
		req := assignRun(t, e)
		if err := e.Complete(t.Context(), req.RunID, protocol.Completion{
			State:       tickets.RunWaiting,
			GateStep:    "approve-prod",
			GateDetails: "smoke passed",
			Checkpoint:  &protocol.Checkpoint{FailedStep: "approve-prod", HeadSHA: "abc123"},
		}); err != nil {
			t.Fatalf("Complete: %v", err)
		}

		got, err := e.Store.Ticket(t.Context(), tk.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != tickets.StateWaiting || got.Gate == nil {
			t.Fatalf("ticket = %+v", got)
		}
		if got.Gate.Step != "approve-prod" || got.Gate.Message != "Promote?" || got.Gate.Details != "smoke passed" {
			t.Fatalf("gate = %+v", got.Gate)
		}
		if got.Gate.TimeoutAt == nil || !got.Gate.TimeoutAt.Equal(now.Add(24*time.Hour)) {
			t.Fatalf("TimeoutAt = %v, want %v", got.Gate.TimeoutAt, now.Add(24*time.Hour))
		}
	})
}

func TestGateSurvivesStoreReopenAndResumesOnDifferentRunner(t *testing.T) {
	// Set up a real bare git repository for end-to-end checkpoint capture and resume.
	bare := filepath.Join(t.TempDir(), "remote.git")
	seed := t.TempDir()
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + t.TempDir(),
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=tester",
			"GIT_AUTHOR_EMAIL=tester@example.test",
			"GIT_COMMITTER_NAME=tester",
			"GIT_COMMITTER_EMAIL=tester@example.test",
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit(filepath.Dir(bare), "init", "--bare", "--initial-branch=main", bare)
	runGit(seed, "init", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(seed, "add", "README.md")
	runGit(seed, "commit", "-m", "Initial")
	runGit(seed, "remote", "add", "origin", bare)
	runGit(seed, "push", "-u", "origin", "main")

	checkout := `git clone --quiet '` + bare + `' . && (git switch "$MACHINIST_BRANCH" 2>/dev/null || git switch -c "$MACHINIST_BRANCH")`
	fac := &factory.Factory{Presets: map[string]factory.Preset{
		"feature": {
			Name:    "feature",
			Timeout: time.Hour,
			Steps: []runner.Step{
				{Name: "checkout", Run: checkout},
				{Name: "spec", Run: `
echo "from runner-a" > work.txt
git add work.txt
git commit -m "Draft spec work"
printf '# Approved Spec\nShip feature.\n' > "$MACHINIST_DIR/spec.md"
`},
				{
					Name: "approve-spec",
					Gate: &runner.Gate{
						Message:       "Build this spec?",
						TimeoutMillis: (72 * time.Hour).Milliseconds(),
						Details:       "spec.md",
					},
				},
				{Name: "implement", Run: `
grep -q "from runner-a" work.txt
grep -q "Ship feature." "$MACHINIST_DIR/spec.md"
printf 'Finished on runner-b.\n' > "$MACHINIST_DIR/result.md"
`},
			},
		},
	}}

	dbPath := filepath.Join(t.TempDir(), "machinist.db")
	store1, err := tickets.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	store1.SetClock(func() time.Time { return now })
	e1 := New(Options{Store: store1, Factory: fac, RunTimeout: time.Hour, Handle: "bot"})
	e1.now = func() time.Time { return now }

	tk, _, err := store1.CreateTicket(t.Context(), tickets.NewTicket{
		Source:    "api",
		Repo:      "owner/repo",
		Title:     "Add feature",
		Body:      "Build it",
		Agent:     "feature",
		CreatedBy: "alice",
		SourceKey: "api:reopen:1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e1.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Runner A claims and executes up to the gate.
	req1, err := e1.Assign(t.Context(), "runner-a", []string{protocol.StepsHarness}, nil, false)
	if err != nil || req1 == nil {
		t.Fatalf("Assign(runner-a) = (%+v, %v)", req1, err)
	}
	wsA, err := runner.PrepareWorkspace(runner.WorkspaceOptions{
		Request:     *req1,
		Root:        t.TempDir(),
		GitHubToken: "tok",
		Environment: []string{"PATH=" + os.Getenv("PATH")},
		Home:        t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	resA := runner.RunSteps(t.Context(), *req1, wsA, t.TempDir())
	if resA.State != runner.StateWaiting || resA.GateStep != "approve-spec" || resA.Checkpoint == nil {
		t.Fatalf("resA = %+v", resA)
	}
	now = now.Add(5 * time.Minute)
	if err := e1.Complete(t.Context(), req1.RunID, protocol.Completion{
		State:       string(resA.State),
		GateStep:    resA.GateStep,
		GateDetails: resA.GateDetails,
		Checkpoint:  resA.Checkpoint,
		Stages:      resA.Stages,
	}); err != nil {
		t.Fatalf("e1.Complete: %v", err)
	}

	// Close the store completely (simulating control-plane restart).
	if err := store1.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen the store and construct a fresh Engine instance.
	store2, err := tickets.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store2.Close() })
	now = now.Add(2 * time.Hour)
	store2.SetClock(func() time.Time { return now })
	e2 := New(Options{Store: store2, Factory: fac, RunTimeout: time.Hour, Handle: "bot"})
	e2.now = func() time.Time { return now }

	reloaded, err := store2.Ticket(t.Context(), tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.State != tickets.StateWaiting || reloaded.Gate == nil || reloaded.Gate.Step != "approve-spec" || reloaded.Gate.Message != "Build this spec?" || !strings.Contains(reloaded.Gate.Details, "Ship feature.") {
		t.Fatalf("reloaded ticket = %+v", reloaded)
	}

	// Approve the gate and let Runner B (a different runner with a fresh workspace) resume.
	if _, err := store2.ApproveGate(t.Context(), tk.ID, "alice", "looks great", "implement"); err != nil {
		t.Fatalf("ApproveGate: %v", err)
	}
	if err := e2.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	req2, err := e2.Assign(t.Context(), "runner-b", []string{protocol.StepsHarness}, nil, false)
	if err != nil || req2 == nil {
		t.Fatalf("Assign(runner-b) = (%+v, %v)", req2, err)
	}
	if req2.ResumeFromStep != "implement" || req2.Checkpoint == nil || req2.Checkpoint.BaseSHA == "" {
		t.Fatalf("req2 resume metadata = (%q, %+v)", req2.ResumeFromStep, req2.Checkpoint)
	}

	wsB, err := runner.PrepareWorkspace(runner.WorkspaceOptions{
		Request:     *req2,
		Root:        t.TempDir(),
		GitHubToken: "tok",
		Environment: []string{"PATH=" + os.Getenv("PATH")},
		Home:        t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	resB := runner.RunSteps(t.Context(), *req2, wsB, t.TempDir())
	if resB.State != runner.StateSucceeded || resB.Report == nil || resB.Report.Summary != "Finished on runner-b." {
		t.Fatalf("resB = %+v", resB)
	}
	if err := e2.Complete(t.Context(), req2.RunID, protocol.Completion{
		State:  string(resB.State),
		Report: resB.Report,
		Stages: resB.Stages,
	}); err != nil {
		t.Fatalf("e2.Complete: %v", err)
	}

	final, err := store2.Ticket(t.Context(), tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The resumed run produced no pull request, so the job fails instead of
	// ending done; the gate resume itself is what this test proves.
	if final.State != tickets.StateFailed {
		t.Fatalf("final.State = %q, want %q", final.State, tickets.StateFailed)
	}
}

type failFirstContext struct {
	context.Context
	mu      sync.Mutex
	failed  bool
	inFault bool
	err     error
}

var closedContextChan = func() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()

func (c *failFirstContext) Done() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.failed {
		c.failed = true
		c.inFault = true
		return closedContextChan
	}
	c.inFault = false
	return c.Context.Done()
}

func (c *failFirstContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inFault {
		return c.err
	}
	return c.Context.Err()
}

func TestCompleteWaitingReturnsStoreErrors(t *testing.T) {
	t.Run("missing run returns ErrNotFound", func(t *testing.T) {
		e := newEngine(t)
		err := e.Complete(t.Context(), "run_missing", protocol.Completion{
			State:    tickets.RunWaiting,
			GateStep: "approve-spec",
		})
		if !errors.Is(err, tickets.ErrNotFound) {
			t.Fatalf("Complete(missing) = %v, want %v", err, tickets.ErrNotFound)
		}
	})

	t.Run("transient store error fails closed without parking automated job", func(t *testing.T) {
		e := newEngine(t)
		e.Factory = &factory.Factory{Presets: map[string]factory.Preset{
			"deploy": {
				Name:    "deploy",
				Timeout: time.Hour,
				Steps: []runner.Step{
					{Name: "checkout", Run: "checkout.sh"},
					{Name: "staging", Run: "deploy.sh staging"},
					{Name: "approve-prod", Gate: &runner.Gate{Message: "Promote?"}},
					{Name: "prod", Run: "deploy.sh prod"},
				},
			},
		}}
		tk, _, err := e.Store.CreateTicket(t.Context(), tickets.NewTicket{
			Source:    "schedule:nightly-deploy",
			Repo:      "owner/repo",
			Title:     "Nightly deploy",
			Body:      "Deploy nightly",
			Agent:     "deploy",
			CreatedBy: "automation",
			SourceKey: "sched:nightly:transient",
		})
		if err != nil {
			t.Fatal(err)
		}
		req := assignRun(t, e)

		transientErr := context.DeadlineExceeded
		ctx := &failFirstContext{Context: t.Context(), err: transientErr}
		err = e.Complete(ctx, req.RunID, protocol.Completion{
			State:      tickets.RunWaiting,
			GateStep:   "approve-prod",
			Checkpoint: &protocol.Checkpoint{FailedStep: "approve-prod", HeadSHA: "abc123"},
		})
		if !errors.Is(err, transientErr) {
			t.Fatalf("Complete(transient error) = %v, want %v", err, transientErr)
		}

		// Ticket must remain working and run must remain running so the runner can retry.
		got, err := e.Store.Ticket(t.Context(), tk.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != tickets.StateWorking {
			t.Fatalf("state after transient error = %q, want %q", got.State, tickets.StateWorking)
		}
		run, err := e.Store.Run(t.Context(), req.RunID)
		if err != nil {
			t.Fatal(err)
		}
		if run.Status != tickets.RunRunning {
			t.Fatalf("run.Status = %q, want %q", run.Status, tickets.RunRunning)
		}

		// Retrying once the transient error clears enforces the automation rule cleanly.
		if err := e.Complete(t.Context(), req.RunID, protocol.Completion{
			State:      tickets.RunWaiting,
			GateStep:   "approve-prod",
			Checkpoint: &protocol.Checkpoint{FailedStep: "approve-prod", HeadSHA: "abc123"},
		}); err != nil {
			t.Fatalf("Complete retry: %v", err)
		}
		if got := state(t, e, tk.ID); got != tickets.StateWorking {
			t.Fatalf("state after retry = %q, want %q", got, tickets.StateWorking)
		}
		if retry, err := e.Store.Ticket(t.Context(), tk.ID); err != nil || retry.RetryAfter == nil {
			t.Fatalf("retry_after = %v, err = %v; a report-less run schedules a retry", retry.RetryAfter, err)
		}
	})
}

func loopGatePreset() *factory.Factory {
	return &factory.Factory{Presets: map[string]factory.Preset{
		"default": {
			Name:    "default",
			Timeout: time.Hour,
			Steps: []runner.Step{
				{Name: "checkout", Run: "checkout.sh"},
				{Name: "rev", Loop: &runner.LoopSpec{
					MaxIterations: 3,
					BreakWhen:     runner.LoopBreak{File: "review.json", Key: "verdict", Value: "accepted"},
					OnExhaust:     runner.LoopExhaustFail,
					Steps: []runner.Step{
						{Name: "work", Run: "work.sh"},
						{Name: "approve", Gate: &runner.Gate{Message: "Ship this round?", TimeoutMillis: (24 * time.Hour).Milliseconds()}},
					},
				}},
				{Name: "publish", Run: "publish.sh"},
			},
		},
	}}
}

func TestCompleteRunWaitingAtGateInsideLoopResolvesGateByStepPath(t *testing.T) {
	e := newEngine(t)
	e.Factory = loopGatePreset()
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	e.Store.SetClock(func() time.Time { return now })

	ticket := newTicket(t, e, "api")
	req := assignRun(t, e)

	if err := e.Complete(t.Context(), req.RunID, protocol.Completion{
		State:    tickets.RunWaiting,
		GateStep: "rev#1:approve",
		Checkpoint: &protocol.Checkpoint{
			FailedStep: "rev#1:approve",
			HeadSHA:    "2222222222222222222222222222222222222222",
			BaseRef:    "origin/HEAD",
			BaseSHA:    "1111111111111111111111111111111111111111",
		},
		Stages: []protocol.StageResult{
			{Name: "checkout", Kind: "step", State: tickets.RunSucceeded},
			{Name: "rev#1:work", Kind: "step", State: tickets.RunSucceeded},
			{Name: "rev#1:approve", Kind: "gate", State: protocol.StageWaiting},
		},
	}); err != nil {
		t.Fatalf("Complete(RunWaiting): %v", err)
	}

	got, err := e.Store.Ticket(t.Context(), ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != tickets.StateWaiting || got.Gate == nil {
		t.Fatalf("ticket = %+v", got)
	}
	// The gate metadata comes from the loop's child gate, found by step path.
	if got.Gate.Step != "rev#1:approve" || got.Gate.Message != "Ship this round?" {
		t.Fatalf("gate = %+v", got.Gate)
	}
	if got.Gate.TimeoutAt == nil || !got.Gate.TimeoutAt.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("TimeoutAt = %v, want %v", got.Gate.TimeoutAt, now.Add(24*time.Hour))
	}
}

func TestResolveTriggersAllowsTriggerInsideLoopByStepPath(t *testing.T) {
	e := newEngine(t)
	fac := &factory.Factory{Presets: map[string]factory.Preset{
		"default": {
			Name: "default",
			Steps: []runner.Step{
				{Name: "checkout", Run: "true"},
				{Name: "rev", Loop: &runner.LoopSpec{
					MaxIterations: 2,
					Steps: []runner.Step{
						{Name: "notify", Trigger: &runner.Trigger{Preset: "deploy"}},
						{Name: "approve", Gate: &runner.Gate{Message: "Go?"}},
					},
				}},
				{Name: "publish", Run: "true"},
			},
		},
		"deploy": {Name: "deploy", Steps: []runner.Step{{Name: "ship", Run: "true"}}},
	}}
	parent := tickets.Ticket{ID: "t_1", Agent: "default", Title: "Loop triggers", Repo: "owner/repo"}
	run := tickets.Run{ID: "run_1"}

	pending := e.resolveTriggers(t.Context(), fac, parent, run, tickets.RunSucceeded, "", []protocol.TriggerRequest{
		{Step: "rev#1:notify", Preset: "deploy"},
		{Step: "rev#2:notify", Preset: "deploy"},
		{Step: "rev#3:notify", Preset: "deploy"}, // beyond max iterations: unauthorized
	})
	if len(pending) != 2 {
		t.Fatalf("pending = %+v, want the two in-range iteration triggers", pending)
	}
	if pending[0].Preset != "deploy" || pending[0].ParentTicketID != "t_1" {
		t.Fatalf("pending = %+v", pending[0])
	}
}
