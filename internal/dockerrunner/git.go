package dockerrunner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
)

type commits struct{ head, base string }

type gitWorkspace struct {
	config      []byte
	exclude     []byte
	base        string
	defaultBase string
}

// Pin configuration and remote refs while the checkout is still trusted.
// A later step must not redirect the publisher, install hooks, change the
// comparison base or supply Git configuration to a host process.
func (g *gitWorkspace) checkout(ctx context.Context, dir string, request runner.RunRequest) error {
	if _, err := os.Lstat(filepath.Join(dir, ".git")); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	config, err := outputFile(dir, ".git/config", protocol.MaxControlFileBytes)
	if err != nil {
		return err
	}
	g.config = append(config, []byte("\n[core]\n\thooksPath = /dev/null\n\tfsmonitor = false\n")...)
	g.exclude, err = outputFile(dir, ".git/info/exclude", protocol.MaxControlFileBytes)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := g.secure(dir); err != nil {
		return err
	}
	g.base, _ = git(ctx, dir, "rev-parse", "--verify", "refs/remotes/"+protocol.BaseRef(request.BaseBranch)+"^{commit}")
	g.defaultBase, _ = git(ctx, dir, "rev-parse", "--verify", "refs/remotes/origin/HEAD^{commit}")
	return nil
}

func (g *gitWorkspace) secure(dir string) error {
	metadata := filepath.Join(dir, ".git")
	info, err := os.Lstat(metadata)
	if errors.Is(err, os.ErrNotExist) && g.config == nil {
		return nil
	}
	if err != nil || !info.IsDir() || g.config == nil {
		return errors.New("expected a Git directory from trusted checkout")
	}
	// Git follows symlinks and alternate object stores outside the worktree.
	// Inspect the tree only between containers, with no concurrent writer.
	err = filepath.WalkDir(metadata, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(metadata, path)
		if err != nil {
			return err
		}
		switch strings.ToLower(filepath.ToSlash(rel)) {
		case "commondir", "config.worktree", "info/grafts", "info/attributes", "info/sparse-checkout", "shallow",
			"objects/info/alternates", "objects/info/http-alternates", "refs/replace", "modules":
			return fmt.Errorf("unsupported Git metadata %q", rel)
		}
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return fmt.Errorf("unsafe Git metadata %q", rel)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := restoreGitFile(dir, "config", g.config); err != nil {
		return err
	}
	return restoreGitFile(dir, "info/exclude", g.exclude)
}

// Replace, never truncate, an agent-controlled path (including hardlinks).
// A nil snapshot means the file did not exist at checkout.
func restoreGitFile(dir, name string, snapshot []byte) error {
	target := filepath.Join(dir, ".git", name)
	if snapshot == nil {
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dir), "git-metadata-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(snapshot); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), target)
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	return gitWithIndex(ctx, dir, "", args...)
}

func gitWithIndex(ctx context.Context, dir, index string, args ...string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if canonical, err := filepath.EvalSymlinks(dir); err == nil {
		dir = canonical
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_OPTIONAL_LOCKS=0", "GIT_NO_REPLACE_OBJECTS=1", "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=" + dir,
		"GIT_DIR=" + filepath.Join(dir, ".git"), "GIT_WORK_TREE=" + dir,
	}
	if index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
	}
	var out bytes.Buffer
	cmd.Stdout = &limitedWriter{writer: &out, remaining: protocol.MaxControlFileBytes}
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s failed: %w", args[0], err)
	}
	return strings.TrimSpace(out.String()), nil
}

// The factory uses short refs. A tag can shadow a changed remote-tracking ref.
func matchesBase(ctx context.Context, dir, ref, want string) bool {
	for _, name := range []string{"refs/remotes/" + ref, ref} {
		sha, err := git(ctx, dir, "rev-parse", "--verify", name+"^{commit}")
		if err != nil || sha != want {
			return false
		}
	}
	return true
}

func (g *gitWorkspace) readCommits(ctx context.Context, dir string, request runner.RunRequest) (commits, error) {
	if g.base == "" {
		return commits{}, errors.New("cannot verify review without a checked out base commit")
	}
	branch, err := git(ctx, dir, "symbolic-ref", "HEAD")
	if err != nil || branch != "refs/heads/"+request.Branch {
		return commits{}, errors.New("review requires the job branch at HEAD")
	}
	head, err := git(ctx, dir, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return commits{}, err
	}
	ref := protocol.BaseRef(request.BaseBranch)
	if !matchesBase(ctx, dir, ref, g.base) {
		return commits{}, errors.New("review base changed since checkout")
	}
	if ref != protocol.DefaultBaseRef && g.defaultBase != "" && !matchesBase(ctx, dir, protocol.DefaultBaseRef, g.defaultBase) {
		return commits{}, errors.New("default base changed since checkout")
	}
	if replaced, err := git(ctx, dir, "for-each-ref", "refs/replace"); err != nil || replaced != "" {
		return commits{}, errors.New("cannot review replaced Git objects")
	}
	if _, err := git(ctx, dir, "fsck", "--full", "--no-dangling"); err != nil {
		return commits{}, err
	}
	status, err := git(ctx, dir, "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=all")
	if err != nil || status != "" {
		return commits{}, errors.New("review requires a clean Git workspace")
	}
	// An implementation can hide edits from status using skip-worktree,
	// assume-unchanged or forged index stat data. Compare from a fresh index.
	scratch, err := os.MkdirTemp(filepath.Dir(dir), "verify-*")
	if err != nil {
		return commits{}, err
	}
	defer os.RemoveAll(scratch)
	index := filepath.Join(scratch, "index")
	if _, err := gitWithIndex(ctx, dir, index, "read-tree", head); err != nil {
		return commits{}, err
	}
	if _, err := gitWithIndex(ctx, dir, index, "diff", "--no-ext-diff", "--no-textconv", "--quiet", head, "--"); err != nil {
		return commits{}, errors.New("workspace differs from reviewed HEAD")
	}
	return commits{head: head, base: g.base}, nil
}
