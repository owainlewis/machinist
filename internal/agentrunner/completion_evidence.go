package agentrunner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
)

const (
	completionEvidenceDirectory = "completion-evidence"
	completionEvidenceTTL       = 24 * time.Hour
	maxCompletionEvidence       = 8
	// The control plane's completion request limit is 13 MiB.
	maxCompletionEvidenceBytes = (1 << 20) + 3*protocol.MaxPatchBytes
)

func ownedByRunner(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Getuid())
}

func ownedPrivate(info os.FileInfo, mode os.FileMode) bool {
	return ownedByRunner(info) && info.Mode().Perm() == mode
}

// Open a dedicated private directory beneath the configured runner state. An
// existing symlink or nonprivate directory is never adopted or chmodded.
func (d *Daemon) openCompletionEvidence(create bool) (*os.Root, error) {
	if create {
		if err := os.MkdirAll(d.config.DataDirectory, 0o700); err != nil {
			return nil, err
		}
	}
	// The configured state path is trusted, but its final component must
	// not be a symlink or writable by other users.
	stateBefore, err := os.Lstat(d.config.DataDirectory)
	if err != nil {
		return nil, err
	}
	if !stateBefore.IsDir() || !ownedByRunner(stateBefore) || stateBefore.Mode().Perm()&0o022 != 0 {
		return nil, errors.New("unsafe runner data directory for completion evidence")
	}
	state, err := os.OpenRoot(d.config.DataDirectory)
	if err != nil {
		return nil, err
	}
	defer state.Close()
	stateAfter, err := state.Stat(".")
	if err != nil || !os.SameFile(stateBefore, stateAfter) || !ownedByRunner(stateAfter) || stateAfter.Mode().Perm()&0o022 != 0 {
		return nil, errors.New("runner data directory changed while opening")
	}
	if create {
		if err := state.Mkdir(completionEvidenceDirectory, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	before, err := state.Lstat(completionEvidenceDirectory)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() || !ownedPrivate(before, 0o700) {
		return nil, errors.New("completion evidence directory must be private and not a symlink")
	}
	dir, err := state.OpenRoot(completionEvidenceDirectory)
	if err != nil {
		return nil, err
	}
	after, err := dir.Stat(".")
	if err != nil || !os.SameFile(before, after) || !ownedPrivate(after, 0o700) {
		dir.Close()
		return nil, errors.New("completion evidence directory changed while opening")
	}
	return dir, nil
}

// Retain only the bounded protocol payload, outside the lost-run recovery
// directory. Never resend from this evidence store: the original lease or
// completion acknowledgement may no longer be valid.
func (d *Daemon) retainCompletionEvidence(runID string, completion protocol.Completion) error {
	if !runner.ValidRunID(runID) {
		return errors.New("invalid run ID")
	}
	body, err := json.Marshal(completion)
	if err != nil {
		return errors.New("could not encode completion")
	}
	if len(body) > maxCompletionEvidenceBytes {
		return errors.New("completion exceeds evidence size limit")
	}
	d.evidenceMu.Lock()
	defer d.evidenceMu.Unlock()
	dir, err := d.openCompletionEvidence(true)
	if err != nil {
		return err
	}
	defer dir.Close()
	name := runID + ".json"
	// O_EXCL refuses an existing file or symlink. A same-directory rename
	// publishes only a complete, synced file; after a crash a temporary file
	// counts towards the same expiry and capacity limits.
	if _, err := dir.Lstat(name); !errors.Is(err, os.ErrNotExist) {
		return errors.New("completion evidence already exists or cannot be inspected")
	}
	if err := pruneCompletionEvidence(dir, time.Now(), maxCompletionEvidence-1); err != nil {
		return err
	}
	tmp := name + ".tmp"
	file, err := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer dir.Remove(tmp)
	_, writeErr := file.Write(body)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	if err := dir.Rename(tmp, name); err != nil {
		return err
	}
	directory, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

// Expire only privately owned regular evidence files with an exact run ID.
// An unknown entry is not ours to remove. Refuse to save if a matching entry
// is unsafe, unbounded, or cannot be pruned.
func pruneCompletionEvidence(dir *os.Root, now time.Time, keep int) error {
	f, err := dir.Open(".")
	if err != nil {
		return err
	}
	entries, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		return err
	}
	var retained []os.FileInfo
	var failures []error
	for _, entry := range entries {
		name := strings.TrimSuffix(strings.TrimSuffix(entry.Name(), ".tmp"), ".json")
		if !runner.ValidRunID(name) || (entry.Name() != name+".json" && entry.Name() != name+".json.tmp") {
			continue
		}
		info, err := dir.Lstat(entry.Name())
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if !info.Mode().IsRegular() || !ownedPrivate(info, 0o600) {
			failures = append(failures, errors.New("unsafe completion evidence entry"))
			continue
		}
		if !info.ModTime().Add(completionEvidenceTTL).After(now) || info.Size() > maxCompletionEvidenceBytes {
			if err := dir.Remove(entry.Name()); err != nil {
				failures = append(failures, err)
			}
		} else {
			retained = append(retained, info)
		}
	}
	// An unsafe entry must not prevent expiry of unrelated safe files. Do
	// not evict fresh evidence to make room for a write we will reject.
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	sort.Slice(retained, func(i, j int) bool {
		if retained[i].ModTime().Equal(retained[j].ModTime()) {
			return retained[i].Name() < retained[j].Name()
		}
		return retained[i].ModTime().Before(retained[j].ModTime())
	})
	for len(retained) > keep {
		if err := dir.Remove(retained[0].Name()); err != nil {
			failures = append(failures, err)
		}
		retained = retained[1:]
	}
	return errors.Join(failures...)
}

func (d *Daemon) pruneCompletionEvidenceUntilDone(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		d.evidenceMu.Lock()
		dir, err := d.openCompletionEvidence(false)
		if err == nil {
			err = pruneCompletionEvidence(dir, time.Now(), maxCompletionEvidence)
			dir.Close()
		} else if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		d.evidenceMu.Unlock()
		if err != nil {
			fmt.Fprintln(d.log, "machinist: completion evidence cleanup failed")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
