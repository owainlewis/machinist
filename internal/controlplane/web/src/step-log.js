import { formatTokens } from "./dashboard.js";
import { formatDuration } from "./jobs.js";

// A step keeps the end of its output, which is where a failure shows.
export const outputLimit = 64 * 1024;

// A step begins at step.started. Runs from before the steps runner marked
// their stages with stage.started and "name=<name> kind=<kind>".
function stepName(event) {
  if (event.type === "step.started") return /^name=(.*)$/.exec(event.message || "")?.[1] || "step";
  if (event.type === "stage.started") return /^name=(.*) kind=\w+$/.exec(event.message || "")?.[1] || "stage";
  return null;
}

// steps turns a run's events into its steps, in the order they ran, with what
// each one printed. stages, from the finished run, adds each step's result.
// While the run is going, the last step that started is the one running.
export function steps(events = [], stages = [], runStatus = "") {
  const found = [];
  const decoders = new Map();
  let current = null;
  for (const event of events) {
    const name = stepName(event);
    if (name !== null) {
      current = { name, output: "", started_at: event.time };
      found.push(current);
      decoders.clear();
      continue;
    }
    if (!current || event.type !== "process.output" || event.encoding !== "base64") continue;
    try {
      const stream = event.stream || "stdout";
      if (!decoders.has(stream)) decoders.set(stream, new TextDecoder());
      const bytes = Uint8Array.from(atob(event.data), char => char.charCodeAt(0));
      current.output = (current.output + decoders.get(stream).decode(bytes, { stream: true })).slice(-outputLimit);
    } catch { /* One malformed chunk does not hide the rest. */ }
  }
  const going = runStatus === "running" || runStatus === "queued";
  const started = new Map(found.map(step => [step.name, step]));
  const named = stages.length ? stages : found.map(step => ({ name: step.name }));
  return named.map((stage, index) => {
    const step = started.get(stage.name) || { name: stage.name, output: "" };
    let state = stage.state;
    if (!state) state = going && index === named.length - 1 ? "running" : going ? "succeeded" : "unknown";
    const result = { ...step, kind: stage.kind || "", state, outcome: stage.outcome || "", duration_millis: stage.duration_millis, error: stage.error || "", tokens: stage.tokens, cost: stage.cost, cost_unknown: !!stage.cost_unknown };
    // Only a recorded result of a step that ran says which agents ran. A state
    // inferred while the run goes, or a skip, leaves agents unset, so the
    // pipeline shows the planned ones.
    if (stage.state && stage.state !== "skipped") result.agents = stage.agents || [];
    return result;
  });
}

// actionPrefix starts every line machinist agent-log writes for an action.
export const actionPrefix = "▸ ";

// latestAction is the last action a step's output names, without the prefix.
export function latestAction(output = "") {
  const lines = output.split("\n");
  for (let index = lines.length - 1; index >= 0; index -= 1) {
    if (lines[index].startsWith(actionPrefix)) return lines[index].slice(actionPrefix.length).trim();
  }
  return "";
}

// pollEvents says whether a run can still send events.
export function pollEvents(run) {
  return ["queued", "running"].includes(run?.status) || (run?.status === "cancelled" && !run?.ended_at);
}

// pipeline is the job's steps as a graph shows them: every step of the preset,
// in order, with what the latest run says about each. Steps the run has not
// reached are pending while it goes, and skipped once it has ended. A run of an
// older preset shows its own steps.
//
// Each step names its agents: the ones the run recorded for it, even none, and
// otherwise the ones the preset says it runs.
export function pipeline(presetSteps = [], ran = [], runStatus = "") {
  const going = !runStatus || runStatus === "running" || runStatus === "queued" || runStatus === "waiting";
  const preset = presetSteps.map(step => typeof step === "string" ? { name: step, agents: [] } : { name: step.name, agents: step.agents || [] });
  const planned = new Map(preset.map(step => [step.name, step.agents]));
  const seen = new Map(ran.map(step => [step.name, step]));
  const names = ran.length && ran.some(step => !planned.has(step.name)) ? ran.map(step => step.name) : preset.length ? preset.map(step => step.name) : ran.map(step => step.name);
  return names.map(name => {
    const step = seen.get(name) || { name, output: "", error: "", state: going ? "pending" : "skipped" };
    return { ...step, agentSource: Array.isArray(step.agents) ? "recorded" : "planned", agents: Array.isArray(step.agents) ? step.agents : planned.get(name) || [] };
  });
}

// stepTime is how long a step took, or, while it runs, how long it has run.
export function stepTime(step, now = Date.now()) {
  if (["waiting", "approved", "denied"].includes(step.state)) return "";
  if ((step.state === "timed_out" || step.state === "cancelled") && (step.kind === "gate" || !step.duration_millis)) return "";
  if (step.state === "running" && step.started_at) return formatDuration(now - Date.parse(step.started_at));
  return step.duration_millis != null ? formatDuration(step.duration_millis) : "";
}

// groupExecutions collapses gate-paused runs (status === "waiting") together
// with their approved continuation runs (resume_from_step set) into one
// logical execution, including across multi-gate pipelines. Genuine retries
// (after failed, succeeded, or cancelled runs, or full reruns without
// resume_from_step) remain separate attempts.
export function groupExecutions(runs = []) {
  const groups = [];
  for (const run of runs) {
    const current = groups[groups.length - 1];
    const previous = current?.runs[current.runs.length - 1];
    if (previous && previous.status === "waiting" && run.resume_from_step) {
      current.runs.push(run);
    } else {
      groups.push({ number: groups.length + 1, runs: [run] });
    }
  }
  return groups;
}

// executionDuration adds up active run time across all runs in one logical
// execution, excluding idle wait time spent paused at approval gates.
export function executionDuration(runs = [], now = Date.now()) {
  let total = 0;
  let hasAny = false;
  for (const run of runs) {
    if (!run?.started_at) continue;
    const start = Date.parse(run.started_at);
    const end = run.ended_at ? Date.parse(run.ended_at) : now;
    if (!Number.isFinite(start) || !Number.isFinite(end)) continue;
    total += Math.max(0, end - start);
    hasAny = true;
  }
  return hasAny ? formatDuration(total) : "";
}

function parseGateApprovalEntry(entry) {
  if (entry?.kind !== "comment" || typeof entry.body !== "string") return null;
  const trimmed = entry.body.trim();
  const named = /^Approved gate "([^"]+)"(?:\.|:\s*([\s\S]*))$/.exec(trimmed);
  if (named) {
    return { step: named[1], decided_by: entry.author || "", reason: (named[2] || "").trim(), time: Date.parse(entry.created_at) };
  }
  const generic = /^Approved gate(?:\.|:\s*([\s\S]*))$/.exec(trimmed);
  if (generic) {
    return { step: "", decided_by: entry.author || "", reason: (generic[1] || "").trim(), time: Date.parse(entry.created_at) };
  }
  return null;
}

function parseGateOutcomeEntry(entry) {
  if (entry?.kind !== "message" || typeof entry.body !== "string") return null;
  const trimmed = entry.body.trim();
  if (/^Gate timed out(?:\.| after )/.test(trimmed)) {
    return { state: "timed_out", decided_by: "", reason: "", time: Date.parse(entry.created_at) };
  }
  const deniedByWithReason = /^Denied by ([^:]+):\s*([\s\S]*)$/.exec(trimmed);
  if (deniedByWithReason) {
    return { state: "denied", decided_by: deniedByWithReason[1].trim(), reason: deniedByWithReason[2].trim(), time: Date.parse(entry.created_at) };
  }
  const deniedBy = /^Denied by (.+)\.$/.exec(trimmed);
  if (deniedBy) {
    return { state: "denied", decided_by: deniedBy[1].trim(), reason: "", time: Date.parse(entry.created_at) };
  }
  const denied = /^Denied(?:\.|:\s*([\s\S]*))$/.exec(trimmed);
  if (denied) {
    return { state: "denied", decided_by: "", reason: (denied[1] || "").trim(), time: Date.parse(entry.created_at) };
  }
  return null;
}

function pickEntryInWindow(candidates, afterTime, beforeTime) {
  if (!candidates.length) return null;
  const bounded = candidates.filter(item => {
    if (!Number.isFinite(item.time)) return true;
    if (Number.isFinite(afterTime) && item.time < afterTime - 1000) return false;
    if (Number.isFinite(beforeTime) && item.time > beforeTime + 1000) return false;
    return true;
  });
  return bounded[0] || null;
}

function resolveGateDecision(stepName, { continued, isLatest, isLastGateInGroup, ticket, entries, runEndedAt, nextBoundaryAt }) {
  const afterTime = Date.parse(runEndedAt || "");
  const beforeTime = Date.parse(nextBoundaryAt || "");
  if (continued) {
    const approvals = entries.map(parseGateApprovalEntry).filter(Boolean);
    const named = approvals.filter(item => item.step === stepName);
    const match = pickEntryInWindow(named.length ? named : approvals.filter(item => !item.step), afterTime, beforeTime);
    if (match) {
      return { state: "approved", decided_by: match.decided_by, reason: match.reason };
    }
    if (isLatest && isLastGateInGroup && ticket?.gate?.decision === "approved") {
      return { state: "approved", decided_by: ticket.gate.decided_by || "", reason: ticket.gate.reason || "" };
    }
    return { state: "approved", decided_by: "", reason: "" };
  }

  if (isLatest) {
    if (ticket?.state === "waiting") {
      return { state: "waiting", decided_by: "", reason: "" };
    }
    if (ticket?.gate?.decision === "approved") {
      return { state: "approved", decided_by: ticket.gate.decided_by || "", reason: ticket.gate.reason || "" };
    }
    if (ticket?.gate?.decision === "denied") {
      return { state: "denied", decided_by: ticket.gate.decided_by || "", reason: ticket.gate.reason || "" };
    }
    if (ticket?.gate?.decision === "timed_out") {
      return { state: "timed_out", decided_by: "", reason: "" };
    }
    return { state: "cancelled", decided_by: "", reason: "" };
  }

  const outcomes = entries.map(parseGateOutcomeEntry).filter(Boolean);
  const match = pickEntryInWindow(outcomes, afterTime, beforeTime);
  if (match) {
    return { state: match.state, decided_by: match.decided_by, reason: match.reason };
  }
  return { state: "cancelled", decided_by: "", reason: "" };
}

// gateDecisionNote formats an approver/denier and optional reason for display
// beside a decided gate step.
export function gateDecisionNote(step) {
  if (!step) return "";
  const parts = [];
  if (step.decided_by) parts.push(`by ${step.decided_by}`);
  if (step.reason) parts.push(step.reason);
  return parts.join(" · ");
}

// stitchExecution combines one logical execution's runs (a single run, or a
// gate-paused run plus its approved continuation runs) into one unified step
// list, resolving gate decisions and tucking behind-the-scenes resumed
// checkout output into restore metadata attached to each approved gate.
export function stitchExecution(runs = [], eventsByRun = {}, { ticket = null, entries = [], isLatest = false, nextExecutionStartedAt = "" } = {}) {
  if (!runs.length) return { list: [], restores: [], activeRestore: null, status: "" };

  const order = [];
  const byName = new Map();
  const restoresByGate = new Map();
  const orphanRestores = [];
  let lastGateName = "";
  let lastResolvedGateState = "";

  const put = step => {
    if (!byName.has(step.name)) order.push(step.name);
    byName.set(step.name, step);
  };

  for (let index = 0; index < runs.length; index += 1) {
    const run = runs[index];
    const isContinuation = index > 0 && Boolean(run.resume_from_step);
    const isLast = index === runs.length - 1;
    const isLastGateInGroup = !runs.slice(index + 1).some(later => later.status === "waiting");
    const nextBoundaryAt = !isLast ? (runs[index + 1].started_at || "") : nextExecutionStartedAt;
    const runEvents = eventsByRun[run.id] || [];
    // Keep each step's owning run, including across gate continuations. A
    // skipped or pending step has no execution attribution.
    const runSteps = steps(runEvents, run.stages || [], run.status).map(step =>
      step.state !== "skipped" && step.state !== "pending"
        ? { ...step, executionRecorded: true, runner: run.runner || "" }
        : step);

    if (isContinuation) {
      const checkoutStep = runSteps.find(step => step.name === "checkout");
      if (checkoutStep && byName.has("checkout")) {
        const restore = {
          run_id: run.id,
          runner: run.runner || "",
          after_gate: lastGateName,
          resume_from_step: run.resume_from_step,
          state: checkoutStep.state,
          duration_millis: checkoutStep.duration_millis,
          started_at: checkoutStep.started_at,
          output: checkoutStep.output || "",
          error: checkoutStep.error || "",
        };
        const resumeStage = (run.stages || []).find(stage => stage.name === run.resume_from_step);
        if (run.status === "failed" && restore.state === "succeeded" && run.failed_step === run.resume_from_step && resumeStage?.state === "skipped") {
          restore.state = "failed";
          restore.error = restore.error || run.report?.summary || "Failed to restore workspace checkpoint";
        }
        if (lastGateName && byName.has(lastGateName)) {
          restoresByGate.set(lastGateName, restore);
        } else {
          orphanRestores.push(restore);
        }
      }

      for (const step of runSteps) {
        if (step.name === "checkout" && byName.has("checkout")) continue;
        if (step.state === "skipped" && step.outcome === "resumed") continue;
        if (step.state === "skipped") {
          const existing = byName.get(step.name);
          if (existing && (existing.state === "succeeded" || existing.state === "approved")) continue;
        }
        if (step.state === "waiting") {
          const decision = resolveGateDecision(step.name, {
            continued: !isLast,
            isLatest,
            isLastGateInGroup,
            ticket,
            entries,
            runEndedAt: run.ended_at,
            nextBoundaryAt,
          });
          lastGateName = step.name;
          lastResolvedGateState = decision.state;
          put({ ...step, kind: "gate", state: decision.state, decided_by: decision.decided_by, reason: decision.reason });
        } else {
          put(step);
        }
      }

      if (isLast && (run.status === "queued" || run.status === "running") && !(run.stages && run.stages.length)) {
        const gateIndex = lastGateName ? order.indexOf(lastGateName) : -1;
        for (let pos = gateIndex + 1; pos < order.length; pos += 1) {
          const existing = byName.get(order[pos]);
          if (existing && existing.state === "skipped") {
            byName.set(order[pos], { ...existing, state: "pending" });
          }
        }
      }
    } else {
      for (const step of runSteps) {
        if (step.state === "waiting") {
          const decision = resolveGateDecision(step.name, {
            continued: !isLast,
            isLatest,
            isLastGateInGroup,
            ticket,
            entries,
            runEndedAt: run.ended_at,
            nextBoundaryAt,
          });
          lastGateName = step.name;
          lastResolvedGateState = decision.state;
          put({ ...step, kind: "gate", state: decision.state, decided_by: decision.decided_by, reason: decision.reason });
        } else {
          put(step);
        }
      }
    }
  }

  const lastRun = runs[runs.length - 1];
  const resumingAfterGate = lastResolvedGateState === "approved" && ticket?.state === "working";
  if (lastRun.status === "waiting" && (lastResolvedGateState === "waiting" || resumingAfterGate)) {
    const gateIndex = lastGateName ? order.indexOf(lastGateName) : -1;
    for (let pos = gateIndex + 1; pos < order.length; pos += 1) {
      const existing = byName.get(order[pos]);
      if (existing && existing.state === "skipped" && !existing.outcome) {
        byName.set(order[pos], { ...existing, state: "pending" });
      }
    }
  }

  const restores = [];
  const list = order.map(name => {
    const step = byName.get(name);
    const restore = restoresByGate.get(name);
    if (restore) {
      restores.push(restore);
      return { ...step, restore };
    }
    return step;
  });
  for (const restore of orphanRestores) restores.push(restore);

  const activeRestore = lastRun.status === "running"
    ? restores.find(restore => restore.run_id === lastRun.id && restore.state === "running") || null
    : null;

  let status = lastRun.status;
  if (lastRun.status === "waiting") {
    if (lastResolvedGateState === "waiting") status = "waiting";
    else if (resumingAfterGate) status = "queued";
    else if (lastResolvedGateState === "denied") status = "denied";
    else if (lastResolvedGateState === "timed_out") status = "timed_out";
    else status = "cancelled";
  }

  return { list, restores, orphanRestores, activeRestore, status };
}

// spend says what a step or a run spent: its tokens and cost. A harness that
// reports no cost leaves it unknown, so a known part is marked with a plus and
// no cost at all says so, instead of reading as free.
export function spend({ tokens, cost, cost_unknown: unknown } = {}) {
  const parts = [];
  if (tokens) parts.push(`${formatTokens(tokens)} tokens`);
  if (cost != null) parts.push(`$${cost.toFixed(2)}${unknown ? "+" : ""}`);
  else if (unknown) parts.push("cost not reported");
  return parts.join(" · ");
}

// runSpend adds up the spend of a run's steps.
export function runSpend(stages = []) {
  let tokens = 0, cost = null, unknown = false;
  for (const stage of stages) {
    tokens += stage.tokens || 0;
    if (stage.cost != null) cost = (cost || 0) + stage.cost;
    unknown ||= !!stage.cost_unknown;
  }
  return spend({ tokens, cost, cost_unknown: unknown });
}

// spendTitle explains a cost that leaves part of the spend out.
export function spendTitle(unknown) {
  return unknown ? "An agent here reports no cost, so its spend is not counted" : undefined;
}

// noStepsNote is what a run with no steps to show says. Its events may still
// be loading. Once they have loaded, a finished run with none never ran a step.
export function noStepsNote(runStatus, loaded) {
  if (runStatus === "queued") return "No step has started.";
  if (!loaded) return "Loading steps";
  return runStatus === "running" ? "No step has started." : "No steps ran.";
}
