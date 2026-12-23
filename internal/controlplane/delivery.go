package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/tickets"
)

var errDeliveryUnavailable = errors.New("waiting for GitHub delivery evidence")

func (s *Server) deliveryClient(ctx context.Context, w config.Workstream) (deliveryClient, error) {
	app, ok := s.state().app.(deliveryApp)
	if !ok {
		return deliveryClient{}, tickets.ErrDeliveryHeld
	}
	actor, err := app.Identity(ctx)
	if err != nil {
		return deliveryClient{}, errDeliveryUnavailable
	}
	if !strings.HasSuffix(actor.Name, "[bot]") {
		return deliveryClient{}, tickets.ErrDeliveryHeld
	}
	read, err := app.DeliveryToken(ctx, w.Repo, false)
	if err != nil {
		return deliveryClient{}, errDeliveryUnavailable
	}
	if read == "" {
		return deliveryClient{}, tickets.ErrDeliveryHeld
	}
	return deliveryClient{server: s, app: app, w: w, read: read, actor: actor.Name}, nil
}

func (s *Server) supervise(ctx context.Context, t tickets.Ticket, watch ship.Watch, action string) (*tickets.DeliveryRequest, error) {
	owner, err := s.store.DeliveryOwner(ctx, t.Repo)
	if err != nil {
		return nil, err
	}
	cfg := s.state().config
	var w config.Workstream
	for _, candidate := range cfg.Workstreams {
		if strings.EqualFold(candidate.Repo, t.Repo) && candidate.Delivery.Enabled() {
			w = candidate
			break
		}
	}
	if owner == "" && w.Name == "" {
		return nil, nil
	}
	if owner == "" || w.Name != owner || w.Mode != "maintain" {
		return nil, tickets.ErrStreamChanged
	}
	if err := s.store.CheckDelivery(ctx, w); err != nil {
		return nil, err
	}
	if t.Gate != nil && t.Gate.Decision != tickets.GateDecisionApproved {
		return nil, tickets.ErrDeliveryHeld
	}
	switch action {
	case "merge":
		if !w.Delivery.Merge {
			return nil, tickets.ErrStreamChanged
		}
		if cfg.GitHub.AutoMerge == nil || !cfg.GitHub.AutoMerges() || !watch.Accepted || watch.Hold != "" {
			return nil, tickets.ErrDeliveryHeld
		}
	case "repair":
		if !w.Delivery.Repair || cfg.GitHub.StewardRetryLimit() <= t.StewardRetries {
			return nil, tickets.ErrDeliveryHeld
		}
	default:
		// Updating a branch would invalidate the reviewed commit.
		return nil, tickets.ErrDeliveryHeld
	}
	c, err := s.deliveryClient(ctx, w)
	if err != nil {
		return nil, err
	}
	r, err := c.inspect(ctx, t.PRNumber)
	if err != nil {
		return nil, err
	}
	if !r.owned(t, watch, c.actor) {
		return nil, tickets.ErrDeliveryHeld
	}
	d := tickets.Delivery{Number: t.PRNumber, Head: watch.Head, Ticket: t.ID, Actor: c.actor, Action: action}
	if action == "merge" {
		if r.PullRequest.ReviewDecision == "REVIEW_REQUIRED" {
			return nil, tickets.ErrDeliveryWaiting
		}
		approved, ok := r.eligible(w.Delivery, t, watch)
		if !ok {
			return nil, tickets.ErrDeliveryHeld
		}
		d.Approved = approved
	}
	return &tickets.DeliveryRequest{Stream: w, Delivery: d}, nil
}

func (s *Server) mergeDelivery(ctx context.Context, t tickets.Ticket, d tickets.DeliveryRequest) (string, error) {
	w := d.Stream
	c, err := s.deliveryClient(ctx, w)
	if errors.Is(err, errDeliveryUnavailable) {
		return "", &ship.TransientError{Err: err}
	}
	if err != nil || c.actor != d.Actor {
		return "", tickets.ErrDeliveryHeld
	}
	token, err := c.app.DeliveryToken(ctx, w.Repo, true)
	if err != nil {
		return "", &ship.TransientError{Err: errDeliveryUnavailable}
	}
	if token == "" {
		return "", tickets.ErrDeliveryHeld
	}
	var watch ship.Watch
	if json.Unmarshal([]byte(t.Shipping), &watch) != nil {
		return "", tickets.ErrDeliveryHeld
	}
	fresh, err := s.supervise(ctx, t, watch, "merge")
	if errors.Is(err, errDeliveryUnavailable) || errors.Is(err, tickets.ErrStreamChanged) || errors.Is(err, tickets.ErrDeliveryWaiting) {
		return "", &ship.TransientError{Err: err}
	}
	if err != nil || fresh == nil || *fresh != d {
		return "", tickets.ErrDeliveryHeld
	}
	if err := s.store.ReserveMerge(ctx, d, t); err != nil {
		if !errors.Is(err, tickets.ErrDeliveryHeld) {
			return "", &ship.TransientError{Err: err}
		}
		return "", tickets.ErrDeliveryHeld
	}
	cfg := s.state().config
	if cfg.GitHub.AutoMerge == nil || !cfg.GitHub.AutoMerges() || s.store.CheckDelivery(ctx, w) != nil {
		return "", tickets.ErrDeliveryHeld
	}
	if ok, err := s.store.StillShipping(ctx, t); err != nil || !ok {
		return "", tickets.ErrDeliveryHeld
	}
	// A timeout can mean the merge was applied. Always inspect the provider
	// before attributing it, even when the response looked successful.
	sendErr := c.merge(ctx, d.Delivery, token)
	sha, err := c.settle(ctx, d.Delivery, false)
	if err != nil {
		return "", err
	}
	if sha == "" {
		if sendErr != nil {
			return "", sendErr
		}
		return "", tickets.ErrDeliveryHeld
	}
	return sha, nil
}

func (c deliveryClient) settle(ctx context.Context, d tickets.Delivery, recovery bool) (string, error) {
	r, err := c.inspect(ctx, d.Number)
	if err != nil {
		return "", err
	}
	pr := r.PullRequest
	switch {
	case pr.State == "MERGED" && commitID.MatchString(pr.MergeCommit.OID):
		d.Landed = pr.MergeCommit.OID
		switch {
		case pr.HeadRefOid != d.Head || pr.MergedBy.Login == "":
			d.Result = "unknown"
		case !pr.MergedBy.matchesBot(d.Actor):
			d.Result = "external"
		case d.Approved:
			d.Result = "approved_merge"
		default:
			d.Result = "merged"
		}
	case pr.State == "CLOSED":
		d.Result = "external"
	case recovery && pr.State == "OPEN":
		d.Result = "unconfirmed"
	default:
		return "", tickets.ErrDeliveryHeld
	}
	if err := c.server.store.SettleMerge(ctx, c.w, d); err != nil {
		return "", err
	}
	if d.Result == "merged" || d.Result == "approved_merge" {
		return d.Landed, nil
	}
	return "", nil
}

// Reconcile the durable outbox independently of the engine's PR watcher.
// Settled jobs can disappear from that watcher before the next scan.
func (s *Server) reconcileDelivery(ctx context.Context, w config.Workstream, claim string) error {
	pending, err := s.store.PendingMerges(ctx, w)
	if err != nil || len(pending) == 0 {
		return err
	}
	c, err := s.deliveryClient(ctx, w)
	if err != nil {
		return err
	}
	for _, d := range pending {
		if err := s.store.CheckScan(ctx, w, claim); err != nil {
			return err
		}
		if _, err = c.settle(ctx, d, true); err != nil && !errors.Is(err, tickets.ErrStreamChanged) {
			return err
		}
	}
	return nil
}
