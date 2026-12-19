package forge

import (
	"strings"
	"testing"
)

func TestNewSite(t *testing.T) {
	for name, tc := range map[string]struct {
		kind    Kind
		address string
		want    Site
		err     string
	}{
		"default":            {want: GitHub()},
		"github":             {kind: KindGitHub, want: GitHub()},
		"github explicit":    {kind: KindGitHub, address: "https://github.com/", want: GitHub()},
		"github enterprise":  {kind: KindGitHub, address: "https://github.example.com", err: "github.com only"},
		"gitea":              {kind: KindGitea, address: "https://Git.Example.com/", want: Site{Kind: KindGitea, URL: "https://git.example.com"}},
		"gitea port":         {kind: KindGitea, address: "https://git.example.com:3443", want: Site{Kind: KindGitea, URL: "https://git.example.com:3443"}},
		"gitea subpath":      {kind: KindGitea, address: "https://example.com/gitea/", want: Site{Kind: KindGitea, URL: "https://example.com/gitea"}},
		"gitea localhost":    {kind: KindGitea, address: "http://localhost:3000", want: Site{Kind: KindGitea, URL: "http://localhost:3000"}},
		"gitea loopback ip":  {kind: KindGitea, address: "http://127.0.0.1:3000", want: Site{Kind: KindGitea, URL: "http://127.0.0.1:3000"}},
		"gitea no url":       {kind: KindGitea, err: "required"},
		"gitea plain http":   {kind: KindGitea, address: "http://git.example.com", err: "use https"},
		"gitea ssh":          {kind: KindGitea, address: "ssh://git.example.com", err: "want https"},
		"gitea no host":      {kind: KindGitea, address: "git.example.com", err: "want an address"},
		"gitea credentials":  {kind: KindGitea, address: "https://bot:secret@git.example.com", err: "only a scheme"},
		"gitea query":        {kind: KindGitea, address: "https://git.example.com/?x=1", err: "only a scheme"},
		"gitea bad port":     {kind: KindGitea, address: "https://git.example.com:0", err: "invalid port"},
		"gitea dot segments": {kind: KindGitea, address: "https://example.com/a/../b", err: "invalid path"},
		"unknown kind":       {kind: "gitlab", address: "https://gitlab.com", err: "want github or gitea"},
		"kind any case":      {kind: "Gitea", address: "https://git.example.com", want: Site{Kind: KindGitea, URL: "https://git.example.com"}},
		"github any case":    {kind: "GitHub", address: "HTTPS://GITHUB.COM", want: GitHub()},
		"empty port":         {kind: KindGitea, address: "https://git.example.com:", err: "invalid port"},
		"escaped dots":       {kind: KindGitea, address: "https://example.com/%2e%2e/x", err: "invalid path"},
		"escaped space":      {kind: KindGitea, address: "https://example.com/a%20b", err: "invalid path"},
		"double slash":       {kind: KindGitea, address: "https://example.com//gitea", err: "invalid path"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := NewSite(tc.kind, tc.address)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("NewSite = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

func TestSiteLinks(t *testing.T) {
	github, zero := GitHub(), Site{}
	gitea := Site{Kind: KindGitea, URL: "https://example.com:3443/gitea"}
	for _, tc := range []struct{ got, want string }{
		{github.PullRequestURL("o/r", 7), "https://github.com/o/r/pull/7"},
		{zero.PullRequestURL("o/r", 7), "https://github.com/o/r/pull/7"},
		{github.IssueURL("o/r", 3), "https://github.com/o/r/issues/3"},
		{gitea.PullRequestURL("o/r", 7), "https://example.com:3443/gitea/o/r/pulls/7"},
		{gitea.IssueURL("o/r", 3), "https://example.com:3443/gitea/o/r/issues/3"},
		{gitea.RepositoryURL("o/r"), "https://example.com:3443/gitea/o/r"},
		{gitea.Scheme(), "https"},
		{gitea.Host(), "example.com:3443"},
		{gitea.Hostname(), "example.com"},
		{gitea.PathPrefix(), "gitea"},
		{gitea.Name(), "Gitea"},
		{zero.Host(), "github.com"},
		{zero.PathPrefix(), ""},
		{zero.Name(), "GitHub"},
		{github.Repository(" https://github.com/o/r/ "), "o/r"},
		{github.Repository("o/r"), "o/r"},
		{gitea.Repository("https://example.com:3443/gitea/o/r"), "o/r"},
		{gitea.Repository("https://github.com/o/r"), "https://github.com/o/r"},
	} {
		if tc.got != tc.want {
			t.Errorf("got %q, want %q", tc.got, tc.want)
		}
	}
	if !zero.IsGitHub() || gitea.IsGitHub() {
		t.Fatal("IsGitHub")
	}
}
