package tickets

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/ghclient"
)

func TestWorkstreamObservation(t *testing.T) {
	ctx := t.Context()
	s := openStore(t)
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	w := config.Workstream{Name: "maintain", Repo: "owner/repo", Mode: "observe", Objective: "Triage the queue", Every: time.Hour}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	view := func() Workstream { t.Helper(); v, err := s.Workstream(ctx, w, true); must(err); return v }
	claim := func(want bool) string {
		t.Helper()
		key, err := s.ClaimScan(ctx, w)
		must(err)
		if (key != "") != want {
			t.Fatalf("claim present = %v, want %v", key != "", want)
		}
		return key
	}
	must(s.ConfigureWorkstreams(ctx, []config.Workstream{w}))
	claim(false)
	must(s.ControlWorkstream(ctx, w, "resume", view().Sequence))
	token := claim(true)
	claim(false)
	items := []ghclient.QueueItem{{Kind: "pr", Number: 1, Title: "Test", Head: "a", Checks: "PENDING", UpdatedAt: now}, {Kind: "issue", Number: 2, Title: "Bug", UpdatedAt: now}}
	must(s.FinishScan(ctx, w, token, items, ""))
	if v := view(); v.Stale || v.PRs != 1 || v.Issues != 1 || len(v.History[0].Changed) != 2 || v.Items[0].Decision != "Wait for checks" {
		t.Fatalf("first scan: %+v", v)
	}
	must(s.ConfigureWorkstreams(ctx, []config.Workstream{w}))
	claim(false)
	now = now.Add(time.Hour)
	must(s.FinishScan(ctx, w, claim(true), items, ""))
	if e := view().History[0]; e.Unchanged != 2 || len(e.Changed) != 0 {
		t.Fatalf("repeat: %+v", e)
	}
	last := now
	now = now.Add(time.Hour)
	must(s.FinishScan(ctx, w, claim(true), nil, "rate limited"))
	if v := view(); !v.Stale || !v.LastSuccess.Equal(last) || len(v.Items) != 2 || v.History[0].Kind != "incomplete" {
		t.Fatalf("failure: %+v", v)
	}
	must(s.ControlWorkstream(ctx, w, "scan", view().Sequence))
	old := claim(true)
	now = now.Add(ScanTimeout)
	token = claim(true)
	if err := s.FinishScan(ctx, w, old, nil, ""); !errors.Is(err, ErrStreamChanged) {
		t.Fatalf("stale leader = %v", err)
	}
	items[0].Checks = "FAILURE"
	must(s.FinishScan(ctx, w, token, items[:1], ""))
	if e := view().History[0]; len(e.Changed) != 1 || e.Changed[0].Decision != "Investigate failing checks" || len(e.Removed) != 1 || e.Removed[0] != 2 {
		t.Fatalf("changed: %+v", e)
	}
	now = now.Add(time.Hour)
	token = claim(true)
	must(s.ControlWorkstream(ctx, w, "pause", view().Sequence))
	if err := s.FinishScan(ctx, w, token, nil, ""); !errors.Is(err, ErrStreamChanged) {
		t.Fatalf("pause failed: %v", err)
	}
	must(s.ControlWorkstream(ctx, w, "resume", view().Sequence))
	token = claim(true)
	must(s.ConfigureWorkstreams(ctx, nil))
	if err := s.FinishScan(ctx, w, token, nil, ""); !errors.Is(err, ErrStreamChanged) {
		t.Fatalf("removal failed: %v", err)
	}
	must(s.ConfigureWorkstreams(ctx, []config.Workstream{w}))
	claim(false)
	must(s.ControlWorkstream(ctx, w, "resume", view().Sequence))
	w.Objective = "Resolve incidents"
	must(s.ConfigureWorkstreams(ctx, []config.Workstream{w}))
	if v := view(); !v.Paused || len(v.Items) != 1 || v.History[0].Objective != w.Objective {
		t.Fatalf("revision: %+v", v)
	}
	w.Repo = "owner/other"
	if err := s.ConfigureWorkstreams(ctx, []config.Workstream{w}); err == nil {
		t.Fatal("rebound repository")
	}
}

func TestWorkstreamConcurrentClaim(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	w := config.Workstream{Name: "maintain", Repo: "owner/repo", Mode: "observe", Objective: "Investigate", Every: time.Hour}
	if err := s.ConfigureWorkstreams(ctx, []config.Workstream{w}); err != nil {
		t.Fatal(err)
	}
	if err := s.ControlWorkstream(ctx, w, "resume", 0); err != nil {
		t.Fatal(err)
	}
	results := make(chan bool, 8)
	for range 8 {
		go func(ctx context.Context) {
			token, err := s.ClaimScan(ctx, w)
			if err != nil {
				t.Error(err)
			}
			results <- token != ""
		}(ctx)
	}
	winners := 0
	for range 8 {
		if <-results {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("claims = %d", winners)
	}
}
