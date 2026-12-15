import assert from "node:assert/strict";
import test from "node:test";
import React, { act } from "react";
import { JSDOM } from "jsdom";
import { createServer } from "vite";
import { unfixableMessage } from "./retry.js";

async function eventually(check, attempts = 60) {
  for (let i = 0; i < attempts; i++) {
    try { check(); return; } catch (error) { if (i === attempts - 1) throw error; }
    await act(() => new Promise(resolve => setTimeout(resolve, 20)));
  }
}

const reply = (status, body) => ({ ok: status < 400, status, json: async () => body });

async function setup(context, { url, fetchImpl }) {
  const dom = new JSDOM('<div id="root"></div>', { url });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "localStorage", "Event", "MouseEvent", "HTMLElement", "getComputedStyle", "fetch", "IS_REACT_ACT_ENVIRONMENT"]) {
    previous.set(name, Object.getOwnPropertyDescriptor(globalThis, name));
    if (name in dom.window) Object.defineProperty(globalThis, name, { configurable: true, writable: true, value: dom.window[name] });
  }
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  globalThis.fetch = fetchImpl;
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    dom.window.close();
    for (const [name, descriptor] of previous) {
      if (descriptor) Object.defineProperty(globalThis, name, descriptor);
      else delete globalThis[name];
    }
  });
  return { server, render: element => act(async () => { root.render(element); }) };
}

const ticket = (id, state, extra = {}) => ({
  id, title: `Job ${id}`, repo: "example/app", agent: "ship", pipeline: "ship", state, source: "web",
  created_at: "2026-12-01T10:00:00Z", updated_at: "2026-12-01T10:05:00Z", ...extra,
});
const refusal = "step publish: GitHub rejected the push: ! [remote rejected] HEAD -> machinist/t_2 (refusing to allow a GitHub App to create or update workflow `.github/workflows/ci.yml` without `workflows` permission)";

test("only failed cards get Retry as new job, and a permission rejection disables it with a tooltip", { timeout: 30000 }, async context => {
  const tickets = [ticket("t_ok", "done"), ticket("t_fail", "failed"), ticket("t_perm", "failed")];
  const details = {
    t_fail: { ticket: tickets[1], entries: [{ kind: "message", body: "step test: tests failed" }], runs: [] },
    t_perm: { ticket: tickets[2], entries: [{ kind: "message", body: refusal }], runs: [] },
  };
  const env = await setup(context, {
    url: "http://localhost/#/jobs",
    fetchImpl: async url => {
      const id = decodeURIComponent(String(url).split("/api/v1/tickets/")[1] || "");
      if (details[id]) return reply(200, details[id]);
      return reply(404, { error: `unexpected ${url}` });
    },
  });
  const { JobsPage } = await env.server.ssrLoadModule("/src/jobs-page.jsx");
  await env.render(React.createElement(JobsPage, { tickets, loaded: true, onSignedOut: () => {} }));

  const cards = () => [...document.querySelectorAll(".board-card")];
  const card = id => cards().find(item => item.querySelector(`a[href="#/jobs/${id}"]`));
  assert.equal(card("t_ok").textContent.includes("Retry as new job"), false, "a done card has no retry button");

  const plain = card("t_fail").querySelector("a.retry-as-new");
  assert.ok(plain, "a failed card links to the new job form");
  assert.equal(plain.getAttribute("href"), "#/new?retry=t_fail");

  await eventually(() => {
    const blocked = card("t_perm").querySelector("button");
    assert.ok(blocked, "the permission-rejected card has a disabled button");
    assert.equal(blocked.disabled, true);
    assert.equal(blocked.title, unfixableMessage);
    assert.match(blocked.getAttribute("aria-label"), /Retry as new job unavailable\. A new job would fail the same way/);
    assert.equal(card("t_perm").querySelector("a.retry-as-new"), null);
  });
  // The ordinary failure stays a link once its reason is known.
  assert.ok(card("t_fail").querySelector("a.retry-as-new"));

  await env.render(React.createElement(JobsPage, { tickets, loaded: true, role: "viewer", onSignedOut: () => {} }));
  assert.equal(document.body.textContent.includes("Retry as new job"), false, "viewers cannot start jobs");
});

test("the New job form opens pre-filled from the failed job and starts nothing by itself", { timeout: 30000 }, async context => {
  const calls = [];
  const env = await setup(context, {
    url: "http://localhost/#/new?retry=t_fail",
    fetchImpl: async (url, options = {}) => {
      calls.push(`${options.method || "GET"} ${url}`);
      if (url === "/api/v1/pipelines") return reply(200, { default: "ship", pipelines: [
        { name: "ship", steps: [{ name: "code", agents: [] }] },
        { name: "review", steps: [{ name: "code", agents: [] }] },
      ] });
      if (url === "/api/v1/repositories") return reply(200, { repositories: ["example/other", "example/app"] });
      if (url === "/api/v1/runners") return reply(200, { runners: [] });
      if (url === "/api/v1/tickets/t_fail") return reply(200, {
        ticket: ticket("t_fail", "failed", { pipeline: "review", base_branch: "develop", harness: "codex", model: "gpt-5" }),
        entries: [{ kind: "request", body: "Add a button" }, { kind: "message", body: "step test: tests failed" }],
        runs: [{ failed_step: "test" }],
      });
      return reply(404, { error: `unexpected ${url}` });
    },
  });
  const { NewJobPage } = await env.server.ssrLoadModule("/src/new-job-page.jsx");
  await env.render(React.createElement(NewJobPage, { retryID: "t_fail", onSignedOut: () => {} }));

  await eventually(() => assert.equal(document.querySelector("#new-job-prompt").value.includes("Previous attempt failed"), true));
  assert.equal(document.querySelector("#new-job-repo").value, "example/app");
  assert.equal(document.querySelector("#new-job-base-branch").value, "develop");
  assert.equal(document.querySelector("#new-job-pipeline").value, "review");
  assert.equal(document.querySelector("#new-job-harness").value, "codex");
  assert.equal(document.querySelector("#new-job-model").value, "gpt-5");
  assert.equal(
    document.querySelector("#new-job-prompt").value,
    "Add a button\n\n---\nPrevious attempt failed (job t_fail)\nFailed step: test\nReason: step test: tests failed\n---",
  );
  assert.match(document.querySelector(".page-warning").textContent, /Filled in from job t_fail/);
  assert.equal(calls.some(call => call.startsWith("POST")), false, "nothing is submitted");
});

test("the New job form says so when the retried job cannot be loaded", { timeout: 30000 }, async context => {
  const env = await setup(context, {
    url: "http://localhost/#/new?retry=t_gone",
    fetchImpl: async url => {
      if (url === "/api/v1/pipelines") return reply(200, { default: "ship", pipelines: [{ name: "ship", steps: [] }] });
      if (url === "/api/v1/repositories") return reply(200, { repositories: ["example/app"] });
      if (url === "/api/v1/runners") return reply(200, { runners: [] });
      return reply(404, { error: "no such job" });
    },
  });
  const { NewJobPage } = await env.server.ssrLoadModule("/src/new-job-page.jsx");
  await env.render(React.createElement(NewJobPage, { retryID: "t_gone", onSignedOut: () => {} }));
  await eventually(() => assert.match(document.querySelector(".page-warning").textContent, /Could not load job t_gone/));
  assert.equal(document.querySelector("#new-job-prompt").value, "");
});

test("the New job form hides the retry note when no repositories are connected", { timeout: 30000 }, async context => {
  const env = await setup(context, {
    url: "http://localhost/#/new?retry=t_fail",
    fetchImpl: async url => {
      if (url === "/api/v1/pipelines") return reply(200, { default: "ship", pipelines: [{ name: "ship", steps: [] }] });
      if (url === "/api/v1/repositories") return reply(200, { repositories: [] });
      if (url === "/api/v1/runners") return reply(200, { runners: [] });
      if (url === "/api/v1/tickets/t_fail") return reply(200, {
        ticket: ticket("t_fail", "failed"),
        entries: [{ kind: "request", body: "Add a button" }],
        runs: [],
      });
      return reply(404, { error: `unexpected ${url}` });
    },
  });
  const { NewJobPage } = await env.server.ssrLoadModule("/src/new-job-page.jsx");
  await env.render(React.createElement(NewJobPage, { retryID: "t_fail", onSignedOut: () => {} }));
  await eventually(() => assert.ok(document.querySelector(".new-job-empty")));
  assert.equal(document.querySelector(".page-warning"), null);
});

test("sign-out cache clear invalidates cached failure reasons", { timeout: 30000 }, async context => {
  const t = ticket("t_cache", "failed");
  let calls = 0;
  const env = await setup(context, {
    url: "http://localhost/#/jobs",
    fetchImpl: async url => {
      if (url === "/api/v1/tickets/t_cache") {
        calls++;
        const body = calls === 1 ? "step test: transient" : refusal;
        return reply(200, { ticket: t, entries: [{ kind: "message", body }], runs: [] });
      }
      return reply(404, { error: `unexpected ${url}` });
    },
  });
  const { JobsPage } = await env.server.ssrLoadModule("/src/jobs-page.jsx");
  const { clearSettingsCache } = await env.server.ssrLoadModule("/src/settings.js");

  await env.render(React.createElement(JobsPage, { tickets: [t], loaded: true, onSignedOut: () => {} }));
  await eventually(() => assert.equal(calls, 1));
  assert.ok(document.querySelector("a.retry-as-new"));

  clearSettingsCache();
  await env.render(React.createElement("div"));
  await env.render(React.createElement(JobsPage, { tickets: [t], loaded: true, onSignedOut: () => {} }));
  await eventually(() => assert.equal(calls, 2));
  await eventually(() => assert.equal(document.querySelector(".board-card button")?.disabled, true));
});
