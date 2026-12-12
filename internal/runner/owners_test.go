package runner

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// Every step's process owner is recorded in the run directory while the step
// runs, so a runner killed mid-step can later find the process it left behind.
func TestExecuteRecordsTheProcessOwnerBeforeTheStepRuns(t *testing.T) {
	repository := newGitRepository(t)
	dataDirectory := t.TempDir()
	runID := "run_0123456789abcdef01234567"
	var stdout bytes.Buffer
	result, err := Execute(t.Context(), Options{
		RunID:         runID,
		Command:       Command{Name: "plan", Args: []string{"/bin/sh", "-c", `cat >/dev/null; printf '%s' "$MACHINIST_PROCESS_OWNER"`}, Timeout: testTimeout},
		Directory:     repository,
		Prompt:        testPrompt,
		Environment:   os.Environ(),
		DataDirectory: dataDirectory,
		Stdout:        &stdout,
		Stderr:        &bytes.Buffer{},
	})
	if err != nil {
		t.Fatal(err)
	}
	owner := stdout.String()
	if !validProcessOwner(owner) {
		t.Fatalf("step owner = %q, want an owner token", owner)
	}
	owners, err := ReadProcessOwners(filepath.Join(dataDirectory, "runs", result.ID))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(owners, []string{owner}) {
		t.Fatalf("recorded owners = %q, want %q", owners, owner)
	}
}

func TestReadProcessOwnersAcceptsOnlyRecordsItWrote(t *testing.T) {
	valid := "owner_0123456789abcdef0123456789abcdef"
	tests := []struct {
		name    string
		record  string
		want    []string
		wantErr bool
	}{
		{name: "missing record", record: "", want: nil},
		{name: "blank lines", record: "\n\n", want: nil},
		{name: "one owner", record: valid + "\n", want: []string{valid}},
		{name: "malformed owner", record: "owner_xyz\n", wantErr: true},
		{name: "owner from another prefix", record: "run_0123456789abcdef0123456789abcdef\n", wantErr: true},
		{name: "short owner", record: "owner_0123\n", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			if test.record != "" || test.name == "blank lines" {
				if err := os.WriteFile(filepath.Join(directory, processOwnersFile), []byte(test.record), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			owners, err := ReadProcessOwners(directory)
			if (err != nil) != test.wantErr {
				t.Fatalf("error = %v, want error %t", err, test.wantErr)
			}
			if !slices.Equal(owners, test.want) {
				t.Fatalf("owners = %q, want %q", owners, test.want)
			}
			if err != nil && strings.Contains(err.Error(), "owner_xyz") {
				t.Fatalf("error echoes the malformed record: %v", err)
			}
		})
	}
}

// Even with no visible owner marker, a live process must block cleanup.
func TestRecoveryRequiresStepLockRelease(t *testing.T) {
	dir := t.TempDir()
	if err := recordProcessOwner(dir, "owner_0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sleep", "300")
	cmd.Env = []string{}
	if err := startOwnedCommand(cmd, dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	if _, err := StopRunProcesses(dir); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("cleanup with live unmarked step: got %v, want lock contention", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if _, err := StopRunProcesses(dir); err != nil {
		t.Fatalf("cleanup after step exit: %v", err)
	}
}
