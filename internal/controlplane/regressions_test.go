package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/githubapp"
	"github.com/owainlewis/machinist/internal/tickets"
)

const regressionBot = "maintainer[bot]"

type fakeRegression struct {
	advance                                                       bool
	actor                                                         string
	t                                                             *testing.T
	now                                                           time.Time
	s                                                             *Server
	w                                                             config.Workstream
	issue                                                         map[string]any
	head, conclusion                                              string
	posts, patches                                                int
	drop, duplicate, incomplete, flaky, wrongStep, redirect, deny bool
	beforeWrite                                                   func()
}

func (f *fakeRegression) Identity(context.Context) (githubapp.Identity, error) {
	if f.actor != "" {
		return githubapp.Identity{Name: f.actor}, nil
	}
	return githubapp.Identity{Name: regressionBot}, nil
}
func (f *fakeRegression) Installed(context.Context, string) error { return nil }
func (f *fakeRegression) RegressionToken(_ context.Context, repo string, write bool) (string, error) {
	if repo != f.w.Repo {
		f.t.Fatalf("unexpected repo %s", repo)
	}
	if write {
		if f.beforeWrite != nil {
			f.beforeWrite()
		}
		if f.deny {
			return "", errors.New("private installation error")
		}
		return "write", nil
	}
	return "read", nil
}

func (f *fakeRegression) RoundTrip(req *http.Request) (*http.Response, error) {
	prefix := "/repos/" + f.w.Repo
	if req.URL.Host != "api.github.com" || !strings.HasPrefix(req.URL.Path, prefix) {
		f.t.Fatalf("unexpected request %s", req.URL)
	}
	path := strings.TrimPrefix(req.URL.Path, prefix)
	p := f.w.Regression
	if f.w.Finite() {
		p = f.w.Acceptance
	}
	bot := issueActor{Login: regressionBot, Type: "Bot"}
	var data any
	if req.Method != "GET" {
		if req.Header.Get("Authorization") != "Bearer write" {
			f.t.Fatal("missing write token")
		}
		var input map[string]string
		if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
			f.t.Fatal(err)
		}
		switch {
		case path == "/issues" && req.Method == "POST":
			f.posts++
			if len(input) != 2 || strings.Contains(input["body"], "private") {
				f.t.Fatal("unexpected disclosure")
			}
			managed, err := f.s.store.ManagedRegression(req.Context(), f.w.Repo, 41+f.posts, regressionBot, input["body"])
			if err != nil || !managed {
				f.t.Fatal("no ownership reservation", err)
			}
			f.issue = map[string]any{"user": bot, "title": input["title"], "body": input["body"], "number": 41 + f.posts, "state": "open", "labels": []string{}, "comments": 0, "created_at": f.now, "updated_at": f.now}
		case path == "/issues/42" && req.Method == "PATCH":
			f.patches++
			if len(input) != 2 || input["state"] != "closed" || input["state_reason"] != "completed" {
				f.t.Fatal("wrong closure", input)
			}
			f.issue["state"], f.issue["state_reason"], f.issue["closed_by"] = "closed", "completed", bot
		default:
			f.t.Fatalf("unexpected mutation %s %s", req.Method, path)
		}
		if f.drop {
			return nil, io.ErrUnexpectedEOF
		}
		data = f.issue
	} else {
		if req.Header.Get("Authorization") != "Bearer read" {
			f.t.Fatal("excess read authority")
		}
		switch {
		case path == "":
			if f.redirect {
				return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://other.invalid/"}}, Body: http.NoBody}, nil
			}
			data = map[string]string{"full_name": f.w.Repo, "default_branch": "main"}
		case path == "/branches/main":
			data = map[string]any{"name": "main", "commit": map[string]string{"sha": f.head}}
		case path == "/contents/"+p.WorkflowPath:
			data = map[string]string{"path": p.WorkflowPath, "sha": p.WorkflowBlob, "type": "file"}
		case path == "/actions/workflows/7/runs":
			if req.URL.Query().Get("head_sha") != f.head || req.URL.Query().Get("event") != "schedule" {
				f.t.Fatal(req.URL)
			}
			run := scheduledRun{ID: 22, Attempt: 1, Workflow: 7, Path: p.WorkflowPath, Event: "schedule", Branch: "main", SHA: f.head, Status: "completed", Conclusion: f.conclusion, Repository: namedRepo{f.w.Repo}, Head: namedRepo{f.w.Repo}}
			second := run
			second.ID--
			if f.flaky {
				second.Conclusion = "success"
			}
			data = map[string]any{"workflow_runs": []scheduledRun{run, second}}
		case path == "/actions/runs/22/attempts/1/jobs" || path == "/actions/runs/21/attempts/1/jobs":
			step := p.Step
			if f.wrongStep {
				step = "checkout"
			}
			data = map[string]any{"total_count": 1, "jobs": []any{map[string]any{"name": p.Job, "head_sha": f.head, "status": "completed", "conclusion": f.conclusion, "steps": []any{map[string]string{"name": step, "status": "completed", "conclusion": f.conclusion}}}}}
			if f.advance && path == "/actions/runs/21/attempts/1/jobs" {
				f.head = strings.Repeat("d", 40)
			}
		case strings.HasPrefix(path, "/compare/"):
			data = map[string]string{"status": "ahead"}
		case path == "/issues/42/events":
			data = []string{}
		case path == "/issues":
			data = []any{f.issue}
		case path == "/issues/42" || path == "/issues/43":
			data = f.issue
		default:
			f.t.Fatalf("unexpected read %s", path)
		}
	}
	b, err := json.Marshal(data)
	if err != nil {
		f.t.Fatal(err)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(b)))}, nil
}

func newRegression(t *testing.T) *fakeRegression {
	s := newFixture(t).server
	p := config.RegressionPolicy{Name: "unit-test", WorkflowID: 7, WorkflowPath: ".github/workflows/tests.yml", WorkflowBlob: strings.Repeat("a", 40), Job: "test", Step: "unit", File: true, Close: true}
	w := config.Workstream{Name: "maintain", Repo: "owner/repo", Objective: "private notes", Mode: "maintain", Every: time.Hour, Regression: p}
	f := &fakeRegression{t: t, now: time.Now().UTC().Truncate(time.Second), s: s, w: w, head: strings.Repeat("b", 40), conclusion: "failure"}
	s.store.SetClock(func() time.Time { return f.now })
	s.app = f
	s.regressionTransport = f
	s.config.Workstreams = []config.Workstream{w}
	s.observeQueue = func(context.Context, string) ([]ghclient.QueueItem, error) {
		if f.incomplete {
			return nil, ghclient.ErrIncompleteQueue
		}
		if f.duplicate {
			return []ghclient.QueueItem{{Kind: "issue", Number: 6, Title: "Unit-test is broken", UpdatedAt: f.now}}, nil
		}
		return nil, nil
	}
	if err := s.startObservation(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.control("resume")
	return f
}

func (f *fakeRegression) control(action string) {
	ctx := f.t.Context()
	v, err := f.s.store.Workstream(ctx, f.w, false)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.s.store.ControlWorkstream(ctx, f.w, action, v.Sequence); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeRegression) scan(want string) {
	f.t.Helper()
	f.now = f.now.Add(time.Hour)
	ctx := f.t.Context()
	if err := f.s.observeOne(ctx, f.w); err != nil && !errors.Is(err, tickets.ErrStreamChanged) {
		f.t.Fatal(err)
	}
	v, err := f.s.store.Workstream(ctx, f.w, true)
	if err != nil {
		f.t.Fatal(err)
	}
	if strings.Contains(v.LastError, "private") {
		f.t.Fatal("leaked error")
	}
	if want == "" && len(v.Regressions) == 0 {
		return
	}
	if len(v.Regressions) != 1 || v.Regressions[0].Status != want {
		f.t.Fatalf("want %q, got %+v, %s", want, v.Regressions, v.LastError)
	}
}

func TestRegressionReconcilesLostResponses(t *testing.T) {
	f := newRegression(t)
	f.drop = true
	f.scan("filing")
	f.scan("open")
	f.scan("open")
	f.head = strings.Repeat("c", 40)
	f.scan("open") // A merge that still fails cannot close the issue.
	f.conclusion = "success"
	f.scan("closing")
	f.scan("closed")
	f.scan("closed")
	if f.posts != 1 || f.patches != 1 {
		t.Fatalf("writes %+v", f)
	}
	view, err := f.s.store.Workstream(t.Context(), f.w, true)
	if err != nil || view.Regressions[0].Verified.SHA != f.head || view.Regressions[0].Number != 42 {
		t.Fatal(view, err)
	}
}

func TestRegressionFences(t *testing.T) {
	for _, name := range []string{"duplicate", "partial", "flaky", "wrong step", "pause", "app replaced", "moved", "denied", "redirect", "close only"} {
		t.Run(name, func(t *testing.T) {
			f := newRegression(t)
			switch name {
			case "duplicate":
				f.duplicate = true
			case "partial":
				f.incomplete = true
			case "flaky":
				f.flaky = true
			case "wrong step":
				f.wrongStep = true
			case "pause":
				f.beforeWrite = func() { f.control("pause") }
			case "app replaced":
				f.beforeWrite = func() { f.s.app = nil }
			case "moved":
				f.beforeWrite = func() { f.head = strings.Repeat("c", 40) }
			case "denied":
				f.deny = true
			case "redirect":
				f.redirect = true
			case "close only":
				f.w.Regression.File = false
				f.reload()
			}
			f.scan("")
			if f.posts+f.patches != 0 {
				t.Fatal("unexpected mutation")
			}
		})
	}
}

func (f *fakeRegression) reload() {
	f.s.config.Workstreams = []config.Workstream{f.w}
	if err := f.s.store.ConfigureWorkstreams(f.t.Context(), f.s.config.Workstreams); err != nil {
		f.t.Fatal(err)
	}
	f.control("resume")
}

func TestRegressionRespectsRevocationAndEdits(t *testing.T) {
	f := newRegression(t)
	f.scan("open")
	f.conclusion = "success"
	f.scan("open") // Same revision.
	f.head = strings.Repeat("c", 40)
	f.w.Regression.Close = false
	f.reload()
	f.scan("open")
	f.issue["body"] = "A human added new evidence"
	f.w.Regression.Close = true
	f.reload()
	f.scan("held")
	f.scan("held")
	if f.posts != 1 || f.patches != 0 {
		t.Fatal("overrode human feedback")
	}
}

func TestRegressionExternalClosureAllowsNextReport(t *testing.T) {
	f := newRegression(t)
	f.w.Regression.Close = false
	f.reload()
	f.scan("open")
	f.issue["state"] = "closed"
	f.issue["closed_by"] = issueActor{Login: "alice", Type: "User"}
	f.scan("external")
	f.head = strings.Repeat("c", 40)
	f.now = f.now.Add(time.Hour)
	if err := f.s.observeOne(t.Context(), f.w); err != nil {
		t.Fatal(err)
	}
	if f.posts != 2 || f.patches != 0 {
		t.Fatalf("writes %d/%d", f.posts, f.patches)
	}
	reports, err := f.s.store.Regressions(t.Context(), f.w)
	if err != nil || len(reports) != 2 || reports[0].Number != 43 || reports[1].Status != "external" {
		t.Fatal(reports, err)
	}
}

func TestRegressionChangedPinHoldsUntilExternalClosure(t *testing.T) {
	f := newRegression(t)
	f.scan("open")
	f.w.Regression.WorkflowBlob = strings.Repeat("d", 40)
	f.reload()
	f.scan("held")
	f.issue["state"] = "closed"
	f.scan("external")
	if f.patches != 0 {
		t.Fatal("changed policy closed the issue")
	}
}

func TestRegressionMissingReportRequiresPausedAcknowledgement(t *testing.T) {
	f := newRegression(t)
	f.drop = true
	f.scan("filing")
	f.issue = nil
	f.scan("filing")
	ctx := t.Context()
	v, err := f.s.store.Workstream(ctx, f.w, false)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.s.store.ControlWorkstream(ctx, f.w, "dismiss-filing", v.Sequence); !errors.Is(err, tickets.ErrStreamChanged) {
		t.Fatal(err)
	}
	f.control("pause")
	f.control("dismiss-filing")
	f.control("resume")
	f.scan("dismissed")
	if f.posts != 1 {
		t.Fatal("repeated ambiguous post")
	}
}

func TestRegressionNewActorCanOnlyObservePreviousReport(t *testing.T) {
	f := newRegression(t)
	f.scan("open")
	f.actor = "replacement[bot]"
	f.head = strings.Repeat("c", 40)
	f.conclusion = "success"
	f.scan("held")
	f.issue["state"] = "closed"
	f.scan("external")
	if f.patches != 0 {
		t.Fatal("new App inherited closure authority")
	}
}

func TestRegressionOwnershipSurvivesReload(t *testing.T) {
	f := newRegression(t)
	f.scan("open")
	ctx := t.Context()
	for _, field := range []string{"name", "repo"} {
		changed := f.w
		if field == "name" {
			changed.Name = "another"
		} else {
			changed.Repo = "owner/another"
		}
		defs := []config.Workstream{changed}
		if f.s.store.ValidateBindings(ctx, defs) == nil || f.s.store.ConfigureWorkstreams(ctx, defs) == nil {
			t.Fatalf("allowed change of %s", field)
		}
	}
	f.scan("open")
}

func TestCompareWithLargeDiff(t *testing.T) {
	patch := strings.Repeat("x", 1<<20)
	var status comparisonStatus
	data := `{"files":[` + strings.Repeat(`{"patch":"`+patch+`","status":"added"},`, 5) + `{}],"status":"ahead"}`
	if err := status.decode(strings.NewReader(data)); err != nil || status != "ahead" {
		t.Fatal(status, err)
	}
	for _, bad := range []string{`{"status":"ahead",`, `{"status":"ahead","status":"behind"}`, `{"files":[{"status":"ahead"}]}`} {
		var result comparisonStatus
		if result.decode(strings.NewReader(bad)) == nil {
			t.Fatal("accepted", bad)
		}
	}
}

func TestFiniteObjectiveVerification(t *testing.T) {
	f := newRegression(t)
	f.w.Mode = "observe"
	f.w.Acceptance = f.w.Regression
	f.w.Acceptance.Close = false
	f.w.Acceptance.File = false
	f.w.Regression = config.RegressionPolicy{}
	f.reload()
	current := func() tickets.Workstream {
		v, err := f.s.store.Workstream(t.Context(), f.w, true)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	f.scan("")
	if v := current(); v.Paused || v.LastSuccess == nil || v.Completion != nil {
		t.Fatal("empty queue finished migration")
	}
	f.conclusion = "success"
	f.wrongStep = true
	f.scan("")
	if v := current(); v.Paused || v.Completion != nil {
		t.Fatal("wrong acceptance step")
	}
	f.wrongStep = false
	f.advance = true
	f.scan("")
	if v := current(); v.Paused || !v.Stale || v.Completion != nil {
		t.Fatal("head changed while verifying")
	}
	f.advance = false
	f.incomplete = true
	f.scan("")
	if v := current(); v.Paused || !v.Stale || v.Completion != nil {
		t.Fatal("incomplete queue")
	}
	f.incomplete = false
	f.scan("")
	v := current()
	if !v.Paused || v.Completion == nil || v.Completion.Proof.SHA != f.head || v.Completion.Proof.Runs != [2]int64{22, 21} || v.History[0].Kind != "completed" || v.NextDue != nil || f.posts+f.patches != 0 {
		t.Fatal(v)
	}
	if err := f.s.store.ControlWorkstream(t.Context(), f.w, "resume", v.Sequence); !errors.Is(err, tickets.ErrStreamChanged) {
		t.Fatal("restarted", err)
	}
	f.scan("")
	if current().Sequence != v.Sequence {
		t.Fatal("scan after completion")
	}
}
