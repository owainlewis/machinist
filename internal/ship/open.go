package ship

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/owainlewis/machinist/internal/forge"
)

// OpenOptions configures opening the job's pull request.
type OpenOptions struct {
	Forge      forge.Forge
	Repository string
	// Branch is the job's branch, already pushed.
	Branch string
	// Base is the branch to merge into, or empty for the default branch.
	Base  string
	Title string
	Body  string
	Log   io.Writer
}

// maxTitle is the longest pull request title the forges accept.
const maxTitle = 255

// OpenPR opens the pull request for the job's branch, or, when the branch
// already has an open one, replaces its title and body. Either way it
// returns the pull request.
func OpenPR(ctx context.Context, options OpenOptions) (forge.PullRequest, error) {
	if options.Log == nil {
		options.Log = io.Discard
	}
	title := strings.TrimSpace(options.Title)
	if title == "" {
		return forge.PullRequest{}, errors.New("the pull request needs a title")
	}
	if len([]rune(title)) > maxTitle || strings.ContainsAny(title, "\r\n") {
		return forge.PullRequest{}, fmt.Errorf("the pull request title must be one line of at most %d characters", maxTitle)
	}
	if options.Branch == "" {
		return forge.PullRequest{}, errors.New("no branch to open a pull request from")
	}
	found, err := options.Forge.FindPR(ctx, options.Repository, options.Branch)
	if err != nil {
		return forge.PullRequest{}, fmt.Errorf("find the pull request: %s", forge.Answer(err))
	}
	if found != nil && found.State == forge.PROpen {
		if err := options.Forge.EditPR(ctx, options.Repository, found.Number, title, options.Body); err != nil {
			return forge.PullRequest{}, fmt.Errorf("update pull request #%d: %s", found.Number, forge.Answer(err))
		}
		return readOpened(ctx, options, found.Number, "Updated")
	}
	number, err := options.Forge.OpenPR(ctx, options.Repository, forge.NewPR{Head: options.Branch, Base: options.Base, Title: title, Body: options.Body})
	if err != nil {
		return forge.PullRequest{}, fmt.Errorf("open the pull request: %s", forge.Answer(err))
	}
	return readOpened(ctx, options, number, "Opened")
}

func readOpened(ctx context.Context, options OpenOptions, number int, did string) (forge.PullRequest, error) {
	pr, err := options.Forge.PullRequest(ctx, options.Repository, number)
	if err != nil {
		return forge.PullRequest{}, fmt.Errorf("read pull request #%d: %s", number, forge.Answer(err))
	}
	fmt.Fprintf(options.Log, "%s pull request #%d: %s\n", did, pr.Number, pr.URL)
	return pr, nil
}

// LabelPR puts a label on the open pull request on branch, if there is one.
func LabelPR(ctx context.Context, repositories forge.Forge, repository, branch string, label forge.Label) error {
	if label.Name == "" || strings.ContainsAny(label.Name, "\r\n,") || strings.HasPrefix(label.Name, "-") {
		return errors.New("the label needs a one-line name with no comma that does not start with -")
	}
	if len(label.Color) != 6 || strings.Trim(strings.ToLower(label.Color), "0123456789abcdef") != "" {
		return fmt.Errorf("the label color %q is not six hex digits", label.Color)
	}
	if branch == "" {
		return errors.New("no branch whose pull request to label")
	}
	found, err := repositories.FindPR(ctx, repository, branch)
	if err != nil {
		return fmt.Errorf("find the pull request: %s", forge.Answer(err))
	}
	if found == nil || found.State != forge.PROpen {
		return nil
	}
	if err := repositories.AddLabel(ctx, repository, found.Number, label); err != nil {
		return fmt.Errorf("label pull request #%d: %s", found.Number, forge.Answer(err))
	}
	return nil
}
