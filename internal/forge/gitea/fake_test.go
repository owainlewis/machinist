package gitea

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/forge"
)

const fakeToken = "token-for-tests"

// fakePull is a pull request on the fake server.
type fakePull struct {
	Number    int
	Head      string
	HeadSHA   string
	HeadRepo  string
	Base      string
	Title     string
	Body      string
	State     string
	Merged    bool
	MergeSHA  string
	Mergeable bool
	MergeBase string
	UpdatedAt time.Time
	// ClosedSeq orders closed pull requests by when they closed.
	ClosedSeq int
	Labels    []int64
	Comments  []string
}

// fakeGitea is a Gitea server for one repository, owner/repo, that keeps
// what the client does in memory.
type fakeGitea struct {
	t  *testing.T
	mu sync.Mutex

	Pulls       []*fakePull
	RepoLabels  []label
	Statuses    map[string][]map[string]string
	BaseSHA     string
	BaseTime    time.Time
	Protected   bool
	OutdatedBad bool
	Diffs       map[string]string
	Files       map[string][]map[string]string
	Parents     map[string][]string
	MergeStyle  string
	UpdateStyle string
	FastForward bool
	// HideErrors hides why a request failed with HTTP 500, as Gitea does
	// from users who are not site admins.
	HideErrors bool
	closed     int
	// Fail answers the request whose "METHOD path" has this prefix with this
	// status.
	Fail     map[string]int
	Requests []string
	server   *httptest.Server
}

func newFakeGitea(t *testing.T) (*fakeGitea, *Forge) {
	t.Helper()
	fake := &fakeGitea{t: t, BaseSHA: "base1", BaseTime: time.Now().Add(-time.Hour), Statuses: map[string][]map[string]string{}, Diffs: map[string]string{}, Files: map[string][]map[string]string{}, Parents: map[string][]string{}, MergeStyle: "squash", UpdateStyle: "merge", Fail: map[string]int{}}
	fake.server = httptest.NewServer(fake)
	t.Cleanup(fake.server.Close)
	site, err := forge.NewSite(forge.KindGitea, fake.server.URL+"/git")
	if err != nil {
		t.Fatal(err)
	}
	client, err := New(site, fakeToken, fake.server.Client())
	if err != nil {
		t.Fatal(err)
	}
	return fake, client
}

func (g *fakeGitea) pull(number string) *fakePull {
	for _, pull := range g.Pulls {
		if strconv.Itoa(pull.Number) == number {
			return pull
		}
	}
	return nil
}

func (g *fakeGitea) pullJSON(pull *fakePull) map[string]any {
	state := "open"
	if pull.State != "" {
		state = pull.State
	}
	headRef := pull.Head
	if pull.Merged {
		// Gitea deletes the merged branch, and then names the pull ref.
		headRef = "refs/pull/" + strconv.Itoa(pull.Number) + "/head"
	}
	answer := map[string]any{
		"number":     pull.Number,
		"html_url":   g.server.URL + "/git/owner/repo/pulls/" + strconv.Itoa(pull.Number),
		"state":      state,
		"merged":     pull.Merged,
		"mergeable":  pull.Mergeable,
		"merge_base": pull.MergeBase,
		"created_at": "2026-12-01T10:00:00Z",
		"updated_at": pull.UpdatedAt.Format(time.RFC3339),
		"head":       map[string]any{"ref": headRef, "label": pull.Head, "sha": pull.HeadSHA, "repo": map[string]string{"full_name": pull.HeadRepo}},
		"base":       map[string]any{"ref": pull.Base, "sha": g.BaseSHA, "repo": map[string]string{"full_name": "owner/repo"}},
	}
	if pull.Merged {
		answer["merge_commit_sha"] = pull.MergeSHA
		answer["merged_at"] = "2026-12-02T10:00:00Z"
		answer["closed_at"] = "2026-12-02T10:00:00Z"
	}
	return answer
}

func (g *fakeGitea) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/git/api/v1/repos/owner/repo")
	call := r.Method + " " + path
	g.Requests = append(g.Requests, call)
	if r.Header.Get("Authorization") != "token "+fakeToken {
		http.Error(w, `{"message":"token is required"}`, http.StatusUnauthorized)
		return
	}
	if r.URL.Path == "/git/api/v1/user" {
		g.json(w, map[string]string{"login": "machinist-bot"})
		return
	}
	if path == r.URL.Path {
		http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
		return
	}
	for prefix, status := range g.Fail {
		if strings.HasPrefix(call, prefix) {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"message":"refused %s"}`, prefix)
			return
		}
	}
	segments := strings.Split(strings.Trim(path, "/"), "/")
	var body map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	switch {
	case call == "GET ":
		g.json(w, map[string]any{"default_branch": "main", "default_merge_style": g.MergeStyle, "allow_merge_commits": true, "allow_squash_merge": true, "allow_fast_forward_only_merge": g.FastForward, "default_update_style": g.UpdateStyle, "allow_merge_update": g.UpdateStyle == "merge", "allow_rebase_update": true, "permissions": map[string]bool{"admin": true}})
	case r.Method == "GET" && segments[0] == "branches":
		g.json(w, map[string]any{"protected": g.Protected, "effective_branch_protection_name": map[bool]string{true: "main"}[g.Protected], "commit": map[string]any{"timestamp": g.BaseTime.Format(time.RFC3339)}})
	case r.Method == "GET" && segments[0] == "branch_protections":
		g.json(w, map[string]any{"block_on_outdated_branch": g.OutdatedBad})
	case call == "GET /pulls":
		query := r.URL.Query()
		var chosen []*fakePull
		for _, pull := range g.Pulls {
			closed := pull.State == "closed" || pull.Merged
			if query.Get("state") == "all" || (query.Get("state") == "closed") == closed {
				chosen = append(chosen, pull)
			}
		}
		switch query.Get("sort") {
		case "oldest":
			slices.SortFunc(chosen, func(a, b *fakePull) int { return a.Number - b.Number })
		case "recentclose":
			slices.SortFunc(chosen, func(a, b *fakePull) int { return b.ClosedSeq - a.ClosedSeq })
		default:
			g.t.Errorf("fake Gitea: unexpected sort %q", query.Get("sort"))
		}
		var all []map[string]any
		for _, pull := range chosen {
			all = append(all, g.pullJSON(pull))
		}
		g.page(w, r, all)
	case call == "POST /pulls":
		head, _ := body["head"].(string)
		pull := &fakePull{Number: len(g.Pulls) + 1, Head: head, HeadSHA: "sha-" + head, HeadRepo: "owner/repo", Base: body["base"].(string), Title: body["title"].(string), Body: body["body"].(string), Mergeable: true, MergeBase: g.BaseSHA, UpdatedAt: time.Now()}
		g.Pulls = append(g.Pulls, pull)
		w.WriteHeader(http.StatusCreated)
		g.json(w, g.pullJSON(pull))
	case segments[0] == "pulls" && len(segments) == 2:
		pull := g.pull(segments[1])
		if pull == nil {
			http.Error(w, `{"message":"pull request does not exist"}`, http.StatusNotFound)
			return
		}
		if r.Method == "PATCH" {
			pull.Title, pull.Body = body["title"].(string), body["body"].(string)
		}
		g.json(w, g.pullJSON(pull))
	case r.Method == "POST" && segments[0] == "pulls" && segments[2] == "merge":
		pull := g.pull(segments[1])
		if body["head_commit_id"] != pull.HeadSHA {
			http.Error(w, `{"message":"head out of date"}`, http.StatusConflict)
			return
		}
		if body["Do"] != g.MergeStyle || body["delete_branch_after_merge"] != true {
			http.Error(w, `{"message":"unexpected merge request"}`, http.StatusUnprocessableEntity)
			return
		}
		g.closed++
		pull.Merged, pull.State, pull.MergeSHA, pull.ClosedSeq = true, "closed", "merged-"+pull.HeadSHA, g.closed
	case r.Method == "POST" && segments[0] == "pulls" && segments[2] == "update":
		pull := g.pull(segments[1])
		if r.URL.Query().Get("style") != g.UpdateStyle {
			http.Error(w, `{"message":"bad style"}`, http.StatusUnprocessableEntity)
			return
		}
		if pull.MergeBase == g.BaseSHA {
			w.WriteHeader(http.StatusInternalServerError)
			if g.HideErrors {
				fmt.Fprint(w, `{"message":""}`)
			} else {
				fmt.Fprintf(w, `{"message":"HeadBranch of PR %d is up to date"}`, pull.Number)
			}
			return
		}
		pull.MergeBase = g.BaseSHA
	case r.Method == "GET" && segments[0] == "pulls" && segments[2] == "reviews":
		g.page(w, r, []map[string]any{
			{"user": map[string]string{"login": "alice"}, "state": "APPROVED", "submitted_at": "2026-12-01T11:00:00Z"},
			{"user": map[string]string{"login": "bob"}, "state": "PENDING"},
		})
	case r.Method == "GET" && segments[0] == "commits" && segments[2] == "status":
		var statuses []map[string]any
		for _, status := range g.Statuses[segments[1]] {
			statuses = append(statuses, map[string]any{"context": status["context"], "status": status["status"], "target_url": status["target_url"]})
		}
		page := g.window(w, r, statuses)
		g.json(w, map[string]any{"statuses": page})
	case segments[0] == "issues" && len(segments) == 2:
		g.json(w, map[string]any{"title": "Fix it", "body": "Please.", "pull_request": nil})
	case segments[0] == "issues" && segments[2] == "comments":
		pull := g.pull(segments[1])
		if r.Method == "POST" {
			pull.Comments = append(pull.Comments, body["body"].(string))
			w.WriteHeader(http.StatusCreated)
			g.json(w, map[string]any{"id": 1})
			return
		}
		comments := []map[string]any{}
		for _, comment := range pull.Comments {
			comments = append(comments, map[string]any{"body": comment})
		}
		g.page(w, r, comments)
	case segments[0] == "issues" && segments[2] == "labels":
		pull := g.pull(segments[1])
		switch r.Method {
		case "POST":
			for _, id := range body["labels"].([]any) {
				if !slices.Contains(pull.Labels, int64(id.(float64))) {
					pull.Labels = append(pull.Labels, int64(id.(float64)))
				}
			}
		case "DELETE":
			id, _ := strconv.ParseInt(segments[3], 10, 64)
			pull.Labels = slices.DeleteFunc(pull.Labels, func(have int64) bool { return have == id })
			w.WriteHeader(http.StatusNoContent)
			return
		}
		labels := []label{}
		for _, id := range pull.Labels {
			for _, known := range g.RepoLabels {
				if known.ID == id {
					labels = append(labels, known)
				}
			}
		}
		g.json(w, labels)
	case call == "GET /labels":
		all := []map[string]any{}
		for _, known := range g.RepoLabels {
			all = append(all, map[string]any{"id": known.ID, "name": known.Name, "color": known.Color})
		}
		g.page(w, r, all)
	case call == "POST /labels":
		created := label{ID: int64(len(g.RepoLabels) + 100), Name: body["name"].(string), Color: body["color"].(string), Description: body["description"].(string)}
		g.RepoLabels = append(g.RepoLabels, created)
		w.WriteHeader(http.StatusCreated)
		g.json(w, created)
	case r.Method == "GET" && segments[0] == "git" && strings.HasSuffix(segments[2], ".diff"):
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, g.Diffs[strings.TrimSuffix(segments[2], ".diff")])
	case r.Method == "GET" && segments[0] == "git":
		sha := segments[2]
		parents := []map[string]string{}
		for _, parent := range g.Parents[sha] {
			parents = append(parents, map[string]string{"sha": parent})
		}
		g.json(w, map[string]any{"sha": strings.ToUpper(sha), "parents": parents, "files": g.Files[sha]})
	default:
		g.t.Errorf("fake Gitea: unexpected %s", call)
		http.Error(w, `{"message":"unexpected"}`, http.StatusNotFound)
	}
}

func (g *fakeGitea) json(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		g.t.Error(err)
	}
}

// page answers one page of a listing, with X-Total-Count, as Gitea does.
func (g *fakeGitea) page(w http.ResponseWriter, r *http.Request, all []map[string]any) {
	g.json(w, g.window(w, r, all))
}

// window is the page of all that the request asks for, and sets
// X-Total-Count.
func (g *fakeGitea) window(w http.ResponseWriter, r *http.Request, all []map[string]any) []map[string]any {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 30 {
		// A server whose MAX_RESPONSE_ITEMS is lower than the client asks.
		limit = 30
	}
	start := min((page-1)*limit, len(all))
	end := min(start+limit, len(all))
	w.Header().Set("X-Total-Count", strconv.Itoa(len(all)))
	items := all[start:end]
	if items == nil {
		items = []map[string]any{}
	}
	return items
}
