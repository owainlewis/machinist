//go:build darwin || linux

package agentrunner

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/runner"
)

const (
	lostRun     = "run_aaaaaaaaaaaaaaaaaaaaaaaa"
	lostOwner   = "owner_0123456789abcdef0123456789abcdef"
	otherOwner  = "owner_fedcba9876543210fedcba9876543210"
	recoveryEnv = "MACHINIST_RUN_ID=" + lostRun
)

func TestRecoveryChild(t *testing.T) {
	if os.Getenv("MACHINIST_RECOVERY_CHILD") == "1" {
		time.Sleep(5 * time.Minute)
	}
}

// startTaggedSleep starts a process in its own group with the given environment,
// as a step process of a run would be. The test kills it at cleanup.
func startTaggedSleep(t *testing.T, env ...string) (*exec.Cmd, <-chan struct{}) {
	t.Helper()
	// Use a user executable like the agent CLI. macOS can hide the environment
	// of /bin/sleep, covered separately by the live owner lock test.
	cmd := exec.Command(os.Args[0], "-test.run=^TestRecoveryChild$")
	cmd.Env = append(append(os.Environ(), "MACHINIST_RECOVERY_CHILD=1"), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd, exited
}

func isRunning(exited <-chan struct{}) bool {
	select {
	case <-exited:
		return false
	default:
		return true
	}
}

// leaveRunBehind creates the directories a killed runner leaves for a run, and
// writes the owner record its steps made before they started.
func leaveRunBehind(t *testing.T, data string, owners ...string) (runDir, workDir string) {
	t.Helper()
	runDir = filepath.Join(data, "runs", lostRun)
	workDir = filepath.Join(data, "work", lostRun, "workspace")
	for _, dir := range []string{runDir, workDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if len(owners) > 0 {
		record := strings.Join(owners, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(runDir, "process-owners"), []byte(record), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return runDir, workDir
}

// startRecovery starts a local runner on data, served by handler. Its slots
// poll only after recovery has finished, so a poll means recovery is done.
// The returned stop function ends the runner and releases its data directory lock.
func startRecovery(t *testing.T, data string, handler http.Handler, retryTimeout time.Duration) (stop func()) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	daemon := &Daemon{
		config:            config.Runner{DataDirectory: data, Slots: 1},
		client:            NewClient(server.URL, "runner-token"),
		executor:          executorFunc(func(context.Context, runner.RunRequest) runner.RunResult { return runner.RunResult{} }),
		log:               io.Discard,
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: 5 * time.Millisecond,
		eventInterval:     5 * time.Millisecond,
		retryInterval:     5 * time.Millisecond,
		retryTimeout:      retryTimeout,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	stop = func() { cancel(); <-finished }
	t.Cleanup(stop)
	return stop
}

func waitUntil(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// completionStatus answers every completion with status, and serves the rest.
type completionStatus struct {
	plane  *fakeControlPlane
	status int
}

func (c completionStatus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if c.status != 0 && strings.HasSuffix(r.URL.Path, "/complete") {
		w.WriteHeader(c.status)
		return
	}
	c.plane.ServeHTTP(w, r)
}

// A runner killed with SIGKILL leaves its steps running in their own process
// groups and its run directories behind. The next runner on the same data
// directory must stop the recorded step processes, report the run at once (so
// the control plane requeues the job without waiting for the lease to expire)
// and clean up.
func TestDaemonRecoversRunsAKilledRunnerLeftBehind(t *testing.T) {
	data := t.TempDir()
	runDir, workDir := leaveRunBehind(t, data, lostOwner)
	_, exited := startTaggedSleep(t, recoveryEnv, "MACHINIST_PROCESS_OWNER="+lostOwner)

	plane := newFakeControlPlane()
	startRecovery(t, data, plane, 0)

	if id := waitDone(t, plane); id != lostRun {
		t.Fatalf("reported %q, want %q", id, lostRun)
	}
	if got := plane.completion(lostRun).State; got != string(runner.StateCancelled) {
		t.Fatalf("state = %q, want cancelled", got)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the leftover step process is still running")
	}
	for _, dir := range []string{runDir, filepath.Dir(workDir)} {
		waitUntil(t, dir+" to be removed", func() bool {
			_, err := os.Stat(dir)
			return os.IsNotExist(err)
		})
	}
}

// Processes that are not recorded as owned by the lost run survive recovery:
// another runner's step, and an unrelated process that merely carries the run ID.
func TestRecoveryLeavesProcessesItDoesNotOwnAlone(t *testing.T) {
	data := t.TempDir()
	leaveRunBehind(t, data, lostOwner)
	_, siblingExited := startTaggedSleep(t, recoveryEnv, "MACHINIST_PROCESS_OWNER="+otherOwner)
	_, unrelatedExited := startTaggedSleep(t, recoveryEnv)

	plane := newFakeControlPlane()
	startRecovery(t, data, plane, 0)
	if id := waitDone(t, plane); id != lostRun {
		t.Fatalf("reported %q, want %q", id, lostRun)
	}
	if !isRunning(siblingExited) {
		t.Fatal("recovery stopped another runner's step process")
	}
	if !isRunning(unrelatedExited) {
		t.Fatal("recovery stopped a process it did not own")
	}
}

// A run whose owner record is malformed cannot be accounted for, so recovery
// neither reports it nor deletes its directories.
func TestRecoveryKeepsARunWhoseOwnerRecordIsMalformed(t *testing.T) {
	data := t.TempDir()
	runDir, _ := leaveRunBehind(t, data)
	if err := os.WriteFile(filepath.Join(runDir, "process-owners"), []byte("not-an-owner\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	plane := newFakeControlPlane()
	startRecovery(t, data, plane, 0)
	waitUntil(t, "the runner to start polling", func() bool { return plane.polls.Load() > 0 })
	if _, err := os.Stat(runDir); err != nil {
		t.Fatalf("run directory was removed: %v", err)
	}
	if got := plane.completion(lostRun); got.State != "" {
		t.Fatalf("a malformed run was reported as %q", got.State)
	}
}

// When the control plane cannot record the cancellation, recovery keeps the
// run's directories, so the next start reports it again.
func TestRecoveryRetriesAFailedReportOnTheNextStart(t *testing.T) {
	data := t.TempDir()
	runDir, _ := leaveRunBehind(t, data, lostOwner)
	_, exited := startTaggedSleep(t, recoveryEnv, "MACHINIST_PROCESS_OWNER="+lostOwner)

	failing := newFakeControlPlane()
	failing.completeErr.Store(1000)
	stopFirst := startRecovery(t, data, failing, 20*time.Millisecond)
	waitUntil(t, "the first start to finish recovery", func() bool { return failing.polls.Load() > 0 })
	stopFirst() // the next start is refused while this runner holds the data directory
	if isRunning(exited) {
		t.Fatal("the leftover step process was not stopped")
	}
	if _, err := os.Stat(runDir); err != nil {
		t.Fatalf("run directory was removed after a failed report: %v", err)
	}

	healthy := newFakeControlPlane()
	startRecovery(t, data, healthy, 0)
	if id := waitDone(t, healthy); id != lostRun {
		t.Fatalf("reported %q on the next start, want %q", id, lostRun)
	}
	waitUntil(t, runDir+" to be removed", func() bool {
		_, err := os.Stat(runDir)
		return os.IsNotExist(err)
	})
}

// A control plane that says the run is no longer active (409) has already
// finished it, so recovery cleans up instead of retrying.
func TestRecoveryTreatsAnInactiveRunAsReported(t *testing.T) {
	data := t.TempDir()
	runDir, _ := leaveRunBehind(t, data, lostOwner)

	plane := newFakeControlPlane()
	startRecovery(t, data, completionStatus{plane: plane, status: http.StatusConflict}, 0)
	waitUntil(t, runDir+" to be removed", func() bool {
		_, err := os.Stat(runDir)
		return os.IsNotExist(err)
	})
}

func TestDaemonRefusesADataDirectoryAnotherRunnerUses(t *testing.T) {
	data := t.TempDir()
	first := &Daemon{config: config.Runner{DataDirectory: data}}
	unlock, err := first.lockDataDirectory()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	second := &Daemon{config: config.Runner{DataDirectory: data}, log: io.Discard}
	if err := second.Run(t.Context()); err == nil {
		t.Fatal("a second runner on the same data directory started")
	}
}

// A slow control plane must not leave other runs working past lease expiry.
func TestRecoveryStopsAllRunsBeforeFirstReport(t *testing.T) {
	data := t.TempDir()
	leaveRunBehind(t, data, lostOwner)
	const first = "run_000000000000000000000000"
	if err := os.MkdirAll(filepath.Join(data, "runs", first), 0o700); err != nil {
		t.Fatal(err)
	}
	_, exited := startTaggedSleep(t, recoveryEnv, "MACHINIST_PROCESS_OWNER="+lostOwner)
	reporting, release := make(chan struct{}, 1), make(chan struct{})
	plane := newFakeControlPlane()
	startRecovery(t, data, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/"+first+"/complete") {
			reporting <- struct{}{}
			<-release
			w.WriteHeader(http.StatusConflict)
			return
		}
		plane.ServeHTTP(w, r)
	}), 0)
	defer close(release)
	select {
	case <-reporting:
	case <-time.After(10 * time.Second):
		t.Fatal("first report did not start")
	}
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		t.Fatal("later step still running during first report")
	}
}

func TestRecoveryTracksWorkspacePreparation(t *testing.T) {
	local, data := newLocal(t, config.Runner{})
	// Observe the directories during setup, before RunSteps has started.
	local.getenv = func(key string) string {
		if key == "GH_TOKEN" {
			for _, name := range []string{"runs", "work"} {
				if _, err := os.Stat(filepath.Join(data, name, localRun)); err != nil {
					t.Errorf("missing %s directory during setup: %v", name, err)
				}
			}
		}
		return ""
	}
	if result := local.Execute(t.Context(), localRequest()); result.State != runner.StateFailed {
		t.Fatalf("expected missing token to stop setup, got %s", result.State)
	}
	plane := newFakeControlPlane()
	startRecovery(t, data, plane, 0)
	waitUntil(t, "poll after recovery", func() bool { return plane.polls.Load() > 0 })
	if got := plane.completion(localRun).State; got != string(runner.StateCancelled) {
		t.Fatalf("setup interruption reported as %q", got)
	}
}

func TestRecoveryPreservesLegacyRunWithEventsButNoOwners(t *testing.T) {
	data := t.TempDir()
	runDir, workDir := leaveRunBehind(t, data)
	if err := os.WriteFile(filepath.Join(runDir, "events.jsonl"), []byte("{\"type\":\"process.started\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	plane := newFakeControlPlane()
	startRecovery(t, data, plane, 0)
	waitUntil(t, "poll after recovery", func() bool { return plane.polls.Load() > 0 })
	if got := plane.completion(lostRun).State; got != "" {
		t.Fatalf("reported legacy run as %q without ownership evidence", got)
	}
	for _, dir := range []string{runDir, workDir} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("legacy run directory lost: %v", err)
		}
	}
}

func TestRecoveryRetriesWorkCleanup(t *testing.T) {
	data := t.TempDir()
	runDir := filepath.Join(data, "runs", lostRun)
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A symlink loop makes cleanup fail even if the tests run as root.
	work := filepath.Join(data, "work")
	if err := os.Symlink("work", work); err != nil {
		t.Fatal(err)
	}
	plane := newFakeControlPlane()
	stop := startRecovery(t, data, plane, 0)
	waitUntil(t, "poll after failed cleanup", func() bool { return plane.polls.Load() > 0 })
	stop()
	if _, err := os.Stat(runDir); err != nil {
		t.Fatalf("lost recovery record after cleanup failure: %v", err)
	}
	if err := os.Remove(work); err != nil {
		t.Fatal(err)
	}
	startRecovery(t, data, completionStatus{plane: plane, status: http.StatusConflict}, 0)
	waitUntil(t, "successful cleanup", func() bool {
		_, err := os.Stat(runDir)
		return os.IsNotExist(err)
	})
}

func TestRecoveryAfterFailedLocalCompletion(t *testing.T) {
	for _, tc := range []struct {
		name     string
		commands int
	}{
		{"stopped before first command", 0},
		{"finished one command", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local, data := newLocal(t, config.Runner{})
			plane := newFakeControlPlane()
			plane.completeErr.Store(1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/github-token") && tc.commands == 0 {
					w.WriteHeader(http.StatusConflict)
					return
				}
				plane.ServeHTTP(w, r)
			}))
			defer server.Close()
			d := &Daemon{config: local.config, client: NewClient(server.URL, "token"), executor: local,
				log: io.Discard, heartbeatInterval: time.Hour, eventInterval: time.Hour, retryMaxAttempts: 1}
			req := localRequest(runner.Step{Name: "build", Run: "true"})
			req.GitHubToken = "initial"
			d.handle(t.Context(), req)
			dir := d.runDirectory(req.RunID)
			if _, err := os.Stat(d.eventSpool(req.RunID)); err != nil || plane.completeErr.Load() != 0 {
				t.Fatalf("expected retained events after one failed completion: %v", err)
			}
			if owners, err := runner.ReadProcessOwners(dir); err != nil || owners == nil || len(owners) != tc.commands {
				t.Fatalf("recorded owners = %v, err = %v", owners, err)
			}
			d.recoverLostRuns(t.Context())
			if got := plane.completion(req.RunID); got.State != "cancelled" {
				t.Errorf("recovery completion = %+v", got)
			}
			for _, path := range []string{dir, filepath.Join(data, "work", req.RunID)} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Errorf("recovery left %s: %v", path, err)
				}
			}
		})
	}
}
