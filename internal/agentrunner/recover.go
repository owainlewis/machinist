//go:build darwin || linux

package agentrunner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/owainlewis/machinist/internal/runner"
)

// lockDataDirectory makes this the only runner using its data directory, so the
// recovery below can never mistake a live sibling's runs for lost ones.
func (d *Daemon) lockDataDirectory() (func(), error) {
	if err := os.MkdirAll(d.config.DataDirectory, 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(d.config.DataDirectory, "runner.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("another runner is using the data directory %s", d.config.DataDirectory)
	}
	return func() { _ = file.Close() }, nil
}

// recoverLostRuns handles runs that a previous local runner left behind when it
// was killed without cleanup. Each run directory records the owner of every
// step process the run started. Recovery stops those processes, reports the run
// as cancelled so the control plane requeues its job now rather than when the
// lease expires, and removes the run's directories.
//
// A run whose processes cannot be confirmed stopped, or whose report fails, keeps
// its directories so the next start retries it. A control plane that says the
// run is no longer active (409) or unknown (404) counts as reported.
func (d *Daemon) recoverLostRuns(ctx context.Context) {
	entries, err := os.ReadDir(filepath.Join(d.config.DataDirectory, "runs"))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(d.log, "machinist: cannot list abandoned runs: %v\n", err)
		}
		return
	}
	var stopped []string
	for _, entry := range entries {
		runID := entry.Name()
		if !entry.IsDir() || !runner.ValidRunID(runID) {
			continue
		}
		killed, err := runner.StopRunProcesses(d.runDirectory(runID))
		if err != nil {
			fmt.Fprintf(d.log, "machinist: keeping run %s for the next start: its leftover processes could not be stopped: %v\n", runID, err)
			continue
		}
		fmt.Fprintf(d.log, "machinist: recovering run %s left by a previous runner (%d leftover processes stopped)\n", runID, killed)
		stopped = append(stopped, runID)
	}
	// Network retries can outlast another run's lease. Stop every known
	// process before the first report so a replacement cannot overlap it.
	for _, runID := range stopped {
		if ctx.Err() != nil {
			return
		}
		d.recoverStoppedRun(ctx, runID)
	}
}

// recoverStoppedRun is called only after recovery has confirmed the process
// or sandbox is gone. Remove the recovery record last so local cleanup can retry.
func (d *Daemon) recoverStoppedRun(ctx context.Context, runID string) {
	err := d.report(ctx, runID, runner.RunResult{State: runner.StateCancelled, Error: "the runner restarted and lost this run"})
	if err != nil && !stopped(err) {
		fmt.Fprintf(d.log, "machinist: keeping run %s because reporting its cancellation failed\n", runID)
		return
	}
	work := filepath.Join(d.config.DataDirectory, "work", runID)
	if err := os.RemoveAll(work); err != nil {
		fmt.Fprintf(d.log, "machinist: remove %s: %v\n", work, err)
		return
	}
	d.removeRunDirectory(runID)
}
