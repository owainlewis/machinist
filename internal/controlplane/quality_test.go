package controlplane

import (
	"context"
	"encoding/json"
	"github.com/owainlewis/machinist/internal/tickets"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type qualityFake struct {
	*fakeRegression
	events  closureTimeline
	commits []recentCommit
	partial bool
	reads   int
}

func (f *qualityFake) ObservationToken(_ context.Context, repo string) (string, error) {
	if repo != f.w.Repo {
		f.t.Fatal("wrong scope")
	}
	return "observe", nil
}
func (f *qualityFake) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Header.Get("Authorization") != "Bearer observe" {
		return f.fakeRegression.RoundTrip(req)
	}
	if req.Method != "GET" || req.URL.Host != "api.github.com" || req.URL.RawQuery != "per_page=100" {
		f.t.Fatal(req.Method, req.URL)
	}
	f.reads++
	var body any
	header := http.Header{}
	switch req.URL.Path {
	case "/repos/owner/repo/issues/42/events":
		body = f.events
		if f.partial {
			header.Set("Link", "<https://api.github.com/next>; rel=next")
		}
	case "/repos/owner/repo/commits":
		body = f.commits
	default:
		f.t.Fatal(req.URL)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	return &http.Response{StatusCode: 200, Header: header, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
}
func TestQualityReopens(t *testing.T) {
	for _, tc := range []struct {
		name  string
		delay time.Duration
		want  int
	}{{"reclosed", tickets.ClosureWindow - time.Second, 1}, {"after window", tickets.ClosureWindow, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			f := &qualityFake{fakeRegression: newRegression(t)}
			f.s.app = f
			f.s.regressionTransport = f
			ctx := t.Context()
			view := func() tickets.Quality {
				v, err := f.s.store.Workstream(ctx, f.w, true)
				if err != nil || v.Stale || v.Quality == nil {
					t.Fatal(err, v.LastError)
				}
				return *v.Quality
			}
			f.scan("open")
			f.head = strings.Repeat("d", 40)
			f.conclusion = "success"
			f.scan("closed")
			at := f.now
			if len(view().Pending) != 1 || f.reads != 0 {
				t.Fatal("premature measurement")
			}
			f.events = closureTimeline{
				{ID: 1, Event: "closed", Actor: issueActor{Login: regressionBot, Type: "Bot"}, At: at},
				{ID: 2, Event: "reopened", At: at.Add(tc.delay)},
				{ID: 3, Event: "closed", At: at.Add(tc.delay + time.Second)},
			}
			f.now = f.now.Add(tickets.ClosureWindow)
			f.partial = true
			f.scan("closed")
			if q := view(); len(q.Unavailable) != 1 || len(q.Stable)+len(q.Reopened) != 0 {
				t.Fatal("partial evidence counted", q)
			}
			f.partial = false
			f.scan("closed")
			if q := view(); len(q.Unavailable)+len(q.Pending) != 0 || len(q.Reopened) != tc.want || len(q.Stable) != 1-tc.want {
				t.Fatal(q)
			}
			f.scan("closed")
			if f.reads != 2 || f.posts != 1 || f.patches != 1 {
				t.Fatal("repeated action")
			}
			f.now = at.Add(91 * 24 * time.Hour)
			f.scan("closed")
			if v, err := f.s.store.Workstream(ctx, f.w, true); err != nil || v.Quality != nil {
				t.Fatal(v.Quality, err)
			}
		})
	}
}
func TestQualityRevert(t *testing.T) {
	f := newDelivery(t)
	f.check(tickets.StateDone)
	q := &qualityFake{fakeRegression: &fakeRegression{t: t, w: f.w, s: f.s}}
	f.s.app = q
	f.s.regressionTransport = q
	ctx := t.Context()
	f.now = f.now.Add(time.Hour)
	claim, err := f.s.store.ClaimScan(ctx, f.w)
	if err != nil || claim == "" {
		t.Fatal(err)
	}
	commit := recentCommit{SHA: strings.Repeat("9", 40)}
	commit.Commit.Message = "mention: This reverts commit " + strings.Repeat("f", 40) + "."
	q.commits = []recentCommit{commit}
	verify := func(n int) {
		if err := f.s.measureQuality(ctx, f.w, claim); err != nil {
			t.Fatal(err)
		}
		v, err := f.s.store.Workstream(ctx, f.w, true)
		if err != nil || v.Quality == nil || v.Quality.Sampled == nil || v.Quality.Merges != 1 || len(v.Quality.Reverts) != n {
			t.Fatal(err, v.Quality)
		}
		if n > 0 && v.Quality.Reverts[0] != (tickets.Revert{Number: 42, SHA: commit.SHA}) {
			t.Fatal(v.Quality)
		}
	}
	verify(0)
	q.commits[0].Commit.Message = "Revert fix\n\nThis reverts commit " + strings.Repeat("f", 40) + ".\n"
	verify(1)
	verify(1)
	if q.reads != 2 {
		t.Fatal(q.reads)
	}
	f.pause()
	if err := f.s.store.RecordQuality(ctx, f.w, claim, 42, "revert", ""); err != tickets.ErrStreamChanged {
		t.Fatal("stale scan", err)
	}
}
