package controlplane

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/fakegh"
	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/sources"
	"github.com/owainlewis/machinist/internal/tickets"
)

type reloadFixture struct {
	*fixture
	dir        string
	configPath string
	factoryDir string
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newReloadFixture(t *testing.T) *reloadFixture {
	t.Helper()
	github := fakegh.Install(t, "machinist-bot")
	dir := t.TempDir()
	factoryDir := filepath.Join(dir, "factory")
	writeFile(t, filepath.Join(factoryDir, "agents", "implement.md"), "---\nharness: claude\nmodel: sonnet\n---\nImplement v1.\n")
	writeFile(t, filepath.Join(factoryDir, "prompts", "rules.md"), "Old rules v1.\n")
	writeFile(t, filepath.Join(factoryDir, "scripts", "check.sh"), "#!/bin/sh\necho check-v1\n")
	writeFile(t, filepath.Join(factoryDir, "presets", "default.yaml"), "description: Default v1.\nsteps:\n  - name: work\n    run: echo old-step\n")
	writeFile(t, filepath.Join(factoryDir, "presets", "legacy.yaml"), "description: Legacy preset.\nsteps:\n  - name: legacy-step\n    run: echo legacy-run\n")

	configPath := filepath.Join(dir, "config.yaml")
	writeFile(t, configPath, `server:
  listen: 127.0.0.1:0
  database: .machinist/tickets.db
  factory: factory
  default_preset: default
  run_timeout: 30m

github:
  handle: machinist-bot
  repositories:
    - owner/alpha
`)

	loadedCfg, err := config.LoadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	loadedFac, err := factory.Load(loadedCfg.Server.Factory)
	if err != nil {
		t.Fatal(err)
	}
	store, err := tickets.Open(loadedCfg.Server.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	server, err := New(loadedCfg, store, loadedFac, "v1.2.3", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	token, err := store.CreateToken(t.Context(), "alice", tickets.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(server.Handler())
	t.Cleanup(web.Close)

	return &reloadFixture{
		fixture:    &fixture{server: server, store: store, http: web, token: token, github: github},
		dir:        dir,
		configPath: configPath,
		factoryDir: factoryDir,
	}
}

func (rf *reloadFixture) postReload(t *testing.T, token string) (int, ReloadResult, string) {
	t.Helper()
	resp, body := rf.call(t, http.MethodPost, "/api/v1/reload", token, nil)
	if resp.StatusCode == http.StatusOK {
		var result ReloadResult
		if err := json.Unmarshal(body, &result); err != nil {
			t.Fatalf("decode reload result: %v (%s)", err, body)
		}
		return resp.StatusCode, result, ""
	}
	var failure struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &failure)
	return resp.StatusCode, ReloadResult{}, failure.Error
}

func TestReloadAppliesConfigAndFactoryChanges(t *testing.T) {
	t.Setenv(config.LinearTokenEnv, "lin_test_token")
	rf := newReloadFixture(t)

	// No-op reload reports no changes and no restart-needed settings.
	status, res, errMsg := rf.postReload(t, rf.token)
	if status != http.StatusOK || len(res.Changed) != 0 || len(res.RestartNeeded) != 0 {
		t.Fatalf("no-op reload = %d %+v err=%q", status, res, errMsg)
	}

	// Update config.yaml and every part of the factory.
	writeFile(t, rf.configPath, `server:
  listen: 127.0.0.1:0
  database: .machinist/tickets.db
  factory: factory
  default_preset: fast
  run_timeout: 45m

github:
  handle: new-bot
  auto_merge: false
  steward_retries: 4
  repositories:
    - owner/beta

linear:
  app_user_id: app-1
  allowed_users: [user-1]
  poll_interval: 30s
  teams:
    ENG: owner/beta
`)
	writeFile(t, filepath.Join(rf.factoryDir, "agents", "implement.md"), "---\nharness: codex\nmodel: gpt-5-codex\n---\nImplement v2.\n")
	writeFile(t, filepath.Join(rf.factoryDir, "agents", "review.md"), "---\nharness: claude\n---\nReview v1.\n")
	writeFile(t, filepath.Join(rf.factoryDir, "prompts", "rules.md"), "New rules v2.\n")
	writeFile(t, filepath.Join(rf.factoryDir, "scripts", "lint.sh"), "#!/bin/sh\necho lint\n")
	writeFile(t, filepath.Join(rf.factoryDir, "presets", "fast.yaml"), "description: Fast preset.\nsteps:\n  - name: work\n    agent: implement\n")
	writeFile(t, filepath.Join(rf.factoryDir, "presets", "default.yaml"), "description: Default v2.\nsteps:\n  - name: work\n    run: echo new-step\n")
	writeFile(t, filepath.Join(rf.factoryDir, "automations", "nightly.md"), "---\nschedule: \"0 9 * * *\"\ntimezone: UTC\nrepo: owner/beta\npreset: fast\n---\nRun nightly checks.\n")

	status, res, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusOK {
		t.Fatalf("reload failed: %d %q", status, errMsg)
	}
	if len(res.RestartNeeded) != 0 {
		t.Fatalf("unexpected restart_needed: %v", res.RestartNeeded)
	}
	for _, want := range []string{
		"server.default_pipeline: default -> fast",
		"server.run_timeout: 30m0s -> 45m0s",
		"github.handle: machinist-bot -> new-bot",
		"github.auto_merge: true -> false",
		"github.steward_retries: 2 -> 4",
		"github.repositories: added owner/beta; removed owner/alpha",
		"linear: enabled",
		"pipeline added: fast",
		"pipeline updated: default",
		"agent added: review",
		"agent updated: implement",
		"prompt updated: rules.md",
		"script added: lint.sh",
		"automation added: nightly",
	} {
		if !slices.Contains(res.Changed, want) {
			t.Fatalf("changed = %q, missing %q", res.Changed, want)
		}
	}

	// Verify live endpoints serve the reloaded state.
	resp, body := rf.call(t, http.MethodGet, "/api/v1/repositories", rf.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "owner/beta") || strings.Contains(string(body), "owner/alpha") {
		t.Fatalf("repositories = %d %s", resp.StatusCode, body)
	}
	resp, body = rf.call(t, http.MethodGet, "/api/v1/presets", rf.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"default":"fast"`) || !strings.Contains(string(body), `"name":"fast"`) {
		t.Fatalf("presets = %d %s", resp.StatusCode, body)
	}
	resp, body = rf.call(t, http.MethodGet, "/api/v1/agents", rf.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"name":"review"`) || !strings.Contains(string(body), `"harness":"codex"`) {
		t.Fatalf("agents = %d %s", resp.StatusCode, body)
	}
	resp, body = rf.call(t, http.MethodGet, "/api/v1/automations", rf.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"name":"nightly"`) {
		t.Fatalf("automations = %d %s", resp.StatusCode, body)
	}
	resp, body = rf.call(t, http.MethodGet, "/api/v1/settings/github", rf.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"handle":"new-bot"`) || !strings.Contains(string(body), `"auto_merge":false`) {
		t.Fatalf("github settings = %d %s", resp.StatusCode, body)
	}
	resp, body = rf.call(t, http.MethodGet, "/api/v1/settings/linear", rf.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"enabled":true`) || !strings.Contains(string(body), `"poll_seconds":30`) {
		t.Fatalf("linear settings = %d %s", resp.StatusCode, body)
	}

	// Disable Linear and remove the automation & legacy preset, then reload again.
	writeFile(t, rf.configPath, `server:
  listen: 127.0.0.1:0
  database: .machinist/tickets.db
  factory: factory
  default_preset: default
  run_timeout: 45m

github:
  handle: new-bot
  auto_merge: false
  steward_retries: 4
  repositories:
    - owner/beta
`)
	if err := os.Remove(filepath.Join(rf.factoryDir, "automations", "nightly.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(rf.factoryDir, "presets", "legacy.yaml")); err != nil {
		t.Fatal(err)
	}
	status, res, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusOK {
		t.Fatalf("second reload failed: %d %q", status, errMsg)
	}
	for _, want := range []string{"linear: disabled", "pipeline removed: legacy", "automation removed: nightly"} {
		if !slices.Contains(res.Changed, want) {
			t.Fatalf("changed = %q, missing %q", res.Changed, want)
		}
	}
	resp, body = rf.call(t, http.MethodGet, "/api/v1/settings/linear", rf.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"enabled":false`) {
		t.Fatalf("linear settings after disable = %d %s", resp.StatusCode, body)
	}
}

func TestReloadRejectsInvalidConfigOrFactoryAndKeepsPreviousState(t *testing.T) {
	rf := newReloadFixture(t)
	origConfig, err := os.ReadFile(rf.configPath)
	if err != nil {
		t.Fatal(err)
	}
	origPreset, err := os.ReadFile(filepath.Join(rf.factoryDir, "presets", "default.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	assertUnchanged := func(t *testing.T) {
		t.Helper()
		resp, body := rf.call(t, http.MethodGet, "/api/v1/repositories", rf.token, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "owner/alpha") {
			t.Fatalf("repositories changed after failed reload: %d %s", resp.StatusCode, body)
		}
		resp, body = rf.call(t, http.MethodGet, "/api/v1/presets", rf.token, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"default":"default"`) || !strings.Contains(string(body), "echo old-step") {
			t.Fatalf("presets changed after failed reload: %d %s", resp.StatusCode, body)
		}
	}

	t.Run("bad factory preset", func(t *testing.T) {
		writeFile(t, filepath.Join(rf.factoryDir, "presets", "default.yaml"), "description: Broken.\nsteps:\n  - name: bad\n    agent: nonexistent-agent\n")
		t.Cleanup(func() { writeFile(t, filepath.Join(rf.factoryDir, "presets", "default.yaml"), string(origPreset)) })
		status, _, errMsg := rf.postReload(t, rf.token)
		if status != http.StatusBadRequest || !strings.Contains(errMsg, "nonexistent-agent") {
			t.Fatalf("status = %d, err = %q", status, errMsg)
		}
		assertUnchanged(t)
	})

	t.Run("a different forge", func(t *testing.T) {
		writeFile(t, rf.configPath, string(origConfig)+"\nforge:\n  kind: gitea\n  url: https://git.example.com\n")
		t.Cleanup(func() { writeFile(t, rf.configPath, string(origConfig)) })
		status, _, errMsg := rf.postReload(t, rf.token)
		if status != http.StatusBadRequest || !strings.Contains(errMsg, "cannot change forge on reload") {
			t.Fatalf("status = %d, err = %q", status, errMsg)
		}
		assertUnchanged(t)
	})

	t.Run("unknown key in config.yaml", func(t *testing.T) {
		writeFile(t, rf.configPath, string(origConfig)+"\nbogus_key: true\n")
		t.Cleanup(func() { writeFile(t, rf.configPath, string(origConfig)) })
		status, _, errMsg := rf.postReload(t, rf.token)
		if status != http.StatusBadRequest || !strings.Contains(errMsg, "unknown key bogus_key") {
			t.Fatalf("status = %d, err = %q", status, errMsg)
		}
		assertUnchanged(t)
	})

	t.Run("out of range github.steward_retries", func(t *testing.T) {
		writeFile(t, rf.configPath, string(origConfig)+"  steward_retries: 9\n")
		t.Cleanup(func() { writeFile(t, rf.configPath, string(origConfig)) })
		status, _, errMsg := rf.postReload(t, rf.token)
		if status != http.StatusBadRequest || !strings.Contains(errMsg, "github.steward_retries") {
			t.Fatalf("status = %d, err = %q", status, errMsg)
		}
		assertUnchanged(t)
	})

	t.Run("automation references removed repository", func(t *testing.T) {
		autoPath := filepath.Join(rf.factoryDir, "automations", "bad.md")
		writeFile(t, autoPath, "---\nschedule: \"0 9 * * *\"\ntimezone: UTC\nrepo: owner/unknown\npreset: default\n---\nCheck things.\n")
		t.Cleanup(func() { _ = os.Remove(autoPath) })
		status, _, errMsg := rf.postReload(t, rf.token)
		if status != http.StatusBadRequest || !strings.Contains(errMsg, "owner/unknown") {
			t.Fatalf("status = %d, err = %q", status, errMsg)
		}
		assertUnchanged(t)
	})

	t.Run("missing github.handle", func(t *testing.T) {
		writeFile(t, rf.configPath, "server:\n  listen: 127.0.0.1:0\n  database: .machinist/tickets.db\n  factory: factory\n")
		t.Cleanup(func() { writeFile(t, rf.configPath, string(origConfig)) })
		status, _, errMsg := rf.postReload(t, rf.token)
		if status != http.StatusBadRequest || !strings.Contains(errMsg, "github.handle") {
			t.Fatalf("status = %d, err = %q", status, errMsg)
		}
		assertUnchanged(t)
	})

	t.Run("github app rejects step longer than token lifetime", func(t *testing.T) {
		keyPath := writeAppKey(t)
		writeFile(t, rf.configPath, "server:\n  listen: 127.0.0.1:0\n  database: .machinist/tickets.db\n  factory: factory\n  run_timeout: 2h\n\ngithub:\n  handle: machinist-bot\n  repositories:\n    - owner/alpha\n  app:\n    id: 7\n    private_key_file: "+keyPath+"\n")
		t.Cleanup(func() { writeFile(t, rf.configPath, string(origConfig)) })
		status, _, errMsg := rf.postReload(t, rf.token)
		if status != http.StatusBadRequest || !strings.Contains(errMsg, "GitHub App tokens last") {
			t.Fatalf("status = %d, err = %q", status, errMsg)
		}
		if rf.server.state().app != nil {
			t.Fatal("failed reload mutated server.app")
		}
		assertUnchanged(t)
	})
}

func TestReloadNamesRestartRequiredSettingsAndDoesNotApplyThem(t *testing.T) {
	rf := newReloadFixture(t)
	origState := rf.server.state().config.Server

	writeFile(t, rf.configPath, `server:
  listen: 127.0.0.1:9999
  database: .machinist/other.db
  factory: factory
  default_preset: default
  tls_cert: cert.pem
  tls_key: key.pem

github:
  handle: machinist-bot
  repositories:
    - owner/alpha
    - owner/gamma
`)

	status, res, errMsg := rf.postReload(t, rf.token)
	if status != http.StatusOK {
		t.Fatalf("reload failed: %d %q", status, errMsg)
	}
	wantRestart := []string{"server.listen", "server.database", "server.tls_cert", "server.tls_key"}
	if !slices.Equal(res.RestartNeeded, wantRestart) {
		t.Fatalf("restart_needed = %v, want %v", res.RestartNeeded, wantRestart)
	}
	if !slices.Contains(res.Changed, "github.repositories: added owner/gamma") {
		t.Fatalf("changed = %v, expected reloadable repo addition to still apply", res.Changed)
	}

	// Restart-only fields kept their startup values on the live server.
	cur := rf.server.state().config.Server
	if cur.Listen != origState.Listen || cur.Database != origState.Database || cur.TLSCert != origState.TLSCert || cur.TLSKey != origState.TLSKey {
		t.Fatalf("restart-only settings were mutated: got %+v, want %+v", cur, origState)
	}

	// Reloadable repository change took effect.
	resp, body := rf.call(t, http.MethodGet, "/api/v1/repositories", rf.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "owner/gamma") {
		t.Fatalf("repositories = %d %s", resp.StatusCode, body)
	}

	// A second reload without restarting still reports the same restart-needed settings.
	status, res, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusOK || len(res.Changed) != 0 || !slices.Equal(res.RestartNeeded, wantRestart) {
		t.Fatalf("second reload = %d %+v err=%q", status, res, errMsg)
	}
}

func TestReloadKeepsAlreadyQueuedAndRunningJobsOnTheirOriginalJobDefinition(t *testing.T) {
	rf := newReloadFixture(t)
	runnerToken := rf.newToken(t, "runner-1", tickets.RoleRunner)

	// Job 1: running before reload.
	t1, _, err := rf.server.intake.Run(t.Context(), sources.RunRequest{
		Key: "job-1", Preset: "default", Vars: map[string]string{"repo": "owner/alpha"}, Prompt: "Running job",
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := rf.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	resp, body := rf.call(t, http.MethodPost, "/api/v1/runners/poll", runnerToken, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("poll job-1 = %d %s", resp.StatusCode, body)
	}
	var runningReq runner.RunRequest
	if err := json.Unmarshal(body, &runningReq); err != nil {
		t.Fatal(err)
	}
	if runningReq.TicketID != t1.ID {
		t.Fatalf("claimed %s, want %s", runningReq.TicketID, t1.ID)
	}

	// Job 2: queued before reload using the "legacy" preset (which will be deleted in reload).
	t2, _, err := rf.server.intake.Run(t.Context(), sources.RunRequest{
		Key: "job-2", Preset: "legacy", Vars: map[string]string{"repo": "owner/alpha"}, Prompt: "Queued legacy job",
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := rf.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Job 3: created before reload (awaiting Tick) using "default" preset (which will be edited in reload).
	t3, _, err := rf.server.intake.Run(t.Context(), sources.RunRequest{
		Key: "job-3", Preset: "default", Vars: map[string]string{"repo": "owner/alpha"}, Prompt: "Awaiting job",
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}

	// Now edit config & factory and reload: edit default preset + rules.md, delete legacy preset, change auto_merge & run_timeout.
	writeFile(t, rf.configPath, `server:
  listen: 127.0.0.1:0
  database: .machinist/tickets.db
  factory: factory
  default_preset: default
  run_timeout: 15m

github:
  handle: reloaded-bot
  auto_merge: false
  repositories:
    - owner/alpha
`)
	writeFile(t, filepath.Join(rf.factoryDir, "presets", "default.yaml"), "description: Default v2.\nsteps:\n  - name: work-v2\n    run: echo new-step\n")
	writeFile(t, filepath.Join(rf.factoryDir, "prompts", "rules.md"), "New rules v2.\n")
	if err := os.Remove(filepath.Join(rf.factoryDir, "presets", "legacy.yaml")); err != nil {
		t.Fatal(err)
	}

	status, _, errMsg := rf.postReload(t, rf.token)
	if status != http.StatusOK {
		t.Fatalf("reload failed: %d %q", status, errMsg)
	}

	// Running Job 1 continues heartbeating and completes cleanly.
	if resp, body := rf.call(t, http.MethodPost, "/api/v1/runs/"+runningReq.RunID+"/heartbeat", runnerToken, struct{}{}); resp.StatusCode != http.StatusOK {
		t.Fatalf("heartbeat job-1 = %d %s", resp.StatusCode, body)
	}
	if resp, body := rf.call(t, http.MethodPost, "/api/v1/runs/"+runningReq.RunID+"/complete", runnerToken, protocol.Completion{
		State:  tickets.RunSucceeded,
		Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Done."},
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete job-1 = %d %s", resp.StatusCode, body)
	}

	// Queued Job 2 (whose preset "legacy" was deleted) still shows its original steps and claims with its original definition.
	resp, body = rf.call(t, http.MethodGet, "/api/v1/tickets/"+t2.ID, rf.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"name":"legacy-step"`) {
		t.Fatalf("get ticket job-2 = %d %s", resp.StatusCode, body)
	}
	resp, body = rf.call(t, http.MethodPost, "/api/v1/runners/poll", runnerToken, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("poll job-2 = %d %s", resp.StatusCode, body)
	}
	var req2 runner.RunRequest
	if err := json.Unmarshal(body, &req2); err != nil {
		t.Fatal(err)
	}
	if req2.TicketID != t2.ID || len(req2.Steps) != 1 || req2.Steps[0].Run != "echo legacy-run" || req2.Files["prompts/rules.md"] != "Old rules v1.\n" || req2.Vars["auto_merge"] != "true" || req2.GitName != "machinist-bot" || req2.TimeoutMillis != (30*time.Minute).Milliseconds() {
		t.Fatalf("job-2 got mutated definition: %+v", req2)
	}

	// Job 3 (created before reload, ticked after reload) also keeps its original "default" v1 definition.
	if err := rf.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	resp, body = rf.call(t, http.MethodPost, "/api/v1/runners/poll", runnerToken, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("poll job-3 = %d %s", resp.StatusCode, body)
	}
	var req3 runner.RunRequest
	if err := json.Unmarshal(body, &req3); err != nil {
		t.Fatal(err)
	}
	if req3.TicketID != t3.ID || len(req3.Steps) != 1 || req3.Steps[0].Name != "work" || req3.Steps[0].Run != "echo old-step" || req3.Files["prompts/rules.md"] != "Old rules v1.\n" {
		t.Fatalf("job-3 got mutated definition: %+v", req3)
	}

	// A new job created AFTER reload gets the new definition.
	t4, _, err := rf.server.intake.Run(t.Context(), sources.RunRequest{
		Key: "job-4", Preset: "default", Vars: map[string]string{"repo": "owner/alpha"}, Prompt: "New job",
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := rf.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	resp, body = rf.call(t, http.MethodPost, "/api/v1/runners/poll", runnerToken, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("poll job-4 = %d %s", resp.StatusCode, body)
	}
	var req4 runner.RunRequest
	if err := json.Unmarshal(body, &req4); err != nil {
		t.Fatal(err)
	}
	if req4.TicketID != t4.ID || len(req4.Steps) != 1 || req4.Steps[0].Name != "work-v2" || req4.Steps[0].Run != "echo new-step" || req4.Files["prompts/rules.md"] != "New rules v2.\n" || req4.Vars["auto_merge"] != "false" || req4.GitName != "reloaded-bot" || req4.TimeoutMillis != (15*time.Minute).Milliseconds() {
		t.Fatalf("job-4 did not get reloaded definition: %+v", req4)
	}

	// A new job requesting the removed "legacy" preset is rejected.
	if _, _, err := rf.server.intake.Run(t.Context(), sources.RunRequest{
		Key: "job-5", Preset: "legacy", Vars: map[string]string{"repo": "owner/alpha"}, Prompt: "Should fail",
	}, "alice"); err == nil || !strings.Contains(err.Error(), `pipeline "legacy" does not exist`) {
		t.Fatalf("expected missing preset error, got %v", err)
	}
}

func TestReloadRequiresFullOperatorToken(t *testing.T) {
	rf := newReloadFixture(t)
	runnerToken := rf.newToken(t, "runner-1", tickets.RoleRunner)
	readToken := rf.newScopedToken(t, "watcher", tickets.ScopeRead)
	runToken := rf.newScopedToken(t, "bot", tickets.ScopeRun)

	for _, tc := range []struct {
		name  string
		token string
		want  int
	}{
		{"unauthenticated", "", http.StatusUnauthorized},
		{"runner token", runnerToken, http.StatusForbidden},
		{"read scope", readToken, http.StatusForbidden},
		{"run scope", runToken, http.StatusForbidden},
		{"full operator", rf.token, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, _, errMsg := rf.postReload(t, tc.token)
			if status != tc.want {
				t.Fatalf("status = %d, want %d (err=%q)", status, tc.want, errMsg)
			}
		})
	}
}

func TestReloadConcurrentReadsAndServeLinearLifecycle(t *testing.T) {
	t.Setenv(config.LinearTokenEnv, "lin_test_token")
	rf := newReloadFixture(t)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	listening := make(chan net.Addr, 1)
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- rf.server.Serve(ctx, func(addr net.Addr) { listening <- addr })
	}()
	addr := <-listening
	baseURL := "http://" + addr.String()

	var wg sync.WaitGroup
	stopReaders := make(chan struct{})
	for _, path := range []string{"/api/v1/presets", "/api/v1/agents", "/api/v1/automations", "/api/v1/repositories", "/api/v1/settings/linear"} {
		wg.Add(1)
		go func(route string) {
			defer wg.Done()
			client := &http.Client{Timeout: 5 * time.Second}
			for {
				select {
				case <-stopReaders:
					return
				default:
				}
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+route, nil)
				if err != nil {
					return
				}
				req.Header.Set("Authorization", "Bearer "+rf.token)
				resp, err := client.Do(req)
				if err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
				}
			}
		}(path)
	}

	// Toggle Linear on and off while Serve and concurrent readers run.
	for i := range 3 {
		if i%2 == 0 {
			writeFile(t, rf.configPath, `server:
  listen: 127.0.0.1:0
  database: .machinist/tickets.db
  factory: factory
  default_preset: default

github:
  handle: machinist-bot
  repositories:
    - owner/alpha

linear:
  app_user_id: app-1
  allowed_users: [user-1]
  poll_interval: 10m
  teams:
    ENG: owner/alpha
`)
		} else {
			writeFile(t, rf.configPath, `server:
  listen: 127.0.0.1:0
  database: .machinist/tickets.db
  factory: factory
  default_preset: default

github:
  handle: machinist-bot
  repositories:
    - owner/alpha
`)
		}
		if _, err := rf.server.Reload(ctx); err != nil {
			t.Fatalf("reload %d: %v", i, err)
		}
	}

	close(stopReaders)
	wg.Wait()
	cancel()
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("serve error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not stop after cancellation")
	}
}

func TestReloadConcurrentWithServeStartup(t *testing.T) {
	rf := newReloadFixture(t)
	for range 5 {
		ctx, cancel := context.WithCancel(t.Context())
		reloaded := make(chan error, 1)
		serveDone := make(chan error, 1)
		go func() {
			serveDone <- rf.server.Serve(ctx, func(net.Addr) {
				go func() {
					_, err := rf.server.Reload(ctx)
					reloaded <- err
				}()
			})
		}()
		if err := <-reloaded; err != nil {
			cancel()
			t.Fatalf("concurrent Reload during Serve startup: %v", err)
		}
		cancel()
		select {
		case err := <-serveDone:
			if err != nil {
				t.Fatalf("Serve error: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Serve did not stop after cancellation")
		}
	}
}

func TestReloadCancelledAndRerunQueuedTicketUsesReloadedConfig(t *testing.T) {
	reloadConfigV2 := func(t *testing.T, rf *reloadFixture) {
		t.Helper()
		writeFile(t, rf.configPath, `server:
  listen: 127.0.0.1:0
  database: .machinist/tickets.db
  factory: factory
  default_preset: default
  run_timeout: 15m

github:
  handle: reloaded-bot
  auto_merge: false
  repositories:
    - owner/alpha
`)
		writeFile(t, filepath.Join(rf.factoryDir, "presets", "default.yaml"), "description: Default v2.\nsteps:\n  - name: work-v2\n    run: echo new-step\n")
		writeFile(t, filepath.Join(rf.factoryDir, "prompts", "rules.md"), "New rules v2.\n")
	}

	assertReloadedRun := func(t *testing.T, req runner.RunRequest, ticketID string) {
		t.Helper()
		if req.TicketID != ticketID || len(req.Steps) != 1 || req.Steps[0].Name != "work-v2" || req.Steps[0].Run != "echo new-step" || req.Files["prompts/rules.md"] != "New rules v2.\n" || req.Vars["auto_merge"] != "false" || req.GitName != "reloaded-bot" || req.TimeoutMillis != (15*time.Minute).Milliseconds() {
			t.Fatalf("rerun got stale pre-reload definition: %+v", req)
		}
	}

	t.Run("cancel and rerun via HTTP API", func(t *testing.T) {
		rf := newReloadFixture(t)
		runnerToken := rf.newToken(t, "runner-1", tickets.RoleRunner)

		tk, _, err := rf.server.intake.Run(t.Context(), sources.RunRequest{
			Key: "rerun-http", Preset: "default", Vars: map[string]string{"repo": "owner/alpha"}, Prompt: "Queued job",
		}, "alice")
		if err != nil {
			t.Fatal(err)
		}
		if err := rf.server.engine.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}

		reloadConfigV2(t, rf)
		if status, _, errMsg := rf.postReload(t, rf.token); status != http.StatusOK {
			t.Fatalf("reload failed: %d %q", status, errMsg)
		}

		// Still pinned while queued before cancel.
		resp, body := rf.call(t, http.MethodGet, "/api/v1/tickets/"+tk.ID, rf.token, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"name":"work"`) {
			t.Fatalf("pre-cancel getTicket = %d %s", resp.StatusCode, body)
		}

		if resp, body := rf.call(t, http.MethodPost, "/api/v1/tickets/"+tk.ID+"/cancel", rf.token, nil); resp.StatusCode != http.StatusOK {
			t.Fatalf("cancel = %d %s", resp.StatusCode, body)
		}
		if resp, body := rf.call(t, http.MethodPost, "/api/v1/tickets/"+tk.ID+"/rerun", rf.token, nil); resp.StatusCode != http.StatusOK {
			t.Fatalf("rerun = %d %s", resp.StatusCode, body)
		}

		// After cancel + rerun, getTicket must reflect the reloaded preset steps.
		resp, body = rf.call(t, http.MethodGet, "/api/v1/tickets/"+tk.ID, rf.token, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"name":"work-v2"`) {
			t.Fatalf("post-rerun getTicket = %d %s", resp.StatusCode, body)
		}

		if err := rf.server.engine.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		resp, body = rf.call(t, http.MethodPost, "/api/v1/runners/poll", runnerToken, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("poll rerun = %d %s", resp.StatusCode, body)
		}
		var req runner.RunRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		assertReloadedRun(t, req, tk.ID)
	})

	t.Run("direct store cancel and rerun invalidates stale pin", func(t *testing.T) {
		rf := newReloadFixture(t)
		runnerToken := rf.newToken(t, "runner-1", tickets.RoleRunner)

		tk, _, err := rf.server.intake.Run(t.Context(), sources.RunRequest{
			Key: "rerun-store", Preset: "default", Vars: map[string]string{"repo": "owner/alpha"}, Prompt: "Queued job",
		}, "alice")
		if err != nil {
			t.Fatal(err)
		}
		if err := rf.server.engine.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}

		reloadConfigV2(t, rf)
		if status, _, errMsg := rf.postReload(t, rf.token); status != http.StatusOK {
			t.Fatalf("reload failed: %d %q", status, errMsg)
		}

		// Cancel and rerun directly via store (as trackers do) without HTTP unpin.
		if _, err := rf.store.Cancel(t.Context(), tk.ID, "linear"); err != nil {
			t.Fatal(err)
		}
		if _, err := rf.store.Rerun(t.Context(), tk.ID, "linear"); err != nil {
			t.Fatal(err)
		}

		resp, body := rf.call(t, http.MethodGet, "/api/v1/tickets/"+tk.ID, rf.token, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"name":"work-v2"`) {
			t.Fatalf("post-rerun getTicket = %d %s", resp.StatusCode, body)
		}

		if err := rf.server.engine.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		resp, body = rf.call(t, http.MethodPost, "/api/v1/runners/poll", runnerToken, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("poll rerun = %d %s", resp.StatusCode, body)
		}
		var req runner.RunRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		assertReloadedRun(t, req, tk.ID)
	})

	t.Run("claimed between QueuedTickets and Engine.Reload then replied to", func(t *testing.T) {
		rf := newReloadFixture(t)
		runnerToken := rf.newToken(t, "runner-1", tickets.RoleRunner)

		tk, _, err := rf.server.intake.Run(t.Context(), sources.RunRequest{
			Key: "race-reply", Preset: "default", Vars: map[string]string{"repo": "owner/alpha"}, Prompt: "Queued job",
		}, "alice")
		if err != nil {
			t.Fatal(err)
		}
		if err := rf.server.engine.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}

		// Snapshot queued tickets and v1 state before the runner claims the run.
		origState := rf.server.state()
		staleQueued, err := rf.store.QueuedTickets(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		// Runner claims and completes the pre-reload run.
		resp, body := rf.call(t, http.MethodPost, "/api/v1/runners/poll", runnerToken, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("poll initial = %d %s", resp.StatusCode, body)
		}
		var firstReq runner.RunRequest
		if err := json.Unmarshal(body, &firstReq); err != nil {
			t.Fatal(err)
		}
		if resp, body := rf.call(t, http.MethodPost, "/api/v1/runs/"+firstReq.RunID+"/complete", runnerToken, protocol.Completion{
			State:  tickets.RunSucceeded,
			Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Done."},
		}); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("complete initial = %d %s", resp.StatusCode, body)
		}

		// Apply reloaded config and re-inject a stale v1 pin (simulating
		// ClaimRun interleaving between QueuedTickets and Engine.Reload).
		reloadConfigV2(t, rf)
		if status, _, errMsg := rf.postReload(t, rf.token); status != http.StatusOK {
			t.Fatalf("reload failed: %d %q", status, errMsg)
		}
		st := rf.server.state()
		rf.server.engine.Reload(nil, origState.factory, origState.config.Server.RunDeadline(), origState.config.GitHub.Handle, origState.config.GitHub.AutoMerges(), origState.config.GitHub.StewardRetryLimit(), nil, nil)
		rf.server.engine.Reload(staleQueued, st.factory, st.config.Server.RunDeadline(), st.config.GitHub.Handle, st.config.GitHub.AutoMerges(), st.config.GitHub.StewardRetryLimit(), nil, nil)
		if rf.server.engine.PinnedFactory(tk.ID, staleQueued[0].UpdatedAt) != origState.factory {
			t.Fatal("expected stale v1 pin to be present for pre-claim generation")
		}

		// Reply on the finished ticket to start a new post-reload run.
		if _, err := rf.store.Reply(t.Context(), tk.ID, "alice", []tickets.Comment{{Body: "Try again."}}); err != nil {
			t.Fatal(err)
		}
		resp, body = rf.call(t, http.MethodGet, "/api/v1/tickets/"+tk.ID, rf.token, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"name":"work-v2"`) {
			t.Fatalf("post-reply getTicket = %d %s", resp.StatusCode, body)
		}
		if err := rf.server.engine.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		resp, body = rf.call(t, http.MethodPost, "/api/v1/runners/poll", runnerToken, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("poll reply = %d %s", resp.StatusCode, body)
		}
		var secondReq runner.RunRequest
		if err := json.Unmarshal(body, &secondReq); err != nil {
			t.Fatal(err)
		}
		assertReloadedRun(t, secondReq, tk.ID)
	})
}

func TestReloadGetTicketWaitingForHonorsPinnedFactory(t *testing.T) {
	rf := newReloadFixture(t)
	runnerToken := rf.newToken(t, "claude-runner", tickets.RoleRunner)

	// Configure presets with distinct harness needs before reload:
	// - default: claude
	// - review: codex
	// - legacy: codex (will be removed on reload)
	writeFile(t, filepath.Join(rf.factoryDir, "agents", "coder.md"), "---\nharness: claude\n---\nCode.\n")
	writeFile(t, filepath.Join(rf.factoryDir, "agents", "reviewer.md"), "---\nharness: codex\n---\nReview.\n")
	writeFile(t, filepath.Join(rf.factoryDir, "presets", "default.yaml"), "description: Default.\nsteps:\n  - name: code\n    agent: coder\n")
	writeFile(t, filepath.Join(rf.factoryDir, "presets", "review.yaml"), "description: Review.\nsteps:\n  - name: review\n    agent: reviewer\n")
	writeFile(t, filepath.Join(rf.factoryDir, "presets", "legacy.yaml"), "description: Legacy.\nsteps:\n  - name: legacy-review\n    agent: reviewer\n")
	if status, _, errMsg := rf.postReload(t, rf.token); status != http.StatusOK {
		t.Fatalf("initial reload failed: %d %q", status, errMsg)
	}

	// Register an online probed runner that only has claude (no codex).
	if resp, body := rf.call(t, http.MethodPost, "/api/v1/runners/poll", runnerToken, protocol.PollRequest{
		Harnesses: []string{protocol.StepsHarness, "claude"},
		Probed:    true,
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("initial runner poll = %d %s", resp.StatusCode, body)
	}

	waitingFor := func(id string) []string {
		t.Helper()
		resp, body := rf.call(t, http.MethodGet, "/api/v1/tickets/"+id, rf.token, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("getTicket(%s) = %d %s", id, resp.StatusCode, body)
		}
		var detail struct {
			WaitingFor []string `json:"waiting_for"`
		}
		if err := json.Unmarshal(body, &detail); err != nil {
			t.Fatalf("decode ticket detail: %v (%s)", err, body)
		}
		return detail.WaitingFor
	}

	// Queue three tickets before reload.
	tReview, _, err := rf.server.intake.Run(t.Context(), sources.RunRequest{
		Key: "wf-review", Preset: "review", Vars: map[string]string{"repo": "owner/alpha"}, Prompt: "Review",
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	tLegacy, _, err := rf.server.intake.Run(t.Context(), sources.RunRequest{
		Key: "wf-legacy", Preset: "legacy", Vars: map[string]string{"repo": "owner/alpha"}, Prompt: "Legacy",
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	tDefault, _, err := rf.server.intake.Run(t.Context(), sources.RunRequest{
		Key: "wf-default", Preset: "default", Vars: map[string]string{"repo": "owner/alpha"}, Prompt: "Default",
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := rf.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Reload: swap harness needs (default -> codex, review -> claude) and remove legacy.
	writeFile(t, filepath.Join(rf.factoryDir, "presets", "default.yaml"), "description: Default v2.\nsteps:\n  - name: code\n    agent: reviewer\n")
	writeFile(t, filepath.Join(rf.factoryDir, "presets", "review.yaml"), "description: Review v2.\nsteps:\n  - name: review\n    agent: coder\n")
	if err := os.Remove(filepath.Join(rf.factoryDir, "presets", "legacy.yaml")); err != nil {
		t.Fatal(err)
	}
	if status, _, errMsg := rf.postReload(t, rf.token); status != http.StatusOK {
		t.Fatalf("swap reload failed: %d %q", status, errMsg)
	}

	// Pinned tickets report waiting_for from their pinned factory, matching Assign.
	if got := waitingFor(tReview.ID); !slices.Equal(got, []string{"codex"}) {
		t.Fatalf("pinned review waiting_for = %v, want [codex]", got)
	}
	if got := waitingFor(tLegacy.ID); !slices.Equal(got, []string{"codex"}) {
		t.Fatalf("pinned removed legacy waiting_for = %v, want [codex]", got)
	}
	if got := waitingFor(tDefault.ID); len(got) != 0 {
		t.Fatalf("pinned default waiting_for = %v, want empty", got)
	}

	// The claude-only runner claims the pinned default ticket (and cannot claim review or legacy).
	resp, body := rf.call(t, http.MethodPost, "/api/v1/runners/poll", runnerToken, protocol.PollRequest{
		Harnesses: []string{protocol.StepsHarness, "claude"},
		Probed:    true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("poll pinned default = %d %s", resp.StatusCode, body)
	}
	var claimed runner.RunRequest
	if err := json.Unmarshal(body, &claimed); err != nil {
		t.Fatal(err)
	}
	if claimed.TicketID != tDefault.ID {
		t.Fatalf("claimed %s, want %s", claimed.TicketID, tDefault.ID)
	}
	if resp, body := rf.call(t, http.MethodPost, "/api/v1/runners/poll", runnerToken, protocol.PollRequest{
		Harnesses: []string{protocol.StepsHarness, "claude"},
		Probed:    true,
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 while only codex-pinned tickets remain, got %d %s", resp.StatusCode, body)
	}

	// A new post-reload default ticket uses the reloaded factory (needs codex).
	tNewDefault, _, err := rf.server.intake.Run(t.Context(), sources.RunRequest{
		Key: "wf-new-default", Preset: "default", Vars: map[string]string{"repo": "owner/alpha"}, Prompt: "New default",
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := rf.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := waitingFor(tNewDefault.ID); !slices.Equal(got, []string{"codex"}) {
		t.Fatalf("new default waiting_for = %v, want [codex]", got)
	}

	// Cancelling and rerunning tReview switches it to reloaded review (needs claude -> unblocked).
	if resp, body := rf.call(t, http.MethodPost, "/api/v1/tickets/"+tReview.ID+"/cancel", rf.token, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("cancel review = %d %s", resp.StatusCode, body)
	}
	if resp, body := rf.call(t, http.MethodPost, "/api/v1/tickets/"+tReview.ID+"/rerun", rf.token, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("rerun review = %d %s", resp.StatusCode, body)
	}
	if err := rf.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := waitingFor(tReview.ID); len(got) != 0 {
		t.Fatalf("rerun review waiting_for = %v, want empty", got)
	}
	resp, body = rf.call(t, http.MethodPost, "/api/v1/runners/poll", runnerToken, protocol.PollRequest{
		Harnesses: []string{protocol.StepsHarness, "claude"},
		Probed:    true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("poll rerun review = %d %s", resp.StatusCode, body)
	}
	var rerunClaimed runner.RunRequest
	if err := json.Unmarshal(body, &rerunClaimed); err != nil {
		t.Fatal(err)
	}
	if rerunClaimed.TicketID != tReview.ID {
		t.Fatalf("claimed %s, want %s", rerunClaimed.TicketID, tReview.ID)
	}
}

func TestReloadDetectsRunsOnChanges(t *testing.T) {
	rf := newReloadFixture(t)
	autoPath := filepath.Join(rf.factoryDir, "automations", "nightly.md")
	presetPath := filepath.Join(rf.factoryDir, "presets", "default.yaml")

	writeFile(t, autoPath, "---\nschedule: \"0 9 * * *\"\ntimezone: UTC\nrepo: owner/alpha\npreset: default\nruns_on:\n  - linux\n---\nRun nightly checks.\n")
	status, res, errMsg := rf.postReload(t, rf.token)
	if status != http.StatusOK || !slices.Contains(res.Changed, "automation added: nightly") {
		t.Fatalf("initial reload = %d %+v err=%q", status, res, errMsg)
	}

	// Change only runs_on on both the preset and the file automation.
	writeFile(t, presetPath, "description: Default v1.\nruns_on:\n  - macos\nsteps:\n  - name: work\n    run: echo old-step\n")
	writeFile(t, autoPath, "---\nschedule: \"0 9 * * *\"\ntimezone: UTC\nrepo: owner/alpha\npreset: default\nruns_on:\n  - gpu\n  - vpc\n---\nRun nightly checks.\n")

	status, res, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusOK {
		t.Fatalf("runs_on reload failed: %d %q", status, errMsg)
	}
	for _, want := range []string{"pipeline updated: default", "automation updated: nightly"} {
		if !slices.Contains(res.Changed, want) {
			t.Fatalf("changed = %q, missing %q", res.Changed, want)
		}
	}

	resp, body := rf.call(t, http.MethodGet, "/api/v1/presets", rf.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"runs_on":["macos"]`) {
		t.Fatalf("presets = %d %s", resp.StatusCode, body)
	}
	resp, body = rf.call(t, http.MethodGet, "/api/v1/automations", rf.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"runs_on":["gpu","vpc"]`) {
		t.Fatalf("automations = %d %s", resp.StatusCode, body)
	}

	// Reloading again with identical runs_on reports no changes.
	status, res, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusOK || len(res.Changed) != 0 {
		t.Fatalf("no-op reload after runs_on update = %d %+v err=%q", status, res, errMsg)
	}
}

func TestReloadDetectsPresetInputsAndAutomationVarsChanges(t *testing.T) {
	rf := newReloadFixture(t)
	deployPath := filepath.Join(rf.factoryDir, "presets", "deploy.yaml")
	autoPath := filepath.Join(rf.factoryDir, "automations", "deploy-nightly.md")
	writeFile(t, deployPath, "description: Deploy.\ninputs:\n  env:\n    description: Target env\n    default: staging\nsteps:\n  - name: deploy\n    run: echo deploy\n")
	writeFile(t, autoPath, "---\nschedule: \"0 9 * * *\"\ntimezone: UTC\nrepo: owner/alpha\npreset: deploy\nvars:\n  env: staging\n---\nDeploy nightly.\n")

	status, res, errMsg := rf.postReload(t, rf.token)
	if status != http.StatusOK || !slices.Contains(res.Changed, "pipeline added: deploy") || !slices.Contains(res.Changed, "automation added: deploy-nightly") {
		t.Fatalf("initial reload = %d %+v err=%q", status, res, errMsg)
	}

	// No-op reload with identical inputs/vars reports no changes.
	status, res, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusOK || len(res.Changed) != 0 {
		t.Fatalf("no-op reload = %d %+v err=%q", status, res, errMsg)
	}

	// Updating only preset input default and automation vars triggers preset & automation updated diffs.
	writeFile(t, deployPath, "description: Deploy.\ninputs:\n  env:\n    description: Target env\n    default: prod\nsteps:\n  - name: deploy\n    run: echo deploy\n")
	writeFile(t, autoPath, "---\nschedule: \"0 9 * * *\"\ntimezone: UTC\nrepo: owner/alpha\npreset: deploy\nvars:\n  env: prod\n---\nDeploy nightly.\n")
	status, res, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusOK || !slices.Contains(res.Changed, "pipeline updated: deploy") || !slices.Contains(res.Changed, "automation updated: deploy-nightly") {
		t.Fatalf("updated reload = %d %+v err=%q", status, res, errMsg)
	}

	// Making default_preset declare a required input rejects reload cleanly.
	defaultPath := filepath.Join(rf.factoryDir, "presets", "default.yaml")
	origDefault, err := os.ReadFile(defaultPath)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, defaultPath, "description: Broken default.\ninputs:\n  target:\n    description: Required\nsteps:\n  - name: work\n    run: echo ok\n")
	t.Cleanup(func() { writeFile(t, defaultPath, string(origDefault)) })
	status, _, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusBadRequest || !strings.Contains(errMsg, "required inputs (target)") {
		t.Fatalf("reload default_preset with required input = %d %q", status, errMsg)
	}
}

func TestReloadDetectsAutomationBaseBranchChanges(t *testing.T) {
	rf := newReloadFixture(t)
	autoPath := filepath.Join(rf.factoryDir, "automations", "nightly.md")

	writeFile(t, autoPath, "---\nschedule: \"0 9 * * *\"\ntimezone: UTC\nrepo: owner/alpha\npreset: default\n---\nRun nightly checks.\n")
	status, res, errMsg := rf.postReload(t, rf.token)
	if status != http.StatusOK || !slices.Equal(res.Changed, []string{"automation added: nightly"}) {
		t.Fatalf("initial reload = %d %+v err=%q", status, res, errMsg)
	}

	// No-op reload reports no changes.
	status, res, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusOK || len(res.Changed) != 0 {
		t.Fatalf("no-op reload = %d %+v err=%q", status, res, errMsg)
	}

	// Adding base_branch reports automation updated.
	writeFile(t, autoPath, "---\nschedule: \"0 9 * * *\"\ntimezone: UTC\nrepo: owner/alpha\nbase_branch: release/1.2\npreset: default\n---\nRun nightly checks.\n")
	status, res, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusOK || !slices.Equal(res.Changed, []string{"automation updated: nightly"}) {
		t.Fatalf("add base_branch reload = %d %+v err=%q, want [automation updated: nightly]", status, res, errMsg)
	}
	resp, body := rf.call(t, http.MethodGet, "/api/v1/automations", rf.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"base_branch":"release/1.2"`) {
		t.Fatalf("automations after add = %d %s", resp.StatusCode, body)
	}

	// Reloading again with identical base_branch reports no changes.
	status, res, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusOK || len(res.Changed) != 0 {
		t.Fatalf("no-op reload after add = %d %+v err=%q", status, res, errMsg)
	}

	// Modifying base_branch reports automation updated.
	writeFile(t, autoPath, "---\nschedule: \"0 9 * * *\"\ntimezone: UTC\nrepo: owner/alpha\nbase_branch: develop\npreset: default\n---\nRun nightly checks.\n")
	status, res, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusOK || !slices.Equal(res.Changed, []string{"automation updated: nightly"}) {
		t.Fatalf("modify base_branch reload = %d %+v err=%q, want [automation updated: nightly]", status, res, errMsg)
	}
	resp, body = rf.call(t, http.MethodGet, "/api/v1/automations", rf.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"base_branch":"develop"`) {
		t.Fatalf("automations after modify = %d %s", resp.StatusCode, body)
	}

	// Removing base_branch reports automation updated.
	writeFile(t, autoPath, "---\nschedule: \"0 9 * * *\"\ntimezone: UTC\nrepo: owner/alpha\npreset: default\n---\nRun nightly checks.\n")
	status, res, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusOK || !slices.Equal(res.Changed, []string{"automation updated: nightly"}) {
		t.Fatalf("clear base_branch reload = %d %+v err=%q, want [automation updated: nightly]", status, res, errMsg)
	}
	resp, body = rf.call(t, http.MethodGet, "/api/v1/automations", rf.token, nil)
	if resp.StatusCode != http.StatusOK || strings.Contains(string(body), `"base_branch"`) {
		t.Fatalf("automations after clear = %d %s", resp.StatusCode, body)
	}

	// Reloading again with cleared base_branch reports no changes.
	status, res, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusOK || len(res.Changed) != 0 {
		t.Fatalf("no-op reload after clear = %d %+v err=%q", status, res, errMsg)
	}
}

func TestReloadConsolidatedFactoryAndInvalidReloadPreservesActiveWork(t *testing.T) {
	rf := newReloadFixture(t)
	runnerToken := rf.newToken(t, "runner-1", tickets.RoleRunner)

	// Switch from directory layout to consolidated factory.yaml.
	respBefore, bodyBefore := rf.call(t, http.MethodGet, "/api/v1/factory", rf.token, nil)
	if respBefore.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/factory before reload = %d %s", respBefore.StatusCode, bodyBefore)
	}
	var viewBefore FactoryView
	if err := json.Unmarshal(bodyBefore, &viewBefore); err != nil {
		t.Fatal(err)
	}
	if viewBefore.Layout != "directory" || viewBefore.EditLocations.Pipelines != "factory/presets/" {
		t.Fatalf("factory before reload = %+v", viewBefore)
	}
	if err := os.Remove(filepath.Join(rf.factoryDir, "presets", "default.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(rf.factoryDir, "presets", "legacy.yaml")); err != nil {
		t.Fatal(err)
	}
	initialConsolidated := `schema_version: "1"
name: acme
description: Initial consolidated factory.
pipelines:
  default:
    description: Default consolidated v1.
    steps:
      - name: work
        run: echo consolidated-v1
`
	factoryFile := filepath.Join(rf.factoryDir, factory.FactoryFileName)
	writeFile(t, factoryFile, initialConsolidated)

	status, res, errMsg := rf.postReload(t, rf.token)
	if status != http.StatusOK {
		t.Fatalf("switch to consolidated reload failed: %d %q", status, errMsg)
	}
	for _, want := range []string{"factory layout: directory -> consolidated", "factory name updated", "factory description updated", "pipeline updated: default", "pipeline removed: legacy"} {
		if !slices.Contains(res.Changed, want) {
			t.Fatalf("changed = %q, missing %q", res.Changed, want)
		}
	}
	respCons, bodyCons := rf.call(t, http.MethodGet, "/api/v1/factory", rf.token, nil)
	if respCons.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/factory after switch = %d %s", respCons.StatusCode, bodyCons)
	}
	var viewCons FactoryView
	if err := json.Unmarshal(bodyCons, &viewCons); err != nil {
		t.Fatal(err)
	}
	if viewCons.Layout != "consolidated" || viewCons.SchemaVersion != "1" || viewCons.Name != "acme" || viewCons.Description != "Initial consolidated factory." || viewCons.EditLocations.Pipelines != "factory/factory.yaml" {
		t.Fatalf("factory after switch = %+v", viewCons)
	}
	if len(viewCons.Pipelines) != 1 || viewCons.Pipelines[0].Source != "factory/factory.yaml" {
		t.Fatalf("factory pipelines after switch = %+v", viewCons.Pipelines)
	}

	// Start an active running job and a queued job on the consolidated factory.
	activeJob, _, err := rf.server.intake.Run(t.Context(), sources.RunRequest{
		Key: "active-1", Preset: "default", Vars: map[string]string{"repo": "owner/alpha"}, Prompt: "Active consolidated job",
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := rf.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	resp, body := rf.call(t, http.MethodPost, "/api/v1/runners/poll", runnerToken, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("poll active job = %d %s", resp.StatusCode, body)
	}
	var claimed runner.RunRequest
	if err := json.Unmarshal(body, &claimed); err != nil {
		t.Fatal(err)
	}
	if claimed.TicketID != activeJob.ID || len(claimed.Steps) != 1 || claimed.Steps[0].Run != "echo consolidated-v1" {
		t.Fatalf("claimed = %+v", claimed)
	}

	// Invalid reloads must fail with HTTP 400 and leave the active factory and active job untouched.
	for _, tc := range []struct {
		name  string
		setup func()
		clean func()
		want  string
	}{
		{
			name: "unsupported schema_version",
			setup: func() {
				writeFile(t, factoryFile, "schema_version: \"2\"\npipelines:\n  default:\n    description: Bad.\n    steps:\n      - name: work\n        run: echo bad\n")
			},
			clean: func() { writeFile(t, factoryFile, initialConsolidated) },
			want:  `unsupported schema_version "2"`,
		},
		{
			name: "duplicate pipeline key",
			setup: func() {
				writeFile(t, factoryFile, "schema_version: \"1\"\npipelines:\n  default:\n    description: One.\n    steps:\n      - name: work\n        run: echo 1\n  default:\n    description: Two.\n    steps:\n      - name: work\n        run: echo 2\n")
			},
			clean: func() { writeFile(t, factoryFile, initialConsolidated) },
			want:  `duplicate pipeline "default"`,
		},
		{
			name: "mixed consolidated and directory pipeline",
			setup: func() {
				writeFile(t, filepath.Join(rf.factoryDir, "pipelines", "extra.yaml"), "description: Extra.\nsteps:\n  - name: work\n    run: echo extra\n")
			},
			clean: func() { _ = os.Remove(filepath.Join(rf.factoryDir, "pipelines", "extra.yaml")) },
			want:  "cannot mix factory.yaml with directory pipeline definitions (pipelines/extra.yaml)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.setup()
			defer tc.clean()
			status, _, errMsg := rf.postReload(t, rf.token)
			if status != http.StatusBadRequest || !strings.Contains(errMsg, tc.want) {
				t.Fatalf("reload = %d %q, want 400 containing %q", status, errMsg, tc.want)
			}
			resp, body := rf.call(t, http.MethodGet, "/api/v1/presets", rf.token, nil)
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "echo consolidated-v1") {
				t.Fatalf("presets mutated after failed reload: %d %s", resp.StatusCode, body)
			}
			fResp, fBody := rf.call(t, http.MethodGet, "/api/v1/factory", rf.token, nil)
			if fResp.StatusCode != http.StatusOK || !strings.Contains(string(fBody), `"name":"acme"`) || !strings.Contains(string(fBody), "echo consolidated-v1") {
				t.Fatalf("factory mutated after failed reload: %d %s", fResp.StatusCode, fBody)
			}
		})
	}

	// Active job continues heartbeating and completes cleanly after the rejected reloads.
	if resp, body := rf.call(t, http.MethodPost, "/api/v1/runs/"+claimed.RunID+"/heartbeat", runnerToken, struct{}{}); resp.StatusCode != http.StatusOK {
		t.Fatalf("heartbeat active run = %d %s", resp.StatusCode, body)
	}
	if resp, body := rf.call(t, http.MethodPost, "/api/v1/runs/"+claimed.RunID+"/complete", runnerToken, protocol.Completion{
		State:  tickets.RunSucceeded,
		Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Done."},
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete active run = %d %s", resp.StatusCode, body)
	}
	finished, err := rf.store.Ticket(t.Context(), activeJob.ID)
	if err != nil || finished.State != tickets.StateDone {
		t.Fatalf("active job state = %+v, err=%v", finished, err)
	}

	// Valid reload on consolidated factory applies new pipeline and metadata cleanly.
	writeFile(t, factoryFile, `schema_version: "1"
name: acme-v2
description: Updated consolidated factory.
pipelines:
  default:
    description: Default consolidated v2.
    steps:
      - name: work
        run: echo consolidated-v2
  quick-fix:
    description: Quick fix extending default.
    extends: default
    timeout: 15m
`)
	status, res, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusOK {
		t.Fatalf("valid consolidated reload failed: %d %q", status, errMsg)
	}
	for _, want := range []string{"factory name updated", "factory description updated", "pipeline updated: default", "pipeline added: quick-fix"} {
		if !slices.Contains(res.Changed, want) {
			t.Fatalf("changed = %q, missing %q", res.Changed, want)
		}
	}
	resp, body = rf.call(t, http.MethodGet, "/api/v1/presets", rf.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"name":"quick-fix"`) || !strings.Contains(string(body), "echo consolidated-v2") {
		t.Fatalf("presets after valid reload = %d %s", resp.StatusCode, body)
	}
	resp, body = rf.call(t, http.MethodGet, "/api/v1/factory", rf.token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"name":"acme-v2"`) || !strings.Contains(string(body), `"name":"quick-fix"`) {
		t.Fatalf("factory after valid reload = %d %s", resp.StatusCode, body)
	}
}

func TestReloadConsolidatedAgentDefaultsRoutingDisplayAndRunnerCompatibility(t *testing.T) {
	rf := newReloadFixture(t)
	claudeRunner := rf.newToken(t, "runner-claude", tickets.RoleRunner)
	codexRunner := rf.newToken(t, "runner-codex", tickets.RoleRunner)
	agyRunner := rf.newToken(t, "runner-agy", tickets.RoleRunner)

	// Switch to consolidated factory with agent_defaults.
	for _, rel := range []string{"presets/default.yaml", "presets/legacy.yaml"} {
		if err := os.Remove(filepath.Join(rf.factoryDir, rel)); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(rf.factoryDir, "agents", "implement.md"), "---\n---\nImplement the task.\n")
	writeFile(t, filepath.Join(rf.factoryDir, "agents", "review.md"), "---\nharness: claude\n---\nReview the diff.\n")
	writeFile(t, filepath.Join(rf.factoryDir, "scripts", "review-and-fix.sh"), "#!/bin/sh\nmachinist agent review\nmachinist agent implement\n")

	factoryFile := filepath.Join(rf.factoryDir, factory.FactoryFileName)
	v1YAML := `schema_version: "1"
agent_defaults:
  harness: codex
  model: gpt-5-codex
pipelines:
  default:
    description: Uses agent_defaults for implement and explicit claude for review.
    steps:
      - name: implement
        agent: implement
      - name: check
        run: review-and-fix.sh
`
	writeFile(t, factoryFile, v1YAML)

	status, res, errMsg := rf.postReload(t, rf.token)
	if status != http.StatusOK {
		t.Fatalf("initial consolidated agent_defaults reload failed: %d %q", status, errMsg)
	}
	for _, want := range []string{"factory agent_defaults updated", "agent updated: implement"} {
		if !slices.Contains(res.Changed, want) {
			t.Fatalf("changed = %q, missing %q", res.Changed, want)
		}
	}

	// Verify /api/v1/agents displays effective harness and model (codex/gpt-5-codex for implement, claude/"" for review).
	resp, body := rf.call(t, http.MethodGet, "/api/v1/agents", rf.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/agents = %d %s", resp.StatusCode, body)
	}
	var agentsResp struct {
		Agents []AgentView `json:"agents"`
	}
	if err := json.Unmarshal(body, &agentsResp); err != nil {
		t.Fatal(err)
	}
	byName := map[string]AgentView{}
	for _, a := range agentsResp.Agents {
		byName[a.Name] = a
	}
	if impl := byName["implement"]; impl.Harness != "codex" || impl.Model != "gpt-5-codex" {
		t.Fatalf("agents[implement] = %+v, want codex/gpt-5-codex", impl)
	}
	if rev := byName["review"]; rev.Harness != "claude" || rev.Model != "" {
		t.Fatalf("agents[review] = %+v, want claude with cleared model", rev)
	}

	// Verify /api/v1/pipelines agrees on effective step agents for both direct and script-invoked agents.
	resp, body = rf.call(t, http.MethodGet, "/api/v1/pipelines", rf.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/pipelines = %d %s", resp.StatusCode, body)
	}
	var pipelinesResp struct {
		Pipelines []struct {
			Name  string `json:"name"`
			Steps []struct {
				Name   string           `json:"name"`
				Agents []protocol.Agent `json:"agents"`
			} `json:"steps"`
		} `json:"pipelines"`
	}
	if err := json.Unmarshal(body, &pipelinesResp); err != nil {
		t.Fatal(err)
	}
	if len(pipelinesResp.Pipelines) != 1 || len(pipelinesResp.Pipelines[0].Steps) != 2 {
		t.Fatalf("pipelines = %+v", pipelinesResp.Pipelines)
	}
	if got := pipelinesResp.Pipelines[0].Steps[0].Agents; !slices.Equal(got, []protocol.Agent{{Name: "implement", Harness: "codex", Model: "gpt-5-codex"}}) {
		t.Fatalf("pipeline implement step agents = %+v", got)
	}
	if got := pipelinesResp.Pipelines[0].Steps[1].Agents; !slices.Equal(got, []protocol.Agent{
		{Name: "review", Harness: "claude", Model: ""},
		{Name: "implement", Harness: "codex", Model: "gpt-5-codex"},
	}) {
		t.Fatalf("pipeline check step agents = %+v", got)
	}

	// Verify /api/v1/factory agrees with /api/v1/agents and /api/v1/pipelines.
	resp, body = rf.call(t, http.MethodGet, "/api/v1/factory", rf.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/factory = %d %s", resp.StatusCode, body)
	}
	var factoryViewV1 FactoryView
	if err := json.Unmarshal(body, &factoryViewV1); err != nil {
		t.Fatal(err)
	}
	factoryAgentsV1 := map[string]AgentView{}
	for _, a := range factoryViewV1.Agents {
		factoryAgentsV1[a.Name] = a
	}
	if impl := factoryAgentsV1["implement"]; impl.Harness != "codex" || impl.Model != "gpt-5-codex" {
		t.Fatalf("factory.agents[implement] = %+v, want codex/gpt-5-codex", impl)
	}
	if rev := factoryAgentsV1["review"]; rev.Harness != "claude" || rev.Model != "" {
		t.Fatalf("factory.agents[review] = %+v, want claude with cleared model", rev)
	}
	if len(factoryViewV1.Pipelines) != 1 || len(factoryViewV1.Pipelines[0].Steps) != 2 {
		t.Fatalf("factory.pipelines = %+v", factoryViewV1.Pipelines)
	}
	if got := factoryViewV1.Pipelines[0].Steps[0].Agents; !slices.Equal(got, []protocol.Agent{{Name: "implement", Harness: "codex", Model: "gpt-5-codex"}}) {
		t.Fatalf("factory pipeline implement step agents = %+v", got)
	}
	if got := factoryViewV1.Pipelines[0].Steps[1].Agents; !slices.Equal(got, []protocol.Agent{
		{Name: "review", Harness: "claude", Model: ""},
		{Name: "implement", Harness: "codex", Model: "gpt-5-codex"},
	}) {
		t.Fatalf("factory pipeline check step agents = %+v", got)
	}

	// Queue a job on v1; verify ticket display and routing require BOTH claude and codex.
	jobV1, _, err := rf.server.intake.Run(t.Context(), sources.RunRequest{
		Key: "defaults-v1", Preset: "default", Vars: map[string]string{"repo": "owner/alpha"}, Prompt: "Build on v1",
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := rf.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	// A claude-only runner must NOT claim a job needing both claude and codex.
	resp, _ = rf.call(t, http.MethodPost, "/api/v1/runners/poll", claudeRunner, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness, "claude"}, Probed: true})
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("claude-only runner poll = %d, want 204", resp.StatusCode)
	}
	// A runner with claude+codex claims it and receives standalone-parseable agents/*.md without factory.yaml.
	resp, body = rf.call(t, http.MethodPost, "/api/v1/runners/poll", codexRunner, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness, "claude", "codex"}, Probed: true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("claude+codex runner poll = %d %s", resp.StatusCode, body)
	}
	var reqV1 runner.RunRequest
	if err := json.Unmarshal(body, &reqV1); err != nil {
		t.Fatal(err)
	}
	if reqV1.TicketID != jobV1.ID {
		t.Fatalf("claimed ticket = %s, want %s", reqV1.TicketID, jobV1.ID)
	}
	if _, hasFactoryYAML := reqV1.Files[factory.FactoryFileName]; hasFactoryYAML {
		t.Fatal("RunRequest.Files should not ship factory.yaml to runners")
	}
	parsedImpl, err := harness.ParseAgent("implement", reqV1.Files["agents/implement.md"])
	if err != nil || parsedImpl.Harness != "codex" || parsedImpl.Model != "gpt-5-codex" {
		t.Fatalf("runner ParseAgent(implement) = %+v, err=%v", parsedImpl, err)
	}
	parsedRev, err := harness.ParseAgent("review", reqV1.Files["agents/review.md"])
	if err != nil || parsedRev.Harness != "claude" || parsedRev.Model != "" {
		t.Fatalf("runner ParseAgent(review) = %+v, err=%v", parsedRev, err)
	}

	// Queue a second job on v1 BEFORE reload to verify pinned runs survive agent_defaults reload.
	pinnedJob, _, err := rf.server.intake.Run(t.Context(), sources.RunRequest{
		Key: "defaults-pinned", Preset: "default", Vars: map[string]string{"repo": "owner/alpha"}, Prompt: "Pinned on v1",
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := rf.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Invalid reload removing agent_defaults while implement.md has no harness must fail and keep active factory.
	writeFile(t, factoryFile, `schema_version: "1"
pipelines:
  default:
    description: Missing defaults.
    steps:
      - name: implement
        agent: implement
`)
	status, _, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusBadRequest || !strings.Contains(errMsg, "harness must be one of") {
		t.Fatalf("invalid reload = %d %q, want 400 missing harness", status, errMsg)
	}

	// Reload updating agent_defaults from codex/gpt-5-codex to agy/gemini-4-neon-high.
	writeFile(t, factoryFile, `schema_version: "1"
agent_defaults:
  harness: agy
  model: gemini-4-neon-high
pipelines:
  default:
    description: Uses agent_defaults for implement and explicit claude for review.
    steps:
      - name: implement
        agent: implement
      - name: check
        run: review-and-fix.sh
`)
	status, res, errMsg = rf.postReload(t, rf.token)
	if status != http.StatusOK {
		t.Fatalf("v2 agent_defaults reload failed: %d %q", status, errMsg)
	}
	if !slices.Contains(res.Changed, "factory agent_defaults updated") || !slices.Contains(res.Changed, "agent updated: implement") {
		t.Fatalf("v2 changed = %q, want agent_defaults and implement updates", res.Changed)
	}
	if slices.Contains(res.Changed, "agent updated: review") {
		t.Fatalf("explicit claude agent should not report updated on agent_defaults change: %q", res.Changed)
	}

	// Pinned job still routes to claude+codex and receives v1 codex/gpt-5-codex agent file.
	resp, body = rf.call(t, http.MethodPost, "/api/v1/runners/poll", codexRunner, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness, "claude", "codex"}, Probed: true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("poll pinned v1 job = %d %s", resp.StatusCode, body)
	}
	var reqPinned runner.RunRequest
	if err := json.Unmarshal(body, &reqPinned); err != nil {
		t.Fatal(err)
	}
	if reqPinned.TicketID != pinnedJob.ID {
		t.Fatalf("claimed = %s, want pinned %s", reqPinned.TicketID, pinnedJob.ID)
	}
	if parsed, err := harness.ParseAgent("implement", reqPinned.Files["agents/implement.md"]); err != nil || parsed.Harness != "codex" || parsed.Model != "gpt-5-codex" {
		t.Fatalf("pinned implement = %+v, err=%v", parsed, err)
	}

	// New job after reload routes to claude+agy (NOT claude+codex) and receives materialized agy/gemini-4-neon-high.
	jobV2, _, err := rf.server.intake.Run(t.Context(), sources.RunRequest{
		Key: "defaults-v2", Preset: "default", Vars: map[string]string{"repo": "owner/alpha"}, Prompt: "Build on v2",
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := rf.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	resp, _ = rf.call(t, http.MethodPost, "/api/v1/runners/poll", codexRunner, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness, "claude", "codex"}, Probed: true})
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("claude+codex runner should not claim agy job, got %d", resp.StatusCode)
	}
	resp, body = rf.call(t, http.MethodPost, "/api/v1/runners/poll", agyRunner, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness, "claude", "agy"}, Probed: true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("claude+agy runner poll = %d %s", resp.StatusCode, body)
	}
	var reqV2 runner.RunRequest
	if err := json.Unmarshal(body, &reqV2); err != nil {
		t.Fatal(err)
	}
	if reqV2.TicketID != jobV2.ID {
		t.Fatalf("claimed = %s, want %s", reqV2.TicketID, jobV2.ID)
	}
	if parsed, err := harness.ParseAgent("implement", reqV2.Files["agents/implement.md"]); err != nil || parsed.Harness != "agy" || parsed.Model != "gemini-4-neon-high" {
		t.Fatalf("v2 implement = %+v, err=%v", parsed, err)
	}

	// Verify /api/v1/factory reflects the reloaded agent_defaults.
	resp, body = rf.call(t, http.MethodGet, "/api/v1/factory", rf.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/factory after v2 reload = %d %s", resp.StatusCode, body)
	}
	var factoryViewV2 FactoryView
	if err := json.Unmarshal(body, &factoryViewV2); err != nil {
		t.Fatal(err)
	}
	factoryAgentsV2 := map[string]AgentView{}
	for _, a := range factoryViewV2.Agents {
		factoryAgentsV2[a.Name] = a
	}
	if impl := factoryAgentsV2["implement"]; impl.Harness != "agy" || impl.Model != "gemini-4-neon-high" {
		t.Fatalf("v2 factory.agents[implement] = %+v, want agy/gemini-4-neon-high", impl)
	}
	if rev := factoryAgentsV2["review"]; rev.Harness != "claude" || rev.Model != "" {
		t.Fatalf("v2 factory.agents[review] = %+v, want claude with cleared model", rev)
	}
}
