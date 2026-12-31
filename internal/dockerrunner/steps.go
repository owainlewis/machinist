package dockerrunner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/ship"
)

// Factory metadata is trusted. Never grant GitHub access solely on the
// name of a step or to arbitrary shell appended to a credentialed command.
var cloneCommand = regexp.MustCompile("^git clone [^;&|<>\n\r()`]+( && git switch [^;&|<>\n\r()`]+)?$")
var detachedCheckout = regexp.MustCompile(`^checkout\.sh[ \t]*\r?\n[ \t]*git checkout --detach ("\$\{MACHINIST_MERGE_SHA:-origin/HEAD\}"|[a-zA-Z0-9][a-zA-Z0-9._/-]*)$`)

func reviewStep(step runner.Step) bool {
	command := strings.Join(strings.Fields(step.Run), " ")
	return step.Gate == nil && step.Trigger == nil && (step.Name == "review" || command == "review.sh" || command == "machinist agent review")
}

func gateStep(step runner.Step) bool {
	command := strings.Join(strings.Fields(step.Run), " ")
	return step.Gate == nil && step.Trigger == nil && (step.Name == "merge-gate" || command == "merge-gate.sh" || command == "machinist agent merge-gate")
}

func remoteStep(step runner.Step) bool {
	if step.Gate != nil || step.Trigger != nil {
		return false
	}
	command := strings.TrimSpace(step.Run)
	switch step.Name {
	case "checkout":
		return command == "checkout.sh" || cloneCommand.MatchString(command) || detachedCheckout.MatchString(command)
	case "publish":
		return command == "publish.sh" || command == "machinist push"
	case "merge":
		words := strings.Fields(command)
		if len(words) > 0 && words[0] == "MACHINIST_AUTO_MERGE=false" {
			words = words[1:]
		}
		if len(words) < 2 || words[0] != "machinist" || words[1] != "merge" || strings.ContainsAny(command, "\r\n") {
			return false
		}
		for _, flag := range words[2:] {
			if flag != "--without-review" && flag != "--require-gate" {
				return false
			}
		}
		return true
	}
	return false
}

type eventStream struct {
	log *runner.StepEvents
	err error
}

func (s *eventStream) append(batch []byte) bool {
	for line := range bytes.Lines(batch) {
		var event runner.Event
		if s.err == nil && json.Unmarshal(line, &event) == nil {
			s.err = s.log.Append(event)
		}
	}
	return true
}

func (c Connector) runSteps(ctx context.Context, request runner.RunRequest, data, token string, timeout time.Duration) runner.RunResult {
	plan, err := runner.PlanSteps(request)
	var triggers []protocol.TriggerRequest
	fail := func(step string, err error) runner.RunResult {
		state := stateFor(ctx)
		if step != "" {
			for i := range plan.Stages {
				if plan.Stages[i].Name == step {
					plan.Stages[i].State = string(state)
					plan.Stages[i].Error = err.Error()
				}
			}
		}
		return runner.RunResult{State: state, FailedStep: step, Error: err.Error(), Stages: plan.Stages, Triggers: triggers}
	}
	if err != nil {
		return fail("", err)
	}
	root := filepath.Join(data, "work", request.RunID)
	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
		return fail("", err)
	}
	// Never reuse a crashed container's writable directories.
	if err := os.Mkdir(root, 0o700); err != nil {
		return fail("", err)
	}
	defer os.RemoveAll(root)
	assets := filepath.Join(root, "assets")
	for _, dir := range []string{"agents", "prompts", "scripts"} {
		if err := os.MkdirAll(filepath.Join(assets, dir), 0o700); err != nil {
			return fail("", err)
		}
	}
	if err := runner.WriteAssets(assets, request); err != nil {
		return fail("", err)
	}
	_, uid, gid := c.containerUser()
	if os.Getuid() == 0 {
		if err := filepath.WalkDir(assets, func(path string, _ os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			return os.Chown(path, uid, gid)
		}); err != nil {
			return fail("", err)
		}
	}
	runDir := filepath.Join(data, "runs", request.RunID)
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return fail("", err)
	}
	log, err := runner.NewStepEvents(filepath.Join(runDir, "events.jsonl"), len(request.Steps))
	if err != nil {
		return fail("", err)
	}
	defer log.Close()
	events := eventStream{log: log}
	var handoff stepHandoff
	var result runner.RunResult
	deadline := time.Now().Add(timeout)
	for i, step := range request.Steps {
		stage := &plan.Stages[i]
		if stage.Outcome == protocol.StageOutcomeResumed {
			continue
		}
		if ctx.Err() != nil {
			return fail(step.Name, ctx.Err())
		}
		one := plan.Select(request, i)
		one.Checkpoint = sandboxCheckpoint(one.Checkpoint, reviewStep(step))
		one.TimeoutMillis = time.Until(deadline).Milliseconds()
		if one.TimeoutMillis <= 0 {
			result = fail(step.Name, errors.New("the run timed out before this step started"))
			result.State = runner.StateTimedOut
			stage.State = string(result.State)
			return result
		}
		scratch := filepath.Join(root, fmt.Sprintf("step-%d", i))
		dirs, user, err := c.prepareRunDirs(root, scratch)
		if err != nil {
			return fail(step.Name, err)
		}
		dirs.Assets = assets
		dirs.ReadOnly = reviewStep(step) || gateStep(step)
		if err := handoff.prepare(ctx, dirs, one, uid, gid); err != nil {
			return fail(step.Name, fmt.Errorf("prepare %s: %w", step.Name, err))
		}
		if err := ctx.Err(); err != nil {
			return fail(step.Name, err)
		}
		name := ContainerName(request.RunID)
		if len(request.Steps) > 1 {
			name += fmt.Sprintf("-step-%d", i)
		}
		result = c.executeStep(ctx, one, dirs, user, token, name, &events)
		// The sandbox cannot speak for a different step or hand over a PR.
		result.Ship = nil
		if len(result.Stages) == 1 {
			name, kind := stage.Name, stage.Kind
			*stage = result.Stages[0]
			stage.Name, stage.Kind = name, kind
		} else {
			stage.State = string(result.State)
			stage.Error = result.Error
		}
		result.Stages = plan.Stages
		if step.Trigger != nil && result.State == runner.StateSucceeded {
			triggers = append(triggers, protocol.TriggerRequest{Step: step.Name, Preset: step.Trigger.Preset, Vars: step.Trigger.Vars})
		}
		result.Triggers = triggers
		if result.State != runner.StateSucceeded {
			result.Checkpoint = sandboxCheckpoint(result.Checkpoint, false)
			if result.FailedStep == "" && result.State != runner.StateWaiting {
				result.FailedStep = step.Name
			}
			return result
		}
		result.Checkpoint = nil
		if err := ctx.Err(); err != nil {
			return fail(step.Name, err)
		}
		if events.err != nil {
			return fail(step.Name, events.err)
		}
		if err := handoff.collect(ctx, dirs, one); err != nil {
			return fail(step.Name, fmt.Errorf("finish %s: %w", step.Name, err))
		}
		if err := os.RemoveAll(scratch); err != nil {
			return fail(step.Name, err)
		}
	}
	result.Ship = handoff.ship
	return result
}

func sandboxCheckpoint(checkpoint *protocol.Checkpoint, freshReview bool) *protocol.Checkpoint {
	if checkpoint == nil {
		return nil
	}
	cp := *checkpoint
	cp.ControlFiles = maps.Clone(cp.ControlFiles)
	// Keep findings for revision, but never persist or resume merge evidence.
	// Drop aliases too on case-insensitive host filesystems.
	maps.DeleteFunc(cp.ControlFiles, func(name, _ string) bool {
		switch strings.ToLower(name) {
		case protocol.ShipFile, ship.GateFile, ship.ReviewFile, "prompt.md":
			return true
		}
		return false
	})
	if body, ok := checkpoint.ControlFiles[ship.ReviewFile]; ok && !freshReview {
		if review, err := ship.ParseReview([]byte(body)); err == nil {
			review.ReviewHeadSHA, review.ReviewBaseSHA = "", ""
			sanitized, _ := json.Marshal(review)
			cp.ControlFiles[ship.ReviewFile] = string(sanitized)
		}
	}
	return &cp
}

// This state lives on the host. The only persistent mount is the worktree.
// Each step gets copies of earlier outputs, never the files we will trust.
type stepHandoff struct {
	files  map[string][]byte
	review *ship.Review
	ship   *protocol.Ship
	before commits
	git    gitWorkspace
}

func (h *stepHandoff) prepare(ctx context.Context, dirs RunDirs, one runner.SandboxStep, uid, gid int) error {
	step := one.Steps[0]
	if step.Name == "checkout" && remoteStep(step) {
		entries, err := os.ReadDir(dirs.Workspace)
		if err != nil {
			return err
		}
		if h.git.config != nil || len(entries) != 0 {
			return errors.New("cannot run checkout again in a used workspace")
		}
	} else if dirs.ReadOnly || remoteStep(step) {
		if err := h.git.secure(dirs.Workspace); err != nil {
			return err
		}
	}
	if reviewStep(step) {
		h.review = nil
		delete(h.files, ship.ReviewFile)
		delete(h.files, ship.GateFile)
		if one.Repository != "" {
			pair, err := h.git.readCommits(ctx, dirs.Workspace, one.RunRequest)
			if err != nil {
				return err
			}
			h.before = pair
		}
	}
	if gateStep(step) {
		delete(h.files, ship.GateFile)
	}
	merging := step.Name == "merge" && remoteStep(step)
	if (merging || gateStep(step)) && h.review != nil && h.review.Verdict == ship.Accepted {
		pair, err := h.git.readCommits(ctx, dirs.Workspace, one.RunRequest)
		if err != nil || pair != h.before {
			return errors.New("workspace changed after review; run a fresh review")
		}
	}
	if merging && h.review != nil {
		body, err := json.Marshal(h.review)
		if err != nil {
			return err
		}
		h.files[ship.ReviewFile] = body
	}
	for name, body := range h.files {
		file := filepath.Join(dirs.Control, name)
		if err := os.WriteFile(file, body, 0o600); err != nil {
			return err
		}
		if os.Getuid() == 0 {
			if err := os.Chown(file, uid, gid); err != nil {
				return err
			}
		}
	}
	return nil
}

func (h *stepHandoff) collect(ctx context.Context, dirs RunDirs, one runner.SandboxStep) error {
	step := one.Steps[0]
	if step.Name == "checkout" && remoteStep(step) {
		if err := h.git.checkout(ctx, dirs.Workspace, one.RunRequest); err != nil {
			return err
		}
	}
	files, err := stepOutputs(dirs.Control)
	if err != nil {
		return err
	}
	if reviewStep(step) && one.Repository != "" {
		pair, err := h.git.readCommits(ctx, dirs.Workspace, one.RunRequest)
		if err != nil {
			return err
		}
		if pair != h.before {
			return errors.New("workspace changed during review")
		}
		body, ok := files[ship.ReviewFile]
		if !ok && pair.head != pair.base {
			return ship.ErrNoReview
		}
		if ok {
			review, err := ship.ParseReview(body)
			if err != nil {
				return err
			}
			review.ReviewHeadSHA, review.ReviewBaseSHA = pair.head, pair.base
			h.review = &review
		}
	}
	if !gateStep(step) {
		delete(files, ship.GateFile)
		if body, ok := h.files[ship.GateFile]; ok {
			files[ship.GateFile] = body
		}
	}
	if h.review != nil {
		// Only the merge command sees the host binding. Revision scripts
		// can still read the original findings, but cannot attest changes.
		review := *h.review
		review.ReviewHeadSHA, review.ReviewBaseSHA = "", ""
		files[ship.ReviewFile], err = json.Marshal(review)
		if err != nil {
			return err
		}
	} else if one.Checkpoint != nil && one.Checkpoint.ControlFiles[ship.ReviewFile] != "" {
		files[ship.ReviewFile] = []byte(one.Checkpoint.ControlFiles[ship.ReviewFile])
	} else {
		delete(files, ship.ReviewFile)
	}
	if step.Name == "merge" && remoteStep(step) {
		if err := h.readReceipt(dirs.Control); err != nil {
			return err
		}
	}
	h.files = files
	return nil
}

func (h *stepHandoff) readReceipt(control string) error {
	body, err := outputFile(control, protocol.ShipFile, protocol.MaxControlFileBytes)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(body) == 0 {
		return nil
	}
	var receipt protocol.Ship
	if err := json.Unmarshal(body, &receipt); err != nil {
		return err
	}
	receipt.ReviewHeadSHA, receipt.ReviewBaseSHA = "", ""
	if h.review != nil {
		receipt.Verdict = h.review.Verdict
		receipt.ReviewHeadSHA, receipt.ReviewBaseSHA = h.before.head, h.before.base
	} else {
		receipt.Verdict = ""
	}
	receipt.Hold = ship.Blocker(true, receipt)
	h.ship = &receipt
	return nil
}

func stepOutputs(control string) (map[string][]byte, error) {
	files := map[string][]byte{}
	entries, err := os.ReadDir(control)
	if err != nil {
		return nil, err
	}
	remaining := protocol.MaxPatchBytes + protocol.MaxControlFileBytes
	for _, entry := range entries {
		name := entry.Name()
		if !protocol.ValidControlFileName(name) || !entry.Type().IsRegular() {
			continue
		}
		switch strings.ToLower(name) {
		case "prompt.md", "agents", "scripts", "prompts", protocol.ShipFile, harness.UsageFile:
			continue
		case ship.GateFile, ship.ReviewFile:
			if name != strings.ToLower(name) {
				continue
			}
		}
		body, err := outputFile(control, name, remaining)
		if err != nil {
			return nil, err
		}
		remaining -= len(body)
		files[name] = body
	}
	return files, nil
}

func outputFile(dir, name string, limit int) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, _, err := openRegularFileInRoot(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if len(body) > limit {
		return nil, fmt.Errorf("step output %s exceeds size limit", name)
	}
	return body, err
}
