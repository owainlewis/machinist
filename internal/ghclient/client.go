// Package ghclient reads and writes GitHub through the installed gh command.
// It never uses a shell.
package ghclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/owainlewis/machinist/internal/githubauth"
)

const (
	commandTimeout           = 30 * time.Second
	commandWaitDelay         = 2 * time.Second
	maxConcurrentGHProcesses = 6
	maxErrorBytes            = 512
	maxOutputBytes           = 8 << 20

	StateOpen   = "OPEN"
	StateClosed = "CLOSED"
	StateMerged = "MERGED"

	ReviewChangesRequested = "CHANGES_REQUESTED"
)

var (
	secretPattern     = regexp.MustCompile(`(?i)(github_pat_[A-Za-z0-9_]+|gh[pousr]_[A-Za-z0-9_]+)`)
	httpStatusPattern = regexp.MustCompile(`(?i)\bhttp\s+([1-5][0-9]{2})\b`)
	commitSHAPattern  = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
)

type ErrorKind string

const (
	ErrorCommand   ErrorKind = "command"
	ErrorTimeout   ErrorKind = "timeout"
	ErrorAuth      ErrorKind = "authentication"
	ErrorRateLimit ErrorKind = "rate_limit"
	ErrorMalformed ErrorKind = "malformed_output"
)

// Error is a failed gh command, with secrets removed from its detail.
type Error struct {
	Kind      ErrorKind
	Operation string
	Detail    string
	Err       error
}

func (e *Error) Error() string {
	message := "gh " + e.Operation + " failed (" + string(e.Kind) + ")"
	if e.Detail != "" {
		message += ": " + e.Detail
	}
	return message
}

func (e *Error) Unwrap() error { return e.Err }

var ghProcessSem = make(chan struct{}, maxConcurrentGHProcesses)

// Client runs the gh executable found on PATH, which reads GH_TOKEN.
type Client struct {
	executable string
	timeout    time.Duration
	sem        chan struct{}
	mu         sync.RWMutex
	token      func(ctx context.Context, repository string) (string, error)
}

func New() *Client { return &Client{executable: "gh", timeout: commandTimeout, sem: ghProcessSem} }

// WithToken gives each command a token for the repository it works on, in
// place of the process's GH_TOKEN.
func (c *Client) WithToken(token func(ctx context.Context, repository string) (string, error)) *Client {
	c.mu.Lock()
	c.token = token
	c.mu.Unlock()
	return c
}

// environment is the process's own, with GH_TOKEN replaced by a token for
// repository when the client has a token source. Report whether this exact
// command uses an installation token, even if auth reloads during the call.
func (c *Client) environment(ctx context.Context, repository string) ([]string, bool, error) {
	c.mu.RLock()
	tokenFn := c.token
	c.mu.RUnlock()
	if tokenFn == nil || repository == "" {
		token := os.Getenv("GH_TOKEN")
		if token == "" {
			token = os.Getenv("GITHUB_TOKEN")
		}
		return nil, strings.HasPrefix(token, "ghs_"), nil
	}
	token, err := tokenFn(ctx, repository)
	if err != nil {
		return nil, false, &Error{Kind: ErrorAuth, Operation: "get a token for " + repository, Detail: sanitize([]byte(err.Error())), Err: err}
	}
	environment := []string{}
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GH_TOKEN=") && !strings.HasPrefix(entry, "GITHUB_TOKEN=") {
			environment = append(environment, entry)
		}
	}
	return append(environment, "GH_TOKEN="+token), strings.HasPrefix(token, "ghs_"), nil
}

type limitedBuffer struct{ bytes.Buffer }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > maxOutputBytes {
		return 0, errors.New("gh output exceeds 8 MiB")
	}
	return b.Buffer.Write(p)
}

const maxStderrBytes = 64 << 10

// cappedBuffer stores up to limit bytes and silently discards overflow so
// noisy command stderr cannot exhaust memory or abort subprocess writes.
type cappedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if rem := b.limit - b.buf.Len(); rem > 0 {
		if len(p) > rem {
			_, _ = b.buf.Write(p[:rem])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) Bytes() []byte { return b.buf.Bytes() }

func (c *Client) run(ctx context.Context, repository, operation string, input []byte, args ...string) ([]byte, error) {
	output, _, err := c.runWithAuth(ctx, repository, operation, input, args...)
	return output, err
}

func (c *Client) runWithAuth(ctx context.Context, repository, operation string, input []byte, args ...string) ([]byte, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	sem := c.sem
	if sem == nil {
		sem = ghProcessSem
	}
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return nil, false, &Error{Kind: classify(ctx, nil, ctx.Err()), Operation: operation, Detail: sanitize([]byte(ctx.Err().Error())), Err: ctx.Err()}
	}
	environment, installation, err := c.environment(ctx, repository)
	if err != nil {
		return nil, false, err
	}
	command := exec.CommandContext(ctx, c.executable, args...)
	command.WaitDelay = commandWaitDelay
	command.Env = environment
	if input != nil {
		command.Stdin = bytes.NewReader(input)
	}
	var stdout limitedBuffer
	stderr := cappedBuffer{limit: maxStderrBytes}
	command.Stdout, command.Stderr = &stdout, &stderr
	err = command.Run()
	if err == nil {
		return stdout.Bytes(), installation, nil
	}
	detail := sanitize(stderr.Bytes())
	if detail == "" {
		detail = sanitize([]byte(err.Error()))
	}
	// Some commands print their answer and still exit non-zero, such as gh pr
	// checks while checks are pending, so stdout comes back with the error.
	return stdout.Bytes(), installation, &Error{Kind: classify(ctx, stderr.Bytes(), err), Operation: operation, Detail: detail, Err: err}
}

func classify(ctx context.Context, stderr []byte, err error) ErrorKind {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return ErrorTimeout
	}
	message := strings.ToLower(string(stderr) + " " + err.Error())
	if hasRateLimitMessage(message) {
		return ErrorRateLimit
	}
	if strings.Contains(message, "authentication") || strings.Contains(message, "not logged in") || strings.Contains(message, "bad credentials") || strings.Contains(message, "http 401") {
		return ErrorAuth
	}
	return ErrorCommand
}

func hasRateLimitMessage(message string) bool {
	return strings.Contains(message, "rate limit") ||
		strings.Contains(message, "secondary rate") ||
		strings.Contains(message, "abuse detection") ||
		strings.Contains(message, "too many requests") ||
		strings.Contains(message, "http 429")
}

func sanitize(output []byte) string {
	text := secretPattern.ReplaceAllString(strings.Join(strings.Fields(string(output)), " "), "[REDACTED]")
	if len(text) > maxErrorBytes {
		text = strings.ToValidUTF8(text[:maxErrorBytes], "") + "..."
	}
	return text
}

func decode(operation string, output []byte, target any) error {
	if err := json.Unmarshal(output, target); err != nil {
		return &Error{Kind: ErrorMalformed, Operation: operation, Detail: err.Error(), Err: err}
	}
	return nil
}

func validRepository(repository string) error {
	if !githubauth.ValidRepositoryName(repository) {
		return fmt.Errorf("invalid GitHub repository %q", repository)
	}
	return nil
}

// IsNotFound reports whether GitHub said the thing does not exist.
func IsNotFound(err error) bool {
	var failure *Error
	return errors.As(err, &failure) && failure.Kind == ErrorCommand && strings.Contains(strings.ToLower(failure.Detail), "http 404")
}

// HTTPStatus extracts an HTTP status code reported by gh (such as "HTTP 404"),
// or 0 when the error does not carry one.
func HTTPStatus(err error) int {
	if err == nil {
		return 0
	}
	text := err.Error()
	var failure *Error
	if errors.As(err, &failure) && failure.Detail != "" {
		text = failure.Detail
	}
	match := httpStatusPattern.FindStringSubmatch(text)
	if len(match) != 2 {
		return 0
	}
	code, convErr := strconv.Atoi(match[1])
	if convErr != nil {
		return 0
	}
	return code
}

// IsRateLimit reports whether err indicates a GitHub rate limit.
func IsRateLimit(err error) bool {
	if err == nil {
		return false
	}
	var failure *Error
	if errors.As(err, &failure) && failure.Kind == ErrorRateLimit {
		return true
	}
	return hasRateLimitMessage(strings.ToLower(err.Error()))
}

// IsPermanentClientError reports whether err is a permanent GitHub 4xx client
// error that will not succeed on retry. Rate limits (429 and 403 rate limits),
// timeouts (408) and authentication failures (401) are treated as retryable.
func IsPermanentClientError(err error) bool {
	if err == nil || IsRateLimit(err) {
		return false
	}
	var failure *Error
	if errors.As(err, &failure) && failure.Kind != ErrorCommand {
		return false
	}
	status := HTTPStatus(err)
	return status >= 400 && status < 500 &&
		status != http.StatusUnauthorized &&
		status != http.StatusRequestTimeout &&
		status != http.StatusTooManyRequests
}

// IsTransient reports whether err is a temporary failure (timeout, rate limit,
// authentication error, GitHub 5xx, or network failure) that may succeed on
// retry rather than a refusal from GitHub.
func IsTransient(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	if IsRateLimit(err) {
		return true
	}
	var failure *Error
	if errors.As(err, &failure) {
		switch failure.Kind {
		case ErrorTimeout, ErrorRateLimit, ErrorAuth:
			return true
		}
	}
	status := HTTPStatus(err)
	if status >= 500 || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests {
		return true
	}
	if status == 0 {
		return hasTransientTransportMessage(strings.ToLower(err.Error()))
	}
	return false
}

func hasTransientTransportMessage(message string) bool {
	for _, needle := range []string{
		"connection reset",
		"connection refused",
		"i/o timeout",
		"tls handshake timeout",
		"no such host",
		"network is unreachable",
		"unexpected eof",
		"server closed idle connection",
		"error connecting to api.github.com",
		"temporary failure in name resolution",
	} {
		if strings.Contains(message, needle) {
			return true
		}
	}
	return false
}

type Issue struct {
	Title       string          `json:"title"`
	Body        string          `json:"body"`
	PullRequest json.RawMessage `json:"pull_request"`
}

// IsPR reports whether the number belongs to a PR. GitHub lists PRs as issues.
func (i Issue) IsPR() bool { return len(i.PullRequest) > 0 && string(i.PullRequest) != "null" }

// Issue reads the title and text of an issue.
func (c *Client) Issue(ctx context.Context, repository string, number int) (Issue, error) {
	var issue Issue
	if err := validRepository(repository); err != nil {
		return issue, err
	}
	output, err := c.run(ctx, repository, "read issue", nil, "api", "--method", "GET", fmt.Sprintf("repos/%s/issues/%d", repository, number))
	if err != nil {
		return issue, err
	}
	return issue, decode("read issue", output, &issue)
}

// PostComment adds a comment to an issue or PR.
func (c *Client) PostComment(ctx context.Context, repository string, number int, body string) error {
	if err := validRepository(repository); err != nil {
		return err
	}
	input, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return err
	}
	_, err = c.run(ctx, repository, "post comment", input, "api", "--method", "POST", fmt.Sprintf("repos/%s/issues/%d/comments", repository, number), "--input", "-")
	return err
}

// PRRef is the PR found for a branch.
type PRRef struct {
	BaseBranch string
	Number     int
	State      string
	// MergedAt and ClosedAt are zero until the PR merges or closes.
	MergedAt  time.Time
	ClosedAt  time.Time
	CreatedAt time.Time
	// MergeSHA is the commit SHA landed on the base branch when State is StateMerged.
	MergeSHA string
}

// FindPR returns the open PR for a branch, or otherwise the newest. PRs from
// forks are ignored, because anyone can name a fork's branch the same way.
func (c *Client) FindPR(ctx context.Context, repository, branch string) (*PRRef, error) {
	if err := validRepository(repository); err != nil {
		return nil, err
	}
	output, err := c.run(ctx, repository, "find PR", nil, "pr", "list", "--repo", repository, "--head", branch, "--state", "all", "--limit", "100", "--json", "number,state,isCrossRepository,mergedAt,closedAt,createdAt,mergeCommit,baseRefName")
	if err != nil {
		return nil, err
	}
	var candidates []struct {
		BaseBranch        string     `json:"baseRefName"`
		Number            int        `json:"number"`
		State             string     `json:"state"`
		IsCrossRepository bool       `json:"isCrossRepository"`
		MergedAt          *time.Time `json:"mergedAt"`
		ClosedAt          *time.Time `json:"closedAt"`
		CreatedAt         *time.Time `json:"createdAt"`
		MergeCommit       *struct {
			OID string `json:"oid"`
		} `json:"mergeCommit"`
	}
	if err := decode("find PR", output, &candidates); err != nil {
		return nil, err
	}
	var found *PRRef
	for _, candidate := range candidates {
		if candidate.IsCrossRepository {
			continue
		}
		reference := &PRRef{BaseBranch: candidate.BaseBranch, Number: candidate.Number, State: candidate.State}
		if candidate.MergedAt != nil {
			reference.MergedAt = *candidate.MergedAt
		}
		if candidate.ClosedAt != nil {
			reference.ClosedAt = *candidate.ClosedAt
		}
		if candidate.CreatedAt != nil {
			reference.CreatedAt = *candidate.CreatedAt
		}
		if reference.State == StateMerged && candidate.MergeCommit != nil {
			reference.MergeSHA = strings.TrimSpace(candidate.MergeCommit.OID)
		}
		if reference.State == StateOpen {
			return reference, nil
		}
		if found == nil || reference.Number > found.Number {
			found = reference
		}
	}
	return found, nil
}

// PullRequest is one pull request as gh pr view reports it.
type PullRequest struct {
	Number           int    `json:"number"`
	URL              string `json:"url"`
	State            string `json:"state"`
	MergeStateStatus string `json:"mergeStateStatus"`
	HeadRefOid       string `json:"headRefOid"`
	BaseRefName      string `json:"baseRefName"`
	BaseRefOid       string `json:"baseRefOid"`
}

// PullRequest reads a pull request's state, whether its branch is behind and
// its head commit.
func (c *Client) PullRequest(ctx context.Context, repository string, number int) (PullRequest, error) {
	var pr PullRequest
	if err := validRepository(repository); err != nil {
		return pr, err
	}
	output, err := c.run(ctx, repository, "read pull request", nil, "pr", "view", strconv.Itoa(number), "--repo", repository, "--json", "number,url,state,mergeStateStatus,headRefOid,baseRefName,baseRefOid")
	if err != nil {
		return pr, err
	}
	return pr, decode("read pull request", output, &pr)
}

// Protection combines active rulesets and classic protection for one target.
type Protection struct {
	Protected      bool
	RequiredChecks []string
	Strict         bool
	MergeQueue     bool
	AdminBypass    bool
}

// BranchProtection checks the actual PR target, including inherited rulesets.
func (c *Client) BranchProtection(ctx context.Context, repository, branch string) (Protection, error) {
	if err := validRepository(repository); err != nil {
		return Protection{}, err
	}
	if branch == "" {
		return Protection{}, errors.New("missing target branch")
	}
	repo := "repos/" + repository
	target := url.PathEscape(branch)
	output, err := c.run(ctx, repository, "read branch rules", nil, "api", "--method", "GET", repo+"/rules/branches/"+target, "--paginate", "--slurp")
	if err != nil {
		return Protection{}, err
	}
	type statusCheck struct {
		Context string `json:"context"`
	}
	var pages [][]struct {
		Type       string `json:"type"`
		Parameters struct {
			Strict bool          `json:"strict_required_status_checks_policy"`
			Checks []statusCheck `json:"required_status_checks"`
		} `json:"parameters"`
	}
	if err := decode("read branch rules", output, &pages); err != nil {
		return Protection{}, err
	}
	if len(pages) == 0 {
		return Protection{}, errors.New("missing branch rules response")
	}
	var result Protection
	for _, page := range pages {
		if page == nil {
			return Protection{}, errors.New("invalid branch rules response")
		}
		for _, rule := range page {
			result.Protected = true
			switch rule.Type {
			case "merge_queue":
				result.MergeQueue = true
			case "required_status_checks":
				if len(rule.Parameters.Checks) == 0 {
					return Protection{}, errors.New("missing required status check contexts")
				}
				result.Strict = result.Strict || rule.Parameters.Strict
				for _, check := range rule.Parameters.Checks {
					result.RequiredChecks = append(result.RequiredChecks, check.Context)
				}
			case "":
				return Protection{}, errors.New("missing branch rule type")
			}
		}
	}

	hasRulesetRules := result.Protected
	output, err = c.run(ctx, repository, "read branch protection", nil, "api", "--method", "GET", repo+"/branches/"+target+"/protection")
	var classic *struct {
		EnforceAdmins struct {
			Enabled bool `json:"enabled"`
		} `json:"enforce_admins"`
		Status struct {
			Strict   bool          `json:"strict"`
			Contexts []string      `json:"contexts"`
			Checks   []statusCheck `json:"checks"`
		} `json:"required_status_checks"`
	}
	var enforcedForAdmins bool
	if err == nil {
		if err := decode("read branch protection", output, &classic); err != nil {
			return Protection{}, err
		}
		if classic == nil {
			return Protection{}, errors.New("missing branch protection response")
		}
		result.Protected = true
		strict := classic.Status.Strict && (len(classic.Status.Contexts) > 0 || len(classic.Status.Checks) > 0)
		result.Strict = result.Strict || strict
		enforcedForAdmins = classic.EnforceAdmins.Enabled && strict
		result.RequiredChecks = append(result.RequiredChecks, classic.Status.Contexts...)
		for _, check := range classic.Status.Checks {
			result.RequiredChecks = append(result.RequiredChecks, check.Context)
		}
	} else if !IsNotFound(err) {
		// Classic protection needs Administration read. Active rulesets
		// remain verifiable with Metadata read alone.
		if !hasRulesetRules || HTTPStatus(err) != http.StatusForbidden || IsTransient(err) {
			return Protection{}, err
		}
	}
	slices.Sort(result.RequiredChecks)
	result.RequiredChecks = slices.Compact(result.RequiredChecks)
	for _, name := range result.RequiredChecks {
		if strings.TrimSpace(name) == "" {
			return Protection{}, errors.New("empty required status check context")
		}
	}
	output, installation, err := c.runWithAuth(ctx, repository, "read repository permissions", nil, "api", "--method", "GET", repo)
	if err != nil {
		return Protection{}, err
	}
	var access *struct {
		Permissions json.RawMessage `json:"permissions"`
	}
	if err := decode("read repository permissions", output, &access); err != nil {
		return Protection{}, err
	}
	// Installation responses can omit user permissions. Machinist mints
	// repository-scoped App tokens without administration access.
	if installation && access != nil && access.Permissions == nil {
		return result, nil
	}
	var permissions struct {
		Admin *bool `json:"admin"`
	}
	if access != nil && access.Permissions != nil {
		if err := decode("read repository permissions", access.Permissions, &permissions); err != nil {
			return Protection{}, err
		}
	}
	if permissions.Admin == nil {
		return Protection{}, errors.New("missing repository admin permissions")
	}
	// The branch rules endpoint does not attest to a token's bypass grants.
	// Classic enforcement only proves that admins cannot bypass classic rules.
	result.AdminBypass = *permissions.Admin && (!enforcedForAdmins || hasRulesetRules)
	return result, nil
}

// Check is one check on a pull request's head commit. Bucket is pass, fail,
// pending, skipping or cancel.
type Check struct {
	Name   string `json:"name"`
	Bucket string `json:"bucket"`
	Link   string `json:"link"`
}

// IsCheckAccessDenied reports a permanent permission failure in reading CI
// checks. GraphQL may report the denial without an HTTP status. Rate limits,
// timeouts and other retryable errors must not be treated as permission holds.
func IsCheckAccessDenied(err error) bool {
	var failure *Error
	if IsTransient(err) || !errors.As(err, &failure) || failure.Operation != "read checks" {
		return false
	}
	detail := strings.ToLower(failure.Detail)
	return HTTPStatus(err) == http.StatusForbidden ||
		strings.Contains(detail, "resource not accessible by personal access token") ||
		strings.Contains(detail, "resource not accessible by integration")
}

// Checks lists the checks on a pull request's head commit. A pull request
// with none has an empty list.
func (c *Client) Checks(ctx context.Context, repository string, number int) ([]Check, error) {
	if err := validRepository(repository); err != nil {
		return nil, err
	}
	output, err := c.run(ctx, repository, "read checks", nil, "pr", "checks", strconv.Itoa(number), "--repo", repository, "--json", "name,bucket,link")
	// A failing API request can include incomplete JSON. Never interpret that
	// as a complete list of CI checks, even if the visible checks passed.
	if IsCheckAccessDenied(err) || IsTransient(err) {
		return nil, err
	}
	var checks []Check
	if json.Unmarshal(output, &checks) == nil && checks != nil {
		pending, failed, valid := false, false, true
		for _, check := range checks {
			switch check.Bucket {
			case "pass", "skipping":
			case "pending":
				pending = true
			case "fail", "cancel":
				failed = true
			default:
				valid = false
			}
		}
		if valid && (err == nil || expectedCheckExit(err, pending, failed)) {
			return checks, nil
		}
	}
	var failure *Error
	if len(bytes.TrimSpace(output)) == 0 && errors.As(err, &failure) &&
		strings.HasPrefix(failure.Detail, "no checks reported on the ") && strings.HasSuffix(failure.Detail, " branch") {
		return nil, nil
	}
	if err == nil {
		err = &Error{Kind: ErrorMalformed, Operation: "read checks", Detail: "gh printed an invalid check list"}
	}
	return nil, err
}

// Modern gh JSON mode exits zero for a complete check list. Retain support for
// the documented pending/failure exits only when the list agrees and stderr
// was empty (run then uses the process error itself as the detail). An API error
// must never turn partial JSON into evidence that every check passed.
func expectedCheckExit(err error, pending, failed bool) bool {
	var failure *Error
	var exit *exec.ExitError
	return errors.As(err, &failure) && errors.As(err, &exit) && failure.Detail == exit.Error() &&
		(exit.ExitCode() == 8 && pending || exit.ExitCode() == 1 && failed)
}

// MergePR merges a pull request and deletes its branch, only if its head is
// still head. It uses the first of a merge commit, a squash and a rebase that
// the repository allows, or a merge commit when the settings cannot be read,
// so GitHub's answer says what is wrong. It returns the commit SHA landed on
// the base branch when GitHub reports it.
func (c *Client) MergePR(ctx context.Context, repository string, number int, head string) (string, error) {
	if err := validRepository(repository); err != nil {
		return "", err
	}
	_, err := c.run(ctx, repository, "merge pull request", nil, "pr", "merge", strconv.Itoa(number), "--repo", repository, "--"+c.mergeMethod(ctx, repository), "--delete-branch", "--match-head-commit", head)
	if err != nil {
		return "", err
	}
	return c.mergeCommitSHA(ctx, repository, number), nil
}

func (c *Client) mergeCommitSHA(ctx context.Context, repository string, number int) string {
	output, err := c.run(ctx, repository, "read merge commit", nil, "pr", "view", strconv.Itoa(number), "--repo", repository, "--json", "mergeCommit")
	if err != nil {
		return ""
	}
	var pr struct {
		MergeCommit *struct {
			OID string `json:"oid"`
		} `json:"mergeCommit"`
	}
	if json.Unmarshal(output, &pr) != nil || pr.MergeCommit == nil {
		return ""
	}
	return strings.TrimSpace(pr.MergeCommit.OID)
}

func (c *Client) mergeMethod(ctx context.Context, repository string) string {
	const fallback = "merge"
	output, err := c.run(ctx, repository, "read merge settings", nil, "api", "--method", "GET", "repos/"+repository)
	if err != nil {
		return fallback
	}
	var settings struct {
		AllowMergeCommit *bool `json:"allow_merge_commit"`
		AllowSquashMerge *bool `json:"allow_squash_merge"`
		AllowRebaseMerge *bool `json:"allow_rebase_merge"`
	}
	if json.Unmarshal(output, &settings) != nil {
		return fallback
	}
	for _, method := range []struct {
		name    string
		allowed *bool
	}{
		{"merge", settings.AllowMergeCommit},
		{"squash", settings.AllowSquashMerge},
		{"rebase", settings.AllowRebaseMerge},
	} {
		if method.allowed != nil && *method.allowed {
			return method.name
		}
	}
	return fallback
}

// UpdateBranch brings a pull request's branch up to date with its base.
func (c *Client) UpdateBranch(ctx context.Context, repository string, number int) error {
	if err := validRepository(repository); err != nil {
		return err
	}
	_, err := c.run(ctx, repository, "update branch", nil, "pr", "update-branch", strconv.Itoa(number), "--repo", repository)
	return err
}

// Review is one submitted review of a PR.
type Review struct {
	Login       string
	Bot         bool
	SubmittedAt time.Time
}

// Reviews lists a PR's submitted reviews, oldest first. Pending reviews,
// which only their author can see, are left out.
func (c *Client) Reviews(ctx context.Context, repository string, number int) ([]Review, error) {
	if err := validRepository(repository); err != nil {
		return nil, err
	}
	output, err := c.run(ctx, repository, "list reviews", nil, "api", "--method", "GET", "--paginate", "--slurp", fmt.Sprintf("repos/%s/pulls/%d/reviews?per_page=100", repository, number))
	if err != nil {
		return nil, err
	}
	var pages [][]struct {
		User *struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"user"`
		State       string     `json:"state"`
		SubmittedAt *time.Time `json:"submitted_at"`
	}
	if err := decode("list reviews", output, &pages); err != nil {
		return nil, err
	}
	reviews := []Review{}
	for _, page := range pages {
		for _, review := range page {
			if review.State == "PENDING" || review.SubmittedAt == nil {
				continue
			}
			found := Review{SubmittedAt: *review.SubmittedAt}
			if review.User != nil {
				found.Login = review.User.Login
				found.Bot = review.User.Type == "Bot" || strings.HasSuffix(review.User.Login, "[bot]")
			}
			reviews = append(reviews, found)
		}
	}
	slices.SortStableFunc(reviews, func(a, b Review) int { return a.SubmittedAt.Compare(b.SubmittedAt) })
	return reviews, nil
}

// TokenScopes returns the classic token scopes reported by GitHub. Fine-grained
// tokens do not report scopes.
func (c *Client) TokenScopes(ctx context.Context) ([]string, error) {
	output, err := c.run(ctx, "", "read token scopes", nil, "api", "--method", "GET", "--include", "user")
	if err != nil {
		return nil, err
	}
	response, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(output)), nil)
	if err != nil {
		return nil, &Error{Kind: ErrorMalformed, Operation: "read token scopes", Detail: "invalid response headers"}
	}
	defer response.Body.Close()
	var scopes []string
	for _, value := range response.Header.Values("X-OAuth-Scopes") {
		for _, scope := range strings.Split(value, ",") {
			if scope = strings.TrimSpace(scope); scope != "" {
				scopes = append(scopes, scope)
			}
		}
	}
	return scopes, nil
}

// Access is what a login may do on a repository and whether its default
// branch is protected.
type Access struct {
	DefaultBranch string
	Protected     bool
	// Admin is true when the login can change settings, and so get around
	// branch protection.
	Admin bool
}

// RepositoryAccess reads a repository's default branch, whether that branch
// is protected and whether the login is an admin there.
func (c *Client) RepositoryAccess(ctx context.Context, repository string) (Access, error) {
	var access Access
	if err := validRepository(repository); err != nil {
		return access, err
	}
	output, err := c.run(ctx, repository, "read repository", nil, "api", "--method", "GET", "repos/"+repository)
	if err != nil {
		return access, err
	}
	var found struct {
		DefaultBranch string `json:"default_branch"`
		Permissions   struct {
			Admin bool `json:"admin"`
		} `json:"permissions"`
	}
	if err := decode("read repository", output, &found); err != nil {
		return access, err
	}
	access.DefaultBranch, access.Admin = found.DefaultBranch, found.Permissions.Admin
	if access.DefaultBranch == "" {
		return access, &Error{Kind: ErrorMalformed, Operation: "read repository", Detail: "no default branch"}
	}
	output, err = c.run(ctx, repository, "read branch", nil, "api", "--method", "GET", "repos/"+repository+"/branches/"+url.PathEscape(access.DefaultBranch))
	if err != nil {
		return access, err
	}
	var branch struct {
		Protected bool `json:"protected"`
	}
	if err := decode("read branch", output, &branch); err != nil {
		return access, err
	}
	access.Protected = branch.Protected
	return access, nil
}

// CommitParent is one parent commit listed on a GitHub commit object.
type CommitParent struct {
	SHA string `json:"sha"`
}

// CommitFile is one changed file entry from GitHub's commit API.
type CommitFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename,omitempty"`
	Status           string `json:"status"`
	Additions        int    `json:"additions"`
	Deletions        int    `json:"deletions"`
	Changes          int    `json:"changes"`
	Patch            string `json:"patch,omitempty"`
}

// Commit is a commit's metadata and file patches from GitHub's REST API.
type Commit struct {
	SHA     string         `json:"sha"`
	Parents []CommitParent `json:"parents"`
	Files   []CommitFile   `json:"files"`
}

// Commit reads a commit's parents and file patches by full 40-character hex SHA.
func (c *Client) Commit(ctx context.Context, repository, sha string) (Commit, error) {
	var commit Commit
	if err := validRepository(repository); err != nil {
		return commit, err
	}
	sha = strings.TrimSpace(sha)
	if !commitSHAPattern.MatchString(sha) {
		return commit, fmt.Errorf("invalid commit SHA %q", sha)
	}
	sha = strings.ToLower(sha)
	output, err := c.run(ctx, repository, "read commit", nil, "api", "--method", "GET", fmt.Sprintf("repos/%s/commits/%s", repository, sha))
	if err != nil {
		return commit, err
	}
	if err := decode("read commit", output, &commit); err != nil {
		return commit, err
	}
	commit.SHA = strings.ToLower(strings.TrimSpace(commit.SHA))
	for i := range commit.Parents {
		commit.Parents[i].SHA = strings.ToLower(strings.TrimSpace(commit.Parents[i].SHA))
	}
	return commit, nil
}

// CommitChecks reads the latest check runs and commit statuses on the exact
// landed commit. Neither the PR head nor the moving branch tip is evidence.
func (c *Client) CommitChecks(ctx context.Context, repository, sha string) ([]Check, error) {
	if err := validRepository(repository); err != nil {
		return nil, err
	}
	if !commitSHAPattern.MatchString(sha) {
		return nil, fmt.Errorf("invalid merge commit SHA %q", sha)
	}
	read := func(path string, target any) error {
		output, err := c.run(ctx, repository, "read commit checks", nil, "api", "--method", "GET", "--paginate", "--slurp", fmt.Sprintf("repos/%s/commits/%s/%s", repository, sha, path))
		if err != nil {
			return err
		}
		return decode("read commit checks", output, target)
	}
	var runs []struct {
		Runs []struct {
			Name, Status, Conclusion string
			URL                      string `json:"html_url"`
		} `json:"check_runs"`
	}
	if err := read("check-runs?filter=latest&per_page=100", &runs); err != nil {
		return nil, err
	}
	var checks []Check
	if len(runs) == 0 {
		return nil, errors.New("missing check runs response")
	}
	for _, page := range runs {
		if page.Runs == nil {
			return nil, errors.New("missing check runs")
		}
		for _, run := range page.Runs {
			bucket := "fail"
			switch run.Status {
			case "queued", "requested", "in_progress", "pending", "waiting":
				bucket = "pending"
			case "completed":
				switch run.Conclusion {
				case "success":
					bucket = "pass"
				case "skipped":
					bucket = "skipping"
				case "cancelled":
					bucket = "cancel"
				}
			}
			checks = append(checks, Check{Name: run.Name, Bucket: bucket, Link: run.URL})
		}
	}
	var statuses [][]struct {
		Context, State string
		URL            string `json:"target_url"`
	}
	if err := read("statuses?per_page=100", &statuses); err != nil {
		return nil, err
	}
	if len(statuses) == 0 {
		return nil, errors.New("missing commit statuses response")
	}
	// GitHub returns statuses newest first. Keep only the latest per context.
	seen := map[string]bool{}
	for _, page := range statuses {
		if page == nil {
			return nil, errors.New("missing commit statuses")
		}
		for _, status := range page {
			if seen[status.Context] {
				continue
			}
			seen[status.Context] = true
			bucket := "fail"
			switch status.State {
			case "success":
				bucket = "pass"
			case "pending":
				bucket = "pending"
			}
			checks = append(checks, Check{Name: status.Context, Bucket: bucket, Link: status.URL})
		}
	}
	return checks, nil
}
