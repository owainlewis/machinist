import React, { useCallback, useEffect, useRef, useState } from "react";
import { ArrowLeft, LoaderCircle, Play } from "lucide-react";
import { Button } from "@/components/ui/button";
import { ErrorBanner } from "@/components/ui/error-banner";
import { Select } from "@/components/ui/select";
import { api, SignedOutError } from "./api.js";
import { onlineHarnessSet } from "./automations.js";
import { canStart, harnessOptionLabel, initialInputValues, initialPreset, keyFor, modelPlaceholder, presetInputs, runRequest, supportedHarnesses, titleOf } from "./new-job.js";
import { jobHref } from "./routes.js";
import { AgentBadges } from "./agent-badge.jsx";
import { HarnessMark } from "./harness-mark.jsx";
import { presetAgents } from "./agents.js";

function NewJobSkeleton() {
  return <div className="new-job page-skeleton new-job-skeleton" role="status" aria-busy="true">
    <span className="sr-only">Loading presets</span>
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

// NewJobPage starts a job through the run API, like curl or a tracker would.
export function NewJobPage({ onSignedOut }) {
  const [options, setOptions] = useState(null);
  const [preset, setPreset] = useState("");
  const [repo, setRepo] = useState("");
  const [inputs, setInputs] = useState({});
  const [harness, setHarness] = useState("");
  const [model, setModel] = useState("");
  const [prompt, setPrompt] = useState("");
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
    const loadRunners = api("/api/v1/runners").catch(failure => {
      if (failure instanceof SignedOutError) throw failure;
      return { runners: [] };
    });
    try {
      const [presets, repositories, runners] = await Promise.all([api("/api/v1/presets"), api("/api/v1/repositories"), loadRunners]);
      if (!mounted.current || seq !== loadSeq.current) return;
      const firstPreset = initialPreset(presets.presets, presets.default);
      const firstPresetObj = presets.presets.find(item => item.name === firstPreset);
      setOptions({
        presets: presets.presets,
        repositories: repositories.repositories,
        runners: Array.isArray(runners?.runners) ? runners.runners : [],
      });
      setPreset(firstPreset);
      setInputs(initialInputValues(firstPresetObj));
      setRepo(repositories.repositories[0] || "");
      setLoadError("");
    } catch (failure) {
      if (!mounted.current || seq !== loadSeq.current) return;
      if (failure instanceof SignedOutError) onSignedOut();
      else setLoadError(failure.message);
    }
  }, [onSignedOut]);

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

  const chosen = options?.presets.find(item => item.name === preset);
  const declaredInputs = presetInputs(chosen);
  const onlineHarnesses = onlineHarnessSet(options?.runners);

  function changePreset(next) {
    setPreset(next);
    const nextPresetObj = options?.presets.find(item => item.name === next);
    setInputs(initialInputValues(nextPresetObj));
  }

  function changeHarness(next) {
    setHarness(next);
    if (next !== harness) setModel("");
  }

  const ready = canStart({ preset, repo, prompt, inputs, presetInputs: declaredInputs }) && !pending;
  async function submit(event) {
    event.preventDefault();
    if (!ready) return;
    setPending(true);
    setError("");
    const fields = declaredInputs.length > 0 ? { preset, repo, prompt, inputs } : { preset, repo, prompt };
    if (harness.trim()) fields.harness = harness.trim();
    if (model.trim()) fields.model = model.trim();
    lastKey.current = keyFor(lastKey.current, fields);
    try {
      const job = await api("/machinist/run", {
        method: "POST",
        body: runRequest({ key: lastKey.current.key, preset, repo, prompt, inputs, presetInputs: declaredInputs, harness, model }),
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
    {options && !options.repositories.length && <p className="page-warning" role="alert">No repositories are connected. Add one on the <a href="#/settings/projects">Projects</a> page.</p>}
    {options && <form className="new-job" onSubmit={submit}>
      <div>
        <label className="field-label" htmlFor="new-job-repo">Repository</label>
        <Select id="new-job-repo" value={repo} onChange={setRepo} disabled={pending || !options.repositories.length}>
          {options.repositories.map(name => <option key={name} value={name}>{name}</option>)}
        </Select>
      </div>
      <div>
        <label className="field-label" htmlFor="new-job-preset">Preset</label>
        <Select id="new-job-preset" value={preset} onChange={changePreset} disabled={pending} aria-describedby="new-job-preset-about">
          {options.presets.map(item => <option key={item.name} value={item.name}>{item.name}</option>)}
        </Select>
        {chosen && <div id="new-job-preset-about" className="preset-about">
          {chosen.description && <p>{chosen.description}</p>}
          <ol className="preset-steps" aria-label="Steps">{chosen.steps.map(step => <li key={step.name}><span>{step.name}{step.agents.map((agent, index) => <HarnessMark key={index} harness={agent.harness} className="preset-step-mark" />)}</span></li>)}</ol>
          {presetAgents(chosen).length > 0 && <p className="preset-agents"><span className="preset-agents-label">Agents</span><AgentBadges agents={presetAgents(chosen)} /></p>}
        </div>}
      </div>
      {declaredInputs.length > 0 && <fieldset className="preset-inputs">
        <legend className="field-label">Inputs</legend>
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
            <option value="">Preset default</option>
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
