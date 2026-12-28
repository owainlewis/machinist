import assert from "node:assert/strict";
import test from "node:test";
import React, { act } from "react";
import { JSDOM } from "jsdom";
import { createServer } from "vite";

test("Runners: removing an offline runner asks first, then drops it from the fleet", { timeout: 30000 }, async context => {
  const dom = new JSDOM('<div id="root"></div>', { url: "http://localhost/#/runners" });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "localStorage", "Event", "MouseEvent", "HTMLElement", "getComputedStyle", "fetch", "IS_REACT_ACT_ENVIRONMENT"]) {
    previous.set(name, Object.getOwnPropertyDescriptor(globalThis, name));
    if (name in dom.window) Object.defineProperty(globalThis, name, { configurable: true, writable: true, value: dom.window[name] });
  }
  const now = new Date().toISOString();
  let runners = [
    { name: "laptop", kind: "local", last_contact: now, jobs: [] },
    { name: "old-laptop", kind: "local", last_contact: "2026-01-01T00:00:00Z", jobs: [] },
  ];
  const removed = [];
  const reply = (status, body) => ({ ok: status < 400, status, json: async () => body });
  globalThis.fetch = async (url, options = {}) => {
    if (url === "/api/v1/auth/status") return reply(200, { authenticated: true, methods: [], token_signin_enabled: true });
    if (url === "/api/v1/me") return reply(200, { auth_method: "token", role: "admin", version: "v1.0.0", token_name: "alice" });
    if (url === "/api/v1/repositories") return reply(200, { repositories: [], name: "alice" });
    if (url === "/api/v1/setup") return reply(200, { ready: true, checks: [], projects: [] });
    if (url === "/api/v1/tickets") return reply(200, { tickets: [] });
    if (url === "/api/v1/runners") return reply(200, { runners, queue: { waiting: 0 } });
    if (url.startsWith("/api/v1/runners/") && options.method === "DELETE") {
      const name = decodeURIComponent(url.slice("/api/v1/runners/".length));
      removed.push(name);
      runners = runners.filter(runner => runner.name !== name);
      return reply(200, { runners, queue: { waiting: 0 } });
    }
    return reply(404, { error: `no route ${url}` });
  };
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom" });
  let root;
  context.after(async () => {
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    await act(async () => root?.unmount());
    await server.close();
    dom.window.close();
    for (const [name, descriptor] of previous) {
      if (descriptor) Object.defineProperty(globalThis, name, descriptor);
      else delete globalThis[name];
    }
  });
  globalThis.IS_REACT_ACT_ENVIRONMENT = false;
  root = (await server.ssrLoadModule("/src/main.jsx")).appRoot;
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;

  await eventually(() => assert.match(document.querySelector(".page-sub")?.textContent || "", /1 of 2 online/));
  assert.equal(document.querySelector('[aria-label="Remove laptop"]'), null, "an online runner cannot be removed");
  await act(async () => document.querySelector('[aria-label="Remove old-laptop"]').click());
  assert.deepEqual(removed, [], "removing asks first");
  assert.match(document.querySelector('[aria-label="Remove old-laptop?"]').textContent, /comes back if it asks for work again/);
  await act(async () => [...document.querySelectorAll('[aria-label="Remove old-laptop?"] button')].find(button => button.textContent === "Remove").click());
  await eventually(() => assert.match(document.querySelector(".page-sub").textContent, /1 of 1 online/));
  assert.deepEqual(removed, ["old-laptop"]);
});

test("a hung runner poll expires last-known capacity and polling recovers", { timeout: 30000 }, async context => {
  const dom = new JSDOM('<div id="root"></div>', { url: "http://localhost/#/runners" });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "localStorage", "Event", "MouseEvent", "HTMLElement", "getComputedStyle", "fetch", "IS_REACT_ACT_ENVIRONMENT"]) {
    previous.set(name, Object.getOwnPropertyDescriptor(globalThis, name));
    if (name in dom.window) Object.defineProperty(globalThis, name, { configurable: true, writable: true, value: dom.window[name] });
  }
  const realNow = Date.now;
  let now = Date.parse("2026-12-27T12:00:00Z");
  Date.now = () => now;
  const timers = new Map();
  let timerID = 0;
  dom.window.setTimeout = (callback, delay) => {
    timers.set(++timerID, { callback, due: now + delay });
    return timerID;
  };
  dom.window.clearTimeout = id => timers.delete(id);
  async function advance(ms) {
    now += ms;
    await act(async () => {
      for (const [id, timer] of [...timers]) {
        if (timer.due <= now && timers.delete(id)) timer.callback();
      }
    });
  }

  let pollCount = 0;
  let finishHung;
  let hungSignal;
  const snapshot = name => ({ runners: [{ name, kind: "local", slots: 2, last_contact: new Date(now).toISOString(),
    jobs: [{ run_id: "r_1", ticket_id: "t_1", title: "Last recorded job", started_at: new Date(now - 1_000).toISOString() }] }], queue: { waiting: 0 } });
  const setup = { ready: true, checks: [{ name: "Runner", required: true, ok: true, detail: "Connected" }], projects: [] };
  const reply = body => ({ ok: true, status: 200, json: async () => body });
  globalThis.fetch = async (url, options = {}) => {
    if (url === "/api/v1/auth/status") return reply({ authenticated: true, methods: [], token_signin_enabled: true });
    if (url === "/api/v1/me") return reply({ auth_method: "token", role: "admin", token_name: "synthetic" });
    if (url === "/api/v1/setup") return reply(setup);
    if (url === "/api/v1/runners") {
      pollCount += 1;
      if (pollCount === 2) {
        hungSignal = options.signal;
        return new Promise(resolve => { finishHung = () => resolve(reply(snapshot("late-old"))); });
      }
      return reply(snapshot(pollCount === 1 ? "initial" : "recovered"));
    }
    return { ok: false, status: 404, json: async () => ({ error: `unexpected ${url}` }) };
  };
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom" });
  let root;
  context.after(async () => {
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    await act(async () => root?.unmount());
    await server.close();
    Date.now = realNow;
    dom.window.close();
    for (const [name, descriptor] of previous) {
      if (descriptor) Object.defineProperty(globalThis, name, descriptor);
      else delete globalThis[name];
    }
  });

  globalThis.IS_REACT_ACT_ENVIRONMENT = false;
  root = (await server.ssrLoadModule("/src/main.jsx")).appRoot;
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const capacity = () => document.querySelector('[aria-label="Runner capacity"]')?.textContent || "";
  await eventually(() => assert.match(capacity(), /1 slot available/));
  await advance(2_000);
  assert.equal(pollCount, 2, "second poll is deliberately hung");
  await advance(120_000);
  await eventually(() => assert.match(capacity(), /Runner capacity unavailable/));
  assert.equal(hungSignal?.aborted, true, "hung fetch is aborted");
  assert.match(document.body.textContent, /Last-known assignments/);
  assert.equal(document.querySelector('a[href="#/jobs/t_1"]')?.textContent, "Last recorded job");
  assert.doesNotMatch(document.body.textContent, /1 slot available/);

  // The real Settings route uses the same unavailable snapshot.
  await act(async () => { window.location.hash = "#/settings/overview"; window.dispatchEvent(new dom.window.HashChangeEvent("hashchange")); });
  await eventually(() => assert.match(capacity(), /Runner capacity unavailable/));
  await advance(2_000);
  await eventually(() => assert.match(capacity(), /1 slot available/));
  assert.equal(pollCount, 3);
  await act(async () => { finishHung(); });
  await act(async () => { window.location.hash = "#/runners"; window.dispatchEvent(new dom.window.HashChangeEvent("hashchange")); });
  await eventually(() => assert.match(document.body.textContent, /recovered/));
  assert.doesNotMatch(document.body.textContent, /late-old/);
});

test("Runners empty state shows role-aware Tokens CTA and copyable runner.yaml and start command", { timeout: 30000 }, async context => {
  const dom = new JSDOM('<div id="root"></div>', { url: "https://machinist.example/#/runners" });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "localStorage", "Event", "MouseEvent", "HTMLElement", "getComputedStyle", "IS_REACT_ACT_ENVIRONMENT"]) {
    previous.set(name, Object.getOwnPropertyDescriptor(globalThis, name));
    if (name in dom.window) Object.defineProperty(globalThis, name, { configurable: true, writable: true, value: dom.window[name] });
  }
  const copied = [];
  Object.defineProperty(dom.window.navigator, "clipboard", {
    configurable: true,
    value: { writeText: async value => { copied.push(value); } },
  });
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;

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

  const { RunnersPage } = await server.ssrLoadModule("/src/runners.jsx");
  await act(async () => root.render(React.createElement(RunnersPage, { runners: [], queue: { waiting: 0 }, loaded: true, role: "admin" })));

  const panel = document.querySelector("section.panel.runners-empty");
  assert.ok(panel, "expected structured runners-empty panel");
  assert.ok(panel.querySelector('a[href="#/settings/tokens"]'), "admin sees Tokens CTA");
  assert.match(panel.textContent, /control_plane: https:\/\/machinist\.example/);
  assert.match(panel.textContent, /machinist runner start/);

  const copyYamlBtn = panel.querySelector('button[aria-label="Copy runner.yaml"]');
  const copyStartBtn = panel.querySelector('button[aria-label="Copy start command"]');
  assert.ok(copyYamlBtn);
  assert.ok(copyStartBtn);
  await act(async () => copyYamlBtn.click());
  await act(async () => copyStartBtn.click());
  assert.equal(copied.length, 2);
  assert.match(copied[0], /control_plane: https:\/\/machinist\.example/);
  assert.equal(copied[1], "machinist runner start");
  assert.match(copyYamlBtn.textContent, /Copied/);
  assert.match(copyStartBtn.textContent, /Copied/);

  // Non-admin roles (member, viewer) must not see dead-end #/settings/tokens link.
  for (const role of ["member", "viewer"]) {
    await act(async () => root.render(React.createElement(RunnersPage, { runners: [], queue: { waiting: 0 }, loaded: true, role })));
    const nonAdminPanel = document.querySelector("section.panel.runners-empty");
    assert.ok(nonAdminPanel);
    assert.equal(nonAdminPanel.querySelector('a[href="#/settings/tokens"]'), null, `${role} must not see admin-only Tokens link`);
    assert.match(nonAdminPanel.textContent, /Ask an admin/);
  }
});

async function eventually(check, attempts = 60) {
  for (let i = 0; i < attempts; i++) {
    try { check(); return; } catch (error) { if (i === attempts - 1) throw error; }
    await act(() => new Promise(resolve => setTimeout(resolve, 20)));
  }
}
