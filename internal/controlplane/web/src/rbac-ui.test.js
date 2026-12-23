import assert from "node:assert/strict";
import test from "node:test";
import { act } from "react";
import { JSDOM } from "jsdom";
import { createServer } from "vite";

async function eventually(check, attempts = 60) {
  for (let i = 0; i < attempts; i++) {
    try { check(); return; } catch (error) { if (i === attempts - 1) throw error; }
    await act(() => new Promise(resolve => setTimeout(resolve, 20)));
  }
}

async function mountApp(context, { url, fetchImpl }) {
  const dom = new JSDOM('<div id="root"></div>', { url });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "localStorage", "Event", "MouseEvent", "HTMLElement", "getComputedStyle", "fetch", "IS_REACT_ACT_ENVIRONMENT"]) {
    previous.set(name, Object.getOwnPropertyDescriptor(globalThis, name));
    if (name in dom.window) Object.defineProperty(globalThis, name, { configurable: true, writable: true, value: dom.window[name] });
  }
  globalThis.fetch = fetchImpl;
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
}

const reply = (status, body) => ({ ok: status < 400, status, json: async () => body });

test("Viewer UI hides write/admin controls, skips /api/v1/setup, and opens My Account in Settings", { timeout: 30000 }, async context => {
  let fetchedSetup = false;
  await mountApp(context, {
    url: "http://localhost/#/new",
    fetchImpl: async url => {
      if (url === "/api/v1/auth/status") return reply(200, { authenticated: true, methods: ["github"], token_signin_enabled: false });
      if (url === "/api/v1/me") return reply(200, { auth_method: "github", role: "viewer", version: "v1.0.0", user: { id: "usr_1", github_login: "obs", name: "Observer", email: "obs@example.com", avatar_url: "" } });
      if (url === "/api/v1/setup") { fetchedSetup = true; return reply(403, { error: "forbidden" }); }
      if (url === "/api/v1/runners") return reply(200, { runners: [{ name: "old-runner", kind: "local", last_contact: "2026-01-01T00:00:00Z", jobs: [] }], queue: { waiting: 0 } });
      if (url.startsWith("/api/v1/tickets")) return reply(200, { tickets: [], total: 0, limit: 50, offset: 0, has_more: false, done_total: 0, done_limit: 20 });
      if (url === "/api/v1/me/sessions") return reply(200, { sessions: [{ id: "ses_1", auth_method: "github", user_agent: "Chrome", ip_address: "127.0.0.1", created_at: "2026-11-26T12:00:00Z", last_seen_at: "2026-11-26T12:00:00Z", current: true }] });
      if (url === "/api/v1/factory") return reply(200, {
        layout: "consolidated",
        schema_version: "1",
        name: "acme",
        description: "Acme engineering factory",
        default_pipeline: "default",
        edit_locations: { pipelines: "factory/factory.yaml", agents: "factory/agents/", scripts: "factory/scripts/", automations: "factory/automations/", default_pipeline: "config.yaml" },
        pipelines: [{ name: "default", description: "Default.", source: "factory/factory.yaml", steps: [{ name: "work", run: "echo ok", agents: [] }] }],
        agents: [],
        automations: [],
      });
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  // Viewer visiting #/new is redirected to #/jobs and sees no "New job" button.
  await eventually(() => assert.equal(window.location.hash, "#/jobs"));
  await eventually(() => assert.equal(document.querySelector("h1")?.textContent, "Jobs"));
  assert.equal(fetchedSetup, false, "viewer must not call /api/v1/setup");
  assert.equal(document.querySelector('a[href="#/new"]'), null, "viewer must not see New job or Start one link");
  assert.match(document.querySelector(".sidebar-user")?.textContent || "", /@obs/);

  // Viewer visiting #/runners sees no Remove button on offline runner.
  await act(async () => {
    window.location.hash = "#/runners";
    window.dispatchEvent(new window.HashChangeEvent("hashchange"));
  });
  await eventually(() => assert.equal(document.querySelector("h1")?.textContent, "Runners"));
  assert.equal(document.querySelector('button[aria-label="Remove old-runner"]'), null, "viewer must not see Remove runner");

  // Viewer visiting #/settings lands on My Account and sees Factory, My Account and Runners.
  await act(async () => {
    window.location.hash = "#/settings";
    window.dispatchEvent(new window.HashChangeEvent("hashchange"));
  });
  await eventually(() => assert.equal(document.querySelector("h1")?.textContent, "My Account"));
  assert.deepEqual([...document.querySelectorAll(".settings-nav a")].map(a => a.getAttribute("href")), ["#/settings/factory", "#/settings/account", "#/runners"]);
  await eventually(() => assert.match(document.querySelector(".session-list")?.textContent || "", /Chrome/));

  // Viewer visiting legacy #/settings/pipelines redirects to read-only Factory without calling /api/v1/setup or showing create-automation CTA.
  await act(async () => {
    window.location.hash = "#/settings/pipelines";
    window.dispatchEvent(new window.HashChangeEvent("hashchange"));
  });
  await eventually(() => assert.equal(window.location.hash, "#/settings/factory"));
  await eventually(() => assert.equal(document.querySelector("h1")?.textContent, "Factory"));
  await eventually(() => assert.match(document.querySelector(".settings-facts")?.textContent || "", /acme/));
  assert.equal(fetchedSetup, false, "viewer must not call /api/v1/setup on Factory");
  assert.equal(document.querySelector(".settings-body form, .settings-body input, .settings-body textarea"), null);
  assert.doesNotMatch(document.querySelector('[aria-labelledby="automations-title"]')?.textContent || "", /create one/);
});

test("Admin Settings -> Team lists members, guards sole admin, and creates one-time fragment invite", { timeout: 30000 }, async context => {
  const members = [
    { id: "usr_1", role: "admin", github_login: "boss", name: "Boss", email: "boss@team.example", avatar_url: "", disabled_at: null, last_seen_at: "2026-11-26T12:00:00Z", created_at: "2026-11-01T00:00:00Z" },
    { id: "usr_2", role: "member", github_login: "dev", name: "Dev", email: "dev@team.example", avatar_url: "", disabled_at: null, last_seen_at: "2026-11-26T11:00:00Z", created_at: "2026-11-02T00:00:00Z" },
  ];
  let invites = [];

  await mountApp(context, {
    url: "http://localhost/#/settings/team",
    fetchImpl: async (url, options = {}) => {
      if (url === "/api/v1/auth/status") return reply(200, { authenticated: true, methods: ["github"], token_signin_enabled: false });
      if (url === "/api/v1/me") return reply(200, { auth_method: "github", role: "admin", version: "v1.0.0", user: { id: "usr_1", github_login: "boss", name: "Boss", email: "boss@team.example", avatar_url: "" } });
      if (url === "/api/v1/setup") return reply(200, { ready: true, checks: [], projects: [] });
      if (url === "/api/v1/runners") return reply(200, { runners: [], queue: { waiting: 0 } });
      if (url === "/api/v1/team/members") return reply(200, { members });
      if (url === "/api/v1/team/invites" && (!options.method || options.method === "GET")) return reply(200, { invites });
      if (url === "/api/v1/team/invites" && options.method === "POST") {
        const body = JSON.parse(options.body);
        const inv = { id: "inv_1", role: body.role, github_login: body.github_login, created_by: "usr_1", expires_at: "2026-12-03T00:00:00Z", created_at: "2026-11-26T12:00:00Z" };
        invites = [inv];
        return reply(201, { invite: inv, invite_url: "https://machinist.example.com/#/invite#minv_onetime" });
      }
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  await eventually(() => assert.equal(document.querySelector("h1")?.textContent, "Team"));
  await eventually(() => assert.ok(document.querySelector('tr[data-member="boss"]')));
  // Sole admin role dropdown and Disable button are disabled.
  assert.equal(document.querySelector('select[aria-label="Role for boss"]').disabled, true);
  assert.equal(document.querySelector('select[aria-label="Role for dev"]').disabled, false);

  // Create invite and check one-time fragment banner.
  const input = document.querySelector("#invite-target-value");
  const setter = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(input), "value").set;
  await act(async () => {
    setter.call(input, "newdev");
    input.dispatchEvent(new window.Event("input", { bubbles: true }));
  });
  await act(async () => {
    document.querySelector(".team-invite-form button[type='submit']").click();
  });
  await eventually(() => assert.match(document.querySelector(".team-invite-url")?.textContent || "", /#\/invite#minv_onetime/));
  await eventually(() => assert.ok(document.querySelector('tr[data-invite="inv_1"]')));
});

test("Member UI passes role through App to Day-1 empty states on Dashboard, Jobs, Runners, and New Job", { timeout: 30000 }, async context => {
  await mountApp(context, {
    url: "http://localhost/#/dashboard",
    fetchImpl: async url => {
      if (url === "/api/v1/auth/status") return reply(200, { authenticated: true, methods: ["github"], token_signin_enabled: false });
      if (url === "/api/v1/me") return reply(200, { auth_method: "github", role: "member", version: "v1.0.0", user: { id: "usr_2", github_login: "dev", name: "Dev", email: "dev@example.com", avatar_url: "" } });
      if (url === "/api/v1/runners") return reply(200, { runners: [], queue: { waiting: 0 } });
      if (url.startsWith("/api/v1/stats")) return reply(200, { days: 14, repositories: [], jobs: { total: 0 }, runs: { total: 0 }, prs: { opened: 0, merged: 0 }, daily: [], presets: [], repos: [], sources: [], models: [], model_steps: [] });
      if (url.startsWith("/api/v1/tickets")) return reply(200, { tickets: [], total: 0, limit: 50, offset: 0, has_more: false, done_total: 0, done_limit: 20 });
      if (url === "/api/v1/pipelines") return reply(200, { default: "coding", pipelines: [{ name: "coding", description: "Code.", steps: [] }] });
      if (url === "/api/v1/factory") return reply(200, {
        layout: "directory",
        default_pipeline: "coding",
        edit_locations: { pipelines: "factory/pipelines/", agents: "factory/agents/", scripts: "factory/scripts/", automations: "factory/automations/", default_pipeline: "config.yaml" },
        pipelines: [{ name: "coding", description: "Code.", source: "factory/pipelines/coding.yaml", steps: [{ name: "work", run: "true", agents: [] }] }],
        agents: [],
        automations: [],
      });
      if (url === "/api/v1/repositories") return reply(200, { repositories: [] });
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  // Dashboard empty state lets member start a job.
  await eventually(() => assert.ok(document.querySelector(".dashboard-empty")));
  assert.ok(document.querySelector('.dashboard-empty a[href="#/new"]'), "member sees New job CTA on empty Dashboard");

  // Runners empty state hides admin-only Tokens link from member.
  await act(async () => {
    window.location.hash = "#/runners";
    window.dispatchEvent(new window.HashChangeEvent("hashchange"));
  });
  await eventually(() => assert.ok(document.querySelector(".runners-empty")));
  assert.equal(document.querySelector('a[href="#/settings/tokens"]'), null, "member must not see admin-only Tokens link on Runners");
  assert.match(document.querySelector(".runners-empty").textContent, /Ask an admin/);

  // New Job with 0 repos hides admin-only Projects link from member.
  await act(async () => {
    window.location.hash = "#/new";
    window.dispatchEvent(new window.HashChangeEvent("hashchange"));
  });
  await eventually(() => assert.ok(document.querySelector(".new-job-empty")));
  assert.equal(document.querySelector("form.new-job"), null);
  assert.equal(document.querySelector('a[href="#/settings/projects"]'), null, "member must not see admin-only Projects link on New Job");
  assert.match(document.querySelector(".new-job-empty").textContent, /Ask an admin/);

  // Member visiting #/settings/factory sees Factory + My Account only, no admin tabs, and can see Automations creation guidance.
  await act(async () => {
    window.location.hash = "#/settings/factory";
    window.dispatchEvent(new window.HashChangeEvent("hashchange"));
  });
  await eventually(() => assert.equal(document.querySelector("h1")?.textContent, "Factory"));
  assert.deepEqual([...document.querySelectorAll(".settings-nav a")].map(a => a.getAttribute("href")), ["#/settings/factory", "#/settings/account", "#/runners"]);
  await eventually(() => assert.match(document.querySelector(".settings-facts")?.textContent || "", /factory\/pipelines\//));
  assert.match(document.querySelector('[aria-labelledby="automations-title"]')?.textContent || "", /create one/);
});
