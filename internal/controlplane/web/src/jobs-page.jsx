import React, { useCallback, useEffect, useRef, useState } from "react";
import { ChevronDown, ChevronLeft, ChevronRight, CirclePause, Columns3, List, Plus, RefreshCw, Rows3 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { ErrorBanner } from "@/components/ui/error-banner";
import { Select } from "@/components/ui/select";
import { AgentBadges } from "./agent-badge.jsx";
import { api, SignedOutError } from "./api.js";
import { State, relativeTime, useNow } from "./display.jsx";
import {
  boardColumns, boardDoneLimit, boardOf, filterJobs, formatDuration, jobState, listPageSize,
  mergeGateRisk, newestFirst, normalizeRepos, orderSources, paginationOf, quickCounts, quickFilters,
  repoFilterLabel, reposOf, reviewReason, runningJobs, sourceLabel, sourcesOf, ticketsPath,
} from "./jobs.js";
import { PRChip } from "./pr-chip.jsx";
import { RetryAction } from "./retry-job.jsx";
import { RiskBadge } from "./risk-badge.jsx";
import { jobHref } from "./routes.js";
import { Source } from "./source-mark.jsx";
import { createStatusLoader } from "./status-loader.js";

const viewKey = "machinist-jobs-view";
const reposKey = "machinist-jobs-repos";
const pollMillis = 2000;

function savedView() {
  try {
    return localStorage.getItem(viewKey) === "list" ? "list" : "board";
  } catch { return "board"; }
}

function savedRepos() {
  try {
    return normalizeRepos(JSON.parse(localStorage.getItem(reposKey)));
  } catch { return []; }
}

function saveRepos(repos) {
  try { localStorage.setItem(reposKey, JSON.stringify(repos)); } catch { /* The choice lasts for this visit. */ }
}

function JobRow({ ticket, running }) {
  return <tr>
    <td className="job-title"><a href={jobHref(ticket.id)}>{ticket.title || ticket.id}</a></td>
    <td className="job-detail job-source"><Source source={ticket.source} /></td>
    <td className="job-detail">{ticket.repo}</td>
    <td className="job-detail job-preset">{ticket.pipeline || ticket.preset || ticket.agent}</td>
    <td className="job-pr"><PRChip ticket={ticket} /></td>
    <td className="job-risk"><RiskBadge ticket={ticket} /></td>
    <td><State value={jobState(ticket, running)} /></td>
    <td className="job-updated"><time dateTime={ticket.updated_at}>{relativeTime(ticket.updated_at)}</time></td>
  </tr>;
}

function JobList({ jobs, running, pagination, onPrev, onNext }) {
  const showPagination = pagination && (pagination.totalPages > 1 || pagination.hasPrev || pagination.hasNext);
  return <>
    <div className="list-card"><table className="jobs">
      <thead><tr><th scope="col">Job</th><th scope="col" className="job-detail job-source">Source</th><th scope="col" className="job-detail">Repository</th><th scope="col" className="job-detail job-preset">Pipeline</th><th scope="col" className="job-pr">PR</th><th scope="col" className="job-risk">Risk</th><th scope="col">Status</th><th scope="col" className="job-updated">Updated</th></tr></thead>
      <tbody>{jobs.map(ticket => <JobRow key={ticket.id} ticket={ticket} running={running.has(ticket.id)} />)}</tbody>
    </table></div>
    {showPagination && <nav className="pagination" aria-label="Jobs pages">
      <span className="pagination-summary">Showing {pagination.start}–{pagination.end} of {pagination.total}</span>
      <div className="pagination-controls">
        <Button type="button" variant="outline" size="sm" disabled={!pagination.hasPrev} onClick={onPrev}>
          <ChevronLeft className="size-4" aria-hidden="true" />
          Previous
        </Button>
        <span className="pagination-page">Page {pagination.page} of {pagination.totalPages}</span>
        <Button type="button" variant="outline" size="sm" disabled={!pagination.hasNext} onClick={onNext}>
          Next
          <ChevronRight className="size-4" aria-hidden="true" />
        </Button>
      </div>
    </nav>}
  </>;
}

// NowDoing is the step a running job is on, how long it has been on it, and
// the last thing its agent did.
function NowDoing({ job, now }) {
  const since = Date.parse(job.step_started_at || job.started_at);
  return <div className="board-card-now">
    {job.step && <span className="board-card-step">{job.step}{Number.isFinite(since) && <> · {formatDuration(now - since)}</>}</span>}
    <AgentBadges agents={job.agents} />
    {job.action && <span className="board-card-action" title={job.action}>{job.action}</span>}
  </div>;
}

function GateBadge({ ticket }) {
  const gate = ticket?.gate;
  const title = gate?.message
    ? (gate.step ? `Gate (${gate.step}): ${gate.message}` : `Gate: ${gate.message}`)
    : (gate?.step ? `Gate: ${gate.step}` : "Waiting for gate approval");
  return <span className="gate-badge" title={title}>
    <CirclePause className="size-3" aria-hidden="true" />
    <span>Gate</span>
  </span>;
}

function JobCard({ ticket, state, showState, progress, now, canRetry = false }) {
  const isGate = state === "waiting";
  const pipelineName = ticket.pipeline || ticket.preset || ticket.agent;
  const hasPipeline = pipelineName && pipelineName !== "default";
  const hasFooter = showState || isGate || hasPipeline || Boolean(ticket.pr_number) || Boolean(mergeGateRisk(ticket));
  return <li className="board-card" data-state={state}>
    <div className="board-card-top">
      <span className="board-card-repo"><Source source={ticket.source} compact /><span>{ticket.repo}</span></span>
      <time dateTime={ticket.updated_at}>{relativeTime(ticket.updated_at)}</time>
    </div>
    {ticket.workstream && <a className="board-card-action" href={"#/workstreams/" + ticket.workstream}>{ticket.workstream}</a>}
    <a className="board-card-title" title={pipelineName ? "Pipeline: " + pipelineName : undefined} href={jobHref(ticket.id)}>{ticket.title || ticket.id}</a>
    {state === "running" && progress?.runner && !progress.step && !progress.action && <span className="board-card-action" title={progress.runner}>{progress.runner}</span>}
    {state === "running" && progress && (progress.step || progress.action) && <NowDoing job={progress} now={now} />}
    {isGate && <span className="board-wait">{ticket.gate?.message || "Approval required"}</span>}
    {state === "needs_you" && <span className="board-wait">{reviewReason(ticket)}</span>}
    {hasFooter && <div className="board-card-foot">
      {showState && <State value={state} />}
      {isGate && <GateBadge ticket={ticket} />}
      {hasPipeline && <span className="preset-badge" title={`Pipeline: ${pipelineName}`}>{pipelineName}</span>}
      <PRChip ticket={ticket} />
      <RiskBadge ticket={ticket} />
    </div>}
    {canRetry && !ticket.workstream && state === "failed" && <div className="board-card-actions"><RetryAction ticket={ticket} /></div>}
  </li>;
}

// JobBoard shows the same jobs as columns, so what is waiting and what is
// running can be read at a glance. Done is capped to the 20 most recent jobs.
function JobBoard({ tickets, running, progress, doneTotal, onViewList, canRetry }) {
  const board = boardOf(tickets, running, { doneLimit: boardDoneLimit });
  const totalDone = typeof doneTotal === "number" ? Math.max(doneTotal, board.done.length) : board.doneTotal;
  const cappedDone = totalDone > board.done.length;
  const now = useNow(board.running.length > 0);
  return <div className="board">
    {boardColumns.map(column => {
      const cards = board[column.key];
      const count = column.key === "done" ? totalDone : cards.length;
      return <section key={column.key} className="board-column" aria-labelledby={`board-${column.key}`}>
        <h2 id={`board-${column.key}`} className="board-column-head"><span className="board-column-name"><span className="board-dot" data-column={column.key} aria-hidden="true" />{column.label}</span><span className="board-count">{count}</span></h2>
        {cards.length
          ? <ul className="board-cards">{cards.map(job => <JobCard key={job.ticket.id} {...job} showState={column.key === "done" || job.state === "waiting_for_ci"} progress={progress.get(job.ticket.id)} now={now} canRetry={canRetry} />)}</ul>
          : <p className="board-empty">No jobs</p>}
        {column.key === "done" && cappedDone && <div className="board-column-foot">
          <span className="board-column-summary">Showing {cards.length} of {totalDone}</span>
          <button type="button" className="board-view-all" onClick={onViewList}>View all in List</button>
        </div>}
      </section>;
    })}
  </div>;
}

// RepoFilter picks one, several or all repositories. The panel is a plain
// group of checkboxes, so it works with Tab and Space, and Escape closes it.
export function RepoFilter({ repos, selected, onChange }) {
  const [open, setOpen] = useState(false);
  const rootRef = useRef(null);
  const buttonRef = useRef(null);
  const panelId = "job-repo-filter-panel";

  useEffect(() => {
    if (!open) return undefined;
    const outside = event => { if (rootRef.current && !rootRef.current.contains(event.target)) setOpen(false); };
    const onKeyDown = event => {
      if (event.key === "Escape") {
        event.stopPropagation();
        setOpen(false);
        buttonRef.current?.focus();
      }
    };
    document.addEventListener("mousedown", outside);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("mousedown", outside);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [open]);

  function toggle(repo) {
    onChange(selected.includes(repo) ? selected.filter(name => name !== repo) : [...selected, repo]);
  }

  return <div
    className="job-repo-filter"
    ref={rootRef}
    onBlur={event => {
      // Tab out closes the panel. A null relatedTarget (a click on a checkbox
      // that Safari and Firefox on macOS do not focus) must not close it.
      const next = event.relatedTarget;
      if (open && next && !event.currentTarget.contains(next)) setOpen(false);
    }}
  >
    <button
      type="button"
      ref={buttonRef}
      className="field-control job-repo-filter-button"
      aria-expanded={open}
      aria-controls={open ? panelId : undefined}
      aria-label={`Repositories: ${repoFilterLabel(selected)}`}
      onClick={() => setOpen(!open)}
    >
      <span className="job-repo-filter-label">{repoFilterLabel(selected)}</span>
      <ChevronDown className="select-field-chevron size-4" aria-hidden="true" />
    </button>
    {open && <div className="job-repo-filter-panel" id={panelId} role="group" aria-label="Repositories">
      <div className="job-repo-filter-head">
        <span className="label">Repositories</span>
        <button type="button" className="link-button" disabled={selected.length === 0} onClick={() => { onChange([]); buttonRef.current?.focus(); }}>Clear</button>
      </div>
      {repos.length === 0
        ? <p className="job-repo-filter-empty">No repositories yet</p>
        : <ul className="job-repo-filter-list">
          {repos.map(repo => <li key={repo}>
            <label className="job-repo-filter-option">
              <input type="checkbox" checked={selected.includes(repo)} onChange={() => toggle(repo)} />
              <span>{repo}</span>
            </label>
          </li>)}
        </ul>}
    </div>}
  </div>;
}

// JobFilters are the quick filters by state and the filters by source and
// repository. Each quick filter counts the jobs it would show.
function JobFilters({ counts, sources, source, repos, selectedRepos, quick, onSource, onRepos, onQuick }) {
  const options = orderSources(source ? [...sources, source] : sources);
  return <div className="job-filters">
    <div className="quick-filters" role="group" aria-label="Show jobs that are">
      <button type="button" className="filter-chip" aria-pressed={!quick} onClick={() => onQuick("")}>All</button>
      {quickFilters.map(({ key, label }) => <button key={key} type="button" className="filter-chip" data-filter={key} aria-pressed={quick === key} onClick={() => onQuick(quick === key ? "" : key)}>
        {label}<span className="filter-chip-count">{counts[key] ?? 0}</span>
      </button>)}
    </div>
    <div className="job-select-filters">
      <RepoFilter repos={repos} selected={selectedRepos} onChange={onRepos} />
      <Select className="source-filter" value={source} onChange={onSource} aria-label="Source">
        <option value="">All sources</option>
        {options.map(name => <option key={name} value={name}>{sourceLabel(name)}</option>)}
      </Select>
    </div>
  </div>;
}

const boardSkeletonCards = [
  [["92px", "86%"], ["108px", "72%"]],
  [["84px", "82%"], ["96px", "68%"]],
  [["78px", "64%"]],
  [["100px", "78%"]],
  [["88px", "84%"], ["104px", "74%"], ["92px", "66%"]],
];

const listSkeletonRows = [
  ["42%", "64px", "108px", "68px"],
  ["34%", "58px", "124px", "76px"],
  ["48%", "70px", "96px", "64px"],
  ["38%", "60px", "116px", "72px"],
  ["44%", "66px", "104px", "68px"],
  ["36%", "56px", "118px", "70px"],
];

function JobsSkeleton({ view }) {
  return <div className="page-skeleton jobs-skeleton" data-view={view} role="status" aria-busy="true">
    <span className="sr-only">Loading jobs</span>
    <div className="job-filters" aria-hidden="true">
      <div className="quick-filters">
        {["46px", "88px", "96px", "72px", "76px", "120px"].map((width, index) => (
          <span key={index} className="skeleton skeleton-chip" style={{ width }} />
        ))}
      </div>
      <div className="job-select-filters">
        <span className="skeleton skeleton-job-repo-filter" />
        <span className="skeleton skeleton-source-filter" />
      </div>
    </div>
    {view === "board"
      ? <div className="board" aria-hidden="true">
        {boardColumns.map((column, colIndex) => <div key={column.key} className="board-column">
          <div className="board-column-head">
            <span className="board-column-name"><span className="board-dot" data-column={column.key} />{column.label}</span>
            <span className="skeleton skeleton-dot" />
          </div>
          <div className="board-cards">
            {boardSkeletonCards[colIndex].map(([repoWidth, titleWidth], cardIndex) => <div key={cardIndex} className="skeleton-board-card">
              <div className="board-card-top">
                <span className="skeleton skeleton-meta" style={{ width: repoWidth }} />
                <span className="skeleton skeleton-meta" style={{ width: "34px" }} />
              </div>
              <span className="skeleton skeleton-title" style={{ width: titleWidth }} />
              <div className="board-card-foot">
                <span className="skeleton skeleton-pill" style={{ width: "60px" }} />
                {cardIndex === 0 && <span className="skeleton skeleton-pill" style={{ width: "54px" }} />}
              </div>
            </div>)}
          </div>
        </div>)}
      </div>
      : <div className="list-card" aria-hidden="true">
        <div className="skeleton-table-head">
          <span className="skeleton skeleton-label skeleton-grow" style={{ maxWidth: "64px" }} />
          <span className="skeleton skeleton-label skeleton-hide-narrow" style={{ width: "56px" }} />
          <span className="skeleton skeleton-label skeleton-hide-narrow" style={{ width: "78px" }} />
          <span className="skeleton skeleton-label skeleton-hide-mobile" style={{ width: "56px" }} />
          <span className="skeleton skeleton-label" style={{ width: "68px" }} />
          <span className="skeleton skeleton-label" style={{ width: "52px" }} />
        </div>
        {listSkeletonRows.map(([titleWidth, sourceWidth, repoWidth, presetWidth], index) => <div key={index} className="skeleton-table-row">
          <span className="skeleton skeleton-title skeleton-grow" style={{ maxWidth: titleWidth }} />
          <span className="skeleton skeleton-meta skeleton-hide-narrow" style={{ width: sourceWidth }} />
          <span className="skeleton skeleton-meta skeleton-hide-narrow" style={{ width: repoWidth }} />
          <span className="skeleton skeleton-meta skeleton-hide-narrow" style={{ width: presetWidth }} />
          <span className="skeleton skeleton-pill skeleton-hide-mobile" style={{ width: "66px" }} />
          <span className="skeleton skeleton-pill" />
          <span className="skeleton skeleton-meta" style={{ width: "44px" }} />
        </div>)}
      </div>}
  </div>;
}

function JobsEmpty({ canRun }) {
  return <section className="panel empty-panel jobs-empty" aria-labelledby="jobs-empty-title">
    <div className="empty-panel-head">
      <Rows3 className="size-5" aria-hidden="true" />
      <h2 id="jobs-empty-title" className="chart-title">No jobs yet</h2>
    </div>
    <p className="page-note">
      {canRun
        ? <>Start a one-off job from a prompt, set up recurring runs on <a href="#/automations">Automations</a>, or trigger jobs via the API with <code>POST /machinist/run</code>.</>
        : <>Jobs started from the web app, <a href="#/automations">Automations</a>, trackers, or <code>POST /machinist/run</code> will appear here.</>}
    </p>
    {canRun && <div className="empty-panel-actions">
      <Button asChild>
        <a href="#/new">
          <Plus className="size-4" aria-hidden="true" />
          New job
        </a>
      </Button>
      <Button asChild variant="outline">
        <a href="#/automations">Automations</a>
      </Button>
    </div>}
  </section>;
}

export function JobsPage({ tickets, workstream = "", runners = [], loaded, error, role = "admin", onSignedOut, onRetry, pageSize = listPageSize }) {
  const controlled = tickets !== undefined;
  const [view, setView] = useState(savedView);
  const [source, setSource] = useState("");
  const [repos, setRepos] = useState(() => workstream ? [] : savedRepos());
  const [quick, setQuick] = useState("");
  const [page, setPage] = useState(0);
  const [fetched, setFetched] = useState({ queryKey: "", view: null, tickets: [], total: 0, offset: 0, hasMore: false, doneTotal: null, counts: null, sources: null, repos: null });
  const [latestRepos, setLatestRepos] = useState(null);
  const [fetchedLoaded, setFetchedLoaded] = useState(false);
  const [fetchedError, setFetchedError] = useState("");
  const [refreshing, setRefreshing] = useState(false);
  const [retrying, setRetrying] = useState(false);
  const onSignedOutRef = useRef(onSignedOut);
  onSignedOutRef.current = onSignedOut;
  const loaderRef = useRef(null);
  const fetchedLoadedRef = useRef(false);
  const viewCacheRef = useRef(new Map());

  const queryKey = `${workstream}|${view}|${source}|${JSON.stringify(repos)}|${quick}|${page}|${pageSize}`;

  const retryFetch = useCallback(async () => {
    if (!loaderRef.current) return;
    setRetrying(true);
    try {
      await loaderRef.current.refresh();
    } finally {
      setRetrying(false);
    }
  }, []);

  useEffect(() => {
    if (controlled) return undefined;
    let stopped = false;
    let timer;
    let initialDone = false;
    const path = ticketsPath({ view, workstream, source, repos, quick, page, pageSize, doneLimit: boardDoneLimit });
    const cached = viewCacheRef.current.get(queryKey);
    if (cached) setFetched(cached);
    if (fetchedLoadedRef.current) setRefreshing(true);
    const loader = createStatusLoader({
      request: () => api(path),
      apply: result => {
        if (!initialDone) {
          initialDone = true;
          setRefreshing(false);
        }
        if (result.kind === "success") {
          const data = result.status || {};
          const list = Array.isArray(data.tickets) ? data.tickets : [];
          const total = typeof data.total === "number" ? data.total : list.length;
          const offset = typeof data.offset === "number" ? data.offset : (view === "list" ? page * pageSize : 0);
          if (view === "list" && page > 0 && list.length === 0 && total > 0) {
            setPage(Math.max(0, Math.ceil(total / pageSize) - 1));
            return;
          }
          const snapshot = {
            queryKey,
            view,
            tickets: list,
            total,
            offset,
            hasMore: typeof data.has_more === "boolean" ? data.has_more : offset + list.length < total,
            doneTotal: typeof data.done_total === "number" ? data.done_total : null,
            counts: data.counts || null,
            sources: Array.isArray(data.sources) ? data.sources : null,
            repos: Array.isArray(data.repos) ? data.repos : null,
          };
          viewCacheRef.current.set(queryKey, snapshot);
          fetchedLoadedRef.current = true;
          if (snapshot.repos) setLatestRepos(normalizeRepos(snapshot.repos));
          setFetched(snapshot);
          setFetchedError("");
          setFetchedLoaded(true);
        } else if (result.message === new SignedOutError().message) {
          onSignedOutRef.current?.();
        } else {
          setFetchedError(result.message);
        }
      },
    });
    loaderRef.current = loader;
    const load = async () => {
      await loader.refresh();
      if (!stopped) timer = window.setTimeout(load, pollMillis);
    };
    load();
    return () => { stopped = true; loaderRef.current = null; loader.cancel(); window.clearTimeout(timer); };
  }, [controlled, queryKey, view, workstream, source, repos, quick, page, pageSize]);

  const progress = runningJobs(runners);
  const running = new Set(progress.keys());

  function choose(next) {
    setView(next);
    setPage(0);
    try { localStorage.setItem(viewKey, next); } catch { /* The choice lasts for this visit. */ }
    if (typeof document !== "undefined") document.documentElement.scrollTop = 0;
  }

  function changeSource(next) {
    setSource(next);
    setPage(0);
  }

  function changeRepos(next) {
    const chosen = normalizeRepos(next);
    setRepos(chosen);
    if (!workstream) saveRepos(chosen);
    setPage(0);
  }

  function changeQuick(next) {
    setQuick(next);
    setPage(0);
  }

  function goToPage(next) {
    const maxPage = Math.max(0, pagination.totalPages - 1);
    setPage(Math.min(maxPage, Math.max(0, next)));
    if (typeof document !== "undefined") document.documentElement.scrollTop = 0;
  }

  const isLoaded = controlled ? loaded : fetchedLoaded;
  const pageError = controlled ? error : fetchedError;
  const activeFetched = controlled
    ? null
    : (fetched.queryKey === queryKey ? fetched : (viewCacheRef.current.get(queryKey) || fetched));
  const showRefreshing = !controlled && isLoaded && refreshing;

  let counts;
  let sources;
  let knownRepos;
  let boardTickets;
  let boardDoneTotal;
  let listJobs;
  let pagination;
  let hasAnyJobs;

  if (controlled) {
    const all = tickets;
    counts = quickCounts(all, source, running, repos);
    sources = sourcesOf(filterJobs(all, { repos }, running));
    knownRepos = reposOf(all);
    const shown = filterJobs(all, { source, repos, quick }, running);
    boardTickets = shown;
    boardDoneTotal = undefined;
    const ordered = newestFirst(shown);
    const total = ordered.length;
    const maxPage = Math.max(0, Math.ceil(total / pageSize) - 1);
    const currentPage = Math.min(page, maxPage);
    const offset = currentPage * pageSize;
    listJobs = ordered.slice(offset, offset + pageSize);
    pagination = paginationOf({ total, offset, count: listJobs.length, pageSize });
    hasAnyJobs = all.length > 0;
  } else {
    const activeList = activeFetched.tickets;
    counts = activeFetched.counts || quickCounts(activeList, source, running);
    if (counts.succeeded != null) counts = { ...counts, done: counts.succeeded };
    sources = activeFetched.sources || sourcesOf(activeList);
    knownRepos = latestRepos ?? (activeFetched.repos ? normalizeRepos(activeFetched.repos) : reposOf(activeList));
    boardTickets = activeList;
    boardDoneTotal = activeFetched.view === "board" ? activeFetched.doneTotal : undefined;
    const orderedList = newestFirst(activeList);
    listJobs = activeFetched.view === "list" ? orderedList : orderedList.slice(0, pageSize);
    pagination = paginationOf({
      total: activeFetched.total,
      offset: activeFetched.view === "list" ? activeFetched.offset : 0,
      count: listJobs.length,
      pageSize,
      hasMore: activeFetched.view === "list" ? activeFetched.hasMore : activeFetched.total > listJobs.length,
    });
    const totalFromCounts = activeFetched.counts
      ? Object.values(activeFetched.counts).reduce((sum, n) => sum + (n || 0), 0)
      : 0;
    hasAnyJobs = Boolean(source || quick || repos.length) || activeFetched.total > 0 || activeList.length > 0 || totalFromCounts > 0 || sources.length > 0;
  }

  // A saved repo that no longer has jobs is dropped, so it cannot hide every job.
  const serverRepos = controlled ? (loaded ? knownRepos : null) : latestRepos;
  const staleRepos = serverRepos ? repos.filter(repo => !serverRepos.includes(repo)) : [];
  useEffect(() => {
    if (staleRepos.length > 0) changeRepos(repos.filter(repo => !staleRepos.includes(repo)));
  }, [staleRepos.join("\n")]);

  const canRun = role !== "viewer";
  const shownCount = view === "board" ? boardTickets.length : listJobs.length;
  const coldLoading = !isLoaded && !pageError;

  return <div className="page jobs-page">
    <header className="page-head">
      <div className="page-head-title">
        <h1>Jobs</h1>
        {showRefreshing && <span className="page-refresh" role="status" aria-label="Refreshing Jobs" title="Refreshing"><RefreshCw className="size-3.5 state-working" aria-hidden="true" /></span>}
      </div>
      <div className="page-actions">
        <div className="range" role="group" aria-label="Show jobs as">
          <button type="button" aria-pressed={view === "board"} onClick={() => choose("board")}><Columns3 className="size-3.5" aria-hidden="true" />Board</button>
          <button type="button" aria-pressed={view === "list"} onClick={() => choose("list")}><List className="size-3.5" aria-hidden="true" />List</button>
        </div>
        {canRun && <Button asChild><a href="#/new" title="New job (n)"><Plus className="size-4" aria-hidden="true" />New job</a></Button>}
      </div>
    </header>
    {workstream && <div className="page-note"><a className="link-button" href={"#/workstreams/" + workstream}>{workstream.startsWith("ws.") ? "Back to workstream" : workstream}</a> · <a className="link-button" href="#/jobs">Show all jobs</a></div>}
    {pageError && <ErrorBanner message={pageError} onRetry={controlled ? onRetry : retryFetch} retrying={retrying} />}
    {coldLoading && <JobsSkeleton view={view} />}
    {isLoaded && !hasAnyJobs && !pageError && (workstream ? <p className="empty">{workstream.startsWith("ws.") ? "No jobs yet." : "No investigations yet."}</p> : <JobsEmpty canRun={canRun} />)}
    {isLoaded && hasAnyJobs && <details className="board-filters" open={view === "list" || Boolean(source || quick || repos.length)}>
      <summary>Filters{(source || quick || repos.length > 0) && <span> · {Number(Boolean(source)) + Number(Boolean(quick)) + repos.length} active</span>}</summary>
      <JobFilters counts={counts} sources={sources} source={source} repos={knownRepos} selectedRepos={repos} quick={quick} onSource={changeSource} onRepos={changeRepos} onQuick={changeQuick} />
    </details>}
    {isLoaded && <div className="page-updating" data-refreshing={showRefreshing || undefined}>
      {hasAnyJobs && shownCount === 0 && <p className="empty">No jobs match these filters. <button type="button" className="link-button" onClick={() => { changeSource(""); changeRepos([]); changeQuick(""); }}>{workstream ? "Clear filters" : "Show all jobs"}</button></p>}
      {shownCount > 0 && (view === "board"
        ? <JobBoard tickets={boardTickets} running={running} progress={progress} doneTotal={boardDoneTotal} onViewList={() => choose("list")} canRetry={role !== "viewer"} />
        : <JobList jobs={listJobs} running={running} pagination={pagination} onPrev={() => goToPage(page - 1)} onNext={() => goToPage(page + 1)} />)}
    </div>}
  </div>;
}
