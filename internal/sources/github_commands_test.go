package sources

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/tickets"
)

func TestPullRequestCommands(t *testing.T) {
	p := newGHPolling(t)
	p.tracker.PRCommands = true
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.fake.addIssue("owner/repo", 1, "Run", "body", "machinist", "alice", p.now)
	p.poll(t)
	job := p.tickets(t)[0]
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StatePRReady, PRNumber: 99}); err != nil {
		t.Fatal(err)
	}
	p.now = p.now.Add(time.Minute)
	p.fake.addComment("owner/repo", 99, "alice", "looks good", p.now)
	p.fake.addComment("owner/repo", 99, "mallory", "/machinist unauthorized", p.now)
	p.fake.addComment("owner/repo", 99, "alice", "/machinist fix the test", p.now)
	comments := append([]fakeGHComment(nil), p.fake.comments...)
	id := comments[len(comments)-1].id
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/pulls/99":
			fmt.Fprintf(w, `{"state":"open","head":{"ref":%q,"repo":{"full_name":"owner/repo"}}}`, job.Branch())
		case "/repos/owner/repo/issues/99/comments":
			var out []githubComment
			for _, c := range comments {
				if c.number == 99 {
					out = append(out, githubComment{ID: c.id, User: &githubUser{Login: c.author, Type: "User"}, Body: c.body, CreatedAt: c.createdAt})
				}
			}
			_ = json.NewEncoder(w).Encode(out)
		case "/repos/owner/repo/pulls/99/comments":
			fmt.Fprintf(w, `[{"id":%d,"user":{"login":"Alice","type":"User"},"path":"main.go","line":12,"body":"/machinist use a helper","created_at":%q}]`, id, job.CreatedAt.Add(time.Minute).Format(time.RFC3339))
		default:
			p.fake.ServeHTTP(w, r)
		}
	}))
	defer server.Close()
	p.tracker.Endpoint = server.URL
	p.poll(t)
	if p.state(t, job.ID) != tickets.StatePRReady {
		t.Fatal("processed incomplete second")
	}
	p.now = p.now.Add(time.Second)
	p.poll(t)
	p.poll(t)
	if len(p.tickets(t)) != 1 || p.state(t, job.ID) != tickets.StateWorking {
		t.Fatal("expected same job to resume")
	}
	entries, err := p.store.Entries(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	log := tickets.RenderLog(entries)
	if strings.Count(log, "fix the test") != 1 || strings.Count(log, "use a helper") != 1 || !strings.Contains(log, `"main.go":12`) || strings.Contains(log, "unauthorized") || strings.Contains(log, "looks good") {
		t.Fatal(log)
	}
}

func TestPRCommandSyntax(t *testing.T) {
	for _, body := range []string{"please /machinist test", "/machinist", "/machinist-extra test", "> /machinist test", "/machinist test " + githubCommentMarker} {
		c := prComment{githubComment: githubComment{ID: 1, User: &githubUser{Type: "User"}, Body: body}}
		if c.command() != "" {
			t.Errorf("accepted %q", body)
		}
	}
}

func TestPRCommandsIgnoreEditAndDisabledWindow(t *testing.T) {
	p := newGHPolling(t)
	p.tracker.PRCommands = true
	p.poll(t)
	c := prComment{githubComment: githubComment{ID: 23, User: &githubUser{Type: "User"}, Body: "/machinist rerun", CreatedAt: p.now}}
	c.UpdatedAt = p.now.Add(time.Minute)
	if c.command() != "" {
		t.Fatal("edited command accepted")
	}
	p.tracker.PRCommands = false
	p.poll(t)
	p.now = p.now.Add(time.Hour)
	p.tracker.PRCommands = true
	p.poll(t)
	since, ok, err := p.store.Cursor(t.Context(), "github", prFeed)
	if err != nil || !ok || !since.Equal(p.now) {
		t.Fatalf("re-enabled cursor %v, %v", since, err)
	}
}
