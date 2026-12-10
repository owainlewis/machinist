package controlplane

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/tickets"
)

func BenchmarkListJobsHTTP(b *testing.B) {
	ctx := b.Context()
	store, err := tickets.Open(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = store.Close() })

	token, err := store.CreateToken(ctx, "bench-op", tickets.RoleOperator)
	if err != nil {
		b.Fatal(err)
	}
	srv, err := New(testConfig(), store, testFactory(), "v1", io.Discard)
	if err != nil {
		b.Fatal(err)
	}
	handler := srv.Handler()

	for i := range 100 {
		t, _, err := store.CreateTicket(ctx, tickets.NewTicket{
			Source:    "run",
			Origin:    tickets.OriginAPI,
			Repo:      "owner/repo",
			Title:     fmt.Sprintf("job %d", i),
			Body:      "work",
			Agent:     "default",
			SourceKey: fmt.Sprintf("run:bench-%d", i),
		})
		if err != nil {
			b.Fatal(err)
		}
		if _, err := store.QueueRun(ctx, t.ID, "steps"); err != nil {
			b.Fatal(err)
		}
		if i < 20 {
			claim, err := store.ClaimRun(ctx, "bench-runner", []string{"steps"}, time.Now().Add(time.Hour), nil)
			if err != nil || claim == nil {
				b.Fatalf("ClaimRun = (%v, %v)", claim, err)
			}
		}
	}

	b.ResetTimer()
	for range b.N {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/machinist/jobs", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
		}
	}
}
