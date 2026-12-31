package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/fakegh"
	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/sources"
	"github.com/owainlewis/machinist/internal/tickets"
)

type fixture struct {
	server *Server
	store  *tickets.Store
	http   *httptest.Server
	token  string
	github *fakegh.GitHub
}

func newFixture(t *testing.T) *fixture {
	github := fakegh.Install(t, testConfig().GitHub.Handle)
	t.Helper()
	store := openTestStore(t)
	server, err := New(testConfig(), store, testFactory(), "v1.2.3", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	token, err := store.CreateToken(t.Context(), "runner-1", tickets.RoleAll)
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(server.Handler())
	t.Cleanup(web.Close)
	return &fixture{server: server, store: store, http: web, token: token, github: github}
}

func testConfig() config.Config {
	var loaded config.Config
	loaded.Server.Listen = "127.0.0.1:0"
	loaded.Server.DefaultPreset = "default"
	loaded.GitHub.Handle = "machinist-bot"
	return loaded
}

func testFactory() *factory.Factory {
	return &factory.Factory{Presets: map[string]factory.Preset{"default": {Name: "default", Steps: []runner.Step{{Name: "work", Run: "true"}}}}}
}

func (f *fixture) call(t *testing.T, method, path, token string, body any) (*http.Response, []byte) {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(method, f.http.URL+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := f.http.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(response.Body)
	return response, data
}

func (f *fixture) queueRun(t *testing.T) runner.RunRequest {
	t.Helper()
	if _, _, err := f.store.CreateTicket(t.Context(), tickets.NewTicket{Source: "api", Repo: "owner/repo", Title: "T", Body: "Do it", Agent: "default", CreatedBy: "alice", SourceKey: "k"}); err != nil {
		t.Fatal(err)
	}
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	response, body := f.call(t, http.MethodPost, "/api/v1/runners/poll", f.token, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}})
	if response.StatusCode != http.StatusOK {
		t.Fatalf("poll = %d: %s", response.StatusCode, body)
	}
	var run runner.RunRequest
	if err := json.Unmarshal(body, &run); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestHealthzIsOpenAndReturnsVersion(t *testing.T) {
	f := newFixture(t)
	response, body := f.call(t, http.MethodGet, "/healthz", "", nil)
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), "v1.2.3") {
		t.Fatalf("%d: %s", response.StatusCode, body)
	}
}

func TestNewRejectsMissingHandleAndUnknownDefaultPreset(t *testing.T) {
	loaded := testConfig()
	loaded.GitHub.Handle = ""
	if _, err := New(loaded, nil, testFactory(), "v", io.Discard); err == nil || !strings.Contains(err.Error(), "handle") {
		t.Fatalf("error = %v", err)
	}
	loaded = testConfig()
	loaded.Server.DefaultPreset = "ghost"
	if _, err := New(loaded, nil, testFactory(), "v", io.Discard); err == nil || !strings.Contains(err.Error(), "default_pipeline") {
		t.Fatalf("error = %v", err)
	}
}

func TestStaticUIIsOpenAndHasSecurityHeaders(t *testing.T) {
	f := newFixture(t)
	response, body := f.call(t, http.MethodGet, "/", "", nil)
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), `<div id="root">`) {
		t.Fatalf("status = %d: %s", response.StatusCode, body)
	}
	if !strings.Contains(response.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") || response.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("headers = %v", response.Header)
	}
}

func TestRepositoriesRouteTellsTheUIItIsSignedIn(t *testing.T) {
	f := newFixture(t)
	f.connect(t)
	response, body := f.call(t, http.MethodGet, "/api/v1/repositories", f.token, nil)
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), "owner/repo") {
		t.Fatalf("status = %d: %s", response.StatusCode, body)
	}
}

func TestHeartbeatKeepsABusyRunnerInTheList(t *testing.T) {
	f := newFixture(t)
	now := time.Date(2026, 4, 15, 12, 0, 0, 0, time.UTC)
	f.store.SetClock(func() time.Time { return now })
	run := f.queueRun(t)
	contact := func() tickets.Runner {
		runners, _, err := f.store.Fleet(t.Context())
		if err != nil || len(runners) != 1 {
			t.Fatalf("runners = %+v, err = %v", runners, err)
		}
		return runners[0]
	}
	before := contact().LastContact
	now = now.Add(time.Second)
	if response, body := f.call(t, http.MethodPost, "/api/v1/runs/"+run.RunID+"/heartbeat", f.token, nil); response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d: %s", response.StatusCode, body)
	}
	status := contact()
	if !status.LastContact.After(before) || len(status.Harnesses) != 1 {
		t.Fatalf("status = %+v", status)
	}
}

func TestServeStopsOnCancellation(t *testing.T) {
	fakegh.Install(t, testConfig().GitHub.Handle)
	store := openTestStore(t)
	server, err := New(testConfig(), store, testFactory(), "v", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	listening := make(chan net.Addr, 1)
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, func(address net.Addr) { listening <- address }) }()
	address := <-listening
	response, err := http.Get("http://" + address.String() + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("server did not stop")
	}
}

// The runners list names the agents a running job's current step runs, with
// their harness and model, so the board and Runners page can show them.
func TestRunnersListNamesTheCurrentStepsAgents(t *testing.T) {
	f := newFixture(t)
	f.server.factory = &factory.Factory{
		Presets: map[string]factory.Preset{"default": {Name: "default", Steps: []runner.Step{{Name: "work", Run: "machinist agent review"}}}},
		Agents:  map[string]harness.Agent{"review": {Name: "review", Harness: "agy", Model: "gemini-4-neon-high"}},
	}
	run := f.queueRun(t)
	event := json.RawMessage(`{"sequence":1,"time":"2026-01-02T03:04:05Z","type":"step.started","message":"name=work"}`)
	if response, body := f.call(t, http.MethodPost, "/api/v1/runs/"+run.RunID+"/events", f.token, protocol.RunEventBatch{Events: []json.RawMessage{event}}); response.StatusCode != http.StatusOK {
		t.Fatalf("events = %d: %s", response.StatusCode, body)
	}
	response, body := f.call(t, http.MethodGet, "/api/v1/runners", f.token, nil)
	var fleet struct {
		Runners []tickets.Runner `json:"runners"`
	}
	if err := json.Unmarshal(body, &fleet); err != nil || response.StatusCode != http.StatusOK || len(fleet.Runners) != 1 || len(fleet.Runners[0].Jobs) != 1 {
		t.Fatalf("status = %d, body = %s, err = %v", response.StatusCode, body, err)
	}
	job := fleet.Runners[0].Jobs[0]
	if job.Step != "work" || job.Preset != "default" || len(job.Agents) != 1 || job.Agents[0] != (protocol.Agent{Name: "review", Harness: "agy", Model: "gemini-4-neon-high"}) {
		t.Fatalf("job = %+v", job)
	}
}

func TestLinearNeedsCredentialsToStart(t *testing.T) {
	machinistConfig := testConfig()
	machinistConfig.GitHub.Repositories = []string{"owner/repo"}
	machinistConfig.Linear = config.Linear{AppUserID: "app-user", AllowedUsers: []string{"owain"}, Teams: map[string]string{"ENG": "owner/repo"}}
	intake := linearIntake(t, machinistConfig.GitHub.Repositories...)
	if _, err := linearPoller(t.Context(), machinistConfig, testFactory(), intake, intake.Store, io.Discard); err == nil || !strings.Contains(err.Error(), config.LinearClientIDEnv) {
		t.Fatalf("no credentials: error = %v", err)
	}
	machinistConfig.Linear.ClientID = "client-id"
	if _, err := linearPoller(t.Context(), machinistConfig, testFactory(), intake, intake.Store, io.Discard); err == nil || !strings.Contains(err.Error(), "set both") {
		t.Fatalf("no secret: error = %v", err)
	}
}

func TestLinearSignsInWithTheCredentialsItWasGiven(t *testing.T) {
	machinistConfig := testConfig()
	machinistConfig.GitHub.Repositories = []string{"owner/repo"}
	machinistConfig.Linear = config.Linear{AppUserID: "app-user", AllowedUsers: []string{"owain"}, Teams: map[string]string{"ENG": "owner/repo"}, Token: "lin_api_key"}
	intake := linearIntake(t, machinistConfig.GitHub.Repositories...)
	poller, err := linearPoller(t.Context(), machinistConfig, testFactory(), intake, intake.Store, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if tracker := poller.Tracker.(*sources.Linear); tracker.Token != "lin_api_key" || tracker.Credentials != nil {
		t.Fatalf("a fixed token: tracker = %+v", tracker)
	}
	machinistConfig.Linear.Token = ""
	machinistConfig.Linear.ClientID, machinistConfig.Linear.ClientSecret = "client-id", "client-secret"
	poller, err = linearPoller(t.Context(), machinistConfig, testFactory(), intake, intake.Store, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	tracker := poller.Tracker.(*sources.Linear)
	if tracker.Credentials == nil || tracker.Credentials.ClientID != "client-id" || tracker.Credentials.ClientSecret != "client-secret" {
		t.Fatalf("client credentials: tracker = %+v", tracker)
	}
}

func TestHumanReviewsLeaveOutBotsAndStartAtTheFirstPerson(t *testing.T) {
	github := fakegh.Install(t, "machinist-bot")
	github.SetReviews(7,
		map[string]any{"user": map[string]any{"login": "reviewer[bot]", "type": "Bot"}, "state": "COMMENTED", "submitted_at": "2026-11-20T09:30:00Z"},
		map[string]any{"user": map[string]any{"login": "bob", "type": "User"}, "state": "CHANGES_REQUESTED", "submitted_at": "2026-11-20T10:00:00Z"},
		map[string]any{"user": map[string]any{"login": "bob", "type": "User"}, "state": "APPROVED", "submitted_at": "2026-11-20T11:00:00Z"},
		map[string]any{"user": map[string]any{"login": "alice", "type": "User"}, "state": "COMMENTED", "submitted_at": "2026-11-20T12:00:00Z"},
	)
	mergedAt := time.Date(2026, 11, 20, 11, 30, 0, 0, time.UTC)
	reviews, err := humanReviews(ghclient.New())(t.Context(), "owner/repo", 7, mergedAt)
	if err != nil {
		t.Fatal(err)
	}
	if reviews.Count != 2 || reviews.First == nil || reviews.First.Format(time.RFC3339) != "2026-11-20T10:00:00Z" {
		t.Fatalf("reviews = %+v", reviews)
	}
	if reviews, err = humanReviews(ghclient.New())(t.Context(), "owner/repo", 8, mergedAt); err != nil || reviews.Count != 0 || reviews.First != nil {
		t.Fatalf("no reviews: %+v, err = %v", reviews, err)
	}
}

func TestNewLogsFactoryWarningWhenOutdated(t *testing.T) {
	store := openTestStore(t)

	loaded := testFactory()
	loaded.Updates = []factory.FileUpdate{
		{Path: "presets/default.yaml", Status: factory.FileOutdated},
		{Path: "scripts/publish.sh", Status: factory.FileEdited},
	}
	var log bytes.Buffer
	if _, err := New(testConfig(), store, loaded, "v1.2.3", &log); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"machinist: warning:", "presets/default.yaml", "scripts/publish.sh (edited)", "machinist factory upgrade"} {
		if !strings.Contains(log.String(), want) {
			t.Fatalf("log missing %q: %q", want, log.String())
		}
	}
}

func TestGitHubAnswerPreservesTransientErrorsAndStripsRefusals(t *testing.T) {
	if got := githubAnswer(nil); got != nil {
		t.Fatalf("githubAnswer(nil) = %v", got)
	}

	timeoutErr := &ghclient.Error{Kind: ghclient.ErrorTimeout, Operation: "merge pull request", Detail: "signal: killed"}
	got := githubAnswer(timeoutErr)
	var transient *ship.TransientError
	if !errors.As(got, &transient) || !errors.Is(got, timeoutErr) {
		t.Fatalf("timeout error = %T (%v), want *ship.TransientError wrapping timeoutErr", got, got)
	}

	rateLimitErr := &ghclient.Error{Kind: ghclient.ErrorRateLimit, Operation: "merge pull request", Detail: "API rate limit exceeded (HTTP 403)"}
	got = githubAnswer(rateLimitErr)
	if !errors.As(got, &transient) || !ghclient.IsRateLimit(got) {
		t.Fatalf("rate limit error = %T (%v), want *ship.TransientError recognized by ghclient.IsRateLimit", got, got)
	}

	refusalErr := &ghclient.Error{Kind: ghclient.ErrorCommand, Operation: "merge pull request", Detail: "Required review is missing"}
	got = githubAnswer(refusalErr)
	if errors.As(got, &transient) || got.Error() != "Required review is missing" {
		t.Fatalf("refusal error = %T (%q), want plain detail", got, got)
	}
}

func TestControlPlanePostsWebhookNotificationOnFailure(t *testing.T) {
	fakegh.Install(t, testConfig().GitHub.Handle)
	received := make(chan map[string]any, 1)
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		received <- body
		w.WriteHeader(http.StatusOK)
	}))
	defer webhook.Close()

	store := openTestStore(t)

	loaded := testConfig()
	loaded.Server.PublicURL = "https://machinist.example.com"
	loaded.Auth.AllowTokenOnlyPublic = true
	loaded.Notify.Webhook = webhook.URL
	server, err := New(loaded, store, testFactory(), "v1.2.3", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	token, err := store.CreateToken(t.Context(), "runner-1", tickets.RoleRunner)
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(server.Handler())
	defer web.Close()
	f := &fixture{server: server, store: store, http: web, token: token}

	run := f.queueRun(t)
	response, body := f.call(t, http.MethodPost, "/api/v1/runs/"+run.RunID+"/complete", f.token, protocol.Completion{
		State: tickets.RunFailed,
		Error: "private failure details",
	})
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("complete = %d: %s", response.StatusCode, body)
	}

	select {
	case payload := <-received:
		wantURL := "https://machinist.example.com/#/jobs/" + run.TicketID
		if payload["ticket_id"] != run.TicketID || payload["title"] != "T" || payload["repo"] != "owner/repo" || payload["state"] != tickets.StateFailed || payload["created_by"] != "alice" || payload["url"] != wantURL {
			t.Fatalf("payload = %+v", payload)
		}
		text, _ := payload["text"].(string)
		if !strings.Contains(text, run.TicketID) || !strings.Contains(text, wantURL) || strings.Contains(text, "private failure details") {
			t.Fatalf("text = %q", text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("webhook did not receive notification")
	}
}

func TestServeDrainsInFlightWebhooksOnShutdown(t *testing.T) {
	fakegh.Install(t, testConfig().GitHub.Handle)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var finished atomic.Bool
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		finished.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
		webhook.Close()
	})

	store := openTestStore(t)
	loaded := testConfig()
	loaded.Notify.Webhook = webhook.URL
	server, err := New(loaded, store, testFactory(), "v1.2.3", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	token, err := store.CreateToken(t.Context(), "runner-1", tickets.RoleRunner)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	listening := make(chan net.Addr, 1)
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(ctx, func(addr net.Addr) { listening <- addr }) }()
	addr := <-listening

	// Create, queue, assign, and fail a run through the live HTTP server to start an in-flight webhook.
	if _, _, err := store.CreateTicket(t.Context(), tickets.NewTicket{
		Source: "api", Repo: "owner/repo", Title: "Drain webhook test", Body: "Body", Agent: "default", CreatedBy: "alice", SourceKey: "drain-webhook",
	}); err != nil {
		t.Fatal(err)
	}
	if err := server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	pollBody, _ := json.Marshal(protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}})
	pollReq, _ := http.NewRequest(http.MethodPost, "http://"+addr.String()+"/api/v1/runners/poll", bytes.NewReader(pollBody))
	pollReq.Header.Set("Authorization", "Bearer "+token)
	pollReq.Header.Set("Content-Type", "application/json")
	pollResp, err := http.DefaultClient.Do(pollReq)
	if err != nil {
		t.Fatal(err)
	}
	var run runner.RunRequest
	if err := json.NewDecoder(pollResp.Body).Decode(&run); err != nil {
		t.Fatal(err)
	}
	pollResp.Body.Close()

	compBody, _ := json.Marshal(protocol.Completion{State: tickets.RunFailed, Error: "boom"})
	compReq, _ := http.NewRequest(http.MethodPost, "http://"+addr.String()+"/api/v1/runs/"+run.RunID+"/complete", bytes.NewReader(compBody))
	compReq.Header.Set("Authorization", "Bearer "+token)
	compReq.Header.Set("Content-Type", "application/json")
	compResp, err := http.DefaultClient.Do(compReq)
	if err != nil {
		t.Fatal(err)
	}
	compResp.Body.Close()
	if compResp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete status = %d, want 204", compResp.StatusCode)
	}

	// Wait until the webhook POST is in flight.
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("webhook request did not start")
	}

	// Initiate graceful shutdown while the webhook is still in flight.
	cancel()

	// Serve must still be waiting while the webhook has not finished.
	select {
	case err := <-serveDone:
		t.Fatalf("Serve returned before in-flight webhook finished (finished=%v, err=%v)", finished.Load(), err)
	case <-time.After(150 * time.Millisecond):
	}

	// Let the webhook complete; Serve must now return cleanly.
	close(release)
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("Serve error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not finish after webhook completed")
	}
	if !finished.Load() {
		t.Fatal("Serve returned before webhook handler completed")
	}
}

func TestServeShutdownBoundsWebhookDrainTimeout(t *testing.T) {
	fakegh.Install(t, testConfig().GitHub.Handle)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(func() {
		close(release)
		webhook.Close()
	})

	store := openTestStore(t)
	loaded := testConfig()
	loaded.Notify.Webhook = webhook.URL
	var logBuf bytes.Buffer
	server, err := New(loaded, store, testFactory(), "v1.2.3", &logBuf)
	if err != nil {
		t.Fatal(err)
	}
	server.webhookShutdownTimeout = 100 * time.Millisecond

	token, err := store.CreateToken(t.Context(), "runner-1", tickets.RoleRunner)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	listening := make(chan net.Addr, 1)
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(ctx, func(addr net.Addr) { listening <- addr }) }()
	addr := <-listening

	if _, _, err := store.CreateTicket(t.Context(), tickets.NewTicket{
		Source: "api", Repo: "owner/repo", Title: "Hung webhook test", Body: "Body", Agent: "default", CreatedBy: "alice", SourceKey: "hung-webhook",
	}); err != nil {
		t.Fatal(err)
	}
	if err := server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	pollBody, _ := json.Marshal(protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}})
	pollReq, _ := http.NewRequest(http.MethodPost, "http://"+addr.String()+"/api/v1/runners/poll", bytes.NewReader(pollBody))
	pollReq.Header.Set("Authorization", "Bearer "+token)
	pollReq.Header.Set("Content-Type", "application/json")
	pollResp, err := http.DefaultClient.Do(pollReq)
	if err != nil {
		t.Fatal(err)
	}
	var run runner.RunRequest
	if err := json.NewDecoder(pollResp.Body).Decode(&run); err != nil {
		t.Fatal(err)
	}
	pollResp.Body.Close()

	compBody, _ := json.Marshal(protocol.Completion{State: tickets.RunFailed, Error: "boom"})
	compReq, _ := http.NewRequest(http.MethodPost, "http://"+addr.String()+"/api/v1/runs/"+run.RunID+"/complete", bytes.NewReader(compBody))
	compReq.Header.Set("Authorization", "Bearer "+token)
	compReq.Header.Set("Content-Type", "application/json")
	compResp, err := http.DefaultClient.Do(compReq)
	if err != nil {
		t.Fatal(err)
	}
	compResp.Body.Close()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("webhook request did not start")
	}

	shutdownStart := time.Now()
	cancel()

	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("Serve error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve hung on blocked webhook instead of honoring bounded shutdown timeout")
	}
	if elapsed := time.Since(shutdownStart); elapsed < 80*time.Millisecond {
		t.Fatalf("Serve returned too early (%s), expected bounded wait ~100ms", elapsed)
	}
	if !strings.Contains(logBuf.String(), "timed out waiting for in-flight webhook notifications") {
		t.Fatalf("expected timeout warning in log, got %q", logBuf.String())
	}
}

func TestCheckAccessDeniedLeavesPROpen(t *testing.T) {
	for _, message := range []string{
		"GraphQL: Resource not accessible by personal access token (node.statusCheckRollup.nodes.0.commit.statusCheckRollup.contexts.nodes.0)",
		"GraphQL: Resource not accessible by integration (node.statusCheckRollup.nodes.0.commit.statusCheckRollup.contexts.nodes.0.checkSuite.workflowRun)",
		"gh: Forbidden (HTTP 403)",
	} {
		t.Run(message, func(t *testing.T) {
			github := fakegh.Install(t, "bot")
			github.SetBranchPR("machinist/t_1", 7, "OPEN", false)
			github.FailOn("pr checks", message)
			pull := pullRequest{client: ghclient.New(), repository: "owner/repo", number: 7}
			now := time.Now()
			got, err := ship.LookOnce(t.Context(), pull, ship.Watch{Since: now.Add(-2 * ship.StartGrace), Head: "fakehead", ReviewHeadSHA: "fakehead", ReviewBaseSHA: "fakebase"}, now)
			if err != nil || got.Outcome != ship.LeftOpen || !strings.Contains(got.Message, "Checks") || !strings.Contains(got.Message, "GitHub App") || got.Steward != nil || len(github.Merged()) != 0 {
				t.Fatalf("look=%+v err=%v merges=%v", got, err, github.Merged())
			}
		})
	}
}

func TestCheckReadTransientErrorsStillWait(t *testing.T) {
	for _, message := range []string{
		"gh: API rate limit exceeded (HTTP 403)",
		"gh: Server Error (HTTP 502)",
		"gh: Bad credentials (HTTP 401)",
	} {
		t.Run(message, func(t *testing.T) {
			github := fakegh.Install(t, "bot")
			github.SetBranchPR("machinist/t_1", 7, "OPEN", false)
			github.FailOn("pr checks", message)
			pull := pullRequest{client: ghclient.New(), repository: "owner/repo", number: 7}
			now := time.Now()
			watch := ship.Watch{Since: now.Add(-2 * ship.StartGrace), Head: "fakehead", ReviewHeadSHA: "fakehead", ReviewBaseSHA: "fakebase"}
			got, err := ship.LookOnce(t.Context(), pull, watch, now)
			if err == nil || got.Outcome != ship.Waiting || len(github.Merged()) != 0 {
				t.Fatalf("look=%+v err=%v merges=%v", got, err, github.Merged())
			}
			github.Recover()
			github.SetChecks([]map[string]string{{"name": "test", "bucket": "pass"}})
			got, err = ship.LookOnce(t.Context(), pull, got.Watch, now)
			if err != nil || got.Outcome != ship.Merged || len(github.Merged()) != 1 {
				t.Fatalf("recovered look=%+v err=%v merges=%v", got, err, github.Merged())
			}
		})
	}
}

func TestTransientBranchProtectionFailureRetries(t *testing.T) {
	for _, tc := range []struct{ endpoint, message string }{
		{"/rules/branches/", "gh: API rate limit exceeded (HTTP 403)"},
		{"/protection", "gh: Server Error (HTTP 502)"},
	} {
		t.Run(tc.endpoint, func(t *testing.T) {
			github := fakegh.Install(t, "bot")
			github.SetBranchPR("machinist/t_1", 7, "OPEN", false)
			github.FailOn(tc.endpoint, tc.message)
			pull := pullRequest{client: ghclient.New(), repository: "owner/repo", number: 7}
			now := time.Now()
			watch := ship.Watch{Head: "fakehead", ReviewHeadSHA: "fakehead", ReviewBaseSHA: "fakebase", Since: now}
			got, err := ship.LookOnce(t.Context(), pull, watch, now)
			var transient *ship.TransientError
			if !errors.As(err, &transient) || got.Outcome != ship.Waiting || len(github.Merged()) != 0 {
				t.Fatalf("look=%+v err=%v", got, err)
			}
			github.Recover()
			got, err = ship.LookOnce(t.Context(), pull, got.Watch, now.Add(time.Minute))
			if err != nil || got.Outcome != ship.Merged || len(github.Merged()) != 1 {
				t.Fatalf("retry=%+v err=%v", got, err)
			}
		})
	}
}
