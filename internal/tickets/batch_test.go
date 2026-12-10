package tickets

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
)

func TestBatchTicketQueriesMatchSingleTicketMethods(t *testing.T) {
	ctx := t.Context()
	store := openStore(t)

	// Empty inputs return non-nil empty maps cleanly.
	if got, err := store.RunsByTicketIDs(ctx, nil); err != nil || len(got) != 0 {
		t.Fatalf("RunsByTicketIDs(nil) = (%v, %v)", got, err)
	}
	if got, err := store.RequestKeysByTicketIDs(ctx, []string{""}); err != nil || len(got) != 0 {
		t.Fatalf("RequestKeysByTicketIDs(empty) = (%v, %v)", got, err)
	}
	if got, err := store.CurrentStepsByTicketIDs(ctx, nil); err != nil || len(got) != 0 {
		t.Fatalf("CurrentStepsByTicketIDs(nil) = (%v, %v)", got, err)
	}
	if got, err := store.LatestMessagesByTicketIDs(ctx, nil); err != nil || len(got) != 0 {
		t.Fatalf("LatestMessagesByTicketIDs(nil) = (%v, %v)", got, err)
	}

	t1 := createTicket(t, store, "batch:t1")
	t2 := createTicket(t, store, "batch:t2")
	t3 := createTicket(t, store, "batch:t3")

	// t1: completed run with stages, plus a second message.
	if _, err := store.QueueRun(ctx, t1.ID, "claude"); err != nil {
		t.Fatal(err)
	}
	c1, err := store.ClaimRun(ctx, "runner-1", []string{"claude"}, time.Now().Add(time.Hour), nil)
	if err != nil || c1 == nil {
		t.Fatalf("ClaimRun t1: %v", err)
	}
	tokens := int64(500)
	cost := 0.05
	if _, _, err := store.CompleteRun(ctx, RunCompletion{
		RunID:  c1.Run.ID,
		Status: RunSucceeded,
		Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "done"},
		Stages: []protocol.StageResult{{Name: "implement", Kind: "step", State: "succeeded", Tokens: &tokens, Cost: &cost}},
	}, func(Ticket, string) Transition {
		return Transition{State: StateDone, Message: "second message"}
	}); err != nil {
		t.Fatal(err)
	}

	// t2: active running run with progress step.
	if _, err := store.QueueRun(ctx, t2.ID, "claude"); err != nil {
		t.Fatal(err)
	}
	c2, err := store.ClaimRun(ctx, "runner-1", []string{"claude"}, time.Now().Add(time.Hour), nil)
	if err != nil || c2 == nil {
		t.Fatalf("ClaimRun t2: %v", err)
	}
	ev := json.RawMessage(`{"sequence":1,"type":"step.started","message":"name=implement"}`)
	if _, err := store.IngestRunEvents(ctx, c2.Run.ID, []json.RawMessage{ev}); err != nil {
		t.Fatal(err)
	}

	// t3: cancelled with message, no runs.
	if _, err := store.Cancel(ctx, t3.ID, "alice"); err != nil {
		t.Fatal(err)
	}

	ids := []string{t1.ID, t2.ID, t3.ID, t1.ID, ""}
	runsBatch, err := store.RunsByTicketIDs(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	keysBatch, err := store.RequestKeysByTicketIDs(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	stepsBatch, err := store.CurrentStepsByTicketIDs(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	msgsBatch, err := store.LatestMessagesByTicketIDs(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{t1.ID, t2.ID, t3.ID} {
		wantRuns, err := store.Runs(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if len(runsBatch[id]) != len(wantRuns) {
			t.Fatalf("%s: RunsByTicketIDs len=%d, want %d", id, len(runsBatch[id]), len(wantRuns))
		}
		for i := range wantRuns {
			if runsBatch[id][i].ID != wantRuns[i].ID || len(runsBatch[id][i].Stages) != len(wantRuns[i].Stages) {
				t.Fatalf("%s: run[%d] mismatch: got %+v, want %+v", id, i, runsBatch[id][i], wantRuns[i])
			}
		}

		wantKey, err := store.RequestKey(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if keysBatch[id] != wantKey {
			t.Fatalf("%s: RequestKeysByTicketIDs = %q, want %q", id, keysBatch[id], wantKey)
		}

		wantStep, err := store.CurrentStep(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if stepsBatch[id] != wantStep {
			t.Fatalf("%s: CurrentStepsByTicketIDs = %q, want %q", id, stepsBatch[id], wantStep)
		}

		wantMsg, err := store.LatestMessage(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if msgsBatch[id] != wantMsg {
			t.Fatalf("%s: LatestMessagesByTicketIDs = %q, want %q", id, msgsBatch[id], wantMsg)
		}
	}
}
