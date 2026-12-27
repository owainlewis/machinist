package controlplane

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestRerunFromStepHTTP(t *testing.T) {
	f := newFixture(t)
	loaded := &factory.Factory{
		Presets: map[string]factory.Preset{
			"default": {
				Name: "default",
				Steps: []runner.Step{
					{Name: "checkout", Run: "true"},
					{Name: "implement", Run: "true"},
					{Name: "review", Run: "true"},
					{Name: "publish", Run: "true"},
				},
			},
		},
		Files: map[string]string{},
	}
	f.server.factory = loaded
	f.server.engine.Factory = loaded

	ticket := f.assign(t, "resume-1")
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	run1, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || run1 == nil {
		t.Fatalf("run1 = %+v, err = %v", run1, err)
	}

	// Complete run1 as failed at review with a checkpoint.
	completion := protocol.Completion{
		State:      tickets.RunFailed,
		Error:      "step review: exit 1",
		FailedStep: "review",
		Checkpoint: &protocol.Checkpoint{
			FailedStep: "review",
			HeadSHA:    "1111111",
			Patch:      []byte("patch-data"),
			ControlFiles: map[string]string{
				"assumptions.md": "private checkpoint notes",
				"review.json":    `{"verdict":"revision_needed","summary":"Missing coverage","extra":"private data","findings":[{"file":"run.go","line":12,"text":"Cover retries"},{"text":"already fixed","addressed":true}]}`,
			},
		},
		Stages: []protocol.StageResult{
			{Name: "checkout", Kind: "step", State: "succeeded"},
			{Name: "implement", Kind: "step", State: "succeeded"},
			{Name: "review", Kind: "step", State: "failed", Error: "exit 1"},
			{Name: "publish", Kind: "step", State: protocol.StageSkipped},
		},
	}
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+run1.RunID+"/complete", f.token, completion); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete status = %d: %s", resp.StatusCode, body)
	}

	// Ticket detail exposes failed_step and checkpoint=true on the run.
	resp, body := f.call(t, http.MethodGet, "/api/v1/tickets/"+ticket.ID, f.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get ticket status = %d: %s", resp.StatusCode, body)
	}
	var detail struct {
		Runs []tickets.Run `json:"runs"`
	}
	if err := json.Unmarshal(body, &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Runs) != 1 || detail.Runs[0].FailedStep != "review" || !detail.Runs[0].Checkpoint {
		t.Fatalf("runs = %+v", detail.Runs)
	}

	for _, want := range []string{`"verdict":"revision_needed"`, "Missing coverage", "Cover retries", "run.go"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("missing review %q in %s", want, body)
		}
	}
	for _, private := range []string{"private checkpoint notes", "patch-data", "private data", "already fixed"} {
		if strings.Contains(string(body), private) {
			t.Fatalf("unexpected checkpoint field %q", private)
		}
	}
	// Job operators can inspect the review that informs their retry decision.
	// Read-only viewers/tokens retain job access without new checkpoint data.
	readToken, err := f.store.CreateScopedToken(t.Context(), "review-reader", tickets.RoleOperator, tickets.ScopeRead)
	if err != nil {
		t.Fatal(err)
	}
	runToken, err := f.store.CreateScopedToken(t.Context(), "review-operator", tickets.RoleOperator, tickets.ScopeRun)
	if err != nil {
		t.Fatal(err)
	}
	runnerToken, err := f.store.CreateToken(t.Context(), "review-runner", tickets.RoleRunner)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		token string
		want  int
		show  bool
	}{{readToken, http.StatusOK, false}, {runToken, http.StatusOK, true}, {runnerToken, http.StatusForbidden, false}, {"", http.StatusUnauthorized, false}} {
		resp, body := f.call(t, http.MethodGet, "/api/v1/tickets/"+ticket.ID, tc.token, nil)
		if resp.StatusCode != tc.want || strings.Contains(string(body), "Missing coverage") != tc.show {
			t.Fatalf("review scope status=%d want=%d", resp.StatusCode, tc.want)
		}
	}

	rerunPath := "/api/v1/tickets/" + ticket.ID + "/rerun"

	// Invalid from_step values return 400 Bad Request.
	for _, tc := range []struct {
		step string
		want string
	}{
		{"checkout", "cannot resume from step"},
		{"nonexistent", "is not in pipeline"},
		{"publish", "after failed step"},
	} {
		resp, body := f.call(t, http.MethodPost, rerunPath, f.token, map[string]string{"from_step": tc.step})
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), tc.want) {
			t.Fatalf("from_step=%q: status=%d body=%s", tc.step, resp.StatusCode, body)
		}
	}

	// Valid from_step="review" succeeds and queues a resumed run carrying the checkpoint.
	resp, body = f.call(t, http.MethodPost, rerunPath, f.token, map[string]string{"from_step": "review"})
	if resp.StatusCode != http.StatusOK || decodeTicket(t, body).State != tickets.StateWorking {
		t.Fatalf("rerun from_step status = %d: %s", resp.StatusCode, body)
	}
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, fresh := f.call(t, http.MethodGet, "/api/v1/tickets/"+ticket.ID, f.token, nil)
	if strings.Contains(string(fresh), "Missing coverage") {
		t.Fatal("stale review after rerun")
	}
	run2, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || run2 == nil {
		t.Fatalf("run2 = %+v, err = %v", run2, err)
	}
	if run2.ResumeFromStep != "review" || run2.Checkpoint == nil || string(run2.Checkpoint.Patch) != "patch-data" {
		t.Fatalf("run2 = %+v", run2)
	}

	// Complete run2 as failed WITHOUT a checkpoint (e.g. checkout failed).
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+run2.RunID+"/complete", f.token, protocol.Completion{
		State:      tickets.RunFailed,
		Error:      "step checkout: exit 1",
		FailedStep: "checkout",
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete run2 status = %d: %s", resp.StatusCode, body)
	}

	_, latest := f.call(t, http.MethodGet, "/api/v1/tickets/"+ticket.ID, runToken, nil)
	if strings.Contains(string(latest), "Missing coverage") {
		t.Fatal("old review after newer failed run without checkpoint")
	}

	// Asking for from_step when no checkpoint exists returns 400.
	resp, body = f.call(t, http.MethodPost, rerunPath, f.token, map[string]string{"from_step": "review"})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "checkpoint") {
		t.Fatalf("expected 400 without checkpoint, got %d: %s", resp.StatusCode, body)
	}

	// Calling POST /rerun with NO body preserves full-from-start rerun behavior.
	resp, body = f.call(t, http.MethodPost, rerunPath, f.token, nil)
	if resp.StatusCode != http.StatusOK || decodeTicket(t, body).State != tickets.StateWorking {
		t.Fatalf("full rerun status = %d: %s", resp.StatusCode, body)
	}
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	run3, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || run3 == nil {
		t.Fatalf("run3 = %+v, err = %v", run3, err)
	}
	if run3.ResumeFromStep != "" || run3.Checkpoint != nil {
		t.Fatalf("expected full rerun without resume state, got %+v", run3)
	}
}

func TestRerunWhileWaitingReturnsConflict(t *testing.T) {
	f := newFixture(t)
	ticket := f.assign(t, "waiting-rerun")
	if _, _, err := f.store.Apply(t.Context(), ticket.ID, tickets.StateWorking, tickets.Transition{
		State: tickets.StateWaiting,
		Gate:  &tickets.Gate{Step: "approve", Message: "Proceed?"},
	}); err != nil {
		t.Fatal(err)
	}

	rerunPath := "/api/v1/tickets/" + ticket.ID + "/rerun"
	if resp, body := f.call(t, http.MethodPost, rerunPath, f.token, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("full rerun while waiting: status=%d body=%s, want 409", resp.StatusCode, body)
	}
	if resp, body := f.call(t, http.MethodPost, rerunPath, f.token, map[string]string{"from_step": "implement"}); resp.StatusCode != http.StatusConflict {
		t.Fatalf("rerun from_step while waiting: status=%d body=%s, want 409", resp.StatusCode, body)
	}
}

func TestResumedFailureSuppressesInheritedReview(t *testing.T) {
	f := newFixture(t)
	loaded := &factory.Factory{Presets: map[string]factory.Preset{"default": {Name: "default", Steps: []runner.Step{{Name: "checkout", Run: "true"}, {Name: "review", Run: "true"}}}}, Files: map[string]string{}}
	f.server.factory = loaded
	f.server.engine.Factory = loaded
	ticket := f.assign(t, "resume-inherited-review")
	path := "/api/v1/tickets/" + ticket.ID
	old := `{"verdict":"revision_needed","summary":"Old review"}`
	changed := `{"verdict":"revision_needed","summary":"Fresh review"}`
	var priorRunID string
	for i, tc := range []struct {
		raw, want string
		resume    bool
	}{{old, "Old review", false}, {old, "", true}, {changed, "", true}, {changed, "Fresh review", false}, {changed, "", true}} {
		if i > 0 {
			var request any
			if tc.resume {
				request = map[string]string{"from_step": "review"}
			}
			if resp, body := f.call(t, http.MethodPost, path+"/rerun", f.token, request); resp.StatusCode != http.StatusOK {
				t.Fatalf("rerun %d status=%d %s", i, resp.StatusCode, body)
			}
		}
		if err := f.server.engine.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		run, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
		if err != nil || run == nil {
			t.Fatalf("run %d %+v %v", i, run, err)
		}
		if tc.resume != (run.Checkpoint != nil) {
			t.Fatal("unexpected restored source checkpoint")
		}
		completion := protocol.Completion{State: tickets.RunFailed, Error: "review exit 1", FailedStep: "review", Checkpoint: &protocol.Checkpoint{FailedStep: "review", HeadSHA: "1111111", ControlFiles: map[string]string{"review.json": tc.raw}}}
		if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+run.RunID+"/complete", f.token, completion); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("complete %d status=%d %s", i, resp.StatusCode, body)
		}
		// The existing retention policy drops old checkpoints at completion,
		// so even changed bytes after resume cannot prove a fresh review.
		if tc.resume {
			if _, err := f.store.CheckpointControlFile(t.Context(), priorRunID, "review.json"); err != tickets.ErrNotFound {
				t.Fatalf("source retained unexpectedly: %v", err)
			}
		}
		priorRunID = run.RunID
		resp, body := f.call(t, http.MethodGet, path, f.token, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("detail status=%d", resp.StatusCode)
		}
		var detail struct {
			Review *struct {
				Summary string `json:"summary"`
			} `json:"review"`
		}
		if err := json.Unmarshal(body, &detail); err != nil {
			t.Fatal(err)
		}
		got := ""
		if detail.Review != nil {
			got = detail.Review.Summary
		}
		if got != tc.want {
			t.Fatalf("run %d review=%q want=%q", i, got, tc.want)
		}
	}
}
