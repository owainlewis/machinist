package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestMissingGitHubTokenPreflightFailureTerminatesWithoutPRLookup(t *testing.T) {
	e := newEngine(t)
	ticket := newTicket(t, e, "api")
	lookups := 0
	e.FindPR = func(context.Context, string, string) (*PR, error) {
		lookups++
		return nil, errors.New("GitHub authentication unavailable")
	}
	request := assignRun(t, e)
	err := e.Complete(t.Context(), request.RunID, protocol.Completion{State: tickets.RunFailed, Error: runner.ErrNoGitHubToken.Error()})
	if err != nil {
		t.Fatalf("pre-execution failure could not be recorded: %v", err)
	}
	if lookups != 0 {
		t.Fatalf("GitHub looked up despite pre-execution missing credentials: %d", lookups)
	}
	if got := state(t, e, ticket.ID); got != tickets.StateFailed {
		t.Fatalf("state = %s", got)
	}
	run, err := e.Store.Run(t.Context(), request.RunID)
	if err != nil || run.Status != tickets.RunFailed || run.EndedAt == nil {
		t.Fatalf("run = %+v err=%v", run, err)
	}
	entries, err := e.Store.Entries(t.Context(), ticket.ID)
	if err != nil || len(entries) == 0 || !strings.Contains(entries[len(entries)-1].Body, "no GitHub token") || !strings.Contains(entries[len(entries)-1].Body, "GitHub PR state was not checked") {
		t.Fatalf("entries=%+v err=%v", entries, err)
	}
}

func TestMissingGitHubTokenMessageDoesNotSkipPRLookupForOtherCompletions(t *testing.T) {
	for _, tc := range []struct {
		name       string
		completion protocol.Completion
	}{
		{"success", protocol.Completion{State: tickets.RunSucceeded, Error: runner.ErrNoGitHubToken.Error(), Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "No change"}}},
		{"failed with stage evidence", protocol.Completion{State: tickets.RunFailed, Error: runner.ErrNoGitHubToken.Error(), Stages: []protocol.StageResult{{Name: "publish", State: tickets.RunFailed}}}},
		{"failed with saved patch", protocol.Completion{State: tickets.RunFailed, Error: runner.ErrNoGitHubToken.Error(), Patch: []byte("fixture patch")}},
		{"unrelated failure", protocol.Completion{State: tickets.RunFailed, Error: "some other failure"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEngine(t)
			ticket := newTicket(t, e, "api")
			lookups := 0
			lookupErr := errors.New("GitHub unavailable")
			e.FindPR = func(context.Context, string, string) (*PR, error) { lookups++; return nil, lookupErr }
			r := assignRun(t, e)
			if err := e.Complete(t.Context(), r.RunID, tc.completion); !errors.Is(err, lookupErr) {
				t.Fatalf("completion error = %v", err)
			}
			if lookups != 1 || state(t, e, ticket.ID) != tickets.StateWorking {
				t.Fatalf("lookup=%d state=%s", lookups, state(t, e, ticket.ID))
			}
		})
	}
}

func TestMissingCredentialFailureKeepsKnownPRAndRejectsReplay(t *testing.T) {
	e := newEngine(t)
	ticket := newTicket(t, e, "api")
	r := assignRun(t, e)
	if _, changed, err := e.Store.Apply(t.Context(), ticket.ID, tickets.StateWorking, tickets.Transition{State: tickets.StateWorking, PRNumber: 42}); err != nil || !changed {
		t.Fatalf("attach prior PR: changed=%v err=%v", changed, err)
	}
	lookups := 0
	e.FindPR = func(context.Context, string, string) (*PR, error) {
		lookups++
		return nil, errors.New("GitHub authentication unavailable")
	}
	completion := protocol.Completion{State: tickets.RunFailed, Error: runner.ErrNoGitHubToken.Error()}
	if err := e.Complete(t.Context(), r.RunID, completion); err != nil {
		t.Fatal(err)
	}
	got, err := e.Store.Ticket(t.Context(), ticket.ID)
	if err != nil || got.State != tickets.StateFailed || got.PRNumber != 42 || got.Shipping != "" || lookups != 0 {
		t.Fatalf("ticket=%+v lookups=%d err=%v", got, lookups, err)
	}
	if err := e.Complete(t.Context(), r.RunID, completion); !errors.Is(err, tickets.ErrRunNotActive) {
		t.Fatalf("replay error=%v", err)
	}
}
