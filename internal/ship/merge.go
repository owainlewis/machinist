package ship

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/owainlewis/machinist/internal/protocol"
)

// GH runs gh with these arguments and returns what it printed on stdout and
// stderr.
type GH func(ctx context.Context, args ...string) (stdout []byte, stderr string, err error)

// MergeOptions configures the merge step.
type MergeOptions struct {
	// Control is the control directory, where review.json, result.md and
	// ship.json live.
	Control string
	// Branch is the job's branch, whose pull request is merged.
	Branch string
	// AutoMerge is MACHINIST_AUTO_MERGE: false leaves every pull request open.
	AutoMerge bool
	// WithoutReview merges with no review.json, for presets with no review
	// step. Otherwise a missing review leaves the pull request open.
	WithoutReview bool
	// RequireGate requires a valid merge-gate.json before auto-merging. When
	// false, a missing merge-gate.json is ignored for presets without a gate,
	// while a present merge-gate.json is always validated and enforced.
	RequireGate bool
	Git         Git
	GH          GH
	Log         io.Writer
}

// Merge hands the job's pull request to the control plane, which waits for its
// checks and merges it when auto-merge is on, the review accepted the change
// and every check passed. The step writes what it found to ship.json and ends
// at once, so the runner's slot is free while CI runs. result.md says whether
// the pull request will merge or stays open, and why.
//
// A pull request that a person already merged or closed is recorded and not
// handed over. With no pull request, the step does nothing.
func Merge(ctx context.Context, options MergeOptions) error {
	if options.Log == nil {
		options.Log = io.Discard
	}
	pr, found, err := findPR(ctx, options)
	if err != nil {
		return err
	}
	if !found {
		// The publish step opened nothing, because the work needed no change.
		fmt.Fprintln(options.Log, "No pull request to merge")
		return nil
	}
	switch pr.State {
	case "MERGED":
		fmt.Fprintf(options.Log, "Pull request #%d is already merged\n", pr.Number)
		return writeResult(options.Control, "Merged: "+pr.URL)
	case "CLOSED":
		fmt.Fprintf(options.Log, "Pull request #%d was closed without merging\n", pr.Number)
		return writeResult(options.Control, "Closed without merging: "+pr.URL)
	}
	request, gate, hasGate := shipRequest(options)
	request.Head = pr.HeadRefOid
	if options.Git != nil && options.RequireGate && !options.WithoutReview && hasGate && !gate.Tripwire && request.Hold == "" && request.Verdict == Accepted {
		request.ReviewedBase, request.PolicyBlob = reviewedPolicy(ctx, options.Git, request.Head)
	}
	body, err := json.Marshal(request)
	if err != nil {
		return err
	}
	if err := writeControlFileAtomic(filepath.Join(options.Control, protocol.ShipFile), body); err != nil {
		return err
	}
	reason := Blocker(options.AutoMerge, request)
	if hasGate {
		comment := FormatGateComment(gate, pr.HeadRefOid, reason == "", reason)
		if shouldCommentGate(pr.Comments, comment, pr.HeadRefOid) {
			if _, stderr, err := options.GH(ctx, "pr", "comment", strconv.Itoa(pr.Number), "--body", comment); err != nil {
				fmt.Fprintf(options.Log, "Could not post merge gate comment on pull request #%d: %s\n", pr.Number, firstLine(stderr, err))
			}
		} else {
			fmt.Fprintf(options.Log, "Pull request #%d already has a merge gate comment for this outcome; skipping duplicate comment\n", pr.Number)
		}
		applyGateLabel(ctx, options, pr, gate, reason == "")
	}
	if reason != "" {
		fmt.Fprintf(options.Log, "Pull request #%d stays open: %s. Machinist still watches its checks.\n", pr.Number, reason)
		return writeResult(options.Control, fmt.Sprintf("Left open: %s. %s", strings.TrimRight(reason, ". "), pr.URL))
	}
	fmt.Fprintf(options.Log, "Pull request #%d merges once its checks pass. Machinist waits for them, not this runner.\n", pr.Number)
	return writeResult(options.Control, "Merges once its checks pass: "+pr.URL)
}

// shipRequest is what the step found: the review's verdict, the merge gate's
// judgment when present, or why the pull request must stay open.
func shipRequest(options MergeOptions) (protocol.Ship, Gate, bool) {
	request := protocol.Ship{WithoutReview: options.WithoutReview}
	if !options.AutoMerge {
		request.Hold = "auto-merge is off"
	}
	review, err := ReadReview(options.Control)
	switch {
	case errors.Is(err, ErrNoReview) && options.WithoutReview:
	case err != nil:
		if request.Hold == "" {
			request.Hold = err.Error()
		}
	default:
		request.Verdict = review.Verdict
		if request.Hold == "" {
			request.Hold = mergeBlocker(review)
		}
	}
	gate, gateErr := ReadGate(options.Control)
	switch {
	case errors.Is(gateErr, ErrNoGate) && !options.RequireGate:
		return request, Gate{}, false
	case gateErr != nil:
		if request.Hold == "" {
			request.Hold = gateErr.Error()
		}
		return request, Gate{}, false
	default:
		request.MergeGateDecision = gate.Decision
		request.MergeGateRisk = gate.Risk
		request.MergeGateReason = gate.Reason
		if blocker := gateBlocker(gate); blocker != "" && request.Hold == "" {
			request.Hold = blocker
		}
		return request, gate, true
	}
}

// A workstream requires the exact reviewed checkout and a repository
// policy. Failure to collect this optional evidence leaves ordinary jobs
// unchanged and stops supervised delivery in the control plane.
func reviewedPolicy(ctx context.Context, git Git, head string) (string, string) {
	refs, err := gitOutput(ctx, git, "rev-parse", "HEAD", "origin/HEAD", "origin/HEAD:.machinist/merge-policy.md")
	ids := strings.Fields(refs)
	if err != nil || len(ids) != 3 || ids[0] != head {
		return "", ""
	}
	findings, err := CheckTripwire(ctx, git, ids[1])
	if err != nil || len(findings) > 0 {
		return "", ""
	}
	return ids[1], ids[2]
}

// Blocker says why a pull request must stay open, or "" when it may merge
// once its checks pass. It needs auto-merge on and an accepted review, or no
// review at all in a preset without one. The control plane asks it again with
// its own github.auto_merge, so no step can merge what the settings forbid.
func Blocker(autoMerge bool, request protocol.Ship) string {
	if !autoMerge {
		return "auto-merge is off"
	}
	if request.Hold != "" {
		return request.Hold
	}
	if request.MergeGateDecision != "" || request.MergeGateRisk != "" {
		if blocker := gateBlocker(Gate{
			Decision: request.MergeGateDecision,
			Risk:     request.MergeGateRisk,
			Reason:   request.MergeGateReason,
		}); blocker != "" {
			return blocker
		}
	}
	switch {
	case request.Verdict == Accepted:
		return ""
	case request.Verdict == "" && request.WithoutReview:
		return ""
	case request.Verdict == "":
		return ErrNoReview.Error()
	default:
		return mergeBlocker(Review{Verdict: request.Verdict})
	}
}

type pullRequestLabel struct {
	Name string `json:"name"`
}

type pullRequest struct {
	Number     int                `json:"number"`
	URL        string             `json:"url"`
	State      string             `json:"state"`
	HeadRefOid string             `json:"headRefOid"`
	Comments   []prComment        `json:"comments"`
	Labels     []pullRequestLabel `json:"labels"`
}

// findPR finds the pull request on the job's branch, in whatever state.
func findPR(ctx context.Context, options MergeOptions) (pullRequest, bool, error) {
	var pr pullRequest
	stdout, stderr, err := options.GH(ctx, "pr", "view", options.Branch, "--json", "number,url,state,headRefOid,comments,labels")
	if err != nil {
		if strings.Contains(stderr, "no pull requests found") {
			return pr, false, nil
		}
		return pr, false, fmt.Errorf("find the pull request: %s", firstLine(stderr, err))
	}
	if err := json.Unmarshal(stdout, &pr); err != nil {
		return pr, false, fmt.Errorf("read the pull request: %w", err)
	}
	return pr, true, nil
}

func writeResult(control, text string) error {
	return writeControlFileAtomic(filepath.Join(control, "result.md"), []byte(text+"\n"))
}

func firstLine(stderr string, err error) string {
	if line, _, _ := strings.Cut(strings.TrimSpace(stderr), "\n"); line != "" {
		return line
	}
	return err.Error()
}

// applyGateLabel attaches the current merge-gate outcome label to the pull
// request on a best-effort basis, creating the label if it does not yet exist
// and removing any stale merge-gate outcome labels from earlier runs.
func applyGateLabel(ctx context.Context, options MergeOptions, pr pullRequest, gate Gate, willAutoMerge bool) {
	label, color, desc := GateLabel(gate, willAutoMerge, options.AutoMerge)
	num := strconv.Itoa(pr.Number)
	var hasTarget bool
	var stale []string
	for _, existing := range pr.Labels {
		if existing.Name == label {
			hasTarget = true
		} else if isGateLabel(existing.Name) {
			stale = append(stale, existing.Name)
		}
	}
	if !hasTarget {
		if _, _, err := options.GH(ctx, "pr", "edit", num, "--add-label", label); err != nil {
			if _, stderr, createErr := options.GH(ctx, "label", "create", label, "--color", color, "--description", desc, "--force"); createErr != nil {
				fmt.Fprintf(options.Log, "Could not create merge gate label %q: %s\n", label, firstLine(stderr, createErr))
			} else if _, stderr, retryErr := options.GH(ctx, "pr", "edit", num, "--add-label", label); retryErr != nil {
				fmt.Fprintf(options.Log, "Could not label pull request #%d with %q: %s\n", pr.Number, label, firstLine(stderr, retryErr))
			}
		}
	}
	for _, old := range stale {
		if _, stderr, err := options.GH(ctx, "pr", "edit", num, "--remove-label", old); err != nil {
			fmt.Fprintf(options.Log, "Could not remove stale merge gate label %q from pull request #%d: %s\n", old, pr.Number, firstLine(stderr, err))
		}
	}
}
