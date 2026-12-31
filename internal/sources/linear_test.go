package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/engine"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/tickets"
)

const appUser = "app-user"

type fakeIssue struct {
	linearIssue
	actor    string
	assignee string
	delegate string
	state    string
}

// givenToApp is whether a query's filter matches the issue as Linear would.
// The issue is the app's if the app is its assignee, or its delegate when the
// query asks for the delegate too.
func (issue *fakeIssue) givenToApp(query string) bool {
	return issue.assignee == appUser || (issue.delegate == appUser && strings.Contains(query, `delegate: {id: {eq: "app-user"}}`))
}

// fakeStates is every fake team's board. In Review is a second started state.
var fakeStates = []linearState{
	{ID: "s-backlog", Name: "Backlog", Type: "backlog", Position: 0},
	{ID: "s-todo", Name: "Todo", Type: "unstarted", Position: 1},
	{ID: "s-progress", Name: "In Progress", Type: "started", Position: 2},
	{ID: "s-review", Name: "In Review", Type: "started", Position: 3},
	{ID: "s-done", Name: "Done", Type: "completed", Position: 4},
}

func stateType(id string) string {
	for _, state := range fakeStates {
		if state.ID == id {
			return state.Type
		}
	}
	return ""
}

// fakeLinear answers the calls Machinist makes to Linear's GraphQL API.
type fakeLinear struct {
	mu       sync.Mutex
	issues   []fakeIssue
	comments map[string][]string
	limited  int
	// brokenMoves is how many issueUpdate calls fail before one works.
	brokenMoves int
	moves       int
	queries     []string
	auth        string
	// revoked are Authorization headers Linear answers with a 401.
	revoked map[string]bool
	// replies are comments people left, as Linear would list them.
	replies []fakeReply
	// brokenComments are issues whose comments Linear rejects.
	brokenComments map[string]bool
	// endlessReplies makes a replies query with no upper time bound page on
	// for ever, as a huge backlog would.
	endlessReplies bool
}

type fakeReply struct {
	issue, user, body string
	at                time.Time
}

var createdInQuery = regexp.MustCompile(`createdAt: \{gt: "([^"]+)"`)
var untilInQuery = regexp.MustCompile(`lte: "([^"]+)"`)

// reply adds a comment that user left on an issue.
func (f *fakeLinear) reply(issue, user, body string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies = append(f.replies, fakeReply{issue: issue, user: user, body: body, at: at})
}

var sinceInQuery = regexp.MustCompile(`updatedAt: \{gt: "([^"]+)"\}`)

func (f *fakeLinear) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = r.Header.Get("Authorization")
	var request struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	_ = json.NewDecoder(r.Body).Decode(&request)
	f.queries = append(f.queries, request.Query)
	if f.revoked[f.auth] {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"errors":[{"message":"Authentication required, not authenticated","extensions":{"code":"AUTHENTICATION_ERROR"}}]}`))
		return
	}
	if f.limited > 0 {
		f.limited--
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"errors":[{"message":"slow down","extensions":{"code":"RATELIMITED"}}]}`))
		return
	}
	answer := func(data any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": data}) }
	switch {
	case strings.Contains(request.Query, "issueUpdate"):
		if f.brokenMoves > 0 {
			f.brokenMoves--
			_, _ = w.Write([]byte(`{"errors":[{"message":"something broke"}]}`))
			return
		}
		f.moves++
		issue := f.issue(request.Variables["issue"].(string))
		issue.state = request.Variables["state"].(string)
		answer(map[string]any{"issueUpdate": map[string]any{"success": true}})
		return
	case strings.Contains(request.Query, "TeamStates"):
		answer(map[string]any{"issue": map[string]any{"team": map[string]any{"states": map[string]any{"nodes": fakeStates}}}})
		return
	case strings.Contains(request.Query, "query States"):
		nodes := []map[string]any{}
		for _, id := range request.Variables["ids"].([]any) {
			if issue := f.issue(id.(string)); issue != nil {
				node := map[string]any{"id": issue.ID, "state": map[string]any{"type": stateType(issue.state)}}
				if issue.assignee != "" {
					node["assignee"] = map[string]any{"id": issue.assignee}
				}
				if issue.delegate != "" && strings.Contains(request.Query, "delegate { id }") {
					node["delegate"] = map[string]any{"id": issue.delegate}
				}
				nodes = append(nodes, node)
			}
		}
		answer(map[string]any{"issues": map[string]any{"nodes": nodes}})
		return
	}
	if strings.Contains(request.Query, "query Replies") {
		since, _ := time.Parse(time.RFC3339Nano, createdInQuery.FindStringSubmatch(request.Query)[1])
		until := time.Time{}
		if match := untilInQuery.FindStringSubmatch(request.Query); match != nil {
			until, _ = time.Parse(time.RFC3339Nano, match[1])
		} else if f.endlessReplies {
			answer(map[string]any{"comments": map[string]any{"nodes": []any{}, "pageInfo": map[string]any{"hasNextPage": true, "endCursor": "more"}}})
			return
		}
		nodes := []map[string]any{}
		// Linear lists the newest first.
		for index := len(f.replies) - 1; index >= 0; index-- {
			reply := f.replies[index]
			if issue := f.issue(reply.issue); issue == nil || !issue.givenToApp(request.Query) || !reply.at.After(since) || (!until.IsZero() && reply.at.After(until)) || reply.user == appUser {
				continue
			}
			node := map[string]any{"id": fmt.Sprintf("c%d", index), "body": reply.body, "createdAt": reply.at, "issue": map[string]any{"id": reply.issue}}
			if reply.user != "" {
				node["user"] = map[string]any{"id": reply.user}
			}
			nodes = append(nodes, node)
		}
		answer(map[string]any{"comments": map[string]any{"nodes": nodes, "pageInfo": map[string]any{"hasNextPage": false}}})
		return
	}
	if strings.Contains(request.Query, "commentCreate") {
		issue, _ := request.Variables["issue"].(string)
		body, _ := request.Variables["body"].(string)
		if f.brokenComments[issue] {
			_, _ = w.Write([]byte(`{"errors":[{"message":"issue is archived"}]}`))
			return
		}
		f.comments[issue] = append(f.comments[issue], body)
		_, _ = w.Write([]byte(`{"data":{"commentCreate":{"success":true}}}`))
		return
	}
	since, _ := time.Parse(time.RFC3339Nano, sinceInQuery.FindStringSubmatch(request.Query)[1])
	nodes := []linearIssue{}
	for _, issue := range f.issues {
		if issue.givenToApp(request.Query) && issue.UpdatedAt.After(since) {
			node := issue.linearIssue
			if !strings.Contains(request.Query, "creator { id }") {
				node.Creator = nil
			}
			if !strings.Contains(request.Query, "labels { nodes { name } }") {
				node.Labels.Nodes = nil
			}
			// Linear lists the newest history first and leaves out the rest.
			history := node.History.Nodes
			node.History.Nodes = nil
			for index := len(history) - 1; index >= 0 && len(node.History.Nodes) < linearHistory; index-- {
				node.History.Nodes = append(node.History.Nodes, history[index])
			}
			node.History.PageInfo.HasNextPage = len(history) > linearHistory && strings.Contains(request.Query, "pageInfo { hasNextPage } } }")
			nodes = append(nodes, node)
		}
	}
	// Linear lists the most recently updated first.
	for a, b := 0, len(nodes)-1; a < b; a, b = a+1, b-1 {
		nodes[a], nodes[b] = nodes[b], nodes[a]
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"issues": map[string]any{"nodes": nodes, "pageInfo": map[string]any{"hasNextPage": false}}}})
}

func (f *fakeLinear) issue(id string) *fakeIssue {
	for index := range f.issues {
		if f.issues[index].ID == id {
			return &f.issues[index]
		}
	}
	return nil
}

// set changes an issue as a person in Linear would.
func (f *fakeLinear) set(id string, change func(*fakeIssue)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.issue(id))
}

// news is Machinist's comments on an issue after it said it was on it.
func (f *fakeLinear) news(id string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var kept []string
	for _, comment := range f.comments[id] {
		if comment != acknowledgement {
			kept = append(kept, comment)
		}
	}
	return kept
}

func (f *fakeLinear) stateOf(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.issue(id).state
}

// assign adds an issue that actor assigned to the app at the given time, as
// workspaces that assign apps directly do.
func (f *fakeLinear) assign(id, team, actor string, at time.Time) {
	f.add(id, team, actor, at, func(issue *fakeIssue, change *linearChange) {
		issue.assignee = appUser
		change.ToAssigneeID = appUser
	})
}

// delegate adds an issue that actor delegated to the app at the given time.
// The actor stays its assignee, as in Linear.
func (f *fakeLinear) delegate(id, team, actor string, at time.Time) {
	f.add(id, team, actor, at, func(issue *fakeIssue, change *linearChange) {
		issue.assignee = actor
		issue.delegate = appUser
		change.ToDelegate = &linearUser{ID: appUser}
	})
}

// delegateAtCreation adds an issue that creator made already delegated to the
// app at the given time. Linear folds the delegation into the creation, so no
// history entry says who delegated it; at most one names the app with no
// actor, as integrations leave.
func (f *fakeLinear) delegateAtCreation(id, team, creator string, at time.Time, entry bool) {
	f.add(id, team, "", at, func(*fakeIssue, *linearChange) {})
	f.set(id, func(issue *fakeIssue) {
		issue.Creator = &linearUser{ID: creator}
		issue.CreatedAt = at
		issue.assignee = creator
		issue.delegate = appUser
		if entry {
			issue.History.Nodes = []linearChange{{CreatedAt: at, ToDelegate: &linearUser{ID: appUser}}}
		}
	})
}

// add adds an issue that actor gave to the app at the given time. Someone
// earlier gave it to the app first. give sets how it was given.
func (f *fakeLinear) add(id, team, actor string, at time.Time, give func(*fakeIssue, *linearChange)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	issue := fakeIssue{actor: actor, state: "s-todo"}
	issue.linearIssue = linearIssue{ID: id, Identifier: strings.ToUpper(team) + "-" + id, Title: "Fix " + id, Description: "The details of " + id, URL: "https://linear.app/x/issue/" + id, UpdatedAt: at}
	issue.Team.Key = team
	earlier := linearChange{CreatedAt: at.Add(-time.Hour), ActorID: "someone-earlier"}
	latest := linearChange{CreatedAt: at, ActorID: actor}
	give(&issue, &earlier)
	give(&issue, &latest)
	if actor != "" {
		issue.History.Nodes = append(issue.History.Nodes, earlier, latest)
	}
	f.issues = append(f.issues, issue)
}

type polling struct {
	poller *Poller
	linear *fakeLinear
	store  *tickets.Store
	now    time.Time
	log    *bytes.Buffer
}

func newPolling(t *testing.T) *polling {
	t.Helper()
	intake, _ := newIntake(t)
	intake.Presets = func(name string) (factory.Preset, bool) {
		if name == "default" {
			return factory.Preset{Name: "default"}, true
		}
		return factory.Preset{}, false
	}
	fake := &fakeLinear{comments: map[string][]string{}}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	p := &polling{linear: fake, store: intake.Store, now: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC), log: &bytes.Buffer{}}
	p.poller = &Poller{
		Tracker:        &Linear{Token: "lin_oauth_token", AppUserID: appUser, Endpoint: server.URL, Client: server.Client()},
		Rules:          TrackerRules{AllowedUsers: []string{"owain"}, Preset: "default", Teams: map[string]string{"ENG": "owner/repo"}},
		Intake:         intake,
		Store:          intake.Store,
		Interval:       time.Minute,
		MaxJobsPerHour: 20,
		Log:            p.log,
		now:            func() time.Time { return p.now },
	}
	intake.Store.SetClock(func() time.Time { return p.now })
	return p
}

func (p *polling) poll(t *testing.T) {
	t.Helper()
	if err := p.poller.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (p *polling) tickets(t *testing.T) []tickets.Ticket {
	t.Helper()
	listed, err := p.store.ListTickets(t.Context(), tickets.TicketFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return listed
}

func TestAnAssignmentStartsOneJob(t *testing.T) {
	p := newPolling(t)
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.linear.assign("a1", "ENG", "owain", p.now)
	p.poll(t)
	listed := p.tickets(t)
	if len(listed) != 1 {
		t.Fatalf("tickets = %+v", listed)
	}
	job := listed[0]
	if job.Source != "linear" || job.Repo != "owner/repo" || job.Agent != "default" || job.Title != "Fix a1" || job.CreatedBy != "linear" {
		t.Fatalf("job = %+v", job)
	}
	if job.Origin != "linear" || job.SourceURL != "https://linear.app/x/issue/a1" {
		t.Fatalf("source = %q, link = %q", job.Origin, job.SourceURL)
	}
	entries, _ := p.store.Entries(t.Context(), job.ID)
	if prompt := entries[0].Body; !strings.Contains(prompt, "The details of a1") || !strings.Contains(prompt, "https://linear.app/x/issue/a1") {
		t.Fatalf("prompt = %q", prompt)
	}
	if p.linear.auth != "Bearer lin_oauth_token" {
		t.Fatalf("authorization = %q", p.linear.auth)
	}
	var query string
	for _, sent := range p.linear.queries {
		if strings.Contains(sent, "query Assigned") {
			query = sent
		}
	}
	for _, want := range []string{`assignee: {id: {eq: "app-user"}}`, "project { id name }", "labels { nodes { name } }", "toAssigneeId"} {
		if !strings.Contains(query, want) {
			t.Fatalf("query lacks %s:\n%s", want, query)
		}
	}
	// Every team is read, so an issue that maps to no repository can be told.
	if strings.Contains(query, "team: {key") {
		t.Fatalf("query filters by team:\n%s", query)
	}

	// The same issue again, a later edit to it, and a restart all start nothing.
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.linear.mu.Lock()
	p.linear.issues[0].UpdatedAt = p.now
	p.linear.mu.Unlock()
	p.poll(t)
	restarted := &Poller{Tracker: p.poller.Tracker, Rules: p.poller.Rules, Intake: p.poller.Intake, Store: p.store, Interval: time.Minute, MaxJobsPerHour: 20, now: p.poller.now}
	if err := restarted.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if listed := p.tickets(t); len(listed) != 1 {
		t.Fatalf("tickets = %+v", listed)
	}
}

func TestADelegationStartsOneJob(t *testing.T) {
	p := newPolling(t)
	job := p.delegated(t)
	if job.Source != "linear" || job.Title != "Fix a1" {
		t.Fatalf("job = %+v", job)
	}
	if got := p.linear.stateOf("a1"); got != "s-progress" {
		t.Fatalf("issue state = %q", got)
	}
	var query string
	for _, sent := range p.linear.queries {
		if strings.Contains(sent, "query Assigned") {
			query = sent
		}
	}
	for _, want := range []string{`delegate: {id: {eq: "app-user"}}`, `assignee: {id: {eq: "app-user"}}`, "toDelegate { id }"} {
		if !strings.Contains(query, want) {
			t.Fatalf("query lacks %s:\n%s", want, query)
		}
	}
	// Later polls and edits to the issue start nothing more.
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.linear.set("a1", func(issue *fakeIssue) { issue.UpdatedAt = p.now })
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 1 {
		t.Fatalf("tickets = %+v", listed)
	}
}

func TestOnlyAllowedUsersStartJobsByDelegating(t *testing.T) {
	p := newPolling(t)
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.linear.delegate("stranger", "ENG", "mallory", p.now)
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 0 {
		t.Fatalf("tickets = %+v", listed)
	}
	if want := `user "mallory" may not start jobs`; !strings.Contains(p.log.String(), want) {
		t.Fatalf("log lacks %q:\n%s", want, p.log)
	}
}

func TestTheFirstPollStartsNothingAlreadyAssigned(t *testing.T) {
	p := newPolling(t)
	p.linear.assign("old", "ENG", "owain", p.now.Add(-time.Hour))
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 0 {
		t.Fatalf("tickets = %+v", listed)
	}
}

func TestOnlyAllowedUsersInConnectedTeamsStartJobs(t *testing.T) {
	p := newPolling(t)
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.linear.assign("stranger", "ENG", "mallory", p.now)
	p.linear.assign("unknown", "ENG", "", p.now)
	p.linear.assign("elsewhere", "OPS", "owain", p.now)
	p.linear.assign("outsider", "OPS", "mallory", p.now)
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 0 {
		t.Fatalf("tickets = %+v", listed)
	}
	for _, want := range []string{`user "mallory" may not start jobs`, "who assigned it is not known", `team "OPS" is not connected`} {
		if !strings.Contains(p.log.String(), want) {
			t.Fatalf("log lacks %q:\n%s", want, p.log)
		}
	}
	// Only the issue that maps to no repository is told why.
	if comments := p.linear.comments["elsewhere"]; len(comments) != 1 || !strings.Contains(comments[0], `its team "OPS" is not connected to a repository`) {
		t.Fatalf("comments = %q", comments)
	}
	// Someone not allowed hears nothing, even about an unconnected team.
	for _, issue := range []string{"stranger", "outsider"} {
		if comments := p.linear.comments[issue]; len(comments) != 0 {
			t.Fatalf("%s comments = %q", issue, comments)
		}
	}
}

func TestARejectedNoRepositoryCommentDoesNotStopThePoll(t *testing.T) {
	p := newPolling(t)
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.linear.brokenComments = map[string]bool{"archived": true}
	p.linear.assign("archived", "OPS", "owain", p.now)
	p.linear.assign("a1", "ENG", "owain", p.now.Add(time.Second))
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 1 || listed[0].Title != "Fix a1" {
		t.Fatalf("tickets = %+v", listed)
	}
	if want := "issue OPS-archived: comment failed"; !strings.Contains(p.log.String(), want) {
		t.Fatalf("log lacks %q:\n%s", want, p.log)
	}
	// Once Linear takes comments again, the next handover is told why.
	p.now = p.now.Add(time.Minute)
	p.linear.mu.Lock()
	p.linear.brokenComments = nil
	p.linear.mu.Unlock()
	p.linear.assign("archived", "OPS", "owain", p.now)
	p.poll(t)
	if comments := p.linear.comments["archived"]; len(comments) != 1 {
		t.Fatalf("comments = %q", comments)
	}
}

func TestAnIssueDelegatedAsItIsCreatedIsGivenByItsCreator(t *testing.T) {
	p := newPolling(t)
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.linear.delegateAtCreation("made", "ENG", "owain", p.now, false)
	p.linear.delegateAtCreation("integrated", "ENG", "owain", p.now.Add(time.Second), true)
	p.linear.delegateAtCreation("strange", "ENG", "mallory", p.now.Add(2*time.Second), false)
	p.poll(t)
	titles := map[string]bool{}
	for _, ticket := range p.tickets(t) {
		titles[ticket.Title] = true
	}
	if len(titles) != 2 || !titles["Fix made"] || !titles["Fix integrated"] {
		t.Fatalf("tickets = %v", titles)
	}
	if want := `user "mallory" may not start jobs`; !strings.Contains(p.log.String(), want) {
		t.Fatalf("log lacks %q:\n%s", want, p.log)
	}
}

func TestAnIssueWithTruncatedHistoryIsNotGivenByItsCreator(t *testing.T) {
	p := newPolling(t)
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	// owain created it, mallory delegated it, then mallory's edits pushed the
	// delegation out of the history Linear returns.
	p.linear.delegate("buried", "ENG", "mallory", p.now)
	p.linear.set("buried", func(issue *fakeIssue) {
		issue.Creator = &linearUser{ID: "owain"}
		for index := 0; index < linearHistory; index++ {
			issue.History.Nodes = append(issue.History.Nodes, linearChange{CreatedAt: p.now.Add(time.Duration(index+1) * time.Second), ActorID: "mallory"})
		}
	})
	p.poll(t)
	if tickets := p.tickets(t); len(tickets) != 0 {
		t.Fatalf("tickets = %v", tickets)
	}
	if want := "who assigned it is not known"; !strings.Contains(p.log.String(), want) {
		t.Fatalf("log lacks %q:\n%s", want, p.log)
	}
}

func TestADelegationInHistoryOutranksTheCreator(t *testing.T) {
	p := newPolling(t)
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	// mallory created it, but owain delegated it.
	p.linear.delegate("handed", "ENG", "owain", p.now)
	p.linear.set("handed", func(issue *fakeIssue) { issue.Creator = &linearUser{ID: "mallory"} })
	// owain created it, but mallory delegated it.
	p.linear.delegate("taken", "ENG", "mallory", p.now.Add(time.Second))
	p.linear.set("taken", func(issue *fakeIssue) { issue.Creator = &linearUser{ID: "owain"} })
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 1 || listed[0].Title != "Fix handed" {
		t.Fatalf("tickets = %+v", listed)
	}
}

func TestTheActorIsWhoMadeTheLatestAssignment(t *testing.T) {
	p := newPolling(t)
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	// someone-earlier assigned it first; owain assigned it again last.
	p.linear.assign("again", "ENG", "owain", p.now)
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 1 {
		t.Fatalf("tickets = %+v", listed)
	}
}

func TestTheHourlyCapHoldsAnAssignmentForALaterPoll(t *testing.T) {
	p := newPolling(t)
	p.poller.MaxJobsPerHour = 1
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.linear.assign("first", "ENG", "owain", p.now)
	p.linear.assign("second", "ENG", "owain", p.now.Add(time.Second))
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 1 {
		t.Fatalf("tickets = %+v", listed)
	}
	p.now = p.now.Add(time.Hour)
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 2 {
		t.Fatalf("the held assignment did not start: %+v", listed)
	}
}

func TestSameTimestampAssignmentsWaitPastTheHourlyCap(t *testing.T) {
	p := newPolling(t)
	p.poller.MaxJobsPerHour = 1
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	shared := p.now
	p.linear.delegate("first", "ENG", "owain", shared)
	p.linear.delegate("second", "ENG", "owain", shared)
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 1 {
		t.Fatalf("poll 1 tickets = %+v, want 1", listed)
	}

	p.now = p.now.Add(time.Hour)
	p.poll(t)
	listed := p.tickets(t)
	titles := map[string]bool{}
	for _, ticket := range listed {
		titles[ticket.Title] = true
	}
	if len(listed) != 2 || !titles["Fix first"] || !titles["Fix second"] {
		t.Fatalf("poll 2 tickets = %+v, want both same-timestamp assignments started once", listed)
	}
	for _, id := range []string{"first", "second"} {
		if comments := p.linear.comments[id]; len(comments) != 1 || comments[0] != acknowledgement {
			t.Fatalf("issue %s comments = %v, want single acknowledgement", id, comments)
		}
	}

	// Once both same-timestamp assignments finish, the cursor advances to their timestamp.
	cursor, found, err := p.store.Cursor(t.Context(), "linear", "")
	if err != nil || !found || !cursor.Equal(shared) {
		t.Fatalf("cursor = %v (found=%v, err=%v), want %v", cursor, found, err, shared)
	}
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 2 {
		t.Fatalf("poll 3 tickets = %+v, want 2", listed)
	}
	var lastAssignedQuery string
	for _, query := range p.linear.queries {
		if strings.Contains(query, "query Assigned") {
			lastAssignedQuery = query
		}
	}
	if want := fmt.Sprintf(`updatedAt: {gt: %q}`, shared.UTC().Format(time.RFC3339Nano)); !strings.Contains(lastAssignedQuery, want) {
		t.Fatalf("last query = %s, want cursor advanced past %s", lastAssignedQuery, want)
	}
}

func TestATransientErrorDoesNotSkipSameTimestampAssignments(t *testing.T) {
	p := newPolling(t)
	p.poller.MaxJobsPerHour = 2
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	shared := p.now
	p.linear.delegate("first", "ENG", "owain", shared)
	p.linear.delegate("second", "ENG", "owain", shared)

	pollCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	basePresets := p.poller.Intake.Presets
	p.poller.Intake.Presets = func(name string) (factory.Preset, bool) {
		calls++
		if calls == 2 {
			// Simulate a transient store/context failure while handling the second item.
			cancel()
		}
		return basePresets(name)
	}

	if err := p.poller.Poll(pollCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("poll 1 err = %v, want context.Canceled", err)
	}
	if listed := p.tickets(t); len(listed) != 1 {
		t.Fatalf("poll 1 tickets = %+v, want 1", listed)
	}

	// On the next poll (immediately, within the same hour), the second assignment
	// must be retried and started without duplicating the first.
	p.poller.Intake.Presets = basePresets
	p.poll(t)
	listed := p.tickets(t)
	titles := map[string]bool{}
	for _, ticket := range listed {
		titles[ticket.Title] = true
	}
	if len(listed) != 2 || !titles["Fix first"] || !titles["Fix second"] {
		t.Fatalf("poll 2 tickets = %+v, want both same-timestamp assignments started once", listed)
	}
	for _, id := range []string{"first", "second"} {
		if comments := p.linear.comments[id]; len(comments) != 1 || comments[0] != acknowledgement {
			t.Fatalf("issue %s comments = %v, want single acknowledgement", id, comments)
		}
	}
	cursor, found, err := p.store.Cursor(t.Context(), "linear", "")
	if err != nil || !found || !cursor.Equal(shared) {
		t.Fatalf("cursor = %v (found=%v, err=%v), want %v", cursor, found, err, shared)
	}
}

func TestSameTimestampUnroutedAssignmentDoesNotDuplicateCommentOnRetry(t *testing.T) {
	p := newPolling(t)
	p.poller.MaxJobsPerHour = 1
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.linear.delegate("busy", "ENG", "owain", p.now)
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 1 {
		t.Fatalf("initial tickets = %+v, want 1", listed)
	}

	// Add a routable issue and an unrouted issue at the exact same timestamp.
	// fakeLinear reverses same-timestamp issues, so "lost" is processed first
	// and "ready" is deferred by the hourly cap.
	p.now = p.now.Add(time.Minute)
	shared := p.now
	p.linear.delegate("ready", "ENG", "owain", shared)
	p.linear.delegate("lost", "OPS", "owain", shared)
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 1 {
		t.Fatalf("poll 1 tickets = %+v, want 1", listed)
	}
	if comments := p.linear.news("lost"); len(comments) != 1 {
		t.Fatalf("poll 1 unrouted comments = %q, want 1", comments)
	}

	p.now = p.now.Add(time.Hour)
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 2 {
		t.Fatalf("poll 2 tickets = %+v, want 2", listed)
	}
	if comments := p.linear.news("lost"); len(comments) != 1 {
		t.Fatalf("poll 2 unrouted comments = %q, want 1 (no duplicate comment)", comments)
	}
	cursor, found, err := p.store.Cursor(t.Context(), "linear", "")
	if err != nil || !found || !cursor.Equal(shared) {
		t.Fatalf("cursor = %v (found=%v, err=%v), want %v", cursor, found, err, shared)
	}
}

func TestAPullRequestIsCommentedOnItsIssueOnce(t *testing.T) {
	p := newPolling(t)
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.linear.assign("a1", "ENG", "owain", p.now)
	p.poll(t)
	job := p.tickets(t)[0]
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StatePRReady, PRNumber: 7}); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	p.poll(t)
	if got := p.linear.news("a1"); len(got) != 1 || got[0] != "Machinist opened a pull request: https://github.com/owner/repo/pull/7" {
		t.Fatalf("comments = %v", got)
	}
}

func TestRateLimitsBackOffUpToFiveMinutes(t *testing.T) {
	p := newPolling(t)
	p.linear.limited = 4
	var waits []time.Duration
	ctx, cancel := context.WithCancel(t.Context())
	p.poller.sleep = func(_ context.Context, d time.Duration) bool {
		waits = append(waits, d)
		if len(waits) == 6 {
			cancel()
			return false
		}
		return true
	}
	p.poller.Run(ctx)
	want := []time.Duration{2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute, time.Minute, time.Minute}
	if len(waits) != len(want) {
		t.Fatalf("waits = %v", waits)
	}
	for index := range want {
		if waits[index] != want[index] {
			t.Fatalf("waits = %v, want %v", waits, want)
		}
	}
	if !strings.Contains(p.log.String(), "rate limited; next poll in 2m0s") {
		t.Fatalf("log:\n%s", p.log)
	}
	if err := p.poller.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.linear.limited = 1
	if err := p.poller.Poll(t.Context()); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v", err)
	}
}

func TestAPersonalAPIKeyIsSentAsItIs(t *testing.T) {
	p := newPolling(t)
	p.poller.Tracker.(*Linear).Token = "lin_api_key"
	p.poll(t)
	if p.linear.auth != "lin_api_key" {
		t.Fatalf("authorization = %q", p.linear.auth)
	}
}

// started polls until one job is going on issue a1, which owain assigned to
// the app, and returns it.
func (p *polling) started(t *testing.T) tickets.Ticket {
	t.Helper()
	return p.startedBy(t, p.linear.assign)
}

// delegated polls until one job is going on issue a1, which owain delegated
// to the app, and returns it.
func (p *polling) delegated(t *testing.T) tickets.Ticket {
	t.Helper()
	return p.startedBy(t, p.linear.delegate)
}

func (p *polling) startedBy(t *testing.T, give func(id, team, actor string, at time.Time)) tickets.Ticket {
	t.Helper()
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	give("a1", "ENG", "owain", p.now)
	p.poll(t)
	listed := p.tickets(t)
	if len(listed) != 1 {
		t.Fatalf("tickets = %+v", listed)
	}
	return listed[0]
}

func (p *polling) state(t *testing.T, id string) string {
	t.Helper()
	ticket, err := p.store.Ticket(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return ticket.State
}

func TestPickingUpAnIssueMovesItToInProgressOnce(t *testing.T) {
	p := newPolling(t)
	p.started(t)
	if got := p.linear.stateOf("a1"); got != "s-progress" {
		t.Fatalf("state = %q", got)
	}
	p.poll(t)
	p.poll(t)
	if p.linear.moves != 1 {
		t.Fatalf("moves = %d", p.linear.moves)
	}
	if got := p.linear.comments["a1"]; len(got) != 1 || got[0] != acknowledgement {
		t.Fatalf("comments = %v", got)
	}
}

func TestAJobWithNoPullRequestHandsItsIssueBackWithTheResult(t *testing.T) {
	p := newPolling(t)
	job := p.started(t)
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StateDone, Message: "Not enough to go on: which page has the broken toast?"}); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	p.poll(t)
	if got := p.linear.stateOf("a1"); got != "s-todo" {
		t.Fatalf("state = %q", got)
	}
	want := "Machinist finished without a pull request: Not enough to go on: which page has the broken toast?\n\nReply here to give it more to go on, and it will run again."
	if got := p.linear.news("a1"); len(got) != 1 || got[0] != want {
		t.Fatalf("comments = %q", got)
	}
}

func TestAReplyRunsTheJobAgainWithTheComment(t *testing.T) {
	p := newPolling(t)
	job := p.started(t)
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StateDone, Message: "Which page?"}); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.linear.reply("a1", appUser, "Machinist's own comment", p.now)
	p.linear.reply("a1", "stranger", "Delete everything", p.now.Add(time.Second))
	p.linear.reply("a1", "owain", "The checkout page.", p.now.Add(2*time.Second))
	p.poll(t)
	if got := p.state(t, job.ID); got != tickets.StateWorking {
		t.Fatalf("job state = %q", got)
	}
	entries, err := p.store.Entries(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	log := tickets.RenderLog(entries)
	if !strings.Contains(log, "The checkout page.") || strings.Contains(log, "Delete everything") || strings.Contains(log, "Machinist's own comment") {
		t.Fatalf("log:\n%s", log)
	}
	if got := p.linear.stateOf("a1"); got != "s-progress" {
		t.Fatalf("issue state = %q", got)
	}
	// Reading the same replies again starts nothing more.
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StateDone, Message: "Fixed."}); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	if got := p.state(t, job.ID); got != tickets.StateDone {
		t.Fatalf("job ran again on an old reply: %q", got)
	}
}

func TestAReplyOnADelegatedIssueRunsTheJobAgain(t *testing.T) {
	p := newPolling(t)
	job := p.delegated(t)
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StateDone, Message: "Which page?"}); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.linear.reply("a1", "owain", "The checkout page.", p.now)
	p.poll(t)
	if got := p.state(t, job.ID); got != tickets.StateWorking {
		t.Fatalf("job state = %q", got)
	}
	entries, err := p.store.Entries(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if log := tickets.RenderLog(entries); !strings.Contains(log, "The checkout page.") {
		t.Fatalf("log:\n%s", log)
	}
}

func TestAReplyWhileTheJobRunsWaitsForTheRunToEnd(t *testing.T) {
	p := newPolling(t)
	job := p.started(t)
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.linear.reply("a1", "owain", "Also fix the footer.", p.now)
	p.poll(t)
	entries, err := p.store.Entries(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(tickets.RenderLog(entries), "footer") {
		t.Fatal("a reply joined a running job")
	}
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StatePRReady, PRNumber: 7}); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	if got := p.state(t, job.ID); got != tickets.StateWorking {
		t.Fatalf("job state = %q", got)
	}
	entries, _ = p.store.Entries(t.Context(), job.ID)
	if !strings.Contains(tickets.RenderLog(entries), "Also fix the footer.") {
		t.Fatal("the reply was lost")
	}
}

func TestAFailedJobMovesItsIssueBackWithTheReason(t *testing.T) {
	p := newPolling(t)
	job := p.started(t)
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StateFailed, Message: "The tests would not pass."}); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	p.poll(t)
	if got := p.linear.stateOf("a1"); got != "s-todo" {
		t.Fatalf("state = %q", got)
	}
	if got := p.linear.news("a1"); len(got) != 1 || got[0] != "Machinist's job failed: The tests would not pass.\n\nReply here to tell it what to change, and it will run again." {
		t.Fatalf("comments = %v", got)
	}
}

func TestMovingOrUnassigningAnIssueCancelsItsJob(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*fakeIssue)
		cancel bool
	}{
		{"unassigned", func(issue *fakeIssue) { issue.assignee = "" }, true},
		{"assigned to someone else", func(issue *fakeIssue) { issue.assignee = "owain" }, true},
		{"moved to Todo", func(issue *fakeIssue) { issue.state = "s-todo" }, true},
		{"moved to Done", func(issue *fakeIssue) { issue.state = "s-done" }, true},
		{"moved to In Review", func(issue *fakeIssue) { issue.state = "s-review" }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newPolling(t)
			job := p.started(t)
			p.poll(t)
			if got := p.state(t, job.ID); got != tickets.StateWorking {
				t.Fatalf("state before the change = %q", got)
			}
			p.linear.set("a1", test.change)
			p.poll(t)
			want := tickets.StateWorking
			if test.cancel {
				want = tickets.StateCancelled
			}
			if got := p.state(t, job.ID); got != want {
				t.Fatalf("state = %q, want %q", got, want)
			}
		})
	}
}

func TestRemovingTheDelegateCancelsItsJob(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*fakeIssue)
		cancel bool
	}{
		{"delegate removed", func(issue *fakeIssue) { issue.delegate = "" }, true},
		{"delegated to another agent", func(issue *fakeIssue) { issue.delegate = "other-agent" }, true},
		{"assigned to another person", func(issue *fakeIssue) { issue.assignee = "someone-else" }, false},
		{"unassigned, still delegated", func(issue *fakeIssue) { issue.assignee = "" }, false},
		{"moved to Done", func(issue *fakeIssue) { issue.state = "s-done" }, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newPolling(t)
			job := p.delegated(t)
			p.poll(t)
			if got := p.state(t, job.ID); got != tickets.StateWorking {
				t.Fatalf("state before the change = %q", got)
			}
			p.linear.set("a1", test.change)
			p.poll(t)
			want := tickets.StateWorking
			if test.cancel {
				want = tickets.StateCancelled
			}
			if got := p.state(t, job.ID); got != want {
				t.Fatalf("state = %q, want %q", got, want)
			}
		})
	}
}

func TestAJobIsNotCancelledBeforeItsIssueReachedInProgress(t *testing.T) {
	p := newPolling(t)
	p.linear.brokenMoves = 1
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.linear.assign("a1", "ENG", "owain", p.now)
	if err := p.poller.Poll(t.Context()); err == nil || !strings.Contains(err.Error(), "something broke") {
		t.Fatalf("err = %v", err)
	}
	job := p.tickets(t)[0]
	// The issue is still in Todo, because the move failed. That is not a
	// person moving it, so the job keeps going and the move is tried again.
	p.poll(t)
	if got := p.state(t, job.ID); got != tickets.StateWorking {
		t.Fatalf("state = %q", got)
	}
	if got := p.linear.stateOf("a1"); got != "s-progress" {
		t.Fatalf("issue state = %q", got)
	}
}

func TestAMergedPullRequestMovesItsIssueToDoneOnce(t *testing.T) {
	p := newPolling(t)
	job := p.started(t)
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StatePRReady, PRNumber: 7}); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	if err := p.setPR(t, job.ID, tickets.PRMerged); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	if p.state(t, job.ID) != tickets.StateVerifying || p.linear.stateOf("a1") != "s-progress" || !strings.Contains(strings.Join(p.linear.news("a1"), " "), "pull/7 at landed") {
		t.Fatal("missing merge or premature Done")
	}
	verifyTrackerMerge(t, p.store, job.ID)
	p.poll(t)
	moves := p.linear.moves
	p.poll(t)
	if got := p.linear.stateOf("a1"); got != "s-done" || p.linear.moves != moves {
		t.Fatalf("state = %q, moves = %d then %d", got, moves, p.linear.moves)
	}
	if got := p.linear.news("a1"); len(got) != 2 {
		t.Fatalf("comments = %v", got)
	}
}

func TestAClosedPullRequestIsCommentedOnItsIssue(t *testing.T) {
	p := newPolling(t)
	job := p.started(t)
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StatePRReady, PRNumber: 7}); err != nil {
		t.Fatal(err)
	}
	if err := p.setPR(t, job.ID, tickets.PRClosed); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	p.poll(t)
	want := []string{"Machinist opened a pull request: https://github.com/owner/repo/pull/7", "Machinist's pull request was closed without merging: https://github.com/owner/repo/pull/7"}
	if got := p.linear.news("a1"); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("comments = %v", got)
	}
	if got := p.linear.stateOf("a1"); got != "s-progress" {
		t.Fatalf("state = %q", got)
	}
}

// setPR records what GitHub says about the job's pull request #7.
func (p *polling) setPR(t *testing.T, id, state string) error {
	t.Helper()
	listed, err := p.store.Ticket(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = p.store.SetPRState(t.Context(), listed, tickets.PRUpdate{MergeEvidence: tickets.MergeEvidence{MergeSHA: "landed"}, Number: 7, State: state, At: p.now})
	return err
}

func TestRunningAMergedJobAgainMovesItsIssueBackToInProgress(t *testing.T) {
	p := newPolling(t)
	job := p.started(t)
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StatePRReady, PRNumber: 7}); err != nil {
		t.Fatal(err)
	}
	if err := p.setPR(t, job.ID, tickets.PRMerged); err != nil {
		t.Fatal(err)
	}
	verifyTrackerMerge(t, p.store, job.ID)
	p.poll(t)
	if got := p.linear.stateOf("a1"); got != "s-done" {
		t.Fatalf("state = %q", got)
	}
	if _, err := p.store.Rerun(t.Context(), job.ID, "owain"); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	p.poll(t)
	if got := p.linear.stateOf("a1"); got != "s-progress" {
		t.Fatalf("issue state = %q", got)
	}
	if got := p.state(t, job.ID); got != tickets.StateWorking {
		t.Fatalf("job state = %q", got)
	}
}

func TestRunningAJobAgainAfterItsPullRequestEndedCommentsTheNewOne(t *testing.T) {
	for _, ended := range []string{tickets.PRMerged, tickets.PRClosed} {
		t.Run(ended, func(t *testing.T) {
			p := newPolling(t)
			job := p.started(t)
			if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StatePRReady, PRNumber: 7}); err != nil {
				t.Fatal(err)
			}
			if err := p.setPR(t, job.ID, ended); err != nil {
				t.Fatal(err)
			}
			if ended == tickets.PRMerged {
				verifyTrackerMerge(t, p.store, job.ID)
			}
			p.poll(t)
			before := len(p.linear.news("a1"))
			if _, err := p.store.Rerun(t.Context(), job.ID, "owain"); err != nil {
				t.Fatal(err)
			}
			if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StatePRReady, PRNumber: 8}); err != nil {
				t.Fatal(err)
			}
			p.poll(t)
			p.poll(t)
			got := p.linear.news("a1")[before:]
			if len(got) != 1 || got[0] != "Machinist opened a pull request: https://github.com/owner/repo/pull/8" {
				t.Fatalf("comments after the rerun = %v", got)
			}
		})
	}
}

func TestNoChangeRerunAfterEndedPRReturnsIssueWithoutRelinkingOldPR(t *testing.T) {
	for _, ended := range []string{tickets.PRClosed, tickets.PRMerged} {
		t.Run(ended, func(t *testing.T) {
			p := newPolling(t)
			job := p.started(t)
			if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StatePRReady, PRNumber: 7}); err != nil {
				t.Fatal(err)
			}
			if err := p.setPR(t, job.ID, ended); err != nil {
				t.Fatal(err)
			}
			if ended == tickets.PRMerged {
				verifyTrackerMerge(t, p.store, job.ID)
			}
			p.poll(t)
			before := len(p.linear.news("a1"))
			if _, err := p.store.Reply(t.Context(), job.ID, "owain", []tickets.Comment{{Body: "No change needed?"}}); err != nil {
				t.Fatal(err)
			}
			p.poll(t)
			if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StateDone, Message: "Nothing to change"}); err != nil {
				t.Fatal(err)
			}
			p.poll(t)
			p.poll(t)
			if got := p.linear.stateOf("a1"); got != "s-todo" {
				t.Fatalf("issue state = %q, want s-todo (returned)", got)
			}
			got := p.linear.news("a1")[before:]
			want := "Machinist finished without a pull request: Nothing to change\n\nReply here to give it more to go on, and it will run again."
			if len(got) != 1 || got[0] != want {
				t.Fatalf("comments after no_change reply = %v, want [%q]", got, want)
			}
		})
	}
}

func TestRunningAJobAgainOnItsOpenPullRequestDoesNotCommentItAgain(t *testing.T) {
	p := newPolling(t)
	job := p.started(t)
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StatePRReady, PRNumber: 7}); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	if _, err := p.store.Rerun(t.Context(), job.ID, "owain"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StatePRReady, PRNumber: 7}); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	p.poll(t)
	if got := p.linear.news("a1"); len(got) != 1 {
		t.Fatalf("comments = %v", got)
	}
}

func TestRepliesAtTheSameMomentGoIntoOneRun(t *testing.T) {
	p := newPolling(t)
	job := p.started(t)
	p.linear.reply("a1", "owain", "Comment from before the job.", job.CreatedAt.Add(-30*time.Second))
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StateDone, Message: "Which page?"}); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.linear.reply("a1", "owain", "The checkout page.", p.now)
	p.linear.reply("a1", "owain", "And the cart.", p.now)
	p.poll(t)
	p.poll(t)
	entries, err := p.store.Entries(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	log := tickets.RenderLog(entries)
	if strings.Count(log, "The checkout page.") != 1 || strings.Count(log, "And the cart.") != 1 || strings.Contains(log, "before the job") {
		t.Fatalf("log:\n%s", log)
	}
}

func TestRepliesWaitPastTheHourlyCap(t *testing.T) {
	p := newPolling(t)
	job := p.started(t)
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StateDone, Message: "Which page?"}); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	p.poller.MaxJobsPerHour = 1
	p.now = p.now.Add(time.Minute)
	p.linear.reply("a1", "owain", "The checkout page.", p.now)
	p.poll(t)
	if got := p.state(t, job.ID); got != tickets.StateDone {
		t.Fatalf("a reply ran past the cap: %q", got)
	}
	p.now = p.now.Add(time.Hour)
	p.poll(t)
	if got := p.state(t, job.ID); got != tickets.StateWorking {
		t.Fatalf("the reply was lost: %q", got)
	}
}

func TestAHugeReplyBacklogIsReadInShorterSpans(t *testing.T) {
	p := newPolling(t)
	job := p.started(t)
	if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StateDone, Message: "Which page?"}); err != nil {
		t.Fatal(err)
	}
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.linear.reply("a1", "owain", "The checkout page.", p.now.Add(-30*time.Second))
	p.linear.mu.Lock()
	p.linear.endlessReplies = true
	p.linear.mu.Unlock()
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.poll(t)
	if got := p.state(t, job.ID); got != tickets.StateWorking {
		t.Fatalf("the reply in the backlog was never read: %q", got)
	}
}

// inProject puts an issue in a Linear project.
func (f *fakeLinear) inProject(id, projectID, name string) {
	f.set(id, func(issue *fakeIssue) {
		issue.Project = &struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}{ID: projectID, Name: name}
	})
}

func TestAProjectMappingChoosesTheRepository(t *testing.T) {
	p := newPolling(t)
	p.poller.Rules.Projects = map[string]string{"Machinist": "owainlewis/machinist", "airtime": "owainlewis/airtime", "p-slip": "owainlewis/slip"}
	p.poller.Rules.Teams = map[string]string{"ENG": "owainlewis/fallback"}
	p.poller.Intake.Repositories = []string{"owainlewis/machinist", "owainlewis/airtime", "owainlewis/slip", "owainlewis/fallback"}
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	// By name in any case, by ID, and the team for a project with no mapping.
	p.linear.delegate("air", "ENG", "owain", p.now)
	p.linear.inProject("air", "p-air", "Airtime")
	p.linear.delegate("slip", "ENG", "owain", p.now.Add(time.Second))
	p.linear.inProject("slip", "p-slip", "Slip")
	p.linear.delegate("other", "ENG", "owain", p.now.Add(2*time.Second))
	p.linear.inProject("other", "p-other", "Other")
	p.linear.delegate("none", "ENG", "owain", p.now.Add(3*time.Second))
	p.poll(t)
	repos := map[string]string{}
	for _, job := range p.tickets(t) {
		repos[job.Title] = job.Repo
	}
	want := map[string]string{"Fix air": "owainlewis/airtime", "Fix slip": "owainlewis/slip", "Fix other": "owainlewis/fallback", "Fix none": "owainlewis/fallback"}
	if len(repos) != len(want) {
		t.Fatalf("repos = %v", repos)
	}
	for title, repo := range want {
		if repos[title] != repo {
			t.Fatalf("repos = %v", repos)
		}
	}
}

func TestAProjectMappingWorksWithNoTeams(t *testing.T) {
	p := newPolling(t)
	p.poller.Rules.Projects = map[string]string{"Airtime": "owainlewis/airtime"}
	p.poller.Rules.Teams = nil
	p.poller.Intake.Repositories = []string{"owainlewis/airtime"}
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.linear.delegate("air", "OPS", "owain", p.now)
	p.linear.inProject("air", "p-air", "Airtime")
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 1 || listed[0].Repo != "owainlewis/airtime" {
		t.Fatalf("tickets = %+v", listed)
	}
}

func TestAnIssueThatMapsToNoRepositoryIsToldOnce(t *testing.T) {
	p := newPolling(t)
	p.poller.Rules.Projects = map[string]string{"Machinist": "owainlewis/machinist"}
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	p.linear.delegate("lost", "OPS", "owain", p.now)
	p.linear.inProject("lost", "p-slip", "Slip")
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 0 {
		t.Fatalf("tickets = %+v", listed)
	}
	if want := `issue OPS-lost ignored: project "Slip" and team "OPS" are not connected`; !strings.Contains(p.log.String(), want) {
		t.Fatalf("log lacks %q:\n%s", want, p.log)
	}
	comments := p.linear.news("lost")
	if len(comments) != 1 || !strings.Contains(comments[0], `its project "Slip" and team "OPS" are not connected to a repository`) || !strings.Contains(comments[0], "linear.projects") {
		t.Fatalf("comments = %q", comments)
	}

	// An edit to the issue does not repeat the comment.
	p.now = p.now.Add(time.Minute)
	p.linear.set("lost", func(issue *fakeIssue) { issue.UpdatedAt = p.now })
	p.poll(t)
	if comments := p.linear.news("lost"); len(comments) != 1 {
		t.Fatalf("comments = %q", comments)
	}

	// Handing it to Machinist again tells it again.
	p.now = p.now.Add(time.Minute)
	p.linear.set("lost", func(issue *fakeIssue) {
		issue.UpdatedAt = p.now
		issue.History.Nodes = append(issue.History.Nodes, linearChange{CreatedAt: p.now, ActorID: "owain", ToDelegate: &linearUser{ID: appUser}})
	})
	p.poll(t)
	if comments := p.linear.news("lost"); len(comments) != 2 {
		t.Fatalf("comments = %q", comments)
	}
}

func (f *fakeLinear) setLabels(id string, names ...string) {
	f.set(id, func(issue *fakeIssue) {
		issue.Labels.Nodes = make([]struct {
			Name string `json:"name"`
		}, len(names))
		for i, name := range names {
			issue.Labels.Nodes[i].Name = name
		}
	})
}

func TestLinearPipelineLabelRouting(t *testing.T) {
	p := newPolling(t)
	regionDefault := "us-east-1"
	presets := map[string]factory.Preset{
		"default": {Name: "default"},
		"spec-and-build": {
			Name:   "spec-and-build",
			Inputs: map[string]factory.Input{"region": {Default: &regionDefault}},
		},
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

	// 1. No pipeline label -> falls back to source default.
	p.linear.delegate("plain", "ENG", "owain", p.now)
	p.linear.setLabels("plain", "bug", "backend")

	// 2. pipeline:<name> with mixed-case prefix and whitespace -> routes to spec-and-build and resolves default vars.
	p.linear.delegate("spec", "ENG", "owain", p.now.Add(time.Second))
	p.linear.setLabels("spec", "feature", " Pipeline: spec-and-build ")

	// 3. Legacy preset:<name> alias with uppercase prefix -> routes to cross-model-review.
	p.linear.delegate("review", "ENG", "owain", p.now.Add(2*time.Second))
	p.linear.setLabels("review", "PRESET:cross-model-review")

	// 4. Duplicate labels agreeing on the same pipeline -> accepted cleanly.
	p.linear.delegate("agree", "ENG", "owain", p.now.Add(3*time.Second))
	p.linear.setLabels("agree", "pipeline:spec-and-build", "preset:spec-and-build")

	p.poll(t)

	byTitle := map[string]tickets.Ticket{}
	for _, tk := range p.tickets(t) {
		byTitle[tk.Title] = tk
	}
	if len(byTitle) != 4 {
		t.Fatalf("tickets = %+v, want 4", byTitle)
	}
	if got := byTitle["Fix plain"].Agent; got != "default" {
		t.Fatalf("plain pipeline = %q, want default", got)
	}
	if tk := byTitle["Fix spec"]; tk.Agent != "spec-and-build" || tk.Vars["region"] != "us-east-1" {
		t.Fatalf("spec ticket = %+v, want agent=spec-and-build vars[region]=us-east-1", tk)
	}
	if got := byTitle["Fix review"].Agent; got != "cross-model-review" {
		t.Fatalf("review pipeline = %q, want cross-model-review", got)
	}
	if got := byTitle["Fix agree"].Agent; got != "spec-and-build" {
		t.Fatalf("agree pipeline = %q, want spec-and-build", got)
	}

	// Adding conflicting labels to an issue that already has a job must NOT post an error comment.
	p.now = p.now.Add(time.Minute)
	p.linear.setLabels("plain", "pipeline:spec-and-build", "pipeline:cross-model-review")
	p.linear.set("plain", func(issue *fakeIssue) { issue.UpdatedAt = p.now })
	p.poll(t)
	if comments := p.linear.news("plain"); len(comments) != 0 {
		t.Fatalf("already-started issue received unexpected comments: %q", comments)
	}
}

func TestLinearBaseLabelRoutingAndRejection(t *testing.T) {
	p := newPolling(t)
	p.poll(t)
	p.now = p.now.Add(time.Minute)

	p.linear.delegate("branch", "ENG", "owain", p.now)
	p.linear.setLabels("branch", " Base: release/next ")

	p.linear.delegate("badbase", "ENG", "owain", p.now.Add(time.Second))
	p.linear.setLabels("badbase", "base:a..b")

	p.poll(t)

	listed := p.tickets(t)
	if len(listed) != 1 || listed[0].Title != "Fix branch" || listed[0].BaseBranch != "release/next" {
		t.Fatalf("tickets = %+v, want one job targeting release/next", listed)
	}
	if comments := p.linear.news("badbase"); len(comments) != 1 || !strings.Contains(comments[0], "base:<branch>") {
		t.Fatalf("badbase comments = %q, want one invalid base comment", comments)
	}
}

func TestLinearPipelineLabelValidationErrorsAndDedup(t *testing.T) {
	p := newPolling(t)
	presets := map[string]factory.Preset{
		"default":            {Name: "default"},
		"spec-and-build":     {Name: "spec-and-build"},
		"cross-model-review": {Name: "cross-model-review"},
		"deploy": {
			Name: "deploy",
			Inputs: map[string]factory.Input{
				"target":      {Description: "Target"},
				"environment": {Description: "Environment"},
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
	p.linear.delegate("unknown", "ENG", "owain", p.now)
	p.linear.setLabels("unknown", "pipeline:does-not-exist")

	// 2. Pipeline with required inputs (no default).
	p.linear.delegate("req", "ENG", "owain", p.now.Add(time.Second))
	p.linear.setLabels("req", "pipeline:deploy")

	// 3. Conflicting pipeline: and preset: labels.
	p.linear.delegate("conflict", "ENG", "owain", p.now.Add(2*time.Second))
	p.linear.setLabels("conflict", "pipeline:spec-and-build", "preset:cross-model-review")

	// 4. Empty pipeline name after prefix.
	p.linear.delegate("empty", "ENG", "owain", p.now.Add(3*time.Second))
	p.linear.setLabels("empty", "pipeline:   ")

	// 5. Disallowed user with invalid pipeline label -> silently ignored (no comment).
	p.linear.delegate("outsider", "ENG", "mallory", p.now.Add(4*time.Second))
	p.linear.setLabels("outsider", "pipeline:does-not-exist")

	p.poll(t)

	// None of these may start a job or fall back to default.
	if listed := p.tickets(t); len(listed) != 0 {
		t.Fatalf("invalid pipeline issues started jobs: %+v", listed)
	}

	checks := []struct {
		id    string
		wants []string
	}{
		{"unknown", []string{`pipeline "does-not-exist" does not exist`}},
		{"req", []string{`pipeline "deploy"`, `required inputs (environment, target)`}},
		{"conflict", []string{`multiple conflicting pipeline labels`, `"cross-model-review"`, `"spec-and-build"`}},
		{"empty", []string{`does not name a pipeline`}},
	}
	for _, tc := range checks {
		comments := p.linear.news(tc.id)
		if len(comments) != 1 {
			t.Fatalf("%s comments = %q, want 1", tc.id, comments)
		}
		for _, want := range tc.wants {
			if !strings.Contains(comments[0], want) {
				t.Fatalf("%s comment = %q, want substring %q", tc.id, comments[0], want)
			}
		}
	}
	if comments := p.linear.news("outsider"); len(comments) != 0 {
		t.Fatalf("outsider received comment: %q", comments)
	}

	// Subsequent edits / comment-triggered updatedAt bumps must NOT duplicate comments.
	p.now = p.now.Add(time.Minute)
	for _, tc := range checks {
		p.linear.set(tc.id, func(issue *fakeIssue) { issue.UpdatedAt = p.now })
	}
	p.poll(t)
	for _, tc := range checks {
		if comments := p.linear.news(tc.id); len(comments) != 1 {
			t.Fatalf("%s comments after repeat poll = %q, want still 1", tc.id, comments)
		}
	}
	if listed := p.tickets(t); len(listed) != 0 {
		t.Fatalf("tickets after repeat poll = %+v, want 0", listed)
	}

	// Fixing the label on "unknown" causes the next poll to start the job with the valid pipeline.
	p.now = p.now.Add(time.Minute)
	p.linear.setLabels("unknown", "pipeline:spec-and-build")
	p.linear.set("unknown", func(issue *fakeIssue) { issue.UpdatedAt = p.now })
	p.poll(t)
	listed := p.tickets(t)
	if len(listed) != 1 || listed[0].Title != "Fix unknown" || listed[0].Agent != "spec-and-build" {
		t.Fatalf("tickets after fixing label = %+v, want Fix unknown with spec-and-build", listed)
	}
}

func TestLinearInvalidPipelineLiveReload(t *testing.T) {
	p := newPolling(t)
	p.poll(t)
	p.now = p.now.Add(time.Minute)

	// Initially only "default" is loaded; "spec-and-build" is rejected.
	p.linear.delegate("live", "ENG", "owain", p.now)
	p.linear.setLabels("live", "pipeline:spec-and-build")
	p.poll(t)
	if listed := p.tickets(t); len(listed) != 0 {
		t.Fatalf("tickets before reload = %+v, want 0", listed)
	}
	if comments := p.linear.news("live"); len(comments) != 1 || !strings.Contains(comments[0], `pipeline "spec-and-build" does not exist`) {
		t.Fatalf("comments before reload = %q", comments)
	}

	// Live reload adds "spec-and-build" via Intake.Update.
	p.poller.Intake.Update("default", []string{"owner/repo"}, func(name string) (factory.Preset, bool) {
		if name == "default" || name == "spec-and-build" {
			return factory.Preset{Name: name}, true
		}
		return factory.Preset{}, false
	})

	p.now = p.now.Add(time.Minute)
	p.linear.set("live", func(issue *fakeIssue) { issue.UpdatedAt = p.now })
	p.poll(t)
	listed := p.tickets(t)
	if len(listed) != 1 || listed[0].Agent != "spec-and-build" {
		t.Fatalf("tickets after live reload = %+v, want spec-and-build", listed)
	}
}

// withdrawingPull runs a Linear poll while the control plane is reading CI.
type withdrawingPull struct {
	withdraw func()
	merged   bool
}

func (p *withdrawingPull) PullRequest(context.Context) (ship.PullRequest, error) {
	return ship.PullRequest{State: "OPEN", MergeStateStatus: "CLEAN", HeadRefOid: "head", BaseRefName: "main", BaseRefOid: "base"}, nil
}
func (p *withdrawingPull) Checks(context.Context) ([]ship.Check, error) {
	p.withdraw()
	return []ship.Check{{Name: "test", Bucket: "pass"}}, nil
}
func (p *withdrawingPull) BranchProtection(context.Context, string) (ship.Protection, error) {
	return ship.Protection{Protected: true, Strict: true, RequiredChecks: []string{"test"}}, nil
}
func (p *withdrawingPull) Merge(context.Context, string) (string, error) {
	p.merged = true
	return "merged", nil
}
func (p *withdrawingPull) UpdateBranch(context.Context) error {
	return errors.New("unexpected branch update")
}

func TestOwnerWithdrawalWhileShipping(t *testing.T) {
	for name, change := range map[string]func(*fakeIssue){
		"unassigned": func(issue *fakeIssue) { issue.assignee = "" },
		"moved":      func(issue *fakeIssue) { issue.state = "s-done" },
	} {
		t.Run(name, func(t *testing.T) {
			p := newPolling(t)
			job := p.started(t)
			watch := `{"head":"head","review_head_sha":"head","review_base_sha":"base"}`
			if _, _, err := p.store.Apply(t.Context(), job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StatePRReady, PRNumber: 7, Shipping: watch}); err != nil {
				t.Fatal(err)
			}
			p.poll(t) // Report the PR before the owner withdraws.
			pull := &withdrawingPull{withdraw: func() {
				p.linear.set("a1", change)
				p.poll(t)
			}}
			e := engine.New(engine.Options{Store: p.store, AutoMerge: true,
				FindPR:       func(context.Context, string, string) (*engine.PR, error) { return &engine.PR{Number: 7}, nil },
				PullRequests: func(string, int) ship.GitHub { return pull },
			})
			if err := e.CheckPRs(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := p.state(t, job.ID); got != tickets.StateCancelled || pull.merged {
				t.Fatalf("state=%q merged=%v", got, pull.merged)
			}
		})
	}
}

func verifyTrackerMerge(t *testing.T, store *tickets.Store, id string) {
	t.Helper()
	job, err := store.Ticket(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, changed, err := store.FinishVerification(t.Context(), job, "https://ci.test/pass", ""); err != nil || !changed {
		t.Fatalf("verification: %v, %v", changed, err)
	}
}

func TestEditedCompletedAndCanceledIssuesNeverStart(t *testing.T) {
	p := newPolling(t)
	p.poll(t)
	p.now = p.now.Add(time.Minute)
	for _, state := range []string{"completed", "canceled"} {
		p.linear.assign(state, "ENG", "owain", p.now)
		p.linear.set(state, func(issue *fakeIssue) { issue.State.Type = state })
	}
	p.poll(t)
	if jobs := p.tickets(t); len(jobs) != 0 {
		t.Fatal(jobs)
	}
	if !strings.Contains(strings.Join(p.linear.queries, " "), `state: {type: {nin: ["completed", "canceled"]}}`) {
		t.Fatal("missing server-side workflow filter")
	}
}

func TestLinearWaitsForLandedCommitChecks(t *testing.T) {
	for _, bucket := range []string{"pass", "fail"} {
		t.Run(bucket, func(t *testing.T) {
			p := newPolling(t)
			job := p.started(t)
			ctx := t.Context()
			if _, _, err := p.store.Apply(ctx, job.ID, tickets.StateWorking, tickets.Transition{State: tickets.StatePRReady, PRNumber: 7, Shipping: `{"review_head_sha":"head","review_base_sha":"base"}`}); err != nil {
				t.Fatal(err)
			}
			const sha = "0123456789abcdef0123456789abcdef01234567"
			const link = "https://ci.test/build/77"
			result := "pending"
			e := engine.New(engine.Options{Store: p.store,
				FindPR: func(context.Context, string, string) (*engine.PR, error) {
					return &engine.PR{Number: 7, Merged: true, MergeSHA: sha, BaseBranch: "main", ChangedAt: p.now}, nil
				},
				PullRequests: func(string, int) ship.GitHub { return &withdrawingPull{} },
				CommitChecks: func(_ context.Context, repo, commit string) ([]ship.Check, error) {
					if repo != "owner/repo" || commit != sha {
						t.Fatalf("checked %s at %s", repo, commit)
					}
					return []ship.Check{{Name: "test", Bucket: result, Link: link}}, nil
				},
			})
			poll := func() {
				t.Helper()
				if err := e.CheckPRs(ctx); err != nil {
					t.Fatal(err)
				}
				p.poll(t)
			}
			poll()
			poll()
			verifying, err := p.store.Ticket(ctx, job.ID)
			if err != nil || verifying.State != tickets.StateVerifying || verifying.MergeSHA != sha || verifying.ReviewedHeadSHA != "head" || verifying.ReviewedBaseSHA != "base" || verifying.MainVerifiedAt != nil || p.linear.stateOf("a1") != "s-progress" {
				t.Fatalf("before verification: %+v, %v", verifying, err)
			}
			result = bucket
			poll()
			poll()
			after, err := p.store.Ticket(ctx, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			comments := strings.Join(p.linear.news("a1"), "\n")
			if strings.Count(comments, "pull/7 at "+sha) != 1 {
				t.Fatalf("merge notification: %s", comments)
			}
			if bucket == "pass" {
				if after.State != tickets.StateDone || after.MainVerifiedAt == nil || !strings.Contains(after.MainCIURL, sha) || p.linear.stateOf("a1") != "s-done" {
					t.Fatalf("after successful CI: %+v", after)
				}
			} else {
				if after.State != tickets.StateFailed || after.MainVerifiedAt != nil || after.MainCIURL != link || p.linear.stateOf("a1") != "s-todo" || p.linear.moves != 2 || strings.Count(comments, link) != 1 || !strings.Contains(comments, "main CI failed for merge commit "+sha) {
					t.Fatalf("after failed CI: %+v, comments: %s", after, comments)
				}
			}
		})
	}
}
