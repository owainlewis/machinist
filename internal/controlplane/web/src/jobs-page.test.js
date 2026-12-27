import assert from "node:assert/strict";
import test from "node:test";
import React, { act } from "react";
import { JSDOM } from "jsdom";
import { createServer } from "vite";

function makeTicket(index, { state = "done", source = "api", minutesAgo = index } = {}) {
  const time = new Date(Date.UTC(2026, 10, 24, 12, 0, 0) - minutesAgo * 60_000).toISOString();
  return {
    id: `t_${String(index).padStart(4, "0")}`,
    title: `Job #${index}`,
    repo: "owner/repo",
    agent: "default",
    state,
    source,
    created_at: time,
    updated_at: time,
  };
}

function setupDOM(initialView = "board") {
  const dom = new JSDOM('<div id="root"></div>', { url: "http://localhost/#/jobs" });
  const previous = new Map();
  for (const name of ["window", "document", "navigator", "HTMLElement", "MouseEvent", "Event", "localStorage", "fetch", "IS_REACT_ACT_ENVIRONMENT"]) {
    previous.set(name, Object.getOwnPropertyDescriptor(globalThis, name));
    if (name in dom.window) Object.defineProperty(globalThis, name, { configurable: true, writable: true, value: dom.window[name] });
  }
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  dom.window.localStorage.setItem("machinist-jobs-view", initialView);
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

test("Board caps Done to 20 cards, keeps Queued and Running uncapped, and jumps to paginated List past 200 jobs", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  // 23 active jobs (12 queued + 11 running) + 215 finished jobs = 238 total (> 200 cliff).
  const queued = Array.from({ length: 12 }, (_, i) => makeTicket(i + 1, { state: "working", source: "web", minutesAgo: 400 + i }));
  const running = Array.from({ length: 11 }, (_, i) => makeTicket(100 + i, { state: "working", source: "linear", minutesAgo: 300 + i }));
  const finished = Array.from({ length: 215 }, (_, i) => makeTicket(1000 + i, {
    state: i % 5 === 0 ? "failed" : "done",
    source: i % 2 === 0 ? "linear" : "api",
    minutesAgo: i,
  }));
  const all = [...finished, ...running, ...queued];
  const runningSet = new Set(running.map(ticket => ticket.id));
  const runners = [{ name: "runner-1", jobs: running.map(ticket => ({ ticket_id: ticket.id, step: "work" })) }];
  const requests = [];

  globalThis.fetch = async url => {
    requests.push(url);
    const parsed = new URL(url, "http://localhost");
    const source = parsed.searchParams.get("source") || "";
    const stateParam = parsed.searchParams.get("state") || "";
    const view = parsed.searchParams.get("view") || "";

    const matchesSource = ticket => !source || ticket.source === source;
    const states = stateParam ? stateParam.split(",") : [];
    const matchesState = ticket => {
      if (!states.length) return true;
      return states.some(st => {
        if (st === "running") return ticket.state === "working" && runningSet.has(ticket.id);
        if (st === "queued") return ticket.state === "working" && !runningSet.has(ticket.id);
        return ticket.state === st;
      });
    };

    const bySource = all.filter(matchesSource);
    const counts = {
      queued: bySource.filter(t => t.state === "working" && !runningSet.has(t.id)).length,
      running: bySource.filter(t => t.state === "working" && runningSet.has(t.id)).length,
      done: bySource.filter(t => t.state === "done" || t.state === "pr_ready").length,
      failed: bySource.filter(t => t.state === "failed").length,
      needs_person: bySource.filter(t => t.state === "pr_ready").length,
      cancelled: bySource.filter(t => t.state === "cancelled").length,
    };
    const sources = ["api", "linear", "web"];
    const matching = bySource.filter(matchesState);

    if (view === "board") {
      const doneLimit = Number(parsed.searchParams.get("done_limit") || 20);
      const active = matching.filter(t => t.state === "working" || t.state === "pr_ready");
      const done = matching.filter(t => t.state !== "working" && t.state !== "pr_ready");
      const capped = done.slice(0, doneLimit);
      return {
        ok: true,
        status: 200,
        json: async () => ({
          tickets: [...active, ...capped],
          total: active.length + done.length,
          limit: doneLimit,
          offset: 0,
          has_more: done.length > capped.length,
          done_total: done.length,
          done_limit: doneLimit,
          counts,
          sources,
        }),
      };
    }

    const limit = Number(parsed.searchParams.get("limit") || 50);
    const offset = Number(parsed.searchParams.get("offset") || 0);
    const page = matching.slice(offset, offset + limit);
    return {
      ok: true,
      status: 200,
      json: async () => ({
        tickets: page,
        total: matching.length,
        limit,
        offset,
        has_more: offset + page.length < matching.length,
        counts,
        sources,
      }),
    };
  };

  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  await act(async () => root.render(React.createElement(JobsPage, { runners, onSignedOut() {} })));

  // Board shows all 12 Queued, all 11 Running, and caps Done to 20 cards while showing total 215.
  await eventually(() => assert.equal(document.querySelectorAll('[aria-labelledby="board-done"] .board-card').length, 20));
  assert.equal(document.querySelectorAll('[aria-labelledby="board-queued"] .board-card').length, 12, "all Queued jobs stay visible");
  assert.equal(document.querySelectorAll('[aria-labelledby="board-running"] .board-card').length, 11, "all Running jobs stay visible");
  assert.equal(document.querySelector('#board-done .board-count').textContent, "215");
  assert.match(document.querySelector(".board-column-summary").textContent, /Showing 20 of 215/);

  // Footer button switches to List view and fetches page 1 (limit=50&offset=0).
  const viewAll = document.querySelector(".board-view-all");
  assert.equal(viewAll.textContent, "View all in List");
  await act(async () => viewAll.dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));

  await eventually(() => assert.equal(document.querySelectorAll("table.jobs tbody tr").length, 50));
  assert.equal(dom.window.localStorage.getItem("machinist-jobs-view"), "list");
  assert.equal(document.querySelector(".pagination-summary").textContent, "Showing 1–50 of 238");
  assert.equal(document.querySelector(".pagination-page").textContent, "Page 1 of 5");

  const prevButton = () => [...document.querySelectorAll(".pagination button")].find(btn => btn.textContent.includes("Previous"));
  const nextButton = () => [...document.querySelectorAll(".pagination button")].find(btn => btn.textContent.includes("Next"));
  assert.equal(prevButton().disabled, true);
  assert.equal(nextButton().disabled, false);

  // Navigate to Page 5 (offset 200), proving rows beyond 200 are browsable.
  for (let expectedPage = 2; expectedPage <= 5; expectedPage++) {
    await act(async () => nextButton().dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));
    await eventually(() => assert.equal(document.querySelector(".pagination-page").textContent, `Page ${expectedPage} of 5`));
  }
  assert.equal(document.querySelector(".pagination-summary").textContent, "Showing 201–238 of 238");
  assert.equal(document.querySelectorAll("table.jobs tbody tr").length, 38);
  assert.equal(prevButton().disabled, false);
  assert.equal(nextButton().disabled, true);
  assert.ok(requests.some(url => url.includes("limit=50&offset=200")), `expected offset=200 request, got ${requests.join(", ")}`);

  // Step back to Page 4.
  await act(async () => prevButton().dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));
  await eventually(() => assert.equal(document.querySelector(".pagination-page").textContent, "Page 4 of 5"));
  assert.equal(document.querySelector(".pagination-summary").textContent, "Showing 151–200 of 238");

  // Applying a quick filter resets to Page 1 and queries with state=failed.
  const failedChip = document.querySelector('.filter-chip[data-filter="failed"]');
  assert.equal(failedChip.querySelector(".filter-chip-count").textContent, "43", "chip counts span all 238 jobs");
  await act(async () => failedChip.dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));
  await eventually(() => assert.equal(document.querySelectorAll("table.jobs tbody tr").length, 43));
  assert.equal(document.querySelector(".pagination"), null, "single-page results hide pagination controls");
  assert.ok(requests.some(url => url.includes("state=failed&limit=50&offset=0")));
});

test("Board cards and List rows show Low, Medium, and High merge-gate risk badges and omit them when absent", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  const tickets = [
    {
      ...makeTicket(1, { state: "done", source: "linear", minutesAgo: 1 }),
      title: "Auto-merged low risk",
      pr_number: 101,
      pr_state: "merged",
      merge_gate_decision: "approve",
      merge_gate_risk: "low",
      merge_gate_reason: "Small docs update covered by tests.",
    },
    {
      ...makeTicket(2, { state: "pr_ready", source: "linear", minutesAgo: 2 }),
      title: "Held medium risk",
      pr_number: 102,
      pr_state: "open",
      merge_gate_decision: "approve",
      merge_gate_risk: "medium",
      merge_gate_reason: "Changes API response schema.",
    },
    {
      ...makeTicket(3, { state: "pr_ready", source: "api", minutesAgo: 3 }),
      title: "Held high risk",
      pr_number: 103,
      pr_state: "open",
      merge_gate_decision: "human_review",
      merge_gate_risk: "high",
      merge_gate_reason: "Alters authentication token handling.",
    },
    {
      ...makeTicket(4, { state: "working", source: "web", minutesAgo: 4 }),
      title: "Plain queued job",
    },
    {
      ...makeTicket(5, { state: "pr_ready", source: "api", minutesAgo: 5 }),
      title: "Legacy PR without merge gate",
      pr_number: 105,
      pr_state: "open",
    },
  ];

  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  await act(async () => root.render(React.createElement(JobsPage, { tickets, runners: [], loaded: true })));

  const cardByTitle = title => [...document.querySelectorAll(".board-card")].find(card => card.querySelector(".board-card-title")?.textContent === title);

  const lowCard = cardByTitle("Auto-merged low risk");
  assert.ok(lowCard.querySelector(".board-card-foot .pr-chip"), "PR chip stays in card footer");
  const lowBadge = lowCard.querySelector('.board-card-foot .risk-badge[data-risk="low"]');
  assert.ok(lowBadge, "expected Low risk badge in .board-card-foot");
  assert.equal(lowBadge.textContent, "Low");
  assert.match(lowBadge.getAttribute("title"), /Small docs update covered by tests\./);

  const mediumCard = cardByTitle("Held medium risk");
  assert.ok(mediumCard.querySelector(".board-card-foot .pr-chip"));
  const mediumBadge = mediumCard.querySelector('.board-card-foot .risk-badge[data-risk="medium"]');
  assert.ok(mediumBadge, "expected Medium risk badge in .board-card-foot");
  assert.equal(mediumBadge.textContent, "Medium");

  const highCard = cardByTitle("Held high risk");
  assert.ok(highCard.querySelector(".board-card-foot .pr-chip"));
  const highBadge = highCard.querySelector('.board-card-foot .risk-badge[data-risk="high"]');
  assert.ok(highBadge, "expected High risk badge in .board-card-foot");
  assert.equal(highBadge.textContent, "High");

  const plainCard = cardByTitle("Plain queued job");
  assert.equal(plainCard.querySelector(".preset-badge")?.textContent, "default", "queued card shows its preset badge");
  assert.equal(plainCard.querySelector(".pr-chip"), null);
  assert.equal(plainCard.querySelector(".risk-badge"), null);

  const legacyCard = cardByTitle("Legacy PR without merge gate");
  assert.ok(legacyCard.querySelector(".board-card-foot .pr-chip"));
  assert.equal(legacyCard.querySelector(".risk-badge"), null, "card without merge_gate_risk shows no risk badge");

  // Switch to List view and verify the Risk column renders matching badges cleanly.
  const listButton = [...document.querySelectorAll(".range button")].find(button => button.textContent.includes("List"));
  await act(async () => listButton.dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));

  assert.equal(document.querySelector("table.jobs thead th.job-risk")?.textContent, "Risk");
  const rowByTitle = title => [...document.querySelectorAll("table.jobs tbody tr")].find(row => row.querySelector(".job-title")?.textContent === title);

  assert.equal(rowByTitle("Auto-merged low risk").querySelector('.job-risk .risk-badge[data-risk="low"]')?.textContent, "Low");
  assert.equal(rowByTitle("Held medium risk").querySelector('.job-risk .risk-badge[data-risk="medium"]')?.textContent, "Medium");
  assert.equal(rowByTitle("Held high risk").querySelector('.job-risk .risk-badge[data-risk="high"]')?.textContent, "High");
  assert.equal(rowByTitle("Plain queued job").querySelector(".job-risk .risk-badge"), null);
  assert.equal(rowByTitle("Legacy PR without merge gate").querySelector(".job-risk .risk-badge"), null);
});

test("Board places auto-merging PRs waiting on CI in Running with Waiting for CI status, not Review", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  const tickets = [
    {
      ...makeTicket(1, { state: "pr_ready", source: "linear", minutesAgo: 1 }),
      title: "Approved PR waiting on CI",
      pr_number: 201,
      pr_state: "open",
      shipping: '{"since":"2026-11-27T15:00:00Z","head":"abc"}',
    },
    {
      ...makeTicket(2, { state: "pr_ready", source: "linear", minutesAgo: 2 }),
      title: "Held PR needing review",
      pr_number: 202,
      pr_state: "open",
      shipping: '{"hold":"merge gate requires human review"}',
    },
  ];

  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  await act(async () => root.render(React.createElement(JobsPage, { tickets, runners: [], loaded: true })));

  const runningTitles = [...document.querySelectorAll('[aria-labelledby="board-running"] .board-card-title')].map(el => el.textContent);
  const reviewTitles = [...document.querySelectorAll('[aria-labelledby="board-needs_you"] .board-card-title')].map(el => el.textContent);
  assert.deepEqual(runningTitles, ["Approved PR waiting on CI"]);
  assert.deepEqual(reviewTitles, ["Held PR needing review"]);

  const ciCard = document.querySelector('[aria-labelledby="board-running"] .board-card[data-state="waiting_for_ci"]');
  assert.ok(ciCard, "expected waiting_for_ci card in Running column");
  assert.match(ciCard.querySelector(".pill.pill-info")?.textContent || "", /Waiting for CI/);

  // Switch to List view and confirm the Status column distinguishes Waiting for CI from Needs you.
  const listButton = [...document.querySelectorAll(".range button")].find(button => button.textContent.includes("List"));
  await act(async () => listButton.dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));
  const rowByTitle = title => [...document.querySelectorAll("table.jobs tbody tr")].find(row => row.querySelector(".job-title")?.textContent === title);
  assert.match(rowByTitle("Approved PR waiting on CI").querySelector(".pill.pill-info")?.textContent || "", /Waiting for CI/);
  assert.match(rowByTitle("Held PR needing review").querySelector(".pill.pill-warning")?.textContent || "", /Needs you/);
});

test("Board places waiting gate jobs in Review with a Gate badge and includes them in Needs a person", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  const tickets = [
    {
      ...makeTicket(1, { state: "waiting", source: "linear", minutesAgo: 1 }),
      title: "Approve production deploy",
      gate: { step: "approve-prod", message: "Promote build to production?" },
    },
    {
      ...makeTicket(2, { state: "pr_ready", source: "linear", minutesAgo: 2 }),
      title: "Open PR needing review",
      pr_number: 301,
      pr_state: "open",
    },
    {
      ...makeTicket(3, { state: "done", source: "api", minutesAgo: 3 }),
      title: "Finished job",
    },
  ];

  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  await act(async () => root.render(React.createElement(JobsPage, { tickets, runners: [], loaded: true })));

  const reviewTitles = [...document.querySelectorAll('[aria-labelledby="board-needs_you"] .board-card-title')].map(el => el.textContent);
  assert.deepEqual(reviewTitles, ["Approve production deploy", "Open PR needing review"]);
  assert.equal(document.querySelector("#board-needs_you .board-count")?.textContent, "2");

  const gateCard = document.querySelector('[aria-labelledby="board-needs_you"] .board-card[data-state="waiting"]');
  assert.ok(gateCard, "expected waiting card in Review column");
  const gateBadge = gateCard.querySelector(".board-card-foot .gate-badge");
  assert.ok(gateBadge, "expected Gate badge in waiting card footer");
  assert.equal(gateBadge.textContent, "Gate");
  assert.match(gateBadge.getAttribute("title") || "", /Promote build to production\?/);

  // Needs a person filter counts and matches both waiting and pr_ready jobs.
  const needsPersonChip = document.querySelector('.filter-chip[data-filter="needs_person"]');
  assert.equal(needsPersonChip.querySelector(".filter-chip-count")?.textContent, "2");
  await act(async () => needsPersonChip.dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));
  const filteredTitles = [...document.querySelectorAll(".board-card-title")].map(el => el.textContent);
  assert.deepEqual(filteredTitles, ["Approve production deploy", "Open PR needing review"]);

  // Switch to List view and verify Waiting status pill renders cleanly.
  const listButton = [...document.querySelectorAll(".range button")].find(button => button.textContent.includes("List"));
  await act(async () => listButton.dispatchEvent(new dom.window.MouseEvent("click", { bubbles: true })));
  const rowByTitle = title => [...document.querySelectorAll("table.jobs tbody tr")].find(row => row.querySelector(".job-title")?.textContent === title);
  assert.match(rowByTitle("Approve production deploy").querySelector(".pill.pill-warning")?.textContent || "", /Waiting/);
});

test("Board cards show preset badges and Trigger source icon so parent and child jobs are distinct", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  const tickets = [
    {
      ...makeTicket(1, { state: "done", source: "linear", minutesAgo: 2 }),
      title: "Ship billing v2",
      pipeline: "feature",
      agent: "feature",
    },
    {
      ...makeTicket(2, { state: "working", source: "trigger", minutesAgo: 1 }),
      title: "Ship billing v2",
      preset: "deploy",
      agent: "",
      parent_ticket_id: "t_0001",
    },
  ];

  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  await act(async () => root.render(React.createElement(JobsPage, { tickets, runners: [], loaded: true })));

  const doneCard = document.querySelector('[aria-labelledby="board-done"] .board-card');
  const queuedCard = document.querySelector('[aria-labelledby="board-queued"] .board-card');
  assert.equal(doneCard.querySelector(".preset-badge")?.textContent, "feature");
  assert.equal(doneCard.querySelector(".preset-badge")?.getAttribute("title"), "Pipeline: feature");
  assert.equal(queuedCard.querySelector(".preset-badge")?.textContent, "deploy");
  assert.equal(queuedCard.querySelector(".preset-badge")?.getAttribute("title"), "Pipeline: deploy");
  assert.ok(queuedCard.querySelector('.source[data-source="trigger"] svg'), "trigger source renders its icon");
  assert.equal(queuedCard.querySelector('.source[data-source="trigger"]')?.getAttribute("title"), "Trigger");

  // List view column header says Pipeline and reads pipeline || preset || agent.
  await act(async () => [...document.querySelectorAll(".range button")].find(btn => btn.textContent === "List").click());
  assert.equal(document.querySelector("table.jobs thead th.job-preset")?.textContent, "Pipeline");
  assert.deepEqual([...document.querySelectorAll("table.jobs tbody td.job-preset")].map(td => td.textContent), ["deploy", "feature"]);
});

test("Jobs empty state renders structured panel with role-aware New job CTA, Automations link, and API pointer", { timeout: 30000 }, async context => {
  const { cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");

  for (const role of ["admin", "member"]) {
    await act(async () => root.render(React.createElement(JobsPage, { tickets: [], runners: [], loaded: true, role })));
    const panel = document.querySelector("section.panel.jobs-empty");
    assert.ok(panel, `${role} sees structured jobs-empty panel`);
    assert.match(panel.textContent, /No jobs yet/);
    assert.match(panel.textContent, /POST \/machinist\/run/);
    assert.ok(panel.querySelector('a[href="#/new"]'), `${role} sees New job CTA`);
    assert.ok(panel.querySelector('a[href="#/automations"]'), `${role} sees Automations link`);
  }

  await act(async () => root.render(React.createElement(JobsPage, { tickets: [], runners: [], loaded: true, role: "viewer" })));
  const viewerPanel = document.querySelector("section.panel.jobs-empty");
  assert.ok(viewerPanel, "viewer sees structured jobs-empty panel");
  assert.equal(document.querySelector('a[href="#/new"]'), null, "viewer must not see New job CTA");
  assert.ok(viewerPanel.querySelector('a[href="#/automations"]'), "viewer still sees Automations pointer");
  assert.match(viewerPanel.textContent, /POST \/machinist\/run/);
});

function repoTicket(index, repo, state = "failed") {
  return { ...makeTicket(index, { state, source: "web" }), repo };
}

test("Repo filter picks several repos, clears, resets paging, persists, survives polling, and drops stale saved repos", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  dom.window.localStorage.setItem("machinist-jobs-repos", JSON.stringify(["gone/repo"]));
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  const all = [
    repoTicket(1, "acme/a"), repoTicket(2, "acme/b"), repoTicket(3, "acme/b", "done"), repoTicket(4, "acme/c"),
  ];
  const requests = [];
  globalThis.fetch = async url => {
    requests.push(url);
    const parsed = new URL(url, "http://localhost");
    const wanted = parsed.searchParams.getAll("repo");
    const matching = all.filter(ticket => wanted.length === 0 || wanted.includes(ticket.repo));
    return {
      ok: true,
      status: 200,
      json: async () => ({
        tickets: matching, total: matching.length, limit: 20, offset: 0, has_more: false,
        done_total: 0, done_limit: 20,
        counts: { queued: 0, running: 0, waiting: 0, done: matching.filter(t => t.state === "done").length, failed: matching.filter(t => t.state === "failed").length, needs_person: 0, cancelled: 0 },
        sources: ["web"],
        repos: ["acme/a", "acme/b", "acme/c"],
      }),
    };
  };

  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  await act(async () => root.render(React.createElement(JobsPage, { runners: [], role: "admin" })));
  const trigger = () => document.querySelector(".job-repo-filter-button");
  await eventually(() => assert.ok(trigger()));
  // The stale saved repo is dropped silently and the page shows every job.
  await eventually(() => {
    assert.equal(trigger().textContent, "All repositories");
    assert.equal(document.querySelectorAll(".board-card").length, 4);
  });
  assert.equal(dom.window.localStorage.getItem("machinist-jobs-repos"), "[]");
  assert.equal(trigger().getAttribute("aria-expanded"), "false");
  assert.equal(document.querySelector(".job-repo-filter-panel"), null);

  // Open the dropdown: a labelled group of checkboxes, with Clear disabled.
  await act(async () => trigger().click());
  const panel = document.querySelector(".job-repo-filter-panel");
  assert.equal(trigger().getAttribute("aria-expanded"), "true");
  assert.equal(panel.getAttribute("role"), "group");
  assert.equal(panel.getAttribute("aria-label"), "Repositories");
  assert.deepEqual([...panel.querySelectorAll("label")].map(label => label.textContent), ["acme/a", "acme/b", "acme/c"]);
  assert.equal([...panel.querySelectorAll("button")].find(b => b.textContent === "Clear").disabled, true);

  const box = name => [...document.querySelectorAll(".job-repo-filter-option")].find(label => label.textContent === name).querySelector("input");
  await act(async () => box("acme/a").click());
  await act(async () => box("acme/c").click());
  await eventually(() => {
    assert.equal(trigger().textContent, "2 repositories");
    assert.equal(trigger().getAttribute("aria-label"), "Repositories: 2 repositories");
    assert.equal(document.querySelectorAll(".board-card").length, 2);
  });
  const last = requests.at(-1);
  assert.deepEqual(new URL(last, "http://localhost").searchParams.getAll("repo"), ["acme/a", "acme/c"]);
  assert.equal(dom.window.localStorage.getItem("machinist-jobs-repos"), JSON.stringify(["acme/a", "acme/c"]));
  // Chips count only the chosen repos.
  assert.equal(document.querySelector('[data-filter="failed"] .filter-chip-count').textContent, "2");

  // One repo shows its name.
  await act(async () => box("acme/c").click());
  await eventually(() => assert.equal(trigger().textContent, "acme/a"));

  // The selection survives the 2s refresh.
  await act(async () => box("acme/c").click());
  const before = requests.length;
  await eventually(() => assert.ok(requests.length > before + 1), 200);
  assert.equal(trigger().textContent, "2 repositories");
  assert.equal(document.querySelectorAll(".board-card").length, 2);

  // Escape closes the panel and returns focus to the trigger.
  await act(async () => {
    box("acme/a").dispatchEvent(new window.KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
  });
  assert.equal(document.querySelector(".job-repo-filter-panel"), null);
  assert.equal(document.activeElement, trigger());

  // Clicking a checkbox that takes no focus (relatedTarget null) keeps the panel open.
  await act(async () => trigger().click());
  await act(async () => {
    box("acme/b").focus();
    box("acme/b").dispatchEvent(new window.FocusEvent("focusout", { bubbles: true, relatedTarget: null }));
  });
  assert.ok(document.querySelector(".job-repo-filter-panel"));
  assert.equal(trigger().getAttribute("aria-expanded"), "true");
  // Tabbing out to an element outside the filter closes it.
  await act(async () => {
    box("acme/b").dispatchEvent(new window.FocusEvent("focusout", { bubbles: true, relatedTarget: document.body }));
  });
  assert.equal(document.querySelector(".job-repo-filter-panel"), null);

  // Clear resets to all repositories.
  await act(async () => trigger().click());
  await act(async () => [...document.querySelectorAll(".job-repo-filter-panel button")].find(b => b.textContent === "Clear").click());
  await eventually(() => {
    assert.equal(trigger().textContent, "All repositories");
    assert.equal(document.querySelectorAll(".board-card").length, 4);
  });
  assert.equal(dom.window.localStorage.getItem("machinist-jobs-repos"), "[]");
});

test("Controlled Jobs page filters by repo, and Show all jobs clears repo, source and state", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("list");
  dom.window.localStorage.setItem("machinist-jobs-repos", JSON.stringify(["acme/a", "stale/repo"]));
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });
  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  const tickets = [repoTicket(1, "acme/a", "done"), repoTicket(2, "acme/b", "failed")];
  await act(async () => root.render(React.createElement(JobsPage, { tickets, runners: [], loaded: true, role: "admin" })));

  const trigger = () => document.querySelector(".job-repo-filter-button");
  // Stale saved repos are dropped, the valid one is kept.
  await eventually(() => assert.equal(trigger().textContent, "acme/a"));
  assert.equal(dom.window.localStorage.getItem("machinist-jobs-repos"), JSON.stringify(["acme/a"]));
  assert.deepEqual([...document.querySelectorAll(".jobs tbody tr")].map(row => row.textContent.includes("acme/b")), [false]);

  // A state filter that matches nothing in acme/a shows the empty state.
  await act(async () => document.querySelector('[data-filter="failed"]').click());
  assert.match(document.querySelector(".empty").textContent, /No jobs match these filters/);
  await act(async () => [...document.querySelectorAll(".empty button")].find(b => b.textContent === "Show all jobs").click());
  await eventually(() => {
    assert.equal(trigger().textContent, "All repositories");
    assert.equal(document.querySelectorAll(".jobs tbody tr").length, 2);
  });
  assert.equal(dom.window.localStorage.getItem("machinist-jobs-repos"), "[]");
  assert.equal(document.querySelector('.quick-filters [aria-pressed="true"]').textContent, "All");
});

test("Jobs skeleton reserves room for the repo filter", { timeout: 30000 }, async context => {
  const { cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });
  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  await act(async () => root.render(React.createElement(JobsPage, { tickets: [], runners: [], loaded: false, role: "admin" })));
  assert.ok(document.querySelector(".jobs-skeleton .skeleton-job-repo-filter"));
  assert.ok(document.querySelector(".jobs-skeleton .skeleton-source-filter"));
});

test("Cold load with saved repos renders only the skeleton filter bar and Escape/Clear keep focus usable", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  dom.window.localStorage.setItem("machinist-jobs-repos", JSON.stringify(["acme/a"]));
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  let release;
  globalThis.fetch = async () => {
    if (!release) await new Promise(resolve => { release = resolve; });
    return {
      ok: true,
      status: 200,
      json: async () => ({
        tickets: [repoTicket(1, "acme/a")], total: 1, limit: 20, offset: 0, has_more: false,
        done_total: 1, done_limit: 20,
        counts: { queued: 0, running: 0, waiting: 0, done: 0, failed: 1, needs_person: 0, cancelled: 0 },
        sources: ["web"],
        repos: ["acme/a"],
      }),
    };
  };

  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  await act(async () => root.render(React.createElement(JobsPage, { runners: [], role: "admin" })));
  assert.ok(document.querySelector(".jobs-skeleton"));
  assert.equal(document.querySelector(".job-repo-filter-button"), null, "live filter bar must not render beside the skeleton");

  release();
  const trigger = () => document.querySelector(".job-repo-filter-button");
  await eventually(() => assert.ok(trigger()));
  assert.equal(trigger().getAttribute("aria-haspopup"), null);

  await act(async () => trigger().click());
  // Escape works even when document.body holds focus (Safari/Firefox checkbox click quirk).
  document.body.focus();
  await act(async () => {
    document.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
  });
  assert.equal(document.querySelector(".job-repo-filter-panel"), null);
  assert.equal(document.activeElement, trigger());

  // Clear restores focus to the trigger instead of leaving focus on a disabled button.
  await act(async () => trigger().click());
  await act(async () => [...document.querySelectorAll(".job-repo-filter-panel button")].find(b => b.textContent === "Clear").click());
  assert.equal(document.activeElement, trigger());
});

test("Cached filter view does not roll back newly active repos or drop a new selection", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });

  let available = [repoTicket(1, "acme/a")];
  let holdCachedRefresh = false;
  let releaseRefresh = null;
  globalThis.fetch = async url => {
    const parsed = new URL(url, "http://localhost");
    const wanted = parsed.searchParams.getAll("repo");
    if (holdCachedRefresh && wanted.length === 1 && wanted[0] === "acme/a") {
      await new Promise(resolve => { releaseRefresh = resolve; });
    }
    const matching = available.filter(ticket => wanted.length === 0 || wanted.includes(ticket.repo));
    const repos = [...new Set(available.map(ticket => ticket.repo))].sort();
    return {
      ok: true,
      status: 200,
      json: async () => ({
        tickets: matching, total: matching.length, limit: 20, offset: 0, has_more: false,
        done_total: 0, done_limit: 20,
        counts: { queued: 0, running: 0, waiting: 0, done: 0, failed: matching.length, needs_person: 0, cancelled: 0 },
        sources: ["web"],
        repos,
      }),
    };
  };

  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  await act(async () => root.render(React.createElement(JobsPage, { runners: [], role: "admin" })));
  const trigger = () => document.querySelector(".job-repo-filter-button");
  const box = name => [...document.querySelectorAll(".job-repo-filter-option")].find(label => label.textContent === name)?.querySelector("input");

  await eventually(() => assert.ok(trigger()));
  await act(async () => trigger().click());
  // Cache the ["acme/a"] filter snapshot while only acme/a has jobs.
  await act(async () => box("acme/a").click());
  await eventually(() => assert.equal(trigger().textContent, "acme/a"));

  // A job arrives in acme/b, and clearing brings acme/b into the live repo list.
  available = [repoTicket(1, "acme/a"), repoTicket(2, "acme/b")];
  await act(async () => box("acme/a").click());
  await eventually(() => assert.ok(box("acme/b"), "acme/b appears after new job arrives"));

  // Returning to cached ["acme/a"] while its refresh is in flight must keep acme/b visible and selectable.
  holdCachedRefresh = true;
  await act(async () => box("acme/a").click());
  assert.ok(box("acme/b"), "stale cached snapshot must not hide acme/b");
  await act(async () => box("acme/b").click());
  await eventually(() => assert.equal(trigger().textContent, "2 repositories"));
  assert.equal(dom.window.localStorage.getItem("machinist-jobs-repos"), JSON.stringify(["acme/a", "acme/b"]));
  releaseRefresh?.();
});

test("Failed quick filter opens bounded history in one click, including failures beyond the Closed cap", { timeout: 30000 }, async context => {
  const { dom, cleanup } = setupDOM("board");
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom", logLevel: "silent" });
  const { createRoot } = await import("react-dom/client");
  const root = createRoot(document.getElementById("root"));
  context.after(async () => {
    await act(async () => root.unmount());
    await server.close();
    cleanup();
  });
  const recent = Array.from({ length: 25 }, (_, i) => makeTicket(i + 1, { state: "done", minutesAgo: i }));
  const failed = Array.from({ length: 60 }, (_, i) => makeTicket(100 + i, { state: "failed", minutesAgo: 50 + i }));
  const all = [...recent, ...failed];
  const requests = [];
  globalThis.fetch = async url => {
    const parsed = new URL(url, "http://localhost");
    requests.push(parsed);
    const matching = parsed.searchParams.get("state") === "failed" ? failed : all;
    const board = parsed.searchParams.get("view") === "board";
    const limit = Number(parsed.searchParams.get(board ? "done_limit" : "limit") || 20);
    const offset = Number(parsed.searchParams.get("offset") || 0);
    const tickets = matching.slice(offset, offset + limit);
    return { ok: true, status: 200, json: async () => ({
      tickets, total: matching.length, limit, offset, has_more: offset + tickets.length < matching.length,
      ...(board ? { done_total: matching.length, done_limit: limit } : {}),
      counts: { done: recent.length, failed: failed.length, running: 0, queued: 0, needs_person: 0, cancelled: 0 },
      sources: ["api"], repos: ["owner/repo"],
    }) };
  };
  const { JobsPage } = await server.ssrLoadModule("/src/jobs-page.jsx");
  await act(async () => root.render(React.createElement(JobsPage, { runners: [], role: "viewer" })));
  await eventually(() => assert.equal(document.querySelectorAll(".board-card").length, 20));
  assert.equal(document.querySelector(".board") !== null, true, "default Board remains capped");
  assert.equal(document.body.textContent.includes("Job #100"), false, "older failures are hidden on the ordinary board");
  const failedChip = () => document.querySelector('.filter-chip[data-filter="failed"]');
  assert.equal(failedChip().querySelector(".filter-chip-count").textContent, "60");
  await act(async () => failedChip().click());
  await eventually(() => {
    assert.equal(document.querySelectorAll("table.jobs tbody tr").length, 50);
    assert.equal(document.querySelector(".pagination-page").textContent, "Page 1 of 2");
  });
  assert.equal(requests.at(-1).searchParams.get("state"), "failed");
  assert.equal(requests.at(-1).searchParams.get("limit"), "50");
  assert.equal(requests.at(-1).searchParams.get("offset"), "0");
  assert.equal(requests.at(-1).searchParams.has("done_limit"), false);
  assert.equal(dom.window.localStorage.getItem("machinist-jobs-view"), "board", "implicit failure history does not change the saved layout");
  const oldest = failed.at(-1);
  await act(async () => [...document.querySelectorAll(".pagination-controls button")].find(button => button.textContent.includes("Next")).click());
  await eventually(() => assert.equal(document.querySelector(".pagination-page").textContent, "Page 2 of 2"));
  assert.equal(requests.at(-1).searchParams.get("offset"), "50");
  assert.ok([...document.querySelectorAll("table.jobs a")].some(link => link.textContent === oldest.title && link.getAttribute("href").includes(oldest.id)), "oldest failed record remains reachable by its original job link");
  assert.equal(dom.window.location.hash, "#/jobs", "no new route or history mutation");
  const boardButton = () => [...document.querySelectorAll('[aria-label="Show jobs as"] button')].find(button => button.textContent.trim() === "Board");
  await act(async () => boardButton().click());
  await eventually(() => assert.equal(document.querySelectorAll(".board-card").length, 20));
  assert.equal(failedChip().getAttribute("aria-pressed"), "true", "explicit Board toggle preserves active Failed filter");
  assert.equal(requests.at(-1).searchParams.get("state"), "failed");
  assert.equal(requests.at(-1).searchParams.get("done_limit"), "20");
  await act(async () => [...document.querySelectorAll(".filter-chip")].find(button => button.textContent === "All").click());
  await eventually(() => assert.ok(document.body.textContent.includes("Job #1")));
  assert.equal(document.querySelector(".board") !== null, true);
  assert.equal(requests.at(-1).searchParams.has("state"), false);
});
