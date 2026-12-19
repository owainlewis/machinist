package gitea

import (
	"os"
	"testing"

	"github.com/owainlewis/machinist/internal/forge"
	"github.com/owainlewis/machinist/internal/forge/forgetest"
)

// TestContractOnARealGitea runs the forge contract against a Gitea server
// when MACHINIST_TEST_GITEA_URL, _TOKEN, _REPO and _BRANCH name one: a
// repository with a pushed branch that differs from the default branch and
// has no pull request. It merges that branch.
func TestContractOnARealGitea(t *testing.T) {
	address, token := os.Getenv("MACHINIST_TEST_GITEA_URL"), os.Getenv("MACHINIST_TEST_GITEA_TOKEN")
	repository, branch := os.Getenv("MACHINIST_TEST_GITEA_REPO"), os.Getenv("MACHINIST_TEST_GITEA_BRANCH")
	if address == "" || token == "" || repository == "" || branch == "" {
		t.Skip("set MACHINIST_TEST_GITEA_URL, _TOKEN, _REPO and _BRANCH to run against a real Gitea")
	}
	site, err := forge.NewSite(forge.KindGitea, address)
	if err != nil {
		t.Fatal(err)
	}
	client, err := New(site, token, nil)
	if err != nil {
		t.Fatal(err)
	}
	forgetest.Contract(t, client, repository, branch)
}
