package agentrunner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
)

const fixtureRun = "run_0123456789abcdef01234567"

type fakeControlPlane struct {
	mu          sync.Mutex
	queue       []string
	polls       atomic.Int64
	poll        protocol.PollRequest
	token       string
	heartbeat   func() (int, protocol.HeartbeatResponse)
	completeErr atomic.Int64
	completions map[string]protocol.Completion
	done        chan string
	// githubToken, when set, goes with each run, as from a GitHub App.
	githubToken string
}

func newFakeControlPlane(queue ...string) *fakeControlPlane {
	return &fakeControlPlane{queue: queue, completions: map[string]protocol.Completion{}, done: make(chan string, 16), heartbeat: func() (int, protocol.HeartbeatResponse) { return http.StatusOK, protocol.HeartbeatResponse{} }}
}

func (f *fakeControlPlane) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.token = r.Header.Get("Authorization")
	f.mu.Unlock()
	switch {
	case strings.HasSuffix(r.URL.Path, "/runners/poll"):
		f.polls.Add(1)
		var request protocol.PollRequest
		_ = json.NewDecoder(r.Body).Decode(&request)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.poll = request
		if len(f.queue) == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		id := f.queue[0]
		f.queue = f.queue[1:]
		_ = json.NewEncoder(w).Encode(runner.RunRequest{RunID: id, Preset: "default", GitHubToken: f.githubToken})
	case strings.HasSuffix(r.URL.Path, "/github-token"):
		_ = json.NewEncoder(w).Encode(protocol.GitHubToken{Token: "fresh-for-" + strings.Split(r.URL.Path, "/")[4]})
	case strings.HasSuffix(r.URL.Path, "/heartbeat"):
		status, body := f.heartbeat()
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	case strings.HasSuffix(r.URL.Path, "/events"):
		_ = json.NewEncoder(w).Encode(protocol.RunEventPage{})
	case strings.HasSuffix(r.URL.Path, "/complete"):
		if f.completeErr.Add(-1) >= 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var completion protocol.Completion
		_ = json.NewDecoder(r.Body).Decode(&completion)
		id := strings.Split(r.URL.Path, "/")[4]
		f.mu.Lock()
		f.completions[id] = completion
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		f.done <- id
	}
}

func (f *fakeControlPlane) completion(id string) protocol.Completion {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.completions[id]
}

type executorFunc func(context.Context, runner.RunRequest) runner.RunResult

func (e executorFunc) Execute(ctx context.Context, request runner.RunRequest) runner.RunResult {
	return e(ctx, request)
}

func startDaemon(t *testing.T, plane *fakeControlPlane, slots int, executor Executor) (*Daemon, context.CancelFunc) {
	t.Helper()
	server := httptest.NewServer(plane)
	t.Cleanup(server.Close)
	daemon := &Daemon{
		config:            config.Runner{DataDirectory: t.TempDir(), Slots: slots},
		client:            NewClient(server.URL, "runner-token"),
		executor:          executor,
		log:               io.Discard,
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: 5 * time.Millisecond,
		eventInterval:     5 * time.Millisecond,
		retryInterval:     5 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(10 * time.Second):
			t.Error("daemon did not stop")
		}
	})
	return daemon, cancel
}

func waitDone(t *testing.T, plane *fakeControlPlane) string {
	t.Helper()
	select {
	case id := <-plane.done:
		return id
	case <-time.After(10 * time.Second):
		t.Fatal("run did not complete")
		return ""
	}
}

func TestDaemonRunsAndReportsResult(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	daemon, _ := startDaemon(t, plane, 1, executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
		return runner.RunResult{State: runner.StateSucceeded, Report: &protocol.Report{Outcome: "no_change", Summary: "Done"}}
	}))
	waitDone(t, plane)
	completion := plane.completion(fixtureRun)
	if completion.State != "succeeded" || completion.Report.Summary != "Done" {
		t.Fatalf("completion = %+v", completion)
	}
	plane.mu.Lock()
	token, poll := plane.token, plane.poll
	plane.mu.Unlock()
	if token != "Bearer runner-token" || strings.Join(poll.Harnesses, ",") != protocol.StepsHarness || poll.Kind != "local" || poll.Slots != 1 {
		t.Fatalf("token = %q, poll = %+v", token, poll)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(daemon.runDirectory(fixtureRun)); os.IsNotExist(err) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("run directory was not removed")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestDaemonStopsAgentWhenControlPlaneSays(t *testing.T) {
	for name, heartbeat := range map[string]func() (int, protocol.HeartbeatResponse){
		"cancel": func() (int, protocol.HeartbeatResponse) {
			return http.StatusOK, protocol.HeartbeatResponse{Cancel: true}
		},
		"conflict": func() (int, protocol.HeartbeatResponse) { return http.StatusConflict, protocol.HeartbeatResponse{} },
		"unknown":  func() (int, protocol.HeartbeatResponse) { return http.StatusNotFound, protocol.HeartbeatResponse{} },
	} {
		t.Run(name, func(t *testing.T) {
			plane := newFakeControlPlane(fixtureRun)
			plane.heartbeat = heartbeat
			startDaemon(t, plane, 1, executorFunc(func(ctx context.Context, _ runner.RunRequest) runner.RunResult {
				select {
				case <-ctx.Done():
					return runner.RunResult{State: runner.StateCancelled}
				case <-time.After(10 * time.Second):
					return runner.RunResult{State: runner.StateSucceeded}
				}
			}))
			waitDone(t, plane)
			if got := plane.completion(fixtureRun).State; got != "cancelled" {
				t.Fatalf("state = %s", got)
			}
		})
	}
}

type heartbeatTransport func(*http.Request) (*http.Response, error)

func (f heartbeatTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestKeepLeaseFencesOnlyAfterUninterruptedLoss(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		recoverAfter int
		wantStop     bool
	}{
		{"unavailable", 503, -1, true},
		{"unauthorized", 401, -1, true},
		{"network", -1, -1, true},
		{"in flight at deadline", 0, -1, true},
		{"healthy", 200, 0, false},
		{"recovered", 503, 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				client := NewClient("http://control.test", "runner")
				var beats atomic.Int32
				client.http.Transport = heartbeatTransport(func(r *http.Request) (*http.Response, error) {
					n := int(beats.Add(1))
					status := tc.status
					if tc.recoverAfter >= 0 && n > tc.recoverAfter {
						status = 200
					}
					switch status {
					case -1:
						return nil, io.ErrUnexpectedEOF
					case 0:
						<-r.Context().Done()
						return nil, r.Context().Err()
					}
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("{}"))}, nil
				})
				var log lockedBuffer
				d := &Daemon{client: client, log: &log, heartbeatInterval: 10 * time.Millisecond,
					leaseDuration: 50 * time.Millisecond, leaseSafetyMargin: 5 * time.Millisecond}
				run, stop := context.WithCancel(ctx)
				defer stop()
				go d.keepLease(ctx, fixtureRun, stop)
				time.Sleep(44 * time.Millisecond)
				synctest.Wait()
				if run.Err() != nil || beats.Load() == 0 {
					t.Fatalf("premature cancellation or missing heartbeat: %v, %d", run.Err(), beats.Load())
				}
				time.Sleep(time.Millisecond)
				synctest.Wait()
				if tc.wantStop {
					if run.Err() == nil || !strings.Contains(log.String(), "stopping run "+fixtureRun) {
						t.Fatalf("run still active or missing log at deadline: %v, %s", run.Err(), log.String())
					}
					return
				}
				time.Sleep(150 * time.Millisecond)
				synctest.Wait()
				if run.Err() != nil || beats.Load() < 19 {
					t.Fatalf("healthy run stopped: %v after %d heartbeats", run.Err(), beats.Load())
				}
			})
		})
	}
}

func TestKeepLeaseCountsFromStartOfLastSuccessfulHeartbeat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		client := NewClient("http://control.test", "runner")
		first := true
		client.http.Transport = heartbeatTransport(func(r *http.Request) (*http.Response, error) {
			if first {
				first = false
				time.Sleep(8 * time.Millisecond)
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, nil
			}
			<-r.Context().Done()
			// Simulate a transport that takes time to unwind after cancellation.
			time.Sleep(10 * time.Millisecond)
			return nil, r.Context().Err()
		})
		d := &Daemon{client: client, log: io.Discard, heartbeatInterval: 10 * time.Millisecond,
			leaseDuration: 50 * time.Millisecond, leaseSafetyMargin: 5 * time.Millisecond}
		run, stop := context.WithCancel(ctx)
		defer stop()
		done := make(chan struct{})
		go func() {
			defer close(done)
			d.keepLease(ctx, fixtureRun, stop)
		}()
		// Sent at 10 ms, acknowledged at 18 ms. Stop at 10 + 45, not 18 + 45.
		time.Sleep(54 * time.Millisecond)
		synctest.Wait()
		if run.Err() != nil {
			t.Fatal("first heartbeat did not renew the lease")
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if run.Err() == nil {
			t.Error("response latency extended the lease")
		}
		<-done
	})
}

func TestDaemonKeepsWorkingWhenControlPlaneIsUnreachable(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	beats := atomic.Int64{}
	plane.heartbeat = func() (int, protocol.HeartbeatResponse) {
		beats.Add(1)
		return http.StatusServiceUnavailable, protocol.HeartbeatResponse{}
	}
	stopped := atomic.Bool{}
	startDaemon(t, plane, 1, executorFunc(func(ctx context.Context, _ runner.RunRequest) runner.RunResult {
		for beats.Load() < 3 {
			if ctx.Err() != nil {
				stopped.Store(true)
				return runner.RunResult{State: runner.StateCancelled}
			}
			time.Sleep(time.Millisecond)
		}
		return runner.RunResult{State: runner.StateSucceeded}
	}))
	waitDone(t, plane)
	if stopped.Load() || plane.completion(fixtureRun).State != "succeeded" {
		t.Fatalf("stopped = %v, state = %s", stopped.Load(), plane.completion(fixtureRun).State)
	}
}

func TestDaemonRetriesCompletion(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	plane.completeErr.Store(3)
	startDaemon(t, plane, 1, executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
		return runner.RunResult{State: runner.StateFailed, Error: "exit 1"}
	}))
	waitDone(t, plane)
	if got := plane.completion(fixtureRun); got.State != "failed" || got.Error != "exit 1" {
		t.Fatalf("completion = %+v", got)
	}
}

func TestDaemonRunsUpToItsSlots(t *testing.T) {
	second := "run_0123456789abcdef01234568"
	plane := newFakeControlPlane(fixtureRun, second)
	release := make(chan struct{})
	running := atomic.Int64{}
	startDaemon(t, plane, 2, executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
		running.Add(1)
		<-release
		return runner.RunResult{State: runner.StateSucceeded}
	}))
	deadline := time.Now().Add(5 * time.Second)
	for running.Load() != 2 {
		if time.Now().After(deadline) {
			t.Fatalf("running = %d", running.Load())
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	waitDone(t, plane)
	waitDone(t, plane)
}

func TestFullDaemonDoesNotPoll(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	release := make(chan struct{})
	started := make(chan struct{})
	startDaemon(t, plane, 1, executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
		close(started)
		<-release
		return runner.RunResult{State: runner.StateSucceeded}
	}))
	<-started
	before := plane.polls.Load()
	time.Sleep(50 * time.Millisecond)
	if after := plane.polls.Load(); after != before {
		t.Fatalf("polled while full: %d then %d", before, after)
	}
	close(release)
	waitDone(t, plane)
}

func TestStoppingDaemonStillReportsTheRun(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	started := make(chan struct{})
	_, cancel := startDaemon(t, plane, 1, executorFunc(func(ctx context.Context, _ runner.RunRequest) runner.RunResult {
		close(started)
		<-ctx.Done()
		return runner.RunResult{State: runner.StateCancelled}
	}))
	<-started
	cancel()
	waitDone(t, plane)
	if got := plane.completion(fixtureRun).State; got != "cancelled" {
		t.Fatalf("state = %s", got)
	}
}

// A run that came with a GitHub token can ask the control plane for a new one.
func TestDaemonLetsARunRefreshItsGitHubToken(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	plane.githubToken = "first"
	startDaemon(t, plane, 1, executorFunc(func(ctx context.Context, request runner.RunRequest) runner.RunResult {
		if request.RefreshToken == nil {
			return runner.RunResult{State: runner.StateFailed, Error: "no refresh"}
		}
		token, err := request.RefreshToken(ctx)
		if err != nil {
			return runner.RunResult{State: runner.StateFailed, Error: err.Error()}
		}
		return runner.RunResult{State: runner.StateSucceeded, Report: &protocol.Report{Outcome: "no_change", Summary: token}}
	}))
	waitDone(t, plane)
	if got := plane.completion(fixtureRun); got.Report == nil || got.Report.Summary != "fresh-for-"+fixtureRun {
		t.Fatalf("completion = %+v", got)
	}
}

func TestOnlyALocalRunnerProbesItsHarnesses(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("runner-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	local, err := NewDaemon(config.Runner{ControlPlane: "http://127.0.0.1:1", TokenFile: tokenFile}, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if _, probed := local.InstalledHarnesses(); !probed {
		t.Fatal("a local runner did not probe")
	}
	kube, err := NewDaemon(config.Runner{ControlPlane: "http://127.0.0.1:1", TokenFile: tokenFile, Kubernetes: &config.Kubernetes{}}, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if harnesses, probed := kube.InstalledHarnesses(); probed || harnesses != nil {
		t.Fatalf("a Kubernetes runner reported (%v, %v) from its own PATH", harnesses, probed)
	}
}

func TestDaemonInstalledHarnessesReflectsPath(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("runner-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	emptyBin := t.TempDir()
	t.Setenv("PATH", emptyBin)
	emptyDaemon, err := NewDaemon(config.Runner{ControlPlane: "http://127.0.0.1:1", TokenFile: tokenFile}, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	got, probed := emptyDaemon.InstalledHarnesses()
	if !probed || len(got) != 0 {
		t.Fatalf("empty PATH InstalledHarnesses = (%v, %v), want ([], true)", got, probed)
	}

	for _, name := range []string{"claude", "codex"} {
		if err := os.WriteFile(filepath.Join(emptyBin, name), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	populatedDaemon, err := NewDaemon(config.Runner{ControlPlane: "http://127.0.0.1:1", TokenFile: tokenFile}, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	got, probed = populatedDaemon.InstalledHarnesses()
	if !probed || strings.Join(got, ",") != "claude,codex" {
		t.Fatalf("populated PATH InstalledHarnesses = (%v, %v), want ([claude codex], true)", got, probed)
	}
}

// lockedBuffer is a log that slots can write to at once.
type lockedBuffer struct {
	mu     sync.Mutex
	buffer strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

func TestDaemonExplainsARejectedTokenOnceAndBacksOff(t *testing.T) {
	var polls atomic.Int64
	var accept atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		polls.Add(1)
		if accept.Load() {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.Error(w, `{"error":"invalid token"}`, http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)
	log := &lockedBuffer{}
	daemon := &Daemon{
		config:       config.Runner{DataDirectory: t.TempDir(), Slots: 2},
		client:       NewClient(server.URL, "runner-token"),
		log:          log,
		pollInterval: 5 * time.Millisecond,
		maxBackoff:   time.Hour,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	time.Sleep(400 * time.Millisecond)
	cancel()
	<-finished

	// Two slots polling every 5ms for 400ms would poll about 160 times.
	// Doubling from 5ms, each slot polls at most 8 times.
	if got := polls.Load(); got > 20 {
		t.Fatalf("polled %d times with a rejected token, want backoff", got)
	}
	want := "the control plane at " + server.URL + " rejected this runner's token"
	if got := strings.Count(log.String(), want); got != 1 {
		t.Fatalf("logged the rejection %d times, want once; log:\n%s", got, log.String())
	}
	if !strings.Contains(log.String(), "a different Machinist") || !strings.Contains(log.String(), "revoked") {
		t.Fatalf("log does not explain the likely causes:\n%s", log.String())
	}
	if strings.Contains(log.String(), "runner poll:") {
		t.Fatalf("logged each rejected poll:\n%s", log.String())
	}
}

func TestDaemonRecoversWhenItsTokenIsAcceptedAgain(t *testing.T) {
	var rejecting atomic.Bool
	rejecting.Store(true)
	var polls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		polls.Add(1)
		if rejecting.Load() {
			http.Error(w, "invalid token", http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	log := &lockedBuffer{}
	daemon := &Daemon{
		config:       config.Runner{DataDirectory: t.TempDir(), Slots: 1},
		client:       NewClient(server.URL, "runner-token"),
		log:          log,
		pollInterval: 5 * time.Millisecond,
		maxBackoff:   20 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	t.Cleanup(func() { cancel(); <-finished })

	waitFor(t, func() bool { return strings.Contains(log.String(), "rejected this runner's token") })
	rejecting.Store(false)
	waitFor(t, func() bool { return strings.Contains(log.String(), "accepted this runner's token") })
	// Back at the normal interval, polls come quickly again.
	before := polls.Load()
	waitFor(t, func() bool { return polls.Load() >= before+10 })
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestDaemonSendsConfiguredLabelsInPoll(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	server := httptest.NewServer(plane)
	t.Cleanup(server.Close)
	daemon := &Daemon{
		config: config.Runner{
			DataDirectory: t.TempDir(),
			Slots:         1,
			Labels:        []string{"gpu", "macos"},
		},
		client: NewClient(server.URL, "runner-token"),
		executor: executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
			return runner.RunResult{State: runner.StateSucceeded}
		}),
		log:               io.Discard,
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: 5 * time.Millisecond,
		eventInterval:     5 * time.Millisecond,
		retryInterval:     5 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	t.Cleanup(func() { cancel(); <-finished })

	waitDone(t, plane)
	plane.mu.Lock()
	labels := plane.poll.Labels
	plane.mu.Unlock()
	if got := strings.Join(labels, ","); got != "gpu,macos" {
		t.Fatalf("poll labels = %q, want gpu,macos", got)
	}
}

func TestDaemonReportsWaitingGateCompletion(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	server := httptest.NewServer(plane)
	t.Cleanup(server.Close)
	wantCP := &protocol.Checkpoint{
		FailedStep:   "approve-spec",
		HeadSHA:      "1111111111111111111111111111111111111111",
		BaseRef:      "origin/HEAD",
		BaseSHA:      "0000000000000000000000000000000000000000",
		ControlFiles: map[string]string{"spec.md": "# Spec\n"},
	}
	daemon := &Daemon{
		config: config.Runner{
			DataDirectory: t.TempDir(),
			Slots:         1,
		},
		client: NewClient(server.URL, "runner-token"),
		executor: executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
			return runner.RunResult{
				State:       runner.StateWaiting,
				GateStep:    "approve-spec",
				GateDetails: "# Spec",
				Checkpoint:  wantCP,
				Stages: []protocol.StageResult{
					{Name: "spec", Kind: "step", State: string(runner.StateSucceeded)},
					{Name: "approve-spec", Kind: "gate", State: protocol.StageWaiting},
					{Name: "implement", Kind: "step", State: protocol.StageSkipped},
				},
			}
		}),
		log:               io.Discard,
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: 5 * time.Millisecond,
		eventInterval:     5 * time.Millisecond,
		retryInterval:     5 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	t.Cleanup(func() { cancel(); <-finished })

	waitDone(t, plane)
	got := plane.completion(fixtureRun)
	if got.State != string(runner.StateWaiting) || got.GateStep != "approve-spec" || got.GateDetails != "# Spec" {
		t.Fatalf("completion = %+v", got)
	}
	if got.Checkpoint == nil || got.Checkpoint.BaseSHA != wantCP.BaseSHA || got.Checkpoint.ControlFiles["spec.md"] != "# Spec\n" {
		t.Fatalf("completion.Checkpoint = %+v", got.Checkpoint)
	}
}

func TestDaemonReportsTriggerRequestsOnCompletion(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	server := httptest.NewServer(plane)
	t.Cleanup(server.Close)
	wantTriggers := []protocol.TriggerRequest{
		{Step: "start-tests", Preset: "gpu-tests"},
		{Step: "start-deploy", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
	}
	daemon := &Daemon{
		config: config.Runner{
			DataDirectory: t.TempDir(),
			Slots:         1,
		},
		client: NewClient(server.URL, "runner-token"),
		executor: executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
			return runner.RunResult{
				State:    runner.StateSucceeded,
				Triggers: wantTriggers,
			}
		}),
		log:               io.Discard,
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: 5 * time.Millisecond,
		eventInterval:     5 * time.Millisecond,
		retryInterval:     5 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	t.Cleanup(func() { cancel(); <-finished })

	waitDone(t, plane)
	got := plane.completion(fixtureRun)
	if len(got.Triggers) != 2 || got.Triggers[0].Step != "start-tests" || got.Triggers[0].Preset != "gpu-tests" || got.Triggers[1].Step != "start-deploy" || got.Triggers[1].Preset != "deploy" || got.Triggers[1].Vars["environment"] != "staging" {
		t.Fatalf("completion.Triggers = %+v", got.Triggers)
	}
}

func TestDaemonDefaultsSeparateCompletionTimeoutFromDefaultTimeout(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("runner-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	daemon, err := NewDaemon(config.Runner{ControlPlane: "http://127.0.0.1:1", TokenFile: tokenFile}, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if daemon.client.timeout != 15*time.Second {
		t.Fatalf("client default timeout = %v, want 15s", daemon.client.timeout)
	}
	if daemon.client.http.Timeout != 0 {
		t.Fatalf("http.Client.Timeout = %v, want 0 so per-request timeouts govern /complete", daemon.client.http.Timeout)
	}
	if daemon.completeTimeout < 90*time.Second {
		t.Fatalf("completeTimeout = %v, want >= 90s", daemon.completeTimeout)
	}
	if daemon.retryTimeout <= 0 || daemon.retryMaxBackoff <= daemon.retryInterval {
		t.Fatalf("retry config = (interval=%v maxBackoff=%v timeout=%v)", daemon.retryInterval, daemon.retryMaxBackoff, daemon.retryTimeout)
	}
}

func TestDaemonSlowCompletionSucceedsPastDefaultClientTimeout(t *testing.T) {
	const slowResponse = 100 * time.Millisecond
	completed := make(chan protocol.Completion, 1)
	shutdown := make(chan struct{})
	var polls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/slow-default"):
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-time.After(slowResponse):
				w.WriteHeader(http.StatusNoContent)
			case <-r.Context().Done():
			case <-shutdown:
			}
		case strings.HasSuffix(r.URL.Path, "/runners/poll"):
			if polls.Add(1) == 1 {
				_ = json.NewEncoder(w).Encode(runner.RunRequest{RunID: fixtureRun, Preset: "default"})
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			_ = json.NewEncoder(w).Encode(protocol.HeartbeatResponse{})
		case strings.HasSuffix(r.URL.Path, "/complete"):
			select {
			case <-time.After(slowResponse):
				var completion protocol.Completion
				_ = json.NewDecoder(r.Body).Decode(&completion)
				w.WriteHeader(http.StatusNoContent)
				completed <- completion
			case <-r.Context().Done():
			case <-shutdown:
			}
		}
	}))
	t.Cleanup(func() {
		close(shutdown)
		server.Close()
	})

	client := NewClient(server.URL, "runner-token")
	client.timeout = 25 * time.Millisecond

	// Confirm normal client.Post enforces the shorter default timeout.
	if err := client.Post(t.Context(), "/slow-default", struct{}{}, nil); err == nil {
		t.Fatal("default client.Post succeeded past short timeout, want timeout error")
	}

	// Confirm /complete uses the dedicated completion timeout and succeeds.
	daemon := &Daemon{
		config: config.Runner{DataDirectory: t.TempDir(), Slots: 1},
		client: client,
		executor: executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
			return runner.RunResult{State: runner.StateSucceeded}
		}),
		log:               io.Discard,
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: 5 * time.Millisecond,
		eventInterval:     5 * time.Millisecond,
		retryInterval:     5 * time.Millisecond,
		completeTimeout:   500 * time.Millisecond,
		retryTimeout:      2 * time.Second,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	t.Cleanup(func() { cancel(); <-finished })

	select {
	case got := <-completed:
		if got.State != "succeeded" {
			t.Fatalf("completion state = %q, want succeeded", got.State)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("slow completion did not succeed")
	}
}

func TestDaemonGivesUpOnPersistentCompletion5xxStopsLeaseAndFreesSlot(t *testing.T) {
	secondRun := "run_0123456789abcdef01234568"
	var mu sync.Mutex
	queue := []string{fixtureRun, secondRun}
	var firstAttempts []time.Time
	heartbeats := map[string]int{}
	doneSecond := make(chan protocol.Completion, 1)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/runners/poll"):
			mu.Lock()
			if len(queue) == 0 {
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
				return
			}
			id := queue[0]
			queue = queue[1:]
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(runner.RunRequest{RunID: id, Preset: "default"})
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			id := strings.Split(r.URL.Path, "/")[4]
			mu.Lock()
			heartbeats[id]++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.HeartbeatResponse{})
		case strings.HasSuffix(r.URL.Path, "/complete"):
			id := strings.Split(r.URL.Path, "/")[4]
			if id == fixtureRun {
				mu.Lock()
				firstAttempts = append(firstAttempts, time.Now())
				mu.Unlock()
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			var completion protocol.Completion
			_ = json.NewDecoder(r.Body).Decode(&completion)
			w.WriteHeader(http.StatusNoContent)
			doneSecond <- completion
		}
	}))
	t.Cleanup(server.Close)

	log := &lockedBuffer{}
	daemon := &Daemon{
		config: config.Runner{DataDirectory: t.TempDir(), Slots: 1},
		client: NewClient(server.URL, "runner-token"),
		executor: executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
			return runner.RunResult{State: runner.StateSucceeded}
		}),
		log:               log,
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: 5 * time.Millisecond,
		eventInterval:     5 * time.Millisecond,
		retryInterval:     10 * time.Millisecond,
		retryMaxBackoff:   80 * time.Millisecond,
		retryTimeout:      180 * time.Millisecond,
		completeTimeout:   50 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	t.Cleanup(func() { cancel(); <-finished })

	// The single slot must abandon the persistently failing first run and
	// pick up and complete the second run.
	select {
	case got := <-doneSecond:
		if got.State != "succeeded" {
			t.Fatalf("second run state = %q, want succeeded", got.State)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runner slot remained wedged on persistent 503 completion")
	}

	// Heartbeats for the abandoned first run must have stopped completely.
	mu.Lock()
	beatsAfterRelease := heartbeats[fixtureRun]
	attempts := append([]time.Time(nil), firstAttempts...)
	mu.Unlock()
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	beatsLater := heartbeats[fixtureRun]
	mu.Unlock()
	if beatsLater != beatsAfterRelease {
		t.Fatalf("lease kept renewing after giving up: %d then %d heartbeats", beatsAfterRelease, beatsLater)
	}

	// Must have retried more than once with backoff (not a tight 10ms loop of ~18+ attempts).
	if len(attempts) < 2 || len(attempts) > 10 {
		t.Fatalf("attempts = %d, want between 2 and 10 with exponential backoff", len(attempts))
	}
	if !strings.Contains(log.String(), "machinist: report run "+fixtureRun) {
		t.Fatalf("expected failure log for %s, got:\n%s", fixtureRun, log.String())
	}
	if !strings.Contains(log.String(), "keeping run "+fixtureRun) {
		t.Fatalf("expected to retain abandoned run after failed completion: %s", log.String())
	}
}

func TestDaemonGivesUpOnPersistentCompletionTimeoutStopsLeaseAndFreesSlot(t *testing.T) {
	secondRun := "run_0123456789abcdef01234568"
	var mu sync.Mutex
	queue := []string{fixtureRun, secondRun}
	var firstAttempts atomic.Int64
	heartbeats := map[string]int{}
	doneSecond := make(chan protocol.Completion, 1)
	shutdown := make(chan struct{})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/runners/poll"):
			mu.Lock()
			if len(queue) == 0 {
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
				return
			}
			id := queue[0]
			queue = queue[1:]
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(runner.RunRequest{RunID: id, Preset: "default"})
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			id := strings.Split(r.URL.Path, "/")[4]
			mu.Lock()
			heartbeats[id]++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.HeartbeatResponse{})
		case strings.HasSuffix(r.URL.Path, "/complete"):
			id := strings.Split(r.URL.Path, "/")[4]
			if id == fixtureRun {
				_, _ = io.Copy(io.Discard, r.Body)
				firstAttempts.Add(1)
				select {
				case <-r.Context().Done():
				case <-shutdown:
				}
				return
			}
			var completion protocol.Completion
			_ = json.NewDecoder(r.Body).Decode(&completion)
			w.WriteHeader(http.StatusNoContent)
			doneSecond <- completion
		}
	}))
	t.Cleanup(func() {
		close(shutdown)
		server.Close()
	})

	daemon := &Daemon{
		config: config.Runner{DataDirectory: t.TempDir(), Slots: 1},
		client: NewClient(server.URL, "runner-token"),
		executor: executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
			return runner.RunResult{State: runner.StateSucceeded}
		}),
		log:               io.Discard,
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: 5 * time.Millisecond,
		eventInterval:     5 * time.Millisecond,
		retryInterval:     10 * time.Millisecond,
		retryMaxBackoff:   40 * time.Millisecond,
		retryTimeout:      160 * time.Millisecond,
		completeTimeout:   35 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	t.Cleanup(func() { cancel(); <-finished })

	select {
	case got := <-doneSecond:
		if got.State != "succeeded" {
			t.Fatalf("second run state = %q, want succeeded", got.State)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runner slot remained wedged on persistent completion timeouts")
	}

	mu.Lock()
	beatsAfterRelease := heartbeats[fixtureRun]
	mu.Unlock()
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	beatsLater := heartbeats[fixtureRun]
	mu.Unlock()
	if beatsLater != beatsAfterRelease {
		t.Fatalf("lease kept renewing after timeout budget exhausted: %d then %d heartbeats", beatsAfterRelease, beatsLater)
	}
	if got := firstAttempts.Load(); got < 2 {
		t.Fatalf("firstAttempts = %d, want >= 2 timed-out attempts before giving up", got)
	}
}

func TestRetryBoundsAndNonRetryableErrors(t *testing.T) {
	t.Run("stops at retryMaxAttempts", func(t *testing.T) {
		d := &Daemon{
			retryInterval:    time.Millisecond,
			retryMaxBackoff:  4 * time.Millisecond,
			retryMaxAttempts: 3,
		}
		attempts := 0
		err := d.retry(t.Context(), time.Second, time.Second, func(context.Context) error {
			attempts++
			return &ResponseError{Status: http.StatusServiceUnavailable}
		})
		if err == nil || attempts != 3 {
			t.Fatalf("attempts = %d, err = %v; want 3 attempts with error", attempts, err)
		}
	})

	t.Run("does not retry permanent 4xx", func(t *testing.T) {
		d := &Daemon{
			retryInterval:   time.Millisecond,
			retryMaxBackoff: 4 * time.Millisecond,
		}
		attempts := 0
		err := d.retry(t.Context(), time.Second, time.Second, func(context.Context) error {
			attempts++
			return &ResponseError{Status: http.StatusConflict}
		})
		if err == nil || attempts != 1 {
			t.Fatalf("attempts = %d, err = %v; want 1 attempt with error", attempts, err)
		}
	})

	t.Run("retries context.DeadlineExceeded until success", func(t *testing.T) {
		d := &Daemon{
			retryInterval:   time.Millisecond,
			retryMaxBackoff: 4 * time.Millisecond,
		}
		attempts := 0
		err := d.retry(t.Context(), time.Second, time.Second, func(context.Context) error {
			attempts++
			if attempts < 3 {
				return context.DeadlineExceeded
			}
			return nil
		})
		if err != nil || attempts != 3 {
			t.Fatalf("attempts = %d, err = %v; want 3 attempts with nil error", attempts, err)
		}
	})

	t.Run("jitteredBackoff stays within [backoff/2, backoff]", func(t *testing.T) {
		const base = 100 * time.Millisecond
		for range 100 {
			got := jitteredBackoff(base)
			if got < base/2 || got > base {
				t.Fatalf("jitteredBackoff(%v) = %v, out of [%v, %v]", base, got, base/2, base)
			}
		}
	})
}

func TestHandleKeepsFilesUntilCompletionAcknowledged(t *testing.T) {
	for _, status := range []int{204, 404, 409, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/complete") {
					t.Errorf("unexpected request %s", r.URL.Path)
				}
				w.WriteHeader(status)
			}))
			defer server.Close()
			var log lockedBuffer
			d := &Daemon{
				config: config.Runner{DataDirectory: t.TempDir()}, log: &log,
				client: NewClient(server.URL, "token"), retryMaxAttempts: 1,
				eventInterval: time.Hour, heartbeatInterval: time.Hour,
				executor: executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
					return runner.RunResult{State: runner.StateSucceeded}
				}),
			}
			dir := d.runDirectory(fixtureRun)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, file := range []string{"events.jsonl", "result.json"} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			d.handle(t.Context(), runner.RunRequest{RunID: fixtureRun})
			if status == 503 {
				for _, file := range []string{"events.jsonl", "result.json"} {
					if data, err := os.ReadFile(filepath.Join(dir, file)); err != nil || string(data) != "{}" {
						t.Errorf("lost %s after failed report: %v", file, err)
					}
				}
				if !strings.Contains(log.String(), "keeping run "+fixtureRun) {
					t.Errorf("missing warning: %s", log.String())
				}
			} else if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("run directory still present: %v", err)
			}
		})
	}
}

func TestStoppedRefreshCancelsBeforeNextStep(t *testing.T) {
	for _, status := range []int{401, 403, 404, 409} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var refreshes atomic.Int32
			plane := newFakeControlPlane()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/github-token") && refreshes.Add(1) == 2 {
					w.WriteHeader(status)
					return
				}
				plane.ServeHTTP(w, r)
			}))
			defer server.Close()
			cfg := config.Runner{DataDirectory: t.TempDir()}
			local, err := NewLocal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			d := &Daemon{config: cfg, client: NewClient(server.URL, "token"), executor: local,
				log: io.Discard, eventInterval: time.Hour, heartbeatInterval: time.Hour, retryMaxAttempts: 1}
			marker := filepath.Join(t.TempDir(), "published")
			d.handle(t.Context(), runner.RunRequest{
				RunID: fixtureRun, GitHubToken: "initial", TimeoutMillis: 60000,
				Steps: []runner.Step{{Name: "build", Run: "true"}, {Name: "publish", Run: "touch '" + marker + "'"}},
			})
			got := plane.completion(fixtureRun)
			if !strings.Contains(got.Error, "HTTP "+strconv.Itoa(status)) {
				t.Errorf("missing refresh status in %q", got.Error)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) || refreshes.Load() != 2 || got.State != "cancelled" || got.FailedStep != "publish" || len(got.Stages) != 2 || got.Stages[1].State != "cancelled" {
				t.Fatalf("marker err = %v, refreshes = %d, completion = %+v", err, refreshes.Load(), got)
			}
		})
	}
}
