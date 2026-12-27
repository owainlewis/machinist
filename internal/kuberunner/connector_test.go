package kuberunner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
)

const fixtureRun = "run_0123456789abcdef01234567"

func configuration() config.Kubernetes {
	return config.Kubernetes{Context: "test", Namespace: "runners", Image: "example.test/runner@sha256:" + strings.Repeat("a", 64), Secret: "machinist-agent", ProxyURL: "http://egress:3128"}
}

func fixtureRequest() runner.RunRequest {
	return runner.RunRequest{RunID: fixtureRun, Repository: "owner/repo", Branch: "machinist/t_1", TimeoutMillis: time.Minute.Milliseconds()}
}

func TestReceiveAcceptsOneBoundedJSONRequest(t *testing.T) {
	directory := t.TempDir()
	if err := Receive(strings.NewReader(`{"run_id":"x"}`), directory); err != nil {
		t.Fatal(err)
	}
	if body, _ := os.ReadFile(filepath.Join(directory, "request.json")); string(body) != `{"run_id":"x"}` {
		t.Fatalf("body = %s", body)
	}
	if _, err := os.Stat(filepath.Join(directory, "ready")); err != nil {
		t.Fatal(err)
	}
	if Receive(strings.NewReader(`{}`), directory) == nil {
		t.Fatal("a second request overwrote the first")
	}
	for name, input := range map[string]string{"not json": "tar bytes", "too large": `"` + strings.Repeat("x", maxRequest) + `"`} {
		fresh := t.TempDir()
		if Receive(strings.NewReader(input), fresh) == nil {
			t.Fatalf("%s accepted", name)
		}
		if _, err := os.Stat(filepath.Join(fresh, "ready")); err == nil {
			t.Fatalf("%s marked ready", name)
		}
	}
}

func TestReceiveAllowsLargeCheckpointAndRejectsOversize(t *testing.T) {
	t.Run("accepts 4 MiB factory files plus 4 MiB raw checkpoint", func(t *testing.T) {
		req := fixtureRequest()
		req.Files = map[string]string{
			"prompts/large.md": strings.Repeat("f", 4<<20),
		}
		req.ResumeFromStep = "verify"
		req.Checkpoint = &protocol.Checkpoint{
			FailedStep: "verify",
			HeadSHA:    strings.Repeat("a", 40),
			BaseRef:    "origin/HEAD",
			BaseSHA:    strings.Repeat("b", 40),
			Patch:      []byte(strings.Repeat("p", 3<<20)),
			Worktree:   []byte(strings.Repeat("w", 1<<20)),
		}
		body, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		if len(body) <= 8<<20 || len(body) > 16<<20 {
			t.Fatalf("expected realistic resumed payload between 8 MiB and 16 MiB, got %d bytes", len(body))
		}
		directory := t.TempDir()
		if err := Receive(strings.NewReader(string(body)), directory); err != nil {
			t.Fatalf("Receive rejected valid %d-byte resumed request: %v", len(body), err)
		}
		got, err := readRequest(directory)
		if err != nil {
			t.Fatalf("readRequest failed: %v", err)
		}
		if got.ResumeFromStep != "verify" || len(got.Files["prompts/large.md"]) != 4<<20 {
			t.Fatalf("decoded request files/resume mismatch: resume=%q fileLen=%d", got.ResumeFromStep, len(got.Files["prompts/large.md"]))
		}
		if got.Checkpoint == nil || len(got.Checkpoint.Patch) != 3<<20 || len(got.Checkpoint.Worktree) != 1<<20 {
			t.Fatalf("decoded checkpoint mismatch")
		}
	})

	t.Run("rejects request larger than 16 MiB", func(t *testing.T) {
		directory := t.TempDir()
		oversize := `"` + strings.Repeat("x", 16<<20) + `"`
		if err := Receive(strings.NewReader(oversize), directory); err == nil {
			t.Fatal("expected Receive to reject >16 MiB payload")
		}
		if _, err := os.Stat(filepath.Join(directory, "ready")); err == nil {
			t.Fatal("oversize request marked ready")
		}
	})
}

func TestJobGivesTheSecretOnlyToTheAgentContainer(t *testing.T) {
	object := (Connector{Config: configuration()}).manifest("test-job", 300)
	text := string(mustJSON(object))
	for _, forbidden := range []string{"hostPath", "privileged", "hostNetwork", "control_plane", "codex-auth", "/credentials", "readOnly\":true,\"name\":\"source"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("unexpected in Job: %s", forbidden)
		}
	}
	spec := object["spec"].(map[string]any)
	pod := spec["template"].(map[string]any)["spec"].(map[string]any)
	if pod["runtimeClassName"] != "gvisor" || pod["automountServiceAccountToken"] != false || spec["backoffLimit"] != 0 || pod["restartPolicy"] != "Never" || spec["activeDeadlineSeconds"] != int64(300) {
		t.Fatal("unsafe lifecycle")
	}
	agent := pod["containers"].([]any)[0].(map[string]any)
	if got := string(mustJSON(agent["envFrom"])); got != `[{"secretRef":{"name":"machinist-agent"}}]` {
		t.Fatalf("envFrom = %s", got)
	}
	if init := string(mustJSON(pod["initContainers"])); strings.Contains(init, "envFrom") || strings.Contains(init, "machinist-agent") {
		t.Fatal("the init container received credentials")
	}
	if !strings.Contains(string(mustJSON(agent["env"])), "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC") {
		t.Fatal("Claude Code can try hosts the proxy blocks")
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func TestSandboxWithoutAnyGitHubTokenFails(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	result := runRequest(t.Context(), fixtureRequest(), t.TempDir(), t.TempDir(), t.TempDir())
	if result.State != runner.StateFailed || !strings.Contains(result.Error, "GH_TOKEN") {
		t.Fatalf("result = %+v", result)
	}
}

func TestStepEnvironmentDropsHomeTokensAndClusterDetails(t *testing.T) {
	environ := []string{"PATH=/bin", "HOME=/x", "GH_TOKEN=g", "GITHUB_TOKEN=g", "ANTHROPIC_API_KEY=a", "AWS_REGION=r", "KUBERNETES_SERVICE_HOST=10.0.0.1", "GIT_DIR=/other"}
	if got := strings.Join(stepEnvironment(environ), " "); got != "PATH=/bin ANTHROPIC_API_KEY=a AWS_REGION=r" {
		t.Fatalf("environment = %s", got)
	}
}

func TestProxyDeniesUnapprovedAndInternalDestinations(t *testing.T) {
	h := ProxyHandler([]string{"chatgpt.com"})
	for _, host := range []string{"example.com:443", "169.254.169.254:443", "chatgpt.com:80", "chatgpt.com.evil.test:443"} {
		r := httptest.NewRequest("CONNECT", "http://"+host, nil)
		r.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatalf("allowed %s", host)
		}
	}
	for _, ip := range []string{"127.0.0.1", "10.0.0.1", "169.254.169.254", "100.64.0.1", "::1", "fc00::1", "::ffff:192.168.1.1"} {
		if PublicAddress(netip.MustParseAddr(ip)) {
			t.Fatal("accepted internal address", ip)
		}
	}
	if !PublicAddress(netip.MustParseAddr("8.8.8.8")) {
		t.Fatal("denied public address")
	}
}

func TestInstallAllowsModelsGitHubAndConfiguredHosts(t *testing.T) {
	cfg := configuration()
	cfg.AllowedHosts = []string{"registry.example.test"}
	text := string(mustJSON((Connector{Config: cfg}).InstallObjects()))
	for _, host := range []string{"api.anthropic.com", "storage.googleapis.com", "github.com", "api.github.com", "uploads.github.com", "registry.example.test"} {
		if !strings.Contains(text, host) {
			t.Fatalf("%s is blocked", host)
		}
	}
	if defaults := strings.Join(defaultAllowedHosts, ","); strings.Contains(defaults, "registry.example.test") {
		t.Fatal("configured hosts changed the defaults")
	}
}

// fakeCluster answers kubectl calls for one Job.
func fakeCluster(c *Connector, deleted *bool, podGone bool, onWait func(context.Context) error) {
	c.run = func(ctx context.Context, input io.Reader, limit int, args ...string) ([]byte, error) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		line := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(line, "get runtimeclass "), strings.HasPrefix(line, "get networkpolicy "):
			return []byte(`{}`), nil
		case strings.HasPrefix(line, "get secret "):
			if !strings.HasSuffix(line, "-o name") {
				return nil, fmt.Errorf("the runner read the Secret's values: %s", line)
			}
			return []byte("secret/machinist-agent"), nil
		case strings.HasPrefix(line, "get deployment "):
			return []byte(`{"status":{"availableReplicas":1}}`), nil
		case args[0] == "create":
			_, _ = io.ReadAll(input)
			return []byte("created"), nil
		case strings.HasPrefix(line, "get pods "):
			if *deleted {
				if podGone {
					return []byte(`{"items":[]}`), nil
				}
				return []byte(`{"items":[{}]}`), nil
			}
			return []byte(`{"items":[{"metadata":{"name":"test-pod"},"status":{"initContainerStatuses":[{"state":{"running":{}}}]}}]}`), nil
		case strings.Contains(line, "test -f /exchange/done"):
			return nil, onWait(ctx)
		case strings.HasPrefix(line, "get pod "):
			return []byte(`{"status":{"phase":"Running"}}`), nil
		case strings.Contains(line, "/exchange/result.json"):
			return []byte(`{"State":"succeeded"}`), nil
		case strings.HasPrefix(line, "delete job "):
			if !strings.Contains(line, "--cascade=foreground") {
				return nil, errors.New("background deletion")
			}
			*deleted = true
			return nil, nil
		case args[0] == "exec" || args[0] == "logs":
			return nil, nil
		}
		return nil, fmt.Errorf("unexpected command %s", line)
	}
}

func TestCancellationDeletesTheJobAndWaitsForThePod(t *testing.T) {
	for _, podGone := range []bool{false, true} {
		t.Run(fmt.Sprint(podGone), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			deleted := false
			c := Connector{Config: configuration()}
			fakeCluster(&c, &deleted, podGone, func(context.Context) error {
				cancel()
				return context.Canceled
			})
			result := c.Execute(ctx, fixtureRequest(), t.TempDir())
			if result.State != runner.StateCancelled || !deleted {
				t.Fatalf("result = %+v, deleted = %v", result, deleted)
			}
			if unconfirmed := strings.Contains(result.Error, "may still be running"); unconfirmed == podGone {
				t.Fatalf("error = %q", result.Error)
			}
		})
	}
}

func TestTransientKubernetesErrorsDoNotEndTheRun(t *testing.T) {
	deleted := false
	c := Connector{Config: configuration()}
	calls := 0
	fakeCluster(&c, &deleted, true, func(context.Context) error {
		calls++
		if calls < 2 {
			return &commandFailure{cause: errors.New("connection reset"), hint: "try again"}
		}
		return nil
	})
	result := c.Execute(t.Context(), fixtureRequest(), t.TempDir())
	if result.State != runner.StateSucceeded || !deleted || result.Error != "" {
		t.Fatalf("result = %+v", result)
	}
}

func TestAFailedPodReportsWhyPreparationStopped(t *testing.T) {
	deleted := false
	c := Connector{Config: configuration()}
	fakeCluster(&c, &deleted, true, func(context.Context) error { return errors.New("no agent container") })
	base := c.run
	c.run = func(ctx context.Context, input io.Reader, limit int, args ...string) ([]byte, error) {
		line := strings.Join(args, " ")
		if strings.HasPrefix(line, "get pod ") {
			return []byte(`{"status":{"phase":"Failed"}}`), nil
		}
		if args[0] == "logs" {
			return []byte("machinist: sandbox egress isolation is not enforced\n"), nil
		}
		return base(ctx, input, limit, args...)
	}
	result := c.Execute(t.Context(), fixtureRequest(), t.TempDir())
	if result.State != runner.StateFailed || !strings.Contains(result.Error, "egress isolation") {
		t.Fatalf("result = %+v", result)
	}
}

func TestPreflightFailureStartsNothing(t *testing.T) {
	request := fixtureRequest()
	request.RunID = "../escape"
	if result := (Connector{Config: configuration()}).Execute(t.Context(), request, t.TempDir()); result.State != runner.StateFailed {
		t.Fatalf("result = %+v", result)
	}
	if result := (Connector{}).Execute(t.Context(), fixtureRequest(), t.TempDir()); result.State != runner.StateFailed || !strings.Contains(result.Error, "explicit context") {
		t.Fatalf("result = %+v", result)
	}
}

func TestMissingSecretSaysWhatToCreate(t *testing.T) {
	c := Connector{Config: configuration()}
	deleted := false
	fakeCluster(&c, &deleted, true, func(context.Context) error { return nil })
	base := c.run
	c.run = func(ctx context.Context, input io.Reader, limit int, args ...string) ([]byte, error) {
		if args[0] == "get" && args[1] == "secret" {
			return nil, &commandFailure{cause: errors.New("exit 1"), hint: "missing", missing: true}
		}
		return base(ctx, input, limit, args...)
	}
	result := c.Execute(t.Context(), fixtureRequest(), t.TempDir())
	if !strings.Contains(result.Error, "GH_TOKEN") {
		t.Fatalf("result = %+v", result)
	}
}

func TestTheRunsGitHubTokenReachesOnlyTheAgentContainer(t *testing.T) {
	deleted := false
	c := Connector{Config: configuration()}
	fakeCluster(&c, &deleted, true, func(context.Context) error { return nil })
	base := c.run
	var prepared, sent string
	tries := 0
	c.run = func(ctx context.Context, input io.Reader, limit int, args ...string) ([]byte, error) {
		line := strings.Join(args, " ")
		switch {
		case strings.HasSuffix(line, "-c prepare -- machinist sandbox receive"):
			body, _ := io.ReadAll(input)
			prepared = string(body)
			return nil, nil
		case strings.HasSuffix(line, "-c agent -- machinist sandbox token"):
			if tries++; tries < 2 {
				return nil, errors.New("container agent is waiting to start")
			}
			body, _ := io.ReadAll(input)
			sent = string(body)
			return nil, nil
		}
		return base(ctx, input, limit, args...)
	}
	request := fixtureRequest()
	request.GitHubToken = "ghs_run_token"
	if result := c.Execute(t.Context(), request, t.TempDir()); result.State != runner.StateSucceeded {
		t.Fatalf("result = %+v", result)
	}
	if prepared == "" || strings.Contains(prepared, "ghs_run_token") {
		t.Fatalf("the init container got %s", prepared)
	}
	if sent != "ghs_run_token" {
		t.Fatalf("the agent container got %q", sent)
	}
}

func TestTheSandboxReadsTheTokenAndRemovesIt(t *testing.T) {
	exchange := t.TempDir()
	if err := ReceiveToken(strings.NewReader("first"), exchange); err != nil {
		t.Fatal(err)
	}
	if err := ReceiveToken(strings.NewReader("ghs_run_token\n"), exchange); err != nil {
		t.Fatal(err)
	}
	token, err := readToken(t.Context(), exchange)
	if err != nil || token != "ghs_run_token" {
		t.Fatalf("token = %q, err = %v", token, err)
	}
	if entries, _ := os.ReadDir(exchange); len(entries) != 0 {
		t.Fatalf("left in the exchange volume: %v", entries)
	}
	if ReceiveToken(strings.NewReader(strings.Repeat("x", 5000)), exchange) == nil {
		t.Fatal("an oversized token was accepted")
	}
}

// A pod keeps the GitHub App token it started with, so a run that could
// outlast it is refused before a Job exists, not an hour in.
func TestARunLongerThanItsAppTokenStartsNothing(t *testing.T) {
	c := Connector{Config: configuration()}
	deleted := false
	fakeCluster(&c, &deleted, true, func(context.Context) error { return nil })
	base := c.run
	created := false
	c.run = func(ctx context.Context, input io.Reader, limit int, args ...string) ([]byte, error) {
		if args[0] == "create" {
			created = true
		}
		return base(ctx, input, limit, args...)
	}
	request := fixtureRequest()
	request.GitHubToken = "ghs_run_token"
	request.TimeoutMillis = (90 * time.Minute).Milliseconds()
	result := c.Execute(t.Context(), request, t.TempDir())
	if result.State != runner.StateFailed || !strings.Contains(result.Error, "run timeout of 1h30m0s") || !strings.Contains(result.Error, "1h0m0s") {
		t.Fatalf("result = %+v", result)
	}
	if created {
		t.Fatal("a Job was created")
	}
	// Without a run token the Secret's GH_TOKEN applies, and it has no such limit.
	request.GitHubToken = ""
	if result := c.Execute(t.Context(), request, t.TempDir()); result.State != runner.StateSucceeded {
		t.Fatalf("without a run token: result = %+v", result)
	}
}

func TestConnectorTailsEventsWhileJobRuns(t *testing.T) {
	line1 := "{\"sequence\":1,\"type\":\"step.started\",\"message\":\"name=build\"}\n"
	line2Part1 := "{\"sequence\":2,\"type\":\"process.output\""
	line2Part2 := ",\"stream\":\"stdout\",\"encoding\":\"base64\",\"data\":\"aGkK\"}\n"
	line3 := "{\"sequence\":3,\"type\":\"step.started\",\"message\":\"name=test\"}\n"
	line4 := "{\"sequence\":4,\"type\":\"run.completed\"}\n"

	dataDir := t.TempDir()
	localEvents := filepath.Join(dataDir, "runs", fixtureRun, "events.jsonl")
	remoteContent := line1 + line2Part1
	deleted := false
	waits := 0
	var seenLive1, seenLive2 string

	c := Connector{Config: configuration()}
	fakeCluster(&c, &deleted, true, func(context.Context) error {
		waits++
		switch waits {
		case 1:
			return errors.New("still running")
		case 2:
			body, _ := os.ReadFile(localEvents)
			seenLive1 = string(body)
			remoteContent += line2Part2 + line3
			return errors.New("still running")
		default:
			body, _ := os.ReadFile(localEvents)
			seenLive2 = string(body)
			remoteContent += line4
			return nil
		}
	})
	base := c.run
	var tailOffsets []string
	c.run = func(ctx context.Context, input io.Reader, limit int, args ...string) ([]byte, error) {
		line := strings.Join(args, " ")
		if strings.Contains(line, "-- tail -c +") {
			offsetArg := args[len(args)-2]
			tailOffsets = append(tailOffsets, offsetArg)
			var start int
			if _, err := fmt.Sscanf(offsetArg, "+%d", &start); err != nil || start < 1 {
				return nil, fmt.Errorf("bad offset %q", offsetArg)
			}
			if start-1 >= len(remoteContent) {
				return nil, nil
			}
			out := []byte(remoteContent[start-1:])
			if len(out) > limit {
				return nil, errOutputLimit
			}
			return out, nil
		}
		return base(ctx, input, limit, args...)
	}

	result := c.Execute(t.Context(), fixtureRequest(), dataDir)
	if result.State != runner.StateSucceeded || !deleted {
		t.Fatalf("result = %+v, deleted = %v", result, deleted)
	}
	if seenLive1 != line1 {
		t.Fatalf("live events after poll 1 = %q, want %q", seenLive1, line1)
	}
	wantLive2 := line1 + line2Part1 + line2Part2 + line3
	if seenLive2 != wantLive2 {
		t.Fatalf("live events after poll 2 = %q, want %q", seenLive2, wantLive2)
	}
	finalBody, err := os.ReadFile(localEvents)
	if err != nil {
		t.Fatal(err)
	}
	wantFinal := wantLive2 + line4
	if string(finalBody) != wantFinal {
		t.Fatalf("final events = %q, want %q", string(finalBody), wantFinal)
	}
	wantOffsets := []string{
		"+1",
		fmt.Sprintf("+%d", len(line1)+1),
		fmt.Sprintf("+%d", len(wantLive2)+1),
	}
	if strings.Join(tailOffsets, ",") != strings.Join(wantOffsets, ",") {
		t.Fatalf("tail offsets = %v, want %v", tailOffsets, wantOffsets)
	}
}

func TestEventTailerIgnoresTransientErrorsAndRespectsMaxLog(t *testing.T) {
	line1 := "{\"sequence\":1,\"type\":\"step.started\",\"message\":\"name=first\"}\n"
	line2 := "{\"sequence\":2,\"type\":\"step.started\",\"message\":\"name=second\"}\n"
	dataDir := t.TempDir()
	localEvents := filepath.Join(dataDir, "runs", fixtureRun, "events.jsonl")
	remoteContent := ""
	deleted := false
	waits := 0
	tailCalls := 0

	c := Connector{Config: configuration()}
	fakeCluster(&c, &deleted, true, func(context.Context) error {
		waits++
		switch waits {
		case 1:
			// events.jsonl does not exist yet
			return errors.New("still running")
		case 2:
			remoteContent = line1
			return errors.New("still running")
		case 3:
			// transient exec error on tail
			return errors.New("still running")
		default:
			remoteContent = line1 + line2
			return nil
		}
	})
	base := c.run
	c.run = func(ctx context.Context, input io.Reader, limit int, args ...string) ([]byte, error) {
		line := strings.Join(args, " ")
		if strings.Contains(line, "-- tail -c +") {
			tailCalls++
			if tailCalls == 1 {
				return nil, errors.New("tail: cannot open: No such file or directory")
			}
			if tailCalls == 3 {
				return nil, &commandFailure{cause: errors.New("connection reset"), hint: "retry"}
			}
			var start int
			_, _ = fmt.Sscanf(args[len(args)-2], "+%d", &start)
			if start-1 >= len(remoteContent) {
				return nil, nil
			}
			return []byte(remoteContent[start-1:]), nil
		}
		return base(ctx, input, limit, args...)
	}

	result := c.Execute(t.Context(), fixtureRequest(), dataDir)
	if result.State != runner.StateSucceeded {
		t.Fatalf("result = %+v", result)
	}
	body, err := os.ReadFile(localEvents)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != line1+line2 {
		t.Fatalf("events = %q, want %q", string(body), line1+line2)
	}

	// Verify the cumulative byte limit stops reading once reached.
	calls := 0
	limited := Connector{Config: configuration(), run: func(_ context.Context, _ io.Reader, limit int, _ ...string) ([]byte, error) {
		calls++
		if limit < len(line1) {
			return nil, errOutputLimit
		}
		return []byte(line1), nil
	}}
	tailer := limited.newEventTailer("test-pod", fixtureRun, t.TempDir())
	tailer.limit = int64(len(line1))
	tailer.sync(t.Context())
	tailer.sync(t.Context())
	if calls != 1 {
		t.Fatalf("tailer called kubectl %d times after reaching limit, want 1", calls)
	}
}

func TestEventTailerStopsWhenRemoteExceedsLimit(t *testing.T) {
	line1 := "{\"sequence\":1,\"type\":\"step.started\",\"message\":\"name=first\"}\n"
	line2 := "{\"sequence\":2,\"type\":\"step.started\",\"message\":\"name=second\"}\n"

	t.Run("incremental overflow stops polling", func(t *testing.T) {
		dataDir := t.TempDir()
		localEvents := filepath.Join(dataDir, "runs", fixtureRun, "events.jsonl")
		remoteContent := line1
		calls := 0
		c := Connector{Config: configuration(), run: func(_ context.Context, _ io.Reader, limit int, args ...string) ([]byte, error) {
			calls++
			var start int
			if _, err := fmt.Sscanf(args[len(args)-2], "+%d", &start); err != nil || start < 1 {
				return nil, fmt.Errorf("bad offset %q", args[len(args)-2])
			}
			if start-1 >= len(remoteContent) {
				return nil, nil
			}
			out := []byte(remoteContent[start-1:])
			if len(out) > limit {
				return nil, errOutputLimit
			}
			return out, nil
		}}

		tailer := c.newEventTailer("test-pod", fixtureRun, dataDir)
		// Allow line1, then overflow remaining bytes when line2 arrives.
		tailer.limit = int64(len(line1) + len(line2)/2)

		tailer.sync(t.Context())
		remoteContent += line2
		tailer.sync(t.Context())
		tailer.sync(t.Context())

		if calls != 2 {
			t.Fatalf("tailer called kubectl %d times, want 2", calls)
		}
		if tailer.offset != tailer.limit {
			t.Fatalf("offset = %d, want %d", tailer.offset, tailer.limit)
		}
		body, err := os.ReadFile(localEvents)
		if err != nil {
			t.Fatal(err)
		}
		if string(body) != line1 {
			t.Fatalf("events = %q, want %q", string(body), line1)
		}
	})

	t.Run("command reports output limit even on nonzero exit or sigpipe", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			script string
		}{
			{
				name:   "nonzero",
				script: "#!/bin/sh\nprintf 'x\\n' >> \"$CALL_LOG\"\nprintf '%s' '{\"sequence\":1,\"type\":\"step.started\"}\n'\nexit 1\n",
			},
			{
				name:   "sigpipe",
				script: "#!/bin/sh\nprintf 'x\\n' >> \"$CALL_LOG\"\ndd if=/dev/zero bs=4096 count=64 2>/dev/null\n",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				bin := t.TempDir()
				callLog := filepath.Join(bin, "calls.log")
				if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(tc.script), 0o700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
				t.Setenv("CALL_LOG", callLog)

				c := Connector{Config: configuration()}
				_, err := c.command(t.Context(), nil, 16, "exec", "test-pod", "-c", "agent", "--", "tail", "-c", "+1", "/exchange/runtime/runs/x/events.jsonl")
				if !errors.Is(err, errOutputLimit) {
					t.Fatalf("command error = %v, want errOutputLimit", err)
				}

				// Reset call log and verify eventTailer stops after one overflow.
				if err := os.WriteFile(callLog, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				tailer := c.newEventTailer("test-pod", fixtureRun, t.TempDir())
				tailer.limit = 16
				tailer.sync(t.Context())
				tailer.sync(t.Context())

				raw, err := os.ReadFile(callLog)
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.Count(string(raw), "\n"); got != 1 {
					t.Fatalf("kubectl invoked %d times, want 1", got)
				}
			})
		}
	})
}

func TestExecutePassesGateStepAndReturnsWaitingResultUnchanged(t *testing.T) {
	wantGate := &runner.Gate{
		Message:       "Promote to production?",
		TimeoutMillis: (24 * time.Hour).Milliseconds(),
		Details:       "smoke.md",
	}
	wantCP := &protocol.Checkpoint{
		FailedStep:   "approve-prod",
		HeadSHA:      "1111111111111111111111111111111111111111",
		BaseRef:      "origin/HEAD",
		BaseSHA:      "0000000000000000000000000000000000000000",
		Patch:        []byte("patch-bytes"),
		Worktree:     []byte("worktree-bytes"),
		ControlFiles: map[string]string{"smoke.md": "all smoke tests passed\n"},
	}
	wantResult := runner.RunResult{
		State:       runner.StateWaiting,
		GateStep:    "approve-prod",
		GateDetails: "all smoke tests passed",
		Checkpoint:  wantCP,
		Triggers: []protocol.TriggerRequest{
			{Step: "notify", Preset: "audit", Vars: map[string]string{"env": "staging"}},
		},
		Stages: []protocol.StageResult{
			{Name: "staging", Kind: "step", State: string(runner.StateSucceeded)},
			{Name: "notify", Kind: "trigger", State: string(runner.StateSucceeded)},
			{Name: "approve-prod", Kind: "gate", State: protocol.StageWaiting},
			{Name: "prod", Kind: "step", State: protocol.StageSkipped},
		},
	}

	c := Connector{Config: configuration()}
	deleted := false
	fakeCluster(&c, &deleted, true, func(context.Context) error { return nil })
	base := c.run
	var gotRequest runner.RunRequest
	c.run = func(ctx context.Context, input io.Reader, limit int, args ...string) ([]byte, error) {
		line := strings.Join(args, " ")
		switch {
		case strings.Contains(line, "sandbox receive"):
			body, err := io.ReadAll(input)
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(body, &gotRequest); err != nil {
				return nil, err
			}
			return nil, nil
		case strings.Contains(line, "cat /exchange/result.json"):
			return json.Marshal(wantResult)
		default:
			return base(ctx, input, limit, args...)
		}
	}

	req := fixtureRequest()
	req.ParentTicketID = "t_parent_kube"
	req.Steps = []runner.Step{
		{Name: "staging", Run: "deploy.sh staging"},
		{Name: "notify", Trigger: &runner.Trigger{Preset: "audit", Vars: map[string]string{"env": "staging"}}},
		{Name: "approve-prod", Gate: wantGate},
		{Name: "prod", Run: "deploy.sh prod"},
	}

	result := c.Execute(t.Context(), req, t.TempDir())
	if !deleted {
		t.Fatal("expected Kubernetes Job to be deleted")
	}
	if gotRequest.ParentTicketID != "t_parent_kube" {
		t.Fatalf("sandbox received ParentTicketID = %q, want t_parent_kube", gotRequest.ParentTicketID)
	}
	if len(gotRequest.Steps) != 4 || gotRequest.Steps[1].Trigger == nil || gotRequest.Steps[1].Trigger.Preset != "audit" || gotRequest.Steps[1].Trigger.Vars["env"] != "staging" {
		t.Fatalf("sandbox received trigger step = %+v", gotRequest.Steps)
	}
	if gotRequest.Steps[2].Gate == nil || *gotRequest.Steps[2].Gate != *wantGate {
		t.Fatalf("sandbox received steps = %+v, want gate %+v", gotRequest.Steps, wantGate)
	}
	if result.State != runner.StateWaiting || result.GateStep != "approve-prod" || result.GateDetails != "all smoke tests passed" {
		t.Fatalf("result = %+v", result)
	}
	if len(result.Triggers) != 1 || result.Triggers[0].Step != "notify" || result.Triggers[0].Preset != "audit" || result.Triggers[0].Vars["env"] != "staging" {
		t.Fatalf("result.Triggers = %+v", result.Triggers)
	}
	if result.Checkpoint == nil || result.Checkpoint.BaseSHA != wantCP.BaseSHA || result.Checkpoint.ControlFiles["smoke.md"] != "all smoke tests passed\n" {
		t.Fatalf("result.Checkpoint = %+v", result.Checkpoint)
	}
}

func TestPrepareLogBoundsContextAfterCancel(t *testing.T) {
	var hasDeadline bool
	var ctxErr error
	c := Connector{
		Config: configuration(),
		run: func(ctx context.Context, input io.Reader, limit int, args ...string) ([]byte, error) {
			_, hasDeadline = ctx.Deadline()
			ctxErr = ctx.Err()
			return []byte("init failed\n"), nil
		},
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	got := c.prepareLog(cancelled, "pod-1")
	if got != ": init failed" {
		t.Fatalf("prepareLog = %q, want %q", got, ": init failed")
	}
	if ctxErr != nil {
		t.Fatalf("prepareLog passed already-cancelled context: %v", ctxErr)
	}
	if !hasDeadline {
		t.Fatal("prepareLog passed unbounded context without deadline")
	}
}

func TestServeProxyReturnsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeProxy(ctx, "127.0.0.1:0", []string{"github.com"})
	}()
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("ServeProxy error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ServeProxy did not exit after context cancellation")
	}
}

func TestRuntimeClassNameConfiguresPreflightAndPodSpecs(t *testing.T) {
	strPtr := func(s string) *string { return &s }
	egressPodSpec := func(objects []map[string]any) map[string]any {
		for _, obj := range objects {
			if obj["kind"] == "Deployment" {
				return obj["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
			}
		}
		t.Fatal("machinist-egress Deployment not found")
		return nil
	}

	for _, tc := range []struct {
		name string
		rc   *string
		want string
	}{
		{"nil defaults to gvisor", nil, "gvisor"},
		{"explicit gvisor", strPtr("gvisor"), "gvisor"},
		{"empty string selects runc", strPtr(""), ""},
		{"custom runtime class", strPtr("kata"), "kata"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := configuration()
			cfg.RuntimeClassName = tc.rc
			c := Connector{Config: cfg}
			deleted := false
			fakeCluster(&c, &deleted, true, func(context.Context) error { return nil })
			base := c.run
			var sawRuntimeClass string
			var checkedPolicies, checkedSecret, checkedEgress bool
			c.run = func(ctx context.Context, input io.Reader, limit int, args ...string) ([]byte, error) {
				line := strings.Join(args, " ")
				switch {
				case strings.HasPrefix(line, "get runtimeclass "):
					sawRuntimeClass = args[2]
					if tc.want == "" {
						return nil, fmt.Errorf("unexpected runtimeclass check: %s", line)
					}
					if args[2] != tc.want {
						return nil, fmt.Errorf("checked runtimeclass %q, want %q", args[2], tc.want)
					}
				case strings.HasPrefix(line, "get networkpolicy "):
					checkedPolicies = true
				case strings.HasPrefix(line, "get secret "):
					checkedSecret = true
				case strings.HasPrefix(line, "get deployment "):
					checkedEgress = true
				}
				return base(ctx, input, limit, args...)
			}

			result := c.Execute(t.Context(), fixtureRequest(), t.TempDir())
			if result.State != runner.StateSucceeded {
				t.Fatalf("Execute() = %+v", result)
			}
			if sawRuntimeClass != tc.want {
				t.Fatalf("Execute() checked runtimeclass %q, want %q", sawRuntimeClass, tc.want)
			}
			if !checkedPolicies || !checkedSecret || !checkedEgress {
				t.Fatalf("Execute() skipped non-runtimeclass checks: policies=%v secret=%v egress=%v", checkedPolicies, checkedSecret, checkedEgress)
			}

			jobPod := c.manifest("job-1", 300)["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
			gotJobRC, hasJobRC := jobPod["runtimeClassName"]
			if (tc.want == "") == hasJobRC || (tc.want != "" && gotJobRC != tc.want) {
				t.Fatalf("job runtimeClassName = (%v, %v), want %q", gotJobRC, hasJobRC, tc.want)
			}

			sawRuntimeClass = ""
			c.run = func(ctx context.Context, input io.Reader, limit int, args ...string) ([]byte, error) {
				if len(args) >= 3 && args[0] == "get" && args[1] == "runtimeclass" {
					sawRuntimeClass = args[2]
					if tc.want == "" {
						return nil, fmt.Errorf("unexpected install runtimeclass check: %s", strings.Join(args, " "))
					}
					return []byte(`{}`), nil
				}
				if args[0] == "apply" {
					return []byte("applied"), nil
				}
				return nil, fmt.Errorf("unexpected install command: %s", strings.Join(args, " "))
			}
			if err := c.Install(t.Context()); err != nil {
				t.Fatalf("Install() error = %v", err)
			}
			if sawRuntimeClass != tc.want {
				t.Fatalf("Install() checked runtimeclass %q, want %q", sawRuntimeClass, tc.want)
			}
			proxyPod := egressPodSpec(c.InstallObjects())
			gotProxyRC, hasProxyRC := proxyPod["runtimeClassName"]
			if (tc.want == "") == hasProxyRC || (tc.want != "" && gotProxyRC != tc.want) {
				t.Fatalf("proxy runtimeClassName = (%v, %v), want %q", gotProxyRC, hasProxyRC, tc.want)
			}
		})
	}
}

func TestJobPropagatesConfiguredResourcesAndWorkspaceSizeLimit(t *testing.T) {
	check := func(t *testing.T, cfg config.Kubernetes, wantReq, wantLim map[string]string, wantSourceSize string) {
		t.Helper()
		pod := (Connector{Config: cfg}).manifest("job-1", 300)["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
		for _, container := range []map[string]any{
			pod["initContainers"].([]any)[0].(map[string]any),
			pod["containers"].([]any)[0].(map[string]any),
		} {
			res := container["resources"].(map[string]any)
			if !maps.Equal(res["requests"].(map[string]string), wantReq) {
				t.Fatalf("%s requests = %v, want %v", container["name"], res["requests"], wantReq)
			}
			if !maps.Equal(res["limits"].(map[string]string), wantLim) {
				t.Fatalf("%s limits = %v, want %v", container["name"], res["limits"], wantLim)
			}
		}
		for _, raw := range pod["volumes"].([]any) {
			vol := raw.(map[string]any)
			wantSize := "2Gi"
			if vol["name"] == "source" {
				wantSize = wantSourceSize
			}
			if got := vol["emptyDir"].(map[string]string)["sizeLimit"]; got != wantSize {
				t.Fatalf("volume %s sizeLimit = %q, want %q", vol["name"], got, wantSize)
			}
		}
	}

	check(t, configuration(),
		map[string]string{"cpu": "1", "memory": "4Gi", "ephemeral-storage": "8Gi"},
		map[string]string{"cpu": "2", "memory": "4Gi", "ephemeral-storage": "8Gi"},
		"2Gi",
	)

	custom := configuration()
	custom.Resources = &config.KubernetesResources{
		Requests: config.KubernetesResourceList{CPU: "500m", Memory: "1Gi"},
		Limits:   config.KubernetesResourceList{CPU: "2", Memory: "4Gi", EphemeralStorage: "12Gi"},
	}
	custom.WorkspaceSizeLimit = "10Gi"
	check(t, custom,
		map[string]string{"cpu": "500m", "memory": "1Gi", "ephemeral-storage": "8Gi"},
		map[string]string{"cpu": "2", "memory": "4Gi", "ephemeral-storage": "12Gi"},
		"10Gi",
	)
}
