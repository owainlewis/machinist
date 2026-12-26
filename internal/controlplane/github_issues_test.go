package controlplane

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/fakegh"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/sources"
	"github.com/owainlewis/machinist/internal/tickets"
)

type stubGitHubTracker struct {
	polls atomic.Int32
}

func (s *stubGitHubTracker) Name() string { return "github" }
func (s *stubGitHubTracker) Assignments(context.Context, time.Time) ([]sources.Assignment, error) {
	s.polls.Add(1)
	return nil, nil
}
func (s *stubGitHubTracker) Start(context.Context, string) error { return nil }
func (s *stubGitHubTracker) Replies(context.Context, time.Time, time.Time) ([]sources.Reply, error) {
	return nil, nil
}
func (s *stubGitHubTracker) Return(context.Context, string, string) error  { return nil }
func (s *stubGitHubTracker) Comment(context.Context, string, string) error { return nil }
func (s *stubGitHubTracker) Fail(context.Context, string, string) error    { return nil }
func (s *stubGitHubTracker) Finish(context.Context, string) error          { return nil }
func (s *stubGitHubTracker) States(context.Context, []string) (map[string]sources.IssueState, error) {
	return map[string]sources.IssueState{}, nil
}

func TestGitHubIssuesPollerWiringAndValidation(t *testing.T) {
	intake := linearIntake(t, "owner/alpha", "owner/beta")
	base := config.Config{
		Server: config.Server{DefaultPreset: "default"},
		GitHub: config.GitHub{Handle: "machinist-bot", Repositories: []string{"owner/alpha", "owner/beta"}},
		GitHubIssues: config.GitHubIssues{
			AllowedUsers: []string{"alice"},
			Token:        "ghp_test",
		},
	}

	// Default repositories inherit all github.repositories.
	poller, err := githubIssuesPoller(base, testFactory(), nil, intake, intake.Store, io.Discard)
	if err != nil || poller == nil {
		t.Fatalf("poller = %v, err = %v", poller, err)
	}
	if !slices.Equal(poller.Rules.Repositories, []string{"owner/alpha", "owner/beta"}) || poller.Rules.Preset != "default" || !poller.Rules.CaseInsensitiveUsers {
		t.Fatalf("rules = %+v", poller.Rules)
	}
	if poller.Interval != 60*time.Second || poller.MaxJobsPerHour != 10 {
		t.Fatalf("interval=%s cap=%d", poller.Interval, poller.MaxJobsPerHour)
	}

	// Explicit subset of github.repositories.
	subset := base
	subset.GitHubIssues.Repositories = []string{"Owner/Beta"}
	poller, err = githubIssuesPoller(subset, testFactory(), nil, intake, intake.Store, io.Discard)
	if err != nil || poller == nil {
		t.Fatalf("subset poller = %v, err = %v", poller, err)
	}
	if !slices.Equal(poller.Rules.Repositories, []string{"owner/beta"}) {
		t.Fatalf("subset repos = %v", poller.Rules.Repositories)
	}

	// Repository outside github.repositories is rejected.
	outside := base
	outside.GitHubIssues.Repositories = []string{"owner/unknown"}
	if _, err := githubIssuesPoller(outside, testFactory(), nil, intake, intake.Store, io.Discard); err == nil || !strings.Contains(err.Error(), "must also be listed in github.repositories") {
		t.Fatalf("outside repo err = %v", err)
	}

	// Unknown preset is rejected.
	badPreset := base
	badPreset.GitHubIssues.Preset = "nonexistent"
	if _, err := githubIssuesPoller(badPreset, testFactory(), nil, intake, intake.Store, io.Discard); err == nil || !strings.Contains(err.Error(), "not in the factory") {
		t.Fatalf("bad preset err = %v", err)
	}

	// Missing credentials without app or GH_TOKEN is rejected.
	t.Setenv(config.GitHubTokenEnv, "")
	t.Setenv("GITHUB_TOKEN", "")
	noCreds := base
	noCreds.GitHubIssues.Token = ""
	if _, err := githubIssuesPoller(noCreds, testFactory(), nil, intake, intake.Store, io.Discard); err == nil || !strings.Contains(err.Error(), config.GitHubTokenEnv) {
		t.Fatalf("missing creds err = %v", err)
	}

	// GitHub App provides TokenFor without needing GH_TOKEN.
	appCfg := appConfig(t, "")
	appCfg.GitHub.Repositories = []string{"owner/alpha"}
	appCfg.GitHubIssues = config.GitHubIssues{AllowedUsers: []string{"alice"}}
	srv, err := New(appCfg, intake.Store, testFactory(), "v", io.Discard)
	if err != nil {
		t.Fatalf("New with GitHub App + github_issues: %v", err)
	}
	if srv.githubIssues == nil {
		t.Fatal("expected githubIssues poller to be enabled")
	}
	tracker, ok := srv.githubIssues.Tracker.(*sources.GitHubIssues)
	if !ok || tracker.TokenFor == nil || tracker.Token != "" {
		t.Fatalf("expected App-backed TokenFor, got %+v", tracker)
	}
}

func TestLeaderSupervisorRunsGitHubIssuesPoller(t *testing.T) {
	fakegh.Install(t, testConfig().GitHub.Handle)
	store := openTestStore(t)
	cfg := testConfig()
	srv, err := New(cfg, store, testFactory(), "v1", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	stub := &stubGitHubTracker{}
	srv.githubIssues = &sources.Poller{
		Tracker:        stub,
		Rules:          sources.TrackerRules{AllowedUsers: []string{"alice"}, CaseInsensitiveUsers: true, Preset: "default", Repositories: cfg.GitHub.Repositories},
		Intake:         srv.intake,
		Store:          store,
		Interval:       20 * time.Millisecond,
		MaxJobsPerHour: 10,
		Log:            io.Discard,
	}
	srv.leaderCfg = leaderConfig{
		holderID:        "cp_gh_issues",
		ttl:             5 * time.Second,
		renewInterval:   200 * time.Millisecond,
		acquireInterval: 50 * time.Millisecond,
		rpcTimeout:      2 * time.Second,
		safetyMargin:    500 * time.Millisecond,
		releaseTimeout:  2 * time.Second,
		drainTimeout:    2 * time.Second,
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.runLeaderSupervisorWithDrain(ctx, nil)
	}()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if stub.polls.Load() >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	cancel()
	<-done
	if stub.polls.Load() < 2 {
		t.Fatalf("githubIssues poller polls = %d, want >= 2 under leader lease", stub.polls.Load())
	}
}

func TestReloadGitHubIssuesEnableUpdateDisableAndRejectInvalid(t *testing.T) {
	t.Setenv(config.GitHubTokenEnv, "ghp_reload_token")
	rf := newReloadFixture(t)

	// A previous command window must not survive a period with intake off.
	previous := time.Unix(1, 0)
	if err := rf.server.store.SetCursor(t.Context(), "github", "#pr-commands", previous); err != nil {
		t.Fatal(err)
	}
	// 1. Enable github_issues via reload.
	writeFile(t, rf.configPath, `server:
  listen: 127.0.0.1:0
  database: .machinist/tickets.db
  factory: factory
  default_preset: default
  run_timeout: 30m

github:
  handle: machinist-bot
  repositories:
    - owner/alpha
    - owner/beta

github_issues:
  allowed_users: [alice]
  pr_commands: true
  poll_seconds: 30
  max_jobs_per_hour: 8
`)
	status, res, errMsg := rf.postReload(t, rf.token)
	if status != http.StatusOK {
		t.Fatalf("enable reload failed: %d %q", status, errMsg)
	}
	if !slices.Contains(res.Changed, "github_issues: enabled") {
		t.Fatalf("changed = %v, want github_issues: enabled", res.Changed)
	}
	poller := rf.server.state().githubIssues
	if poller == nil || poller.Interval != 30*time.Second || poller.MaxJobsPerHour != 8 || !slices.Equal(poller.Rules.Repositories, []string{"owner/alpha", "owner/beta"}) {
		t.Fatalf("reloaded githubIssues poller = %+v", poller)
	}

	if since, ok, err := rf.server.store.Cursor(t.Context(), "github", "#pr-commands"); err != nil || !ok || !since.After(previous) {
		t.Fatalf("stale command window: %v, %v", since, err)
	}
	// 2. Update github_issues settings via reload.
	writeFile(t, rf.configPath, `server:
  listen: 127.0.0.1:0
  database: .machinist/tickets.db
  factory: factory
  default_preset: default
  run_timeout: 30m

github:
  handle: machinist-bot
  repositories:
    - owner/alpha
    - owner/beta

github_issues:
  label: bot-work
  allowed_users: [alice, bob]
  repositories: [owner/beta]
  poll_seconds: 45
  max_jobs_per_hour: 12
`)
	status, res, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusOK {
		t.Fatalf("update reload failed: %d %q", status, errMsg)
	}
	if !slices.Contains(res.Changed, "github_issues: updated (label, allowed_users, repositories, pr_commands, poll_seconds, max_jobs_per_hour)") {
		t.Fatalf("changed = %v", res.Changed)
	}
	poller = rf.server.state().githubIssues
	if poller == nil || poller.Interval != 45*time.Second || poller.MaxJobsPerHour != 12 || !slices.Equal(poller.Rules.Repositories, []string{"owner/beta"}) {
		t.Fatalf("updated githubIssues poller = %+v", poller)
	}

	// 3. Invalid github_issues config rejects reload and preserves previous poller.
	writeFile(t, rf.configPath, `server:
  listen: 127.0.0.1:0
  database: .machinist/tickets.db
  factory: factory
  default_preset: default
  run_timeout: 30m

github:
  handle: machinist-bot
  repositories:
    - owner/alpha

github_issues:
  allowed_users: [alice]
  preset: missing-preset
`)
	status, _, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusBadRequest || !strings.Contains(errMsg, "missing-preset") {
		t.Fatalf("invalid reload = %d %q", status, errMsg)
	}
	if got := rf.server.state().githubIssues; got != poller {
		t.Fatal("failed reload altered active githubIssues poller")
	}

	// 4. Disable github_issues via reload.
	writeFile(t, rf.configPath, `server:
  listen: 127.0.0.1:0
  database: .machinist/tickets.db
  factory: factory
  default_preset: default
  run_timeout: 30m

github:
  handle: machinist-bot
  repositories:
    - owner/alpha
`)
	status, res, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusOK {
		t.Fatalf("disable reload failed: %d %q", status, errMsg)
	}
	if !slices.Contains(res.Changed, "github_issues: disabled") {
		t.Fatalf("changed = %v, want github_issues: disabled", res.Changed)
	}
	if rf.server.state().githubIssues != nil {
		t.Fatal("expected githubIssues poller to be nil after disable")
	}
}

func TestGitHubIssuesRejectsPresetWithRequiredInputs(t *testing.T) {
	intake := linearIntake(t, "owner/alpha")
	emptyDefault := ""
	regionDefault := "us-east-1"
	loaded := &factory.Factory{
		Presets: map[string]factory.Preset{
			"default": {
				Name:   "default",
				Inputs: map[string]factory.Input{"notes": {Default: &emptyDefault}},
				Steps:  []runner.Step{{Name: "work", Run: "true"}},
			},
			"optional": {
				Name: "optional",
				Inputs: map[string]factory.Input{
					"notes":  {Default: &emptyDefault},
					"region": {Default: &regionDefault},
				},
				Steps: []runner.Step{{Name: "work", Run: "true"}},
			},
			"deploy": {
				Name:   "deploy",
				Inputs: map[string]factory.Input{"environment": {Description: "Target env"}},
				Steps:  []runner.Step{{Name: "deploy", Run: "true"}},
			},
			"multi": {
				Name: "multi",
				Inputs: map[string]factory.Input{
					"target":      {Description: "Target"},
					"environment": {Description: "Target env"},
					"notes":       {Default: &emptyDefault},
				},
				Steps: []runner.Step{{Name: "deploy", Run: "true"}},
			},
		},
	}

	base := config.Config{
		Server: config.Server{DefaultPreset: "default"},
		GitHub: config.GitHub{Handle: "machinist-bot", Repositories: []string{"owner/alpha"}},
		GitHubIssues: config.GitHubIssues{
			AllowedUsers: []string{"alice"},
			Token:        "ghp_test",
		},
	}

	// Preset with only optional inputs (including empty-string default) is accepted via fallback.
	if poller, err := githubIssuesPoller(base, loaded, nil, intake, intake.Store, io.Discard); err != nil || poller == nil {
		t.Fatalf("optional-input fallback preset rejected: poller = %v, err = %v", poller, err)
	}

	// Explicit github_issues.preset with only optional inputs is accepted by New.
	optCfg := base
	optCfg.GitHubIssues.Preset = "optional"
	srv, err := New(optCfg, intake.Store, loaded, "v1", io.Discard)
	if err != nil {
		t.Fatalf("New with optional-input github_issues.preset failed: %v", err)
	}
	if srv.githubIssues == nil || srv.githubIssues.Rules.Preset != "optional" {
		t.Fatalf("srv.githubIssues = %+v, want preset optional", srv.githubIssues)
	}

	// Explicit github_issues.preset with required inputs is rejected by githubIssuesPoller and New.
	explicitCfg := base
	explicitCfg.GitHubIssues.Preset = "deploy"
	if _, err := githubIssuesPoller(explicitCfg, loaded, nil, intake, intake.Store, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "github_issues.pipeline") ||
		!strings.Contains(err.Error(), `"deploy"`) ||
		!strings.Contains(err.Error(), "required inputs (environment)") {
		t.Fatalf("githubIssuesPoller explicit required input err = %v", err)
	}
	if srv, err := New(explicitCfg, intake.Store, loaded, "v1", io.Discard); err == nil ||
		!strings.Contains(err.Error(), "github_issues.pipeline") ||
		!strings.Contains(err.Error(), `"deploy"`) ||
		!strings.Contains(err.Error(), "required inputs (environment)") {
		t.Fatalf("New explicit required input: srv=%v err=%v", srv != nil, err)
	}

	// Multiple required inputs are listed in sorted order.
	multiCfg := base
	multiCfg.GitHubIssues.Preset = "multi"
	if _, err := New(multiCfg, intake.Store, loaded, "v1", io.Discard); err == nil ||
		!strings.Contains(err.Error(), "github_issues.pipeline") ||
		!strings.Contains(err.Error(), `"multi"`) ||
		!strings.Contains(err.Error(), "required inputs (environment, target)") {
		t.Fatalf("New multiple required inputs err = %v", err)
	}

	// Fallback server.default_preset with required inputs is rejected by githubIssuesPoller and New.
	fallbackCfg := base
	fallbackCfg.Server.DefaultPreset = "deploy"
	if _, err := githubIssuesPoller(fallbackCfg, loaded, nil, intake, intake.Store, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "github_issues.pipeline") ||
		!strings.Contains(err.Error(), `"deploy"`) ||
		!strings.Contains(err.Error(), "required inputs (environment)") {
		t.Fatalf("githubIssuesPoller fallback required input err = %v", err)
	}
	if srv, err := New(fallbackCfg, intake.Store, loaded, "v1", io.Discard); err == nil ||
		!strings.Contains(err.Error(), "required inputs (environment)") {
		t.Fatalf("New fallback required input: srv=%v err=%v", srv != nil, err)
	}
}

func TestReloadGitHubIssuesRejectsPresetWithRequiredInputs(t *testing.T) {
	t.Setenv(config.GitHubTokenEnv, "ghp_reload_token")
	rf := newReloadFixture(t)

	writeFile(t, filepath.Join(rf.factoryDir, "presets", "optional.yaml"), `description: Optional inputs preset.
inputs:
  notes:
    description: Optional notes
    default: ""
  region:
    description: Target region
    default: us-east-1
steps:
  - name: work
    run: echo optional
`)
	writeFile(t, filepath.Join(rf.factoryDir, "presets", "deploy.yaml"), `description: Deploy preset.
inputs:
  environment:
    description: Target environment
steps:
  - name: deploy
    run: echo deploy
`)

	// 1. Enable github_issues with a preset that only declares optional inputs (including empty-string default).
	writeFile(t, rf.configPath, `server:
  listen: 127.0.0.1:0
  database: .machinist/tickets.db
  factory: factory
  default_preset: default
  run_timeout: 30m

github:
  handle: machinist-bot
  repositories:
    - owner/alpha

github_issues:
  allowed_users: [alice]
  preset: optional
`)
	status, _, errMsg := rf.postReload(t, rf.token)
	if status != http.StatusOK {
		t.Fatalf("enable optional preset reload failed: %d %q", status, errMsg)
	}
	prevPoller := rf.server.state().githubIssues
	prevFactory := rf.server.state().factory
	if prevPoller == nil || prevPoller.Rules.Preset != "optional" {
		t.Fatalf("active poller = %+v, want preset optional", prevPoller)
	}

	// 2. Pointing github_issues.preset to a preset with required inputs is rejected and preserves previous state.
	writeFile(t, rf.configPath, `server:
  listen: 127.0.0.1:0
  database: .machinist/tickets.db
  factory: factory
  default_preset: default
  run_timeout: 30m

github:
  handle: machinist-bot
  repositories:
    - owner/alpha

github_issues:
  allowed_users: [alice]
  preset: deploy
`)
	status, _, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusBadRequest ||
		!strings.Contains(errMsg, "github_issues.pipeline") ||
		!strings.Contains(errMsg, `"deploy"`) ||
		!strings.Contains(errMsg, "required inputs (environment)") {
		t.Fatalf("reload pointing to required-input preset = %d %q", status, errMsg)
	}
	if st := rf.server.state(); st.githubIssues != prevPoller || st.config.GitHubIssues.Preset != "optional" || st.factory != prevFactory {
		t.Fatalf("failed reload altered active state: pollerSame=%v preset=%q factorySame=%v",
			st.githubIssues == prevPoller, st.config.GitHubIssues.Preset, st.factory == prevFactory)
	}

	// 3. Adding a required input to the currently configured github_issues.preset is rejected and preserves previous state.
	writeFile(t, rf.configPath, `server:
  listen: 127.0.0.1:0
  database: .machinist/tickets.db
  factory: factory
  default_preset: default
  run_timeout: 30m

github:
  handle: machinist-bot
  repositories:
    - owner/alpha

github_issues:
  allowed_users: [alice]
  preset: optional
`)
	writeFile(t, filepath.Join(rf.factoryDir, "presets", "optional.yaml"), `description: Optional inputs preset turned required.
inputs:
  notes:
    description: Optional notes
    default: ""
  target:
    description: Required target
steps:
  - name: work
    run: echo optional
`)
	status, _, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusBadRequest ||
		!strings.Contains(errMsg, "github_issues.pipeline") ||
		!strings.Contains(errMsg, `"optional"`) ||
		!strings.Contains(errMsg, "required inputs (target)") {
		t.Fatalf("reload adding required input to active preset = %d %q", status, errMsg)
	}
	if st := rf.server.state(); st.githubIssues != prevPoller || st.config.GitHubIssues.Preset != "optional" || st.factory != prevFactory {
		t.Fatalf("failed reload altered active state: pollerSame=%v preset=%q factorySame=%v",
			st.githubIssues == prevPoller, st.config.GitHubIssues.Preset, st.factory == prevFactory)
	}
	if gotPreset, ok := rf.server.state().factory.Preset("optional"); !ok || len(gotPreset.RequiredInputs()) != 0 {
		t.Fatalf("active factory optional preset mutated: ok=%v required=%v", ok, gotPreset.RequiredInputs())
	}

	// 4. Adding a required input to fallback server.default_preset is rejected and preserves previous state.
	writeFile(t, filepath.Join(rf.factoryDir, "presets", "optional.yaml"), `description: Optional inputs preset.
inputs:
  notes:
    default: ""
steps:
  - name: work
    run: echo optional
`)
	writeFile(t, rf.configPath, `server:
  listen: 127.0.0.1:0
  database: .machinist/tickets.db
  factory: factory
  default_preset: default
  run_timeout: 30m

github:
  handle: machinist-bot
  repositories:
    - owner/alpha

github_issues:
  allowed_users: [alice]
`)
	status, _, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusOK {
		t.Fatalf("switch to fallback default_preset failed: %d %q", status, errMsg)
	}
	fallbackPoller := rf.server.state().githubIssues
	fallbackFactory := rf.server.state().factory
	if fallbackPoller == nil || fallbackPoller.Rules.Preset != "default" {
		t.Fatalf("fallback poller = %+v, want preset default", fallbackPoller)
	}

	writeFile(t, filepath.Join(rf.factoryDir, "presets", "default.yaml"), `description: Default preset with required input.
inputs:
  env:
    description: Required env
steps:
  - name: work
    run: echo default
`)
	status, _, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusBadRequest || !strings.Contains(errMsg, "required inputs (env)") {
		t.Fatalf("reload adding required input to fallback default_preset = %d %q", status, errMsg)
	}
	if st := rf.server.state(); st.githubIssues != fallbackPoller || st.factory != fallbackFactory {
		t.Fatalf("failed fallback reload altered active state")
	}
}

type recordingTracker struct {
	name        string
	assignments []sources.Assignment
	comments    map[string][]string
}

func (r *recordingTracker) Name() string { return r.name }
func (r *recordingTracker) Assignments(_ context.Context, since time.Time) ([]sources.Assignment, error) {
	var out []sources.Assignment
	for _, a := range r.assignments {
		if a.UpdatedAt.After(since) {
			out = append(out, a)
		}
	}
	return out, nil
}
func (r *recordingTracker) Start(context.Context, string) error { return nil }
func (r *recordingTracker) Replies(context.Context, time.Time, time.Time) ([]sources.Reply, error) {
	return nil, nil
}
func (r *recordingTracker) Return(context.Context, string, string) error { return nil }
func (r *recordingTracker) Comment(_ context.Context, issue, body string) error {
	if r.comments == nil {
		r.comments = map[string][]string{}
	}
	r.comments[issue] = append(r.comments[issue], body)
	return nil
}
func (r *recordingTracker) Fail(context.Context, string, string) error { return nil }
func (r *recordingTracker) Finish(context.Context, string) error       { return nil }
func (r *recordingTracker) States(context.Context, []string) (map[string]sources.IssueState, error) {
	return map[string]sources.IssueState{}, nil
}

func TestReloadFactoryPipelinesUpdatesTrackerLabelRoutingLive(t *testing.T) {
	t.Setenv(config.GitHubTokenEnv, "ghp_reload_token")
	rf := newReloadFixture(t)

	// Enable github_issues in config.yaml (with only default pipeline in factory).
	writeFile(t, rf.configPath, `server:
  listen: 127.0.0.1:0
  database: .machinist/tickets.db
  factory: factory
  default_preset: default
  run_timeout: 30m

github:
  handle: machinist-bot
  repositories:
    - owner/alpha

github_issues:
  allowed_users: [alice]
`)
	if status, _, errMsg := rf.postReload(t, rf.token); status != http.StatusOK {
		t.Fatalf("enable reload failed: %d %q", status, errMsg)
	}
	poller := rf.server.state().githubIssues
	if poller == nil {
		t.Fatal("expected active githubIssues poller")
	}

	// Swap only the tracker implementation so we can drive Poll directly against the live poller.
	tracker := &recordingTracker{name: "github"}
	poller.Tracker = tracker
	if err := poller.Poll(t.Context()); err != nil {
		t.Fatalf("initial poll: %v", err)
	}

	// 1. Before adding spec-and-build to factory, an issue carrying pipeline:spec-and-build is rejected.
	t1 := time.Now().UTC().Add(time.Minute)
	tracker.assignments = []sources.Assignment{{
		Key:        "github:owner/alpha#1",
		Issue:      "owner/alpha#1",
		Identifier: "owner/alpha#1",
		Title:      "Build feature",
		URL:        "https://github.com/owner/alpha/issues/1",
		Repo:       "owner/alpha",
		Labels:     []string{"machinist", "pipeline:spec-and-build"},
		Actor:      "alice",
		GivenAt:    t1,
		UpdatedAt:  t1,
	}}
	if err := poller.Poll(t.Context()); err != nil {
		t.Fatalf("poll before reload: %v", err)
	}
	listed, err := rf.server.store.ListTickets(t.Context(), tickets.TicketFilter{})
	if err != nil || len(listed) != 0 {
		t.Fatalf("tickets before reload = (%+v, %v), want 0", listed, err)
	}
	if comments := tracker.comments["owner/alpha#1"]; len(comments) != 1 || !strings.Contains(comments[0], `pipeline "spec-and-build" does not exist`) {
		t.Fatalf("comments before reload = %q", comments)
	}

	// 2. Add spec-and-build.yaml to the factory and run live reload (without changing config.yaml).
	writeFile(t, filepath.Join(rf.factoryDir, "presets", "spec-and-build.yaml"), `description: Spec and build pipeline.
steps:
  - name: work
    run: echo spec-and-build
`)
	if status, _, errMsg := rf.postReload(t, rf.token); status != http.StatusOK {
		t.Fatalf("factory reload failed: %d %q", status, errMsg)
	}
	// Poller pointer stays the same because github_issues config did not change,
	// yet its live Intake lookup must immediately see spec-and-build.
	if got := rf.server.state().githubIssues; got != poller {
		t.Fatal("expected same poller instance when only factory pipelines changed")
	}

	t2 := t1.Add(time.Minute)
	tracker.assignments[0].UpdatedAt = t2
	if err := poller.Poll(t.Context()); err != nil {
		t.Fatalf("poll after adding pipeline: %v", err)
	}
	listed, err = rf.server.store.ListTickets(t.Context(), tickets.TicketFilter{})
	if err != nil || len(listed) != 1 || listed[0].Agent != "spec-and-build" {
		t.Fatalf("tickets after adding pipeline = (%+v, %v), want 1 with spec-and-build", listed, err)
	}

	// 3. Reload spec-and-build to declare a required input -> new issue carrying pipeline:spec-and-build is rejected.
	writeFile(t, filepath.Join(rf.factoryDir, "presets", "spec-and-build.yaml"), `description: Spec and build requiring input.
inputs:
  environment:
    description: Target environment
steps:
  - name: work
    run: echo spec-and-build
`)
	if status, _, errMsg := rf.postReload(t, rf.token); status != http.StatusOK {
		t.Fatalf("required-input reload failed: %d %q", status, errMsg)
	}

	t3 := t2.Add(time.Minute)
	tracker.assignments = append(tracker.assignments, sources.Assignment{
		Key:        "github:owner/alpha#2",
		Issue:      "owner/alpha#2",
		Identifier: "owner/alpha#2",
		Title:      "Second feature",
		URL:        "https://github.com/owner/alpha/issues/2",
		Repo:       "owner/alpha",
		Labels:     []string{"machinist", "pipeline:spec-and-build"},
		Actor:      "alice",
		GivenAt:    t3,
		UpdatedAt:  t3,
	})
	if err := poller.Poll(t.Context()); err != nil {
		t.Fatalf("poll after requiring input: %v", err)
	}
	listed, err = rf.server.store.ListTickets(t.Context(), tickets.TicketFilter{})
	if err != nil || len(listed) != 1 {
		t.Fatalf("tickets after requiring input = (%+v, %v), want still 1", listed, err)
	}
	if comments := tracker.comments["owner/alpha#2"]; len(comments) != 1 || !strings.Contains(comments[0], `required inputs (environment)`) {
		t.Fatalf("comments after requiring input = %q", comments)
	}
}
