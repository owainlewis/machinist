package controlplane

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestReviewFeedbackUsesJobReadAudience(t *testing.T) {
	of := newOAuthFixture(t, "github:boss")
	if err := of.store.AddProject(t.Context(), "owner/repo", "boss"); err != nil {
		t.Fatal(err)
	}
	of.gh.setIdentity(1, "boss", "Boss", "https://avatars.githubusercontent.com/u/1", []map[string]any{{"email": "boss@team.example", "primary": true, "verified": true}})
	_, admin := of.doOAuthLogin(t, "/", nil)
	_, member := of.createUserWithSession(t, 2, "dev", "dev@team.example", tickets.UserRoleMember)
	_, viewer := of.createUserWithSession(t, 3, "obs", "obs@team.example", tickets.UserRoleViewer)
	makeToken := func(name, role, scope string) string {
		t.Helper()
		tok, err := of.store.CreateScopedToken(t.Context(), name, role, scope)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	readToken := makeToken("review-read", tickets.RoleOperator, tickets.ScopeRead)
	runToken := makeToken("review-run", tickets.RoleOperator, tickets.ScopeRun)
	fullToken := makeToken("review-full", tickets.RoleOperator, tickets.ScopeAll)
	runnerToken, err := of.store.CreateToken(t.Context(), "review-runner", tickets.RoleRunner)
	if err != nil {
		t.Fatal(err)
	}
	otherStore := openTestStore(t)
	foreignToken, err := otherStore.CreateScopedToken(t.Context(), "foreign-instance", tickets.RoleOperator, tickets.ScopeAll)
	if err != nil {
		t.Fatal(err)
	}
	rec := of.doReq(http.MethodPost, "/machinist/run", nil, runToken, map[string]any{"key": "review-audience", "preset": "default", "vars": map[string]string{"repo": "owner/repo"}, "prompt": "Review audience fixture"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create=%d %s", rec.Code, rec.Body.String())
	}
	var created job
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if _, err := of.store.QueueRun(t.Context(), created.ID, protocol.StepsHarness); err != nil {
		t.Fatal(err)
	}
	run, err := of.server.engine.Assign(t.Context(), "review-runner", []string{protocol.StepsHarness}, nil, false)
	if err != nil || run == nil {
		t.Fatalf("assign=%+v %v", run, err)
	}
	if err := of.server.engine.Complete(t.Context(), run.RunID, protocol.Completion{State: tickets.RunFailed, Error: "review failed", FailedStep: "work", Checkpoint: &protocol.Checkpoint{FailedStep: "work", HeadSHA: "1111111", Patch: []byte("private-worktree-patch"), ControlFiles: map[string]string{"review.json": `{"verdict":"revision_needed","summary":"Review finding fixture","extra":"private-field"}`, "assumptions.md": "private-notes"}}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		cookie  *http.Cookie
		token   string
		status  int
		visible bool
	}{
		{"viewer", viewer, "", 200, true}, {"member", member, "", 200, true}, {"admin", admin, "", 200, true}, {"read token", nil, readToken, 200, true}, {"run token", nil, runToken, 200, true}, {"full token", nil, fullToken, 200, true}, {"runner token", nil, runnerToken, 403, false}, {"foreign instance token", nil, foreignToken, 401, false}, {"unauthenticated", nil, "", 401, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := of.doReq(http.MethodGet, "/api/v1/tickets/"+created.ID, tc.cookie, tc.token, nil)
			body := rec.Body.String()
			if rec.Code != tc.status || strings.Contains(body, "Review finding fixture") != tc.visible {
				t.Fatalf("status=%d want=%d, finding visible=%v want=%v", rec.Code, tc.status, strings.Contains(body, "Review finding fixture"), tc.visible)
			}
			for _, private := range []string{"private-worktree-patch", "private-field", "private-notes"} {
				if strings.Contains(body, private) {
					t.Fatalf("unexpected checkpoint field %q", private)
				}
			}
		})
	}
}
