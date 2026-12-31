package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/tickets"
)

var errShippingStopped = errors.New("job is no longer shipping")

// guardedPull wraps ship.GitHub so Merge re-verifies that the
// job is still waiting to ship on the same generation before mutating GitHub.
type guardedPull struct {
	inner   ship.GitHub
	store   *tickets.Store
	ticket  tickets.Ticket
	stopped bool
}

func (g *guardedPull) PullRequest(ctx context.Context) (ship.PullRequest, error) {
	if g.stopped {
		return ship.PullRequest{}, errShippingStopped
	}
	return g.inner.PullRequest(ctx)
}

func (g *guardedPull) Checks(ctx context.Context) ([]ship.Check, error) {
	if g.stopped {
		return nil, errShippingStopped
	}
	return g.inner.Checks(ctx)
}

func (g *guardedPull) BranchProtection(ctx context.Context, branch string) (ship.Protection, error) {
	return g.inner.BranchProtection(ctx, branch)
}

func (g *guardedPull) checkStillShipping(ctx context.Context) error {
	ok, err := g.store.StillShipping(ctx, g.ticket)
	if err != nil {
		return err
	}
	if !ok {
		g.stopped = true
		return errShippingStopped
	}
	return nil
}

func (g *guardedPull) Merge(ctx context.Context, head string) (string, error) {
	if err := g.checkStillShipping(ctx); err != nil {
		return "", err
	}
	return g.inner.Merge(ctx, head)
}

const (
	defaultPRInterval = time.Minute
	maxPRBackoff      = 5 * time.Minute
)

// runPRChecks checks open pull requests every PRInterval until ctx ends. After
// a failure it waits twice as long as before, up to five minutes.
func (e *Engine) runPRChecks(ctx context.Context) {
	interval := e.PRInterval
	if interval <= 0 {
		interval = defaultPRInterval
	}
	wait := interval
	for {
		if !e.wait(ctx, wait) {
			return
		}
		err := e.CheckPRs(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			wait = min(max(wait*2, interval), maxPRBackoff)
			e.logf("machinist: pull requests: %v; next check in %s\n", err, wait)
		default:
			wait = interval
		}
	}
}

func (e *Engine) wait(ctx context.Context, d time.Duration) bool {
	if e.sleep != nil {
		return e.sleep(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// CheckPRs asks GitHub about the pull request on each job's branch while it is
// open, one call per job, and records when it merges or closes. When one
// merges, it also reads who reviewed it. Machinist finds the pull request by
// the branch it named, never by asking the agent.
//
// A non-rate-limit failure on one job or repository is collected so other
// repositories keep being tracked; a rate-limit error stops the round early so
// the rate limit is not made worse.
func (e *Engine) CheckPRs(ctx context.Context) error {
	// Snapshot first so each merge remains observable until the next poll.
	verifying, err := e.Store.VerifyingTickets(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, job := range verifying {
		if err := e.verifyMerge(ctx, job); err != nil {
			failures = append(failures, fmt.Errorf("job %s (%s): verify merge: %w", job.ID, job.Repo, err))
			if ghclient.IsRateLimit(err) || ctx.Err() != nil {
				return errors.Join(failures...)
			}
		}
	}
	if e.FindPR == nil {
		return errors.Join(failures...)
	}
	open, err := e.Store.TicketsWithOpenPRs(ctx)
	if err != nil {
		return err
	}
	for _, listed := range open {
		if err := e.checkPR(ctx, listed); err != nil {
			failures = append(failures, err)
			if ghclient.IsRateLimit(err) || ctx.Err() != nil {
				break
			}
		}
	}
	return errors.Join(failures...)
}

func (e *Engine) checkPR(ctx context.Context, listed tickets.Ticket) error {
	pr, err := e.FindPR(ctx, listed.Repo, listed.Branch())
	if err != nil {
		return fmt.Errorf("job %s (%s): %w", listed.ID, listed.Repo, err)
	}
	if pr == nil {
		return nil
	}
	state := tickets.PROpen
	switch {
	case pr.Merged:
		state = tickets.PRMerged
	case pr.Closed:
		state = tickets.PRClosed
	}
	at := pr.ChangedAt
	if at.IsZero() {
		at = e.now()
	}
	update := tickets.PRUpdate{Number: pr.Number, State: state, At: at, OpenedAt: pr.OpenedAt}
	if state == tickets.PRMerged {
		update.MergeSHA = pr.MergeSHA
		update.BaseBranch = pr.BaseBranch
		var watch ship.Watch
		if json.Unmarshal([]byte(listed.Shipping), &watch) == nil {
			update.ReviewedHeadSHA = watch.ReviewHeadSHA
			update.ReviewedBaseSHA = watch.ReviewBaseSHA
		}
	}
	if state == tickets.PRMerged && e.Reviews != nil {
		reviews, err := e.Reviews(ctx, listed.Repo, pr.Number, at)
		if err != nil {
			return fmt.Errorf("job %s (%s): reviews: %w", listed.ID, listed.Repo, err)
		}
		update.Reviews = &reviews
	}
	if state == tickets.PRMerged && listed.State != tickets.StateCancelled {
		update.Triggers = e.resolveOnMerge(ctx, e.currentFactory(), listed, pr.MergeSHA)
	}
	ticket, same, err := e.Store.SetPRState(ctx, listed, update)
	if err != nil {
		return fmt.Errorf("job %s (%s): %w", listed.ID, listed.Repo, err)
	}
	if !same {
		// The job was cancelled or run again while GitHub was asked, so
		// what was asked about it is out of date.
		return nil
	}
	if state != tickets.PROpen {
		e.logf("machinist: job %s: pull request #%d %s\n", ticket.ID, pr.Number, state)
		if state == tickets.PRMerged && ticket.State != tickets.StateCancelled && len(update.Triggers) > 0 {
			e.deliverTriggersBestEffort(ctx, ticket.ID)
		}
		if state == tickets.PRMerged && ticket.State == tickets.StateVerifying && ticket.PRState == tickets.PRMerged && ticket.MergedAt != nil {
			e.enqueueScorerAfterMerge(ctx, ticket, pr.MergeSHA)
		}
		return nil
	}
	// The job as it now stands, so a cancel or rerun is seen and a look
	// is recorded against its newest pull request result. Terminal jobs
	// (failed or cancelled) only reconcile PR state and never run shipping
	// checks, auto-merge, or PR Steward.
	if ticket.State == tickets.StatePRReady && ticket.Shipping != "" {
		if err := e.lookAt(ctx, ticket, pr.Number); err != nil {
			return fmt.Errorf("job %s (%s): pull request #%d: %w", ticket.ID, listed.Repo, pr.Number, err)
		}
	}
	return nil
}

// lookAt takes one look at the checks of a job's open pull request. It merges
// the pull request once every check passed, when the watch allows it, and
// fails the job when a check failed. A check still running waits for the
// next look.
func (e *Engine) lookAt(ctx context.Context, ticket tickets.Ticket, number int) error {
	if e.PullRequests == nil || ticket.State != tickets.StatePRReady {
		return nil
	}
	var watch ship.Watch
	if err := json.Unmarshal([]byte(ticket.Shipping), &watch); err != nil {
		// What an older Machinist kept cannot be read, so leave the pull
		// request for a person rather than guess.
		e.logf("machinist: job %s: pull request #%d: stopped waiting for checks: %v\n", ticket.ID, number, err)
		return e.setShipping(ctx, ticket, tickets.Shipped{})
	}
	watchForLook := watch
	if watchForLook.BaseBranch == "" && ticket.BaseBranch != "" {
		watchForLook.BaseBranch = ticket.BaseBranch
	}
	autoMergeTurnedOff := !e.autoMerge() && watchForLook.Hold == ""
	if autoMergeTurnedOff {
		// Re-check github.auto_merge on every look so turning it off and
		// restarting the control plane stops in-flight pull requests from
		// merging, while still failing the job if a check fails.
		watchForLook.Hold = "auto-merge is off"
	}
	guarded := &guardedPull{inner: e.PullRequests(ticket.Repo, number), store: e.Store, ticket: ticket}
	look, err := ship.LookOnce(ctx, guarded, watchForLook, e.now())
	if guarded.stopped || errors.Is(err, errShippingStopped) {
		return nil
	}
	if err != nil {
		// Keep any hold discovered while reading the PR across retries.
		if look.Outcome == ship.Waiting {
			if autoMergeTurnedOff {
				look.Watch.Hold = watch.Hold
			}
			if body, marshalErr := json.Marshal(look.Watch); marshalErr == nil {
				_ = e.setShipping(ctx, ticket, tickets.Shipped{Shipping: string(body), At: e.now()})
			}
		}
		return err
	}
	if look.Steward != nil {
		maxRetries := e.stewardRetries()
		if maxRetries > 0 && ticket.StewardRetries < maxRetries {
			attempt := ticket.StewardRetries + 1
			prompt := stewardPrompt(ticket.Repo, number, attempt, maxRetries, ticket.BaseBranch, look.Steward)
			_, requeued, err := e.Store.StewardRequeue(ctx, ticket, tickets.StewardRequeueRequest{
				MaxRetries: maxRetries,
				Prompt:     prompt,
			})
			if err != nil {
				return err
			}
			if requeued {
				e.logf("machinist: job %s: pull request #%d: steward attempt %d/%d: %s; requeueing\n",
					ticket.ID, number, attempt, maxRetries, stewardLogReason(look.Steward))
				return nil
			}
			current, proceed, err := reloadStewardFallback(ctx, e.Store.Ticket, ticket, maxRetries)
			if err != nil {
				return err
			}
			if !proceed {
				return nil
			}
			ticket = current
		}
		if maxRetries > 0 && ticket.StewardRetries >= maxRetries {
			e.logf("machinist: job %s: pull request #%d: steward retries exhausted (%d/%d): %s\n",
				ticket.ID, number, ticket.StewardRetries, maxRetries, look.Log)
			look.Message = stewardExhaustedMessage(look.Message, ticket.StewardRetries, maxRetries)
			look.Log = ""
		}
	}
	if look.Log != "" {
		e.logf("machinist: job %s: pull request #%d: %s\n", ticket.ID, number, look.Log)
	}
	shipped := tickets.Shipped{Message: look.Message, At: e.now()}
	mergeSHA := ""
	switch look.Outcome {
	case ship.Settled:
		// A person merged or closed it, which the next look records.
		return nil
	case ship.Waiting:
		if autoMergeTurnedOff {
			look.Watch.Hold = watch.Hold
		}
		body, err := json.Marshal(look.Watch)
		if err != nil {
			return err
		}
		shipped.Shipping = string(body)
	case ship.LeftOpen:
		if autoMergeTurnedOff && shipped.Message == "" {
			shipped.Message = fmt.Sprintf("Left open: auto-merge is off. https://github.com/%s/pull/%d", ticket.Repo, number)
		}
	case ship.Merged:
		shipped.Merged = true
		mergeSHA = look.MergeSHA
		if mergeSHA == "" && e.FindPR != nil {
			if found, findErr := e.FindPR(ctx, ticket.Repo, ticket.Branch()); findErr == nil && found != nil && found.Merged && found.Number == number {
				mergeSHA = found.MergeSHA
			}
		}
		if e.Reviews != nil {
			if reviews, err := e.Reviews(ctx, ticket.Repo, number, shipped.At); err != nil {
				e.logf("machinist: job %s: pull request #%d: reviews: %v\n", ticket.ID, number, err)
			} else {
				shipped.Reviews = &reviews
			}
		}
		shipped.MergeEvidence = tickets.MergeEvidence{MergeSHA: mergeSHA, ReviewedHeadSHA: watch.ReviewHeadSHA, ReviewedBaseSHA: watch.ReviewBaseSHA, BaseBranch: look.BaseBranch}
		shipped.Triggers = e.resolveOnMerge(ctx, e.currentFactory(), ticket, mergeSHA)
	case ship.CheckFailed:
		shipped.Failed = true
	}
	updated, changed, err := e.setShippingWithResult(ctx, ticket, shipped)
	if err != nil {
		return err
	}
	if changed && shipped.Merged && updated.State != tickets.StateCancelled && len(shipped.Triggers) > 0 {
		e.deliverTriggersBestEffort(ctx, updated.ID)
	}
	if changed && shipped.Merged && updated.State == tickets.StateVerifying && updated.PRState == tickets.PRMerged && updated.MergedAt != nil {
		e.enqueueScorerAfterMerge(ctx, updated, mergeSHA)
	}
	return nil
}

func reloadStewardFallback(ctx context.Context, load func(context.Context, string) (tickets.Ticket, error), ticket tickets.Ticket, maxRetries int) (tickets.Ticket, bool, error) {
	current, loadErr := load(ctx, ticket.ID)
	if loadErr != nil {
		if errors.Is(loadErr, tickets.ErrNotFound) {
			return tickets.Ticket{}, false, nil
		}
		return tickets.Ticket{}, false, loadErr
	}
	if current.State != tickets.StatePRReady ||
		current.Shipping == "" ||
		!sameTime(current.PRStateAt, ticket.PRStateAt) ||
		current.StewardRetries < maxRetries {
		return tickets.Ticket{}, false, nil
	}
	return current, true, nil
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func stewardLogReason(s *ship.Steward) string {
	switch s.Reason {
	case ship.StewardMergeConflict:
		if s.Detail != "" {
			return "merge conflict (" + s.Detail + ")"
		}
		return "merge conflict"
	default:
		return s.Detail
	}
}

func stewardExhaustedMessage(message string, used, maxRetries int) string {
	note := fmt.Sprintf("PR Steward exhausted %d/%d retries", used, maxRetries)
	if message == "" {
		return note
	}
	return fmt.Sprintf("%s (%s)", message, note)
}

func stewardSummary(number, attempt, maxRetries int, baseBranch string, s *ship.Steward) string {
	target := "the base branch"
	if baseBranch != "" {
		target = baseBranch
	}
	switch s.Reason {
	case ship.StewardCheckFailed:
		if s.Link != "" {
			return fmt.Sprintf("PR Steward (attempt %d/%d): check %q failed (%s). Requeueing to merge %s and fix.", attempt, maxRetries, s.Check, s.Link, target)
		}
		return fmt.Sprintf("PR Steward (attempt %d/%d): check %q failed. Requeueing to merge %s and fix.", attempt, maxRetries, s.Check, target)
	case ship.StewardMergeConflict:
		if s.Detail != "" {
			return fmt.Sprintf("PR Steward (attempt %d/%d): merge conflict on pull request #%d (%s). Requeueing to merge %s and resolve conflicts.", attempt, maxRetries, number, s.Detail, target)
		}
		return fmt.Sprintf("PR Steward (attempt %d/%d): merge conflict on pull request #%d. Requeueing to merge %s and resolve conflicts.", attempt, maxRetries, number, target)
	default:
		return fmt.Sprintf("PR Steward (attempt %d/%d): %s. Requeueing to fix.", attempt, maxRetries, s.Detail)
	}
}

func stewardPrompt(repo string, number, attempt, maxRetries int, baseBranch string, s *ship.Steward) string {
	prURL := s.PRURL
	if prURL == "" {
		prURL = fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
	}
	baseRef := protocol.BaseRef(baseBranch)
	mergeStep := fmt.Sprintf("1. Fetch the latest default branch (`git fetch origin`) and merge `%s` into this branch (prefer merging over rebasing published commits so the pipeline's non-force push stays fast-forward).\n", baseRef)
	if baseBranch != "" {
		mergeStep = fmt.Sprintf("1. Fetch the latest target base branch (`git fetch origin`) and merge `%s` into this branch (prefer merging over rebasing published commits so the pipeline's non-force push stays fast-forward).\n", baseRef)
	}
	var b strings.Builder
	b.WriteString(stewardSummary(number, attempt, maxRetries, baseBranch, s))
	b.WriteString("\n\n")
	switch s.Reason {
	case ship.StewardCheckFailed:
		if s.Link != "" {
			fmt.Fprintf(&b, "Pull request #%d (%s) failed CI check %q (%s).\n\n", number, prURL, s.Check, s.Link)
		} else {
			fmt.Fprintf(&b, "Pull request #%d (%s) failed CI check %q.\n\n", number, prURL, s.Check)
		}
		b.WriteString("Follow these steps on this pull request branch to bring it back to green:\n")
		b.WriteString(mergeStep)
		b.WriteString("2. Resolve any merge conflicts cleanly without dropping either branch's intent.\n")
		fmt.Fprintf(&b, "3. Inspect and fix the failing check (%q), reproducing the failure locally.\n", s.Check)
		b.WriteString("4. Run the repository's tests, linter, and type checker locally and confirm they pass.\n")
		b.WriteString("5. Commit your fixes on this branch. Do not push, open a new pull request, or merge — the pipeline will push the updated branch and re-run review and merge-gate.")
	case ship.StewardMergeConflict:
		if baseBranch != "" {
			fmt.Fprintf(&b, "Pull request #%d (%s) has merge conflicts with base branch %q (%s).\n\n", number, prURL, baseBranch, s.Detail)
		} else {
			fmt.Fprintf(&b, "Pull request #%d (%s) has merge conflicts with the base branch (%s).\n\n", number, prURL, s.Detail)
		}
		b.WriteString("Follow these steps on this pull request branch to resolve the conflicts and bring it back to green:\n")
		b.WriteString(mergeStep)
		b.WriteString("2. Resolve all merge conflicts cleanly, preserving both the base branch changes and this pull request's intent.\n")
		b.WriteString("3. Run the repository's tests, linter, and type checker locally to catch any semantic conflicts or regressions.\n")
		b.WriteString("4. Commit the resolution on this branch. Do not push, open a new pull request, or merge — the pipeline will push the updated branch and re-run review and merge-gate.")
	default:
		fmt.Fprintf(&b, "Pull request #%d (%s) needs attention: %s.\n\n", number, prURL, s.Detail)
		fmt.Fprintf(&b, "Fetch `origin`, merge `%s`, fix the issue, run the repository's checks locally, and commit your fixes on this branch.", baseRef)
	}
	return b.String()
}

func (e *Engine) verifyMerge(ctx context.Context, job tickets.Ticket) error {
	branch := job.BaseBranch
	if branch == "" {
		branch = "main"
	}
	link := fmt.Sprintf("https://github.com/%s/commit/%s/checks", job.Repo, job.MergeSHA)
	finish := func(reason string) error {
		if reason != "" {
			commit := job.MergeSHA
			if strings.TrimSpace(commit) == "" {
				commit = "(unknown)"
			}
			reason = fmt.Sprintf("%s CI failed for merge commit %s. %s. %s", branch, commit, reason, link)
		}
		updated, changed, err := e.Store.FinishVerification(ctx, job, link, reason)
		if err == nil && changed {
			e.notifyIfNeeded(updated)
		}
		return err
	}
	if strings.TrimSpace(job.MergeSHA) == "" {
		link = fmt.Sprintf("https://github.com/%s/pull/%d", job.Repo, job.PRNumber)
		return finish("GitHub did not report a merge SHA")
	}
	if e.PullRequests == nil || e.CommitChecks == nil {
		return errors.New("GitHub verification unavailable")
	}
	lookupFailure := func(err error, reason string) error {
		var transient *ship.TransientError
		if ctx.Err() != nil || ghclient.IsTransient(err) || errors.As(err, &transient) {
			return err
		}
		// Only the operation belongs in the tracker comment, not raw GitHub output.
		return finish(reason)
	}
	protection, err := e.PullRequests(job.Repo, job.PRNumber).BranchProtection(ctx, branch)
	if err != nil {
		return lookupFailure(err, "could not read branch protection")
	}
	if !protection.Protected || len(protection.RequiredChecks) == 0 {
		return finish("no required checks on the target branch")
	}
	checks, err := e.CommitChecks(ctx, job.Repo, job.MergeSHA)
	if err != nil {
		return lookupFailure(err, "could not read checks for the merge commit")
	}
	pending := false
	var missing string
	for _, name := range protection.RequiredChecks {
		found := false
		for _, check := range checks {
			if check.Name != name {
				continue
			}
			found = true
			switch check.Bucket {
			case "pass":
			case "pending":
				pending = true
			default:
				if target := tickets.SourceURL(check.Link); target != "" {
					link = target
				}
				return finish(fmt.Sprintf("required check %q ended with %s", name, check.Bucket))
			}
		}
		if !found {
			missing = name
		}
	}
	if pending {
		return nil
	}
	if missing != "" {
		// A required aggregate job may not appear until its dependencies finish.
		for _, check := range checks {
			if check.Bucket == "pending" {
				return nil
			}
		}
		if job.MergedAt != nil && e.now().Sub(*job.MergedAt) < ship.StartGrace {
			return nil
		}
		return finish(fmt.Sprintf("required check %q did not start", missing))
	}
	return finish("")
}
