package engine

import (
	"errors"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

// A retried run resumes from the step that failed, exactly like a person's
// rerun from a checkpoint, and the step path of a loop step is the resume point.
func TestRetryResumesFromTheFailedStep(t *testing.T) {
	e := newEngine(t)
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	e.Store.SetClock(func() time.Time { return now })
	ticket := newTicket(t, e, "api:retry-resume")
	first := assignRun(t, e)
	checkpoint := &protocol.Checkpoint{
		FailedStep:   "rev#1:finish",
		HeadSHA:      "deadbeef",
		Patch:        []byte("From abc\nSubject: [PATCH] Fix\n"),
		ControlFiles: map[string]string{"assumptions.md": "Small change.\n"},
	}
	if err := e.Complete(t.Context(), first.RunID, protocol.Completion{
		State:      tickets.RunFailed,
		Error:      "loop step finish: exit 1",
		FailedStep: "rev#1:finish",
		Checkpoint: checkpoint,
	}); err != nil {
		t.Fatal(err)
	}

	if got := state(t, e, ticket.ID); got != tickets.StateWorking {
		t.Fatalf("state after the failed run = %q, want working", got)
	}
	if request, err := e.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false); err != nil || request != nil {
		t.Fatalf("a run was queued before the retry deadline: %+v, err = %v", request, err)
	}

	now = now.Add(30 * time.Second)
	retry := assignRun(t, e)
	if retry.ResumeFromStep != "rev#1:finish" || retry.Checkpoint == nil {
		t.Fatalf("retry run = %+v, want it to resume from rev#1:finish with the checkpoint", retry)
	}
	if retry.Checkpoint.HeadSHA != "deadbeef" || string(retry.Checkpoint.Patch) != string(checkpoint.Patch) || retry.Checkpoint.ControlFiles["assumptions.md"] != "Small change.\n" {
		t.Fatalf("checkpoint = %+v, want the one the failed run saved", retry.Checkpoint)
	}
}

func TestEngineCheckpointAssignAndFullRerun(t *testing.T) {
	e := newEngine(t)
	ticket, _, err := e.Store.CreateTicket(t.Context(), tickets.NewTicket{
		Source:    "api",
		Repo:      "owner/repo",
		Title:     "Fix it",
		Body:      "Do the work",
		Agent:     "default",
		CreatedBy: "alice",
		SourceKey: "api:cp-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	req1, err := e.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || req1 == nil {
		t.Fatalf("req1 = %+v, err = %v", req1, err)
	}
	if req1.ResumeFromStep != "" || req1.Checkpoint != nil {
		t.Fatalf("first run should not resume: %+v", req1)
	}

	// Oversized checkpoint is rejected with ErrInvalidCompletion.
	oversized := &protocol.Checkpoint{
		FailedStep: "review",
		Patch:      make([]byte, protocol.MaxPatchBytes+1),
	}
	if err := e.Complete(t.Context(), req1.RunID, protocol.Completion{
		State:      tickets.RunFailed,
		Error:      "step review: exit 1",
		FailedStep: "review",
		Checkpoint: oversized,
	}); !errors.Is(err, ErrInvalidCompletion) {
		t.Fatalf("expected ErrInvalidCompletion for oversized checkpoint, got %v", err)
	}

	// Valid checkpoint is persisted on failure.
	cp := &protocol.Checkpoint{
		FailedStep:   "review",
		HeadSHA:      "deadbeef",
		Patch:        []byte("From abc\nSubject: [PATCH] Fix\n"),
		ControlFiles: map[string]string{"assumptions.md": "Small change.\n"},
	}
	// A run that reports a failure ends the job, so the person can rerun it from
	// the step that failed.
	if err := e.Complete(t.Context(), req1.RunID, protocol.Completion{
		State:      tickets.RunFailed,
		Error:      "step review: exit 1",
		Report:     &protocol.Report{Outcome: protocol.OutcomeFailed, Summary: "Review failed"},
		FailedStep: "review",
		Checkpoint: cp,
		Stages: []protocol.StageResult{
			{Name: "checkout", Kind: "step", State: "succeeded"},
			{Name: "implement", Kind: "step", State: "succeeded"},
			{Name: "review", Kind: "step", State: "failed", Error: "exit 1"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Resume from review -> Assign returns ResumeFromStep and saved Checkpoint.
	if _, err := e.Store.RerunFromStep(t.Context(), ticket.ID, "alice", "review", map[string]string{"plan.md": "Seeded plan.\n"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	req2, err := e.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || req2 == nil {
		t.Fatalf("req2 = %+v, err = %v", req2, err)
	}
	if req2.ResumeFromStep != "review" || req2.Checkpoint == nil {
		t.Fatalf("expected resumed request, got %+v", req2)
	}
	if req2.Checkpoint.HeadSHA != "deadbeef" || string(req2.Checkpoint.Patch) != string(cp.Patch) || req2.Checkpoint.ControlFiles["assumptions.md"] != "Small change.\n" {
		t.Fatalf("checkpoint mismatch: %+v", req2.Checkpoint)
	}
	if req2.SeedControlFiles["plan.md"] != "Seeded plan.\n" {
		t.Fatalf("SeedControlFiles = %v", req2.SeedControlFiles)
	}

	// If runner is lost (RunInterrupted), the automatic retry still carries ResumeFromStep and Checkpoint.
	if err := e.Complete(t.Context(), req2.RunID, protocol.Completion{State: tickets.RunCancelled}); err != nil {
		t.Fatal(err)
	}
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	req3, err := e.Assign(t.Context(), "runner-2", []string{protocol.StepsHarness}, nil, false)
	if err != nil || req3 == nil {
		t.Fatalf("req3 = %+v, err = %v", req3, err)
	}
	if req3.ResumeFromStep != "review" || req3.Checkpoint == nil || req3.Checkpoint.HeadSHA != "deadbeef" {
		t.Fatalf("expected interrupted retry to keep checkpoint, got %+v", req3)
	}

	// Fail req3 with a report -> full Rerun starts from scratch without checkpoint.
	if err := e.Complete(t.Context(), req3.RunID, protocol.Completion{State: tickets.RunFailed, Error: "boom", Report: &protocol.Report{Outcome: protocol.OutcomeFailed, Summary: "Boom"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Store.Rerun(t.Context(), ticket.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	req4, err := e.Assign(t.Context(), "runner-2", []string{protocol.StepsHarness}, nil, false)
	if err != nil || req4 == nil {
		t.Fatalf("req4 = %+v, err = %v", req4, err)
	}
	if req4.ResumeFromStep != "" || req4.Checkpoint != nil || len(req4.SeedControlFiles) != 0 {
		t.Fatalf("expected full rerun to clear resume state, got %+v", req4)
	}
}
