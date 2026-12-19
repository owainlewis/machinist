package gitea

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/forge"
	"github.com/owainlewis/machinist/internal/forge/forgetest"
)

func TestGiteaKeepsTheForgeContract(t *testing.T) {
	fake, client := newFakeGitea(t)
	forgetest.Contract(t, client, "owner/repo", "machinist/t_1")
	if pull := fake.Pulls[0]; pull.Base != "main" || pull.Title != "Add caching, again" || pull.Body != "Better." {
		t.Fatalf("pull = %+v", pull)
	}
	if label := fake.RepoLabels[0]; label.Color != "#0e8a16" || label.Description != "Approved" {
		t.Fatalf("label = %+v", label)
	}
}

func TestNewNeedsAGiteaSiteAndAToken(t *testing.T) {
	site, _ := forge.NewSite(forge.KindGitea, "https://git.example.com")
	if _, err := New(forge.GitHub(), "t", nil); err == nil {
		t.Error("New accepted github.com")
	}
	if _, err := New(site, "", nil); err == nil {
		t.Error("New accepted no token")
	}
}

func TestFindPRSkipsForksAndOtherBranches(t *testing.T) {
	fake, client := newFakeGitea(t)
	fake.Pulls = []*fakePull{
		{Number: 1, Head: "machinist/t_1", HeadRepo: "someone/repo", Mergeable: true},
		{Number: 2, Head: "machinist/t_2", HeadRepo: "owner/repo", Mergeable: true},
		{Number: 3, Head: "machinist/t_1", HeadRepo: "owner/repo", State: "closed", ClosedSeq: 1},
		{Number: 4, Head: "machinist/t_1", HeadRepo: "owner/repo", State: "closed", Merged: true, MergeSHA: "ABC", ClosedSeq: 2},
		{Number: 5, Head: "machinist/t_1", HeadRepo: "someone/repo", State: "closed", ClosedSeq: 3},
	}
	found, err := client.FindPR(t.Context(), "owner/repo", "machinist/t_1")
	if err != nil || found == nil || found.Number != 4 || found.State != forge.PRMerged || found.MergeSHA != "abc" || found.MergedAt.IsZero() {
		t.Fatalf("found = %+v, err = %v", found, err)
	}
}

func TestFindPRPagesUntilItFindsTheBranch(t *testing.T) {
	fake, client := newFakeGitea(t)
	for i := range 95 {
		fake.Pulls = append(fake.Pulls, &fakePull{Number: i + 1, Head: "other", HeadRepo: "owner/repo"})
	}
	// The newest open one is on the third page of 30, oldest first, and it
	// stops there.
	fake.Pulls[74].Head = "machinist/t_1"
	found, err := client.FindPR(t.Context(), "owner/repo", "machinist/t_1")
	if err != nil || found == nil || found.Number != 75 || found.State != forge.PROpen {
		t.Fatalf("found = %+v, err = %v", found, err)
	}
	if len(fake.Requests) != 3 {
		t.Fatalf("requests = %q; want three pages", fake.Requests)
	}
	if found, err := client.FindPR(t.Context(), "owner/repo", "machinist/none"); err != nil || found != nil {
		t.Fatalf("found = %+v, err = %v", found, err)
	}
}

func TestPullRequestWorksOutTheMergeState(t *testing.T) {
	long := time.Now().Add(-time.Hour)
	for _, test := range []struct {
		name              string
		pull              fakePull
		protected, blocks bool
		baseMoved         bool
		want              forge.MergeState
	}{
		{"ready", fakePull{Mergeable: true, MergeBase: "base1"}, false, false, false, forge.MergeReady},
		{"checking a new push", fakePull{Mergeable: false, UpdatedAt: time.Now()}, false, false, false, forge.MergeUnknown},
		{"checking a new base", fakePull{Mergeable: false, UpdatedAt: long}, false, false, true, forge.MergeUnknown},
		{"conflict", fakePull{Mergeable: false, UpdatedAt: long}, false, false, false, forge.MergeConflict},
		{"behind but not required", fakePull{Mergeable: true, MergeBase: "old"}, true, false, false, forge.MergeReady},
		{"behind on an unprotected branch", fakePull{Mergeable: true, MergeBase: "old"}, false, true, false, forge.MergeReady},
		{"behind", fakePull{Mergeable: true, MergeBase: "old"}, true, true, false, forge.MergeBehind},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake, client := newFakeGitea(t)
			pull := test.pull
			pull.Number, pull.Head, pull.HeadSHA, pull.HeadRepo, pull.Base = 7, "machinist/t_1", "ABC123", "owner/repo", "main"
			fake.Pulls = []*fakePull{&pull}
			fake.Protected, fake.OutdatedBad = test.protected, test.blocks
			if test.baseMoved {
				fake.BaseTime = time.Now()
			}
			pr, err := client.PullRequest(t.Context(), "owner/repo", 7)
			if err != nil || pr.MergeState != test.want || pr.Head != "abc123" || !strings.HasSuffix(pr.URL, "/git/owner/repo/pulls/7") {
				t.Fatalf("pr = %+v, err = %v; want %s", pr, err, test.want)
			}
		})
	}
}

func TestPullRequestUpdatesWhenItCannotReadTheProtection(t *testing.T) {
	fake, client := newFakeGitea(t)
	fake.Pulls = []*fakePull{{Number: 7, Head: "b", HeadRepo: "owner/repo", Mergeable: true, MergeBase: "old", Base: "main"}}
	fake.Protected = true
	fake.Fail["GET /branch_protections"] = http.StatusForbidden
	if pr, err := client.PullRequest(t.Context(), "owner/repo", 7); err != nil || pr.MergeState != forge.MergeBehind {
		t.Fatalf("pr = %+v, err = %v", pr, err)
	}
	if err := client.UpdateBranch(t.Context(), "owner/repo", 7); err != nil || fake.Pulls[0].MergeBase != "base1" {
		t.Fatalf("err = %v, merge base = %q", err, fake.Pulls[0].MergeBase)
	}
	// Gitea answers HTTP 500 for a branch already up to date, and says why
	// only to site admins.
	fake.HideErrors = true
	if err := client.UpdateBranch(t.Context(), "owner/repo", 7); err != nil {
		t.Fatalf("updating an up-to-date branch: %v", err)
	}
	// A 500 on a branch still behind is a failure.
	fake.Pulls[0].MergeBase = "old"
	fake.Fail["POST /pulls/7/update"] = http.StatusInternalServerError
	if err := client.UpdateBranch(t.Context(), "owner/repo", 7); err == nil {
		t.Fatal("a failed update of a branch still behind counted as done")
	}
}

func TestUpdateBranchUsesTheRepositorysUpdateStyle(t *testing.T) {
	fake, client := newFakeGitea(t)
	fake.Pulls = []*fakePull{{Number: 7, Head: "b", HeadRepo: "owner/repo", MergeBase: "old"}}
	fake.UpdateStyle = "rebase"
	if err := client.UpdateBranch(t.Context(), "owner/repo", 7); err != nil {
		t.Fatal(err)
	}
}

func TestChecksReadEveryPageOfStatuses(t *testing.T) {
	fake, client := newFakeGitea(t)
	fake.Pulls = []*fakePull{{Number: 7, Head: "b", HeadSHA: "abc", HeadRepo: "owner/repo"}}
	for i := range 35 {
		fake.Statuses["abc"] = append(fake.Statuses["abc"], map[string]string{"context": "job " + strconv.Itoa(i), "status": "success"})
	}
	fake.Statuses["abc"][34]["status"] = "failure"
	checks, err := client.Checks(t.Context(), "owner/repo", 7)
	if err != nil || len(checks) != 35 || checks[34].State != forge.CheckFail {
		t.Fatalf("checks = %d, err = %v", len(checks), err)
	}
}

func TestChecksReadTheHeadsCommitStatuses(t *testing.T) {
	fake, client := newFakeGitea(t)
	fake.Pulls = []*fakePull{{Number: 7, Head: "b", HeadSHA: "abc", HeadRepo: "owner/repo"}}
	fake.Statuses["abc"] = []map[string]string{
		{"context": "ci / test", "status": "success", "target_url": "https://ci.example.test/1"},
		{"context": "ci / lint", "status": "pending"},
		{"context": "ci / build", "status": "failure"},
		{"context": "ci / vet", "status": "error"},
		{"context": "ci / docs", "status": "warning"},
		{"context": "ci / later", "status": "skipped"},
	}
	checks, err := client.Checks(t.Context(), "owner/repo", 7)
	if err != nil {
		t.Fatal(err)
	}
	want := []forge.Check{
		{Name: "ci / test", State: forge.CheckPass, Link: "https://ci.example.test/1"},
		{Name: "ci / lint", State: forge.CheckPending},
		{Name: "ci / build", State: forge.CheckFail},
		{Name: "ci / vet", State: forge.CheckFail},
		{Name: "ci / docs", State: forge.CheckFail},
		{Name: "ci / later", State: forge.CheckSkipped},
	}
	if !slices.Equal(checks, want) {
		t.Fatalf("checks = %+v", checks)
	}
}

func TestBehindBlocksAFastForwardOnlyMerge(t *testing.T) {
	fake, client := newFakeGitea(t)
	fake.Pulls = []*fakePull{{Number: 7, Head: "b", HeadRepo: "owner/repo", Mergeable: true, MergeBase: "old", Base: "main"}}
	fake.MergeStyle = "fast-forward-only"
	fake.FastForward = true
	if pr, err := client.PullRequest(t.Context(), "owner/repo", 7); err != nil || pr.MergeState != forge.MergeBehind {
		t.Fatalf("pr = %+v, err = %v", pr, err)
	}
}

func TestMergeUsesAnAllowedStyle(t *testing.T) {
	for _, style := range []string{"squash", "rebase"} {
		t.Run(style, func(t *testing.T) {
			fake, client := newFakeGitea(t)
			fake.Pulls = []*fakePull{{Number: 7, Head: "b", HeadSHA: "abc", HeadRepo: "owner/repo"}}
			// rebase is the default but not allowed, so merge is used.
			fake.MergeStyle = style
			sha, err := client.Merge(t.Context(), "owner/repo", 7, "abc")
			if style == "squash" && (err != nil || sha != "merged-abc") {
				t.Fatalf("sha = %q, err = %v", sha, err)
			}
			if style == "rebase" && (err == nil || !strings.Contains(err.Error(), "unexpected merge request")) {
				t.Fatalf("err = %v; want the fake to see merge, not rebase", err)
			}
		})
	}
}

func TestReviewsSkipThoseNotSubmitted(t *testing.T) {
	_, client := newFakeGitea(t)
	reviews, err := client.Reviews(t.Context(), "owner/repo", 7)
	if err != nil || len(reviews) != 1 || reviews[0].Login != "alice" || reviews[0].Bot || reviews[0].SubmittedAt.IsZero() {
		t.Fatalf("reviews = %+v, err = %v", reviews, err)
	}
}

func TestMeIsTheTokensUser(t *testing.T) {
	_, client := newFakeGitea(t)
	if login, err := client.Me(t.Context()); err != nil || login != "machinist-bot" {
		t.Fatalf("login = %q, err = %v", login, err)
	}
}

func TestRepositoryAccessAndIssue(t *testing.T) {
	fake, client := newFakeGitea(t)
	fake.Protected = true
	access, err := client.RepositoryAccess(t.Context(), "owner/repo")
	if err != nil || access != (forge.Access{DefaultBranch: "main", Protected: true, Admin: true}) {
		t.Fatalf("access = %+v, err = %v", access, err)
	}
	issue, err := client.Issue(t.Context(), "owner/repo", 3)
	if err != nil || issue != (forge.Issue{Title: "Fix it", Body: "Please."}) {
		t.Fatalf("issue = %+v, err = %v", issue, err)
	}
}

func TestCommitSplitsItsDiffByFile(t *testing.T) {
	fake, client := newFakeGitea(t)
	sha := strings.Repeat("ab", 20)
	fake.Parents[sha] = []string{strings.Repeat("CD", 20)}
	fake.Diffs[sha] = `diff --git a/main.go b/main.go
index 1111111..2222222 100644
--- a/main.go
+++ b/main.go
@@ -1,2 +1,2 @@
 package main
-var x = 1
+var x = 2
diff --git a/new.txt b/new.txt
new file mode 100644
index 0000000..3333333
--- /dev/null
+++ b/new.txt
@@ -0,0 +1 @@
+hello
diff --git a/gone.txt b/gone.txt
deleted file mode 100644
--- a/gone.txt
+++ /dev/null
@@ -1 +0,0 @@
-bye
diff --git a/old name.go b/new name.go
similarity index 90%
rename from old name.go
rename to new name.go
--- a/old name.go
+++ b/new name.go
@@ -1 +1 @@
-a
+b
diff --git a/logo.png b/logo.png
index 4444444..5555555 100644
Binary files a/logo.png and b/logo.png differ
`
	commit, err := client.Commit(t.Context(), "owner/repo", strings.ToUpper(sha))
	if err != nil {
		t.Fatal(err)
	}
	if commit.SHA != sha || len(commit.Parents) != 1 || commit.Parents[0].SHA != strings.Repeat("cd", 20) {
		t.Fatalf("commit = %+v", commit)
	}
	want := []forge.CommitFile{
		{Filename: "main.go", Status: "modified", Additions: 1, Deletions: 1, Changes: 2, Patch: "@@ -1,2 +1,2 @@\n package main\n-var x = 1\n+var x = 2"},
		{Filename: "new.txt", Status: "added", Additions: 1, Changes: 1, Patch: "@@ -0,0 +1 @@\n+hello"},
		{Filename: "gone.txt", Status: "removed", Deletions: 1, Changes: 1, Patch: "@@ -1 +0,0 @@\n-bye"},
		{Filename: "new name.go", PreviousFilename: "old name.go", Status: "renamed", Additions: 1, Deletions: 1, Changes: 2, Patch: "@@ -1 +1 @@\n-a\n+b"},
		{Filename: "logo.png", Status: "modified"},
	}
	if !slices.Equal(commit.Files, want) {
		t.Fatalf("files =\n%+v\nwant\n%+v", commit.Files, want)
	}
	if _, err := client.Commit(t.Context(), "owner/repo", "HEAD"); err == nil {
		t.Fatal("Commit accepted a ref that is not a SHA")
	}
}

func TestCommitTooLargeHasNoPatches(t *testing.T) {
	fake, client := newFakeGitea(t)
	sha := strings.Repeat("ab", 20)
	fake.Diffs[sha] = strings.Repeat("x", maxDiff+1)
	fake.Files[sha] = []map[string]string{{"filename": "big.txt", "status": "modified"}}
	commit, err := client.Commit(t.Context(), "owner/repo", sha)
	if err != nil || !slices.Equal(commit.Files, []forge.CommitFile{{Filename: "big.txt", Status: "modified"}}) {
		t.Fatalf("commit = %+v, err = %v", commit, err)
	}
}

func TestErrorsSayWhatGiteaAnswered(t *testing.T) {
	for _, test := range []struct {
		status int
		kind   forge.ErrorKind
	}{
		{http.StatusNotFound, forge.ErrorNotFound},
		{http.StatusForbidden, forge.ErrorRefused},
		{http.StatusConflict, forge.ErrorRefused},
		{http.StatusTooManyRequests, forge.ErrorRateLimit},
		{http.StatusBadGateway, forge.ErrorTransient},
	} {
		fake, client := newFakeGitea(t)
		fake.Fail["GET /issues"] = test.status
		_, err := client.Issue(t.Context(), "owner/repo", 3)
		var failure *Error
		if !errors.As(err, &failure) || forge.Classify(err) != test.kind || forge.Answer(err) != "refused GET /issues" || failure.Status != test.status {
			t.Errorf("HTTP %d: err = %v, kind = %s", test.status, err, forge.Classify(err))
		}
		if strings.Contains(err.Error(), fakeToken) {
			t.Errorf("the error shows the token: %v", err)
		}
	}
}

func TestAWrongTokenIsRefused(t *testing.T) {
	fake, _ := newFakeGitea(t)
	site, _ := forge.NewSite(forge.KindGitea, fake.server.URL+"/git")
	client, _ := New(site, "wrong", fake.server.Client())
	if _, err := client.Issue(t.Context(), "owner/repo", 3); !forge.IsPermanent(err) || forge.Answer(err) != "token is required" {
		t.Fatalf("err = %v", err)
	}
}

func TestUnreachableGiteaIsTransient(t *testing.T) {
	fake, client := newFakeGitea(t)
	fake.server.Close()
	if _, err := client.Issue(t.Context(), "owner/repo", 3); !forge.IsTransient(err) || strings.Contains(err.Error(), fakeToken) {
		t.Fatalf("err = %v", err)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	fake, client := newFakeGitea(t)
	fake.Fail["GET /issues"] = http.StatusFound
	if _, err := client.Issue(t.Context(), "owner/repo", 3); err == nil {
		t.Fatal("a redirect was followed")
	}
}

func TestRepositoryNamesAreChecked(t *testing.T) {
	_, client := newFakeGitea(t)
	for _, repository := range []string{"owner", "owner/repo/extra", "../repo", "owner/..", "owner/re po", "owner/re%2Fpo"} {
		if _, err := client.Issue(t.Context(), repository, 1); err == nil {
			t.Errorf("%q: no error", repository)
		}
	}
}
