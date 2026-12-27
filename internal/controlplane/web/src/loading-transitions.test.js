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

async function setupDOM(context, { url = "http://localhost/#/", fetchImpl, jobsView = "board" }) {
  const dom = new JSDOM('<div id="root"></div>', { url });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "localStorage", "Event", "MouseEvent", "HTMLElement", "getComputedStyle", "fetch", "IS_REACT_ACT_ENVIRONMENT"]) {
    previous.set(name, Object.getOwnPropertyDescriptor(globalThis, name));
    if (name in dom.window) Object.defineProperty(globalThis, name, { configurable: true, writable: true, value: dom.window[name] });
  }
  dom.window.localStorage.setItem("machinist-jobs-view", jobsView);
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

test("App boot renders a layout-matched shell skeleton instead of a blank screen while checking session", { timeout: 30000 }, async context => {
  const authDeferred = deferred();
  const env = await setupDOM(context, {
    url: "http://localhost/#/jobs",
    fetchImpl: async url => {
      if (url === "/api/v1/auth/status") return authDeferred.promise;
      if (url === "/api/v1/me") return reply(200, { auth_method: "token", role: "admin", token_name: "alice" });
      if (url === "/api/v1/setup") return reply(200, { ready: true, checks: [], projects: [] });
      if (url === "/api/v1/runners") return reply(200, { runners: [], queue: { waiting: 0 } });
      if (url.startsWith("/api/v1/tickets")) return reply(200, { tickets: [], total: 0, offset: 0, has_more: false, done_total: 0 });
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  await env.mountApp();

  // Before /api/v1/auth/status resolves, boot shell skeleton renders instead of null.
  await eventually(() => assert.ok(document.querySelector(".app-shell .boot-skeleton")));
  assert.ok(document.querySelector(".app-sidebar .brand"));
  assert.equal(document.querySelector(".boot-skeleton").getAttribute("role"), "status");
  assert.equal(document.querySelector(".boot-skeleton").getAttribute("aria-busy"), "true");
  assert.ok(document.querySelectorAll(".boot-skeleton .skeleton").length > 5);
  assert.equal(document.querySelector("#token"), null);

  await act(async () => authDeferred.resolve(reply(200, { authenticated: true, methods: [], token_signin_enabled: true })));
  await eventually(() => assert.equal(document.querySelector("h1")?.textContent, "Jobs"));
  assert.equal(document.querySelector(".boot-skeleton"), null);
});

test("Dashboard renders skeletons + reserved header control on cold load, and preserves data with refreshing indicator on filter changes", { timeout: 30000 }, async context => {
  const pending = [];
  const makeStats = (days, repo) => ({
    days,
    ...(repo ? { repo } : {}),
    repositories: ["owner/app", "owner/api"],
    jobs: { total: days === 7 ? 3 : 9, active: 0, done: days === 7 ? 3 : 8, failed: days === 7 ? 0 : 1, cancelled: 0 },
    runs: { total: days === 7 ? 3 : 10, succeeded: days === 7 ? 3 : 9, failed: days === 7 ? 0 : 1, cancelled: 0 },
    success_rate: days === 7 ? 1 : 0.9,
    run_millis: { median: 60_000, p90: 120_000 },
    wait_millis: { median: 2_000, p90: 5_000 },
    tokens: 100_000,
    cost: 4.5,
    has_cost: true,
    cost_unknown: 0,
    daily: [{ day: "2026-11-28", jobs: days === 7 ? 1 : 3, succeeded: 1, failed: 0, cancelled: 0, opened: 1, merged: 1, cost: 1.5, has_cost: true, tokens: 10_000, cost_unknown: 0, touches: 0, steps: {} }],
    presets: [],
    repos: [],
    sources: [],
    models: [],
    model_steps: [],
    prs: { opened: 2, merged: 2, merge_rate: 1 },
    cycle: { merged: 2, reviewed: 1, to_merge: { median: 60_000, p90: 120_000 } },
    touches: { replies: 0, reruns: 0, reviews: 1, per_pr: 0.5 },
    steward: { retries: 0, rescued: 0 },
    steps: [],
  });

  const env = await setupDOM(context, {
    url: "http://localhost/#/dashboard",
    fetchImpl: async url => new Promise(resolve => {
      const parsed = new URL(url, "http://localhost");
      const days = Number(parsed.searchParams.get("days") || "14");
      const repo = parsed.searchParams.get("repo") || "";
      pending.push({ url, resolve: () => resolve(reply(200, makeStats(days, repo))) });
    }),
  });

  const { DashboardPage } = await env.server.ssrLoadModule("/src/dashboard-page.jsx");
  await env.render(React.createElement(DashboardPage, { onSignedOut: () => {} }));

  // Cold load shows layout-matched skeleton and reserves repo-filter space; no bare Loading text or refresh spinner.
  assert.ok(document.querySelector(".dashboard-skeleton[role='status'][aria-busy='true']"));
  assert.equal(document.querySelector("p.page-note[role='status']"), null);
  assert.ok(document.querySelector(".dashboard-controls .skeleton-repo-filter"), "reserves repo filter width during cold load");
  assert.equal(document.querySelector(".page-refresh"), null, "no refresh indicator during cold load");
  assert.equal(document.querySelectorAll(".dashboard-skeleton .skeleton-stat-tile").length, 4);
  assert.equal(document.querySelectorAll(".dashboard-skeleton .skeleton-chart-body").length, 4);

  // Switching tabs during cold load switches skeleton layout cleanly.
  await act(async () => document.querySelector("#tab-spending").click());
  assert.equal(document.querySelectorAll(".dashboard-skeleton .skeleton-stat-tile").length, 4);
  await act(async () => document.querySelector("#tab-overview").click());

  // Resolve initial 14-day stats.
  assert.equal(pending.length, 1);
  await act(async () => pending.shift().resolve());
  await eventually(() => assert.ok(document.querySelector("#panel-overview")));
  assert.equal(document.querySelector(".dashboard-skeleton"), null);
  assert.equal(document.querySelector(".dashboard-controls .skeleton-repo-filter"), null);
  assert.ok(document.querySelector('select[aria-label="Repository"]'));
  assert.match(document.querySelector("#panel-overview > .stat-tiles").textContent, /Jobs.*9/);

  // Switch time range to 7 days while request is held: previous data stays visible with refreshing indicator.
  const sevenDayBtn = [...document.querySelectorAll(".range button")].find(btn => btn.textContent === "7 days");
  await act(async () => sevenDayBtn.click());
  await eventually(() => assert.equal(pending.length, 1));
  assert.equal(document.querySelector(".dashboard-skeleton"), null, "filter change must not collapse to skeleton");
  assert.ok(document.querySelector("#panel-overview"), "previous dashboard panel stays mounted");
  assert.match(document.querySelector("#panel-overview > .stat-tiles").textContent, /Jobs.*9/, "previous numbers remain visible");
  assert.equal(document.querySelector("#panel-overview").getAttribute("data-refreshing"), "true");
  assert.ok(document.querySelector('.page-refresh[aria-label="Refreshing Dashboard"]'));

  // Resolve 7-day stats: numbers update and refreshing indicator clears.
  await act(async () => pending.shift().resolve());
  await eventually(() => assert.match(document.querySelector("#panel-overview > .stat-tiles").textContent, /Jobs.*3/));
  assert.equal(document.querySelector(".page-refresh"), null);
  assert.equal(document.querySelector("#panel-overview").getAttribute("data-refreshing"), null);

  // Change repository filter while request is held: previous data stays visible with refreshing indicator.
  const repoSelect = document.querySelector('select[aria-label="Repository"]');
  await act(async () => {
    repoSelect.value = "owner/app";
    repoSelect.dispatchEvent(new window.Event("change", { bubbles: true }));
  });
  await eventually(() => assert.equal(pending.length, 1));
  assert.ok(pending[0].url.includes("repo=owner%2Fapp"));
  assert.ok(document.querySelector("#panel-overview"), "repo filter change preserves previous panel");
  assert.ok(document.querySelector('.page-refresh[aria-label="Refreshing Dashboard"]'));
  await act(async () => pending.shift().resolve());
  await eventually(() => assert.equal(document.querySelector(".page-refresh"), null));
});

test("Jobs renders view-matched skeletons on cold load, never collapses on Board/List toggles, and preserves rows during filter/page fetches", { timeout: 30000 }, async context => {
  const now = new Date().toISOString();
  const makeTicket = (id, state = "done") => ({
    id,
    title: `Job ${id}`,
    repo: "owner/repo",
    agent: "default",
    state,
    source: "linear",
    created_at: now,
    updated_at: now,
  });
  const boardTickets = [makeTicket("t_1", "working"), makeTicket("t_2", "done")];
  const listPage1 = [makeTicket("t_1", "working"), makeTicket("t_2", "done"), makeTicket("t_3", "failed")];
  const listPage2 = [makeTicket("t_4", "done")];
  const pending = [];

  const env = await setupDOM(context, {
    url: "http://localhost/#/jobs",
    jobsView: "board",
    fetchImpl: async url => new Promise(resolve => {
      pending.push({ url, resolve });
    }),
  });

  const { JobsPage } = await env.server.ssrLoadModule("/src/jobs-page.jsx");
  await env.render(React.createElement(JobsPage, { runners: [], pageSize: 3, onSignedOut: () => {} }));

  // Cold load on Board renders 4-column board skeleton instead of bare Loading jobs.
  assert.ok(document.querySelector(".jobs-skeleton[data-view='board'][role='status'][aria-busy='true']"));
  assert.equal(document.querySelector("p.page-note[role='status']"), null);
  assert.equal(document.querySelectorAll(".jobs-skeleton .board-column").length, 4);

  // Toggling to List while still cold loading swaps to List skeleton, then back to Board.
  const listBtn = [...document.querySelectorAll(".range button")].find(btn => btn.textContent.includes("List"));
  const boardBtn = [...document.querySelectorAll(".range button")].find(btn => btn.textContent.includes("Board"));
  await act(async () => listBtn.click());
  assert.ok(document.querySelector(".jobs-skeleton[data-view='list'][role='status'][aria-busy='true']"));
  assert.equal(document.querySelectorAll(".jobs-skeleton .skeleton-table-row").length, 6);
  await act(async () => boardBtn.click());
  assert.ok(document.querySelector(".jobs-skeleton[data-view='board'][role='status'][aria-busy='true']"));

  // Resolve latest Board load.
  await eventually(() => assert.ok(pending.some(req => req.url.includes("view=board"))));
  const boardReq = pending.pop();
  pending.length = 0;
  await act(async () => boardReq.resolve(reply(200, {
    tickets: boardTickets,
    total: 4,
    offset: 0,
    has_more: true,
    done_total: 3,
    counts: { queued: 1, running: 0, done: 2, failed: 1, needs_person: 0, cancelled: 0 },
    sources: ["linear"],
  })));
  await eventually(() => assert.equal(document.querySelectorAll(".board-card").length, 2));
  assert.equal(document.querySelector(".jobs-skeleton"), null);

  // Toggle Board -> List while List fetch is held: List renders immediately with preserved tickets (no blank collapse) + refreshing indicator.
  await act(async () => listBtn.click());
  await eventually(() => assert.ok(pending.some(req => req.url.includes("limit=3&offset=0"))));
  assert.equal(document.querySelector(".jobs-skeleton"), null);
  assert.equal(document.querySelectorAll("table.jobs tbody tr").length, 2, "List immediately projects loaded jobs with no blank collapse");
  assert.ok(document.querySelector('.page-refresh[aria-label="Refreshing Jobs"]'));
  assert.equal(document.querySelector(".page-updating").getAttribute("data-refreshing"), "true");

  // Resolve List Page 1.
  await act(async () => pending.pop().resolve(reply(200, {
    tickets: listPage1,
    total: 4,
    offset: 0,
    has_more: true,
    counts: { queued: 1, running: 0, done: 2, failed: 1, needs_person: 0, cancelled: 0 },
    sources: ["linear"],
  })));
  await eventually(() => assert.equal(document.querySelectorAll("table.jobs tbody tr").length, 3));
  assert.equal(document.querySelector(".page-refresh"), null);

  // Click Next page while Page 2 fetch is held: Page 1 rows stay visible with refreshing indicator.
  const nextBtn = [...document.querySelectorAll(".pagination button")].find(btn => btn.textContent.includes("Next"));
  await act(async () => nextBtn.click());
  await eventually(() => assert.ok(pending.some(req => req.url.includes("offset=3"))));
  assert.equal(document.querySelectorAll("table.jobs tbody tr").length, 3, "previous page rows stay visible while next page loads");
  assert.ok(document.querySelector('.page-refresh[aria-label="Refreshing Jobs"]'));

  await act(async () => pending.pop().resolve(reply(200, {
    tickets: listPage2,
    total: 4,
    offset: 3,
    has_more: false,
    counts: { queued: 1, running: 0, done: 2, failed: 1, needs_person: 0, cancelled: 0 },
    sources: ["linear"],
  })));
  await eventually(() => assert.equal(document.querySelectorAll("table.jobs tbody tr").length, 1));
  assert.equal(document.querySelector(".page-refresh"), null);

  // Toggle back List -> Board while Board revalidation is held: cached Board renders immediately with zero blank flash.
  await act(async () => boardBtn.click());
  assert.equal(document.querySelectorAll(".board-card").length, 2, "cached Board snapshot renders immediately");
  assert.ok(document.querySelector('.page-refresh[aria-label="Refreshing Jobs"]'));

  // Failed opens paginated history: the same previous jobs project into List
  // while the new filtered request is held, with no blank flash.
  const failedChip = document.querySelector('.filter-chip[data-filter="failed"]');
  await act(async () => failedChip.click());
  await eventually(() => assert.ok(pending.some(req => req.url.includes("state=failed&limit=3&offset=0"))));
  assert.equal(document.querySelectorAll("table.jobs tbody tr").length, 2, "previous jobs stay visible as List rows while filter fetches");
  assert.ok(document.querySelector('.page-refresh[aria-label="Refreshing Jobs"]'));
  const failedReq = pending.find(req => req.url.includes("state=failed&limit=3&offset=0"));
  await act(async () => failedReq.resolve(reply(200, {
    tickets: [listPage1[2]], total: 1, offset: 0, has_more: false,
    counts: { queued: 1, running: 0, done: 2, failed: 1, needs_person: 0, cancelled: 0 },
    sources: ["linear"],
  })));
  await eventually(() => assert.equal(document.querySelectorAll("table.jobs tbody tr").length, 1));
  assert.ok(document.querySelector("table.jobs tbody tr").textContent.includes("Job t_3"));
  assert.equal(document.querySelector(".page-refresh"), null);
});

test("Job detail and step log render layout-matched skeletons during cold loads", { timeout: 30000 }, async context => {
  const now = new Date().toISOString();
  const detailDeferred = deferred();
  const eventsDeferred = deferred();
  const env = await setupDOM(context, {
    url: "http://localhost/#/jobs/t_99",
    fetchImpl: async url => {
      if (url === "/api/v1/tickets/t_99") return detailDeferred.promise;
      if (url === "/api/v1/runs/run_99/events?after=0") return eventsDeferred.promise;
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  const { JobPage } = await env.server.ssrLoadModule("/src/job-page.jsx");
  await env.render(React.createElement(JobPage, { jobID: "t_99", onSignedOut: () => {} }));

  // Cold load of job detail shows skeleton instead of bare Loading job.
  assert.ok(document.querySelector(".page.job-page .back-link"));
  assert.ok(document.querySelector(".job-skeleton[role='status'][aria-busy='true']"));
  assert.equal(document.querySelector("p.page-note[role='status']"), null);
  assert.equal(document.querySelectorAll(".job-skeleton .skeleton-pipeline-node").length, 4);
  assert.equal(document.querySelectorAll(".job-skeleton .skeleton-step-row").length, 4);

  // Resolve job detail with a running run that has no stages yet -> step list renders skeleton while events load.
  await act(async () => detailDeferred.resolve(reply(200, {
    ticket: { id: "t_99", title: "Build skeletons", repo: "owner/repo", agent: "default", state: "working", created_by: "alice", created_at: now, updated_at: now },
    entries: [],
    steps: [{ name: "checkout", agents: [] }, { name: "implement", agents: [] }, { name: "publish", agents: [] }],
    runs: [{ id: "run_99", status: "running", runner: "vm-1", started_at: now }],
  })));
  await eventually(() => assert.equal(document.querySelector("h1")?.textContent, "Build skeletons"));
  assert.equal(document.querySelector(".job-skeleton"), null);
  assert.ok(document.querySelector(".steps-skeleton[role='status'][aria-busy='true']"));
  assert.equal(document.querySelectorAll(".steps-skeleton .skeleton-step-row").length, 3);
  assert.equal(document.querySelector(".run p.page-note"), null, "no bare Loading steps note while skeleton shows");

  // Resolve events -> step list replaces skeleton cleanly.
  await act(async () => eventsDeferred.resolve(reply(200, {
    cursor: 2,
    events: [
      { sequence: 1, time: now, type: "step.started", message: "name=checkout" },
      { sequence: 2, time: now, type: "process.output", encoding: "base64", data: btoa("cloned\n") },
    ],
  })));
  await eventually(() => assert.equal(document.querySelector(".steps-skeleton"), null));
  assert.match(document.querySelector(".step-output")?.textContent || "", /cloned/);
});

test("Runners and NewJob render layout-matched skeletons and Runners reserves subtitle height", { timeout: 30000 }, async context => {
  const pipelinesDeferred = deferred();
  const env = await setupDOM(context, {
    url: "http://localhost/#/runners",
    fetchImpl: async url => {
      if (url === "/api/v1/pipelines") return pipelinesDeferred.promise;
      if (url === "/api/v1/repositories") return reply(200, { repositories: ["owner/repo"] });
      if (url === "/api/v1/runners") return reply(200, { runners: [] });
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  const { RunnersPage } = await env.server.ssrLoadModule("/src/runners.jsx");
  let root = await env.render(React.createElement(RunnersPage, { runners: [], queue: null, loaded: false, error: "", onSignedOut: () => {} }));
  assert.ok(document.querySelector(".runners-head .page-sub .skeleton-sub"), "Runners reserves subtitle geometry during cold load");
  assert.ok(document.querySelector(".runners-skeleton[role='status'][aria-busy='true']"));
  assert.equal(document.querySelectorAll(".runners-skeleton .skeleton-runner-row").length, 3);
  assert.equal(document.querySelector("p.page-note[role='status']"), null);
  await act(async () => root.unmount());

  const { NewJobPage } = await env.server.ssrLoadModule("/src/new-job-page.jsx");
  root = await env.render(React.createElement(NewJobPage, { onSignedOut: () => {} }));
  assert.ok(document.querySelector(".new-job-skeleton[role='status'][aria-busy='true']"));
  assert.ok(document.querySelector(".new-job-skeleton .skeleton-textarea"));
  assert.equal(document.querySelector("p.page-note[role='status']"), null);

  await act(async () => pipelinesDeferred.resolve(reply(200, { default: "ship", pipelines: [{ name: "ship", steps: [{ name: "work", agents: [] }] }] })));
  await eventually(() => assert.ok(document.querySelector("#new-job-prompt")));
  assert.equal(document.querySelector(".new-job-skeleton"), null);
});

test("Automations renders list skeleton and shows option loading + retryable errors in both Editor and Run dialogs", { timeout: 30000 }, async context => {
  const listDeferred = deferred();
  let editorOptionsDeferred = deferred();
  let failOptions = true;
  const automation = {
    name: "nightly-audit",
    repo: "owner/app",
    agent: "default",
    schedule: "0 9 * * 1-5",
    timezone: "UTC",
    prompt: "Audit dependencies.",
    editable: true,
  };

  const env = await setupDOM(context, {
    url: "http://localhost/#/automations",
    fetchImpl: async url => {
      if (url === "/api/v1/automations") return listDeferred.promise;
      if (url === "/api/v1/repositories") return editorOptionsDeferred.promise.then(() => (
        failOptions ? reply(500, { error: "repositories unavailable" }) : reply(200, { repositories: ["owner/app", "owner/api"] })
      ));
      if (url === "/api/v1/pipelines") return editorOptionsDeferred.promise.then(() => (
        failOptions ? reply(500, { error: "pipelines unavailable" }) : reply(200, { default: "default", pipelines: [{ name: "default" }, { name: "neon" }] })
      ));
      return reply(404, { error: `unexpected ${url}` });
    },
  });

  const { AutomationsPage } = await env.server.ssrLoadModule("/src/automations-view.jsx");
  await env.render(React.createElement(AutomationsPage, { runners: [], onSignedOut: () => {} }));

  // Cold load renders layout-matched automations skeleton.
  assert.ok(document.querySelector(".automations-skeleton[role='status'][aria-busy='true']"));
  assert.equal(document.querySelectorAll(".automations-skeleton .skeleton-table-row").length, 4);
  assert.equal(document.querySelector("p.page-note[role='status']"), null);

  await act(async () => listDeferred.resolve(reply(200, { automations: [automation] })));
  await eventually(() => assert.equal(document.querySelectorAll("table.automations tbody tr").length, 1));
  assert.equal(document.querySelector(".automations-skeleton"), null);

  // Open New automation dialog while options are pending -> shows skeletons + loading status.
  const newBtn = [...document.querySelectorAll("header button")].find(btn => btn.textContent.includes("New automation"));
  await act(async () => newBtn.click());
  assert.ok(document.querySelector('[role="dialog"] .field-status[role="status"][aria-busy="true"]'));
  assert.equal(document.querySelectorAll('[role="dialog"] .skeleton-control').length, 2);

  // Reject options -> ErrorBanner with Retry renders inside AutomationEditorDialog.
  await act(async () => editorOptionsDeferred.resolve());
  await eventually(() => assert.match(document.querySelector('[role="dialog"] .page-error[role="alert"]')?.textContent || "", /repositories unavailable|pipelines unavailable/));
  assert.equal(document.querySelector('[role="dialog"] .field-status'), null);

  // Retry succeeds and populates selects.
  failOptions = false;
  editorOptionsDeferred = deferred();
  await act(async () => document.querySelector('[role="dialog"] .page-error button').click());
  await act(async () => editorOptionsDeferred.resolve());
  await eventually(() => assert.ok(document.querySelector("#automation-edit-repo")));
  assert.equal(document.querySelector('[role="dialog"] .page-error'), null);
  await act(async () => document.querySelector('[role="dialog"] button[aria-label="Close"]').click());

  // Open RunAutomationDialog -> shows loading status, surfaces loadError (not dropped), and retries cleanly.
  failOptions = true;
  editorOptionsDeferred = deferred();
  await act(async () => document.querySelector('button[aria-label="Run nightly-audit"]').click());
  assert.ok(document.querySelector('[role="dialog"] .field-status[role="status"][aria-busy="true"]'));
  await act(async () => editorOptionsDeferred.resolve());
  await eventually(() => assert.match(document.querySelector('[role="dialog"] .page-error[role="alert"]')?.textContent || "", /repositories unavailable|pipelines unavailable/));

  failOptions = false;
  editorOptionsDeferred = deferred();
  await act(async () => document.querySelector('[role="dialog"] .page-error button').click());
  await act(async () => editorOptionsDeferred.resolve());
  await eventually(() => assert.equal(document.querySelector('[role="dialog"] .page-error'), null));
  assert.equal(document.querySelectorAll("#automation-run-repo option").length, 2);
});

test("Settings Account and Team show skeletons on cold load, preserve cached data across tab switches, and clear on sign-out", { timeout: 30000 }, async context => {
  let holdRoutes = new Set(["/api/v1/me/sessions", "/api/v1/team/members", "/api/v1/team/invites"]);
  const pending = new Map();
  let signedIn = true;
  let memberName = "Boss v1";
  let sessionAgent = "Chrome v1";

  const respond = url => {
    if (url === "/api/v1/me/sessions") {
      return reply(200, { sessions: [{ id: "ses_1", user_agent: sessionAgent, ip_address: "127.0.0.1", created_at: "2026-11-26T12:00:00Z", last_seen_at: "2026-11-26T12:00:00Z", current: true }] });
    }
    if (url === "/api/v1/team/members") {
      return reply(200, { members: [{ id: "usr_1", role: "admin", github_login: "boss", name: memberName, email: "boss@team.example", disabled_at: null, last_seen_at: "2026-11-26T12:00:00Z" }] });
    }
    if (url === "/api/v1/team/invites") {
      return reply(200, { invites: [{ id: "inv_1", role: "member", github_login: "newdev", expires_at: "2026-12-03T00:00:00Z" }] });
    }
    return reply(404, { error: `unexpected ${url}` });
  };

  const env = await setupDOM(context, {
    url: "http://localhost/#/settings/account",
    fetchImpl: async (url, options = {}) => {
      if (url === "/api/v1/auth/status") return reply(200, { authenticated: signedIn, methods: [], token_signin_enabled: true });
      if (url === "/api/v1/session" && options.method === "POST") { signedIn = true; return reply(200, { name: "boss" }); }
      if (url === "/api/v1/session" && options.method === "DELETE") { signedIn = false; return { ok: true, status: 204, json: async () => null }; }
      if (!signedIn) return reply(401, { error: "unauthorized" });
      if (url === "/api/v1/me") return reply(200, { auth_method: "github", role: "admin", user: { id: "usr_1", github_login: "boss", name: "Boss" } });
      if (url === "/api/v1/setup") return reply(200, { ready: true, checks: [], projects: [] });
      if (url === "/api/v1/runners") return reply(200, { runners: [], queue: { waiting: 0 } });
      if (holdRoutes.has(url)) {
        return new Promise(resolve => {
          if (!pending.has(url)) pending.set(url, []);
          pending.get(url).push(() => resolve(respond(url)));
        });
      }
      return respond(url);
    },
  });

  const release = async url => {
    await eventually(() => assert.ok((pending.get(url) || []).length > 0, `expected pending request for ${url}`));
    const resolvers = pending.get(url).splice(0);
    await act(async () => { for (const done of resolvers) done(); });
  };

  const go = async hash => act(async () => {
    window.location.hash = hash;
    window.dispatchEvent(new window.HashChangeEvent("hashchange"));
  });

  await env.mountApp();

  // Cold load on My Account shows SettingsHead + SessionsSkeleton (no bare Loading sessions).
  await eventually(() => assert.equal(document.querySelector("h1")?.textContent, "My Account"));
  assert.ok(document.querySelector(".settings-head"));
  assert.ok(document.querySelector(".settings-skeleton[role='status'][aria-busy='true']"));
  assert.equal(document.querySelectorAll(".skeleton-session-row").length, 2);
  assert.equal(document.querySelector("p.page-note[role='status']"), null);
  assert.equal(document.querySelector(".settings-refresh"), null);

  await release("/api/v1/me/sessions");
  await eventually(() => assert.match(document.querySelector(".session-list")?.textContent || "", /Chrome v1/));
  assert.equal(document.querySelector(".settings-skeleton"), null);

  // Cold load on Team shows SettingsHead + TeamMembersSkeleton + TeamInvitesSkeleton.
  await go("#/settings/team");
  await eventually(() => assert.equal(document.querySelector("h1")?.textContent, "Team"));
  assert.ok(document.querySelector(".settings-head"));
  assert.equal(document.querySelectorAll(".team-skeleton[role='status'][aria-busy='true']").length, 2);
  assert.equal(document.querySelectorAll(".skeleton-team-row").length, 3);
  assert.equal(document.querySelectorAll(".skeleton-invite-row").length, 2);
  assert.equal(document.querySelector("p.page-note[role='status']"), null);

  await release("/api/v1/team/members");
  await release("/api/v1/team/invites");
  await eventually(() => assert.match(document.querySelector('tr[data-member="boss"]')?.textContent || "", /Boss v1/));
  assert.ok(document.querySelector('tr[data-invite="inv_1"]'));

  // Switch back to My Account while requests are held: cached sessions render immediately with refresh spinner.
  sessionAgent = "Chrome v2";
  await go("#/settings/account");
  assert.equal(document.querySelector("h1")?.textContent, "My Account");
  assert.equal(document.querySelector(".settings-skeleton"), null, "Account renders cached sessions immediately");
  assert.match(document.querySelector(".session-list")?.textContent || "", /Chrome v1/);
  assert.ok(document.querySelector('.settings-refresh[aria-label="Refreshing My Account"]'));
  await release("/api/v1/me/sessions");
  await eventually(() => assert.match(document.querySelector(".session-list")?.textContent || "", /Chrome v2/));
  await eventually(() => assert.equal(document.querySelector(".settings-refresh"), null));

  // Switch back to Team while requests are held: cached members & invites render immediately with refresh spinner.
  memberName = "Boss v2";
  await go("#/settings/team");
  assert.equal(document.querySelector("h1")?.textContent, "Team");
  assert.equal(document.querySelector(".team-skeleton"), null, "Team renders cached content immediately");
  assert.match(document.querySelector('tr[data-member="boss"]')?.textContent || "", /Boss v1/);
  assert.ok(document.querySelector('.settings-refresh[aria-label="Refreshing Team"]'));
  await release("/api/v1/team/members");
  await release("/api/v1/team/invites");
  await eventually(() => assert.match(document.querySelector('tr[data-member="boss"]')?.textContent || "", /Boss v2/));
  await eventually(() => assert.equal(document.querySelector(".settings-refresh"), null));

  // Sign out clears useResource cache so Team cold-loads with skeletons on next sign-in.
  await act(async () => document.querySelector('button[aria-label="Sign out"]').click());
  await eventually(() => assert.ok(document.querySelector("#token")));
  const tokenInput = document.querySelector("#token");
  const setter = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(tokenInput), "value").set;
  await act(async () => {
    setter.call(tokenInput, "good");
    tokenInput.dispatchEvent(new window.Event("input", { bubbles: true }));
  });
  await act(async () => document.querySelector("form button").click());
  await eventually(() => assert.equal(document.querySelector("h1")?.textContent, "Team"));
  assert.equal(document.querySelectorAll(".team-skeleton").length, 2, "Team cache cleared on sign-out");
});
