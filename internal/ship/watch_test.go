package ship

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeGitHub is one pull request. Each look reads views and checks from the
// front of their lists, and the last entry repeats.
type fakeGitHub struct {
	protection    *Protection
	protectionErr error
	target        string
	views         []PullRequest
	checks        [][]Check
	// refuse is what GitHub answers to each merge; "" merges.
	refuse     []string
	mergeSHA   string
	mergeErr   error
	updateErr  error
	readErr    error
	readErrs   []error
	merged     []string // the head commits merges named
	updates    int
	viewCount  int
	checkCount int
}

func (f *fakeGitHub) PullRequest(context.Context) (PullRequest, error) {
	if f.readErr != nil {
		return PullRequest{}, f.readErr
	}
	if f.viewCount < len(f.readErrs) && f.readErrs[f.viewCount] != nil {
		err := f.readErrs[f.viewCount]
		f.viewCount++
		return PullRequest{}, err
	}
	pr := f.views[min(f.viewCount, len(f.views)-1)]
	f.viewCount++
	return pr, nil
}

func (f *fakeGitHub) Checks(context.Context) ([]Check, error) {
	checks := f.checks[min(f.checkCount, len(f.checks)-1)]
	f.checkCount++
	return checks, nil
}

func (f *fakeGitHub) BranchProtection(_ context.Context, branch string) (Protection, error) {
	f.target = branch
	if f.protection != nil {
		return *f.protection, f.protectionErr
	}
	return Protection{Protected: true, Strict: true, RequiredChecks: []string{"test"}}, f.protectionErr
}

func (f *fakeGitHub) Merge(_ context.Context, head string) (string, error) {
	attempt := len(f.merged)
	f.merged = append(f.merged, head)
	if f.mergeErr != nil {
		return "", f.mergeErr
	}
	if len(f.refuse) > 0 {
		if answer := f.refuse[min(attempt, len(f.refuse)-1)]; answer != "" {
			return "", errors.New(answer)
		}
	}
	return f.mergeSHA, nil
}

func (f *fakeGitHub) UpdateBranch(context.Context) error {
	f.updates++
	return f.updateErr
}

func open(head, mergeState string) PullRequest {
	return PullRequest{Number: 7, URL: "https://github.com/o/r/pull/7", State: "OPEN", MergeStateStatus: mergeState, HeadRefOid: head, BaseRefName: "main", BaseRefOid: "base"}
}

var (
	passed  = []Check{{Name: "test", Bucket: "pass"}, {Name: "lint", Bucket: "skipping"}}
	running = []Check{{Name: "test", Bucket: "pending"}, {Name: "lint", Bucket: "pass"}}
	start   = time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)
)

func reviewedWatch() Watch {
	return Watch{Since: start, Head: "sha1", ReviewHeadSHA: "sha1", ReviewBaseSHA: "base"}
}

func look(t *testing.T, github *fakeGitHub, watch Watch, now time.Time) Look {
	t.Helper()
	got, err := LookOnce(t.Context(), github, watch, now)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestLookMergesTheCheckedHeadOnceEveryCheckPassed(t *testing.T) {
	github := &fakeGitHub{views: []PullRequest{open("sha1", "CLEAN")}, checks: [][]Check{running, passed}, mergeSHA: "landedsha123"}
	watch := reviewedWatch()
	first := look(t, github, watch, start.Add(time.Minute))
	if first.Outcome != Waiting || len(github.merged) != 0 {
		t.Fatalf("first look = %+v, merged %v", first, github.merged)
	}
	second := look(t, github, first.Watch, start.Add(2*time.Minute))
	if second.Outcome != Merged || second.MergeSHA != "landedsha123" || second.Message != "Merged: https://github.com/o/r/pull/7" || !slices.Equal(github.merged, []string{"sha1"}) {
		t.Fatalf("second look = %+v, merged %v", second, github.merged)
	}
}

func TestLookFailsOnAFailedCheckEvenWhenTheChangeStaysOpen(t *testing.T) {
	for _, hold := range []string{"", "auto-merge is off"} {
		github := &fakeGitHub{views: []PullRequest{open("sha1", "CLEAN")}, checks: [][]Check{{{Name: "lint", Bucket: "pass"}, {Name: "test", Bucket: "fail", Link: "https://ci/2"}}}}
		got := look(t, github, Watch{Hold: hold, Since: start, Head: "sha1", ReviewHeadSHA: "sha1", ReviewBaseSHA: "base"}, start)
		if got.Outcome != CheckFailed || got.Message != `Left open: check "test" failed: https://ci/2. https://github.com/o/r/pull/7` || len(github.merged) != 0 {
			t.Fatalf("hold %q: look = %+v, merged %v", hold, got, github.merged)
		}
	}
	cancelled := &fakeGitHub{views: []PullRequest{open("sha1", "CLEAN")}, checks: [][]Check{{{Name: "test", Bucket: "cancel"}}}}
	if got := look(t, cancelled, reviewedWatch(), start); got.Outcome != CheckFailed {
		t.Fatalf("a cancelled check: %+v", got)
	}
}

func TestLookLeavesAHeldPullRequestOpenOnceChecksPass(t *testing.T) {
	github := &fakeGitHub{views: []PullRequest{open("sha1", "CLEAN")}, checks: [][]Check{passed}}
	got := look(t, github, Watch{Hold: "auto-merge is off", Since: start, Head: "sha1"}, start)
	// The run's result already said why, so nothing more is said.
	if got.Outcome != LeftOpen || got.Message != "" || len(github.merged) != 0 {
		t.Fatalf("look = %+v, merged %v", got, github.merged)
	}
}

func TestLookWaitsForChecksToStartThenLeavesOpenWithoutAny(t *testing.T) {
	github := &fakeGitHub{views: []PullRequest{open("sha1", "CLEAN")}, checks: [][]Check{nil}}
	if got := look(t, github, reviewedWatch(), start.Add(StartGrace-time.Second)); got.Outcome != Waiting || len(github.merged) != 0 {
		t.Fatalf("early look = %+v", got)
	}
	if got := look(t, github, reviewedWatch(), start.Add(StartGrace)); got.Outcome != LeftOpen || len(github.merged) != 0 {
		t.Fatalf("late look = %+v", got)
	}
}

func TestLookUpdatesABranchButRequiresFreshReview(t *testing.T) {
	github := &fakeGitHub{
		views:  []PullRequest{open("sha1", "BEHIND"), open("sha1", "CLEAN"), open("sha2", "CLEAN")},
		checks: [][]Check{passed, {{Name: "lint", Bucket: "pass"}}, running, passed},
	}
	now := start
	got := look(t, github, reviewedWatch(), now)
	if got.Outcome != Waiting || github.updates != 1 || got.Watch.OldHead != "sha1" || got.Watch.Head != "sha1" || got.Watch.Updates != 1 || !slices.Equal(got.Watch.Seen, []string{"test", "lint"}) {
		t.Fatalf("first look = %+v, updates %d", got, github.updates)
	}
	// GitHub still reports the old head, whose checks passed: no merge.
	now = now.Add(time.Minute)
	if got = look(t, github, got.Watch, now); got.Outcome != Waiting || github.checkCount != 1 {
		t.Fatalf("look at the old head = %+v", got)
	}
	// Neither an update nor a racing push inherits the old review.
	got = look(t, github, got.Watch, now.Add(time.Minute))
	if got.Outcome != LeftOpen || got.Steward != nil || !strings.Contains(got.Message, "fresh review") || len(github.merged) != 0 || github.checkCount != 1 {
		t.Fatalf("new head = %+v, merged %v", got, github.merged)
	}
}

func TestLookLeavesItOpenWhenTheHeadDoesNotMoveAfterAnUpdate(t *testing.T) {
	github := &fakeGitHub{views: []PullRequest{open("sha1", "CLEAN")}, checks: [][]Check{passed}}
	watch := Watch{Since: start, Head: "sha1", OldHead: "sha1", Seen: []string{"test"}, Updates: 1}
	if got := look(t, github, watch, start.Add(time.Minute)); got.Outcome != Waiting {
		t.Fatalf("early look = %+v", got)
	}
	got := look(t, github, watch, start.Add(StartGrace))
	if got.Outcome != LeftOpen || got.Message != "Left open: the pull request did not move to the updated branch. https://github.com/o/r/pull/7" || len(github.merged) != 0 {
		t.Fatalf("look = %+v", got)
	}
}

func TestLookLeavesItOpenWhenACheckDoesNotComeBackAfterAnUpdate(t *testing.T) {
	github := &fakeGitHub{protection: &Protection{Protected: true, Strict: true, RequiredChecks: []string{"check"}},
		views: []PullRequest{open("sha2", "CLEAN")}, checks: [][]Check{{{Name: "lint", Bucket: "pass"}}}}
	watch := Watch{Since: start, Head: "sha2", ReviewHeadSHA: "sha2", ReviewBaseSHA: "base", Seen: []string{"test", "lint"}, Updates: 1}
	if got := look(t, github, watch, start.Add(time.Minute)); got.Outcome != Waiting {
		t.Fatalf("early look = %+v", got)
	}
	got := look(t, github, watch, start.Add(StartGrace))
	if got.Outcome != LeftOpen || !strings.Contains(got.Message, `the checks "test" did not start on the updated branch`) || len(github.merged) != 0 {
		t.Fatalf("look = %+v", got)
	}
}

func TestLookWaitsForDependentAggregatorCheckWhileUpstreamChecksRunPastStartGrace(t *testing.T) {
	// Upstream checks run longer than StartGrace (e.g. 4 minutes) before the
	// dependent "check" aggregator job registers. LookOnce must keep waiting
	// while upstream checks are pending and only start the missing-check grace
	// window once pending checks finish.
	github := &fakeGitHub{
		protection: &Protection{Protected: true, Strict: true, RequiredChecks: []string{"check"}},
		views:      []PullRequest{open("sha2", "CLEAN")},
		checks: [][]Check{
			{{Name: "Linux checks", Bucket: "pending"}, {Name: "macOS checks", Bucket: "pass"}},
			{{Name: "Linux checks", Bucket: "pending"}, {Name: "macOS checks", Bucket: "pass"}},
			{{Name: "Linux checks", Bucket: "pass"}, {Name: "macOS checks", Bucket: "pass"}},
			{{Name: "Linux checks", Bucket: "pass"}, {Name: "macOS checks", Bucket: "pass"}, {Name: "check", Bucket: "pass"}},
		},
	}
	watch := Watch{Since: start, Seen: []string{"Linux checks", "macOS checks", "check"}, Head: "sha2", ReviewHeadSHA: "sha2", ReviewBaseSHA: "base", Updates: 1}

	// Past StartGrace (3m and 4m), Linux checks is still pending: keep waiting and advance Since.
	t1 := start.Add(3 * time.Minute)
	got := look(t, github, watch, t1)
	if got.Outcome != Waiting || !got.Watch.Since.Equal(t1) || len(github.merged) != 0 {
		t.Fatalf("look at 3m = %+v, want Waiting with Since=%v", got, t1)
	}
	t2 := start.Add(4 * time.Minute)
	got = look(t, github, got.Watch, t2)
	if got.Outcome != Waiting || !got.Watch.Since.Equal(t2) || len(github.merged) != 0 {
		t.Fatalf("look at 4m = %+v, want Waiting with Since=%v", got, t2)
	}

	// At 5m, Linux checks just passed and "check" has not appeared yet (1m since t2 < StartGrace): keep waiting.
	t3 := start.Add(5 * time.Minute)
	got = look(t, github, got.Watch, t3)
	if got.Outcome != Waiting || len(github.merged) != 0 {
		t.Fatalf("look at 5m = %+v, want Waiting", got)
	}

	// At 5m10s, "check" starts and passes: merge!
	t4 := start.Add(5*time.Minute + 10*time.Second)
	got = look(t, github, got.Watch, t4)
	if got.Outcome != Merged || !slices.Equal(github.merged, []string{"sha2"}) {
		t.Fatalf("look at 5m10s = %+v, merged %v", got, github.merged)
	}
}

func TestLookStillFailsIfMissingCheckNeverStartsAfterUpstreamChecksFinish(t *testing.T) {
	github := &fakeGitHub{
		protection: &Protection{Protected: true, Strict: true, RequiredChecks: []string{"check"}},
		views:      []PullRequest{open("sha2", "CLEAN")},
		checks: [][]Check{
			{{Name: "Linux checks", Bucket: "pending"}},
			{{Name: "Linux checks", Bucket: "pass"}},
			{{Name: "Linux checks", Bucket: "pass"}},
		},
	}
	watch := Watch{Since: start, Seen: []string{"Linux checks", "check"}, Head: "sha2", ReviewHeadSHA: "sha2", ReviewBaseSHA: "base", Updates: 1}

	// Still pending at 4m: refreshes Since to 4m.
	t1 := start.Add(4 * time.Minute)
	got := look(t, github, watch, t1)
	if got.Outcome != Waiting || !got.Watch.Since.Equal(t1) {
		t.Fatalf("look at 4m = %+v", got)
	}
	// Finished at 5m, missing "check", within StartGrace of 4m: keeps waiting.
	t2 := start.Add(5 * time.Minute)
	got = look(t, github, got.Watch, t2)
	if got.Outcome != Waiting {
		t.Fatalf("look at 5m = %+v, want Waiting", got)
	}
	// At 4m + StartGrace, "check" still never appeared: leaves PR open.
	t3 := t1.Add(StartGrace)
	got = look(t, github, got.Watch, t3)
	if got.Outcome != LeftOpen || !strings.Contains(got.Message, `the checks "check" did not start on the updated branch`) || len(github.merged) != 0 {
		t.Fatalf("look at grace expiry = %+v", got)
	}
}

func TestLookLeavesItOpenWhenGitHubRefusesTheMerge(t *testing.T) {
	github := &fakeGitHub{views: []PullRequest{open("sha1", "CLEAN")}, checks: [][]Check{passed}, refuse: []string{"Required review is missing"}}
	got := look(t, github, reviewedWatch(), start)
	if got.Outcome != LeftOpen || got.Message != "Left open: GitHub refused the merge: Required review is missing. https://github.com/o/r/pull/7" {
		t.Fatalf("look = %+v", got)
	}
}

func TestLookUpdatesTheBranchWhenAnotherMergeLandsFirst(t *testing.T) {
	github := &fakeGitHub{views: []PullRequest{open("sha1", "CLEAN"), open("sha1", "BEHIND")}, checks: [][]Check{passed}, refuse: []string{"Base branch was modified"}}
	got := look(t, github, reviewedWatch(), start)
	if got.Outcome != Waiting || github.updates != 1 || got.Watch.OldHead != "sha1" {
		t.Fatalf("look = %+v, updates %d", got, github.updates)
	}
}

func TestLookGivesUpWhenTheBranchKeepsFallingBehind(t *testing.T) {
	github := &fakeGitHub{views: []PullRequest{open("sha4", "BEHIND")}, checks: [][]Check{passed}}
	got := look(t, github, Watch{Since: start, Head: "sha4", ReviewHeadSHA: "sha4", ReviewBaseSHA: "base", Seen: []string{"test", "lint"}, Updates: 3}, start)
	if got.Outcome != LeftOpen || !strings.Contains(got.Message, "fell behind the base branch three times") || github.updates != 0 {
		t.Fatalf("look = %+v, updates %d", got, github.updates)
	}
	custom := look(t, github, Watch{Since: start, Head: "sha4", ReviewHeadSHA: "sha4", ReviewBaseSHA: "base", Seen: []string{"test", "lint"}, Updates: 3, BaseBranch: "release/1.2"}, start)
	if custom.Outcome != LeftOpen || !strings.Contains(custom.Message, `fell behind base branch "release/1.2" three times`) || github.updates != 0 {
		t.Fatalf("custom look = %+v, updates %d", custom, github.updates)
	}
}

func TestLookLeavesItOpenWhenTheBranchCannotBeUpdated(t *testing.T) {
	github := &fakeGitHub{views: []PullRequest{open("sha1", "BEHIND")}, checks: [][]Check{passed}, updateErr: errors.New("merge conflict between base and head")}
	got := look(t, github, reviewedWatch(), start)
	if got.Outcome != LeftOpen || !strings.Contains(got.Message, "GitHub could not update the branch: merge conflict") {
		t.Fatalf("look = %+v", got)
	}
}

func TestLookLeavesAPullRequestAPersonSettledToTheWatcher(t *testing.T) {
	merged := open("sha1", "CLEAN")
	merged.State = "MERGED"
	github := &fakeGitHub{views: []PullRequest{merged}, checks: [][]Check{passed}}
	if got := look(t, github, reviewedWatch(), start); got.Outcome != Settled || github.checkCount != 0 {
		t.Fatalf("look = %+v", got)
	}
}

func TestLookReturnsAReadErrorSoTheWatcherBacksOff(t *testing.T) {
	github := &fakeGitHub{readErr: errors.New("rate limit")}
	if _, err := LookOnce(t.Context(), github, reviewedWatch(), start); err == nil {
		t.Fatal("no error")
	}
}

// A commit pushed after the review never merges, even once its checks pass.
func TestLookLeavesItOpenWhenACommitIsPushedAfterTheReview(t *testing.T) {
	github := &fakeGitHub{views: []PullRequest{open("sha1", "CLEAN"), open("sha9", "CLEAN")}, checks: [][]Check{running, passed}}
	first := look(t, github, reviewedWatch(), start)
	if first.Outcome != Waiting {
		t.Fatalf("first look = %+v", first)
	}
	got := look(t, github, first.Watch, start.Add(time.Minute))
	if got.Outcome != LeftOpen || got.Message != "Left open: the branch has commits pushed after the review. https://github.com/o/r/pull/7" || len(github.merged) != 0 {
		t.Fatalf("look = %+v, merged %v", got, github.merged)
	}
}

// A commit pushed while GitHub refuses the merge is not brought up to date
// and merged later.
func TestLookDoesNotUpdateABranchWithACommitPushedAfterTheReview(t *testing.T) {
	github := &fakeGitHub{views: []PullRequest{open("sha1", "CLEAN"), open("sha9", "BEHIND")}, checks: [][]Check{passed}, refuse: []string{"Head branch was modified"}}
	got := look(t, github, reviewedWatch(), start)
	if got.Outcome != LeftOpen || !strings.Contains(got.Message, "commits pushed after the review") || github.updates != 0 || !slices.Equal(github.merged, []string{"sha1"}) {
		t.Fatalf("look = %+v, updates %d, merged %v", got, github.updates, github.merged)
	}
}

// Transient merge failures (such as a subprocess timeout or rate limit) return
// an error so the watcher keeps shipping and retries on the next poll instead
// of permanently leaving the pull request open.
func TestLookReturnsTransientMergeErrorsForRetry(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"transient wrapper", &TransientError{Err: errors.New("gh merge pull request failed (timeout): signal: killed")}},
		{"context deadline", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := &fakeGitHub{views: []PullRequest{open("sha1", "CLEAN")}, checks: [][]Check{passed}, mergeErr: tc.err}
			got, err := LookOnce(t.Context(), github, reviewedWatch(), start)
			if err == nil {
				t.Fatalf("LookOnce returned outcome %+v with nil error, want transient error", got)
			}
			if !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}
			if github.viewCount != 1 {
				t.Fatalf("viewCount = %d, want 1 (should not re-read PR as a refusal)", github.viewCount)
			}
		})
	}
}

func TestLookReturnsTransientUpdateBranchErrorsForRetry(t *testing.T) {
	want := &TransientError{Err: errors.New("gh update branch failed (timeout): signal: killed")}
	github := &fakeGitHub{views: []PullRequest{open("sha1", "BEHIND")}, checks: [][]Check{passed}, updateErr: want}
	got, err := LookOnce(t.Context(), github, reviewedWatch(), start)
	if !errors.Is(err, want) {
		t.Fatalf("LookOnce = (%+v, %v), want error %v", got, err, want)
	}
}

func TestLookReportsStewardReasonForFailedCheckAndConflicts(t *testing.T) {
	t.Run("failed check sets StewardCheckFailed", func(t *testing.T) {
		github := &fakeGitHub{
			views:  []PullRequest{open("sha1", "CLEAN")},
			checks: [][]Check{{{Name: "Linux checks", Bucket: "fail", Link: "https://ci/9"}}},
		}
		got := look(t, github, reviewedWatch(), start)
		if got.Outcome != CheckFailed || got.Steward == nil {
			t.Fatalf("got = %+v", got)
		}
		if got.Steward.Reason != StewardCheckFailed || got.Steward.Check != "Linux checks" || got.Steward.Link != "https://ci/9" || got.Steward.PRURL != "https://github.com/o/r/pull/7" {
			t.Fatalf("steward = %+v", got.Steward)
		}
	})

	t.Run("DIRTY merge state sets StewardMergeConflict immediately", func(t *testing.T) {
		github := &fakeGitHub{
			views:  []PullRequest{open("sha1", "DIRTY")},
			checks: [][]Check{running},
		}
		got := look(t, github, reviewedWatch(), start)
		if got.Outcome != LeftOpen || got.Steward == nil {
			t.Fatalf("got = %+v", got)
		}
		if got.Steward.Reason != StewardMergeConflict || got.Steward.PRURL != "https://github.com/o/r/pull/7" || github.checkCount != 0 {
			t.Fatalf("steward = %+v, checkCount = %d", got.Steward, github.checkCount)
		}
	})

	t.Run("DIRTY discovered after merge refusal sets StewardMergeConflict", func(t *testing.T) {
		github := &fakeGitHub{
			views:  []PullRequest{open("sha1", "CLEAN"), open("sha1", "DIRTY")},
			checks: [][]Check{passed},
			refuse: []string{"Pull request is not mergeable"},
		}
		got := look(t, github, reviewedWatch(), start)
		if got.Outcome != LeftOpen || got.Steward == nil || got.Steward.Reason != StewardMergeConflict {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("UpdateBranch conflict error sets StewardMergeConflict", func(t *testing.T) {
		github := &fakeGitHub{
			views:     []PullRequest{open("sha1", "BEHIND")},
			checks:    [][]Check{passed},
			updateErr: errors.New("merge conflict between base and head"),
		}
		got := look(t, github, reviewedWatch(), start)
		if got.Outcome != LeftOpen || got.Steward == nil || got.Steward.Reason != StewardMergeConflict || !strings.Contains(got.Steward.Detail, "merge conflict") {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("UpdateBranch non-conflict error does not trigger Steward", func(t *testing.T) {
		github := &fakeGitHub{
			views:     []PullRequest{open("sha1", "BEHIND")},
			checks:    [][]Check{passed},
			updateErr: errors.New("Resource not accessible by integration"),
		}
		got := look(t, github, reviewedWatch(), start)
		if got.Outcome != LeftOpen || got.Steward != nil {
			t.Fatalf("got = %+v", got)
		}
	})
}

func TestLookNeverStewardsHumanCommitsOrNonConflictHolds(t *testing.T) {
	t.Run("human push on DIRTY branch leaves open without Steward", func(t *testing.T) {
		github := &fakeGitHub{
			views:  []PullRequest{open("sha9", "DIRTY")},
			checks: [][]Check{{{Name: "test", Bucket: "fail"}}},
		}
		got := look(t, github, reviewedWatch(), start)
		if got.Outcome != LeftOpen || got.Steward != nil || !strings.Contains(got.Message, "commits pushed after the review") {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("human push raced with UpdateBranch conflict leaves open without Steward", func(t *testing.T) {
		github := &fakeGitHub{
			views:     []PullRequest{open("sha1", "BEHIND"), open("sha9", "DIRTY")},
			checks:    [][]Check{passed},
			updateErr: errors.New("merge conflict between base and head"),
		}
		got := look(t, github, reviewedWatch(), start)
		if got.Outcome != LeftOpen || got.Steward != nil || !strings.Contains(got.Message, "commits pushed after the review") {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("missing required human review does not trigger Steward", func(t *testing.T) {
		github := &fakeGitHub{
			views:  []PullRequest{open("sha1", "CLEAN")},
			checks: [][]Check{passed},
			refuse: []string{"Required review is missing"},
		}
		got := look(t, github, reviewedWatch(), start)
		if got.Outcome != LeftOpen || got.Steward != nil {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("auto-merge off hold does not trigger Steward", func(t *testing.T) {
		github := &fakeGitHub{
			views:  []PullRequest{open("sha1", "CLEAN")},
			checks: [][]Check{passed},
		}
		got := look(t, github, Watch{Hold: "auto-merge is off", Since: start, Head: "sha1"}, start)
		if got.Outcome != LeftOpen || got.Steward != nil {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("UpdateBranch conflict re-read error returns Waiting without Steward", func(t *testing.T) {
		wantErr := errors.New("temporary GitHub API error")
		github := &fakeGitHub{
			views:     []PullRequest{open("sha1", "BEHIND")},
			readErrs:  []error{nil, wantErr},
			checks:    [][]Check{passed},
			updateErr: errors.New("merge conflict between base and head"),
		}
		got, err := LookOnce(t.Context(), github, reviewedWatch(), start)
		if !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
		if got.Outcome != Waiting || got.Steward != nil || got.Watch.Head != "sha1" {
			t.Fatalf("got = %+v, want Waiting without Steward", got)
		}
	})

	t.Run("closed PR returns Settled without Steward", func(t *testing.T) {
		closed := open("sha1", "DIRTY")
		closed.State = "CLOSED"
		github := &fakeGitHub{views: []PullRequest{closed}, checks: [][]Check{{{Name: "test", Bucket: "fail"}}}}
		got := look(t, github, reviewedWatch(), start)
		if got.Outcome != Settled || got.Steward != nil {
			t.Fatalf("got = %+v", got)
		}
	})
}

func TestLookWaitsOnUnknownMergeStateThenMerges(t *testing.T) {
	// Even when CI took longer than StartGrace, encountering UNKNOWN after checks
	// pass must wait for GitHub to finish computing mergeability rather than
	// immediately calling Merge or timing out on Watch.Since.
	github := &fakeGitHub{
		views:    []PullRequest{open("sha1", "UNKNOWN"), open("sha1", "UNKNOWN"), open("sha1", "CLEAN")},
		checks:   [][]Check{passed},
		mergeSHA: "mergedsha",
	}
	watch := reviewedWatch()

	t1 := start.Add(10 * time.Minute)
	first := look(t, github, watch, t1)
	if first.Outcome != Waiting || len(github.merged) != 0 || !first.Watch.UnknownSince.Equal(t1) {
		t.Fatalf("first look = %+v, merged %v", first, github.merged)
	}
	// Verify UnknownSince persists across JSON serialization (as stored by the engine)
	// and is omitted when zero.
	raw, err := json.Marshal(first.Watch)
	if err != nil {
		t.Fatal(err)
	}
	var roundTripped Watch
	if err := json.Unmarshal(raw, &roundTripped); err != nil {
		t.Fatal(err)
	}
	if !roundTripped.UnknownSince.Equal(t1) {
		t.Fatalf("round-tripped UnknownSince = %v, want %v", roundTripped.UnknownSince, t1)
	}
	zeroRaw, err := json.Marshal(watch)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(zeroRaw), "unknown_since") {
		t.Fatalf("zero UnknownSince should be omitted from JSON, got %s", zeroRaw)
	}

	t2 := t1.Add(StartGrace - time.Second)
	second := look(t, github, roundTripped, t2)
	if second.Outcome != Waiting || len(github.merged) != 0 {
		t.Fatalf("second look = %+v, merged %v", second, github.merged)
	}

	t3 := t1.Add(StartGrace)
	third := look(t, github, second.Watch, t3)
	if third.Outcome != Merged || third.MergeSHA != "mergedsha" || !slices.Equal(github.merged, []string{"sha1"}) {
		t.Fatalf("third look = %+v, merged %v", third, github.merged)
	}
}

func TestLookWaitsOnUnknownMergeStateAfterRefusedMergeThenMerges(t *testing.T) {
	github := &fakeGitHub{
		views:    []PullRequest{open("sha1", "CLEAN"), open("sha1", "UNKNOWN"), open("sha1", "CLEAN")},
		checks:   [][]Check{passed},
		refuse:   []string{"Pull Request is not mergeable", ""},
		mergeSHA: "mergedsha",
	}
	t1 := start.Add(10 * time.Minute)
	first := look(t, github, reviewedWatch(), t1)
	if first.Outcome != Waiting || len(github.merged) != 1 {
		t.Fatalf("first look = %+v, merged %v", first, github.merged)
	}

	second := look(t, github, first.Watch, t1.Add(30*time.Second))
	if second.Outcome != Merged || second.MergeSHA != "mergedsha" || len(github.merged) != 2 {
		t.Fatalf("second look = %+v, merged %v", second, github.merged)
	}
}

func TestLookLeavesItOpenWhenUnknownMergeStatePersistsPastGrace(t *testing.T) {
	github := &fakeGitHub{
		views:  []PullRequest{open("sha1", "UNKNOWN")},
		checks: [][]Check{passed},
	}
	t1 := start.Add(10 * time.Minute)
	first := look(t, github, reviewedWatch(), t1)
	if first.Outcome != Waiting || len(github.merged) != 0 {
		t.Fatalf("first look = %+v, merged %v", first, github.merged)
	}

	early := look(t, github, first.Watch, t1.Add(StartGrace-time.Second))
	if early.Outcome != Waiting || len(github.merged) != 0 {
		t.Fatalf("early look = %+v, merged %v", early, github.merged)
	}

	expired := look(t, github, early.Watch, t1.Add(StartGrace))
	if expired.Outcome != LeftOpen || expired.Steward != nil || len(github.merged) != 0 {
		t.Fatalf("expired look = %+v, merged %v", expired, github.merged)
	}
	if !strings.Contains(expired.Message, "GitHub did not finish computing") {
		t.Fatalf("expired message = %q, want clear mergeability reason", expired.Message)
	}
}

func TestLookLeavesItOpenWhenFlappingCleanAndUnknownPersistsPastGrace(t *testing.T) {
	github := &fakeGitHub{
		views:  []PullRequest{open("sha1", "CLEAN"), open("sha1", "UNKNOWN"), open("sha1", "CLEAN"), open("sha1", "UNKNOWN")},
		checks: [][]Check{passed},
		refuse: []string{"Pull Request is not mergeable"},
	}
	t1 := start.Add(10 * time.Minute)
	first := look(t, github, reviewedWatch(), t1)
	if first.Outcome != Waiting {
		t.Fatalf("first look = %+v", first)
	}
	// Even if GitHub briefly reports CLEAN again before refusing and returning
	// UNKNOWN, the grace window does not reset and eventually leaves the PR open.
	expired := look(t, github, first.Watch, t1.Add(StartGrace))
	if expired.Outcome != LeftOpen || expired.Steward != nil {
		t.Fatalf("expired look = %+v", expired)
	}
	if !strings.Contains(expired.Message, "GitHub did not finish computing") {
		t.Fatalf("expired message = %q, want clear mergeability reason", expired.Message)
	}
}

func TestLookRejectsEmptyHead(t *testing.T) {
	github := &fakeGitHub{views: []PullRequest{open("sha1", "CLEAN")}, checks: [][]Check{passed}}
	if got := look(t, github, Watch{Since: start, ReviewHeadSHA: "sha1", ReviewBaseSHA: "base"}, start); got.Outcome != LeftOpen || len(github.merged) != 0 {
		t.Fatalf("look = %+v, merged %v", got, github.merged)
	}
}

func TestLookRequiresLiveProtectionAndPassingRequiredChecks(t *testing.T) {
	for _, tc := range []struct {
		name       string
		protection Protection
		err        error
	}{
		{"lookup failed", Protection{}, errors.New("denied")},
		{"unprotected", Protection{Strict: true, RequiredChecks: []string{"test"}}, nil},
		{"no required checks", Protection{Protected: true, Strict: true}, nil},
		{"missing", Protection{Protected: true, Strict: true, RequiredChecks: []string{"test", "build"}}, nil},
		{"skipping", Protection{Protected: true, Strict: true, RequiredChecks: []string{"lint"}}, nil},
		{"no strict checks or queue", Protection{Protected: true, RequiredChecks: []string{"test"}}, nil},
		{"admin bypass", Protection{Protected: true, Strict: true, AdminBypass: true, RequiredChecks: []string{"test"}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := open("sha1", "CLEAN")
			pr.BaseRefName = "release/v1"
			github := &fakeGitHub{views: []PullRequest{pr}, checks: [][]Check{passed}, protection: &tc.protection, protectionErr: tc.err}
			watch := reviewedWatch()
			watch.BaseBranch = "different"
			got := look(t, github, watch, start)
			if got.Outcome != LeftOpen || got.Message == "" || got.Steward != nil || len(github.merged) != 0 || github.target != "release/v1" {
				t.Fatalf("look=%+v, github=%+v", got, github)
			}
		})
	}
}

func TestLookAllowsQueueWithRequiredChecksAndTargetFallback(t *testing.T) {
	pr := open("sha1", "CLEAN")
	pr.BaseRefName = ""
	github := &fakeGitHub{views: []PullRequest{pr}, checks: [][]Check{passed}, protection: &Protection{Protected: true, MergeQueue: true, RequiredChecks: []string{"test"}}}
	watch := reviewedWatch()
	watch.BaseBranch = "release"
	if got := look(t, github, watch, start); got.Outcome != Merged || github.target != "release" || !slices.Equal(github.merged, []string{"sha1"}) {
		t.Fatalf("look=%+v, github=%+v", got, github)
	}
}

func TestLookRejectsBlockedAndUnboundReviews(t *testing.T) {
	for name, alter := range map[string]func(*Watch, *PullRequest){
		"blocked":      func(_ *Watch, p *PullRequest) { p.MergeStateStatus = "BLOCKED" },
		"old watch":    func(w *Watch, _ *PullRequest) { w.ReviewHeadSHA = ""; w.ReviewBaseSHA = "" },
		"missing base": func(w *Watch, p *PullRequest) { w.ReviewBaseSHA = ""; p.BaseRefOid = "" },
		"wrong head":   func(w *Watch, _ *PullRequest) { w.ReviewHeadSHA = "other" },
		"base moved":   func(_ *Watch, p *PullRequest) { p.BaseRefOid = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			pr := open("sha1", "CLEAN")
			watch := reviewedWatch()
			alter(&watch, &pr)
			github := &fakeGitHub{views: []PullRequest{pr}, checks: [][]Check{passed}}
			if got := look(t, github, watch, start); got.Outcome != LeftOpen || got.Message == "" || got.Steward != nil || len(github.merged) != 0 {
				t.Fatalf("look=%+v, github=%+v", got, github)
			}
		})
	}
}

func TestHeldPRNeverRequeues(t *testing.T) {
	for _, state := range []string{"CLEAN", "DIRTY"} {
		watch := reviewedWatch()
		watch.Hold = "requires human review"
		github := &fakeGitHub{views: []PullRequest{open("sha1", state)}, checks: [][]Check{{{Name: "test", Bucket: "fail"}}}}
		got := look(t, github, watch, start)
		if got.Steward != nil || (state == "CLEAN" && got.Outcome != CheckFailed) || (state == "DIRTY" && got.Outcome != LeftOpen) {
			t.Fatalf("%s: %+v", state, got)
		}
	}
}
