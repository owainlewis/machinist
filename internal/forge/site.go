package forge

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Kind names a forge's software.
type Kind string

const (
	KindGitHub Kind = "github"
	KindGitea  Kind = "gitea"
)

// KindNames names every kind of forge this build of Machinist can work on.
func KindNames() []string { return []string{string(KindGitHub), string(KindGitea)} }

// GitHubURL is github.com's web address.
const GitHubURL = "https://github.com"

// Site is where a forge serves people and git: its kind and the web address
// its repositories live under, such as https://git.example.com. The zero
// Site is github.com, so a request from a Machinist that predates Site
// still means GitHub.
type Site struct {
	Kind Kind   `json:"kind,omitempty"`
	URL  string `json:"url,omitempty"`
}

// GitHub is github.com.
func GitHub() Site { return Site{Kind: KindGitHub, URL: GitHubURL} }

// NewSite checks a forge's kind and web address. GitHub is github.com alone,
// because the gh command Machinist uses for it cannot reach anything else.
// A Gitea address must use https, or http on this machine alone, so a token
// never crosses a network in the clear.
func NewSite(kind Kind, address string) (Site, error) {
	kind = Kind(strings.ToLower(string(kind)))
	switch kind {
	case "", KindGitHub:
		if address != "" && !strings.EqualFold(strings.TrimRight(address, "/"), GitHubURL) {
			return Site{}, fmt.Errorf("forge.url %q: the GitHub forge is github.com only", address)
		}
		return GitHub(), nil
	case KindGitea:
	default:
		return Site{}, fmt.Errorf("forge.kind %q: want github or gitea", kind)
	}
	if address == "" {
		return Site{}, fmt.Errorf("forge.url is required for a %s forge", kind)
	}
	parsed, err := url.Parse(address)
	if err != nil || parsed.Host == "" || parsed.Hostname() == "" {
		return Site{}, fmt.Errorf("forge.url %q: want an address such as https://git.example.com", address)
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Opaque != "" {
		return Site{}, fmt.Errorf("forge.url %q: want only a scheme, a host and an optional path", address)
	}
	if strings.HasSuffix(parsed.Host, ":") {
		return Site{}, fmt.Errorf("forge.url %q: invalid port", address)
	}
	if port := parsed.Port(); port != "" {
		if number, err := strconv.Atoi(port); err != nil || number < 1 || number > 65535 {
			return Site{}, fmt.Errorf("forge.url %q: invalid port", address)
		}
	}
	switch parsed.Scheme {
	case "https":
	case "http":
		if !loopback(parsed.Hostname()) {
			return Site{}, fmt.Errorf("forge.url %q: use https, so the token is never sent in the clear (http is allowed for localhost alone)", address)
		}
	default:
		return Site{}, fmt.Errorf("forge.url %q: want https", address)
	}
	// Git sends the path it asks credentials for decoded, so a path that
	// needs escaping could never match: allow only plain segments.
	path := strings.TrimRight(parsed.EscapedPath(), "/")
	if path != strings.TrimRight(parsed.Path, "/") || strings.Contains(path, "/../") || strings.HasSuffix(path, "/..") || strings.Contains(path, "/./") || strings.HasSuffix(path, "/.") || strings.Contains(path, "//") {
		return Site{}, fmt.Errorf("forge.url %q: invalid path", address)
	}
	return Site{Kind: kind, URL: parsed.Scheme + "://" + strings.ToLower(parsed.Host) + path}, nil
}

func loopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Resolved is the site itself, or github.com for the zero Site.
func (s Site) Resolved() Site {
	if s.URL == "" {
		return GitHub()
	}
	if s.Kind == "" {
		s.Kind = KindGitHub
	}
	return s
}

// IsGitHub reports whether the site is github.com.
func (s Site) IsGitHub() bool { return s.Resolved().Kind == KindGitHub }

// Name is the forge's name for people, such as GitHub or Gitea.
func (s Site) Name() string {
	if s.Resolved().Kind == KindGitea {
		return "Gitea"
	}
	return "GitHub"
}

func (s Site) parsed() *url.URL {
	parsed, err := url.Parse(s.Resolved().URL)
	if err != nil {
		parsed, _ = url.Parse(GitHubURL)
	}
	return parsed
}

// Scheme is https, or http for a forge on this machine.
func (s Site) Scheme() string { return s.parsed().Scheme }

// Host is the host git sees, with its port when it has one.
func (s Site) Host() string { return s.parsed().Host }

// Hostname is the host without its port.
func (s Site) Hostname() string { return s.parsed().Hostname() }

// PathPrefix is the path the forge is served under, without slashes at
// either end, or empty when it is served at the root.
func (s Site) PathPrefix() string { return strings.Trim(s.parsed().EscapedPath(), "/") }

// RepositoryURL links to a repository's page. Git clones it with ".git"
// added.
func (s Site) RepositoryURL(repository string) string {
	return s.Resolved().URL + "/" + repository
}

// PullRequestURL links to a pull request.
func (s Site) PullRequestURL(repository string, number int) string {
	page := "pull"
	if s.Resolved().Kind == KindGitea {
		page = "pulls"
	}
	return fmt.Sprintf("%s/%s/%d", s.RepositoryURL(repository), page, number)
}

// IssueURL links to an issue.
func (s Site) IssueURL(repository string, number int) string {
	return fmt.Sprintf("%s/issues/%d", s.RepositoryURL(repository), number)
}

// Repository returns the owner/name a person wrote, accepting the
// repository's address on this site in its place. It does not check the
// name.
func (s Site) Repository(written string) string {
	written = strings.TrimSpace(written)
	if rest, ok := strings.CutPrefix(written, s.Resolved().URL+"/"); ok {
		written = rest
	}
	return strings.TrimSuffix(written, "/")
}
