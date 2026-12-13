package controlplane

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/sources"
	"github.com/owainlewis/machinist/internal/tickets"
)

func decodeAs[T any](t *testing.T, status int, want int, body []byte) T {
	t.Helper()
	if status != want {
		t.Fatalf("status = %d, want %d: %s", status, want, body)
	}
	var value T
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return value
}

func (f *fixture) get(t *testing.T, path string) (int, []byte) {
	t.Helper()
	response, body := f.call(t, http.MethodGet, path, f.token, nil)
	return response.StatusCode, body
}

func TestGitHubSettingsWarnAboutUnprotectedBranchesAndAdminRights(t *testing.T) {
	f := newFixture(t)
	f.connect(t)
	status, body := f.get(t, "/api/v1/settings/github")
	settings := decodeAs[GitHubSettings](t, status, http.StatusOK, body)
	if settings.Handle != "machinist-bot" || settings.App != nil || !settings.AutoMerge || len(settings.Repositories) != 1 {
		t.Fatalf("settings = %+v", settings)
	}
	if repo := settings.Repositories[0]; repo.Repo != "owner/repo" || repo.DefaultBranch != "main" || !repo.Protected || len(repo.Warnings) != 0 {
		t.Fatalf("repository = %+v", repo)
	}

	f.github.SetAccess(false, true)
	status, body = f.get(t, "/api/v1/settings/github?refresh=1")
	settings = decodeAs[GitHubSettings](t, status, http.StatusOK, body)
	warnings := settings.Repositories[0].Warnings
	if len(warnings) != 2 || !strings.Contains(warnings[0], "auto-merge is on") || !strings.Contains(warnings[1], "admin") {
		t.Fatalf("warnings = %q", warnings)
	}

	off := false
	f.server.config.GitHub.AutoMerge = &off
	status, body = f.get(t, "/api/v1/settings/github")
	settings = decodeAs[GitHubSettings](t, status, http.StatusOK, body)
	if settings.AutoMerge || strings.Contains(settings.Repositories[0].Warnings[0], "auto-merge") || !strings.Contains(settings.Repositories[0].Warnings[0], "no branch protection") {
		t.Fatalf("settings = %+v", settings)
	}

	f.github.Fail("gh: Bad credentials (HTTP 401)")
	status, body = f.get(t, "/api/v1/settings/github?refresh=1")
	settings = decodeAs[GitHubSettings](t, status, http.StatusOK, body)
	if !strings.Contains(settings.Repositories[0].Problem, "could not read") {
		t.Fatalf("repository = %+v", settings.Repositories[0])
	}
}

func TestGitHubSettingsShowTheAppButNotItsKey(t *testing.T) {
	f := newFixture(t)
	f.connect(t)
	f.server.config.GitHub.App = &config.GitHubApp{ID: 42, PrivateKeyFile: "/secret/app-key.pem"}
	f.server.app = fakeApp{}
	status, body := f.get(t, "/api/v1/settings/github")
	settings := decodeAs[GitHubSettings](t, status, http.StatusOK, body)
	if settings.App == nil || settings.App.ID != 42 || settings.App.Name != "machinistagent[bot]" || settings.App.InstallURL == "" {
		t.Fatalf("app = %+v", settings.App)
	}
	// The app is not installed on owner/repo, so GitHub is not asked about it.
	if repo := settings.Repositories[0]; !strings.Contains(repo.Problem, "not installed") || repo.DefaultBranch != "" {
		t.Fatalf("repository = %+v", repo)
	}
	if strings.Contains(string(body), "app-key") || strings.Contains(string(body), "secret") {
		t.Fatalf("the key file leaked: %s", body)
	}
	f.server.app = fakeApp{broken: true}
	status, body = f.get(t, "/api/v1/settings/github?refresh=1")
	if settings := decodeAs[GitHubSettings](t, status, http.StatusOK, body); !strings.Contains(settings.App.Error, "bad JWT") {
		t.Fatalf("app = %+v", settings.App)
	}
}

func TestGitHubSettingsChecksInstallationsInParallel(t *testing.T) {
	f := newFixture(t)
	repos := []string{"owner/one", "owner/two", "owner/three"}
	f.server.intake.Repositories = repos
	app := newCountingApp(repos...)
	hook, allConcurrent := parallelBarrier(len(repos), 2*time.Second)
	app.onInstalled = hook
	f.server.app = app

	status, body := f.get(t, "/api/v1/settings/github")
	settings := decodeAs[GitHubSettings](t, status, http.StatusOK, body)
	if !allConcurrent() {
		t.Fatal("app.Installed was not called concurrently across projects")
	}
	if len(settings.Repositories) != 3 {
		t.Fatalf("repositories = %+v", settings.Repositories)
	}
	for index, want := range repos {
		if got := settings.Repositories[index]; got.Repo != want || got.DefaultBranch != "main" || !got.Protected || got.Problem != "" {
			t.Fatalf("repo %d = %+v, want %s", index, got, want)
		}
	}
}

func TestGitHubSettingsCachesLookupsUntilTTLAndInvalidatesOnProjectChanges(t *testing.T) {
	f := newFixture(t)
	clock := newTestClock()
	f.server.now = clock.Now
	app := newCountingApp("owner/repo")
	f.server.app = app

	if status, _ := f.setup(t, http.MethodPost, "/api/v1/projects", map[string]string{"repo": "owner/repo"}); status != http.StatusOK {
		t.Fatalf("add project status = %d", status)
	}

	// First visit populates identity, installed, and repository access caches.
	status, body := f.get(t, "/api/v1/settings/github")
	settings := decodeAs[GitHubSettings](t, status, http.StatusOK, body)
	if len(settings.Repositories) != 1 || !settings.Repositories[0].Protected || settings.Repositories[0].Admin {
		t.Fatalf("settings = %+v", settings)
	}
	ghCallsAfterFirst := len(f.github.Calls())
	if ghCallsAfterFirst == 0 {
		t.Fatal("expected initial RepositoryAccess gh calls")
	}
	idCalls, repoCalls := app.counts()
	if idCalls != 1 || repoCalls["owner/repo"] != 1 {
		t.Fatalf("after first settings call: id=%d repos=%v", idCalls, repoCalls)
	}

	// Within TTL: repeated visits reuse cached identity, installed, and branch protection.
	f.github.SetAccess(false, true)
	clock.Advance(githubCacheTTL / 2)
	status, body = f.get(t, "/api/v1/settings/github")
	settings = decodeAs[GitHubSettings](t, status, http.StatusOK, body)
	if !settings.Repositories[0].Protected || settings.Repositories[0].Admin {
		t.Fatalf("expected cached access within TTL, got %+v", settings.Repositories[0])
	}
	if len(f.github.Calls()) != ghCallsAfterFirst {
		t.Fatalf("gh calls grew from %d to %d within TTL", ghCallsAfterFirst, len(f.github.Calls()))
	}
	idCalls, repoCalls = app.counts()
	if idCalls != 1 || repoCalls["owner/repo"] != 1 {
		t.Fatalf("within TTL: id=%d repos=%v", idCalls, repoCalls)
	}

	// ?refresh=1 bypasses the cache and updates cached values.
	status, body = f.get(t, "/api/v1/settings/github?refresh=1")
	settings = decodeAs[GitHubSettings](t, status, http.StatusOK, body)
	if settings.Repositories[0].Protected || !settings.Repositories[0].Admin {
		t.Fatalf("expected refreshed access, got %+v", settings.Repositories[0])
	}
	ghCallsAfterRefresh := len(f.github.Calls())
	if ghCallsAfterRefresh <= ghCallsAfterFirst {
		t.Fatalf("expected fresh gh calls on refresh: %d <= %d", ghCallsAfterRefresh, ghCallsAfterFirst)
	}
	idCalls, repoCalls = app.counts()
	if idCalls != 2 || repoCalls["owner/repo"] != 2 {
		t.Fatalf("after refresh: id=%d repos=%v", idCalls, repoCalls)
	}

	// Advancing past TTL expires the cache and fetches fresh branch protection.
	f.github.SetAccess(true, false)
	clock.Advance(githubCacheTTL)
	status, body = f.get(t, "/api/v1/settings/github")
	settings = decodeAs[GitHubSettings](t, status, http.StatusOK, body)
	if !settings.Repositories[0].Protected || settings.Repositories[0].Admin {
		t.Fatalf("expected fresh access after TTL expiry, got %+v", settings.Repositories[0])
	}
	idCalls, repoCalls = app.counts()
	if idCalls != 3 || repoCalls["owner/repo"] != 3 {
		t.Fatalf("after TTL expiry: id=%d repos=%v", idCalls, repoCalls)
	}

	// Transient RepositoryAccess errors are not cached and evict stale entries.
	f.github.Fail("gh: temporary 502")
	status, body = f.get(t, "/api/v1/settings/github?refresh=1")
	settings = decodeAs[GitHubSettings](t, status, http.StatusOK, body)
	if !strings.Contains(settings.Repositories[0].Problem, "could not read") {
		t.Fatalf("expected failure on refresh: %+v", settings.Repositories[0])
	}
	f.github.Recover()
	f.github.SetAccess(false, false)
	status, body = f.get(t, "/api/v1/settings/github")
	settings = decodeAs[GitHubSettings](t, status, http.StatusOK, body)
	if settings.Repositories[0].Problem != "" || settings.Repositories[0].Protected {
		t.Fatalf("expected immediate recovery without waiting for TTL: %+v", settings.Repositories[0])
	}

	// Removing and re-adding the project invalidates its cached entries immediately.
	if status, _ := f.setup(t, http.MethodDelete, "/api/v1/projects/owner/repo", nil); status != http.StatusOK {
		t.Fatalf("remove project status = %d", status)
	}
	if ok, _ := f.server.githubCache.getInstalled("owner/repo", clock.Now()); ok {
		t.Fatal("expected removeProject to invalidate installed cache immediately")
	}
	if _, ok, _ := f.server.githubCache.getAccess("owner/repo", clock.Now()); ok {
		t.Fatal("expected removeProject to invalidate access cache immediately")
	}
	f.github.SetAccess(true, false)
	if status, _ := f.setup(t, http.MethodPost, "/api/v1/projects", map[string]string{"repo": "owner/repo"}); status != http.StatusOK {
		t.Fatalf("re-add project status = %d", status)
	}
	status, body = f.get(t, "/api/v1/settings/github")
	settings = decodeAs[GitHubSettings](t, status, http.StatusOK, body)
	if len(settings.Repositories) != 1 || !settings.Repositories[0].Protected {
		t.Fatalf("expected fresh access after remove+add invalidation, got %+v", settings.Repositories)
	}
}

func TestGitHubSettingsIncludeGitHubIssuesStatusWithoutLeakingToken(t *testing.T) {
	f := newFixture(t)
	f.connect(t)
	status, body := f.get(t, "/api/v1/settings/github")
	off := decodeAs[GitHubSettings](t, status, http.StatusOK, body)
	if off.GitHubIssues.Enabled || off.GitHubIssues.AllowedUsers == nil || off.GitHubIssues.Repositories == nil || !strings.HasSuffix(off.GitHubIssues.Docs, "github-issues.md#set-it-up") {
		t.Fatalf("github_issues off = %+v", off.GitHubIssues)
	}

	// Enabled with inherited github.repositories and default label/preset/poll/limit.
	f.server.config.GitHub.Repositories = []string{"owner/repo", "owner/docs"}
	f.server.config.GitHubIssues = config.GitHubIssues{
		AllowedUsers: []string{"alice", "bob"},
		Token:        "ghp_super_secret_token",
	}
	f.server.githubIssues = &sources.Poller{}
	status, body = f.get(t, "/api/v1/settings/github")
	on := decodeAs[GitHubSettings](t, status, http.StatusOK, body)
	got := on.GitHubIssues
	if !got.Enabled || got.Label != "machinist" || got.InProgressLabel != "" || !slices.Equal(got.AllowedUsers, []string{"alice", "bob"}) || !slices.Equal(got.Repositories, []string{"owner/repo", "owner/docs"}) || got.Preset != "default" || got.PollSeconds != 60 || got.MaxJobsPerHour != 10 {
		t.Fatalf("github_issues on (defaults) = %+v", got)
	}
	if strings.Contains(string(body), "ghp_super_secret_token") {
		t.Fatalf("GitHub Issues token leaked: %s", body)
	}

	// Enabled with explicit repository subset and custom settings.
	f.server.config.GitHubIssues = config.GitHubIssues{
		Label:           "agent-work",
		InProgressLabel: "in-progress",
		AllowedUsers:    []string{"alice"},
		Repositories:    []string{"owner/repo"},
		Preset:          "quick",
		PollSeconds:     30,
		MaxJobsPerHour:  5,
		Token:           "ghp_another_secret",
	}
	status, body = f.get(t, "/api/v1/settings/github")
	custom := decodeAs[GitHubSettings](t, status, http.StatusOK, body).GitHubIssues
	if !custom.Enabled || custom.Label != "agent-work" || custom.InProgressLabel != "in-progress" || !slices.Equal(custom.AllowedUsers, []string{"alice"}) || !slices.Equal(custom.Repositories, []string{"owner/repo"}) || custom.Preset != "quick" || custom.PollSeconds != 30 || custom.MaxJobsPerHour != 5 {
		t.Fatalf("github_issues on (custom) = %+v", custom)
	}
	if strings.Contains(string(body), "ghp_another_secret") {
		t.Fatalf("GitHub Issues token leaked: %s", body)
	}
}

func TestLinearSettingsSayHowToTurnItOnAndNeverShowTheToken(t *testing.T) {
	f := newFixture(t)
	status, body := f.get(t, "/api/v1/settings/linear")
	off := decodeAs[LinearSettings](t, status, http.StatusOK, body)
	if off.Enabled || !slices.Equal(off.CredentialEnv, []string{"LINEAR_CLIENT_ID", "LINEAR_CLIENT_SECRET"}) || !strings.HasSuffix(off.Docs, "linear.md#set-it-up") || off.Projects == nil || off.Teams == nil || off.AllowedUsers == nil {
		t.Fatalf("settings = %+v", off)
	}

	f.server.config.Linear = config.Linear{
		AppUserID:      "app-user",
		AllowedUsers:   []string{"alice-id", "bob-id"},
		Projects:       map[string]string{"Web App": "owner/web", "Machinist": "owner/repo"},
		Teams:          map[string]string{"WEB": "owner/web", "ENG": "owner/repo"},
		Poll:           90 * time.Second,
		MaxJobsPerHour: 20,
		Token:          "lin_api_secret_value",
	}
	f.server.linear = &sources.Poller{}
	status, body = f.get(t, "/api/v1/settings/linear")
	on := decodeAs[LinearSettings](t, status, http.StatusOK, body)
	wantProjects := []LinearProject{{Project: "Machinist", Repo: "owner/repo"}, {Project: "Web App", Repo: "owner/web"}}
	wantTeams := []LinearTeam{{Team: "ENG", Repo: "owner/repo"}, {Team: "WEB", Repo: "owner/web"}}
	if !on.Enabled || on.AppUserID != "app-user" || !slices.Equal(on.AllowedUsers, []string{"alice-id", "bob-id"}) || !slices.Equal(on.Projects, wantProjects) || !slices.Equal(on.Teams, wantTeams) || on.PollSeconds != 90 || on.Preset != "default" || on.MaxJobsPerHour != 20 {
		t.Fatalf("settings = %+v", on)
	}
	if on.Renews || !slices.Equal(on.CredentialEnv, []string{"LINEAR_API_TOKEN"}) {
		t.Fatalf("a fixed token: settings = %+v", on)
	}
	if strings.Contains(string(body), "lin_api_secret_value") {
		t.Fatalf("the Linear token leaked: %s", body)
	}

	// Project-only mappings return projects with an empty teams slice.
	f.server.config.Linear.Teams = nil
	status, body = f.get(t, "/api/v1/settings/linear")
	projectsOnly := decodeAs[LinearSettings](t, status, http.StatusOK, body)
	if !projectsOnly.Enabled || !slices.Equal(projectsOnly.Projects, wantProjects) || projectsOnly.Teams == nil || len(projectsOnly.Teams) != 0 {
		t.Fatalf("project-only settings = %+v", projectsOnly)
	}

	f.server.config.Linear.Token = ""
	f.server.config.Linear.ClientID = "client-id-value"
	f.server.config.Linear.ClientSecret = "client-secret-value"
	status, body = f.get(t, "/api/v1/settings/linear")
	renewing := decodeAs[LinearSettings](t, status, http.StatusOK, body)
	if !renewing.Renews || !slices.Equal(renewing.CredentialEnv, []string{"LINEAR_CLIENT_ID", "LINEAR_CLIENT_SECRET"}) {
		t.Fatalf("client credentials: settings = %+v", renewing)
	}
	if strings.Contains(string(body), "client-secret-value") || strings.Contains(string(body), "client-id-value") {
		t.Fatalf("the Linear credentials leaked: %s", body)
	}
}

func TestTokensListWithoutSecretsAndRevokeFromTheWebApp(t *testing.T) {
	f := newFixture(t)
	runnerToken, err := f.store.CreateToken(t.Context(), "vm-runner", tickets.RoleRunner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CreateToken(t.Context(), "alice", tickets.RoleOperator); err != nil {
		t.Fatal(err)
	}
	type list struct {
		Tokens []TokenView `json:"tokens"`
	}
	status, body := f.get(t, "/api/v1/tokens")
	found := decodeAs[list](t, status, http.StatusOK, body)
	if len(found.Tokens) != 3 {
		t.Fatalf("tokens = %+v", found.Tokens)
	}
	me, vm, alice := found.Tokens[0], found.Tokens[1], found.Tokens[2]
	if me.Name != "runner-1" || me.Role != "all" || !me.Current || me.LastUsedAt == nil || me.Prefix != f.token[:len(tickets.TokenPrefix)+4] || vm.Role != "runner" || vm.Current || vm.LastUsedAt != nil || vm.Prefix != runnerToken[:len(tickets.TokenPrefix)+4] || alice.Role != "operator" || me.CreatedAt.IsZero() {
		t.Fatalf("tokens = %+v", found.Tokens)
	}
	if strings.Contains(string(body), f.token) || strings.Contains(string(body), runnerToken) || strings.Contains(string(body), "hash") {
		t.Fatalf("a token leaked: %s", body)
	}

	// A runner's token cannot list, create, regenerate or revoke tokens.
	if response, _ := f.call(t, http.MethodGet, "/api/v1/tokens", runnerToken, nil); response.StatusCode != http.StatusForbidden {
		t.Fatalf("a runner listed tokens: %d", response.StatusCode)
	}
	if response, _ := f.call(t, http.MethodPost, "/api/v1/tokens", runnerToken, map[string]string{"name": "rogue", "role": "operator"}); response.StatusCode != http.StatusForbidden {
		t.Fatalf("a runner created a token: %d", response.StatusCode)
	}
	if response, _ := f.call(t, http.MethodPost, "/api/v1/tokens/alice/regenerate", runnerToken, nil); response.StatusCode != http.StatusForbidden {
		t.Fatalf("a runner regenerated a token: %d", response.StatusCode)
	}
	if response, _ := f.call(t, http.MethodDelete, "/api/v1/tokens/alice", runnerToken, nil); response.StatusCode != http.StatusForbidden {
		t.Fatalf("a runner revoked a token: %d", response.StatusCode)
	}

	response, body := f.call(t, http.MethodDelete, "/api/v1/tokens/vm-runner", f.token, nil)
	found = decodeAs[list](t, response.StatusCode, http.StatusOK, body)
	if found.Tokens[1].RevokedAt == nil {
		t.Fatalf("tokens = %+v", found.Tokens)
	}
	if response, _ := f.call(t, http.MethodGet, "/api/v1/runners", runnerToken, nil); response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a revoked token still works: %d", response.StatusCode)
	}
	if response, _ := f.call(t, http.MethodDelete, "/api/v1/tokens/vm-runner", f.token, nil); response.StatusCode != http.StatusNotFound {
		t.Fatalf("revoking twice: %d", response.StatusCode)
	}

	// Revoking your own token ends your sign-in.
	response, _ = f.call(t, http.MethodDelete, "/api/v1/tokens/runner-1", f.token, nil)
	if response.StatusCode != http.StatusNoContent || !slices.ContainsFunc(response.Cookies(), func(cookie *http.Cookie) bool { return cookie.Name == sessionCookie && cookie.MaxAge < 0 }) {
		t.Fatalf("status = %d, cookies = %v", response.StatusCode, response.Cookies())
	}
	if response, _ := f.call(t, http.MethodGet, "/api/v1/tokens", f.token, nil); response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a revoked token still works: %d", response.StatusCode)
	}
}

func TestAgentsListTheirFrontMatterPromptAndUses(t *testing.T) {
	f := newFixture(t)
	loaded := &factory.Factory{
		Presets: map[string]factory.Preset{
			"default": {Name: "default", Steps: []runner.Step{{Name: "implement", Run: "machinist agent implement"}, {Name: "review", Run: "machinist agent review"}}},
			"quick":   {Name: "quick", Harness: "agy", Model: "gemini-4-neon-high", Steps: []runner.Step{{Name: "implement", Run: "machinist agent implement", Harness: "agy", Model: "gemini-4-neon-high"}}},
		},
		Agents: map[string]harness.Agent{
			"implement": {Name: "implement", Harness: "claude", Model: "opus", Prompt: "Implement the request."},
			"review":    {Name: "review", Harness: "codex", Program: "/opt/codex", Prompt: "Review the diff."},
			"unused":    {Name: "unused", Harness: "pi", Prompt: "Unused instructions."},
		},
	}
	f.server.factory, f.server.presets = loaded, presetViews(loaded)
	type list struct {
		Agents []AgentView `json:"agents"`
	}
	status, body := f.get(t, "/api/v1/agents")
	found := decodeAs[list](t, status, http.StatusOK, body)
	want := []AgentView{
		{
			Name: "implement", Harness: "claude", Model: "opus", Prompt: "Implement the request.",
			Pipelines: []string{"default", "quick"},
			Presets:   []string{"default", "quick"},
			Uses: []AgentUse{
				{Pipeline: "default", Preset: "default", Step: "implement", Harness: "claude", Model: "opus"},
				{Pipeline: "quick", Preset: "quick", Step: "implement", Harness: "agy", Model: "gemini-4-neon-high"},
			},
		},
		{
			Name: "review", Harness: "codex", Command: "/opt/codex", Prompt: "Review the diff.",
			Pipelines: []string{"default"},
			Presets:   []string{"default"},
			Uses:      []AgentUse{{Pipeline: "default", Preset: "default", Step: "review", Harness: "codex"}},
		},
		{
			Name: "unused", Harness: "pi", Prompt: "Unused instructions.",
			Pipelines: []string{},
			Presets:   []string{},
			Uses:      []AgentUse{},
		},
	}
	if len(found.Agents) != len(want) {
		t.Fatalf("agents = %+v", found.Agents)
	}
	for index := range want {
		got := found.Agents[index]
		if got.Name != want[index].Name || got.Harness != want[index].Harness || got.Model != want[index].Model || got.Command != want[index].Command || got.Prompt != want[index].Prompt || !slices.Equal(got.Pipelines, want[index].Pipelines) || !slices.Equal(got.Presets, want[index].Presets) || !slices.Equal(got.Uses, want[index].Uses) {
			t.Fatalf("agent %d = %+v, want %+v", index, got, want[index])
		}
	}
}

func TestCreateAndRegenerateTokensFromTheWebApp(t *testing.T) {
	f := newFixture(t)

	// Invalid requests are rejected.
	for _, body := range []map[string]string{
		{"name": "   ", "role": "operator"},
		{"name": "bad/name", "role": "operator"},
		{"name": "bob", "role": ""},
		{"name": "bob", "role": "admin"},
		{"name": "bob", "role": "operator", "scope": "admin"},
		{"name": "bob", "role": "runner", "scope": "read"},
	} {
		if response, data := f.call(t, http.MethodPost, "/api/v1/tokens", f.token, body); response.StatusCode != http.StatusBadRequest {
			t.Fatalf("create %+v: status = %d: %s", body, response.StatusCode, data)
		}
	}

	// Creating a person token returns it once, with a prefix, and it works immediately.
	response, body := f.call(t, http.MethodPost, "/api/v1/tokens", f.token, map[string]string{"name": "bob", "role": "operator"})
	created := decodeAs[CreatedToken](t, response.StatusCode, http.StatusCreated, body)
	if response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", response.Header.Get("Cache-Control"))
	}
	if !strings.HasPrefix(created.Token, tickets.TokenPrefix) || created.Name != "bob" || created.Role != "operator" || created.Prefix != created.Token[:len(tickets.TokenPrefix)+4] {
		t.Fatalf("created = %+v", created)
	}
	if len(created.Tokens) != 2 {
		t.Fatalf("tokens = %+v", created.Tokens)
	}
	if check, _ := f.call(t, http.MethodGet, "/api/v1/tokens", created.Token, nil); check.StatusCode != http.StatusOK {
		t.Fatalf("created token did not authenticate: %d", check.StatusCode)
	}
	// Duplicate active name is 409 Conflict.
	if dup, _ := f.call(t, http.MethodPost, "/api/v1/tokens", f.token, map[string]string{"name": "bob", "role": "runner"}); dup.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate status = %d", dup.StatusCode)
	}

	// Listing never returns the plaintext token again.
	status, listBody := f.get(t, "/api/v1/tokens")
	if status != http.StatusOK || strings.Contains(string(listBody), created.Token) || !strings.Contains(string(listBody), created.Prefix) {
		t.Fatalf("list = %d: %s", status, listBody)
	}

	// Creating a runner token gives it the runner role.
	response, body = f.call(t, http.MethodPost, "/api/v1/tokens", f.token, map[string]string{"name": "mac-mini", "role": "runner"})
	runnerCreated := decodeAs[CreatedToken](t, response.StatusCode, http.StatusCreated, body)
	if runnerCreated.Role != "runner" || !strings.HasPrefix(runnerCreated.Token, tickets.TokenPrefix) {
		t.Fatalf("runnerCreated = %+v", runnerCreated)
	}

	// Regenerating revokes the old token and returns a new one with the same name and role.
	response, body = f.call(t, http.MethodPost, "/api/v1/tokens/mac-mini/regenerate", f.token, nil)
	regenerated := decodeAs[CreatedToken](t, response.StatusCode, http.StatusOK, body)
	if response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", response.Header.Get("Cache-Control"))
	}
	if regenerated.Token == runnerCreated.Token || !strings.HasPrefix(regenerated.Token, tickets.TokenPrefix) || regenerated.Name != "mac-mini" || regenerated.Role != "runner" || regenerated.Prefix != regenerated.Token[:len(tickets.TokenPrefix)+4] {
		t.Fatalf("regenerated = %+v", regenerated)
	}
	if oldResp, _ := f.call(t, http.MethodPost, "/api/v1/runners/poll", runnerCreated.Token, struct{}{}); oldResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old runner token still works: %d", oldResp.StatusCode)
	}
	if newResp, _ := f.call(t, http.MethodPost, "/api/v1/runners/poll", regenerated.Token, struct{}{}); newResp.StatusCode != http.StatusNoContent {
		t.Fatalf("new runner token failed: %d", newResp.StatusCode)
	}
	if missing, _ := f.call(t, http.MethodPost, "/api/v1/tokens/missing/regenerate", f.token, nil); missing.StatusCode != http.StatusNotFound {
		t.Fatalf("missing regenerate status = %d", missing.StatusCode)
	}

	// Regenerating your own token via session cookie rotates the DB session cookie so the browser stays signed in.
	initialCookie := f.signInCookie(t, created.Token)
	req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/v1/tokens/bob/regenerate", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(initialCookie)
	cookieResp, err := f.http.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer cookieResp.Body.Close()
	var selfRegen CreatedToken
	if err := json.NewDecoder(cookieResp.Body).Decode(&selfRegen); err != nil {
		t.Fatal(err)
	}
	if cookieResp.StatusCode != http.StatusOK || selfRegen.Token == created.Token {
		t.Fatalf("self regen = %d, %+v", cookieResp.StatusCode, selfRegen)
	}
	cookie := findCookie(cookieResp)
	if cookie == nil || !strings.HasPrefix(cookie.Value, tickets.SessionPrefix) || cookie.Value == initialCookie.Value || cookie.Value == selfRegen.Token {
		t.Fatalf("rotated cookie = %+v, want fresh opaque session secret", cookie)
	}
	if got := f.withCookie(t, http.MethodGet, "/api/v1/tokens", cookie.Value); got.StatusCode != http.StatusOK {
		t.Fatalf("rotated cookie did not work: %d", got.StatusCode)
	}
	if got := f.withCookie(t, http.MethodGet, "/api/v1/tokens", initialCookie.Value); got.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old session cookie still worked: %d", got.StatusCode)
	}
}

func TestCreateAndRegenerateScopedBotTokensFromTheWebApp(t *testing.T) {
	f := newFixture(t)
	f.connect(t)

	// Create a run-scoped bot token.
	resp, body := f.call(t, http.MethodPost, "/api/v1/tokens", f.token, map[string]string{
		"name":  "grokbot",
		"role":  "operator",
		"scope": "run",
	})
	runCreated := decodeAs[CreatedToken](t, resp.StatusCode, http.StatusCreated, body)
	if runCreated.Name != "grokbot" || runCreated.Role != "operator" || runCreated.Scope != tickets.ScopeRun || !strings.HasPrefix(runCreated.Token, tickets.TokenPrefix) {
		t.Fatalf("runCreated = %+v", runCreated)
	}

	// Create a read-scoped bot token.
	resp, body = f.call(t, http.MethodPost, "/api/v1/tokens", f.token, map[string]string{
		"name":  "watcher",
		"role":  "operator",
		"scope": "read",
	})
	readCreated := decodeAs[CreatedToken](t, resp.StatusCode, http.StatusCreated, body)
	if readCreated.Name != "watcher" || readCreated.Role != "operator" || readCreated.Scope != tickets.ScopeRead || !strings.HasPrefix(readCreated.Token, tickets.TokenPrefix) {
		t.Fatalf("readCreated = %+v", readCreated)
	}

	// GET /api/v1/tokens includes scope on scoped tokens and omits it on unscoped ones.
	status, listBody := f.get(t, "/api/v1/tokens")
	type tokenList struct {
		Tokens []TokenView `json:"tokens"`
	}
	list := decodeAs[tokenList](t, status, http.StatusOK, listBody)
	byName := map[string]TokenView{}
	for _, token := range list.Tokens {
		byName[token.Name] = token
	}
	if byName["grokbot"].Scope != tickets.ScopeRun || byName["watcher"].Scope != tickets.ScopeRead || byName["runner-1"].Scope != "" {
		t.Fatalf("tokens = %+v", list.Tokens)
	}

	// Scoped tokens cannot access admin token routes, and their MCP scopes are enforced.
	if r, _ := f.call(t, http.MethodGet, "/api/v1/tokens", runCreated.Token, nil); r.StatusCode != http.StatusForbidden {
		t.Fatalf("run token on /api/v1/tokens = %d, want 403", r.StatusCode)
	}
	if r, _ := f.call(t, http.MethodGet, "/api/v1/tokens", readCreated.Token, nil); r.StatusCode != http.StatusForbidden {
		t.Fatalf("read token on /api/v1/tokens = %d, want 403", r.StatusCode)
	}
	if res := f.mcpTool(t, readCreated.Token, "get_stats", nil); res.IsError {
		t.Fatalf("read token get_stats failed: %s", res.Content[0].Text)
	}
	if res := f.mcpTool(t, readCreated.Token, "run_job", map[string]any{"repo": "owner/repo", "prompt": "Denied"}); !res.IsError || !strings.Contains(res.Content[0].Text, "scope") {
		t.Fatalf("read token run_job = %+v, want scope error", res)
	}
	if res := f.mcpTool(t, runCreated.Token, "run_job", map[string]any{"repo": "owner/repo", "prompt": "Allowed"}); res.IsError {
		t.Fatalf("run token run_job failed: %s", res.Content[0].Text)
	}

	// Regenerating preserves scope.
	resp, body = f.call(t, http.MethodPost, "/api/v1/tokens/grokbot/regenerate", f.token, nil)
	regen := decodeAs[CreatedToken](t, resp.StatusCode, http.StatusOK, body)
	if regen.Token == runCreated.Token || regen.Role != "operator" || regen.Scope != tickets.ScopeRun {
		t.Fatalf("regen = %+v", regen)
	}
}

func TestSettingsRoutesNeedASignIn(t *testing.T) {
	f := newFixture(t)
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/settings/github"},
		{http.MethodGet, "/api/v1/settings/linear"},
		{http.MethodGet, "/api/v1/tokens"},
		{http.MethodPost, "/api/v1/tokens"},
		{http.MethodPost, "/api/v1/tokens/runner-1/regenerate"},
		{http.MethodDelete, "/api/v1/tokens/runner-1"},
		{http.MethodGet, "/api/v1/agents"},
		{http.MethodGet, "/api/v1/factory"},
	} {
		if response, _ := f.call(t, route.method, route.path, "", nil); response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s: status = %d", route.method, route.path, response.StatusCode)
		}
	}
}

func TestFactoryEndpointConsolidatedAndDirectoryRoutingParity(t *testing.T) {
	writeFactoryFiles := func(t *testing.T, files map[string]string) string {
		t.Helper()
		dir := t.TempDir()
		for rel, content := range files {
			full := filepath.Join(dir, rel)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}

	shared := map[string]string{
		"agents/implement.md":    "---\nharness: claude\nmodel: sonnet\n---\nImplement the change with tests.\n",
		"agents/review.md":       "---\nharness: codex\n---\nReview the diff carefully.\n",
		"scripts/checkout.sh":    "#!/bin/sh\necho checkout\n",
		"scripts/review.sh":      "#!/bin/sh\nmachinist agent review\n",
		"automations/nightly.md": "---\nschedule: \"0 9 * * *\"\ntimezone: UTC\nrepo: owner/repo\npipeline: default\n---\nRun nightly checks.\n",
	}

	consFiles := map[string]string{
		"factory.yaml": `schema_version: "1"
name: gradientwork
description: Engineering jobs for Gradientwork
pipelines:
  default:
    description: Implement and review changes.
    runs_on: [linux]
    timeout: 45m
    steps:
      - name: checkout
        run: checkout.sh
      - name: implement
        agent: implement
      - name: review
        run: review.sh
  quick:
    description: Quick fix on Codex.
    extends: default
    harness: codex
    model: gpt-5
    timeout: 15m
`,
	}
	dirFiles := map[string]string{
		"pipelines/default.yaml": `description: Implement and review changes.
runs_on: [linux]
timeout: 45m
steps:
  - name: checkout
    run: checkout.sh
  - name: implement
    agent: implement
  - name: review
    run: review.sh
`,
		"presets/quick.yaml": `description: Quick fix on Codex.
extends: default
harness: codex
model: gpt-5
timeout: 15m
`,
	}
	for k, v := range shared {
		consFiles[k] = v
		dirFiles[k] = v
	}

	setupLayout := func(t *testing.T, files map[string]string) (*fixture, string, FactoryView, runner.RunRequest) {
		t.Helper()
		dir := writeFactoryFiles(t, files)
		loaded, err := factory.Load(dir)
		if err != nil {
			t.Fatalf("factory.Load: %v", err)
		}
		f := newFixture(t)
		f.server.factory = loaded
		f.server.presets = presetViews(loaded)
		f.server.engine.Factory = loaded
		f.server.intake.Update("default", []string{"owner/repo"}, loaded.Preset)
		f.server.schedule.SetAutomations(loaded.Automations)

		// Add an app-managed automation linked to quick, plus one shadowed by nightly.md.
		if _, err := f.store.CreateAutomation(t.Context(), tickets.Automation{
			Name:      "triage",
			Repo:      "owner/repo",
			Pipeline:  "quick",
			Preset:    "quick",
			Prompt:    "Triage incoming issues.",
			Schedule:  "0 12 * * 1-5",
			Timezone:  "America/New_York",
			CreatedBy: "alice",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.CreateAutomation(t.Context(), tickets.Automation{
			Name:      "nightly",
			Repo:      "owner/repo",
			Pipeline:  "quick",
			Preset:    "quick",
			Prompt:    "Shadowed DB automation.",
			CreatedBy: "alice",
		}); err != nil {
			t.Fatal(err)
		}

		status, body := f.get(t, "/api/v1/factory")
		view := decodeAs[FactoryView](t, status, http.StatusOK, body)
		if strings.Contains(string(body), dir) {
			t.Fatalf("GET /api/v1/factory leaked host filesystem path %q: %s", dir, body)
		}

		// Start a job on quick and claim it with a matching runner to prove routing agrees with displayed settings.
		resp, jobBody := f.call(t, http.MethodPost, "/machinist/run", f.token, map[string]any{
			"key":      "parity-quick",
			"pipeline": "quick",
			"vars":     map[string]string{"repo": "owner/repo"},
			"prompt":   "Fix a typo",
		})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("run quick = %d %s", resp.StatusCode, jobBody)
		}
		created := decodeJob(t, jobBody)
		if err := f.server.engine.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		runnerTok, err := f.store.CreateToken(t.Context(), "vm-linux", tickets.RoleRunner)
		if err != nil {
			t.Fatal(err)
		}
		// A runner missing label "linux" must not claim quick (which inherits runs_on: [linux]).
		if pollResp, _ := f.call(t, http.MethodPost, "/api/v1/runners/poll", runnerTok, protocol.PollRequest{
			Harnesses: []string{protocol.StepsHarness, "codex"},
			Probed:    true,
			Labels:    []string{"macos"},
		}); pollResp.StatusCode != http.StatusNoContent {
			t.Fatalf("poll with wrong label = %d, want 204", pollResp.StatusCode)
		}
		pollResp, pollBody := f.call(t, http.MethodPost, "/api/v1/runners/poll", runnerTok, protocol.PollRequest{
			Harnesses: []string{protocol.StepsHarness, "codex"},
			Probed:    true,
			Labels:    []string{"linux"},
		})
		if pollResp.StatusCode != http.StatusOK {
			t.Fatalf("poll with matching label = %d %s", pollResp.StatusCode, pollBody)
		}
		var claimed runner.RunRequest
		if err := json.Unmarshal(pollBody, &claimed); err != nil {
			t.Fatal(err)
		}
		if claimed.TicketID != created.ID {
			t.Fatalf("claimed ticket = %s, want %s", claimed.TicketID, created.ID)
		}

		// Verify displayed quick pipeline agrees with claimed RunRequest steps & ticket detail.
		var quickView *presetView
		for i := range view.Pipelines {
			if view.Pipelines[i].Name == "quick" {
				quickView = &view.Pipelines[i]
				break
			}
		}
		if quickView == nil {
			t.Fatalf("quick pipeline missing from FactoryView: %+v", view.Pipelines)
		}
		if !slices.Equal(quickView.RunsOn, []string{"linux"}) || quickView.TimeoutMillis != (15*time.Minute).Milliseconds() {
			t.Fatalf("quickView routing metadata = %+v", quickView)
		}
		if len(quickView.Steps) != len(claimed.Steps) {
			t.Fatalf("quickView steps = %d, claimed steps = %d", len(quickView.Steps), len(claimed.Steps))
		}
		for i, step := range quickView.Steps {
			if step.Name != claimed.Steps[i].Name || step.Run != strings.TrimRight(claimed.Steps[i].Run, "\n") {
				t.Fatalf("step %d mismatch: view=%+v claimed=%+v", i, step, claimed.Steps[i])
			}
		}
		return f, dir, view, claimed
	}

	_, _, consView, consClaimed := setupLayout(t, consFiles)
	_, _, dirView, dirClaimed := setupLayout(t, dirFiles)

	// Consolidated identity & edit locations.
	if consView.Layout != "consolidated" || consView.SchemaVersion != "1" || consView.Name != "gradientwork" || consView.Description != "Engineering jobs for Gradientwork" {
		t.Fatalf("consolidated identity = %+v", consView)
	}
	if consView.EditLocations.Pipelines != "factory/factory.yaml" || consView.EditLocations.DefaultPipeline != "config.yaml" {
		t.Fatalf("consolidated edit_locations = %+v", consView.EditLocations)
	}
	for _, p := range consView.Pipelines {
		if p.Source != "factory/factory.yaml" {
			t.Fatalf("consolidated pipeline %s source = %q, want factory/factory.yaml", p.Name, p.Source)
		}
	}

	// Directory layout & per-file edit locations (distinguishing pipelines/ vs legacy presets/).
	if dirView.Layout != "directory" || dirView.SchemaVersion != "" || dirView.Name != "" || dirView.Description != "" {
		t.Fatalf("directory identity = %+v", dirView)
	}
	if dirView.EditLocations.Pipelines != "factory/pipelines/ and factory/presets/" {
		t.Fatalf("directory edit_locations = %+v", dirView.EditLocations)
	}
	dirSources := map[string]string{}
	for _, p := range dirView.Pipelines {
		dirSources[p.Name] = p.Source
	}
	if dirSources["default"] != "factory/pipelines/default.yaml" || dirSources["quick"] != "factory/presets/quick.yaml" {
		t.Fatalf("directory pipeline sources = %+v", dirSources)
	}

	// Effective pipelines (modulo Source), agents, automations, default_pipeline, and claimed steps match across both layouts.
	if consView.DefaultPipeline != "default" || dirView.DefaultPipeline != "default" {
		t.Fatalf("default_pipeline mismatch: cons=%q dir=%q", consView.DefaultPipeline, dirView.DefaultPipeline)
	}
	stripSources := func(in []presetView) []presetView {
		out := slices.Clone(in)
		for i := range out {
			out[i].Source = ""
		}
		return out
	}
	if !reflect.DeepEqual(stripSources(consView.Pipelines), stripSources(dirView.Pipelines)) {
		t.Fatalf("pipelines differ between consolidated and directory:\ncons=%+v\ndir=%+v", consView.Pipelines, dirView.Pipelines)
	}
	if !reflect.DeepEqual(consView.Agents, dirView.Agents) {
		t.Fatalf("agents differ between consolidated and directory:\ncons=%+v\ndir=%+v", consView.Agents, dirView.Agents)
	}
	if !reflect.DeepEqual(consView.Automations, dirView.Automations) {
		t.Fatalf("automations differ between consolidated and directory:\ncons=%+v\ndir=%+v", consView.Automations, dirView.Automations)
	}
	if !reflect.DeepEqual(consClaimed.Steps, dirClaimed.Steps) {
		t.Fatalf("claimed steps differ between layouts:\ncons=%+v\ndir=%+v", consClaimed.Steps, dirClaimed.Steps)
	}

	// Verify linked automations include both file (taking precedence over shadowed DB row) and app-managed rows.
	if len(consView.Automations) != 2 {
		t.Fatalf("automations = %+v, want 2", consView.Automations)
	}
	if consView.Automations[0].Name != "nightly" || consView.Automations[0].Source != "file" || consView.Automations[0].Location != "factory/automations/nightly.md" || consView.Automations[0].Editable || consView.Automations[0].Pipeline != "default" {
		t.Fatalf("nightly automation = %+v", consView.Automations[0])
	}
	if consView.Automations[1].Name != "triage" || consView.Automations[1].Source != "app" || consView.Automations[1].Location != "" || !consView.Automations[1].Editable || consView.Automations[1].Pipeline != "quick" {
		t.Fatalf("triage automation = %+v", consView.Automations[1])
	}
}

func TestFactoryEndpointAccessAndNoRestrictedData(t *testing.T) {
	of := newOAuthFixture(t, "github:boss")
	of.server.config.Linear = config.Linear{
		ClientID:     "lin-client-secret-id",
		ClientSecret: "super-secret-linear-value",
		Token:        "lin_api_secret_token",
	}
	of.gh.setIdentity(1, "boss", "Boss", "https://avatars.githubusercontent.com/u/1", []map[string]any{{"email": "boss@team.example", "primary": true, "verified": true}})
	_, adminCookie := of.doOAuthLogin(t, "/", nil)
	_, memberCookie := of.createUserWithSession(t, 2, "dev", "dev@team.example", tickets.UserRoleMember)
	_, viewerCookie := of.createUserWithSession(t, 3, "obs", "obs@team.example", tickets.UserRoleViewer)

	readTok, err := of.store.CreateScopedToken(t.Context(), "bot-read", tickets.RoleOperator, tickets.ScopeRead)
	if err != nil {
		t.Fatal(err)
	}
	runTok, err := of.store.CreateScopedToken(t.Context(), "bot-run", tickets.RoleOperator, tickets.ScopeRun)
	if err != nil {
		t.Fatal(err)
	}
	runnerTok, err := of.store.CreateToken(t.Context(), "vm-runner", tickets.RoleRunner)
	if err != nil {
		t.Fatal(err)
	}

	adminRec := of.doReq(http.MethodGet, "/api/v1/factory", adminCookie, "", nil)
	if adminRec.Code != http.StatusOK {
		t.Fatalf("admin GET /api/v1/factory = %d: %s", adminRec.Code, adminRec.Body.String())
	}
	adminBody := adminRec.Body.String()
	for _, secret := range []string{"super-secret-linear-value", "lin_api_secret_token", "lin-client-secret-id", "boss@team.example", readTok, runTok, runnerTok} {
		if strings.Contains(adminBody, secret) {
			t.Fatalf("GET /api/v1/factory exposed restricted value %q", secret)
		}
	}

	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		bearer string
	}{
		{"member", memberCookie, ""},
		{"viewer", viewerCookie, ""},
		{"read token", nil, readTok},
		{"run token", nil, runTok},
	} {
		rec := of.doReq(http.MethodGet, "/api/v1/factory", tc.cookie, tc.bearer, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s GET /api/v1/factory = %d: %s", tc.name, rec.Code, rec.Body.String())
		}
		if rec.Body.String() != adminBody {
			t.Fatalf("%s GET /api/v1/factory differs from admin response", tc.name)
		}
	}

	if rec := of.doReq(http.MethodGet, "/api/v1/factory", nil, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth GET /api/v1/factory = %d, want 401", rec.Code)
	}
	if rec := of.doReq(http.MethodGet, "/api/v1/factory", nil, runnerTok, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("runner GET /api/v1/factory = %d, want 403", rec.Code)
	}
}
