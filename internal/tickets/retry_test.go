package tickets

import (
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
)

// failTurn runs one turn that ends failed and returns the run and the ticket
// after the transition.
func failTurn(t *testing.T, store *Store, ticket Ticket, transition Transition, step string, checkpoint *protocol.Checkpoint) (Run, Ticket) {
	t.Helper()
	claim := claimRun(t, store, ticket)
	run, _, err := store.CompleteRun(t.Context(), RunCompletion{
		RunID:      claim.Run.ID,
		Status:     RunFailed,
		FailedStep: step,
		Checkpoint: checkpoint,
	}, func(Ticket, string) Transition { return transition })
	if err != nil {
		t.Fatalf("CompleteRun = %v", err)
	}
	return claim.Run, run
}

func retryEntries(t *testing.T, store *Store, ticketID string) []Entry {
	t.Helper()
	entries, err := store.Entries(t.Context(), ticketID)
	if err != nil {
		t.Fatal(err)
	}
	retries := []Entry{}
	for _, entry := range entries {
		if entry.Kind == EntryRetry {
			retries = append(retries, entry)
		}
	}
	return retries
}

func TestRetryAfterDelaysTheNextRun(t *testing.T) {
	store := openStore(t)
	now := time.Now().UTC()
	store.SetClock(func() time.Time { return now })
	ticket := createTicket(t, store, "api:retry-delay")

	retryAt := now.Add(30 * time.Second)
	run, ticket := failTurn(t, store, ticket, Transition{State: StateWorking, RetryAfter: &retryAt}, "review", nil)

	if ticket.State != StateWorking {
		t.Fatalf("ticket after a retrying failed turn = %q, want working", ticket.State)
	}
	if ticket.RetryAfter == nil || !ticket.RetryAfter.Equal(retryAt) {
		t.Fatalf("RetryAfter = %v, want %v", ticket.RetryAfter, retryAt)
	}

	awaiting, err := store.TicketsAwaitingRun(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(awaiting) != 0 {
		t.Fatalf("TicketsAwaitingRun = %+v while retry_after is in the future", awaiting)
	}

	now = now.Add(30 * time.Second)
	awaiting, err = store.TicketsAwaitingRun(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(awaiting) != 1 || awaiting[0].ID != ticket.ID {
		t.Fatalf("TicketsAwaitingRun after the deadline = %+v, want the retried ticket", awaiting)
	}

	// Queueing the retry clears the deadline, so the ticket is never held back twice.
	if _, err := store.QueueRun(t.Context(), ticket.ID, "claude"); err != nil {
		t.Fatal(err)
	}
	if got := reload(t, store, ticket.ID).RetryAfter; got != nil {
		t.Fatalf("retry_after after QueueRun = %v, want cleared", got)
	}

	retries := retryEntries(t, store, ticket.ID)
	if len(retries) != 1 {
		t.Fatalf("retry entries = %+v, want one", retries)
	}
	if retries[0].Author != authorMachinist {
		t.Fatalf("retry entry author = %q, want %q", retries[0].Author, authorMachinist)
	}
	for _, want := range []string{run.ID, "review", "30s", "attempt 1"} {
		if !strings.Contains(retries[0].Body, want) {
			t.Fatalf("retry entry body = %q, want it to mention %q", retries[0].Body, want)
		}
	}
}

func TestRetryAfterIsOnlySetByAWorkingTransition(t *testing.T) {
	store := openStore(t)
	now := time.Now().UTC()
	store.SetClock(func() time.Time { return now })
	ticket := createTicket(t, store, "api:retry-not-working")

	retryAt := now.Add(30 * time.Second)
	updated, applied, err := store.Apply(t.Context(), ticket.ID, StateWorking, Transition{State: StateWaiting, RetryAfter: &retryAt})
	if err != nil || !applied {
		t.Fatalf("Apply = applied:%v err:%v", applied, err)
	}
	if updated.RetryAfter != nil {
		t.Fatalf("retry_after on a ticket that stopped working = %v, want nil", updated.RetryAfter)
	}

	updated, applied, err = store.Apply(t.Context(), ticket.ID, StateWaiting, Transition{State: StateWorking, RetryAfter: &retryAt})
	if err != nil || !applied {
		t.Fatalf("Apply = applied:%v err:%v", applied, err)
	}
	if updated.RetryAfter == nil || !updated.RetryAfter.Equal(retryAt) {
		t.Fatalf("retry_after = %v, want %v", updated.RetryAfter, retryAt)
	}
}

// A retry is a machine decision, not a person talking: it does not count as
// input and does not hand the failure-fixer a fresh attempt.
func TestRetryIsNotHumanInputAndKeepsFixerAttempts(t *testing.T) {
	store := openStore(t)
	now := time.Now().UTC()
	store.SetClock(func() time.Time { return now })
	ticket := createTicket(t, store, "api:retry-not-input")

	retryAt := now.Add(45 * time.Second)
	failTurn(t, store, ticket, Transition{State: StateWorking, RetryAfter: &retryAt}, "implement", nil)

	// The request entry was consumed by the one turn that ran. If the retry
	// entry counted as input, this would read 0 instead.
	turns, err := store.TurnsSinceHuman(t.Context(), ticket.ID)
	if err != nil || turns != 1 {
		t.Fatalf("TurnsSinceHuman = %d, err = %v; a retry is not input", turns, err)
	}

	if claimed, err := store.ClaimFixerAttempt(t.Context(), ticket.ID); err != nil || !claimed {
		t.Fatalf("claim fixer attempt = %v, err = %v", claimed, err)
	}
	if _, _, err := store.Apply(t.Context(), ticket.ID, StateWorking, Transition{State: StateWorking, RetryAfter: &retryAt}); err != nil {
		t.Fatal(err)
	}
	if got := reload(t, store, ticket.ID).FixerAttempts; got != 1 {
		t.Fatalf("fixer_attempts after retries = %d, want 1; a retry must not re-arm the fixer", got)
	}

	var touches int
	if err := store.q().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM human_touches WHERE ticket_id=?`, ticket.ID).Scan(&touches); err != nil {
		t.Fatalf("count human_touches: %v", err)
	}
	if touches != 0 {
		t.Fatalf("human_touches = %d, want 0; a retry is not a human touch", touches)
	}

	retries := retryEntries(t, store, ticket.ID)
	if len(retries) != 2 {
		t.Fatalf("retry entries = %+v, want two", retries)
	}
	if !strings.Contains(retries[1].Body, "attempt 2") {
		t.Fatalf("second retry body = %q, want it to say attempt 2", retries[1].Body)
	}
}

// A reply or rerun is a person taking over, so any retry deadline goes with it.
func TestHumanReplyAndRerunClearTheRetryDeadline(t *testing.T) {
	store := openStore(t)
	now := time.Now().UTC()
	store.SetClock(func() time.Time { return now })

	// A ticket only leaves the retry deadline for a reply or rerun when it has
	// stopped working, so seed one directly.
	seedRetry := func(id string) {
		if err := store.inTx(t.Context(), func(tx querier) error {
			_, err := tx.ExecContext(t.Context(), `UPDATE tickets SET state=?,retry_after=? WHERE id=?`, StateFailed, stamp(now.Add(2*time.Minute)), id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if got := reload(t, store, id).RetryAfter; got == nil {
			t.Fatal("seeded retry_after is not readable")
		}
	}

	ticket := createTicket(t, store, "api:reply-clears-retry")
	failTurn(t, store, ticket, Transition{State: StateFailed}, "review", nil)
	seedRetry(ticket.ID)
	if _, err := store.Reply(t.Context(), ticket.ID, "alice", []Comment{{Body: "Try again."}}); err != nil {
		t.Fatal(err)
	}
	if got := reload(t, store, ticket.ID).RetryAfter; got != nil {
		t.Fatalf("retry_after after a reply = %v, want cleared", got)
	}

	ticket = createTicket(t, store, "api:rerun-clears-retry")
	failTurn(t, store, ticket, Transition{State: StateFailed}, "review", &protocol.Checkpoint{FailedStep: "review", HeadSHA: "abc123"})
	seedRetry(ticket.ID)
	if _, err := store.RerunFromStep(t.Context(), ticket.ID, "bob", "review", nil); err != nil {
		t.Fatal(err)
	}
	if got := reload(t, store, ticket.ID).RetryAfter; got != nil {
		t.Fatalf("retry_after after RerunFromStep = %v, want cleared", got)
	}
}

func TestRetryResumesFromTheFailedStepCheckpoint(t *testing.T) {
	store := openStore(t)
	now := time.Now().UTC()
	store.SetClock(func() time.Time { return now })
	ticket := createTicket(t, store, "api:retry-resume")

	retryAt := now.Add(30 * time.Second)
	run, _ := failTurn(t, store, ticket, Transition{State: StateWorking, RetryAfter: &retryAt}, "review",
		&protocol.Checkpoint{FailedStep: "review", HeadSHA: "abc123", BaseRef: "origin/HEAD"})

	checkpoint, err := store.RunCheckpoint(t.Context(), run.ID)
	if err != nil || checkpoint == nil || checkpoint.FailedStep != "review" {
		t.Fatalf("RunCheckpoint = %+v, err = %v; a retry keeps the failed run's checkpoint", checkpoint, err)
	}
	if cpRun, _, err := store.LatestCheckpoint(t.Context(), ticket.ID); err != nil || cpRun != run.ID {
		t.Fatalf("LatestCheckpoint = (%q, %v), want the failed run %q", cpRun, err, run.ID)
	}

	next, err := store.QueueRun(t.Context(), ticket.ID, protocol.StepsHarness)
	if err != nil {
		t.Fatal(err)
	}
	if next.ResumeFromStep != "review" || next.CheckpointRunID != run.ID {
		t.Fatalf("retry run = %+v, want it to resume from review at run %s", next, run.ID)
	}
}

// A step that saved nothing cannot be resumed from, so the retry starts clean.
func TestRetryWithoutACheckpointDoesNotResume(t *testing.T) {
	store := openStore(t)
	now := time.Now().UTC()
	store.SetClock(func() time.Time { return now })
	ticket := createTicket(t, store, "api:retry-no-checkpoint")

	retryAt := now.Add(30 * time.Second)
	if _, _, err := store.CompleteRun(t.Context(), RunCompletion{
		RunID:      claimRun(t, store, ticket).Run.ID,
		Status:     RunTimedOut,
		FailedStep: "implement",
	}, func(Ticket, string) Transition { return Transition{State: StateWorking, RetryAfter: &retryAt} }); err != nil {
		t.Fatal(err)
	}
	next, err := store.QueueRun(t.Context(), ticket.ID, protocol.StepsHarness)
	if err != nil {
		t.Fatal(err)
	}
	if next.ResumeFromStep != "" || next.CheckpointRunID != "" {
		t.Fatalf("retry run = %+v, want no resume state without a checkpoint", next)
	}
}
