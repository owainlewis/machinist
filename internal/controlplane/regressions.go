package controlplane

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/tickets"
)

type issueActor struct{ Login, Type string }
type regressionIssue struct {
	Number             int
	Title, Body, State string
	User               issueActor
	Pull               json.RawMessage `json:"pull_request"`
	Created            time.Time       `json:"created_at"`
	Updated            time.Time       `json:"updated_at"`
	Comments           *int
	Labels             []json.RawMessage
	ClosedBy           issueActor `json:"closed_by"`
	Reason             string     `json:"state_reason"`
}

func regressionReport(r tickets.Regression) (string, string) {
	return "Regression in " + r.Check.Name, fmt.Sprintf("The scheduled check failed twice on default branch commit %s.\n\nWorkflow runs %d (attempt %d) and %d (attempt %d).\n\n<!-- machinist-regression:%s -->",
		r.Failed.SHA, r.Failed.Runs[0], r.Failed.Attempts[0], r.Failed.Runs[1], r.Failed.Attempts[1], r.Marker)
}

func (i regressionIssue) matches(r tickets.Regression) bool {
	title, body := regressionReport(r)
	return i.Number > 0 && (r.Number == 0 || r.Number == i.Number) && len(i.Pull) == 0 && i.User.Type == "Bot" && i.User.Login == r.Actor && i.Title == title && i.Body == body
}

func (s *Server) maintainRegression(ctx context.Context, w config.Workstream, claim string, queue []ghclient.QueueItem) error {
	app, ok := s.state().app.(regressionApp)
	if !ok || w.Mode != "maintain" || !w.Regression.Valid() {
		return errObservationAuth
	}
	actor, err := app.Identity(ctx)
	if err != nil || !strings.HasSuffix(actor.Name, "[bot]") {
		return errObservationAuth
	}
	token, err := app.RegressionToken(ctx, w.Repo, false)
	if err != nil || token == "" {
		return errObservationAuth
	}
	c := regressionClient{server: s, app: app, w: w, claim: claim, actor: actor.Name, read: token}
	incidents, err := s.store.Regressions(ctx, w)
	if err != nil {
		return err
	}
	for _, r := range incidents {
		if r.Status == "closed" || r.Status == "external" || r.Status == "dismissed" {
			continue
		}
		switch r.Status {
		case "filing":
			return c.recoverFiling(ctx, r)
		case "closing":
			return c.confirmClosure(ctx, r)
		case "held", "open":
			return c.verify(ctx, r)
		default:
			return errRegression
		}
	}
	if !w.Regression.File {
		return nil
	}
	for _, item := range queue {
		if strings.Contains(strings.ToLower(item.Title), w.Regression.Name) {
			return nil
		}
	}
	failed, ok, err := c.proof(ctx, "failure")
	if err != nil || !ok {
		return err
	}
	if known, err := s.store.RegressionKnown(ctx, w.Repo, failed.SHA); err != nil || known {
		return err
	}
	if err := c.authorize(ctx, failed, "failure"); err != nil {
		return err
	}
	// Refresh the duplicate search after checking the workflow.
	fresh, err := s.readQueue(ctx, w, claim)
	if err != nil {
		return err
	}
	for _, item := range fresh {
		if strings.Contains(strings.ToLower(item.Title), w.Regression.Name) {
			return nil
		}
	}
	head, err := c.head(ctx)
	if err != nil {
		return err
	}
	if head.SHA != failed.SHA || head.Branch != failed.Branch {
		return errRegression
	}
	r, err := s.store.RecordRegression(ctx, w, claim, tickets.Regression{Actor: c.actor, Failed: failed}, "filing")
	if err != nil {
		return err
	}
	title, body := regressionReport(r)
	var result regressionIssue
	if err := c.request(ctx, "/issues", map[string]string{"title": title, "body": body}, &result); err != nil {
		return err
	}
	if !result.matches(r) {
		return errRegression
	}
	return c.confirmFiling(ctx, r, result.Number)
}

// An ambiguous POST is never repeated. Look only for the exact report and
// per-incident marker from this App, including issues closed during downtime.
func (c regressionClient) recoverFiling(ctx context.Context, r tickets.Regression) error {
	for page := 1; page <= 10; page++ {
		var issues []regressionIssue
		path := fmt.Sprintf("/issues?state=all&creator=%s&sort=created&direction=desc&per_page=100&page=%d", url.QueryEscape(r.Actor), page)
		if err := c.request(ctx, path, nil, &issues); err != nil {
			return err
		}
		for _, i := range issues {
			if i.Number > 0 && len(i.Pull) == 0 && i.User.Type == "Bot" && i.User.Login == r.Actor && strings.Contains(i.Body, "<!-- machinist-regression:"+r.Marker+" -->") {
				return c.confirmFiling(ctx, r, i.Number)
			}
		}
		if len(issues) < 100 {
			break
		}
	}
	return errRegression
}

func (c regressionClient) issue(ctx context.Context, n int) (regressionIssue, error) {
	var i regressionIssue
	err := c.request(ctx, fmt.Sprintf("/issues/%d", n), nil, &i)
	if err == nil && (i.Number != n || len(i.Pull) != 0) {
		err = errRegression
	}
	return i, err
}

func (c regressionClient) confirmFiling(ctx context.Context, r tickets.Regression, n int) error {
	i, err := c.issue(ctx, n)
	if err != nil {
		return err
	}
	if i.User.Type != "Bot" || i.User.Login != r.Actor || !strings.Contains(i.Body, "<!-- machinist-regression:"+r.Marker+" -->") {
		return errRegression
	}
	r.Number = n
	if i.State == "closed" {
		return c.external(ctx, r)
	}
	if i.State != "open" {
		return errRegression
	}
	r, err = c.server.store.RecordRegression(ctx, c.w, c.claim, r, "open")
	if err == nil && !i.matches(r) {
		return c.hold(ctx, r)
	}
	return err
}

func (c regressionClient) external(ctx context.Context, r tickets.Regression) error {
	_, err := c.server.store.RecordRegression(ctx, c.w, c.claim, r, "external")
	return err
}

func (c regressionClient) hold(ctx context.Context, r tickets.Regression) error {
	_, err := c.server.store.RecordRegression(ctx, c.w, c.claim, r, "held")
	return err
}

func (c regressionClient) untouched(ctx context.Context, r tickets.Regression) (bool, error) {
	var events []json.RawMessage
	if err := c.request(ctx, fmt.Sprintf("/issues/%d/events?per_page=1", r.Number), nil, &events); err != nil {
		return false, err
	}
	i, err := c.issue(ctx, r.Number)
	if err != nil {
		return false, err
	}
	return i.matches(r) && i.State == "open" && !i.Created.IsZero() && i.Created.Equal(i.Updated) &&
		i.Comments != nil && *i.Comments == 0 && i.Labels != nil && len(i.Labels) == 0 && events != nil && len(events) == 0, nil
}

func (c regressionClient) verify(ctx context.Context, r tickets.Regression) error {
	p := c.w.Regression
	current, err := c.issue(ctx, r.Number)
	if err != nil {
		return err
	}
	if current.State == "closed" {
		return c.external(ctx, r)
	}
	// Replacing the App can never transfer closure authority. The new
	// installation may still observe the previous report's resolution.
	if r.Actor != c.actor && r.Status == "open" {
		return c.hold(ctx, r)
	}
	if r.Status == "held" {
		return nil
	}
	original := r.Check
	original.File, original.Close = p.File, p.Close
	if original != p {
		return c.hold(ctx, r)
	}
	if !p.Close {
		return nil
	}
	clean, err := c.untouched(ctx, r)
	if err != nil {
		return err
	}
	if !clean {
		return c.hold(ctx, r)
	}
	proof, ok, err := c.proof(ctx, "success")
	if err != nil || !ok || proof.SHA == r.Failed.SHA || proof.Branch != r.Failed.Branch {
		return err
	}
	var comparison comparisonStatus
	if err := c.request(ctx, "/compare/"+r.Failed.SHA+"..."+proof.SHA+"?per_page=1", nil, &comparison); err != nil {
		return err
	}
	if comparison != "ahead" {
		return nil
	}
	if err := c.authorize(ctx, proof, "success"); err != nil {
		return err
	}
	clean, err = c.untouched(ctx, r)
	if err != nil {
		return err
	}
	if !clean {
		return c.hold(ctx, r)
	}
	head, err := c.head(ctx)
	if err != nil {
		return err
	}
	if head.SHA != proof.SHA || head.Branch != proof.Branch {
		return errRegression
	}
	r.Verified = &proof
	r, err = c.server.store.RecordRegression(ctx, c.w, c.claim, r, "closing")
	if err != nil {
		return err
	}
	var result regressionIssue
	if err := c.request(ctx, fmt.Sprintf("/issues/%d", r.Number), map[string]string{"state": "closed", "state_reason": "completed"}, &result); err != nil {
		return err
	}
	return c.confirmClosure(ctx, r)
}

func (c regressionClient) confirmClosure(ctx context.Context, r tickets.Regression) error {
	i, err := c.issue(ctx, r.Number)
	if err != nil {
		return err
	}
	if i.State == "closed" && i.ClosedBy.Login != "" && i.ClosedBy.Login != r.Actor {
		return c.external(ctx, r)
	}
	if !i.matches(r) || i.State != "closed" || i.Reason != "completed" || i.ClosedBy.Type != "Bot" || i.ClosedBy.Login != r.Actor {
		return c.hold(ctx, r)
	}
	_, err = c.server.store.RecordRegression(ctx, c.w, c.claim, r, "closed")
	return err
}
