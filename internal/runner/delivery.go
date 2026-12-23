package runner

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/ship"
)

// Never accept proof supplied by a control file alone. Keep both identities
// in the runner process. Resuming past a skipped review cannot reconstruct it.
type reviewIdentity struct{ head, base, policy string }
type reviewProof struct {
	review, gate reviewIdentity
	verdict      ship.Gate
}

func identifyReview(ctx context.Context, w Workspace) reviewIdentity {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	env := checkpointGitEnv(w.Environment)
	raw, err := gitStdout(ctx, w.Directory, env, "rev-parse", "HEAD", "origin/HEAD", "origin/HEAD:.machinist/merge-policy.md")
	ids := strings.Fields(raw)
	if err != nil || len(ids) != 3 {
		return reviewIdentity{}
	}
	if _, err := gitStdout(ctx, w.Directory, env, "diff-index", "--quiet", "HEAD", "--"); err != nil {
		return reviewIdentity{}
	}
	return reviewIdentity{ids[0], ids[1], ids[2]}
}

func (p *reviewProof) begin(ctx context.Context, w Workspace, step string) reviewIdentity {
	var file string
	switch step {
	case "review":
		p.review = reviewIdentity{}
		file = ship.ReviewFile
	case "merge-gate":
		p.gate = reviewIdentity{}
		file = ship.GateFile
	default:
		return reviewIdentity{}
	}
	if _, err := os.Lstat(filepath.Join(w.Control, file)); !os.IsNotExist(err) {
		return reviewIdentity{}
	}
	return identifyReview(ctx, w)
}

func (p *reviewProof) finish(ctx context.Context, w Workspace, step string, before reviewIdentity) {
	if before.head == "" || before != identifyReview(ctx, w) {
		return
	}
	file := ship.ReviewFile
	if step == "merge-gate" {
		file = ship.GateFile
	}
	info, err := os.Lstat(filepath.Join(w.Control, file))
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	switch step {
	case "review":
		if review, err := ship.ReadReview(w.Control); err == nil && review.Verdict == ship.Accepted {
			p.review = before
		}
	case "merge-gate":
		if gate, err := ship.ReadGate(w.Control); err == nil && !gate.Tripwire && gate.Decision == ship.GateApprove && gate.Risk == ship.RiskLow {
			p.gate, p.verdict = before, gate
		}
	}
}

func (p reviewProof) verify(ctx context.Context, w Workspace, s *protocol.Ship) {
	if s == nil || s.PolicyBlob == "" {
		return
	}
	want := reviewIdentity{s.Head, s.ReviewedBase, s.PolicyBlob}
	if p.review != want || p.gate != want || s.MergeGateDecision != p.verdict.Decision || s.MergeGateRisk != p.verdict.Risk ||
		s.MergeGateReason != p.verdict.Reason || s.Verdict != ship.Accepted || want != identifyReview(ctx, w) {
		s.PolicyBlob, s.ReviewedBase = "", ""
		return
	}
	// Recompute the tripwire in the runner even if a script wrote ship.json
	// directly. Bound the diff and use the same sanitized Git environment.
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	git := func(ctx context.Context, out io.Writer, args ...string) (string, error) {
		raw, err := gitStdoutLimited(ctx, w.Directory, checkpointGitEnv(w.Environment), protocol.MaxPatchBytes, args...)
		if err == nil {
			_, err = out.Write(raw)
		}
		return "", err
	}
	if findings, err := ship.CheckTripwire(ctx, git, want.base); err != nil || len(findings) > 0 {
		s.PolicyBlob, s.ReviewedBase = "", ""
	}
}
