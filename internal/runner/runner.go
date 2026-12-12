package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	outputChunkBytes = 32 << 10
	outputDrainGrace = time.Second
	// stopGrace is how long a step has to exit after SIGTERM, on a timeout or
	// when it goes quiet, before it is killed. A step can use it to write
	// usage.json or clean up.
	stopGrace = 5 * time.Second
)

type State string

const (
	StateSucceeded State = "succeeded"
	StateFailed    State = "failed"
	StateCancelled State = "cancelled"
	StateTimedOut  State = "timed_out"
	StateWaiting   State = "waiting"
)

// Command is one process to start: a step's shell command, or a test's program.
type Command struct {
	Name    string
	Args    []string
	Timeout time.Duration
	// IdleTimeout stops the process once it has printed nothing for this
	// long. Zero means no idle limit.
	IdleTimeout time.Duration
}

type Options struct {
	Environment []string
	// Prompt is written to the process's stdin.
	Prompt        string
	RunID         string
	Command       Command
	Directory     string
	DataDirectory string
	Stdout        io.Writer
	Stderr        io.Writer

	// log is the open event log of a run with steps. Execute appends to it
	// and leaves it open, so every step writes to one file.
	log *eventLog
}

type Result struct {
	ProcessStopped bool      `json:"process_stopped"`
	ID             string    `json:"id"`
	Command        string    `json:"command"`
	Directory      string    `json:"directory"`
	State          State     `json:"state"`
	ExitCode       int       `json:"exit_code"`
	StartedAt      time.Time `json:"started_at"`
	CompletedAt    time.Time `json:"completed_at"`
	DurationMillis int64     `json:"duration_millis"`
	EventsPath     string    `json:"events_path"`

	CleanupUnconfirmed bool `json:"cleanup_unconfirmed,omitempty"`
}

type OutcomeError struct {
	State    State
	ExitCode int
	Cause    error
}

func (err *OutcomeError) Error() string {
	if err.Cause != nil {
		return err.Cause.Error()
	}
	return string(err.State)
}

func (err *OutcomeError) Unwrap() error { return err.Cause }

type RuntimeError struct {
	Cause error
}

func (err *RuntimeError) Error() string { return err.Cause.Error() }
func (err *RuntimeError) Unwrap() error { return err.Cause }

type processCleanupError struct{ error }

type processWait struct {
	state *os.ProcessState
	err   error
}

// Execute starts one process in a directory, sends it the prompt on stdin,
// records its output and stops its whole process tree on timeout or cancel.
func Execute(ctx context.Context, options Options) (result Result, returnErr error) {
	if options.Stdout == nil || options.Stderr == nil {
		return Result{}, errors.New("stdout and stderr are required")
	}
	if len(options.Command.Args) == 0 {
		return Result{}, errors.New("command is required")
	}
	directory, err := resolveDirectory(options.Directory)
	if err != nil {
		return Result{}, err
	}
	runID := options.RunID
	if runID == "" {
		runID, err = randomID("run", 12)
		if err != nil {
			return Result{}, &RuntimeError{Cause: err}
		}
	} else if !ValidRunID(runID) {
		return Result{}, fmt.Errorf("invalid run ID %q", runID)
	}
	runDirectory := filepath.Join(options.DataDirectory, "runs", runID)
	if err := createDurableDirectory(runDirectory); err != nil {
		return Result{}, &RuntimeError{Cause: fmt.Errorf("create run directory: %w", err)}
	}
	eventsPath := filepath.Join(runDirectory, "events.jsonl")
	log := options.log
	if log == nil {
		log, err = newEventLog(eventsPath)
		if err != nil {
			return Result{}, &RuntimeError{Cause: err}
		}
		defer func() {
			if err := log.close(); err != nil {
				returnErr = addRuntimeError(returnErr, err)
			}
		}()
	}

	result = Result{
		ProcessStopped: true,
		ID:             runID,
		Command:        options.Command.Name,
		Directory:      directory,
		State:          StateFailed,
		ExitCode:       1,
		StartedAt:      time.Now().UTC(),
		EventsPath:     eventsPath,
	}
	if err := log.append("run.started", "", fmt.Sprintf("command=%s", options.Command.Name)); err != nil {
		return result, &RuntimeError{Cause: err}
	}

	command := exec.Command(options.Command.Args[0], options.Command.Args[1:]...)
	command.Dir = directory
	command.Env = append(append([]string(nil), options.Environment...), "MACHINIST_RUN_ID="+runID)
	processOwner, err := randomID("owner", 16)
	if err != nil {
		return completeFailure(&result, log, runDirectory, err)
	}
	// Record the owner before the process starts, so a killed runner can find it.
	if err := recordProcessOwner(runDirectory, processOwner); err != nil {
		return completeFailure(&result, log, runDirectory, err)
	}
	command.Env = append(command.Env, "MACHINIST_PROCESS_OWNER="+processOwner)
	configureProcess(command)

	stdinReader, stdinWriter, err := os.Pipe()
	if err != nil {
		return completeFailure(&result, log, runDirectory, fmt.Errorf("create command stdin: %w", err))
	}
	stdoutReader, stdoutWriter, err := os.Pipe()
	if err != nil {
		closeFiles(stdinReader, stdinWriter)
		return completeFailure(&result, log, runDirectory, fmt.Errorf("create command stdout: %w", err))
	}
	stderrReader, stderrWriter, err := os.Pipe()
	if err != nil {
		closeFiles(stdinReader, stdinWriter, stdoutReader, stdoutWriter)
		return completeFailure(&result, log, runDirectory, fmt.Errorf("create command stderr: %w", err))
	}
	command.Stdin = stdinReader
	command.Stdout = stdoutWriter
	command.Stderr = stderrWriter
	if ctx.Err() != nil {
		closeFiles(stdinReader, stdinWriter, stdoutReader, stdoutWriter, stderrReader, stderrWriter)
		return completeOutcome(&result, log, runDirectory, StateCancelled, 130, errors.New("run cancelled"))
	}

	if err := startOwnedCommand(command, runDirectory); err != nil {
		closeFiles(stdinReader, stdinWriter, stdoutReader, stdoutWriter, stderrReader, stderrWriter)
		return completeFailure(&result, log, runDirectory, fmt.Errorf("start command %q: %w", options.Command.Args[0], err))
	}
	result.ProcessStopped = false
	closeFiles(stdinReader, stdoutWriter, stderrWriter)
	if err := log.append("process.started", "", fmt.Sprintf("pid=%d", command.Process.Pid)); err != nil {
		_ = stdinWriter.Close()
		_ = terminateProcessTree(command.Process, processOwner)
		_, _ = command.Process.Wait()
		closeFiles(stdoutReader, stderrReader)
		return completeFailure(&result, log, runDirectory, err)
	}

	inputResult := make(chan error, 1)
	go writePrompt(stdinWriter, options.Prompt, inputResult)
	streamErrors := make(chan error, 2)
	var streams sync.WaitGroup
	streams.Add(2)
	var lastOutput atomic.Int64
	lastOutput.Store(time.Now().UnixNano())
	go pumpStream(&streams, stdoutReader, options.Stdout, "stdout", log, streamErrors, &lastOutput)
	go pumpStream(&streams, stderrReader, options.Stderr, "stderr", log, streamErrors, &lastOutput)
	streamsDone := make(chan struct{})
	go func() {
		streams.Wait()
		close(streamsDone)
	}()
	processResult := make(chan processWait, 1)
	go func() {
		state, err := command.Process.Wait()
		processResult <- processWait{state: state, err: err}
	}()

	closeInput := func() { _ = stdinWriter.Close() }
	closeStreams := func() { closeFiles(stdoutReader, stderrReader) }
	state, exitCode, outcome := supervise(ctx, command.Process, processOwner, options.Command.Timeout, options.Command.IdleTimeout, &lastOutput, processResult, inputResult, streamErrors, streamsDone, closeInput, closeStreams, options.Stdout, options.Stderr)
	var cleanupFailure *processCleanupError
	result.CleanupUnconfirmed = errors.As(outcome, &cleanupFailure)
	result.ProcessStopped = !result.CleanupUnconfirmed
	if err := finish(&result, log, runDirectory, state, exitCode, outcome); err != nil {
		if outcome != nil {
			return result, &OutcomeError{State: state, ExitCode: exitCode, Cause: errors.Join(outcome, err)}
		}
		return result, &RuntimeError{Cause: err}
	}
	if outcome != nil {
		return result, &OutcomeError{State: state, ExitCode: exitCode, Cause: outcome}
	}
	return result, nil
}

func supervise(ctx context.Context, process *os.Process, processOwner string, timeout, idleTimeout time.Duration, lastOutput *atomic.Int64, processResult <-chan processWait, inputResult <-chan error, streamErrors <-chan error, streamsDone <-chan struct{}, closeInput, closeStreams func(), outputWriters ...io.Writer) (State, int, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	timeoutAt := time.Now().Add(timeout)
	setOutputDeadline(timeoutAt, outputWriters...)
	inputDone := false
	var inputErr error
	// abort stops the process immediately, releases every pipe, and returns the
	// process result so callers can decide how to report the failure.
	abort := func() processWait {
		setOutputDeadline(time.Now(), outputWriters...)
		cleanupErr := terminateProcessTree(process, processOwner)
		closeInput()
		closeStreams()
		waited := <-processResult
		if cleanupErr != nil {
			waited.err = errors.Join(waited.err, &processCleanupError{cleanupErr})
		}
		return waited
	}
	// stop asks the process group to exit with SIGTERM, gives the whole group
	// stopGrace, and then stops whatever is left as abort does. A shell can exit
	// at once while its child is still cleaning up, so the grace lasts until the
	// group is empty, not only until the shell exits.
	stop := func() processWait {
		if signalProcessGroup(process, syscall.SIGTERM) == nil {
			deadline := time.Now().Add(stopGrace)
			grace := time.NewTimer(stopGrace)
			defer grace.Stop()
			select {
			case waited := <-processResult:
				for time.Now().Before(deadline) && signalProcessGroup(process, 0) == nil {
					time.Sleep(20 * time.Millisecond)
				}
				setOutputDeadline(time.Now(), outputWriters...)
				cleanupErr := terminateProcessTree(process, processOwner)
				closeInput()
				closeStreams()
				if cleanupErr != nil {
					waited.err = errors.Join(waited.err, &processCleanupError{cleanupErr})
				}
				return waited
			case <-grace.C:
			}
		}
		return abort()
	}
	var idle <-chan time.Time
	if idleTimeout > 0 {
		ticker := time.NewTicker(max(min(idleTimeout/10, time.Second), 10*time.Millisecond))
		defer ticker.Stop()
		idle = ticker.C
	}

	for {
		select {
		case waited := <-processResult:
			killErr := terminateProcessTree(process, processOwner)
			closeInput()
			drainDeadline := earlierDeadline(timeoutAt, time.Now().Add(outputDrainGrace))
			setOutputDeadline(drainDeadline, outputWriters...)
			state, exitCode, outcome := processOutcome(waited)
			if killErr != nil {
				state, exitCode, outcome = StateFailed, 1, errors.Join(outcome, &processCleanupError{fmt.Errorf("stop remaining command processes: %w", killErr)})
			}
			inputErr = awaitInput(inputResult, inputDone, inputErr)
			waitForStreams(streamsDone, closeStreams, time.Until(drainDeadline))
			if outcome == nil && inputErr != nil {
				state, exitCode, outcome = StateFailed, 1, inputErr
			}
			if streamErr := receiveError(streamErrors); streamErr != nil {
				state, exitCode, outcome = StateFailed, 1, errors.Join(outcome, streamErr)
			}
			return state, exitCode, outcome
		case err := <-inputResult:
			inputDone = true
			inputErr = err
			if err != nil {
				waited := abort()
				awaitAbortedStreams(streamsDone)
				return operationFailure(waited, err)
			}
		case err := <-streamErrors:
			waited := abort()
			inputErr = awaitInput(inputResult, inputDone, inputErr)
			awaitAbortedStreams(streamsDone)
			return StateFailed, 1, errors.Join(waited.err, err, inputErr)
		case <-ctx.Done():
			waited := abort()
			_ = awaitInput(inputResult, inputDone, inputErr)
			awaitAbortedStreams(streamsDone)
			if waited.err != nil {
				return StateFailed, 1, fmt.Errorf("cancel cleanup failed: %w", waited.err)
			}
			return StateCancelled, 130, errors.New("run cancelled")
		case <-timer.C:
			waited := stop()
			_ = awaitInput(inputResult, inputDone, inputErr)
			awaitAbortedStreams(streamsDone)
			if waited.err != nil {
				return StateFailed, 1, fmt.Errorf("timeout cleanup failed: %w", waited.err)
			}
			return StateTimedOut, 124, fmt.Errorf("command exceeded timeout %s", timeout)
		case now := <-idle:
			if now.Sub(time.Unix(0, lastOutput.Load())) < idleTimeout {
				continue
			}
			waited := stop()
			_ = awaitInput(inputResult, inputDone, inputErr)
			awaitAbortedStreams(streamsDone)
			if waited.err != nil {
				return StateFailed, 1, fmt.Errorf("idle timeout cleanup failed: %w", waited.err)
			}
			return StateTimedOut, 124, fmt.Errorf("stopped after printing nothing for %s", idleTimeout)
		}
	}
}

func waitForStreams(done <-chan struct{}, closeStreams func(), grace time.Duration) {
	if grace <= 0 {
		closeStreams()
		<-done
		return
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-done:
		return
	case <-timer.C:
		closeStreams()
		<-done
	}
}

// awaitAbortedStreams gives the output streams a bounded time to finish after
// an abort. Closing the source pipes cannot interrupt a destination writer that
// blocks inside Write and has no write deadline, so the run must not wait for
// such a writer forever.
func awaitAbortedStreams(done <-chan struct{}) {
	timer := time.NewTimer(outputDrainGrace)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

type writeDeadliner interface {
	SetWriteDeadline(time.Time) error
}

func setOutputDeadline(deadline time.Time, writers ...io.Writer) {
	for _, writer := range writers {
		if deadliner, ok := writer.(writeDeadliner); ok {
			_ = deadliner.SetWriteDeadline(deadline)
		}
	}
}

func earlierDeadline(first, second time.Time) time.Time {
	if first.Before(second) {
		return first
	}
	return second
}

func operationFailure(waited processWait, failure error) (State, int, error) {
	state, exitCode, processErr := processOutcome(waited)
	if processErr != nil && exitCode != terminatedExitCode() {
		return state, exitCode, errors.Join(processErr, failure)
	}
	return StateFailed, 1, failure
}

func resolveDirectory(value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		value = "."
	}
	absPath, err := filepath.Abs(value)
	if err != nil {
		return "", fmt.Errorf("resolve directory: %w", err)
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return "", fmt.Errorf("inspect directory %q: %w", absPath, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%q is not a directory", absPath)
	}
	return filepath.EvalSymlinks(absPath)
}

func pumpStream(group *sync.WaitGroup, source *os.File, destination io.Writer, stream string, log *eventLog, errorsChannel chan<- error, lastOutput *atomic.Int64) {
	defer group.Done()
	defer source.Close()
	buffer := make([]byte, outputChunkBytes)
	for {
		count, readErr := source.Read(buffer)
		if count > 0 {
			lastOutput.Store(time.Now().UnixNano())
			chunk := buffer[:count]
			if err := log.appendOutput(stream, chunk); err != nil {
				sendError(errorsChannel, err)
				return
			}
			written, writeErr := destination.Write(chunk)
			if writeErr == nil && written != len(chunk) {
				writeErr = io.ErrShortWrite
			}
			if writeErr != nil {
				sendError(errorsChannel, fmt.Errorf("write %s: %w", stream, writeErr))
				return
			}

		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) && !errors.Is(readErr, os.ErrClosed) {
				sendError(errorsChannel, fmt.Errorf("read %s: %w", stream, readErr))
			}
			return
		}
	}
}

// writePrompt writes the prompt to the command's stdin. A step need not read
// it, since the prompt is also in a file, so a closed pipe is not an error.
func writePrompt(destination io.WriteCloser, prompt string, result chan<- error) {
	_, writeErr := io.WriteString(destination, prompt)
	if errors.Is(writeErr, syscall.EPIPE) || errors.Is(writeErr, os.ErrClosed) {
		writeErr = nil
	}
	closeErr := destination.Close()
	if errors.Is(closeErr, os.ErrClosed) {
		closeErr = nil
	}
	result <- errors.Join(writeErr, closeErr)
}

func processOutcome(waited processWait) (State, int, error) {
	if waited.err != nil {
		return StateFailed, 1, fmt.Errorf("wait for command: %w", waited.err)
	}
	if waited.state.Success() {
		return StateSucceeded, 0, nil
	}
	exitCode := processExitCode(waited.state)
	return StateFailed, exitCode, fmt.Errorf("command exited with status %d", exitCode)
}

func completeFailure(result *Result, log *eventLog, runDirectory string, outcome error) (Result, error) {
	return completeOutcome(result, log, runDirectory, StateFailed, 1, outcome)
}

func completeOutcome(result *Result, log *eventLog, runDirectory string, state State, exitCode int, outcome error) (Result, error) {
	if err := finish(result, log, runDirectory, state, exitCode, outcome); err != nil {
		outcome = errors.Join(outcome, err)
	}
	return *result, &OutcomeError{State: state, ExitCode: exitCode, Cause: outcome}
}

func finish(result *Result, log *eventLog, runDirectory string, state State, exitCode int, outcome error) error {
	message := ""
	if outcome != nil {
		message = outcome.Error()
	}
	if err := log.append("run.completed", "", fmt.Sprintf("state=%s exit_code=%d message=%s", state, exitCode, message)); err != nil {
		return err
	}
	if err := log.sync(); err != nil {
		return err
	}
	completedAt := time.Now().UTC()
	result.State = state
	result.ExitCode = exitCode
	result.CompletedAt = completedAt
	result.DurationMillis = completedAt.Sub(result.StartedAt).Milliseconds()
	if err := writeResult(filepath.Join(runDirectory, "result.json"), *result); err != nil {
		return err
	}
	return nil
}

func writeResult(path string, result Result) error {
	body, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return fmt.Errorf("encode run result: %w", err)
	}
	body = append(body, '\n')
	temporary := path + ".tmp"
	file, err := os.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create run result: %w", err)
	}
	removeTemporary := true
	defer func() {
		_ = file.Close()
		if removeTemporary {
			_ = os.Remove(temporary)
		}
	}()
	if _, err := file.Write(body); err != nil {
		return fmt.Errorf("write run result: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync run result: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close run result: %w", err)
	}
	if err := os.Rename(temporary, path); err != nil {
		return fmt.Errorf("publish run result: %w", err)
	}
	removeTemporary = false
	if err := syncDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	return nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open directory %q for sync: %w", path, err)
	}
	defer directory.Close()
	if err := directory.Sync(); err != nil {
		return fmt.Errorf("sync directory %q: %w", path, err)
	}
	return nil
}

func createDurableDirectory(path string) error {
	path = filepath.Clean(path)
	missing := make([]string, 0, 3)
	current := path
	for {
		info, err := os.Stat(current)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("path %q is not a directory", current)
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect directory %q: %w", current, err)
		}
		missing = append(missing, current)
		parent := filepath.Dir(current)
		if parent == current {
			return fmt.Errorf("find existing parent for %q", path)
		}
		current = parent
	}
	for index := len(missing) - 1; index >= 0; index-- {
		directory := missing[index]
		if err := os.Mkdir(directory, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("create directory %q: %w", directory, err)
		}
		info, err := os.Stat(directory)
		if err != nil {
			return fmt.Errorf("inspect created directory %q: %w", directory, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("path %q is not a directory", directory)
		}
		if err := syncDirectory(filepath.Dir(directory)); err != nil {
			return err
		}
	}
	return nil
}

// SanitizedEnvironment removes settings that would point Git at another repository.
func SanitizedEnvironment(environ []string) []string {
	clean := make([]string, 0, len(environ))
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		if isRepositoryGitEnvironment(name) {
			continue
		}
		clean = append(clean, entry)
	}
	return clean
}

func isRepositoryGitEnvironment(name string) bool {
	switch name {
	case "GIT_ALTERNATE_OBJECT_DIRECTORIES",
		"GIT_CEILING_DIRECTORIES",
		"GIT_COMMON_DIR",
		"GIT_CONFIG",
		"GIT_CONFIG_COUNT",
		"GIT_CONFIG_PARAMETERS",
		"GIT_DIR",
		"GIT_DISCOVERY_ACROSS_FILESYSTEM",
		"GIT_GRAFT_FILE",
		"GIT_IMPLICIT_WORK_TREE",
		"GIT_INDEX_FILE",
		"GIT_INTERNAL_SUPER_PREFIX",
		"GIT_NAMESPACE",
		"GIT_NO_REPLACE_OBJECTS",
		"GIT_OBJECT_DIRECTORY",
		"GIT_PREFIX",
		"GIT_REPLACE_REF_BASE",
		"GIT_SHALLOW_FILE",
		"GIT_WORK_TREE":
		return true
	}
	return strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_")
}

func awaitInput(inputResult <-chan error, done bool, known error) error {
	if done {
		return known
	}
	return <-inputResult
}

func receiveError(channel <-chan error) error {
	select {
	case err := <-channel:
		return err
	default:
		return nil
	}
}

func sendError(channel chan<- error, err error) {
	select {
	case channel <- err:
	default:
	}
}

func closeFiles(files ...*os.File) {
	for _, file := range files {
		if file != nil {
			_ = file.Close()
		}
	}
}

func addRuntimeError(existing, additional error) error {
	if existing == nil {
		return &RuntimeError{Cause: additional}
	}
	var outcome *OutcomeError
	if errors.As(existing, &outcome) {
		return &OutcomeError{State: outcome.State, ExitCode: outcome.ExitCode, Cause: errors.Join(outcome.Cause, additional)}
	}
	var runtime *RuntimeError
	if errors.As(existing, &runtime) {
		return &RuntimeError{Cause: errors.Join(runtime.Cause, additional)}
	}
	return errors.Join(existing, additional)
}

func randomID(prefix string, bytes int) (string, error) {
	buffer := make([]byte, bytes)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("generate %s ID: %w", prefix, err)
	}
	return prefix + "_" + hex.EncodeToString(buffer), nil
}
