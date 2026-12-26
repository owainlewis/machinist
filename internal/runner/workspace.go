package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/owainlewis/machinist/internal/githubauth"
	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
)

const (
	maxControlFile = protocol.MaxControlFileBytes
	defaultSummary = "Every step passed."
)

var (
	varName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	// FilePath is the form of a factory file a run carries.
	FilePath = regexp.MustCompile(`^(agents|prompts|scripts)/[A-Za-z0-9][A-Za-z0-9_.-]*$`)
)

const defaultPath = "/usr/local/bin:/usr/bin:/bin"

// WorkspaceOptions describes the private directory and credentials of one run.
type WorkspaceOptions struct {
	Request     RunRequest
	Root        string
	GitHubToken string
	// Environment is the base environment: the allowlist and the runner's env.
	Environment []string
	// Home is private to the run unless the runner shares the user's login.
	Home string
}

// Workspace is an empty directory, the control directory beside it and the
// complete environment of the steps. The control directory holds prompt.md and
// the factory's agents/, prompts/ and scripts/, and a step can leave result.md there. scripts/ is first on PATH, so a step runs a script by name. It is outside the
// workspace, so a clone into the workspace never commits it.
type Workspace struct {
	Directory   string
	Control     string
	Environment []string
}

// PrepareWorkspace makes an empty workspace and writes the prompt beside it.
// Nothing is cloned: checking out a repository is a step like any other.
func PrepareWorkspace(options WorkspaceOptions) (Workspace, error) {
	request := options.Request
	if err := os.MkdirAll(options.Home, 0o700); err != nil {
		return Workspace{}, err
	}
	var paths [2]string
	for index, name := range []string{"workspace", "control"} {
		directory := filepath.Join(options.Root, name)
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return Workspace{}, err
		}
		canonical, err := filepath.EvalSymlinks(directory)
		if err != nil {
			return Workspace{}, err
		}
		paths[index] = canonical
	}
	workspace := Workspace{Directory: paths[0], Control: paths[1]}
	if err := os.WriteFile(filepath.Join(workspace.Control, "prompt.md"), []byte(request.Prompt), 0o600); err != nil {
		return Workspace{}, err
	}
	if err := writeFiles(workspace.Control, request.Files); err != nil {
		return Workspace{}, err
	}
	environment, err := stepEnvironment(options, workspace.Control)
	if err != nil {
		return Workspace{}, err
	}
	workspace.Environment = environment
	return workspace, nil
}

// writeFiles writes the factory's agents, prompts and scripts. Scripts are executable.
func writeFiles(control string, files map[string]string) error {
	for path, body := range files {
		if !FilePath.MatchString(path) || strings.Contains(path, "..") {
			return fmt.Errorf("invalid factory file %q", path)
		}
		mode := os.FileMode(0o600)
		if strings.HasPrefix(path, "scripts/") {
			mode = 0o700
		}
		target := filepath.Join(control, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(target, []byte(body), mode); err != nil {
			return err
		}
	}
	return nil
}

// withScriptsOnPath puts the factory's scripts first on PATH, and the running
// machinist's own directory last, so a step can call machinist agent-log even
// when machinist is not installed on PATH. When a key is listed twice, a
// process sees the last value.
func withScriptsOnPath(environment []string, control string) []string {
	path := defaultPath
	for _, entry := range environment {
		if value, ok := strings.CutPrefix(entry, "PATH="); ok && value != "" {
			path = value
		}
	}
	path = filepath.Join(control, "scripts") + string(os.PathListSeparator) + path
	if executable, err := os.Executable(); err == nil {
		path += string(os.PathListSeparator) + filepath.Dir(executable)
	}
	return append(environment, "PATH="+path)
}

func stepEnvironment(options WorkspaceOptions, control string) ([]string, error) {
	request := options.Request
	if err := protocol.ValidateBaseBranch(request.BaseBranch); err != nil {
		return nil, err
	}
	environment := append([]string(nil), options.Environment...)
	environment = append(environment,
		"HOME="+options.Home,
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME="+request.GitName, "GIT_COMMITTER_NAME="+request.GitName,
		"GIT_AUTHOR_EMAIL="+request.GitEmail, "GIT_COMMITTER_EMAIL="+request.GitEmail,
		"MACHINIST_JOB_ID="+request.TicketID,
		"MACHINIST_PRESET="+request.Preset,
		"MACHINIST_BRANCH="+request.Branch,
		"MACHINIST_BASE_BRANCH="+request.BaseBranch,
		"MACHINIST_BASE_REF="+protocol.BaseRef(request.BaseBranch),
		"MACHINIST_DIR="+control,
	)
	if request.ParentTicketID != "" {
		environment = append(environment, "MACHINIST_PARENT_JOB_ID="+request.ParentTicketID)
	}
	if request.MergeSHA != "" {
		environment = append(environment, "MACHINIST_MERGE_SHA="+request.MergeSHA)
	}
	environment = withScriptsOnPath(environment, control)
	for _, name := range slices.Sorted(maps.Keys(request.Vars)) {
		if !varName.MatchString(name) {
			return nil, fmt.Errorf("invalid var name %q", name)
		}
		environment = append(environment, "MACHINIST_"+strings.ToUpper(name)+"="+request.Vars[name])
	}
	for _, name := range slices.Sorted(maps.Keys(request.Inputs)) {
		if !varName.MatchString(name) || name == "repo" {
			return nil, fmt.Errorf("invalid input name %q", name)
		}
		value := request.Inputs[name]
		if strings.ContainsRune(value, '\x00') {
			return nil, fmt.Errorf("invalid input value for %q: contains NUL byte", name)
		}
		environment = append(environment, "MACHINIST_INPUT_"+strings.ToUpper(name)+"="+value)
	}
	if request.Repository != "" {
		github, err := githubauth.GitHubEnvironment(options.GitHubToken, request.Repository)
		if err != nil {
			return nil, err
		}
		environment = append(environment, github...)
	}
	return environment, nil
}

// RunSteps runs the steps of a request in order in a prepared workspace. Each
// step is a new process, and only the workspace carries over. A loop step
// repeats its children until the break condition is met or the retries are
// exhausted; its executed children appear in the stages by step path
// (loopName#i:childName). The run ends at the first step that exits non-zero
// or times out. No step can wait for a person. The run timeout covers all
// steps together.
func RunSteps(ctx context.Context, request RunRequest, workspace Workspace, dataDirectory string) RunResult {
	if !ValidRunID(request.RunID) {
		return RunResult{State: StateFailed, Error: fmt.Sprintf("invalid run ID %q", request.RunID)}
	}
	if len(request.Steps) == 0 {
		return RunResult{State: StateFailed, Error: "the preset has no steps"}
	}
	runDirectory := filepath.Join(dataDirectory, "runs", request.RunID)
	if err := createDurableDirectory(runDirectory); err != nil {
		return RunResult{State: StateFailed, Error: fmt.Sprintf("create run directory: %v", err)}
	}
	// Every step appends to one event log, so the sequence numbers stay
	// continuous for the whole run. The reserve is sized for the preset's
	// steps; loop instances append lifecycle events beyond it, which the log
	// always accepts.
	eventLogPath := filepath.Join(runDirectory, "events.jsonl")
	log, err := newEventLogForSteps(eventLogPath, len(request.Steps))
	if err != nil {
		return RunResult{State: StateFailed, Error: err.Error()}
	}
	// The log holds this run's captured step output, so a step can read what
	// earlier steps printed (a guard script diagnosing a failure, say). The
	// step processes are children of the process writing the log, so the path
	// is valid for them on every runner kind.
	workspace.Environment = append(workspace.Environment, "MACHINIST_RUN_LOG="+eventLogPath)

	output := RunResult{State: StateSucceeded}
	// One entry per executed step instance, in run order. Loop steps
	// contribute one entry per executed child; steps the run never reached
	// stay skipped.
	results := make([]protocol.StageResult, 0, len(request.Steps))
	resumeIdx := -1
	resumeIteration := 0
	resumeChildIdx := -1
	checkoutIdx := -1
	if request.ResumeFromStep != "" {
		// A resume target is a bare step name or a loop step path
		// (loopName#i:childName); a path resumes the loop at that point.
		resumeIdx, resumeIteration, resumeChildIdx = resolveResumeStep(request.Steps, request.ResumeFromStep)
		if resumeIdx < 0 {
			_ = log.close()
			return RunResult{State: StateFailed, Error: fmt.Sprintf("resume step %q is not in the preset", request.ResumeFromStep), Stages: results}
		}
		checkoutIdx = stepIndex(request.Steps, "checkout")
	}
	restored := false
	deadline := time.Now().Add(time.Duration(request.TimeoutMillis) * time.Millisecond)
	// stoppedAt is the first top-level step without a stage entry when the
	// run ended before the end of the preset; the full length otherwise.
	stoppedAt := len(request.Steps)
runSteps:
	for index, step := range request.Steps {
		if resumeIdx >= 0 && index < resumeIdx && index != checkoutIdx {
			results = append(results, skippedStep(step, protocol.StageOutcomeResumed))
			continue
		}
		if resumeIdx >= 0 && index == resumeIdx && !restored && resumeIteration == 0 {
			// Only a bare-name resume target restores here, at the resumed step
			// itself before it runs; a loop path resume restores at the top of the
			// loop step in runLoopStep, before its first iteration.
			if restoreErr := restoreCheckpoint(ctx, workspace, request.Checkpoint, request.SeedControlFiles, log); restoreErr != nil {
				output.State = StateFailed
				output.FailedStep = step.Name
				output.Error = fmt.Sprintf("restore checkpoint: %v", restoreErr)
				break runSteps
			}
			restored = true
		}
		if step.Gate != nil {
			outcome := pauseAtGate(ctx, request, step, workspace, log)
			results = append(results, outcome.entry)
			if outcome.entry.State == string(StateWaiting) {
				output.State = StateWaiting
				output.GateStep = step.Name
				output.GateDetails = outcome.details
				output.Checkpoint = outcome.checkpoint
				stoppedAt = index + 1
				break runSteps
			}
			if outcome.entry.State != string(StateSucceeded) {
				output.State = State(outcome.entry.State)
				output.FailedStep = step.Name
				output.Error = fmt.Sprintf("step %s: %s", step.Name, outcome.entry.Error)
				stoppedAt = index + 1
				break runSteps
			}
			continue
		}
		if step.Trigger != nil {
			entry, trigger := triggerEntry(ctx, request, step, log)
			results = append(results, entry)
			if entry.State == string(StateCancelled) {
				output.State = StateCancelled
				output.FailedStep = step.Name
				output.Error = fmt.Sprintf("step %s: %s", step.Name, entry.Error)
				stoppedAt = index + 1
				break runSteps
			}
			output.Triggers = append(output.Triggers, *trigger)
			continue
		}
		if step.IsLoop() {
			var resume *loopResume
			if index == resumeIdx && resumeIteration > 0 {
				resume = &loopResume{iteration: resumeIteration, childIdx: resumeChildIdx, checkpoint: request.Checkpoint}
			}
			loopOut := runLoopStep(ctx, request, step, index, workspace, dataDirectory, log, deadline, resume)
			results = append(results, loopOut.entries...)
			output.Triggers = append(output.Triggers, loopOut.triggers...)
			if loopOut.stopped {
				if loopOut.gate.entry.State == string(StateWaiting) {
					output.State = StateWaiting
					output.GateStep = loopOut.gate.entry.Name
					output.GateDetails = loopOut.gate.details
					output.Checkpoint = loopOut.gate.checkpoint
				} else {
					output.State = loopOut.state
					output.FailedStep = loopOut.failedStep
					output.Error = loopOut.errorText
					output.Report = loopOut.report
					output.Checkpoint = loopOut.checkpoint
				}
				stoppedAt = index + 1
				break runSteps
			}
			continue
		}
		workspace.Environment = freshToken(ctx, request, workspace.Environment)
		beforeResult, _ := readControlFile(workspace.Control, "result.md")
		stderr := &lastLine{}
		result, err := runStep(ctx, request, step, workspace, dataDirectory, log, time.Until(deadline), stderr)
		if result.State == "" {
			result.State = StateFailed
		}
		entry := protocol.StageResult{Name: step.Name, Kind: "step", State: string(result.State), DurationMillis: result.DurationMillis}
		stepUsage(workspace.Control, &entry)
		if result.State != StateSucceeded {
			if err != nil {
				entry.Error = err.Error()
			}
			// A failed step's own last word on stderr is usually why it failed.
			if said := stderr.String(); said != "" && result.State == StateFailed {
				entry.Error = strings.TrimPrefix(entry.Error+": "+said, ": ")
			}
			// Keep an explanation the failing step left in result.md.
			if result.State == StateFailed || result.State == StateTimedOut {
				if summary, readErr := readControlFile(workspace.Control, "result.md"); readErr == nil && summary != "" && summary != beforeResult {
					output.Report = &protocol.Report{Outcome: protocol.OutcomeFailed, Summary: summary, FailedStep: step.Name}
				}
				if canCheckpointStep(request.Steps, index) {
					if cp, cpErr := captureCheckpoint(workspace, request.Branch, request.BaseBranch, step.Name); cpErr != nil {
						entry.Error = strings.TrimPrefix(entry.Error+"; checkpoint capture failed: "+cpErr.Error(), "; ")
					} else {
						output.Checkpoint = cp
					}
				}
			}
			results = append(results, entry)
			output.State = result.State
			output.FailedStep = step.Name
			output.Error = fmt.Sprintf("step %s: %s", step.Name, entry.Error)
			stoppedAt = index + 1
			break runSteps
		}
		results = append(results, entry)
		if resumeIdx >= 0 && index == checkoutIdx && index < resumeIdx && !restored && resumeIteration == 0 {
			// Same for a bare-name resume target that resumes after checkout: the
			// checkpoint's control files are back before the resumed step runs.
			// A loop path resume restores at the top of the loop step in
			// runLoopStep, before its first iteration.
			if restoreErr := restoreCheckpoint(ctx, workspace, request.Checkpoint, request.SeedControlFiles, log); restoreErr != nil {
				output.State = StateFailed
				output.FailedStep = request.Steps[resumeIdx].Name
				output.Error = fmt.Sprintf("restore checkpoint: %v", restoreErr)
				stoppedAt = index + 1
				break runSteps
			}
			restored = true
		}
	}
	for j := stoppedAt; j < len(request.Steps); j++ {
		results = append(results, skippedStep(request.Steps[j], ""))
	}
	if output.State == StateSucceeded && output.Report == nil {
		output.Report, err = finalReport(workspace.Control)
		if err != nil {
			output.State, output.Error = StateFailed, err.Error()
		}
	}
	if err := log.close(); err != nil && output.Error == "" {
		output.Error = err.Error()
	}
	output.Stages = results
	output.Patch = savedPatch(workspace.Control)
	if output.State == StateSucceeded {
		output.Ship = handedOver(workspace.Control)
	}
	return output
}

// skippedStep is the stage entry of a step the run never reached. outcome is
// StageOutcomeResumed when the run resumed past it.
func skippedStep(step Step, outcome string) protocol.StageResult {
	kind := "step"
	switch {
	case step.Gate != nil:
		kind = "gate"
	case step.Trigger != nil:
		kind = "trigger"
	}
	return protocol.StageResult{Name: step.Name, Kind: kind, State: protocol.StageSkipped, Outcome: outcome}
}

// gateOutcome is what a gate step produced: its stage entry, and on a pause
// the details file body and the captured checkpoint.
type gateOutcome struct {
	entry      protocol.StageResult
	details    string
	checkpoint *protocol.Checkpoint
}

// pauseAtGate runs one gate step: it checks cancellation, logs the start,
// reads the gate's details file, and captures a checkpoint so the run can
// resume at the gate. step.Name is the gate's display name, a step path when
// the gate is a loop child. extraControlFiles are names saved in the checkpoint
// besides the details file, such as a loop's break_when file. A cancelled or
// broken gate fails the entry.
func pauseAtGate(ctx context.Context, request RunRequest, step Step, workspace Workspace, log *eventLog, extraControlFiles ...string) gateOutcome {
	out := gateOutcome{entry: protocol.StageResult{Name: step.Name, Kind: "gate"}}
	if errors.Is(ctx.Err(), context.Canceled) {
		out.entry.State = string(StateCancelled)
		out.entry.Error = "run cancelled"
		return out
	}
	_ = log.append("step.started", "", "name="+step.Name)
	var extraFiles []string
	if step.Gate.Details != "" {
		if !protocol.ValidControlFileName(step.Gate.Details) {
			out.entry.State = string(StateFailed)
			out.entry.Error = fmt.Sprintf("invalid gate details filename %q", step.Gate.Details)
			return out
		}
		var readErr error
		out.details, readErr = readControlFile(workspace.Control, step.Gate.Details)
		if readErr != nil {
			out.entry.State = string(StateFailed)
			out.entry.Error = fmt.Sprintf("read gate details %s: %v", step.Gate.Details, readErr)
			return out
		}
		extraFiles = append(extraFiles, step.Gate.Details)
	}
	// Outside the details block: a gate with no details file still saves them.
	extraFiles = append(extraFiles, extraControlFiles...)
	cp, cpErr := captureCheckpoint(workspace, request.Branch, request.BaseBranch, step.Name, extraFiles...)
	if cpErr != nil {
		out.entry.State = string(StateFailed)
		if errors.Is(cpErr, errCheckpointTooLarge) {
			out.entry.Error = fmt.Sprintf("cannot pause at gate %s: workspace checkpoint exceeds the %d MiB limit (%v)", step.Name, protocol.MaxPatchBytes>>20, cpErr)
		} else {
			out.entry.Error = fmt.Sprintf("cannot pause at gate %s: capture workspace checkpoint: %v", step.Name, cpErr)
		}
		return out
	}
	out.entry.State = protocol.StageWaiting
	out.checkpoint = cp
	return out
}

// triggerEntry runs one trigger step and returns its stage entry and the
// trigger request it recorded, or a nil request when the run was cancelled
// before the trigger fired.
func triggerEntry(ctx context.Context, request RunRequest, step Step, log *eventLog) (protocol.StageResult, *protocol.TriggerRequest) {
	entry := protocol.StageResult{Name: step.Name, Kind: "trigger"}
	if errors.Is(ctx.Err(), context.Canceled) {
		entry.State = string(StateCancelled)
		entry.Error = "run cancelled"
		return entry, nil
	}
	_ = log.append("step.started", "", "name="+step.Name)
	intent := fmt.Sprintf("Trigger preset %s", step.Trigger.Preset)
	if len(step.Trigger.Vars) > 0 {
		parts := make([]string, 0, len(step.Trigger.Vars))
		for _, k := range slices.Sorted(maps.Keys(step.Trigger.Vars)) {
			parts = append(parts, fmt.Sprintf("%s=%s", k, step.Trigger.Vars[k]))
		}
		intent += " (" + strings.Join(parts, ", ") + ")"
	}
	_ = log.appendOutput("stdout", []byte(intent+"\n"))
	_ = log.append("step.trigger", "", intent)
	var vars map[string]string
	if len(step.Trigger.Vars) > 0 {
		vars = maps.Clone(step.Trigger.Vars)
	}
	entry.State = string(StateSucceeded)
	return entry, &protocol.TriggerRequest{
		Step:   step.Name,
		Preset: step.Trigger.Preset,
		Vars:   vars,
	}
}

// handedOver is the pull request a step handed to the control plane in
// protocol.ShipFile, or nil. A file that is not valid hands over nothing, so
// the pull request stays open for a person.
func handedOver(control string) *protocol.Ship {
	body, err := readControlFile(control, protocol.ShipFile)
	if err != nil || body == "" {
		return nil
	}
	var request protocol.Ship
	if json.Unmarshal([]byte(body), &request) != nil {
		return nil
	}
	return &request
}

// savedPatch is the change a step saved in the control directory because it
// could not push it, or nil. The workspace is removed after the run, so this is
// the only copy. A patch over protocol.MaxPatchBytes, or one that is not a
// regular file, is not kept.
func savedPatch(control string) []byte {
	path := filepath.Join(control, protocol.PatchFile)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > protocol.MaxPatchBytes {
		return nil
	}
	body, err := os.ReadFile(path)
	if err != nil || len(body) > protocol.MaxPatchBytes {
		return nil
	}
	return body
}

// stepUsage reads what the step's agent reported, which machinist agent
// leaves in the control directory: its tokens and cost, and the agent,
// harness and model that ran. It removes the file so the next step starts
// without it. A missing or unreadable file reports none.
func stepUsage(control string, entry *protocol.StageResult) {
	body, err := readControlFile(control, harness.UsageFile)
	_ = os.Remove(filepath.Join(control, harness.UsageFile))
	if err != nil || body == "" {
		return
	}
	var usage harness.Usage
	if json.Unmarshal([]byte(body), &usage) != nil {
		return
	}
	entry.Agents = usage.Agents
	if usage.Tokens < 0 || usage.Cost < 0 || (usage.Tokens == 0 && usage.Cost == 0) {
		return
	}
	entry.Tokens, entry.CostUnknown = &usage.Tokens, usage.CostUnknown
	// A harness that reports no cost leaves it unknown, not free.
	if usage.Cost > 0 || !usage.CostUnknown {
		entry.Cost = &usage.Cost
	}
}

// finalReport is the run's result: result.md, or a plain summary.
func finalReport(directory string) (*protocol.Report, error) {
	summary, err := readControlFile(directory, "result.md")
	if err != nil {
		return nil, err
	}
	if summary == "" {
		summary = defaultSummary
	}
	return &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: summary}, nil
}

// readControlFile reads a file a step left for Machinist. A missing file is empty.
func readControlFile(directory, name string) (string, error) {
	path := filepath.Join(directory, name)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", name)
	}
	if info.Size() > maxControlFile {
		return "", fmt.Errorf("%s is larger than %d bytes", name, maxControlFile)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(body)), nil
}

// runStep starts one step with sh -c and waits for it. The step gets the
// prompt on stdin too, so a command such as claude -p can read it there.
// freshToken swaps a new GitHub token into the step environment, when the
// run's token came from the control plane and it can make another. If it
// cannot, the step keeps the token it had, which may still be valid.
func freshToken(ctx context.Context, request RunRequest, environment []string) []string {
	if request.GitHubToken == "" || request.RefreshToken == nil {
		return environment
	}
	token, err := request.RefreshToken(ctx)
	if err != nil || token == "" || strings.ContainsAny(token, "\r\n\x00") {
		return environment
	}
	fresh := make([]string, len(environment))
	for index, entry := range environment {
		switch {
		case strings.HasPrefix(entry, "GH_TOKEN="):
			entry = "GH_TOKEN=" + token
		case strings.HasPrefix(entry, "GITHUB_TOKEN="):
			entry = "GITHUB_TOKEN=" + token
		}
		fresh[index] = entry
	}
	return fresh
}

// stepOverrideEnvironment builds a step's environment from the workspace base,
// replacing any inherited MACHINIST_HARNESS or MACHINIST_MODEL with the step's
// own overrides (or omitting them when unset).
func stepOverrideEnvironment(base []string, step Step) []string {
	env := make([]string, 0, len(base)+2)
	for _, entry := range base {
		if strings.HasPrefix(entry, "MACHINIST_HARNESS=") || strings.HasPrefix(entry, "MACHINIST_MODEL=") {
			continue
		}
		env = append(env, entry)
	}
	if step.Harness != "" {
		env = append(env, "MACHINIST_HARNESS="+step.Harness)
	}
	if step.Model != "" {
		env = append(env, "MACHINIST_MODEL="+step.Model)
	}
	return env
}

func runStep(ctx context.Context, request RunRequest, step Step, workspace Workspace, dataDirectory string, log *eventLog, remaining time.Duration, stderr io.Writer) (Result, error) {
	if remaining <= 0 {
		return Result{State: StateTimedOut}, errors.New("the run timed out before this step started")
	}
	timeout := remaining
	if step.TimeoutMillis > 0 {
		timeout = min(timeout, time.Duration(step.TimeoutMillis)*time.Millisecond)
	}
	idle := DefaultIdleTimeout
	if step.IdleTimeoutMillis > 0 {
		idle = time.Duration(step.IdleTimeoutMillis) * time.Millisecond
	}
	if idle >= timeout {
		idle = 0
	}
	if err := log.append("step.started", "", "name="+step.Name); err != nil {
		return Result{}, err
	}
	return Execute(ctx, Options{
		Environment:   stepOverrideEnvironment(workspace.Environment, step),
		Prompt:        request.Prompt,
		RunID:         request.RunID,
		Command:       Command{Name: step.Name, Args: []string{"sh", "-e", "-c", step.Run}, Timeout: timeout, IdleTimeout: idle},
		Directory:     workspace.Directory,
		DataDirectory: dataDirectory,
		Stdout:        io.Discard,
		Stderr:        stderr,
		log:           log,
	})
}

const (
	// lastLineKept is how much of a step's stderr is kept to find its last line.
	lastLineKept = 4096
	// lastLineShown caps the last line a failed step's error carries.
	lastLineShown = 300
)

// lastLine keeps the end of what a step writes, so a failed step's error can
// carry the last line it wrote.
type lastLine struct {
	mu   sync.Mutex
	tail []byte
}

func (l *lastLine) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tail = append(l.tail, p...)
	if extra := len(l.tail) - lastLineKept; extra > 0 {
		l.tail = append(l.tail[:0], l.tail[extra:]...)
	}
	return len(p), nil
}

// String is the last line that is not blank, or "" when there is none. A long
// line keeps its end, where a message usually says what went wrong.
func (l *lastLine) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	text := strings.TrimRight(string(l.tail), " \t\r\n")
	if index := strings.LastIndexByte(text, '\n'); index >= 0 {
		text = text[index+1:]
	}
	text = strings.TrimSpace(text)
	if len(text) > lastLineShown {
		text = "…" + strings.ToValidUTF8(text[len(text)-lastLineShown:], "")
	}
	return text
}
