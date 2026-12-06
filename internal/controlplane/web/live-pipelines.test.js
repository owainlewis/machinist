// Live end-to-end test of the Pipelines tab in a REAL browser (Playwright +
// Firefox) against a REAL running control plane: real clicks on real buttons,
// real HTTP, real factory files, real confirm dialog. Opt-in because it needs
// a server and writes into its factory directory:
//
//   cd internal/controlplane/web
//   npm run test:live                    # http://127.0.0.1:7331
//   MACHINIST_URL=http://host:port \
//   MACHINIST_TOKEN=*** node --test live-pipelines.test.js
//
// The token defaults to the local workspace's operator token. The tests
// create uniquely-named pipelines, edit them through the Pipelines tab and
// the Step editor tab, save, then delete them again; a failed run still
// deletes the pipeline so no test file is left behind.

import assert from "node:assert/strict";
import test from "node:test";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { firefox } from "playwright";

const BASE = process.env.MACHINIST_URL || "http://127.0.0.1:7331";
const TOKEN_FILE = path.join(os.homedir(), "Projects", "machinist-workspace", ".machinist", "operator.token");
const TOKEN_ENV = "MACHINIST_" + "TOKEN";
const TOKEN = process.env[TOKEN_ENV] || (fs.existsSync(TOKEN_FILE) ? fs.readFileSync(TOKEN_FILE, "utf8").trim() : "");

test("live browser: Pipelines tab creates a pipeline, adds steps, saves, and deletes it", { timeout: 120000 }, async t => {
  assert.ok(TOKEN, `no operator token: set ${TOKEN_ENV} or create ${TOKEN_FILE}`);

  const browser = await firefox.launch({ headless: true });
  const context = await browser.newContext({ baseURL: BASE });
  t.after(async () => {
    // Whatever happens, the test leaves no pipeline file behind.
    const name = context.testPipelineName;
    if (name) {
      const probe = await context.request.get(`${BASE}/api/v1/pipelines/${name}/source`, { headers: { Authorization: `Bearer ${TOKEN}` } }).catch(() => null);
      if (probe && probe.status() === 200) {
        await context.request.delete(`${BASE}/api/v1/pipelines/${name}`, { headers: { Authorization: `Bearer ${TOKEN}` } }).catch(() => {});
      }
    }
    await context.close();
    await browser.close();
  });

  // Sign in with the operator token so the app holds a session cookie.
  const session = await context.request.post(`${BASE}/api/v1/session`, { data: { token: TOKEN } });
  assert.equal(session.status(), 200, `sign-in failed: ${await session.text()}`);

  const page = await context.newPage();
  // The delete button confirms through window.confirm; accept it.
  page.on("dialog", dialog => dialog.accept());

  await page.goto(`${BASE}/#/pipelines`);
  await page.waitForSelector(".pipeline-list-item");
  const listed = await page.$$eval(".pipeline-list-name", nodes => nodes.map(node => node.textContent));
  assert.ok(listed.includes("default"), `default pipeline missing from ${listed}`);

  // Create the test pipeline through the UI.
  const name = `ui-live-${Date.now()}`;
  context.testPipelineName = name;
  await page.getByRole("button", { name: "New pipeline" }).click();
  await page.getByPlaceholder("my-pipeline").fill(name);
  await page.getByPlaceholder("what the job does").fill("Temporary pipeline created by the live UI test.");
  await page.getByRole("button", { name: "Create" }).click();
  await page.waitForFunction(
    expected => document.querySelector(".pipeline-editor-head h2")?.textContent.startsWith(expected),
    name,
  );

  // Add two shell steps through the UI.
  for (const [stepName, command] of [["lint", "npm run lint"], ["build", "npm run build"]]) {
    await page.getByRole("button", { name: "Shell step" }).click();
    await page.getByPlaceholder("name").fill(stepName);
    await page.getByPlaceholder("shell command").fill(command);
    await page.getByRole("button", { name: "Add step" }).click();
  }
  await page.waitForFunction(() => document.querySelectorAll(".pipeline-step-row").length === 3);
  const rowNames = await page.$$eval(".pipeline-step-name", nodes => nodes.map(node => node.textContent));
  assert.deepEqual(rowNames, ["work", "lint", "build"]);

  // Save, then confirm the real server stored the steps.
  await page.getByRole("button", { name: "Save" }).click();
  const stored = await context.request.get(`${BASE}/api/v1/pipelines/${name}/source`, { headers: { Authorization: `Bearer ${TOKEN}` } });
  assert.equal(stored.status(), 200);
  const storedBody = await stored.json();
  assert.deepEqual(storedBody.pipeline.steps.map(step => step.name), ["work", "lint", "build"], "server did not store the saved steps");

  // The Edit link opens the Step editor in a NEW browser tab, preloaded with
  // the clicked step; edit its command and timeout there and verify the
  // change stuck on the real server through the existing PUT flow.
  const [stepPage] = await Promise.all([
    context.waitForEvent("page"),
    page.getByRole("link", { name: "Edit build" }).click(),
  ]);
  await stepPage.waitForSelector('input[aria-label="Run command"]');
  await stepPage.getByLabel("Run command").fill("npm run build --frozen");
  await stepPage.getByLabel("Timeout", { exact: true }).fill("15m");
  await stepPage.getByRole("button", { name: "Save" }).click();
  await stepPage.close();
  const edited = await context.request.get(`${BASE}/api/v1/pipelines/${name}/source`, { headers: { Authorization: `Bearer ${TOKEN}` } });
  assert.equal(edited.status(), 200);
  const editedBody = await edited.json();
  assert.equal(editedBody.pipeline.steps[2].run, "npm run build --frozen", "server did not store the edited command");
  assert.equal(editedBody.pipeline.steps[2].timeout, "15m", "server did not store the edited timeout");
  assert.equal(editedBody.pipeline.steps[0].run, "true", "the unedited step kept its command");

  // Add an agent step through the Agent dropdown, then edit its harness and
  // model overrides in the Step editor tab, which opens in a new browser tab.
  await page.getByLabel("Agent", { exact: true }).selectOption("implement");
  await page.waitForFunction(() => document.querySelectorAll(".pipeline-step-row").length === 4);
  // Save first: the Step editor tab reads the pipeline from the server, so
  // the new step has to exist there before its Edit link can open it.
  await page.getByRole("button", { name: "Save" }).click();
  await page.getByRole("button", { name: "Saved" }).waitFor();
  const [agentPage] = await Promise.all([
    context.waitForEvent("page"),
    page.getByRole("link", { name: "Edit implement" }).click(),
  ]);
  await agentPage.waitForSelector('input[aria-label="Harness"]');
  await agentPage.getByLabel("Harness").fill("codex");
  await agentPage.getByLabel("Model").fill("gpt-5.1-codex");
  await agentPage.getByRole("button", { name: "Save" }).click();
  await agentPage.getByRole("button", { name: "Saved" }).waitFor();
  await agentPage.close();
  const withAgent = await context.request.get(`${BASE}/api/v1/pipelines/${name}/source`, { headers: { Authorization: `Bearer ${TOKEN}` } });
  assert.equal(withAgent.status(), 200, `saving the agent step failed: ${await withAgent.text()}`);
  const withAgentBody = await withAgent.json();
  assert.equal(withAgentBody.pipeline.steps[3].agent, "implement");
  assert.equal(withAgentBody.pipeline.steps[3].harness, "codex", "server did not store the harness override");
  assert.equal(withAgentBody.pipeline.steps[3].model, "gpt-5.1-codex", "server did not store the model override");

  // Delete through the UI; the server and the list both forget it.
  await page.getByRole("button", { name: "Delete pipeline" }).click();
  await page.waitForFunction(
    async expected => {
      const response = await fetch(`/api/v1/pipelines/${expected}/source`);
      return response.status === 404;
    },
    name,
  );
  await page.waitForFunction(
    expected => ![...document.querySelectorAll(".pipeline-list-name")].some(node => node.textContent === expected),
    name,
  );
});

test("live browser: Step editor tab edits shell, gate and trigger steps field by field", { timeout: 120000 }, async t => {
  assert.ok(TOKEN, `no operator token: set ${TOKEN_ENV} or create ${TOKEN_FILE}`);

  const browser = await firefox.launch({ headless: true });
  const context = await browser.newContext({ baseURL: BASE });
  const name = `ui-live-steps-${Date.now()}`;
  const target = `${name}-target`;
  const createdPipelines = [];
  t.after(async () => {
    // Whatever happens, the test leaves no pipeline file behind. The trigger
    // pipeline goes first so the seed's trigger never dangles.
    for (const candidate of [target, ...createdPipelines].reverse()) {
      const probe = await context.request.get(`${BASE}/api/v1/pipelines/${candidate}/source`, { headers: { Authorization: `Bearer ${TOKEN}` } }).catch(() => null);
      if (probe && probe.status() === 200) {
        await context.request.delete(`${BASE}/api/v1/pipelines/${candidate}`, { headers: { Authorization: `Bearer ${TOKEN}` } }).catch(() => {});
      }
    }
    await context.close();
    await browser.close();
  });

  const session = await context.request.post(`${BASE}/api/v1/session`, { data: { token: TOKEN } });
  assert.equal(session.status(), 200, `sign-in failed: ${await session.text()}`);

  // Trigger vars must be declared inputs of the pipeline they trigger, so
  // create a small input target first.
  const targetCreated = await context.request.post(`${BASE}/api/v1/pipelines`, {
    headers: { Authorization: `Bearer ${TOKEN}` },
    data: { name: target, pipeline: {
      description: "Input target for the step editor live test.",
      inputs: {
        env: { description: "Deployment environment" },
        region: { description: "Deployment region", default: "eu" },
      },
      steps: [{ name: "noop", run: "true" }],
    } },
  });
  assert.equal(targetCreated.status(), 201, `creating the target failed: ${await targetCreated.text()}`);
  createdPipelines.push(target);

  // Seed a throwaway pipeline with one step of each editable kind.
  const created = await context.request.post(`${BASE}/api/v1/pipelines`, {
    headers: { Authorization: `Bearer ${TOKEN}` },
    data: { name, pipeline: {
      description: "Temporary pipeline for the step editor live test.",
      steps: [
        { name: "work", run: "true" },
        { name: "approval", gate: { message: "Ship it?" } },
        { name: "deploy", trigger: { preset: target, vars: { env: "prod" } } },
      ],
    } },
  });
  assert.equal(created.status(), 201, `creating the pipeline failed: ${await created.text()}`);
  createdPipelines.push(name);

  const page = await context.newPage();
  await page.goto(`${BASE}/#/steps?pipeline=${name}&step=0`);
  await page.waitForSelector('input[aria-label="Run command"]');

  // Shell step: command and both timeouts.
  await page.getByLabel("Run command").fill("echo live");
  await page.getByLabel("Timeout", { exact: true }).fill("15m");
  await page.getByLabel("Idle timeout").fill("5m");
  await page.getByRole("button", { name: "Save" }).click();

  // Gate step: message and the gate's own timeout.
  await page.getByLabel("Step", { exact: true }).selectOption("1");
  await page.getByLabel("Gate message").fill("Really ship?");
  await page.getByLabel("Gate timeout").fill("48h");
  await page.getByRole("button", { name: "Save" }).click();

  // Trigger step: edit a var, add another; the preset round-trips.
  await page.getByLabel("Step", { exact: true }).selectOption("2");
  await page.getByLabel("Variable value 1").fill("staging");
  await page.getByRole("button", { name: "Add variable" }).click();
  await page.getByLabel("Variable name 2").fill("region");
  await page.getByLabel("Variable value 2").fill("eu");
  await page.getByRole("button", { name: "Save" }).click();

  const stored = await context.request.get(`${BASE}/api/v1/pipelines/${name}/source`, { headers: { Authorization: `Bearer ${TOKEN}` } });
  assert.equal(stored.status(), 200);
  const body = await stored.json();
  assert.deepEqual(body.pipeline.steps, [
    { name: "work", run: "echo live", timeout: "15m", idle_timeout: "5m" },
    { name: "approval", gate: { message: "Really ship?", timeout: "48h" } },
    { name: "deploy", trigger: { preset: target, vars: { env: "staging", region: "eu" } } },
  ], "the real server did not store the edited steps");
});