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
// The token defaults to the local workspace's operator token. The test
// creates a uniquely-named pipeline, adds steps through the UI, saves, then
// deletes it again; a failed run still deletes the pipeline so no test file
// is left behind.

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

  // Edit a step in place: change its command and timeout, save, and verify
  // the change stuck on the real server through the existing PUT flow.
  await page.getByRole("button", { name: "Edit build" }).click();
  // The inputs carry aria-labels (which win over the wrapping label text).
  await page.getByLabel("Edit shell command").fill("npm run build --frozen");
  await page.getByLabel("Edit timeout", { exact: true }).fill("15m");
  await page.getByRole("button", { name: "Apply" }).click();
  await page.getByRole("button", { name: "Save" }).click();
  const edited = await context.request.get(`${BASE}/api/v1/pipelines/${name}/source`, { headers: { Authorization: `Bearer ${TOKEN}` } });
  assert.equal(edited.status(), 200);
  const editedBody = await edited.json();
  assert.equal(editedBody.pipeline.steps[2].run, "npm run build --frozen", "server did not store the edited command");
  assert.equal(editedBody.pipeline.steps[2].timeout, "15m", "server did not store the edited timeout");
  assert.equal(editedBody.pipeline.steps[0].run, "true", "the unedited step kept its command");

  // Add an agent step through the Agent dropdown, then edit its harness and
  // model overrides in place and save.
  await page.getByLabel("Agent", { exact: true }).selectOption("implement");
  await page.waitForFunction(() => document.querySelectorAll(".pipeline-step-row").length === 4);
  await page.getByRole("button", { name: "Edit implement" }).click();
  await page.getByLabel("Edit harness").fill("codex");
  await page.getByLabel("Edit model").fill("gpt-5.1-codex");
  await page.getByRole("button", { name: "Apply" }).click();
  await page.getByRole("button", { name: "Save" }).click();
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