package githubapp

import "testing"

// A run's token may only read commit statuses; the control plane's own token
// may also write them, to mark the head a review accepted.
func TestOnlyTheControlPlaneTokenWritesStatuses(t *testing.T) {
	app, fake := newApp(t)
	if _, err := app.Token(t.Context(), "owner/repo"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.CachedToken(t.Context(), "owner/repo"); err != nil {
		t.Fatal(err)
	}
	if len(fake.tokenRequests) != 2 {
		t.Fatalf("token requests = %d", len(fake.tokenRequests))
	}
	run, _ := fake.tokenRequests[0]["permissions"].(map[string]any)
	plane, _ := fake.tokenRequests[1]["permissions"].(map[string]any)
	if run["statuses"] != "read" {
		t.Fatalf("run token statuses = %v, want read", run["statuses"])
	}
	if plane["statuses"] != "write" || plane["contents"] != "write" || plane["workflows"] != nil {
		t.Fatalf("control plane token permissions = %v", plane)
	}
}
