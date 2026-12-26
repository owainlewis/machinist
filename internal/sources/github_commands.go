package sources

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/tickets"
)

const prFeed = "#pr-commands"

// ResetPRCommands starts a fresh window when a reload enables PR commands.
// An inactive tracker may never have polled during the disabled interval.
func (p *Poller) ResetPRCommands(ctx context.Context) error {
	return p.Store.SetCursor(ctx, p.Tracker.Name(), prFeed, p.clock())
}

func (p *Poller) pullRequestReplies(ctx context.Context) error {
	g, ok := p.Tracker.(*GitHubIssues)
	if !ok {
		return nil
	}
	if !g.PRCommands {
		// Forget the watermark once on disable. Re-enabling starts at the next poll.
		since, found, err := p.Store.Cursor(ctx, g.Name(), prFeed)
		if err != nil || !found || since.IsZero() {
			return err
		}
		return p.Store.SetCursor(ctx, g.Name(), prFeed, time.Time{})
	}
	// GitHub timestamps have second granularity. Leave the current second for
	// the next poll so concurrent comments on different PRs cannot leapfrog.
	end := p.clock().UTC().Truncate(time.Second).Add(-time.Nanosecond)
	return p.pollReplies(ctx, prFeed, end, func(ctx context.Context, since, until time.Time) ([]Reply, error) {
		var replies []Reply
		for _, repo := range g.Repositories {
			if err := validateGitHubRepo(repo); err != nil {
				return nil, err
			}
			assigned, err := g.openLabeledIssues(ctx, repo, g.label())
			if err != nil {
				return nil, err
			}
			for number := range assigned {
				issue := formatGitHubIssue(repo, number)
				job, err := p.Store.TicketBySourceKey(ctx, "github:"+issue)
				if errors.Is(err, tickets.ErrNotFound) {
					continue
				}
				if err != nil {
					return nil, err
				}
				if job.PRNumber <= 0 || job.Repo != repo || job.PRState == tickets.PRMerged || job.PRState == tickets.PRClosed {
					continue
				}
				commands, err := g.commands(ctx, job, issue, since, until)
				if err != nil {
					return nil, err
				}
				replies = append(replies, commands...)
			}
		}
		sort.SliceStable(replies, func(i, j int) bool { return replies[i].CreatedAt.Before(replies[j].CreatedAt) })
		return replies, nil
	})
}

type prComment struct {
	githubComment
	UpdatedAt time.Time `json:"updated_at"`
	Path      string    `json:"path"`
	Line      int       `json:"line"`
}

func (c prComment) command() string {
	if c.UpdatedAt.After(c.CreatedAt) || c.ID <= 0 || c.User == nil || c.User.Type != "User" || strings.Contains(c.Body, githubCommentMarker) {
		return ""
	}
	fields := strings.Fields(c.Body)
	if len(fields) < 2 || fields[0] != "/machinist" {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(c.Body), fields[0]))
}

func (g *GitHubIssues) commands(ctx context.Context, job tickets.Ticket, issue string, since, until time.Time) ([]Reply, error) {
	base := g.endpoint() + "/repos/" + job.Repo + "/"
	number := strconv.Itoa(job.PRNumber)
	var commands []Reply
	for _, kind := range []string{"issues", "pulls"} {
		query := url.Values{"since": {since.UTC().Format(time.RFC3339)}, "per_page": {strconv.Itoa(githubPageSize)}, "sort": {"created"}, "direction": {"asc"}}
		next := base + kind + "/" + number + "/comments?" + query.Encode()
		for page := 0; next != ""; page++ {
			if page >= maxGitHubReplyPages {
				return nil, ErrTooManyReplies
			}
			var comments []prComment
			link, err := g.doJSON(ctx, job.Repo, http.MethodGet, next, nil, &comments)
			if err != nil {
				return nil, err
			}
			past := false
			for _, c := range comments {
				if !until.IsZero() && c.CreatedAt.After(until) {
					past = true
					break
				}
				body := c.command()
				if body == "" || !c.CreatedAt.After(since) {
					continue
				}
				location := "PR #" + number
				if kind == "pulls" && c.Path != "" {
					location += fmt.Sprintf(" %q", c.Path)
					if c.Line > 0 {
						location += ":" + strconv.Itoa(c.Line)
					}
				}
				commands = append(commands, Reply{Key: "github:" + issue, Issue: issue, ID: fmt.Sprintf("pr-%s-%d", kind, c.ID), Author: c.User.Login, CreatedAt: c.CreatedAt, Body: location + "\n" + body})
			}
			if past {
				break
			}
			next = parseNextLink(link, g.endpoint())
		}
	}
	if len(commands) == 0 {
		return nil, nil
	}
	// The PR watcher may not have observed a close or a merge yet.
	var pr struct {
		State string
		Head  struct {
			Ref  string
			Repo struct {
				FullName string `json:"full_name"`
			}
		}
	}
	_, err := g.doJSON(ctx, job.Repo, http.MethodGet, base+"pulls/"+number, nil, &pr)
	if err != nil {
		return nil, err
	}
	if pr.State != "open" || pr.Head.Ref != job.Branch() || !strings.EqualFold(pr.Head.Repo.FullName, job.Repo) {
		return nil, nil
	}
	return commands, nil
}
