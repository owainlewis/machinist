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
// one per line. An empty file means no command has started. Older daemons
// left no file at all.
const processOwnersFile = "process-owners"

// recordProcessOwner appends a step's process owner to the run directory and
// syncs it. An empty owner initializes the file without truncating any
// existing records. Execute records each owner before starting the command.
func recordProcessOwner(runDirectory, owner string) error {
	file, err := os.OpenFile(filepath.Join(runDirectory, processOwnersFile), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("record process owner: %w", err)
	}
	if owner != "" {
		if _, err := file.WriteString(owner + "\n"); err != nil {
			_ = file.Close()
			return fmt.Errorf("record process owner: %w", err)
		}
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

// ReadProcessOwners returns nil for a missing file and a non-nil slice for
// an existing file, even when empty. Malformed records prevent recovery.
func ReadProcessOwners(runDirectory string) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(runDirectory, processOwnersFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read process owners: %w", err)
	}
	owners := []string{}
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
