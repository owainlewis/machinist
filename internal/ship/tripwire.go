package ship

import (
	"context"
	"encoding/json"
	"fmt"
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
	{needle: "xit(", label: "xit"},
	{needle: "xtest(", label: "xtest"},
	{needle: "xdescribe(", label: "xdescribe"},
	{needle: "@pytest.mark.skip", label: "@pytest.mark.skip"},
	{needle: "@unittest.skip", label: "@unittest.skip"},
	{needle: "pytest.skip(", label: "pytest.skip"},
	{needle: "#[ignore", label: "#[ignore]"},
}

// jsSkippedTestMarkers apply only to JS/TS test files and are matched after
// comments are stripped, so documentation such as `// avoid test.fixme(` is
// not flagged. The markers above are always matched on the raw added line:
// comment stripping is heuristic and must never hide a marker caught before.
var jsSkippedTestMarkers = []skippedTestMarker{
	{needle: "it.fixme(", label: "it.fixme"},
	{needle: "test.fixme(", label: "test.fixme"},
}

// CheckTripwire runs deterministic checks on the branch diff against base
// (defaulting to origin/HEAD) that no LLM judgment can override:
//   - changes to CI/CD workflow files (.github/workflows/, and Gitea's
//     .gitea/workflows/)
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
	if err := writeControlFileAtomic(filepath.Join(control, GateFile), body); err != nil {
		return gate, err
	}
	return overridden, nil
}

func protectedPathReason(path string) string {
	clean := filepath.ToSlash(strings.TrimPrefix(path, "./"))
	lower := strings.ToLower(clean)
	switch {
	case strings.HasPrefix(lower, ".github/workflows/") || strings.HasPrefix(lower, ".gitea/workflows/"):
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
	state := jsCode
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
			state = jsCode
			continue
		}
		if strings.HasPrefix(line, "+++ ") || !strings.HasPrefix(line, "+") {
			state = jsCode
			continue
		}
		added := line[1:]
		for _, marker := range skippedTestMarkers {
			if containsSkippedMarker(added, marker.needle) {
				addFinding(marker.label)
			}
		}
		if !isJSTestFile(currentFile) {
			continue
		}
		var code string
		code, state = stripJSComments(added, state)
		for _, marker := range jsSkippedTestMarkers {
			if containsSkippedMarker(code, marker.needle) {
				addFinding(marker.label)
			}
		}
		if containsNodeTestSkipOption(code) {
			addFinding("{ skip: ... }")
		}
	}
	return findings
}

// jsLexState is the lexer state carried between consecutive added lines of a
// JS/TS file: plain code, inside a /* block comment */, or inside a
// `template literal` that spans lines.
type jsLexState int

const (
	jsCode jsLexState = iota
	jsBlockComment
	jsTemplate
)

// stripJSComments removes // and /* ... */ comments from a single JS/TS line
// while ignoring comment delimiters inside string and template literals and
// after a backslash (as in regex literals such as /\/\//). It carries block
// comments and template literals across consecutive added lines via state.
// A quote that is not closed on the line is treated as running to the end of
// the line, so a stray quote can never open a comment. The text of a
// template literal that spans lines is dropped from the output.
func stripJSComments(line string, state jsLexState) (string, jsLexState) {
	var b strings.Builder
	b.Grow(len(line))
	i := 0
	switch state {
	case jsBlockComment:
		end := strings.Index(line, "*/")
		if end < 0 {
			return "", jsBlockComment
		}
		b.WriteByte(' ')
		i = end + 2
	case jsTemplate:
		end := findClosingQuoteFrom(line, 0, '`')
		if end < 0 {
			return "", jsTemplate
		}
		i = end + 1
	}
	for i < len(line) {
		ch := line[i]
		switch {
		case ch == '"' || ch == '\'' || ch == '`':
			end := findClosingQuote(line, i)
			if end < 0 {
				// Keep an empty literal in place of the unterminated one so a
				// value such as `skip: "` is still seen as a string reason.
				b.WriteString(`""`)
				if ch == '`' {
					return b.String(), jsTemplate
				}
				return b.String(), jsCode
			}
			b.WriteString(line[i : end+1])
			i = end + 1
		case ch == '\\' && i+1 < len(line):
			b.WriteString(line[i : i+2])
			i += 2
		case ch == '/' && i+1 < len(line) && line[i+1] == '/':
			return b.String(), jsCode
		case ch == '/' && i+1 < len(line) && line[i+1] == '*':
			end := strings.Index(line[i+2:], "*/")
			if end < 0 {
				return b.String(), jsBlockComment
			}
			b.WriteByte(' ')
			i += 2 + end + 2
		default:
			b.WriteByte(ch)
			i++
		}
	}
	return b.String(), jsCode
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
	return findClosingQuoteFrom(line, start+1, line[start])
}

// findClosingQuoteFrom returns the index of the first unescaped quote at or
// after from, or -1 if none is found.
func findClosingQuoteFrom(line string, from int, quote byte) int {
	for i := from; i < len(line); i++ {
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
