package controlplane

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/forge"
	"github.com/owainlewis/machinist/internal/forge/gitea"
	githubforge "github.com/owainlewis/machinist/internal/forge/github"
	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/tickets"
)

var testGitea = forge.Site{Kind: forge.KindGitea, URL: "https://git.example.com"}

func TestNewNeedsATokenForGitea(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := "github:\n  handle: machinist-bot\nforge:\n  kind: gitea\n  url: https://git.example.com\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(loaded, nil, testFactory(), "v", io.Discard); err == nil || !strings.Contains(err.Error(), "set GH_TOKEN to the bot user's Gitea token") {
		t.Fatalf("error = %v", err)
	}
}

func TestNewForgeFollowsTheSite(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "gitea-token")
	repositories, err := newForge(testGitea, ghclient.New())
	if _, ok := repositories.(*gitea.Forge); err != nil || !ok {
		t.Fatalf("forge = %T, err = %v", repositories, err)
	}
	repositories, err = newForge(forge.GitHub(), ghclient.New())
	if _, ok := repositories.(githubforge.Forge); err != nil || !ok {
		t.Fatalf("forge = %T, err = %v", repositories, err)
	}
}

func TestPullRequestLinksFollowTheSite(t *testing.T) {
	for _, tc := range []struct {
		site   forge.Site
		repo   string
		number int
		want   string
	}{
		{forge.Site{}, "o/r", 7, "https://github.com/o/r/pull/7"},
		{testGitea, "o/r", 7, "https://git.example.com/o/r/pulls/7"},
		{testGitea, "", 7, ""},
		{testGitea, "o/r", 0, ""},
	} {
		if got := (&Server{site: tc.site}).pullRequestURL(tc.repo, tc.number); got != tc.want {
			t.Errorf("pullRequestURL(%+v, %q, %d) = %q, want %q", tc.site, tc.repo, tc.number, got, tc.want)
		}
	}
}

func TestMeNamesTheForge(t *testing.T) {
	server := &Server{site: testGitea.Resolved(), version: "v"}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	request = request.WithContext(withPrincipal(request.Context(), Principal{AuthMethod: tickets.AuthMethodToken, Role: tickets.UserRoleAdmin, Name: "alice"}))
	recorder := httptest.NewRecorder()
	server.getMe(recorder, request, "alice")
	var me struct {
		Forge forge.Site `json:"forge"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &me); err != nil || me.Forge != testGitea {
		t.Fatalf("me = %s, err = %v", recorder.Body, err)
	}
}
