package tickets

import (
	"testing"
)

func TestFixerAttemptIsClaimedOnceAndResetByRerun(t *testing.T) {
	store := openStore(t)
	ticket := createTicket(t, store, "fixer-claim")
	ticket, _, err := store.CompleteRun(t.Context(), RunCompletion{RunID: claimRun(t, store, ticket).Run.ID, Status: RunFailed}, completeTo(StateFailed))
	if err != nil {
		t.Fatal(err)
	}

	claimed, err := store.ClaimFixerAttempt(t.Context(), ticket.ID)
	if err != nil || !claimed {
		t.Fatalf("first claim = %v, err = %v", claimed, err)
	}
	claimed, err = store.ClaimFixerAttempt(t.Context(), ticket.ID)
	if err != nil || claimed {
		t.Fatalf("second claim = %v, err = %v; the attempt must be claimable once", claimed, err)
	}
	if got := reload(t, store, ticket.ID).FixerAttempts; got != 1 {
		t.Fatalf("fixer_attempts = %d, want 1", got)
	}

	// A human rerun gives the fixer its attempt back, like steward_retries.
	if _, err := store.Rerun(t.Context(), ticket.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	if got := reload(t, store, ticket.ID).FixerAttempts; got != 0 {
		t.Fatalf("fixer_attempts after rerun = %d, want 0", got)
	}
	claimed, err = store.ClaimFixerAttempt(t.Context(), ticket.ID)
	if err != nil || !claimed {
		t.Fatalf("claim after rerun = %v, err = %v", claimed, err)
	}
}

// The fixer reruns a failed job with its own token. That rerun must not wipe
// the claim it just took, or the next poll claims again and reruns a broken
// job forever.
func TestFixerRerunKeepsTheFixerClaim(t *testing.T) {
	store := openStore(t)
	ticket := createTicket(t, store, "fixer-rerun-keeps-claim")
	if _, _, err := store.CompleteRun(t.Context(), RunCompletion{RunID: claimRun(t, store, ticket).Run.ID, Status: RunFailed}, completeTo(StateFailed)); err != nil {
		t.Fatal(err)
	}
	if claimed, err := store.ClaimFixerAttempt(t.Context(), ticket.ID); err != nil || !claimed {
		t.Fatalf("claim = %v, err = %v", claimed, err)
	}
	if _, err := store.Rerun(t.Context(), ticket.ID, "fixer"); err != nil {
		t.Fatal(err)
	}
	if got := reload(t, store, ticket.ID).FixerAttempts; got != 1 {
		t.Fatalf("fixer_attempts after the fixer's own rerun = %d, want 1", got)
	}
	if claimed, err := store.ClaimFixerAttempt(t.Context(), ticket.ID); err != nil || claimed {
		t.Fatalf("claim after fixer rerun = %v, err = %v; the fixer must stay capped", claimed, err)
	}
}

// A person who fixed the cause gets the fixer's attempt back, so the fixer can
// try once more on the repaired job.
func TestHumanRerunRearmsTheFixer(t *testing.T) {
	store := openStore(t)
	ticket := createTicket(t, store, "human-rerun-rearms-fixer")
	if _, _, err := store.CompleteRun(t.Context(), RunCompletion{RunID: claimRun(t, store, ticket).Run.ID, Status: RunFailed}, completeTo(StateFailed)); err != nil {
		t.Fatal(err)
	}
	if claimed, err := store.ClaimFixerAttempt(t.Context(), ticket.ID); err != nil || !claimed {
		t.Fatalf("claim = %v, err = %v", claimed, err)
	}
	if _, err := store.Rerun(t.Context(), ticket.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	if got := reload(t, store, ticket.ID).FixerAttempts; got != 0 {
		t.Fatalf("fixer_attempts after a human rerun = %d, want 0", got)
	}
	if claimed, err := store.ClaimFixerAttempt(t.Context(), ticket.ID); err != nil || !claimed {
		t.Fatalf("claim after human rerun = %v, err = %v", claimed, err)
	}
}

func TestReleaseFixerAttemptOnlyUndoesAnUnactedClaim(t *testing.T) {
	store := openStore(t)
	ticket := createTicket(t, store, "fixer-release")
	if _, err := store.ClaimFixerAttempt(t.Context(), ticket.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.ReleaseFixerAttempt(t.Context(), ticket.ID); err != nil {
		t.Fatal(err)
	}
	if got := reload(t, store, ticket.ID).FixerAttempts; got != 0 {
		t.Fatalf("fixer_attempts = %d, want 0 after release", got)
	}
	claimed, err := store.ClaimFixerAttempt(t.Context(), ticket.ID)
	if err != nil || !claimed {
		t.Fatalf("claim after release = %v, err = %v", claimed, err)
	}
}

func TestAddNoteLandsInTheTicketHistoryWithoutTouchingTheJob(t *testing.T) {
	store := openStore(t)
	ticket := createTicket(t, store, "fixer-note")
	before := reload(t, store, ticket.ID)

	if err := store.AddNote(t.Context(), ticket.ID, "fixer", "fixer: retrying (infra: timeout)"); err != nil {
		t.Fatal(err)
	}
	if err := store.AddNote(t.Context(), "missing-ticket", "fixer", "x"); err == nil {
		t.Fatal("AddNote on a missing ticket must fail")
	}

	entries, err := store.Entries(t.Context(), ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	var notes []Entry
	for _, entry := range entries {
		if entry.Kind == EntryFixer {
			notes = append(notes, entry)
		}
	}
	if len(notes) != 1 || notes[0].Author != "fixer" || notes[0].Body != "fixer: retrying (infra: timeout)" {
		t.Fatalf("notes = %+v", notes)
	}
	after := reload(t, store, ticket.ID)
	if after.State != before.State || after.UpdatedAt != before.UpdatedAt {
		t.Fatalf("note must not mutate the ticket: before=%+v after=%+v", before, after)
	}
}
