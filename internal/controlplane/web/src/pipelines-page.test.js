import assert from "node:assert/strict";
import test from "node:test";
import React, { act } from "react";
import { JSDOM } from "jsdom";
import { createServer } from "vite";

function setupDOM() {
  const dom = new JSDOM('<div id="root"></div>', { url: "http://localhost/#/pipelines" });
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

async function typeInto(placeholder, value) {
  const input = document.querySelector(`input[placeholder="${placeholder}"]`);
  assert.ok(input, `no input with placeholder ${JSON.stringify(placeholder)}`);
  const setter = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(input), "value").set;
  await act(async () => {
    setter.call(input, value);
    input.dispatchEvent(new window.Event("input", { bubbles: true }));
  });
}

// fakeBackend serves the pipeline API from an in-memory map and records every
// call, so the test can assert what the page sent and what the store ended up
// holding.
function fakeBackend() {
  const sources = {
    default: { description: "Default pipeline.", steps: [{ name: "checkout", run: "checkout.sh" }, { name: "work", run: "true" }] },
    legacy: { description: "Legacy pipeline.", steps: [{ name: "old", run: "echo old" }] },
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
      if (method === "GET" && url === "/api/v1/agents") return json(200, { agents: [] });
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
      if (method === "POST" && url === "/api/v1/pipelines") {
        sources[body.name] = body.pipeline;
        return json(201, { name: body.name });
      }
      const target = url.match(/^\/api\/v1\/pipelines\/([^/]+)$/);
      if (target) {
        const name = decodeURIComponent(target[1]);
        if (method === "PUT") { sources[name] = body.pipeline; return json(200, { name }); }
        if (method === "DELETE") { delete sources[name]; return { ok: true, status: 204, json: async () => null }; }
      }
      throw new Error(`unexpected ${method} ${url}`);
    },
  };
}

test("Pipelines page creates a pipeline, adds steps, saves, and deletes it again", { timeout: 30000 }, async context => {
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
  dom.window.confirm = () => true;

  const { PipelinesPage } = await server.ssrLoadModule("/src/pipelines-page.jsx");
  await act(async () => root.render(React.createElement(PipelinesPage, { role: "admin", onSignedOut() {} })));

  // The list loads and the first pipeline opens with its steps.
  await eventually(() => {
    const names = [...document.querySelectorAll(".pipeline-list-name")].map(node => node.textContent);
    assert.deepEqual(names, ["default", "legacy"]);
    assert.equal(document.querySelectorAll(".pipeline-step-row").length, 2, "default opens with its two steps");
  });

  // Create a new pipeline.
  await clickButton("New pipeline");
  await typeInto("my-pipeline", "test-flow");
  await typeInto("what the job does", "Test pipeline created by the UI test.");
  await clickButton("Create");
  await eventually(() => {
    assert.ok(backend.sources["test-flow"], "POST /api/v1/pipelines reached the backend");
    assert.equal(document.querySelector(".pipeline-editor-head h2").textContent.startsWith("test-flow"), true, "the editor opens the new pipeline");
    assert.equal(document.querySelectorAll(".pipeline-step-row").length, 1, "the placeholder step shows");
  });

  // Add two shell steps.
  await clickButton("Shell step");
  await typeInto("name", "lint");
  await typeInto("shell command", "npm run lint");
  await clickButton("Add step");
  await clickButton("Shell step");
  await typeInto("name", "build");
  await typeInto("shell command", "npm run build");
  await clickButton("Add step");
  await eventually(() => assert.equal(document.querySelectorAll(".pipeline-step-row").length, 3));
  const rowNames = [...document.querySelectorAll(".pipeline-step-name")].map(node => node.textContent);
  assert.deepEqual(rowNames, ["work", "lint", "build"]);

  // Save sends the reordered step list to the backend.
  await clickButton("Save");
  await eventually(() => {
    assert.equal(backend.sources["test-flow"].steps.length, 3, "PUT stored three steps");
    assert.deepEqual(backend.sources["test-flow"].steps.map(step => step.name), ["work", "lint", "build"]);
    assert.ok(backend.calls.includes("PUT /api/v1/pipelines/test-flow"));
  });

  // Each step's Edit link opens the Step editor tab on that step in a new
  // browser tab, preloaded with the clicked pipeline and step.
  const editLinks = [...document.querySelectorAll("a.pipeline-step-open")];
  assert.deepEqual(editLinks.map(link => link.getAttribute("aria-label")), ["Edit work", "Edit lint", "Edit build"]);
  assert.deepEqual(editLinks.map(link => link.getAttribute("target")), ["_blank", "_blank", "_blank"]);
  assert.deepEqual(editLinks.map(link => link.getAttribute("href")), [
    "#/steps?pipeline=test-flow&step=0",
    "#/steps?pipeline=test-flow&step=1",
    "#/steps?pipeline=test-flow&step=2",
  ]);

  // Delete the pipeline; the list drops back to the two shipped ones.
  await clickButton("Delete pipeline");
  await eventually(() => {
    assert.equal(backend.sources["test-flow"], undefined, "DELETE removed the pipeline");
    assert.ok(backend.calls.includes("DELETE /api/v1/pipelines/test-flow"));
    const names = [...document.querySelectorAll(".pipeline-list-name")].map(node => node.textContent);
    assert.deepEqual(names, ["default", "legacy"]);
  });
});