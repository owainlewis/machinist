import { defaultSettingsPage, settingsPages, visibleSettingsPages } from "./settings.js";

const pages = new Set(["overview", "dashboard", "workstreams", "jobs", "automations", "new", "runners"]);
const settingsPageNames = new Set(settingsPages.map(([page]) => page));
const legacySettingsPages = new Map([
  ["presets", "factory"],
  ["pipelines", "factory"],
]);

// #/dashboard shows the numbers, #/jobs opens the board, #/jobs/<id> opens one, #/automations
// lists automations, #/new starts a job, #/runners lists runners and #/settings/<page> shows one page of settings.
export function routeFromHash(hash, role = "admin") {
  const withQuery = hash.replace(/^#\//, "");
  // #/new?retry=<id> opens the New job form filled in from that job.
  if (withQuery.startsWith("new?")) {
    const retryID = new URLSearchParams(withQuery.slice(4)).get("retry") || "";
    return retryID ? { view: "new", jobID: "", retryID } : { view: "new", jobID: "" };
  }
  if (withQuery.startsWith("jobs?")) {
    const workstream = new URLSearchParams(withQuery.slice(5)).get("workstream") || "";
    return /^(?:[a-z][a-z0-9_-]{0,62}|ws\.[a-f0-9]{16})$/.test(workstream)
      ? { view: "jobs", jobID: "", workstream }
      : { view: "jobs", jobID: "" };
  }
  const value = withQuery || "overview";
  if (value.startsWith("workstreams/")) {
    const page = value.slice("workstreams/".length);
    return /^(?:[a-z][a-z0-9_-]{0,62}|ws\.[a-f0-9]{16})$/.test(page)
      ? { view: "workstreams", page, jobID: "" }
      : { view: "workstreams", jobID: "" };
  }
  if (value.startsWith("jobs/") && value.slice(5)) {
    try {
      return { view: "job", jobID: decodeURIComponent(value.slice(5)) };
    } catch {
      return { view: "jobs", jobID: "" };
    }
  }
  if (value === "jobs/") return { view: "jobs", jobID: "" };
  if (value === "settings" || value.startsWith("settings/")) {
    const rawPage = value.slice("settings/".length);
    const page = legacySettingsPages.get(rawPage) || rawPage;
    const allowed = new Set(visibleSettingsPages(role).map(([name]) => name));
    const fallback = defaultSettingsPage(role);
    return { view: "settings", jobID: "", page: settingsPageNames.has(page) && allowed.has(page) ? page : fallback };
  }
  return { view: pages.has(value) ? value : "dashboard", jobID: "" };
}

// redirectFor is the hash a route moved to, or "" when it has not moved. The
// old setup page is now the Settings overview, and #/settings/presets and
// #/settings/pipelines moved to #/settings/factory.
export function redirectFor(hash, role = "admin") {
  const value = hash.replace(/^#\/?/, "");
  if (value === "setup" || value.startsWith("setup/")) return settingsHref(defaultSettingsPage(role));
  if (value === "settings/presets" || value === "settings/pipelines") return settingsHref("factory");
  if (role === "viewer" && (value === "new" || value.startsWith("new?"))) return "#/jobs";
  const route = routeFromHash(hash, role);
  if (route.view === "settings" && hash !== settingsHref(route.page)) return settingsHref(route.page);
  return "";
}

export function jobHref(id) {
  return `#/jobs/${encodeURIComponent(id)}`;
}

export function settingsHref(page) {
  return `#/settings/${page}`;
}
