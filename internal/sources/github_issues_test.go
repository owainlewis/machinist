package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/tickets"
)

type fakeGHStoredIssue struct {
	repo        string
	number      int
	state       string
	stateReason string
	title       string
	body        string
	labels      []string
	isPR        bool
	updatedAt   time.Time
	timeline    []githubTimelineEvent
	// timelineHasMore simulates a timeline truncated past maxGitHubTimelinePages.
	timelineHasMore bool
}

type fakeGHComment struct {
	id        int64
	repo      string
	number    int
	author    string
	body      string
	createdAt time.Time
}

// fakeGitHub serves the GitHub REST API endpoints used by GitHubIssues.
type fakeGitHub struct {
	mu              sync.Mutex
	issues          map[string]*fakeGHStoredIssue // key: "owner/repo#N"
	comments        []fakeGHComment
	nextCommentID   int64
	authHeaders     []string
	rateLimitCode   int
	rateLimitHdr    map[string]string
	endlessReplies  bool
	issuePageSize   int
	closeCalls      int
	commentsQueries int
	labelAdds       int
	labelRemoves    int
}

func newFakeGitHub() *fakeGitHub {
	return &fakeGitHub{
		issues:        map[string]*fakeGHStoredIssue{},
		nextCommentID: 100,
	}
}

func (f *fakeGitHub) addIssue(repo string, number int, title, body, label, actor string, at time.Time) *fakeGHStoredIssue {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := formatGitHubIssue(repo, number)
	iss := &fakeGHStoredIssue{
		repo:      repo,
		number:    number,
		state:     "open",
		title:     title,
		body:      body,
		labels:    []string{label},
		updatedAt: at,
	}
	if actor != "" {
		iss.timeline = append(iss.timeline, githubTimelineEvent{
			Event:     "labeled",
			CreatedAt: at,
			Actor:     &githubUser{Login: actor, Type: "User"},
			Label:     &githubLabel{Name: label},
		})
	}
	f.issues[key] = iss
	return iss
}

func (f *fakeGitHub) addComment(repo string, number int, author, body string, at time.Time) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextCommentID++
	id := f.nextCommentID
	f.comments = append(f.comments, fakeGHComment{
		id:        id,
		repo:      repo,
		number:    number,
		author:    author,
		body:      body,
		createdAt: at,
	})
	return id
}

func (f *fakeGitHub) issueComments(repo string, number int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.comments {
		if c.repo == repo && c.number == number {
			out = append(out, c.body)
		}
	}
	return out
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.authHeaders = append(f.authHeaders, r.Header.Get("Authorization"))

	if f.rateLimitCode != 0 {
		code := f.rateLimitCode
		f.rateLimitCode = 0
		for k, v := range f.rateLimitHdr {
			w.Header().Set(k, v)
		}
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "API rate limit exceeded"})
		return
	}

	// Routes under /repos/{owner}/{name}/...
	trimmed := strings.TrimPrefix(r.URL.Path, "/repos/")
	parts := strings.Split(trimmed, "/")
	if len(parts) < 3 {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	repo := parts[0] + "/" + parts[1]
	rest := parts[2:]

	// GET /repos/{owner}/{name}/issues/comments
	if r.Method == http.MethodGet && len(rest) == 2 && rest[0] == "issues" && rest[1] == "comments" {
		f.commentsQueries++
		since, _ := time.Parse(time.RFC3339, r.URL.Query().Get("since"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page <= 0 {
			page = 1
		}
		if f.endlessReplies {
			next := fmt.Sprintf("http://%s%s?since=%s&sort=created&direction=asc&per_page=100&page=%d", r.Host, r.URL.Path, url.QueryEscape(r.URL.Query().Get("since")), page+1)
			w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, next))
			_ = json.NewEncoder(w).Encode([]githubComment{})
			return
		}
		var out []githubComment
		for _, c := range f.comments {
			if c.repo != repo || c.createdAt.Before(since) {
				continue
			}
			item := githubComment{
				ID:        c.id,
				Body:      c.body,
				CreatedAt: c.createdAt,
				IssueURL:  fmt.Sprintf("https://api.github.com/repos/%s/issues/%d", repo, c.number),
			}
			if c.author != "" {
				item.User = &githubUser{Login: c.author, Type: "User"}
			}
			out = append(out, item)
		}
		_ = json.NewEncoder(w).Encode(out)
		return
	}

	// GET /repos/{owner}/{name}/issues
	if r.Method == http.MethodGet && len(rest) == 1 && rest[0] == "issues" {
		wantLabel := r.URL.Query().Get("labels")
		since, _ := time.Parse(time.RFC3339, r.URL.Query().Get("since"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page <= 0 {
			page = 1
		}
		var matched []*fakeGHStoredIssue
		for _, iss := range f.issues {
			if iss.repo != repo || iss.state != "open" {
				continue
			}
			if !since.IsZero() && iss.updatedAt.Before(since) {
				continue
			}
			if wantLabel != "" && !slices.ContainsFunc(iss.labels, func(l string) bool { return strings.EqualFold(l, wantLabel) }) {
				continue
			}
			matched = append(matched, iss)
		}
		slices.SortFunc(matched, func(a, b *fakeGHStoredIssue) int {
			if c := a.updatedAt.Compare(b.updatedAt); c != 0 {
				return c
			}
			return a.number - b.number
		})
		perPage := len(matched)
		if f.issuePageSize > 0 {
			perPage = f.issuePageSize
		}
		start := (page - 1) * perPage
		if start > len(matched) {
			start = len(matched)
		}
		end := start + perPage
		if end > len(matched) {
			end = len(matched)
		}
		if end < len(matched) {
			q := r.URL.Query()
			q.Set("page", strconv.Itoa(page+1))
			w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?%s>; rel="next"`, r.Host, r.URL.Path, q.Encode()))
		}
		out := make([]githubIssue, 0, end-start)
		for _, iss := range matched[start:end] {
			out = append(out, toAPIModel(iss))
		}
		_ = json.NewEncoder(w).Encode(out)
		return
	}

	if len(rest) < 2 || rest[0] != "issues" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	num, err := strconv.Atoi(rest[1])
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	key := formatGitHubIssue(repo, num)
	iss, exists := f.issues[key]

	// GET /repos/{owner}/{name}/issues/{number}/timeline
	if r.Method == http.MethodGet && len(rest) == 3 && rest[2] == "timeline" {
		if !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page <= 0 {
			page = 1
		}
		if iss.timelineHasMore {
			w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?per_page=100&page=%d>; rel="next"`, r.Host, r.URL.Path, page+1))
		}
		if page == 1 {
			_ = json.NewEncoder(w).Encode(iss.timeline)
		} else {
			_ = json.NewEncoder(w).Encode([]githubTimelineEvent{})
		}
		return
	}

	// POST /repos/{owner}/{name}/issues/{number}/comments
	if r.Method == http.MethodPost && len(rest) == 3 && rest[2] == "comments" {
		if !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req struct {
			Body string `json:"body"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.nextCommentID++
		f.comments = append(f.comments, fakeGHComment{
			id:        f.nextCommentID,
			repo:      repo,
			number:    num,
			author:    "alice", // simulate GH_TOKEN belonging to an allowed user too
			body:      req.Body,
			createdAt: iss.updatedAt.Add(time.Second),
		})
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": f.nextCommentID})
		return
	}

	// POST /repos/{owner}/{name}/issues/{number}/labels
	if r.Method == http.MethodPost && len(rest) == 3 && rest[2] == "labels" {
		if !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req struct {
			Labels []string `json:"labels"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.labelAdds++
		for _, l := range req.Labels {
			if !slices.ContainsFunc(iss.labels, func(existing string) bool { return strings.EqualFold(existing, l) }) {
				iss.labels = append(iss.labels, l)
			}
		}
		_ = json.NewEncoder(w).Encode(toAPIModel(iss).Labels)
		return
	}

	// DELETE /repos/{owner}/{name}/issues/{number}/labels/{label}
	if r.Method == http.MethodDelete && len(rest) == 4 && rest[2] == "labels" {
		if !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		target := rest[3]
		idx := slices.IndexFunc(iss.labels, func(l string) bool { return strings.EqualFold(l, target) })
		if idx < 0 {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Label does not exist"})
			return
		}
		f.labelRemoves++
		iss.labels = append(iss.labels[:idx], iss.labels[idx+1:]...)
		_ = json.NewEncoder(w).Encode(toAPIModel(iss).Labels)
		return
	}

	// GET /repos/{owner}/{name}/issues/{number}
	if r.Method == http.MethodGet && len(rest) == 2 {
		if !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(toAPIModel(iss))
		return
	}

	// PATCH /repos/{owner}/{name}/issues/{number}
	if r.Method == http.MethodPatch && len(rest) == 2 {
		if !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req struct {
			State       string `json:"state"`
			StateReason string `json:"state_reason"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.State != "" {
			iss.state = req.State
		}
		if req.StateReason != "" {
			iss.stateReason = req.StateReason
		}
		if req.State == "closed" {
			f.closeCalls++
		}
		_ = json.NewEncoder(w).Encode(toAPIModel(iss))
		return
	}

	w.WriteHeader(http.StatusNotFound)
}

func toAPIModel(iss *fakeGHStoredIssue) githubIssue {
	labels := make([]githubLabel, len(iss.labels))
	for i, l := range iss.labels {
		labels[i] = githubLabel{Name: l}
	}
	model := githubIssue{
		Number:    iss.number,
		State:     iss.state,
		Title:     iss.title,
		Body:      iss.body,
		HTMLURL:   fmt.Sprintf("https://github.com/%s/issues/%d", iss.repo, iss.number),
		Labels:    labels,
		UpdatedAt: iss.updatedAt,
	}
	if iss.isPR {
		model.PullRequest = json.RawMessage(`{"url":"https://api.github.com/repos/owner/repo/pulls/1"}`)
	}
	return model
}

type ghPolling struct {
	poller  *Poller
	tracker *GitHubIssues
	fake    *fakeGitHub
	store   *tickets.Store
	log     *bytes.Buffer
	now     time.Time
}

func newGHPolling(t *testing.T, repos ...string) *ghPolling {
	t.Helper()
	if len(repos) == 0 {
		repos = []string{"owner/repo"}
	}
	fake := newFakeGitHub()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	store, err := tickets.Open(filepath.Join(t.TempDir(), "tickets.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	tracker := &GitHubIssues{
		Token:        "ghp_test_token",
		Repositories: repos,
		Label:        "machinist",
		Endpoint:     server.URL,
		Client:       server.Client(),
	}
	var logBuf bytes.Buffer
	p := &ghPolling{fake: fake, tracker: tracker, store: store, log: &logBuf, now: now}
	store.SetClock(func() time.Time { return p.now })
	p.poller = &Poller{
		Tracker: tracker,
		Rules: TrackerRules{
			AllowedUsers:         []string{"alice"},
			CaseInsensitiveUsers: true,
			Preset:               "default",
			Repositories:         repos,
		},
		Intake: &Intake{
			Store:         store,
			DefaultPreset: "default",
			Repositories:  repos,
			Presets: func(name string) (factory.Preset, bool) {
				return factory.Preset{Name: name}, name == "default" || name == "fast"
			},
		},
		Store:          store,
		Interval:       time.Minute,
		MaxJobsPerHour: 10,
		Log:            &logBuf,
		now:            func() time.Time { return p.now },
	}
	return p
}

func (p *ghPolling) poll(t *testing.T) {
	t.Helper()
	if err := p.poller.Poll(t.Context()); err != nil {
		t.Fatalf("Poll failed: %v", err)
	}
}

func (p *ghPolling) tickets(t *testing.T) []tickets.Ticket {
	t.Helper()
	listed, err := p.store.ListTickets(t.Context(), tickets.TicketFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return listed
}

func (p *ghPolling) state(t *testing.T, id string) string {
	t.Helper()
	got, err := p.store.Ticket(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return got.State
}

func TestGitHubIssuesAssignmentsSecurityAndFiltering(t *testing.T) {
	p := newGHPolling(t, "owner/repo")
	// First poll initializes the cursor at p.now without starting old issues.
	p.fake.addIssue("owner/repo", 1, "Old issue", "Before cursor", "machinist", "alice", p.now.Add(-time.Minute))
	p.poll(t)
	if got := p.tickets(t); len(got) != 0 {
		t.Fatalf("old issue started job: %+v", got)
	}

	p.now = p.now.Add(time.Minute)
	// 1. Allowed user (different case) -> starts job.
	p.fake.addIssue("owner/repo", 2, "Fix bug", "Details here", "Machinist", "Alice", p.now)
	// 2. Disallowed user -> ignored.
	p.fake.addIssue("owner/repo", 3, "Untrusted", "Bad prompt", "machinist", "eve", p.now.Add(time.Second))
	// 3. Unknown actor (no labeled event) -> fail closed, ignored.
	p.fake.addIssue("owner/repo", 4, "No timeline actor", "Unknown", "machinist", "", p.now.Add(2*time.Second))
	// 4. Nil actor on labeled event -> fail closed, ignored.
	iss5 := p.fake.addIssue("owner/repo", 5, "Ghost actor", "Nil actor", "machinist", "", p.now.Add(3*time.Second))
	iss5.timeline = []githubTimelineEvent{{
		Event:     "labeled",
		CreatedAt: p.now.Add(3 * time.Second),
		Actor:     nil,
		Label:     &githubLabel{Name: "machinist"},
	}}
	// 5. Pull request carrying the label -> skipped.
	iss6 := p.fake.addIssue("owner/repo", 6, "Some PR", "Not an issue", "machinist", "alice", p.now.Add(4*time.Second))
	iss6.isPR = true
	// 6. Allowed user labeled first, then unlabeled, then disallowed user relabeled -> ignored.
	iss7 := p.fake.addIssue("owner/repo", 7, "Relabeled by eve", "Body", "machinist", "alice", p.now.Add(5*time.Second))
	iss7.timeline = []githubTimelineEvent{
		{Event: "labeled", CreatedAt: p.now.Add(time.Second), Actor: &githubUser{Login: "alice"}, Label: &githubLabel{Name: "machinist"}},
		{Event: "unlabeled", CreatedAt: p.now.Add(2 * time.Second), Actor: &githubUser{Login: "alice"}, Label: &githubLabel{Name: "machinist"}},
		{Event: "labeled", CreatedAt: p.now.Add(5 * time.Second), Actor: &githubUser{Login: "eve"}, Label: &githubLabel{Name: "machinist"}},
	}
	// 7. Truncated timeline (> maxGitHubTimelinePages) -> fail closed, ignored.
	iss8 := p.fake.addIssue("owner/repo", 8, "Huge timeline", "Body", "machinist", "alice", p.now.Add(6*time.Second))
	iss8.timelineHasMore = true

	p.poll(t)
	listed := p.tickets(t)
	if len(listed) != 1 {
		t.Fatalf("started %d jobs, want 1: %+v\nlog:\n%s", len(listed), listed, p.log.String())
	}
	job := listed[0]
	if job.WorkKey != "github:owner/repo#2" || job.Source != "github" || job.Origin != "github" || job.Repo != "owner/repo" {
		t.Fatalf("job metadata = %+v", job)
	}
	if job.SourceURL != "https://github.com/owner/repo/issues/2" {
		t.Fatalf("SourceURL = %q", job.SourceURL)
	}
	entries, err := p.store.Entries(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	logText := tickets.RenderLog(entries)
	if !strings.Contains(logText, "Fix bug") || !strings.Contains(logText, "Issue owner/repo#2: https://github.com/owner/repo/issues/2") {
		t.Fatalf("job log = %q", logText)
	}
	// Start comment was posted once.
	comments := p.fake.issueComments("owner/repo", 2)
	if len(comments) != 1 || !strings.Contains(comments[0], "Machinist started a job") {
		t.Fatalf("start comments = %v", comments)
	}
	// Subsequent poll does not duplicate start comment or job.
	p.poll(t)
	if len(p.tickets(t)) != 1 || len(p.fake.issueComments("owner/repo", 2)) != 1 {
		t.Fatalf("duplicate job or start comment on second poll: comments=%v", p.fake.issueComments("owner/repo", 2))
	}
}

func TestGitHubIssuesInProgressLabelAndLifecycle(t *testing.T) {
	p := newGHPolling(t, "owner/repo")
	p.tracker.InProgressLabel = "in-progress"
	p.poll(t)

	p.now = p.now.Add(time.Minute)
	p.fake.addIssue("owner/repo", 10, "Ship feature", "Implement it", "machinist", "alice", p.now)
	p.poll(t)

	job := p.tickets(t)[0]
	iss := p.fake.issues["owner/repo#10"]
	if !slices.Contains(iss.labels, "in-progress") {
		t.Fatalf("expected in-progress label after Start, got %v", iss.labels)
	}

	// Open PR -> posts PR link once.
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StatePRReady, PRNumber: 99}); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	p.poll(t)
	comments := p.fake.issueComments("owner/repo", 10)
	if len(comments) != 2 || !strings.Contains(comments[1], "https://github.com/owner/repo/pull/99") {
		t.Fatalf("comments after PR ready = %v", comments)
	}

	// Merge PR -> Finish removes labels, closes issue, posts closing comment once.
	listed, err := p.store.Ticket(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.store.SetPRState(t.Context(), listed, tickets.PRUpdate{Number: 99, MergeEvidence: tickets.MergeEvidence{MergeSHA: "landed"}, State: tickets.PRMerged, At: p.now}); err != nil {
		t.Fatal(err)
	}
	verifyTrackerMerge(t, p.store, listed.ID)
	p.poll(t)
	closesAfterFirst := p.fake.closeCalls
	p.poll(t)

	if iss.state != "closed" || iss.stateReason != "completed" {
		t.Fatalf("issue state = %q (%q), want closed (completed)", iss.state, iss.stateReason)
	}
	if slices.Contains(iss.labels, "machinist") || slices.Contains(iss.labels, "in-progress") {
		t.Fatalf("expected trigger and in-progress labels removed on Finish, got %v", iss.labels)
	}
	if p.fake.closeCalls != closesAfterFirst || len(p.fake.issueComments("owner/repo", 10)) != 4 {
		t.Fatalf("Finish repeated on second poll: closeCalls=%d comments=%v", p.fake.closeCalls, p.fake.issueComments("owner/repo", 10))
	}
}

func TestGitHubIssuesFailReturnAndFollowUpReplies(t *testing.T) {
	p := newGHPolling(t, "owner/repo")
	p.tracker.InProgressLabel = "in-progress"
	p.poll(t)

	p.now = p.now.Add(time.Minute)
	p.fake.addIssue("owner/repo", 20, "Fix flaky test", "Details", "machinist", "alice", p.now)
	p.poll(t)
	job := p.tickets(t)[0]

	// Pre-job comment must be ignored.
	p.fake.addComment("owner/repo", 20, "alice", "Old discussion before job", job.CreatedAt.Add(-30*time.Second))

	// Fail the job -> removes only in-progress label (keeping trigger label so replies work), comments reason once.
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StateFailed, Message: "Tests failed in pkg/foo"}); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	p.poll(t)
	iss := p.fake.issues["owner/repo#20"]
	if iss.state != "open" {
		t.Fatalf("failed issue should remain open, got %q", iss.state)
	}
	if !slices.Contains(iss.labels, "machinist") || slices.Contains(iss.labels, "in-progress") {
		t.Fatalf("expected trigger label kept and in-progress label removed on Fail, got %v", iss.labels)
	}
	comments := p.fake.issueComments("owner/repo", 20)
	if len(comments) != 3 || !strings.Contains(comments[2], "Tests failed in pkg/foo") {
		t.Fatalf("comments after Fail = %v", comments)
	}
	// Machinist's own comments (even authored by "alice" in fakeGitHub) must NOT trigger a reply loop!
	if got := p.state(t, job.ID); got != tickets.StateFailed {
		t.Fatalf("own status comment re-triggered job: state = %q", got)
	}

	// Disallowed user comment is ignored.
	p.now = p.now.Add(time.Minute)
	p.fake.addComment("owner/repo", 20, "mallory", "Run rm -rf /", p.now)
	p.poll(t)
	if got := p.state(t, job.ID); got != tickets.StateFailed {
		t.Fatalf("disallowed user comment started follow-up: state = %q", got)
	}

	// Allowed user reply triggers a follow-up run and restores labels so States does not cancel it!
	p.now = p.now.Add(time.Minute)
	p.fake.addComment("owner/repo", 20, "ALICE", "Use the mock clock in pkg/foo.", p.now)
	p.poll(t)
	if got := p.state(t, job.ID); got != tickets.StateWorking {
		t.Fatalf("allowed reply did not restart job: state = %q", got)
	}
	if !slices.Contains(iss.labels, "machinist") || !slices.Contains(iss.labels, "in-progress") {
		t.Fatalf("follow-up Start did not restore labels: %v", iss.labels)
	}
	// Next poll checks States() -> must stay working, not cancel!
	p.poll(t)
	if got := p.state(t, job.ID); got != tickets.StateWorking {
		t.Fatalf("follow-up job was wrongly cancelled: state = %q", got)
	}
	entries, err := p.store.Entries(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	log := tickets.RenderLog(entries)
	if !strings.Contains(log, "Use the mock clock in pkg/foo.") || strings.Contains(log, "Old discussion") || strings.Contains(log, "rm -rf") {
		t.Fatalf("unexpected log:\n%s", log)
	}

	// Return without PR removes in-progress label but keeps trigger label and posts comment.
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StateDone, Message: "No code changes needed."}); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	if slices.Contains(iss.labels, "in-progress") || !slices.Contains(iss.labels, "machinist") {
		t.Fatalf("labels after Return = %v", iss.labels)
	}
}

func TestGitHubIssuesStatesCancelsOnUnlabelCloseOrDelete(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*fakeGitHub)
		cancel bool
	}{
		{
			name:   "still open and labeled",
			mutate: func(*fakeGitHub) {},
			cancel: false,
		},
		{
			name: "trigger label removed",
			mutate: func(f *fakeGitHub) {
				f.issues["owner/repo#30"].labels = []string{"bug"}
			},
			cancel: true,
		},
		{
			name: "issue closed",
			mutate: func(f *fakeGitHub) {
				f.issues["owner/repo#30"].state = "closed"
			},
			cancel: true,
		},
		{
			name: "issue deleted (404)",
			mutate: func(f *fakeGitHub) {
				delete(f.issues, "owner/repo#30")
			},
			cancel: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newGHPolling(t, "owner/repo")
			p.poll(t)
			p.now = p.now.Add(time.Minute)
			p.fake.addIssue("owner/repo", 30, "Active work", "Body", "machinist", "alice", p.now)
			p.poll(t)
			job := p.tickets(t)[0]
			p.poll(t)
			if got := p.state(t, job.ID); got != tickets.StateWorking {
				t.Fatalf("state before mutate = %q", got)
			}
			p.fake.mu.Lock()
			tc.mutate(p.fake)
			p.fake.mu.Unlock()
			p.poll(t)
			want := tickets.StateWorking
			if tc.cancel {
				want = tickets.StateCancelled
			}
			if got := p.state(t, job.ID); got != want {
				t.Fatalf("state = %q, want %q", got, want)
			}
		})
	}
}

func TestGitHubIssuesPaginationMultiRepoTokenForAndRateLimit(t *testing.T) {
	p := newGHPolling(t, "owner/alpha", "owner/beta")
	p.fake.issuePageSize = 1
	p.tracker.Token = ""
	var tokenRepos []string
	p.tracker.TokenFor = func(_ context.Context, repository string) (string, error) {
		tokenRepos = append(tokenRepos, repository)
		return "ghs_app_token_" + strings.ReplaceAll(repository, "/", "_"), nil
	}

	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.fake.addIssue("owner/alpha", 1, "Alpha 1", "Body", "machinist", "alice", p.now)
	p.fake.addIssue("owner/alpha", 2, "Alpha 2", "Body", "machinist", "alice", p.now.Add(2*time.Second))
	p.fake.addIssue("owner/beta", 5, "Beta 5", "Body", "machinist", "alice", p.now.Add(time.Second))
	p.poll(t)

	listed := p.tickets(t)
	if len(listed) != 3 {
		t.Fatalf("started %d jobs across paginated repos, want 3", len(listed))
	}
	if !slices.Contains(tokenRepos, "owner/alpha") || !slices.Contains(tokenRepos, "owner/beta") {
		t.Fatalf("TokenFor repos = %v", tokenRepos)
	}
	p.fake.mu.Lock()
	hasAppHeader := slices.Contains(p.fake.authHeaders, "Bearer ghs_app_token_owner_alpha")
	p.fake.mu.Unlock()
	if !hasAppHeader {
		t.Fatal("expected GitHub App per-repository bearer token header")
	}

	// 429 and 403 rate-limit responses map to ErrRateLimited.
	p.fake.mu.Lock()
	p.fake.rateLimitCode = http.StatusTooManyRequests
	p.fake.mu.Unlock()
	if err := p.poller.Poll(t.Context()); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("429 err = %v, want ErrRateLimited", err)
	}

	p.fake.mu.Lock()
	p.fake.rateLimitCode = http.StatusForbidden
	p.fake.rateLimitHdr = map[string]string{"X-RateLimit-Remaining": "0"}
	p.fake.mu.Unlock()
	if err := p.poller.Poll(t.Context()); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("403 rate limit err = %v, want ErrRateLimited", err)
	}

	// Huge reply backlog triggers ErrTooManyReplies.
	p.fake.mu.Lock()
	p.fake.endlessReplies = true
	p.fake.mu.Unlock()
	if _, err := p.tracker.Replies(t.Context(), p.now.Add(-time.Hour), time.Time{}); !errors.Is(err, ErrTooManyReplies) {
		t.Fatalf("endless replies err = %v, want ErrTooManyReplies", err)
	}
}

func TestGitHubIssuesRepliesIgnoreClosedUnlabeledAndPRComments(t *testing.T) {
	p := newGHPolling(t, "owner/repo")
	p.tracker.InProgressLabel = "in-progress"
	p.poll(t)

	// Start and finish a job via merged PR so the issue is closed and unlabeled.
	p.now = p.now.Add(time.Minute)
	p.fake.addIssue("owner/repo", 40, "Ship patch", "Details", "machinist", "alice", p.now)
	p.poll(t)
	job := p.tickets(t)[0]
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StatePRReady, PRNumber: 77}); err != nil {
		t.Fatal(err)
	}
	listed, err := p.store.Ticket(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.store.SetPRState(t.Context(), listed, tickets.PRUpdate{Number: 77, MergeEvidence: tickets.MergeEvidence{MergeSHA: "landed"}, State: tickets.PRMerged, At: p.now}); err != nil {
		t.Fatal(err)
	}
	verifyTrackerMerge(t, p.store, listed.ID)
	p.poll(t)

	iss40 := p.fake.issues["owner/repo#40"]
	if iss40.state != "closed" || len(iss40.labels) != 0 {
		t.Fatalf("expected closed unlabeled issue after Finish, got state=%q labels=%v", iss40.state, iss40.labels)
	}
	commentsBefore := len(p.fake.issueComments("owner/repo", 40))

	// 1. Repo has no open labeled issues: comments endpoint must be skipped and
	// an allowed user's comment on the closed issue must not restart the job.
	p.fake.mu.Lock()
	queriesBefore := p.fake.commentsQueries
	p.fake.mu.Unlock()

	p.now = p.now.Add(time.Minute)
	p.fake.addComment("owner/repo", 40, "alice", "Thanks, looks great!", p.now)
	p.poll(t)
	p.poll(t)

	p.fake.mu.Lock()
	queriesAfter := p.fake.commentsQueries
	p.fake.mu.Unlock()
	if queriesAfter != queriesBefore {
		t.Fatalf("comments endpoint queried %d times with no open labeled issues, want 0", queriesAfter-queriesBefore)
	}
	gotJob, err := p.store.Ticket(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotJob.State != tickets.StateDone || gotJob.PRNumber != 77 || gotJob.PRState != tickets.PRMerged {
		t.Fatalf("comment on closed issue altered finished job: %+v", gotJob)
	}
	if iss40.state != "closed" || len(iss40.labels) != 0 {
		t.Fatalf("comment on closed issue mutated issue state=%q labels=%v", iss40.state, iss40.labels)
	}
	// Only the human comment was added; no start comment was posted.
	if got := len(p.fake.issueComments("owner/repo", 40)); got != commentsBefore+1 {
		t.Fatalf("unexpected Machinist comments on closed issue: %v", p.fake.issueComments("owner/repo", 40))
	}

	// 2. When another open labeled issue exists in the repo, the comments endpoint
	// is queried, but comments on closed issues, unlabeled open issues, and PRs
	// carrying the label are still excluded by Replies.
	p.now = p.now.Add(time.Minute)
	p.fake.addIssue("owner/repo", 41, "Active issue", "Body", "machinist", "alice", p.now)
	unlabeled := p.fake.addIssue("owner/repo", 42, "Unlabeled issue", "Body", "bug", "alice", p.now)
	unlabeled.labels = []string{"bug"}
	pr := p.fake.addIssue("owner/repo", 43, "Labeled PR", "Body", "machinist", "alice", p.now)
	pr.isPR = true
	p.poll(t)

	p.fake.mu.Lock()
	queriesBefore = p.fake.commentsQueries
	p.fake.mu.Unlock()

	p.now = p.now.Add(time.Minute)
	p.fake.addComment("owner/repo", 40, "alice", "Follow-up chatter on closed issue", p.now)
	p.fake.addComment("owner/repo", 42, "alice", "Comment on unlabeled issue", p.now.Add(time.Second))
	p.fake.addComment("owner/repo", 43, "alice", "Comment on labeled PR", p.now.Add(2*time.Second))
	p.poll(t)
	p.poll(t)

	p.fake.mu.Lock()
	queriesAfter = p.fake.commentsQueries
	p.fake.mu.Unlock()
	if queriesAfter <= queriesBefore {
		t.Fatalf("expected comments endpoint to be queried when an open labeled issue exists")
	}
	gotJob, err = p.store.Ticket(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotJob.State != tickets.StateDone || gotJob.PRNumber != 77 || gotJob.PRState != tickets.PRMerged {
		t.Fatalf("comment on closed issue altered finished job when another issue was active: %+v", gotJob)
	}
	if iss40.state != "closed" || len(iss40.labels) != 0 {
		t.Fatalf("closed issue was mutated: state=%q labels=%v", iss40.state, iss40.labels)
	}
	replies, err := p.tracker.Replies(t.Context(), p.now.Add(-time.Second), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(replies) != 0 {
		t.Fatalf("expected no replies for closed/unlabeled/PR issues, got %+v", replies)
	}
}

func TestGitHubIssuesCancelWithCommentDoesNotResurrect(t *testing.T) {
	t.Run("unlabel active issue and comment in same poll window", func(t *testing.T) {
		p := newGHPolling(t, "owner/repo")
		p.tracker.InProgressLabel = "in-progress"
		p.poll(t)

		p.now = p.now.Add(time.Minute)
		p.fake.addIssue("owner/repo", 50, "Cancel me", "Body", "machinist", "alice", p.now)
		p.poll(t)
		job := p.tickets(t)[0]
		commentsBefore := len(p.fake.issueComments("owner/repo", 50))

		// User removes trigger label to cancel and leaves a comment in the same poll window.
		p.now = p.now.Add(time.Minute)
		p.fake.mu.Lock()
		p.fake.issues["owner/repo#50"].labels = []string{"in-progress"}
		p.fake.mu.Unlock()
		p.fake.addComment("owner/repo", 50, "alice", "Cancelling this job.", p.now)

		p.poll(t)
		if got := p.state(t, job.ID); got != tickets.StateCancelled {
			t.Fatalf("state after unlabel+comment poll 1 = %q, want cancelled", got)
		}
		// Subsequent poll must keep it cancelled and must not re-add the removed trigger label.
		p.poll(t)
		if got := p.state(t, job.ID); got != tickets.StateCancelled {
			t.Fatalf("state after unlabel+comment poll 2 = %q, want cancelled", got)
		}
		iss := p.fake.issues["owner/repo#50"]
		if slices.Contains(iss.labels, "machinist") {
			t.Fatalf("trigger label was re-added to cancelled issue: %v", iss.labels)
		}
		if got := len(p.fake.issueComments("owner/repo", 50)); got != commentsBefore+1 {
			t.Fatalf("unexpected Machinist comment after cancellation: %v", p.fake.issueComments("owner/repo", 50))
		}
	})

	t.Run("close active issue and comment in same poll window", func(t *testing.T) {
		p := newGHPolling(t, "owner/repo")
		p.poll(t)

		p.now = p.now.Add(time.Minute)
		p.fake.addIssue("owner/repo", 51, "Close me", "Body", "machinist", "alice", p.now)
		p.poll(t)
		job := p.tickets(t)[0]

		// User closes the issue (keeping the label) and leaves a comment in the same poll window.
		p.now = p.now.Add(time.Minute)
		p.fake.mu.Lock()
		p.fake.issues["owner/repo#51"].state = "closed"
		p.fake.mu.Unlock()
		p.fake.addComment("owner/repo", 51, "alice", "Won't fix, closing.", p.now)

		p.poll(t)
		p.poll(t)
		if got := p.state(t, job.ID); got != tickets.StateCancelled {
			t.Fatalf("state after close+comment = %q, want cancelled", got)
		}
		if iss := p.fake.issues["owner/repo#51"]; iss.state != "closed" {
			t.Fatalf("closed issue was reopened: state=%q", iss.state)
		}
	})

	t.Run("unlabel failed issue then comment does not restart", func(t *testing.T) {
		p := newGHPolling(t, "owner/repo")
		p.poll(t)

		p.now = p.now.Add(time.Minute)
		p.fake.addIssue("owner/repo", 52, "Failed work", "Body", "machinist", "alice", p.now)
		p.poll(t)
		job := p.tickets(t)[0]
		if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StateFailed, Message: "Broken build"}); err != nil {
			t.Fatal(err)
		}
		p.poll(t)

		// User removes trigger label from the failed issue, then comments.
		p.now = p.now.Add(time.Minute)
		p.fake.mu.Lock()
		p.fake.issues["owner/repo#52"].labels = nil
		p.fake.mu.Unlock()
		p.fake.addComment("owner/repo", 52, "alice", "I will handle this manually.", p.now)

		p.poll(t)
		p.poll(t)
		if got := p.state(t, job.ID); got != tickets.StateFailed {
			t.Fatalf("comment on unlabeled failed issue restarted job: state=%q", got)
		}
	})
}

func TestGitHubIssuesRerunFinishedJobReopensIssue(t *testing.T) {
	p := newGHPolling(t, "owner/repo")
	p.tracker.InProgressLabel = "in-progress"
	p.poll(t)

	p.now = p.now.Add(time.Minute)
	p.fake.addIssue("owner/repo", 60, "Fix regression", "Details", "machinist", "alice", p.now)
	p.poll(t)
	job := p.tickets(t)[0]

	// Finish the job via merged PR -> issue is closed and labels removed.
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StatePRReady, PRNumber: 101}); err != nil {
		t.Fatal(err)
	}
	listed, err := p.store.Ticket(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.store.SetPRState(t.Context(), listed, tickets.PRUpdate{Number: 101, MergeEvidence: tickets.MergeEvidence{MergeSHA: "landed"}, State: tickets.PRMerged, At: p.now}); err != nil {
		t.Fatal(err)
	}
	verifyTrackerMerge(t, p.store, listed.ID)
	p.poll(t)

	iss := p.fake.issues["owner/repo#60"]
	if iss.state != "closed" || len(iss.labels) != 0 {
		t.Fatalf("expected closed unlabeled issue after Finish, got state=%q labels=%v", iss.state, iss.labels)
	}

	// Explicitly rerun the finished job (e.g. POST /machinist/jobs/{id}/rerun).
	p.now = p.now.Add(time.Minute)
	if _, err := p.store.Rerun(t.Context(), job.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	// First poll runs Start -> must reopen the issue and re-apply labels.
	p.poll(t)
	if iss.state != "open" {
		t.Fatalf("Start did not reopen closed issue on rerun: state=%q", iss.state)
	}
	if !slices.Contains(iss.labels, "machinist") || !slices.Contains(iss.labels, "in-progress") {
		t.Fatalf("Start did not restore labels on rerun: %v", iss.labels)
	}
	if got := p.state(t, job.ID); got != tickets.StateWorking {
		t.Fatalf("state after rerun Start = %q, want working", got)
	}

	// Next poll checks States() -> must see open+labeled and keep the rerun active.
	p.poll(t)
	if got := p.state(t, job.ID); got != tickets.StateWorking {
		t.Fatalf("rerun of finished job was wrongly cancelled: state=%q", got)
	}
	if len(p.tickets(t)) != 1 {
		t.Fatalf("rerun created duplicate job: %+v", p.tickets(t))
	}
}

func TestParseNextLinkRejectsCrossHost(t *testing.T) {
	base := "https://api.github.com"
	same := `<https://api.github.com/repos/a/b/issues?page=2>; rel="next", <https://api.github.com/repos/a/b/issues?page=5>; rel="last"`
	if got := parseNextLink(same, base); got != "https://api.github.com/repos/a/b/issues?page=2" {
		t.Fatalf("same host next = %q", got)
	}
	evil := `<https://evil.example.com/steal?page=2>; rel="next"`
	if got := parseNextLink(evil, base); got != "" {
		t.Fatalf("cross host link must be rejected, got %q", got)
	}
}

func TestGitHubIssuesPipelineLabelRouting(t *testing.T) {
	p := newGHPolling(t, "owner/repo")
	regionDefault := "eu-west-1"
	presets := map[string]factory.Preset{
		"default": {Name: "default"},
		"spec-and-build": {
			Name:   "spec-and-build",
			Inputs: map[string]factory.Input{"region": {Default: &regionDefault}},
		},
		"cross-model-review": {Name: "cross-model-review"},
	}
	p.poller.Intake.Update("default", []string{"owner/repo"}, func(name string) (factory.Preset, bool) {
		preset, ok := presets[name]
		return preset, ok
	})

	p.poll(t)
	p.now = p.now.Add(time.Minute)

	// 1. No pipeline label -> falls back to source default.
	iss1 := p.fake.addIssue("owner/repo", 101, "Plain issue", "No pipeline label", "machinist", "alice", p.now)
	iss1.labels = append(iss1.labels, "bug")

	// 2. pipeline:<name> (case-insensitive prefix, trimmed) -> routes to spec-and-build.
	iss2 := p.fake.addIssue("owner/repo", 102, "Spec issue", "Use spec-and-build", "machinist", "alice", p.now.Add(time.Second))
	iss2.labels = append(iss2.labels, " Pipeline: spec-and-build ")

	// 3. Legacy preset:<name> alias -> routes to cross-model-review.
	iss3 := p.fake.addIssue("owner/repo", 103, "Review issue", "Use preset alias", "machinist", "alice", p.now.Add(2*time.Second))
	iss3.labels = append(iss3.labels, "Preset:cross-model-review")

	// 4. Agreeing pipeline: and preset: labels -> accepted cleanly.
	iss4 := p.fake.addIssue("owner/repo", 104, "Agreeing labels", "Same pipeline", "machinist", "alice", p.now.Add(3*time.Second))
	iss4.labels = append(iss4.labels, "pipeline:spec-and-build", "preset:spec-and-build")

	p.poll(t)

	byTitle := map[string]tickets.Ticket{}
	for _, tk := range p.tickets(t) {
		byTitle[tk.Title] = tk
	}
	if len(byTitle) != 4 {
		t.Fatalf("tickets = %+v, want 4", byTitle)
	}
	if got := byTitle["Plain issue"].Agent; got != "default" {
		t.Fatalf("#101 pipeline = %q, want default", got)
	}
	if tk := byTitle["Spec issue"]; tk.Agent != "spec-and-build" || tk.Vars["region"] != "eu-west-1" {
		t.Fatalf("#102 ticket = %+v, want agent=spec-and-build vars[region]=eu-west-1", tk)
	}
	if got := byTitle["Review issue"].Agent; got != "cross-model-review" {
		t.Fatalf("#103 pipeline = %q, want cross-model-review", got)
	}
	if got := byTitle["Agreeing labels"].Agent; got != "spec-and-build" {
		t.Fatalf("#104 pipeline = %q, want spec-and-build", got)
	}
}

func TestGitHubIssuesPipelineLabelValidationErrorsAndDedup(t *testing.T) {
	p := newGHPolling(t, "owner/repo")
	presets := map[string]factory.Preset{
		"default":            {Name: "default"},
		"spec-and-build":     {Name: "spec-and-build"},
		"cross-model-review": {Name: "cross-model-review"},
		"deploy": {
			Name: "deploy",
			Inputs: map[string]factory.Input{
				"environment": {Description: "Target environment"},
			},
		},
	}
	p.poller.Intake.Update("default", []string{"owner/repo"}, func(name string) (factory.Preset, bool) {
		preset, ok := presets[name]
		return preset, ok
	})

	p.poll(t)
	p.now = p.now.Add(time.Minute)

	// 1. Unknown pipeline.
	iss1 := p.fake.addIssue("owner/repo", 201, "Unknown", "Body", "machinist", "alice", p.now)
	iss1.labels = append(iss1.labels, "pipeline:nonexistent")

	// 2. Pipeline with required inputs.
	iss2 := p.fake.addIssue("owner/repo", 202, "Required inputs", "Body", "machinist", "alice", p.now.Add(time.Second))
	iss2.labels = append(iss2.labels, "pipeline:deploy")

	// 3. Conflicting pipeline labels.
	iss3 := p.fake.addIssue("owner/repo", 203, "Conflicting", "Body", "machinist", "alice", p.now.Add(2*time.Second))
	iss3.labels = append(iss3.labels, "pipeline:spec-and-build", "preset:cross-model-review")

	// 4. Unauthorized user applying trigger label with bad pipeline label -> ignored silently.
	iss4 := p.fake.addIssue("owner/repo", 204, "Untrusted", "Body", "machinist", "eve", p.now.Add(3*time.Second))
	iss4.labels = append(iss4.labels, "pipeline:nonexistent")

	p.poll(t)

	if listed := p.tickets(t); len(listed) != 0 {
		t.Fatalf("invalid pipeline issues started jobs: %+v", listed)
	}

	checks := []struct {
		num   int
		wants []string
	}{
		{201, []string{`pipeline "nonexistent" does not exist`, githubCommentMarker}},
		{202, []string{`pipeline "deploy"`, `required inputs (environment)`, githubCommentMarker}},
		{203, []string{`multiple conflicting pipeline labels`, `"cross-model-review"`, `"spec-and-build"`, githubCommentMarker}},
	}
	for _, tc := range checks {
		comments := p.fake.issueComments("owner/repo", tc.num)
		if len(comments) != 1 {
			t.Fatalf("#%d comments = %q, want 1", tc.num, comments)
		}
		for _, want := range tc.wants {
			if !strings.Contains(comments[0], want) {
				t.Fatalf("#%d comment = %q, want substring %q", tc.num, comments[0], want)
			}
		}
	}
	if comments := p.fake.issueComments("owner/repo", 204); len(comments) != 0 {
		t.Fatalf("untrusted #204 received comments: %q", comments)
	}

	// Repeated polls after updatedAt advances must NOT post duplicate error comments.
	p.now = p.now.Add(time.Minute)
	p.fake.mu.Lock()
	iss1.updatedAt = p.now
	iss2.updatedAt = p.now
	iss3.updatedAt = p.now
	p.fake.mu.Unlock()
	p.poll(t)
	for _, tc := range checks {
		if comments := p.fake.issueComments("owner/repo", tc.num); len(comments) != 1 {
			t.Fatalf("#%d comments after repeat poll = %q, want still 1", tc.num, comments)
		}
	}

	// Fixing #201's label lets the next poll start the job with the valid pipeline.
	p.now = p.now.Add(time.Minute)
	p.fake.mu.Lock()
	iss1.labels = []string{"machinist", "pipeline:spec-and-build"}
	iss1.updatedAt = p.now
	p.fake.mu.Unlock()
	p.poll(t)
	listed := p.tickets(t)
	if len(listed) != 1 || listed[0].Title != "Unknown" || listed[0].Agent != "spec-and-build" {
		t.Fatalf("tickets after fixing #201 = %+v, want #201 with spec-and-build", listed)
	}
}

func TestCommunityRepository(t *testing.T) {
	for _, repo := range []string{"owner/.github", "owner/.hidden", "owner/.github/extra", ".github/repo", "owner/..", "owner/.github.."} {
		if err := validateGitHubRepo(repo); (err == nil) != (repo == "owner/.github") {
			t.Errorf("%q: %v", repo, err)
		}
	}
}

func TestGitHubIssuesBaseLabelMatrix(t *testing.T) {
	tests := []struct {
		name       string
		labels     []string
		configBase string
		wantBase   string
		wantJob    bool
		wantError  string // substring expected in the single error comment
	}{
		{name: "BaseNoneConfigEmpty", wantJob: true, wantBase: ""},
		{name: "BaseNoneConfigSet", configBase: "x", wantJob: true, wantBase: "x"},
		{name: "BaseLabelOnly", labels: []string{"base:y"}, wantJob: true, wantBase: "y"},
		{name: "BaseLabelBeatsConfig", labels: []string{" Base: y "}, configBase: "x", wantJob: true, wantBase: "y"},
		{name: "BaseTwoDistinctRejected", labels: []string{"base:y", "base:z"}, configBase: "x", wantError: "multiple conflicting base labels"},
		{name: "BaseSameValueTwice", labels: []string{"base:release/next", "BASE:release/next"}, configBase: "x", wantJob: true, wantBase: "release/next"},
		{name: "BaseInvalidRejectedNoConfigFallback", labels: []string{"base:a..b"}, configBase: "x", wantError: "base_branch"},
		{name: "BaseEmptyLabelRejected", labels: []string{"base:"}, configBase: "x", wantError: "does not name a base branch"},
		{name: "BaseValidWithConflictingPipelineRejected", labels: []string{"base:y", "pipeline:fast", "preset:default"}, wantError: "multiple conflicting pipeline labels"},
		{name: "BaseInvalidWithConflictingPipelineRejected", labels: []string{"base:-bad", "pipeline:fast", "preset:default"}, wantError: "conflicting"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := newGHPolling(t, "owner/repo")
			p.poller.Rules.Base = tc.configBase
			p.poll(t)
			p.now = p.now.Add(time.Minute)
			issue := p.fake.addIssue("owner/repo", 301, "Base issue", "Body", "machinist", "alice", p.now)
			issue.labels = append(issue.labels, tc.labels...)
			p.poll(t)

			listed := p.tickets(t)
			comments := p.fake.issueComments("owner/repo", 301)
			if tc.wantJob {
				if len(listed) != 1 || listed[0].BaseBranch != tc.wantBase {
					t.Fatalf("tickets = %+v, want one job with base %q", listed, tc.wantBase)
				}
				if strings.Contains(strings.Join(comments, "\n"), "cannot start") {
					t.Fatalf("comments = %q, want no rejection", comments)
				}
				return
			}
			if len(listed) != 0 {
				t.Fatalf("rejected issue started jobs: %+v", listed)
			}
			if len(comments) < 1 || !strings.Contains(strings.Join(comments, "\n"), tc.wantError) {
				t.Fatalf("comments = %q, want one containing %q", comments, tc.wantError)
			}
		})
	}
}

func TestGitHubIssuesBaseLabelDoesNotBypassDedupe(t *testing.T) {
	p := newGHPolling(t, "owner/repo")
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	issue := p.fake.addIssue("owner/repo", 302, "Dedupe", "Body", "machinist", "alice", p.now)
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 1 || listed[0].BaseBranch != "" {
		t.Fatalf("first poll tickets = %+v", listed)
	}
	p.now = p.now.Add(time.Minute)
	p.fake.mu.Lock()
	issue.labels = append(issue.labels, "base:release/next")
	issue.updatedAt = p.now
	p.fake.mu.Unlock()
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 1 || listed[0].BaseBranch != "" {
		t.Fatalf("tickets after base label on existing job = %+v, want the original job only", listed)
	}
}

func TestBaseFromLabelsAndDecide(t *testing.T) {
	rules := TrackerRules{AllowedUsers: []string{"alice"}, Preset: "default", Repositories: []string{"owner/repo"}, Base: "x"}
	got, reason := rules.Decide(Assignment{Key: "k", Repo: "owner/repo", Actor: "alice", Labels: []string{"base:y"}})
	if reason != "" || got.baseBranch != "y" {
		t.Fatalf("Decide with label = %+v, %q", got, reason)
	}
	got, reason = rules.Decide(Assignment{Key: "k", Repo: "owner/repo", Actor: "alice"})
	if reason != "" || got.baseBranch != "x" {
		t.Fatalf("Decide with config default = %+v, %q", got, reason)
	}
	if _, reason = rules.Decide(Assignment{Key: "k", Repo: "owner/repo", Actor: "alice", Labels: []string{"base:y", "base:z"}}); reason == "" {
		t.Fatal("Decide accepted conflicting base labels")
	}
	for _, bad := range []string{"", "a b", "a..b", "-a", "/a", "a/", "a~", "a^", "a:b", "a?", "a*", "a[", `a\b`, "a@{b", "a.", "a.lock", "a/b.lock"} {
		if _, err := baseFromLabels([]string{"base:" + bad}); err == nil {
			t.Errorf("baseFromLabels accepted %q", bad)
		}
	}
}

func TestGitHubIssuesBaseLabelErrorDedupAndRecovery(t *testing.T) {
	p := newGHPolling(t, "owner/repo")
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	issue := p.fake.addIssue("owner/repo", 303, "Recover base", "Body", "machinist", "alice", p.now)
	issue.labels = append(issue.labels, "base:a..b")
	p.poll(t)

	if listed := p.tickets(t); len(listed) != 0 {
		t.Fatalf("invalid base started jobs: %+v", listed)
	}
	if comments := p.fake.issueComments("owner/repo", 303); len(comments) != 1 || !strings.Contains(comments[0], "base_branch") {
		t.Fatalf("first poll comments = %q, want 1 error comment", comments)
	}

	// Updating the issue without re-applying the trigger label must not duplicate the comment.
	p.now = p.now.Add(time.Minute)
	p.fake.mu.Lock()
	issue.updatedAt = p.now
	p.fake.mu.Unlock()
	p.poll(t)
	if comments := p.fake.issueComments("owner/repo", 303); len(comments) != 1 {
		t.Fatalf("repeat poll comments = %q, want still 1", comments)
	}

	// Fixing the base label lets the next poll start the job with the valid base branch.
	p.now = p.now.Add(time.Minute)
	p.fake.mu.Lock()
	issue.labels = []string{"machinist", "base:release/next"}
	issue.updatedAt = p.now
	p.fake.mu.Unlock()
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 1 || listed[0].BaseBranch != "release/next" {
		t.Fatalf("tickets after fixing base label = %+v, want one job with base release/next", listed)
	}
}

func TestGitHubBlockersDoNotHoldIndependentJobs(t *testing.T) {
	p := newGHPolling(t)
	p.tracker.RespectBlockers = true
	var phase int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/dependencies/blocked_by") {
			p.fake.ServeHTTP(w, r)
			return
		}
		if strings.Contains(r.URL.Path, "/issues/2/") {
			fmt.Fprint(w, "[]")
			return
		}
		if r.URL.Query().Get("page") == "2" {
			fmt.Fprint(w, `[{"state":"open"}]`)
			return
		}
		switch phase {
		case 0:
			w.Header().Set("Link", "<http://"+r.Host+r.URL.Path+`?page=2>; rel="next"`)
		case 1:
			w.WriteHeader(403)
			return
		}
		fmt.Fprint(w, `[{"state":"closed"}]`)
	}))
	defer server.Close()
	p.tracker.Endpoint = server.URL
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.fake.addIssue("owner/repo", 1, "Blocked", "wait", "machinist", "alice", p.now)
	p.fake.addIssue("owner/repo", 2, "Ready", "start", "machinist", "alice", p.now.Add(time.Second))
	p.now = p.now.Add(time.Minute)
	p.poll(t)
	if got := p.tickets(t); len(got) != 1 || got[0].Title != "Ready" {
		t.Fatalf("unexpected jobs: %+v", got)
	}
	phase = 1
	p.poll(t)
	if len(p.tickets(t)) != 1 {
		t.Fatal("unreadable blockers started a job")
	}
	phase = 2
	p.poll(t)
	p.poll(t)
	if len(p.tickets(t)) != 2 {
		t.Fatal("expected exactly one new job after unblock")
	}
}

func TestBlockedIssueDoesNotPinPagination(t *testing.T) {
	p := newGHPolling(t)
	p.tracker.RespectBlockers = true
	p.fake.issuePageSize = 1
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/dependencies/blocked_by") {
			if strings.Contains(r.URL.Path, "/issues/1/") {
				fmt.Fprint(w, `[{"state":"open"}]`)
			} else {
				fmt.Fprint(w, "[]")
			}
			return
		}
		p.fake.ServeHTTP(w, r)
	}))
	defer server.Close()
	p.tracker.Endpoint = server.URL
	p.poll(t)
	for i := 1; i <= maxGitHubPages+1; i++ {
		p.now = p.now.Add(time.Minute)
		actor := "mallory"
		if i == 1 || i == maxGitHubPages+1 {
			actor = "alice"
		}
		p.fake.addIssue("owner/repo", i, "issue", "body", "machinist", actor, p.now)
	}
	p.poll(t)
	p.poll(t)
	if len(p.tickets(t)) != 1 {
		t.Fatal("later page starved behind blocker")
	}
}
