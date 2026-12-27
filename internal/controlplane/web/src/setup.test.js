import assert from "node:assert/strict";
import test from "node:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { createServer } from "vite";
import { factoryUpdates, missingSteps, repoName, settingsNeedAttention, setupLine, shouldOpenSetup } from "./setup.js";

const checks = (...states) => ({ checks: states.map(([name, ok, required = true]) => ({ name, ok, required })) });

async function loadSetupPage(context) {
  const server = await createServer({ server: { middlewareMode: true, hmr: false }, appType: "custom" });
  context.after(() => server.close());
  return server.ssrLoadModule("/src/setup-page.jsx");
}

test("only required checks that fail are missing", () => {
  const setup = checks(["GitHub", true], ["Runner", false], ["Linear", false, false]);
  assert.deepEqual(missingSteps(setup).map(check => check.name), ["Runner"]);
  assert.equal(setupLine(setup), "1 of 2 required steps are done.");
  assert.equal(setupLine(checks(["GitHub", true], ["Linear", false, false])), "Required setup checks passed.");
});

test("empty or unavailable setup checks do not imply readiness", async context => {
  const { OverviewPage } = await loadSetupPage(context);
  for (const setup of [{ ready: true, checks: [] }, { ready: true, checks: [{ name: "Linear", ok: true, required: false }] }]) {
    assert.equal(setupLine(setup), "Setup checks are unavailable.");
    const html = renderToStaticMarkup(React.createElement(OverviewPage, { setup, onSignedOut: () => {} }));
    assert.doesNotMatch(html, /setup-ready|Create your first job|Start your first job|Everything is connected/);
  }
});

test("Settings separates passed setup checks from current runner capacity", async context => {
  const { OverviewPage } = await loadSetupPage(context);
  const setup = { ready: true, checks: [{ name: "Runner", ok: true, required: true, detail: "Connected" }] };
  const online = { name: "vm", slots: 1, last_contact: new Date().toISOString(), jobs: [] };
  const offline = { name: "lost", slots: 1, last_contact: "2026-01-01T00:00:00Z", jobs: [{ run_id: "r1" }, { run_id: "r2" }] };
  const cases = [
    [{ loaded: true, runners: [] }, /No runners connected/],
    [{ loaded: true, runners: [offline], queue: { waiting: 1 } }, /0 of 1 online, no live runner capacity.*1 run is waiting for a runner/],
    [{ loaded: true, runners: [{ ...online, jobs: [{ run_id: "r1" }] }] }, /1 of 1 online, 1 of 1 slot busy, 0 slots available/],
    [{ loaded: true, runners: [online, offline] }, /1 of 2 online, 0 of 1 slot busy, 1 slot available/],
    [{ loaded: true, runners: [online], error: "Disconnected" }, /Runner capacity unavailable/],
    [{ loaded: false, runners: [] }, /Checking runner capacity/],
  ];
  for (const [runnerStatus, want] of cases) {
    const html = renderToStaticMarkup(React.createElement(OverviewPage, { setup, runnerStatus, onSignedOut: () => {} }));
    assert.match(html, /All required setup steps are complete/);
    assert.match(html, want);
    assert.doesNotMatch(html, /ready to take jobs|Everything is connected and ready/);
    assert.match(html, /href="#\/runners"/);
  }
});

test("a pasted GitHub link becomes owner/name", () => {
  assert.equal(repoName(" https://github.com/owner/repo/ "), "owner/repo");
  assert.equal(repoName("owner/repo.git"), "owner/repo");
  assert.equal(repoName("owner/my.repo"), "owner/my.repo");
  assert.equal(repoName("org.name/repo.name"), "org.name/repo.name");
  assert.equal(repoName("https://github.com/owner/.github"), "owner/.github");
  assert.equal(repoName("owner/.hidden"), "");
  for (const bad of [
    "",
    "owner",
    "owner/",
    "a/b/c",
    "owner/re po",
    "owner/foo..bar",
    "foo..bar/repo",
    "owner/repo..",
    "owner/.github..",
    "https://github.com/owner/foo..bar",
    "https://github.com/owner/foo..bar.git",
  ]) assert.equal(repoName(bad), "", bad);
});

test("a new install opens on setup, but a deep link stays where it points", () => {
  const unready = checks(["Runner", false]);
  assert.equal(shouldOpenSetup(unready, ""), true);
  assert.equal(shouldOpenSetup(unready, "#/dashboard"), true);
  assert.equal(shouldOpenSetup(unready, "#/jobs/t_1"), false);
  assert.equal(shouldOpenSetup(checks(["Runner", true]), ""), false);
});

test("out-of-date factory files mark Settings as needing attention without hijacking the start page", () => {
  const ready = { ...checks(["Runner", true]), factory_updates: [{ path: "scripts/publish.sh", status: "outdated" }] };
  assert.equal(factoryUpdates(ready).length, 1);
  assert.equal(settingsNeedAttention(ready), true);
  assert.equal(shouldOpenSetup(ready, "#/dashboard"), false);
  assert.equal(settingsNeedAttention(checks(["Runner", true])), false);
});

test("OverviewPage and ProjectsPage render immediately from initial setup and show layout-matched skeletons on cold load", async context => {
  const { OverviewPage, ProjectsPage } = await loadSetupPage(context);
  const initialSetup = {
    ready: true,
    checks: [
      { name: "GitHub", ok: true, required: true, detail: "Connected as machinist-bot" },
      { name: "Runner", ok: true, required: true, detail: "1 runner online" },
    ],
    projects: [{ repo: "owner/web", source: "app", added_by: "alice" }],
    install_url: "https://github.com/apps/machinistagent/installations/new",
  };

  // Cold loads show skeletons with accessible status labels and preserved header subtitle geometry.
  const coldOverview = renderToStaticMarkup(React.createElement(OverviewPage, { onSignedOut: () => {} }));
  assert.match(coldOverview, /class="page-sub"[^>]*><span class="skeleton skeleton-sub"/);
  assert.match(coldOverview, /class="settings-skeleton" role="status" aria-busy="true"/);
  assert.match(coldOverview, /<span class="sr-only">Checking setup<\/span>/);
  assert.doesNotMatch(coldOverview, /<p class="page-note" role="status">/);

  const coldProjects = renderToStaticMarkup(React.createElement(ProjectsPage, { onSignedOut: () => {} }));
  assert.match(coldProjects, /class="page-sub"[^>]*><span class="skeleton skeleton-sub"/);
  assert.match(coldProjects, /class="settings-skeleton setup-projects" role="status" aria-busy="true"/);
  assert.match(coldProjects, /<span class="sr-only">Loading projects<\/span>/);
  assert.doesNotMatch(coldProjects, /<p class="page-note" role="status">/);

  // Warm loads with initial setup render checklist and projects immediately without skeletons.
  const warmOverview = renderToStaticMarkup(React.createElement(OverviewPage, { setup: initialSetup, onSignedOut: () => {} }));
  assert.match(warmOverview, /Required setup checks passed\./);
  assert.match(warmOverview, /Connected as machinist-bot/);
  assert.match(warmOverview, /class="panel setup-ready"/);
  assert.match(warmOverview, /href="#\/new"[^>]*>.*Create your first job/);
  assert.doesNotMatch(warmOverview, /settings-skeleton/);
  assert.doesNotMatch(warmOverview, /Checking setup/);

  // Unready setup hides the Create your first job CTA.
  const unreadyOverview = renderToStaticMarkup(React.createElement(OverviewPage, {
    setup: {
      ready: false,
      checks: [
        { name: "GitHub", ok: false, required: true, detail: "Neither a GitHub App nor GH_TOKEN is configured." },
        { name: "Runner", ok: false, required: true, detail: "No runner has connected yet." },
      ],
      projects: [],
    },
    onSignedOut: () => {},
  }));
  assert.doesNotMatch(unreadyOverview, /setup-ready/);
  assert.doesNotMatch(unreadyOverview, /Create your first job/);

  const warmProjects = renderToStaticMarkup(React.createElement(ProjectsPage, { setup: initialSetup, onSignedOut: () => {} }));
  assert.match(warmProjects, /1 repository connected\./);
  assert.match(warmProjects, /owner\/web/);
  assert.doesNotMatch(warmProjects, /settings-skeleton/);
  assert.doesNotMatch(warmProjects, /Loading projects/);
});
