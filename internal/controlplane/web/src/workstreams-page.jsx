import React, { useEffect, useState } from "react";
import { ArrowLeft, ChevronRight, CircleDot, GitPullRequest, History, Layers, Pause, Play, Plus, RefreshCw } from "lucide-react";
import { Button } from "@/components/ui/button";
import { ErrorBanner } from "@/components/ui/error-banner";
import { api, SignedOutError } from "./api.js";
import { relativeTime } from "./display.jsx";
import { boardOf, runningTickets, ticketsPath, reviewReason } from "./jobs.js";
import { ManagedDetail, StreamEditor } from "./managed-stream.jsx";
import "./workstreams.css";

const endpoint = "/api/v1/workstreams";

function Stamp({ value, fallback = "Never" }) {
  return value ? <time dateTime={value} title={new Date(value).toLocaleString()}>{relativeTime(value)}</time> : fallback;
}

function permission(stream) {
  if (stream.mode === "observe") return "Observe only";
  const policy = stream.regression;
  if (stream.mode !== "maintain") return "Unknown";
  const grants = [];
  if (policy?.file && policy.close) grants.push("File and close bugs");
  else if (policy?.file) grants.push("File bugs");
  else if (policy?.close) grants.push("Close verified bugs");
  if (stream.delivery?.repair) grants.push("Repair PRs");
  if (stream.delivery?.merge) grants.push("Merge PRs");
  return grants.join(" · ") || "Unknown";
}

function Health({ stream }) {
  const status = stream.completion ? "Completed" : stream.paused ? "Paused" : stream.automations ? "Active" : stream.scanning ? "Scanning" : stream.last_error ? "Incomplete"
    : !stream.last_success ? "Awaiting scan" : stream.stale ? "Stale" : "Healthy";
  return <span className="stream-state" data-health={status}>{status}</span>;
}

function Overview({ streams, admin, management, home, board, runners, create }) {
  const jobs = board && boardOf(board.tickets, runningTickets(runners));
  const attention = streams.filter(s => !s.paused && !s.completion && (s.last_error || s.stale));
  const active = streams.filter(s => !s.paused && !s.completion);
  return <>
    <header className="page-head">
      <h1>{home ? "Overview" : "Workstreams"}</h1>
      <div className="page-actions">
        <a className="stream-back" href={home ? "#/dashboard" : "#/automations"}>{home ? "View metrics" : "All automations"}</a>
        {admin && management && <Button onClick={create}><Plus size={15} />New workstream</Button>}
      </div>
    </header>
    {home && jobs && <>
      <div className="workspace-summary">
        <a href="#/workstreams"><span>Active workstreams</span><strong>{active.length}</strong></a>
        <a href="#/jobs"><span>Running jobs</span><strong>{jobs.running.length}</strong></a>
        <a href="#/jobs"><span>Queued jobs</span><strong>{jobs.queued.length}</strong></a>
        <a href="#/jobs"><span>Verifying</span><strong>{jobs.verifying.length}</strong></a>
      </div>
      <section className="attention">
        <h2>Needs attention <span>{jobs.needs_you.length + attention.length}</span></h2>
        {!attention.length && !jobs.needs_you.length && <p className="page-note">No pending approvals or overdue checks.</p>}
        {attention.map(s => <a key={s.name} href={"#/workstreams/" + s.name}><strong>{s.title || s.name}</strong><span>{s.last_error || "Overdue check"}</span><ChevronRight size={14} /></a>)}
        {jobs.needs_you.map(({ticket: t, state}) => <a key={t.id} href={"#/jobs/" + encodeURIComponent(t.id)}>
          <strong>{t.title || t.id}</strong><span>{t.repo} · {state === "waiting" ? t.gate?.message || "Approval required" : reviewReason(t)}</span><ChevronRight size={14} />
        </a>)}
      </section>
      <div className="stream-heading"><h2>Workstreams</h2><a className="stream-back" href="#/workstreams">View all <ChevronRight size={14} /></a></div>
    </>}
    {!streams.length && <section className="panel stream-empty">
      <Layers size={20} aria-hidden="true" />
      <h2>Give Machinist a goal</h2>
      <p className="page-note">A workstream brings automations together around a goal. Each automation runs on its own schedule and creates jobs you can follow on the board.</p>
      {!admin && <p className="page-note">An administrator can set up the first workstream.</p>}
      {admin && !management && <p className="page-note">This server only supports workstreams defined in <code>config.yaml</code>.</p>}
    </section>}
    {streams.length > 0 && <ul className="stream-index">
      {(home ? streams.slice(0, 5) : streams).map(s => <li key={s.name}>
        <a href={"#/workstreams/" + s.name}>
          <div><strong>{s.title || s.name}</strong><p>{s.automations ? s.automations.length + (s.automations.length === 1 ? " automation" : " automations") : s.repo + " · " + permission(s)}</p></div>
          <div className="stream-objective">{s.objective}</div>
          <div><Health stream={s} />{!s.automations && <p>{s.completion ? "Finished" : "Last success"} <Stamp value={s.completion ? s.completion.at : s.last_success} fallback={s.completion ? "unknown" : "pending"} /></p>}</div>
          <div className="stream-count">{s.automations ? <>{s.jobs} {s.jobs === 1 ? "job" : "jobs"} · {s.failed} failed</> : s.last_success ? <>{s.stale && "Last known · "}{s.open_prs} {s.open_prs === 1 ? "PR" : "PRs"} · {s.open_issues} {s.open_issues === 1 ? "issue" : "issues"}</> : "Coverage unknown"}</div>
          <ChevronRight size={15} aria-hidden="true" />
        </a>
      </li>)}
    </ul>}
  </>;
}

function Subject({ item, repo }) {
  const pr = item.kind === "pr";
  const Icon = pr ? GitPullRequest : CircleDot;
  const path = pr ? "/pull/" : "/issues/";
  return <li className="stream-subject">
    <Icon size={16} aria-label={pr ? "Pull request" : "Issue"} />
    <div><a href={"https://github.com/" + repo + path + item.number} target="_blank" rel="noreferrer">
      <span>#{item.number}</span> {item.title}
    </a>
      <p>{item.isDraft && "Draft · "}{item.headRefOid && <code>{item.headRefOid.slice(0, 8)} · </code>}{item.checks && item.checks + " · "}Updated <Stamp value={item.updatedAt} /></p>
    </div>
    <div className="stream-decision">{item.decision}</div>
  </li>;
}

const outcomes = {
  filing: "Filing unconfirmed",
  open: "Issue filed",
  closing: "Closure unconfirmed",
  closed: "Closure verified",
  external: "Closed outside Machinist",
  held: "Needs attention",
  dismissed: "Missing report acknowledged",
};

function Evidence({ repo, proof, label }) {
  if (!proof?.sha || !Array.isArray(proof.runs) || proof.runs.length !== 2 ||
      proof.runs.some((id, i) => !(id > 0 && proof.attempts?.[i] > 0))) {
    return <p>{label} · Evidence unavailable</p>;
  }
  const base = "https://github.com/" + repo;
  return <p>{label} on <a href={base + "/commit/" + proof.sha} target="_blank" rel="noreferrer"><code>{proof.sha.slice(0, 8)}</code></a>
    {proof.runs.map((id, i) => <React.Fragment key={i}> · <a href={base + "/actions/runs/" + id + "/attempts/" + proof.attempts[i]} target="_blank" rel="noreferrer">Run {id}{proof.attempts[i] > 1 && " (attempt " + proof.attempts[i] + ")"}</a></React.Fragment>)}
  </p>;
}

function Report({ repo, report }) {
  return <div className="stream-report">
    <strong>{report.number > 0 && <a href={"https://github.com/" + repo + "/issues/" + report.number} target="_blank" rel="noreferrer">#{report.number} </a>}{report.check?.name || "Regression"}</strong>
    <Evidence repo={repo} proof={report.failed} label="Failed" />
    {report.verified && <Evidence repo={repo} proof={report.verified} label="Passed" />}
  </div>;
}

function RegressionPolicy({ stream, admin, busy, act }) {
  const policy = stream.regression;
  const reports = stream.regressions || [];
  const latest = reports[0];
  if (!policy && !latest) return null;
  const pending = latest && ["held", "filing", "closing"].includes(latest.status);
  return <section className="stream-policy" aria-label="Regression policy">
    {policy && <div><CircleDot size={15} aria-hidden="true" />
      <strong>{policy.name}</strong>
      {policy.workflow_id > 0 && <a href={"https://github.com/" + stream.repo + "/actions/workflows/" + policy.workflow_id} target="_blank" rel="noreferrer">{policy.job} / {policy.step}</a>}
      <code title={policy.workflow_blob}>{policy.workflow_blob ? "Pinned " + policy.workflow_blob.slice(0, 8) : "Pin unavailable"}</code>
    </div>}
    {pending && <p className="stream-warning" role="status">{latest.status === "held"
      ? "Check the issue before continuing. Further writes are on hold."
      : stream.paused || stream.mode !== "maintain" ? "Unconfirmed write. Reconciliation is inactive."
      : "Waiting for GitHub confirmation. Machinist will check again before taking further action."}</p>}
    {latest && <details open={pending}>
      <summary>{outcomes[latest.status] || "Unknown outcome"}{latest.number ? " · #" + latest.number : ""} · <Stamp value={latest.updated} /></summary>
      <ol className="stream-events">{reports.map(report => <li key={report.marker}>
        <div><strong>{outcomes[report.status] || "Unknown outcome"}</strong><Stamp value={report.updated} /></div>
        <Report repo={stream.repo} report={report} />
      </li>)}</ol>
      {admin && stream.paused && latest.status === "filing" && <details className="stream-dismiss" key={latest.marker}>
        <summary>Resolve a missing report</summary>
        <p>First check open and closed issues on GitHub. Confirm only if the report is missing. Machinist will skip this commit permanently and stay paused.</p>
        <Button size="sm" variant="outline" disabled={busy} onClick={() => act("dismiss-filing")}>Confirm report is missing</Button>
      </details>}
    </details>}
  </section>;
}

function Quality({ stream }) {
  const { reopened = [], stable = [], pending = [], unavailable = [], reverts = [], merges, sampled } = stream.quality;
  const observed = reopened.length + stable.length;
  const repo = "https://github.com/" + stream.repo;
  const issues = [["Reopened", reopened], ["Stayed closed for 30 days", stable], ["Pending", pending], ["Missing evidence", unavailable]];
  return <details className="stream-quality">
    <summary>
      <strong>Quality · 90 days</strong>
      {observed > 0 && <span>{reopened.length} of {observed} reopened within 30 days</span>}
      {pending.length > 0 && <span>{pending.length} pending</span>}
      {unavailable.length > 0 && <span>{unavailable.length} missing evidence</span>}
      {merges > 0 && <span>{sampled || reverts.length ? reverts.length + " detected " + (reverts.length === 1 ? "revert" : "reverts") : "Awaiting revert check"}</span>}
    </summary>
    {issues.map(([name, numbers]) => numbers.length > 0 && <div key={name}>
      {name}{numbers.map(n => <a key={n} href={repo + "/issues/" + n} target="_blank" rel="noreferrer">#{n}</a>)}
    </div>)}
    {merges > 0 && <p>Checks for explicit revert messages in the latest 100 default branch commits.
      {sampled && <> Last checked <Stamp value={sampled} /></>}</p>}
    {reverts.map(r => <div key={r.number}>
      <a href={repo + "/pull/" + r.number} target="_blank" rel="noreferrer">#{r.number}</a>
      named in <a href={repo + "/commit/" + r.sha} target="_blank" rel="noreferrer">{r.sha.slice(0, 8)}</a>
    </div>)}
  </details>;
}

function Outcomes({ stream }) {
  const m = stream.outcomes;
  if (!m) return null;
  const groups = [
    ["Merged by policy", m.merged, "pull"],
    ["Human-approved merges", m.approved, "pull"],
    ["Verified closures", m.verified, "issues"],
    ["External decisions", m.external, "pull"],
    ["Unconfirmed", m.unconfirmed, "pull"],
  ];
  if (!stream.delivery && !stream.regression && !groups.some(([, ids]) => ids?.length)) return null;
  return <section className="stream-outcomes" aria-label="Monthly outcomes">
    <strong>{m.month} · UTC</strong>
    <div>{groups.map(([label, ids, path]) => {
      const count = ids?.length || 0;
      const metric = <><b>{count}</b>{label}</>;
      return count ? <details key={label}>
        <summary>{metric}</summary>
        <p>{ids.map(n => <a key={n} href={"https://github.com/" + stream.repo + "/" + path + "/" + n} target="_blank" rel="noreferrer">#{n}</a>)}</p>
      </details> : <span key={label}>{metric}</span>;
    })}</div>
  </section>;
}

const eventNames = {
  completed: "Objective verified", settling: "Check passed · waiting for outstanding work",
  delivery_repair: "Repair queued", delivery_merge: "Merge reserved",
  delivery_approved_merge: "Merged after human approval", delivery_merged: "Merge verified",
  delivery_external: "Settled outside Machinist", delivery_unconfirmed: "Merge unconfirmed",
  delivery_unknown: "Merge attribution unknown", configured: "Definition saved", pause: "Paused", resume: "Resumed", scan: "Check requested", observed: "Queue checked", incomplete: "Check incomplete" };

function Timeline({ stream }) {
  return <ol className="stream-events">
    {(stream.history || []).map((event, i) => <li key={stream.sequence == null ? i : stream.sequence - i}>
      <div><strong>{outcomes[event.regression?.status] || eventNames[event.kind] || event.kind}</strong><Stamp value={event.at} /></div>
      {event.delivery && <p className="stream-delivery">
        <a href={"https://github.com/" + stream.repo + "/pull/" + event.delivery.number} target="_blank" rel="noreferrer">PR #{event.delivery.number}</a>
        {event.delivery.ticket && <> · <a href={"#/jobs/" + event.delivery.ticket}>Open job</a></>}
        {event.delivery.head && <> · <code>{event.delivery.head.slice(0, 8)}</code></>}
        {event.delivery.landed && <> → <a href={"https://github.com/" + stream.repo + "/commit/" + event.delivery.landed} target="_blank" rel="noreferrer"><code>{event.delivery.landed.slice(0, 8)}</code></a></>}
      </p>}
      {event.completion && <Evidence repo={stream.repo} proof={event.completion.proof} label="Verified" />}
      {event.regression && <Report repo={stream.repo} report={event.regression} />}
      {event.objective && <p>{event.objective}</p>}
      {event.error && <p className="stream-warning">{event.error}</p>}
      {["observed", "completed", "settling"].includes(event.kind) && <>
        <p>{event.changed?.length || 0} new or changed · {event.unchanged || 0} unchanged · {event.removed?.length || 0} left the queue</p>
        {!!event.changed?.length && <details><summary>View decisions</summary>
          <ul>{event.changed.map(item => <Subject key={item.number} item={item} repo={stream.repo} />)}</ul>
        </details>}
        {!!event.removed?.length && <p>Left the queue {event.removed.map(n => "#" + n).join(", ")}</p>}
      </>}
      <code title={event.revision}>{event.revision?.slice(0, 8)}</code>
    </li>)}
  </ol>;
}

function Investigations({ stream }) {
  const totals = stream.totals;
  const jobs = stream.investigations || [];
  return <section className="stream-brief investigations">
    <dl>
      <div><dt>Active</dt><dd>{totals.active} / 3</dd></div>
      <div><dt>Recommendations</dt><dd>{totals.recommendations}</dd></div>
      <div><dt>Failed</dt><dd>{totals.failed}</dd></div>
      <div><dt>Cancelled</dt><dd>{totals.cancelled}</dd></div>
    </dl>
    <div className="investigation-header">
      <span>Retained jobs · {stream.investigator} · {stream.runner_label} · Up to 10 new jobs per hour</span>
      <a className="link-button" href={"#/jobs?workstream=" + stream.name}>Open board</a>
    </div>
    {!jobs.length && <p className="empty">No investigations yet.</p>}
    <ul>{jobs.map(job => <li key={job.id} className="stream-subject">
      <Layers size={15} aria-hidden="true" />
      <div><a href={"#/jobs/" + job.id}>{job.title}</a>
        <p>{job.waiting_for && <span className="stream-warning">{job.waiting_for} · </span>}Created <Stamp value={job.created_at} /></p>
      </div>
      <div className="stream-decision">{job.state === "done" ? "Recommendation recorded" : job.state === "working" ? job.waiting_for ? "Queued" : "Running" : job.state}</div>
    </li>)}</ul>
  </section>;
}

function Detail({ stream, admin, act, busy }) {
  const [selected, setTab] = useState("queue");
  const s = stream;
  const tab = selected === "jobs" && !s.totals ? "queue" : selected;
  const count = s.open_prs == null || s.open_issues == null ? null : s.open_prs + s.open_issues;
  const minutes = s.every_ns / 60e9;
  const items = (s.items || []).filter(item => tab === "queue" || tab === item.kind);
  const tabs = [["queue", "Queue", count], ["pr", "PRs", s.open_prs], ["issue", "Issues", s.open_issues], ...(s.totals ? [["jobs", "Jobs", s.totals.active]] : []), ["history", "History"]];
  return <>
    <a className="stream-back" href="#/workstreams"><ArrowLeft size={14} /> Workstreams</a>
    <header className="page-head">
      <div className="page-head-title"><h1>{s.name}</h1><Health stream={s} /></div>
      {admin && !s.completion && <div className="page-actions">
        {!s.paused && <Button size="sm" variant="outline" disabled={busy || s.scanning || s.queued} onClick={() => act("scan")}>
          <RefreshCw size={14} aria-hidden="true" />{s.scanning ? "Scanning" : s.queued ? "Check queued" : "Check now"}
        </Button>}
        <Button size="sm" variant={s.paused ? "default" : "outline"} disabled={busy} onClick={() => act(s.paused ? "resume" : "pause")}>
          {s.paused ? <><Play size={14} aria-hidden="true" />Resume</> : <><Pause size={14} aria-hidden="true" />Pause</>}
        </Button>
      </div>}
    </header>
    <section className="stream-brief">
      <div><strong>{s.acceptance ? "Finite objective" : "Project Maintainer"}</strong> · {s.repo} · <code title={s.revision}>{s.revision?.slice(0, 8)}</code></div>
      <p>{s.objective}</p>
      {admin && <small className="page-note">Managed in config.yaml. Edit or remove the definition there, then run machinist reload.</small>}
      {s.totals && <div className="investigation-header"><span>{s.totals.active} active · {s.totals.recommendations} recommendations · {s.totals.failed} failed</span>
        <a className="link-button" href={"#/jobs?workstream=" + s.name}>Open board</a></div>}
      <dl>
        <div><dt>Permission</dt><dd>{permission(s)}</dd></div>
        <div><dt>Check every</dt><dd>{!(minutes > 0) ? "Unknown" : minutes % 60 === 0 ? minutes / 60 + "h" : minutes + "m"}</dd></div>
        <div><dt>Last success</dt><dd><Stamp value={s.last_success} /></dd></div>
        {s.completion ? <div><dt>Finished</dt><dd><Stamp value={s.completion.at} fallback="unknown" /></dd></div>
          : <div><dt>Next check</dt><dd>{s.paused ? "Paused" : s.scanning ? "In progress" : s.queued ? "Queued" : s.next_due ? new Date(s.next_due).toLocaleString() : "Pending"}</dd></div>}
      </dl>
    </section>
    {s.acceptance && <section className="stream-policy stream-report" aria-label="Acceptance check">
      <div><CircleDot size={15} aria-hidden="true" /><strong>{s.acceptance.name}</strong>
        <span>{s.acceptance.job} / {s.acceptance.step}</span>
        <code title={s.acceptance.workflow_blob}>{s.acceptance.workflow_blob ? "Pinned " + s.acceptance.workflow_blob.slice(0, 8) : "Pin unavailable"}</code>
      </div>
      {s.completion ? <Evidence repo={s.repo} proof={s.completion.proof} label="Verified" />
        : <p>Finishes after two scheduled checks pass on the same default branch commit and outstanding work settles.</p>}
    </section>}
    {s.delivery && <section className="stream-policy" aria-label="PR policy">
      <div><GitPullRequest size={15} aria-hidden="true" /><strong>Owned PRs</strong>
        {s.delivery.merge && <><span>{s.delivery.internal_only ? "Human review may be waived for verified private teams" : "Human approval required"}</span>
          <code title={s.delivery.policy_blob}>Policy {s.delivery.policy_blob?.slice(0, 8) || "unknown"}</code></>}
      </div>
    </section>}
    <Outcomes stream={s} />
    {s.quality && <Quality stream={s} />}
    <RegressionPolicy stream={s} admin={admin} act={act} busy={busy} />
    {(s.last_error || (s.stale && s.last_success)) && <p className="stream-warning" role="status">
      {s.last_error || (s.paused ? "Checks paused" : "Scan overdue")}. {s.last_success ? "Showing the last complete queue." : "Coverage is unknown."}
    </p>}
    {s.completion && <p className="page-note">Scheduling stopped. This queue shows the final scan.</p>}
    <div className="stream-tabs" role="group" aria-label="Workstream view">
      {tabs.map(([key, label, n]) => <button key={key} aria-pressed={tab === key} onClick={() => setTab(key)}>
        {key === "history" && <History size={14} aria-hidden="true" />}{label}{s.last_success && n != null && <span>{n}</span>}
      </button>)}
    </div>
    {tab === "jobs" && s.totals ? <Investigations stream={s} /> : tab === "history" ? <Timeline stream={s} /> : !s.last_success ? <p className="empty">No complete scan yet. Coverage is unknown.</p>
      : !items.length ? <p className="empty">No matching items at the last complete scan.</p>
      : <ul>{items.map(item => <Subject key={item.number} item={item} repo={s.repo} />)}</ul>}
  </>;
}

export default function WorkstreamsPage({ name, role, home = false, runners = [], onSignedOut }) {
  const [editing, setEditing] = useState(null);
  const [board, setBoard] = useState(null);
  const path = name ? endpoint + "/" + encodeURIComponent(name) : endpoint;
  const [data, setData] = useState(null);
  const [failure, setFailure] = useState("");
  const [actionError, setActionError] = useState("");
  const [busy, setBusy] = useState(false);
  const [posting, setPosting] = useState(false);
  const [refresh, setRefresh] = useState(0);
  const retry = () => setRefresh(n => n + 1);
  useEffect(() => {
    if (posting) return;
    const controller = new AbortController();
    const { signal } = controller;
    let timer;
    async function poll() {
      try {
        const [result, snapshot] = await Promise.all([
          api(path, { signal }),
          home ? api(ticketsPath({ doneLimit: 1 }), { signal }) : null,
        ]);
        if (signal.aborted) return;
        setData(result);
        setBoard(snapshot);
        setFailure("");
      } catch (err) {
        if (signal.aborted) return;
        if (err instanceof SignedOutError) { onSignedOut(); return; }
        setFailure(err.message);
      }
      setBusy(false);
      if (!signal.aborted) timer = setTimeout(poll, 15000);
    }
    poll();
    return () => { controller.abort(); clearTimeout(timer); };
  }, [path, home, refresh, posting, onSignedOut]);

  async function act(action, target = data) {
    if (busy || failure || role !== "admin") return;
    setBusy(true);
    setPosting(true);
    setActionError("");
    try {
      if (action === "delete") {
        await api(path, { method: "DELETE", body: { sequence: target.sequence } });
        window.location.hash = "#/workstreams";
        return;
      }
      await api(path + "/" + action, { method: "POST", body: { revision: target.revision, sequence: target.sequence } });
    } catch (err) {
      if (err instanceof SignedOutError) { onSignedOut(); return; }
      setActionError(err.message);
    }
    setPosting(false);
    retry();
  }

  const admin = role === "admin";
  if (editing && admin) return <StreamEditor stream={editing} onClose={() => { setEditing(null); retry(); }} onSignedOut={onSignedOut} />;
  return <div className="page streams">
    {(actionError || failure) && <ErrorBanner message={failure || actionError} onRetry={() => { setActionError(""); retry(); }} />}
    {!data && !failure && <div role="status" className="skeleton skeleton-page-title"><span className="sr-only">Loading workstreams</span></div>}
    {!data && name && failure && <a href="#/workstreams">Back to Workstreams</a>}
    {data && (name && data.automations
      ? <ManagedDetail stream={data} admin={admin} role={role} busy={busy || Boolean(failure)} onSignedOut={onSignedOut}
          edit={() => setEditing(data)} act={act} refresh={retry} runners={runners} health={<Health stream={data} />} />
      : name
      ? <Detail stream={data} admin={role === "admin"} act={act} busy={busy || Boolean(failure) || !data.revision || data.sequence == null} />
      : <Overview streams={data.workstreams || []} admin={admin} management={data.management} home={home} board={board}
          runners={runners} create={() => setEditing({})} />)}
  </div>;
}
