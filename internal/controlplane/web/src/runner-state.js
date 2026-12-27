import { formatDuration } from "./jobs.js";

// Runners heartbeat every 30 seconds. Match the server's 90-second window.
const onlineWindowMillis = 90_000;

export function runnerOnline(runner, now = Date.now()) {
  return now - Date.parse(runner.last_contact) < onlineWindowMillis;
}

export function elapsed(since, now = Date.now()) {
  return formatDuration(Math.max(0, now - Date.parse(since)));
}

export function queueLine(queue, now = Date.now()) {
  if (!queue?.waiting) return "";
  const wait = queue.oldest_queued_at ? elapsed(queue.oldest_queued_at, now) : "";
  if (queue.waiting === 1) return wait ? `1 run has waited ${wait} for a runner` : "1 run is waiting for a runner";
  return `${queue.waiting} runs are waiting for a runner${wait ? `, the oldest for ${wait}` : ""}`;
}

export function slotWord(count) {
  return count === 1 ? "slot" : "slots";
}

export function runnerSlots(runner) {
  return runner.slots || 1;
}

export function runnerBusy(runner) {
  return Math.min(runnerSlots(runner), (runner.jobs || []).length);
}

// Offline runners' recorded assignments are not live capacity.
export function fleet(runners, now = Date.now()) {
  const online = runners.filter(runner => runnerOnline(runner, now));
  const slots = online.reduce((total, runner) => total + runnerSlots(runner), 0);
  const busy = online.reduce((total, runner) => total + runnerBusy(runner), 0);
  return { online: online.length, slots, busy };
}

// Every surface reports capacity using the same live snapshot. Available slots
// are fleet-wide, not a promise that a particular pipeline can start.
export function runnerCapacityLine({ runners = [], queue, loaded, error } = {}, now = Date.now()) {
  if (error) return "Runner capacity unavailable.";
  if (!loaded) return "Checking runner capacity…";
  const { online, slots, busy } = fleet(runners, now);
  const available = slots - busy;
  const capacity = !runners.length ? "No runners connected"
    : !online ? `0 of ${runners.length} online, no live runner capacity`
    : `${online} of ${runners.length} online, ${busy} of ${slots} ${slotWord(slots)} busy, ${available} ${slotWord(available)} available`;
  return [capacity, queueLine(queue, now)].filter(Boolean).join(". ");
}
