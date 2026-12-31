package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/agentrunner"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/sources"
	"github.com/owainlewis/machinist/internal/tickets"
)

const (
	pilotPrompt      = "Fix checkout\n\nIssue ENG-474: https://linear.example.test/ENG-474"
	pilotSHA         = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	strictProtection = `{"required_status_checks":{"strict":true,"contexts":["test"]},"enforce_admins":{"enabled":true}}`
)

type pilot struct {
	*system
	executed chan string
}

// Keep the real daemon and wait for the Docker steps before inspecting the
// asynchronous completion and PR watcher through the manager's HTTP routes.
type pilotExecutor struct {
	agentrunner.Executor
	executed chan string
}

func (e pilotExecutor) Execute(ctx context.Context, req runner.RunRequest) runner.RunResult {
	result := e.Executor.Execute(ctx, req)
	select {
	case e.executed <- req.TicketID:
	case <-ctx.Done():
	}
	return result
}

func startPilot(t *testing.T) *pilot {
	t.Helper()
	p := &pilot{executed: make(chan string, 1)}
	p.system = startWith(t, options{
		docker: true,
		github: "  auto_merge: true\n  steward_retries: 2\n",
		wrapExecutor: func(e agentrunner.Executor) agentrunner.Executor {
			return pilotExecutor{e, p.executed}
		},
		claude: func(output string) string {
			// The fake reviewer supplies bogus SHAs. Only the host can bind the review.
			return "#!/bin/sh\nset -eu\n" + fakeLaterSteps(output) + `
test -z "${GH_TOKEN+x}${GITHUB_TOKEN+x}"
cat >/dev/null
echo change > change.txt
git add change.txt
git commit -qm change
echo 'No assumptions' > "$MACHINIST_DIR/assumptions.md"
`
		},
		factory: func(t *testing.T, dir string) {
			setPipeline(t, dir, "pilot", `description: Isolated pilot
extends: default
steps:
  - name: review
    after: implement
    run: review.sh
  - name: merge
    run: machinist merge --require-gate
`)
			setPipeline(t, dir, "missing", `description: Require the agent's output
extends: default
steps:
  - name: output-check
    after: implement
    run: test -s required.txt
`)
			setPipeline(t, dir, "human", `description: Reserved decision
steps:
  - name: checkout
    run: checkout.sh
  - name: human-only
    gate:
      message: Approve the change?
  - name: finish
    run: echo resumed > "$MACHINIST_DIR/result.md"
`)
		},
	})
	p.github.SetProtection(`[[]]`, strictProtection)
	p.github.SetMergeSHA(7, pilotSHA)
	token, err := p.store.CreateScopedToken(t.Context(), "manager", tickets.RoleOperator, tickets.ScopeSubmit)
	if err != nil {
		t.Fatal(err)
	}
	// The daemon has already loaded its own independent credential.
	p.token = token
	return p
}

func (p *pilot) request(t *testing.T, method, path string, body any, want int) []byte {
	t.Helper()
	status, data := p.call(t, method, path, body)
	if status != want {
		t.Fatalf("%s %s returned %d, want %d: %s", method, path, status, want, data)
	}
	return data
}

func (p *pilot) tool(t *testing.T, name string, args any, want int) []byte {
	t.Helper()
	data := p.request(t, "POST", "/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args},
	}, want)
	var rpc struct {
		Result struct {
			IsError bool
			Content []struct{ Text string }
		}
	}
	if json.Unmarshal(data, &rpc) != nil || len(rpc.Result.Content) != 1 || rpc.Result.IsError != (want != 200) {
		t.Fatalf("%s: %s", name, data)
	}
	return []byte(rpc.Result.Content[0].Text)
}

func pilotJob(t *testing.T, data []byte) tickets.Ticket {
	t.Helper()
	var job tickets.Ticket
	if err := json.Unmarshal(data, &job); err != nil || job.ID == "" {
		t.Fatalf("job: %s (%v)", data, err)
	}
	return job
}

func pilotRequest(pipeline string) sources.RunRequest {
	return sources.RunRequest{Key: "linear:ENG-474", Pipeline: pipeline, Vars: map[string]string{"repo": "owner/repo"}, Prompt: pilotPrompt}
}

func (p *pilot) submit(t *testing.T, pipeline string) string {
	t.Helper()
	return pilotJob(t, p.request(t, "POST", "/machinist/run", pilotRequest(pipeline), 201)).ID
}

type pilotDetail struct {
	Ticket tickets.Ticket
	Runs   []tickets.Run
}

func (p *pilot) awaitRun(t *testing.T, id string) {
	t.Helper()
	select {
	case got := <-p.executed:
		if got != id {
			t.Fatalf("ran %s instead of %s", got, id)
		}
	case <-time.After(time.Until(waitDeadline(t))):
		t.Fatalf("runner did not finish %s: %s", id, p.log.String())
	}
}

func (p *pilot) await(t *testing.T, id, want string, ready func(tickets.Ticket) bool) pilotDetail {
	t.Helper()
	deadline := waitDeadline(t)
	for {
		var d pilotDetail
		data := p.request(t, "GET", "/api/v1/tickets/"+id, nil, 200)
		if err := json.Unmarshal(data, &d); err != nil || d.Ticket.ID != id {
			t.Fatalf("ticket detail: %s (%v)", data, err)
		}
		reached, err := stateReached(d.Ticket.State, want)
		if reached && (ready == nil || ready(d.Ticket)) {
			return d
		}
		if err != nil || time.Now().After(deadline) || (d.Ticket.State == tickets.StatePRReady && d.Ticket.Shipping == "") || d.Ticket.StewardRetries != 0 {
			t.Fatalf("waiting for %s: %s\n%s", want, data, p.log.String())
		}
	}
}

func TestPilotMergeQueue(t *testing.T) {
	p := startPilot(t)
	p.github.SetProtection(`[[{"type":"merge_queue"}]]`, strictProtection)
	id := p.submit(t, "pilot")
	p.awaitRun(t, id)
	d := p.await(t, id, tickets.StatePRReady, func(job tickets.Ticket) bool { return job.Shipping == "" })
	message, err := p.store.LatestMessage(t.Context(), id)
	if err != nil || !strings.Contains(message, `target branch "main" requires a merge queue`) || d.Ticket.PRState != tickets.PROpen || len(p.github.Merged()) != 0 {
		t.Fatalf("queue hold: %+v, %q, %v", d.Ticket, message, err)
	}
}

func TestPilotMissingArtifact(t *testing.T) {
	p := startPilot(t)
	id := p.submit(t, "missing")
	p.awaitRun(t, id)
	d := p.await(t, id, tickets.StateFailed, nil)
	if len(d.Runs) != 1 || !strings.HasPrefix(stepStates(d.Runs[0]), "checkout=succeeded implement=succeeded output-check=failed publish=skipped") ||
		d.Ticket.PRNumber != 0 || strings.Contains(strings.Join(p.github.Calls(), "\n"), "pr create") {
		t.Fatalf("unexpected publication or failure: %+v", d)
	}
}

func TestPilotPendingCI(t *testing.T) {
	p := startPilot(t)
	p.github.SetChecks([]map[string]string{{"name": "test", "bucket": "pending"}})
	id := p.submit(t, "pilot")
	p.awaitRun(t, id)
	d := p.await(t, id, tickets.StatePRReady, func(job tickets.Ticket) bool {
		// The second observation proves the watcher completed a pending cycle.
		return strings.Count(strings.Join(p.github.Calls(), "\n"), "pr checks 7 ") >= 2
	})
	if len(d.Runs) != 1 || d.Ticket.StewardRetries != 0 || p.job(t, id).State != "waiting_for_ci" || len(p.github.Merged()) != 0 {
		t.Fatalf("pending CI: %+v", d)
	}
	p.github.SetChecks([]map[string]string{{"name": "test", "bucket": "pass"}})
	done := p.await(t, id, tickets.StateDone, nil)
	if len(done.Runs) != 1 || done.Ticket.StewardRetries != 0 || !slices.Equal(p.github.Merged(), []string{"7"}) {
		t.Fatalf("expected one merge without repair: %+v", done)
	}
}

func TestPilotHumanGate(t *testing.T) {
	p := startPilot(t)
	id := p.submit(t, "human")
	p.awaitRun(t, id)
	p.await(t, id, tickets.StateWaiting, nil)
	args := map[string]string{"id": id}
	waiting := pilotJob(t, p.tool(t, "get_job", args, 200))
	if waiting.State != "waiting" || waiting.Gate == nil || waiting.Gate.Step != "human-only" {
		t.Fatalf("gate: %+v", waiting)
	}
	p.tool(t, "list_jobs", nil, 200)
	p.tool(t, "get_stats", nil, 200)
	p.tool(t, "get_job_output", args, 200)
	for _, action := range []string{"approve", "deny"} {
		for _, prefix := range []string{"/api/v1/tickets/", "/machinist/jobs/"} {
			p.request(t, "POST", prefix+id+"/"+action, nil, 403)
		}
		p.tool(t, action+"_job", args, 403)
	}
	if p.job(t, id).State != "waiting" {
		t.Fatal("forbidden gate call changed the job")
	}
	human := *p.system
	var err error
	human.token, err = p.store.CreateScopedToken(t.Context(), "alice", tickets.RoleOperator, tickets.ScopeRun)
	if err != nil {
		t.Fatal(err)
	}
	status, data := human.call(t, "POST", "/api/v1/tickets/"+id+"/approve", map[string]string{"reason": "Reviewed"})
	if status != 200 {
		t.Fatalf("approve: %d %s", status, data)
	}
	p.awaitRun(t, id)
	done := p.await(t, id, tickets.StateDone, nil)
	if done.Ticket.Gate == nil || done.Ticket.Gate.Decision != tickets.GateDecisionApproved || done.Ticket.Gate.DecidedBy != "alice" || len(done.Runs) != 2 || done.Runs[1].ResumeFromStep != "finish" {
		t.Fatalf("gate resume: %+v", done)
	}

	second := pilotJob(t, p.request(t, "POST", "/api/v1/tickets", sources.AssignRequest{
		RequestID: "cancel", Repo: "owner/repo", Pipeline: "human", Title: "Second job", Body: "Cancel at the gate",
	}, 201))
	p.awaitRun(t, second.ID)
	p.await(t, second.ID, tickets.StateWaiting, nil)
	cancelled := pilotJob(t, p.tool(t, "cancel_job", map[string]string{"id": second.ID}, 200))
	if cancelled.State != tickets.StateCancelled || (cancelled.Gate != nil && cancelled.Gate.Decision != "") {
		t.Fatalf("cancellation recorded a gate decision: %+v", cancelled)
	}
}

// Only the Linear HTTP transport is fake. Poll explicitly so the test controls
// when the assignment is linked and when each CI outcome is reported.
type pilotLinear struct {
	assigned bool
	moves    []string
	comments []string
}

func (l *pilotLinear) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	var req struct {
		Query     string
		Variables struct{ Issue, State, Body string }
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, err
	}
	var data string
	switch {
	case strings.HasPrefix(req.Query, "query Assigned"):
		data = `{"issues":{"nodes":[]}}`
		if !l.assigned {
			l.assigned = true
			data = `{"issues":{"nodes":[{"id":"issue-id","identifier":"ENG-474","title":"Fix checkout","url":"https://linear.example.test/ENG-474","team":{"key":"ENG"},"creator":{"id":"alice"},"updatedAt":"2026-12-02T00:00:00Z"}]}}`
		}
	case strings.HasPrefix(req.Query, "query Replies"):
		data = `{"comments":{"nodes":[]}}`
	case strings.HasPrefix(req.Query, "query States"):
		data = `{"issues":{"nodes":[{"id":"issue-id","delegate":{"id":"bot"},"state":{"type":"started"}}]}}`
	case req.Variables.Issue != "issue-id":
		return nil, fmt.Errorf("unexpected issue %q", req.Variables.Issue)
	case strings.HasPrefix(req.Query, "query TeamStates"):
		data = `{"issue":{"team":{"states":{"nodes":[{"id":"Todo","type":"unstarted"},{"id":"In Progress","type":"started"},{"id":"Done","type":"completed"}]}}}}`
	case strings.HasPrefix(req.Query, "mutation Move"):
		l.moves = append(l.moves, req.Variables.State)
		data = `{"issueUpdate":{"success":true}}`
	case strings.HasPrefix(req.Query, "mutation Comment"):
		l.comments = append(l.comments, req.Variables.Body)
		data = `{"commentCreate":{"success":true}}`
	default:
		return nil, fmt.Errorf("unexpected Linear query %s", req.Query)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":` + data + `}`))}, nil
}

func (p *pilot) verifyMain(t *testing.T, id string, green bool) {
	t.Helper()
	linear := &pilotLinear{}
	poller := sources.Poller{
		Tracker:        &sources.Linear{Token: "fixture", AppUserID: "bot", Client: &http.Client{Transport: linear}},
		Store:          p.store,
		Intake:         &sources.Intake{Store: p.store, Repositories: []string{"owner/repo"}, Presets: p.factory.Preset},
		Rules:          sources.TrackerRules{AllowedUsers: []string{"alice"}, Teams: map[string]string{"ENG": "owner/repo"}, Preset: "pilot"},
		MaxJobsPerHour: 10,
	}
	if err := p.store.SetCursor(t.Context(), "linear", "", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	poll := func(want ...string) {
		t.Helper()
		if err := poller.Poll(t.Context()); err != nil || !slices.Equal(linear.moves, want) {
			t.Fatalf("Linear moves = %v, want %v, err = %v", linear.moves, want, err)
		}
	}
	poll("In Progress")
	p.awaitRun(t, id)
	checkPath := "/commits/" + pilotSHA + "/check-runs"
	d := p.await(t, id, tickets.StateVerifying, func(job tickets.Ticket) bool {
		return strings.Contains(strings.Join(p.github.Calls(), "\n"), checkPath)
	})
	head := git(t, p.remote, "rev-parse", d.Ticket.Branch())
	base := git(t, p.remote, "rev-parse", "main")
	if len(d.Runs) != 1 || stepStates(d.Runs[0]) != "checkout=succeeded implement=succeeded review=succeeded publish=succeeded merge-gate=succeeded merge=succeeded" ||
		d.Ticket.MergeGateDecision != "approve" || d.Ticket.MergeSHA != pilotSHA || d.Ticket.ReviewedHeadSHA != head || d.Ticket.ReviewedBaseSHA != base || head == base || d.Ticket.MainVerifiedAt != nil {
		t.Fatalf("unverified merge: %+v", d)
	}
	if modes := strings.Fields(p.read(t, "mounts")); !slices.Equal(modes, strings.Fields("rw github rw ro rw github ro rw github")) {
		t.Fatalf("Docker worktree modes and GitHub credentials: %v", modes)
	}
	calls := strings.Join(p.github.Calls(), "\n")
	before, merge, found := strings.Cut(calls, "pr merge 7 ")
	if !found || !strings.Contains(before, "pr checks 7 ") || !strings.Contains(before, "/branches/main/protection") ||
		!strings.Contains(strings.SplitN(merge, "\n", 2)[0], "--match-head-commit "+head) || !slices.Equal(p.github.Merged(), []string{"7"}) {
		t.Fatalf("expected a guarded merge after CI and protection checks: %s", calls)
	}
	poll("In Progress")
	if !strings.Contains(strings.Join(linear.comments, "\n"), pilotSHA) {
		t.Fatalf("Linear did not receive merge SHA: %v", linear.comments)
	}

	conclusion, state, move := "success", tickets.StateDone, "Done"
	if !green {
		conclusion, state, move = "failure", tickets.StateFailed, "Todo"
	}
	p.github.SetCommitChecks(`[{"check_runs":[{"name":"test","status":"completed","conclusion":"`+conclusion+`"}]}]`, `[[]]`)
	end := p.await(t, id, state, nil)
	poll("In Progress", move)
	if len(end.Runs) != 1 {
		t.Fatalf("unexpected extra run: %+v", end.Runs)
	}
	for _, job := range []tickets.Ticket{
		end.Ticket,
		pilotJob(t, p.request(t, "GET", "/machinist/jobs/"+id, nil, 200)),
		pilotJob(t, p.tool(t, "get_job", map[string]string{"id": id}, 200)),
	} {
		if job.ID != id || job.State != state || job.PRState != tickets.PRMerged || job.MergeSHA != pilotSHA || job.ReviewedHeadSHA != head || job.ReviewedBaseSHA != base ||
			job.MainCIURL != "https://github.com/owner/repo/commit/"+pilotSHA+"/checks" || (job.MainVerifiedAt != nil) != green ||
			(green && (job.MainVerifiedAt.IsZero() || !job.MainVerifiedAt.Equal(*end.Ticket.MainVerifiedAt))) {
			t.Fatalf("wrong receipt: %+v", job)
		}
	}
}

func TestPilotStrictProtection(t *testing.T) {
	p := startPilot(t)
	p.github.SetCommitChecks(`[{"check_runs":[{"name":"test","status":"in_progress"}]}]`, `[[]]`)
	p.verifyMain(t, p.submit(t, "pilot"), true)
}

func TestPilotDuplicateIntakeAndRedMain(t *testing.T) {
	p := startPilot(t)
	p.github.SetCommitChecks(`[{"check_runs":[{"name":"test","status":"in_progress"}]}]`, `[[]]`)
	req := pilotRequest("pilot")
	args := map[string]string{"repo": "owner/repo", "pipeline": "pilot", "prompt": pilotPrompt, "key": req.Key}
	var wg sync.WaitGroup
	var restStatus int
	var rest []byte
	wg.Go(func() {
		restStatus, rest = p.call(t, "POST", "/machinist/run", req)
	})
	mcp := p.tool(t, "run_job", args, 200)
	wg.Wait()
	var result struct {
		ID      string
		Created bool
	}
	if json.Unmarshal(mcp, &result) != nil || pilotJob(t, rest).ID != result.ID || !((restStatus == 201 && !result.Created) || (restStatus == 200 && result.Created)) {
		t.Fatalf("duplicate intake: REST %d %s MCP %s", restStatus, rest, mcp)
	}
	if retry := pilotJob(t, p.request(t, "POST", "/machinist/run", req, 200)); retry.ID != result.ID {
		t.Fatalf("retry: %+v", retry)
	}
	req.Prompt = "Different"
	args["prompt"] = req.Prompt
	p.request(t, "POST", "/machinist/run", req, 409)
	p.tool(t, "run_job", args, 409)
	p.verifyMain(t, result.ID, false)
	jobs, err := p.store.ListTickets(t.Context(), tickets.TicketFilter{})
	if err != nil || len(jobs) != 1 || jobs[0].ID != result.ID {
		t.Fatalf("duplicate jobs: %+v %v", jobs, err)
	}
}
