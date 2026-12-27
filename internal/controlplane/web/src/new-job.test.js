import assert from "node:assert/strict";
import test from "node:test";
import React, { act } from "react";
import { JSDOM } from "jsdom";
import { createServer } from "vite";
import { canStart, harnessOptionLabel, hasOnlineRunner, initialInputValues, initialPipeline, keyFor, modelPlaceholder, newJobKey, pipelineInputs, runRequest, supportedHarnesses, titleOf } from "./new-job.js";

test("a new job is a run API request with a key of its own", () => {
  assert.equal(newJobKey(() => "abc"), "ui-abc");
  assert.notEqual(newJobKey(), newJobKey());
  assert.match(newJobKey(), /^ui-[0-9a-f]{32}$/);
  assert.deepEqual(
    runRequest({ key: "ui-1", pipeline: "coding", repo: "owner/repo", prompt: "  Fix it \n" }),
    { key: "ui-1", pipeline: "coding", vars: { repo: "owner/repo" }, prompt: "Fix it" },
  );
  assert.deepEqual(
    runRequest({ key: "ui-2", pipeline: "coding", repo: "owner/repo", prompt: "Fix it", harness: "  ", model: "  " }),
    { key: "ui-2", pipeline: "coding", vars: { repo: "owner/repo" }, prompt: "Fix it" },
  );
  assert.deepEqual(
    runRequest({ key: "ui-3", pipeline: "coding", repo: "owner/repo", prompt: "Fix it", harness: " codex ", model: " gpt-5-codex " }),
    { key: "ui-3", pipeline: "coding", vars: { repo: "owner/repo" }, prompt: "Fix it", harness: "codex", model: "gpt-5-codex" },
  );
  assert.deepEqual(
    runRequest({ key: "ui-4", pipeline: "coding", repo: "owner/repo", prompt: "Fix it", harness: "claude", model: "" }),
    { key: "ui-4", pipeline: "coding", vars: { repo: "owner/repo" }, prompt: "Fix it", harness: "claude" },
  );
  assert.deepEqual(
    runRequest({ key: "ui-5", pipeline: "coding", repo: "owner/repo", prompt: "Fix it", harness: "", model: "opus" }),
    { key: "ui-5", pipeline: "coding", vars: { repo: "owner/repo" }, prompt: "Fix it", model: "opus" },
  );
  assert.deepEqual(
    runRequest({ key: "ui-6", pipeline: "coding", repo: "owner/repo", baseBranch: "  release/1.2  ", prompt: "Fix it" }),
    { key: "ui-6", pipeline: "coding", vars: { repo: "owner/repo" }, prompt: "Fix it", base_branch: "release/1.2" },
  );
  assert.deepEqual(
    runRequest({ key: "ui-7", pipeline: "coding", repo: "owner/repo", baseBranch: "   ", prompt: "Fix it" }),
    { key: "ui-7", pipeline: "coding", vars: { repo: "owner/repo" }, prompt: "Fix it" },
  );
});

test("a job needs a pipeline, a repository and a prompt", () => {
  assert.equal(canStart({ pipeline: "coding", repo: "owner/repo", prompt: "Fix it" }), true);
  for (const missing of [{ pipeline: "" }, { repo: "" }, { prompt: "   \n" }]) {
    assert.equal(canStart({ pipeline: "coding", repo: "owner/repo", prompt: "Fix it", ...missing }), false);
  }
});

test("the default pipeline is chosen first when it exists", () => {
  const pipelines = [{ name: "coding" }, { name: "spec" }];
  assert.equal(initialPipeline(pipelines, "spec"), "spec");
  assert.equal(initialPipeline(pipelines, "ghost"), "coding");
  assert.equal(initialPipeline([], "coding"), "");
});

test("the title is the prompt's first line, cut like the server cuts it", () => {
  assert.equal(titleOf("\n  Fix the toasts  \nMore detail"), "Fix the toasts");
  assert.equal(titleOf("x".repeat(80)), "x".repeat(80));
  assert.equal(titleOf("é".repeat(90)), `${"é".repeat(79)}…`);
  assert.equal(titleOf(""), "");
});

test("a retry of the same fields keeps its key and an edit gets a new one", () => {
  let count = 0;
  const make = () => `ui-${++count}`;
  const first = keyFor(null, { repo: "owner/repo", prompt: "Fix it" }, make);
  assert.equal(first.key, "ui-1");
  assert.equal(keyFor(first, { repo: "owner/repo", prompt: "Fix it" }, make), first);
  assert.equal(keyFor(first, { repo: "owner/repo", prompt: "Fix it", harness: "", model: "  " }, make), first);
  assert.equal(keyFor(first, { repo: "owner/repo", prompt: "Fix it better" }, make).key, "ui-2");
  const withHarness = keyFor(first, { repo: "owner/repo", prompt: "Fix it", harness: "codex" }, make);
  assert.equal(withHarness.key, "ui-3");
  assert.equal(keyFor(withHarness, { repo: "owner/repo", prompt: "Fix it", harness: " codex ", model: "" }, make), withHarness);
  const withModel = keyFor(withHarness, { repo: "owner/repo", prompt: "Fix it", harness: "codex", model: "gpt-5-codex" }, make);
  assert.equal(withModel.key, "ui-4");
  const withBase = keyFor(withModel, { repo: "owner/repo", prompt: "Fix it", harness: "codex", model: "gpt-5-codex", base_branch: "develop" }, make);
  assert.equal(withBase.key, "ui-5");
  assert.equal(keyFor(withBase, { repo: "owner/repo", prompt: "Fix it", harness: "codex", model: "gpt-5-codex", base_branch: " develop " }, make), withBase);
});

test("pipelineInputs, initialInputValues, canStart and runRequest handle declared pipeline inputs", () => {
  const deploy = {
    name: "deploy",
    inputs: {
      region: { description: "AWS region", default: "us-east-1" },
      environment: { description: "Target environment" },
      notes: { description: "Optional notes", default: "" },
    },
  };
  const declared = pipelineInputs(deploy);
  assert.deepEqual(declared, [
    { name: "environment", description: "Target environment", default: undefined, required: true },
    { name: "notes", description: "Optional notes", default: "", required: false },
    { name: "region", description: "AWS region", default: "us-east-1", required: false },
  ]);
  assert.deepEqual(initialInputValues(deploy), { environment: "", notes: "", region: "us-east-1" });
  assert.equal(canStart({ pipeline: "deploy", repo: "owner/repo", prompt: "Deploy", inputs: { environment: "", region: "us-east-1" }, pipelineInputs: declared }), false);
  assert.equal(canStart({ pipeline: "deploy", repo: "owner/repo", prompt: "Deploy", inputs: { environment: "staging", region: "us-east-1" }, pipelineInputs: declared }), true);
  assert.deepEqual(
    runRequest({ key: "ui-1", pipeline: "deploy", repo: "owner/repo", prompt: "Deploy", inputs: { environment: "staging", notes: "", region: "eu-west-1" }, pipelineInputs: declared }),
    { key: "ui-1", pipeline: "deploy", vars: { repo: "owner/repo", environment: "staging", notes: "", region: "eu-west-1" }, prompt: "Deploy" },
  );
});

test("harness labels show online status and model placeholders match the selected harness", () => {
  assert.deepEqual(supportedHarnesses, ["agy", "claude", "codex", "opencode", "pi"]);
  assert.equal(harnessOptionLabel("claude", new Set()), "Claude Code");
  assert.equal(harnessOptionLabel("claude", new Set(["claude"])), "Claude Code");
  assert.equal(harnessOptionLabel("codex", new Set(["claude"])), "Codex (no online runner)");

  assert.equal(modelPlaceholder(""), "Pipeline / harness default");
  assert.match(modelPlaceholder("claude"), /sonnet|opus/);
  assert.match(modelPlaceholder("codex"), /gpt-5-codex/);
  assert.match(modelPlaceholder("agy"), /gemini/);
  assert.match(modelPlaceholder("opencode"), /Harness default/);
  assert.match(modelPlaceholder("pi"), /Harness default/);

  const now = Date.parse("2026-11-29T12:00:00Z");
  assert.equal(hasOnlineRunner([], now), false);
  assert.equal(hasOnlineRunner([{ name: "stale", last_contact: "2026-11-29T11:58:00Z" }], now), false);
  assert.equal(hasOnlineRunner([{ name: "fresh", last_contact: "2026-11-29T11:59:30Z" }], now), true);
});

function setupDOM() {
  const dom = new JSDOM('<div id="root"></div>', { url: "http://localhost/#/new" });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "HTMLElement", "MouseEvent", "KeyboardEvent", "Event", "localStorage", "fetch", "IS_REACT_ACT_ENVIRONMENT"]) {
    previous.set(name, Object.getOwnPropertyDescriptor(globalThis, name));
    if (name in dom.window) Object.defineProperty(globalThis, name, { configurable: true, writable: true, value: dom.window[name] });
  }
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  return {
    dom,
    cleanup() {
      dom.window.close();
      for (const [name, descriptor] of previous) {
        if (descriptor) Object.defineProperty(globalThis, name, descriptor);
        else delete globalThis[name];
      }
    },
  };
}

test("NewJobPage renders declared pipeline inputs, enforces required fields, and posts them in vars", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM();
  const posted = [];
  globalThis.fetch = async (url, options = {}) => {
    if (url === "/api/v1/pipelines") {
      return {
        ok: true,
        status: 200,
        json: async () => ({
          default: "default",
          pipelines: [
            { name: "default", description: "Default.", steps: [{ name: "work", agents: [] }] },
            {
              name: "deploy",
              description: "Deploy service.",
              inputs: {
                environment: { description: "Target env" },
                region: { description: "AWS region", default: "us-east-1" },
              },
              steps: [{ name: "deploy", agents: [] }],
            },
          ],
        }),
      };
    }
    if (url === "/api/v1/repositories") {
      return { ok: true, status: 200, json: async () => ({ repositories: ["owner/repo"] }) };
    }
    if (url === "/api/v1/runners") {
      return { ok: true, status: 200, json: async () => ({ runners: [] }) };
    }
    if (url === "/machinist/run" && options.method === "POST") {
      posted.push(JSON.parse(options.body));
      return { ok: true, status: 201, json: async () => ({ id: "t_deploy1" }) };
    }
    throw new Error(`unexpected ${url}`);
  };
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });
  const { NewJobPage } = await server.ssrLoadModule("/src/new-job-page.jsx");
  await act(async () => root.render(React.createElement(NewJobPage, { onSignedOut() {} })));
  await eventually(() => assert.ok(document.querySelector("#new-job-pipeline")));

  // Default pipeline declares no inputs.
  assert.equal(document.querySelector(".preset-inputs"), null);

  // Switch to deploy pipeline: inputs render with default pre-filled and required marked.
  await choose("#new-job-pipeline", "deploy");
  assert.ok(document.querySelector(".preset-inputs"));
  assert.equal(document.querySelector(".preset-inputs legend").textContent, "Pipeline inputs");
  assert.equal(document.querySelector("#new-job-input-region").value, "us-east-1");
  assert.equal(document.querySelector("#new-job-input-environment").required, true);
  assert.equal(document.querySelector("#new-job-input-region").required, false);

  await type("#new-job-prompt", "Deploy release");
  const submitBtn = () => document.querySelector('form button[type="submit"]');
  assert.equal(submitBtn().disabled, true, "required input environment is still empty");

  await type("#new-job-input-environment", "staging");
  assert.equal(submitBtn().disabled, false);

  await act(async () => submitBtn().dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));
  await eventually(() => assert.equal(posted.length, 1));
  assert.equal(posted[0].pipeline, "deploy");
  assert.deepEqual(posted[0].vars, { repo: "owner/repo", environment: "staging", region: "us-east-1" });
});

test("NewJobPage lets you pick an optional harness and model and clears model when switching harness", { timeout: 30000 }, async context => {
  const { cleanup } = setupDOM();
  const submitted = [];
  const reply = (status, body) => ({ ok: status < 400, status, json: async () => body });
  globalThis.fetch = async (url, options = {}) => {
    if (url === "/api/v1/pipelines") return reply(200, { default: "coding", pipelines: [{ name: "coding", description: "Implement.", steps: [] }] });
    if (url === "/api/v1/repositories") return reply(200, { repositories: ["owner/repo"] });
    if (url === "/api/v1/runners") return reply(200, {
      runners: [
        { name: "r1", last_contact: new Date().toISOString(), harnesses: ["steps", "claude"] },
        { name: "stale-codex", last_contact: "2026-01-01T00:00:00Z", harnesses: ["steps", "codex"] },
      ],
      queue: { waiting: 0 },
    });
    if (url === "/machinist/run" && options.method === "POST") {
      submitted.push(JSON.parse(options.body));
      return reply(201, { id: "t_1", state: "queued" });
    }
    throw new Error(`unexpected ${url}`);
  };
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });
  const { NewJobPage } = await server.ssrLoadModule("/src/new-job-page.jsx");
  await act(async () => root.render(React.createElement(NewJobPage, { onSignedOut: () => {} })));

  await eventually(() => assert.ok(document.querySelector("#new-job-harness")));
  const harnessOptions = [...document.querySelectorAll("#new-job-harness option")].map(opt => opt.textContent);
  assert.deepEqual(harnessOptions, [
    "Pipeline default",
    "Antigravity (no online runner)",
    "Claude Code",
    "Codex (no online runner)",
    "OpenCode (no online runner)",
    "Pi (no online runner)",
  ]);

  const modelInput = () => document.querySelector("#new-job-model");
  assert.equal(modelInput().placeholder, "Pipeline / harness default");

  await choose("#new-job-harness", "claude");
  assert.match(modelInput().placeholder, /sonnet|opus/);
  await type("#new-job-model", "opus");
  assert.equal(modelInput().value, "opus");

  // Switching harness clears model and updates placeholder.
  await choose("#new-job-harness", "codex");
  assert.equal(modelInput().value, "");
  assert.match(modelInput().placeholder, /gpt-5-codex/);
  await type("#new-job-model", "gpt-5-codex");
  await type("#new-job-prompt", "Add tests for harness selection");

  await act(async () => document.querySelector('form button[type="submit"]').click());
  await eventually(() => assert.equal(submitted.length, 1));
  assert.deepEqual(
    { ...submitted[0], key: undefined },
    { key: undefined, pipeline: "coding", vars: { repo: "owner/repo" }, prompt: "Add tests for harness selection", harness: "codex", model: "gpt-5-codex" },
  );
});

test("NewJobPage still loads when /api/v1/runners fails", { timeout: 30000 }, async context => {
  const { cleanup } = setupDOM();
  const reply = (status, body) => ({ ok: status < 400, status, json: async () => body });
  globalThis.fetch = async url => {
    if (url === "/api/v1/pipelines") return reply(200, { default: "coding", presets: [{ name: "coding", description: "Implement.", steps: [] }] });
    if (url === "/api/v1/repositories") return reply(200, { repositories: ["owner/repo"] });
    if (url === "/api/v1/runners") return reply(500, { error: "runners unavailable" });
    throw new Error(`unexpected ${url}`);
  };
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });
  const { NewJobPage } = await server.ssrLoadModule("/src/new-job-page.jsx");
  await act(async () => root.render(React.createElement(NewJobPage, { onSignedOut: () => {} })));

  await eventually(() => assert.ok(document.querySelector("#new-job-harness")));
  const harnessOptions = [...document.querySelectorAll("#new-job-harness option")].map(opt => opt.textContent);
  assert.deepEqual(harnessOptions, ["Pipeline default", "Antigravity", "Claude Code", "Codex", "OpenCode", "Pi"]);
  assert.equal(document.querySelector(".page-warning"), null, "runners fetch error must not show false 0-runner warning");
});

test("NewJobPage replaces form with role-aware empty state when 0 repos exist, and warns without blocking when 0 runners are online", { timeout: 30000 }, async context => {
  const { cleanup } = setupDOM();
  const reply = (status, body) => ({ ok: status < 400, status, json: async () => body });
  let repositories = [];
  let runners = [];
  globalThis.fetch = async url => {
    if (url === "/api/v1/pipelines") return reply(200, { default: "coding", pipelines: [{ name: "coding", description: "Implement.", steps: [] }] });
    if (url === "/api/v1/repositories") return reply(200, { repositories });
    if (url === "/api/v1/runners") return reply(200, { runners, queue: { waiting: 0 } });
    throw new Error(`unexpected ${url}`);
  };
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });
  const { NewJobPage } = await server.ssrLoadModule("/src/new-job-page.jsx");

  // 1. 0 repositories + admin: replaces form with empty state linking to #/settings/projects.
  await act(async () => root.render(React.createElement(NewJobPage, { key: "empty-admin", role: "admin", onSignedOut: () => {} })));
  await eventually(() => assert.ok(document.querySelector(".new-job-empty")));
  assert.equal(document.querySelector("form.new-job"), null, "broken disabled form is replaced when 0 repos exist");
  assert.ok(document.querySelector('.new-job-empty a[href="#/settings/projects"]'), "admin sees link to Projects");
  assert.equal(document.querySelector(".page-warning"), null);

  // 2. 0 repositories + member: replaces form with member guidance and NO #/settings/projects dead-end link.
  await act(async () => root.render(React.createElement(NewJobPage, { key: "empty-member", role: "member", onSignedOut: () => {} })));
  await eventually(() => assert.match(document.querySelector(".new-job-empty")?.textContent || "", /Ask an admin/));
  assert.equal(document.querySelector("form.new-job"), null);
  assert.equal(document.querySelector('a[href="#/settings/projects"]'), null, "member must not see admin-only Projects link");

  // 3. >=1 repository + 0 online runners (offline runner only): shows non-blocking warning linking to #/runners while keeping form usable.
  repositories = ["owner/app"];
  runners = [{ name: "stale-box", last_contact: "2026-01-01T00:00:00Z", harnesses: ["steps", "claude"] }];
  await act(async () => root.render(React.createElement(NewJobPage, { key: "zero-runners", role: "member", onSignedOut: () => {} })));
  await eventually(() => assert.ok(document.querySelector("form.new-job")));
  const warning = document.querySelector('.page-warning[role="status"]');
  assert.ok(warning, "expected non-blocking 0-runner warning banner");
  assert.match(warning.textContent, /No runners are online/);
  assert.ok(warning.querySelector('a[href="#/runners"]'), "warning links to #/runners");
  const staleHarnessOptions = [...document.querySelectorAll("#new-job-harness option")].map(opt => opt.textContent);
  assert.deepEqual(staleHarnessOptions, ["Pipeline default", "Antigravity", "Claude Code", "Codex", "OpenCode", "Pi"], "stale offline runner must not populate onlineHarnesses");
  await type("#new-job-prompt", "Queue even while offline");
  assert.equal(document.querySelector('form.new-job button[type="submit"]').disabled, false, "0-runner warning is non-blocking");

  // 4. >=1 repository + online runner: hides 0-runner warning.
  runners = [{ name: "live-box", last_contact: new Date().toISOString(), harnesses: ["steps", "claude"] }];
  await act(async () => root.render(React.createElement(NewJobPage, { key: "online-runner", role: "member", onSignedOut: () => {} })));
  await eventually(() => assert.ok(document.querySelector("form.new-job")));
  assert.equal(document.querySelector(".page-warning"), null, "online runner hides 0-runner warning");
});

async function type(selector, value) {
  const element = document.querySelector(selector);
  const setter = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(element), "value").set;
  await act(async () => {
    setter.call(element, value);
    element.dispatchEvent(new window.Event("input", { bubbles: true }));
  });
}

async function choose(selector, value) {
  const element = document.querySelector(selector);
  await act(async () => {
    element.value = value;
    element.dispatchEvent(new window.Event("change", { bubbles: true }));
  });
}

async function eventually(check, attempts = 60) {
  for (let i = 0; i < attempts; i++) {
    try { check(); return; } catch (error) { if (i === attempts - 1) throw error; }
    await act(() => new Promise(resolve => setTimeout(resolve, 20)));
  }
}
