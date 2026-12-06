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

// The flat fields the per-step edit form edits. gate and trigger are edited
// through their own sub-fields (see stepEditorState/applyStepEdits); trigger
// vars round-trip untouched because the factory rejects unknown or malformed
// keys.
export const EDITABLE_STEP_FIELDS = ["run", "agent", "harness", "model", "timeout", "idle_timeout", "before", "after"];

// The harness names the factory accepts; the form offers them as suggestions.
export const KNOWN_HARNESSES = ["pi", "claude", "codex", "agy"];

const GATE_FIELDS = ["message", "timeout", "details"];

// stepEditorState reads the editable fields out of a step for the edit form,
// defaulting missing ones to empty strings. gate/trigger sub-fields only
// appear when the step has them.
export function stepEditorState(step) {
  const state = { name: step.name || "" };
  for (const field of EDITABLE_STEP_FIELDS) state[field] = step[field] || "";
  if (step.gate) state.gate = Object.fromEntries(GATE_FIELDS.map(field => [field, step.gate[field] || ""]));
  if (step.trigger) state.trigger = { preset: step.trigger.preset || "" };
  return state;
}

// applyStepEdits returns a copy of step with the trimmed edit values applied;
// emptied fields are dropped so the factory never sees an empty key. Keys the
// form does not edit (trigger vars, ...) carry over as-is.
export function applyStepEdits(step, edits) {
  const next = copyStep(step);
  for (const field of ["name", ...EDITABLE_STEP_FIELDS]) {
    const value = (edits[field] ?? "").trim();
    if (value) next[field] = value;
    else delete next[field];
  }
  if (step.gate && edits.gate) {
    const gate = {};
    for (const field of GATE_FIELDS) {
      const value = (edits.gate[field] ?? "").trim();
      if (value) gate[field] = value;
    }
    if (Object.keys(gate).length) next.gate = gate;
    else delete next.gate;
  }
  if (step.trigger && edits.trigger) {
    const trigger = { ...next.trigger };
    const preset = (edits.trigger.preset ?? "").trim();
    if (preset) trigger.preset = preset;
    else delete trigger.preset;
    if (Object.keys(trigger).length) next.trigger = trigger;
    else delete next.trigger;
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