package engine

import (
	"slices"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/ship"
)

// A handover whose review accepted the change marks exactly the reviewed head
// on GitHub, so branch protection can refuse a head pushed after the review.
func TestAnAcceptedHandoverMarksTheReviewedHead(t *testing.T) {
	_, pull, _ := handedOver(t, false, &protocol.Ship{Verdict: ship.Accepted, Head: "sha1", ReviewedHead: "sha1"})
	if !slices.Equal(pull.marked, []string{"sha1"}) {
		t.Fatalf("marked = %v, want [sha1]", pull.marked)
	}
}

// No accepted review, no mark: a handover without a verdict, with a rejected
// one, or without a head vouches for nothing.
func TestAHandoverWithoutAnAcceptedReviewMarksNothing(t *testing.T) {
	for name, request := range map[string]*protocol.Ship{
		"no verdict":     {Head: "sha1", WithoutReview: true},
		"needs revision": {Verdict: ship.RevisionNeeded, Head: "sha1", Hold: "review asked for changes"},
		"no head":        {Verdict: ship.Accepted},
		"no record":      {Verdict: ship.Accepted, Head: "sha1"},
		"later push":     {Verdict: ship.Accepted, Head: "sha2", ReviewedHead: "sha1"},
	} {
		t.Run(name, func(t *testing.T) {
			_, pull, _ := handedOver(t, false, request)
			if len(pull.marked) != 0 {
				t.Fatalf("marked = %v, want none", pull.marked)
			}
		})
	}
}
