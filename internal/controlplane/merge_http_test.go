package controlplane

import (
	"net/http"
	"testing"

	"github.com/owainlewis/machinist/internal/tickets"
)

// TestMergeTicketHTTP covers the job-page Merge button's endpoint: a held
// pr_ready job merges its open pull request through GitHub, and jobs without
// an open pull request are refused.
func TestMergeTicketHTTP(t *testing.T) {
	f := newFixture(t)
	job := f.run(t, "merge-me")

	// A job with no pull request cannot be merged.
	if resp, body := f.call(t, http.MethodPost, "/api/v1/tickets/"+job.ID+"/merge", f.token, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("merge without PR = %d: %s", resp.StatusCode, body)
	}

	current, err := f.store.Ticket(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, applied, err := f.store.Apply(t.Context(), job.ID, current.State, tickets.Transition{State: tickets.StatePRReady, PRNumber: 91}); err != nil || !applied {
		t.Fatalf("move to pr_ready: applied=%v err=%v", applied, err)
	}
	f.github.SetBranchPR("machinist/merge-me", 91, "OPEN", false)

	resp, body := f.call(t, http.MethodPost, "/api/v1/tickets/"+job.ID+"/merge", f.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("merge = %d: %s", resp.StatusCode, body)
	}
	if merged := f.github.Merged(); len(merged) != 1 || merged[0] != "91" {
		t.Fatalf("merged = %v, want [91]", merged)
	}
}