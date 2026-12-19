// Package forgetest is an in-memory forge for tests.
package forgetest

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/owainlewis/machinist/internal/forge"
)

// PR is one pull request the fake holds.
type PR struct {
	Number   int
	Head     string // the branch
	Base     string
	Title    string
	Body     string
	State    forge.PRState
	SHA      string
	Comments []forge.Comment
	Labels   []string
}

// Forge is an in-memory forge for one repository. Fail makes the named
// operation fail with that error.
type Forge struct {
	mu        sync.Mutex
	Site      forge.Site
	PRs       []*PR
	RepoLabel map[string]forge.Label
	Fail      map[string]error
	Calls     []string
}

var _ forge.Forge = (*Forge)(nil)

// New returns an empty fake forge on github.com.
func New() *Forge {
	return &Forge{Site: forge.GitHub(), RepoLabel: map[string]forge.Label{}, Fail: map[string]error{}}
}

// AddPR adds a pull request and returns it.
func (f *Forge) AddPR(pr PR) *PR {
	f.mu.Lock()
	defer f.mu.Unlock()
	if pr.Number == 0 {
		pr.Number = len(f.PRs) + 1
	}
	if pr.State == "" {
		pr.State = forge.PROpen
	}
	added := pr
	f.PRs = append(f.PRs, &added)
	return &added
}

func (f *Forge) call(name string) error {
	f.Calls = append(f.Calls, name)
	return f.Fail[name]
}

func (f *Forge) find(number int) (*PR, error) {
	for _, pr := range f.PRs {
		if pr.Number == number {
			return pr, nil
		}
	}
	return nil, notFound{fmt.Sprintf("no pull request %d", number)}
}

type refused struct{ message string }

func (e refused) Error() string                   { return e.message }
func (e refused) ForgeErrorKind() forge.ErrorKind { return forge.ErrorRefused }

type notFound struct{ message string }

func (e notFound) Error() string                   { return e.message }
func (e notFound) ForgeErrorKind() forge.ErrorKind { return forge.ErrorNotFound }

func (f *Forge) FindPR(_ context.Context, _, branch string) (*forge.PRRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("FindPR"); err != nil {
		return nil, err
	}
	var found *forge.PRRef
	for _, pr := range f.PRs {
		if pr.Head != branch {
			continue
		}
		reference := &forge.PRRef{Number: pr.Number, State: pr.State}
		if pr.State == forge.PROpen {
			return reference, nil
		}
		if found == nil || reference.Number > found.Number {
			found = reference
		}
	}
	return found, nil
}

func (f *Forge) PullRequest(_ context.Context, repository string, number int) (forge.PullRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("PullRequest"); err != nil {
		return forge.PullRequest{}, err
	}
	pr, err := f.find(number)
	if err != nil {
		return forge.PullRequest{}, err
	}
	return forge.PullRequest{Number: pr.Number, URL: f.Site.PullRequestURL(repository, pr.Number), State: pr.State, MergeState: forge.MergeReady, Head: pr.SHA}, nil
}

func (f *Forge) Checks(context.Context, string, int) ([]forge.Check, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return nil, f.call("Checks")
}

func (f *Forge) Merge(_ context.Context, _ string, number int, head string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("Merge"); err != nil {
		return "", err
	}
	pr, err := f.find(number)
	if err != nil {
		return "", err
	}
	if head != pr.SHA {
		return "", refused{"head out of date"}
	}
	pr.State = forge.PRMerged
	return "merged" + pr.SHA, nil
}

func (f *Forge) UpdateBranch(context.Context, string, int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.call("UpdateBranch")
}

func (f *Forge) Reviews(context.Context, string, int) ([]forge.Review, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return nil, f.call("Reviews")
}

func (f *Forge) Issue(context.Context, string, int) (forge.Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("Issue"); err != nil {
		return forge.Issue{}, err
	}
	return forge.Issue{}, notFound{"no issues"}
}

func (f *Forge) PostComment(_ context.Context, _ string, number int, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("PostComment"); err != nil {
		return err
	}
	pr, err := f.find(number)
	if err != nil {
		return err
	}
	pr.Comments = append(pr.Comments, forge.Comment{Body: body})
	return nil
}

func (f *Forge) RepositoryAccess(context.Context, string) (forge.Access, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return forge.Access{DefaultBranch: "main"}, f.call("RepositoryAccess")
}

func (f *Forge) Commit(context.Context, string, string) (forge.Commit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return forge.Commit{}, f.call("Commit")
}

func (f *Forge) Comments(_ context.Context, _ string, number int) ([]forge.Comment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("Comments"); err != nil {
		return nil, err
	}
	pr, err := f.find(number)
	if err != nil {
		return nil, err
	}
	return slices.Clone(pr.Comments), nil
}

func (f *Forge) Labels(_ context.Context, _ string, number int) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("Labels"); err != nil {
		return nil, err
	}
	pr, err := f.find(number)
	if err != nil {
		return nil, err
	}
	return slices.Clone(pr.Labels), nil
}

func (f *Forge) AddLabel(_ context.Context, _ string, number int, label forge.Label) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("AddLabel"); err != nil {
		return err
	}
	pr, err := f.find(number)
	if err != nil {
		return err
	}
	f.RepoLabel[label.Name] = label
	if !slices.Contains(pr.Labels, label.Name) {
		pr.Labels = append(pr.Labels, label.Name)
	}
	return nil
}

func (f *Forge) RemoveLabel(_ context.Context, _ string, number int, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("RemoveLabel"); err != nil {
		return err
	}
	pr, err := f.find(number)
	if err != nil {
		return err
	}
	pr.Labels = slices.DeleteFunc(pr.Labels, func(label string) bool { return label == name })
	return nil
}

func (f *Forge) OpenPR(_ context.Context, _ string, opened forge.NewPR) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("OpenPR"); err != nil {
		return 0, err
	}
	pr := &PR{Number: len(f.PRs) + 1, Head: opened.Head, Base: opened.Base, Title: opened.Title, Body: opened.Body, State: forge.PROpen, SHA: "sha-" + opened.Head}
	f.PRs = append(f.PRs, pr)
	return pr.Number, nil
}

func (f *Forge) EditPR(_ context.Context, _ string, number int, title, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("EditPR"); err != nil {
		return err
	}
	pr, err := f.find(number)
	if err != nil {
		return err
	}
	pr.Title, pr.Body = title, body
	return nil
}
