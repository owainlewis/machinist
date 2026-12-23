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

func TestDeliveryBindingsAndMonthlyAttribution(t *testing.T) {
	ctx := t.Context()
	s := openStore(t)
	now := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	w := config.Workstream{Name: "maintain", Repo: "owner/repo", Mode: "maintain", Objective: "Tests", Every: time.Hour, Delivery: config.DeliveryPolicy{Repair: true}}
	if err := s.ConfigureWorkstreams(ctx, []config.Workstream{w}); err != nil {
		t.Fatal(err)
	}
	renamed := w
	renamed.Name = "new-name"
	if err := s.ConfigureWorkstreams(ctx, []config.Workstream{renamed}); err == nil {
		t.Fatal("transferred delivery authority")
	}
	for _, row := range []struct {
		head, result string
		at           time.Time
	}{
		{"a", "unconfirmed", now},
		{"b", "approved_merge", now.Add(time.Hour)},
		{"c", "merged", now.AddDate(0, -1, 0)},
	} {
		if _, err := s.q().ExecContext(ctx, `INSERT INTO workstream_delivery(repo,number,head,action,name,ticket,actor,approved,created,result,confirmed)
 VALUES(?,42,?,'merge',?,'job','ci[bot]',1,?,?,?)`, w.Repo, row.head, w.Name, stamp(row.at), row.result, stamp(row.at)); err != nil {
			t.Fatal(err)
		}
	}
	m, err := s.monthlyOutcomes(ctx, w, now.Add(time.Hour))
	if err != nil || len(m.Approved) != 1 || m.Approved[0] != 42 || len(m.Merged) != 0 || len(m.Unconfirmed) != 0 {
		t.Fatal(m, err)
	}
	m, err = s.monthlyOutcomes(ctx, w, now.AddDate(0, 1, 0))
	if err != nil || len(m.Approved)+len(m.Unconfirmed)+len(m.Merged) != 0 {
		t.Fatal(m, err)
	}
}

func TestDeliveryCapacityCountsOnlyActiveRepairGeneration(t *testing.T) {
	ctx := t.Context()
	s := openStore(t)
	now := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	w := config.Workstream{Name: "maintain", Repo: "owner/repo", Mode: "maintain", Objective: "Tests", Every: time.Hour, Delivery: config.DeliveryPolicy{Repair: true}}
	if err := s.ConfigureWorkstreams(ctx, []config.Workstream{w}); err != nil {
		t.Fatal(err)
	}
	job := createTicket(t, s, "active-repair")
	q := s.q()
	for _, head := range []string{"a", "b", "c"} {
		if _, err := q.ExecContext(ctx, `INSERT INTO workstream_delivery(repo,number,head,action,name,ticket,actor,approved,created)
 VALUES(?,42,?,'repair',?,?,'ci[bot]',0,?)`, w.Repo, head, w.Name, job.ID, stamp(now)); err != nil {
			t.Fatal(err)
		}
		if err := insertEntry(ctx, q, job.ID, EntryCI, authorMachinist, "repair", nil, now); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	if room, err := streamCapacity(ctx, q, w.Name, now); err != nil || room != MaxInvestigations-1 {
		t.Fatal(room, err)
	}
	if err := insertEntry(ctx, q, job.ID, EntryComment, "operator", "rerun", nil, now); err != nil {
		t.Fatal(err)
	}
	if room, err := streamCapacity(ctx, q, w.Name, now); err != nil || room != MaxInvestigations {
		t.Fatal(room, err)
	}
}

func TestFiniteWaitsForInvestigations(t *testing.T) {
	ctx := t.Context()
	s := openStore(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	w := config.Workstream{Name: "migrate", Repo: "owner/repo", Every: time.Hour, Mode: "observe", Objective: "Retire v1", Investigator: "codex", RunnerLabel: "sandbox", Acceptance: config.RegressionPolicy{Name: "v2", WorkflowID: 1, WorkflowPath: ".github/workflows/tests.yml", WorkflowBlob: "0123456789abcdef0123456789abcdef01234567", Job: "test", Step: "migration"}}
	items := []ghclient.QueueItem{{Kind: "issue", Number: 1, Title: "Migrate", UpdatedAt: now}}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	view := func() Workstream { t.Helper(); v, err := s.Workstream(ctx, w, true); must(err); return v }
	scan := func(p *Proof) {
		t.Helper()
		now = now.Add(time.Hour)
		claim, err := s.ClaimScan(ctx, w)
		must(err)
		must(s.FinishObservation(ctx, w, claim, items, "", p))
		must(s.AdmitInvestigations(ctx, w))
	}
	proof := Proof{Branch: "main", SHA: "1111111111111111111111111111111111111111", Runs: [2]int64{1, 2}, Attempts: [2]int{1, 1}}
	must(s.ConfigureWorkstreams(ctx, []config.Workstream{w}))
	must(s.ControlWorkstream(ctx, w, "resume", 0))
	scan(nil)
	items = append(items, ghclient.QueueItem{Kind: "issue", Number: 2, Title: "Second", UpdatedAt: now})
	scan(&proof)
	v := view()
	if v.Completion != nil || len(v.Investigations) != 1 || v.History[0].Kind != "settling" {
		t.Fatal(v)
	}
	_, err := s.Cancel(ctx, v.Investigations[0].ID, "test")
	must(err)
	_, err = s.q().ExecContext(ctx, "INSERT INTO workstream_delivery(repo,number,head,action,name,ticket,actor,approved,created,result) VALUES(?,42,'abc','merge',?,'t1','app',0,?,'')", w.Repo, w.Name, stamp(now))
	must(err)
	scan(&proof)
	if view().Completion != nil {
		t.Fatal("finished with pending request")
	}
	_, err = s.q().ExecContext(ctx, "UPDATE workstream_delivery SET result='unconfirmed',confirmed=? WHERE name=?", stamp(now), w.Name)
	must(err)
	scan(&proof)
	if view().Completion == nil {
		t.Fatal("no completion")
	}
	must(s.ConfigureWorkstreams(ctx, nil))
	must(s.ConfigureWorkstreams(ctx, []config.Workstream{w}))
	now = now.AddDate(0, 3, 0)
	v = view()
	if v.Stale || !v.Paused || v.Completion == nil || v.Completion.Proof != proof {
		t.Fatal(v)
	}
	if err := s.ControlWorkstream(ctx, w, "resume", v.Sequence); !errors.Is(err, ErrStreamChanged) {
		t.Fatal(err)
	}
	w.Objective = "Retire v2"
	must(s.ConfigureWorkstreams(ctx, []config.Workstream{w}))
	if v = view(); !v.Paused || v.Completion != nil {
		t.Fatal("new objective inherited completion")
	}
	must(s.ControlWorkstream(ctx, w, "resume", v.Sequence))
	items = []ghclient.QueueItem{{Kind: "pr", Number: 99, Title: "Later work", UpdatedAt: now}}
	scan(nil)
	if view().PRs != 1 {
		t.Fatal("did not scan changed definition")
	}
	w.Objective = "Retire v1"
	must(s.ConfigureWorkstreams(ctx, []config.Workstream{w}))
	v = view()
	if v.Completion == nil || v.PRs != 0 || v.Issues != 2 || len(v.Items) != 2 || v.Items[0].Number != 1 || v.LastSuccess == nil || !v.LastSuccess.Equal(v.Completion.At) {
		t.Fatal("wrong restored queue", v)
	}
	summary, err := s.Workstream(ctx, w, false)
	must(err)
	if summary.Completion == nil || len(summary.Items) != 0 || summary.PRs != 0 || summary.Issues != 2 {
		t.Fatal("wrong summary", summary)
	}
}
