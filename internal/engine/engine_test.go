package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/tickets"
)

func newEngine(t *testing.T) *Engine {
	t.Helper()
	store, err := tickets.Open(filepath.Join(t.TempDir(), "tickets.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return New(Options{
		Store:      store,
		Factory:    &factory.Factory{Presets: map[string]factory.Preset{"default": testPreset()}},
		RunTimeout: time.Hour,
		Handle:     "machinist-bot",
	})
}

func newTicket(t *testing.T, e *Engine, source string) tickets.Ticket {
	t.Helper()
	ticket, _, err := e.Store.CreateTicket(t.Context(), tickets.NewTicket{Source: source, Repo: "owner/repo", Title: "Title", Body: "THE REQUEST", Agent: "default", CreatedBy: "alice", SourceKey: "key:" + t.Name() + source})
	if err != nil {
		t.Fatal(err)
	}
	return ticket
}

func assignRun(t *testing.T, e *Engine) *runner.RunRequest {
	t.Helper()
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	request, err := e.Assign(t.Context(), "runner-1", []string{"steps"}, nil, false)
	if err != nil || request == nil {
		t.Fatalf("request = %v, err = %v", request, err)
	}
	return request
}

func testPreset() factory.Preset {
	return factory.Preset{Name: "default", Steps: []runner.Step{{Name: "checkout", Run: "gh repo clone", TimeoutMillis: 1000}, {Name: "work", Run: "claude -p"}}}
}

// prompt is the prompt a run's steps receive: the ticket log.
func prompt(t *testing.T, request *runner.RunRequest) string {
	t.Helper()
	return request.Prompt
}

func state(t *testing.T, e *Engine, id string) string {
	t.Helper()
	ticket, err := e.Store.Ticket(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return ticket.State
}

func lastMessage(t *testing.T, e *Engine, id string) string {
	t.Helper()
	entries, err := e.Store.Entries(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	for index := len(entries) - 1; index >= 0; index-- {
		if entries[index].Kind == tickets.EntryMessage {
			return entries[index].Body
		}
	}
	return ""
}

func succeed(outcome, summary string) protocol.Completion {
	return protocol.Completion{State: tickets.RunSucceeded, Report: &protocol.Report{Outcome: outcome, Summary: summary}}
}

func TestAssignBuildsTheRunRequest(t *testing.T) {
	e := newEngine(t)
	ticket := newTicket(t, e, "api")
	request := assignRun(t, e)
	if request.TicketID != ticket.ID || request.Preset != "default" || request.Repository != "owner/repo" || request.Branch != "machinist/"+ticket.ID || request.Vars["repo"] != "owner/repo" || request.Vars["auto_merge"] != "false" {
		t.Fatalf("request = %+v", request)
	}
	if request.TimeoutMillis != time.Hour.Milliseconds() || request.GitName != "machinist-bot" || request.GitEmail != "machinist-bot@users.noreply.github.com" {
		t.Fatalf("request = %+v", request)
	}
	if len(request.Steps) != 2 || request.Steps[0] != testPreset().Steps[0] {
		t.Fatalf("steps = %+v", request.Steps)
	}
	if request.GitHubToken != "" {
		t.Fatalf("a run without a GitHub App got token %q", request.GitHubToken)
	}
	if !runner.ValidRunID(request.RunID) {
		t.Fatalf("run ID = %q", request.RunID)
	}
	if !strings.Contains(prompt(t, request), "THE REQUEST") {
		t.Fatalf("prompt = %q", prompt(t, request))
	}
}

func TestAssignPassesTicketVarsAsRunRequestInputs(t *testing.T) {
	e := newEngine(t)
	ticket, created, err := e.Store.CreateTicket(t.Context(), tickets.NewTicket{
		Source:    "run",
		Origin:    tickets.OriginAPI,
		Repo:      "owner/repo",
		Title:     "Deploy",
		Body:      "Deploy staging",
		Agent:     "default",
		Vars:      map[string]string{"environment": "staging", "branch": "release/1", "empty": ""},
		CreatedBy: "alice",
		SourceKey: "run:deploy-1",
	})
	if err != nil || !created {
		t.Fatalf("CreateTicket = %+v, %v, %v", ticket, created, err)
	}
	request := assignRun(t, e)
	if request.Vars["repo"] != "owner/repo" || request.Vars["auto_merge"] != "false" || len(request.Vars) != 2 {
		t.Fatalf("request.Vars = %+v, want only repo and auto_merge", request.Vars)
	}
	if request.Inputs["environment"] != "staging" || request.Inputs["branch"] != "release/1" || request.Inputs["empty"] != "" || len(request.Inputs) != 3 {
		t.Fatalf("request.Inputs = %+v", request.Inputs)
	}
}

func TestAssignGivesTheRunATokenForItsRepository(t *testing.T) {
	e := newEngine(t)
	asked := ""
	e.GitHubToken = func(_ context.Context, repository string) (string, error) {
		asked = repository
		return "ghs_scoped", nil
	}
	newTicket(t, e, "api")
	if request := assignRun(t, e); request.GitHubToken != "ghs_scoped" || asked != "owner/repo" {
		t.Fatalf("token = %q for %q", request.GitHubToken, asked)
	}
}

// With a GitHub App, a run commits as the app's bot account, not as the
// configured handle, so its commits never show a person as their author.
func TestAssignCommitsAsTheAppsBotAccount(t *testing.T) {
	e := newEngine(t)
	e.Identity = func(context.Context) (string, string, error) {
		return "machinistagent[bot]", "1+machinistagent[bot]@users.noreply.github.com", nil
	}
	newTicket(t, e, "api")
	if request := assignRun(t, e); request.GitName != "machinistagent[bot]" || request.GitEmail != "1+machinistagent[bot]@users.noreply.github.com" {
		t.Fatalf("git author = %q <%s>", request.GitName, request.GitEmail)
	}
}

func TestAssignFailsTheJobWhenTheAppsAccountIsUnknown(t *testing.T) {
	e := newEngine(t)
	e.Identity = func(context.Context) (string, string, error) {
		return "", "", errors.New("GitHub replied 401")
	}
	ticket := newTicket(t, e, "api")
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if request, err := e.Assign(t.Context(), "runner-1", []string{"steps"}, nil, false); err != nil || request != nil {
		t.Fatalf("request = %+v, err = %v", request, err)
	}
	if message := lastMessage(t, e, ticket.ID); state(t, e, ticket.ID) != tickets.StateFailed || !strings.Contains(message, "bot account") {
		t.Fatalf("message = %q", message)
	}
}

func TestAssignFailsTheJobWhenNoTokenCanBeMade(t *testing.T) {
	e := newEngine(t)
	e.GitHubToken = func(context.Context, string) (string, error) {
		return "", errors.New("the GitHub App is not installed on owner/repo")
	}
	ticket := newTicket(t, e, "api")
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if request, err := e.Assign(t.Context(), "runner-1", []string{"steps"}, nil, false); err != nil || request != nil {
		t.Fatalf("request = %+v, err = %v", request, err)
	}
	if got := state(t, e, ticket.ID); got != tickets.StateFailed {
		t.Fatalf("state = %q", got)
	}
	if message := lastMessage(t, e, ticket.ID); !strings.Contains(message, "not installed on owner/repo") {
		t.Fatalf("message = %q", message)
	}
}

func TestAPresetTimeoutReplacesTheRunDeadline(t *testing.T) {
	e := newEngine(t)
	preset := testPreset()
	preset.Timeout = 2 * time.Minute
	e.Factory.Presets["default"] = preset
	newTicket(t, e, "api")
	if request := assignRun(t, e); request.TimeoutMillis != (2 * time.Minute).Milliseconds() {
		t.Fatalf("timeout = %d", request.TimeoutMillis)
	}
}

func TestAssignReturnsNothingWithoutMatchingWork(t *testing.T) {
	e := newEngine(t)
	newTicket(t, e, "api")
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if request, err := e.Assign(t.Context(), "runner-1", []string{"claude"}, nil, false); err != nil || request != nil {
		t.Fatalf("request = %v, err = %v", request, err)
	}
}

func TestTickQueuesOneRunPerTicket(t *testing.T) {
	e := newEngine(t)
	ticket := newTicket(t, e, "api")
	for range 3 {
		if err := e.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	runs, err := e.Store.Runs(t.Context(), ticket.ID)
	if err != nil || len(runs) != 1 || runs[0].Status != tickets.RunQueued || runs[0].Kind != tickets.RunKindAgent {
		t.Fatalf("runs = %+v, err = %v", runs, err)
	}
}

// The runner reports no_change after a step merged or left a pull request, so
// the report is labelled with what the job reached.
func TestReportIsLabelledWithWhatThePullRequestReached(t *testing.T) {
	for _, test := range []struct {
		pr   *PR
		want string
	}{
		{nil, "no_change: Done"},
		{&PR{Number: 42}, "pr_ready: Done"},
		{&PR{Number: 42, Merged: true}, "merged: Done"},
		{&PR{Number: 42, Closed: true}, "no_change: Done"},
	} {
		e := newEngine(t)
		e.FindPR = func(context.Context, string, string) (*PR, error) { return test.pr, nil }
		ticket := newTicket(t, e, "api")
		request := assignRun(t, e)
		if err := e.Complete(t.Context(), request.RunID, succeed("no_change", "Done")); err != nil {
			t.Fatal(err)
		}
		entries, err := e.Store.Entries(t.Context(), ticket.ID)
		if err != nil {
			t.Fatal(err)
		}
		report := ""
		for _, entry := range entries {
			if entry.Kind == tickets.EntryReport {
				report = entry.Body
			}
		}
		if report != test.want {
			t.Fatalf("pr %+v: report = %q, want %q", test.pr, report, test.want)
		}
		// The run's own report carries the same outcome, so the job page and
		// the API agree with the ticket.
		runs, err := e.Store.Runs(t.Context(), ticket.ID)
		if err != nil || len(runs) != 1 || runs[0].Report == nil || runs[0].Report.Outcome+": Done" != test.want {
			t.Fatalf("pr %+v: runs = %+v, err = %v", test.pr, runs, err)
		}
	}
}

func TestReportRows(t *testing.T) {
	found := &PR{Number: 42}
	for _, test := range []struct {
		name       string
		completion protocol.Completion
		pr         *PR
		want       string
		message    string
	}{
		{"pr ready with PR", succeed("pr_ready", "Opened"), found, tickets.StatePRReady, ""},
		{"pr ready without PR", succeed("pr_ready", "Opened"), nil, tickets.StateFailed, "Reported a PR but none is open for this branch."},
		{"pr ready with only a closed PR", succeed("pr_ready", "Opened"), &PR{Number: 42, Closed: true}, tickets.StateFailed, "Reported a PR but none is open for this branch."},
		{"no change", succeed("no_change", "Nothing to do"), nil, tickets.StateFailed, "The run reported no change and no pull request is attached"},
		{"no change with an open PR", succeed("no_change", "Left open: needs a decision"), found, tickets.StatePRReady, "Left open: needs a decision"},
		{"no change with a merged PR", succeed("no_change", "Merged"), &PR{Number: 42, Merged: true}, tickets.StateDone, "Merged"},
		{"no change with a closed PR", succeed("no_change", "Closed"), &PR{Number: 42, Closed: true}, tickets.StateFailed, "The run reported no change and no pull request is attached"},
		{"failed report", succeed("failed", "Tests cannot run"), nil, tickets.StateFailed, "Tests cannot run"},
		// With no report the run is retried, so these stay working on their first attempt.
		{"no report", protocol.Completion{State: tickets.RunSucceeded}, nil, tickets.StateWorking, "The run ended without a report: succeeded"},
		{"malformed report", succeed("complete", "old"), nil, tickets.StateWorking, "The run ended without a report: report outcome"},
		{"run failed", protocol.Completion{State: tickets.RunFailed, Error: "exit 7"}, nil, tickets.StateWorking, "The run ended without a report: exit 7"},
		{"run failed with report", protocol.Completion{State: tickets.RunFailed, Error: "step check: exit 1", Report: &protocol.Report{Outcome: protocol.OutcomeFailed, Summary: "Check test failed: https://ci.example.test/1"}}, found, tickets.StateFailed, "Check test failed: https://ci.example.test/1"},
		{"deadline", protocol.Completion{State: tickets.RunTimedOut, Error: "command exceeded timeout"}, nil, tickets.StateWorking, "The run ended without a report: command exceeded"},
	} {
		t.Run(test.name, func(t *testing.T) {
			e := newEngine(t)
			e.FindPR = func(context.Context, string, string) (*PR, error) { return test.pr, nil }
			ticket := newTicket(t, e, "api")
			request := assignRun(t, e)
			if err := e.Complete(t.Context(), request.RunID, test.completion); err != nil {
				t.Fatal(err)
			}
			got, _ := e.Store.Ticket(t.Context(), ticket.ID)
			if got.State != test.want {
				t.Fatalf("state = %s, want %s", got.State, test.want)
			}
			if message := lastMessage(t, e, ticket.ID); !strings.HasPrefix(message, test.message) || (test.message == "" && message != "") {
				t.Fatalf("message = %q, want %q", message, test.message)
			}
			if test.pr != nil && got.PRNumber != 42 {
				t.Fatalf("PR = %d", got.PRNumber)
			}
			// A job that merged its own pull request counts as merged.
			merged := test.pr != nil && test.pr.Merged
			figures, err := e.Store.TicketFigures(t.Context(), ticket.ID)
			if err != nil || figures.Merged != merged || (got.PRState == tickets.PRMerged) != merged {
				t.Fatalf("merged = %v, pr state = %q, err = %v, want merged %v", figures.Merged, got.PRState, err, merged)
			}
		})
	}
}

// countingNotifier records every notification the engine sends, so a test can
// check that a retrying job stays quiet.
type countingNotifier struct {
	calls int
}

func (n *countingNotifier) Notify(ticket tickets.Ticket) { n.calls++ }

// retryNotes is the timeline's retry entries for a job, oldest first.
func retryNotes(t *testing.T, e *Engine, id string) []tickets.Entry {
	t.Helper()
	entries, err := e.Store.Entries(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	notes := []tickets.Entry{}
	for _, entry := range entries {
		if entry.Kind == tickets.EntryRetry {
			notes = append(notes, entry)
		}
	}
	return notes
}

// A run that ended with no report is an accident, so machinist retries it on
// its own: after 30s, then 60s, staying quiet while it does.
func TestFailedRunWithNoReportRetriesWithBackoff(t *testing.T) {
	e := newEngine(t)
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	e.Store.SetClock(func() time.Time { return now })
	notifier := &countingNotifier{}
	e.Notify = notifier

	ticket := newTicket(t, e, "api:retry-backoff")
	request := assignRun(t, e)
	if err := e.Complete(t.Context(), request.RunID, protocol.Completion{State: tickets.RunFailed, Error: "step review: exit 1", FailedStep: "review"}); err != nil {
		t.Fatal(err)
	}

	got, err := e.Store.Ticket(t.Context(), ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != tickets.StateWorking {
		t.Fatalf("state after a run that failed with no report = %q, want working", got.State)
	}
	if got.RetryAfter == nil || !got.RetryAfter.Equal(now.Add(30*time.Second)) {
		t.Fatalf("retry_after = %v, want %v", got.RetryAfter, now.Add(30*time.Second))
	}
	if notifier.calls != 0 {
		t.Fatalf("notifications while retrying = %d, want 0", notifier.calls)
	}
	notes := retryNotes(t, e, ticket.ID)
	if len(notes) != 1 || !strings.Contains(notes[0].Body, "review") || !strings.Contains(notes[0].Body, "30s") {
		t.Fatalf("retry entries = %+v, want one naming the step and the wait", notes)
	}

	// Before the deadline, no run is queued.
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if request, err := e.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false); err != nil || request != nil {
		t.Fatalf("a run was queued before the retry deadline: %+v, err = %v", request, err)
	}

	now = now.Add(30 * time.Second)
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	request, err = e.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || request == nil {
		t.Fatalf("retry run = %+v, err = %v", request, err)
	}

	// The second failed attempt waits 60s, not 30s.
	if err := e.Complete(t.Context(), request.RunID, protocol.Completion{State: tickets.RunTimedOut, Error: "command exceeded timeout", FailedStep: "work"}); err != nil {
		t.Fatal(err)
	}
	got, err = e.Store.Ticket(t.Context(), ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != tickets.StateWorking {
		t.Fatalf("state after the second failed run = %q, want working", got.State)
	}
	if got.RetryAfter == nil || !got.RetryAfter.Equal(now.Add(60*time.Second)) {
		t.Fatalf("retry_after = %v, want %v", got.RetryAfter, now.Add(60*time.Second))
	}
	if notifier.calls != 0 {
		t.Fatalf("notifications while retrying = %d, want 0", notifier.calls)
	}
	if got.FixerAttempts != 0 {
		t.Fatalf("fixer_attempts after retries = %d, want 0; a retry must not touch the fixer's budget", got.FixerAttempts)
	}
}

// Three failed attempts is the end of the job, and the message says what the
// attempts actually did instead of blaming the runner.
func TestExhaustedAttemptsFailWithWhatWentWrong(t *testing.T) {
	e := newEngine(t)
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	e.Store.SetClock(func() time.Time { return now })
	notifier := &countingNotifier{}
	e.Notify = notifier

	ticket := newTicket(t, e, "api:retry-exhausted")
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		request := assignRun(t, e)
		if err := e.Complete(t.Context(), request.RunID, protocol.Completion{State: tickets.RunFailed, Error: fmt.Sprintf("attempt %d: step review: exit 1", attempt), FailedStep: "review"}); err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		now = now.Add(time.Minute)
	}

	got, err := e.Store.Ticket(t.Context(), ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != tickets.StateFailed {
		t.Fatalf("state after %d attempts = %q, want failed", maxAttempts, got.State)
	}
	if got.RetryAfter != nil {
		t.Fatalf("retry_after = %v on a failed job, want none", got.RetryAfter)
	}
	message := lastMessage(t, e, ticket.ID)
	for _, want := range []string{fmt.Sprintf("%d attempts", maxAttempts), "review", "attempt 3: step review: exit 1"} {
		if !strings.Contains(message, want) {
			t.Fatalf("message = %q, want it to name %q", message, want)
		}
	}
	if strings.Contains(message, "runner was lost") {
		t.Fatalf("message = %q; a step failure is not a lost runner", message)
	}
	if notifier.calls != 1 {
		t.Fatalf("notifications = %d, want 1: only the exhausted job needs a person", notifier.calls)
	}
	if len(retryNotes(t, e, ticket.ID)) != 2 {
		t.Fatalf("retry entries = %d, want 2 (attempts 1 and 2 retried, attempt 3 ended the job)", len(retryNotes(t, e, ticket.ID)))
	}
}

// A run that wrote result.md and reported failure has said its piece. It goes
// to a person; retrying it would spend tokens on the same answer.
func TestAReportedFailureIsNotRetried(t *testing.T) {
	e := newEngine(t)
	ticket := newTicket(t, e, "api:reported-failure")
	request := assignRun(t, e)
	if err := e.Complete(t.Context(), request.RunID, succeed("failed", "Tests cannot run")); err != nil {
		t.Fatal(err)
	}
	got, err := e.Store.Ticket(t.Context(), ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != tickets.StateFailed {
		t.Fatalf("state = %q, want failed", got.State)
	}
	if got.RetryAfter != nil {
		t.Fatalf("retry_after = %v on a run that reported a result, want none", got.RetryAfter)
	}
	if notes := retryNotes(t, e, ticket.ID); len(notes) != 0 {
		t.Fatalf("retry entries = %+v, want none", notes)
	}
}

// A runner that keeps dying still stops after the same cap, and the message
// says what the attempts did rather than assuming the cause.
func TestLostRunnerStopsAfterTheAttemptCap(t *testing.T) {
	e := newEngine(t)
	ticket := newTicket(t, e, "api:lost-runner-cap")
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		request := assignRun(t, e)
		if err := e.Complete(t.Context(), request.RunID, protocol.Completion{State: tickets.RunCancelled}); err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		if got := state(t, e, ticket.ID); got != tickets.StateWorking && attempt < maxAttempts {
			t.Fatalf("attempt %d: state = %q, want working", attempt, got)
		}
	}
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := e.Store.Ticket(t.Context(), ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != tickets.StateFailed {
		t.Fatalf("state = %q, want failed", got.State)
	}
	message := lastMessage(t, e, ticket.ID)
	if !strings.Contains(message, fmt.Sprintf("%d attempts", maxAttempts)) || !strings.Contains(message, "interrupted") {
		t.Fatalf("message = %q, want it to name the attempts and how the last run ended", message)
	}
}

func TestAutomationNeverWaitsForAPerson(t *testing.T) {
	for _, test := range []struct {
		completion protocol.Completion
		want       string
	}{
		{succeed("failed", "Broken"), tickets.StateFailed},
		{succeed("pr_ready", "Opened"), tickets.StateFailed},
		{protocol.Completion{State: tickets.RunFailed, Error: "exit 1"}, tickets.StateWorking},
	} {
		e := newEngine(t)
		ticket := newTicket(t, e, "schedule:nightly")
		request := assignRun(t, e)
		if err := e.Complete(t.Context(), request.RunID, test.completion); err != nil {
			t.Fatal(err)
		}
		if got := state(t, e, ticket.ID); got != test.want {
			t.Fatalf("%+v: state = %s, want %s", test.completion, got, test.want)
		}
	}
}

// A failed job whose change was saved says how to get it back, and the
// patch is kept with the run.
// A job that used up its attempts hands the person the patch it saved, and the
// patch stays with the run that wrote it.
func TestAFailedRunWithAPatchSaysHowToRecoverTheChange(t *testing.T) {
	e := newEngine(t)
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	e.Store.SetClock(func() time.Time { return now })
	ticket := newTicket(t, e, "api")
	completion := protocol.Completion{State: tickets.RunFailed, Error: "step publish: GitHub rejected the push", FailedStep: "publish", Patch: []byte("Subject: [PATCH] Use Postgres\n")}
	lastRunID := ""
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		request := assignRun(t, e)
		if err := e.Complete(t.Context(), request.RunID, completion); err != nil {
			t.Fatal(err)
		}
		lastRunID = request.RunID
		now = now.Add(time.Minute)
	}
	message := lastMessage(t, e, ticket.ID)
	if !strings.Contains(message, fmt.Sprintf("%d attempts", maxAttempts)) || !strings.Contains(message, PatchSaved) {
		t.Fatalf("message = %q, want it to name the attempts and the saved patch", message)
	}
	if body, err := e.Store.RunPatch(t.Context(), lastRunID); err != nil || string(body) != string(completion.Patch) {
		t.Fatalf("patch = %q, %v", body, err)
	}
}

func TestCompleteRejectsAPatchTooLarge(t *testing.T) {
	e := newEngine(t)
	newTicket(t, e, "api")
	request := assignRun(t, e)
	completion := protocol.Completion{State: tickets.RunFailed, Patch: make([]byte, protocol.MaxPatchBytes+1)}
	if err := e.Complete(t.Context(), request.RunID, completion); !errors.Is(err, ErrInvalidCompletion) {
		t.Fatalf("error = %v", err)
	}
}

func TestCompleteRejectsUnknownStateAndInactiveRuns(t *testing.T) {
	e := newEngine(t)
	newTicket(t, e, "api")
	request := assignRun(t, e)
	if err := e.Complete(t.Context(), request.RunID, protocol.Completion{State: "exploded"}); !errors.Is(err, ErrInvalidCompletion) {
		t.Fatalf("error = %v", err)
	}
	if err := e.Complete(t.Context(), request.RunID, succeed("no_change", "Done")); err != nil {
		t.Fatal(err)
	}
	if err := e.Complete(t.Context(), request.RunID, succeed("no_change", "Done")); !errors.Is(err, tickets.ErrRunNotActive) {
		t.Fatalf("error = %v", err)
	}
}

func TestPRLookupFailureLeavesRunActiveSoRunnerRetries(t *testing.T) {
	e := newEngine(t)
	ticket := newTicket(t, e, "api")
	failures := 1
	e.FindPR = func(context.Context, string, string) (*PR, error) {
		if failures > 0 {
			failures--
			return nil, errors.New("github is down")
		}
		return nil, nil
	}
	request := assignRun(t, e)
	if err := e.Complete(t.Context(), request.RunID, succeed("no_change", "Done")); err == nil {
		t.Fatal("lookup failure hidden")
	}
	if got := state(t, e, ticket.ID); got != tickets.StateWorking {
		t.Fatalf("state = %s", got)
	}
	if err := e.Complete(t.Context(), request.RunID, succeed("no_change", "Done")); err != nil {
		t.Fatal(err)
	}
	// no_change without a pull request is a failure, not done: the retry
	// mechanics are what this test is about, not the final state's politeness.
	if got := state(t, e, ticket.ID); got != tickets.StateFailed {
		t.Fatalf("state = %s", got)
	}
}

func TestStoppedRunnerRequeuesWithoutBotheringAPerson(t *testing.T) {
	e := newEngine(t)
	ticket := newTicket(t, e, "api")
	first := assignRun(t, e)
	if err := e.Complete(t.Context(), first.RunID, protocol.Completion{State: tickets.RunCancelled}); err != nil {
		t.Fatal(err)
	}
	if got := state(t, e, ticket.ID); got != tickets.StateWorking {
		t.Fatalf("state = %s", got)
	}
	run, _ := e.Store.Run(t.Context(), first.RunID)
	if run.Status != tickets.RunInterrupted {
		t.Fatalf("status = %s", run.Status)
	}
	second := assignRun(t, e)
	if second.RunID == first.RunID {
		t.Fatal("run ID reused")
	}
}

func TestALostRunnerIsRetriedAtMostThreeTimes(t *testing.T) {
	e := newEngine(t)
	ticket := newTicket(t, e, "api")
	for range maxAttempts {
		request := assignRun(t, e)
		if err := e.Complete(t.Context(), request.RunID, protocol.Completion{State: tickets.RunCancelled}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := state(t, e, ticket.ID); got != tickets.StateFailed {
		t.Fatalf("state = %s", got)
	}
	if message := lastMessage(t, e, ticket.ID); !strings.Contains(message, "Stopped after 3 attempts") {
		t.Fatalf("message = %q", message)
	}
}

func TestEveryJobEndsDoneOrFailed(t *testing.T) {
	for _, outcome := range []string{"pr_ready", "no_change", "failed"} {
		e := newEngine(t)
		e.FindPR = func(context.Context, string, string) (*PR, error) { return &PR{Number: 1}, nil }
		ticket := newTicket(t, e, "api")
		request := assignRun(t, e)
		if err := e.Complete(t.Context(), request.RunID, succeed(outcome, "Summary")); err != nil {
			t.Fatal(err)
		}
		if got := state(t, e, ticket.ID); got == tickets.StateWorking {
			t.Fatalf("%s: the job is still working", outcome)
		}
	}
	e := newEngine(t)
	newTicket(t, e, "api")
	request := assignRun(t, e)
	if err := e.Complete(t.Context(), request.RunID, succeed("needs_input", "Which API?")); err != nil {
		t.Fatal(err)
	}
	if message := lastMessage(t, e, request.TicketID); !strings.Contains(message, "report outcome \"needs_input\" is not one of") {
		t.Fatalf("message = %q", message)
	}
}

func TestMissingPresetFailsTheJob(t *testing.T) {
	e := newEngine(t)
	ticket := newTicket(t, e, "api")
	delete(e.Factory.Presets, "default")
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := state(t, e, ticket.ID); got != tickets.StateFailed {
		t.Fatalf("state = %s", got)
	}
	if message := lastMessage(t, e, ticket.ID); !strings.Contains(message, "default") {
		t.Fatalf("message = %q", message)
	}
}

func TestPresetRemovedAfterQueueingFailsTheJob(t *testing.T) {
	e := newEngine(t)
	ticket := newTicket(t, e, "api")
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	delete(e.Factory.Presets, "default")
	if request, err := e.Assign(t.Context(), "runner-1", []string{"steps"}, nil, false); err != nil || request != nil {
		t.Fatalf("request = %v, err = %v", request, err)
	}
	if got := state(t, e, ticket.ID); got != tickets.StateFailed {
		t.Fatalf("state = %s", got)
	}
}

func TestRunnerIsToldToStopAfterCancel(t *testing.T) {
	e := newEngine(t)
	ticket := newTicket(t, e, "api")
	request := assignRun(t, e)
	if cancel, err := e.Heartbeat(t.Context(), request.RunID); err != nil || cancel {
		t.Fatalf("cancel = %v, err = %v", cancel, err)
	}
	if _, err := e.Store.Cancel(t.Context(), ticket.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	if cancel, err := e.Heartbeat(t.Context(), request.RunID); err != nil || !cancel {
		t.Fatalf("cancel = %v, err = %v", cancel, err)
	}
	if err := e.Complete(t.Context(), request.RunID, protocol.Completion{State: tickets.RunCancelled}); err != nil {
		t.Fatal(err)
	}
	if got := state(t, e, ticket.ID); got != tickets.StateCancelled {
		t.Fatalf("state = %s", got)
	}
}

func TestRunStopsAtContextEnd(t *testing.T) {
	e := newEngine(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("engine did not stop")
	}
}

// A runner that said which harnesses it has gets a job only when it has every
// harness the preset's agents need. A runner that did not say gets any job.
func TestAJobGoesOnlyToARunnerWithItsHarnesses(t *testing.T) {
	e := newEngine(t)
	e.Factory = &factory.Factory{
		Presets: map[string]factory.Preset{"default": {Name: "default", Steps: []runner.Step{{Name: "implement", Run: "machinist agent implement"}, {Name: "review", Run: "machinist agent review"}}}},
		Agents: map[string]harness.Agent{
			"implement": {Name: "implement", Harness: "claude"},
			"review":    {Name: "review", Harness: "agy"},
		},
	}
	newTicket(t, e, "web")
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if request, err := e.Assign(t.Context(), "claude-only", []string{"steps", "claude"}, nil, true); err != nil || request != nil {
		t.Fatalf("a runner without agy got %v, err %v", request, err)
	}
	if request, err := e.Assign(t.Context(), "both", []string{"steps", "agy", "claude"}, nil, true); err != nil || request == nil {
		t.Fatalf("a runner with both got %v, err %v", request, err)
	}

	newTicket(t, e, "api")
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if request, err := e.Assign(t.Context(), "older", []string{"steps"}, nil, false); err != nil || request == nil {
		t.Fatalf("a runner that did not probe got %v, err %v", request, err)
	}
}

func TestTicketHarnessAndModelOverrideRoutesAndAppliesToSteps(t *testing.T) {
	e := newEngine(t)
	e.Factory = &factory.Factory{
		Presets: map[string]factory.Preset{"default": {Name: "default", Steps: []runner.Step{{Name: "implement", Run: "machinist agent implement"}}}},
		Agents:  map[string]harness.Agent{"implement": {Name: "implement", Harness: "claude", Model: "sonnet"}},
	}
	if _, _, err := e.Store.CreateTicket(t.Context(), tickets.NewTicket{
		Source:    "schedule:audit",
		Origin:    tickets.OriginSchedule,
		Repo:      "owner/repo",
		Title:     "audit",
		Body:      "Audit the repo.",
		Agent:     "default",
		Harness:   "codex",
		Model:     "gpt-5-codex",
		CreatedBy: "alice",
		SourceKey: "schedule:audit:manual:1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if request, err := e.Assign(t.Context(), "claude-only", []string{"steps", "claude"}, nil, true); err != nil || request != nil {
		t.Fatalf("claude-only runner got %v, err %v", request, err)
	}
	request, err := e.Assign(t.Context(), "codex-runner", []string{"steps", "codex"}, nil, true)
	if err != nil || request == nil {
		t.Fatalf("codex runner got %v, err %v", request, err)
	}
	if len(request.Steps) != 1 || request.Steps[0].Harness != "codex" || request.Steps[0].Model != "gpt-5-codex" {
		t.Fatalf("steps = %+v", request.Steps)
	}
}

func TestAJobGoesOnlyToARunnerWithAllRunsOnLabels(t *testing.T) {
	e := newEngine(t)
	e.Factory = &factory.Factory{
		Presets: map[string]factory.Preset{
			"ios":     {Name: "ios", RunsOn: []string{"arm64", "macos"}, Steps: []runner.Step{{Name: "build", Run: "xcodebuild"}}},
			"default": {Name: "default", Steps: []runner.Step{{Name: "work", Run: "echo hi"}}},
		},
	}
	iosTicket, _, err := e.Store.CreateTicket(t.Context(), tickets.NewTicket{
		Source: "api", Repo: "owner/repo", Title: "iOS build", Body: "Build app", Agent: "ios", CreatedBy: "alice", SourceKey: "ios-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	anyTicket, _, err := e.Store.CreateTicket(t.Context(), tickets.NewTicket{
		Source: "api", Repo: "owner/repo", Title: "Any host", Body: "Run anywhere", Agent: "default", CreatedBy: "alice", SourceKey: "any-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Unprobed (e.g. Kubernetes) runner with only linux skips ios and claims any-host.
	if req, err := e.Assign(t.Context(), "k8s-linux", []string{"steps"}, []string{"linux"}, false); err != nil || req == nil || req.TicketID != anyTicket.ID {
		t.Fatalf("k8s-linux got %+v, err %v, want %s", req, err, anyTicket.ID)
	}
	// Runner with only one of the two required labels cannot claim ios.
	if req, err := e.Assign(t.Context(), "macos-intel", []string{"steps"}, []string{"macos"}, true); err != nil || req != nil {
		t.Fatalf("macos-intel got %+v, err %v, want nil", req, err)
	}
	// Runner advertising every required label (plus extras) claims ios.
	if req, err := e.Assign(t.Context(), "mac-mini", []string{"steps"}, []string{"arm64", "macos", "xcode-16"}, true); err != nil || req == nil || req.TicketID != iosTicket.ID {
		t.Fatalf("mac-mini got %+v, err %v, want %s", req, err, iosTicket.ID)
	}

	// Ticket-level runs_on overrides preset runs_on.
	overrideTicket, _, err := e.Store.CreateTicket(t.Context(), tickets.NewTicket{
		Source: "run", Repo: "owner/repo", Title: "GPU job", Body: "Train", Agent: "ios", RunsOn: []string{"gpu"}, CreatedBy: "alice", SourceKey: "gpu-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if req, err := e.Assign(t.Context(), "mac-mini", []string{"steps"}, []string{"arm64", "macos"}, true); err != nil || req != nil {
		t.Fatalf("mac-mini should not claim gpu-overridden job: %+v, %v", req, err)
	}
	if req, err := e.Assign(t.Context(), "gpu-vm", []string{"steps"}, []string{"gpu"}, false); err != nil || req == nil || req.TicketID != overrideTicket.ID {
		t.Fatalf("gpu-vm got %+v, err %v, want %s", req, err, overrideTicket.ID)
	}
}

// An error that already ends a sentence is not given a second full stop.
func TestAssignFailureMessagesEndWithOneFullStop(t *testing.T) {
	// Some errors, such as GitHub's, are whole sentences.
	notInstalled, unauthorized := "the GitHub App is not installed on owner/repo.", "GitHub replied 401."
	for name, setup := range map[string]func(*Engine){
		"token": func(e *Engine) {
			e.GitHubToken = func(context.Context, string) (string, error) {
				return "", errors.New(notInstalled)
			}
		},
		"identity": func(e *Engine) {
			e.Identity = func(context.Context) (string, string, error) {
				return "", "", errors.New(unauthorized)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEngine(t)
			setup(e)
			ticket := newTicket(t, e, "api")
			if err := e.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := e.Assign(t.Context(), "runner-1", []string{"steps"}, nil, false); err != nil {
				t.Fatal(err)
			}
			if message := lastMessage(t, e, ticket.ID); strings.HasSuffix(message, "..") || !strings.HasSuffix(message, ".") {
				t.Fatalf("message = %q", message)
			}
		})
	}
}

// TestNoOpJobCannotEndDone is the regression test for the silent-success
// failure: three jobs ran to "done" with pr_number null after their agents
// committed nothing (report outcome no_change, no pull request). A run that
// produced nothing must not land in a state that looks like success.
func TestNoOpJobCannotEndDone(t *testing.T) {
	t.Run("no change without a pull request fails", func(t *testing.T) {
		e := newEngine(t)
		ticket := newTicket(t, e, "api")
		run := assignRun(t, e)
		if err := e.Complete(t.Context(), run.RunID, succeed(protocol.OutcomeNoChange, "The work needed no change.")); err != nil {
			t.Fatal(err)
		}
		got := ticketOf(t, e, ticket.ID)
		if got.State != tickets.StateFailed || got.PRNumber != 0 {
			t.Fatalf("ticket = %+v", got)
		}
		if message := lastMessage(t, e, ticket.ID); !strings.Contains(message, "nothing landed") {
			t.Fatalf("message = %q", message)
		}
	})
	t.Run("no change with an open pull request is pr_ready", func(t *testing.T) {
		e := newEngine(t)
		e.FindPR = func(context.Context, string, string) (*PR, error) { return &PR{Number: 42}, nil }
		ticket := newTicket(t, e, "api")
		run := assignRun(t, e)
		if err := e.Complete(t.Context(), run.RunID, succeed(protocol.OutcomeNoChange, "Left open for review.")); err != nil {
			t.Fatal(err)
		}
		if got := ticketOf(t, e, ticket.ID); got.State != tickets.StatePRReady || got.PRNumber != 42 {
			t.Fatalf("ticket = %+v", got)
		}
	})
	t.Run("no change with an already-merged pull request is done", func(t *testing.T) {
		e := newEngine(t)
		e.FindPR = func(context.Context, string, string) (*PR, error) {
			return &PR{Number: 42, Merged: true, ChangedAt: time.Now().UTC()}, nil
		}
		ticket := newTicket(t, e, "api")
		run := assignRun(t, e)
		if err := e.Complete(t.Context(), run.RunID, succeed(protocol.OutcomeNoChange, "Already merged.")); err != nil {
			t.Fatal(err)
		}
		got := ticketOf(t, e, ticket.ID)
		if got.State != tickets.StateDone || got.PRNumber != 42 || got.MergedAt == nil {
			t.Fatalf("ticket = %+v", got)
		}
	})
	t.Run("a pipeline that opens no pull request ends done", func(t *testing.T) {
		e := newEngine(t)
		e.Factory.Presets["merge-only"] = factory.Preset{Name: "merge-only", NoPullRequest: true, Steps: testPreset().Steps}
		ticket, _, err := e.Store.CreateTicket(t.Context(), tickets.NewTicket{
			Source: "api", Repo: "owner/repo", Title: "Title", Body: "THE REQUEST",
			Agent: "merge-only", CreatedBy: "alice", SourceKey: "key:no-pr-" + t.Name(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		run, err := e.Assign(t.Context(), "runner-1", []string{"steps"}, nil, false)
		if err != nil || run == nil {
			t.Fatalf("run = %v, err = %v", run, err)
		}
		if err := e.Complete(t.Context(), run.RunID, succeed(protocol.OutcomeNoChange, "Merged into the task branch.")); err != nil {
			t.Fatal(err)
		}
		got := ticketOf(t, e, ticket.ID)
		if got.State != tickets.StateDone || got.PRNumber != 0 {
			t.Fatalf("ticket = %+v", got)
		}
		if message := lastMessage(t, e, ticket.ID); !strings.Contains(message, "opens no pull request") {
			t.Fatalf("message = %q", message)
		}
	})
	t.Run("no change with a closed unmerged pull request fails", func(t *testing.T) {
		e := newEngine(t)
		e.FindPR = func(context.Context, string, string) (*PR, error) {
			return &PR{Number: 42, Closed: true, ChangedAt: time.Now().UTC()}, nil
		}
		ticket := newTicket(t, e, "api")
		run := assignRun(t, e)
		if err := e.Complete(t.Context(), run.RunID, succeed(protocol.OutcomeNoChange, "PR was closed.")); err != nil {
			t.Fatal(err)
		}
		if got := ticketOf(t, e, ticket.ID); got.State != tickets.StateFailed {
			t.Fatalf("ticket = %+v", got)
		}
	})
}
