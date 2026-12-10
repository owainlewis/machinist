package tickets

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func openBenchStore(b *testing.B) *Store {
	b.Helper()
	store, err := Open(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = store.Close() })
	return store
}

func BenchmarkUnpostedMessages(b *testing.B) {
	ctx := context.Background()
	store := openBenchStore(b)
	for i := range 500 {
		t, _, err := store.CreateTicket(ctx, NewTicket{
			Source:    "web",
			Origin:    OriginWeb,
			Repo:      "owner/repo",
			Title:     fmt.Sprintf("ticket %d", i),
			Body:      "body",
			Agent:     "default",
			SourceKey: fmt.Sprintf("bench-unposted-%d", i),
		})
		if err != nil {
			b.Fatal(err)
		}
		if err := insertMessage(ctx, store.q(), t, "done", fmt.Sprintf("msg-%d", i), time.Now()); err != nil {
			b.Fatal(err)
		}
	}
	issueTicket, _, err := store.CreateTicket(ctx, NewTicket{
		Source:      "github",
		Origin:      "github",
		Repo:        "owner/repo",
		IssueNumber: 42,
		Title:       "issue ticket",
		Body:        "body",
		Agent:       "default",
		SourceKey:   "bench-unposted-issue",
	})
	if err != nil {
		b.Fatal(err)
	}
	if err := insertMessage(ctx, store.q(), issueTicket, "reply", "msg-issue", time.Now()); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for range b.N {
		msgs, err := store.UnpostedMessages(ctx)
		if err != nil {
			b.Fatal(err)
		}
		if len(msgs) < 1 {
			b.Fatalf("len(msgs) = %d, want >= 1", len(msgs))
		}
	}
}

func BenchmarkTicketsAwaitingRun(b *testing.B) {
	ctx := context.Background()
	store := openBenchStore(b)
	for i := range 500 {
		t, _, err := store.CreateTicket(ctx, NewTicket{
			Source:    "web",
			Origin:    OriginWeb,
			Repo:      "owner/repo",
			Title:     fmt.Sprintf("ticket %d", i),
			Body:      "body",
			Agent:     "default",
			SourceKey: fmt.Sprintf("bench-await-%d", i),
		})
		if err != nil {
			b.Fatal(err)
		}
		if i < 498 {
			if _, err := store.Cancel(ctx, t.ID, "bench"); err != nil {
				b.Fatal(err)
			}
		}
	}

	b.ResetTimer()
	for range b.N {
		awaiting, err := store.TicketsAwaitingRun(ctx)
		if err != nil {
			b.Fatal(err)
		}
		if len(awaiting) != 2 {
			b.Fatalf("len(awaiting) = %d, want 2", len(awaiting))
		}
	}
}

func BenchmarkClaimRunWithLabelFilter(b *testing.B) {
	ctx := context.Background()
	store := openBenchStore(b)
	for i := range 200 {
		t, _, err := store.CreateTicket(ctx, NewTicket{
			Source:    "web",
			Origin:    OriginWeb,
			Repo:      "owner/repo",
			Title:     fmt.Sprintf("gpu ticket %d", i),
			Body:      "body",
			Agent:     "default",
			RunsOn:    []string{"gpu"},
			SourceKey: fmt.Sprintf("bench-claim-gpu-%d", i),
		})
		if err != nil {
			b.Fatal(err)
		}
		if _, err := store.QueueRun(ctx, t.ID, "claude"); err != nil {
			b.Fatal(err)
		}
	}
	target, _, err := store.CreateTicket(ctx, NewTicket{
		Source:    "web",
		Origin:    OriginWeb,
		Repo:      "owner/repo",
		Title:     "cpu ticket",
		Body:      "body",
		Agent:     "default",
		RunsOn:    []string{"cpu"},
		SourceKey: "bench-claim-cpu",
	})
	if err != nil {
		b.Fatal(err)
	}
	if _, err := store.QueueRun(ctx, target.ID, "claude"); err != nil {
		b.Fatal(err)
	}

	acceptCPU := func(t Ticket) bool {
		return slices.Contains(t.RunsOn, "cpu")
	}

	b.ResetTimer()
	for range b.N {
		// Dry-run accept returning false so all 201 queued runs are scanned on every iteration.
		claim, err := store.ClaimRun(ctx, "bench-runner", []string{"claude"}, time.Now().Add(time.Minute), func(t Ticket) bool {
			_ = acceptCPU(t)
			return false
		})
		if err != nil {
			b.Fatal(err)
		}
		if claim != nil {
			b.Fatalf("unexpected claim: %+v", claim)
		}
	}
}

func BenchmarkIngestRunEventsBatch(b *testing.B) {
	ctx := context.Background()
	store := openBenchStore(b)
	t, _, err := store.CreateTicket(ctx, NewTicket{
		Source:    "web",
		Origin:    OriginWeb,
		Repo:      "owner/repo",
		Title:     "events ticket",
		Body:      "body",
		Agent:     "default",
		SourceKey: "bench-events",
	})
	if err != nil {
		b.Fatal(err)
	}
	if _, err := store.QueueRun(ctx, t.ID, "claude"); err != nil {
		b.Fatal(err)
	}
	claim, err := store.ClaimRun(ctx, "bench-runner", []string{"claude"}, time.Now().Add(time.Hour), nil)
	if err != nil || claim == nil {
		b.Fatalf("ClaimRun = %v, %v", claim, err)
	}

	const batchSize = 64
	seq := int64(1)
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		batch := make([]json.RawMessage, batchSize)
		for i := range batchSize {
			raw, _ := json.Marshal(map[string]any{
				"sequence": seq,
				"type":     "step.output",
				"step":     "implement",
				"data":     "aGVsbG8gd29ybGQK",
			})
			batch[i] = raw
			seq++
		}
		b.StartTimer()
		if _, err := store.IngestRunEvents(ctx, claim.Run.ID, batch); err != nil {
			b.Fatal(err)
		}
	}
}
