package controlplane

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/tickets"
)

// The Settings pages show how Machinist is configured. config.yaml and the
// factory files stay the source of truth, so every route here reads, except
// managing tokens. A token's plaintext is only returned once, when it is
// created or regenerated; listing never returns a secret.

// GitHubSettings is the GitHub page: who Machinist acts as, whether GitHub
// Issues polling is on, and what each repository lets it do.
type GitHubSettings struct {
	// Handle is github.handle, the login commits and comments are made under.
	Handle string `json:"handle"`
	// App is the GitHub App, or nil when runs use the runner's own GH_TOKEN.
	App          *AppView             `json:"app,omitempty"`
	AutoMerge    bool                 `json:"auto_merge"`
	GitHubIssues GitHubIssuesSettings `json:"github_issues"`
	Repositories []RepositoryAccess   `json:"repositories"`
}

// GitHubIssuesSettings is the GitHub Issues polling configuration shown on
// Settings → GitHub. Tokens are never exposed.
type GitHubIssuesSettings struct {
	Enabled         bool     `json:"enabled"`
	Label           string   `json:"label,omitempty"`
	InProgressLabel string   `json:"in_progress_label,omitempty"`
	AllowedUsers    []string `json:"allowed_users"`
	Repositories    []string `json:"repositories"`
	Pipeline        string   `json:"pipeline,omitempty"`
	Preset          string   `json:"preset,omitempty"`
	PollSeconds     int64    `json:"poll_seconds,omitempty"`
	MaxJobsPerHour  int      `json:"max_jobs_per_hour,omitempty"`
	Docs            string   `json:"docs"`
}

// AppView is the GitHub App, by its ID and name. Its key stays on disk.
type AppView struct {
	ID         int64  `json:"id"`
	Name       string `json:"name,omitempty"`
	InstallURL string `json:"install_url,omitempty"`
	// Error says why Machinist cannot reach the app, if it can't.
	Error string `json:"error,omitempty"`
}

// RepositoryAccess is one project's default branch and what is wrong with it.
type RepositoryAccess struct {
	Repo          string `json:"repo"`
	DefaultBranch string `json:"default_branch,omitempty"`
	Protected     bool   `json:"protected"`
	Admin         bool   `json:"admin"`
	// Warnings say what could go wrong, such as a pull request merging
	// with no checks.
	Warnings []string `json:"warnings"`
	// Problem says why GitHub could not be asked, if it couldn't.
	Problem string `json:"problem,omitempty"`
}

func watchedGitHubIssueRepos(cfg config.Config) []string {
	if len(cfg.GitHubIssues.Repositories) > 0 {
		return slices.Clone(cfg.GitHubIssues.Repositories)
	}
	return slices.Clone(cfg.GitHub.Repositories)
}

func (s *Server) githubSettings(w http.ResponseWriter, r *http.Request, _ string) {
	refresh := refreshRequested(r)
	st := s.state()
	ghIssues := st.config.GitHubIssues
	issues := GitHubIssuesSettings{
		Enabled:      st.githubIssues != nil,
		AllowedUsers: []string{},
		Repositories: []string{},
		Docs:         docs + "github-issues.md#set-it-up",
	}
	if issues.Enabled {
		issues.Label = ghIssues.EffectiveLabel()
		issues.InProgressLabel = ghIssues.InProgressLabel
		issues.AllowedUsers = append(issues.AllowedUsers, ghIssues.AllowedUsers...)
		issues.Repositories = append(issues.Repositories, watchedGitHubIssueRepos(st.config)...)
		pipeline := ghIssues.EffectivePipeline()
		if pipeline == "" {
			pipeline = st.config.Server.EffectiveDefaultPipeline()
		}
		issues.Pipeline = pipeline
		issues.Preset = pipeline
		issues.PollSeconds = int64(ghIssues.PollInterval() / time.Second)
		issues.MaxJobsPerHour = ghIssues.EffectiveMaxJobsPerHour()
	}
	settings := GitHubSettings{
		Handle:       st.config.GitHub.Handle,
		AutoMerge:    st.config.GitHub.AutoMerges(),
		GitHubIssues: issues,
		Repositories: []RepositoryAccess{},
	}
	if st.config.GitHub.App != nil || st.app != nil {
		settings.App = &AppView{}
		if st.config.GitHub.App != nil {
			settings.App.ID = st.config.GitHub.App.ID
		}
		if st.app != nil {
			if identity, err := s.appIdentity(r.Context(), st.app, refresh); err != nil {
				settings.App.Error = err.Error()
			} else {
				settings.App.Name, settings.App.InstallURL = identity.Name, identity.InstallURL()
			}
		}
	}
	projects, err := s.projects(r.Context(), refresh)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	settings.Repositories = make([]RepositoryAccess, len(projects))
	var wait sync.WaitGroup
	for index, project := range projects {
		settings.Repositories[index] = RepositoryAccess{Repo: project.Repo, Warnings: []string{}, Problem: project.Problem}
		if project.Problem != "" {
			continue
		}
		wait.Go(func() {
			settings.Repositories[index] = s.repositoryAccess(r.Context(), project.Repo, settings.AutoMerge, refresh)
		})
	}
	wait.Wait()
	writeJSON(w, http.StatusOK, settings)
}

// repositoryAccess asks the forge about one repository and says what to watch for.
func (s *Server) repositoryAccess(ctx context.Context, repository string, autoMerge, refresh bool) RepositoryAccess {
	view := RepositoryAccess{Repo: repository, Warnings: []string{}}
	access, err := s.repoAccess(ctx, repository, refresh)
	if err != nil {
		view.Problem = "Machinist could not read this repository from " + s.site.Resolved().Name() + ": " + err.Error()
		return view
	}
	view.DefaultBranch, view.Protected, view.Admin = access.DefaultBranch, access.Protected, access.Admin
	if !access.Protected {
		warning := access.DefaultBranch + " has no branch protection, so nothing requires checks or a review before a pull request merges."
		if autoMerge {
			warning = access.DefaultBranch + " has no branch protection, and auto-merge is on, so a job can merge its own pull request with no checks."
		}
		view.Warnings = append(view.Warnings, warning)
	}
	if access.Admin {
		view.Warnings = append(view.Warnings, "The login is an admin here, so it can get around branch protection. Use a login with write access only.")
	}
	return view
}

// LinearSettings is the Linear page. The client secret and the access token
// are never shown.
type LinearSettings struct {
	Enabled      bool            `json:"enabled"`
	AppUserID    string          `json:"app_user_id,omitempty"`
	AllowedUsers []string        `json:"allowed_users"`
	Pipeline     string          `json:"pipeline,omitempty"`
	Preset       string          `json:"preset,omitempty"`
	Projects     []LinearProject `json:"projects"`
	Teams        []LinearTeam    `json:"teams"`
	// PollSeconds is how often Machinist asks Linear for new assignments.
	PollSeconds    int64 `json:"poll_seconds,omitempty"`
	MaxJobsPerHour int   `json:"max_jobs_per_hour,omitempty"`
	// CredentialEnv names the variables the app signs in with. While Linear is
	// off, they are the ones the setup guide asks for.
	CredentialEnv []string `json:"credential_env"`
	// Renews is true when Machinist gets and renews its own access token.
	Renews bool   `json:"renews,omitempty"`
	Docs   string `json:"docs"`
}

// LinearProject is one Linear project (by name or ID) and the repository its
// issues work in.
type LinearProject struct {
	Project string `json:"project"`
	Repo    string `json:"repo"`
}

// LinearTeam is one Linear team and the repository its issues work in.
type LinearTeam struct {
	Team string `json:"team"`
	Repo string `json:"repo"`
}

func (s *Server) linearSettings(w http.ResponseWriter, _ *http.Request, _ string) {
	st := s.state()
	linear := st.config.Linear
	settings := LinearSettings{
		Enabled:       st.linear != nil,
		AllowedUsers:  []string{},
		Projects:      []LinearProject{},
		Teams:         []LinearTeam{},
		CredentialEnv: []string{config.LinearClientIDEnv, config.LinearClientSecretEnv},
		Renews:        true,
		Docs:          docs + "linear.md#set-it-up",
	}
	if settings.Enabled && !linear.UsesClientCredentials() {
		settings.CredentialEnv = []string{config.LinearTokenEnv}
		settings.Renews = false
	}
	if settings.Enabled {
		settings.AppUserID = linear.AppUserID
		settings.AllowedUsers = append(settings.AllowedUsers, linear.AllowedUsers...)
		pipeline := linear.EffectivePipeline()
		if pipeline == "" {
			pipeline = st.config.Server.EffectiveDefaultPipeline()
		}
		settings.Pipeline = pipeline
		settings.Preset = pipeline
		for project, repository := range linear.Projects {
			settings.Projects = append(settings.Projects, LinearProject{Project: project, Repo: repository})
		}
		sort.Slice(settings.Projects, func(a, b int) bool { return settings.Projects[a].Project < settings.Projects[b].Project })
		for team, repository := range linear.Teams {
			settings.Teams = append(settings.Teams, LinearTeam{Team: team, Repo: repository})
		}
		sort.Slice(settings.Teams, func(a, b int) bool { return settings.Teams[a].Team < settings.Teams[b].Team })
		settings.PollSeconds = int64(linear.Poll / time.Second)
		settings.MaxJobsPerHour = linear.MaxJobsPerHour
	}
	writeJSON(w, http.StatusOK, settings)
}

// TokenView is one API token, without the token itself.
type TokenView struct {
	Name       string     `json:"name"`
	Role       string     `json:"role"`
	Scope      string     `json:"scope,omitempty"`
	Prefix     string     `json:"prefix,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	// Current is true for the token that made this request.
	Current bool `json:"current,omitempty"`
}

// CreatedToken is returned once when a token is created or regenerated.
type CreatedToken struct {
	Token  string      `json:"token"`
	Name   string      `json:"name"`
	Role   string      `json:"role"`
	Scope  string      `json:"scope,omitempty"`
	Prefix string      `json:"prefix"`
	Tokens []TokenView `json:"tokens"`
}

// roleName is how a page names a role. A token from before roles can act as
// a person and as a runner.
func roleName(role string) string {
	if role == tickets.RoleAll {
		return "all"
	}
	return role
}

func (s *Server) tokenViews(ctx context.Context, tokenName string) ([]TokenView, error) {
	tokens, err := s.store.ListTokens(ctx)
	if err != nil {
		return nil, err
	}
	views := make([]TokenView, 0, len(tokens))
	for _, token := range tokens {
		views = append(views, TokenView{
			Name:       token.Name,
			Role:       roleName(token.Role),
			Scope:      token.Scope,
			Prefix:     token.Prefix,
			CreatedAt:  token.CreatedAt,
			LastUsedAt: token.LastUsedAt,
			RevokedAt:  token.RevokedAt,
			Current:    token.RevokedAt == nil && token.Name == tokenName,
		})
	}
	return views, nil
}

func (s *Server) currentTokenName(r *http.Request, fallback string) string {
	if p, ok := principalFromRequest(r); ok {
		if p.Kind == "token" {
			return p.Name
		}
		return ""
	}
	return fallback
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request, tokenName string) {
	views, err := s.tokenViews(r.Context(), s.currentTokenName(r, tokenName))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": views})
}

func (s *Server) createToken(w http.ResponseWriter, r *http.Request, tokenName string) {
	var request struct {
		Name  string `json:"name"`
		Role  string `json:"role"`
		Scope string `json:"scope"`
	}
	if !decodeJSON(w, r, maxRequestBytes, &request) {
		return
	}
	name := strings.TrimSpace(request.Name)
	if name == "" {
		writeError(w, http.StatusBadRequest, errors.New("token name is required"))
		return
	}
	if strings.Contains(name, "/") {
		writeError(w, http.StatusBadRequest, errors.New("token name cannot contain /"))
		return
	}
	if request.Role != tickets.RoleOperator && request.Role != tickets.RoleRunner {
		writeError(w, http.StatusBadRequest, errors.New("token role must be operator or runner"))
		return
	}
	scope := strings.TrimSpace(request.Scope)
	if scope != tickets.ScopeAll && scope != tickets.ScopeRead && scope != tickets.ScopeRun {
		writeError(w, http.StatusBadRequest, errors.New("token scope must be read or run"))
		return
	}
	if scope != tickets.ScopeAll && request.Role != tickets.RoleOperator {
		writeError(w, http.StatusBadRequest, errors.New("runner tokens cannot have a scope"))
		return
	}
	token, err := s.store.CreateScopedToken(r.Context(), name, request.Role, scope)
	if errors.Is(err, tickets.ErrTokenExists) {
		writeError(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	fmt.Fprintf(s.log, "machinist: %s created %s token %q from the web app\n", tokenName, request.Role, name)
	actorID, actorName := s.actorInfo(r, tokenName)
	s.audit(r, "token.created", actorID, actorName, name, "succeeded")
	views, err := s.tokenViews(r.Context(), s.currentTokenName(r, tokenName))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	var prefix string
	for _, view := range views {
		if view.Name == name && view.RevokedAt == nil {
			prefix = view.Prefix
			break
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, CreatedToken{
		Token:  token,
		Name:   name,
		Role:   roleName(request.Role),
		Scope:  scope,
		Prefix: prefix,
		Tokens: views,
	})
}

func (s *Server) regenerateToken(w http.ResponseWriter, r *http.Request, tokenName string) {
	name := r.PathValue("name")
	token, newTokenID, err := s.store.RegenerateTokenWithID(r.Context(), name)
	if errors.Is(err, tickets.ErrNotFound) {
		writeError(w, http.StatusNotFound, fmt.Errorf("no active token is named %q", name))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	fmt.Fprintf(s.log, "machinist: %s regenerated token %q from the web app\n", tokenName, name)
	actorID, actorName := s.actorInfo(r, tokenName)
	s.audit(r, "token.regenerated", actorID, actorName, name, "succeeded")
	if p, ok := principalFromRequest(r); ok && p.Kind == "token" && p.ViaCookie && p.Name == name {
		cfg := s.state().config
		secret, _, err := s.store.CreateTokenSession(r.Context(), newTokenID, r.UserAgent(), clientIP(r, cfg.Server.TrustedProxyHops))
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		s.setSessionCookie(w, r, secret, sessionMaxAge)
	}
	views, err := s.tokenViews(r.Context(), s.currentTokenName(r, tokenName))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	var role, scope, prefix string
	for _, view := range views {
		if view.Name == name && view.RevokedAt == nil {
			role = view.Role
			scope = view.Scope
			prefix = view.Prefix
			break
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, CreatedToken{
		Token:  token,
		Name:   name,
		Role:   role,
		Scope:  scope,
		Prefix: prefix,
		Tokens: views,
	})
}

func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request, tokenName string) {
	name := r.PathValue("name")
	err := s.store.RevokeToken(r.Context(), name)
	if errors.Is(err, tickets.ErrNotFound) {
		writeError(w, http.StatusNotFound, fmt.Errorf("no active token is named %q", name))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	fmt.Fprintf(s.log, "machinist: %s revoked token %q from the web app\n", tokenName, name)
	actorID, actorName := s.actorInfo(r, tokenName)
	s.audit(r, "token.revoked", actorID, actorName, name, "succeeded")
	if p, ok := principalFromRequest(r); ok && p.Kind == "token" && p.Name == name {
		// The workspace token that authenticated this request is gone, so its
		// sign-in ends here. OAuth sessions (p.Kind == "user") are never touched.
		s.setSessionCookie(w, r, "", -time.Second)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.listTokens(w, r, tokenName)
}

// AgentUse is one pipeline step that runs an agent, with the effective harness
// and model for that step after any pipeline or step overrides.
type AgentUse struct {
	Pipeline string `json:"pipeline"`
	Preset   string `json:"preset"`
	Step     string `json:"step"`
	Harness  string `json:"harness"`
	Model    string `json:"model,omitempty"`
}

// AgentView is one agent file: its front matter (harness, model, optional
// command), its prompt body, where it is defined, and the pipelines and steps
// that run it.
type AgentView struct {
	Name      string     `json:"name"`
	Source    string     `json:"source,omitempty"`
	Harness   string     `json:"harness"`
	Model     string     `json:"model,omitempty"`
	Command   string     `json:"command,omitempty"`
	Prompt    string     `json:"prompt"`
	Pipelines []string   `json:"pipelines"`
	Presets   []string   `json:"presets"`
	Uses      []AgentUse `json:"uses"`
}

func (s *Server) agentViews(st serverState) []AgentView {
	agents := []AgentView{}
	if st.factory == nil {
		return agents
	}
	usedBy := map[string][]string{}
	usesBy := map[string][]AgentUse{}
	for _, preset := range st.presets {
		for _, step := range preset.Steps {
			for _, agent := range step.Agents {
				if !slices.Contains(usedBy[agent.Name], preset.Name) {
					usedBy[agent.Name] = append(usedBy[agent.Name], preset.Name)
				}
				use := AgentUse{Pipeline: preset.Name, Preset: preset.Name, Step: step.Name, Harness: agent.Harness, Model: agent.Model}
				if !slices.Contains(usesBy[agent.Name], use) {
					usesBy[agent.Name] = append(usesBy[agent.Name], use)
				}
			}
		}
	}
	for name, agent := range st.factory.Agents {
		agents = append(agents, AgentView{
			Name:      name,
			Source:    "factory/agents/" + name + ".md",
			Harness:   agent.Harness,
			Model:     agent.Model,
			Command:   agent.Program,
			Prompt:    agent.Prompt,
			Pipelines: append([]string{}, usedBy[name]...),
			Presets:   append([]string{}, usedBy[name]...),
			Uses:      append([]AgentUse{}, usesBy[name]...),
		})
	}
	sort.Slice(agents, func(a, b int) bool { return agents[a].Name < agents[b].Name })
	return agents
}

func (s *Server) listAgents(w http.ResponseWriter, _ *http.Request, _ string) {
	writeJSON(w, http.StatusOK, map[string]any{"agents": s.agentViews(s.state())})
}

// FactoryEditLocations reports where each part of the loaded factory is edited.
type FactoryEditLocations struct {
	Pipelines       string `json:"pipelines"`
	Agents          string `json:"agents"`
	Scorers         string `json:"scorers,omitempty"`
	Scripts         string `json:"scripts"`
	Automations     string `json:"automations"`
	DefaultPipeline string `json:"default_pipeline"`
}

// ScorerLabelView is one declared judgment label on a FactoryScorerView.
type ScorerLabelView struct {
	Value string `json:"value"`
	Score int    `json:"score"`
}

// FactoryScorerView is one validated scorer rubric loaded from factory/scorers/.
type FactoryScorerView struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Harness      string            `json:"harness"`
	Model        string            `json:"model,omitempty"`
	SamplingRate int               `json:"sampling_rate"`
	PassingScore int               `json:"passing_score"`
	Labels       []ScorerLabelView `json:"labels"`
	Location     string            `json:"location"`
	Pipelines    []string          `json:"pipelines"`
}

// FactoryAutomationView is one automation linked to a pipeline in the read-only
// Factory view.
type FactoryAutomationView struct {
	Name       string            `json:"name"`
	Pipeline   string            `json:"pipeline"`
	Preset     string            `json:"preset"`
	Repo       string            `json:"repo"`
	BaseBranch string            `json:"base_branch,omitempty"`
	Schedule   string            `json:"schedule,omitempty"`
	Timezone   string            `json:"timezone,omitempty"`
	Harness    string            `json:"harness,omitempty"`
	Model      string            `json:"model,omitempty"`
	RunsOn     []string          `json:"runs_on,omitempty"`
	Vars       map[string]string `json:"vars,omitempty"`
	Source     string            `json:"source"`
	Location   string            `json:"location,omitempty"`
	Editable   bool              `json:"editable"`
}

// FactoryView is the read-only snapshot of the currently loaded factory:
// identity, layout, edit locations, effective pipelines and steps, agents,
// linked automations, and any outdated shipped files.
type FactoryView struct {
	Layout          string                  `json:"layout"`
	SchemaVersion   string                  `json:"schema_version,omitempty"`
	Name            string                  `json:"name,omitempty"`
	Description     string                  `json:"description,omitempty"`
	DefaultPipeline string                  `json:"default_pipeline"`
	EditLocations   FactoryEditLocations    `json:"edit_locations"`
	Pipelines       []presetView            `json:"pipelines"`
	Agents          []AgentView             `json:"agents"`
	Scorers         []FactoryScorerView     `json:"scorers,omitempty"`
	Automations     []FactoryAutomationView `json:"automations"`
	Updates         []factory.FileUpdate    `json:"updates,omitempty"`
}

func factoryEditLocations(loaded *factory.Factory) FactoryEditLocations {
	locations := FactoryEditLocations{
		Pipelines:       "factory/pipelines/",
		Agents:          "factory/agents/",
		Scripts:         "factory/scripts/",
		Automations:     "factory/automations/",
		DefaultPipeline: "config.yaml",
	}
	if loaded == nil {
		return locations
	}
	switch loaded.EffectiveLayout() {
	case factory.LayoutConsolidated:
		locations.Pipelines = "factory/" + factory.FactoryFileName
		if len(loaded.Scorers) > 0 {
			locations.Scorers = "factory/scorers/"
		}
	case factory.LayoutDirectory:
		var hasPipelines, hasPresets bool
		for name := range loaded.Presets {
			src := loaded.PipelineSource(name)
			if strings.HasPrefix(src, "pipelines/") {
				hasPipelines = true
			} else if strings.HasPrefix(src, "presets/") {
				hasPresets = true
			}
		}
		switch {
		case hasPipelines && hasPresets:
			locations.Pipelines = "factory/pipelines/ and factory/presets/"
		case hasPresets:
			locations.Pipelines = "factory/presets/"
		default:
			locations.Pipelines = "factory/pipelines/"
		}
	}
	return locations
}

func (s *Server) factoryAutomations(ctx context.Context, st serverState) ([]FactoryAutomationView, error) {
	seen := map[string]bool{}
	views := []FactoryAutomationView{}
	if st.factory != nil {
		for _, a := range st.factory.Automations {
			seen[a.Name] = true
			var schedule, timezone string
			if a.Cron != nil {
				schedule = a.Cron.Expression()
				timezone = a.Cron.Timezone()
			}
			views = append(views, FactoryAutomationView{
				Name:       a.Name,
				Pipeline:   a.Preset,
				Preset:     a.Preset,
				Repo:       a.Repo,
				BaseBranch: a.BaseBranch,
				Schedule:   schedule,
				Timezone:   timezone,
				Harness:    a.Harness,
				Model:      a.Model,
				RunsOn:     slices.Clone(a.RunsOn),
				Vars:       maps.Clone(a.Vars),
				Source:     "file",
				Location:   "factory/automations/" + a.Name + ".md",
				Editable:   false,
			})
		}
	}
	if s.store != nil {
		stored, err := s.store.Automations(ctx)
		if err != nil {
			return nil, err
		}
		for _, a := range stored {
			if seen[a.Name] {
				continue
			}
			schedule := strings.TrimSpace(a.Schedule)
			timezone := strings.TrimSpace(a.Timezone)
			if schedule != "" && timezone == "" {
				timezone = "UTC"
			}
			views = append(views, FactoryAutomationView{
				Name:       a.Name,
				Pipeline:   a.Preset,
				Preset:     a.Preset,
				Repo:       a.Repo,
				BaseBranch: a.BaseBranch,
				Schedule:   schedule,
				Timezone:   timezone,
				Harness:    a.Harness,
				Model:      a.Model,
				RunsOn:     slices.Clone(a.RunsOn),
				Vars:       maps.Clone(a.Vars),
				Source:     "app",
				Editable:   true,
			})
		}
	}
	sort.Slice(views, func(a, b int) bool { return views[a].Name < views[b].Name })
	return views, nil
}

func (s *Server) getFactory(w http.ResponseWriter, r *http.Request, _ string) {
	st := s.state()
	automations, err := s.factoryAutomations(r.Context(), st)
	if err != nil {
		writeTicketError(w, err)
		return
	}
	pipelines := st.presets
	if pipelines == nil {
		pipelines = []presetView{}
	}
	view := FactoryView{
		Layout:          st.factory.EffectiveLayout().String(),
		DefaultPipeline: st.config.Server.EffectiveDefaultPipeline(),
		EditLocations:   factoryEditLocations(st.factory),
		Pipelines:       pipelines,
		Agents:          s.agentViews(st),
		Automations:     automations,
	}
	if st.factory != nil {
		view.SchemaVersion = st.factory.SchemaVersion
		view.Name = st.factory.Name
		view.Description = st.factory.Description
		view.Scorers = factoryScorerViews(st.factory)
		if len(st.factory.Updates) > 0 {
			view.Updates = slices.Clone(st.factory.Updates)
		}
	}
	writeJSON(w, http.StatusOK, view)
}

func factoryScorerViews(loaded *factory.Factory) []FactoryScorerView {
	if loaded == nil || len(loaded.Scorers) == 0 {
		return nil
	}
	usedBy := map[string][]string{}
	for _, pipelineName := range slices.Sorted(maps.Keys(loaded.Presets)) {
		for _, scorerID := range loaded.Presets[pipelineName].Scorers {
			usedBy[scorerID] = append(usedBy[scorerID], pipelineName)
		}
	}
	views := make([]FactoryScorerView, 0, len(loaded.Scorers))
	for _, id := range slices.Sorted(maps.Keys(loaded.Scorers)) {
		scorer := loaded.Scorers[id]
		labels := make([]ScorerLabelView, len(scorer.Labels))
		for i, lbl := range scorer.Labels {
			labels[i] = ScorerLabelView{Value: lbl.Value, Score: lbl.Score}
		}
		pipelines := append([]string{}, usedBy[id]...)
		views = append(views, FactoryScorerView{
			ID:           scorer.ID,
			Name:         scorer.Name,
			Harness:      scorer.Harness,
			Model:        scorer.Model,
			SamplingRate: scorer.SamplingRate,
			PassingScore: scorer.PassingScore,
			Labels:       labels,
			Location:     "factory/scorers/" + scorer.ID + ".md",
			Pipelines:    pipelines,
		})
	}
	return views
}
