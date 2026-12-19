// Package forge is what Machinist needs from the service that hosts its
// repositories: pull requests, their checks and reviews, issues, comments,
// repository settings and commits. A forge client, such as the GitHub one in
// forge/github, translates its service's own vocabulary into these types, so
// the engine and the control plane never branch on one forge's words.
package forge

import (
	"context"
	"time"
)

// Forge reads and writes one forge. Repositories are "owner/name".
type Forge interface {
	// FindPR returns the open pull request for a branch, or otherwise the
	// newest, or nil when the branch has none. Pull requests from forks are
	// ignored, because anyone can name a fork's branch the same way.
	FindPR(ctx context.Context, repository, branch string) (*PRRef, error)
	// PullRequest reads a pull request's state, merge state and head commit.
	PullRequest(ctx context.Context, repository string, number int) (PullRequest, error)
	// Checks lists the checks on a pull request's head commit. A pull
	// request with none has an empty list.
	Checks(ctx context.Context, repository string, number int) ([]Check, error)
	// Merge merges a pull request and deletes its branch only if its head is
	// still head. It returns the commit landed on the base branch when the
	// forge reports it.
	Merge(ctx context.Context, repository string, number int, head string) (string, error)
	// UpdateBranch brings a pull request's branch up to date with its base.
	UpdateBranch(ctx context.Context, repository string, number int) error
	// Reviews lists a pull request's submitted reviews, oldest first.
	Reviews(ctx context.Context, repository string, number int) ([]Review, error)
	// Issue reads the title and text of an issue.
	Issue(ctx context.Context, repository string, number int) (Issue, error)
	// PostComment comments on an issue or pull request.
	PostComment(ctx context.Context, repository string, number int, body string) error
	// RepositoryAccess reads a repository's default branch, whether it is
	// protected and whether the login is an admin there.
	RepositoryAccess(ctx context.Context, repository string) (Access, error)
	// Commit reads a commit's parents and file patches by full SHA.
	Commit(ctx context.Context, repository, sha string) (Commit, error)
	// Comments lists a pull request's comments, oldest first.
	Comments(ctx context.Context, repository string, number int) ([]Comment, error)
	// Labels lists the names of a pull request's labels.
	Labels(ctx context.Context, repository string, number int) ([]string, error)
	// AddLabel puts a label on a pull request, creating it in the repository
	// first when it does not exist.
	AddLabel(ctx context.Context, repository string, number int, label Label) error
	// RemoveLabel takes a label off a pull request.
	RemoveLabel(ctx context.Context, repository string, number int, name string) error
	// OpenPR opens a ready pull request and returns its number.
	OpenPR(ctx context.Context, repository string, pr NewPR) (int, error)
	// EditPR replaces a pull request's title and body.
	EditPR(ctx context.Context, repository string, number int, title, body string) error
}

// Comment is one comment on a pull request.
type Comment struct {
	Body string
	// Hidden is a comment someone collapsed as outdated or off-topic.
	Hidden bool
}

// Label is a label a pull request can carry. Color is six hex digits with
// no #.
type Label struct {
	Name        string
	Color       string
	Description string
}

// NewPR is a pull request to open from Head into Base, or into the default
// branch when Base is empty.
type NewPR struct {
	Head  string
	Base  string
	Title string
	Body  string
}

// PRState is whether a pull request is open, closed or merged.
type PRState string

const (
	PROpen   PRState = "OPEN"
	PRClosed PRState = "CLOSED"
	PRMerged PRState = "MERGED"
)

// PRRef is the pull request found for a branch.
type PRRef struct {
	Number int
	State  PRState
	// MergedAt and ClosedAt are zero until the pull request merges or closes.
	MergedAt  time.Time
	ClosedAt  time.Time
	CreatedAt time.Time
	// MergeSHA is the commit landed on the base branch when State is PRMerged.
	MergeSHA string
}

// MergeState is what stands between an open pull request and a merge.
type MergeState string

const (
	// MergeReady means nothing Machinist can fix stands in the way: merge,
	// and let the forge's answer say what else is wrong.
	MergeReady MergeState = "ready"
	// MergeBehind means the base branch has moved on and the forge requires
	// the branch to be brought up to date before it merges.
	MergeBehind MergeState = "behind"
	// MergeConflict means the branch conflicts with its base branch.
	MergeConflict MergeState = "conflict"
	// MergeUnknown means the forge has not worked it out yet.
	MergeUnknown MergeState = "unknown"
)

// PullRequest is one pull request.
type PullRequest struct {
	Number     int
	URL        string
	State      PRState
	MergeState MergeState
	// Head is the SHA of the branch's newest commit.
	Head string
}

// CheckState is a check's result so far.
type CheckState string

const (
	CheckPass    CheckState = "pass"
	CheckFail    CheckState = "fail"
	CheckPending CheckState = "pending"
	// CheckSkipped is a check that did not run. It does not hold up a merge.
	CheckSkipped CheckState = "skipped"
)

// Check is one check on a pull request's head commit.
type Check struct {
	Name  string
	State CheckState
	Link  string
}

// Review is one submitted review of a pull request.
type Review struct {
	Login       string
	Bot         bool
	SubmittedAt time.Time
}

// Issue is an issue's title and text.
type Issue struct {
	Title string
	Body  string
	// PullRequest is true when the number belongs to a pull request, which
	// some forges list as issues.
	PullRequest bool
}

// Access is what a login may do on a repository and whether its default
// branch is protected.
type Access struct {
	DefaultBranch string
	Protected     bool
	// Admin is true when the login can change settings, and so get around
	// branch protection.
	Admin bool
}

// CommitParent is one parent of a commit.
type CommitParent struct {
	SHA string
}

// CommitFile is one file a commit changed.
type CommitFile struct {
	Filename         string
	PreviousFilename string
	Status           string
	Additions        int
	Deletions        int
	Changes          int
	Patch            string
}

// Commit is a commit's parents and the files it changed.
type Commit struct {
	SHA     string
	Parents []CommitParent
	Files   []CommitFile
}
