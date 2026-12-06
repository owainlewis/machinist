import { defaultSettingsPage, settingsPages, visibleSettingsPages } from "./settings.js";

const pages = new Set(["dashboard", "jobs", "pipelines", "steps", "automations", "new", "runners"]);
const settingsPageNames = new Set(settingsPages.map(([page]) => page));

// #/dashboard shows the numbers and is where the app opens, #/jobs lists jobs, #/jobs/<id> opens one, #/automations
// lists automations, #/new starts a job, #/runners lists runners and #/settings/<page> shows one page of settings.
export function routeFromHash(hash, role = "admin") {
  const value = hash.replace(/^#\//, "");
  if (value.startsWith("jobs/") && value.slice(5)) {
    try {
      return { view: "job", jobID: decodeURIComponent(value.slice(5)) };
    } catch {
      return { view: "jobs", jobID: "" };
    }
  }
  if (value === "jobs/") return { view: "jobs", jobID: "" };
  if (value.startsWith("new?")) {
    const from = new URLSearchParams(value.slice(4)).get("from") || "";
    return { view: "new", jobID: "", copyFrom: from };
  }
  if (value === "steps" || value.startsWith("steps?")) {
    // #/steps?pipeline=<name>&step=<index> opens the step editor on one step
    // of one pipeline, e.g. from the Pipelines tab's Edit links.
    const params = new URLSearchParams(value.slice(5));
    return { view: "steps", jobID: "", pipeline: params.get("pipeline") || "", step: params.get("step") || "" };
  }
  if (value === "settings" || value.startsWith("settings/")) {
    const rawPage = value.slice("settings/".length);
    const page = rawPage === "presets" ? "pipelines" : rawPage;
    const allowed = new Set(visibleSettingsPages(role).map(([name]) => name));
    const fallback = defaultSettingsPage(role);
    return { view: "settings", jobID: "", page: settingsPageNames.has(page) && allowed.has(page) ? page : fallback };
  }
  return { view: pages.has(value) ? value : "dashboard", jobID: "" };
}

// redirectFor is the hash a route moved to, or "" when it has not moved. The
// old setup page is now the Settings overview, and #/settings/presets moved to
// #/settings/pipelines.
export function redirectFor(hash, role = "admin") {
  const value = hash.replace(/^#\/?/, "");
  if (value === "setup" || value.startsWith("setup/")) return settingsHref(defaultSettingsPage(role));
  if (value === "settings/presets") return settingsHref("pipelines");
  if (role === "viewer" && value === "new") return "#/jobs";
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
