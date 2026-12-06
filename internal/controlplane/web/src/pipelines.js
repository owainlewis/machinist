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