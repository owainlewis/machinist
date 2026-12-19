package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
)

const checkpointCommandTimeout = 30 * time.Second

var (
	errCheckpointTooLarge  = errors.New("checkpoint exceeds maximum size")
	defaultCheckpointBases = []string{"origin/HEAD", "refs/remotes/origin/main", "refs/remotes/origin/master"}
	validGitSHA            = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)
)

// canCheckpointStep reports whether a failure at failedIndex can save a
// resumable checkpoint: at least one earlier step must have succeeded, and if
// the preset has a checkout step, the failed step must come after checkout.
func canCheckpointStep(steps []Step, failedIndex int) bool {
	if failedIndex <= 0 || failedIndex >= len(steps) {
		return false
	}
	for index, step := range steps {
		if step.Name == "checkout" {
			return failedIndex > index
		}
	}
	return true
}

func stepIndex(steps []Step, name string) int {
	for index, step := range steps {
		if step.Name == name {
			return index
		}
	}
	return -1
}

// captureCheckpoint snapshots git commits beyond the remote base, uncommitted
// working tree changes, and $MACHINIST_DIR control files (plus any extra
// filenames such as a gate's details file). Returns an error if any required
// file or git snapshot fails, or if the total checkpoint exceeds
// protocol.MaxPatchBytes.
func captureCheckpoint(workspace Workspace, branch, baseBranch, failedStep string, extraControlFiles ...string) (*protocol.Checkpoint, error) {
	ctx, cancel := context.WithTimeout(context.Background(), checkpointCommandTimeout)
	defer cancel()

	cp := &protocol.Checkpoint{FailedStep: failedStep}
	files, err := readCheckpointControlFiles(workspace.Control, extraControlFiles...)
	if err != nil {
		return nil, err
	}
	if len(files) > 0 {
		cp.ControlFiles = files
	}

	env := checkpointGitEnv(workspace.Environment)
	if isGitWorkTree(ctx, workspace.Directory, env) {
		headSHA, err := gitStdout(ctx, workspace.Directory, env, "rev-parse", "--verify", "HEAD")
		if err != nil {
			return nil, fmt.Errorf("read git HEAD: %w", err)
		}
		if headSHA == "" {
			return nil, errors.New("read git HEAD: empty commit SHA")
		}
		cp.HeadSHA = headSHA
		baseRef, baseSHA, patch, err := captureCommitPatch(ctx, workspace, env, branch, baseBranch)
		if err != nil {
			return nil, err
		}
		cp.BaseRef = baseRef
		if len(patch) > 0 {
			cp.Patch = patch
			cp.BaseSHA = baseSHA
		} else {
			cp.BaseSHA = headSHA
		}
		worktree, err := captureWorktreePatch(ctx, workspace.Directory, env)
		if err != nil {
			return nil, err
		}
		if len(worktree) > 0 {
			cp.Worktree = worktree
		}
	}

	if cp.SizeBytes() > protocol.MaxPatchBytes {
		return nil, fmt.Errorf("%w (%d bytes; limit is %d bytes)", errCheckpointTooLarge, cp.SizeBytes(), protocol.MaxPatchBytes)
	}
	return cp, nil
}

// restoreCheckpoint restores control files and applies any saved git commit
// patch and uncommitted worktree diff into workspace, then writes seed, the
// run's seeded control files, over the restored ones.
func restoreCheckpoint(ctx context.Context, workspace Workspace, checkpoint *protocol.Checkpoint, seed map[string]string, log *eventLog) error {
	if checkpoint == nil {
		return seedControlFiles(workspace, seed)
	}
	if err := restoreSavedCheckpoint(ctx, workspace, checkpoint, log); err != nil {
		return err
	}
	return seedControlFiles(workspace, seed)
}

// seedControlFiles writes seed into the workspace's control directory, each
// name validated and each body within the control file size cap.
func seedControlFiles(workspace Workspace, seed map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(seed)) {
		if !protocol.ValidControlFileName(name) {
			return fmt.Errorf("invalid control file name %q", name)
		}
		if len(seed[name]) > maxControlFile {
			return fmt.Errorf("%s is larger than %d bytes", name, maxControlFile)
		}
		if err := os.WriteFile(filepath.Join(workspace.Control, name), []byte(seed[name]), 0o600); err != nil {
			return fmt.Errorf("write control file %s: %w", name, err)
		}
	}
	return nil
}

func restoreSavedCheckpoint(ctx context.Context, workspace Workspace, checkpoint *protocol.Checkpoint, log *eventLog) error {
	restoredFiles := 0
	for _, name := range slices.Sorted(maps.Keys(checkpoint.ControlFiles)) {
		if !slices.Contains(protocol.CheckpointControlFiles, name) && !protocol.ValidControlFileName(name) {
			continue
		}
		target := filepath.Join(workspace.Control, name)
		if err := os.WriteFile(target, []byte(checkpoint.ControlFiles[name]), 0o600); err != nil {
			return fmt.Errorf("restore control file %s: %w", name, err)
		}
		restoredFiles++
	}

	needsGit := len(checkpoint.Patch) > 0 || len(checkpoint.Worktree) > 0 || checkpoint.BaseSHA != "" || checkpoint.BaseRef != ""
	if !needsGit {
		if log != nil && restoredFiles > 0 {
			_ = log.append("checkpoint.restored", "", fmt.Sprintf("files=%d", restoredFiles))
		}
		return nil
	}

	cmdCtx, cancel := context.WithTimeout(ctx, checkpointCommandTimeout)
	defer cancel()

	env := checkpointGitEnv(workspace.Environment)
	if !isGitWorkTree(cmdCtx, workspace.Directory, env) {
		return errors.New("workspace is not a git repository")
	}

	appliedCommits := false
	currentHead, err := gitStdout(cmdCtx, workspace.Directory, env, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return fmt.Errorf("read workspace HEAD: %w", err)
	}
	if checkpoint.HeadSHA == "" || currentHead != checkpoint.HeadSHA {
		switch {
		case checkpoint.BaseSHA != "":
			baseSHA, err := resolveRestoreBaseSHA(cmdCtx, workspace.Directory, env, checkpoint.BaseSHA)
			if err != nil {
				return fmt.Errorf("resolve checkpoint base commit %s: %w", checkpoint.BaseSHA, err)
			}
			if baseSHA != "" && currentHead != baseSHA {
				if err := runGitWithInput(cmdCtx, workspace.Directory, env, nil, "reset", "--hard", baseSHA); err != nil {
					return fmt.Errorf("reset branch to %s: %w", checkpoint.BaseSHA, err)
				}
			}
		case checkpoint.BaseRef != "":
			baseSHA, err := resolveRestoreBase(cmdCtx, workspace.Directory, env, checkpoint.BaseRef)
			if err != nil {
				return fmt.Errorf("resolve checkpoint base %s: %w", checkpoint.BaseRef, err)
			}
			if baseSHA != "" && currentHead != baseSHA {
				if err := runGitWithInput(cmdCtx, workspace.Directory, env, nil, "reset", "--hard", baseSHA); err != nil {
					return fmt.Errorf("reset branch to %s: %w", checkpoint.BaseRef, err)
				}
			}
		}
		if len(checkpoint.Patch) > 0 {
			if err := runGitWithInput(cmdCtx, workspace.Directory, env, checkpoint.Patch, "am", "--3way"); err != nil {
				_ = runGitWithInput(cmdCtx, workspace.Directory, env, nil, "am", "--abort")
				return fmt.Errorf("apply checkpoint commits: %w", err)
			}
			appliedCommits = true
		}
	}

	appliedWorktree := false
	if len(checkpoint.Worktree) > 0 {
		if err := runGitWithInput(cmdCtx, workspace.Directory, env, checkpoint.Worktree, "apply", "--whitespace=nowarn"); err != nil {
			return fmt.Errorf("apply checkpoint uncommitted changes: %w", err)
		}
		appliedWorktree = true
	}

	if log != nil {
		_ = log.append("checkpoint.restored", "", fmt.Sprintf("commits=%t worktree=%t files=%d", appliedCommits, appliedWorktree, restoredFiles))
	}
	return nil
}

func readCheckpointControlFiles(control string, extraFiles ...string) (map[string]string, error) {
	files := map[string]string{}
	for _, name := range protocol.CheckpointControlFiles {
		path := filepath.Join(control, name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > maxControlFile {
			continue
		}
		body, err := os.ReadFile(path)
		if err != nil || len(body) == 0 {
			continue
		}
		files[name] = string(body)
	}
	for _, name := range extraFiles {
		if name == "" {
			continue
		}
		if !protocol.ValidControlFileName(name) {
			return nil, fmt.Errorf("invalid control file name %q", name)
		}
		if _, exists := files[name]; exists {
			continue
		}
		path := filepath.Join(control, name)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("stat %s: %w", name, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", name)
		}
		if info.Size() > maxControlFile {
			return nil, fmt.Errorf("%s is larger than %d bytes", name, maxControlFile)
		}
		if info.Size() == 0 {
			continue
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		if len(body) > 0 {
			files[name] = string(body)
		}
	}
	return files, nil
}

func checkpointGitEnv(base []string) []string {
	env := SanitizedEnvironment(base)
	hasAuthorName, hasAuthorEmail := false, false
	hasCommitterName, hasCommitterEmail := false, false
	for _, entry := range env {
		switch {
		case strings.HasPrefix(entry, "GIT_AUTHOR_NAME="):
			hasAuthorName = strings.TrimPrefix(entry, "GIT_AUTHOR_NAME=") != ""
		case strings.HasPrefix(entry, "GIT_AUTHOR_EMAIL="):
			hasAuthorEmail = strings.TrimPrefix(entry, "GIT_AUTHOR_EMAIL=") != ""
		case strings.HasPrefix(entry, "GIT_COMMITTER_NAME="):
			hasCommitterName = strings.TrimPrefix(entry, "GIT_COMMITTER_NAME=") != ""
		case strings.HasPrefix(entry, "GIT_COMMITTER_EMAIL="):
			hasCommitterEmail = strings.TrimPrefix(entry, "GIT_COMMITTER_EMAIL=") != ""
		}
	}
	if !hasAuthorName {
		env = append(env, "GIT_AUTHOR_NAME=machinist")
	}
	if !hasAuthorEmail {
		env = append(env, "GIT_AUTHOR_EMAIL=machinist@localhost")
	}
	if !hasCommitterName {
		env = append(env, "GIT_COMMITTER_NAME=machinist")
	}
	if !hasCommitterEmail {
		env = append(env, "GIT_COMMITTER_EMAIL=machinist@localhost")
	}
	return env
}

func isGitWorkTree(ctx context.Context, dir string, env []string) bool {
	out, err := gitStdout(ctx, dir, env, "rev-parse", "--is-inside-work-tree")
	return err == nil && out == "true"
}

func isGitAncestor(ctx context.Context, dir string, env []string, ancestor, descendant string) (bool, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", "merge-base", "--is-ancestor", ancestor, descendant)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	msg := strings.TrimSpace(stderr.String())
	if msg == "" {
		msg = err.Error()
	}
	return false, errors.New(msg)
}

func resolveCheckpointBase(ctx context.Context, dir string, env []string, branch, baseBranch string) (string, error) {
	// If the job's branch already exists on origin and is an ancestor of HEAD,
	// only capture commits beyond origin/<branch> so checkout + git am fast-forwards
	// cleanly without replaying commits already on the remote branch.
	if branch != "" {
		remoteBranch := "refs/remotes/origin/" + branch
		if _, err := gitStdout(ctx, dir, env, "rev-parse", "--verify", remoteBranch); err == nil {
			isAncestor, err := isGitAncestor(ctx, dir, env, remoteBranch, "HEAD")
			if err != nil {
				return "", err
			}
			if isAncestor {
				return remoteBranch, nil
			}
		}
	}
	if baseBranch != "" {
		for _, candidate := range []string{protocol.BaseRef(baseBranch), "refs/remotes/origin/" + baseBranch} {
			if _, err := gitStdout(ctx, dir, env, "rev-parse", "--verify", candidate); err == nil {
				return candidate, nil
			}
		}
	}
	for _, candidate := range defaultCheckpointBases {
		if _, err := gitStdout(ctx, dir, env, "rev-parse", "--verify", candidate); err == nil {
			return candidate, nil
		}
	}
	return "", nil
}

func resolveRestoreBaseSHA(ctx context.Context, dir string, env []string, baseSHA string) (string, error) {
	if !validGitSHA.MatchString(baseSHA) {
		return "", fmt.Errorf("invalid base commit %q", baseSHA)
	}
	if sha, err := gitStdout(ctx, dir, env, "rev-parse", "--verify", baseSHA+"^{commit}"); err == nil && sha != "" {
		return sha, nil
	}
	// When restoring into a shallow checkout after origin/HEAD advanced, the
	// pinned base commit may not be present locally yet. Fetch it from origin.
	fetchErr := runGitWithInput(ctx, dir, env, nil, "fetch", "--no-tags", "--depth=1", "origin", baseSHA)
	if fetchErr != nil {
		if shallow, err := gitStdout(ctx, dir, env, "rev-parse", "--is-shallow-repository"); err == nil && shallow == "true" {
			_ = runGitWithInput(ctx, dir, env, nil, "fetch", "--no-tags", "--unshallow", "origin")
		} else {
			_ = runGitWithInput(ctx, dir, env, nil, "fetch", "--no-tags", "origin")
		}
	}
	if sha, err := gitStdout(ctx, dir, env, "rev-parse", "--verify", baseSHA+"^{commit}"); err == nil && sha != "" {
		return sha, nil
	}
	if fetchErr != nil {
		return "", fmt.Errorf("fetch base commit %s from origin: %w", baseSHA, fetchErr)
	}
	return "", fmt.Errorf("cannot resolve base commit %q", baseSHA)
}

func resolveRestoreBase(ctx context.Context, dir string, env []string, baseRef string) (string, error) {
	if baseRef == "" || strings.HasPrefix(baseRef, "-") || strings.ContainsAny(baseRef, " \t\r\n\x00") {
		return "", fmt.Errorf("invalid base ref %q", baseRef)
	}
	if sha, err := gitStdout(ctx, dir, env, "rev-parse", "--verify", baseRef+"^{commit}"); err == nil && sha != "" {
		return sha, nil
	}
	if slices.Contains(defaultCheckpointBases, baseRef) {
		for _, candidate := range defaultCheckpointBases {
			if sha, err := gitStdout(ctx, dir, env, "rev-parse", "--verify", candidate+"^{commit}"); err == nil && sha != "" {
				return sha, nil
			}
		}
	}
	return "", fmt.Errorf("cannot resolve base ref %q", baseRef)
}

func resolveCheckpointBaseSHA(ctx context.Context, dir string, env []string, base string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", "merge-base", base, "HEAD")
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		if sha := strings.TrimSpace(stdout.String()); sha != "" {
			return sha, nil
		}
	} else {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			msg := strings.TrimSpace(stderr.String())
			if msg == "" {
				msg = err.Error()
			}
			return "", errors.New(msg)
		}
	}
	return gitStdout(ctx, dir, env, "rev-parse", "--verify", base+"^{commit}")
}

func captureCommitPatch(ctx context.Context, workspace Workspace, env []string, branch, baseBranch string) (string, string, []byte, error) {
	base, err := resolveCheckpointBase(ctx, workspace.Directory, env, branch, baseBranch)
	if err != nil {
		return "", "", nil, err
	}
	if base == "" {
		if saved := savedPatch(workspace.Control); len(saved) > 0 {
			return "", "", saved, nil
		}
		return "", "", nil, nil
	}
	baseSHA, err := resolveCheckpointBaseSHA(ctx, workspace.Directory, env, base)
	if err != nil {
		return "", "", nil, err
	}
	ahead, err := gitStdout(ctx, workspace.Directory, env, "rev-list", "--count", base+"..HEAD")
	if err != nil {
		return "", "", nil, err
	}
	if ahead == "" || ahead == "0" {
		return base, baseSHA, nil, nil
	}
	if base == protocol.BaseRef(baseBranch) {
		if saved := savedPatch(workspace.Control); len(saved) > 0 {
			return base, baseSHA, saved, nil
		}
	}
	commitRange := base + "..HEAD"
	merges, err := gitStdout(ctx, workspace.Directory, env, "rev-list", "--merges", "--count", commitRange)
	if err != nil {
		return "", "", nil, err
	}
	if merges != "0" {
		commitRange, err = squashCheckpointRange(ctx, workspace.Directory, env, base)
		if err != nil {
			return "", "", nil, err
		}
	}
	patch, err := gitStdoutLimited(ctx, workspace.Directory, env, protocol.MaxPatchBytes, "format-patch", "--stdout", "--binary", commitRange)
	if err != nil {
		return "", "", nil, err
	}
	return base, baseSHA, patch, nil
}

func squashCheckpointRange(ctx context.Context, dir string, env []string, base string) (string, error) {
	fork, err := gitStdout(ctx, dir, env, "merge-base", base, "HEAD")
	if err != nil {
		return "", err
	}
	message, err := gitStdout(ctx, dir, env, "log", "--reverse", "--no-merges", "--format=%B", base+"..HEAD")
	if err != nil {
		return "", err
	}
	if message == "" {
		if message, err = gitStdout(ctx, dir, env, "log", "-1", "--format=%B", "HEAD"); err != nil {
			return "", err
		}
	}
	author, err := gitStdout(ctx, dir, env, "log", "-1", "--format=%an%x00%ae", "HEAD")
	if err != nil {
		return "", err
	}
	name, email, _ := strings.Cut(author, "\x00")
	commit, err := gitStdout(ctx, dir, env, "-c", "user.name="+name, "-c", "user.email="+email,
		"commit-tree", "HEAD^{tree}", "-p", fork, "-m", message)
	if err != nil {
		return "", err
	}
	return fork + ".." + commit, nil
}

func captureWorktreePatch(ctx context.Context, dir string, env []string) ([]byte, error) {
	status, err := gitStdout(ctx, dir, env, "status", "--porcelain")
	if err != nil || status == "" {
		return nil, err
	}
	tmpDir, err := os.MkdirTemp("", "machinist-checkpoint-idx-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	indexEnv := append(append([]string(nil), env...), "GIT_INDEX_FILE="+filepath.Join(tmpDir, "index"))
	if _, err := gitStdout(ctx, dir, indexEnv, "read-tree", "HEAD"); err != nil {
		return nil, err
	}
	if _, err := gitStdout(ctx, dir, indexEnv, "add", "-A"); err != nil {
		return nil, err
	}
	return gitStdoutLimited(ctx, dir, indexEnv, protocol.MaxPatchBytes, "diff", "--cached", "--binary", "HEAD")
}

func gitStdout(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New(msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}

type boundedBuffer struct {
	limit    int
	buf      bytes.Buffer
	exceeded bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.exceeded || b.buf.Len()+len(p) > b.limit {
		b.exceeded = true
		return 0, errCheckpointTooLarge
	}
	return b.buf.Write(p)
}

func gitStdoutLimited(ctx context.Context, dir string, env []string, limit int, args ...string) ([]byte, error) {
	stdout := &boundedBuffer{limit: limit}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if stdout.exceeded {
		return nil, errCheckpointTooLarge
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, errors.New(msg)
	}
	return stdout.buf.Bytes(), nil
}

func runGitWithInput(ctx context.Context, dir string, env []string, input []byte, args ...string) error {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = env
	if len(input) > 0 {
		cmd.Stdin = bytes.NewReader(input)
	}
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return errors.New(msg)
	}
	return nil
}
