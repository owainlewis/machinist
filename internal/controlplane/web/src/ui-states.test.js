import assert from "node:assert/strict";
import test from "node:test";
import React, { act } from "react";
import { JSDOM } from "jsdom";
import { createServer } from "vite";

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

async function eventually(check, attempts = 60) {
  for (let i = 0; i < attempts; i++) {
    try { check(); return; } catch (error) { if (i === attempts - 1) throw error; }
    await act(() => new Promise(resolve => setTimeout(resolve, 20)));
  }
}

const reply = (status, body) => ({ ok: status < 400, status, json: async () => body });

async function setupDOM(context, { url = "http://localhost/#/", fetchImpl }) {
  const dom = new JSDOM('<div id="root"></div>', { url });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "localStorage", "Event", "MouseEvent", "HTMLElement", "getComputedStyle", "fetch", "IS_REACT_ACT_ENVIRONMENT"]) {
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
    async mountApp() {
      globalThis.IS_REACT_ACT_ENVIRONMENT = false;
      root = (await server.ssrLoadModule("/src/main.jsx")).appRoot;
      globalThis.IS_REACT_ACT_ENVIRONMENT = true;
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

test("NewJobPage disables all sibling inputs with spinner while starting, and retries failed page load", { timeout: 30000 }, async context => {
  let pipelineCalls = 0;
  const runDeferred = deferred();
  const env = await setupDOM(context, {
    url: "http://localhost/#/new",
    fetchImpl: async (url, options = {}) => {
      if (url === "/api/v1/pipelines") {
        pipelineCalls += 1;
        if (pipelineCalls === 1) return reply(500, { error: "pipelines temporarily unavailable" });
        return reply(200, { default: "ship", pipelines: [{ name: "ship", description: "Ship it", steps: [{ name: "code", agents: [] }] }] });
      }
      if (url === "/api/v1/repositories") return reply(200, { repositories: ["owner/repo"] });
      if (url === "/api/v1/runners") return reply(200, { runners: [] });
      if (url === "/machinist/run" && options.method === "POST") return runDeferred.promise;
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  const { NewJobPage } = await env.server.ssrLoadModule("/src/new-job-page.jsx");
  await env.render(React.createElement(NewJobPage, { onSignedOut: () => {} }));

  // Initial fetch failure renders inside styled .page-error banner with Retry button.
  await eventually(() => {
    const banner = document.querySelector('.page .page-error[role="alert"]');
    assert.ok(banner, "expected .page-error banner inside .page");
    assert.match(banner.textContent, /pipelines temporarily unavailable/);
    assert.ok(banner.querySelector("button"), "expected Retry button in error banner");
  });

  // Clicking Retry reloads options and displays the form.
  await act(async () => document.querySelector('.page-error button').click());
  await eventually(() => assert.ok(document.querySelector("#new-job-prompt")));
  assert.equal(document.querySelector(".page-error"), null);

  await act(async () => setValue(document.querySelector("#new-job-prompt"), "Fix the tests"));
  const submitBtn = document.querySelector('form.new-job button[type="submit"]');
  await act(async () => { submitBtn.click(); });

  assert.equal(document.querySelector("#new-job-repo").disabled, true, "repo select disabled while starting");
  assert.equal(document.querySelector("#new-job-pipeline").disabled, true, "pipeline select disabled while starting");
  assert.equal(document.querySelector("#new-job-harness").disabled, true, "harness select disabled while starting");
  assert.equal(document.querySelector("#new-job-model").disabled, true, "model input disabled while starting");
  assert.equal(document.querySelector("#new-job-prompt").disabled, true, "prompt textarea disabled while starting");
  assert.equal(submitBtn.disabled, true);
  assert.match(submitBtn.textContent, /Starting/);
  assert.ok(submitBtn.querySelector(".state-working"), "expected spinning LoaderCircle on submit button");

  // Rejecting submission re-enables controls and keeps the form usable.
  await act(async () => runDeferred.resolve(reply(500, { error: "runner queue full" })));
  await eventually(() => assert.equal(document.querySelector("#new-job-prompt").disabled, false));
  assert.equal(document.querySelector("#new-job-repo").disabled, false);
  assert.equal(document.querySelector("#new-job-pipeline").disabled, false);
  assert.match(document.querySelector('[role="alert"]')?.textContent || "", /runner queue full/);
});

test("ProjectsPage disables sibling inputs with spinners during add/remove and retries failed load", { timeout: 30000 }, async context => {
  let setupCalls = 0;
  const addDeferred = deferred();
  const removeDeferred = deferred();
  const setupData = { ready: true, checks: [], projects: [{ repo: "owner/app", source: "app", added_by: "alice" }] };
  const env = await setupDOM(context, {
    url: "http://localhost/#/settings/projects",
    fetchImpl: async (url, options = {}) => {
      if (url === "/api/v1/setup") {
        setupCalls += 1;
        if (setupCalls === 1) return reply(500, { error: "setup unavailable" });
        return reply(200, setupData);
      }
      if (url === "/api/v1/projects" && options.method === "POST") return addDeferred.promise;
      if (url === "/api/v1/projects/owner/app" && options.method === "DELETE") return removeDeferred.promise;
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  const { ProjectsPage } = await env.server.ssrLoadModule("/src/setup-page.jsx");
  await env.render(React.createElement(ProjectsPage, { onSignedOut: () => {} }));

  // Failed cold load shows retryable .page-error banner.
  await eventually(() => {
    const banner = document.querySelector('.page-error[role="alert"]');
    assert.ok(banner, "expected .page-error banner on Projects load failure");
    assert.match(banner.textContent, /Setup unavailable\./);
  });
  await act(async () => document.querySelector(".page-error button").click());
  await eventually(() => assert.ok(document.querySelector("#project-repo")));

  // Adding a project disables input + row buttons and shows spinner + Adding.
  await act(async () => setValue(document.querySelector("#project-repo"), "owner/new"));
  const addBtn = document.querySelector('form.project-add button[type="submit"]');
  await act(async () => { addBtn.click(); });
  assert.equal(document.querySelector("#project-repo").disabled, true, "repo input disabled while adding");
  assert.equal(document.querySelector('[aria-label="Remove owner/app"]').disabled, true);
  assert.match(addBtn.textContent, /Adding/);
  assert.ok(addBtn.querySelector(".state-working"), "expected spinner on Add button");

  await act(async () => addDeferred.resolve(reply(200, {
    ...setupData,
    projects: [...setupData.projects, { repo: "owner/new", source: "app", added_by: "alice" }],
  })));
  await eventually(() => assert.equal(document.querySelector("#project-repo").disabled, false));

  // Removing a project disables input + sibling buttons and shows spinner + Removing on the active row.
  const removeBtn = document.querySelector('[aria-label="Remove owner/app"]');
  await act(async () => { removeBtn.click(); });
  assert.equal(document.querySelector("#project-repo").disabled, true, "repo input disabled while removing");
  assert.equal(document.querySelector('[aria-label="Remove owner/new"]').disabled, true);
  assert.match(removeBtn.textContent, /Removing/);
  assert.ok(removeBtn.querySelector(".state-working"), "expected spinner on Remove button");

  await act(async () => removeDeferred.resolve(reply(200, {
    ...setupData,
    projects: [{ repo: "owner/new", source: "app", added_by: "alice" }],
  })));
  await eventually(() => assert.equal(document.querySelector('[aria-label="Remove owner/app"]'), null));
});

test("RunnersPage keeps remove confirmation visible on error, shows spinner while removing, and retries page errors", { timeout: 30000 }, async context => {
  const deleteDeferred = deferred();
  let retried = 0;
  const env = await setupDOM(context, {
    url: "http://localhost/#/runners",
    fetchImpl: async (url, options = {}) => {
      if (url === "/api/v1/runners/old-box" && options.method === "DELETE") return deleteDeferred.promise;
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  const { RunnersPage } = await env.server.ssrLoadModule("/src/runners.jsx");
  await env.render(React.createElement(RunnersPage, {
    runners: [{ name: "old-box", kind: "local", last_contact: "2026-01-01T00:00:00Z", jobs: [] }],
    queue: { waiting: 0 },
    loaded: true,
    error: "runner poll failed",
    role: "admin",
    onChange: async () => { retried += 1; },
    onSignedOut: () => {},
  }));

  // Page error renders inside .page-error with Retry button.
  const banner = document.querySelector('.page .page-error[role="alert"]');
  assert.ok(banner, "expected .page-error banner on RunnersPage");
  assert.match(banner.textContent, /runner poll failed/);
  await act(async () => banner.querySelector("button").click());
  assert.equal(retried, 1);

  // Confirming runner removal disables Keep & Remove and shows spinner + Removing.
  await act(async () => document.querySelector('[aria-label="Remove old-box"]').click());
  const confirmGroup = document.querySelector('[aria-label="Remove old-box?"]');
  const keepBtn = [...confirmGroup.querySelectorAll("button")].find(btn => btn.textContent === "Keep");
  const removeBtn = [...confirmGroup.querySelectorAll("button")].find(btn => btn.textContent === "Remove");
  await act(async () => { removeBtn.click(); });

  assert.equal(keepBtn.disabled, true);
  assert.equal(removeBtn.disabled, true);
  assert.match(removeBtn.textContent, /Removing/);
  assert.ok(removeBtn.querySelector(".state-working"), "expected spinner on Remove runner confirm button");

  // On failure, confirmation state stays visible alongside the error.
  await act(async () => deleteDeferred.resolve(reply(409, { error: "runner has active lease" })));
  await eventually(() => assert.equal(removeBtn.disabled, false));
  assert.ok(document.querySelector('[aria-label="Remove old-box?"]'), "confirm controls must stay visible after remove error");
  assert.match(document.querySelector('.runner-actions [role="alert"]').textContent, /runner has active lease/);
});

test("TokensPage disables sibling inputs and shows spinners during create, regenerate, and revoke", { timeout: 30000 }, async context => {
  const createDeferred = deferred();
  const regenDeferred = deferred();
  const revokeDeferred = deferred();
  const baseToken = { name: "bot", role: "operator", prefix: "mch_abc", created_at: "2026-11-20T00:00:00Z", last_used_at: null, current: false };
  let tokens = [baseToken];
  const env = await setupDOM(context, {
    url: "http://localhost/#/settings/tokens",
    fetchImpl: async (url, options = {}) => {
      if (url === "/api/v1/tokens" && (!options.method || options.method === "GET")) return reply(200, { tokens });
      if (url === "/api/v1/tokens" && options.method === "POST") return createDeferred.promise;
      if (url === "/api/v1/tokens/bot/regenerate" && options.method === "POST") return regenDeferred.promise;
      if (url === "/api/v1/tokens/bot" && options.method === "DELETE") return revokeDeferred.promise;
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  const { TokensPage, clearSettingsCache } = await env.server.ssrLoadModule("/src/settings-pages.jsx");
  clearSettingsCache();
  await env.render(React.createElement(TokensPage, { onSignedOut: () => {} }));
  await eventually(() => assert.equal(document.querySelectorAll(".token-row").length, 1));

  // Create form disables #token-name, #token-role, Cancel and shows Creating + spinner.
  await act(async () => [...document.querySelectorAll("button")].find(btn => btn.textContent.includes("New token")).click());
  await act(async () => setValue(document.querySelector("#token-name"), "ci-bot"));
  const createBtn = document.querySelector('form.token-form button[type="submit"]');
  await act(async () => { createBtn.click(); });
  assert.equal(document.querySelector("#token-name").disabled, true, "token name input disabled while creating");
  assert.equal(document.querySelector("#token-role").disabled, true, "token role select disabled while creating");
  assert.match(createBtn.textContent, /Creating/);
  assert.ok(createBtn.querySelector(".state-working"), "expected spinner on Create token button");

  const nextToken = { name: "ci-bot", role: "operator", prefix: "mch_def", created_at: "2026-11-28T00:00:00Z", last_used_at: null, current: false };
  tokens = [baseToken, nextToken];
  await act(async () => createDeferred.resolve(reply(201, { token: "mch_def_secret", name: "ci-bot", role: "operator", tokens })));
  await eventually(() => assert.equal(document.querySelectorAll(".token-row").length, 2));

  // Regenerate confirmation shows Regenerating + spinner and disables Cancel.
  await act(async () => document.querySelector('[aria-label="Regenerate bot"]').click());
  const regenGroup = document.querySelector('[aria-label="Regenerate bot?"]');
  const regenConfirmBtn = [...regenGroup.querySelectorAll("button")].find(btn => btn.textContent === "Regenerate");
  const regenCancelBtn = [...regenGroup.querySelectorAll("button")].find(btn => btn.textContent === "Cancel");
  await act(async () => { regenConfirmBtn.click(); });
  assert.equal(regenCancelBtn.disabled, true);
  assert.match(regenConfirmBtn.textContent, /Regenerating/);
  assert.ok(regenConfirmBtn.querySelector(".state-working"), "expected spinner on Regenerate confirm button");
  await act(async () => regenDeferred.resolve(reply(200, { token: "mch_abc2_secret", name: "bot", role: "operator", tokens })));
  await eventually(() => assert.equal(document.querySelector('[aria-label="Regenerate bot?"]'), null));

  // Revoke confirmation shows Revoking + spinner and disables Keep.
  await act(async () => document.querySelector('[aria-label="Revoke bot"]').click());
  const revokeGroup = document.querySelector('[aria-label="Revoke bot?"]');
  const revokeConfirmBtn = [...revokeGroup.querySelectorAll("button")].find(btn => btn.textContent === "Revoke");
  const revokeKeepBtn = [...revokeGroup.querySelectorAll("button")].find(btn => btn.textContent === "Keep");
  await act(async () => { revokeConfirmBtn.click(); });
  assert.equal(revokeKeepBtn.disabled, true);
  assert.match(revokeConfirmBtn.textContent, /Revoking/);
  assert.ok(revokeConfirmBtn.querySelector(".state-working"), "expected spinner on Revoke confirm button");
  tokens = [nextToken];
  await act(async () => revokeDeferred.resolve(reply(200, { tokens })));
  await eventually(() => assert.equal(document.querySelectorAll(".token-row").length, 1));
});

test("TeamPage and AccountPage lock sibling inputs with spinners, wrap tables in .table-scroll, use <Select>, and handle clipboard fallback + reset", { timeout: 30000 }, async context => {
  const createInviteDeferred = deferred();
  const disableMemberDeferred = deferred();
  const revokeInviteDeferred = deferred();
  const members = [
    { id: "usr_1", role: "admin", github_login: "boss", name: "Boss", email: "boss@team.example", avatar_url: "", disabled_at: null, last_seen_at: "2026-11-26T12:00:00Z" },
    { id: "usr_2", role: "member", github_login: "dev", name: "Dev", email: "dev@team.example", avatar_url: "", disabled_at: null, last_seen_at: "2026-11-26T11:00:00Z" },
    { id: "usr_3", role: "viewer", github_login: "ops", name: "Ops", email: "ops@team.example", avatar_url: "", disabled_at: null, last_seen_at: "2026-11-26T10:00:00Z" },
  ];
  let invites = [];
  let teamLoadCalls = 0;

  const env = await setupDOM(context, {
    url: "http://localhost/#/settings/team",
    fetchImpl: async (url, options = {}) => {
      if (url === "/api/v1/team/members" && (!options.method || options.method === "GET")) {
        teamLoadCalls += 1;
        if (teamLoadCalls === 1) return reply(500, { error: "team db offline" });
        return reply(200, { members });
      }
      if (url === "/api/v1/team/invites" && (!options.method || options.method === "GET")) return reply(200, { invites });
      if (url === "/api/v1/team/invites" && options.method === "POST") return createInviteDeferred.promise;
      if (url === "/api/v1/team/members/usr_2" && options.method === "PATCH") return disableMemberDeferred.promise;
      if (url === "/api/v1/team/invites/inv_1" && options.method === "DELETE") return revokeInviteDeferred.promise;
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  // Remove navigator.clipboard to verify execCommand fallback.
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
  let execCopied = 0;
  document.execCommand = command => {
    if (command === "copy") { execCopied += 1; return true; }
    return false;
  };

  const { TeamPage } = await env.server.ssrLoadModule("/src/team-pages.jsx");
  await env.render(React.createElement(TeamPage, { onSignedOut: () => {} }));

  // Failed initial load shows styled .page-error banner with Retry.
  await eventually(() => {
    const banner = document.querySelector('.page-error[role="alert"]');
    assert.ok(banner, "expected .page-error on Team load failure");
    assert.match(banner.textContent, /team db offline/);
  });
  await act(async () => document.querySelector(".page-error button").click());
  await eventually(() => assert.ok(document.querySelector('tr[data-member="dev"]')));

  // Tables are wrapped in .table-scroll and selects use shared .select-field wrapper.
  assert.ok(document.querySelector(".table-scroll table.data-table"), "Members table wrapped in .table-scroll");
  assert.equal(document.querySelectorAll(".select-field select.field-control").length, 5, "invite selects and member role selects use <Select>");

  // Creating invite disables sibling inputs and shows spinner + Creating.
  await act(async () => setValue(document.querySelector("#invite-target-value"), "newdev"));
  const inviteBtn = document.querySelector('.team-invite-form button[type="submit"]');
  await act(async () => { inviteBtn.click(); });
  assert.equal(document.querySelector("#invite-target-type").disabled, true);
  assert.equal(document.querySelector("#invite-target-value").disabled, true);
  assert.equal(document.querySelector("#invite-role").disabled, true);
  assert.match(inviteBtn.textContent, /Creating/);
  assert.ok(inviteBtn.querySelector(".state-working"));

  const createdInvite = { id: "inv_1", role: "member", github_login: "newdev", expires_at: "2026-12-03T00:00:00Z" };
  const secondInvite = { id: "inv_2", role: "viewer", email: "second@team.example", expires_at: "2026-12-04T00:00:00Z" };
  invites = [createdInvite, secondInvite];
  await act(async () => createInviteDeferred.resolve(reply(201, { invite: createdInvite, invite_url: "https://machinist.example/#/invite#tok_1" })));
  await eventually(() => assert.ok(document.querySelector('tr[data-invite="inv_1"]')));
  assert.equal(document.querySelectorAll(".table-scroll table.data-table").length, 2, "both Members and Pending Invites tables wrapped in .table-scroll");

  // Clipboard fallback copies invite URL, shows Copied, and resets to Copy link.
  const origSetTimeout = window.setTimeout;
  const scheduled = [];
  window.setTimeout = (fn, delay) => {
    if (delay === 2000) { scheduled.push(fn); return 999; }
    return origSetTimeout(fn, delay);
  };
  try {
    const copyBtn = document.querySelector(".team-invite-url-row button");
    await act(async () => { copyBtn.click(); });
    assert.equal(execCopied, 1, "clipboard fallback should use document.execCommand('copy')");
    assert.match(copyBtn.textContent, /Copied/);
    assert.equal(scheduled.length, 1, "copied state must schedule a reset timer");
    await act(async () => scheduled[0]());
    assert.match(copyBtn.textContent, /Copy link/);

    // When both Clipboard API and execCommand fail, show an alert instead of claiming Copied.
    document.execCommand = () => false;
    await act(async () => { copyBtn.click(); });
    assert.match(copyBtn.textContent, /Copy link/);
    assert.match(document.querySelector('.team-invite-banner [role="alert"]')?.textContent || "", /Could not copy automatically/);
  } finally {
    window.setTimeout = origSetTimeout;
  }

  // Disabling a member disables sibling role select, sibling member rows, and invite rows while scoping spinner to active row.
  const devRow = document.querySelector('tr[data-member="dev"]');
  const opsRow = document.querySelector('tr[data-member="ops"]');
  const invRow = document.querySelector('tr[data-invite="inv_1"]');
  const invRow2 = document.querySelector('tr[data-invite="inv_2"]');
  const disableBtn = devRow.querySelector("button");
  await act(async () => { disableBtn.click(); });
  assert.equal(devRow.querySelector("select").disabled, true);
  assert.match(disableBtn.textContent, /Disabling/);
  assert.ok(disableBtn.querySelector(".state-working"));
  assert.equal(opsRow.querySelector("select").disabled, true, "sibling member role select disabled during row action");
  assert.equal(opsRow.querySelector("button").disabled, true, "sibling member action button disabled during row action");
  assert.equal(opsRow.querySelector(".state-working"), null, "sibling member row must not show spinner");
  for (const btn of invRow.querySelectorAll("button")) {
    assert.equal(btn.disabled, true, "invite row controls disabled during member row action");
  }
  assert.equal(invRow.querySelector(".state-working"), null, "invite row must not show spinner during member action");
  await act(async () => disableMemberDeferred.resolve(reply(200, { ok: true })));
  await eventually(() => assert.equal(devRow.querySelector("select").disabled, false));
  assert.equal(opsRow.querySelector("select").disabled, false);
  assert.equal(opsRow.querySelector("button").disabled, false);

  // Revoking an invite disables sibling buttons, sibling invite rows, and member rows while scoping spinner to active button.
  const [regenBtn, revokeBtn] = [...invRow.querySelectorAll("button")];
  await act(async () => { revokeBtn.click(); });
  assert.equal(regenBtn.disabled, true);
  assert.equal(revokeBtn.disabled, true);
  assert.match(revokeBtn.textContent, /Revoking/);
  assert.ok(revokeBtn.querySelector(".state-working"));
  for (const btn of invRow2.querySelectorAll("button")) {
    assert.equal(btn.disabled, true, "sibling invite row controls disabled during invite revoke");
  }
  assert.equal(invRow2.querySelector(".state-working"), null, "sibling invite row must not show spinner");
  assert.equal(opsRow.querySelector("select").disabled, true, "member role select disabled during invite revoke");
  assert.equal(opsRow.querySelector("button").disabled, true, "member action button disabled during invite revoke");
  invites = [secondInvite];
  await act(async () => revokeInviteDeferred.resolve(reply(200, { ok: true })));
  await eventually(() => assert.equal(document.querySelector('tr[data-invite="inv_1"]'), null));
  assert.equal(opsRow.querySelector("select").disabled, false);
  assert.equal(opsRow.querySelector("button").disabled, false);
  for (const btn of document.querySelector('tr[data-invite="inv_2"]').querySelectorAll("button")) {
    assert.equal(btn.disabled, false);
  }
});

test("Sign Out button disables and shows spinner while signing out", { timeout: 30000 }, async context => {
  const signOutDeferred = deferred();
  const env = await setupDOM(context, {
    url: "http://localhost/#/runners",
    fetchImpl: async (url, options = {}) => {
      if (url === "/api/v1/auth/status") return reply(200, { authenticated: true, methods: [], token_signin_enabled: true });
      if (url === "/api/v1/me") return reply(200, { auth_method: "token", role: "admin", version: "v1.0.0", token_name: "alice" });
      if (url === "/api/v1/setup") return reply(200, { ready: true, checks: [], projects: [] });
      if (url === "/api/v1/runners") return reply(200, { runners: [], queue: { waiting: 0 } });
      if (url === "/api/v1/session" && options.method === "DELETE") return signOutDeferred.promise;
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  await env.mountApp();
  await eventually(() => assert.ok(document.querySelector('button[aria-label="Sign out"]')));

  const signOutBtn = document.querySelector('button[aria-label="Sign out"]');
  await act(async () => { signOutBtn.click(); });
  assert.equal(signOutBtn.disabled, true, "Sign out button disabled while request is in flight");
  assert.match(signOutBtn.textContent, /Signing out/);
  assert.ok(signOutBtn.querySelector(".state-working"), "expected spinner on Sign out button");

  await act(async () => signOutDeferred.resolve(reply(200, { ok: true })));
  await eventually(() => assert.ok(document.querySelector(".sign-in")));
});

test("Page-level fetch errors render styled retryable error banners on Jobs, Dashboard, Automations, and Job pages", { timeout: 30000 }, async context => {
  let jobsCalls = 0;
  let statsCalls = 0;
  let autoCalls = 0;
  let jobCalls = 0;

  const env = await setupDOM(context, {
    url: "http://localhost/#/jobs",
    fetchImpl: async url => {
      if (url.startsWith("/api/v1/tickets?")) {
        jobsCalls += 1;
        if (jobsCalls === 1) return reply(500, { error: "jobs fetch failed" });
        return reply(200, { tickets: [], total: 0, offset: 0, has_more: false, done_total: 0 });
      }
      if (url.startsWith("/api/v1/stats")) {
        statsCalls += 1;
        if (statsCalls === 1) return reply(500, { error: "stats fetch failed" });
        return reply(200, { days: 14, repo: "", repos: [], jobs: { total: 0 }, runs: { total: 0 }, prs: {}, daily: [], presets: [], sources: [], models: [], model_steps: [] });
      }
      if (url === "/api/v1/automations") {
        autoCalls += 1;
        if (autoCalls === 1) return reply(500, { error: "automations fetch failed" });
        return reply(200, { automations: [] });
      }
      if (url === "/api/v1/tickets/t_42") {
        jobCalls += 1;
        if (jobCalls === 1) return reply(500, { error: "job fetch failed" });
        return reply(200, { ticket: { id: "t_42", title: "Demo", repo: "o/r", agent: "ship", state: "done", created_by: "alice", created_at: "2026-11-28T00:00:00Z" }, entries: [], runs: [] });
      }
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  // JobsPage
  const { JobsPage } = await env.server.ssrLoadModule("/src/jobs-page.jsx");
  let root = await env.render(React.createElement(JobsPage, { runners: [], onSignedOut: () => {} }));
  await eventually(() => assert.match(document.querySelector('.page .page-error[role="alert"]')?.textContent || "", /jobs fetch failed/));
  await act(async () => document.querySelector(".page-error button").click());
  await eventually(() => assert.equal(document.querySelector(".page-error"), null));
  await act(async () => root.unmount());

  // DashboardPage
  const { DashboardPage } = await env.server.ssrLoadModule("/src/dashboard-page.jsx");
  root = await env.render(React.createElement(DashboardPage, { onSignedOut: () => {} }));
  await eventually(() => assert.match(document.querySelector('.page .page-error[role="alert"]')?.textContent || "", /stats fetch failed/));
  await act(async () => document.querySelector(".page-error button").click());
  await eventually(() => assert.equal(document.querySelector(".page-error"), null));
  await act(async () => root.unmount());

  // AutomationsPage
  const { AutomationsPage } = await env.server.ssrLoadModule("/src/automations-view.jsx");
  root = await env.render(React.createElement(AutomationsPage, { runners: [], onSignedOut: () => {} }));
  await eventually(() => assert.match(document.querySelector('.page .page-error[role="alert"]')?.textContent || "", /automations fetch failed/));
  await act(async () => document.querySelector(".page-error button").click());
  await eventually(() => assert.equal(document.querySelector(".page-error"), null));
  await act(async () => root.unmount());

  // JobPage
  const { JobPage } = await env.server.ssrLoadModule("/src/job-page.jsx");
  root = await env.render(React.createElement(JobPage, { jobID: "t_42", onSignedOut: () => {} }));
  await eventually(() => assert.match(document.querySelector('.page .page-error[role="alert"]')?.textContent || "", /job fetch failed/));
  await act(async () => document.querySelector(".page-error button").click());
  await eventually(() => assert.equal(document.querySelector(".page-error"), null));
  await act(async () => root.unmount());

  // Settings (GitHubPage via useResource)
  let githubCalls = 0;
  const origFetch = globalThis.fetch;
  globalThis.fetch = async url => {
    if (url === "/api/v1/settings/github") {
      githubCalls += 1;
      if (githubCalls === 1) return reply(500, { error: "github unavailable" });
      return reply(200, { handle: "bot", auto_merge: false, repositories: [] });
    }
    return origFetch(url);
  };
  const { GitHubPage, clearSettingsCache } = await env.server.ssrLoadModule("/src/settings-pages.jsx");
  clearSettingsCache();
  root = await env.render(React.createElement(GitHubPage, { onSignedOut: () => {} }));
  await eventually(() => assert.match(document.querySelector('.page-error[role="alert"]')?.textContent || "", /Github unavailable\./));
  await act(async () => document.querySelector(".page-error button").click());
  await eventually(() => assert.equal(document.querySelector(".page-error"), null));
});

test("AccountPage retries failed session loads and locks sibling revoke buttons with spinner", { timeout: 30000 }, async context => {
  let sessionCalls = 0;
  const revokeDeferred = deferred();
  const sessions = [
    { id: "ses_1", user_agent: "Chrome", ip_address: "127.0.0.1", created_at: "2026-11-26T12:00:00Z", last_seen_at: "2026-11-26T12:00:00Z", current: true },
    { id: "ses_2", user_agent: "Safari", ip_address: "10.0.0.2", created_at: "2026-11-25T12:00:00Z", last_seen_at: "2026-11-25T12:00:00Z", current: false },
  ];
  const env = await setupDOM(context, {
    url: "http://localhost/#/settings/account",
    fetchImpl: async (url, options = {}) => {
      if (url === "/api/v1/me/sessions") {
        sessionCalls += 1;
        if (sessionCalls === 1) return reply(500, { error: "sessions unavailable" });
        return reply(200, { sessions });
      }
      if (url === "/api/v1/me/sessions/ses_2" && options.method === "DELETE") return revokeDeferred.promise;
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  const { AccountPage } = await env.server.ssrLoadModule("/src/team-pages.jsx");
  await env.render(React.createElement(AccountPage, {
    me: { role: "admin", user: { github_login: "boss", name: "Boss" } },
    onSignedOut: () => {},
  }));

  await eventually(() => assert.match(document.querySelector('.page-error[role="alert"]')?.textContent || "", /sessions unavailable/));
  await act(async () => document.querySelector(".page-error button").click());
  await eventually(() => assert.equal(document.querySelectorAll(".session-item").length, 2));

  const buttons = [...document.querySelectorAll(".session-item button")];
  await act(async () => { buttons[1].click(); });
  assert.equal(buttons[0].disabled, true, "sibling session revoke button disabled while revoking");
  assert.equal(buttons[1].disabled, true);
  assert.match(buttons[1].textContent, /Revoking/);
  assert.ok(buttons[1].querySelector(".state-working"));

  await act(async () => revokeDeferred.resolve(reply(200, { ok: true })));
  await eventually(() => assert.equal(buttons[0].disabled, false));
});

test("useResource clears retrying state when setData or clearSettingsCache runs during an in-flight retry", { timeout: 30000 }, async context => {
  const baseToken = { name: "bot", role: "operator", prefix: "mch_abc", created_at: "2026-11-20T00:00:00Z", last_used_at: null, current: false };
  const retryDeferred1 = deferred();
  const retryDeferred2 = deferred();
  let tokenGetCalls = 0;

  const env = await setupDOM(context, {
    url: "http://localhost/#/settings/tokens",
    fetchImpl: async (url, options = {}) => {
      if (url === "/api/v1/tokens" && (!options.method || options.method === "GET")) {
        tokenGetCalls += 1;
        if (tokenGetCalls === 1) return reply(200, { tokens: [baseToken] });
        if (tokenGetCalls === 2) return reply(500, { error: "tokens refresh failed" });
        if (tokenGetCalls === 3) return retryDeferred1.promise;
        if (tokenGetCalls === 4) return retryDeferred2.promise;
        return reply(200, { tokens: [baseToken] });
      }
      if (url === "/api/v1/tokens/bot/regenerate" && options.method === "POST") {
        return reply(200, { token: "mch_new_secret", name: "bot", role: "operator", tokens: [baseToken] });
      }
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  const { TokensPage, clearSettingsCache } = await env.server.ssrLoadModule("/src/settings-pages.jsx");
  clearSettingsCache();

  // First mount populates resourceCache.
  let root = await env.render(React.createElement(TokensPage, { onSignedOut: () => {} }));
  await eventually(() => assert.equal(document.querySelectorAll(".token-row").length, 1));
  await act(async () => root.unmount());

  // Second mount renders cached tokens while background revalidation fails, showing retryable ErrorBanner.
  root = await env.render(React.createElement(TokensPage, { onSignedOut: () => {} }));
  await eventually(() => assert.match(document.querySelector('.page-error[role="alert"]')?.textContent || "", /Tokens refresh failed\./));

  // Start manual retry, then run a mutation (setData) before the retry resolves.
  const retryBtn = document.querySelector(".page-error button");
  await act(async () => { retryBtn.click(); });
  assert.equal(retryBtn.disabled, true);
  assert.match(retryBtn.textContent, /Retrying/);

  await act(async () => document.querySelector('[aria-label="Regenerate bot"]').click());
  const regenGroup = document.querySelector('[aria-label="Regenerate bot?"]');
  const confirmBtn = [...regenGroup.querySelectorAll("button")].find(btn => btn.textContent === "Regenerate");
  await act(async () => { confirmBtn.click(); });
  await eventually(() => assert.ok(document.querySelector(".token-reveal")));

  // Resolving the superseded retry must clear retrying so the Retry button is not stuck disabled.
  await act(async () => retryDeferred1.resolve(reply(200, { tokens: [baseToken] })));
  await eventually(() => {
    const btn = document.querySelector(".page-error button");
    assert.ok(btn, "error banner remains visible after superseded retry");
    assert.equal(btn.disabled, false, "Retry button must not remain stuck disabled after setData");
    assert.match(btn.textContent, /^Retry$/);
    assert.equal(btn.querySelector(".state-working"), null);
  });

  // Start another manual retry, then call clearSettingsCache() before it settles.
  const retryBtn2 = document.querySelector(".page-error button");
  await act(async () => { retryBtn2.click(); });
  assert.equal(retryBtn2.disabled, true);
  clearSettingsCache();
  await act(async () => retryDeferred2.resolve(reply(200, { tokens: [baseToken] })));
  await eventually(() => {
    const btn = document.querySelector(".page-error button");
    assert.equal(btn.disabled, false, "Retry button must not remain stuck disabled after clearSettingsCache");
    assert.match(btn.textContent, /^Retry$/);
    assert.equal(btn.querySelector(".state-working"), null);
  });
});

test("useSetup clears retrying state when a mutation completes during an in-flight retry", { timeout: 30000 }, async context => {
  const initialSetup = { ready: true, checks: [], projects: [{ repo: "owner/app", source: "app", added_by: "alice" }] };
  const retryDeferred = deferred();
  let setupCalls = 0;

  const env = await setupDOM(context, {
    url: "http://localhost/#/settings/projects",
    fetchImpl: async (url, options = {}) => {
      if (url === "/api/v1/setup") {
        setupCalls += 1;
        if (setupCalls === 1) return reply(500, { error: "setup refresh failed" });
        if (setupCalls === 2) return retryDeferred.promise;
        return reply(500, { error: "setup still unavailable" });
      }
      if (url === "/api/v1/projects" && options.method === "POST") {
        return reply(200, {
          ...initialSetup,
          projects: [...initialSetup.projects, { repo: "owner/new", source: "app", added_by: "alice" }],
        });
      }
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  const { ProjectsPage } = await env.server.ssrLoadModule("/src/setup-page.jsx");
  const root = await env.render(React.createElement(ProjectsPage, { setup: initialSetup, onSignedOut: () => {}, onChange: () => {} }));

  // Initial background fetch fails while initialSetup is rendered, showing Retry alongside the form.
  await eventually(() => assert.match(document.querySelector('.page-error[role="alert"]')?.textContent || "", /Setup refresh failed\./));

  // Click Retry so retry() is in flight.
  const retryBtn = document.querySelector(".page-error button");
  await act(async () => { retryBtn.click(); });
  assert.equal(retryBtn.disabled, true);
  assert.match(retryBtn.textContent, /Retrying/);

  // Complete a mutation via handle() while retry() is still in flight.
  await act(async () => setValue(document.querySelector("#project-repo"), "owner/new"));
  await act(async () => document.querySelector('form.project-add button[type="submit"]').click());
  await eventually(() => assert.equal(document.querySelectorAll(".project-row").length, 2));

  // Settle the superseded retry().
  await act(async () => retryDeferred.resolve(reply(200, initialSetup)));

  // Trigger a fresh background setup failure; the ErrorBanner Retry button must not be stuck spinning/disabled.
  await act(async () => {
    root.render(React.createElement(ProjectsPage, { setup: initialSetup, onSignedOut: () => {}, onChange: () => {} }));
  });
  await eventually(() => assert.match(document.querySelector('.page-error[role="alert"]')?.textContent || "", /Setup still unavailable\./));
  const nextRetryBtn = document.querySelector(".page-error button");
  assert.equal(nextRetryBtn.disabled, false, "Retry button must not remain stuck disabled after concurrent mutation");
  assert.match(nextRetryBtn.textContent, /^Retry$/);
  assert.equal(nextRetryBtn.querySelector(".state-working"), null);
});

test("RouteErrorBoundary catches failed lazy route loads, invokes reload, and resets on route change", { timeout: 30000 }, async context => {
  const env = await setupDOM(context, { url: "http://localhost/#/jobs" });
  const { RouteErrorBoundary } = await env.server.ssrLoadModule("/src/components/ui/route-error-boundary.jsx");

  let reloaded = 0;
  function BrokenRoute() {
    throw new Error("Failed to fetch dynamically imported module");
  }
  function HealthyRoute() {
    return React.createElement("h1", null, "Healthy");
  }

  const origConsoleError = console.error;
  console.error = () => {};
  let root;
  try {
    root = await env.render(
      React.createElement(RouteErrorBoundary, { resetKey: "jobs", onReload: () => { reloaded += 1; } },
        React.createElement(BrokenRoute)),
    );
  } finally {
    console.error = origConsoleError;
  }

  const alert = document.querySelector('.page-error[role="alert"]');
  assert.ok(alert, "expected ErrorBanner alert on failed route load");
  assert.match(alert.textContent, /could not be loaded/);
  await act(async () => { alert.querySelector("button").click(); });
  assert.equal(reloaded, 1);

  // Navigating to a different route resets the error boundary cleanly.
  await act(async () => {
    root.render(
      React.createElement(RouteErrorBoundary, { resetKey: "dashboard", onReload: () => { reloaded += 1; } },
        React.createElement(HealthyRoute)),
    );
  });
  assert.equal(document.querySelector("h1")?.textContent, "Healthy");
});
