import { harnessLabel } from "./agents.js";
import { automationHarnesses } from "./automations.js";

export const supportedHarnesses = automationHarnesses;

const modelPlaceholders = {
  agy: "Harness default (e.g. gemini-4-neon-high)",
  claude: "Harness default (e.g. sonnet, opus, haiku)",
  codex: "Harness default (e.g. gpt-5-codex, gpt-5)",
  opencode: "Harness default (e.g. provider/model)",
  pi: "Harness default (e.g. claude-sonnet-4-5)",
};

export function harnessOptionLabel(name, onlineHarnesses = new Set()) {
  const label = harnessLabel(name);
  if (onlineHarnesses.size > 0 && !onlineHarnesses.has(name)) return `${label} (no online runner)`;
  return label;
}

export function modelPlaceholder(harness = "") {
  return modelPlaceholders[String(harness ?? "").trim()] || "Pipeline / harness default";
}

// randomHex uses getRandomValues, which works on plain http too. randomUUID
// needs a secure context, and a control plane on a LAN address is not one.
function randomHex() {
  const bytes = globalThis.crypto.getRandomValues(new Uint8Array(16));
  return Array.from(bytes, byte => byte.toString(16).padStart(2, "0")).join("");
}

// The run API takes a key so a retried request starts one job, not two.
export function newJobKey(random = randomHex) {
  return `ui-${random()}`;
}

function normalizedKeyFields(body) {
  if (!body || typeof body !== "object") return body;
  const normalized = {};
  for (const [name, value] of Object.entries(body)) {
    if (name === "harness" || name === "model" || name === "base_branch") {
      const trimmed = String(value ?? "").trim();
      if (trimmed) normalized[name] = trimmed;
      continue;
    }
    normalized[name] = value;
  }
  return normalized;
}

// keyFor keeps one key for one request. A retry of the same fields reuses the
// last key, so a lost response cannot start a second job. Edited fields get a
// new key, because the run API would answer an old key with the old job.
export function keyFor(last, body, make = newJobKey) {
  const fields = JSON.stringify(normalizedKeyFields(body));
  if (last && last.fields === fields) return last;
  return { key: make(), fields };
}

// pipelineInputs returns a pipeline's declared inputs in alphabetical order.
export function pipelineInputs(pipeline) {
  const declared = pipeline?.inputs;
  if (!declared || typeof declared !== "object") return [];
  return Object.entries(declared)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([name, spec]) => ({
      name,
      description: spec?.description || "",
      default: spec?.default,
      required: spec?.default === undefined || spec?.default === null,
    }));
}

// initialInputValues builds the initial input map for a pipeline, applying saved
// overrides when present and falling back to each declared default.
export function initialInputValues(pipeline, saved = null) {
  const values = {};
  for (const item of pipelineInputs(pipeline)) {
    if (saved && Object.prototype.hasOwnProperty.call(saved, item.name) && saved[item.name] !== undefined && saved[item.name] !== null) {
      values[item.name] = String(saved[item.name]);
    } else {
      values[item.name] = item.default ?? "";
    }
  }
  return values;
}

// runRequest is the body of POST /machinist/run for what the form holds.
export function runRequest({ key, pipeline, preset, repo, baseBranch = "", base_branch = "", prompt, inputs, pipelineInputs: declared, presetInputs: legacyDeclared, harness = "", model = "" }) {
  const selectedPipeline = pipeline ?? preset;
  const declaredInputs = declared ?? legacyDeclared;
  const vars = { repo };
  if (Array.isArray(declaredInputs) && declaredInputs.length > 0) {
    for (const item of declaredInputs) {
      const hasValue = inputs && Object.prototype.hasOwnProperty.call(inputs, item.name);
      vars[item.name] = hasValue ? String(inputs[item.name] ?? "") : (item.default ?? "");
    }
  } else if (inputs && typeof inputs === "object") {
    for (const [name, value] of Object.entries(inputs)) {
      if (name !== "repo" && value !== undefined && value !== null) vars[name] = String(value);
    }
  }
  const body = { key, pipeline: selectedPipeline, vars, prompt: prompt.trim() };
  const trimmedBaseBranch = String(baseBranch || base_branch || "").trim();
  const trimmedHarness = String(harness ?? "").trim();
  const trimmedModel = String(model ?? "").trim();
  if (trimmedBaseBranch) body.base_branch = trimmedBaseBranch;
  if (trimmedHarness) body.harness = trimmedHarness;
  if (trimmedModel) body.model = trimmedModel;
  return body;
}

// The form can start a job once it has a pipeline, a repository, a prompt, and
// every required pipeline input.
export function canStart({ pipeline, preset, repo, prompt, inputs = {}, pipelineInputs: declared, presetInputs: legacyDeclared }) {
  const selectedPipeline = pipeline ?? preset;
  const declaredInputs = declared ?? legacyDeclared ?? [];
  if (!selectedPipeline || !repo || !prompt.trim()) return false;
  for (const item of declaredInputs) {
    if (item.required && !String(inputs?.[item.name] ?? "").trim()) return false;
  }
  return true;
}

// The pipeline to show first: the configured default, or else the first.
export function initialPipeline(pipelines, preferred) {
  if (pipelines.some(pipeline => pipeline.name === preferred)) return preferred;
  return pipelines[0]?.name || "";
}

const runnerOnlineWindowMillis = 90_000;

// hasOnlineRunner reports whether at least one runner has contacted the
// control plane within the 90-second online window.
export function hasOnlineRunner(runners = [], now = Date.now()) {
  return (runners || []).some(runner => {
    const seen = Date.parse(runner?.last_contact);
    return Number.isFinite(seen) && now - seen < runnerOnlineWindowMillis;
  });
}

// The first line of the prompt becomes the job's title, as the server does it.
export function titleOf(prompt, limit = 80) {
  const line = prompt.trim().split("\n")[0].trim();
  const characters = Array.from(line);
  return characters.length <= limit ? line : `${characters.slice(0, limit - 1).join("").trim()}…`;
}
