package protocol

import (
	"strings"
	"testing"
)

func TestBaseRef(t *testing.T) {
	if got := BaseRef(""); got != "origin/HEAD" {
		t.Fatalf("BaseRef(\"\") = %q, want origin/HEAD", got)
	}
	if got := BaseRef("develop"); got != "origin/develop" {
		t.Fatalf("BaseRef(\"develop\") = %q, want origin/develop", got)
	}
	if got := BaseRef("release/1.2"); got != "origin/release/1.2" {
		t.Fatalf("BaseRef(\"release/1.2\") = %q, want origin/release/1.2", got)
	}
}

func TestValidateBaseBranch(t *testing.T) {
	valid := []string{
		"",
		"main",
		"develop",
		"staging",
		"release/1.2",
		"feature/my_branch-1.0",
		"team/sub/topic",
		"v2.0+rc1",
	}
	for _, branch := range valid {
		if err := ValidateBaseBranch(branch); err != nil {
			t.Errorf("ValidateBaseBranch(%q) = %v, want nil", branch, err)
		}
	}

	invalid := []string{
		"-bad",
		"--orphan",
		"..",
		"a..b",
		"foo/../bar",
		" ",
		" main",
		"main ",
		"my branch",
		"dev\tbranch",
		"dev\nbranch",
		"dev\rbranch",
		"dev\x00branch",
		"dev\x1fbranch",
		"dev\x7fbranch",
		".hidden",
		"foo/.hidden",
		"foo.",
		"foo./bar",
		"foo.lock",
		"foo/bar.lock",
		"/leading",
		"trailing/",
		"a//b",
		"a~1",
		"a^2",
		"a:b",
		"a?b",
		"a*b",
		"a[0]",
		`a\b`,
		"a@{0}",
		"@",
		"HEAD",
		"\xff\xfe",
		strings.Repeat("a", maxBaseBranchBytes+1),
	}
	for _, branch := range invalid {
		if err := ValidateBaseBranch(branch); err == nil {
			t.Errorf("ValidateBaseBranch(%q) = nil, want error", branch)
		}
	}
}
