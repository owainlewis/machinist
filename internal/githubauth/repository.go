package githubauth

import (
	"regexp"
	"strings"
)

var repositoryName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}/(?:[A-Za-z0-9][A-Za-z0-9_.-]{0,99}|\.github)$`)

// ValidRepositoryName checks the owner/name shape used by GitHub integrations.
// GitHub's community health repository is the one supported leading-dot name,
// and consecutive dots are rejected everywhere.
func ValidRepositoryName(repository string) bool {
	return !strings.Contains(repository, "..") && repositoryName.MatchString(repository)
}
