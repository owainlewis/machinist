package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/tickets"
)

var errRegression = errors.New("regression evidence unavailable or action unconfirmed")
var commitID = regexp.MustCompile("^[0-9a-f]{40}$")

type regressionApp interface {
	githubApp
	RegressionToken(context.Context, string, bool) (string, error)
}

type regressionClient struct {
	server                    *Server
	app                       regressionApp
	w                         config.Workstream
	claim, read, write, actor string
}

// Never follow a redirect, retry a mutation or pass provider errors through to
// the log. A lost response must go through reconciliation on the next scan.
func (c regressionClient) request(ctx context.Context, path string, input, output any) error {
	method, token := http.MethodGet, c.read
	var body io.Reader
	if input != nil {
		method, token = http.MethodPost, c.write
		if path != "/issues" {
			method = http.MethodPatch
		}
		data, err := json.Marshal(input)
		if err != nil {
			return errRegression
		}
		body = bytes.NewReader(data)
	}
	if token == "" {
		return errObservationAuth
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://api.github.com/repos/"+c.w.Repo+path, body)
	if err != nil {
		return errRegression
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := http.Client{Timeout: 15 * time.Second, Transport: c.server.regressionTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if c.server.state().app != c.app {
		return tickets.ErrStreamChanged
	}
	if current, ok := c.server.streamDefinition(c.w.Name); !ok || current != c.w {
		return tickets.ErrStreamChanged
	}
	if err := c.server.store.CheckScan(ctx, c.w, c.claim); err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return errRegression
	}
	defer resp.Body.Close()
	if resp.StatusCode == 429 || resp.StatusCode == 403 && resp.Header.Get("X-RateLimit-Remaining") == "0" {
		return &ghclient.Error{Kind: ghclient.ErrorRateLimit}
	}
	if resp.StatusCode != 200 && !(method == http.MethodPost && resp.StatusCode == 201) {
		return errRegression
	}
	if _, timeline := output.(*closureTimeline); timeline && resp.Header.Get("Link") != "" {
		return errRegression
	}
	if status, ok := output.(*comparisonStatus); ok {
		return status.decode(resp.Body)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil || json.Unmarshal(raw, output) != nil {
		return errRegression
	}
	return nil
}

// The compare API includes patches for up to 300 files even when only
// requesting one commit. Consume tokens one at a time, retaining just the
// top-level status. Reject duplicate keys for that field and truncated JSON.
type comparisonStatus string

func (s *comparisonStatus) decode(body io.Reader) error {
	d := json.NewDecoder(io.LimitReader(body, 64<<20))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return errRegression
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return errRegression
		}
		if key == "status" {
			if *s != "" || d.Decode(s) != nil || *s == "" {
				return errRegression
			}
			continue
		}
		depth := 0
		for {
			tok, err := d.Token()
			if err != nil {
				return errRegression
			}
			switch tok {
			case json.Delim('{'), json.Delim('['):
				depth++
			case json.Delim('}'), json.Delim(']'):
				depth--
			}
			if depth == 0 {
				break
			}
		}
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') || *s == "" {
		return errRegression
	}
	if _, err := d.Token(); err != io.EOF {
		return errRegression
	}
	return nil
}

type namedRepo struct {
	FullName string `json:"full_name"`
}
type scheduledRun struct {
	ID                              int64
	Attempt                         int   `json:"run_attempt"`
	Workflow                        int64 `json:"workflow_id"`
	Event, Path, Status, Conclusion string
	Branch                          string `json:"head_branch"`
	SHA                             string `json:"head_sha"`
	Repository                      namedRepo
	Head                            namedRepo `json:"head_repository"`
}

func (c regressionClient) head(ctx context.Context) (tickets.Proof, error) {
	var repo struct {
		FullName string `json:"full_name"`
		Branch   string `json:"default_branch"`
	}
	var head tickets.Proof
	if err := c.request(ctx, "", nil, &repo); err != nil {
		return head, err
	}
	if !strings.EqualFold(repo.FullName, c.w.Repo) || repo.Branch == "" {
		return head, errRegression
	}
	var ref struct {
		Name   string
		Commit struct{ SHA string }
	}
	if err := c.request(ctx, "/branches/"+url.PathEscape(repo.Branch), nil, &ref); err != nil {
		return head, err
	}
	if ref.Name != repo.Branch || !commitID.MatchString(ref.Commit.SHA) {
		return head, errRegression
	}
	head.Branch, head.SHA = repo.Branch, ref.Commit.SHA
	return head, nil
}

func (c regressionClient) checkPolicy() config.RegressionPolicy {
	if c.w.Finite() {
		return c.w.Acceptance
	}
	return c.w.Regression
}

// Two different scheduled runs must agree on the current head. Rerunning one
// attempt, a failing setup step or an identically named PR check cannot qualify.
func (c regressionClient) proof(ctx context.Context, want string) (tickets.Proof, bool, error) {
	p := c.checkPolicy()
	h, err := c.head(ctx)
	if err != nil {
		return h, false, err
	}
	var file struct{ SHA, Path, Type string }
	if err := c.request(ctx, "/contents/"+p.WorkflowPath+"?ref="+h.SHA, nil, &file); err != nil {
		return h, false, err
	}
	if file.Type != "file" || file.SHA != p.WorkflowBlob || file.Path != p.WorkflowPath {
		return h, false, errRegression
	}
	var runs struct {
		Items []scheduledRun `json:"workflow_runs"`
	}
	path := fmt.Sprintf("/actions/workflows/%d/runs?event=schedule&branch=%s&head_sha=%s&per_page=2", p.WorkflowID, url.QueryEscape(h.Branch), h.SHA)
	if err := c.request(ctx, path, nil, &runs); err != nil {
		return h, false, err
	}
	if runs.Items == nil {
		return h, false, errRegression
	}
	if len(runs.Items) != 2 || runs.Items[0].ID == runs.Items[1].ID {
		return h, false, nil
	}
	for i, r := range runs.Items {
		if r.ID <= 0 || r.Attempt <= 0 || r.Workflow != p.WorkflowID || r.Path != p.WorkflowPath || r.Event != "schedule" || r.SHA != h.SHA || r.Branch != h.Branch || !strings.EqualFold(r.Head.FullName, c.w.Repo) || !strings.EqualFold(r.Repository.FullName, c.w.Repo) {
			return h, false, errRegression
		}
		if r.Status != "completed" || r.Conclusion != want {
			return h, false, nil
		}
		ok, err := c.step(ctx, r)
		if !ok || err != nil {
			return h, false, err
		}
		h.Runs[i], h.Attempts[i] = r.ID, r.Attempt
	}
	return h, true, nil
}

func (c regressionClient) step(ctx context.Context, r scheduledRun) (bool, error) {
	var data struct {
		Count int `json:"total_count"`
		Jobs  []struct {
			Name, Status, Conclusion string
			SHA                      string `json:"head_sha"`
			Steps                    []struct{ Name, Status, Conclusion string }
		}
	}
	path := fmt.Sprintf("/actions/runs/%d/attempts/%d/jobs?per_page=100", r.ID, r.Attempt)
	if err := c.request(ctx, path, nil, &data); err != nil {
		return false, err
	}
	if len(data.Jobs) == 0 || data.Count != len(data.Jobs) {
		return false, errRegression
	}
	jobs, steps := 0, 0
	for _, job := range data.Jobs {
		if job.Name != c.checkPolicy().Job {
			continue
		}
		jobs++
		if job.Status != "completed" || job.Conclusion != r.Conclusion || job.SHA != r.SHA {
			return false, nil
		}
		for _, step := range job.Steps {
			if step.Name != c.checkPolicy().Step {
				continue
			}
			if step.Status != "completed" || step.Conclusion != r.Conclusion {
				return false, nil
			}
			steps++
		}
	}
	return jobs == 1 && steps == 1, nil
}

func (c *regressionClient) authorize(ctx context.Context, proof tickets.Proof, want string) error {
	token, err := c.app.RegressionToken(ctx, c.w.Repo, true)
	if err != nil || token == "" {
		return errObservationAuth
	}
	fresh, ok, err := c.proof(ctx, want)
	if err != nil {
		return err
	}
	if !ok || fresh != proof {
		return errRegression
	}
	c.write = token
	return nil
}
