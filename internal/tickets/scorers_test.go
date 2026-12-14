package tickets

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestScorerSnapshotAndObservationLifecycle(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()

	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	tk := createTicket(t, store, "scorer:lifecycle:1")
	run, err := store.QueueRun(ctx, tk.ID, "steps")
	if err != nil {
		t.Fatalf("QueueRun: %v", err)
	}

	// Snapshot save is immutable on duplicate RunID.
	snap := RunScorerSnapshot{
		RunID:        run.ID,
		TicketID:     tk.ID,
		ScorerID:     "quality",
		ScorerName:   "Request fit",
		Harness:      "codex",
		Model:        "gpt-5-codex",
		SamplingRate: 25,
		PassingScore: 2,
		RubricRaw:    "---\nharness: codex\npassing_score: 2\nlabels:\n  - {value: missed, score: 0}\n  - {value: met, score: 2}\n---\nCheck fit.\n",
		RubricDigest: "abc123",
	}
	if err := store.SaveScorerSnapshot(ctx, snap); err != nil {
		t.Fatalf("SaveScorerSnapshot: %v", err)
	}
	snap2 := snap
	snap2.RubricRaw = "mutated"
	snap2.RubricDigest = "mutated"
	if err := store.SaveScorerSnapshot(ctx, snap2); err != nil {
		t.Fatalf("duplicate SaveScorerSnapshot: %v", err)
	}
	gotSnap, err := store.ScorerSnapshot(ctx, run.ID)
	if err != nil {
		t.Fatalf("ScorerSnapshot: %v", err)
	}
	if gotSnap.RubricDigest != "abc123" || gotSnap.RubricRaw != snap.RubricRaw {
		t.Fatalf("snapshot mutated on duplicate save: %+v", gotSnap)
	}

	// Enqueue is idempotent on (parent_run_id, scorer_id).
	passing := 2
	obs, created, err := store.EnqueueScorerObservation(ctx, NewScorerObservation{
		TicketID:       tk.ID,
		ParentRunID:    run.ID,
		ScorerID:       "quality",
		ScorerName:     "Request fit",
		CommitSHA:      "0123456789abcdef0123456789abcdef01234567",
		RubricRevision: "abc123",
		Harness:        "codex",
		Model:          "gpt-5-codex",
		PassingScore:   &passing,
	})
	if err != nil || !created {
		t.Fatalf("EnqueueScorerObservation = (%+v, %v, %v)", obs, created, err)
	}
	dup, created2, err := store.EnqueueScorerObservation(ctx, NewScorerObservation{
		TicketID:       tk.ID,
		ParentRunID:    run.ID,
		ScorerID:       "quality",
		CommitSHA:      "ffffffffffffffffffffffffffffffffffffffff",
		RubricRevision: "different",
		Harness:        "codex",
	})
	if err != nil || created2 || dup.ID != obs.ID {
		t.Fatalf("duplicate EnqueueScorerObservation = (%+v, %v, %v), want existing %s", dup, created2, err, obs.ID)
	}

	// Probed runner lacking codex cannot claim it.
	if none, err := store.ClaimScorerRun(ctx, "runner-claude", []string{"claude"}, true, now.Add(time.Minute)); err != nil || none != nil {
		t.Fatalf("ClaimScorerRun(claude) = (%+v, %v), want nil", none, err)
	}

	// Probed runner with codex claims it cleanly without touching parent ticket.
	ticketBefore, err := store.Ticket(ctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimScorerRun(ctx, "runner-codex", []string{"codex"}, true, now.Add(time.Minute))
	if err != nil || claimed == nil || claimed.ID != obs.ID || claimed.Status != ScorerRunning || claimed.Runner != "runner-codex" {
		t.Fatalf("ClaimScorerRun(codex) = (%+v, %v)", claimed, err)
	}
	ticketAfter, err := store.Ticket(ctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !ticketBefore.UpdatedAt.Equal(ticketAfter.UpdatedAt) {
		t.Fatalf("ClaimScorerRun mutated parent ticket UpdatedAt: %v -> %v", ticketBefore.UpdatedAt, ticketAfter.UpdatedAt)
	}

	// Heartbeat extends lease and returns cancel=false.
	cancel, err := store.RenewScorerLease(ctx, obs.ID, now.Add(2*time.Minute))
	if err != nil || cancel {
		t.Fatalf("RenewScorerLease = (%v, %v), want (false, nil)", cancel, err)
	}

	// Complete with score=0 (low score, distinct from unavailable) and unknown cost.
	scoreVal := 0
	passedVal := false
	tokensVal := int64(150)
	completed, err := store.CompleteScorerObservation(ctx, ScorerCompletion{
		ID:             obs.ID,
		Status:         ScorerScored,
		Model:          "gpt-5-codex-2026",
		Label:          "missed",
		Score:          &scoreVal,
		PassingScore:   &passing,
		Passed:         &passedVal,
		Reason:         "Missing regression test.",
		DurationMillis: 1234,
		Tokens:         &tokensVal,
		Cost:           nil,
		CostUnknown:    true,
	})
	if err != nil {
		t.Fatalf("CompleteScorerObservation: %v", err)
	}
	if completed.Status != ScorerScored || completed.Label != "missed" || completed.Score == nil || *completed.Score != 0 || completed.Passed == nil || *completed.Passed {
		t.Fatalf("completed = %+v", completed)
	}
	if completed.Model != "gpt-5-codex-2026" || completed.DurationMillis != 1234 || completed.Tokens == nil || *completed.Tokens != 150 || completed.Cost != nil || !completed.CostUnknown {
		t.Fatalf("completed usage/cost = %+v", completed)
	}

	// Duplicate completion returns ErrRunNotActive.
	if _, err := store.CompleteScorerObservation(ctx, ScorerCompletion{ID: obs.ID, Status: ScorerUnavailable, Error: "late"}); !errors.Is(err, ErrRunNotActive) {
		t.Fatalf("duplicate CompleteScorerObservation err = %v, want ErrRunNotActive", err)
	}
	if _, err := store.RenewScorerLease(ctx, obs.ID, now.Add(3*time.Minute)); !errors.Is(err, ErrRunNotActive) {
		t.Fatalf("RenewScorerLease after complete err = %v, want ErrRunNotActive", err)
	}

	// Query by ticket and by parent run return the observation.
	byTicket, err := store.ScorerObservationsForTicket(ctx, tk.ID)
	if err != nil || len(byTicket) != 1 || byTicket[0].ID != obs.ID {
		t.Fatalf("ScorerObservationsForTicket = (%+v, %v)", byTicket, err)
	}
	byRun, err := store.ScorerObservationsForRun(ctx, run.ID)
	if err != nil || len(byRun) != 1 || byRun[0].ID != obs.ID {
		t.Fatalf("ScorerObservationsForRun = (%+v, %v)", byRun, err)
	}
}

func TestScorerConcurrentEnqueueAndClaimParity(t *testing.T) {
	ctx := t.Context()

	t.Run("concurrent duplicate enqueue produces one row", func(t *testing.T) {
		store := openStore(t)
		tk := createTicket(t, store, "scorer:conc:enq")
		run, err := store.QueueRun(ctx, tk.ID, "steps")
		if err != nil {
			t.Fatal(err)
		}
		var createdCount atomic.Int32
		var ids sync.Map
		var wg sync.WaitGroup
		errCh := make(chan error, 8)
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				obs, created, err := store.EnqueueScorerObservation(ctx, NewScorerObservation{
					TicketID:    tk.ID,
					ParentRunID: run.ID,
					ScorerID:    "quality",
					Harness:     "codex",
				})
				if err != nil {
					errCh <- err
					return
				}
				if created {
					createdCount.Add(1)
				}
				ids.Store(obs.ID, true)
			}()
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatalf("EnqueueScorerObservation: %v", err)
		}
		if createdCount.Load() != 1 {
			t.Fatalf("createdCount = %d, want 1", createdCount.Load())
		}
		unique := 0
		ids.Range(func(_, _ any) bool { unique++; return true })
		if unique != 1 {
			t.Fatalf("unique IDs = %d, want 1", unique)
		}
	})

	t.Run("concurrent claims never duplicate", func(t *testing.T) {
		store := openStore(t)
		const total = 15
		want := map[string]bool{}
		for i := range total {
			tk := createTicket(t, store, fmt.Sprintf("scorer:conc:claim:%d", i))
			run, err := store.QueueRun(ctx, tk.ID, "steps")
			if err != nil {
				t.Fatal(err)
			}
			obs, _, err := store.EnqueueScorerObservation(ctx, NewScorerObservation{
				TicketID:    tk.ID,
				ParentRunID: run.ID,
				ScorerID:    "quality",
				Harness:     "codex",
			})
			if err != nil {
				t.Fatal(err)
			}
			want[obs.ID] = true
		}

		var mu sync.Mutex
		claimed := map[string]int{}
		var wg sync.WaitGroup
		errCh := make(chan error, 8)
		for g := range 8 {
			wg.Add(1)
			go func(runner string) {
				defer wg.Done()
				for {
					obs, err := store.ClaimScorerRun(ctx, runner, []string{"codex"}, true, time.Now().Add(time.Minute))
					if err != nil {
						errCh <- err
						return
					}
					if obs == nil {
						return
					}
					mu.Lock()
					claimed[obs.ID]++
					mu.Unlock()
				}
			}(fmt.Sprintf("runner-%d", g))
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatalf("ClaimScorerRun: %v", err)
		}
		if len(claimed) != total {
			t.Fatalf("claimed %d observations, want %d", len(claimed), total)
		}
		for id, count := range claimed {
			if !want[id] || count != 1 {
				t.Fatalf("observation %s claimed %d times (want=%v)", id, count, want[id])
			}
		}
	})
}

func TestScorerLeaseExpiryCancellationRetentionAndDelete(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	// 1. Lease expiry transitions running -> unavailable with no retry.
	tk1 := createTicket(t, store, "scorer:expire")
	run1, err := store.QueueRun(ctx, tk1.ID, "steps")
	if err != nil {
		t.Fatal(err)
	}
	obs1, _, err := store.EnqueueScorerObservation(ctx, NewScorerObservation{
		TicketID:    tk1.ID,
		ParentRunID: run1.ID,
		ScorerID:    "quality",
		Harness:     "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimScorerRun(ctx, "runner-1", nil, false, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	expired, err := store.ExpireScorerLeases(ctx)
	if err != nil || expired != 1 {
		t.Fatalf("ExpireScorerLeases = (%d, %v), want (1, nil)", expired, err)
	}
	got1, err := store.ScorerObservation(ctx, obs1.ID)
	if err != nil || got1.Status != ScorerUnavailable || got1.EndedAt == nil {
		t.Fatalf("expired observation = (%+v, %v)", got1, err)
	}
	if again, err := store.ClaimScorerRun(ctx, "runner-1", nil, false, now.Add(time.Minute)); err != nil || again != nil {
		t.Fatalf("expired scorer must not be retried: got (%+v, %v)", again, err)
	}

	// 2. Cancel queued vs running observation.
	tk2 := createTicket(t, store, "scorer:cancel")
	run2a, _ := store.QueueRun(ctx, tk2.ID, "steps")
	obsQueued, _, err := store.EnqueueScorerObservation(ctx, NewScorerObservation{
		TicketID:    tk2.ID,
		ParentRunID: run2a.ID,
		ScorerID:    "queued-scorer",
		Harness:     "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	cancelledQ, err := store.CancelScorerObservation(ctx, obsQueued.ID)
	if err != nil || cancelledQ.Status != ScorerUnavailable || !cancelledQ.CancelRequested {
		t.Fatalf("CancelScorerObservation(queued) = (%+v, %v)", cancelledQ, err)
	}

	obsRunning, _, err := store.EnqueueScorerObservation(ctx, NewScorerObservation{
		TicketID:    tk2.ID,
		ParentRunID: run2a.ID,
		ScorerID:    "running-scorer",
		Harness:     "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimScorerRun(ctx, "runner-1", []string{"codex"}, true, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CancelScorerObservation(ctx, obsRunning.ID); err != nil {
		t.Fatalf("CancelScorerObservation(running): %v", err)
	}
	shouldStop, err := store.RenewScorerLease(ctx, obsRunning.ID, now.Add(2*time.Minute))
	if err != nil || !shouldStop {
		t.Fatalf("RenewScorerLease after cancel = (%v, %v), want (true, nil)", shouldStop, err)
	}
	scoreVal := 2
	passedVal := true
	completedCancel, err := store.CompleteScorerObservation(ctx, ScorerCompletion{
		ID:     obsRunning.ID,
		Status: ScorerScored,
		Label:  "met",
		Score:  &scoreVal,
		Passed: &passedVal,
		Reason: "ignored because cancelled",
	})
	if err != nil || completedCancel.Status != ScorerUnavailable || completedCancel.Score != nil || completedCancel.Label != "" {
		t.Fatalf("CompleteScorerObservation after cancel = (%+v, %v)", completedCancel, err)
	}

	// 3. Retention (PruneRunBlobs) and DeleteTicket parity.
	tkOld := createTicket(t, store, "scorer:retention:old")
	runOld, err := store.QueueRun(ctx, tkOld.ID, "steps")
	if err != nil {
		t.Fatal(err)
	}
	claimOld, err := store.ClaimRun(ctx, "runner-1", []string{"steps"}, now.Add(time.Minute), func(tk Ticket) bool { return tk.ID == tkOld.ID })
	if err != nil || claimOld == nil || claimOld.Run.ID != runOld.ID {
		t.Fatalf("ClaimRun(tkOld) = (%+v, %v)", claimOld, err)
	}
	if _, _, err := store.CompleteRun(ctx, RunCompletion{RunID: claimOld.Run.ID, Status: RunSucceeded}, func(Ticket, string) Transition {
		return Transition{State: StateDone}
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveScorerSnapshot(ctx, RunScorerSnapshot{
		RunID:        claimOld.Run.ID,
		TicketID:     tkOld.ID,
		ScorerID:     "quality",
		Harness:      "codex",
		SamplingRate: 100,
		PassingScore: 2,
		RubricRaw:    "raw",
		RubricDigest: "digest",
	}); err != nil {
		t.Fatal(err)
	}
	obsOld, _, err := store.EnqueueScorerObservation(ctx, NewScorerObservation{
		TicketID:    tkOld.ID,
		ParentRunID: claimOld.Run.ID,
		ScorerID:    "quality",
		Harness:     "codex",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Advance past BlobTTL: while obsOld is still queued, snapshot must NOT be pruned.
	now = now.Add(DefaultBlobRetention + time.Hour)
	pruned, err := store.PruneRunBlobs(ctx, RetentionPolicy{})
	if err != nil {
		t.Fatalf("PruneRunBlobs while scorer queued: %v", err)
	}
	if pruned.ScorerSnapshots != 0 {
		t.Fatalf("pruned %d snapshots while scorer queued, want 0", pruned.ScorerSnapshots)
	}
	if _, err := store.ScorerSnapshot(ctx, claimOld.Run.ID); err != nil {
		t.Fatalf("snapshot should survive while scorer queued: %v", err)
	}

	// Complete obsOld, then PruneRunBlobs should prune the aged snapshot blob
	// while keeping the compact observation row.
	if _, err := store.ClaimScorerRun(ctx, "runner-1", []string{"codex"}, true, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CompleteScorerObservation(ctx, ScorerCompletion{ID: obsOld.ID, Status: ScorerScored, Label: "met", Reason: "ok"}); err != nil {
		t.Fatal(err)
	}
	pruned, err = store.PruneRunBlobs(ctx, RetentionPolicy{})
	if err != nil {
		t.Fatalf("PruneRunBlobs after scorer ended: %v", err)
	}
	if pruned.ScorerSnapshots != 1 {
		t.Fatalf("pruned.ScorerSnapshots = %d, want 1", pruned.ScorerSnapshots)
	}
	if _, err := store.ScorerSnapshot(ctx, claimOld.Run.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("aged snapshot still present: err = %v", err)
	}
	if _, err := store.ScorerObservation(ctx, obsOld.ID); err != nil {
		t.Fatalf("scorer observation should be preserved across blob pruning: %v", err)
	}

	// DeleteTicket removes both snapshots and observations cleanly, even if an
	// observation is still queued/running (must never block DeleteTicket).
	if err := store.SaveScorerSnapshot(ctx, RunScorerSnapshot{
		RunID:        claimOld.Run.ID,
		TicketID:     tkOld.ID,
		ScorerID:     "quality2",
		Harness:      "codex",
		SamplingRate: 100,
		PassingScore: 2,
		RubricRaw:    "raw2",
		RubricDigest: "digest2",
	}); err != nil {
		t.Fatal(err)
	}
	obsActive, _, err := store.EnqueueScorerObservation(ctx, NewScorerObservation{
		TicketID:    tkOld.ID,
		ParentRunID: claimOld.Run.ID,
		ScorerID:    "quality2",
		Harness:     "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteTicket(ctx, tkOld.ID); err != nil {
		t.Fatalf("DeleteTicket with active scorer observation: %v", err)
	}
	if _, err := store.ScorerObservation(ctx, obsOld.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted ticket observation still exists: %v", err)
	}
	if _, err := store.ScorerObservation(ctx, obsActive.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted ticket active observation still exists: %v", err)
	}
	if _, err := store.ScorerSnapshot(ctx, claimOld.Run.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted ticket snapshot still exists: %v", err)
	}
}
