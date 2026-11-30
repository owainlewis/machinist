import React, { useCallback, useEffect, useRef, useState } from "react";
import { Check, Copy, KeyRound, LoaderCircle, Server, Trash2 } from "lucide-react";
import { api, SignedOutError } from "./api.js";
import { AgentBadges } from "./agent-badge.jsx";
import { harnessLabel, harnessList, labelList } from "./agents.js";
import { HarnessMark } from "./harness-mark.jsx";
import { relativeTime } from "./display.jsx";
import { formatDuration } from "./jobs.js";
import { jobHref } from "./routes.js";
import { Button } from "@/components/ui/button";
import { ErrorBanner } from "@/components/ui/error-banner";
import { copyText } from "@/lib/clipboard";

// A runner sends a heartbeat every 30 seconds while it is running work.
const onlineWindowMillis = 90_000;
const kinds = { local: "Local", kubernetes: "Kubernetes", docker: "Docker" };

export function runnerConfigSnippet(origin) {
  const controlPlane = origin && origin !== "null" ? origin : "http://localhost:7331";
  return [
    `control_plane: ${controlPlane}`,
    "token_file: .machinist/runner.token",
    "slots: 2",
    "env: [ANTHROPIC_API_KEY]",
  ].join("\n");
}

export const runnerStartCommand = "machinist runner start";

export function runnerKindLabel(kind) {
  if (!kind) return "";
  if (kinds[kind]) return kinds[kind];
  if (kind.startsWith("docker (") && kind.endsWith(")")) {
    return "Docker" + kind.slice("docker".length);
  }
  return "";
}

// runnerHarnesses is the agent harnesses a runner reported, without the steps
// every runner runs.
export function runnerHarnesses(runner) {
  return (runner.harnesses || []).filter(name => name !== "steps");
}

// runnerLabels is the host labels a runner advertised in runner.yaml.
export function runnerLabels(runner) {
  return runner.labels || [];
}

export function runnerOnline(runner, now = Date.now()) {
  return now - Date.parse(runner.last_contact) < onlineWindowMillis;
}

export function elapsed(since, now = Date.now()) {
  return formatDuration(Math.max(0, now - Date.parse(since)));
}

// Runs wait when no runner has a free slot for them.
export function queueLine(queue, now = Date.now()) {
  if (!queue?.waiting) return "";
  const wait = queue.oldest_queued_at ? elapsed(queue.oldest_queued_at, now) : "";
  if (queue.waiting === 1) return wait ? `1 run has waited ${wait} for a runner` : "1 run is waiting for a runner";
  return `${queue.waiting} runs are waiting for a runner${wait ? `, the oldest for ${wait}` : ""}`;
}

// harnessWaits says which queued runs no online runner can take, because none
// has the harnesses or host labels they require.
export function harnessWaits(queue) {
  return (queue?.blocked || []).map(wait => {
    const parts = [];
    if (wait.harnesses?.length) parts.push(harnessList(wait.harnesses));
    if (wait.labels?.length) parts.push(labelList(wait.labels));
    return `${wait.waiting === 1 ? "1 run is" : `${wait.waiting} runs are`} waiting for a runner with ${parts.join(" and ")}`;
  });
}

// missingHarnesses lists, once each, the harnesses queued runs wait for.
export function missingHarnesses(queue) {
  return [...new Set((queue?.blocked || []).flatMap(wait => wait.harnesses || []))];
}

// missingLabels lists, once each, the host labels queued runs wait for.
export function missingLabels(queue) {
  return [...new Set((queue?.blocked || []).flatMap(wait => wait.labels || []))];
}

// A runner can be removed while it is out of contact and holds no job. One
// that asks for work again comes back.
export function removable(runner, now = Date.now()) {
  return !runnerOnline(runner, now) && !(runner.jobs || []).length;
}

// Waiting runs cannot start while no runner is making contact.
export function stalled(runners, queue, now = Date.now()) {
  return Boolean(queue?.waiting) && !runners.some(runner => runnerOnline(runner, now));
}

export function slotWord(count) {
  return count === 1 ? "slot" : "slots";
}

// What the runners in contact can hold, and what they hold now.
export function fleet(runners, now = Date.now()) {
  const online = runners.filter(runner => runnerOnline(runner, now));
  return {
    online: online.length,
    slots: online.reduce((total, runner) => total + (runner.slots || 1), 0),
    busy: online.reduce((total, runner) => total + (runner.jobs || []).length, 0),
  };
}

function fleetSummary(runners, now = Date.now()) {
  const { online, slots, busy } = fleet(runners, now);
  return `${online} of ${runners.length} online, ${busy} of ${slots} ${slotWord(slots)} busy`;
}

// SlotMeter draws one segment per slot, lit while a job holds it. A large
// runner gets a single bar instead, so the row keeps its width.
const maxSegments = 12;

export function SlotMeter({ busy, slots }) {
  const label = `${busy} of ${slots} ${slotWord(slots)} busy`;
  if (slots > maxSegments) return <span className="slot-meter slot-meter-bar" role="img" aria-label={label}><span style={{ width: `${Math.min(1, busy / slots) * 100}%` }} /></span>;
  return <span className="slot-meter" role="img" aria-label={label}>{Array.from({ length: slots }, (_, index) => <span key={index} data-busy={index < busy || undefined} />)}</span>;
}

// RemoveRunner asks before it forgets a runner, since the fleet shows it
// again only once it asks for work.
function RemoveRunner({ runner, onRemoved, onSignedOut }) {
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  async function remove() {
    setBusy(true);
    setError("");
    try {
      await api(`/api/v1/runners/${encodeURIComponent(runner.name)}`, { method: "DELETE" });
      setConfirming(false);
      await onRemoved?.();
    } catch (failure) {
      if (failure instanceof SignedOutError) onSignedOut?.();
      else setError(failure.message);
    } finally {
      setBusy(false);
    }
  }
  return <div className="runner-actions">
    {error && <span className="form-error" role="alert">{error}</span>}
    {!confirming && <Button variant="ghost" size="sm" onClick={() => { setError(""); setConfirming(true); }} disabled={busy} aria-label={`Remove ${runner.name}`}><Trash2 className="size-3.5" aria-hidden="true" />Remove</Button>}
    {confirming && <span className="token-confirm" role="group" aria-label={`Remove ${runner.name}?`}>
      <span className="ticket-meta">It comes back if it asks for work again.</span>
      <Button variant="ghost" size="sm" onClick={() => { setError(""); setConfirming(false); }} disabled={busy}>Keep</Button>
      <Button variant="outline" size="sm" className="text-danger" onClick={remove} disabled={busy} aria-busy={busy || undefined}>
        {busy && <LoaderCircle className="size-3.5 state-working" aria-hidden="true" />}
        {busy ? "Removing" : "Remove"}
      </Button>
    </span>}
  </div>;
}

function Runner({ runner, canRemove, onChange, onSignedOut }) {
  const online = runnerOnline(runner);
  const jobs = runner.jobs || [];
  const slots = runner.slots || 1;
  const kindLabel = runnerKindLabel(runner.kind);
  const labels = runnerLabels(runner);
  return <li>
    <div className="runner-row">
      <span className="runner-name"><strong>{runner.name}</strong>{kindLabel && <span className="ticket-meta">{kindLabel}</span>}{runnerHarnesses(runner).length > 0 && <span className="runner-harnesses">{runnerHarnesses(runner).map(name => <span key={name} className="runner-harness"><HarnessMark harness={name} /><span>{harnessLabel(name)}</span></span>)}</span>}{labels.length > 0 && <span className="runner-labels" aria-label="Runner labels">{labels.map(label => <span key={label} className="runner-label">{label}</span>)}</span>}</span>
      <span className="runner-slots"><SlotMeter busy={jobs.length} slots={slots} /><span className="ticket-meta">{jobs.length} of {slots} {slotWord(slots)} busy</span></span>
      <time className="ticket-meta" dateTime={runner.last_contact}>Last contact {relativeTime(runner.last_contact)}</time>
      <span className={online ? "pill pill-success" : "pill pill-warning"}><span className="live-dot" data-live={online || undefined} aria-hidden="true" />{online ? "Online" : "Not responding"}</span>
    </div>
    {canRemove && removable(runner) && <RemoveRunner runner={runner} onRemoved={onChange} onSignedOut={onSignedOut} />}
    {jobs.length > 0 && <ul className="runner-jobs">{jobs.map(job => <li key={job.run_id}>
      <a href={jobHref(job.ticket_id)}>{job.title || job.ticket_id}</a>
      {job.step && <span className="ticket-meta runner-job-step">{job.step}</span>}
      <AgentBadges agents={job.agents} />
      <time className="ticket-meta" dateTime={job.started_at}>{elapsed(job.started_at)}</time>
    </li>)}</ul>}
  </li>;
}

const runnerSkeletonRows = [
  ["132px", "54px", "124px", "112px"],
  ["156px", "68px", "116px", "98px"],
  ["118px", "48px", "130px", "108px"],
];

function RunnersSkeleton() {
  return <div className="page-skeleton runners-skeleton" role="status" aria-busy="true">
    <span className="sr-only">Loading runners</span>
    <ul className="list" aria-hidden="true">
      {runnerSkeletonRows.map(([nameWidth, kindWidth, slotsWidth, contactWidth], index) => <li key={index} className="skeleton-runner-row">
        <div className="runner-name">
          <span className="skeleton skeleton-title" style={{ width: nameWidth }} />
          <span className="skeleton skeleton-meta" style={{ width: kindWidth }} />
          <span className="skeleton skeleton-pill" style={{ width: "68px" }} />
        </div>
        <span className="skeleton skeleton-meta" style={{ width: slotsWidth }} />
        <span className="skeleton skeleton-meta" style={{ width: contactWidth }} />
        <span className="skeleton skeleton-pill" />
      </li>)}
    </ul>
  </div>;
}

function CopySnippet({ label, code, copyLabel }) {
  const [copied, setCopied] = useState(false);
  const [copyError, setCopyError] = useState("");
  const timerRef = useRef(null);
  useEffect(() => () => { window.clearTimeout(timerRef.current); }, []);

  async function handleCopy() {
    setCopyError("");
    try {
      await copyText(code);
      setCopied(true);
      window.clearTimeout(timerRef.current);
      timerRef.current = window.setTimeout(() => setCopied(false), 2000);
    } catch {
      setCopied(false);
      setCopyError("Could not copy automatically. Select the text and copy it.");
    }
  }

  return <div className="empty-panel-snippet">
    <div className="empty-panel-snippet-head">
      <span className="inspector-file-label">{label}</span>
      <Button type="button" variant="outline" size="sm" onClick={handleCopy} aria-label={copied ? `${copyLabel} copied` : copyLabel}>
        {copied ? <Check className="size-3.5" aria-hidden="true" /> : <Copy className="size-3.5" aria-hidden="true" />}
        {copied ? "Copied" : "Copy"}
      </Button>
    </div>
    <pre className="inspector-code">{code}</pre>
    {copyError && <p className="form-error" role="alert">{copyError}</p>}
  </div>;
}

function RunnersEmpty({ isAdmin }) {
  const origin = typeof window !== "undefined" ? window.location?.origin : "";
  return <section className="panel empty-panel runners-empty" aria-labelledby="runners-empty-title">
    <div className="empty-panel-head">
      <Server className="size-5" aria-hidden="true" />
      <h2 id="runners-empty-title" className="chart-title">No runners connected</h2>
    </div>
    <p className="page-note">
      {isAdmin
        ? <>Runners poll this control plane and execute job steps. Create a runner token on <a href="#/settings/tokens">Tokens</a> (or run <code>machinist token create &lt;name&gt; --runner</code>), save it to <code>.machinist/runner.token</code>, then start a runner.</>
        : <>Runners poll this control plane and execute job steps. Ask an admin to create a runner token and connect a runner before jobs can start.</>}
    </p>
    {isAdmin && <div className="empty-panel-actions">
      <Button asChild>
        <a href="#/settings/tokens">
          <KeyRound className="size-4" aria-hidden="true" />
          Create runner token
        </a>
      </Button>
    </div>}
    <div className="empty-panel-snippets">
      <CopySnippet label={<>Minimal <code>runner.yaml</code></>} code={runnerConfigSnippet(origin)} copyLabel="Copy runner.yaml" />
      <CopySnippet label="Start the runner" code={runnerStartCommand} copyLabel="Copy start command" />
    </div>
  </section>;
}

export function RunnersPage({ runners = [], queue, loaded, error, role = "admin", onChange, onSignedOut }) {
  const [retrying, setRetrying] = useState(false);
  const retry = useCallback(async () => {
    if (!onChange) return;
    setRetrying(true);
    try {
      await onChange();
    } finally {
      setRetrying(false);
    }
  }, [onChange]);
  const canRemove = role === "admin";
  const loading = !loaded && !error;
  const waiting = queueLine(queue);
  const waits = harnessWaits(queue);
  const missingH = missingHarnesses(queue);
  const missingL = missingLabels(queue);
  const totalMissing = missingH.length + missingL.length;
  const blockedHint = missingH.length > 0 && missingL.length > 0
    ? "Install the harness or add the label in runner.yaml and restart the runner, or update the pipelines."
    : missingL.length > 0
      ? "Add the label to a runner in runner.yaml and restart the runner, or update the pipeline's runs_on."
      : "Install the harness on a runner and restart the runner, or change the pipelines' agents.";
  return <div className="page runners-page">
    <header className="page-head runners-head">
      <div className="page-head-main">
        <h1>Runners</h1>
        {runners.length > 0
          ? <p className="page-sub">{fleetSummary(runners)}{waiting && `. ${waiting}`}</p>
          : loading
            ? <p className="page-sub" aria-hidden="true"><span className="skeleton skeleton-sub" /></p>
            : <p className="page-sub settings-sub-spacer" aria-hidden="true">&nbsp;</p>}
      </div>
    </header>
    {error && <ErrorBanner message={error} onRetry={onChange ? retry : undefined} retrying={retrying} />}
    {loading && <RunnersSkeleton />}
    {loaded && !runners.length && <RunnersEmpty isAdmin={canRemove} />}
    {stalled(runners, queue) && <p className="page-warning" role="status">No runner is online, so waiting runs cannot start.</p>}
    {waits.length > 0 && <div className="page-warning" role="status">
      <p>{waits.join(". ")}. No online runner has {totalMissing === 1 ? "it" : "them"}.</p>
      <p>{blockedHint}</p>
    </div>}
    {runners.length > 0 && <ul className="list">{runners.map(runner => <Runner key={runner.name} runner={runner} canRemove={canRemove} onChange={onChange} onSignedOut={onSignedOut} />)}</ul>}
  </div>;
}
