package protocol

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// DefaultBaseRef is the remote tracking ref used when a job targets the
	// repository's default branch.
	DefaultBaseRef = "origin/HEAD"

	maxBaseBranchBytes = 255
)

// BaseRef returns the remote tracking ref for baseBranch, or DefaultBaseRef
// ("origin/HEAD") when baseBranch is empty.
func BaseRef(baseBranch string) string {
	if baseBranch == "" {
		return DefaultBaseRef
	}
	return "origin/" + baseBranch
}

// ValidateBaseBranch validates an optional git branch name for base_branch.
// An empty string is valid and means the repository's default branch.
func ValidateBaseBranch(name string) error {
	if name == "" {
		return nil
	}
	if len(name) > maxBaseBranchBytes {
		return fmt.Errorf("base_branch must be at most %d bytes", maxBaseBranchBytes)
	}
	if !utf8.ValidString(name) {
		return errors.New("base_branch must be valid UTF-8")
	}
	if strings.HasPrefix(name, "-") {
		return errors.New("base_branch must not start with '-'")
	}
	if name == "@" || name == "HEAD" {
		return fmt.Errorf("base_branch %q is not a valid git branch name", name)
	}
	if strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.Contains(name, "//") {
		return fmt.Errorf("base_branch %q is not a valid git branch name", name)
	}
	if strings.Contains(name, "..") {
		return errors.New("base_branch must not contain '..'")
	}
	if strings.Contains(name, "@{") {
		return errors.New("base_branch must not contain '@{'")
	}
	if strings.HasSuffix(name, ".") {
		return fmt.Errorf("base_branch %q must not end with '.'", name)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return errors.New("base_branch must not contain control characters")
		}
		if unicode.IsSpace(r) {
			return errors.New("base_branch must not contain whitespace")
		}
		switch r {
		case '~', '^', ':', '?', '*', '[', '\\':
			return fmt.Errorf("base_branch %q contains invalid git ref character %q", name, r)
		}
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") {
			return fmt.Errorf("base_branch %q is not a valid git branch name", name)
		}
	}
	return nil
}
