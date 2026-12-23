import { failureReason, jobState } from "./jobs.js";
import { supportedHarnesses } from "./new-job.js";

// A new job cannot fix a push that GitHub refused because the App lacks a
// permission. The Go code says "GitHub rejected the push: " (internal/ship/push.go,
// PushRejectedError) and then what git printed, which for a missing permission
// is GitHub's own refusal text (see internal/ship/push_test.go).
const pushRejected = "GitHub rejected the push";
const appPermissionRefusals = [
  /refusing to allow a GitHub App/i,
  /without `?workflows`? permission/i,
  /resource not accessible by integration/i,
];

export const unfixableMessage = "A new job would fail the same way: the GitHub App lacks permission to push this change. Fix the App permissions first.";

// unfixableFailure is the tooltip that says why a new job cannot help, or ""
// when the failure is one a new job might get past.
export function unfixableFailure(reason = "") {
  const text = String(reason ?? "");
  if (!text.includes(pushRejected)) return "";
  return appPermissionRefusals.some(pattern => pattern.test(text)) ? unfixableMessage : "";
}

export function retryHref(id) {
  return `#/new?retry=${encodeURIComponent(id)}`;
}

// failedStep is the step the latest failed run stopped on.
export function failedStep(runs = []) {
  const latest = runs[runs.length - 1];
  if (!latest) return "";
  const stages = latest.stages || [];
  return latest.failed_step || stages.find(stage => stage.state === "failed" || stage.state === "timed_out")?.name || "";
}

const maxReason = 2000;

// retryBlock is the marked note appended to the prompt of a retried job.
export function retryBlock({ id, step = "", reason = "" }) {
  let text = String(reason ?? "").trim();
  if (Array.from(text).length > maxReason) text = `${Array.from(text).slice(0, maxReason).join("").trim()}…`;
  const lines = ["---", `Previous attempt failed (job ${id})`];
  if (step) lines.push(`Failed step: ${step}`);
  if (text) lines.push(`Reason: ${text}`);
  lines.push("---");
  return lines.join("\n");
}

export function retryPrompt(original = "", block = "") {
  const base = String(original ?? "").trimEnd();
  return base ? `${base}\n\n${block}` : block;
}

// retryPrefill maps GET /api/v1/tickets/<id> to the New job form. A repository
// or pipeline the form no longer offers is left out, so the form keeps its own
// default instead of holding a value it cannot show.
export function retryPrefill(detail, { repositories = [], pipelines = [] } = {}) {
  const ticket = detail?.ticket;
  if (!ticket?.id || ticket.workstream) return null;
  const entries = detail.entries || [];
  const original = entries.find(entry => entry.kind === "request")?.body || "";
  const failed = jobState(ticket, false) === "failed";
  const prompt = failed
    ? retryPrompt(original, retryBlock({ id: ticket.id, step: failedStep(detail.runs), reason: failureReason(entries) }))
    : original;
  const pipeline = ticket.pipeline || ticket.preset || ticket.agent || "";
  return {
    id: ticket.id,
    repo: repositories.includes(ticket.repo) ? ticket.repo : "",
    baseBranch: ticket.base_branch || "",
    pipeline: pipelines.some(item => item.name === pipeline) ? pipeline : "",
    harness: supportedHarnesses.includes(ticket.harness) ? ticket.harness : "",
    model: ticket.model || "",
    vars: ticket.vars || {},
    prompt,
    unfixable: failed ? unfixableFailure(failureReason(entries)) : "",
  };
}
