package gitea

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/owainlewis/machinist/internal/forge"
)

var commitSHA = regexp.MustCompile(`^(?:[0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`)

type repo struct {
	DefaultBranch     string `json:"default_branch"`
	DefaultMergeStyle string `json:"default_merge_style"`
	AllowMerge        bool   `json:"allow_merge_commits"`
	AllowSquash       bool   `json:"allow_squash_merge"`
	AllowRebase       bool   `json:"allow_rebase"`
	AllowRebaseMerge  bool   `json:"allow_rebase_explicit"`
	AllowFastForward  bool   `json:"allow_fast_forward_only_merge"`
	// The update styles, for bringing a branch up to date with its base.
	DefaultUpdateStyle string `json:"default_update_style"`
	AllowMergeUpdate   bool   `json:"allow_merge_update"`
	AllowRebaseUpdate  bool   `json:"allow_rebase_update"`
	Permissions        *struct {
		Admin bool `json:"admin"`
	} `json:"permissions"`
}

func (f *Forge) repository(ctx context.Context, repository string) (repo, error) {
	var found repo
	path, err := repositoryPath(repository)
	if err != nil {
		return found, err
	}
	return found, f.do(ctx, "read repository", http.MethodGet, path, nil, nil, &found)
}

// RepositoryAccess reads the default branch, whether it is protected, and
// whether the signed-in user administers the repository.
func (f *Forge) RepositoryAccess(ctx context.Context, repository string) (forge.Access, error) {
	found, err := f.repository(ctx, repository)
	if err != nil {
		return forge.Access{}, err
	}
	access := forge.Access{DefaultBranch: found.DefaultBranch, Admin: found.Permissions != nil && found.Permissions.Admin}
	if found.DefaultBranch == "" {
		return access, nil
	}
	branch, err := f.branch(ctx, repository, found.DefaultBranch)
	if err != nil {
		return forge.Access{}, err
	}
	access.Protected = branch.Protected
	return access, nil
}

// Commit reads a commit's parents, and its files and patches from its diff.
// A commit whose diff is over maxDiff gets its files without patches.
func (f *Forge) Commit(ctx context.Context, repository, sha string) (forge.Commit, error) {
	sha = strings.ToLower(strings.TrimSpace(sha))
	if !commitSHA.MatchString(sha) {
		return forge.Commit{}, fmt.Errorf("invalid commit SHA %q", sha)
	}
	path, err := repositoryPath(repository, "git", "commits", sha)
	if err != nil {
		return forge.Commit{}, err
	}
	var found struct {
		SHA     string `json:"sha"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
		Files []struct {
			Filename string `json:"filename"`
			Status   string `json:"status"`
		} `json:"files"`
	}
	query := url.Values{"stat": {"false"}, "verification": {"false"}, "files": {"true"}}
	if err := f.do(ctx, "read commit", http.MethodGet, path, query, nil, &found); err != nil {
		return forge.Commit{}, err
	}
	commit := forge.Commit{SHA: strings.ToLower(found.SHA)}
	for _, parent := range found.Parents {
		commit.Parents = append(commit.Parents, forge.CommitParent{SHA: strings.ToLower(parent.SHA)})
	}
	diff, _, err := f.send(ctx, "read commit diff", http.MethodGet, path+".diff", nil, nil, "text/plain", maxDiff)
	var failure *Error
	if errors.As(err, &failure) && failure.Status == http.StatusOK {
		// Too large to read: name the files, with no patches.
		for _, file := range found.Files {
			commit.Files = append(commit.Files, forge.CommitFile{Filename: file.Filename, Status: file.Status})
		}
		return commit, nil
	}
	if err != nil {
		return forge.Commit{}, err
	}
	commit.Files = ParseDiff(string(diff))
	return commit, nil
}

// ParseDiff splits a git diff into its files, each with the hunks of its
// patch, the way GitHub's commit API lists them. A binary file has no patch.
func ParseDiff(diff string) []forge.CommitFile {
	var files []forge.CommitFile
	var current *forge.CommitFile
	var patch []string
	inHunks := false
	finish := func() {
		if current == nil {
			return
		}
		current.Patch = strings.Join(patch, "\n")
		current.Changes = current.Additions + current.Deletions
		files = append(files, *current)
	}
	for _, line := range strings.Split(strings.TrimSuffix(diff, "\n"), "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			finish()
			current, patch, inHunks = &forge.CommitFile{Status: "modified"}, nil, false
			if old, name, ok := gitPaths(strings.TrimPrefix(line, "diff --git ")); ok {
				current.Filename = name
				if old != name {
					current.PreviousFilename = old
				}
			}
			continue
		}
		if current == nil {
			continue
		}
		if !inHunks {
			switch {
			case strings.HasPrefix(line, "new file mode"):
				current.Status = "added"
			case strings.HasPrefix(line, "deleted file mode"):
				current.Status = "removed"
			case strings.HasPrefix(line, "rename from "):
				current.Status = "renamed"
				current.PreviousFilename = unquote(strings.TrimPrefix(line, "rename from "))
			case strings.HasPrefix(line, "rename to "):
				current.Filename = unquote(strings.TrimPrefix(line, "rename to "))
			case strings.HasPrefix(line, "+++ ") && line != "+++ /dev/null":
				current.Filename = strings.TrimPrefix(unquote(strings.TrimPrefix(line, "+++ ")), "b/")
			case strings.HasPrefix(line, "--- ") && line != "--- /dev/null" && current.Filename == "":
				current.Filename = strings.TrimPrefix(unquote(strings.TrimPrefix(line, "--- ")), "a/")
			case strings.HasPrefix(line, "@@"):
				inHunks = true
			}
			if !inHunks {
				continue
			}
		}
		patch = append(patch, line)
		switch {
		case strings.HasPrefix(line, "+"):
			current.Additions++
		case strings.HasPrefix(line, "-"):
			current.Deletions++
		}
	}
	finish()
	for i := range files {
		if files[i].PreviousFilename != "" && files[i].Status == "modified" {
			files[i].Status = "renamed"
		}
	}
	return files
}

// gitPaths reads the two paths of a "diff --git a/old b/new" line when
// neither is quoted and they are the same length apart, which holds unless a
// path has " b/" in it; the +++ and rename lines correct it then.
func gitPaths(paths string) (string, string, bool) {
	if strings.HasPrefix(paths, `"`) {
		return "", "", false
	}
	if !strings.HasPrefix(paths, "a/") {
		return "", "", false
	}
	// With no rename, both halves are the same path.
	if half := (len(paths) - 1) / 2; len(paths)%2 == 1 && paths[half] == ' ' && paths[half+1:half+3] == "b/" && paths[2:half] == paths[half+3:] {
		return paths[2:half], paths[half+3:], true
	}
	old, name, ok := strings.Cut(paths[2:], " b/")
	return old, name, ok
}

// unquote reads a path git quoted because of unusual characters.
func unquote(path string) string {
	if strings.HasPrefix(path, `"`) {
		if unquoted, err := strconv.Unquote(path); err == nil {
			return unquoted
		}
	}
	return path
}

// Me is the login of the user the token signs in as.
func (f *Forge) Me(ctx context.Context) (string, error) {
	var user struct {
		Login string `json:"login"`
	}
	if err := f.do(ctx, "read the signed-in user", http.MethodGet, "/user", nil, nil, &user); err != nil {
		return "", err
	}
	return user.Login, nil
}
