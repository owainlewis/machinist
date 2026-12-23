import React, { useCallback, useEffect, useRef, useState } from "react";
import { CalendarClock, LoaderCircle, Pencil, Play, Plus, RotateCcw, Trash2, X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { ErrorBanner } from "@/components/ui/error-banner";
import { Select } from "@/components/ui/select";
import { harnessLabel } from "./agents.js";
import { api, SignedOutError } from "./api.js";
import {
  automationExample, automationHarnesses, automationPath, automationPayload, automationRunPath,
  canRunAutomation, canSaveAutomation, formatDueAt, formatNextDue, isRunEdited, onlineHarnessSet,
  runAutomationBody,
} from "./automations.js";
import { State, relativeTime } from "./display.jsx";
import { HarnessMark } from "./harness-mark.jsx";
import { jobState, runningJobs } from "./jobs.js";
import { initialInputValues, pipelineInputs } from "./new-job.js";
import { jobHref } from "./routes.js";
import { createStatusLoader } from "./status-loader.js";

const pollMillis = 2000;

function harnessOptionLabel(name, onlineHarnesses) {
  const label = harnessLabel(name);
  if (onlineHarnesses.size > 0 && !onlineHarnesses.has(name)) return `${label} (no online runner)`;
  return label;
}

function AutomationRow({ automation, running, now, canRun, confirmingDelete, deleting, onRun, onEdit, onAskDelete, onCancelDelete, onConfirmDelete }) {
  const last = automation.last_ticket;
  const lastState = last ? jobState(last, running.has(last.id)) : "";
  const scheduled = Boolean(automation.schedule);
  const dueAt = scheduled ? formatDueAt(automation.next_due, automation.timezone) : "";
  const hasAgentOverride = Boolean(automation.harness || automation.model);

  return <tr data-automation={automation.name}>
    <td className="automation-name">
      <div className="automation-name-cell">
        <strong>{automation.name}</strong>
        {automation.workstream_id && <a className="link-button" href={"#/workstreams/" + automation.workstream_id}>Workstream</a>}
        {!automation.editable && <span className="automation-source-tag" title="Defined in factory/automations/">File</span>}
      </div>
    </td>
    <td className="automation-detail">{automation.repo}{automation.base_branch && <> · <code>{automation.base_branch}</code></>}</td>
    <td className="automation-detail automation-preset">
      <div className="automation-preset-cell">
        <span>{automation.pipeline || automation.preset || automation.agent}</span>
        {hasAgentOverride && <span className="automation-override-badge">
          {automation.harness && <HarnessMark harness={automation.harness} className="automation-override-mark" />}
          <span>{[automation.harness ? harnessLabel(automation.harness) : "", automation.model].filter(Boolean).join(" · ")}</span>
        </span>}
      </div>
    </td>
    <td className="automation-schedule">
      {scheduled
        ? <><code>{automation.schedule}</code>{automation.timezone && <span className="automation-tz">{automation.timezone}</span>}</>
        : <span className="automation-manual">Manual</span>}
    </td>
    <td className="automation-due">
      {automation.workstream_paused ? "Paused" : scheduled
        ? <><time dateTime={automation.next_due} title={dueAt || undefined}>{formatNextDue(automation.next_due, now)}</time>{dueAt && <span className="automation-due-at">{dueAt}</span>}</>
        : <span className="automation-never">—</span>}
    </td>
    <td className="automation-last">
      {last
        ? <div className="automation-last-cell">
          <a className="automation-last-run" href={jobHref(last.id)} title={last.outcome || undefined}>
            <State value={lastState} />
            <time dateTime={last.updated_at || last.created_at}>{relativeTime(last.updated_at || last.created_at, now)}</time>
          </a>
          {last.outcome && <span className="automation-outcome" title={last.outcome}>{last.outcome}</span>}
        </div>
        : <span className="automation-never">Never</span>}
    </td>
    <td className="automation-action">
      {canRun && <div className="automation-actions">
        {confirmingDelete
          ? <>
            <Button type="button" variant="destructive" size="sm" disabled={deleting} aria-busy={deleting || undefined} onClick={() => onConfirmDelete(automation)}>
              {deleting && <LoaderCircle className="size-3.5 state-working" aria-hidden="true" />}
              {deleting ? "Deleting" : "Delete"}
            </Button>
            <Button type="button" variant="outline" size="sm" disabled={deleting} onClick={onCancelDelete}>Cancel</Button>
          </>
          : <>
            <Button type="button" variant="outline" size="sm" disabled={automation.workstream_paused} onClick={() => onRun(automation)} aria-label={`Run ${automation.name}`}>
              <Play className="size-3.5" aria-hidden="true" />
              Run
            </Button>
            {automation.editable && <>
              <button type="button" className="icon-button" onClick={() => onEdit(automation)} aria-label={`Edit ${automation.name}`} title="Edit automation">
                <Pencil className="size-3.5" aria-hidden="true" />
              </button>
              <button type="button" className="icon-button automation-delete-button" disabled={Boolean(automation.workstream_id)} onClick={() => onAskDelete(automation.name)} aria-label={`Delete ${automation.name}`} title="Delete automation">
                <Trash2 className="size-3.5" aria-hidden="true" />
              </button>
            </>}
          </>}
      </div>}
    </td>
  </tr>;
}

function AutomationsEmpty({ canRun, onNew }) {
  return <section className="panel automations-empty" aria-labelledby="automations-empty-title">
    <div className="automations-empty-head">
      <CalendarClock className="size-5" aria-hidden="true" />
      <h2 id="automations-empty-title" className="chart-title">No automations yet</h2>
    </div>
    <p className="page-note">
      Save reusable agent prompts with a repository, pipeline, optional harness/model, and optional cron schedule — then run them on demand or on a schedule. Every run appears in <a href="#/jobs">Jobs</a>.
    </p>
    {canRun && <div className="automations-empty-actions">
      <Button type="button" onClick={onNew}>
        <Plus className="size-4" aria-hidden="true" />
        New automation
      </Button>
    </div>}
    <div className="automations-example-block">
      <span className="inspector-file-label">You can also check in files under <code>factory/automations/</code>:</span>
      <pre className="inspector-code automations-example">{automationExample}</pre>
    </div>
  </section>;
}

const automationSkeletonRows = [
  ["148px", "108px", "72px", "96px", "82px"],
  ["172px", "120px", "64px", "60px", "54px"],
  ["136px", "96px", "80px", "88px", "78px"],
  ["156px", "114px", "68px", "64px", "60px"],
];

function AutomationsSkeleton() {
  return <div className="list-card automations-skeleton" role="status" aria-busy="true">
    <span className="sr-only">Loading automations</span>
    <div className="skeleton-table-head" aria-hidden="true">
      <span className="skeleton skeleton-label skeleton-grow" style={{ maxWidth: "88px" }} />
      <span className="skeleton skeleton-label skeleton-hide-narrow" style={{ width: "74px" }} />
      <span className="skeleton skeleton-label skeleton-hide-narrow" style={{ width: "52px" }} />
      <span className="skeleton skeleton-label skeleton-hide-narrow" style={{ width: "68px" }} />
      <span className="skeleton skeleton-label skeleton-hide-mobile" style={{ width: "64px" }} />
      <span className="skeleton skeleton-label" style={{ width: "64px" }} />
      <span className="skeleton skeleton-label" style={{ width: "56px" }} />
    </div>
    {automationSkeletonRows.map(([nameWidth, repoWidth, presetWidth, scheduleWidth, dueWidth], index) => (
      <div key={index} className="skeleton-table-row" aria-hidden="true">
        <span className="skeleton skeleton-title skeleton-grow" style={{ maxWidth: nameWidth }} />
        <span className="skeleton skeleton-meta skeleton-hide-narrow" style={{ width: repoWidth }} />
        <span className="skeleton skeleton-meta skeleton-hide-narrow" style={{ width: presetWidth }} />
        <span className="skeleton skeleton-meta skeleton-hide-narrow" style={{ width: scheduleWidth }} />
        <span className="skeleton skeleton-meta skeleton-hide-mobile" style={{ width: dueWidth }} />
        <span className="skeleton skeleton-pill" />
        <span className="skeleton skeleton-button-sm" style={{ width: "64px" }} />
      </div>
    ))}
  </div>;
}

function useEditorOptions(onSignedOut) {
  const [options, setOptions] = useState(null);
  const [loadError, setLoadError] = useState("");
  const [retrying, setRetrying] = useState(false);
  const onSignedOutRef = useRef(onSignedOut);
  onSignedOutRef.current = onSignedOut;
  const seqRef = useRef(0);
  const mountedRef = useRef(true);

  const load = useCallback(async () => {
    const seq = ++seqRef.current;
    try {
      const [repos, pipelinesRes] = await Promise.all([api("/api/v1/repositories"), api("/api/v1/pipelines")]);
      if (!mountedRef.current || seq !== seqRef.current) return;
      const pipelines = Array.isArray(pipelinesRes?.pipelines)
        ? pipelinesRes.pipelines
        : Array.isArray(pipelinesRes?.presets) ? pipelinesRes.presets : [];
      setOptions({
        repositories: Array.isArray(repos?.repositories) ? repos.repositories : [],
        pipelines,
        defaultPipeline: pipelinesRes?.default || "",
      });
      setLoadError("");
    } catch (failure) {
      if (!mountedRef.current || seq !== seqRef.current) return;
      if (failure instanceof SignedOutError) onSignedOutRef.current?.();
      else setLoadError(failure.message);
    }
  }, []);

  useEffect(() => {
    mountedRef.current = true;
    load();
    return () => {
      mountedRef.current = false;
      seqRef.current += 1;
    };
  }, [load]);

  const retry = useCallback(async () => {
    setRetrying(true);
    try {
      await load();
    } finally {
      if (mountedRef.current) setRetrying(false);
    }
  }, [load]);

  return { options, loading: !options && !loadError, loadError, retrying, retry };
}

const focusableSelector = 'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

function useModalFocusTrap(dialogRef, { initialFocusRef, pending, onClose }) {
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;

  useEffect(() => {
    const previouslyFocused = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    initialFocusRef.current?.focus();
    return () => {
      if (previouslyFocused && previouslyFocused.isConnected) previouslyFocused.focus();
    };
  }, [initialFocusRef]);

  useEffect(() => {
    const onKeyDown = event => {
      if (event.key === "Escape" && !pending) {
        onCloseRef.current?.();
        return;
      }
      if (event.key !== "Tab") return;
      const dialog = dialogRef.current;
      if (!dialog) return;
      const focusable = Array.from(dialog.querySelectorAll(focusableSelector));
      if (!focusable.length) return;
      const first = focusable[0];
      const last = focusable[focusable.length - 1];
      const active = document.activeElement;
      if (!dialog.contains(active)) {
        event.preventDefault();
        (event.shiftKey ? last : first).focus();
      } else if (event.shiftKey && active === first) {
        event.preventDefault();
        last.focus();
      } else if (!event.shiftKey && active === last) {
        event.preventDefault();
        first.focus();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [dialogRef, pending]);
}

export function AutomationEditorDialog({ automation, workstream, onlineHarnesses = new Set(), onClose, onSaved, onSignedOut }) {
  const editing = Boolean(automation);
  const savedPipeline = automation?.pipeline || automation?.preset || automation?.agent || "";
  const { options, loading: optionsLoading, loadError, retrying: optionsRetrying, retry: retryOptions } = useEditorOptions(onSignedOut);
  const [name, setName] = useState(automation?.name || "");
  const [repo, setRepo] = useState(automation?.repo || "");
  const [baseBranch, setBaseBranch] = useState(automation?.base_branch || "");
  const [pipeline, setPipeline] = useState(savedPipeline);
  const [harness, setHarness] = useState(automation?.harness || "");
  const [model, setModel] = useState(automation?.model || "");
  const [schedule, setSchedule] = useState(automation?.schedule || "");
  const [timezone, setTimezone] = useState(automation?.timezone || "UTC");
  const [vars, setVars] = useState(() => (automation?.vars ? { ...automation.vars } : {}));
  const [prompt, setPrompt] = useState(automation?.prompt || "");
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");
  const mounted = useRef(true);
  const dialogRef = useRef(null);
  const nameRef = useRef(null);
  const promptRef = useRef(null);
  const varsInitialized = useRef(false);

  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  useModalFocusTrap(dialogRef, { initialFocusRef: editing ? promptRef : nameRef, pending, onClose });

  useEffect(() => {
    if (!options) return;
    const nextPipeline = pipeline || options.defaultPipeline || options.pipelines[0]?.name || "";
    setRepo(current => current || options.repositories[0] || "");
    setPipeline(current => current || nextPipeline);
    if (!varsInitialized.current && nextPipeline) {
      varsInitialized.current = true;
      const pipelineObj = options.pipelines.find(item => item.name === nextPipeline);
      setVars(initialInputValues(pipelineObj, editing && nextPipeline === savedPipeline ? automation?.vars : null));
    }
  }, [options, pipeline, editing, automation, savedPipeline]);

  function changeHarness(next) {
    setHarness(next);
    if (next !== harness) setModel("");
  }

  function changePipeline(next) {
    setPipeline(next);
    const nextObj = options?.pipelines.find(item => item.name === next);
    setVars(initialInputValues(nextObj, editing && next === savedPipeline ? automation?.vars : null));
  }

  const selectedPipeline = options?.pipelines.find(item => item.name === pipeline);
  const declaredInputs = pipelineInputs(selectedPipeline);
  const form = { name, repo, base_branch: baseBranch, pipeline, harness, model, schedule, timezone, prompt, runs_on: automation?.runs_on, vars };
  const ready = canSaveAutomation(form, { requireName: !editing, pipelineInputs: declaredInputs }) && !pending;
  const repoOptions = options ? (repo && !options.repositories.includes(repo) ? [repo, ...options.repositories] : options.repositories) : (repo ? [repo] : []);
  const pipelineNames = options ? options.pipelines.map(item => item.name) : [];
  const pipelineOptions = options ? (pipeline && !pipelineNames.includes(pipeline) ? [pipeline, ...pipelineNames] : pipelineNames) : (pipeline ? [pipeline] : []);

  async function submit(event) {
    event.preventDefault();
    if (!ready) return;
    setPending(true);
    setError("");
    try {
      const path = editing ? automationPath(automation.name) : workstream
        ? "/api/v1/workstreams/" + workstream.name + "/automations?sequence=" + workstream.sequence
        : "/api/v1/automations";
      const method = editing ? "PUT" : "POST";
      const body = automationPayload(form, { includeName: !editing, pipelineInputs: selectedPipeline ? declaredInputs : undefined });
      if (automation?.updated_at) body.expected_updated_at = automation.updated_at;
      await api(path, { method, body });
      if (!mounted.current) return;
      onSaved?.();
      onClose();
    } catch (failure) {
      if (!mounted.current) return;
      if (failure instanceof SignedOutError) onSignedOut?.();
      else setError(failure.message);
      setPending(false);
    }
  }

  function submitOnShortcut(event) {
    if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) submit(event);
  }

  return <div className="modal-backdrop" onClick={event => { if (event.target === event.currentTarget && !pending) onClose(); }}>
    <div ref={dialogRef} className="modal" role="dialog" aria-modal="true" aria-labelledby="automation-editor-title">
      <header className="modal-head">
        <div>
          <h2 id="automation-editor-title">{editing ? `Edit ${automation.name}` : "New automation"}</h2>
          <p className="modal-meta">
            <span>{editing ? "Changes apply to future runs." : "Save a reusable job template you can run manually or on a schedule."}</span>
          </p>
        </div>
        <button type="button" className="icon-button" onClick={onClose} disabled={pending} aria-label="Close">
          <X className="size-4" aria-hidden="true" />
        </button>
      </header>
      <form className="modal-body" onSubmit={submit}>
        {loadError && <ErrorBanner message={loadError} onRetry={retryOptions} retrying={optionsRetrying} />}
        {!editing && <div>
          <label className="field-label" htmlFor="automation-edit-name">Name</label>
          <input
            ref={nameRef}
            id="automation-edit-name"
            className="field-control"
            value={name}
            onChange={event => setName(event.target.value)}
            placeholder="nightly-review"
            disabled={pending}
          />
          <p className="field-hint">Letters, digits, hyphens, and underscores.</p>
        </div>}
        <div className="automation-fields-row">
          <div>
            <label className="field-label" htmlFor="automation-edit-repo">Repository</label>
            {optionsLoading && !repoOptions.length
              ? <span className="skeleton skeleton-control" aria-hidden="true" />
              : <Select id="automation-edit-repo" value={repo} onChange={setRepo} disabled={pending || !repoOptions.length}>
                {repoOptions.map(item => <option key={item} value={item}>{item}</option>)}
              </Select>}
          </div>
          <div>
            <label className="field-label" htmlFor="automation-edit-pipeline">Pipeline</label>
            {optionsLoading && !pipelineOptions.length
              ? <span className="skeleton skeleton-control" aria-hidden="true" />
              : <Select id="automation-edit-pipeline" value={pipeline} onChange={changePipeline} disabled={pending || !pipelineOptions.length}>
                {pipelineOptions.map(item => <option key={item} value={item}>{item}</option>)}
              </Select>}
          </div>
        </div>
        {optionsLoading && <p className="field-status" role="status" aria-busy="true">
          <LoaderCircle className="size-3.5 state-working" aria-hidden="true" />
          Loading repositories and pipelines
        </p>}
        <div>
          <label className="field-label" htmlFor="automation-edit-base-branch">Base branch <span className="field-optional">(optional)</span></label>
          <input
            id="automation-edit-base-branch"
            className="field-control"
            value={baseBranch}
            onChange={event => setBaseBranch(event.target.value)}
            onKeyDown={submitOnShortcut}
            placeholder="Repository default branch"
            disabled={pending}
          />
        </div>
        {declaredInputs.length > 0 && <fieldset className="preset-inputs">
          <legend className="field-label">Pipeline inputs</legend>
          <div className="preset-inputs-grid">
            {declaredInputs.map(item => <div key={item.name} className="preset-input-field">
              <label className="field-label" htmlFor={`automation-edit-var-${item.name}`}>
                <code>{item.name}</code>
                {item.required ? <span className="field-required" aria-label="required">*</span> : <span className="field-optional">(optional)</span>}
              </label>
              <input
                id={`automation-edit-var-${item.name}`}
                className="field-control"
                value={vars[item.name] ?? ""}
                onChange={event => setVars(current => ({ ...current, [item.name]: event.target.value }))}
                onKeyDown={submitOnShortcut}
                placeholder={item.default !== undefined ? item.default : ""}
                required={item.required}
                disabled={pending}
              />
              {item.description && <p className="field-hint">{item.description}</p>}
            </div>)}
          </div>
        </fieldset>}
        <div className="automation-fields-row">
          <div>
            <label className="field-label" htmlFor="automation-edit-harness">Harness <span className="field-optional">(optional)</span></label>
            <Select id="automation-edit-harness" value={harness} onChange={changeHarness} disabled={pending}>
              <option value="">Pipeline default</option>
              {automationHarnesses.map(item => <option key={item} value={item}>{harnessOptionLabel(item, onlineHarnesses)}</option>)}
            </Select>
          </div>
          <div>
            <label className="field-label" htmlFor="automation-edit-model">Model <span className="field-optional">(optional)</span></label>
            <input
              id="automation-edit-model"
              className="field-control"
              value={model}
              onChange={event => setModel(event.target.value)}
              placeholder="Harness default"
              disabled={pending}
            />
          </div>
        </div>
        <div className="automation-fields-row">
          <div>
            <label className="field-label" htmlFor="automation-edit-schedule">Schedule <span className="field-optional">(optional cron)</span></label>
            <input
              id="automation-edit-schedule"
              className="field-control"
              value={schedule}
              onChange={event => setSchedule(event.target.value)}
              placeholder="Leave blank for manual, or 0 9 * * 1-5"
              disabled={pending}
            />
          </div>
          <div>
            <label className="field-label" htmlFor="automation-edit-timezone">Timezone</label>
            <input
              id="automation-edit-timezone"
              className="field-control"
              value={timezone}
              onChange={event => setTimezone(event.target.value)}
              placeholder="UTC"
              disabled={pending || !schedule.trim()}
            />
          </div>
        </div>
        <div>
          <label className="field-label" htmlFor="automation-edit-prompt">Prompt</label>
          <textarea
            ref={promptRef}
            id="automation-edit-prompt"
            className="field-control automation-prompt-input"
            rows={7}
            value={prompt}
            onChange={event => setPrompt(event.target.value)}
            onKeyDown={submitOnShortcut}
            placeholder="Describe what the agent should do when this automation runs."
            disabled={pending}
          />
        </div>
        {error && <p className="form-error" role="alert">{error}</p>}
        <footer className="modal-foot">
          <span className="field-hint new-job-shortcut">Ctrl or ⌘ + Enter</span>
          <div className="modal-foot-actions">
            <Button type="button" variant="outline" onClick={onClose} disabled={pending}>Cancel</Button>
            <Button type="submit" disabled={!ready} aria-busy={pending || undefined}>
              {pending && <LoaderCircle className="size-4 state-working" aria-hidden="true" />}
              {pending ? "Saving" : (editing ? "Save changes" : "Create automation")}
            </Button>
          </div>
        </footer>
      </form>
    </div>
  </div>;
}

export function RunAutomationDialog({ automation, running, onlineHarnesses, onClose, onSignedOut }) {
  const savedPipeline = automation.pipeline || automation.preset || automation.agent || "";
  const { options, loading: optionsLoading, loadError, retrying: optionsRetrying, retry: retryOptions } = useEditorOptions(onSignedOut);
  const [repo, setRepo] = useState(automation.repo || "");
  const [baseBranch, setBaseBranch] = useState(automation.base_branch || "");
  const [pipeline, setPipeline] = useState(savedPipeline);
  const [harness, setHarness] = useState(automation.harness || "");
  const [model, setModel] = useState(automation.model || "");
  const [vars, setVars] = useState(() => (automation.vars ? { ...automation.vars } : {}));
  const [prompt, setPrompt] = useState(automation.prompt || "");
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");
  const mounted = useRef(true);
  const dialogRef = useRef(null);
  const textareaRef = useRef(null);
  const varsInitialized = useRef(false);

  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  useModalFocusTrap(dialogRef, { initialFocusRef: textareaRef, pending, onClose });

  useEffect(() => {
    if (!options || varsInitialized.current) return;
    varsInitialized.current = true;
    const pipelineObj = options.pipelines.find(item => item.name === pipeline);
    setVars(initialInputValues(pipelineObj, automation.vars));
  }, [options, pipeline, automation]);

  function changeHarness(next) {
    setHarness(next);
    if (next !== harness) setModel("");
  }

  function changePipeline(next) {
    setPipeline(next);
    const nextObj = options?.pipelines.find(item => item.name === next);
    setVars(initialInputValues(nextObj, next === savedPipeline ? automation.vars : null));
  }

  function resetToSaved() {
    setRepo(automation.repo || "");
    setBaseBranch(automation.base_branch || "");
    setPipeline(savedPipeline);
    setHarness(automation.harness || "");
    setModel(automation.model || "");
    const savedPipelineObj = options?.pipelines.find(item => item.name === savedPipeline);
    setVars(initialInputValues(savedPipelineObj, automation.vars));
    setPrompt(automation.prompt || "");
  }

  const selectedPipeline = options?.pipelines.find(item => item.name === pipeline);
  const declaredInputs = pipelineInputs(selectedPipeline);
  const current = declaredInputs.length > 0 ? { repo, base_branch: baseBranch, pipeline, harness, model, prompt, vars } : { repo, base_branch: baseBranch, pipeline, harness, model, prompt };
  const edited = isRunEdited(current, automation, declaredInputs);
  const ready = canRunAutomation(prompt, vars, declaredInputs) && Boolean(repo && pipeline) && !pending;
  const activeTicket = automation.last_ticket?.state === "working" ? automation.last_ticket : null;
  const activeState = activeTicket ? jobState(activeTicket, running.has(activeTicket.id)) : "";
  const repoOptions = options ? (repo && !options.repositories.includes(repo) ? [repo, ...options.repositories] : options.repositories) : [repo].filter(Boolean);
  const pipelineNames = options ? options.pipelines.map(item => item.name) : [];
  const pipelineOptions = options ? (pipeline && !pipelineNames.includes(pipeline) ? [pipeline, ...pipelineNames] : pipelineNames) : [pipeline].filter(Boolean);

  async function submit(event) {
    event.preventDefault();
    if (!ready) return;
    setPending(true);
    setError("");
    try {
      const body = runAutomationBody(current, automation, declaredInputs);
      const ticket = await api(automationRunPath(automation.name), { method: "POST", body });
      if (!mounted.current) return;
      onClose();
      window.location.hash = jobHref(ticket.id);
    } catch (failure) {
      if (!mounted.current) return;
      if (failure instanceof SignedOutError) onSignedOut?.();
      else setError(failure.message);
      setPending(false);
    }
  }

  function submitOnShortcut(event) {
    if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) submit(event);
  }

  return <div className="modal-backdrop" onClick={event => { if (event.target === event.currentTarget && !pending) onClose(); }}>
    <div ref={dialogRef} className="modal" role="dialog" aria-modal="true" aria-labelledby="automation-run-title">
      <header className="modal-head">
        <div>
          <h2 id="automation-run-title">Run {automation.name}</h2>
          <p className="modal-meta">
            <span>{automation.schedule ? <><code>{automation.schedule}</code>{automation.timezone ? ` ${automation.timezone}` : ""}</> : "Manual automation"}</span>
            <span aria-hidden="true">·</span>
            <span>Starts a normal job in Jobs</span>
          </p>
        </div>
        <button type="button" className="icon-button" onClick={onClose} disabled={pending} aria-label="Close">
          <X className="size-4" aria-hidden="true" />
        </button>
      </header>
      <form className="modal-body" onSubmit={submit}>
        {loadError && <ErrorBanner message={loadError} onRetry={retryOptions} retrying={optionsRetrying} />}
        {activeTicket && <p className="page-warning" role="status">
          This automation already has an active run (<a href={jobHref(activeTicket.id)}>{activeState === "running" ? "running" : "queued"}</a>). Starting now will open it instead of queuing a duplicate.
        </p>}
        <div className="automation-fields-row">
          <div>
            <label className="field-label" htmlFor="automation-run-repo">Repository</label>
            {optionsLoading && !repoOptions.length
              ? <span className="skeleton skeleton-control" aria-hidden="true" />
              : <Select id="automation-run-repo" value={repo} onChange={setRepo} disabled={pending || !repoOptions.length}>
                {repoOptions.map(item => <option key={item} value={item}>{item}</option>)}
              </Select>}
          </div>
          <div>
            <label className="field-label" htmlFor="automation-run-pipeline">Pipeline</label>
            {optionsLoading && !pipelineOptions.length
              ? <span className="skeleton skeleton-control" aria-hidden="true" />
              : <Select id="automation-run-pipeline" value={pipeline} onChange={changePipeline} disabled={pending || !pipelineOptions.length}>
                {pipelineOptions.map(item => <option key={item} value={item}>{item}</option>)}
              </Select>}
          </div>
        </div>
        {optionsLoading && <p className="field-status" role="status" aria-busy="true">
          <LoaderCircle className="size-3.5 state-working" aria-hidden="true" />
          Loading repositories and pipelines
        </p>}
        <div>
          <label className="field-label" htmlFor="automation-run-base-branch">Base branch <span className="field-optional">(optional)</span></label>
          <input
            id="automation-run-base-branch"
            className="field-control"
            value={baseBranch}
            onChange={event => setBaseBranch(event.target.value)}
            onKeyDown={submitOnShortcut}
            placeholder="Repository default branch"
            disabled={pending}
          />
        </div>
        {declaredInputs.length > 0 && <fieldset className="preset-inputs">
          <legend className="field-label">Pipeline inputs</legend>
          <div className="preset-inputs-grid">
            {declaredInputs.map(item => <div key={item.name} className="preset-input-field">
              <label className="field-label" htmlFor={`automation-run-var-${item.name}`}>
                <code>{item.name}</code>
                {item.required ? <span className="field-required" aria-label="required">*</span> : <span className="field-optional">(optional)</span>}
              </label>
              <input
                id={`automation-run-var-${item.name}`}
                className="field-control"
                value={vars[item.name] ?? ""}
                onChange={event => setVars(current => ({ ...current, [item.name]: event.target.value }))}
                onKeyDown={submitOnShortcut}
                placeholder={item.default !== undefined ? item.default : ""}
                required={item.required}
                disabled={pending}
              />
              {item.description && <p className="field-hint">{item.description}</p>}
            </div>)}
          </div>
        </fieldset>}
        <div className="automation-fields-row">
          <div>
            <label className="field-label" htmlFor="automation-run-harness">Harness</label>
            <Select id="automation-run-harness" value={harness} onChange={changeHarness} disabled={pending}>
              <option value="">Pipeline default</option>
              {automationHarnesses.map(item => <option key={item} value={item}>{harnessOptionLabel(item, onlineHarnesses)}</option>)}
            </Select>
          </div>
          <div>
            <label className="field-label" htmlFor="automation-run-model">Model</label>
            <input
              id="automation-run-model"
              className="field-control"
              value={model}
              onChange={event => setModel(event.target.value)}
              placeholder="Harness default"
              disabled={pending}
            />
          </div>
        </div>
        <div>
          <div className="automation-prompt-head">
            <label className="field-label" htmlFor="automation-run-prompt">Prompt</label>
            {edited && <div className="automation-prompt-edited">
              <span className="pill pill-info">Edited for this run</span>
              <button type="button" className="link-button automation-reset" onClick={resetToSaved} disabled={pending}>
                <RotateCcw className="size-3" aria-hidden="true" />
                Reset to saved
              </button>
            </div>}
          </div>
          <textarea
            ref={textareaRef}
            id="automation-run-prompt"
            className="field-control automation-prompt-input"
            rows={8}
            value={prompt}
            onChange={event => setPrompt(event.target.value)}
            onKeyDown={submitOnShortcut}
            disabled={pending}
          />
          <p className="field-hint">
            {edited
              ? "Changes apply to this run only. The saved automation is not modified."
              : "Run with the saved configuration or override any field for this run only."}
          </p>
        </div>
        {error && <p className="form-error" role="alert">{error}</p>}
        <footer className="modal-foot">
          <span className="field-hint new-job-shortcut">Ctrl or ⌘ + Enter</span>
          <div className="modal-foot-actions">
            <Button type="button" variant="outline" onClick={onClose} disabled={pending}>Cancel</Button>
            <Button type="submit" disabled={!ready} aria-busy={pending || undefined}>
              {pending ? <LoaderCircle className="size-4 state-working" aria-hidden="true" /> : <Play className="size-4" aria-hidden="true" />}
              {pending ? "Starting" : "Run now"}
            </Button>
          </div>
        </footer>
      </form>
    </div>
  </div>;
}

export function AutomationsView({ running = new Set(), runners = [], role = "admin", onSignedOut, createOpen = false, onCloseCreate, onOpenCreate }) {
  const canRun = role !== "viewer";
  const onlineHarnesses = onlineHarnessSet(runners);
  const [automations, setAutomations] = useState([]);
  const [loaded, setLoaded] = useState(false);
  const [loadError, setLoadError] = useState("");
  const [actionError, setActionError] = useState("");
  const [retrying, setRetrying] = useState(false);
  const [selected, setSelected] = useState(null);
  const [editing, setEditing] = useState(null);
  const [confirmDelete, setConfirmDelete] = useState("");
  const [deleting, setDeleting] = useState(false);
  const [now, setNow] = useState(() => Date.now());
  const onSignedOutRef = useRef(onSignedOut);
  onSignedOutRef.current = onSignedOut;
  const loaderRef = useRef(null);

  const refresh = useCallback(() => loaderRef.current?.refresh(), []);
  const retry = useCallback(async () => {
    if (!loaderRef.current) return;
    setRetrying(true);
    try {
      await loaderRef.current.refresh();
    } finally {
      setRetrying(false);
    }
  }, []);

  useEffect(() => {
    let stopped = false;
    let timer;
    const loader = createStatusLoader({
      request: () => api("/api/v1/automations"),
      apply: result => {
        if (result.kind === "success") {
          const list = Array.isArray(result.status?.automations) ? result.status.automations : [];
          setAutomations(list);
          setNow(Date.now());
          setLoadError("");
          setLoaded(true);
        } else if (result.message === new SignedOutError().message) {
          onSignedOutRef.current?.();
        } else {
          setLoadError(result.message);
        }
      },
    });
    loaderRef.current = loader;
    const load = async () => {
      await loader.refresh();
      if (!stopped) timer = window.setTimeout(load, pollMillis);
    };
    load();
    return () => { stopped = true; loader.cancel(); window.clearTimeout(timer); };
  }, []);

  async function deleteAutomation(automation) {
    setDeleting(true);
    setActionError("");
    try {
      await api(automationPath(automation.name), { method: "DELETE" });
      setConfirmDelete("");
      await refresh();
    } catch (failure) {
      if (failure instanceof SignedOutError) onSignedOutRef.current?.();
      else setActionError(failure.message);
    } finally {
      setDeleting(false);
    }
  }

  // Keep the selected automation's metadata fresh (e.g. last_ticket) without
  // overwriting the user's in-progress prompt edits inside the dialog.
  const selectedLive = selected
    ? automations.find(item => item.name === selected.name) || selected
    : null;

  return <>
    {loadError && <ErrorBanner message={loadError} onRetry={retry} retrying={retrying} />}
    {actionError && <ErrorBanner message={actionError} />}
    {!loaded && !loadError && <AutomationsSkeleton />}
    {loaded && !loadError && automations.length === 0 && <AutomationsEmpty canRun={canRun} onNew={onOpenCreate} />}
    {loaded && automations.length > 0 && <div className="list-card table-scroll">
      <table className="automations">
        <thead>
          <tr>
            <th scope="col">Automation</th>
            <th scope="col">Repository</th>
            <th scope="col" className="automation-preset-col">Pipeline</th>
            <th scope="col">Schedule</th>
            <th scope="col">Next due</th>
            <th scope="col">Last run</th>
            <th scope="col" className="automation-action-col"><span className="sr-only">Actions</span></th>
          </tr>
        </thead>
        <tbody>
          {automations.map(automation => <AutomationRow
            key={automation.name}
            automation={automation}
            running={running}
            now={now}
            canRun={canRun}
            confirmingDelete={confirmDelete === automation.name}
            deleting={deleting}
            onRun={item => { setConfirmDelete(""); setSelected(item); }}
            onEdit={item => { setConfirmDelete(""); setEditing(item); }}
            onAskDelete={setConfirmDelete}
            onCancelDelete={() => setConfirmDelete("")}
            onConfirmDelete={deleteAutomation}
          />)}
        </tbody>
      </table>
    </div>}
    {selectedLive && <RunAutomationDialog
      key={selectedLive.name}
      automation={selectedLive}
      running={running}
      onlineHarnesses={onlineHarnesses}
      onClose={() => setSelected(null)}
      onSignedOut={onSignedOut}
    />}
    {(createOpen || editing) && <AutomationEditorDialog
      key={editing ? `edit:${editing.name}` : "new"}
      automation={editing}
      onlineHarnesses={onlineHarnesses}
      onClose={() => { setEditing(null); onCloseCreate?.(); }}
      onSaved={refresh}
      onSignedOut={onSignedOut}
    />}
  </>;
}

export function AutomationsPage({ runners = [], role = "admin", onSignedOut }) {
  const canRun = role !== "viewer";
  const [createOpen, setCreateOpen] = useState(false);
  const progress = runningJobs(runners);
  const running = new Set(progress.keys());

  return <div className="page automations-page">
    <a className="link-button" href="#/workstreams">← Workstreams</a>
    <header className="page-head">
      <h1>Automations</h1>
      {canRun && <div className="page-actions">
        <Button type="button" onClick={() => setCreateOpen(true)}>
          <Plus className="size-4" aria-hidden="true" />
          New automation
        </Button>
      </div>}
    </header>
    <AutomationsView
      running={running}
      runners={runners}
      role={role}
      onSignedOut={onSignedOut}
      createOpen={createOpen}
      onOpenCreate={() => setCreateOpen(true)}
      onCloseCreate={() => setCreateOpen(false)}
    />
  </div>;
}
