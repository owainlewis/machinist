// The UI speaks in job states, distinguishing waiting gates and pr_ready ("Needs you" or "Waiting for CI") from green Done.
export const stateLabels = {
  queued: "Queued",
  running: "Running",
  waiting: "Waiting",
  waiting_for_ci: "Waiting for CI",
  needs_you: "Needs you",
  done: "Done",
  failed: "Failed",
  cancelled: "Cancelled",
};

// isWaitingForCI reports whether a pr_ready ticket is waiting on CI checks to
// auto-merge rather than held for human review. A JSON-encoded ship.Watch with
// an empty or absent hold means Machinist will merge once checks pass.
export function isWaitingForCI(ticket) {
  if (ticket?.state !== "pr_ready" || typeof ticket.shipping !== "string" || !ticket.shipping) return false;
  try {
    const parsed = JSON.parse(ticket.shipping);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return false;
    return !parsed.hold;
  } catch {
    return false;
  }
}

// jobState maps a ticket to its UI state. A working job is running once a
// runner holds it, and queued until then. A waiting job is paused at a human
// approval gate. A pr_ready job waiting on CI checks to auto-merge shows as
// waiting_for_ci; one waiting on a person shows as needs_you rather than green done.
export function jobState(ticket, running = false) {
  switch (ticket?.state) {
    case "working": return running ? "running" : "queued";
    case "waiting": return "waiting";
    case "pr_ready": return isWaitingForCI(ticket) ? "waiting_for_ci" : "needs_you";
    case "done": return "done";
    case "cancelled": return "cancelled";
    default: return "failed";
  }
}

export function isFinished(state) {
  return ["needs_you", "done", "failed", "cancelled"].includes(state);
}

const prStateLabels = { open: "Open", merged: "Merged", closed: "Closed" };

// prState is what Machinist last read about the job's pull request on the forge:
// Open, Merged or Closed. A job from before Machinist tracked it says nothing.
export function prState(ticket) {
  return ticket?.pr_number ? prStateLabels[ticket.pr_state] || "" : "";
}

// prSummary is the pull request's number and state, such as "#12 · Merged".
export function prSummary(ticket) {
  if (!ticket?.pr_number) return "";
  const state = prState(ticket);
  return state ? `#${ticket.pr_number} · ${state}` : `#${ticket.pr_number}`;
}

// noPullRequest is what a job without a pull request shows in its place. One
// still going may open one yet; one that ended never will.
export function noPullRequest(state) {
  return isFinished(state) ? "None" : "None yet";
}

// forge is where the control plane's repositories live, from /api/v1/me.
// Until that arrives, and for an older control plane, it is github.com.
const github = { kind: "github", url: "https://github.com", host: "github.com" };
let forge = github;

export function setForge(site) {
  forge = github;
  if (!site?.url) return;
  try {
    const parsed = new URL(site.url);
    if (parsed.protocol !== "https:" && parsed.protocol !== "http:") return;
    forge = { kind: site.kind || "github", url: site.url.replace(/\/+$/, ""), host: parsed.hostname };
  } catch {
    // An address that does not parse leaves links on github.com.
  }
}

export function forgeName() {
  return forge.kind === "gitea" ? "Gitea" : "GitHub";
}

export function prLink(ticket) {
  if (!ticket?.pr_number) return "";
  const page = forge.kind === "gitea" ? "pulls" : "pull";
  return `${forge.url}/${ticket.repo}/${page}/${ticket.pr_number}`;
}

// The jobs a runner holds now.
export function runningTickets(runners = []) {
  return new Set(runningJobs(runners).keys());
}

// What each running job is doing, by its job ID: the step it is on, when that
// step started, and the last action its agent named.
export function runningJobs(runners = []) {
  return new Map(runners.flatMap(runner => (runner.jobs || []).map(job => [job.ticket_id, job])));
}

// The newest job first, as the run API lists them.
export function newestFirst(tickets = []) {
  return [...tickets].sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at) || (a.id < b.id ? 1 : -1));
}

export function formatDuration(milliseconds) {
  if (!Number.isFinite(milliseconds) || milliseconds < 0) return "";
  const seconds = Math.floor(milliseconds / 1000);
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m ${seconds % 60}s`;
  return `${Math.floor(minutes / 60)}h ${minutes % 60}m`;
}

// The board's columns. Queued jobs run oldest first, so the next to run is on
// top. Running and ended jobs show the latest first. Done holds at most
// boardDoneLimit ended jobs so long history stays in the paginated List view.
export const boardDoneLimit = 20;
export const listPageSize = 50;

export const boardColumns = [
  { key: "queued", label: "Queued" },
  { key: "running", label: "Running" },
  { key: "needs_you", label: "Review" },
  { key: "done", label: "Done" },
];

export function boardOf(tickets = [], running = new Set(), { doneLimit = boardDoneLimit } = {}) {
  const columns = Object.fromEntries(boardColumns.map(column => [column.key, []]));
  for (const ticket of tickets) {
    const state = jobState(ticket, running.has(ticket.id));
    const bucket = state === "waiting_for_ci"
      ? "running"
      : state === "waiting" || state === "needs_you"
        ? "needs_you"
        : state === "queued" || state === "running"
          ? state
          : "done";
    columns[bucket].push({ ticket, state });
  }
  const at = (job, field) => Date.parse(job.ticket[field]) || 0;
  columns.queued.sort((a, b) => at(a, "created_at") - at(b, "created_at"));
  columns.running.sort((a, b) => at(b, "updated_at") - at(a, "updated_at"));
  columns.needs_you.sort((a, b) => at(b, "updated_at") - at(a, "updated_at"));
  columns.done.sort((a, b) => at(b, "updated_at") - at(a, "updated_at"));
  const doneTotal = columns.done.length;
  if (doneLimit > 0 && columns.done.length > doneLimit) {
    columns.done = columns.done.slice(0, doneLimit);
  }
  return { ...columns, doneTotal };
}

// failureReason is why a failed job stopped: the last thing Machinist said on it.
export function failureReason(entries = []) {
  return entries.findLast(entry => entry.kind === "message")?.body || "";
}

// linkParts splits text into plain runs and web links, so the links can be
// clicked. A full stop, comma or bracket at a link's end is left as text.
const linkPattern = /https?:\/\/[^\s<>"]+/g;
export function linkParts(text = "") {
  const parts = [];
  let at = 0;
  for (const match of text.matchAll(linkPattern)) {
    const href = match[0].replace(/[.,;:!?)\]}'"]+$/, "");
    if (match.index > at) parts.push({ text: text.slice(at, match.index) });
    parts.push({ href });
    at = match.index + href.length;
  }
  if (at < text.length) parts.push({ text: text.slice(at) });
  return parts;
}

// Where a job came from, as the API names it: the web app, the run API, a
// schedule, or a tracker such as Linear. A tracker added later shows its own
// name until it gets a label here.
export const sourceLabels = {
  web: "Web",
  api: "API",
  schedule: "Schedule",
  trigger: "Trigger",
  linear: "Linear",
  jira: "Jira",
  github: "GitHub",
  slack: "Slack",
};

const sourceOrder = Object.keys(sourceLabels);

export function sourceLabel(source) {
  if (!source) return "Unknown";
  return sourceLabels[source] || source.charAt(0).toUpperCase() + source.slice(1);
}

// sourceLink is the original issue or message, if the job has one. Only a web
// link is followed, so stored text can never become script.
export function sourceLink(ticket) {
  const link = ticket?.source_url || "";
  return /^https?:\/\//i.test(link) ? link : "";
}

// sourceLinkText names where a job's original lives, for its link: "Open in
// Linear", "Open in GitHub", or the site's own name.
const siteNames = { "linear.app": "Linear", "github.com": "GitHub", "atlassian.net": "Jira", "slack.com": "Slack" };
export function sourceLinkText(link) {
  let host;
  try { host = new URL(link).hostname.replace(/^www\./, ""); } catch { return "Open the original"; }
  if (forge.kind !== "github" && host === forge.host) return `Open in ${forgeName()}`;
  const site = Object.keys(siteNames).find(name => host === name || host.endsWith(`.${name}`));
  return `Open in ${site ? siteNames[site] : host}`;
}

// orderSources deduplicates source names and keeps known ones first in a fixed
// order, so the filter's options do not move about as jobs arrive.
export function orderSources(sources = []) {
  const found = new Set(sources.filter(Boolean));
  const rank = source => sourceOrder.includes(source) ? sourceOrder.indexOf(source) : sourceOrder.length;
  return [...found].sort((a, b) => rank(a) - rank(b) || a.localeCompare(b));
}

// sourcesOf lists the sources the jobs came from, known ones first in a fixed
// order, so the filter's options do not move about as jobs arrive.
export function sourcesOf(tickets = []) {
  return orderSources(tickets.map(ticket => ticket.source));
}

// compareRepos orders repo names by UTF-16 code units, not by locale, so the
// picker lists the same order whichever backend or browser locale is in use.
const compareRepos = (a, b) => (a < b ? -1 : a > b ? 1 : 0);

// reposOf lists the repositories the jobs belong to, sorted so the filter's
// options do not move about as jobs arrive.
export function reposOf(tickets = []) {
  return [...new Set(tickets.map(ticket => ticket.repo).filter(Boolean))].sort(compareRepos);
}

// normalizeRepos keeps the distinct, non-empty repo names from a saved or
// chosen list, sorted so the same choice always makes the same request.
export function normalizeRepos(repos) {
  if (!Array.isArray(repos)) return [];
  return [...new Set(repos.filter(repo => typeof repo === "string" && repo.trim()))].sort(compareRepos);
}

// repoFilterLabel is what the repo filter's button says for the chosen repos.
export function repoFilterLabel(repos = []) {
  if (repos.length === 0) return "All repositories";
  if (repos.length === 1) return repos[0];
  return `${repos.length} repositories`;
}

// The quick filters above the jobs. "Needs a person" covers jobs waiting at a
// human approval gate as well as jobs whose pull request waits for review.
export const quickFilters = [
  { key: "running", label: "Running" },
  { key: "done", label: "Done" },
  { key: "failed", label: "Failed" },
  { key: "needs_person", label: "Needs a person" },
  { key: "cancelled", label: "Cancelled" },
];

const quickFilterStates = {
  running: "running",
  done: "done,pr_ready",
  failed: "failed",
  needs_person: "pr_ready,waiting",
  cancelled: "cancelled",
};

// ticketsPath builds the /api/v1/tickets query for either the capped Board
// view or a paginated List page.
export function ticketsPath({ view = "board", source = "", repos = [], quick = "", page = 0, pageSize = listPageSize, doneLimit = boardDoneLimit } = {}) {
  const params = new URLSearchParams();
  if (source) params.set("source", source);
  for (const repo of repos) if (repo) params.append("repo", repo);
  if (quick && quickFilterStates[quick]) params.set("state", quickFilterStates[quick]);
  if (view === "board") {
    params.set("view", "board");
    params.set("done_limit", String(doneLimit));
  } else {
    params.set("limit", String(pageSize));
    params.set("offset", String(Math.max(0, page) * pageSize));
  }
  return `/api/v1/tickets?${params.toString()}`;
}

// paginationOf computes 1-based page numbers, item bounds, and button states
// for a paginated list response.
export function paginationOf({ total = 0, offset = 0, count = 0, pageSize = listPageSize, hasMore } = {}) {
  const safeSize = Math.max(1, pageSize);
  const safeOffset = Math.max(0, offset);
  const totalPages = Math.max(1, Math.ceil(total / safeSize));
  const page = Math.min(totalPages, Math.floor(safeOffset / safeSize) + 1);
  const start = count === 0 ? 0 : safeOffset + 1;
  const end = safeOffset + count;
  const hasPrev = safeOffset > 0;
  const hasNext = typeof hasMore === "boolean" ? hasMore : end < total;
  return { page, totalPages, start, end, total, hasPrev, hasNext };
}

export function matchesQuick(ticket, running, quick) {
  if (!quick) return true;
  if (quick === "needs_person") return ticket.state === "pr_ready" || ticket.state === "waiting";
  if (quick === "done") return ticket.state === "done" || ticket.state === "pr_ready";
  return jobState(ticket, running) === quick;
}

// filterJobs keeps the jobs from one source, in any of the chosen repos, in one
// quick filter. Each may be empty, which keeps every job.
export function filterJobs(tickets = [], { source = "", repos = [], quick = "" } = {}, running = new Set()) {
  return tickets.filter(ticket => (!source || ticket.source === source) && (repos.length === 0 || repos.includes(ticket.repo)) && matchesQuick(ticket, running.has(ticket.id), quick));
}

// quickCounts counts the jobs in each quick filter, within a source and the
// chosen repos.
export function quickCounts(tickets = [], source = "", running = new Set(), repos = []) {
  const counts = Object.fromEntries(quickFilters.map(({ key }) => [key, 0]));
  for (const ticket of filterJobs(tickets, { source, repos }, running)) {
    for (const { key } of quickFilters) if (matchesQuick(ticket, running.has(ticket.id), key)) counts[key]++;
  }
  return counts;
}

// prChip is what a job's pull request chip shows: its number, its state on
// the forge, and where it links. A job without a pull request has none.
export function prChip(ticket) {
  if (!ticket?.pr_number) return null;
  const state = prStateLabels[ticket.pr_state] ? ticket.pr_state : "";
  return { number: ticket.pr_number, state, label: prState(ticket), href: prLink(ticket) };
}

const mergeGateRiskLabels = {
  low: "Low",
  medium: "Medium",
  high: "High",
};

const mergeGateDecisionLabels = {
  approve: "Approved",
  human_review: "Human review",
};

// mergeGateRisk returns the normalized risk level and display label when the
// ticket carries a known merge-gate risk ("low", "medium", or "high").
export function mergeGateRisk(ticket) {
  const level = typeof ticket?.merge_gate_risk === "string" ? ticket.merge_gate_risk.trim().toLowerCase() : "";
  if (!mergeGateRiskLabels[level]) return null;
  return { level, label: mergeGateRiskLabels[level] };
}

// mergeGateDecision returns the normalized decision value and display label
// when the ticket carries a known merge-gate decision ("approve" or "human_review").
export function mergeGateDecision(ticket) {
  const value = typeof ticket?.merge_gate_decision === "string" ? ticket.merge_gate_decision.trim().toLowerCase() : "";
  if (!mergeGateDecisionLabels[value]) return null;
  return { value, label: mergeGateDecisionLabels[value] };
}

// mergeGate returns the structured merge-gate verdict on a ticket, or null when
// no merge-gate fields are present.
export function mergeGate(ticket) {
  const decision = mergeGateDecision(ticket);
  const risk = mergeGateRisk(ticket);
  const reason = typeof ticket?.merge_gate_reason === "string" ? ticket.merge_gate_reason.trim() : "";
  if (!decision && !risk && !reason) return null;
  return { decision, risk, reason };
}
