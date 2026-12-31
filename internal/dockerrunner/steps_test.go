package dockerrunner

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/ship"
)

func mountSource(args []string, dest, mode string) string {
	for i, arg := range args {
		if i > 0 && args[i-1] == "-v" {
			if host, found := strings.CutSuffix(arg, ":"+dest+":"+mode); found {
				return host
			}
		}
	}
	return ""
}

func fakeResult(exchange string, result runner.RunResult) containerProcess {
	return &fakeProc{waitFn: func() error {
		body, err := json.Marshal(result)
		if err != nil {
			return err
		}
		return writeResultAtomic(filepath.Join(exchange, "result.json"), body)
	}}
}

func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=bot", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=bot", "GIT_COMMITTER_EMAIL=test@example.com"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func put(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func checkoutFixture(t *testing.T, dir string) string {
	t.Helper()
	testGit(t, dir, "init", "-q", "--initial-branch=main")
	put(t, dir, "tracked", "base")
	testGit(t, dir, "add", "tracked")
	testGit(t, dir, "commit", "-qm", "base")
	testGit(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	testGit(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	testGit(t, dir, "switch", "-qc", fixtureRequest().Branch)
	return testGit(t, dir, "rev-parse", "HEAD")
}

func TestIsolatedStepMountsCredentialsAndHostReceipt(t *testing.T) {
	req := fixtureRequest()
	req.GitHubToken = "fixture-token"
	req.Files = map[string]string{"scripts/review.sh": "trusted review", "scripts/merge-gate.sh": "trusted gate", "scripts/publish.sh": "trusted publish", "agents/review.md": "trusted role", "prompts/merge-policy.md": "trusted policy"}
	req.Steps = []runner.Step{
		{Name: "checkout", Run: "checkout.sh"}, {Name: "implement", Run: "machinist agent implement"},
		{Name: "audit", Run: "machinist agent review"}, {Name: "publish", Run: "publish.sh"},
		{Name: "merge-gate", Run: "merge-gate.sh"}, {Name: "merge", Run: "machinist merge --require-gate"},
		{Name: "after", Run: "true"},
	}
	c := Connector{Config: fixtureConfig(), RunnerID: "test", Env: []string{"GH_TOKEN", "GITHUB_TOKEN", "DOCKER_HOST"},
		hostEnv: func() []string {
			return []string{"GH_TOKEN=host", "GITHUB_TOKEN=other", "DOCKER_HOST=unix:///var/run/docker.sock"}
		}}
	var base, head string
	seen := map[string]bool{}
	var names []string
	c.startContainer = func(env []string, args ...string) (containerProcess, error) {
		exchange := mountSource(args, "/exchange", "rw")
		control := mountSource(args, "/work/control", "rw")
		one, err := readRequest(exchange)
		if err != nil || len(one.Steps) != 1 || one.GitHubToken != "" || one.Files != nil {
			t.Fatalf("bad step request: %+v %v", one, err)
		}
		name := one.Steps[0].Name
		names = append(names, name)
		trusted := name == "checkout" || name == "publish" || name == "merge"
		if slices.Contains(args, "GH_TOKEN") != trusted || slices.Contains(env, "GH_TOKEN=fixture-token") != trusted || slices.Contains(args, "GITHUB_TOKEN") || slices.Contains(args, "DOCKER_HOST") || slices.Contains(env, "GH_TOKEN=host") || slices.Contains(env, "GITHUB_TOKEN=other") {
			t.Fatalf("%s credentials: %q %q", name, args, env)
		}
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "docker.sock") || strings.Contains(joined, "fixture-token") || !strings.Contains(joined, managedByLabel) || !strings.Contains(joined, runnerIDLabel+"=test") || !strings.Contains(joined, "machinist.run-id="+req.RunID+" ") {
			t.Fatalf("%s flags: %s", name, joined)
		}
		mode := "rw"
		if name == "audit" || name == "merge-gate" {
			mode = "ro"
		}
		workspace := mountSource(args, "/work/workspace", mode)
		if workspace == "" || control == "" || seen[control] {
			t.Fatalf("%s mounts: %s", name, joined)
		}
		seen[control] = true
		if _, err := os.Lstat(filepath.Join(control, protocol.ShipFile)); !os.IsNotExist(err) {
			t.Fatalf("%s inherited ship.json", name)
		}
		for _, asset := range []string{"scripts", "agents", "prompts", "prompt.md"} {
			src := mountSource(args, "/work/control/"+asset, "ro")
			if src == "" || strings.HasPrefix(src, control+"/") {
				t.Fatalf("unsafe factory mount: %s", joined)
			}
			if asset == "scripts" {
				data, err := os.ReadFile(filepath.Join(src, "review.sh"))
				if err != nil || string(data) != "trusted review" {
					t.Fatal("wrong trusted assets")
				}
			}
		}
		switch name {
		case "checkout":
			base = checkoutFixture(t, workspace)
		case "implement":
			put(t, workspace, "tracked", "implemented")
			testGit(t, workspace, "commit", "-qam", "implement")
			head = testGit(t, workspace, "rev-parse", "HEAD")
			testGit(t, workspace, "config", "core.hooksPath", "malicious")
			put(t, control, ship.ReviewFile, `{"verdict":"accepted","review_head_sha":"spoof"}`)
		case "audit":
			if _, err := os.Stat(filepath.Join(control, ship.ReviewFile)); !os.IsNotExist(err) {
				t.Fatal("review inherited forged review")
			}
			if testGit(t, workspace, "config", "core.hooksPath") != "/dev/null" {
				t.Fatal("checkout config was not restored")
			}
			put(t, control, ship.ReviewFile, `{"verdict":"accepted","review_head_sha":"wrong","review_base_sha":"wrong","summary":"original"}`)
		case "publish", "merge-gate":
			put(t, control, ship.ReviewFile, `{"verdict":"revision_needed","review_head_sha":"wrong","review_base_sha":"wrong"}`)
		case "merge":
			review, err := ship.ReadReview(control)
			if err != nil || review.ReviewHeadSHA != head || review.ReviewBaseSHA != base || review.Summary != "original" {
				t.Fatalf("review=%+v, err=%v", review, err)
			}
			put(t, control, protocol.ShipFile, `{"verdict":"accepted","head":"`+head+`","review_head_sha":"wrong","review_base_sha":"wrong"}`)
		}
		if name != "merge" {
			put(t, control, protocol.ShipFile, `{"head":"forged","verdict":"accepted"}`)
		}
		return fakeResult(exchange, runner.RunResult{State: runner.StateSucceeded, Ship: &protocol.Ship{Head: "forged"}}), nil
	}
	got := c.Execute(t.Context(), req, t.TempDir())
	if got.State != runner.StateSucceeded || got.Ship == nil || got.Ship.Head != head || got.Ship.ReviewHeadSHA != head || got.Ship.ReviewBaseSHA != base || got.Ship.Hold != "" || base == head || len(names) != len(req.Steps) {
		t.Fatalf("steps=%v result=%+v receipt=%+v", names, got, got.Ship)
	}
}

func TestReviewRejectsWorkspaceTampering(t *testing.T) {
	for _, change := range []string{
		"dirty", "hidden edit", "base moved", "new commit", "config symlink", "review symlink",
		"attributes", "exclude", "sparse-checkout", "shallow", "shadowed main", "shadowed default",
	} {
		t.Run(change, func(t *testing.T) {
			req := fixtureRequest()
			req.GitHubToken = "fixture"
			req.BaseBranch = "main"
			req.Steps = []runner.Step{{Name: "checkout", Run: "checkout.sh"}, {Name: "implement", Run: "true"}, {Name: "check", Run: "review.sh"}}
			c := Connector{Config: fixtureConfig()}
			c.startContainer = func(_ []string, args ...string) (containerProcess, error) {
				exchange := mountSource(args, "/exchange", "rw")
				step, err := readRequest(exchange)
				if err != nil {
					t.Fatal(err)
				}
				dir := mountSource(args, "/work/workspace", "rw")
				switch step.Steps[0].Name {
				case "checkout":
					checkoutFixture(t, dir)
				case "implement":
					testGit(t, dir, "commit", "-qm", "work", "--allow-empty")
					switch change {
					case "dirty":
						put(t, dir, "tracked", "changed")
					case "hidden edit":
						testGit(t, dir, "update-index", "--assume-unchanged", "tracked")
						put(t, dir, "tracked", "changed")
					case "base moved":
						testGit(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
					case "attributes":
						put(t, dir, ".git/info/attributes", "* -diff\n")
					case "exclude":
						put(t, dir, ".git/info/exclude", "hidden\n")
						put(t, dir, "hidden", "untracked")
					case "sparse-checkout":
						put(t, dir, ".git/info/sparse-checkout", "/*\n")
					case "shallow":
						put(t, dir, ".git/shallow", testGit(t, dir, "rev-parse", "HEAD")+"\n")
					case "shadowed main":
						testGit(t, dir, "tag", "origin/main", "HEAD^")
						testGit(t, dir, "symbolic-ref", "--delete", "refs/remotes/origin/HEAD")
						testGit(t, dir, "update-ref", "refs/remotes/origin/HEAD", "HEAD^")
						testGit(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
					case "shadowed default":
						testGit(t, dir, "tag", "origin/HEAD", "HEAD^")
						testGit(t, dir, "update-ref", "refs/remotes/origin/other", "HEAD")
						testGit(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/other")
					case "config symlink":
						config := filepath.Join(dir, ".git/config")
						if err := os.Remove(config); err != nil {
							t.Fatal(err)
						}
						if err := os.Symlink("/dev/null", config); err != nil {
							t.Fatal(err)
						}
					}
				case "check":
					if change != "new commit" && change != "review symlink" {
						t.Fatalf("review ran after %s", change)
					}
					dir = mountSource(args, "/work/workspace", "ro")
					control := mountSource(args, "/work/control", "rw")
					if change == "new commit" {
						// Simulate an external writer while Docker holds the read-only mount.
						testGit(t, dir, "commit", "-qm", "changed", "--allow-empty")
						put(t, control, ship.ReviewFile, `{"verdict":"accepted"}`)
					} else if err := os.Symlink("/dev/null", filepath.Join(control, ship.ReviewFile)); err != nil {
						t.Fatal(err)
					}
				}
				return fakeResult(exchange, runner.RunResult{State: runner.StateSucceeded}), nil
			}
			got := c.Execute(t.Context(), req, t.TempDir())
			if got.State != runner.StateFailed || got.Ship != nil {
				t.Fatalf("unsafe result: %+v", got)
			}
		})
	}
}

func TestSweepMultipleStepsOfOneRun(t *testing.T) {
	base := ContainerName(fixtureRun)
	var removed []string
	failSibling := false
	c := Connector{RunnerID: "test", runCmd: func(_ context.Context, _ []string, _ int, args ...string) ([]byte, error) {
		if args[0] == "ps" {
			return []byte(strings.Join([]string{base + "-step-0", base + "-step-1", base + "-step-1", base + "-step-bad", base}, "\n")), nil
		}
		if failSibling && args[2] == base+"-step-1" {
			return nil, os.ErrPermission
		}
		removed = append(removed, args[2])
		return nil, nil
	}}
	ids, err := c.SweepOrphans(t.Context(), nil)
	if err != nil || !slices.Equal(ids, []string{fixtureRun}) || !slices.Equal(removed, []string{base + "-step-0", base + "-step-1", base}) {
		t.Fatalf("ids=%v removed=%v err=%v", ids, removed, err)
	}
	failSibling = true
	ids, err = c.SweepOrphans(t.Context(), nil)
	if err == nil || len(ids) != 0 {
		t.Fatalf("unconfirmed run reported as removed: %v, %v", ids, err)
	}
}

// Run the real sandbox with temporary directories standing in for bind mounts.
func TestStepUsageGateAndResume(t *testing.T) {
	t.Setenv("GH_TOKEN", "fixture")
	t.Setenv("GITHUB_TOKEN", "host")
	remote := t.TempDir()
	checkoutFixture(t, remote)
	testGit(t, remote, "switch", "-q", "main")
	req := fixtureRequest()
	req.Steps = []runner.Step{
		{Name: "checkout", Run: `git clone -q "` + remote + `" . && git switch -qc "$MACHINIST_BRANCH"`},
		{Name: "implement", Run: `test -z "${GH_TOKEN+x}${GITHUB_TOKEN+x}"
echo code > source; git add source; git commit -qm work
echo pending > extra
echo notes > "$MACHINIST_DIR/assumptions.md"
echo '{"tokens":7,"cost":1}' > "$MACHINIST_DIR/usage.json"`},
		{Name: "notify", Trigger: &runner.Trigger{Preset: "audit"}},
		{Name: "verify", Run: `test ! -e "$MACHINIST_DIR/usage.json"
echo '{"tokens":13,"cost":2}' > "$MACHINIST_DIR/usage.json"`},
		{Name: "pause", Gate: &runner.Gate{Details: "assumptions.md"}},
		{Name: "finish", Run: `grep code source; grep pending extra; grep notes "$MACHINIST_DIR/assumptions.md"
test ! -e "$MACHINIST_DIR/ship.json"
test ! -e "$MACHINIST_DIR/merge-gate.json"
grep accepted "$MACHINIST_DIR/review.json"
if grep -qE 'review_(head|base)_sha' "$MACHINIST_DIR/review.json"; then exit 2; fi
echo resumed > "$MACHINIST_DIR/result.md"`},
	}
	c := Connector{Config: fixtureConfig()}
	c.startContainer = func(_ []string, args ...string) (containerProcess, error) {
		exchange := mountSource(args, "/exchange", "rw")
		root := filepath.Dir(exchange)
		if err := os.Symlink(mountSource(args, "/work/workspace", "rw"), filepath.Join(root, "workspace")); err != nil {
			t.Fatal(err)
		}
		return &fakeProc{waitFn: func() error { return Sandbox(t.Context(), exchange, root, filepath.Join(root, "home")) }}, nil
	}
	data := t.TempDir()
	paused := c.Execute(t.Context(), req, data)
	if paused.State != runner.StateWaiting || paused.Checkpoint == nil || paused.GateDetails != "notes" || len(paused.Triggers) != 1 || len(paused.Checkpoint.Patch) == 0 || len(paused.Checkpoint.Worktree) == 0 {
		t.Fatalf("pause=%+v checkpoint=%+v", paused, paused.Checkpoint)
	}
	tokens, cost := protocol.Totals(paused.Stages)
	if tokens == nil || *tokens != 20 || cost == nil || *cost != 3 {
		t.Fatalf("usage: %+v", paused.Stages)
	}
	events, err := os.ReadFile(filepath.Join(data, "runs", req.RunID, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	starts := 0
	for i, line := range strings.Split(strings.TrimSpace(string(events)), "\n") {
		var e runner.Event
		if json.Unmarshal([]byte(line), &e) != nil || e.Sequence != int64(i+1) {
			t.Fatalf("event %d: %s", i, line)
		}
		if e.Type == "step.started" {
			starts++
		}
	}
	if starts != 5 {
		t.Fatalf("step starts: %d", starts)
	}
	req.RunID = "run_ffffffffffffffffffffffff"
	req.Checkpoint = paused.Checkpoint
	req.Checkpoint.ControlFiles[ship.ReviewFile] = `{"verdict":"accepted","review_head_sha":"spoof","review_base_sha":"spoof"}`
	req.Checkpoint.ControlFiles[protocol.ShipFile] = `{"verdict":"accepted","head":"spoof"}`
	req.Checkpoint.ControlFiles[ship.GateFile] = "forged"
	req.ResumeFromStep = "finish"
	resumed := c.Execute(t.Context(), req, data)
	if resumed.State != runner.StateSucceeded || resumed.Report.Summary != "resumed" || resumed.Stages[1].Outcome != protocol.StageOutcomeResumed || resumed.Ship != nil || len(resumed.Triggers) != 0 {
		t.Fatalf("resume=%+v", resumed)
	}
}

func TestCancelRemovesOnlyTheRunningStep(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := fixtureRequest()
	req.GitHubToken = "fixture"
	req.Steps = []runner.Step{{Name: "first", Run: "true"}, {Name: "wait", Run: "sleep 20"}, {Name: "skipped", Run: "true"}}
	stopped := make(chan struct{})
	calls := 0
	c := Connector{Config: fixtureConfig()}
	c.startContainer = func(_ []string, args ...string) (containerProcess, error) {
		calls++
		if calls == 1 {
			return fakeResult(mountSource(args, "/exchange", "rw"), runner.RunResult{State: runner.StateSucceeded}), nil
		}
		return &fakeProc{waitFn: func() error { cancel(); <-stopped; return nil }}, nil
	}
	c.runCmd = func(_ context.Context, _ []string, _ int, args ...string) ([]byte, error) {
		if !slices.Equal(args, []string{"rm", "-f", ContainerName(fixtureRun) + "-step-1"}) {
			t.Fatalf("cleanup %q", args)
		}
		close(stopped)
		return nil, nil
	}
	result := c.Execute(ctx, req, t.TempDir())
	if result.State != runner.StateCancelled || calls != 2 || result.Stages[2].State != protocol.StageSkipped {
		t.Fatalf("calls=%d result=%+v", calls, result)
	}
}

func TestNamedRemoteStepsDoNotElevateAgentCommands(t *testing.T) {
	for _, step := range []runner.Step{
		{Name: "checkout", Run: "machinist agent implement"},
		{Name: "checkout", Run: "git clone repo .; machinist agent review"},
		{Name: "publish", Run: "machinist agent publish"},
		{Name: "publish", Run: "publish.sh && review.sh"},
		{Name: "merge", Run: "machinist merge; env"},
		{Name: "merge", Run: "MACHINIST_AUTO_MERGE=true machinist merge"},
		{Name: "merge", Run: "MACHINIST_AUTO_MERGE=false machinist merge; env"},
		{Name: "checkout", Run: "checkout.sh\ngit checkout --detach HEAD && env"},
		{Name: "checkout", Run: "checkout.sh\ngit checkout --detach $(env)"},
		{Name: "checkout", Run: "checkout.sh\ngit checkout --detach HEAD\nenv"},
		{Name: "merge", Run: "machinist agent merge-gate"},
		{Name: "review", Run: "publish.sh"},
		{Name: "deploy", Run: "checkout.sh"},
	} {
		if remoteStep(step) {
			t.Errorf("credentialed %s: %s", step.Name, step.Run)
		}
	}
}

func TestAgentClaimsWithoutAnIsolatedReviewStayOpen(t *testing.T) {
	req := fixtureRequest()
	req.GitHubToken = "fixture"
	req.Steps = []runner.Step{{Name: "implement", Run: "true"}, {Name: "merge", Run: "machinist merge"}}
	c := Connector{Config: fixtureConfig()}
	c.startContainer = func(_ []string, args ...string) (containerProcess, error) {
		exchange := mountSource(args, "/exchange", "rw")
		control := mountSource(args, "/work/control", "rw")
		one, err := readRequest(exchange)
		if err != nil {
			t.Fatal(err)
		}
		if one.Steps[0].Name == "implement" {
			put(t, control, ship.ReviewFile, `{"verdict":"accepted","review_head_sha":"head","review_base_sha":"base"}`)
		} else if _, err := os.Lstat(filepath.Join(control, ship.ReviewFile)); !os.IsNotExist(err) {
			t.Fatal("implementation supplied the merge command's review")
		}
		put(t, control, protocol.ShipFile, `{"verdict":"accepted","head":"head","review_head_sha":"head","review_base_sha":"base"}`)
		return fakeResult(exchange, runner.RunResult{State: runner.StateSucceeded}), nil
	}
	got := c.Execute(t.Context(), req, t.TempDir())
	if got.State != runner.StateSucceeded || got.Ship == nil || got.Ship.Hold == "" || got.Ship.ReviewHeadSHA != "" || got.Ship.ReviewBaseSHA != "" {
		t.Fatalf("result=%+v ship=%+v", got, got.Ship)
	}
}

func TestCheckoutRestoresGitExclude(t *testing.T) {
	for _, present := range []bool{false, true} {
		dir := t.TempDir()
		checkoutFixture(t, dir)
		path := filepath.Join(dir, ".git/info/exclude")
		if present {
			put(t, dir, ".git/info/exclude", "trusted\n")
		} else if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		var workspace gitWorkspace
		if err := workspace.checkout(t.Context(), dir, fixtureRequest()); err != nil {
			t.Fatal(err)
		}
		put(t, dir, ".git/info/exclude", "forged\n")
		if err := workspace.secure(dir); err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(path)
		if present && (err != nil || string(body) != "trusted\n") || !present && !os.IsNotExist(err) {
			t.Fatalf("initially present=%v, exclude=%q, err=%v", present, body, err)
		}
	}
}

func TestHostGitCanonicalizesWorkspace(t *testing.T) {
	dir := t.TempDir()
	checkoutFixture(t, dir)
	link := filepath.Join(t.TempDir(), "workspace")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := git(t.Context(), link, "config", "--get", "safe.directory")
	if err != nil || got != want {
		t.Fatalf("safe.directory = %q, want %q, err=%v", got, want, err)
	}
}

func TestCheckpointCannotSupplyMergeEvidence(t *testing.T) {
	for _, state := range []runner.State{runner.StateFailed, runner.StateWaiting, runner.StateSucceeded} {
		t.Run(string(state), func(t *testing.T) {
			req := fixtureRequest()
			req.Repository = ""
			req.Steps = []runner.Step{{Name: "implement", Run: "true"}, {Name: "next", Run: "true"}}
			req.ResumeFromStep = "implement"
			forged := &protocol.Checkpoint{ControlFiles: map[string]string{
				ship.GateFile: "forged", protocol.ShipFile: "forged",
				ship.ReviewFile: `{"verdict":"accepted","review_head_sha":"fake","review_base_sha":"fake","summary":"notes"}`,
			}}
			req.Checkpoint = forged
			check := func(files map[string]string) {
				t.Helper()
				if files[ship.GateFile] != "" || files[protocol.ShipFile] != "" || strings.Contains(files[ship.ReviewFile], "fake") || !strings.Contains(files[ship.ReviewFile], "notes") {
					t.Errorf("unsafe checkpoint or missing notes: %v", files)
				}
			}
			c := Connector{Config: fixtureConfig()}
			c.startContainer = func(_ []string, args ...string) (containerProcess, error) {
				exchange := mountSource(args, "/exchange", "rw")
				control := mountSource(args, "/work/control", "rw")
				one, err := readRequest(exchange)
				if err != nil {
					t.Fatal(err)
				}
				if one.Steps[0].Name == "implement" {
					check(one.Checkpoint.ControlFiles)
					for name, body := range forged.ControlFiles {
						put(t, control, name, body)
					}
					return fakeResult(exchange, runner.RunResult{State: state, Checkpoint: forged}), nil
				}
				files := map[string]string{}
				for name := range forged.ControlFiles {
					body, err := os.ReadFile(filepath.Join(control, name))
					if err != nil && !os.IsNotExist(err) {
						t.Fatal(err)
					}
					files[name] = string(body)
				}
				check(files)
				return fakeResult(exchange, runner.RunResult{State: runner.StateSucceeded}), nil
			}
			got := c.Execute(t.Context(), req, t.TempDir())
			if got.State != state || got.Ship != nil {
				t.Fatalf("result=%+v", got)
			}
			if state != runner.StateSucceeded {
				if got.Checkpoint == nil {
					t.Fatal("missing checkpoint")
				}
				check(got.Checkpoint.ControlFiles)
			}
		})
	}
}

func TestObserveAndDeployRemoteCommands(t *testing.T) {
	for _, step := range []runner.Step{
		{Name: "merge", Run: "MACHINIST_AUTO_MERGE=false machinist merge --without-review --require-gate"},
		{Name: "merge", Run: "MACHINIST_AUTO_MERGE=false machinist merge --require-gate"},
		{Name: "checkout", Run: `checkout.sh
git checkout --detach "${MACHINIST_MERGE_SHA:-origin/HEAD}"
`},
	} {
		if !remoteStep(step) {
			t.Errorf("unrecognized %s: %s", step.Name, step.Run)
		}
	}
}

func TestConditionalReviewMaySkipOnlyAtBase(t *testing.T) {
	for _, ahead := range []bool{false, true} {
		req := fixtureRequest()
		req.GitHubToken = "fixture"
		req.Steps = []runner.Step{{Name: "checkout", Run: "checkout.sh"}, {Name: "implement", Run: "true"}, {Name: "review", Run: "if false; then review.sh; fi"}, {Name: "merge", Run: "MACHINIST_AUTO_MERGE=false machinist merge --require-gate"}}
		c := Connector{Config: fixtureConfig()}
		c.startContainer = func(_ []string, args ...string) (containerProcess, error) {
			exchange := mountSource(args, "/exchange", "rw")
			one, err := readRequest(exchange)
			if err != nil {
				t.Fatal(err)
			}
			dir := mountSource(args, "/work/workspace", "rw")
			switch one.Steps[0].Name {
			case "checkout":
				checkoutFixture(t, dir)
			case "implement":
				if ahead {
					testGit(t, dir, "commit", "-qm", "work", "--allow-empty")
				}
			case "merge":
				put(t, mountSource(args, "/work/control", "rw"), protocol.ShipFile, `{"verdict":"accepted","head":"head"}`)
			}
			return fakeResult(exchange, runner.RunResult{State: runner.StateSucceeded}), nil
		}
		got := c.Execute(t.Context(), req, t.TempDir())
		if ahead {
			if got.State != runner.StateFailed || !strings.Contains(got.Error, ship.ErrNoReview.Error()) {
				t.Fatalf("missing review accepted: %+v", got)
			}
		} else if got.State != runner.StateSucceeded || got.Ship == nil || got.Ship.Hold == "" || got.Ship.ReviewHeadSHA != "" || got.Ship.ReviewBaseSHA != "" {
			t.Fatalf("no-op review: %+v, ship=%+v", got, got.Ship)
		}
	}
}
