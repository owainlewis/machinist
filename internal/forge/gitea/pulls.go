package gitea

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/forge"
)

// checkingFor is how long after a change Gitea may still be working out
// whether a pull request merges cleanly. Its API answers mergeable: false
// while it checks, so a pull request counts as conflicting only when neither
// it nor its base branch's head changed this recently.
const checkingFor = 2 * time.Minute

type branch struct {
	Ref   string `json:"ref"`
	Label string `json:"label"`
	SHA   string `json:"sha"`
	Repo  *struct {
		FullName string `json:"full_name"`
	} `json:"repo"`
}

type pull struct {
	Number         int        `json:"number"`
	HTMLURL        string     `json:"html_url"`
	State          string     `json:"state"`
	Merged         bool       `json:"merged"`
	Mergeable      bool       `json:"mergeable"`
	MergeBase      string     `json:"merge_base"`
	MergeCommitSHA *string    `json:"merge_commit_sha"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	MergedAt       *time.Time `json:"merged_at"`
	ClosedAt       *time.Time `json:"closed_at"`
	Head           branch     `json:"head"`
	Base           branch     `json:"base"`
}

// branchName is the branch a pull request came from. Once Gitea deletes a
// merged branch, ref is refs/pull/N/head and only label keeps the name.
func (b branch) branchName() string {
	if strings.HasPrefix(b.Ref, "refs/pull/") {
		return b.Label
	}
	return b.Ref
}

// behind says whether the base branch moved on since the merge base.
func (p pull) behind() bool {
	return p.MergeBase != "" && p.Base.SHA != "" && !strings.EqualFold(p.MergeBase, p.Base.SHA)
}

func (p pull) state() forge.PRState {
	switch {
	case p.Merged:
		return forge.PRMerged
	case p.State == "closed":
		return forge.PRClosed
	}
	return forge.PROpen
}

func (p pull) reference() *forge.PRRef {
	reference := &forge.PRRef{Number: p.Number, State: p.state(), CreatedAt: p.CreatedAt}
	if p.MergedAt != nil {
		reference.MergedAt = *p.MergedAt
	}
	if p.ClosedAt != nil {
		reference.ClosedAt = *p.ClosedAt
	}
	if p.Merged && p.MergeCommitSHA != nil {
		reference.MergeSHA = strings.ToLower(*p.MergeCommitSHA)
	}
	return reference
}

func (f *Forge) pull(ctx context.Context, operation, repository string, number int) (pull, error) {
	var found pull
	path, err := repositoryPath(repository, "pulls", strconv.Itoa(number))
	if err != nil {
		return found, err
	}
	return found, f.do(ctx, operation, http.MethodGet, path, nil, nil, &found)
}

// FindPR finds the pull request from branch in repository itself, not a
// fork: the open one, or else the one closed last. Each listing is in an
// order that an update during the scan cannot change, and stops at a match.
func (f *Forge) FindPR(ctx context.Context, repository, branchName string) (*forge.PRRef, error) {
	path, err := repositoryPath(repository, "pulls")
	if err != nil {
		return nil, err
	}
	for _, query := range []url.Values{
		{"state": {"open"}, "sort": {"oldest"}},
		{"state": {"closed"}, "sort": {"recentclose"}},
	} {
		var found *forge.PRRef
		err := each(ctx, f, "find pull request", path, query, func(candidate pull) bool {
			if candidate.Head.branchName() != branchName || candidate.Head.Repo == nil || !strings.EqualFold(candidate.Head.Repo.FullName, repository) {
				return true
			}
			found = candidate.reference()
			return false
		})
		if err != nil || found != nil {
			return found, err
		}
	}
	return nil, nil
}

// PullRequest reads a pull request. Gitea reports no merge state, so it is
// worked out from mergeable, the merge base and the base branch's
// protection.
func (f *Forge) PullRequest(ctx context.Context, repository string, number int) (forge.PullRequest, error) {
	found, err := f.pull(ctx, "read pull request", repository, number)
	if err != nil {
		return forge.PullRequest{}, err
	}
	pr := forge.PullRequest{Number: found.Number, URL: found.HTMLURL, State: found.state(), MergeState: forge.MergeReady, Head: strings.ToLower(found.Head.SHA)}
	if pr.URL == "" {
		pr.URL = f.site.PullRequestURL(repository, number)
	}
	if pr.State != forge.PROpen {
		return pr, nil
	}
	switch {
	case !found.Mergeable:
		pr.MergeState = forge.MergeConflict
		if f.now().Sub(found.UpdatedAt) < checkingFor {
			pr.MergeState = forge.MergeUnknown
			break
		}
		base, err := f.branch(ctx, repository, found.Base.Ref)
		if err != nil {
			return forge.PullRequest{}, err
		}
		if f.now().Sub(base.Commit.Timestamp) < checkingFor {
			pr.MergeState = forge.MergeUnknown
		}
	case found.behind():
		// Behind matters only when it stops the merge: when the base branch
		// refuses outdated branches, as GitHub reports BEHIND only then, or
		// when only a fast-forward may merge.
		outdated, err := f.blocksOutdated(ctx, repository, found.Base.Ref)
		if err != nil {
			return forge.PullRequest{}, err
		}
		if !outdated {
			outdated = f.mergeStyle(ctx, repository) == "fast-forward-only"
		}
		if outdated {
			pr.MergeState = forge.MergeBehind
		}
	}
	return pr, nil
}

// blocksOutdated says whether the protection on branch refuses to merge a
// pull request that is behind it.
func (f *Forge) blocksOutdated(ctx context.Context, repository, branchName string) (bool, error) {
	found, err := f.branch(ctx, repository, branchName)
	if err != nil {
		return false, err
	}
	if !found.Protected || found.Rule == "" {
		return false, nil
	}
	var rule struct {
		BlockOnOutdated bool `json:"block_on_outdated_branch"`
	}
	path, err := repositoryPath(repository, "branch_protections", found.Rule)
	if err != nil {
		return false, err
	}
	if err := f.do(ctx, "read branch protection", http.MethodGet, path, nil, nil, &rule); err != nil {
		if forge.IsPermanent(err) {
			// Only an admin can read protection rules; without one, act as
			// the merge would and update the branch.
			return true, nil
		}
		return false, err
	}
	return rule.BlockOnOutdated, nil
}

type branchInfo struct {
	Protected bool   `json:"protected"`
	Rule      string `json:"effective_branch_protection_name"`
	Commit    struct {
		Timestamp time.Time `json:"timestamp"`
	} `json:"commit"`
}

func (f *Forge) branch(ctx context.Context, repository, name string) (branchInfo, error) {
	var found branchInfo
	path, err := repositoryPath(repository, "branches", name)
	if err != nil {
		return found, err
	}
	return found, f.do(ctx, "read branch", http.MethodGet, path, nil, nil, &found)
}

// Checks reads the commit statuses on the pull request's head, which is
// where Gitea Actions and other CI report.
func (f *Forge) Checks(ctx context.Context, repository string, number int) ([]forge.Check, error) {
	found, err := f.pull(ctx, "read checks", repository, number)
	if err != nil {
		return nil, err
	}
	if found.Head.SHA == "" {
		return nil, nil
	}
	path, err := repositoryPath(repository, "commits", found.Head.SHA, "status")
	if err != nil {
		return nil, err
	}
	checks := []forge.Check{}
	for page := 1; page <= maxPages; page++ {
		// The combined status pages its statuses, one per context.
		var combined struct {
			Statuses []struct {
				Context   string `json:"context"`
				Status    string `json:"status"`
				TargetURL string `json:"target_url"`
			} `json:"statuses"`
		}
		header, err := f.decode(ctx, "read checks", http.MethodGet, path, paged(nil, page), nil, &combined)
		if err != nil {
			return nil, err
		}
		for _, status := range combined.Statuses {
			checks = append(checks, forge.Check{Name: status.Context, State: CheckState(status.Status), Link: status.TargetURL})
		}
		if lastPage(header, len(checks), len(combined.Statuses)) {
			break
		}
	}
	return checks, nil
}

// CheckState translates a Gitea commit status. A warning fails, as Gitea's
// branch protection does not count it as a success.
func CheckState(status string) forge.CheckState {
	switch status {
	case "success":
		return forge.CheckPass
	case "pending":
		return forge.CheckPending
	case "failure", "error", "warning":
		return forge.CheckFail
	}
	return forge.CheckSkipped
}

// Merge merges a pull request and deletes its branch, only if its head is
// still head, with the repository's default merge style when it is allowed.
// It returns the commit landed on the base branch, or "" when that cannot
// be read.
func (f *Forge) Merge(ctx context.Context, repository string, number int, head string) (string, error) {
	path, err := repositoryPath(repository, "pulls", strconv.Itoa(number), "merge")
	if err != nil {
		return "", err
	}
	request := map[string]any{
		"Do":                        f.mergeStyle(ctx, repository),
		"head_commit_id":            head,
		"delete_branch_after_merge": true,
	}
	if err := f.do(ctx, "merge pull request", http.MethodPost, path, nil, request, nil); err != nil {
		return "", err
	}
	merged, err := f.pull(ctx, "read merge commit", repository, number)
	if err != nil || merged.MergeCommitSHA == nil {
		return "", nil
	}
	return strings.ToLower(*merged.MergeCommitSHA), nil
}

// mergeStyle is the repository's default merge style when it is allowed,
// else the first of merge, squash and rebase that is, else merge, so
// Gitea's answer says what is wrong.
func (f *Forge) mergeStyle(ctx context.Context, repository string) string {
	const fallback = "merge"
	repo, err := f.repository(ctx, repository)
	if err != nil {
		return fallback
	}
	allowed := map[string]bool{
		"merge":             repo.AllowMerge,
		"squash":            repo.AllowSquash,
		"rebase":            repo.AllowRebase,
		"rebase-merge":      repo.AllowRebaseMerge,
		"fast-forward-only": repo.AllowFastForward,
	}
	if allowed[repo.DefaultMergeStyle] {
		return repo.DefaultMergeStyle
	}
	for _, style := range []string{"merge", "squash", "rebase"} {
		if allowed[style] {
			return style
		}
	}
	return fallback
}

// UpdateBranch brings the pull request's branch up to date with its base,
// in the repository's update style when it is allowed. Gitea answers HTTP 500
// when the branch is already up to date, and hides why from all but site
// admins, so a 500 counts as done when the branch is no longer behind.
func (f *Forge) UpdateBranch(ctx context.Context, repository string, number int) error {
	path, err := repositoryPath(repository, "pulls", strconv.Itoa(number), "update")
	if err != nil {
		return err
	}
	err = f.do(ctx, "update branch", http.MethodPost, path, url.Values{"style": {f.updateStyle(ctx, repository)}}, nil, nil)
	var failure *Error
	if !errors.As(err, &failure) || failure.Status != http.StatusInternalServerError {
		return err
	}
	found, readErr := f.pull(ctx, "read pull request", repository, number)
	if readErr == nil && !found.behind() {
		return nil
	}
	return err
}

// updateStyle is the repository's default update style when it is allowed,
// else whichever is, else merge.
func (f *Forge) updateStyle(ctx context.Context, repository string) string {
	repo, err := f.repository(ctx, repository)
	if err != nil {
		return "merge"
	}
	allowed := map[string]bool{"merge": repo.AllowMergeUpdate, "rebase": repo.AllowRebaseUpdate}
	if allowed[repo.DefaultUpdateStyle] {
		return repo.DefaultUpdateStyle
	}
	if !repo.AllowMergeUpdate && repo.AllowRebaseUpdate {
		return "rebase"
	}
	return "merge"
}

// Reviews lists the submitted reviews of a pull request. Gitea has no bot
// accounts, so no review is a bot's.
func (f *Forge) Reviews(ctx context.Context, repository string, number int) ([]forge.Review, error) {
	path, err := repositoryPath(repository, "pulls", strconv.Itoa(number), "reviews")
	if err != nil {
		return nil, err
	}
	found, err := list[struct {
		User *struct {
			Login string `json:"login"`
		} `json:"user"`
		State       string     `json:"state"`
		SubmittedAt *time.Time `json:"submitted_at"`
	}](ctx, f, "list reviews", path, nil)
	if err != nil {
		return nil, err
	}
	reviews := []forge.Review{}
	for _, review := range found {
		if review.State == "PENDING" || review.State == "REQUEST_REVIEW" || review.SubmittedAt == nil {
			continue
		}
		submitted := forge.Review{SubmittedAt: *review.SubmittedAt}
		if review.User != nil {
			submitted.Login = review.User.Login
		}
		reviews = append(reviews, submitted)
	}
	return reviews, nil
}

// OpenPR opens a pull request from the repository's own branch, into its
// default branch when no base is given.
func (f *Forge) OpenPR(ctx context.Context, repository string, pr forge.NewPR) (int, error) {
	base := pr.Base
	if base == "" {
		repo, err := f.repository(ctx, repository)
		if err != nil {
			return 0, err
		}
		base = repo.DefaultBranch
	}
	path, err := repositoryPath(repository, "pulls")
	if err != nil {
		return 0, err
	}
	var opened pull
	request := map[string]string{"head": pr.Head, "base": base, "title": pr.Title, "body": pr.Body}
	if err := f.do(ctx, "open pull request", http.MethodPost, path, nil, request, &opened); err != nil {
		return 0, err
	}
	return opened.Number, nil
}

// EditPR replaces a pull request's title and body.
func (f *Forge) EditPR(ctx context.Context, repository string, number int, title, body string) error {
	path, err := repositoryPath(repository, "pulls", strconv.Itoa(number))
	if err != nil {
		return err
	}
	return f.do(ctx, "edit pull request", http.MethodPatch, path, nil, map[string]string{"title": title, "body": body}, nil)
}
