package ghclient

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/fakegh"
)

func TestFindPRPrefersOpenAndIgnoresForks(t *testing.T) {
	github := fakegh.Install(t, "bot")
	client := New()
	if found, err := client.FindPR(t.Context(), "owner/repo", "machinist/t_1"); err != nil || found != nil {
		t.Fatalf("found = %+v, err = %v", found, err)
	}
	github.SetBranchPRs("machinist/t_1", []map[string]any{
		{"number": 9, "state": "OPEN", "isCrossRepository": true},
		{"number": 4, "state": "CLOSED", "isCrossRepository": false},
		{"number": 6, "state": "CLOSED", "isCrossRepository": false},
	})
	found, err := client.FindPR(t.Context(), "owner/repo", "machinist/t_1")
	if err != nil || found == nil || found.Number != 6 || found.State != StateClosed {
		t.Fatalf("found = %+v, err = %v", found, err)
	}
	github.SetBranchPRs("machinist/t_1", []map[string]any{
		{"number": 4, "state": "OPEN", "isCrossRepository": false},
		{"number": 6, "state": "CLOSED", "isCrossRepository": false},
	})
	if found, err = client.FindPR(t.Context(), "owner/repo", "machinist/t_1"); err != nil || found.Number != 4 {
		t.Fatalf("found = %+v, err = %v", found, err)
	}
	github.SetBranchPRs("machinist/t_1", []map[string]any{
		{"number": 4, "state": "MERGED", "isCrossRepository": false, "mergedAt": "2026-11-20T10:30:00Z", "closedAt": "2026-11-20T10:30:00Z", "createdAt": "2026-11-20T09:00:00Z", "mergeCommit": map[string]any{"oid": "deadbeef1234567890"}},
	})
	if found, err = client.FindPR(t.Context(), "owner/repo", "machinist/t_1"); err != nil || found.State != StateMerged || found.MergedAt.Format(time.RFC3339) != "2026-11-20T10:30:00Z" || found.CreatedAt.Format(time.RFC3339) != "2026-11-20T09:00:00Z" || found.MergeSHA != "deadbeef1234567890" {
		t.Fatalf("found = %+v, err = %v", found, err)
	}
	if calls := github.Calls(); !strings.Contains(calls[len(calls)-1], "mergeCommit") {
		t.Fatalf("FindPR call did not request mergeCommit: %s", calls[len(calls)-1])
	}
	// Non-merged PRs ignore any mergeCommit field and leave MergeSHA empty.
	github.SetBranchPRs("machinist/t_1", []map[string]any{
		{"number": 5, "state": "CLOSED", "isCrossRepository": false, "mergeCommit": map[string]any{"oid": "ignoredsha"}},
	})
	if found, err = client.FindPR(t.Context(), "owner/repo", "machinist/t_1"); err != nil || found.State != StateClosed || found.MergeSHA != "" {
		t.Fatalf("closed PR found = %+v, err = %v", found, err)
	}
}

func TestReviewsListsSubmittedReviewsOldestFirstAndMarksBots(t *testing.T) {
	github := fakegh.Install(t, "bot")
	github.SetReviews(7,
		map[string]any{"user": map[string]any{"login": "alice", "type": "User"}, "state": "APPROVED", "submitted_at": "2026-11-20T11:00:00Z"},
		map[string]any{"user": map[string]any{"login": "copilot-pull-request-reviewer[bot]", "type": "Bot"}, "state": "COMMENTED", "submitted_at": "2026-11-20T09:30:00Z"},
		map[string]any{"user": map[string]any{"login": "bob", "type": "User"}, "state": "PENDING"},
		map[string]any{"user": map[string]any{"login": "bob", "type": "User"}, "state": "CHANGES_REQUESTED", "submitted_at": "2026-11-20T10:00:00Z"},
	)
	reviews, err := New().Reviews(t.Context(), "owner/repo", 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(reviews) != 3 || reviews[0].Login != "copilot-pull-request-reviewer[bot]" || !reviews[0].Bot || reviews[1].Login != "bob" || reviews[1].Bot || reviews[2].Login != "alice" {
		t.Fatalf("reviews = %+v", reviews)
	}
	if calls := github.Calls(); !strings.Contains(calls[len(calls)-1], "repos/owner/repo/pulls/7/reviews") || !strings.Contains(calls[len(calls)-1], "--paginate") {
		t.Fatalf("calls = %v", calls)
	}
}

func TestPostCommentSendsBodyOnStdin(t *testing.T) {
	github := fakegh.Install(t, "bot")
	if err := New().PostComment(t.Context(), "owner/repo", 12, "Hello `there`\n$(whoami)"); err != nil {
		t.Fatal(err)
	}
	posted := github.Posted()
	if len(posted) != 1 || posted[0].Number != 12 || posted[0].Body != "Hello `there`\n$(whoami)" {
		t.Fatalf("posted = %+v", posted)
	}
}

func TestIssue(t *testing.T) {
	github := fakegh.Install(t, "machinist-bot")
	client := New()
	github.SetIssue(3, "Title", "Text")
	if issue, err := client.Issue(t.Context(), "owner/repo", 3); err != nil || issue.Title != "Title" || issue.Body != "Text" {
		t.Fatalf("issue = %+v, err = %v", issue, err)
	}
}

func TestErrorsAreClassifiedAndRedacted(t *testing.T) {
	github := fakegh.Install(t, "bot")
	client := New()
	for message, kind := range map[string]ErrorKind{
		"gh: Bad credentials (HTTP 401) ghp_abc123": ErrorAuth,
		"API rate limit exceeded":                   ErrorRateLimit,
		"gh: Too Many Requests (HTTP 429)":          ErrorRateLimit,
		"something else":                            ErrorCommand,
	} {
		github.Fail(message)
		_, err := client.Issue(t.Context(), "owner/repo", 1)
		var failure *Error
		if !errors.As(err, &failure) || failure.Kind != kind {
			t.Fatalf("%q: err = %v", message, err)
		}
		if strings.Contains(err.Error(), "ghp_abc123") {
			t.Fatalf("secret leaked: %v", err)
		}
	}
}

func TestTimeoutIsClassified(t *testing.T) {
	fakegh.Install(t, "bot")
	client := New()
	client.timeout = time.Nanosecond
	_, err := client.Issue(context.Background(), "owner/repo", 1)
	var failure *Error
	if !errors.As(err, &failure) || failure.Kind != ErrorTimeout {
		t.Fatalf("err = %v", err)
	}
}

func TestInvalidRepositoryNeverRunsGh(t *testing.T) {
	github := fakegh.Install(t, "bot")
	if _, err := New().Issue(t.Context(), "../evil/repo", 1); err == nil {
		t.Fatal("bad repository accepted")
	}
	if calls := github.Calls(); len(calls) != 0 {
		t.Fatalf("calls = %v", calls)
	}
}

func TestTokenScopes(t *testing.T) {
	for _, test := range []struct{ name, header, want string }{
		{"wide", " repo , delete_repo, admin:public_key ", "repo,delete_repo,admin:public_key"},
		{"narrow", "repo", "repo"},
		{"fine-grained", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			github := fakegh.Install(t, "bot")
			if test.header != "" {
				github.SetScopes(test.header)
			}
			scopes, err := New().TokenScopes(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(scopes, ","); got != test.want {
				t.Fatalf("scopes = %q, want %q", got, test.want)
			}
			if calls := github.Calls(); len(calls) != 1 || calls[0] != "api --method GET --include user" {
				t.Fatalf("calls = %v", calls)
			}
		})
	}
}

func TestWithTokenGivesEachCommandATokenForItsRepository(t *testing.T) {
	directory := t.TempDir()
	script := filepath.Join(directory, "gh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s %s' \"$GH_TOKEN\" \"$GITHUB_TOKEN\" > \""+directory+"/seen\"\necho '{}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_TOKEN", "ghp_broad")
	t.Setenv("GITHUB_TOKEN", "ghp_broad")
	asked := ""
	client := (&Client{executable: script, timeout: time.Minute}).WithToken(func(_ context.Context, repository string) (string, error) {
		asked = repository
		return "ghs_scoped", nil
	})
	if _, err := client.Issue(t.Context(), "owner/repo", 1); err != nil {
		t.Fatal(err)
	}
	if seen, _ := os.ReadFile(filepath.Join(directory, "seen")); string(seen) != "ghs_scoped " || asked != "owner/repo" {
		t.Fatalf("seen = %q for %q", seen, asked)
	}
	failing := (&Client{executable: script, timeout: time.Minute}).WithToken(func(context.Context, string) (string, error) {
		return "", errors.New("the GitHub App is not installed on owner/repo")
	})
	var ghError *Error
	if _, err := failing.Issue(t.Context(), "owner/repo", 1); !errors.As(err, &ghError) || ghError.Kind != ErrorAuth || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("error = %v", err)
	}
}

func TestRepositoryAccessReadsProtectionAndAdmin(t *testing.T) {
	github := fakegh.Install(t, "bot")
	client := New()
	if access, err := client.RepositoryAccess(t.Context(), "owner/repo"); err != nil || access != (Access{DefaultBranch: "main", Protected: true}) {
		t.Fatalf("access = %+v, err = %v", access, err)
	}
	github.SetAccess(false, true)
	if access, err := client.RepositoryAccess(t.Context(), "owner/repo"); err != nil || access != (Access{DefaultBranch: "main", Admin: true}) {
		t.Fatalf("access = %+v, err = %v", access, err)
	}
	if _, err := client.RepositoryAccess(t.Context(), "../repo"); err == nil {
		t.Fatal("an invalid repository was read")
	}
	github.Fail("gh: Not Found (HTTP 404)")
	if _, err := client.RepositoryAccess(t.Context(), "owner/repo"); !IsNotFound(err) {
		t.Fatalf("err = %v", err)
	}
}

func TestWatchingAPullRequest(t *testing.T) {
	github := fakegh.Install(t, "bot")
	github.SetBranchPR("machinist/t_1", 7, "OPEN", false)
	client := New()
	ctx := t.Context()
	pr, err := client.PullRequest(ctx, "owner/repo", 7)
	if err != nil || pr.Number != 7 || pr.State != StateOpen || pr.URL != "https://github.com/owner/repo/pull/7" || pr.MergeStateStatus != "CLEAN" || pr.HeadRefOid == "" || pr.BaseRefName != "main" || pr.BaseRefOid != "fakebase" {
		t.Fatalf("pr = %+v, err = %v", pr, err)
	}
	// gh exits 8 while checks are pending, and still prints them.
	github.SetChecks([]map[string]string{{"name": "test", "bucket": "pending", "link": "https://ci/1"}})
	checks, err := client.Checks(ctx, "owner/repo", 7)
	if err != nil || len(checks) != 1 || checks[0] != (Check{Name: "test", Bucket: "pending", Link: "https://ci/1"}) {
		t.Fatalf("checks = %+v, err = %v", checks, err)
	}
	github.SetNoChecks()
	if checks, err := client.Checks(ctx, "owner/repo", 7); err != nil || len(checks) != 0 {
		t.Fatalf("checks = %+v, err = %v", checks, err)
	}
	if err := client.UpdateBranch(ctx, "owner/repo", 7); err != nil {
		t.Fatal(err)
	}
	github.SetMergeSHA(7, "mergedsha777")
	mergeSHA, err := client.MergePR(ctx, "owner/repo", 7, "sha1")
	if err != nil {
		t.Fatal(err)
	}
	if mergeSHA != "mergedsha777" {
		t.Fatalf("mergeSHA = %q, want mergedsha777", mergeSHA)
	}
	if merged := github.Merged(); len(merged) != 1 || merged[0] != "7" {
		t.Fatalf("merged = %v", merged)
	}
	want := []string{
		"pr view 7 --repo owner/repo --json number,url,state,mergeStateStatus,headRefOid,baseRefName,baseRefOid",
		"pr checks 7 --repo owner/repo --json name,bucket,link",
		"pr checks 7 --repo owner/repo --json name,bucket,link",
		"pr update-branch 7 --repo owner/repo",
		"api --method GET repos/owner/repo",
		"pr merge 7 --repo owner/repo --merge --delete-branch --match-head-commit sha1",
		"pr view 7 --repo owner/repo --json mergeCommit",
	}
	if calls := github.Calls(); strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s", strings.Join(calls, "\n"))
	}
	github.Fail("gh: Server Error (HTTP 502)")
	if _, err := client.Checks(ctx, "owner/repo", 7); err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("err = %v", err)
	}
}

func TestMergePRUsesAMethodTheRepositoryAllows(t *testing.T) {
	github := fakegh.Install(t, "bot")
	github.SetBranchPR("machinist/t_1", 7, "OPEN", false)
	github.SetMergeSHA(7, "squashsha999")
	github.SetRepository(map[string]any{"allow_merge_commit": false, "allow_squash_merge": true, "allow_rebase_merge": true})
	mergeSHA, err := New().MergePR(t.Context(), "owner/repo", 7, "sha1")
	if err != nil {
		t.Fatal(err)
	}
	if mergeSHA != "squashsha999" {
		t.Fatalf("mergeSHA = %q, want squashsha999", mergeSHA)
	}
	calls := github.Calls()
	if len(calls) < 2 || !strings.Contains(calls[len(calls)-2], "pr merge 7 --repo owner/repo --squash ") {
		t.Fatalf("calls = %v", calls)
	}
	if calls[len(calls)-1] != "pr view 7 --repo owner/repo --json mergeCommit" {
		t.Fatalf("last call = %s", calls[len(calls)-1])
	}
}

func TestMergePRStillSucceedsWhenMergeCommitLookupFails(t *testing.T) {
	github := fakegh.Install(t, "bot")
	github.SetBranchPR("machinist/t_1", 7, "OPEN", false)
	github.FailOn("pr view", "gh: Bad Gateway (HTTP 502)")
	mergeSHA, err := New().MergePR(t.Context(), "owner/repo", 7, "sha1")
	if err != nil {
		t.Fatalf("MergePR err = %v, want nil when merge succeeded", err)
	}
	if mergeSHA != "" {
		t.Fatalf("mergeSHA = %q, want empty when lookup failed", mergeSHA)
	}
	if merged := github.Merged(); len(merged) != 1 || merged[0] != "7" {
		t.Fatalf("merged = %v", merged)
	}
}

func TestRateLimitAndPermanentClientErrorHelpers(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		rateLimit bool
		permanent bool
	}{
		{"nil", nil, false, false},
		{"400 bad request", &Error{Kind: ErrorCommand, Detail: "gh: Bad Request (HTTP 400)"}, false, true},
		{"401 auth", &Error{Kind: ErrorAuth, Detail: "gh: Bad credentials (HTTP 401)"}, false, false},
		{"403 locked", &Error{Kind: ErrorCommand, Detail: "gh: Issue is locked (HTTP 403)"}, false, true},
		{"403 rate limit", &Error{Kind: ErrorRateLimit, Detail: "gh: API rate limit exceeded (HTTP 403)"}, true, false},
		{"404 not found", &Error{Kind: ErrorCommand, Detail: "gh: Not Found (HTTP 404)"}, false, true},
		{"408 timeout", &Error{Kind: ErrorCommand, Detail: "gh: Request Timeout (HTTP 408)"}, false, false},
		{"410 gone", &Error{Kind: ErrorCommand, Detail: "gh: Gone (HTTP 410)"}, false, true},
		{"422 validation", &Error{Kind: ErrorCommand, Detail: "gh: Validation Failed (HTTP 422)"}, false, true},
		{"429 rate limit", &Error{Kind: ErrorRateLimit, Detail: "gh: Too Many Requests (HTTP 429)"}, true, false},
		{"502 gateway", &Error{Kind: ErrorCommand, Detail: "gh: Bad Gateway (HTTP 502)"}, false, false},
		{"plain rate limited", errors.New("rate limited"), true, false},
		{"plain 404", errors.New("gh: Not Found (HTTP 404)"), false, true},
		{"plain without status", errors.New("issue is locked"), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsRateLimit(tc.err); got != tc.rateLimit {
				t.Fatalf("IsRateLimit(%v) = %v, want %v", tc.err, got, tc.rateLimit)
			}
			if got := IsPermanentClientError(tc.err); got != tc.permanent {
				t.Fatalf("IsPermanentClientError(%v) = %v, want %v", tc.err, got, tc.permanent)
			}
		})
	}
}

func TestIsTransient(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"timeout killed subprocess", &Error{Kind: ErrorTimeout, Operation: "merge pull request", Detail: "signal: killed"}, true},
		{"rate limit", &Error{Kind: ErrorRateLimit, Operation: "merge pull request", Detail: "gh: API rate limit exceeded (HTTP 403)"}, true},
		{"auth failure", &Error{Kind: ErrorAuth, Operation: "get a token for o/r", Detail: "GitHub replied 422"}, true},
		{"context deadline", context.DeadlineExceeded, true},
		{"context canceled", context.Canceled, true},
		{"http 408", &Error{Kind: ErrorCommand, Detail: "gh: Request Timeout (HTTP 408)"}, true},
		{"http 429", &Error{Kind: ErrorCommand, Detail: "gh: Too Many Requests (HTTP 429)"}, true},
		{"http 502", &Error{Kind: ErrorCommand, Detail: "gh: Bad Gateway (HTTP 502)"}, true},
		{"http 503", &Error{Kind: ErrorCommand, Detail: "gh: Service Unavailable (HTTP 503)"}, true},
		{"network reset", &Error{Kind: ErrorCommand, Detail: "Post https://api.github.com/graphql: read tcp: connection reset by peer"}, true},
		{"network io timeout", &Error{Kind: ErrorCommand, Detail: "error connecting to api.github.com: i/o timeout"}, true},
		{"required review refusal", &Error{Kind: ErrorCommand, Detail: "Required review is missing"}, false},
		{"base branch modified", &Error{Kind: ErrorCommand, Detail: "Base branch was modified"}, false},
		{"merge conflict", &Error{Kind: ErrorCommand, Detail: "merge conflict between base and head"}, false},
		{"http 405 not mergeable", &Error{Kind: ErrorCommand, Detail: "gh: Pull Request is not mergeable (HTTP 405)"}, false},
		{"http 422 command error", &Error{Kind: ErrorCommand, Detail: "gh: Validation Failed (HTTP 422)"}, false},
		{"http 404", &Error{Kind: ErrorCommand, Detail: "gh: Not Found (HTTP 404)"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsTransient(tc.err); got != tc.want {
				t.Fatalf("IsTransient(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestSubprocessSemaphoreCancelsCleanlyWhenFull(t *testing.T) {
	fakegh.Install(t, "bot")
	client := New()
	client.sem = make(chan struct{}, 1)
	client.sem <- struct{}{} // occupy sole slot
	defer func() { <-client.sem }()

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err := client.Issue(ctx, "owner/repo", 1)
	var failure *Error
	if !errors.As(err, &failure) || failure.Kind != ErrorTimeout {
		t.Fatalf("expected timeout error while semaphore full, got: %v", err)
	}
}

func TestCappedStderrBufferBoundsMemoryWithoutWriteError(t *testing.T) {
	buf := cappedBuffer{limit: 16}
	n, err := buf.Write([]byte("0123456789"))
	if err != nil || n != 10 {
		t.Fatalf("first Write = (%d, %v), want (10, nil)", n, err)
	}
	n, err = buf.Write([]byte("ABCDEFGHIJKLMN"))
	if err != nil || n != 14 {
		t.Fatalf("overflow Write = (%d, %v), want (14, nil)", n, err)
	}
	if got := string(buf.Bytes()); got != "0123456789ABCDEF" {
		t.Fatalf("Bytes() = %q, want %q", got, "0123456789ABCDEF")
	}
}

func TestCommunityRepository(t *testing.T) {
	for _, repo := range []string{"owner/.github", "owner/.hidden", "owner/.github/extra", ".github/repo", "owner/..", "owner/.github.."} {
		if err := validRepository(repo); (err == nil) != (repo == "owner/.github") {
			t.Errorf("%q: %v", repo, err)
		}
	}
}

func TestCommitReadsParentsAndFilePatches(t *testing.T) {
	gh := fakegh.Install(t, "bot")
	client := New()

	sha := "0123456789abcdef0123456789abcdef01234567"
	parent := "fedcba9876543210fedcba9876543210fedcba98"
	gh.SetCommit(sha, map[string]any{
		"sha":     strings.ToUpper(sha),
		"parents": []map[string]string{{"sha": strings.ToUpper(parent)}},
		"files": []map[string]any{
			{
				"filename":  "a.go",
				"status":    "modified",
				"additions": 1,
				"deletions": 0,
				"changes":   1,
				"patch":     "@@ -1 +1,2 @@\n package a\n+// added",
			},
		},
	})

	commit, err := client.Commit(t.Context(), "owner/repo", strings.ToUpper(sha))
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if commit.SHA != sha || len(commit.Parents) != 1 || commit.Parents[0].SHA != parent {
		t.Fatalf("commit = %+v", commit)
	}
	if len(commit.Files) != 1 || commit.Files[0].Filename != "a.go" || !strings.Contains(commit.Files[0].Patch, "+// added") {
		t.Fatalf("files = %+v", commit.Files)
	}

	if _, err := client.Commit(t.Context(), "owner/repo", "not-a-sha"); err == nil {
		t.Fatal("expected error for invalid SHA")
	}
	if _, err := client.Commit(t.Context(), "owner/repo", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"); !IsNotFound(err) {
		t.Fatalf("missing commit error = %v, want NotFound", err)
	}
}

func TestCheckReadErrorDiscardsPartialJSON(t *testing.T) {
	for _, message := range []string{
		"GraphQL: Resource not accessible by personal access token (node.statusCheckRollup.nodes.0.commit.statusCheckRollup.contexts.nodes.0)",
		"gh: API rate limit exceeded (HTTP 403)",
		"gh: Server Error (HTTP 502)",
	} {
		t.Run(message, func(t *testing.T) {
			script := filepath.Join(t.TempDir(), "gh")
			body := "#!/bin/sh\nprintf '%s\\n' '[{\"name\":\"one\",\"bucket\":\"pass\"}]'\nprintf '%s\\n' '" + message + "' >&2\nexit 1\n"
			if err := os.WriteFile(script, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
			client := &Client{executable: script, timeout: time.Minute}
			checks, err := client.Checks(t.Context(), "owner/repo", 7)
			if err == nil || len(checks) != 0 {
				t.Fatalf("incomplete check output was accepted: checks=%+v err=%v", checks, err)
			}
		})
	}
}

func TestCheckOutputMustAgreeWithProcessResult(t *testing.T) {
	for _, tc := range []struct {
		name, body, stderr string
		exit               string
		wantErr            bool
	}{
		{"generic API error with passing partial output", `[{"name":"one","bucket":"pass"}]`, "GraphQL: Something went wrong while executing your query", "1", true},
		{"404 with passing partial output", `[{"name":"one","bucket":"pass"}]`, "gh: Not Found (HTTP 404)", "1", true},
		{"generic API error with empty output array", `[]`, "GraphQL: Something went wrong while executing your query", "1", true},
		{"failure exit with only passing output", `[{"name":"one","bucket":"pass"}]`, "", "1", true},
		{"pending exit with only passing output", `[{"name":"one","bucket":"pass"}]`, "", "8", true},
		{"API error with failed partial output", `[{"name":"one","bucket":"fail"}]`, "GraphQL: Something went wrong while executing your query", "1", true},
		{"valid passing result", `[{"name":"one","bucket":"pass"}]`, "", "0", false},
		{"valid pending result", `[{"name":"one","bucket":"pending"}]`, "", "8", false},
		{"valid failed result", `[{"name":"one","bucket":"fail"}]`, "", "1", false},
		{"valid canceled result", `[{"name":"one","bucket":"cancel"}]`, "", "1", false},
		{"valid modern JSON failed result", `[{"name":"one","bucket":"fail"}]`, "", "0", false},
		{"invalid bucket", `[{"name":"one","bucket":"unknown"}]`, "", "0", true},
		{"null not a check list", `null`, "", "0", true},
		{"valid empty list", `[]`, "", "0", false},
		{"valid mixed failed and pending result", `[{"name":"one","bucket":"fail"},{"name":"two","bucket":"pending"}]`, "", "1", false},
		{"explicit no checks", "", "no checks reported on the branch", "1", false},
		{"contradictory no checks error", `[{"name":"one","bucket":"pass"}]`, "no checks reported on the branch", "1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := filepath.Join(t.TempDir(), "gh")
			body := "#!/bin/sh\nprintf '%s' '" + tc.body + "'\nprintf '%s' '" + tc.stderr + "' >&2\nexit " + tc.exit + "\n"
			if err := os.WriteFile(script, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
			client := &Client{executable: script, timeout: time.Minute}
			checks, err := client.Checks(t.Context(), "owner/repo", 7)
			if (err != nil) != tc.wantErr || (tc.wantErr && len(checks) != 0) {
				t.Fatalf("checks=%+v err=%v wantErr=%v", checks, err, tc.wantErr)
			}
		})
	}
}

func TestBranchProtection(t *testing.T) {
	github := fakegh.Install(t, "bot")
	t.Setenv("GH_TOKEN", "ghp_user")
	client := New()
	ctx := t.Context()
	const rules = `[[{"type":"merge_queue"}],[{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":true,"required_status_checks":[{"context":"lint"}]}}]]`
	github.SetProtection(rules, `{"required_status_checks":{"contexts":["build"],"checks":[{"context":"build"},{"context":"test"}]}}`)
	github.SetAccess(true, true)
	get := func() (Protection, error) { return client.BranchProtection(ctx, "owner/repo", "release/v1") }
	got, err := get()
	if err != nil || !got.Protected || !got.Strict || !got.MergeQueue || !got.AdminBypass || !slices.Equal(got.RequiredChecks, []string{"build", "lint", "test"}) {
		t.Fatalf("combined protection = %+v, %v", got, err)
	}
	calls := strings.Join(github.Calls(), "\n")
	if !strings.Contains(calls, "rules/branches/release%2Fv1 --paginate --slurp") || !strings.Contains(calls, "branches/release%2Fv1/protection") {
		t.Fatalf("calls = %s", calls)
	}
	github.SetAccess(true, false)
	github.FailOn("/protection", "gh: Not Found (HTTP 404)")
	got, err = get()
	if err != nil || !got.Protected || !got.Strict || !got.MergeQueue || got.AdminBypass || !slices.Equal(got.RequiredChecks, []string{"lint"}) {
		t.Fatalf("rules only = %+v, %v", got, err)
	}
	github.SetProtection("[[]]", `{}`)
	if got, err = get(); err != nil || got.Protected {
		t.Fatalf("unprotected = %+v, %v", got, err)
	}
	github.Recover()
	github.SetAccess(true, true)
	github.SetProtection("[[]]", `{"required_status_checks":{"strict":true,"contexts":["build"]},"enforce_admins":{"enabled":true}}`)
	if got, err = get(); err != nil || !got.Strict || got.AdminBypass || !slices.Equal(got.RequiredChecks, []string{"build"}) {
		t.Fatalf("classic only = %+v, %v", got, err)
	}
	for _, pattern := range []string{"/rules/branches/", "/protection"} {
		github.FailOn(pattern, "gh: Forbidden (HTTP 403)")
		if _, err = get(); err == nil {
			t.Fatalf("ignored %s error", pattern)
		}
	}
	github.FailOn("/rules/branches/", "gh: Not Found (HTTP 404)")
	if _, err := get(); err == nil {
		t.Fatal("ignored missing rules endpoint")
	}
	github.Recover()
	github.SetProtection(rules, "null")
	if _, err := get(); err == nil {
		t.Fatal("ignored malformed classic protection")
	}
	github.SetProtection(rules, `{}`)
	github.SetRepository(map[string]any{})
	if _, err = get(); err == nil {
		t.Fatal("accepted unknown admin permissions")
	}
}

func TestSkippedCheckIsNotAPass(t *testing.T) {
	github := fakegh.Install(t, "bot")
	github.SetChecks([]map[string]string{{"name": "test", "bucket": "skipping"}})
	checks, err := New().Checks(t.Context(), "owner/repo", 7)
	if err != nil || len(checks) != 1 || checks[0].Bucket != "skipping" {
		t.Fatalf("checks=%v err=%v", checks, err)
	}
}

func TestBranchProtectionInstallationToken(t *testing.T) {
	github := fakegh.Install(t, "bot")
	github.SetRepository(map[string]any{"default_branch": "main"})
	const rules = `[[{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":true,"required_status_checks":[{"context":"test"}]}}]]`
	github.SetProtection(rules, "{}")
	github.FailOn("/protection", "gh: Resource not accessible by integration (HTTP 403)")
	client := New().WithToken(func(context.Context, string) (string, error) { return "ghs_scoped", nil })
	get := func() (Protection, error) { return client.BranchProtection(t.Context(), "owner/repo", "main") }
	got, err := get()
	if err != nil || !got.Protected || !got.Strict || got.AdminBypass || !slices.Equal(got.RequiredChecks, []string{"test"}) {
		t.Fatalf("installation protection = %+v, %v", got, err)
	}
	github.FailOn("/protection", "gh: API rate limit exceeded (HTTP 403)")
	if _, err := get(); !IsRateLimit(err) {
		t.Fatalf("rate limit masked by ruleset: %v", err)
	}
	github.FailOn("/protection", "gh: Forbidden (HTTP 403)")
	github.SetProtection("[[]]", "{}")
	if _, err := get(); err == nil {
		t.Fatal("allowed inaccessible protection without rules")
	}
	github.SetProtection(rules, "{}")
	for _, permissions := range []any{map[string]bool{}, nil} {
		github.SetRepository(map[string]any{"permissions": permissions})
		if _, err := get(); err == nil {
			t.Fatalf("accepted incomplete permissions: %v", permissions)
		}
	}
	github.SetRepository(map[string]any{})
	client.WithToken(func(context.Context, string) (string, error) { return "ghp_user", nil })
	if _, err := get(); err == nil {
		t.Fatal("accepted missing permissions for user token")
	}
}

func TestClassicEnforcementCannotProveRulesetAdminEnforcement(t *testing.T) {
	github := fakegh.Install(t, "bot")
	github.SetAccess(true, true)
	github.SetProtection(`[[{"type":"pull_request"}]]`, `{"required_status_checks":{"strict":true,"contexts":["test"]},"enforce_admins":{"enabled":true}}`)
	got, err := New().BranchProtection(t.Context(), "owner/repo", "main")
	if err != nil || !got.AdminBypass {
		t.Fatalf("mixed protection = %+v, %v", got, err)
	}
}

func TestCommitChecksUsesExactSHAAndLatestStatuses(t *testing.T) {
	github := fakegh.Install(t, "bot")
	client := New()
	sha := strings.Repeat("b", 40)
	github.SetCommitChecks(`[{"check_runs":[{"name":"unit","status":"completed","conclusion":"success"}]},{"check_runs":[{"name":"lint","status":"completed","conclusion":"skipped"},{"name":"integration","status":"in_progress"},{"name":"build","status":"completed","conclusion":"cancelled"}]}]`, `[[{"context":"deploy","state":"failure","target_url":"https://ci.test/failure"}],[{"context":"deploy","state":"success"}]]`)
	got, err := client.CommitChecks(t.Context(), "owner/repo", sha)
	want := []Check{{Name: "unit", Bucket: "pass"}, {Name: "lint", Bucket: "skipping"}, {Name: "integration", Bucket: "pending"}, {Name: "build", Bucket: "cancel"}, {Name: "deploy", Bucket: "fail", Link: "https://ci.test/failure"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("checks=%+v err=%v", got, err)
	}
	for _, suffix := range []string{"check-runs", "statuses"} {
		if !strings.Contains(strings.Join(github.Calls(), " "), "/commits/"+sha+"/"+suffix) {
			t.Fatal(github.Calls())
		}
	}
	github.SetCommitChecks(`[{"check_runs":[]}]`, `[null]`)
	if _, err := client.CommitChecks(t.Context(), "owner/repo", sha); err == nil {
		t.Fatal("accepted incomplete response")
	}
}
