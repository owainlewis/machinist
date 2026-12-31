import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";

test("every page has one heading in the shared page frame", async () => {
  for (const [file, heading] of [["jobs-page.jsx", "Jobs"], ["job-page.jsx", "<h1>"], ["automations-view.jsx", "Automations"], ["runners.jsx", "Runners"], ["dashboard-page.jsx", "Dashboard"]]) {
    const source = await readFile(new URL(`./${file}`, import.meta.url), "utf8");
    assert.match(source, /className="page /, file);
    assert.ok(source.includes(heading), file);
  }
});

test("mobile navigation holds exactly the five pages", async () => {
  const styles = await readFile(new URL("./styles.css", import.meta.url), "utf8");
  assert.match(styles, /\.app-sidebar nav \{ position: fixed;[^}]*bottom: 0;/);
  assert.match(styles, /grid-template-columns: repeat\(5, minmax\(0, 1fr\)\); gap: 0;/);
  assert.match(styles, /padding-bottom: calc\(4\.15rem \+ env\(safe-area-inset-bottom\)\)/);
});

test("the New job form has one chevron per select, one title hint, and a prompt that leaves Start job in view", async () => {
  const styles = await readFile(new URL("./styles.css", import.meta.url), "utf8");
  const page = await readFile(new URL("./new-job-page.jsx", import.meta.url), "utf8");
  const select = await readFile(new URL("./components/ui/select.jsx", import.meta.url), "utf8");
  assert.doesNotMatch(styles, /select[^{]*\{[^}]*linear-gradient/, "a select draws no triangles of its own");
  assert.match(styles, /\.select-field select\.field-control \{ appearance: none; background-image: none;/);
  assert.equal((page.match(/<select /g) || []).length, 0, "both selects use the one Select");
  assert.equal((select.match(/<select /g) || []).length, 1);
  assert.match(page, /import \{ Select \} from "@\/components\/ui\/select";/);
  assert.equal((page.match(/The first line becomes the job's title\./g) || []).length, 1);
  assert.match(page, /rows=\{8\}/);
  assert.match(styles, /\.new-job-prompt \{ min-height: 160px;/);
});

test("pipeline nodes are one height and the running ring stays inside the scroll area", async () => {
  const styles = await readFile(new URL("./styles.css", import.meta.url), "utf8");
  assert.match(styles, /\.pipeline ol \{[^}]*align-items: stretch;[^}]*padding: 4px;/);
  assert.match(styles, /\.pipeline li \{[^}]*align-items: stretch;/);
  assert.match(styles, /\.pipeline-edge \{[^}]*align-self: center;/);
});

test("on a phone the chart leaves room for its last date", async () => {
  const styles = await readFile(new URL("./styles.css", import.meta.url), "utf8");
  const phone = styles.slice(styles.indexOf("@media (max-width: 767px) {\n  .page {"));
  assert.match(phone.slice(0, phone.indexOf("\n}")), /\.chart-body, \.chart-dates \{ padding-right: 20px; \}/);
});

test("dashboard spend and model tables keep mobile spend columns and left-align the model header", async () => {
  const styles = await readFile(new URL("./styles.css", import.meta.url), "utf8");
  assert.match(styles, /\.model-table th\.model-name-col[^{]*\{ text-align: left; \}/);
  const phone = styles.slice(styles.indexOf("@media (max-width: 767px) {\n  .page {"));
  const phoneBlock = phone.slice(0, phone.indexOf("\n}"));
  assert.match(phoneBlock, /\.group-table:not\(\.spend-group-table\) th:nth-child\(3\)/);
  assert.doesNotMatch(phoneBlock, /\.group-table (?:th|td):nth-child\([34]\)/);
});

test("settings sections constrain wide preset pipelines so they scroll inside their card", async () => {
  const styles = await readFile(new URL("./styles.css", import.meta.url), "utf8");
  assert.match(styles, /\.settings-section \{[^}]*grid-template-columns: minmax\(0, 1fr\);/);
  assert.match(styles, /\.token-revoked-section \{[^}]*grid-template-columns: minmax\(0, 1fr\);/);
  assert.match(styles, /\.preset-cards \{[^}]*min-width: 0;/);
});

test("kanban board columns stretch to equal full height on desktop and reset cleanly on mobile", async () => {
  const styles = await readFile(new URL("./styles.css", import.meta.url), "utf8");
  assert.match(styles, /\.board \{[^}]*align-items: stretch;/);
  assert.doesNotMatch(styles, /\.board \{[^}]*align-items: start;/);
  assert.match(styles, /\.board-column \{[^}]*min-height: calc\(100vh - 220px\);/);
  assert.match(styles, /\.board-empty \{[^}]*margin: 0;/);
  assert.match(styles, /\.board-column-foot \{[^}]*margin-top: auto;/);

  const tabletBoardStart = styles.indexOf("@media (max-width: 1120px)");
  assert.notEqual(tabletBoardStart, -1, "expected 2-column tablet board media query");
  const tabletBoardBlock = styles.slice(tabletBoardStart, styles.indexOf("\n}", tabletBoardStart));
  assert.match(tabletBoardBlock, /\.board \{[^}]*grid-template-columns: repeat\(2, minmax\(0, 1fr\)\);/);
  assert.match(tabletBoardBlock, /\.board-column \{[^}]*min-height: 240px;/);

  const mobileBoardStart = styles.indexOf("@media (max-width: 680px)");
  assert.notEqual(mobileBoardStart, -1, "expected single-column mobile board media query");
  const mobileBoardBlock = styles.slice(mobileBoardStart, styles.indexOf("\n}", mobileBoardStart));
  assert.match(mobileBoardBlock, /\.board \{[^}]*grid-template-columns: minmax\(0, 1fr\);/);
  assert.match(mobileBoardBlock, /\.board-column \{[^}]*min-height: (?:0|auto);/);
});

test("dashboard stat tile sparklines render as a clipped, subtle, full-width background layer behind tile text", async () => {
  const styles = await readFile(new URL("./styles.css", import.meta.url), "utf8");
  assert.match(styles, /\.stat-tile \{[^}]*position: relative;[^}]*overflow: hidden;[^}]*isolation: isolate;/);
  assert.match(styles, /\.stat-tile > :not\(\.sparkline\) \{[^}]*position: relative;[^}]*z-index: 1;/);
  assert.match(styles, /\.sparkline \{[^}]*position: absolute;[^}]*right: 0;[^}]*bottom: 0;[^}]*left: 0;[^}]*z-index: 0;[^}]*width: 100%;[^}]*pointer-events: none;/);
  assert.doesNotMatch(styles, /\.sparkline \{[^}]*top: 38px;/, "sparkline must not float over the tile middle");
  assert.doesNotMatch(styles, /\.sparkline \{[^}]*width: 38%;/, "sparkline must span the full tile width");
  assert.match(styles, /\.sparkline-stop-top \{[^}]*stop-color: var\(--info\);[^}]*stop-opacity: \.16;/);
  assert.match(styles, /\.sparkline-stop-bottom \{[^}]*stop-color: var\(--info\);[^}]*stop-opacity: \.02;/);
  assert.match(styles, /\.sparkline polyline \{[^}]*stroke: var\(--info\);[^}]*stroke-opacity: \.36;/);
});

test("sign-in OAuth button uses defined theme tokens and styles.css has no undefined CSS variables", async () => {
  const styles = await readFile(new URL("./styles.css", import.meta.url), "utf8");
  assert.match(styles, /\.sign-in-oauth-btn \{[^}]*background: var\(--foreground\);[^}]*color: var\(--background\);/);
  assert.match(styles, /\.sign-in-oauth-btn:hover \{/);
  assert.doesNotMatch(styles, /var\(--fg\)/);
  assert.doesNotMatch(styles, /var\(--bg\)/);

  const defined = new Set([...styles.matchAll(/(--[a-z0-9-]+)\s*:/g)].map(match => match[1]));
  const undefinedVars = [];
  for (const match of styles.matchAll(/var\((--[a-z0-9-]+)\s*([,)])/g)) {
    const [, name, sep] = match;
    if (sep === ")" && !defined.has(name)) undefinedVars.push(name);
  }
  assert.deepEqual([...new Set(undefinedVars)], [], "every fallback-free CSS custom property must be defined");
});

test("Team tables, Account session rows, and Team selects use shared table, padding, and Select styling", async () => {
  const styles = await readFile(new URL("./styles.css", import.meta.url), "utf8");
  const teamPages = await readFile(new URL("./team-pages.jsx", import.meta.url), "utf8");

  assert.match(styles, /\.data-table \{[^}]*width: 100%;[^}]*border-collapse: collapse;/);
  assert.match(styles, /\.data-table th \{[^}]*border-bottom: 1px solid var\(--border\);/);
  assert.match(styles, /\.data-table td \{[^}]*padding:/);
  assert.match(styles, /\.session-item \{[^}]*padding:/);
  assert.match(styles, /\.role-select \.field-control \{/);

  assert.equal((teamPages.match(/<select[\s>]/g) || []).length, 0, "team-pages.jsx must use shared Select instead of raw <select>");
  assert.match(teamPages, /import \{ Select \} from "@\/components\/ui\/select";/);
  assert.equal((teamPages.match(/className="table-scroll"/g) || []).length, 2, "Team Members and Pending Invites tables must be wrapped in .table-scroll");
});

test("page-level error banners match .page-warning framing and JobPage keeps errors inside .page", async () => {
  const styles = await readFile(new URL("./styles.css", import.meta.url), "utf8");
  const jobPage = await readFile(new URL("./job-page.jsx", import.meta.url), "utf8");

  assert.match(styles, /\.page-error \{[^}]*border: 1px solid [^;]*var\(--danger\)[^;]*;[^}]*border-radius: 9px;[^}]*background: var\(--danger-soft\);[^}]*padding: 9px 13px;[^}]*color: var\(--danger\);/);
  assert.doesNotMatch(jobPage, /page-banner/, "JobPage error banner must render inside .page rather than outside via .page-banner");
});

test("primary pages and Settings Account/Team use shimmer skeletons instead of bare Loading notes or blank boot", async () => {
  for (const file of ["main.jsx", "dashboard-page.jsx", "jobs-page.jsx", "job-page.jsx", "automations-view.jsx", "runners.jsx", "new-job-page.jsx", "team-pages.jsx"]) {
    const source = await readFile(new URL(`./${file}`, import.meta.url), "utf8");
    assert.doesNotMatch(source, /<p className="page-note" role="status">Loading /, `${file} must not render bare Loading text`);
    assert.match(source, /skeleton/, `${file} should render layout-matched skeletons`);
  }
  const mainSource = await readFile(new URL("./main.jsx", import.meta.url), "utf8");
  assert.doesNotMatch(mainSource, /if \(!session\.checked\) return null;/, "App boot must not render a blank screen");
});

test("reduced-motion skeleton override follows the base .skeleton rule and mobile gate rows keep chevron on one row", async () => {
  const styles = await readFile(new URL("./styles.css", import.meta.url), "utf8");

  const baseSkeletonIndex = styles.indexOf(".skeleton {");
  assert.notEqual(baseSkeletonIndex, -1, "expected base .skeleton rule");
  const reducedMotionAfterBase = styles.slice(baseSkeletonIndex);
  assert.match(
    reducedMotionAfterBase,
    /@media \(prefers-reduced-motion: reduce\) \{[^}]*\.skeleton \{[^}]*animation: none;[^}]*\}/,
    "prefers-reduced-motion .skeleton rule must appear after base .skeleton so shimmer is actually disabled",
  );

  const phone = styles.slice(styles.indexOf("@media (max-width: 767px) {\n  .page {"));
  const phoneBlock = phone.slice(0, phone.indexOf("\n}"));
  assert.match(phoneBlock, /\.step-row \{ grid-template-columns: auto minmax\(0, 1fr\) auto auto; \}/);
  assert.match(phoneBlock, /\.step-error,\s*\.step-note,\s*\.step-spend \{ display: none; \}/);
});

test("Factory view edit locations collapse to one column on mobile and wrap long paths cleanly", async () => {
  const styles = await readFile(new URL("./styles.css", import.meta.url), "utf8");
  const settingsPages = await readFile(new URL("./settings-pages.jsx", import.meta.url), "utf8");

  assert.match(styles, /\.preset-card-top \{[^}]*flex-wrap: wrap;/);
  assert.match(styles, /\.preset-source code \{[^}]*overflow-wrap: anywhere;/);
  assert.match(styles, /\.factory-locations \{[^}]*grid-template-columns: repeat\(2, minmax\(0, 1fr\)\);/);
  const settingsMobileStart = styles.indexOf("@media (max-width: 767px) {\n  .settings-nav {");
  assert.notEqual(settingsMobileStart, -1);
  const settingsMobile = styles.slice(settingsMobileStart, styles.indexOf("\n}", settingsMobileStart));
  assert.match(settingsMobile, /\.factory-locations \{ grid-template-columns: minmax\(0, 1fr\); \}/);
  assert.match(settingsMobile, /\.settings-fact \{ grid-template-columns: minmax\(0, 1fr\); \}/);
  assert.match(settingsMobile, /\.preset-meta-row \{ grid-template-columns: minmax\(0, 1fr\); \}/);
  assert.match(settingsPages, /function FactorySkeleton\(\)/);
});

test("a job row's link is placed from its title cell, since Safari ignores a positioned table row", async () => {
  const styles = await readFile(new URL("./styles.css", import.meta.url), "utf8");
  assert.doesNotMatch(styles, /\.jobs (?:tbody )?tr \{[^}]*position: relative;/);
  assert.match(styles, /\.jobs \.job-title \{[^}]*position: relative;/);
  assert.doesNotMatch(styles, /\.jobs \.job-title \{[^}]*overflow: hidden;/, "the cell must not clip the link to itself");
  assert.match(styles, /\.jobs \.job-title a \{[^}]*overflow: hidden; text-overflow: ellipsis;/);
  assert.match(styles, /\.jobs \.job-title a::after \{[^}]*inset: 0 -100vw 0 0;/);
  assert.match(styles, /\.jobs-page \.list-card \{ overflow: clip; \}/);
});

test("board card retry action sits above the stretched title link overlay", async () => {
  const styles = await readFile(new URL("./styles.css", import.meta.url), "utf8");
  assert.match(styles, /\.board-card \.retry-as-new[^{]*\{[^}]*position: relative;[^}]*z-index: 1;/);
  assert.match(styles, /span\.retry-as-new \{[^}]*display: inline-flex;/);
});


test("desktop utility navigation stays reachable while the workflow pages fill the top", async () => {
  const styles = await readFile(new URL("./styles.css", import.meta.url), "utf8");
  const app = await readFile(new URL("./main.jsx", import.meta.url), "utf8");
  assert.match(app, /const navigation = \[\["dashboard"[^\n]*"automations"[^\n]*"runners"[^\n]*"settings"/);
  assert.match(styles, /@media \(min-width: 768px\) \{\s+\.primary-nav \{ flex: 1; \}\s+\.primary-nav \.nav-item:nth-last-child\(2\) \{ margin-top: auto; \}/);
  assert.match(styles, /\.board \{[^}]*grid-template-columns: repeat\(4, minmax\(0, 1fr\)\)/);
  assert.match(styles, /\.board-dot\[data-column="done"\] \{[^}]*var\(--faint\)/);
});

test("automation table contains its offscreen Actions header while retaining inner horizontal scrolling", async () => {
  const styles = await readFile(new URL("./styles.css", import.meta.url), "utf8");
  const page = await readFile(new URL("./automations-view.jsx", import.meta.url), "utf8");
  assert.match(page, /className="list-card table-scroll"/);
  assert.match(page, /className="automation-action-col"><span className="sr-only">Actions<\/span>/);
  assert.match(styles, /\.table-scroll \{[^}]*overflow-x: auto;/);
  assert.match(styles, /\.automations-page \.table-scroll \{[^}]*position: relative;/);
});
