// Package gitea is the forge for repositories on a Gitea server, over
// Gitea's REST API.
package gitea

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/forge"
)

const (
	// maxResponse is the largest API answer the client reads.
	maxResponse = 8 << 20
	// maxDiff is the largest commit diff the client reads; a larger commit
	// gets no patches.
	maxDiff = 4 << 20
	// pageSize is how many items the client asks for per page. Gitea caps
	// it at its MAX_RESPONSE_ITEMS, 50 by default.
	pageSize = 50
	// maxPages bounds every listing, so a huge repository cannot keep a
	// caller paging for long.
	maxPages = 20
)

// Forge is a Gitea server, signed in as one user with a token.
type Forge struct {
	site  forge.Site
	api   string
	token string
	http  *http.Client
	now   func() time.Time
}

var _ forge.Forge = (*Forge)(nil)

// New returns the forge for site, which must be a Gitea site, signed in with
// token. A nil client uses one with a minute's timeout.
func New(site forge.Site, token string, client *http.Client) (*Forge, error) {
	site = site.Resolved()
	if site.Kind != forge.KindGitea {
		return nil, fmt.Errorf("gitea: %s is not a Gitea site", site.URL)
	}
	if token == "" {
		return nil, errors.New("gitea: no token")
	}
	if client == nil {
		client = &http.Client{Timeout: time.Minute}
	}
	// Never follow a redirect: it could carry the token to another host, and
	// the API does not redirect a correct request.
	copied := *client
	copied.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Forge{site: site, api: site.URL + "/api/v1", token: token, http: &copied, now: time.Now}, nil
}

// Error is a request Gitea refused or could not answer.
type Error struct {
	Operation string
	// Status is the HTTP status, or 0 when no answer came.
	Status  int
	Message string
	kind    forge.ErrorKind
}

func (e *Error) Error() string {
	if e.Status == 0 {
		return fmt.Sprintf("gitea: %s: %s", e.Operation, e.Message)
	}
	return fmt.Sprintf("gitea: %s: %s (HTTP %d)", e.Operation, e.Message, e.Status)
}

// ForgeErrorKind says what kind of failure this is.
func (e *Error) ForgeErrorKind() forge.ErrorKind { return e.kind }

// ForgeAnswer is what Gitea said, for a person to read.
func (e *Error) ForgeAnswer() string { return e.Message }

func statusKind(status int) forge.ErrorKind {
	switch {
	case status == http.StatusNotFound:
		return forge.ErrorNotFound
	case status == http.StatusTooManyRequests:
		return forge.ErrorRateLimit
	case status == http.StatusRequestTimeout || status >= 500:
		return forge.ErrorTransient
	case status >= 400:
		return forge.ErrorRefused
	}
	return forge.ErrorFailed
}

// path builds an API path for repository from escaped segments.
func repositoryPath(repository string, segments ...string) (string, error) {
	owner, name, ok := strings.Cut(repository, "/")
	if !ok || !validName(owner) || !validName(name) {
		return "", fmt.Errorf("gitea: invalid repository %q", repository)
	}
	parts := []string{"repos", url.PathEscape(owner), url.PathEscape(name)}
	for _, segment := range segments {
		parts = append(parts, url.PathEscape(segment))
	}
	return "/" + strings.Join(parts, "/"), nil
}

func validName(name string) bool {
	if name == "" || name == "." || name == ".." || len(name) > 100 {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

// do sends one request and decodes a JSON answer into out, when out is not
// nil.
func (f *Forge) do(ctx context.Context, operation, method, path string, query url.Values, in, out any) error {
	_, err := f.decode(ctx, operation, method, path, query, in, out)
	return err
}

// decode is do, and returns the answer's headers.
func (f *Forge) decode(ctx context.Context, operation, method, path string, query url.Values, in, out any) (http.Header, error) {
	body, header, err := f.send(ctx, operation, method, path, query, in, "application/json", maxResponse)
	if err != nil || out == nil {
		return header, err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return header, &Error{Operation: operation, Message: "Gitea sent an answer that is not the JSON expected", kind: forge.ErrorFailed}
	}
	return header, nil
}

func (f *Forge) send(ctx context.Context, operation, method, path string, query url.Values, in any, accept string, limit int64) ([]byte, http.Header, error) {
	address := f.api + path
	if len(query) > 0 {
		address += "?" + query.Encode()
	}
	var reader io.Reader
	if in != nil {
		encoded, err := json.Marshal(in)
		if err != nil {
			return nil, nil, err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, address, reader)
	if err != nil {
		return nil, nil, err
	}
	request.Header.Set("Authorization", "token "+f.token)
	request.Header.Set("Accept", accept)
	if in != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := f.http.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		// The transport's error names the address, never the token.
		return nil, nil, &Error{Operation: operation, Message: "could not reach Gitea: " + transportMessage(err), kind: forge.ErrorTransient}
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, response.Header, &Error{Operation: operation, Status: response.StatusCode, Message: "the answer broke off", kind: forge.ErrorTransient}
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, response.Header, &Error{Operation: operation, Status: response.StatusCode, Message: answer(response.StatusCode, body), kind: statusKind(response.StatusCode)}
	}
	if int64(len(body)) > limit {
		return nil, response.Header, &Error{Operation: operation, Status: response.StatusCode, Message: fmt.Sprintf("the answer is over %d MiB", limit>>20), kind: forge.ErrorFailed}
	}
	return body, response.Header, nil
}

func transportMessage(err error) string {
	var failure *url.Error
	if errors.As(err, &failure) {
		err = failure.Err
	}
	return err.Error()
}

// answer is the message in Gitea's error body, or the status text.
func answer(status int, body []byte) string {
	var failure struct {
		Message string   `json:"message"`
		Errors  []string `json:"errors"`
	}
	if json.Unmarshal(body, &failure) == nil {
		message := strings.TrimSpace(failure.Message)
		if len(failure.Errors) > 0 {
			message = strings.TrimSpace(message + ": " + strings.Join(failure.Errors, "; "))
		}
		if message != "" {
			return firstLine(message, 300)
		}
	}
	if text := http.StatusText(status); text != "" {
		return text
	}
	return "unexpected answer"
}

func firstLine(text string, limit int) string {
	text, _, _ = strings.Cut(text, "\n")
	if runes := []rune(text); len(runes) > limit {
		text = string(runes[:limit]) + "…"
	}
	return text
}

// list pages through a listing until it has the X-Total-Count items Gitea
// reports, or, without that header, until a short page; never past maxPages.
func list[T any](ctx context.Context, f *Forge, operation, path string, query url.Values) ([]T, error) {
	var all []T
	err := each(ctx, f, operation, path, query, func(item T) bool {
		all = append(all, item)
		return true
	})
	return all, err
}

// each pages through a listing as list does, handing each item to keep
// until it returns false.
func each[T any](ctx context.Context, f *Forge, operation, path string, query url.Values, keep func(T) bool) error {
	seen := 0
	for page := 1; page <= maxPages; page++ {
		var items []T
		header, err := f.decode(ctx, operation, http.MethodGet, path, paged(query, page), nil, &items)
		if err != nil {
			return err
		}
		for _, item := range items {
			if !keep(item) {
				return nil
			}
		}
		seen += len(items)
		if lastPage(header, seen, len(items)) {
			return nil
		}
	}
	return nil
}

func paged(query url.Values, page int) url.Values {
	copied := url.Values{}
	for key, values := range query {
		copied[key] = values
	}
	copied.Set("page", strconv.Itoa(page))
	copied.Set("limit", strconv.Itoa(pageSize))
	return copied
}

// lastPage says whether a page that brought the count seen to seen, with
// got items on it, was the last.
func lastPage(header http.Header, seen, got int) bool {
	if got == 0 {
		return true
	}
	if total, err := strconv.Atoi(header.Get("X-Total-Count")); err == nil {
		return seen >= total
	}
	return got < pageSize
}
