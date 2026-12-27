// The setup checklist's words, kept apart from the page so they can be tested.

// missingSteps lists the required checks that fail.
export function missingSteps(setup) {
  return (setup?.checks || []).filter(check => check.required && !check.ok);
}

// Setup checks report configuration, not available execution slots.
function requiredChecks(setup) {
  return (setup?.checks || []).filter(check => check.required);
}

export function setupComplete(setup) {
  const required = requiredChecks(setup);
  return required.length > 0 && required.every(check => check.ok === true) && setup?.ready !== false;
}

export function setupLine(setup) {
  const required = requiredChecks(setup);
  if (!required.length) return "Setup checks are unavailable.";
  const done = required.filter(check => check.ok === true).length;
  if (setupComplete(setup)) return "Required setup checks passed.";
  return `${done} of ${required.length} required steps are done.`;
}

// repoName turns what a person typed or pasted into owner/name. It returns ""
// when the text is not a repository.
export function repoName(text) {
  const value = text.trim().replace(/^https?:\/\/github\.com\//i, "").replace(/\.git$/i, "").replace(/\/+$/, "");
  return !value.includes("..") && /^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}\/(?:[A-Za-z0-9][A-Za-z0-9_.-]{0,99}|\.github)$/.test(value) ? value : "";
}

// shouldOpenSetup is true when someone opens the app at its start page and a
// required step is missing, so a new install starts on the Settings overview.
export function shouldOpenSetup(setup, hash) {
  return missingSteps(setup).length > 0 && ["", "#", "#/", "#/dashboard"].includes(hash);
}

// factoryUpdates lists shipped factory files that are out of date or missing.
export function factoryUpdates(setup) {
  return setup?.factory_updates || [];
}

// settingsNeedAttention is true when a required setup step is missing or
// shipped factory files are out of date.
export function settingsNeedAttention(setup) {
  return missingSteps(setup).length > 0 || factoryUpdates(setup).length > 0;
}
