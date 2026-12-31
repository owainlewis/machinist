package e2e

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/owainlewis/machinist/internal/dockerrunner"
)

// machinistBin holds a machinist built from this tree, first on PATH for every
// test, so a step that calls machinist agent-log runs the real command.
var machinistBin string

func TestMain(m *testing.M) {
	if root := os.Getenv("MACHINIST_E2E_DOCKER_ROOT"); root != "" {
		if err := dockerrunner.Sandbox(context.Background(), filepath.Join(root, "exchange"), root, filepath.Join(root, "home")); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	directory, err := os.MkdirTemp("", "machinist-e2e-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	build := exec.Command("go", "build", "-o", filepath.Join(directory, "machinist"), "github.com/owainlewis/machinist/cmd/machinist")
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "build machinist:", err)
		os.Exit(1)
	}
	machinistBin = directory
	code := m.Run()
	_ = os.RemoveAll(directory)
	os.Exit(code)
}

// installStepDocker maps the connector's bind mounts into the test binary.
// It exercises the real sandbox and host receipt path, not kernel enforcement.
func installStepDocker(t *testing.T, bin, output string) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(bin, "docker"), fmt.Sprintf(`#!/bin/sh
set -eu
case "$1" in
  info) echo '{"runc":{}}'; exit 0 ;;
  ps|rm) exit 0 ;;
  run) ;;
  *) exit 1 ;;
esac
for arg in "$@"; do
    case "$arg" in
        *:/work/workspace:*) workspace=${arg%%%%:*}; echo "${arg##*:} ${GH_TOKEN:+github}" >> %q ;;
        *:/work/control:rw) control=${arg%%:/work/control:rw} ;;
        *:/work/control/*:ro) src=${arg%%%%:*}; ln -s "$src" "$control/${src##*/}" ;;
    esac
done
ln -s "$workspace" "$(dirname "$control")/workspace"
exec env -i PATH="$PATH" GH_TOKEN="${GH_TOKEN:-}" ANTHROPIC_API_KEY="$ANTHROPIC_API_KEY" GORACE=atexit_sleep_ms=0 MACHINIST_E2E_DOCKER_ROOT="$(dirname "$control")" %q
`, filepath.Join(output, "mounts"), binary), 0700)
}
