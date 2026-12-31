package ship

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/protocol"
)

// StartGrace is how long checks have to appear, on a new pull request or on
// an updated branch, before a repository counts as having none. It is also
// how long an updated branch has to show its new head commit, and how long
// GitHub has to finish computing mergeability when mergeStateStatus is UNKNOWN.
const StartGrace = 150 * time.Second

// maxBranchUpdates is how many times the branch is brought up to date before
// the pull request is left for a person.
const maxBranchUpdates = 3

// ErrCheckAccessDenied marks a permanent denial of access to CI check results,
// rather than an empty result or a temporary GitHub failure.
var ErrCheckAccessDenied = errors.New("GitHub denied access to CI check results")

// PullRequest is a pull request as GitHub reports it.
type PullRequest = ghclient.PullRequest
type Protection = ghclient.Protection
type Check = ghclient.Check

// GitHub is what watching one pull request needs. A non-transient error from
// Merge or UpdateBranch is GitHub's refusal, which the person is told; a
// TransientError (or context deadline/cancellation) is returned so the watcher
// keeps waiting and retries on a later look.
type GitHub interface {
	PullRequest(ctx context.Context) (PullRequest, error)
	Checks(ctx context.Context) ([]Check, error)
	BranchProtection(ctx context.Context, branch string) (Protection, error)
	// Merge merges the pull request only if its head is still head and returns
	// the merge commit SHA landed on the base branch when GitHub reports it.
	Merge(ctx context.Context, head string) (string, error)
	UpdateBranch(ctx context.Context) error
}

// TransientError marks a temporary GitHub failure from Merge or UpdateBranch
// so LookOnce returns it instead of permanently leaving the pull request open.
type TransientError struct{ Err error }

func (e *TransientError) Error() string { return e.Err.Error() }
func (e *TransientError) Unwrap() error { return e.Err }

func isTransient(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var transient *TransientError
	return errors.As(err, &transient)
}

// Watch is what the control plane keeps about a pull request between looks.
type Watch struct {
	// Hold says why the pull request must stay open once its checks pass, or
	// is empty when it may merge.
	Hold string `json:"hold,omitempty"`
	// Since is when the wait began for checks to appear, or for the branch
	// update in OldHead to show.
	Since time.Time `json:"since"`
	// Seen are the checks that passed before the last branch update. Each
	// must come back on the new head before the pull request may merge, or a
	// look that sees none would merge without CI.
	Seen []string `json:"seen,omitempty"`
	// OldHead is the head commit before the last branch update. Until GitHub
	// reports a new head, gh still shows the old head's passed checks.
	OldHead string `json:"old_head,omitempty"`
	// Updates counts the branch updates so far.
	Updates int `json:"updates,omitempty"`
	// Head is the only commit that may merge. Even a branch update needs a new review.
	Head          string `json:"head,omitempty"`
	ReviewHeadSHA string `json:"review_head_sha,omitempty"`
	ReviewBaseSHA string `json:"review_base_sha,omitempty"`
	// BaseBranch is the pull request's custom target base branch, or empty
	// when targeting the repository's default branch.
	BaseBranch string `json:"base_branch,omitempty"`
	// UnknownSince is when LookOnce first waited on GitHub reporting
	// MergeStateStatus == "UNKNOWN" after checks had passed.
	UnknownSince time.Time `json:"unknown_since,omitzero"`
}

// NewWatch starts watching a pull request a run handed over. autoMerge is
// the control plane's github.auto_merge.
func NewWatch(autoMerge bool, request protocol.Ship, now time.Time) Watch {
	return Watch{
		Hold:          Blocker(autoMerge, request),
		Since:         now,
		Head:          request.Head,
		ReviewHeadSHA: request.ReviewHeadSHA,
		ReviewBaseSHA: request.ReviewBaseSHA,
	}
}

// The outcomes of one look.
const (
	// Waiting means look again later, with Look.Watch.
	Waiting = "waiting"
	// Merged means this look merged the pull request.
	Merged = "merged"
	// LeftOpen means the pull request stays open for a person.
	LeftOpen = "left_open"
	// CheckFailed means a check failed, which fails the job.
	CheckFailed = "check_failed"
	// Settled means a person merged or closed the pull request, which the
	// pull request watcher records.
	Settled = "settled"
)

// Reasons PR Steward may requeue a job to shepherd its pull request back to green.
const (
	StewardCheckFailed   = "check_failed"
	StewardMergeConflict = "merge_conflict"
)

// Steward describes a pull request problem that PR Steward can attempt to fix
// automatically by requeueing the job on the same branch.
type Steward struct {
	// Reason is StewardCheckFailed or StewardMergeConflict.
	Reason string
	// Check is the failed check's name when Reason is StewardCheckFailed.
	Check string
	// Link is the failed check's URL, if GitHub provided one.
	Link string
	// Detail describes the failing check or merge conflict.
	Detail string
	// PRURL is the pull request's URL.
	PRURL string
}

// Look is what one look at a pull request found.
type Look struct {
	Outcome string
	// Watch is what to keep for the next look, when Outcome is Waiting.
	Watch Watch
	// MergeSHA is the commit SHA landed on the base branch when Outcome is Merged.
	MergeSHA string
	// Message tells the person what happened, or is empty when the run's own
	// result already said it.
	Message string
	// Log says what the look did, for the control plane's log.
	Log string
	// Steward is set when the failing check or merge conflict can be retried
	// automatically by PR Steward. It is nil for outcomes that require a
	// person, such as unreviewed commits pushed after the review, missing
	// human approval, or auto-merge being off.
	Steward *Steward
}

// LookOnce observes CI even on held PRs. Only an unheld, reviewed head on a
// protected base can merge. A branch update always needs another review.
func LookOnce(ctx context.Context, github GitHub, watch Watch, now time.Time) (Look, error) {
	pr, err := github.PullRequest(ctx)
	if err != nil {
		return Look{}, err
	}
	if pr.State != "OPEN" {
		return Look{Outcome: Settled}, nil
	}
	if watch.Head == "" {
		return leaveOpen(pr, "the run did not record a pull request head for review"), nil
	}
	if watch.OldHead != "" {
		if pr.HeadRefOid == "" || pr.HeadRefOid == watch.OldHead {
			if now.Sub(watch.Since) >= StartGrace {
				return leaveOpen(pr, "the pull request did not move to the updated branch"), nil
			}
			return waiting(watch), nil
		}
		return leaveOpen(pr, "the updated branch needs a fresh review"), nil
	}
	if pr.HeadRefOid != watch.Head {
		return leaveOpen(pr, "the branch has commits pushed after the review"), nil
	}
	if watch.Hold == "" && !watch.reviewMatches(pr) {
		watch.Hold = unboundReview
	}
	if pr.MergeStateStatus == "DIRTY" {
		if watch.Hold != "" {
			return leaveOpen(pr, watch.Hold), nil
		}
		return mergeConflict(pr, baseConflictMessage(watch.BaseBranch)), nil
	}
	checks, err := github.Checks(ctx)
	if err != nil {
		if errors.Is(err, ErrCheckAccessDenied) && !isTransient(ctx, err) {
			return leaveOpen(pr, "GitHub denied access to CI checks; configure a repository-scoped GitHub App with Checks and Actions read permissions, then verify the pull request"), nil
		}
		return waiting(watch), err
	}
	names := make([]string, len(checks))
	pending := 0
	for i, check := range checks {
		names[i] = check.Name
		switch check.Bucket {
		case "fail", "cancel":
			failed := &CheckFailedError{Check: check.Name, Link: check.Link}
			result := Look{
				Outcome: CheckFailed,
				Message: fmt.Sprintf("Left open: %s. %s", failed.Error(), pr.URL),
				Log:     failed.Error(),
			}
			if watch.Hold == "" {
				result.Steward = &Steward{
					Reason: StewardCheckFailed,
					Check:  check.Name,
					Link:   check.Link,
					Detail: failed.Error(),
					PRURL:  pr.URL,
				}
			}
			return result, nil
		case "pending":
			pending++
		}
	}
	missing := absent(watch.Seen, names)
	switch {
	case pending > 0:
		// Keep waiting while any check is still running. Advance Since when
		// previously-seen checks have not registered yet (such as an aggregator
		// job that depends on upstream jobs) so StartGrace does not expire
		// before those upstream checks finish.
		if len(missing) > 0 {
			watch.Since = now
		}
		return waiting(watch), nil
	case len(checks) == 0 || len(missing) > 0:
		if now.Sub(watch.Since) < StartGrace {
			return waiting(watch), nil
		}
		if len(missing) > 0 {
			return leaveOpen(pr, (&missingChecksError{Checks: missing}).Error()), nil
		}
		return leaveOpen(pr, "no CI checks started"), nil
	}
	if watch.Hold != "" {
		if watch.Hold == unboundReview {
			return leaveOpen(pr, watch.Hold), nil
		}
		// The run's result already said why it stays open.
		return Look{Outcome: LeftOpen, Log: "checks passed; left open: " + watch.Hold}, nil
	}
	if pr.MergeStateStatus == "BLOCKED" {
		return leaveOpen(pr, "GitHub blocked the merge"), nil
	}
	if pr.MergeStateStatus == "UNKNOWN" {
		return waitForMergeState(pr, watch, now), nil
	}
	if pr.MergeStateStatus != "BEHIND" {
		branch := pr.BaseRefName
		if branch == "" {
			branch = watch.BaseBranch
		}
		if reason := protectionBlocker(ctx, github, branch, checks); reason != "" {
			return leaveOpen(pr, reason), nil
		}
		mergeSHA, err := github.Merge(ctx, watch.Head)
		if err == nil {
			return Look{Outcome: Merged, MergeSHA: mergeSHA, Message: "Merged: " + pr.URL, Log: "merged"}, nil
		}
		if isTransient(ctx, err) {
			return waiting(watch), err
		}
		refused := "GitHub refused the merge: " + err.Error()
		// Another pull request can land between the look and the merge,
		// which leaves this branch behind. Look again, and update the branch
		// if that is why GitHub refused.
		if pr, err = github.PullRequest(ctx); err != nil {
			return waiting(watch), err
		}
		if pr.State != "OPEN" {
			return Look{Outcome: Settled}, nil
		}
		if pr.HeadRefOid != watch.Head {
			return leaveOpen(pr, "the branch has commits pushed after the review"), nil
		}
		if !watch.reviewMatches(pr) {
			return leaveOpen(pr, unboundReview), nil
		}
		if pr.MergeStateStatus == "DIRTY" {
			return mergeConflict(pr, baseConflictMessage(watch.BaseBranch)), nil
		}
		if pr.MergeStateStatus == "UNKNOWN" {
			return waitForMergeState(pr, watch, now), nil
		}
		if pr.MergeStateStatus != "BEHIND" {
			return leaveOpen(pr, refused), nil
		}
	}
	if watch.Updates == maxBranchUpdates {
		return leaveOpen(pr, baseBehindMessage(watch.BaseBranch)), nil
	}
	if err := github.UpdateBranch(ctx); err != nil {
		if isTransient(ctx, err) {
			return waiting(watch), err
		}
		updateDetail := "GitHub could not update the branch: " + err.Error()
		if isConflictError(err) {
			latest, readErr := github.PullRequest(ctx)
			if readErr != nil {
				return waiting(watch), readErr
			}
			if latest.State != "OPEN" {
				return Look{Outcome: Settled}, nil
			}
			if latest.HeadRefOid != watch.Head {
				return leaveOpen(latest, "the branch has commits pushed after the review"), nil
			}
			if !watch.reviewMatches(latest) {
				return leaveOpen(latest, unboundReview), nil
			}
			pr = latest
			result := leaveOpen(pr, updateDetail)
			result.Steward = &Steward{
				Reason: StewardMergeConflict,
				Detail: err.Error(),
				PRURL:  pr.URL,
			}
			return result, nil
		}
		return leaveOpen(pr, updateDetail), nil
	}
	watch.Since, watch.Seen, watch.OldHead = now, names, pr.HeadRefOid
	watch.Updates++
	return Look{Outcome: Waiting, Watch: watch, Log: "updated the branch"}, nil
}

func (w Watch) reviewMatches(pr PullRequest) bool {
	return w.ReviewHeadSHA != "" && w.ReviewHeadSHA == pr.HeadRefOid &&
		w.ReviewBaseSHA != "" && w.ReviewBaseSHA == pr.BaseRefOid
}

func protectionBlocker(ctx context.Context, github GitHub, branch string, checks []Check) string {
	if branch == "" {
		return "GitHub did not report the target branch"
	}
	protection, err := github.BranchProtection(ctx, branch)
	switch {
	case err != nil:
		return fmt.Sprintf("could not verify protection for %q: %v", branch, err)
	case !protection.Protected:
		return fmt.Sprintf("target branch %q is unprotected", branch)
	case len(protection.RequiredChecks) == 0:
		return fmt.Sprintf("target branch %q has no required checks", branch)
	case protection.AdminBypass:
		return "the GitHub token may bypass branch protection"
	case !protection.Strict && !protection.MergeQueue:
		return fmt.Sprintf("target branch %q requires neither up-to-date checks nor a merge queue", branch)
	}
	for _, name := range protection.RequiredChecks {
		found := false
		for _, check := range checks {
			if check.Name != name {
				continue
			}
			if check.Bucket != "pass" {
				return fmt.Sprintf("required check %q did not pass (%s)", name, check.Bucket)
			}
			found = true
		}
		if !found {
			return fmt.Sprintf("required check %q is missing", name)
		}
	}
	return ""
}

func baseConflictMessage(baseBranch string) string {
	if baseBranch != "" {
		return fmt.Sprintf("the branch has merge conflicts with base branch %q", baseBranch)
	}
	return "the branch has merge conflicts with the base branch"
}

func baseBehindMessage(baseBranch string) string {
	if baseBranch != "" {
		return fmt.Sprintf("the branch fell behind base branch %q three times", baseBranch)
	}
	return "the branch fell behind the base branch three times"
}

func waiting(watch Watch) Look { return Look{Outcome: Waiting, Watch: watch} }

func waitForMergeState(pr PullRequest, watch Watch, now time.Time) Look {
	if watch.UnknownSince.IsZero() {
		watch.UnknownSince = now
	}
	if now.Sub(watch.UnknownSince) >= StartGrace {
		return leaveOpen(pr, "GitHub did not finish computing whether the pull request can be merged")
	}
	return waiting(watch)
}

func leaveOpen(pr PullRequest, reason string) Look {
	reason = strings.TrimRight(reason, ". ")
	return Look{Outcome: LeftOpen, Message: fmt.Sprintf("Left open: %s. %s", reason, pr.URL), Log: "left open: " + reason}
}

func mergeConflict(pr PullRequest, detail string) Look {
	result := leaveOpen(pr, detail)
	result.Steward = &Steward{
		Reason: StewardMergeConflict,
		Detail: detail,
		PRURL:  pr.URL,
	}
	return result
}

func isConflictError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "conflict")
}

// CheckFailedError is a check on the pull request that failed.
type CheckFailedError struct{ Check, Link string }

func (err *CheckFailedError) Error() string {
	if err.Link != "" {
		return fmt.Sprintf("check %q failed: %s", err.Check, err.Link)
	}
	return fmt.Sprintf("check %q failed", err.Check)
}

// missingChecksError names checks seen before a branch update that never
// started on the updated branch.
type missingChecksError struct{ Checks []string }

func (err *missingChecksError) Error() string {
	quoted := make([]string, len(err.Checks))
	for i, name := range err.Checks {
		quoted[i] = strconv.Quote(name)
	}
	return fmt.Sprintf("the checks %s did not start on the updated branch", strings.Join(quoted, ", "))
}

// absent returns the names in want that are not in have.
func absent(want, have []string) []string {
	var missing []string
	for _, name := range want {
		if !slices.Contains(have, name) {
			missing = append(missing, name)
		}
	}
	return missing
}
