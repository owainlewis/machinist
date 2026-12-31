package agentrunner

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/dockerrunner"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
)

func TestNewDockerValidatesConfigEnvAndRuntime(t *testing.T) {
	if _, err := NewDocker(t.Context(), config.Runner{}, io.Discard); err == nil || !strings.Contains(err.Error(), "docker") {
		t.Fatalf("error = %v", err)
	}
	if _, err := NewDocker(t.Context(), config.Runner{Docker: &config.Docker{}}, io.Discard); err == nil || !strings.Contains(err.Error(), "image") {
		t.Fatalf("error = %v", err)
	}

	installFakeDocker(t, `{"runc":{"path":"runc"}}`, "")
	t.Setenv("MACHINIST_DOCKER_MISSING_KEY", "")
	if _, err := NewDocker(t.Context(), config.Runner{
		Docker: &config.Docker{
			Image: "ghcr.io/owainlewis/machinist-runner:latest",
			Env:   []string{"MACHINIST_DOCKER_MISSING_KEY"},
		},
	}, io.Discard); err == nil || !strings.Contains(err.Error(), "MACHINIST_DOCKER_MISSING_KEY") {
		t.Fatalf("error = %v", err)
	}

	// Missing runsc runtime fails clearly.
	if _, err := NewDocker(t.Context(), config.Runner{
		Docker: &config.Docker{
			Image:   "ghcr.io/owainlewis/machinist-runner:latest",
			Runtime: "runsc",
		},
	}, io.Discard); err == nil || !strings.Contains(err.Error(), `"runsc" is not installed`) {
		t.Fatalf("error = %v", err)
	}

	// Installed runsc succeeds cleanly.
	installFakeDocker(t, `{"runc":{"path":"runc"},"runsc":{"path":"/usr/bin/runsc"}}`, "claude,codex")
	t.Setenv("MACHINIST_DOCKER_MISSING_KEY", "present")
	var log bytes.Buffer
	d, err := NewDocker(t.Context(), config.Runner{
		DataDirectory: t.TempDir(),
		Docker: &config.Docker{
			Image:   "ghcr.io/owainlewis/machinist-runner:latest",
			Runtime: "runsc",
			Env:     []string{"MACHINIST_DOCKER_MISSING_KEY"},
		},
	}, &log)
	if err != nil {
		t.Fatal(err)
	}
	harnesses, err := d.ProbeHarnesses(t.Context())
	if err != nil || strings.Join(harnesses, ",") != "claude,codex" {
		t.Fatalf("harnesses = %v, err = %v", harnesses, err)
	}
}

func TestDaemonReportsDockerKindAndHarnesses(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("runner-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	installFakeDocker(t, `{"runc":{"path":"runc"},"runsc":{"path":"/usr/bin/runsc"}}`, "claude,codex")

	// Probed harnesses from image.
	cfgProbed := config.Runner{
		ControlPlane:  "http://127.0.0.1:1",
		TokenFile:     tokenFile,
		DataDirectory: t.TempDir(),
		Slots:         2,
		Docker:        &config.Docker{Image: "ghcr.io/owainlewis/machinist-runner:latest", Runtime: "runsc"},
	}
	execProbed, err := NewDocker(t.Context(), cfgProbed, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	daemonProbed, err := NewDaemon(cfgProbed, execProbed, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfgProbed.Kind() != "docker (runsc)" || strings.Join(daemonProbed.installed, ",") != "claude,codex" {
		t.Fatalf("kind = %q, installed = %v", cfgProbed.Kind(), daemonProbed.installed)
	}

	// Explicitly configured harnesses skip probing.
	cfgExplicit := config.Runner{
		ControlPlane:  "http://127.0.0.1:1",
		TokenFile:     tokenFile,
		DataDirectory: t.TempDir(),
		Slots:         1,
		Docker:        &config.Docker{Image: "ghcr.io/owainlewis/machinist-runner:latest", Harnesses: []string{"pi"}},
	}
	daemonExplicit, err := NewDaemon(cfgExplicit, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfgExplicit.Kind() != "docker" || strings.Join(daemonExplicit.installed, ",") != "pi" {
		t.Fatalf("kind = %q, installed = %v", cfgExplicit.Kind(), daemonExplicit.installed)
	}
}

func TestDaemonStreamsLiveEventsDuringDockerRun(t *testing.T) {
	installFakeDocker(t, "", "claude")
	t.Setenv("GH_TOKEN", "fixture-github")

	dataDir := t.TempDir()
	gateDir := t.TempDir()
	gateFile := filepath.Join(gateDir, "release")

	var mu sync.Mutex
	var pollSeen protocol.PollRequest
	var eventCount int
	var liveEventsBeforeComplete int
	var completed bool
	liveReady := make(chan struct{}, 1)
	done := make(chan protocol.Completion, 1)
	queued := true

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/runners/poll"):
			var req protocol.PollRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			pollSeen = req
			give := queued
			queued = false
			mu.Unlock()
			if !give {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			_ = json.NewEncoder(w).Encode(runner.RunRequest{
				RunID:         fixtureRun,
				TicketID:      "t_1",
				Preset:        "default",
				Repository:    "owner/repo",
				Branch:        "machinist/t_1",
				Prompt:        "stream test",
				Steps:         []runner.Step{{Name: "live-step", Run: "echo '▸ Streaming live'; while [ ! -f " + gateFile + " ]; do sleep 0.02; done"}},
				TimeoutMillis: time.Minute.Milliseconds(),
				GitName:       "bot",
				GitEmail:      "bot@example.test",
			})
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			_ = json.NewEncoder(w).Encode(protocol.HeartbeatResponse{})
		case strings.HasSuffix(r.URL.Path, "/events"):
			var batch protocol.RunEventBatch
			_ = json.NewDecoder(r.Body).Decode(&batch)
			var last protocol.RunEvent
			if len(batch.Events) > 0 {
				_ = json.Unmarshal(batch.Events[len(batch.Events)-1], &last)
			}
			mu.Lock()
			eventCount += len(batch.Events)
			if !completed && eventCount > 0 {
				liveEventsBeforeComplete = eventCount
				select {
				case liveReady <- struct{}{}:
				default:
				}
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.RunEventPage{Cursor: last.Sequence})
		case strings.HasSuffix(r.URL.Path, "/complete"):
			var comp protocol.Completion
			_ = json.NewDecoder(r.Body).Decode(&comp)
			mu.Lock()
			completed = true
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			done <- comp
		}
	}))
	t.Cleanup(server.Close)

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("runner-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Runner{
		ControlPlane:  server.URL,
		TokenFile:     tokenFile,
		DataDirectory: dataDir,
		Slots:         1,
		Docker:        &config.Docker{Image: "ghcr.io/owainlewis/machinist-runner:latest"},
	}
	executor, err := NewDocker(t.Context(), cfg, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	daemon, err := NewDaemon(cfg, executor, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	daemon.pollInterval = 10 * time.Millisecond
	daemon.eventInterval = 20 * time.Millisecond
	daemon.heartbeatInterval = 20 * time.Millisecond

	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	t.Cleanup(func() { cancel(); <-finished })

	select {
	case <-liveReady:
	case <-time.After(15 * time.Second):
		t.Fatal("no live events streamed to control plane before run completed")
	}

	// Release the running step inside the container.
	if err := os.WriteFile(gateFile, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}

	select {
	case comp := <-done:
		if comp.State != "succeeded" {
			t.Fatalf("completion = %+v", comp)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("run did not complete")
	}

	mu.Lock()
	gotPoll := pollSeen
	gotLive := liveEventsBeforeComplete
	mu.Unlock()
	if gotLive == 0 {
		t.Fatal("expected live events before completion")
	}
	if gotPoll.Kind != "docker" || !gotPoll.Probed || strings.Join(gotPoll.Harnesses, ",") != "steps,claude" {
		t.Fatalf("poll = %+v", gotPoll)
	}
}

func seedFakeDockerContainer(t *testing.T, state, name string, labels map[string]string) string {
	t.Helper()
	body, err := json.Marshal(fakeDockerContainer{Name: name, Labels: labels})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(state, "container-"+name+".json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDockerDaemonSweepsOwnOrphansBeforePollingAndLeavesSiblingsUntouched(t *testing.T) {
	state := installFakeDocker(t, "", "claude")
	t.Setenv("GH_TOKEN", "fixture-github")

	dirA := filepath.Join(t.TempDir(), "runner-a")
	dirB := filepath.Join(t.TempDir(), "runner-b")
	idA := dockerrunner.RunnerID(dirA)
	idB := dockerrunner.RunnerID(dirB)

	ownOrphan := seedFakeDockerContainer(t, state, "machinist-run_aaaaaaaaaaaaaaaaaaaaaaaa", map[string]string{
		"machinist.managed-by": "machinist",
		"machinist.run-id":     "run_aaaaaaaaaaaaaaaaaaaaaaaa",
		"machinist.runner-id":  idA,
	})
	siblingActive := seedFakeDockerContainer(t, state, "machinist-run_bbbbbbbbbbbbbbbbbbbbbbbb", map[string]string{
		"machinist.managed-by": "machinist",
		"machinist.run-id":     "run_bbbbbbbbbbbbbbbbbbbbbbbb",
		"machinist.runner-id":  idB,
	})
	unscopedManaged := seedFakeDockerContainer(t, state, "machinist-run_cccccccccccccccccccccccc", map[string]string{
		"machinist.managed-by": "machinist",
		"machinist.run-id":     "run_cccccccccccccccccccccccc",
	})
	unrelated := seedFakeDockerContainer(t, state, "postgres-local", map[string]string{
		"app": "postgres",
	})

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("runner-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		mu                      sync.Mutex
		ownOrphanGoneBeforePoll bool
		reported                bool
		pollObserved            bool
	)
	polled := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/complete") {
			var completion protocol.Completion
			if r.URL.Path != "/api/v1/runs/run_aaaaaaaaaaaaaaaaaaaaaaaa/complete" ||
				json.NewDecoder(r.Body).Decode(&completion) != nil || completion.State != "cancelled" {
				t.Errorf("unexpected report %s: %+v", r.URL.Path, completion)
			}
			mu.Lock()
			reported = true
			mu.Unlock()
		}
		if strings.HasSuffix(r.URL.Path, "/runners/poll") {
			_, statErr := os.Stat(ownOrphan)
			mu.Lock()
			if !pollObserved {
				pollObserved = true
				ownOrphanGoneBeforePoll = os.IsNotExist(statErr) && reported
			}
			mu.Unlock()
			select {
			case polled <- struct{}{}:
			default:
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	cfgA := config.Runner{
		ControlPlane:  server.URL,
		TokenFile:     tokenFile,
		DataDirectory: dirA,
		Slots:         1,
		Docker:        &config.Docker{Image: "ghcr.io/owainlewis/machinist-runner:latest"},
	}

	// Constructing the Docker executor (shared by runner check and runner start)
	// must NOT sweep containers.
	executorA, err := NewDocker(t.Context(), cfgA, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ownOrphan); err != nil {
		t.Fatalf("NewDocker unexpectedly removed orphan container: %v", err)
	}

	// Running `agentrunner.Check` must NOT sweep containers either.
	_ = Check(t.Context(), executorA, cfgA, "owner/repo", io.Discard)
	for label, path := range map[string]string{
		"ownOrphan":       ownOrphan,
		"siblingActive":   siblingActive,
		"unscopedManaged": unscopedManaged,
		"unrelated":       unrelated,
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("Check unexpectedly removed %s: %v", label, err)
		}
	}

	orphanDirs := []string{filepath.Join(dirA, "work", lostRun), filepath.Join(dirA, "runs", lostRun)}
	for _, dir := range orphanDirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	var logBuf bytes.Buffer
	daemonA, err := NewDaemon(cfgA, executorA, &logBuf)
	if err != nil {
		t.Fatal(err)
	}
	daemonA.pollInterval = 10 * time.Millisecond

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { _ = daemonA.Run(ctx); close(done) }()

	select {
	case <-polled:
	case <-time.After(10 * time.Second):
		cancel()
		<-done
		t.Fatal("daemon never polled")
	}
	cancel()
	<-done

	mu.Lock()
	goneBeforePoll := ownOrphanGoneBeforePoll
	mu.Unlock()
	if !goneBeforePoll {
		t.Fatal("expected Runner A's orphan container to be swept and reported BEFORE the first poll request")
	}
	if !strings.Contains(logBuf.String(), "removed orphaned docker container machinist-run_aaaaaaaaaaaaaaaaaaaaaaaa") {
		t.Fatalf("expected daemon log to record removed orphan, got %q", logBuf.String())
	}

	for _, dir := range orphanDirs {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("sweep left %s: %v", dir, err)
		}
	}

	// Sibling runner's container, unscoped container, and unrelated container must remain intact.
	for label, path := range map[string]string{
		"siblingActive":   siblingActive,
		"unscopedManaged": unscopedManaged,
		"unrelated":       unrelated,
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("daemon sweep unexpectedly removed %s: %v", label, err)
		}
	}
}

type failingSweeperExecutor struct {
	sweepErr error
}

func (f failingSweeperExecutor) Execute(context.Context, runner.RunRequest) runner.RunResult {
	return runner.RunResult{State: runner.StateSucceeded}
}

func (f failingSweeperExecutor) SweepOrphans(context.Context, io.Writer) ([]string, error) {
	return nil, f.sweepErr
}

func TestDaemonLogsWarningAndContinuesWhenOrphanSweepFails(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("runner-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	polled := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/runners/poll") {
			select {
			case polled <- struct{}{}:
			default:
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	var logBuf bytes.Buffer
	daemon, err := NewDaemon(config.Runner{
		ControlPlane:  server.URL,
		TokenFile:     tokenFile,
		DataDirectory: t.TempDir(),
		Slots:         1,
	}, failingSweeperExecutor{sweepErr: io.ErrUnexpectedEOF}, &logBuf)
	if err != nil {
		t.Fatal(err)
	}
	daemon.pollInterval = 10 * time.Millisecond

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(done) }()

	select {
	case <-polled:
	case <-time.After(5 * time.Second):
		cancel()
		<-done
		t.Fatal("daemon did not poll after sweep warning")
	}
	cancel()
	<-done

	if !strings.Contains(logBuf.String(), "warning: could not sweep orphaned sandboxes") {
		t.Fatalf("expected warning in daemon log, got %q", logBuf.String())
	}
}
