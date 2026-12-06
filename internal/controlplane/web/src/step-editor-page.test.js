import assert from "node:assert/strict";
import test from "node:test";
import React, { act } from "react";
import { JSDOM } from "jsdom";
import { createServer } from "vite";

function setupDOM() {
  const dom = new JSDOM('<div id="root"></div>', { url: "http://localhost/#/steps" });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "HTMLElement", "MouseEvent", "Event", "fetch", "IS_REACT_ACT_ENVIRONMENT"]) {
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

async function eventually(check, attempts = 60) {
  for (let i = 0; i < attempts; i++) {
    try { check(); return; } catch (error) { if (i === attempts - 1) throw error; }
    await act(() => new Promise(resolve => setTimeout(resolve, 20)));
  }
}

async function clickButton(text, scope = document) {
  const button = [...scope.querySelectorAll("button")].find(candidate => candidate.textContent.trim() === text);
  assert.ok(button, `no button labeled ${JSON.stringify(text)}`);
  await act(async () => button.click());
}

async function typeIntoLabel(label, value) {
  const input = document.querySelector(`input[aria-label="${label}"]`);
  assert.ok(input, `no input with aria-label ${JSON.stringify(label)}`);
  const setter = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(input), "value").set;
  await act(async () => {
    setter.call(input, value);
    input.dispatchEvent(new window.Event("input", { bubbles: true }));
  });
}

async function selectValue(label, value) {
  const select = document.querySelector(`select[aria-label="${label}"]`);
  assert.ok(select, `no select with aria-label ${JSON.stringify(label)}`);
  const setter = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(select), "value").set;
  await act(async () => {
    setter.call(select, value);
    select.dispatchEvent(new window.Event("change", { bubbles: true }));
  });
}

// fakeBackend serves the pipeline API from an in-memory map and records calls.
function fakeBackend() {
  const sources = {
    default: {
      description: "Default pipeline.",
      steps: [
        { name: "checkout", run: "checkout.sh", timeout: "5m" },
        { name: "work", run: "true" },
        { name: "approval", gate: { message: "Ship it?" } },
        { name: "deploy", trigger: { preset: "release", vars: { env: "prod" } } },
      ],
    },
  };
  const calls = [];
  const json = (status, data) => ({ ok: status < 400, status, json: async () => data });
  return {
    sources,
    calls,
    fetch: async (url, options = {}) => {
      const method = options.method || "GET";
      const body = options.body ? JSON.parse(options.body) : null;
      calls.push(`${method} ${url}`);
      if (method === "GET" && url === "/api/v1/agents") return json(200, { agents: [{ name: "implement" }, { name: "review" }] });
      if (method === "GET" && url === "/api/v1/pipelines") {
        return json(200, {
          default: "default",
          pipelines: Object.entries(sources).map(([name, doc]) => ({ name, description: doc.description, steps: doc.steps })),
        });
      }
      const source = url.match(/^\/api\/v1\/pipelines\/([^/]+)\/source$/);
      if (method === "GET" && source) {
        const name = decodeURIComponent(source[1]);
        return sources[name] ? json(200, { name, pipeline: sources[name] }) : json(404, { error: "not found" });
      }
      const target = url.match(/^\/api\/v1\/pipelines\/([^/]+)$/);
      if (target && method === "PUT") {
        const name = decodeURIComponent(target[1]);
        sources[name] = body.pipeline;
        return json(200, { name });
      }
      throw new Error(`unexpected ${method} ${url}`);
    },
  };
}

test("Step editor edits every field of a step and saves through the PUT flow", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM();
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  const backend = fakeBackend();
  globalThis.fetch = backend.fetch;

  const { StepEditorPage } = await server.ssrLoadModule("/src/step-editor-page.jsx");
  await act(async () => root.render(React.createElement(StepEditorPage, {
    role: "admin", onSignedOut() {}, initialPipeline: "default", initialStep: "1",
  })));

  // The address preselects the pipeline and its second step.
  await eventually(() => {
    assert.equal(document.querySelector('select[aria-label="Pipeline"]').value, "default");
    assert.equal(document.querySelector('select[aria-label="Step"]').value, "1");
    assert.equal(document.querySelector('select[aria-label="Step kind"]').value, "shell");
    assert.equal(document.querySelector('input[aria-label="Run command"]').value, "true");
  });

  // Edit the shell step's command and timeout.
  await typeIntoLabel("Run command", "echo edited");
  await typeIntoLabel("Timeout", "30m");
  assert.equal(document.querySelector('[role="status"]').textContent, "Unsaved changes", "editing marks the pipeline dirty");

  // Switching steps keeps the write-through edit; switching back shows it.
  await selectValue("Step", "0");
  await eventually(() => assert.equal(document.querySelector('input[aria-label="Run command"]').value, "checkout.sh"));
  await selectValue("Step", "1");
  await eventually(() => assert.equal(document.querySelector('input[aria-label="Run command"]').value, "echo edited"));

  // Save sends the edited step; the untouched steps round-trip.
  await clickButton("Save");
  await eventually(() => {
    assert.ok(backend.calls.includes("PUT /api/v1/pipelines/default"));
    assert.deepEqual(backend.sources.default.steps[1], { name: "work", run: "echo edited", timeout: "30m" });
    assert.deepEqual(backend.sources.default.steps[0], { name: "checkout", run: "checkout.sh", timeout: "5m" });
  });

  // Switch the step kind to gate: the shell fields disappear, gate fields appear.
  await selectValue("Step kind", "gate");
  await eventually(() => {
    assert.equal(document.querySelector('input[aria-label="Run command"]'), null, "run is gone on a gate step");
    assert.equal(document.querySelector('input[aria-label="Gate message"]').value, "", "empty gate fields appear");
  });
  await typeIntoLabel("Gate message", "Really ship?");
  await typeIntoLabel("Gate details", "review.json");
  await clickButton("Save");
  await eventually(() => assert.deepEqual(backend.sources.default.steps[1], { name: "work", gate: { message: "Really ship?", details: "review.json" } },
    "the gate step dropped run and timeout"));

  // Open the existing gate step (index 2): its fields load, and editing details round-trips the message.
  await selectValue("Step", "2");
  await eventually(() => assert.equal(document.querySelector('input[aria-label="Gate message"]').value, "Ship it?"));
  await typeIntoLabel("Gate timeout", "24h");
  await clickButton("Save");
  await eventually(() => assert.deepEqual(backend.sources.default.steps[2], { name: "approval", gate: { message: "Ship it?", timeout: "24h" } }));

  // The trigger step (index 3): edit a var, add one, save the vars map.
  await selectValue("Step", "3");
  await eventually(() => {
    assert.equal(document.querySelector('select[aria-label="Step kind"]').value, "trigger");
    assert.equal(document.querySelector('input[aria-label="Trigger preset"]').value, "release");
    assert.equal(document.querySelector('input[aria-label="Variable value 1"]').value, "prod");
  });
  await typeIntoLabel("Variable value 1", "staging");
  await clickButton("Add variable");
  await typeIntoLabel("Variable name 2", "region");
  await typeIntoLabel("Variable value 2", "eu");
  await clickButton("Save");
  await eventually(() => assert.deepEqual(backend.sources.default.steps[3], {
    name: "deploy", trigger: { preset: "release", vars: { env: "staging", region: "eu" } },
  }));
  assert.equal(backend.sources.default.description, "Default pipeline.", "the rest of the pipeline round-trips");
});

test("Step editor is read-only for viewers", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM();
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  const backend = fakeBackend();
  globalThis.fetch = backend.fetch;

  const { StepEditorPage } = await server.ssrLoadModule("/src/step-editor-page.jsx");
  await act(async () => root.render(React.createElement(StepEditorPage, { role: "viewer", onSignedOut() {} })));

  await eventually(() => assert.equal(document.querySelector('input[aria-label="Run command"]').value, "checkout.sh", "the first step opens"));
  assert.equal(document.querySelector("fieldset").disabled, true, "the form is disabled");
  assert.equal(document.querySelector(".pipeline-save-row"), null, "no Save row for viewers");
});