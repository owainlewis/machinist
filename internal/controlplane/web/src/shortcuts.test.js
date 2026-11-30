import assert from "node:assert/strict";
import test from "node:test";
import { act } from "react";
import { JSDOM } from "jsdom";
import { createServer } from "vite";
import { hasOpenDialog, isEditableTarget, isNewJobShortcut } from "./shortcuts.js";

test("isNewJobShortcut matches bare n outside form fields, contentEditable, and dialogs", () => {
  const dom = new JSDOM(`
    <main>
      <button id="btn">Click</button>
      <input id="inp" type="text" />
      <textarea id="ta"></textarea>
      <select id="sel"><option>a</option></select>
      <div id="ce" contenteditable="true"><span id="ce-child">hi</span><span id="ce-false" contenteditable="false">no</span></div>
      <div id="ce-empty" contenteditable="">empty</div>
    </main>
  `);
  const { document, KeyboardEvent } = dom.window;

  const keyEvent = (init = {}) => new KeyboardEvent("keydown", { key: "n", bubbles: true, cancelable: true, ...init });
  const dispatchOn = (el, init = {}) => {
    let seen = null;
    el.addEventListener("keydown", event => { seen = isNewJobShortcut(event, document); }, { once: true });
    el.dispatchEvent(keyEvent(init));
    return seen;
  };

  assert.equal(dispatchOn(document.body), true);
  assert.equal(dispatchOn(document.getElementById("btn")), true);

  // Modifiers and non-n keys must not trigger.
  assert.equal(dispatchOn(document.body, { ctrlKey: true }), false);
  assert.equal(dispatchOn(document.body, { metaKey: true }), false);
  assert.equal(dispatchOn(document.body, { altKey: true }), false);
  assert.equal(dispatchOn(document.body, { shiftKey: true }), false);
  assert.equal(dispatchOn(document.body, { key: "N" }), false);
  assert.equal(dispatchOn(document.body, { key: "j" }), false);
  assert.equal(dispatchOn(document.body, { repeat: true }), false);
  assert.equal(dispatchOn(document.body, { isComposing: true }), false);

  // Already-prevented events must not trigger.
  const prevented = keyEvent();
  prevented.preventDefault();
  assert.equal(isNewJobShortcut(prevented, document), false);

  // Form fields and contentEditable must be ignored (both as target and as activeElement).
  for (const id of ["inp", "ta", "sel", "ce", "ce-child", "ce-empty"]) {
    const el = document.getElementById(id);
    assert.equal(isEditableTarget(el), true, `${id} should be editable`);
    assert.equal(dispatchOn(el), false, `n inside ${id} must be ignored`);
  }
  assert.equal(isEditableTarget(document.getElementById("ce-false")), false);
  assert.equal(dispatchOn(document.getElementById("ce-false")), true);

  // Active element focus guard even if event is dispatched on body/window.
  document.getElementById("inp").focus();
  assert.equal(dispatchOn(document.body), false, "focused input blocks window-level n");
  document.getElementById("inp").blur();
  assert.equal(dispatchOn(document.body), true);

  // Open dialogs/modals block the shortcut; closed or hidden dialogs do not.
  assert.equal(hasOpenDialog(document), false);
  const closedDialog = document.createElement("dialog");
  document.body.appendChild(closedDialog);
  assert.equal(hasOpenDialog(document), false);
  assert.equal(dispatchOn(document.body), true);

  closedDialog.setAttribute("open", "");
  assert.equal(hasOpenDialog(document), true);
  assert.equal(dispatchOn(document.body), false);
  closedDialog.remove();

  const modal = document.createElement("div");
  modal.setAttribute("role", "dialog");
  modal.setAttribute("aria-modal", "true");
  document.body.appendChild(modal);
  assert.equal(hasOpenDialog(document), true);
  assert.equal(dispatchOn(document.body), false);

  modal.setAttribute("hidden", "");
  assert.equal(hasOpenDialog(document), false);
  assert.equal(dispatchOn(document.body), true);

  dom.window.close();
});

async function eventually(check, attempts = 60) {
  for (let i = 0; i < attempts; i++) {
    try { check(); return; } catch (error) { if (i === attempts - 1) throw error; }
    await act(() => new Promise(resolve => setTimeout(resolve, 20)));
  }
}

async function mountApp(context, { url, fetchImpl }) {
  const dom = new JSDOM('<div id="root"></div>', { url });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "localStorage", "Event", "MouseEvent", "KeyboardEvent", "HTMLElement", "getComputedStyle", "fetch", "IS_REACT_ACT_ENVIRONMENT"]) {
    previous.set(name, Object.getOwnPropertyDescriptor(globalThis, name));
    if (name in dom.window) Object.defineProperty(globalThis, name, { configurable: true, writable: true, value: dom.window[name] });
  }
  globalThis.fetch = fetchImpl;
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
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
  return dom;
}

const reply = (status, body) => ({ ok: status < 400, status, json: async () => body });

test("global n shortcut navigates to #/new outside inputs/modals and ignores inputs, modifiers, modals, and viewers", { timeout: 30000 }, async context => {
  const now = new Date().toISOString();
  const dom = await mountApp(context, {
    url: "http://localhost/#/jobs",
    fetchImpl: async url => {
      if (url === "/api/v1/auth/status") return reply(200, { authenticated: true, methods: [], token_signin_enabled: true });
      if (url === "/api/v1/me") return reply(200, { auth_method: "token", role: "admin", version: "v1.0.0", token_name: "alice" });
      if (url === "/api/v1/setup") return reply(200, { ready: true, checks: [], projects: [] });
      if (url === "/api/v1/runners") return reply(200, { runners: [], queue: { waiting: 0 } });
      if (url === "/api/v1/tickets" || url.startsWith("/api/v1/tickets?")) return reply(200, { tickets: [], total: 0, limit: 50, offset: 0, has_more: false, done_total: 0, done_limit: 20 });
      if (url === "/api/v1/repositories") return reply(200, { repositories: ["owner/repo"], name: "alice" });
      if (url === "/api/v1/pipelines") return reply(200, { default: "coding", pipelines: [{ name: "coding", description: "Implement.", steps: [{ name: "checkout", agents: [] }] }] });
      if (url === "/api/v1/agents") return reply(200, { agents: [] });
      if (url === "/api/v1/automations") return reply(200, { automations: [] });
      if (url === "/api/v1/tickets/t_1") return reply(200, { ticket: { id: "t_1", title: "Sample", state: "done", repo: "owner/repo", agent: "coding", created_by: "alice", created_at: now, updated_at: now }, entries: [], runs: [] });
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  await eventually(() => assert.equal(document.querySelector("h1")?.textContent, "Jobs"));

  // Pressing n with modifiers does NOT navigate.
  for (const mod of [{ ctrlKey: true }, { metaKey: true }, { altKey: true }]) {
    await act(async () => {
      window.dispatchEvent(new dom.window.KeyboardEvent("keydown", { key: "n", bubbles: true, cancelable: true, ...mod }));
    });
    assert.equal(window.location.hash, "#/jobs");
  }

  // Pressing n inside an <input> (search filter on Jobs page) does NOT navigate.
  const searchInput = document.querySelector("input");
  if (searchInput) {
    searchInput.focus();
    await act(async () => {
      searchInput.dispatchEvent(new dom.window.KeyboardEvent("keydown", { key: "n", bubbles: true, cancelable: true }));
    });
    assert.equal(window.location.hash, "#/jobs");
    searchInput.blur();
  }

  // Pressing n inside a <textarea> does NOT navigate.
  const ta = document.createElement("textarea");
  document.body.appendChild(ta);
  ta.focus();
  await act(async () => {
    ta.dispatchEvent(new dom.window.KeyboardEvent("keydown", { key: "n", bubbles: true, cancelable: true }));
  });
  assert.equal(window.location.hash, "#/jobs");
  ta.remove();

  // Pressing n while a modal/dialog is open (e.g. Automations New automation modal) does NOT navigate.
  await act(async () => { window.location.hash = "#/automations"; });
  await eventually(() => assert.equal(document.querySelector("h1")?.textContent, "Automations"));
  const newAutoBtn = [...document.querySelectorAll("button")].find(b => /New automation/.test(b.textContent));
  assert.ok(newAutoBtn);
  await act(async () => newAutoBtn.click());
  await eventually(() => assert.ok(document.querySelector('[role="dialog"]')));
  await act(async () => {
    document.body.dispatchEvent(new dom.window.KeyboardEvent("keydown", { key: "n", bubbles: true, cancelable: true }));
  });
  assert.equal(window.location.hash, "#/automations", "n must not hijack while modal dialog is open");
  await act(async () => document.querySelector('[role="dialog"] button[aria-label="Close"]').click());
  await eventually(() => assert.equal(document.querySelector('[role="dialog"]'), null));

  // Pressing bare n outside inputs/modals navigates to #/new and renders New job.
  await act(async () => {
    document.body.dispatchEvent(new dom.window.KeyboardEvent("keydown", { key: "n", bubbles: true, cancelable: true }));
  });
  await eventually(() => assert.equal(window.location.hash, "#/new"));
  await eventually(() => assert.equal(document.querySelector("h1")?.textContent, "New job"));
});

test("global n shortcut does nothing for viewer role", { timeout: 30000 }, async context => {
  const dom = await mountApp(context, {
    url: "http://localhost/#/runners",
    fetchImpl: async url => {
      if (url === "/api/v1/auth/status") return reply(200, { authenticated: true, methods: [], token_signin_enabled: true });
      if (url === "/api/v1/me") return reply(200, { auth_method: "token", role: "viewer", version: "v1.0.0", token_name: "obs" });
      if (url === "/api/v1/runners") return reply(200, { runners: [], queue: { waiting: 0 } });
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  await eventually(() => assert.equal(document.querySelector("h1")?.textContent, "Runners"));
  await act(async () => {
    document.body.dispatchEvent(new dom.window.KeyboardEvent("keydown", { key: "n", bubbles: true, cancelable: true }));
  });
  assert.equal(window.location.hash, "#/runners", "viewer pressing n must not navigate to #/new");
});

test("global n shortcut does nothing when signed out", { timeout: 30000 }, async context => {
  const dom = await mountApp(context, {
    url: "http://localhost/#/jobs",
    fetchImpl: async url => {
      if (url === "/api/v1/auth/status") return reply(200, { authenticated: false, methods: [], token_signin_enabled: true });
      return reply(401, { error: "unauthorized" });
    },
  });

  await eventually(() => assert.ok(document.querySelector("#token")));
  await act(async () => {
    document.body.dispatchEvent(new dom.window.KeyboardEvent("keydown", { key: "n", bubbles: true, cancelable: true }));
  });
  assert.equal(window.location.hash, "#/jobs", "signed-out user pressing n must not navigate to #/new");
});
