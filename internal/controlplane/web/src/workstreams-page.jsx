import React, { useEffect, useState } from "react";
import { ArrowLeft, ChevronRight, CircleDot, GitPullRequest, History, Layers, Pause, Play, RefreshCw } from "lucide-react";
import { Button } from "@/components/ui/button";
import { ErrorBanner } from "@/components/ui/error-banner";
import { api, SignedOutError } from "./api.js";
import { relativeTime } from "./display.jsx";
import "./workstreams.css";

const endpoint = "/api/v1/workstreams";

function Stamp({ value, fallback = "Never" }) {
  return value ? <time dateTime={value} title={new Date(value).toLocaleString()}>{relativeTime(value)}</time> : fallback;
}

function Health({ stream }) {
  const status = stream.paused ? "Paused" : stream.scanning ? "Scanning" : stream.last_error ? "Incomplete"
    : !stream.last_success ? "Awaiting scan" : stream.stale ? "Stale" : "Healthy";
  return <span className="stream-state" data-health={status}>{status}</span>;
}

function Overview({ streams, admin }) {
  return <>
    <header className="page-head"><h1>Workstreams</h1></header>
    {!streams.length && <section className="panel stream-empty">
      <Layers size={20} aria-hidden="true" />
      <h2>Project Maintainer</h2>
      <p className="page-note">Watch a repository’s open pull requests and issues. Each scan records what changed and what to check next.</p>
      {admin ? <>
        <p className="page-note">Add a connected repository to <code>workstreams</code> in <code>config.yaml</code>, then run <code>machinist reload</code>. New workstreams start paused.</p>
        <pre>{example}</pre>
      </> : <p className="page-note">An administrator can set up the first workstream.</p>}
    </section>}
    {streams.length > 0 && <ul className="stream-index">
      {streams.map(s => <li key={s.name}>
        <a href={"#/workstreams/" + s.name}>
          <div><strong>{s.name}</strong><p>{s.repo}</p></div>
          <div className="stream-objective">{s.objective}</div>
          <div><Health stream={s} /><p>Last success <Stamp value={s.last_success} fallback="pending" /></p></div>
          <div className="stream-count">{s.last_success ? <>{s.stale && "Last known · "}{s.open_prs} PRs · {s.open_issues} issues</> : "Coverage unknown"}</div>
          <ChevronRight size={15} aria-hidden="true" />
        </a>
      </li>)}
    </ul>}
  </>;
}

const example = `workstreams:
  - name: maintainer
    repo: example/project
    objective: Keep the open queue moving.
    mode: observe
    every: 1h`;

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

const eventNames = { configured: "Definition saved", pause: "Paused", resume: "Resumed", scan: "Check requested", observed: "Queue checked", incomplete: "Check incomplete" };

function Timeline({ stream }) {
  return <ol className="stream-events">
    {(stream.history || []).map((event, i) => <li key={stream.sequence - i}>
      <div><strong>{eventNames[event.kind] || event.kind}</strong><Stamp value={event.at} /></div>
      {event.objective && <p>{event.objective}</p>}
      {event.error && <p className="stream-warning">{event.error}</p>}
      {event.kind === "observed" && <>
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

function Detail({ stream, admin, act, busy }) {
  const [tab, setTab] = useState("queue");
  const s = stream;
  const count = s.open_prs == null || s.open_issues == null ? null : s.open_prs + s.open_issues;
  const minutes = s.every_ns / 60e9;
  const items = (s.items || []).filter(item => tab === "queue" || tab === item.kind);
  const tabs = [["queue", "Queue", count], ["pr", "PRs", s.open_prs], ["issue", "Issues", s.open_issues], ["history", "History"]];
  return <>
    <a className="stream-back" href="#/workstreams"><ArrowLeft size={14} /> Workstreams</a>
    <header className="page-head">
      <div className="page-head-title"><h1>{s.name}</h1><Health stream={s} /></div>
      {admin && <div className="page-actions">
        {!s.paused && <Button size="sm" variant="outline" disabled={busy || s.scanning} onClick={() => act("scan")}>
          <RefreshCw size={14} aria-hidden="true" />{s.scanning ? "Scanning" : "Check now"}
        </Button>}
        <Button size="sm" variant={s.paused ? "default" : "outline"} disabled={busy} onClick={() => act(s.paused ? "resume" : "pause")}>
          {s.paused ? <><Play size={14} aria-hidden="true" />Resume</> : <><Pause size={14} aria-hidden="true" />Pause</>}
        </Button>
      </div>}
    </header>
    <section className="stream-brief">
      <div><strong>Project Maintainer</strong> · {s.repo} · <code title={s.revision}>{s.revision?.slice(0, 8)}</code></div>
      <p>{s.objective}</p>
      <dl>
        <div><dt>Permission</dt><dd>Observe only</dd></div>
        <div><dt>Check every</dt><dd>{minutes % 60 === 0 ? minutes / 60 + "h" : minutes + "m"}</dd></div>
        <div><dt>Last success</dt><dd><Stamp value={s.last_success} /></dd></div>
        <div><dt>Next check</dt><dd>{s.paused ? "Paused" : s.scanning ? "In progress" : s.next_due ? new Date(s.next_due).toLocaleString() : "Pending"}</dd></div>
      </dl>
    </section>
    {(s.last_error || (s.stale && s.last_success)) && <p className="stream-warning" role="status">
      {s.last_error || "Scan overdue"}. {s.last_success ? "Showing the last complete queue." : "Coverage is unknown."}
    </p>}
    <div className="stream-tabs" role="group" aria-label="Workstream view">
      {tabs.map(([key, label, n]) => <button key={key} aria-pressed={tab === key} onClick={() => setTab(key)}>
        {key === "history" && <History size={14} aria-hidden="true" />}{label}{s.last_success && n != null && <span>{n}</span>}
      </button>)}
    </div>
    {tab === "history" ? <Timeline stream={s} /> : !s.last_success ? <p className="empty">No complete scan yet. Coverage is unknown.</p>
      : !items.length ? <p className="empty">No matching items at the last complete scan.</p>
      : <ul>{items.map(item => <Subject key={item.number} item={item} repo={s.repo} />)}</ul>}
  </>;
}

export default function WorkstreamsPage({ name, role, onSignedOut }) {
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
        const result = await api(path, { signal });
        if (signal.aborted) return;
        setData(result);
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
  }, [path, refresh, posting, onSignedOut]);

  async function act(action) {
    if (busy || failure || role !== "admin") return;
    setBusy(true);
    setPosting(true);
    setActionError("");
    try {
      await api(path + "/" + action, { method: "POST", body: { revision: data.revision, sequence: data.sequence } });
    } catch (err) {
      if (err instanceof SignedOutError) { onSignedOut(); return; }
      setActionError(err.message);
    }
    setPosting(false);
    retry();
  }

  return <div className="page streams">
    {(actionError || failure) && <ErrorBanner message={failure || actionError} onRetry={() => { setActionError(""); retry(); }} />}
    {!data && !failure && <div role="status" className="skeleton skeleton-page-title"><span className="sr-only">Loading workstreams</span></div>}
    {!data && name && failure && <a href="#/workstreams">Back to Workstreams</a>}
    {data && (name
      ? <Detail stream={data} admin={role === "admin"} act={act} busy={busy || Boolean(failure) || !data.revision || data.sequence == null} />
      : <Overview streams={data.workstreams || []} admin={role === "admin"} />)}
  </div>;
}
