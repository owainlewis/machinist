package e2e

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

// A real job that pauses at a gate inside a loop, is approved over HTTP, and
// then ends with only the first iteration's children: the restored checkpoint
// carries the loop's break file, so the resumed run breaks the loop instead of
// re-running iterations 2 and 3, as docs/factory.md "How a loop runs" promises.
func TestAGateInsideALoopEndsTheLoopWhenApproved(t *testing.T) {
	s := startWith(t, options{claude: claudeScript, factory: func(t *testing.T, directory string) {
		writeFile(t, filepath.Join(directory, "pipelines", "review-loop.yaml"), `description: A loop that stops at a gate before publishing.
timeout: 30m
steps:
  - name: checkout
    run: checkout.sh
  - name: rev
    loop:
      max_iterations: 3
      on_exhaust: fail
      break_when:
        file: review.json
        key: verdict
        value: accepted
      steps:
        - name: seed
          run: printf '{"verdict":"accepted"}' > "$MACHINIST_DIR/review.json"
        - name: approve
          gate: Ship the first iteration?
  - name: implement
    agent: implement
  - name: publish
    run: publish.sh
  - name: merge-gate
    run: merge-gate.sh
  - name: merge
    run: machinist merge --without-review --require-gate
`, 0o600)
	}})

	ticket := s.createTicketWithPipeline(t, "review-loop")

	waiting := s.waitForState(t, ticket.ID, tickets.StateWaiting)
	if waiting.Gate == nil || waiting.Gate.Step != "rev#1:approve" {
		t.Fatalf("gate = %+v, want the gate step rev#1:approve", waiting.Gate)
	}
	runs, err := s.store.Runs(t.Context(), ticket.ID)
	if err != nil || len(runs) != 1 || runs[0].Status != tickets.RunWaiting {
		t.Fatalf("runs while waiting = %+v, err = %v", runs, err)
	}
	if got := stepStates(runs[0]); got != "checkout=succeeded rev#1:seed=succeeded rev#1:approve="+protocol.StageWaiting+" implement="+protocol.StageSkipped+" publish="+protocol.StageSkipped+" merge-gate="+protocol.StageSkipped+" merge="+protocol.StageSkipped {
		t.Fatalf("waiting run steps = %s", got)
	}

	if status, body := s.call(t, http.MethodPost, "/api/v1/tickets/"+ticket.ID+"/approve", nil); status != http.StatusOK {
		t.Fatalf("approve = %d: %s", status, body)
	}

	s.waitForState(t, ticket.ID, tickets.StateDone)
	if merged := s.github.Merged(); len(merged) != 1 || merged[0] != "7" {
		t.Fatalf("merged = %v", merged)
	}

	runs, err = s.store.Runs(t.Context(), ticket.ID)
	if err != nil || len(runs) != 2 || runs[1].Status != tickets.RunSucceeded {
		t.Fatalf("runs after approval = %+v, err = %v", runs, err)
	}
	resumed := runs[1]
	if resumed.ResumeFromStep != "rev#2:seed" {
		t.Fatalf("resumed run resumed from %q, want rev#2:seed", resumed.ResumeFromStep)
	}
	// The resumed run reaches only iteration 1's children, then the steps
	// after the loop: no rev#2:* or rev#3:* stage ever ran.
	if got := stepStates(resumed); got != "checkout=succeeded rev#1:seed="+protocol.StageSkipped+" rev#1:approve="+protocol.StageSkipped+" implement=succeeded publish=succeeded merge-gate=succeeded merge=succeeded" {
		t.Fatalf("resumed run steps = %s", got)
	}
	for _, stage := range resumed.Stages {
		if strings.HasPrefix(stage.Name, "rev#2:") || strings.HasPrefix(stage.Name, "rev#3:") {
			t.Fatalf("the loop ran a second iteration after the gate: stage %s", stage.Name)
		}
	}
	if view := s.job(t, ticket.ID); view.State != "done" {
		t.Fatalf("job = %+v", view)
	}
}
