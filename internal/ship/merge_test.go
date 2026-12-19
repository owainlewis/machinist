package ship

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/forge"
	"github.com/owainlewis/machinist/internal/forge/forgetest"

	"github.com/owainlewis/machinist/internal/protocol"
)

// step is the forge the merge step sees: o/r with pull request #7 on
// machinist/t_1, unless it has none.
type step struct {
	*forgetest.Forge
	pr *forgetest.PR
}

// newStep makes the forge. An empty state means the branch has no pull
// request, and an empty head is sha1.
func newStep(state forge.PRState, head string, comments ...forge.Comment) *step {
	fake := forgetest.New()
	if state == "" {
		return &step{Forge: fake}
	}
	if head == "" {
		head = "sha1"
	}
	return &step{Forge: fake, pr: fake.AddPR(forgetest.PR{Number: 7, Head: "machinist/t_1", State: state, SHA: head, Comments: comments})}
}

// wrote lists the forge calls that change something.
func (s *step) wrote() []string {
	var writes []string
	for _, call := range s.Calls {
		switch call {
		case "FindPR", "PullRequest", "Comments", "Labels":
		default:
			writes = append(writes, call)
		}
	}
	return writes
}

func control(t *testing.T, review string) string {
	t.Helper()
	directory := t.TempDir()
	if review != "" {
		if err := os.WriteFile(filepath.Join(directory, ReviewFile), []byte(review), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return directory
}

func readFile(t *testing.T, directory, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(directory, name))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(body))
}

func handedOver(t *testing.T, directory string) *protocol.Ship {
	t.Helper()
	body := readFile(t, directory, protocol.ShipFile)
	if body == "" {
		return nil
	}
	var request protocol.Ship
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatal(err)
	}
	return &request
}

const accepted = `{"verdict":"accepted","summary":"Fine.","findings":[]}`

func TestMergeHandsAnAcceptedChangeToTheControlPlaneAndEnds(t *testing.T) {
	directory := control(t, accepted)
	gh := newStep(forge.PROpen, "")
	if err := Merge(t.Context(), MergeOptions{Control: directory, Branch: "machinist/t_1", AutoMerge: true, Forge: gh, Repository: "o/r"}); err != nil {
		t.Fatal(err)
	}
	if request := handedOver(t, directory); request == nil || *request != (protocol.Ship{Verdict: Accepted, Head: "sha1"}) {
		t.Fatalf("ship.json = %+v", request)
	}
	if result := readFile(t, directory, "result.md"); result != "Merges once its checks pass: https://github.com/o/r/pull/7" {
		t.Fatalf("result.md = %q", result)
	}
	// The step looks at the pull request once: it never waits on checks.
	if writes := gh.wrote(); len(writes) != 0 {
		t.Fatalf("the step changed the pull request: %q", writes)
	}
}

func TestMergeSaysWhyAPullRequestStaysOpenAndStillHandsItOver(t *testing.T) {
	for _, test := range []struct {
		name, review string
		autoMerge    bool
		want         protocol.Ship
		result       string
	}{
		{"auto-merge off", accepted, false, protocol.Ship{Verdict: Accepted, Hold: "auto-merge is off"}, "Left open: auto-merge is off."},
		{"revision needed", `{"verdict":"revision_needed","summary":"x"}`, true, protocol.Ship{Verdict: RevisionNeeded, Hold: "the review still asks for changes"}, "Left open: the review still asks for changes."},
		{"needs a person", `{"verdict":"human_decision_needed","summary":"Pick a database"}`, true, protocol.Ship{Verdict: HumanDecisionNeeded, Hold: "the review needs a person's decision: Pick a database"}, "Left open: the review needs a person's decision: Pick a database."},
		{"no review", "", true, protocol.Ship{Hold: ErrNoReview.Error()}, "Left open: the review step wrote no review.json."},
		{"invalid review", `{"verdict":"maybe"}`, true, protocol.Ship{Hold: `review.json has an unknown verdict "maybe"`}, `Left open: review.json has an unknown verdict "maybe".`},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := control(t, test.review)
			gh := newStep(forge.PROpen, "")
			if err := Merge(t.Context(), MergeOptions{Control: directory, Branch: "machinist/t_1", AutoMerge: test.autoMerge, Forge: gh, Repository: "o/r"}); err != nil {
				t.Fatal(err)
			}
			// The control plane still watches its checks, so a failed one fails the job.
			test.want.Head = "sha1"
			if request := handedOver(t, directory); request == nil || *request != test.want {
				t.Fatalf("ship.json = %+v, want %+v", request, test.want)
			}
			if result := readFile(t, directory, "result.md"); result != test.result+" https://github.com/o/r/pull/7" {
				t.Fatalf("result.md = %q", result)
			}
		})
	}
}

func TestMergeWithoutReviewNeedsTheFlag(t *testing.T) {
	directory := control(t, "")
	gh := newStep(forge.PROpen, "")
	if err := Merge(t.Context(), MergeOptions{Control: directory, Branch: "machinist/t_1", AutoMerge: true, WithoutReview: true, Forge: gh, Repository: "o/r"}); err != nil {
		t.Fatal(err)
	}
	request := handedOver(t, directory)
	if request == nil || *request != (protocol.Ship{WithoutReview: true, Head: "sha1"}) || Blocker(true, *request) != "" {
		t.Fatalf("ship.json = %+v", request)
	}
}

func TestMergeDoesNothingWithoutAPullRequest(t *testing.T) {
	directory := control(t, accepted)
	gh := newStep("", "")
	if err := Merge(t.Context(), MergeOptions{Control: directory, Branch: "machinist/t_1", AutoMerge: true, Forge: gh, Repository: "o/r"}); err != nil {
		t.Fatal(err)
	}
	if request := handedOver(t, directory); request != nil {
		t.Fatalf("ship.json = %+v", request)
	}
	if result := readFile(t, directory, "result.md"); result != "" {
		t.Fatalf("result.md = %q", result)
	}
}

func TestMergeRecordsAPullRequestAPersonAlreadySettled(t *testing.T) {
	for state, want := range map[string]string{"MERGED": "Merged: ", "CLOSED": "Closed without merging: "} {
		t.Run(state, func(t *testing.T) {
			directory := control(t, accepted)
			gh := newStep(forge.PRState(state), "")
			if err := Merge(t.Context(), MergeOptions{Control: directory, Branch: "machinist/t_1", AutoMerge: true, Forge: gh, Repository: "o/r"}); err != nil {
				t.Fatal(err)
			}
			if request := handedOver(t, directory); request != nil {
				t.Fatalf("ship.json = %+v", request)
			}
			if result := readFile(t, directory, "result.md"); result != want+"https://github.com/o/r/pull/7" {
				t.Fatalf("result.md = %q", result)
			}
		})
	}
}

func TestMergeFailsWhenTheForgeCannotBeRead(t *testing.T) {
	directory := control(t, accepted)
	gh := newStep(forge.PROpen, "")
	gh.Fail["FindPR"] = errors.New("HTTP 502: Bad Gateway")
	err := Merge(t.Context(), MergeOptions{Control: directory, Branch: "machinist/t_1", AutoMerge: true, Forge: gh, Repository: "o/r"})
	if err == nil || !strings.Contains(err.Error(), "Bad Gateway") {
		t.Fatalf("err = %v", err)
	}
}

// The control plane applies its own github.auto_merge, so a step cannot merge
// what the settings forbid, and only an accepted review may merge.
func TestBlockerNeedsAutoMergeAndAnAcceptedReview(t *testing.T) {
	for _, test := range []struct {
		autoMerge bool
		request   protocol.Ship
		want      string
	}{
		{true, protocol.Ship{Verdict: Accepted}, ""},
		{false, protocol.Ship{Verdict: Accepted}, "auto-merge is off"},
		{true, protocol.Ship{Verdict: Accepted, Hold: "held"}, "held"},
		{true, protocol.Ship{WithoutReview: true}, ""},
		{true, protocol.Ship{}, ErrNoReview.Error()},
		{true, protocol.Ship{Verdict: RevisionNeeded}, "the review still asks for changes"},
		{true, protocol.Ship{Verdict: HumanDecisionNeeded}, "the review needs a person's decision"},
		{true, protocol.Ship{Verdict: "maybe"}, "the review needs a person's decision"},
	} {
		if got := Blocker(test.autoMerge, test.request); got != test.want {
			t.Errorf("Blocker(%v, %+v) = %q, want %q", test.autoMerge, test.request, got, test.want)
		}
	}
}

// The comment and labels are best effort: when the forge refuses them, the
// step says so and still hands the pull request over.
func TestMergeHandsOverWhenCommentsAndLabelsFail(t *testing.T) {
	for _, failing := range []string{"Comments", "PostComment", "Labels", "AddLabel"} {
		t.Run(failing, func(t *testing.T) {
			directory := control(t, accepted)
			writeGate(t, directory, `{"decision":"approve","risk":"low","reason":"Safe."}`)
			gh := newStep(forge.PROpen, "")
			gh.Fail[failing] = errors.New("HTTP 502: Bad Gateway")
			var log strings.Builder
			if err := Merge(t.Context(), MergeOptions{Control: directory, Branch: "machinist/t_1", AutoMerge: true, RequireGate: true, Forge: gh, Repository: "o/r", Log: &log}); err != nil {
				t.Fatal(err)
			}
			if request := handedOver(t, directory); request == nil || request.MergeGateDecision != GateApprove {
				t.Fatalf("ship.json = %+v", request)
			}
			if !strings.Contains(log.String(), "Bad Gateway") {
				t.Fatalf("log = %q", log.String())
			}
			if failing == "Labels" && !slices.Equal(gh.pr.Labels, []string{"merge-gate:auto-merge"}) {
				t.Fatalf("labels = %q, want the outcome added anyway", gh.pr.Labels)
			}
		})
	}
}
