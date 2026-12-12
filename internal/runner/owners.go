package runner

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// processOwnersFile lists the process owner of every step a run has started,
// one per line. It lives in the run directory, which the runner removes when
// the run finishes, so it only survives a runner that stopped mid-run.
const processOwnersFile = "process-owners"

// recordProcessOwner appends a step's process owner to the run directory and
// syncs it. Execute calls it before the step starts, so a runner killed at any
// later point still leaves a record of every process it may have left running.
func recordProcessOwner(runDirectory, owner string) error {
	file, err := os.OpenFile(filepath.Join(runDirectory, processOwnersFile), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("record process owner: %w", err)
	}
	if _, err := file.WriteString(owner + "\n"); err != nil {
		_ = file.Close()
		return fmt.Errorf("record process owner: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync process owner: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close process owner record: %w", err)
	}
	return syncDirectory(runDirectory)
}

// ReadProcessOwners returns the process owners recorded for a run directory. A
// missing or empty record means no step process of the run was started. A
// malformed record is an error: the run's processes cannot be accounted for.
func ReadProcessOwners(runDirectory string) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(runDirectory, processOwnersFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read process owners: %w", err)
	}
	var owners []string
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if line == "" {
			continue
		}
		if !validProcessOwner(line) {
			return nil, fmt.Errorf("malformed process owner record in %s", filepath.Join(runDirectory, processOwnersFile))
		}
		owners = append(owners, line)
	}
	return owners, nil
}

// validProcessOwner accepts only the form randomID produces: owner_ and 16
// random bytes in hex.
func validProcessOwner(value string) bool {
	const prefix = "owner_"
	if len(value) != len(prefix)+32 || !strings.HasPrefix(value, prefix) {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(value, prefix))
	return err == nil
}
