package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/tickets"
)

// Missing pages, unavailable protection and partial GraphQL responses are
// holds. Bound both connections and inspect the exact last commit.
const deliveryQuery = `query($owner:String!,$repo:String!,$number:Int!){
 repository(owner:$owner,name:$repo){
  nameWithOwner visibility isFork forkCount forkingAllowed
  defaultBranchRef{name target{oid} branchProtectionRule{
    isAdminEnforced requiresApprovingReviews requiredApprovingReviewCount dismissesStaleReviews
    requiresStatusChecks requiresStrictStatusChecks requiresConversationResolution requiredStatusCheckContexts
  }}
  policy:object(expression:"HEAD:.machinist/merge-policy.md"){oid __typename}
  pullRequest(number:$number){
    number state headRefOid baseRefOid headRefName baseRefName isCrossRepository isDraft
    headRepository{nameWithOwner} author{login __typename} mergeStateStatus reviewDecision
    mergedBy{login __typename} mergeCommit{oid}
    reviewThreads(first:100){totalCount nodes{isResolved}}
    latestReviews:latestOpinionatedReviews(first:100){totalCount nodes{state author{login __typename} authorCanPushToRepository commit{oid}}}
    commits(last:1){nodes{commit{oid statusCheckRollup{state contexts(first:100){
      totalCount nodes{... on CheckRun{name status conclusion} ... on StatusContext{context state}}
    }}}}}
  }
 }
}`

type deliveryApp interface {
	githubApp
	DeliveryToken(context.Context, string, bool) (string, error)
}
type deliveryActor struct {
	Login string
	Type  string `json:"__typename"`
}
type gitObject struct {
	OID  string
	Type string `json:"__typename"`
}
type deliveryProtection struct {
	RequiresApprovingReviews                                                         *bool
	IsAdminEnforced, DismissesStaleReviews                                           bool
	RequiredApprovingReviewCount                                                     *int
	RequiresStatusChecks, RequiresStrictStatusChecks, RequiresConversationResolution bool
	RequiredStatusCheckContexts                                                      []string
}
type deliveryPage[T any] struct {
	TotalCount *int
	Nodes      []T
}

func (p deliveryPage[T]) complete() bool {
	return p.TotalCount != nil && p.Nodes != nil && len(p.Nodes) == *p.TotalCount
}

type deliveryCheck struct{ Name, Status, Conclusion, Context, State string }
type deliveryReview struct {
	State                     string
	Author                    deliveryActor
	AuthorCanPushToRepository bool
	Commit                    gitObject
}
type deliveryThread struct{ IsResolved bool }
type deliveryCommit struct {
	Commit struct {
		OID               string
		StatusCheckRollup struct {
			State    string
			Contexts deliveryPage[deliveryCheck]
		}
	}
}
type deliveryPR struct {
	Number                                                                                    int
	State, HeadRefOid, HeadRefName, BaseRefOid, BaseRefName, MergeStateStatus, ReviewDecision string
	IsCrossRepository, IsDraft                                                                *bool
	HeadRepository                                                                            struct{ NameWithOwner string }
	Author, MergedBy                                                                          deliveryActor
	MergeCommit                                                                               gitObject
	ReviewThreads                                                                             deliveryPage[deliveryThread]
	LatestReviews                                                                             deliveryPage[deliveryReview]
	Commits                                                                                   struct{ Nodes []deliveryCommit }
}
type deliveryRepo struct {
	NameWithOwner, Visibility string
	IsFork, ForkingAllowed    *bool
	ForkCount                 *int
	Policy                    gitObject
	DefaultBranchRef          struct {
		Name                 string
		Target               gitObject
		BranchProtectionRule deliveryProtection
	}
	PullRequest deliveryPR
}

// REST bot logins include [bot]. GraphQL Bot actors may expose only
// the slug. Never apply this normalization to User accounts.
func (a deliveryActor) matchesBot(actor string) bool {
	return a.Type == "Bot" && a.Login != "" && strings.HasSuffix(actor, "[bot]") && (a.Login == actor || a.Login == strings.TrimSuffix(actor, "[bot]"))
}

func (r deliveryRepo) owned(t tickets.Ticket, watch ship.Watch, actor string) bool {
	p := r.PullRequest
	return strings.EqualFold(r.NameWithOwner, t.Repo) && strings.EqualFold(p.HeadRepository.NameWithOwner, t.Repo) &&
		p.Number == t.PRNumber && p.Number > 0 && p.Author.matchesBot(actor) &&
		p.IsCrossRepository != nil && !*p.IsCrossRepository && p.IsDraft != nil && !*p.IsDraft && p.State == "OPEN" &&
		p.HeadRefName == t.Branch() && commitID.MatchString(watch.Head) && p.HeadRefOid == watch.Head && watch.OldHead == "" && watch.Updates == 0 &&
		p.BaseRefName != "" && p.BaseRefName == r.DefaultBranchRef.Name && p.BaseRefOid == r.DefaultBranchRef.Target.OID && commitID.MatchString(p.BaseRefOid) &&
		(t.BaseBranch == "" || t.BaseBranch == p.BaseRefName)
}

// Internal-only is an explicit operator assertion. It is never sufficient
// on its own. Every other repository needs protected human approval.
func (r deliveryRepo) eligible(policy config.DeliveryPolicy, t tickets.Ticket, watch ship.Watch) (bool, bool) {
	p := r.PullRequest
	if !policy.Merge || !watch.Accepted || watch.Hold != "" || watch.ReviewedBase != p.BaseRefOid || watch.PolicyBlob != policy.PolicyBlob ||
		r.Policy.Type != "Blob" || r.Policy.OID != policy.PolicyBlob || !commitID.MatchString(policy.PolicyBlob) ||
		t.MergeGateDecision != ship.GateApprove || t.MergeGateRisk != ship.RiskLow || strings.TrimSpace(t.MergeGateReason) == "" ||
		p.MergeStateStatus != "CLEAN" || !p.ReviewThreads.complete() || !p.LatestReviews.complete() || len(p.Commits.Nodes) != 1 {
		return false, false
	}
	for _, thread := range p.ReviewThreads.Nodes {
		if !thread.IsResolved {
			return false, false
		}
	}
	commit := p.Commits.Nodes[0].Commit
	checks := commit.StatusCheckRollup.Contexts
	if commit.OID != watch.Head || commit.StatusCheckRollup.State != "SUCCESS" || !checks.complete() || len(checks.Nodes) == 0 {
		return false, false
	}
	passed := map[string]bool{}
	for _, check := range checks.Nodes {
		switch {
		case check.Name != "" && check.Status == "COMPLETED" && check.Conclusion == "SUCCESS":
			passed[check.Name] = true
		case check.Context != "" && check.State == "SUCCESS":
			passed[check.Context] = true
		default:
			return false, false
		}
	}
	protection := r.DefaultBranchRef.BranchProtectionRule
	if !protection.IsAdminEnforced || !protection.RequiresStatusChecks || !protection.RequiresStrictStatusChecks || !protection.RequiresConversationResolution || len(protection.RequiredStatusCheckContexts) == 0 {
		return false, false
	}
	for _, name := range protection.RequiredStatusCheckContexts {
		if !passed[name] {
			return false, false
		}
	}
	humans := map[string]bool{}
	for _, review := range p.LatestReviews.Nodes {
		if review.Author.Login == "" || review.Author.Type == "" || (review.State != "APPROVED" && review.State != "COMMENTED" && review.State != "DISMISSED") {
			return false, false
		}
		if review.State == "APPROVED" && review.AuthorCanPushToRepository && review.Author.Type == "User" && review.Author.Login != "" && review.Commit.OID == watch.Head {
			humans[review.Author.Login] = true
		}
	}
	internal := policy.InternalOnly && r.Visibility == "PRIVATE" && r.IsFork != nil && !*r.IsFork && r.ForkingAllowed != nil && !*r.ForkingAllowed && r.ForkCount != nil && *r.ForkCount == 0
	if r.Visibility != "PRIVATE" && r.Visibility != "PUBLIC" && r.Visibility != "INTERNAL" {
		return false, false
	}
	if protection.RequiresApprovingReviews == nil || protection.RequiredApprovingReviewCount == nil {
		return false, false
	}
	if !*protection.RequiresApprovingReviews && *protection.RequiredApprovingReviewCount != 0 {
		return false, false
	}
	if !internal || *protection.RequiresApprovingReviews {
		if !*protection.RequiresApprovingReviews || !protection.DismissesStaleReviews || *protection.RequiredApprovingReviewCount < 1 || len(humans) < *protection.RequiredApprovingReviewCount || p.ReviewDecision != "APPROVED" {
			return false, false
		}
	}
	if p.ReviewDecision != "" && p.ReviewDecision != "APPROVED" {
		return false, false
	}
	return len(humans) > 0, true
}

type deliveryClient struct {
	server      *Server
	app         deliveryApp
	w           config.Workstream
	read, actor string
}

func (c deliveryClient) request(ctx context.Context, method, path, token string, input, output any) error {
	data, err := json.Marshal(input)
	if err != nil || token == "" {
		return tickets.ErrDeliveryHeld
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://api.github.com"+path, bytes.NewReader(data))
	if err != nil {
		return tickets.ErrDeliveryHeld
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Transport: c.server.deliveryTransport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if c.server.state().app != c.app {
		return tickets.ErrStreamChanged
	}
	if active, ok := c.server.streamDefinition(c.w.Name); !ok || active != c.w {
		return tickets.ErrStreamChanged
	}
	resp, err := client.Do(req)
	if err != nil {
		return errDeliveryUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 || resp.StatusCode == 429 || resp.StatusCode == 403 && resp.Header.Get("X-RateLimit-Remaining") == "0" {
		return errDeliveryUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return errDeliveryUnavailable
	}
	if resp.StatusCode != 200 || json.Unmarshal(raw, output) != nil {
		return tickets.ErrDeliveryHeld
	}
	return nil
}

func (c deliveryClient) inspect(ctx context.Context, n int) (deliveryRepo, error) {
	owner, repo, _ := strings.Cut(c.w.Repo, "/")
	var body struct {
		Errors []struct{ Type string }
		Data   struct{ Repository deliveryRepo }
	}
	params := map[string]any{"query": deliveryQuery, "variables": map[string]any{"owner": owner, "repo": repo, "number": n}}
	err := c.request(ctx, http.MethodPost, "/graphql", c.read, params, &body)
	r := body.Data.Repository
	if err != nil {
		return r, err
	}
	for _, problem := range body.Errors {
		if problem.Type == "RATE_LIMITED" || problem.Type == "INTERNAL" {
			return r, errDeliveryUnavailable
		}
	}
	if len(body.Errors) != 0 || !strings.EqualFold(r.NameWithOwner, c.w.Repo) || r.PullRequest.Number != n {
		return r, tickets.ErrDeliveryHeld
	}
	return r, nil
}

func (c deliveryClient) merge(ctx context.Context, d tickets.Delivery, token string) error {
	var result struct {
		Merged bool
		SHA    string
	}
	path := fmt.Sprintf("/repos/%s/pulls/%d/merge", c.w.Repo, d.Number)
	if err := c.request(ctx, http.MethodPut, path, token, map[string]string{"sha": d.Head, "merge_method": "squash"}, &result); err != nil {
		return err
	}
	if !result.Merged || !commitID.MatchString(result.SHA) {
		return tickets.ErrDeliveryHeld
	}
	return nil
}
