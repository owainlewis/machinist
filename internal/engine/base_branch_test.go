package engine

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/forge"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestPRStewardTargetsCustomBaseBranch(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mergeState forge.MergeState
		checks     []forge.Check
		updateErr  error
	}{
		{
			name:       "failing check",
			mergeState: forge.MergeReady,
			checks:     []forge.Check{{Name: "ci", State: forge.CheckFail, Link: "https://ci.example.test/1"}},
		},
		{
			name:       "merge conflict",
			mergeState: forge.MergeConflict,
			checks:     []forge.Check{{Name: "ci", State: forge.CheckPending}},
		},
		{
			name:       "UpdateBranch conflict",
			mergeState: forge.MergeBehind,
			checks:     []forge.Check{{Name: "ci", State: forge.CheckPass}},
			updateErr:  errors.New("merge conflict between base and head"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEngine(t)
			e.AutoMerge = true
			e.StewardRetries = 2
			pull := &fakePull{
				pr:     forge.PullRequest{Number: 42, URL: "https://github.com/owner/repo/pull/42", State: "OPEN", MergeState: tc.mergeState, Head: "sha1"},
				checks: tc.checks,
			}
			e.FindPR = func(_ context.Context, _, _ string) (*PR, error) { return &PR{Number: 42}, nil }
			e.PullRequests = func(string, int) ship.Pull { return pull }
			log := &bytes.Buffer{}
			e.Log = log

			ticket, created, err := e.Store.CreateTicket(t.Context(), tickets.NewTicket{
				Source:     "run",
				Repo:       "owner/repo",
				BaseBranch: "release/1.2",
				Title:      "Ship fix",
				Body:       "Ship fix",
				Agent:      "default",
				CreatedBy:  "alice",
				SourceKey:  "run:steward-custom-" + tc.name,
			})
			if err != nil || !created {
				t.Fatalf("CreateTicket: created=%v err=%v", created, err)
			}
			firstRun := assignRun(t, e)
			if firstRun.BaseBranch != "release/1.2" {
				t.Fatalf("firstRun.BaseBranch = %q, want release/1.2", firstRun.BaseBranch)
			}
			completion := succeed(protocol.OutcomeNoChange, "Opened PR")
			completion.Ship = &protocol.Ship{Verdict: ship.Accepted, Head: "sha1"}
			if err := e.Complete(t.Context(), firstRun.RunID, completion); err != nil {
				t.Fatal(err)
			}

			pull.updateErr = tc.updateErr
			checkPRs(t, e)

			got := ticketOf(t, e, ticket.ID)
			if got.State != tickets.StateWorking || got.StewardRetries != 1 {
				t.Fatalf("ticket after steward requeue = %+v", got)
			}

			stewardRun := assignRun(t, e)
			if stewardRun.BaseBranch != "release/1.2" {
				t.Fatalf("stewardRun.BaseBranch = %q, want release/1.2", stewardRun.BaseBranch)
			}
			if !strings.Contains(stewardRun.Prompt, "origin/release/1.2") || !strings.Contains(stewardRun.Prompt, "release/1.2") {
				t.Fatalf("steward prompt must reference custom base ref origin/release/1.2:\n%s", stewardRun.Prompt)
			}
			if strings.Contains(stewardRun.Prompt, "origin/HEAD") || strings.Contains(stewardRun.Prompt, "rebase onto main") {
				t.Fatalf("steward prompt must not hardcode origin/HEAD or main:\n%s", stewardRun.Prompt)
			}
		})
	}
}
