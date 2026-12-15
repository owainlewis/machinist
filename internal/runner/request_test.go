package runner

import (
	"errors"
	"testing"
)

func TestRunTokenPrefersTheRunsOwnToken(t *testing.T) {
	for _, test := range []struct{ own, fallback, want string }{
		{"ghs_run", "ghp_runner", "ghs_run"},
		{"", "ghp_runner", "ghp_runner"},
	} {
		if got, err := RunToken(RunRequest{Repository: "owner/repo", GitHubToken: test.own}, test.fallback); err != nil || got != test.want {
			t.Fatalf("%+v: got %q, err = %v", test, got, err)
		}
	}
	if _, err := RunToken(RunRequest{Repository: "owner/repo"}, ""); !errors.Is(err, ErrNoGitHubToken) {
		t.Fatalf("error = %v", err)
	}
	// Runs without a repository (such as control-plane-fed scorers) never
	// require or receive a GitHub token, even when fallback GH_TOKEN is set.
	if got, err := RunToken(RunRequest{}, ""); err != nil || got != "" {
		t.Fatalf("empty repo without fallback: got (%q, %v), want (\"\", nil)", got, err)
	}
	if got, err := RunToken(RunRequest{GitHubToken: "ghs_unused"}, "ghp_runner"); err != nil || got != "" {
		t.Fatalf("empty repo with fallback: got (%q, %v), want (\"\", nil)", got, err)
	}
}
