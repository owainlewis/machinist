package githubauth

import "regexp"

var repositoryName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}/(?:[A-Za-z0-9][A-Za-z0-9_.-]{0,99}|\.github)$`)

// ValidRepositoryName checks the owner/name shape used by GitHub integrations.
// GitHub's community health repository is the one supported leading-dot name.
func ValidRepositoryName(repository string) bool {
	return repositoryName.MatchString(repository)
}
