package tickets

import "testing"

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
