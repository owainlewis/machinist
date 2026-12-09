package tickets

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
)

func testCheckpoint(step string) *protocol.Checkpoint {
	return &protocol.Checkpoint{
		FailedStep:   step,
		HeadSHA:      "abc123",
		BaseRef:      "origin/main",
		BaseSHA:      "000base",
		Patch:        []byte("diff --git a/a b/a\n"),
		Worktree:     []byte("worktree"),
		ControlFiles: map[string]string{"spec.md": "# Spec\n"},
	}
}

func assertCheckpointExists(t *testing.T, store *Store, runID string, want bool) {
	t.Helper()
	_, err := store.RunCheckpoint(t.Context(), runID)
	if want && err != nil {
		t.Fatalf("RunCheckpoint(%s) = %v, want checkpoint to exist", runID, err)
	}
	if !want && !errors.Is(err, ErrNotFound) {
		t.Fatalf("RunCheckpoint(%s) = %v, want ErrNotFound", runID, err)
	}
}

func TestReportOutcomeSeparatesFailureReasons(t *testing.T) {
	for _, outcome := range []string{
		protocol.OutcomeInterrupted,
		protocol.OutcomeSplit,
		protocol.OutcomeNoChangeNeeded,
	} {
		report := protocol.Report{Outcome: outcome, Summary: "Run stopped without a change"}
		if err := report.Validate(); err != nil {
			t.Fatalf("Validate(%s) = %v, want the outcome to be accepted", outcome, err)
		}
		if protocol.IsFailure(report.Outcome) {
			t.Fatalf("IsFailure(%s) = true, want a non-failure outcome", outcome)
		}
	}

	failed := protocol.Report{Outcome: protocol.OutcomeFailed, Summary: "Step failed", FailedStep: "review"}
	if err := failed.Validate(); err != nil {
		t.Fatalf("Validate(failed) = %v, want the failure outcome to be accepted", err)
	}
	if !protocol.IsFailure(failed.Outcome) {
		t.Fatal("IsFailure(failed) = false, want a real failure")
	}

	if err := (protocol.Report{Outcome: "interrupted-by-hand", Summary: "x"}).Validate(); err == nil {
		t.Fatal("Validate(unknown outcome) = nil, want an error")
	}
}

func TestSupersededCheckpointsCleanedUpImmediately(t *testing.T) {
	ctx := t.Context()

	t.Run("resumed step rerun succeeds into done or pr_ready or mid-run working", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			finalState  string
			addMidInput bool
		}{
			{name: "done", finalState: StateDone},
			{name: "pr_ready", finalState: StatePRReady},
			{name: "mid-run input working", finalState: StatePRReady, addMidInput: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				store := openStore(t)
				ticket, run1, run2 := setupResumedRun(t, store, "api:cleanup:"+tc.name)
				// Create a sibling ticket with an active failed checkpoint to ensure isolation.
				sibling := createTicket(t, store, "api:sibling:"+tc.name)
				sibClaim := claimRun(t, store, sibling)
				if _, _, err := store.CompleteRun(ctx, RunCompletion{
					RunID:      sibClaim.Run.ID,
					Status:     RunFailed,
					FailedStep: "review",
					Checkpoint: testCheckpoint("review"),
				}, completeTo(StateFailed)); err != nil {
					t.Fatal(err)
				}

				assertCheckpointExists(t, store, run1.ID, true)
				if tc.addMidInput {
					if _, added, err := store.AddInput(ctx, ticket.ID, Input{
						Kind:      EntryComment,
						Author:    "bob",
						Body:      "Follow up",
						SourceKey: "api:mid:" + tc.name,
					}); err != nil || !added {
						t.Fatalf("AddInput = (%v, %v)", added, err)
					}
				}
				if _, _, err := store.CompleteRun(ctx, RunCompletion{
					RunID:  run2.ID,
					Status: RunSucceeded,
					Report: &protocol.Report{Outcome: protocol.OutcomePRReady, Summary: "Done"},
				}, func(Ticket, string) Transition {
					return Transition{State: tc.finalState, PRNumber: 12}
				}); err != nil {
					t.Fatal(err)
				}
				assertCheckpointExists(t, store, run1.ID, false)
				assertCheckpointExists(t, store, sibClaim.Run.ID, true)
			})
		}
	})

	t.Run("approved gate resumed run succeeds clears gate checkpoint", func(t *testing.T) {
		store := openStore(t)
		ticket := createTicket(t, store, "api:gate-approve-cleanup")
		_, gateRun := pauseAtGate(t, store, ticket, Gate{Step: "approve-spec", Message: "Ship?"}, nil, true)
		assertCheckpointExists(t, store, gateRun.ID, true)

		if _, err := store.ApproveGate(ctx, ticket.ID, "alice", "go", "implement"); err != nil {
			t.Fatal(err)
		}
		// Checkpoint must still exist while resumed run is queued/running.
		assertCheckpointExists(t, store, gateRun.ID, true)

		resumed, err := store.QueueRun(ctx, ticket.ID, protocol.StepsHarness)
		if err != nil {
			t.Fatal(err)
		}
		claim, err := store.ClaimRun(ctx, "runner-1", []string{protocol.StepsHarness}, store.now().Add(time.Hour), nil)
		if err != nil || claim == nil || claim.Run.ID != resumed.ID {
			t.Fatalf("ClaimRun = (%+v, %v)", claim, err)
		}
		assertCheckpointExists(t, store, gateRun.ID, true)

		// Interrupted resumed run preserves gate checkpoint for automatic retry.
		if _, _, err := store.CompleteRun(ctx, RunCompletion{
			RunID:  resumed.ID,
			Status: RunInterrupted,
		}, completeTo(StateWorking)); err != nil {
			t.Fatal(err)
		}
		assertCheckpointExists(t, store, gateRun.ID, true)

		retryRun, err := store.QueueRun(ctx, ticket.ID, protocol.StepsHarness)
		if err != nil {
			t.Fatal(err)
		}
		if retryRun.CheckpointRunID != gateRun.ID {
			t.Fatalf("retryRun.CheckpointRunID = %q, want %q", retryRun.CheckpointRunID, gateRun.ID)
		}
		claim2, err := store.ClaimRun(ctx, "runner-1", []string{protocol.StepsHarness}, store.now().Add(time.Hour), nil)
		if err != nil || claim2 == nil || claim2.Run.ID != retryRun.ID {
			t.Fatalf("ClaimRun retry = (%+v, %v)", claim2, err)
		}
		if _, _, err := store.CompleteRun(ctx, RunCompletion{
			RunID:  retryRun.ID,
			Status: RunSucceeded,
		}, completeTo(StateDone)); err != nil {
			t.Fatal(err)
		}
		assertCheckpointExists(t, store, gateRun.ID, false)
	})

	t.Run("second gate or second failure supersedes earlier checkpoint while preserving latest", func(t *testing.T) {
		store := openStore(t)
		ticket := createTicket(t, store, "api:two-gates")
		_, gate1Run := pauseAtGate(t, store, ticket, Gate{Step: "approve-spec", Message: "Spec?"}, nil, true)
		assertCheckpointExists(t, store, gate1Run.ID, true)

		if _, err := store.ApproveGate(ctx, ticket.ID, "alice", "ok", "implement"); err != nil {
			t.Fatal(err)
		}
		_, gate2Run := pauseAtGate(t, store, ticket, Gate{Step: "approve-prod", Message: "Prod?"}, nil, true)
		assertCheckpointExists(t, store, gate1Run.ID, false)
		assertCheckpointExists(t, store, gate2Run.ID, true)

		if _, err := store.ApproveGate(ctx, ticket.ID, "alice", "ok", "deploy"); err != nil {
			t.Fatal(err)
		}
		run3, err := store.QueueRun(ctx, ticket.ID, protocol.StepsHarness)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.ClaimRun(ctx, "runner-1", []string{protocol.StepsHarness}, store.now().Add(time.Hour), nil); err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.CompleteRun(ctx, RunCompletion{
			RunID:      run3.ID,
			Status:     RunFailed,
			FailedStep: "deploy",
			Checkpoint: testCheckpoint("deploy"),
		}, completeTo(StateFailed)); err != nil {
			t.Fatal(err)
		}
		assertCheckpointExists(t, store, gate2Run.ID, false)
		assertCheckpointExists(t, store, run3.ID, true)
		// LatestCheckpoint still returns run3 for step rerun.
		cpRunID, cp, err := store.LatestCheckpoint(ctx, ticket.ID)
		if err != nil || cpRunID != run3.ID || cp.FailedStep != "deploy" {
			t.Fatalf("LatestCheckpoint = (%q, %+v, %v)", cpRunID, cp, err)
		}
	})

	t.Run("cancel, deny gate, expire gate, apply done/cancelled, and PR merge delete checkpoints", func(t *testing.T) {
		t.Run("cancel waiting ticket", func(t *testing.T) {
			store := openStore(t)
			ticket := createTicket(t, store, "api:cancel-wait")
			_, gateRun := pauseAtGate(t, store, ticket, Gate{Step: "approve-spec", Message: "Spec?"}, nil, true)
			if _, err := store.Cancel(ctx, ticket.ID, "alice"); err != nil {
				t.Fatal(err)
			}
			assertCheckpointExists(t, store, gateRun.ID, false)
		})

		t.Run("deny gate", func(t *testing.T) {
			store := openStore(t)
			ticket := createTicket(t, store, "api:deny-gate")
			_, gateRun := pauseAtGate(t, store, ticket, Gate{Step: "approve-spec", Message: "Spec?"}, nil, true)
			if _, err := store.DenyGate(ctx, ticket.ID, "alice", "no"); err != nil {
				t.Fatal(err)
			}
			assertCheckpointExists(t, store, gateRun.ID, false)
		})

		t.Run("expire gate", func(t *testing.T) {
			store := openStore(t)
			now := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
			store.SetClock(func() time.Time { return now })
			ticket := createTicket(t, store, "api:expire-gate")
			timeout := now.Add(time.Hour)
			_, gateRun := pauseAtGate(t, store, ticket, Gate{Step: "approve-spec", Message: "Spec?", TimeoutAt: &timeout}, nil, true)
			expired, err := store.ExpireGates(ctx, timeout.Add(time.Minute))
			if err != nil || len(expired) != 1 {
				t.Fatalf("ExpireGates = (%d, %v)", len(expired), err)
			}
			assertCheckpointExists(t, store, gateRun.ID, false)
		})

		t.Run("Apply to done", func(t *testing.T) {
			store := openStore(t)
			ticket := createTicket(t, store, "api:apply-done")
			claim := claimRun(t, store, ticket)
			if _, _, err := store.CompleteRun(ctx, RunCompletion{
				RunID:      claim.Run.ID,
				Status:     RunFailed,
				FailedStep: "review",
				Checkpoint: testCheckpoint("review"),
			}, completeTo(StateFailed)); err != nil {
				t.Fatal(err)
			}
			assertCheckpointExists(t, store, claim.Run.ID, true)
			if _, applied, err := store.Apply(ctx, ticket.ID, StateFailed, Transition{State: StateDone}); err != nil || !applied {
				t.Fatalf("Apply = (%v, %v)", applied, err)
			}
			assertCheckpointExists(t, store, claim.Run.ID, false)
		})

		t.Run("SetPRState merges failed ticket to done", func(t *testing.T) {
			store := openStore(t)
			now := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
			store.SetClock(func() time.Time { return now })
			ticket := createTicket(t, store, "api:failed-pr-merge")
			claim := claimRun(t, store, ticket)
			if _, _, err := store.CompleteRun(ctx, RunCompletion{
				RunID:      claim.Run.ID,
				Status:     RunFailed,
				FailedStep: "merge-gate",
				Checkpoint: testCheckpoint("merge-gate"),
			}, func(Ticket, string) Transition {
				return Transition{State: StateFailed, PRNumber: 77}
			}); err != nil {
				t.Fatal(err)
			}
			assertCheckpointExists(t, store, claim.Run.ID, true)
			openTickets, err := store.TicketsWithOpenPRs(ctx)
			if err != nil || len(openTickets) != 1 {
				t.Fatalf("TicketsWithOpenPRs = (%d, %v)", len(openTickets), err)
			}
			updated, same, err := store.SetPRState(ctx, openTickets[0], PRUpdate{Number: 77, State: PRMerged, At: now.Add(time.Minute)})
			if err != nil || !same || updated.State != StateDone {
				t.Fatalf("SetPRState = (%+v, %v, %v)", updated, same, err)
			}
			assertCheckpointExists(t, store, claim.Run.ID, false)
		})
	})
}

func TestPruneRunBlobsRetentionAndProtections(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()

	base := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	now := base
	store.SetClock(func() time.Time { return now })

	populateRunBlobs := func(t *testing.T, key string, runStatus, ticketState string, withCheckpoint bool, gate *Gate) (Ticket, string) {
		t.Helper()
		ticket := createTicket(t, store, key)
		if _, err := store.QueueRun(ctx, ticket.ID, "claude"); err != nil {
			t.Fatalf("QueueRun(%s): %v", key, err)
		}
		claim, err := store.ClaimRun(ctx, "runner-1", []string{"claude"}, now.Add(time.Hour), func(cand Ticket) bool {
			return cand.ID == ticket.ID
		})
		if err != nil || claim == nil {
			t.Fatalf("ClaimRun(%s) = (%+v, %v)", key, claim, err)
		}
		if _, err := store.IngestRunEvents(ctx, claim.Run.ID, []json.RawMessage{
			json.RawMessage(`{"sequence":1,"time":"2026-10-01T12:00:01Z","type":"step.started","message":"name=work"}`),
			json.RawMessage(`{"sequence":2,"time":"2026-10-01T12:00:02Z","type":"step.finished","message":"name=work"}`),
		}); err != nil {
			t.Fatalf("IngestRunEvents: %v", err)
		}
		var cp *protocol.Checkpoint
		if withCheckpoint {
			cp = testCheckpoint("work")
		}
		tokens := int64(500)
		cost := 0.25
		if _, _, err := store.CompleteRun(ctx, RunCompletion{
			RunID:      claim.Run.ID,
			Status:     runStatus,
			FailedStep: "work",
			Tokens:     &tokens,
			Cost:       &cost,
			Patch:      []byte("diff --git a/x b/x\n"),
			Checkpoint: cp,
			Stages: []protocol.StageResult{
				{Name: "work", Kind: "step", State: runStatus, DurationMillis: 250, Tokens: &tokens, Cost: &cost},
			},
		}, func(Ticket, string) Transition {
			tr := Transition{State: ticketState, Gate: gate}
			if ticketState == StatePRReady {
				tr.PRNumber = 10
			}
			return tr
		}); err != nil {
			t.Fatalf("CompleteRun(%s): %v", key, err)
		}
		return ticket, claim.Run.ID
	}

	// Day 0: create aged tickets in every state.
	// 1. Old done ticket (>30d at day 31). Also insert a legacy pre-existing checkpoint row
	// directly to simulate checkpoints left over before immediate cleanup shipped.
	oldDone, oldDoneRun := populateRunBlobs(t, "old-done", RunSucceeded, StateDone, false, nil)
	if _, err := store.q().ExecContext(ctx, `INSERT INTO run_checkpoints(run,failed_step,head_sha,base_ref,base_sha,patch,worktree,control_files) VALUES(?,?,?,?,?,?,?,?)`,
		oldDoneRun, "work", "abc", "main", "base", []byte("legacy-cp"), []byte(nil), ""); err != nil {
		t.Fatalf("insert legacy checkpoint: %v", err)
	}

	// 2. Old cancelled ticket (>30d at day 31).
	oldCancelled, oldCancelledRun := populateRunBlobs(t, "old-cancelled", RunFailed, StateCancelled, false, nil)

	// 3. Old failed ticket with checkpoint (>30d at day 31; checkpoint >7d at day 10).
	oldFailed, oldFailedRun := populateRunBlobs(t, "old-failed", RunFailed, StateFailed, true, nil)

	// 4. Active waiting gate ticket (>30d at day 31) - MUST NEVER BE PRUNED.
	waitingSince := now
	_, oldWaitingRun := populateRunBlobs(t, "old-waiting", RunWaiting, StateWaiting, true, &Gate{
		Step:         "approve-spec",
		Message:      "Approve?",
		WaitingSince: &waitingSince,
	})

	// 5. Active pr_ready ticket (>30d at day 31) - MUST NEVER BE PRUNED.
	_, oldPRReadyRun := populateRunBlobs(t, "old-pr-ready", RunSucceeded, StatePRReady, false, nil)

	// 6. Active working ticket with an old finished run + active queued run (>30d) - MUST NEVER BE PRUNED.
	oldWorking, oldWorkingRun := populateRunBlobs(t, "old-working", RunInterrupted, StateWorking, true, nil)
	if _, err := store.QueueRun(ctx, oldWorking.ID, "claude"); err != nil {
		t.Fatalf("QueueRun active working: %v", err)
	}

	// Day 20: create a mid-age failed ticket (11 days old at day 31 -> checkpoint >7d, blobs <30d).
	now = base.Add(20 * 24 * time.Hour)
	_, midFailedRun := populateRunBlobs(t, "mid-failed", RunFailed, StateFailed, true, nil)

	// Day 28: create a recent failed ticket (3 days old at day 31 -> checkpoint <7d, blobs <30d).
	now = base.Add(28 * 24 * time.Hour)
	_, recentFailedRun := populateRunBlobs(t, "recent-failed", RunFailed, StateFailed, true, nil)

	// Advance to Day 31 and run PruneRunBlobs with default policy (30d blobs, 7d checkpoints).
	now = base.Add(31 * 24 * time.Hour)
	res, err := store.PruneRunBlobs(ctx, RetentionPolicy{})
	if err != nil {
		t.Fatalf("PruneRunBlobs: %v", err)
	}

	// Expect:
	// - Events pruned for oldDoneRun (2), oldCancelledRun (2), oldFailedRun (2) = 6
	// - Patches pruned for oldDoneRun (1), oldCancelledRun (1), oldFailedRun (1) = 3
	// - Progress pruned for oldDoneRun (1), oldCancelledRun (1), oldFailedRun (1) = 3
	// - Checkpoints pruned for oldDoneRun (1 legacy), oldFailedRun (1), midFailedRun (1) = 3
	if res.ActivityEvents != 6 || res.Patches != 3 || res.Progress != 3 || res.Checkpoints != 3 {
		t.Fatalf("PruneResult = %+v, want {ActivityEvents:6 Patches:3 Progress:3 Checkpoints:3}", res)
	}

	countRow := func(table, runID string) int {
		t.Helper()
		var n int
		if err := store.q().QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE run=?`, runID).Scan(&n); err != nil {
			t.Fatalf("count %s(%s): %v", table, runID, err)
		}
		return n
	}

	// Pruned aged terminal runs have 0 blobs, while tickets, runs, and run_stages remain intact.
	for _, runID := range []string{oldDoneRun, oldCancelledRun, oldFailedRun} {
		for _, table := range []string{"run_activity_events", "run_patches", "run_progress", "run_checkpoints"} {
			if n := countRow(table, runID); n != 0 {
				t.Fatalf("%s for pruned run %s = %d, want 0", table, runID, n)
			}
		}
		if n := countRow("run_stages", runID); n != 1 {
			t.Fatalf("run_stages for pruned run %s = %d, want 1 (must remain intact)", runID, n)
		}
	}
	for _, ticketID := range []string{oldDone.ID, oldCancelled.ID, oldFailed.ID} {
		if _, err := store.Ticket(ctx, ticketID); err != nil {
			t.Fatalf("ticket %s missing after prune: %v", ticketID, err)
		}
		runs, err := store.Runs(ctx, ticketID)
		if err != nil || len(runs) != 1 || len(runs[0].Stages) != 1 {
			t.Fatalf("Runs(%s) = (%+v, %v), want 1 run with 1 stage", ticketID, runs, err)
		}
	}

	// Mid-age failed run (11d): checkpoint pruned (>7d), events/patch/progress preserved (<30d).
	if n := countRow("run_checkpoints", midFailedRun); n != 0 {
		t.Fatalf("midFailedRun checkpoint = %d, want 0", n)
	}
	if n := countRow("run_activity_events", midFailedRun); n != 2 {
		t.Fatalf("midFailedRun events = %d, want 2", n)
	}
	if n := countRow("run_patches", midFailedRun); n != 1 {
		t.Fatalf("midFailedRun patch = %d, want 1", n)
	}
	if n := countRow("run_progress", midFailedRun); n != 1 {
		t.Fatalf("midFailedRun progress = %d, want 1", n)
	}

	// Recent failed run (3d): everything preserved.
	if n := countRow("run_checkpoints", recentFailedRun); n != 1 {
		t.Fatalf("recentFailedRun checkpoint = %d, want 1", n)
	}
	if n := countRow("run_activity_events", recentFailedRun); n != 2 {
		t.Fatalf("recentFailedRun events = %d, want 2", n)
	}

	// Active tickets (waiting, pr_ready, working) >30d: EVERYTHING preserved.
	for _, tc := range []struct {
		name           string
		runID          string
		wantCheckpoint int
	}{
		{"waiting", oldWaitingRun, 1},
		{"pr_ready", oldPRReadyRun, 0},
		{"working", oldWorkingRun, 1},
	} {
		if n := countRow("run_activity_events", tc.runID); n != 2 {
			t.Fatalf("active %s run events = %d, want 2", tc.name, n)
		}
		if n := countRow("run_patches", tc.runID); n != 1 {
			t.Fatalf("active %s run patch = %d, want 1", tc.name, n)
		}
		if n := countRow("run_progress", tc.runID); n != 1 {
			t.Fatalf("active %s run progress = %d, want 1", tc.name, n)
		}
		if n := countRow("run_checkpoints", tc.runID); n != tc.wantCheckpoint {
			t.Fatalf("active %s run checkpoint = %d, want %d", tc.name, n, tc.wantCheckpoint)
		}
	}

	// Dashboard metrics (Usage & Stats) remain intact over the pruned period.
	usage, err := store.Usage(ctx, 60)
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	var totalRuns int
	var totalTokens int64
	for _, day := range usage.Days {
		totalRuns += day.Succeeded + day.Failed + day.Cancelled
		totalTokens += day.Tokens
	}
	if totalRuns < 7 || totalTokens < 4000 {
		t.Fatalf("Usage totals after prune = (runs=%d, tokens=%d), expected historical totals intact", totalRuns, totalTokens)
	}
	stats, err := store.Stats(ctx, 60, "")
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if stats.Jobs.Total != 8 || stats.Runs.Total < 7 {
		t.Fatalf("Stats after prune = (jobs=%+v, runs=%+v), expected historical counts intact", stats.Jobs, stats.Runs)
	}

	// Running prune again immediately is a no-op.
	res2, err := store.PruneRunBlobs(ctx, RetentionPolicy{})
	if err != nil || res2.Total() != 0 {
		t.Fatalf("second PruneRunBlobs = (%+v, %v), want zero", res2, err)
	}

	// Custom shorter TTL prunes recentFailedRun too.
	res3, err := store.PruneRunBlobs(ctx, RetentionPolicy{
		BlobTTL:       2 * 24 * time.Hour,
		CheckpointTTL: 24 * time.Hour,
	})
	if err != nil {
		t.Fatalf("PruneRunBlobs(custom): %v", err)
	}
	if res3.ActivityEvents != 4 || res3.Patches != 2 || res3.Progress != 2 || res3.Checkpoints != 1 {
		t.Fatalf("custom PruneResult = %+v, want {ActivityEvents:4 Patches:2 Progress:2 Checkpoints:1}", res3)
	}
	// Even with aggressive TTL, active waiting/pr_ready/working runs remain untouched.
	if n := countRow("run_checkpoints", oldWaitingRun); n != 1 {
		t.Fatalf("active waiting checkpoint pruned under custom TTL")
	}
	if n := countRow("run_activity_events", oldPRReadyRun); n != 2 {
		t.Fatalf("active pr_ready events pruned under custom TTL")
	}
}

func TestRetentionQueriesRebindForPostgres(t *testing.T) {
	for _, query := range []string{
		`DELETE FROM run_activity_events WHERE run IN (` + expiredRunBlobSubquery + `)`,
		`DELETE FROM run_checkpoints WHERE run IN (` + expiredCheckpointSubquery + `)`,
	} {
		rebound := dialectPostgres.rebind(query)
		if strings.Contains(rebound, "?") {
			t.Fatalf("rebound query still contains '?': %s", rebound)
		}
		if !strings.Contains(rebound, "$1") || !strings.Contains(rebound, "$8") {
			t.Fatalf("rebound query missing expected postgres placeholders $1..$8: %s", rebound)
		}
	}
}
