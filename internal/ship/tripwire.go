package ship

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// skippedTestMarker pairs a substring found in an added test line with the
// short label shown in the tripwire reason.
type skippedTestMarker struct {
	needle string
	label  string
}

var skippedTestMarkers = []skippedTestMarker{
	{needle: "t.Skip(", label: "t.Skip"},
	{needle: "t.Skipf(", label: "t.Skipf"},
	{needle: "t.SkipNow(", label: "t.SkipNow"},
	{needle: "b.Skip(", label: "b.Skip"},
	{needle: "b.Skipf(", label: "b.Skipf"},
	{needle: "b.SkipNow(", label: "b.SkipNow"},
	{needle: "it.skip(", label: "it.skip"},
	{needle: "test.skip(", label: "test.skip"},
	{needle: "describe.skip(", label: "describe.skip"},
	{needle: "it.fixme(", label: "it.fixme"},
	{needle: "test.fixme(", label: "test.fixme"},
	{needle: "xit(", label: "xit"},
	{needle: "xtest(", label: "xtest"},
	{needle: "xdescribe(", label: "xdescribe"},
	{needle: "@pytest.mark.skip", label: "@pytest.mark.skip"},
	{needle: "@unittest.skip", label: "@unittest.skip"},
	{needle: "pytest.skip(", label: "pytest.skip"},
	{needle: "#[ignore", label: "#[ignore]"},
}

// CheckTripwire runs deterministic checks on the branch diff against base
// (defaulting to origin/HEAD) that no LLM judgment can override:
//   - changes to CI/CD workflow files (.github/workflows/)
//   - changes to the merge policy (.machinist/merge-policy.md, MERGE_POLICY.md)
//   - changes to database/SQL migration files
//   - added skipped/disabled tests in test files
func CheckTripwire(ctx context.Context, git Git, base string) ([]string, error) {
	if base == "" {
		base = "origin/HEAD"
	}
	diffRange := base + "...HEAD"
	// Disable rename detection so renaming a protected file out of its folder
	// (e.g. .github/workflows/ci.yml -> ci.yml.disabled) still surfaces the
	// protected source path as a deletion, and use -z so non-ASCII paths are
	// never quoted or escaped by core.quotePath.
	namesOut, err := gitOutput(ctx, git, "diff", "--no-renames", "--name-only", "-z", diffRange)
	if err != nil {
		return nil, fmt.Errorf("tripwire could not inspect changed files: %w", err)
	}
	var findings []string
	var testFiles []string
	for path := range strings.SplitSeq(namesOut, "\x00") {
		if path == "" {
			continue
		}
		if reason := protectedPathReason(path); reason != "" && !slices.Contains(findings, reason) {
			findings = append(findings, reason)
		}
		if isTestFile(path) && !slices.Contains(testFiles, path) {
			testFiles = append(testFiles, path)
		}
	}
	if len(testFiles) > 0 {
		args := append([]string{"diff", "--no-renames", "--unified=0", "--no-color", diffRange, "--"}, testFiles...)
		patchOut, err := gitOutput(ctx, git, args...)
		if err != nil {
			return nil, fmt.Errorf("tripwire could not inspect test diff: %w", err)
		}
		findings = append(findings, findSkippedTests(patchOut)...)
	}
	return findings, nil
}

// ApplyTripwire forces human_review with high risk when findings is non-empty,
// and rewrites merge-gate.json in control so downstream merge checks enforce it.
func ApplyTripwire(control string, gate Gate, findings []string) (Gate, error) {
	if len(findings) == 0 {
		return gate, nil
	}
	reason := "Tripwire: " + strings.Join(findings, "; ")
	runes := []rune(reason)
	if len(runes) > maxGateReasonRunes {
		reason = string(runes[:maxGateReasonRunes-1]) + "…"
	}
	overridden := Gate{
		Decision: GateHumanReview,
		Risk:     RiskHigh,
		Reason:   reason,
		Tripwire: true,
	}
	body, err := json.MarshalIndent(overridden, "", "  ")
	if err != nil {
		return gate, err
	}
	body = append(body, '\n')
	if err := os.WriteFile(filepath.Join(control, GateFile), body, 0o600); err != nil {
		return gate, err
	}
	return overridden, nil
}

func protectedPathReason(path string) string {
	clean := filepath.ToSlash(strings.TrimPrefix(path, "./"))
	lower := strings.ToLower(clean)
	switch {
	case strings.HasPrefix(lower, ".github/workflows/"):
		return "modifies workflow file " + clean
	case lower == ".machinist/merge-policy.md" || lower == "merge_policy.md":
		return "modifies merge policy " + clean
	case isMigrationPath(lower):
		return "modifies migration " + clean
	default:
		return ""
	}
}

func isMigrationPath(lower string) bool {
	if strings.HasPrefix(lower, "migrations/") || strings.Contains(lower, "/migrations/") {
		return true
	}
	if strings.HasSuffix(lower, ".sql") && (strings.HasPrefix(lower, "db/") || strings.Contains(lower, "/db/") || strings.HasPrefix(lower, "schema/") || strings.Contains(lower, "/schema/")) {
		return true
	}
	return false
}

func isTestFile(path string) bool {
	if isJSTestFile(path) {
		return true
	}
	clean := strings.ToLower(filepath.ToSlash(strings.TrimPrefix(path, "./")))
	base := filepath.Base(clean)
	return strings.HasSuffix(base, "_test.go") ||
		strings.Contains(base, ".test.") ||
		strings.Contains(base, ".spec.") ||
		(strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py")) ||
		strings.HasSuffix(base, "_test.py") ||
		strings.HasSuffix(base, ".rs")
}

func isJSTestFile(path string) bool {
	clean := strings.ToLower(filepath.ToSlash(strings.TrimPrefix(path, "./")))
	base := filepath.Base(clean)
	switch filepath.Ext(base) {
	case ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs", ".mts", ".cts":
	default:
		return false
	}
	if strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") {
		return true
	}
	return strings.HasPrefix(clean, "__tests__/") || strings.Contains(clean, "/__tests__/")
}

func findSkippedTests(patch string) []string {
	var findings []string
	var currentFile string
	inBlockComment := false
	addFinding := func(label string) {
		entry := fmt.Sprintf("skips tests in %s (%s)", currentFile, label)
		if currentFile == "" {
			entry = fmt.Sprintf("skips tests (%s)", label)
		}
		if !slices.Contains(findings, entry) {
			findings = append(findings, entry)
		}
	}
	for raw := range strings.Lines(patch) {
		line := strings.TrimRight(raw, "\r\n")
		if after, ok := strings.CutPrefix(line, "+++ b/"); ok {
			currentFile = after
			inBlockComment = false
			continue
		}
		if strings.HasPrefix(line, "+++ ") || !strings.HasPrefix(line, "+") {
			inBlockComment = false
			continue
		}
		added := line[1:]
		jsTest := isJSTestFile(currentFile)
		if jsTest {
			added, inBlockComment = stripJSComments(added, inBlockComment)
		}
		for _, marker := range skippedTestMarkers {
			if containsSkippedMarker(added, marker.needle) {
				addFinding(marker.label)
			}
		}
		if jsTest && containsNodeTestSkipOption(added) {
			addFinding("{ skip: ... }")
		}
	}
	return findings
}

// stripJSComments removes // and /* ... */ comments from a single JS/TS line
// while ignoring comment delimiters inside single-, double-, or backtick-quoted
// string literals. It tracks multi-line block comments across consecutive added
// lines via inBlockComment.
func stripJSComments(line string, inBlockComment bool) (string, bool) {
	var b strings.Builder
	b.Grow(len(line))
	i := 0
	for i < len(line) {
		if inBlockComment {
			end := strings.Index(line[i:], "*/")
			if end < 0 {
				return b.String(), true
			}
			b.WriteByte(' ')
			i += end + 2
			inBlockComment = false
			continue
		}
		ch := line[i]
		if ch == '"' || ch == '\'' || ch == '`' {
			if end := findClosingQuote(line, i); end > i {
				b.WriteString(line[i : end+1])
				i = end + 1
				continue
			}
		}
		if ch == '/' && i+1 < len(line) {
			if line[i+1] == '/' {
				return b.String(), false
			}
			if line[i+1] == '*' {
				inBlockComment = true
				i += 2
				continue
			}
		}
		b.WriteByte(ch)
		i++
	}
	return b.String(), inBlockComment
}

// containsNodeTestSkipOption reports whether a comment-stripped JS/TS line
// contains a node:test skip option (`skip: true` or a string literal reason
// such as `skip: "flaky"` / `skip: 'flaky'`) outside of string literals.
func containsNodeTestSkipOption(line string) bool {
	for i := 0; i < len(line); {
		ch := line[i]
		if ch == '"' || ch == '\'' || ch == '`' {
			if end := findClosingQuote(line, i); end > i {
				i = end + 1
				continue
			}
			i++
			continue
		}
		if strings.HasPrefix(line[i:], "skip") {
			leadingOK := i == 0 || (!isJSIdentByte(line[i-1]) && line[i-1] != '.' && line[i-1] != '-')
			if leadingOK && matchNodeTestSkipValue(line, i+len("skip")) {
				return true
			}
		}
		i++
	}
	return false
}

func matchNodeTestSkipValue(line string, pos int) bool {
	pos = skipInlineSpace(line, pos)
	if pos >= len(line) || line[pos] != ':' {
		return false
	}
	pos = skipInlineSpace(line, pos+1)
	if pos >= len(line) {
		return false
	}
	if strings.HasPrefix(line[pos:], "true") {
		end := pos + len("true")
		return end == len(line) || !isJSIdentByte(line[end])
	}
	if line[pos] == '"' || line[pos] == '\'' || line[pos] == '`' {
		return findClosingQuote(line, pos) > pos
	}
	return false
}

// findClosingQuote returns the index of the matching unescaped closing quote
// for line[start] on the same line, or -1 if none is found.
func findClosingQuote(line string, start int) int {
	quote := line[start]
	for i := start + 1; i < len(line); i++ {
		if line[i] == '\\' {
			i++
			continue
		}
		if line[i] == quote {
			return i
		}
	}
	return -1
}

func skipInlineSpace(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i
}

func containsSkippedMarker(line, needle string) bool {
	if needle == "" {
		return false
	}
	requireLeadingBoundary := isIdentByte(needle[0])
	requireAttrTerminator := needle == "#[ignore"
	offset := 0
	for {
		idx := strings.Index(line[offset:], needle)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		leadingOK := !requireLeadingBoundary || pos == 0 || (!isIdentByte(line[pos-1]) && line[pos-1] != '.')
		trailingOK := true
		if requireAttrTerminator {
			end := pos + len(needle)
			trailingOK = end < len(line) && (line[end] == ']' || line[end] == '=' || line[end] == ' ' || line[end] == '\t')
		}
		if leadingOK && trailingOK {
			return true
		}
		offset = pos + 1
	}
}

func isIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func isJSIdentByte(b byte) bool {
	return isIdentByte(b) || b == '$'
}
