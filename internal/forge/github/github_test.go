package github

import (
	"slices"
	"testing"

	"github.com/owainlewis/machinist/internal/fakegh"
	"github.com/owainlewis/machinist/internal/forge"
	"github.com/owainlewis/machinist/internal/ghclient"
)

func TestMergeStateTranslatesMergeStateStatus(t *testing.T) {
	for status, want := range map[string]forge.MergeState{
		"DIRTY":     forge.MergeConflict,
		"BEHIND":    forge.MergeBehind,
		"UNKNOWN":   forge.MergeUnknown,
		"CLEAN":     forge.MergeReady,
		"BLOCKED":   forge.MergeReady,
		"UNSTABLE":  forge.MergeReady,
		"HAS_HOOKS": forge.MergeReady,
		"DRAFT":     forge.MergeReady,
	} {
		if got := MergeState(status); got != want {
			t.Errorf("MergeState(%q) = %q, want %q", status, got, want)
		}
	}
}

func TestChecksTranslateBuckets(t *testing.T) {
	github := fakegh.Install(t, "bot")
	github.SetChecks([]map[string]string{
		{"name": "test", "bucket": "pass", "link": "https://ci/1"},
		{"name": "lint", "bucket": "fail"},
		{"name": "e2e", "bucket": "cancel"},
		{"name": "docs", "bucket": "skipping"},
		{"name": "build", "bucket": "pending"},
	})
	checks, err := New(ghclient.New()).Checks(t.Context(), "owner/repo", 7)
	if err != nil {
		t.Fatal(err)
	}
	want := []forge.Check{
		{Name: "test", State: forge.CheckPass, Link: "https://ci/1"},
		{Name: "lint", State: forge.CheckFail},
		{Name: "e2e", State: forge.CheckFail},
		{Name: "docs", State: forge.CheckSkipped},
		{Name: "build", State: forge.CheckPending},
	}
	if !slices.Equal(checks, want) {
		t.Fatalf("checks = %+v, want %+v", checks, want)
	}
}

func TestFindPRAndIssue(t *testing.T) {
	github := fakegh.Install(t, "bot")
	repositories := New(ghclient.New())
	github.SetBranchPR("machinist/t_1", 4, "MERGED", false)
	found, err := repositories.FindPR(t.Context(), "owner/repo", "machinist/t_1")
	if err != nil || found == nil || found.Number != 4 || found.State != forge.PRMerged {
		t.Fatalf("found = %+v, err = %v", found, err)
	}
	if found, err = repositories.FindPR(t.Context(), "owner/repo", "machinist/none"); err != nil || found != nil {
		t.Fatalf("branch with no pull request: found = %+v, err = %v", found, err)
	}

	github.SetIssue(3, "Fix it", "Details")
	issue, err := repositories.Issue(t.Context(), "owner/repo", 3)
	if err != nil || issue != (forge.Issue{Title: "Fix it", Body: "Details"}) {
		t.Fatalf("issue = %+v, err = %v", issue, err)
	}
	github.SetIssuePR(5)
	if issue, err = repositories.Issue(t.Context(), "owner/repo", 5); err != nil || !issue.PullRequest {
		t.Fatalf("pull request listed as an issue = %+v, err = %v", issue, err)
	}
	github.RemoveIssue(6)
	if _, err = repositories.Issue(t.Context(), "owner/repo", 6); !forge.IsNotFound(err) {
		t.Fatalf("missing issue err = %v, want not found", err)
	}
}

func TestCommitKeepsParentsAndFiles(t *testing.T) {
	github := fakegh.Install(t, "bot")
	const sha = "0123456789abcdef0123456789abcdef01234567"
	github.SetCommit(sha, map[string]any{
		"sha":     sha,
		"parents": []map[string]any{{"sha": "ABCDEF0123456789ABCDEF0123456789ABCDEF01"}},
		"files": []map[string]any{{
			"filename": "new.go", "previous_filename": "old.go", "status": "renamed",
			"additions": 2, "deletions": 1, "changes": 3, "patch": "@@ -1 +1,2 @@",
		}},
	})
	commit, err := New(ghclient.New()).Commit(t.Context(), "owner/repo", sha)
	if err != nil {
		t.Fatal(err)
	}
	want := forge.CommitFile{Filename: "new.go", PreviousFilename: "old.go", Status: "renamed", Additions: 2, Deletions: 1, Changes: 3, Patch: "@@ -1 +1,2 @@"}
	if commit.SHA != sha || len(commit.Parents) != 1 || commit.Parents[0].SHA != "abcdef0123456789abcdef0123456789abcdef01" || len(commit.Files) != 1 || commit.Files[0] != want {
		t.Fatalf("commit = %+v", commit)
	}
}

func TestGHErrorsClassify(t *testing.T) {
	for name, tc := range map[string]struct {
		err    *ghclient.Error
		want   forge.ErrorKind
		answer string
	}{
		"not found":   {&ghclient.Error{Kind: ghclient.ErrorCommand, Detail: "gh: Not Found (HTTP 404)"}, forge.ErrorNotFound, "gh: Not Found (HTTP 404)"},
		"refused":     {&ghclient.Error{Kind: ghclient.ErrorCommand, Detail: "gh: Validation Failed (HTTP 422)"}, forge.ErrorRefused, "gh: Validation Failed (HTTP 422)"},
		"rate limit":  {&ghclient.Error{Kind: ghclient.ErrorRateLimit, Detail: "API rate limit exceeded (HTTP 403)"}, forge.ErrorRateLimit, "API rate limit exceeded (HTTP 403)"},
		"auth":        {&ghclient.Error{Kind: ghclient.ErrorAuth, Detail: "Bad credentials (HTTP 401)"}, forge.ErrorTransient, "Bad credentials (HTTP 401)"},
		"timeout":     {&ghclient.Error{Kind: ghclient.ErrorTimeout, Detail: "signal: killed"}, forge.ErrorTransient, "signal: killed"},
		"server":      {&ghclient.Error{Kind: ghclient.ErrorCommand, Detail: "gh: Bad Gateway (HTTP 502)"}, forge.ErrorTransient, "gh: Bad Gateway (HTTP 502)"},
		"other":       {&ghclient.Error{Kind: ghclient.ErrorCommand, Detail: "Required review is missing"}, forge.ErrorFailed, "Required review is missing"},
		"malformed":   {&ghclient.Error{Kind: ghclient.ErrorMalformed, Detail: "unexpected end of JSON input"}, forge.ErrorFailed, "unexpected end of JSON input"},
		"no response": {&ghclient.Error{Kind: ghclient.ErrorCommand, Operation: "merge pull request"}, forge.ErrorFailed, "gh merge pull request failed (command)"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := forge.Classify(tc.err); got != tc.want {
				t.Fatalf("Classify = %q, want %q", got, tc.want)
			}
			if got := forge.Answer(tc.err); got != tc.answer {
				t.Fatalf("Answer = %q, want %q", got, tc.answer)
			}
		})
	}
}
