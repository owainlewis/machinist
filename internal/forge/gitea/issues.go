package gitea

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/owainlewis/machinist/internal/forge"
)

// Issue reads an issue, or a pull request's conversation.
func (f *Forge) Issue(ctx context.Context, repository string, number int) (forge.Issue, error) {
	path, err := repositoryPath(repository, "issues", strconv.Itoa(number))
	if err != nil {
		return forge.Issue{}, err
	}
	var found struct {
		Title       string `json:"title"`
		Body        string `json:"body"`
		PullRequest *struct {
			Merged bool `json:"merged"`
		} `json:"pull_request"`
	}
	if err := f.do(ctx, "read issue", http.MethodGet, path, nil, nil, &found); err != nil {
		return forge.Issue{}, err
	}
	return forge.Issue{Title: found.Title, Body: found.Body, PullRequest: found.PullRequest != nil}, nil
}

// PostComment comments on an issue or pull request.
func (f *Forge) PostComment(ctx context.Context, repository string, number int, body string) error {
	path, err := repositoryPath(repository, "issues", strconv.Itoa(number), "comments")
	if err != nil {
		return err
	}
	return f.do(ctx, "post comment", http.MethodPost, path, nil, map[string]string{"body": body}, nil)
}

// Comments lists a pull request's comments, oldest first. Gitea cannot hide
// a comment, so none is hidden.
func (f *Forge) Comments(ctx context.Context, repository string, number int) ([]forge.Comment, error) {
	path, err := repositoryPath(repository, "issues", strconv.Itoa(number), "comments")
	if err != nil {
		return nil, err
	}
	found, err := list[struct {
		Body string `json:"body"`
	}](ctx, f, "read comments", path, nil)
	if err != nil {
		return nil, err
	}
	comments := make([]forge.Comment, len(found))
	for i, comment := range found {
		comments[i] = forge.Comment{Body: comment.Body}
	}
	return comments, nil
}

type label struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description"`
}

func (f *Forge) issueLabels(ctx context.Context, repository string, number int) ([]label, error) {
	path, err := repositoryPath(repository, "issues", strconv.Itoa(number), "labels")
	if err != nil {
		return nil, err
	}
	var found []label
	return found, f.do(ctx, "read labels", http.MethodGet, path, nil, nil, &found)
}

// Labels lists the names of a pull request's labels.
func (f *Forge) Labels(ctx context.Context, repository string, number int) ([]string, error) {
	found, err := f.issueLabels(ctx, repository, number)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(found))
	for i, label := range found {
		names[i] = label.Name
	}
	return names, nil
}

// AddLabel puts a label on a pull request. Gitea adds labels by ID, so it
// finds the repository's label by name, creating it when there is none.
func (f *Forge) AddLabel(ctx context.Context, repository string, number int, wanted forge.Label) error {
	path, err := repositoryPath(repository, "labels")
	if err != nil {
		return err
	}
	labels, err := list[label](ctx, f, "read labels", path, nil)
	if err != nil {
		return err
	}
	var id int64
	for _, existing := range labels {
		if existing.Name == wanted.Name {
			id = existing.ID
			break
		}
	}
	if id == 0 {
		var created label
		request := map[string]string{"name": wanted.Name, "color": "#" + strings.TrimPrefix(wanted.Color, "#"), "description": wanted.Description}
		if err := f.do(ctx, "create label", http.MethodPost, path, nil, request, &created); err != nil {
			return err
		}
		id = created.ID
	}
	if path, err = repositoryPath(repository, "issues", strconv.Itoa(number), "labels"); err != nil {
		return err
	}
	return f.do(ctx, "add label", http.MethodPost, path, nil, map[string][]int64{"labels": {id}}, nil)
}

// RemoveLabel takes a label off a pull request, if it has it.
func (f *Forge) RemoveLabel(ctx context.Context, repository string, number int, name string) error {
	found, err := f.issueLabels(ctx, repository, number)
	if err != nil {
		return err
	}
	for _, existing := range found {
		if existing.Name != name {
			continue
		}
		path, err := repositoryPath(repository, "issues", strconv.Itoa(number), "labels", strconv.FormatInt(existing.ID, 10))
		if err != nil {
			return err
		}
		return f.do(ctx, "remove label", http.MethodDelete, path, nil, nil, nil)
	}
	return nil
}
