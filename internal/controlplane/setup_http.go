package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/forge"
	"github.com/owainlewis/machinist/internal/githubapp"
	"github.com/owainlewis/machinist/internal/githubauth"
	"github.com/owainlewis/machinist/internal/tickets"
)

// githubApp is what the setup page asks of the GitHub App.
type githubApp interface {
	Identity(ctx context.Context) (githubapp.Identity, error)
	Installed(ctx context.Context, repository string) error
}

// docs is where the setup page sends people to read more.
const docs = "https://github.com/owainlewis/machinist/blob/main/docs/"

// runnerWindow is how recently a runner must have made contact to count as
// online. Runners poll every few seconds and send a heartbeat every 30.
const runnerWindow = 90 * time.Second

// SetupCheck is one line of the setup checklist.
type SetupCheck struct {
	Name     string `json:"name"`
	OK       bool   `json:"ok"`
	Required bool   `json:"required"`
	// Warning marks an optional check that warns about a problem, such as
	// out-of-date factory files, rather than an optional feature that is off.
	Warning bool   `json:"warning,omitempty"`
	Detail  string `json:"detail"`
	// Fix says what to do when the check fails.
	Fix string `json:"fix,omitempty"`
	// Link is a page that helps, such as the app's install page.
	Link string `json:"link,omitempty"`
}

// ProjectView is one repository Machinist works on.
type ProjectView struct {
	Repo string `json:"repo"`
	// Source is config when the repository is listed in config.yaml, and app
	// when someone added it in the web app. Only app ones can be removed here.
	Source  string `json:"source"`
	AddedBy string `json:"added_by,omitempty"`
	// Problem says why the GitHub App cannot reach the repository, if it can't.
	Problem string `json:"problem,omitempty"`
}

// Setup is the setup page: the checklist and the projects.
type Setup struct {
	Ready          bool                 `json:"ready"`
	Checks         []SetupCheck         `json:"checks"`
	Projects       []ProjectView        `json:"projects"`
	InstallURL     string               `json:"install_url,omitempty"`
	FactoryUpdates []factory.FileUpdate `json:"factory_updates,omitempty"`
}

// hasGitHubToken reports whether the control plane process has a fallback
// GitHub token (GH_TOKEN or GITHUB_TOKEN) in its environment.
func hasGitHubToken() bool {
	return strings.TrimSpace(os.Getenv(config.GitHubTokenEnv)) != "" || strings.TrimSpace(os.Getenv("GITHUB_TOKEN")) != ""
}

// runnerCheckCommand is the command that proves a runner reaches a
// repository on this forge.
func (s *Server) runnerCheckCommand() string {
	site := s.site.Resolved()
	if site.IsGitHub() {
		return "machinist runner check --repo <owner/name>"
	}
	return "machinist runner check --forge " + string(site.Kind) + " --forge-url " + site.URL + " --repo <owner/name>"
}

// forgeCheck signs in to a forge other than GitHub with the bot user's token.
func (s *Server) forgeCheck(ctx context.Context) SetupCheck {
	site := s.site.Resolved()
	check := SetupCheck{Name: site.Name(), Required: true, Link: docs + "gitea.md"}
	signedIn, ok := s.forge.(interface {
		Me(context.Context) (string, error)
	})
	if !ok {
		check.Detail = "Machinist cannot sign in to " + site.Name() + "."
		return check
	}
	login, err := signedIn.Me(ctx)
	if err != nil {
		check.Detail = "Machinist cannot sign in to " + site.Name() + " at " + site.URL + ": " + forge.Answer(err)
		check.Fix = "Set " + config.GitHubTokenEnv + " in the control plane and runner environments to a token of the bot user that can write to the repositories."
		return check
	}
	check.OK = true
	check.Detail = "Connected to " + site.URL + " as " + login + "."
	return check
}

func (s *Server) setup(ctx context.Context, refresh bool) (Setup, error) {
	st := s.state()
	setup := Setup{Checks: []SetupCheck{}}
	github := SetupCheck{Name: "GitHub", Required: true}
	switch {
	case !s.site.IsGitHub():
		github = s.forgeCheck(ctx)
	case st.app == nil && !hasGitHubToken():
		github.OK = false
		github.Detail = "Neither a GitHub App nor GH_TOKEN is configured."
		github.Fix = "Configure github.app in config.yaml, or set GH_TOKEN in the control plane and runner environments."
		github.Link = docs + "github-app.md"
	case st.app == nil:
		github.OK = true
		github.Detail = "No GitHub App is set, so runs use GH_TOKEN."
		github.Fix = "Set up a GitHub App so each run gets a short-lived token and commits as the app."
		github.Link = docs + "github-app.md"
	default:
		if identity, err := s.appIdentity(ctx, st.app, refresh); err != nil {
			github.Detail = "Machinist cannot reach the GitHub App: " + err.Error()
			github.Fix = "Check github.app.id and the private key file in config.yaml."
		} else {
			github.OK = true
			github.Detail = "Connected as " + identity.Name + "."
			setup.InstallURL = identity.InstallURL()
		}
	}
	setup.Checks = append(setup.Checks, github)

	runners, _, err := s.store.Fleet(ctx)
	if err != nil {
		return setup, err
	}
	online := []string{}
	for _, runner := range runners {
		if s.now().Sub(runner.LastContact) < runnerWindow {
			online = append(online, runner.Name)
		}
	}
	runnerCheck := SetupCheck{Name: "Runner", Required: true, OK: len(online) > 0}
	switch {
	case len(online) > 0:
		runnerCheck.Detail = fmt.Sprintf("%s online.", strings.Join(online, ", "))
	case len(runners) > 0:
		runnerCheck.Detail = "No runner has made contact in the last 90 seconds."
		runnerCheck.Fix = "Start one with machinist runner start, and check it with " + s.runnerCheckCommand() + "."
	default:
		runnerCheck.Detail = "No runner has connected yet."
		runnerCheck.Fix = "Start one with machinist runner start, and check it with " + s.runnerCheckCommand() + "."
	}
	setup.Checks = append(setup.Checks, runnerCheck)
	if check, ok := s.harnessCheck(st.factory, runners); ok {
		setup.Checks = append(setup.Checks, check)
	}

	setup.Projects, err = s.projects(ctx, refresh)
	if err != nil {
		return setup, err
	}
	projects := SetupCheck{Name: "Projects", Required: true, OK: len(setup.Projects) > 0}
	broken := 0
	for _, project := range setup.Projects {
		if project.Problem != "" {
			broken++
		}
	}
	switch {
	case len(setup.Projects) == 0:
		projects.Detail = "No repository is connected yet."
		projects.Fix = "Add one on the Projects page."
	case broken > 0:
		projects.OK = false
		projects.Detail = fmt.Sprintf("The GitHub App cannot reach %d of %d repositories.", broken, len(setup.Projects))
		projects.Fix = "Install the app on them."
		projects.Link = setup.InstallURL
	default:
		projects.Detail = fmt.Sprintf("%d connected.", len(setup.Projects))
	}
	setup.Checks = append(setup.Checks, projects)

	linear := SetupCheck{Name: "Linear", OK: st.linear != nil}
	if st.linear != nil {
		linear.Detail = "On. Issues assigned to the Machinist app start jobs."
	} else {
		linear.Detail = "Off. This is optional."
		linear.Fix = "Set linear.projects or linear.teams in config.yaml, and the Linear app's LINEAR_CLIENT_ID and LINEAR_CLIENT_SECRET, to start jobs from Linear."
		linear.Link = docs + "linear.md#set-it-up"
	}
	setup.Checks = append(setup.Checks, linear)

	ghIssues := SetupCheck{Name: "GitHub Issues", OK: st.githubIssues != nil}
	if st.githubIssues != nil {
		label := st.config.GitHubIssues.EffectiveLabel()
		watched := watchedGitHubIssueRepos(st.config)
		repoWord := "repositories"
		if len(watched) == 1 {
			repoWord = "repository"
		}
		ghIssues.Detail = fmt.Sprintf("On. Open issues labeled %q in %d watched %s start jobs.", label, len(watched), repoWord)
	} else {
		ghIssues.Detail = "Off. This is optional."
		ghIssues.Fix = "Add a github_issues section to config.yaml with allowed_users to start jobs from labeled GitHub issues."
		ghIssues.Link = docs + "github-issues.md#set-it-up"
	}
	if s.site.IsGitHub() {
		// Machinist cannot read issues on another forge, so it offers none.
		setup.Checks = append(setup.Checks, ghIssues)
	}

	if check, ok := factoryCheck(st.factory); ok {
		setup.Checks = append(setup.Checks, check)
		setup.FactoryUpdates = append([]factory.FileUpdate(nil), st.factory.Updates...)
	}

	setup.Ready = !slices.ContainsFunc(setup.Checks, func(check SetupCheck) bool { return check.Required && !check.OK })
	return setup, nil
}

// projects lists every connected repository, and asks the GitHub App about each.
func (s *Server) projects(ctx context.Context, refresh bool) ([]ProjectView, error) {
	app := s.state().app
	added, err := s.store.Projects(ctx)
	if err != nil {
		return nil, err
	}
	views := []ProjectView{}
	for _, repository := range s.intake.ConfigRepositories() {
		views = append(views, ProjectView{Repo: repository, Source: "config"})
	}
	for _, project := range added {
		if slices.ContainsFunc(views, func(view ProjectView) bool { return strings.EqualFold(view.Repo, project.Repo) }) {
			continue
		}
		views = append(views, ProjectView{Repo: project.Repo, Source: "app", AddedBy: project.AddedBy})
	}
	if app != nil && len(views) > 0 {
		var wait sync.WaitGroup
		for index := range views {
			wait.Go(func() {
				if err := s.appInstalled(ctx, app, views[index].Repo, refresh); err != nil {
					views[index].Problem = err.Error()
				}
			})
		}
		wait.Wait()
	}
	return views, nil
}

func (s *Server) getSetup(w http.ResponseWriter, r *http.Request, _ string) {
	setup, err := s.setup(r.Context(), refreshRequested(r))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, setup)
}

func (s *Server) addProject(w http.ResponseWriter, r *http.Request, tokenName string) {
	var request struct {
		Repo string `json:"repo"`
	}
	if !decodeJSON(w, r, 4<<10, &request) {
		return
	}
	repository := s.site.Repository(request.Repo)
	if !githubauth.ValidRepositoryName(repository) {
		writeError(w, http.StatusBadRequest, fmt.Errorf("%q is not a repository name like owner/name", request.Repo))
		return
	}
	app := s.state().app
	if app != nil {
		if err := s.appInstalled(r.Context(), app, repository, true); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
	}
	if err := s.store.AddProject(r.Context(), repository, tokenName); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if app != nil {
		s.githubCache.invalidateAccess(repository)
	} else {
		s.githubCache.invalidateRepo(repository)
	}
	s.getSetup(w, r, tokenName)
}

var errConfigProject = errors.New("this repository is listed in config.yaml; remove it there")

func (s *Server) removeProject(w http.ResponseWriter, r *http.Request, tokenName string) {
	repository := r.PathValue("owner") + "/" + r.PathValue("name")
	if slices.ContainsFunc(s.intake.ConfigRepositories(), func(listed string) bool { return strings.EqualFold(listed, repository) }) {
		writeError(w, http.StatusConflict, errConfigProject)
		return
	}
	removed, err := s.store.RemoveProject(r.Context(), repository)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if !removed {
		writeError(w, http.StatusNotFound, fmt.Errorf("%s is not a project", repository))
		return
	}
	s.githubCache.invalidateRepo(repository)
	s.getSetup(w, r, tokenName)
}

// harnessCheck says whether an online runner has the harnesses each preset's
// agents need. A runner that did not report harnesses, such as a Kubernetes
// runner, may have any of them. There is no check while no runner is online.
func (s *Server) harnessCheck(loaded *factory.Factory, runners []tickets.Runner) (SetupCheck, bool) {
	online := s.onlineRunners(runners)
	if len(online) == 0 || loaded == nil {
		return SetupCheck{}, false
	}
	check := SetupCheck{Name: "Agents", OK: true, Detail: "Every pipeline can run on an online runner."}
	names := make([]string, 0, len(loaded.Presets))
	for name := range loaded.Presets {
		names = append(names, name)
	}
	sort.Strings(names)
	var stuck []string
	var missingHarness, missingLabel bool
	for _, name := range names {
		preset := loaded.Presets[name]
		needs := loaded.Needs(preset)
		missingH, missingL := missingRequirements(online, needs, preset.RunsOn)
		if len(missingH) > 0 || len(missingL) > 0 {
			var parts []string
			if len(missingH) > 0 {
				missingHarness = true
				parts = append(parts, strings.Join(needs, " and "))
			}
			if len(missingL) > 0 {
				missingLabel = true
				word := "label"
				if len(preset.RunsOn) > 1 {
					word = "labels"
				}
				parts = append(parts, word+" "+strings.Join(preset.RunsOn, " and "))
			}
			stuck = append(stuck, fmt.Sprintf("%s needs %s", name, strings.Join(parts, " and ")))
		}
	}
	if len(stuck) > 0 {
		check.OK = false
		check.Detail = "No online runner can run these pipelines, so their jobs wait: " + strings.Join(stuck, "; ") + "."
		switch {
		case missingHarness && missingLabel:
			check.Fix = "Install the missing harness or add the missing labels in runner.yaml and restart the runner, or update the pipelines' agents and runs_on."
		case missingLabel:
			check.Fix = "Add the missing labels in runner.yaml and restart the runner, or update the pipelines' runs_on."
		default:
			check.Fix = "Install the missing harness on a runner and restart it, or change the pipelines' agents."
		}
		check.Link = docs + "runners.md"
	}
	return check, true
}

// factoryCheck reports shipped factory files that are out of date, edited
// against an older shipped version, or missing.
func factoryCheck(loaded *factory.Factory) (SetupCheck, bool) {
	if loaded == nil || len(loaded.Updates) == 0 {
		return SetupCheck{}, false
	}
	names := make([]string, len(loaded.Updates))
	for i, update := range loaded.Updates {
		switch update.Status {
		case factory.FileEdited:
			names[i] = update.Path + " (edited)"
		case factory.FileMissing:
			names[i] = update.Path + " (missing)"
		default:
			names[i] = update.Path
		}
	}
	noun := fmt.Sprintf("%d factory files are", len(names))
	if len(names) == 1 {
		noun = "1 factory file is"
	}
	return SetupCheck{
		Name:    "Factory",
		OK:      false,
		Warning: true,
		Detail:  fmt.Sprintf("%s out of date: %s.", noun, strings.Join(names, ", ")),
		Fix:     "Run machinist factory upgrade, then machinist reload.",
	}, true
}
