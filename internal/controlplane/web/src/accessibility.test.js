import assert from "node:assert/strict";
import test from "node:test";
import React, { act } from "react";
import { JSDOM } from "jsdom";
import { createServer } from "vite";

async function eventually(check, attempts = 60) {
  for (let i = 0; i < attempts; i++) {
    try { check(); return; } catch (error) { if (i === attempts - 1) throw error; }
    await act(() => new Promise(resolve => setTimeout(resolve, 20)));
  }
}

const reply = (status, body) => ({ ok: status < 400, status, json: async () => body });

async function setupDOM(context, { url = "http://localhost/#/", fetchImpl = async () => reply(200, {}) } = {}) {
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
  return {
    dom,
    server,
    async render(element) {
      globalThis.IS_REACT_ACT_ENVIRONMENT = true;
      const { createRoot } = await import("react-dom/client");
      root = createRoot(document.getElementById("root"));
      await act(async () => { root.render(element); });
      return root;
    },
  };
}

function setValue(element, value) {
  const proto = Object.getPrototypeOf(element);
  const setter = Object.getOwnPropertyDescriptor(proto, "value").set;
  setter.call(element, value);
  element.dispatchEvent(new window.Event("input", { bubbles: true }));
}

test("Button defaults to type=button and preserves explicit type=submit and asChild", { timeout: 30000 }, async context => {
  const env = await setupDOM(context);
  const { Button } = await env.server.ssrLoadModule("/src/components/ui/button.jsx");
  await env.render(React.createElement("div", null,
    React.createElement(Button, { id: "default-btn" }, "Default"),
    React.createElement(Button, { id: "submit-btn", type: "submit" }, "Submit"),
    React.createElement(Button, { asChild: true }, React.createElement("a", { id: "link-btn", href: "#/jobs" }, "Jobs")),
  ));

  assert.equal(document.getElementById("default-btn").getAttribute("type"), "button");
  assert.equal(document.getElementById("submit-btn").getAttribute("type"), "submit");
  assert.equal(document.getElementById("link-btn").getAttribute("type"), null);
});

test("Dashboard tablist supports roving tabIndex and Arrow/Home/End keyboard navigation", { timeout: 30000 }, async context => {
  const stats = {
    days: 30,
    repositories: ["owner/repo"],
    totals: { jobs: 2, done: 2, active: 0, prs_opened: 1, prs_merged: 1, auto_merged: 1, runs: 2, succeeded: 2, failed: 0, cancelled: 0, cost_usd: 1.2, input_tokens: 1000, output_tokens: 500, runs_with_cost: 2 },
    daily: [{ day: "2026-12-09", jobs: 2, prs_opened: 1, prs_merged: 1, cost_usd: 1.2, runs: 2, succeeded: 2, failed: 0, cancelled: 0 }],
    models: [],
    steps: [],
    months: [],
    touch: { one_shot: 1, multi_run: 0, human_touched: 0, total: 1 },
  };
  const env = await setupDOM(context, {
    url: "http://localhost/#/dashboard",
    fetchImpl: async url => {
      if (url.startsWith("/api/v1/stats")) return reply(200, stats);
      throw new Error(`unexpected ${url}`);
    },
  });
  const { DashboardPage } = await env.server.ssrLoadModule("/src/dashboard-page.jsx");
  await env.render(React.createElement(DashboardPage, { canRun: true, onSignedOut: () => {} }));

  await eventually(() => {
    assert.ok(document.querySelector('[role="tablist"]'));
    assert.ok(document.querySelector('[role="tabpanel"]'));
  });

  const [overviewTab, modelsTab, spendingTab] = Array.from(document.querySelectorAll('[role="tab"]'));
  assert.equal(overviewTab.tabIndex, 0);
  assert.equal(modelsTab.tabIndex, -1);
  assert.equal(spendingTab.tabIndex, -1);

  overviewTab.focus();
  await act(async () => {
    overviewTab.dispatchEvent(new window.KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }));
  });
  assert.equal(modelsTab.getAttribute("aria-selected"), "true");
  assert.equal(modelsTab.tabIndex, 0);
  assert.equal(overviewTab.tabIndex, -1);
  assert.equal(document.activeElement, modelsTab);

  await act(async () => {
    modelsTab.dispatchEvent(new window.KeyboardEvent("keydown", { key: "End", bubbles: true }));
  });
  assert.equal(spendingTab.getAttribute("aria-selected"), "true");
  assert.equal(document.activeElement, spendingTab);

  await act(async () => {
    spendingTab.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Home", bubbles: true }));
  });
  assert.equal(overviewTab.getAttribute("aria-selected"), "true");
  assert.equal(document.activeElement, overviewTab);
});

test("AccountPage and TeamPage expose row-specific aria-labels and dismissible invite banner", { timeout: 30000 }, async context => {
  const env = await setupDOM(context, {
    url: "http://localhost/#/settings/team",
    fetchImpl: async (url, options = {}) => {
      if (url === "/api/v1/me/sessions") {
        return reply(200, { sessions: [{ id: "sess_1", user_agent: "Firefox on macOS", current: true, last_seen_at: "2026-12-10T09:00:00Z", created_at: "2026-12-09T09:00:00Z" }] });
      }
      if (url === "/api/v1/team/members") {
        return reply(200, {
          members: [
            { id: "usr_1", github_login: "alice", role: "admin", disabled_at: null, last_seen_at: "2026-12-10T09:00:00Z" },
            { id: "usr_2", github_login: "bob", role: "member", disabled_at: "2026-12-09T09:00:00Z", last_seen_at: null },
          ],
        });
      }
      if (url === "/api/v1/team/invites" && (!options.method || options.method === "GET")) {
        return reply(200, {
          invites: [
            { id: "inv_1", github_login: "carol", role: "member", expires_at: "2026-12-17T09:00:00Z" },
          ],
        });
      }
      if (url === "/api/v1/team/invites" && options.method === "POST") {
        return reply(200, {
          invite_url: "https://machinist.example.com/#/invite#minv_abc",
          invite: { id: "inv_2", github_login: "dave", role: "member", expires_at: "2026-12-17T09:00:00Z" },
        });
      }
      throw new Error(`unexpected ${url}`);
    },
  });
  const { clearSettingsCache } = await env.server.ssrLoadModule("/src/settings.js");
  clearSettingsCache();
  const { AccountPage, TeamPage } = await env.server.ssrLoadModule("/src/team-pages.jsx");

  const root = await env.render(React.createElement(AccountPage, {
    me: { user: { name: "Alice", github_login: "alice", role: "admin" }, role: "admin", auth_method: "github" },
    onSignedOut: () => {},
  }));
  await eventually(() => {
    const revokeSession = document.querySelector('button[aria-label="Revoke session Firefox on macOS"]');
    assert.ok(revokeSession, "expected row-specific session revoke aria-label");
  });

  await act(async () => {
    root.render(React.createElement(TeamPage, { onSignedOut: () => {} }));
  });
  await eventually(() => {
    assert.ok(document.querySelector('button[aria-label="Disable alice"]'));
    assert.ok(document.querySelector('button[aria-label="Re-enable bob"]'));
    assert.ok(document.querySelector('button[aria-label="Regenerate invite link for github:carol"]'));
    assert.ok(document.querySelector('button[aria-label="Revoke invite for github:carol"]'));
  });

  // Create invite and dismiss the one-time link banner.
  const targetInput = document.getElementById("invite-target-value");
  await act(async () => { setValue(targetInput, "dave"); });
  await act(async () => {
    document.querySelector(".team-invite-form").dispatchEvent(new window.Event("submit", { bubbles: true, cancelable: true }));
  });
  await eventually(() => {
    assert.ok(document.querySelector(".team-invite-banner"));
  });
  const dismiss = document.querySelector('button[aria-label="Dismiss invite link"]');
  assert.ok(dismiss);
  await act(async () => { dismiss.click(); });
  assert.equal(document.querySelector(".team-invite-banner"), null);
});

test("TokensPage wires #token-name validation aria attributes and StepInspector closes on Escape", { timeout: 30000 }, async context => {
  const env = await setupDOM(context, {
    url: "http://localhost/#/settings/tokens",
    fetchImpl: async url => {
      if (url === "/api/v1/tokens") return reply(200, { tokens: [] });
      if (url === "/api/v1/factory") {
        return reply(200, {
          layout: "consolidated",
          schema_version: "1",
          default_pipeline: "ship",
          edit_locations: { pipelines: "factory/factory.yaml", agents: "factory/agents/", scripts: "factory/scripts/", automations: "factory/automations/", default_pipeline: "config.yaml" },
          pipelines: [{ name: "ship", description: "Ship pipeline", source: "factory/factory.yaml", steps: [{ name: "code", run: "echo hi", scripts: [{ path: "scripts/code.sh", content: "echo hi\n" }], agents: [] }] }],
          agents: [],
          automations: [],
        });
      }
      throw new Error(`unexpected ${url}`);
    },
  });
  const { clearSettingsCache } = await env.server.ssrLoadModule("/src/settings.js");
  clearSettingsCache();
  const { TokensPage, PipelinesPage } = await env.server.ssrLoadModule("/src/settings-pages.jsx");

  const root = await env.render(React.createElement(TokensPage, { onSignedOut: () => {} }));
  await eventually(() => {
    assert.ok(Array.from(document.querySelectorAll("button")).find(b => b.textContent.includes("New token")));
  });
  const newTokenBtn = Array.from(document.querySelectorAll("button")).find(b => b.textContent.includes("New token"));
  await act(async () => { newTokenBtn.click(); });

  const input = document.getElementById("token-name");
  await act(async () => { setValue(input, "bad/name"); });
  assert.equal(input.getAttribute("aria-invalid"), "true");
  assert.equal(input.getAttribute("aria-describedby"), "token-name-error");
  const errEl = document.getElementById("token-name-error");
  assert.ok(errEl);
  assert.equal(errEl.getAttribute("role"), "alert");

  await act(async () => { root.render(React.createElement(PipelinesPage, { onSignedOut: () => {} })); });
  await eventually(() => {
    assert.ok(document.querySelector(".preset-pipeline-node"));
  });
  await act(async () => { document.querySelector(".preset-pipeline-node").click(); });
  assert.ok(document.querySelector(".step-inspector"));

  await act(async () => {
    window.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
  });
  assert.equal(document.querySelector(".step-inspector"), null);
});

test("AutomationEditorDialog traps Tab focus and restores focus to trigger on close", { timeout: 30000 }, async context => {
  const env = await setupDOM(context, {
    url: "http://localhost/#/automations",
    fetchImpl: async url => {
      if (url === "/api/v1/automations") return reply(200, { automations: [] });
      if (url === "/api/v1/runners") return reply(200, { runners: [] });
      if (url === "/api/v1/pipelines") return reply(200, { default: "ship", pipelines: [{ name: "ship", steps: [{ name: "code", agents: [] }] }] });
      if (url === "/api/v1/repositories") return reply(200, { repositories: ["owner/repo"] });
      throw new Error(`unexpected ${url}`);
    },
  });
  const { AutomationsPage } = await env.server.ssrLoadModule("/src/automations-view.jsx");
  await env.render(React.createElement(AutomationsPage, { canRun: true, canManage: true, onSignedOut: () => {} }));

  let trigger;
  await eventually(() => {
    trigger = Array.from(document.querySelectorAll("button")).find(b => b.textContent.includes("New automation"));
    assert.ok(trigger);
  });

  trigger.focus();
  await act(async () => { trigger.click(); });
  await eventually(() => {
    assert.ok(document.querySelector('[role="dialog"]'));
  });

  const dialog = document.querySelector('[role="dialog"]');
  const focusable = Array.from(dialog.querySelectorAll('a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'));
  assert.ok(focusable.length >= 2);
  const first = focusable[0];
  const last = focusable[focusable.length - 1];

  last.focus();
  await act(async () => {
    window.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Tab", bubbles: true }));
  });
  assert.equal(document.activeElement, first, "Tab on last element should wrap to first");

  first.focus();
  await act(async () => {
    window.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Tab", shiftKey: true, bubbles: true }));
  });
  assert.equal(document.activeElement, last, "Shift+Tab on first element should wrap to last");

  await act(async () => {
    window.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
  });
  assert.equal(document.querySelector('[role="dialog"]'), null);
  assert.equal(document.activeElement, trigger, "closing modal should restore focus to opening trigger");
});
