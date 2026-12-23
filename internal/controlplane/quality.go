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
func (events closureTimeline) verdict(r tickets.Regression) string {
	var closed time.Time
	var previous time.Time
	reopened := false
	for _, e := range events {
		if e.ID <= 0 || e.At.IsZero() || e.Event == "" || e.At.Before(previous) {
			return "unavailable"
		}
		previous = e.At
		switch e.Event {
		case "closed":
			if !closed.IsZero() {
				continue
			}
			if e.Actor.Login != r.Actor || e.Actor.Type != "Bot" || e.At.After(r.Updated) {
				return "unavailable"
			}
			closed = e.At
		case "reopened":
			if closed.IsZero() {
				return "unavailable"
			}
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

var revertMarker = regexp.MustCompile(`(?m)^This reverts commit ([a-f0-9]{40})\.$`)

type recentCommit struct {
	SHA    string
	Commit struct{ Message string }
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
	for _, r := range p.Due {
		var events closureTimeline
		err := c.request(ctx, fmt.Sprintf("/issues/%d/events?per_page=100", r.Number), nil, &events)
		if ghclient.IsRateLimit(err) {
			return err
		}
		value := "unavailable"
		if err == nil {
			value = events.verdict(r)
		}
		if err = s.store.RecordQuality(ctx, w, claim, r.Number, value, ""); err != nil {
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
	for _, commit := range commits {
		if !commitID.MatchString(commit.SHA) || commit.Commit.Message == "" {
			return errRegression
		}
		for _, match := range revertMarker.FindAllStringSubmatch(commit.Commit.Message, -1) {
			if number := p.Landed[match[1]]; number > 0 && commit.SHA != match[1] {
				if err := s.store.RecordQuality(ctx, w, claim, number, "revert", commit.SHA); err != nil {
					return err
				}
				delete(p.Landed, match[1])
			}
		}
	}
	return s.store.RecordQuality(ctx, w, claim, 0, "sample", "")
}
