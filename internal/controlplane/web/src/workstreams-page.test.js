import assert from "node:assert/strict";
import test from "node:test";
import React, { act } from "react";
import { JSDOM } from "jsdom";
import { createServer } from "vite";
import { routeFromHash } from "./routes.js";

test("workstream routes reject nested paths", () => {
  assert.equal(routeFromHash("#/workstreams/maintain").page, "maintain");
  assert.deepEqual(routeFromHash("#/workstreams/../secret"), { view: "workstreams", jobID: "" });
});

test("workstream permissions, stale evidence and versioned actions", { timeout: 30000 }, async t => {
  const dom = new JSDOM('<div id="root"></div>', { url: "http://localhost/#/workstreams/maintain" });
  const saved = new Map();
  for (const key of ["window", "document", "navigator", "fetch", "IS_REACT_ACT_ENVIRONMENT"]) {
    saved.set(key, Object.getOwnPropertyDescriptor(globalThis, key));
    if (key in dom.window) Object.defineProperty(globalThis, key, { configurable: true, writable: true, value: dom.window[key] });
  }
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.querySelector("#root"));
  t.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    dom.window.close();
    for (const [key, descriptor] of saved) {
      if (descriptor) Object.defineProperty(globalThis, key, descriptor);
      else delete globalThis[key];
    }
  });
  const { default: Page } = await server.ssrLoadModule("/src/workstreams-page.jsx");
  const calls = [];
  const at = new Date().toISOString();
  const stream = { name: "maintain", repo: "org/demo", objective: "Reduce the backlog", revision: "v1", sequence: 0, every_ns: 36e11, paused: true, open_prs: 0, open_issues: 0 };
  globalThis.fetch = async (path, options) => {
    if (options.method === "POST") {
      calls.push([path, JSON.parse(options.body)]);
      Object.assign(stream, { paused: false, sequence: 3, stale: true, last_error: "Rate limited", last_success: at, open_prs: 1,
        items: [{ kind: "pr", number: 4, title: "Fix CI", updatedAt: at, decision: "Investigate" }],
        history: [{ kind: "observed", revision: "v1", at, unchanged: 1 }] });
      return new Response(null, { status: 204 });
    }
    return Response.json(path.endsWith("/maintain") ? stream : { workstreams: [stream] });
  };
  const render = (role, name) => act(async () => root.render(React.createElement(Page, { key: name || "home", role, name })));
  const button = text => [...document.querySelectorAll("button")].find(b => b.textContent === text);
  await render("viewer");
  assert.equal(document.querySelector(".stream-index a").hash, "#/workstreams/maintain");
  assert.match(document.body.textContent, /Coverage unknown/);
  for (const role of ["viewer", "member"]) {
    await render(role, "maintain");
    assert.match(document.body.textContent, /No complete scan/);
    assert.equal(button("Resume"), undefined);
  }
  await render("admin", "maintain");
  await act(async () => button("Resume").click());
  assert.deepEqual(calls, [["/api/v1/workstreams/maintain/resume", { revision: "v1", sequence: 0 }]]);
  assert.ok(button("Pause"));
  assert.match(document.body.textContent, /Rate limited.*last complete queue/);
  assert.equal(document.querySelector(".stream-subject a").href, "https://github.com/org/demo/pull/4");
  await act(async () => button("History").click());
  assert.match(document.body.textContent, /1 unchanged/);
});
