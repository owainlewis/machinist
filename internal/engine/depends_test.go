package engine

import (
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/tickets"
)

func newDepTicket(t *testing.T, e *Engine, dependsOn string) tickets.Ticket {
	t.Helper()
	ticket, _, err := e.Store.CreateTicket(t.Context(), tickets.NewTicket{
		Source: "api", Repo: "owner/repo", Title: "Title", Body: "THE REQUEST",
		Agent: "default", CreatedBy: "alice", SourceKey: "key:" + t.Name() + ":child", DependsOn: dependsOn,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ticket
}

func TestAJobWaitsForItsDependencyToMerge(t *testing.T) {
	e := newEngine(t)
	github := &githubPRs{pr: PR{Number: 42}}
	e.FindPR = github.find
	dep := newTicket(t, e, "api")
	child := newDepTicket(t, e, dep.ID)

	// The dependency is claimed and runs; the child stays queued.
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	request, err := e.Assign(t.Context(), "runner-1", []string{"steps"}, nil, false)
	if err != nil || request == nil || request.TicketID != dep.ID {
		t.Fatalf("request = %v, err = %v; want the dependency claimed first", request, err)
	}
	if err := e.Complete(t.Context(), request.RunID, succeed("pr_ready", "Opened")); err != nil {
		t.Fatal(err)
	}
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if request, err = e.Assign(t.Context(), "runner-1", []string{"steps"}, nil, false); err != nil || request != nil {
		t.Fatalf("request = %v, err = %v; want the child blocked while its dependency's PR is open", request, err)
	}

	// The dependency's PR merges, and the child becomes claimable.
	github.pr = PR{Number: 42, Merged: true, ChangedAt: time.Date(2026, 11, 20, 10, 30, 0, 0, time.UTC)}
	if err := e.CheckPRs(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := ticketOf(t, e, dep.ID); got.State != tickets.StateDone || got.PRState != tickets.PRMerged {
		t.Fatalf("dependency = %+v", got)
	}
	request, err = e.Assign(t.Context(), "runner-1", []string{"steps"}, nil, false)
	if err != nil || request == nil || request.TicketID != child.ID {
		t.Fatalf("request = %v, err = %v; want the child claimed after its dependency merged", request, err)
	}
}

func TestAChildWaitsWhenItsDependencyProducedNothing(t *testing.T) {
	// A dependency that committed nothing ends failed (see
	// TestNoOpJobCannotEndDone), and a failed dependency keeps its child
	// queued: a person reruns the dependency or cancels the child.
	e := newEngine(t)
	dep := newTicket(t, e, "api")
	child := newDepTicket(t, e, dep.ID)
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	request, err := e.Assign(t.Context(), "runner-1", []string{"steps"}, nil, false)
	if err != nil || request == nil || request.TicketID != dep.ID {
		t.Fatalf("request = %v, err = %v", request, err)
	}
	if err := e.Complete(t.Context(), request.RunID, succeed("no_change", "Nothing to do")); err != nil {
		t.Fatal(err)
	}
	if got := ticketOf(t, e, dep.ID); got.State != tickets.StateFailed || got.PRNumber != 0 {
		t.Fatalf("dependency = %+v", got)
	}
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	request, err = e.Assign(t.Context(), "runner-1", []string{"steps"}, nil, false)
	if err != nil || (request != nil && request.TicketID == child.ID) {
		t.Fatalf("request = %v, err = %v; want the child NOT claimed after a dependency that produced nothing", request, err)
	}
}

// A dependency that ends done with no pull request must unblock its child:
// that is the shape every subtask job has now that pipelines can declare
// pull_request: false.
func TestAChildRunsOnceItsDependencyIsDoneWithNoPullRequest(t *testing.T) {
	e := newEngine(t)
	e.Factory.Presets["subtask"] = factory.Preset{Name: "subtask", NoPullRequest: true, Steps: testPreset().Steps}
	dep, _, err := e.Store.CreateTicket(t.Context(), tickets.NewTicket{Source: "api", Repo: "owner/repo", Title: "Title", Body: "REQ", Agent: "subtask", CreatedBy: "alice", SourceKey: "key:dep-" + t.Name()})
	if err != nil {
		t.Fatal(err)
	}
	child := newDepTicket(t, e, dep.ID)
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	request, err := e.Assign(t.Context(), "runner-1", []string{"steps"}, nil, false)
	if err != nil || request == nil || request.TicketID != dep.ID {
		t.Fatalf("request = %v, err = %v", request, err)
	}
	if err := e.Complete(t.Context(), request.RunID, succeed("no_change", "Merged into the task branch.")); err != nil {
		t.Fatal(err)
	}
	got := ticketOf(t, e, dep.ID)
	if got.State != tickets.StateDone || got.PRNumber != 0 {
		t.Fatalf("dependency = %+v, want done with no PR", got)
	}
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	request, err = e.Assign(t.Context(), "runner-1", []string{"steps"}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if request == nil || request.TicketID != child.ID {
		t.Fatalf("request = %v; want the child claimed once the dependency is done with no PR", request)
	}
}
