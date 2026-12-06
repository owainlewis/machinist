// Pure helpers behind the Pipelines tab's step editor: classify a step by the
// factory key that drives it, summarize it for the row label, and rearrange
// the step list immutably.

export function stepKind(step) {
  if (step.gate) return "gate";
  if (step.trigger) return "trigger";
  if (step.agent) return "agent";
  return "shell";
}

export function stepSummary(step) {
  if (step.gate) return step.gate.message || "approval gate";
  if (step.trigger) return step.trigger.preset || step.trigger.pipeline || "downstream job";
  if (step.agent) return step.agent;
  return step.run || "";
}

// copyStep deep-copies a step so reusing one from another pipeline cannot
// alias the source document.
export function copyStep(step) {
  return JSON.parse(JSON.stringify(step));
}

function clamp(index, length) {
  return Math.max(0, Math.min(index, length - 1));
}

// moveStep returns steps with the entry at from moved to to; out-of-range
// indexes leave the list unchanged.
export function moveStep(steps, from, to) {
  if (from < 0 || from >= steps.length || to < 0 || to >= steps.length || from === to) return steps;
  const next = steps.slice();
  const [moved] = next.splice(from, 1);
  next.splice(to, 0, moved);
  return next;
}

// The step kinds the factory accepts, mutually exclusive: a step carries run
// (shell), agent, gate or trigger — never a mix — and gate/trigger steps
// forbid timeout, idle_timeout, harness and model.
export const STEP_KINDS = ["shell", "agent", "gate", "trigger"];

// The harness names the factory accepts; the form offers them as suggestions.
export const KNOWN_HARNESSES = ["pi", "claude", "codex", "agy"];

const GATE_FIELDS = ["message", "timeout", "details"];

// varsToRows flattens a trigger vars map into [{key, value}] rows for the
// editor; rowsToVars is its inverse, dropping rows with an empty key.
export function varsToRows(vars) {
  return Object.entries(vars || {}).map(([key, value]) => ({ key, value: value ?? "" }));
}

export function rowsToVars(rows) {
  const vars = {};
  for (const row of rows || []) {
    const key = (row.key || "").trim();
    if (key) vars[key] = row.value ?? "";
  }
  return vars;
}

// stepEditorState reads every editable field out of a step for the step
// editor form: the flat fields, the step's kind, and gate/trigger sub-fields
// (trigger vars as rows). Missing ones default to empty.
export function stepEditorState(step) {
  return {
    name: step.name || "",
    kind: stepKind(step),
    before: step.before || "",
    after: step.after || "",
    run: step.run || "",
    agent: step.agent || "",
    harness: step.harness || "",
    model: step.model || "",
    timeout: step.timeout || "",
    idle_timeout: step.idle_timeout || "",
    gate: step.gate ? Object.fromEntries(GATE_FIELDS.map(field => [field, step.gate[field] || ""])) : null,
    trigger: step.trigger ? { preset: step.trigger.preset || "", vars: varsToRows(step.trigger.vars) } : null,
  };
}

// applyStepEdits builds the step the form describes. Only the fields the
// chosen kind allows are written — switching kind drops fields the factory
// would reject on the new kind (e.g. agent -> gate drops agent and timeout).
// Emptied fields are dropped so the factory never sees an empty key; a gate
// made explicit by the editor stays even while empty.
export function applyStepEdits(step, edits) {
  const next = {};
  const name = (edits.name ?? "").trim();
  if (name) next.name = name;
  const before = (edits.before ?? "").trim();
  const after = (edits.after ?? "").trim();
  if (before) next.before = before;
  if (after) next.after = after;
  const kind = edits.kind || stepKind(step);
  if (kind === "gate") {
    const gate = {};
    for (const field of GATE_FIELDS) {
      const value = ((edits.gate || {})[field] ?? "").trim();
      if (value) gate[field] = value;
    }
    next.gate = gate;
  } else if (kind === "trigger") {
    const trigger = {};
    const preset = ((edits.trigger || {}).preset ?? "").trim();
    if (preset) trigger.preset = preset;
    const vars = rowsToVars((edits.trigger || {}).vars);
    if (Object.keys(vars).length) trigger.vars = vars;
    if (Object.keys(trigger).length) next.trigger = trigger;
  } else {
    if (kind === "agent") {
      const agent = (edits.agent ?? "").trim();
      if (agent) next.agent = agent;
    } else {
      const run = (edits.run ?? "").trim();
      if (run) next.run = run;
    }
    for (const field of ["harness", "model", "timeout", "idle_timeout"]) {
      const value = (edits[field] ?? "").trim();
      if (value) next[field] = value;
    }
  }
  return next;
}

export function removeStepAt(steps, index) {
  if (index < 0 || index >= steps.length) return steps;
  return steps.filter((_, position) => position !== index);
}

// insertStep adds step at index, clamped into the list so "insert after the
// last step" and "insert at the top" both work.
export function insertStep(steps, index, step) {
  const next = steps.slice();
  next.splice(clamp(index, next.length + 1), 0, copyStep(step));
  return next;
}

// updateStep replaces the entry at index; out-of-range indexes leave the list
// unchanged.
export function updateStep(steps, index, next) {
  if (index < 0 || index >= steps.length) return steps;
  const result = steps.slice();
  result[index] = next;
  return result;
}