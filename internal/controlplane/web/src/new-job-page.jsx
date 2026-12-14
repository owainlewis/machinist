import React, { useCallback, useEffect, useRef, useState } from "react";
import { ArrowLeft, FolderGit2, LoaderCircle, Play, Plus } from "lucide-react";
import { Button } from "@/components/ui/button";
import { ErrorBanner } from "@/components/ui/error-banner";
import { Select } from "@/components/ui/select";
import { api, SignedOutError } from "./api.js";
import { onlineHarnessSet } from "./automations.js";
import { canStart, harnessOptionLabel, hasOnlineRunner, initialInputValues, initialPipeline, keyFor, modelPlaceholder, pipelineInputs, runRequest, supportedHarnesses, titleOf } from "./new-job.js";
import { jobHref } from "./routes.js";
import { AgentBadges } from "./agent-badge.jsx";
import { HarnessMark } from "./harness-mark.jsx";
import { pipelineAgents } from "./agents.js";
import { retryPrefill } from "./retry.js";

function NewJobSkeleton() {
  return <div className="new-job page-skeleton new-job-skeleton" role="status" aria-busy="true">
    <span className="sr-only">Loading pipelines</span>
    <div aria-hidden="true">
      <span className="skeleton skeleton-label skeleton-field-label" style={{ width: "76px" }} />
      <span className="skeleton skeleton-control" />
    </div>
    <div aria-hidden="true">
      <span className="skeleton skeleton-label skeleton-field-label" style={{ width: "48px" }} />
      <span className="skeleton skeleton-control" />
      <div className="preset-about">
        <span className="skeleton skeleton-text" style={{ width: "62%" }} />
        <div className="preset-steps">
          <span className="skeleton skeleton-pill" style={{ width: "74px" }} />
          <span className="skeleton skeleton-pill" style={{ width: "88px" }} />
          <span className="skeleton skeleton-pill" style={{ width: "68px" }} />
        </div>
      </div>
    </div>
    <div className="new-job-fields-row" aria-hidden="true">
      <div>
        <span className="skeleton skeleton-label skeleton-field-label" style={{ width: "110px" }} />
        <span className="skeleton skeleton-control" />
      </div>
      <div>
        <span className="skeleton skeleton-label skeleton-field-label" style={{ width: "96px" }} />
        <span className="skeleton skeleton-control" />
      </div>
    </div>
    <div aria-hidden="true">
      <span className="skeleton skeleton-label skeleton-field-label" style={{ width: "54px" }} />
      <span className="skeleton skeleton-textarea" />
      <span className="skeleton skeleton-meta" style={{ width: "210px", marginTop: "6px" }} />
    </div>
    <div className="new-job-actions" aria-hidden="true">
      <span className="skeleton skeleton-button" style={{ width: "108px", height: "36px" }} />
      <span className="skeleton skeleton-meta" style={{ width: "96px" }} />
    </div>
  </div>;
}

function NewJobNoRepos({ isAdmin }) {
  return <section className="panel empty-panel new-job-empty" aria-labelledby="new-job-empty-title">
    <div className="empty-panel-head">
      <FolderGit2 className="size-5" aria-hidden="true" />
      <h2 id="new-job-empty-title" className="chart-title">No repositories connected</h2>
    </div>
    <p className="page-note">
      {isAdmin
        ? "Connect at least one GitHub repository before starting a job."
        : "No repositories are connected yet. Ask an admin to connect a repository before starting a job."}
    </p>
    <div className="empty-panel-actions">
      {isAdmin && <Button asChild>
        <a href="#/settings/projects">
          <Plus className="size-4" aria-hidden="true" />
          Connect a repository
        </a>
      </Button>}
      <Button asChild variant="outline">
        <a href="#/jobs">Back to Jobs</a>
      </Button>
    </div>
  </section>;
}

// NewJobPage starts a job through the run API, like curl or a tracker would.
export function NewJobPage({ role = "admin", retryID = "", onSignedOut }) {
  const [options, setOptions] = useState(null);
  const [pipeline, setPipeline] = useState("");
  const [repo, setRepo] = useState("");
  const [baseBranch, setBaseBranch] = useState("");
  const [inputs, setInputs] = useState({});
  const [harness, setHarness] = useState("");
  const [model, setModel] = useState("");
  const [prompt, setPrompt] = useState("");
  const [retryNote, setRetryNote] = useState(null);
  const [loadError, setLoadError] = useState("");
  const [retrying, setRetrying] = useState(false);
  const [error, setError] = useState("");
  const [pending, setPending] = useState(false);
  const lastKey = useRef(null);
  const loadSeq = useRef(0);
  const mounted = useRef(true);
  useEffect(() => () => { mounted.current = false; }, []);

  const loadOptions = useCallback(async () => {
    const seq = ++loadSeq.current;
    const loadRunners = api("/api/v1/runners")
      .then(reply => ({ loaded: true, runners: Array.isArray(reply?.runners) ? reply.runners : [] }))
      .catch(failure => {
        if (failure instanceof SignedOutError) throw failure;
        return { loaded: false, runners: [] };
      });
    try {
      const [pipelinesRes, repositories, runners] = await Promise.all([api("/api/v1/pipelines"), api("/api/v1/repositories"), loadRunners]);
      if (!mounted.current || seq !== loadSeq.current) return;
      const pipelineList = pipelinesRes.pipelines || pipelinesRes.presets || [];
      const firstPipeline = initialPipeline(pipelineList, pipelinesRes.default);
      const firstPipelineObj = pipelineList.find(item => item.name === firstPipeline);
      setOptions({
        pipelines: pipelineList,
        repositories: repositories.repositories,
        runners: runners.runners,
        runnersLoaded: runners.loaded,
      });
      setPipeline(firstPipeline);
      setInputs(initialInputValues(firstPipelineObj));
      setRepo(repositories.repositories[0] || "");
      setLoadError("");
      setRetryNote(null);
      if (retryID) {
        // Pre-fill only. The person edits what they like and presses Start.
        let filled = null;
        try {
          filled = retryPrefill(await api(`/api/v1/tickets/${encodeURIComponent(retryID)}`), { repositories: repositories.repositories, pipelines: pipelineList });
        } catch (failure) {
          if (failure instanceof SignedOutError) throw failure;
        }
        if (!mounted.current || seq !== loadSeq.current) return;
        if (!filled) {
          setRetryNote({ id: retryID, failed: true });
        } else {
          const chosenPipeline = pipelineList.find(item => item.name === filled.pipeline) || firstPipelineObj;
          if (filled.repo) setRepo(filled.repo);
          if (filled.pipeline) setPipeline(filled.pipeline);
          setInputs(initialInputValues(chosenPipeline, filled.vars));
          setBaseBranch(filled.baseBranch);
          setHarness(filled.harness);
          setModel(filled.model);
          setPrompt(filled.prompt);
          setRetryNote({ id: filled.id, unfixable: filled.unfixable });
        }
      }
    } catch (failure) {
      if (!mounted.current || seq !== loadSeq.current) return;
      if (failure instanceof SignedOutError) onSignedOut();
      else setLoadError(failure.message);
    }
  }, [onSignedOut, retryID]);

  useEffect(() => {
    loadOptions();
    return () => { loadSeq.current += 1; };
  }, [loadOptions]);

  const retryLoad = useCallback(async () => {
    setRetrying(true);
    try {
      await loadOptions();
    } finally {
      if (mounted.current) setRetrying(false);
    }
  }, [loadOptions]);

  const chosen = options?.pipelines.find(item => item.name === pipeline);
  const declaredInputs = pipelineInputs(chosen);
  const onlineHarnesses = onlineHarnessSet(options?.runners);

  function changePipeline(next) {
    setPipeline(next);
    const nextPipelineObj = options?.pipelines.find(item => item.name === next);
    setInputs(initialInputValues(nextPipelineObj));
  }

  function changeHarness(next) {
    setHarness(next);
    if (next !== harness) setModel("");
  }

  const ready = canStart({ pipeline, repo, prompt, inputs, pipelineInputs: declaredInputs }) && !pending;
  async function submit(event) {
    event.preventDefault();
    if (!ready) return;
    setPending(true);
    setError("");
    const fields = declaredInputs.length > 0 ? { pipeline, repo, prompt, inputs } : { pipeline, repo, prompt };
    if (baseBranch.trim()) fields.base_branch = baseBranch.trim();
    if (harness.trim()) fields.harness = harness.trim();
    if (model.trim()) fields.model = model.trim();
    lastKey.current = keyFor(lastKey.current, fields);
    try {
      const job = await api("/machinist/run", {
        method: "POST",
        body: runRequest({ key: lastKey.current.key, pipeline, repo, baseBranch, prompt, inputs, pipelineInputs: declaredInputs, harness, model }),
      });
      if (mounted.current) window.location.hash = jobHref(job.id);
    } catch (failure) {
      if (!mounted.current) return;
      if (failure instanceof SignedOutError) onSignedOut();
      else setError(failure.message);
      setPending(false);
    }
  }
  function submitOnShortcut(event) {
    if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) submit(event);
  }

  const title = titleOf(prompt);
  return <div className="page new-job-page">
    <a className="back-link" href="#/jobs"><ArrowLeft className="size-3.5" aria-hidden="true" />Jobs</a>
    <header className="page-head"><h1>New job</h1></header>
    {!options && !loadError && <NewJobSkeleton />}
    {!options && loadError && <ErrorBanner message={loadError} onRetry={retryLoad} retrying={retrying} />}
    {options && !options.repositories.length && <NewJobNoRepos isAdmin={role === "admin"} />}
    {options && retryNote && <p className="page-warning" role="status">
      {retryNote.failed
        ? <>Could not load job {retryNote.id}, so the form is empty.</>
        : <>Filled in from <a href={jobHref(retryNote.id)}>job {retryNote.id}</a>. Change anything, then start it.{retryNote.unfixable ? <> {retryNote.unfixable}</> : null}</>}
    </p>}
    {options && options.repositories.length > 0 && options.runnersLoaded && !hasOnlineRunner(options.runners) && (
      <p className="page-warning" role="status">
        No runners are online. You can still start a job, and it will wait in the queue until a runner connects.{" "}
        <a href="#/runners">View Runners</a>
      </p>
    )}
    {options && options.repositories.length > 0 && <form className="new-job" onSubmit={submit}>
      <div className="new-job-fields-row">
        <div>
          <label className="field-label" htmlFor="new-job-repo">Repository</label>
          <Select id="new-job-repo" value={repo} onChange={setRepo} disabled={pending || !options.repositories.length}>
            {options.repositories.map(name => <option key={name} value={name}>{name}</option>)}
          </Select>
        </div>
        <div>
          <label className="field-label" htmlFor="new-job-base-branch">Base branch <span className="field-optional">(optional)</span></label>
          <input
            id="new-job-base-branch"
            className="field-control"
            value={baseBranch}
            onChange={event => setBaseBranch(event.target.value)}
            onKeyDown={submitOnShortcut}
            placeholder="Repository default branch"
            disabled={pending}
          />
        </div>
      </div>
      <div>
        <label className="field-label" htmlFor="new-job-pipeline">Pipeline</label>
        <Select id="new-job-pipeline" value={pipeline} onChange={changePipeline} disabled={pending} aria-describedby="new-job-pipeline-about">
          {options.pipelines.map(item => <option key={item.name} value={item.name}>{item.name}</option>)}
        </Select>
        {chosen && <div id="new-job-pipeline-about" className="preset-about">
          {chosen.description && <p>{chosen.description}</p>}
          <ol className="preset-steps" aria-label="Steps">{chosen.steps.map(step => <li key={step.name}><span>{step.name}{step.agents.map((agent, index) => <HarnessMark key={index} harness={agent.harness} className="preset-step-mark" />)}</span></li>)}</ol>
          {pipelineAgents(chosen).length > 0 && <p className="preset-agents"><span className="preset-agents-label">Agents</span><AgentBadges agents={pipelineAgents(chosen)} /></p>}
        </div>}
      </div>
      {declaredInputs.length > 0 && <fieldset className="preset-inputs">
        <legend className="field-label">Pipeline inputs</legend>
        <div className="preset-inputs-grid">
          {declaredInputs.map(item => <div key={item.name} className="preset-input-field">
            <label className="field-label" htmlFor={`new-job-input-${item.name}`}>
              <code>{item.name}</code>
              {item.required ? <span className="field-required" aria-label="required">*</span> : <span className="field-optional">(optional)</span>}
            </label>
            <input
              id={`new-job-input-${item.name}`}
              className="field-control"
              value={inputs[item.name] ?? ""}
              onChange={event => setInputs(current => ({ ...current, [item.name]: event.target.value }))}
              onKeyDown={submitOnShortcut}
              placeholder={item.default !== undefined ? item.default : ""}
              required={item.required}
              disabled={pending}
            />
            {item.description && <p className="field-hint">{item.description}</p>}
          </div>)}
        </div>
      </fieldset>}
      <div className="new-job-fields-row">
        <div>
          <label className="field-label" htmlFor="new-job-harness">Harness <span className="field-optional">(optional)</span></label>
          <Select id="new-job-harness" value={harness} onChange={changeHarness} disabled={pending}>
            <option value="">Pipeline default</option>
            {supportedHarnesses.map(item => <option key={item} value={item}>{harnessOptionLabel(item, onlineHarnesses)}</option>)}
          </Select>
        </div>
        <div>
          <label className="field-label" htmlFor="new-job-model">Model <span className="field-optional">(optional)</span></label>
          <input
            id="new-job-model"
            className="field-control"
            value={model}
            onChange={event => setModel(event.target.value)}
            placeholder={modelPlaceholder(harness)}
            disabled={pending}
          />
        </div>
      </div>
      <div>
        <label className="field-label" htmlFor="new-job-prompt">Prompt</label>
        <textarea id="new-job-prompt" className="field-control new-job-prompt" rows={8} value={prompt} onChange={event => setPrompt(event.target.value)} onKeyDown={submitOnShortcut} placeholder="What should the agent do? Paste a spec or describe the change." disabled={pending} />
        <p className="field-hint">{title ? <>Title: <strong>{title}</strong></> : "The first line becomes the job's title."}</p>
      </div>
      {error && <ErrorBanner message={error} />}
      <div className="new-job-actions">
        <Button type="submit" disabled={!ready} aria-busy={pending || undefined}>
          {pending ? <LoaderCircle className="size-4 state-working" aria-hidden="true" /> : <Play className="size-4" aria-hidden="true" />}
          {pending ? "Starting" : "Start job"}
        </Button>
        <span className="field-hint new-job-shortcut">Ctrl or ⌘ + Enter</span>
      </div>
    </form>}
  </div>;
}
