package githubauth

import "testing"

func TestValidRepositoryName(t *testing.T) {
	valid := []string{
		"owner/repo",
		"org.name/repo.name",
		"owner/.github",
		"A1/b2_c-3.d",
	}
	for _, repo := range valid {
		if !ValidRepositoryName(repo) {
			t.Errorf("ValidRepositoryName(%q) = false, want true", repo)
		}
	}

	invalid := []string{
		"",
		"owner",
		"owner/",
		"/repo",
		"owner/repo/extra",
		"owner/foo..bar",
		"foo..bar/repo",
		"owner/repo..",
		"owner/.github..",
		"owner/..",
		"../repo",
		"owner/.",
		"owner/.hidden",
		".github/repo",
		"owner/.github/extra",
		"https://github.com/owner/repo",
		"https://github.com/owner/foo..bar",
	}
	for _, repo := range invalid {
		if ValidRepositoryName(repo) {
			t.Errorf("ValidRepositoryName(%q) = true, want false", repo)
		}
	}
}
