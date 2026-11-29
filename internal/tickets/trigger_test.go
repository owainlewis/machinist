package tickets

import (
	"maps"
	"testing"
	"time"
)

func TestParentTicketIDMergeSHAAndChildTickets(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()

	parent, created, err := store.CreateTicket(ctx, NewTicket{
		Source:    "run",
		Origin:    OriginAPI,
		Repo:      "owner/repo",
		Title:     "Ship feature",
		Body:      "Ship feature",
		Agent:     "feature",
		CreatedBy: "alice",
		SourceKey: "run:parent-1",
	})
	if err != nil || !created {
		t.Fatalf("create parent: created=%v err=%v", created, err)
	}

	child1, created, err := store.CreateTicket(ctx, NewTicket{
		Source:         "trigger",
		Origin:         OriginTrigger,
		Repo:           "owner/repo",
		Title:          "Ship feature",
		Body:           "Ship feature",
		Agent:          "gpu-tests",
		ParentTicketID: parent.ID,
		CreatedBy:      "trigger",
		SourceKey:      "trigger:run_1:start-tests",
	})
	if err != nil || !created {
		t.Fatalf("create child1: created=%v err=%v", created, err)
	}
	if child1.Origin != OriginTrigger || child1.ParentTicketID != parent.ID || child1.MergeSHA != "" {
		t.Fatalf("child1 = %+v", child1)
	}

	child2, created, err := store.CreateTicket(ctx, NewTicket{
		Source:         "trigger",
		Origin:         OriginTrigger,
		Repo:           "owner/repo",
		Title:          "Ship feature",
		Body:           "Ship feature",
		Agent:          "deploy",
		ParentTicketID: parent.ID,
		MergeSHA:       "deadbeef1234",
		CreatedBy:      "trigger",
		SourceKey:      "trigger:run_1:start-deploy",
	})
	if err != nil || !created {
		t.Fatalf("create child2: created=%v err=%v", created, err)
	}
	if child2.MergeSHA != "deadbeef1234" || child2.ParentTicketID != parent.ID {
		t.Fatalf("child2 = %+v", child2)
	}

	// Unrelated ticket should not appear in parent's children.
	if _, _, err := store.CreateTicket(ctx, NewTicket{
		Source:    "run",
		Origin:    OriginAPI,
		Repo:      "owner/repo",
		Title:     "Unrelated",
		Body:      "Unrelated",
		Agent:     "default",
		CreatedBy: "bob",
		SourceKey: "run:unrelated",
	}); err != nil {
		t.Fatal(err)
	}

	children, err := store.ChildTickets(ctx, parent.ID)
	if err != nil {
		t.Fatalf("ChildTickets: %v", err)
	}
	if len(children) != 2 || children[0].ID != child1.ID || children[1].ID != child2.ID {
		t.Fatalf("children = %+v, want [%s, %s]", children, child1.ID, child2.ID)
	}
	if children[1].MergeSHA != "deadbeef1234" {
		t.Fatalf("children[1].MergeSHA = %q, want deadbeef1234", children[1].MergeSHA)
	}

	empty, err := store.ChildTickets(ctx, "")
	if err != nil || len(empty) != 0 {
		t.Fatalf("ChildTickets(\"\") = %v, %v", empty, err)
	}
}

func TestPendingTriggersAtomicWithCompleteRunSetPRStateAndSetShipping(t *testing.T) {
	ctx := t.Context()

	t.Run("CompleteRun persists triggers atomically and MarkTriggerDelivered is idempotent", func(t *testing.T) {
		store := openStore(t)
		parent := createTicket(t, store, "pt-complete")
		claim := claimRun(t, store, parent)

		wantVars := map[string]string{"environment": "staging", "region": "us-east-1"}
		_, transitioned, err := store.CompleteRun(ctx, RunCompletion{
			RunID:  claim.Run.ID,
			Status: RunSucceeded,
		}, func(_ Ticket, _ string) Transition {
			return Transition{
				State: StateDone,
				Triggers: []PendingTrigger{
					{
						SourceKey:      "trigger:" + claim.Run.ID + ":step-b",
						ParentTicketID: parent.ID,
						Preset:         "deploy",
						Repo:           parent.Repo,
						Prompt:         "Deploy B",
						Vars:           wantVars,
						SourceURL:      "https://example.test/#/jobs/" + parent.ID,
						CreatedBy:      OriginTrigger,
					},
					{
						SourceKey:      "trigger:" + claim.Run.ID + ":step-a",
						ParentTicketID: parent.ID,
						Preset:         "notify",
						Repo:           parent.Repo,
						Prompt:         "Notify A",
						CreatedBy:      OriginTrigger,
					},
				},
			}
		})
		if err != nil || !transitioned {
			t.Fatalf("CompleteRun: transitioned=%v err=%v", transitioned, err)
		}

		// Insertion order is preserved (step-b before step-a).
		pending, err := store.PendingTriggers(ctx)
		if err != nil || len(pending) != 2 {
			t.Fatalf("PendingTriggers = %+v, err = %v", pending, err)
		}
		if pending[0].SourceKey != "trigger:"+claim.Run.ID+":step-b" || !maps.Equal(pending[0].Vars, wantVars) || pending[0].SourceURL != "https://example.test/#/jobs/"+parent.ID {
			t.Fatalf("pending[0] = %+v", pending[0])
		}
		if pending[1].SourceKey != "trigger:"+claim.Run.ID+":step-a" || pending[1].Preset != "notify" {
			t.Fatalf("pending[1] = %+v", pending[1])
		}

		// Mark first delivered; only second remains.
		if err := store.MarkTriggerDelivered(ctx, pending[0].SourceKey); err != nil {
			t.Fatalf("MarkTriggerDelivered: %v", err)
		}
		remaining, err := store.PendingTriggersForParent(ctx, parent.ID)
		if err != nil || len(remaining) != 1 || remaining[0].SourceKey != pending[1].SourceKey {
			t.Fatalf("remaining = %+v, err = %v", remaining, err)
		}

		// DeleteTicket removes remaining pending triggers for the deleted parent.
		if err := store.DeleteTicket(ctx, parent.ID); err != nil {
			t.Fatalf("DeleteTicket: %v", err)
		}
		afterDelete, err := store.PendingTriggers(ctx)
		if err != nil || len(afterDelete) != 0 {
			t.Fatalf("PendingTriggers after DeleteTicket = %+v, err = %v", afterDelete, err)
		}
	})

	t.Run("SetPRState persists on_merge triggers only on non-cancelled PRMerged", func(t *testing.T) {
		store := openStore(t)
		now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

		// Active PRMerged persists trigger.
		tk1 := createTicket(t, store, "pt-pr-merged")
		if _, _, err := store.Apply(ctx, tk1.ID, StateWorking, Transition{State: StatePRReady, PRNumber: 10}); err != nil {
			t.Fatal(err)
		}
		listed1, err := store.Ticket(ctx, tk1.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, same, err := store.SetPRState(ctx, listed1, PRUpdate{
			Number: 10,
			State:  PRMerged,
			At:     now,
			Triggers: []PendingTrigger{{
				SourceKey:      "on_merge:" + tk1.ID + ":0:deploy",
				ParentTicketID: tk1.ID,
				Preset:         "deploy",
				Repo:           tk1.Repo,
				Prompt:         "Deploy merged PR",
				MergeSHA:       "deadbeef",
				CreatedBy:      OriginTrigger,
			}},
		})
		if err != nil || !same {
			t.Fatalf("SetPRState merged: same=%v err=%v", same, err)
		}

		// Cancelled ticket whose PR merges must NOT persist triggers.
		tk2 := createTicket(t, store, "pt-pr-cancelled")
		if _, _, err := store.Apply(ctx, tk2.ID, StateWorking, Transition{State: StatePRReady, PRNumber: 11}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Cancel(ctx, tk2.ID, "alice"); err != nil {
			t.Fatal(err)
		}
		listed2, err := store.Ticket(ctx, tk2.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, same, err = store.SetPRState(ctx, listed2, PRUpdate{
			Number: 11,
			State:  PRMerged,
			At:     now,
			Triggers: []PendingTrigger{{
				SourceKey:      "on_merge:" + tk2.ID + ":0:deploy",
				ParentTicketID: tk2.ID,
				Preset:         "deploy",
				Repo:           tk2.Repo,
				Prompt:         "Should not persist",
				CreatedBy:      OriginTrigger,
			}},
		})
		if err != nil || !same {
			t.Fatalf("SetPRState cancelled: same=%v err=%v", same, err)
		}

		// Closed PR must NOT persist triggers.
		tk3 := createTicket(t, store, "pt-pr-closed")
		if _, _, err := store.Apply(ctx, tk3.ID, StateWorking, Transition{State: StatePRReady, PRNumber: 12}); err != nil {
			t.Fatal(err)
		}
		listed3, err := store.Ticket(ctx, tk3.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, same, err = store.SetPRState(ctx, listed3, PRUpdate{
			Number: 12,
			State:  PRClosed,
			At:     now,
			Triggers: []PendingTrigger{{
				SourceKey:      "on_merge:" + tk3.ID + ":0:deploy",
				ParentTicketID: tk3.ID,
				Preset:         "deploy",
				Repo:           tk3.Repo,
				Prompt:         "Should not persist",
				CreatedBy:      OriginTrigger,
			}},
		})
		if err != nil || !same {
			t.Fatalf("SetPRState closed: same=%v err=%v", same, err)
		}

		pending, err := store.PendingTriggers(ctx)
		if err != nil || len(pending) != 1 || pending[0].ParentTicketID != tk1.ID || pending[0].MergeSHA != "deadbeef" {
			t.Fatalf("PendingTriggers = %+v, err = %v", pending, err)
		}
	})

	t.Run("SetShipping persists on_merge triggers only on Merged", func(t *testing.T) {
		store := openStore(t)
		now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

		tk := createTicket(t, store, "pt-shipping")
		if _, _, err := store.Apply(ctx, tk.ID, StateWorking, Transition{
			State:    StatePRReady,
			PRNumber: 20,
			Shipping: `{"head":"sha1"}`,
		}); err != nil {
			t.Fatal(err)
		}
		listed, err := store.Ticket(ctx, tk.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, changed, err := store.SetShipping(ctx, listed, Shipped{
			Merged: true,
			At:     now,
			Triggers: []PendingTrigger{{
				SourceKey:      "on_merge:" + tk.ID + ":0:deploy",
				ParentTicketID: tk.ID,
				Preset:         "deploy",
				Repo:           tk.Repo,
				Prompt:         "Auto-merged",
				MergeSHA:       "cafebabe",
				CreatedBy:      OriginTrigger,
			}},
		})
		if err != nil || !changed {
			t.Fatalf("SetShipping merged: changed=%v err=%v", changed, err)
		}

		pending, err := store.PendingTriggers(ctx)
		if err != nil || len(pending) != 1 || pending[0].MergeSHA != "cafebabe" {
			t.Fatalf("PendingTriggers = %+v, err = %v", pending, err)
		}
	})
}
