package controlplane

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/tickets"
)

type closureEvent struct {
	ID    int64
	Event string
	Actor issueActor
	At    time.Time `json:"created_at"`
}
type closureTimeline []closureEvent

// Only a complete history with the original App closure is evidence.
// Check the event window even if a reopened issue is closed again.
func (events closureTimeline) verdict(r tickets.Regression, asOf time.Time) string {
	var closed time.Time
	var previous time.Time
	reopened, isClosed := false, false
	seen := map[int64]bool{}
	for _, e := range events {
		if e.ID <= 0 || seen[e.ID] || e.At.IsZero() || e.Event == "" || e.At.Before(previous) {
			return "unavailable"
		}
		seen[e.ID] = true
		previous = e.At
		switch e.Event {
		case "closed":
			if isClosed {
				return "unavailable"
			}
			isClosed = true
			if !closed.IsZero() {
				continue
			}
			if e.Actor.Login != r.Actor || e.Actor.Type != "Bot" || e.At.After(r.Updated.Add(5*time.Minute)) || e.At.Add(tickets.ClosureWindow).After(asOf) {
				return "unavailable"
			}
			closed = e.At
		case "reopened":
			if !isClosed {
				return "unavailable"
			}
			isClosed = false
			if e.At.Before(closed.Add(tickets.ClosureWindow)) {
				reopened = true
			}
		}
	}
	if closed.IsZero() {
		return "unavailable"
	}
	if reopened {
		return "reopened"
	}
	return "stable"
}

var revertMarker = regexp.MustCompile(`(?m)^This reverts commit ([a-f0-9]{40})(?:\.|, reversing\r?\nchanges made to [a-f0-9]{40}\.)\r?$`)

type recentCommit struct {
	SHA    string
	Commit struct{ Message *string }
}

// Measurements are best effort and read only. Keep evidence gaps visible,
// without delaying a healthy queue scan or changing authority to act.
func (s *Server) measureQuality(ctx context.Context, w config.Workstream, claim string) error {
	app, ok := s.state().app.(interface {
		regressionApp
		ObservationToken(context.Context, string) (string, error)
	})
	if !ok {
		return errObservationAuth
	}
	p, err := s.store.QualityPlan(ctx, w)
	if err != nil || len(p.Due)+len(p.Landed) == 0 {
		return err
	}
	token, err := app.ObservationToken(ctx, w.Repo)
	if err != nil || token == "" {
		return errObservationAuth
	}
	c := regressionClient{server: s, app: app, w: w, claim: claim, read: token}
	for i, r := range p.Due {
		var events closureTimeline
		// Reserve time for the rest of the batch, including the commit sample.
		budget := 2 * time.Second
		if end, ok := ctx.Deadline(); ok {
			budget = min(budget, time.Until(end)/time.Duration(len(p.Due)-i+1))
		}
		one, stop := context.WithTimeout(ctx, budget)
		err := c.request(one, fmt.Sprintf("/issues/%d/events?per_page=100", r.Number), nil, &events)
		stop()
		if ghclient.IsRateLimit(err) {
			return err
		}
		value := "unavailable"
		if err == nil {
			value = events.verdict(r, p.AsOf)
		}
		if err = s.store.RecordClosureQuality(ctx, w, claim, r.Number, value); err != nil {
			return err
		}
	}
	if len(p.Landed) == 0 {
		return nil
	}
	var commits []recentCommit
	if err := c.request(ctx, "/commits?per_page=100", nil, &commits); err != nil {
		return err
	}
	if len(commits) == 0 {
		return errRegression
	}
	var found []tickets.Revert
	for _, commit := range commits {
		if !commitID.MatchString(commit.SHA) || commit.Commit.Message == nil {
			return errRegression
		}
		for _, match := range revertMarker.FindAllStringSubmatch(*commit.Commit.Message, -1) {
			if number := p.Landed[match[1]]; number > 0 && commit.SHA != match[1] {
				found = append(found, tickets.Revert{Number: number, SHA: commit.SHA})
				delete(p.Landed, match[1])
			}
		}
	}
	return s.store.RecordRevertSample(ctx, w, claim, found)
}
