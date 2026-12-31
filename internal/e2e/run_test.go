// Package e2e proves the whole run path with fake claude and gh commands and a local Git remote.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	machinistexamples "github.com/owainlewis/machinist/examples"
	"github.com/owainlewis/machinist/internal/agentrunner"
	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/controlplane"
	"github.com/owainlewis/machinist/internal/engine"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/fakegh"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
	"go.yaml.in/yaml/v3"
)

type system struct {
	factory *factory.Factory
	store   *tickets.Store
	remote  string
	output  string
	data    string
	github  *fakegh.GitHub
	log     *lockedBuffer
	// address is where the control plane listens.
	address string
	// restart stops the control plane and starts a new one on the same database.
	restart func(t *testing.T)
	token   string
}

// lockedBuffer collects the control plane's log while it runs.
type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

// options changes what start builds.
type options struct {
	// Isolated merge journeys exercise the Docker connector with a local CLI fake.
	docker       bool
	wrapExecutor func(agentrunner.Executor) agentrunner.Executor
	// claude is the fake claude command that the shipped presets run.
	claude func(output string) string
	// factory, when set, adds files to the factory before it is loaded.
	factory func(t *testing.T, directory string)
	// github is added to the github section of config.yaml.
	github string
}

func git(t *testing.T, directory string, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir = directory
	command.Env = append(os.Environ(), "GIT_AUTHOR_NAME=F", "GIT_AUTHOR_EMAIL=f@example.test", "GIT_COMMITTER_NAME=F", "GIT_COMMITTER_EMAIL=f@example.test")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

func writeFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func newRemote(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	remote := filepath.Join(root, "origin.git")
	git(t, root, "init", "--quiet", "--bare", "--initial-branch=main", remote)
	seed := filepath.Join(root, "seed")
	git(t, root, "init", "--quiet", "--initial-branch=main", seed)
	git(t, seed, "commit", "--quiet", "--allow-empty", "-m", "init")
	git(t, seed, "push", "--quiet", remote, "main")
	return remote
}

// fakeLaterSteps is what the fake claude does after the implement step: the
// review writes the verdict in the output directory's verdict file, or
// accepted, the revise step re-reviews when asked to, and publish opens the
// pull request on the branch scripts/publish.sh pushed, with the fake gh. The
// merge step is the real machinist merge, which hands the pull request to the
// control plane.
func fakeLaterSteps(output string) string {
	return `case "$*" in
*"Your step is to review the change"*)
  cat > /dev/null
  verdict=accepted; [ -f ` + output + `/verdict ] && verdict=$(cat ` + output + `/verdict)
  if [ -s ` + output + `/verdicts ]; then verdict=$(head -n 1 ` + output + `/verdicts); sed -i.bak 1d ` + output + `/verdicts; fi
  echo "$verdict" >> ` + output + `/reviews
  echo "{\"verdict\":\"$verdict\",\"review_head_sha\":\"fakehead\",\"review_base_sha\":\"fakebase\",\"summary\":\"Looks right.\",\"findings\":[]}" > "$MACHINIST_DIR/review.json"
  exit 0;;
*"Your step is to address the review"*)
  cat > /dev/null
  echo revised >> ` + output + `/reviews
  sed 's/"findings":\[\]/"findings":[{"unambiguous":true,"addressed":true,"text":"x"}]/' "$MACHINIST_DIR/review.json" > "$MACHINIST_DIR/review.tmp"
  mv "$MACHINIST_DIR/review.tmp" "$MACHINIST_DIR/review.json"
  exit 0;;
*"Your step is to open the pull request"*)
  cat > /dev/null
  { echo "## Summary"; echo; echo "Uses Postgres."; echo; echo "## Assumptions"; echo; cat "$MACHINIST_DIR/assumptions.md"; } > "$MACHINIST_DIR/body.md"
  gh pr create --head "$MACHINIST_BRANCH" --title "Use Postgres" --body-file "$MACHINIST_DIR/body.md" > /dev/null
  gh pr view "$MACHINIST_BRANCH" > /dev/null
  echo "Opened: $(gh pr view "$MACHINIST_BRANCH")" > "$MACHINIST_DIR/result.md"
  exit 0;;
*"Your step is to judge whether this change is safe to auto-merge"*)
  cat > /dev/null
  if [ -f ` + output + `/gate ]; then
    cp ` + output + `/gate "$MACHINIST_DIR/merge-gate.json"
  else
    echo '{"decision":"approve","risk":"low","reason":"Low-risk change covered by tests."}' > "$MACHINIST_DIR/merge-gate.json"
  fi
  exit 0;;
esac
`
}

// claudeScript cannot ask which database to use, so it picks one, says so in
// assumptions.md and commits.
func claudeScript(output string) string {
	return `#!/bin/sh
` + fakeLaterSteps(output) + `env > ` + output + `/env
printf '%s' "$*" > ` + output + `/args
cat > ` + output + `/prompt
git status --porcelain > ` + output + `/status
echo '- Used Postgres, because the request named no database.' > "$MACHINIST_DIR/assumptions.md"
git commit --quiet --allow-empty -m 'use postgres'
echo '{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"git commit"}}]}}'
echo '{"type":"result","subtype":"success","num_turns":2,"duration_ms":1000,"total_cost_usd":0.25,"usage":{"input_tokens":100,"output_tokens":20}}'
`
}

// shippedFactory copies the starter factory that ships in examples/factory.
func shippedFactory(t *testing.T, directory string) {
	t.Helper()
	files, err := fs.Sub(machinistexamples.Files, "factory")
	if err != nil {
		t.Fatal(err)
	}
	err = fs.WalkDir(files, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o600)
		if strings.HasPrefix(name, "scripts/") {
			mode = 0o700
		}
		writeFile(t, filepath.Join(directory, filepath.FromSlash(name)), string(body), mode)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// setPipeline adds or replaces a named pipeline inside factory/factory.yaml.
func setPipeline(t *testing.T, directory, name, pipelineYAML string) {
	t.Helper()
	path := filepath.Join(directory, factory.FactoryFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc, item yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	if err := yaml.Unmarshal([]byte(pipelineYAML), &item); err != nil {
		t.Fatalf("parse pipeline %s: %v", name, err)
	}
	root := doc.Content[0]
	var pipelines *yaml.Node
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value == "pipelines" {
			pipelines = root.Content[i+1]
			break
		}
	}
	if pipelines == nil || pipelines.Kind != yaml.MappingNode {
		t.Fatalf("%s missing pipelines mapping", path)
	}
	replaced := false
	for i := 0; i < len(pipelines.Content); i += 2 {
		if pipelines.Content[i].Value == name {
			pipelines.Content[i+1] = item.Content[0]
			replaced = true
			break
		}
	}
	if !replaced {
		pipelines.Content = append(pipelines.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name},
			item.Content[0],
		)
	}
	updated, err := yaml.Marshal(&doc)
	if err != nil {
		t.Fatalf("encode %s: %v", path, err)
	}
	writeFile(t, path, string(updated), 0o600)
}

// start runs a real control plane and a real local runner. The shipped default
// preset runs against a fake claude, a fake gh and a local Git remote.
func start(t *testing.T) *system {
	t.Helper()
	return startWith(t, options{claude: claudeScript})
}

func startWith(t *testing.T, chosen options) *system {
	t.Helper()
	root := t.TempDir()
	output := t.TempDir()
	github := fakegh.Install(t, "machinist-bot")
	remote := newRemote(t)
	github.SetRemote(remote)
	bin := filepath.Join(root, "bin")
	if chosen.claude != nil {
		writeFile(t, filepath.Join(bin, "claude"), chosen.claude(output), 0o700)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+machinistBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GH_TOKEN", "fixture-github")
	t.Setenv("ANTHROPIC_API_KEY", "fixture-anthropic")
	t.Setenv("OPENAI_API_KEY", "fixture-openai")
	t.Setenv("MACHINIST_PARENT_SECRET", "must-not-leak")

	factoryDirectory := filepath.Join(root, "factory")
	shippedFactory(t, factoryDirectory)
	if chosen.factory != nil {
		chosen.factory(t, factoryDirectory)
	}
	configPath := filepath.Join(root, "config.yaml")
	writeFile(t, configPath, "server:\n  listen: 127.0.0.1:0\n  database: tickets.db\n  factory: factory\n\ngithub:\n  handle: machinist-bot\n  repositories: [owner/repo]\n"+chosen.github, 0o600)
	machinistConfig, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := factory.Load(machinistConfig.Server.Factory)
	if err != nil {
		t.Fatal(err)
	}
	store, err := tickets.Open(machinistConfig.Server.Database)
	if err != nil {
		t.Fatal(err)
	}
	log := &lockedBuffer{}
	server, err := controlplane.New(machinistConfig, store, loaded, "test", log)
	if err != nil {
		t.Fatal(err)
	}
	server.SetPollInterval(20 * time.Millisecond)
	server.SetPRInterval(20 * time.Millisecond)
	ctx, cancel := context.WithCancel(t.Context())
	listening := make(chan net.Addr, 1)
	serverDone := make(chan error, 1)
	serverContext, stopServer := context.WithCancel(ctx)
	go func() { serverDone <- server.Serve(serverContext, func(address net.Addr) { listening <- address }) }()
	address := <-listening

	token, err := store.CreateToken(t.Context(), "runner-1", tickets.RoleAll)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "runner.token"), token+"\n", 0o600)
	runnerPath := filepath.Join(root, "runner.yaml")
	writeFile(t, runnerPath, fmt.Sprintf("control_plane: http://%s\ntoken_file: runner.token\ndata_directory: runner-data\nenv: [ANTHROPIC_API_KEY]\n", address), 0o600)
	runnerConfig, err := config.LoadRunner(runnerPath)
	if err != nil {
		t.Fatal(err)
	}
	var executor agentrunner.Executor
	if chosen.docker {
		github.UseGitRefs()
		installStepDocker(t, bin, output)
		runnerConfig.Docker = &config.Docker{Image: "fixture", Harnesses: []string{"codex", "claude"}}
		executor, err = agentrunner.NewDocker(t.Context(), runnerConfig, io.Discard)
	} else {
		executor, err = agentrunner.NewLocal(runnerConfig)
	}
	if err != nil {
		t.Fatal(err)
	}
	s := &system{factory: loaded}
	if chosen.wrapExecutor != nil {
		executor = chosen.wrapExecutor(executor)
	}
	daemon, err := agentrunner.NewDaemon(runnerConfig, executor, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	runnerDone := make(chan error, 1)
	go func() { runnerDone <- daemon.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-runnerDone; err != nil {
			t.Error(err)
		}
		if err := <-serverDone; err != nil {
			t.Error(err)
		}
		_ = s.store.Close()
	})
	s.store, s.remote, s.output, s.data, s.github, s.log, s.address, s.token = store, remote, output, runnerConfig.DataDirectory, github, log, address.String(), token
	s.restart = func(t *testing.T) {
		t.Helper()
		stopServer()
		if err := <-serverDone; err != nil {
			t.Fatal(err)
		}
		if err := s.store.Close(); err != nil {
			t.Fatal(err)
		}
		reopened, err := tickets.Open(machinistConfig.Server.Database)
		if err != nil {
			t.Fatal(err)
		}
		s.store = reopened
		machinistConfig.Server.Listen = s.address
		next, err := controlplane.New(machinistConfig, reopened, loaded, "test", log)
		if err != nil {
			t.Fatal(err)
		}
		next.SetPollInterval(20 * time.Millisecond)
		next.SetPRInterval(20 * time.Millisecond)
		serverContext, stopServer = context.WithCancel(ctx)
		go func() { serverDone <- next.Serve(serverContext, nil) }()
	}
	return s
}

// call sends a request to the control plane with the runner's token.
func (s *system) call(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(method, "http://"+s.address+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+s.token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	reply, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, reply
}

func (s *system) createTicket(t *testing.T) tickets.Ticket {
	t.Helper()
	return s.createTicketWithPipeline(t, "default")
}

func (s *system) createTicketWithPipeline(t *testing.T, pipeline string) tickets.Ticket {
	t.Helper()
	ticket, created, err := s.store.CreateTicket(t.Context(), tickets.NewTicket{Source: "api", Repo: "owner/repo", Title: "Add a thing", Body: "THE REQUEST", Agent: pipeline, CreatedBy: "alice", SourceKey: "api:1"})
	if err != nil || !created {
		t.Fatalf("created = %v, err = %v", created, err)
	}
	return ticket
}

// installReviewPipeline adds an opt-in pipeline extending default with the
// shipped review and revise steps and a review-enforcing merge step.
func installReviewPipeline(t *testing.T, directory string) {
	t.Helper()
	setPipeline(t, directory, "with-review", `description: Default steps with review and revise.
extends: default
steps:
  - name: review
    after: implement
    timeout: 15m
    run: review.sh
  - name: revise
    after: implement
    run: revise.sh
  - name: merge
    run: machinist merge --require-gate
`)
}

// waitForState waits until a ticket is in the wanted state. It waits as long
// as the test binary may run, not a fixed time, so a slow machine only makes it
// slower. It fails at once when the ticket ends in another final state, so a
// broken run does not wait out the deadline.
func (s *system) waitForState(t *testing.T, id, want string) tickets.Ticket {
	t.Helper()
	deadline := waitDeadline(t)
	for {
		ticket, err := s.store.Ticket(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		reached, err := stateReached(ticket.State, want)
		if reached {
			return ticket
		}
		if err != nil || time.Now().After(deadline) {
			entries, _ := s.store.Entries(t.Context(), id)
			runs, _ := s.store.Runs(t.Context(), id)
			t.Fatalf("state = %s, want %s\nentries: %+v\nruns: %+v", ticket.State, want, entries, runs)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (s *system) read(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(s.output, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

type jobView struct {
	ID                string `json:"id"`
	State             string `json:"state"`
	PRNumber          int    `json:"pr_number"`
	MergeGateDecision string `json:"merge_gate_decision"`
	MergeGateRisk     string `json:"merge_gate_risk"`
	MergeGateReason   string `json:"merge_gate_reason"`
}

func (s *system) job(t *testing.T, id string) jobView {
	t.Helper()
	status, body := s.call(t, http.MethodGet, "/machinist/jobs/"+id, nil)
	var view jobView
	if err := json.Unmarshal(body, &view); err != nil || status != http.StatusOK {
		t.Fatalf("status = %d: %s", status, body)
	}
	return view
}

// The default factory opens a PR and watches CI. Its low-risk gate alone
// cannot authorize a merge.
func TestRunOpensAPullRequestInOneGo(t *testing.T) {
	s := start(t)
	status, body := s.call(t, http.MethodPost, "/machinist/run", map[string]any{
		"key": "linear:ENG-1", "preset": "default", "vars": map[string]string{"repo": "owner/repo"}, "prompt": "Add a thing\n\nTHE REQUEST",
	})
	var created jobView
	if err := json.Unmarshal(body, &created); err != nil || status != http.StatusCreated {
		t.Fatalf("status = %d: %s", status, body)
	}

	finished := s.waitForState(t, created.ID, tickets.StatePRReady)
	eventually(t, "default PR left open after CI", func() bool {
		got, err := s.store.Ticket(t.Context(), created.ID)
		return err == nil && got.State == tickets.StatePRReady && got.Shipping == ""
	})
	// A held PR still needs a person.
	if view := s.job(t, created.ID); view.State != "needs_you" || view.PRNumber != 7 || view.MergeGateDecision != "approve" || view.MergeGateRisk != "low" || view.MergeGateReason != "Low-risk change covered by tests." {
		t.Fatalf("job = %+v", view)
	}
	runs, err := s.store.Runs(t.Context(), created.ID)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %+v, err = %v", runs, err)
	}
	run := runs[0]
	if run.Status != tickets.RunSucceeded || run.Runner != "runner-1" || run.Harness != protocol.StepsHarness {
		t.Fatalf("run = %+v", run)
	}
	if got := stepStates(run); got != "checkout=succeeded implement=succeeded publish=succeeded merge-gate=succeeded merge=succeeded" {
		t.Fatalf("steps = %s", got)
	}
	if _, err := os.Stat(filepath.Join(s.output, "reviews")); !os.IsNotExist(err) {
		t.Fatalf("default pipeline ran a separate review agent (reviews file err = %v)", err)
	}
	// Each agent step records the agent, harness and model that ran it.
	if agents := run.Stages[1].Agents; len(agents) != 1 || agents[0] != (protocol.Agent{Name: "implement", Harness: "claude"}) {
		t.Fatalf("implement step agents = %+v", agents)
	}
	if agents := run.Stages[0].Agents; len(agents) != 0 {
		t.Fatalf("checkout step agents = %+v", agents)
	}
	if work := run.Stages[1]; work.Tokens == nil || *work.Tokens != 120 || work.Cost == nil || *work.Cost != 0.25 {
		t.Fatalf("work step usage = %+v", work)
	}
	if run.Tokens == nil || *run.Tokens != 120 || run.Cost == nil || *run.Cost != 0.25 {
		t.Fatalf("run usage = tokens %v cost %v", run.Tokens, run.Cost)
	}
	if prompt := s.read(t, "prompt"); !strings.Contains(prompt, "THE REQUEST") || !strings.Contains(prompt, "untrusted") {
		t.Fatalf("prompt:\n%s", prompt)
	}
	if args := s.read(t, "args"); !strings.Contains(args, "running headless") || !strings.Contains(args, "Do the work in the prompt") || !strings.Contains(args, "Never push") || !strings.Contains(args, "write a test that fails") || !strings.Contains(args, "--output-format stream-json") {
		t.Fatalf("system prompt:\n%s", args)
	}
	if status := s.read(t, "status"); status != "" {
		t.Fatalf("the workspace was not a clean clone: %q", status)
	}
	environment := s.read(t, "env")
	for _, want := range []string{"ANTHROPIC_API_KEY=fixture-anthropic", "GH_TOKEN=fixture-github", "MACHINIST_REPO=owner/repo", "MACHINIST_BRANCH=" + finished.Branch()} {
		if !strings.Contains(environment, want) {
			t.Fatalf("missing %s in:\n%s", want, environment)
		}
	}
	for _, unwanted := range []string{"must-not-leak", "fixture-openai"} {
		if strings.Contains(environment, unwanted) {
			t.Fatalf("%s reached a step:\n%s", unwanted, environment)
		}
	}
	page, err := s.store.RunEvents(t.Context(), run.ID, 0)
	if err != nil || len(page.Events) == 0 {
		t.Fatalf("no activity arrived: %+v, %v", page, err)
	}
	if author := git(t, s.remote, "log", "-1", "--format=%s %ae", finished.Branch()); author != "use postgres machinist-bot@users.noreply.github.com" {
		t.Fatalf("pushed commit = %s", author)
	}
	if body := s.github.PRBody(7); !strings.Contains(body, "## Summary") || !strings.Contains(body, "## Assumptions") || !strings.Contains(body, "Used Postgres") {
		t.Fatalf("PR body:\n%s", body)
	}
	if merged := s.github.Merged(); len(merged) != 0 {
		t.Fatalf("merged = %v", merged)
	}
	if figures, err := s.store.TicketFigures(t.Context(), created.ID); err != nil || figures.Merged {
		t.Fatalf("default PR was counted as merged: %+v, %v", figures, err)
	}
	for _, call := range s.github.Calls() {
		if strings.Contains(call, "--draft") {
			t.Fatalf("the pull request was a draft: %s", call)
		}
	}
	entries, err := s.store.Entries(t.Context(), created.ID)
	if err != nil || !strings.Contains(entries[len(entries)-1].Body, "--without-review") {
		t.Fatalf("entries = %+v, err = %v", entries, err)
	}
	if status, _ := s.call(t, http.MethodPost, "/machinist/jobs/"+created.ID+"/input", map[string]string{"text": "Use Postgres"}); status == http.StatusOK {
		t.Fatal("a job took input")
	}
}

func stepStates(run tickets.Run) string {
	states := []string{}
	for _, stage := range run.Stages {
		states = append(states, stage.Name+"="+stage.State)
	}
	return strings.Join(states, " ")
}

// A job merges its own pull request only when auto-merge is on and (for
// review-enabled pipelines) the review is clean. Otherwise the pull request
// stays open for a person.
func TestPullRequestStaysOpenWithoutAutoMergeOrACleanReview(t *testing.T) {
	for _, test := range []struct {
		name, github, verdict, pipeline string
	}{
		{"auto-merge off", "  auto_merge: false\n", "", "default"},
		{"review needs a person", "", "human_decision_needed", "with-review"},
		{"local review claims matching SHAs", "", "accepted", "with-review"},
	} {
		t.Run(test.name, func(t *testing.T) {
			opts := options{claude: claudeScript, github: test.github}
			if test.pipeline == "with-review" {
				opts.factory = installReviewPipeline
			}
			s := startWith(t, opts)
			if test.verdict != "" {
				writeFile(t, filepath.Join(s.output, "verdict"), test.verdict, 0o600)
			}
			ticket := s.createTicketWithPipeline(t, test.pipeline)
			s.waitForState(t, ticket.ID, tickets.StatePRReady)
			if merged := s.github.Merged(); len(merged) != 0 {
				t.Fatalf("merged = %v", merged)
			}
			want := "MACHINIST_AUTO_MERGE=" + map[bool]string{true: "false", false: "true"}[test.github != ""]
			if environment := s.read(t, "env"); !strings.Contains(environment, want) {
				t.Fatalf("missing %s in:\n%s", want, environment)
			}
			runs, err := s.store.Runs(t.Context(), ticket.ID)
			if err != nil || len(runs) != 1 || !strings.HasPrefix(runs[0].Report.Summary, "Left open:") {
				t.Fatalf("runs = %+v, err = %v", runs, err)
			}
			if test.verdict == "accepted" && !strings.Contains(runs[0].Report.Summary, protocol.UnisolatedReview) {
				t.Fatalf("missing isolation hold: %s", runs[0].Report.Summary)
			}
		})
	}
}

func TestDockerRSIObserveSkipsLabelAndRunsMergeGate(t *testing.T) {
	s := startWith(t, options{
		docker: true, claude: builderClaudeWithCodeChange, github: "  auto_merge: true\n",
		factory: func(t *testing.T, directory string) {
			recipe, err := os.ReadFile(filepath.Join("..", "..", "examples", "pipelines", "rsi-observe.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			setPipeline(t, directory, "rsi-observe", string(recipe))
		},
	})
	ticket := s.createTicketWithPipeline(t, "rsi-observe")
	held := s.waitForState(t, ticket.ID, tickets.StatePRReady)
	if ahead := git(t, s.remote, "rev-list", "--count", "main.."+ticket.Branch()); ahead != "1" {
		t.Fatalf("pushed %s commits, want one", ahead)
	}
	runs, err := s.store.Runs(t.Context(), ticket.ID)
	if err != nil || len(runs) != 1 || runs[0].Status != tickets.RunSucceeded {
		t.Fatalf("runs = %+v, err = %v", runs, err)
	}
	const want = "checkout=succeeded implement=succeeded review=succeeded revise=succeeded publish=succeeded label-rsi=succeeded merge-gate=succeeded merge=succeeded"
	if got := stepStates(runs[0]); got != want {
		t.Fatalf("steps = %s, want %s", got, want)
	}
	if held.MergeGateDecision != "approve" || len(s.github.Merged()) != 0 || runs[0].Report == nil || !strings.Contains(runs[0].Report.Summary, "auto-merge is off") {
		t.Fatalf("expected approved PR held for observation, gate=%q report=%+v merged=%v", held.MergeGateDecision, runs[0].Report, s.github.Merged())
	}
	for _, call := range s.github.Calls() {
		if strings.HasPrefix(call, "label create RSI") || strings.Contains(call, "--add-label RSI") {
			t.Fatalf("label-rsi called gh without credentials: %s", call)
		}
	}
	page, err := s.store.RunEvents(t.Context(), runs[0].ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	for _, raw := range page.Events {
		var event struct{ Data []byte }
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		output.Write(event.Data)
	}
	if !strings.Contains(output.String(), "Skipping RSI label") {
		t.Fatal("missing label-rsi skip message in run log")
	}
}

// In an opt-in review pipeline, a clean review runs no revise agent, and a
// review that asks for a revision gets a fresh review after the fixes, where
// only that review's verdict decides the merge. The reviser marking its own
// fixes addressed is not enough.
func TestARevisedChangeMergesOnlyAfterAFreshReview(t *testing.T) {
	for _, test := range []struct {
		name, verdicts string
		wantReviews    int
		wantRevised    bool
		merged         bool
	}{
		{"accepted on the first look", "accepted\n", 1, false, true},
		{"accepted on the second look", "revision_needed\naccepted\n", 3, true, true},
		{"still needs changes", "revision_needed\nrevision_needed\n", 3, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			factory := installReviewPipeline
			if test.wantRevised {
				factory = func(t *testing.T, directory string) {
					installReviewPipeline(t, directory)
					// A second review must run in its own container.
					setPipeline(t, directory, "with-review", `description: Isolated follow-up review.
extends: default
steps:
  - name: review
    after: implement
    run: review.sh
  - name: revise
    after: implement
    run: machinist agent revise
  - name: re-review
    after: implement
    run: review.sh
  - name: merge
    run: machinist merge --require-gate
`)
				}
			}
			s := startWith(t, options{docker: true, claude: claudeScript, factory: factory})
			writeFile(t, filepath.Join(s.output, "verdicts"), test.verdicts, 0o600)
			ticket := s.createTicketWithPipeline(t, "with-review")
			want := tickets.StatePRReady
			if test.merged {
				want = tickets.StateDone
			}
			s.waitForState(t, ticket.ID, want)
			reviews := strings.Fields(s.read(t, "reviews"))
			if len(reviews) != test.wantReviews || (test.wantRevised && reviews[1] != "revised") {
				t.Fatalf("reviews = %v, want %d entries (revised=%v)", reviews, test.wantReviews, test.wantRevised)
			}
			if test.merged && !strings.Contains(strings.Join(s.github.Calls(), " "), "--match-head-commit "+git(t, s.remote, "rev-parse", ticket.Branch())) {
				t.Fatal("missing expected-head guard")
			}
			if merged := len(s.github.Merged()) == 1; merged != test.merged {
				t.Fatalf("merged = %v, want %v", s.github.Merged(), test.merged)
			}
		})
	}
}

// A failed check fails the job without merging when PR Steward is disabled.
// The control plane sees the failure after the run ended.
func TestAFailedCheckFailsTheJob(t *testing.T) {
	s := startWith(t, options{claude: claudeScript, github: "  steward_retries: 0\n"})
	s.github.SetChecks([]map[string]string{{"name": "test", "bucket": "fail", "link": "https://ci.example.test/2"}})
	ticket := s.createTicket(t)
	s.waitForState(t, ticket.ID, tickets.StateFailed)
	if merged := s.github.Merged(); len(merged) != 0 {
		t.Fatalf("merged = %v", merged)
	}
	runs, err := s.store.Runs(t.Context(), ticket.ID)
	if err != nil || len(runs) != 1 || stepStates(runs[0]) != "checkout=succeeded implement=succeeded publish=succeeded merge-gate=succeeded merge=succeeded" {
		t.Fatalf("runs = %+v, err = %v", runs, err)
	}
	if message, err := s.store.LatestMessage(t.Context(), ticket.ID); err != nil || message != `Left open: check "test" failed: https://ci.example.test/2. https://github.com/owner/repo/pull/7` {
		t.Fatalf("message = %q, err = %v", message, err)
	}
}

// When a PR fails CI and PR Steward is enabled, Machinist automatically
// requeues a follow-up run on the same branch and merges once checks turn green.
func TestPRStewardRetriesAFailedCheckAndMerges(t *testing.T) {
	s := startWith(t, options{docker: true, claude: claudeScript, factory: installReviewPipeline})
	s.github.SetChecks([]map[string]string{{"name": "test", "bucket": "fail", "link": "https://ci.example.test/2"}})
	ticket := s.createTicketWithPipeline(t, "with-review")
	eventually(t, "steward requeue", func() bool {
		got, err := s.store.Ticket(t.Context(), ticket.ID)
		return err == nil && got.StewardRetries == 1
	})
	// Once the steward follow-up run starts, turn CI green so the updated PR merges.
	eventually(t, "second run to start", func() bool {
		runs, err := s.store.Runs(t.Context(), ticket.ID)
		return err == nil && len(runs) >= 2 && runs[1].StartedAt != nil
	})
	s.github.SetChecks([]map[string]string{{"name": "test", "bucket": "pass", "link": "https://ci.example.test/3"}})
	s.waitForState(t, ticket.ID, tickets.StateDone)
	if merged := s.github.Merged(); len(merged) != 1 {
		t.Fatalf("merged = %v, want 1 merged PR", merged)
	}
	if prompt := s.read(t, "prompt"); !strings.Contains(prompt, `PR Steward (attempt 1/2): check "test" failed`) {
		t.Fatalf("steward prompt missing expected instructions:\n%s", prompt)
	}
	got, err := s.store.Ticket(t.Context(), ticket.ID)
	if err != nil || got.StewardRetries != 1 {
		t.Fatalf("ticket = %+v, err = %v", got, err)
	}
	stats, err := s.store.Stats(t.Context(), 7, "")
	if err != nil || stats.Touches.Reruns != 0 {
		t.Fatalf("stats.Touches = %+v, err = %v", stats.Touches, err)
	}
}

// The run ends as soon as the pull request is open and reviewed, so its
// runner slot is free while CI runs. The control plane merges the pull
// request once its checks pass.
func TestTheRunnerIsFreeWhileChecksRun(t *testing.T) {
	s := startWith(t, options{docker: true, claude: claudeScript, factory: installReviewPipeline})
	s.github.SetChecks([]map[string]string{{"name": "test", "bucket": "pending", "link": "https://ci.example.test/1"}})
	ticket := s.createTicketWithPipeline(t, "with-review")
	s.waitForState(t, ticket.ID, tickets.StatePRReady)
	runs, err := s.store.Runs(t.Context(), ticket.ID)
	if err != nil || len(runs) != 1 || runs[0].Status != tickets.RunSucceeded || runs[0].Report.Summary != "Merges once its checks pass: https://github.com/owner/repo/pull/7" {
		t.Fatalf("runs = %+v, err = %v", runs, err)
	}
	// The runner takes the next job while the first one's checks run.
	next, _, err := s.store.CreateTicket(t.Context(), tickets.NewTicket{Source: "api", Repo: "owner/repo", Title: "Another", Body: "MORE", Agent: "default", CreatedBy: "alice", SourceKey: "api:2"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the next job to start", func() bool {
		runs, err := s.store.Runs(t.Context(), next.ID)
		return err == nil && len(runs) > 0 && runs[0].StartedAt != nil
	})
	if merged := s.github.Merged(); len(merged) != 0 {
		t.Fatalf("merged while a check ran: %v", merged)
	}
	if got, err := s.store.Ticket(t.Context(), ticket.ID); err != nil || got.State != tickets.StatePRReady {
		t.Fatalf("ticket = %+v, err = %v", got, err)
	}
	s.github.SetCommitChecks(`[{"check_runs":[{"name":"test","status":"in_progress"}]}]`, `[[]]`)
	s.github.SetChecks([]map[string]string{{"name": "test", "bucket": "pass", "link": "https://ci.example.test/1"}})
	verifying := s.waitForState(t, ticket.ID, tickets.StateVerifying)
	if verifying.MergeSHA != strings.Repeat("a", 40) || verifying.ReviewedHeadSHA == "" || verifying.ReviewedBaseSHA == "" || verifying.MainVerifiedAt != nil || s.job(t, ticket.ID).State != "verifying" {
		t.Fatalf("awaiting merge checks: %+v", verifying)
	}
	s.github.SetCommitChecks(`[{"check_runs":[{"name":"test","status":"completed","conclusion":"success"}]}]`, `[[]]`)
	done := s.waitForState(t, ticket.ID, tickets.StateDone)
	if done.MainVerifiedAt == nil || !strings.Contains(done.MainCIURL, verifying.MergeSHA) || !strings.Contains(strings.Join(s.github.Calls(), " "), "/commits/"+verifying.MergeSHA+"/check-runs") {
		t.Fatalf("missing merge verification: %+v", done)
	}
	if merged := s.github.Merged(); len(merged) == 0 || merged[0] != "7" {
		t.Fatalf("merged = %v", merged)
	}
	if message, err := s.store.LatestMessage(t.Context(), ticket.ID); err != nil || message != "Merged: https://github.com/owner/repo/pull/7" {
		t.Fatalf("message = %q, err = %v", message, err)
	}
}

// A push GitHub rejects fails the job and says why, and the merge step never
// runs. Before, the publish agent said so in result.md and exited 0, so the
// job was done. The change is saved as a patch the job page links to, because
// the workspace is removed, so the work is not lost.
func TestARejectedPushFailsTheJob(t *testing.T) {
	s := startWith(t, options{claude: func(output string) string {
		return "#!/bin/sh\n" + fakeLaterSteps(output) + "cat > /dev/null\necho postgres > database.txt\ngit add database.txt\ngit commit --quiet -m 'Use Postgres'\n"
	}})
	writeFile(t, filepath.Join(s.remote, "hooks", "pre-receive"), "#!/bin/sh\necho 'refusing to allow a GitHub App to create or update workflow without workflows permission' >&2\nexit 1\n", 0o700)
	ticket := s.createTicket(t)
	s.waitForState(t, ticket.ID, tickets.StateFailed)
	if merged := s.github.Merged(); len(merged) != 0 {
		t.Fatalf("merged = %v", merged)
	}
	runs, err := s.store.Runs(t.Context(), ticket.ID)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %+v, err = %v", runs, err)
	}
	if got := stepStates(runs[0]); got != "checkout=succeeded implement=succeeded publish=failed merge-gate="+protocol.StageSkipped+" merge="+protocol.StageSkipped {
		t.Fatalf("steps = %s", got)
	}
	entries, err := s.store.Entries(t.Context(), ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	last := entries[len(entries)-1].Body
	for _, want := range []string{"GitHub rejected the push", "refusing to allow a GitHub App", "pre-receive hook declined"} {
		if !strings.Contains(last, want) {
			t.Fatalf("the result does not say %q: %s", want, last)
		}
	}
	if view := s.job(t, ticket.ID); view.PRNumber != 0 {
		t.Fatalf("job = %+v", view)
	}
	if !strings.HasSuffix(last, engine.PatchSaved) || !runs[0].Patch {
		t.Fatalf("the result does not say the change is saved: %s (run %+v)", last, runs[0])
	}
	s.waitForCleanup(t, runs[0].ID)
	status, patch := s.call(t, http.MethodGet, "/api/v1/runs/"+runs[0].ID+"/patch", nil)
	if status != http.StatusOK || !strings.Contains(string(patch), "Subject: [PATCH] Use Postgres") || !strings.Contains(string(patch), "+postgres") {
		t.Fatalf("status = %d, patch:\n%s", status, patch)
	}
	// The patch applies to the base branch with git am, which is the advice.
	clone := t.TempDir()
	git(t, clone, "clone", "--quiet", s.remote, ".")
	writeFile(t, filepath.Join(clone, "change.patch"), string(patch), 0o600)
	git(t, clone, "-c", "user.name=a", "-c", "user.email=a@example.com", "am", "--quiet", "change.patch")
	if body, err := os.ReadFile(filepath.Join(clone, "database.txt")); err != nil || string(body) != "postgres\n" {
		t.Fatalf("database.txt = %q, %v", body, err)
	}
}

// A job whose work needed no change pushes nothing and is done without a
// pull request.
func TestAJobThatNeedsNoChangeIsDoneWithoutAPullRequest(t *testing.T) {
	s := startWith(t, options{claude: func(output string) string {
		return "#!/bin/sh\n" + fakeLaterSteps(output) + "cat > /dev/null\n"
	}})
	ticket := s.createTicket(t)
	s.waitForState(t, ticket.ID, tickets.StateDone)
	runs, err := s.store.Runs(t.Context(), ticket.ID)
	if err != nil || len(runs) != 1 || runs[0].Report == nil || runs[0].Report.Summary != "The work needed no change." {
		t.Fatalf("runs = %+v, err = %v", runs, err)
	}
	if got := stepStates(runs[0]); got != "checkout=succeeded implement=succeeded publish=succeeded merge-gate=succeeded merge=succeeded" {
		t.Fatalf("steps = %s", got)
	}
	if view := s.job(t, ticket.ID); view.PRNumber != 0 {
		t.Fatalf("job = %+v", view)
	}
	if branches := git(t, s.remote, "branch", "--list", "machinist/*"); branches != "" {
		t.Fatalf("pushed %q", branches)
	}
}

// A pull request rejected by the merge gate gets a judgment comment on GitHub
// and stays open for human review even when auto-merge is on and code review accepted.
func TestMergeGateCommentsAndHoldsHighRiskPullRequest(t *testing.T) {
	s := startWith(t, options{claude: claudeScript, factory: installReviewPipeline})
	if err := os.WriteFile(filepath.Join(s.output, "gate"), []byte(`{"decision":"human_review","risk":"high","reason":"Adds a destructive SQL database migration."}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ticket := s.createTicketWithPipeline(t, "with-review")
	held := s.waitForState(t, ticket.ID, tickets.StatePRReady)
	if held.MergeGateDecision != "human_review" || held.MergeGateRisk != "high" || held.MergeGateReason != "Adds a destructive SQL database migration." {
		t.Fatalf("persisted merge gate = %+v", held)
	}
	if view := s.job(t, ticket.ID); view.MergeGateDecision != "human_review" || view.MergeGateRisk != "high" || view.MergeGateReason != "Adds a destructive SQL database migration." {
		t.Fatalf("job view = %+v", view)
	}
	if merged := s.github.Merged(); len(merged) != 0 {
		t.Fatalf("high-risk PR must not auto-merge, merged = %v", merged)
	}
	comments := strings.Join(s.github.PRComments(), "\n")
	if !strings.Contains(comments, "Human review required") || !strings.Contains(comments, "destructive SQL database migration") {
		t.Fatalf("expected merge gate judgment comment on PR, got %q", comments)
	}
	runs, err := s.store.Runs(t.Context(), ticket.ID)
	if err != nil || len(runs) != 1 || runs[0].Report == nil || !strings.Contains(runs[0].Report.Summary, "merge gate requires human review (high risk)") {
		t.Fatalf("runs = %+v, err = %v", runs, err)
	}
}

// waitForCleanup waits until a run's workspace and data directory are removed.
func (s *system) waitForCleanup(t *testing.T, runID string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for _, path := range []string{filepath.Join(s.data, "work", runID), filepath.Join(s.data, "runs", runID)} {
		for {
			if _, err := os.Stat(path); os.IsNotExist(err) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s was not removed", path)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func TestFailedMergeCommitChecksFailTheJob(t *testing.T) {
	s := startWith(t, options{docker: true, claude: claudeScript, factory: installReviewPipeline})
	const failureURL = "https://ci.example.test/main-failure"
	sha := strings.Repeat("c", 40)
	s.github.SetMergeSHA(7, sha)
	s.github.SetCommitChecks(`[{"check_runs":[{"name":"test","status":"completed","conclusion":"failure","html_url":"https://ci.example.test/main-failure"}]}]`, `[[]]`)
	job := s.createTicketWithPipeline(t, "with-review")
	failed := s.waitForState(t, job.ID, tickets.StateFailed)
	if failed.MergeSHA != sha || failed.PRState != tickets.PRMerged || failed.MainCIURL != failureURL || failed.MainVerifiedAt != nil || s.job(t, job.ID).State != "failed" {
		t.Fatalf("failed verification: %+v", failed)
	}
	if msg, err := s.store.LatestMessage(t.Context(), job.ID); err != nil || !strings.Contains(msg, sha) || !strings.Contains(msg, failureURL) {
		t.Fatalf("message=%s err=%v", msg, err)
	}
}
