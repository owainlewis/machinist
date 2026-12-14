package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/agentrunner"
	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/controlplane"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/fakegh"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestConsolidatedAgentDefaultsEndToEndSeparateRunner(t *testing.T) {
	// Control plane and runner live in completely separate directories so the
	// runner never sees factory.yaml on disk.
	cpRoot := t.TempDir()
	runnerRoot := t.TempDir()
	binDir := t.TempDir()
	callsLog := filepath.Join(t.TempDir(), "calls.log")
	fakegh.Install(t, "machinist-bot")

	fakeHarnessScript := func(label string, streamLine string) string {
		return fmt.Sprintf(`#!/bin/sh
model=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "--model" ]; then
    model="$arg"
    prev=""
    continue
  fi
  if [ "$arg" = "--model" ]; then
    prev="--model"
  fi
done
if [ -f "$MACHINIST_DIR/factory.yaml" ]; then
  echo "UNEXPECTED_FACTORY_YAML" >> %q
fi
printf '%%s|%%s\n' %q "$model" >> %q
cat > /dev/null
printf '%%s\n' %q
`, callsLog, label, callsLog, streamLine)
	}

	customCodex := filepath.Join(binDir, "custom-codex")
	writeFile(t, filepath.Join(binDir, "codex"), fakeHarnessScript("codex", `{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":5}}`), 0o700)
	writeFile(t, customCodex, fakeHarnessScript("custom-codex", `{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":5}}`), 0o700)
	writeFile(t, filepath.Join(binDir, "claude"), fakeHarnessScript("claude", `{"type":"result","subtype":"success","num_turns":1,"duration_ms":10,"total_cost_usd":0.01,"usage":{"input_tokens":10,"output_tokens":5}}`), 0o700)
	writeFile(t, filepath.Join(binDir, "agy"), fakeHarnessScript("agy", `{"type":"result","status":"success","stats":{"input_tokens":10,"output_tokens":5}}`), 0o700)

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+machinistBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GH_TOKEN", "fixture-github")

	factoryDir := filepath.Join(cpRoot, "factory")
	writeFile(t, filepath.Join(factoryDir, "agents", "implement.md"), "---\n---\nImplement the change.\n", 0o600)
	writeFile(t, filepath.Join(factoryDir, "agents", "review.md"), "---\nharness: claude\n---\nReview the change.\n", 0o600)
	writeFile(t, filepath.Join(factoryDir, "agents", "custom.md"), fmt.Sprintf("---\ncommand: %s\n---\nRun custom codex.\n", customCodex), 0o600)
	writeFile(t, filepath.Join(factoryDir, "scripts", "dual.sh"), "#!/bin/sh\nmachinist agent implement\nmachinist agent review\n", 0o700)
	writeFile(t, filepath.Join(factoryDir, factory.FactoryFileName), `schema_version: "1"
name: e2e-defaults
agent_defaults:
  harness: codex
  model: gpt-5-codex

pipelines:
  default:
    description: Exercises direct steps, script-invoked agents, custom commands, and harness switches.
    steps:
      - name: implement
        agent: implement
      - name: dual
        run: dual.sh
      - name: custom-default
        agent: custom
      - name: custom-switched
        agent: custom
        harness: agy
`, 0o600)

	configPath := filepath.Join(cpRoot, "config.yaml")
	writeFile(t, configPath, "server:\n  listen: 127.0.0.1:0\n  database: tickets.db\n  factory: factory\n\ngithub:\n  handle: machinist-bot\n  repositories: [owner/repo]\n", 0o600)
	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := factory.Load(cfg.Server.Factory)
	if err != nil {
		t.Fatal(err)
	}
	store, err := tickets.Open(cfg.Server.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	logBuf := &lockedBuffer{}
	server, err := controlplane.New(cfg, store, loaded, "test", logBuf)
	if err != nil {
		t.Fatal(err)
	}
	server.SetPollInterval(20 * time.Millisecond)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	listening := make(chan net.Addr, 1)
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.Serve(ctx, func(addr net.Addr) { listening <- addr }) }()
	address := (<-listening).String()

	operatorToken, err := store.CreateToken(t.Context(), "operator", tickets.RoleAll)
	if err != nil {
		t.Fatal(err)
	}
	runnerToken, err := store.CreateToken(t.Context(), "separate-runner", tickets.RoleRunner)
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(runnerRoot, "runner.token"), runnerToken+"\n", 0o600)
	runnerCfgPath := filepath.Join(runnerRoot, "runner.yaml")
	writeFile(t, runnerCfgPath, fmt.Sprintf("control_plane: http://%s\ntoken_file: runner.token\ndata_directory: data\n", address), 0o600)
	runnerCfg, err := config.LoadRunner(runnerCfgPath)
	if err != nil {
		t.Fatal(err)
	}
	local, err := agentrunner.NewLocal(runnerCfg)
	if err != nil {
		t.Fatal(err)
	}
	daemon, err := agentrunner.NewDaemon(runnerCfg, local, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	runnerDone := make(chan error, 1)
	go func() { runnerDone <- daemon.Run(ctx) }()
	defer func() {
		cancel()
		<-runnerDone
		<-serverDone
	}()

	apiGet := func(path string, target any) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+address+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+operatorToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d", path, resp.StatusCode)
		}
		if err := json.NewDecoder(resp.Body).Decode(target); err != nil {
			t.Fatal(err)
		}
	}

	startJob := func(body string) string {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+address+"/machinist/run", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+operatorToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("POST /machinist/run = %d", resp.StatusCode)
		}
		var out struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out.ID
	}

	waitDone := func(ticketID string) tickets.Run {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			tk, err := store.Ticket(t.Context(), ticketID)
			if err != nil {
				t.Fatal(err)
			}
			if tk.State == tickets.StateDone || tk.State == tickets.StateFailed {
				runs, err := store.Runs(t.Context(), ticketID)
				if err != nil || len(runs) == 0 {
					t.Fatalf("Runs(%s): %+v, err=%v", ticketID, runs, err)
				}
				if tk.State != tickets.StateDone {
					t.Fatalf("job %s failed: run=%+v (log:\n%s)", ticketID, runs[0], logBuf.String())
				}
				return runs[0]
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for job %s (log:\n%s)", ticketID, logBuf.String())
		return tickets.Run{}
	}

	// 1. Run default pipeline with no job override and verify display + execution agree.
	id1 := startJob(`{"key":"e2e-defaults-1","pipeline":"default","vars":{"repo":"owner/repo"},"prompt":"Run default"}`)
	var ticketView1 struct {
		Steps []struct {
			Name   string           `json:"name"`
			Agents []protocol.Agent `json:"agents"`
		} `json:"steps"`
	}
	apiGet("/api/v1/tickets/"+id1, &ticketView1)

	run1 := waitDone(id1)
	wantStageAgents1 := [][]protocol.Agent{
		{{Name: "implement", Harness: "codex", Model: "gpt-5-codex"}},
		{
			{Name: "implement", Harness: "codex", Model: "gpt-5-codex"},
			{Name: "review", Harness: "claude", Model: ""},
		},
		{{Name: "custom", Harness: "codex", Model: "gpt-5-codex"}},
		{{Name: "custom", Harness: "agy", Model: ""}},
	}
	if len(ticketView1.Steps) != len(wantStageAgents1) || len(run1.Stages) != len(wantStageAgents1) {
		t.Fatalf("steps=%d stages=%d, want %d", len(ticketView1.Steps), len(run1.Stages), len(wantStageAgents1))
	}
	for i, want := range wantStageAgents1 {
		if !slices.Equal(ticketView1.Steps[i].Agents, want) {
			t.Fatalf("displayed step %d agents = %+v, want %+v", i, ticketView1.Steps[i].Agents, want)
		}
		if !slices.Equal(run1.Stages[i].Agents, want) {
			t.Fatalf("executed stage %d agents = %+v, want %+v", i, run1.Stages[i].Agents, want)
		}
	}

	gotCalls1, err := os.ReadFile(callsLog)
	if err != nil {
		t.Fatal(err)
	}
	wantCalls1 := strings.Join([]string{
		"codex|gpt-5-codex",
		"codex|gpt-5-codex",
		"claude|",
		"custom-codex|gpt-5-codex",
		"agy|",
	}, "\n") + "\n"
	if string(gotCalls1) != wantCalls1 {
		t.Fatalf("executed harness calls (default) =\n%s\nwant:\n%s", gotCalls1, wantCalls1)
	}

	// 2. Run with a job-level harness override ("agy", no model) and verify it beats
	// step, pipeline, agent, and agent_defaults, clearing both gpt-5-codex and custom-codex.
	if err := os.WriteFile(callsLog, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	id2 := startJob(`{"key":"e2e-defaults-2","pipeline":"default","harness":"agy","vars":{"repo":"owner/repo"},"prompt":"Run job override"}`)
	var ticketView2 struct {
		Steps []struct {
			Name   string           `json:"name"`
			Agents []protocol.Agent `json:"agents"`
		} `json:"steps"`
	}
	apiGet("/api/v1/tickets/"+id2, &ticketView2)
	run2 := waitDone(id2)

	wantStageAgents2 := [][]protocol.Agent{
		{{Name: "implement", Harness: "agy", Model: ""}},
		{
			{Name: "implement", Harness: "agy", Model: ""},
			{Name: "review", Harness: "agy", Model: ""},
		},
		{{Name: "custom", Harness: "agy", Model: ""}},
		{{Name: "custom", Harness: "agy", Model: ""}},
	}
	for i, want := range wantStageAgents2 {
		if !slices.Equal(ticketView2.Steps[i].Agents, want) {
			t.Fatalf("job override displayed step %d = %+v, want %+v", i, ticketView2.Steps[i].Agents, want)
		}
		if !slices.Equal(run2.Stages[i].Agents, want) {
			t.Fatalf("job override executed stage %d = %+v, want %+v", i, run2.Stages[i].Agents, want)
		}
	}

	gotCalls2, err := os.ReadFile(callsLog)
	if err != nil {
		t.Fatal(err)
	}
	wantCalls2 := strings.Join([]string{
		"agy|",
		"agy|",
		"agy|",
		"agy|",
		"agy|",
	}, "\n") + "\n"
	if string(gotCalls2) != wantCalls2 {
		t.Fatalf("executed harness calls (job override) =\n%s\nwant:\n%s", gotCalls2, wantCalls2)
	}
}
