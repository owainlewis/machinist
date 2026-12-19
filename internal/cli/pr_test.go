package cli

import (
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/forge/gitea"
	githubforge "github.com/owainlewis/machinist/internal/forge/github"
)

func TestStepForgeFollowsTheRunsForge(t *testing.T) {
	t.Setenv("MACHINIST_REPO", "owner/repo")
	t.Setenv("MACHINIST_FORGE_KIND", "")
	t.Setenv("MACHINIST_FORGE_URL", "")
	if repositories, repository, err := stepForge(); err != nil || repository != "owner/repo" {
		t.Fatalf("forge = %T, repository = %q, err = %v", repositories, repository, err)
	} else if _, ok := repositories.(githubforge.Forge); !ok {
		t.Fatalf("forge = %T, want GitHub", repositories)
	}

	t.Setenv("MACHINIST_FORGE_KIND", "gitea")
	t.Setenv("MACHINIST_FORGE_URL", "https://git.example.com")
	t.Setenv("GH_TOKEN", "")
	if _, _, err := stepForge(); err == nil || !strings.Contains(err.Error(), "Gitea token") {
		t.Fatalf("err = %v", err)
	}
	t.Setenv("GH_TOKEN", "gitea-token")
	if repositories, _, err := stepForge(); err != nil {
		t.Fatal(err)
	} else if _, ok := repositories.(*gitea.Forge); !ok {
		t.Fatalf("forge = %T, want Gitea", repositories)
	}

	t.Setenv("MACHINIST_FORGE_URL", "http://git.example.com")
	if _, _, err := stepForge(); err == nil {
		t.Fatal("stepForge accepted Gitea over plain HTTP")
	}
	t.Setenv("MACHINIST_REPO", "")
	if _, _, err := stepForge(); err == nil {
		t.Fatal("stepForge ran outside a step")
	}
}
