import assert from "node:assert/strict";
import test from "node:test";
import React, { act } from "react";
import { JSDOM } from "jsdom";
import { createServer } from "vite";
import { ticketsPath } from "./jobs.js";
import { routeFromHash } from "./routes.js";

test("workstream routes reject nested paths", () => {
  assert.equal(routeFromHash("#/jobs?workstream=maintain").workstream, "maintain");
  assert.equal(routeFromHash("#/jobs?workstream=../oops").workstream, undefined);
  assert.match(ticketsPath({ workstream: "maintain" }), /workstream=maintain/);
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
  let signedOut = 0;
  const onSignedOut = () => signedOut++;
  const render = (role, name) => act(async () => root.render(React.createElement(Page, { key: name || "home", role, name, onSignedOut })));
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

  const fetchOK = globalThis.fetch;
  globalThis.fetch = async (path, options) => options.method === "POST"
    ? Response.json({ error: "Definition changed" }, { status: 409 })
    : fetchOK(path, options);
  await act(async () => button("Pause").click());
  assert.match(document.querySelector('[role="alert"]').textContent, /Definition changed/);
  assert.equal(button("Pause").disabled, false);

  globalThis.fetch = async (path, options) => options.method === "POST"
    ? fetchOK(path, options) : Response.json({ error: "Unavailable" }, { status: 503 });
  await act(async () => button("Check now").click());
  assert.equal(calls.at(-1)[0], "/api/v1/workstreams/maintain/scan");
  assert.match(document.body.textContent, /Unavailable/);
  assert.equal(button("Pause").disabled, true);
  globalThis.fetch = fetchOK;
  await act(async () => button("Retry").click());
  assert.equal(button("Pause").disabled, false);

  await render("admin");
  const report = { marker: "incident", check: { name: "parser" }, number: 72, status: "held", updated: at,
    failed: { sha: "abcd1234", runs: [21, 22], attempts: [1, 2] } };
  Object.assign(stream, { mode: "maintain", regression: { name: "parser", workflow_blob: "12345678", workflow_id: 42, job: "Parser", step: "Test", file: true, close: false },
    regressions: [report], history: [{ kind: "regression_held", regression: report, at }] });
  await render("viewer", "maintain");
  assert.match(document.body.textContent, /File bugs/);
  assert.doesNotMatch(document.body.textContent, /Observe only|File and close/);
  assert.match(document.querySelector(".stream-policy").textContent, /Further writes are on hold/);
  assert.ok(document.querySelector(".stream-policy details").open);
  assert.ok(document.querySelector('a[href="https://github.com/org/demo/actions/runs/22/attempts/2"]'));
  assert.equal(button("Pause"), undefined);
  await act(async () => button("History").click());
  assert.match(document.body.textContent, /Needs attention/);

  await render("viewer");
  globalThis.fetch = async (path, options) => options.method === "POST" ? fetchOK(path, options) : Response.json({
    ...stream, paused: true, regression: { close: true }, history: [],
    regressions: [{ ...report, number: 0, status: "filing", failed: { runs: null } }],
  });
  await render("viewer", "maintain");
  assert.match(document.body.textContent, /Close verified bugs/);
  assert.match(document.body.textContent, /Reconciliation is inactive/);
  assert.match(document.body.textContent, /Evidence unavailable/);
  assert.doesNotMatch(document.body.textContent, /0parser/);
  assert.equal(button("Confirm report is missing"), undefined);
  await render("admin", "maintain");
  await act(async () => button("Confirm report is missing").click());
  assert.equal(calls.at(-1)[0], "/api/v1/workstreams/maintain/dismiss-filing");

  await render("admin");
  globalThis.fetch = async () => Response.json({ ...stream, delivery: { merge: true, repair: true, policy_blob: "12345678" },
    quality: { reopened: [19], stable: [21, 24], pending: [72], unavailable: [31], merges: 3, reverts: [{ number: 84, sha: "123456789" }], sampled: at },
    outcomes: { month: "2026-12", merged: [57, 84], approved: [71], verified: [72] },
    history: [{ kind: "delivery_approved_merge", at, delivery: { number: 71, ticket: "t_a", head: "b103", landed: "eabe" } }] });
  await render("viewer", "maintain");
  assert.match(document.body.textContent, /Repair PRs · Merge PRs/);
  assert.match(document.body.textContent, /Human approval required/);
  assert.match(document.querySelector(".stream-outcomes").textContent, /2Merged by policy.*1Human-approved merges/);
  assert.ok(document.querySelector('.stream-outcomes a[href="https://github.com/org/demo/issues/72"]'));
  await act(async () => button("History").click());
  assert.ok(document.querySelector('.stream-delivery a[href="https://github.com/org/demo/commit/eabe"]'));

  const quality = document.querySelector(".stream-quality");
  assert.match(quality.textContent, /1 of 3 reopened within 30 days.*1 pending.*1 missing evidence.*1 detected revert/);
  assert.ok(quality.querySelector('a[href="https://github.com/org/demo/commit/123456789"]'));
  assert.ok(quality.querySelector('a[href="https://github.com/org/demo/issues/19"]'));
  await render("admin");
  globalThis.fetch = async () => Response.json({ ...stream, quality: { pending: [72], merges: 1 } });
  await render("viewer", "maintain");
  assert.doesNotMatch(document.querySelector(".stream-quality").textContent, /reopened within|0 detected/);
  assert.match(document.querySelector(".stream-quality").textContent, /Awaiting revert check/);

  const completion = { at, proof: { sha: "ade4230a", runs: [570, 569], attempts: [2, 1] } };
  const finished = { ...stream, open_prs: 1, open_issues: 1, mode: "observe", paused: true, stale: false, last_error: "", completion,
    acceptance: { name: "migrate", job: "check", step: "v2", workflow_blob: "12121212" },
    history: [{ at, kind: "completed", completion }] };
  globalThis.fetch = async path => Response.json(path.endsWith("/maintain") ? finished : { workstreams: [finished] });
  await render("admin");
  assert.equal(document.querySelector(".stream-state").textContent, "Completed");
  assert.equal(document.querySelector(".stream-count").textContent, "1 PR · 1 issue");
  await render("admin", "maintain");
  assert.match(document.body.textContent, /Finite objective/);
  assert.match(document.body.textContent, /Scheduling stopped/);
  assert.ok(document.querySelector('a[href="https://github.com/org/demo/actions/runs/570/attempts/2"]'));
  assert.ok(!button("Resume") && !button("Pause") && !button("Check now"));
  await act(async () => button("History").click());
  assert.match(document.body.textContent, /Objective verified/);
  await render("admin");
  assert.match(document.querySelector(".stream-index").textContent, /Finished/);
  const incomplete = { ...finished, acceptance: { ...finished.acceptance, workflow_blob: undefined },
    completion: {}, history: [{ at, kind: "settling" }] };
  globalThis.fetch = async () => Response.json(incomplete);
  await render("admin", "maintain");
  assert.match(document.body.textContent, /Pin unavailable/);
  assert.match(document.body.textContent, /Evidence unavailable/);
  assert.match(document.body.textContent, /Finishedunknown/);
  assert.equal(button("Resume"), undefined);
  await act(async () => button("History").click());
  assert.match(document.body.textContent, /waiting for outstanding work/);
  globalThis.fetch = async () => Response.json({ workstreams: [{ ...incomplete, last_success: at }] });
  await render("admin");
  assert.match(document.querySelector(".stream-index").textContent, /Finished unknown/);
  assert.equal(document.querySelector(".stream-index time"), null);
  globalThis.fetch = async () => Response.json({ ...finished, completion: undefined, paused: false });
  await render("admin", "maintain");
  assert.match(document.body.textContent, /Finishes after two scheduled checks/);
  assert.ok(button("Pause"));

  globalThis.fetch = async () => Response.json({ workstreams: null });
  await render("viewer");
  assert.match(document.body.textContent, /An administrator/);
  await render("admin");
  assert.match(document.body.textContent, /config.yaml/);
  globalThis.fetch = async () => Response.json({ ...stream, revision: undefined, sequence: undefined, every_ns: undefined, open_prs: undefined, history: [{}, {}], paused: true, last_error: "" });
  await render("admin", "maintain");
  assert.doesNotMatch(document.body.textContent, /NaN/);
  assert.equal(button("Resume").disabled, true);
  assert.match(document.body.textContent, /Checks paused/);
  assert.doesNotMatch(document.body.textContent, /Scan overdue/);
  await act(async () => button("History").click());
  await render("admin");
  globalThis.fetch = async () => Response.json({ ...stream, queued: true, investigator: "codex", runner_label: "isolated",
    totals: { active: 1, recommendations: 3, failed: 1, cancelled: 0 },
    investigations: [{ id: "t_a", state: "working", title: "Inspect CI", waiting_for: "Overdue", created_at: at }] });
  await render("admin", "maintain");
  assert.ok(button("Check queued").disabled);
  await act(async () => button("Jobs1").click());
  assert.match(document.body.textContent, /Overdue/);
  assert.ok(document.querySelector('a[href="#/jobs/t_a"]'));
  assert.ok(document.querySelector('a[href="#/jobs?workstream=maintain"]'));
  globalThis.fetch = async () => new Response(null, { status: 401 });
  await act(async () => button("Pause").click());
  assert.equal(signedOut, 1);
  await render("admin");
  assert.equal(signedOut, 2);

  const managed = { name: "ws.0123456789abcdef", title: "Support", objective: "Handle issues", automations: ["one", "two", "file"], paused: true, sequence: 4, jobs: 0 };
  assert.equal(routeFromHash("#/workstreams/" + managed.name).page, managed.name);
  assert.equal(routeFromHash("#/jobs?workstream=" + managed.name).workstream, managed.name);
  const writes = [];
  globalThis.fetch = async (path, options) => {
    if (options.method !== "GET") {
      writes.push([path, options.method, JSON.parse(options.body)]);
      return new Response(null, { status: 204 });
    }
    if (path.endsWith("/automations")) return Response.json({ automations: [
      { name: "one", workstream_id: managed.name, editable: true },
      { name: "two", workstream_id: managed.name, editable: true },
      { name: "file", editable: false }, { name: "other", editable: true, workstream_id: "elsewhere" },
    ] });
    if (path.includes("/tickets")) return Response.json({ tickets: [] });
    return Response.json(path.endsWith(managed.name) ? managed : { workstreams: [managed], management: true });
  };
  await render("viewer", managed.name);
  assert.equal(button("Edit workstream"), undefined);
  assert.equal(button("Delete workstream"), undefined);
  await render("admin");
  assert.ok(button("New workstream"));
  await render("admin", managed.name);
  assert.equal(button("Run").disabled, true);
  await act(async () => button("Edit workstream").click());
  await act(async () => button("Cancel").click());
  assert.deepEqual(writes, []);
  await act(async () => button("Edit workstream").click());
  const choices = document.querySelectorAll(".stream-choices input");
  assert.equal(choices.length, 2);
  assert.equal(button("Save changes").disabled, true);
  await act(async () => document.querySelector(".unavailable-member input").click());
  assert.equal(button("Save changes").disabled, false);
  await act(async () => choices[0].click());
  assert.match(document.body.textContent, /manual only: one/);
  await act(async () => button("Save changes").click());
  assert.deepEqual(writes[0], ["/api/v1/workstreams/" + managed.name, "PUT",
    { title: "Support", objective: "Handle issues", automations: ["two"], sequence: 4 }]);
  await act(async () => button("Delete workstream").click());
  assert.equal(writes.length, 1);
  await act(async () => button("Confirm deletion").click());
  assert.deepEqual(writes[1], ["/api/v1/workstreams/" + managed.name, "DELETE", { sequence: 4 }]);
});
