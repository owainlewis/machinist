//go:build darwin || linux

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var builtBinary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "machinist-bin-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "create temp dir: %v\n", err)
		os.Exit(1)
	}
	builtBinary = filepath.Join(dir, "machinist")
	if output, err := exec.Command("go", "build", "-o", builtBinary, ".").CombinedOutput(); err != nil {
		_ = os.RemoveAll(dir)
		fmt.Fprintf(os.Stderr, "build machinist: %v: %s\n", err, output)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func TestBinaryPrintsVersion(t *testing.T) {
	output, err := exec.Command(builtBinary, "version").CombinedOutput()
	if err != nil {
		t.Fatalf("version: %v: %s", err, output)
	}
	if strings.TrimSpace(string(output)) != "dev" {
		t.Fatalf("version = %q", output)
	}
}

func TestBinaryInitWritesConfiguration(t *testing.T) {
	directory := t.TempDir()
	command := exec.Command(builtBinary, "init")
	command.Dir = directory
	command.Env = append(os.Environ(), "HOME="+t.TempDir())
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("init: %v: %s", err, output)
	}
	if _, err := os.Stat(filepath.Join(directory, "config.yaml")); err != nil {
		t.Fatal(err)
	}
}

func TestInterruptibleOutputRegularFilePassesThrough(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "out-*")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	got, cleanup, err := interruptibleOutput(f)
	if err != nil {
		t.Fatalf("interruptibleOutput(regular file): %v", err)
	}
	defer cleanup()
	if got != f {
		t.Fatalf("expected regular file to pass through unchanged, got %p vs %p", got, f)
	}
}

func TestInterruptibleOutputPipeDuplicatesAndCleansUp(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()

	got, cleanup, err := interruptibleOutput(w)
	if err != nil {
		t.Fatalf("interruptibleOutput(pipe): %v", err)
	}
	if got == w {
		cleanup()
		t.Fatal("expected pipe to be duplicated to a separate *os.File")
	}
	if _, err := got.WriteString("hello"); err != nil {
		cleanup()
		t.Fatalf("write duplicated pipe: %v", err)
	}
	cleanup()
	_ = w.Close()

	body, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read pipe: %v", err)
	}
	if string(body) != "hello" {
		t.Fatalf("pipe body = %q, want %q", string(body), "hello")
	}
}

func TestInterruptibleOutputClosedFileErrors(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "closed-*")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, cleanup, err := interruptibleOutput(f); err == nil {
		cleanup()
		t.Fatal("expected error for closed file")
	}
}
