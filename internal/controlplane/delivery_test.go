package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/engine"
	"github.com/owainlewis/machinist/internal/githubapp"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/tickets"
)

type deliveryFake struct {
	t             *testing.T
	s             *Server
	now           time.Time
	repo          deliveryRepo
	ticket        tickets.Ticket
	w             config.Workstream
	watch         ship.Watch
	bucket        string
	writes        int
	beforeWrite   func()
	drop, offline bool
}

func (f *deliveryFake) Identity(context.Context) (githubapp.Identity, error) {
	return githubapp.Identity{Name: "ci[bot]"}, nil
}
func (f *deliveryFake) Installed(context.Context, string) error { return nil }
func (f *deliveryFake) DeliveryToken(_ context.Context, repo string, write bool) (string, error) {
	if repo != f.w.Repo {
		f.t.Fatal(repo)
	}
	if write {
		if f.beforeWrite != nil {
			f.beforeWrite()
		}
		return "merge", nil
	}
	return "inspect", nil
}
func (f *deliveryFake) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != "api.github.com" {
		f.t.Fatal(req.URL)
	}
	var result any
	switch {
	case req.Method == "POST" && req.URL.Path == "/graphql":
		if req.Header.Get("Authorization") != "Bearer inspect" {
			f.t.Fatal("wrong read token")
		}
		if f.offline {
			return nil, io.ErrUnexpectedEOF
		}
		result = map[string]any{"data": map[string]any{"repository": f.repo}}
	case req.Method == "PUT" && req.URL.Path == "/repos/owner/repo/pulls/42/merge":
		f.writes++
		var payload map[string]string
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil || payload["sha"] != f.repo.PullRequest.HeadRefOid || req.Header.Get("Authorization") != "Bearer merge" {
			f.t.Fatal("bad mutation", err)
		}
		p := &f.repo.PullRequest
		p.State = "MERGED"
		p.MergedBy = p.Author
		p.MergeCommit.OID = strings.Repeat("f", 40)
		if f.drop {
			f.offline = true
			return nil, io.ErrUnexpectedEOF
		}
		result = map[string]any{"merged": true, "sha": p.MergeCommit.OID}
	default:
		f.t.Fatal(req.URL)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		f.t.Fatal(err)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
}
func (f *deliveryFake) PullRequest(context.Context) (ship.PullRequest, error) {
	return ship.PullRequest{Number: 42, State: "OPEN", MergeStateStatus: "CLEAN", HeadRefOid: f.repo.PullRequest.HeadRefOid}, nil
}
func (f *deliveryFake) Checks(context.Context) ([]ship.Check, error) {
	return []ship.Check{{Name: "unit", Bucket: f.bucket}}, nil
}
func (f *deliveryFake) Merge(context.Context, string) (string, error) {
	f.t.Fatal("ordinary merge bypassed supervisor")
	return "", nil
}
func (f *deliveryFake) UpdateBranch(context.Context) error {
	f.t.Fatal("unexpected branch update")
	return nil
}

func (f *deliveryFake) handoff(head string) {
	r := &f.repo
	f.watch = ship.Watch{Head: head, Accepted: true, ReviewedBase: r.DefaultBranchRef.Target.OID, PolicyBlob: r.Policy.OID, Since: f.now}
	p := &r.PullRequest
	p.HeadRefOid = head
	p.LatestReviews.Nodes[0].Commit.OID = head
	p.Commits.Nodes[0].Commit.OID = head
	body, _ := json.Marshal(f.watch)
	updated, changed, err := f.s.store.Apply(f.t.Context(), f.ticket.ID, tickets.StateWorking, tickets.Transition{State: tickets.StatePRReady, PRNumber: 42, Shipping: string(body), MergeGate: &tickets.MergeGate{Decision: "approve", Risk: "low", Reason: "tests only"}})
	if err != nil || !changed {
		f.t.Fatal(err)
	}
	f.ticket = updated
}

func newDelivery(t *testing.T) *deliveryFake {
	s := newFixture(t).server
	ctx := t.Context()
	f := &deliveryFake{t: t, s: s, now: time.Now().UTC(), bucket: "pass"}
	s.store.SetClock(func() time.Time { return f.now })
	policy := config.DeliveryPolicy{Repair: true, Merge: true, PolicyBlob: strings.Repeat("b", 40)}
	w := config.Workstream{Name: "maintain", Repo: "owner/repo", Mode: "maintain", Every: time.Hour, Objective: "Keep checks green", Delivery: policy}
	f.w = w
	s.app = f
	s.deliveryTransport = f
	s.config.Workstreams = []config.Workstream{w}
	on, off, one, zero := true, false, 1, 0
	s.config.GitHub.AutoMerge = &on
	s.config.GitHub.StewardRetries = &one
	s.engine.StewardRetries = 1
	s.engine.Reviews = nil
	s.engine.PullRequests = func(string, int) ship.GitHub { return f }
	s.engine.FindPR = func(context.Context, string, string) (*engine.PR, error) { return &engine.PR{Number: 42}, nil }
	if err := s.startObservation(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.store.ControlWorkstream(ctx, w, "resume", 0); err != nil {
		t.Fatal(err)
	}
	claim, err := s.store.ClaimScan(ctx, w)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.FinishScan(ctx, w, claim, nil, ""); err != nil {
		t.Fatal(err)
	}
	f.ticket, _, err = s.store.CreateTicket(ctx, tickets.NewTicket{Source: "api", SourceKey: "test", Repo: w.Repo, Title: "Fix parser", Body: "Check input", Agent: "default", CreatedBy: "tester"})
	if err != nil {
		t.Fatal(err)
	}
	r := &f.repo
	r.NameWithOwner = w.Repo
	r.Visibility = "PUBLIC"
	r.IsFork = &off
	r.ForkCount = &zero
	r.ForkingAllowed = &off
	r.DefaultBranchRef.Name = "main"
	r.DefaultBranchRef.Target.OID = strings.Repeat("a", 40)
	r.DefaultBranchRef.BranchProtectionRule = deliveryProtection{
		IsAdminEnforced: true, RequiresStatusChecks: true, RequiresStrictStatusChecks: true, RequiresConversationResolution: true, RequiredStatusCheckContexts: []string{"unit"},
		RequiresApprovingReviews: new(true), RequiredApprovingReviewCount: new(1), DismissesStaleReviews: true,
	}
	r.Policy = gitObject{OID: policy.PolicyBlob, Type: "Blob"}
	p := &r.PullRequest
	p.Number = 42
	p.Author = deliveryActor{Login: "ci", Type: "Bot"}
	p.HeadRepository.NameWithOwner = w.Repo
	p.HeadRefName = f.ticket.Branch()
	p.BaseRefName = "main"
	p.BaseRefOid = r.DefaultBranchRef.Target.OID
	p.State = "OPEN"
	p.MergeStateStatus = "CLEAN"
	p.IsCrossRepository = &off
	p.IsDraft = &off
	p.ReviewDecision = "APPROVED"
	p.ReviewThreads = deliveryPage[deliveryThread]{&zero, []deliveryThread{}}
	p.LatestReviews = deliveryPage[deliveryReview]{&one, []deliveryReview{{Author: deliveryActor{Login: "alice", Type: "User"}, State: "APPROVED", AuthorCanPushToRepository: true}}}
	p.Commits.Nodes = []deliveryCommit{{}}
	rollup := &p.Commits.Nodes[0].Commit.StatusCheckRollup
	rollup.State = "SUCCESS"
	rollup.Contexts = deliveryPage[deliveryCheck]{&one, []deliveryCheck{{Name: "unit", Status: "COMPLETED", Conclusion: "SUCCESS"}}}
	f.handoff(strings.Repeat("c", 40))
	return f
}

func (f *deliveryFake) check(state string) {
	f.t.Helper()
	if err := f.s.engine.CheckPRs(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
	got, err := f.s.store.Ticket(f.t.Context(), f.ticket.ID)
	if err != nil || got.State != state {
		f.t.Fatalf("want %s, state %s shipping %s, err %v", state, got.State, got.Shipping, err)
	}
	f.ticket = got
}
func (f *deliveryFake) pause() {
	ctx := f.t.Context()
	v, err := f.s.store.Workstream(ctx, f.w, false)
	if err != nil {
		f.t.Fatal(err)
	}
	if err = f.s.store.ControlWorkstream(ctx, f.w, "pause", v.Sequence); err != nil {
		f.t.Fatal(err)
	}
}

func TestDeliveryRepairsAndVerifies(t *testing.T) {
	f := newDelivery(t)
	f.bucket = "fail"
	f.check(tickets.StateWorking)
	if f.ticket.StewardRetries != 1 {
		t.Fatal("missing repair")
	}
	f.now = f.now.Add(time.Minute)
	f.handoff(strings.Repeat("d", 40))
	f.bucket = "pass"
	f.check(tickets.StateDone)
	v, err := f.s.store.Workstream(t.Context(), f.w, true)
	if err != nil || f.writes != 1 || v.History[0].Kind != "delivery_approved_merge" || v.History[2].Kind != "delivery_repair" ||
		v.Outcomes == nil || len(v.Outcomes.Approved) != 1 || v.Outcomes.Approved[0] != 42 || len(v.Outcomes.Merged) > 0 {
		t.Fatal(v.History, err)
	}
}

func TestDeliveryHoldsUnsafeActions(t *testing.T) {
	for _, name := range []string{"outside", "other branch", "no protection", "unknown visibility", "no human", "bot", "feedback", "missing CI", "wrong policy", "changed head", "revoked", "pause", "denied", "gate", "no verdict", "stale review"} {
		t.Run(name, func(t *testing.T) {
			f := newDelivery(t)
			p := &f.repo.PullRequest
			switch name {
			case "outside":
				p.HeadRepository.NameWithOwner = "fork/repo"
				f.bucket = "fail"
			case "other branch":
				p.HeadRefName = "other"
			case "no protection":
				f.repo.DefaultBranchRef.BranchProtectionRule = deliveryProtection{}
			case "unknown visibility":
				f.repo.Visibility = ""
			case "no human":
				p.LatestReviews = deliveryPage[deliveryReview]{}
			case "bot":
				p.LatestReviews.Nodes[0].Author.Type = "Bot"
			case "feedback":
				p.ReviewThreads = deliveryPage[deliveryThread]{new(1), []deliveryThread{{}}}
			case "missing CI":
				p.Commits.Nodes = nil
			case "wrong policy":
				f.repo.Policy.OID = strings.Repeat("d", 40)
			case "changed head":
				f.beforeWrite = func() { p.HeadRefOid = strings.Repeat("f", 40) }
			case "revoked":
				f.beforeWrite = func() { f.s.config.GitHub.AutoMerge = new(false) }
			case "pause":
				f.beforeWrite = f.pause
			case "denied":
				f.ticket.Gate = &tickets.Gate{Decision: tickets.GateDecisionDenied}
			case "gate":
				f.ticket.MergeGateDecision = "human_review"
			case "no verdict":
				f.watch.Accepted = false
			case "stale review":
				p.LatestReviews.Nodes[0].Commit.OID = strings.Repeat("d", 40)
			}
			if name == "denied" || name == "gate" || name == "no verdict" {
				if _, err := f.s.supervise(t.Context(), f.ticket, f.watch, "merge"); !errors.Is(err, tickets.ErrDeliveryHeld) {
					t.Fatal(err)
				}
			} else if err := f.s.engine.CheckPRs(t.Context()); err != nil && !errors.Is(err, tickets.ErrStreamChanged) {
				t.Fatal(err)
			}
			after, err := f.s.store.Ticket(t.Context(), f.ticket.ID)
			if err != nil || f.writes != 0 || after.StewardRetries != 0 {
				t.Fatalf("unsafe action %d %v", f.writes, err)
			}
		})
	}
}
func TestDeliveryPauseCancelsRepair(t *testing.T) {
	f := newDelivery(t)
	f.bucket = "fail"
	f.check(tickets.StateWorking)
	f.pause()
	got, err := f.s.store.Ticket(t.Context(), f.ticket.ID)
	if err != nil || got.State != tickets.StateCancelled {
		t.Fatal(got.State, err)
	}
}
func TestDeliveryReconcilesLostMerge(t *testing.T) {
	f := newDelivery(t)
	f.drop = true
	ctx := t.Context()
	if err := f.s.engine.CheckPRs(ctx); err != nil {
		t.Fatal(err)
	}
	f.offline = false
	f.now = f.now.Add(time.Hour)
	claim, err := f.s.store.ClaimScan(ctx, f.w)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.s.reconcileDelivery(ctx, f.w, claim); err != nil {
		t.Fatal(err)
	}
	if err = f.s.reconcileDelivery(ctx, f.w, claim); err != nil {
		t.Fatal(err)
	}
	v, err := f.s.store.Workstream(ctx, f.w, true)
	if err != nil || f.writes != 1 || v.History[0].Kind != "delivery_approved_merge" {
		t.Fatal(v.History, err)
	}
}

func TestDeliveryInternalOnlyRequiresVerifiedExposure(t *testing.T) {
	f := newDelivery(t)
	r := &f.repo
	r.Visibility = "PRIVATE"
	rule := &r.DefaultBranchRef.BranchProtectionRule
	rule.RequiresApprovingReviews = new(false)
	rule.RequiredApprovingReviewCount = new(0)
	r.PullRequest.ReviewDecision = ""
	r.PullRequest.LatestReviews = deliveryPage[deliveryReview]{new(0), []deliveryReview{}}
	p := f.w.Delivery
	if _, ok := r.eligible(p, f.ticket, f.watch); ok {
		t.Fatal("inferred team boundary")
	}
	p.InternalOnly = true
	if human, ok := r.eligible(p, f.ticket, f.watch); !ok || human {
		t.Fatal("trusted private repository held")
	}
	r.ForkingAllowed = nil
	if _, ok := r.eligible(p, f.ticket, f.watch); ok {
		t.Fatal("unknown fork settings")
	}
	r.ForkingAllowed = new(false)
	r.Visibility = "PUBLIC"
	if _, ok := r.eligible(p, f.ticket, f.watch); ok {
		t.Fatal("public repository bypassed review")
	}
}
func TestDeliveryRemovedPolicyCannotRestoreOrdinaryMerge(t *testing.T) {
	f := newDelivery(t)
	f.s.config.Workstreams = nil
	if err := f.s.store.ConfigureWorkstreams(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if err := f.s.engine.CheckPRs(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.writes != 0 {
		t.Fatal("merge after removal")
	}
}

func TestDeliveryRetriesUnavailableEvidenceBeforeMutation(t *testing.T) {
	for _, name := range []string{"network", "review", "new revision"} {
		t.Run(name, func(t *testing.T) {
			f := newDelivery(t)
			ctx := t.Context()
			switch name {
			case "network":
				f.offline = true
			case "review":
				f.repo.PullRequest.ReviewDecision = "REVIEW_REQUIRED"
			case "new revision":
				f.w.Objective = "Updated policy"
				f.s.config.Workstreams = []config.Workstream{f.w}
				if err := f.s.store.ConfigureWorkstreams(ctx, f.s.config.Workstreams); err != nil {
					t.Fatal(err)
				}
				v, err := f.s.store.Workstream(ctx, f.w, false)
				if err != nil {
					t.Fatal(err)
				}
				if err = f.s.store.ControlWorkstream(ctx, f.w, "resume", v.Sequence); err != nil {
					t.Fatal(err)
				}
			}
			_ = f.s.engine.CheckPRs(ctx)
			pending, err := f.s.store.Ticket(ctx, f.ticket.ID)
			if err != nil || pending.Shipping == "" || f.writes != 0 {
				t.Fatalf("lost watch: %+v %v", pending, err)
			}
			f.offline = false
			f.repo.PullRequest.ReviewDecision = "APPROVED"
			if name == "new revision" {
				claim, err := f.s.store.ClaimScan(ctx, f.w)
				if err != nil {
					t.Fatal(err)
				}
				if err = f.s.store.FinishScan(ctx, f.w, claim, nil, ""); err != nil {
					t.Fatal(err)
				}
			}
			f.check(tickets.StateDone)
			if f.writes != 1 {
				t.Fatal("did not resume")
			}
		})
	}
}
func TestDeliveryMalformedProtection(t *testing.T) {
	f := newDelivery(t)
	f.repo.Visibility = "PRIVATE"
	f.w.Delivery.InternalOnly = true
	for _, raw := range []string{`{}`, `{"requiresApprovingReviews":false,"requiredApprovingReviewCount":1}`, `{"requiresApprovingReviews":false}`} {
		rule := &f.repo.DefaultBranchRef.BranchProtectionRule
		rule.RequiredApprovingReviewCount = nil
		rule.RequiresApprovingReviews = nil
		if err := json.Unmarshal([]byte(raw), rule); err != nil {
			t.Fatal(err)
		}
		if _, ok := f.repo.eligible(f.w.Delivery, f.ticket, f.watch); ok {
			t.Fatal(raw)
		}
	}
	f.repo.DefaultBranchRef.BranchProtectionRule.RequiredApprovingReviewCount = new(0)
	f.repo.PullRequest.LatestReviews.Nodes[0] = deliveryReview{}
	if _, ok := f.repo.eligible(f.w.Delivery, f.ticket, f.watch); ok {
		t.Fatal("blank review")
	}
}

func TestDeliveryNormalWaitDoesNotBackOffOtherRepositories(t *testing.T) {
	for _, pending := range []string{"review", "repair only", "paused", "provider unavailable"} {
		t.Run(pending, func(t *testing.T) {
			f := newDelivery(t)
			ctx := t.Context()
			switch pending {
			case "review":
				f.repo.PullRequest.ReviewDecision = "REVIEW_REQUIRED"
			case "repair only":
				f.w.Delivery.Merge = false
				f.s.config.Workstreams = []config.Workstream{f.w}
				if err := f.s.store.ConfigureWorkstreams(ctx, f.s.config.Workstreams); err != nil {
					t.Fatal(err)
				}
				v, err := f.s.store.Workstream(ctx, f.w, false)
				if err != nil {
					t.Fatal(err)
				}
				if err = f.s.store.ControlWorkstream(ctx, f.w, "resume", v.Sequence); err != nil {
					t.Fatal(err)
				}
				claim, err := f.s.store.ClaimScan(ctx, f.w)
				if err != nil {
					t.Fatal(err)
				}
				if err = f.s.store.FinishScan(ctx, f.w, claim, nil, ""); err != nil {
					t.Fatal(err)
				}
			case "paused":
				f.pause()
			case "provider unavailable":
				f.offline = true
			}
			for range 2 {
				err := f.s.engine.CheckPRs(ctx)
				if (err != nil) != f.offline {
					t.Fatalf("wrong backoff: %v", err)
				}
				got, err := f.s.store.Ticket(ctx, f.ticket.ID)
				if err != nil || got.Shipping == "" || f.writes != 0 {
					t.Fatal(got.Shipping, err)
				}
			}
		})
	}
}
