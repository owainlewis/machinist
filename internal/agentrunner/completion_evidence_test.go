package agentrunner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
)

func TestCompletionEvidenceOnlyForUncertainDelivery(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		cancelled bool
		stopped   bool
		nonlocal  bool
		want      bool
	}{
		{"acknowledged", http.StatusNoContent, false, false, false, false},
		{"stale", http.StatusConflict, false, false, false, false},
		{"unknown", http.StatusNotFound, false, false, false, false},
		{"invalid", http.StatusBadRequest, false, false, false, false},
		{"unauthorised", http.StatusUnauthorized, false, false, false, false},
		{"cancelled", http.StatusServiceUnavailable, true, false, false, false},
		{"heartbeat_stop", http.StatusServiceUnavailable, false, true, false, false},
		{"transient", http.StatusServiceUnavailable, false, false, false, true},
		{"nonlocal", http.StatusServiceUnavailable, false, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/heartbeat"):
					if tc.stopped {
						w.WriteHeader(http.StatusConflict)
					} else {
						fmt.Fprint(w, `{"cancel":false}`)
					}
				case strings.HasSuffix(r.URL.Path, "/complete"):
					w.WriteHeader(tc.status)
					if tc.status != http.StatusNoContent {
						fmt.Fprint(w, "synthetic private payload")
					}
				default:
					w.WriteHeader(http.StatusNoContent)
				}
			}))
			defer server.Close()
			log := &lockedBuffer{}
			daemon := &Daemon{
				config: config.Runner{DataDirectory: t.TempDir()},
				client: NewClient(server.URL, "fixture-token"),
				executor: executorFunc(func(ctx context.Context, _ runner.RunRequest) runner.RunResult {
					if tc.stopped {
						select {
						case <-ctx.Done():
						case <-time.After(time.Second):
							t.Error("heartbeat did not stop run")
						}
					}
					state := runner.StateSucceeded
					if tc.cancelled {
						state = runner.StateCancelled
					}
					return runner.RunResult{State: state, Report: &protocol.Report{Outcome: "no_change", Summary: "synthetic private payload"}}
				}),
				log: log, heartbeatInterval: 10 * time.Millisecond, eventInterval: time.Second,
				retryMaxAttempts: 1, retryTimeout: time.Second, completeTimeout: time.Second,
			}
			if tc.nonlocal {
				daemon.config.Docker = &config.Docker{}
			}
			daemon.handle(t.Context(), runner.RunRequest{RunID: fixtureRun})
			info, err := os.Stat(filepath.Join(daemon.config.DataDirectory, completionEvidenceDirectory, fixtureRun+".json"))
			if tc.want {
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode().Perm() != 0o600 {
					t.Fatalf("completion evidence mode = %o", info.Mode().Perm())
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("terminal outcome retained evidence: %v", err)
			}
			if strings.Contains(log.String(), "synthetic private payload") {
				t.Fatal("completion payload leaked to log")
			}
		})
	}
}

func TestCompletionEvidenceBoundsAndPrivateDirectory(t *testing.T) {
	d := &Daemon{config: config.Runner{DataDirectory: t.TempDir()}}
	now := time.Now().Add(-time.Minute)
	dir := filepath.Join(d.config.DataDirectory, completionEvidenceDirectory)
	for i := range maxCompletionEvidence + 1 {
		id := fmt.Sprintf("run_%024x", i)
		if err := d.retainCompletionEvidence(id, protocol.Completion{State: "succeeded"}); err != nil {
			t.Fatal(err)
		}
		stamp := now.Add(time.Duration(i) * time.Second)
		if err := os.Chtimes(filepath.Join(dir, id+".json"), stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("evidence directory mode = %o", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(dir, fmt.Sprintf("run_%024x.json", 0))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oldest evidence not evicted: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != maxCompletionEvidence {
		t.Fatalf("expected %d bounded evidence files, got %d: %v", maxCompletionEvidence, len(entries), err)
	}
	if err := d.retainCompletionEvidence(fixtureRun, protocol.Completion{State: "succeeded", Error: strings.Repeat("x", maxCompletionEvidenceBytes)}); err == nil {
		t.Fatal("oversized completion retained")
	}
	if err := d.retainCompletionEvidence("../escape", protocol.Completion{}); err == nil {
		t.Fatal("invalid run ID accepted")
	}
	unknown := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(unknown, []byte("unrelated file"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := d.openCompletionEvidence(false)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := pruneCompletionEvidence(root, now.Add(completionEvidenceTTL+time.Minute), maxCompletionEvidence); err != nil {
		t.Fatal(err)
	}
	entries, err = os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "keep.txt" {
		t.Fatalf("expiry deleted unrelated data or retained evidence: %v %v", entries, err)
	}
}

func TestCompletionEvidenceDoesNotAdoptSymlinkOrNonprivateDirectory(t *testing.T) {
	for _, kind := range []string{"symlink", "world_readable", "symlink_file"} {
		t.Run(kind, func(t *testing.T) {
			d := &Daemon{config: config.Runner{DataDirectory: t.TempDir()}}
			outside := t.TempDir()
			dir := filepath.Join(d.config.DataDirectory, completionEvidenceDirectory)
			target := filepath.Join(outside, "keep.txt")
			if err := os.WriteFile(target, []byte("unrelated file"), 0o600); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "symlink":
				if err := os.Symlink(outside, dir); err != nil {
					t.Fatal(err)
				}
			case "world_readable":
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			case "symlink_file":
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, filepath.Join(dir, fixtureRun+".json")); err != nil {
					t.Fatal(err)
				}
			}
			if err := d.retainCompletionEvidence(fixtureRun, protocol.Completion{State: "succeeded"}); err == nil {
				t.Fatalf("accepted unsafe evidence path: %s", kind)
			}
			body, err := os.ReadFile(target)
			if err != nil || string(body) != "unrelated file" {
				t.Fatal("unsafe path changed unrelated data")
			}
		})
	}
}

func TestCompletionEvidenceIsNotReplayedByLostRunRecovery(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	d := &Daemon{
		config: config.Runner{DataDirectory: t.TempDir()},
		client: NewClient(server.URL, "fixture-token"), log: &lockedBuffer{},
	}
	if err := d.retainCompletionEvidence(fixtureRun, protocol.Completion{State: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	d.recoverLostRuns(t.Context())
	if calls.Load() != 0 {
		t.Fatalf("lost-run recovery contacted the control plane for an evidence-only result")
	}
	if _, err := os.Stat(filepath.Join(d.config.DataDirectory, completionEvidenceDirectory, fixtureRun+".json")); err != nil {
		t.Fatalf("evidence was removed during lost-run recovery: %v", err)
	}
}

func TestCompletionEvidenceRejectsUnsafeRunnerDataDirectory(t *testing.T) {
	for _, kind := range []string{"symlink", "world_writable"} {
		t.Run(kind, func(t *testing.T) {
			outside := t.TempDir()
			dir := filepath.Join(t.TempDir(), "state")
			switch kind {
			case "symlink":
				if err := os.Symlink(outside, dir); err != nil {
					t.Fatal(err)
				}
			case "world_writable":
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(dir, 0o777); err != nil {
					t.Fatal(err)
				}
			}
			d := &Daemon{config: config.Runner{DataDirectory: dir}}
			if err := d.retainCompletionEvidence(fixtureRun, protocol.Completion{State: "succeeded"}); err == nil {
				t.Fatal("unsafe runner data directory accepted")
			}
			for _, path := range []string{dir, outside} {
				if _, err := os.Stat(filepath.Join(path, completionEvidenceDirectory)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("evidence created through unsafe path: %v", err)
				}
			}
		})
	}
}

func TestCompletionEvidenceExpiresSafeFilesDespiteUnsafeEntry(t *testing.T) {
	d := &Daemon{config: config.Runner{DataDirectory: t.TempDir()}}
	dir, err := d.openCompletionEvidence(true)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	path := filepath.Join(d.config.DataDirectory, completionEvidenceDirectory)
	old := "run_000000000000000000000001.json"
	fresh := "run_000000000000000000000002.json"
	staleTemp := "run_000000000000000000000003.json.tmp"
	unsafe := "run_000000000000000000000004.json"
	now := time.Now()
	expired := now.Add(-completionEvidenceTTL - time.Second)
	for _, name := range []string{old, fresh, staleTemp} {
		if err := dir.WriteFile(name, []byte("synthetic evidence"), 0o600); err != nil {
			t.Fatal(err)
		}
		if name != fresh {
			if err := os.Chtimes(filepath.Join(path, name), expired, expired); err != nil {
				t.Fatal(err)
			}
		}
	}
	target := filepath.Join(t.TempDir(), "unrelated.txt")
	if err := os.WriteFile(target, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(path, unsafe)); err != nil {
		t.Fatal(err)
	}
	if err := pruneCompletionEvidence(dir, now, maxCompletionEvidence); err == nil {
		t.Fatal("unsafe matching entry did not block future evidence writes")
	}
	for _, name := range []string{old, staleTemp} {
		if _, err := dir.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("safe expired evidence %s not removed: %v", name, err)
		}
	}
	if _, err := dir.Lstat(fresh); err != nil {
		t.Fatalf("fresh valid evidence removed: %v", err)
	}
	link, err := os.Readlink(filepath.Join(path, unsafe))
	body, readErr := os.ReadFile(target)
	if err != nil || readErr != nil || link != target || string(body) != "untouched" {
		t.Fatal("unsafe entry or symlink target was modified")
	}
	if err := d.retainCompletionEvidence(fixtureRun, protocol.Completion{State: "succeeded"}); err == nil {
		t.Fatal("retained new payload despite unsafe entry")
	}
}
