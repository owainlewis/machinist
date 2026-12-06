import React, { useCallback, useEffect, useState } from "react";
import { ArrowDown, ArrowUp, Plus, Trash2, Workflow } from "lucide-react";
import { Button } from "@/components/ui/button";
import { ErrorBanner } from "@/components/ui/error-banner";
import { api, SignedOutError } from "./api.js";
import { applyStepEdits, insertStep, KNOWN_HARNESSES, moveStep, removeStepAt, stepEditorState, stepKind, stepSummary, updateStep } from "./pipelines.js";

// PipelinesPage lists the factory's pipelines and edits one at a time: steps
// can be reordered, removed, added (shell or agent) and reused from another
// pipeline. Saving writes the pipeline file and live-reloads the control plane.
export function PipelinesPage({ role = "admin", onSignedOut }) {
  const canEdit = role !== "viewer";
  const [pipelines, setPipelines] = useState(null);
  const [defaultName, setDefaultName] = useState("");
  const [selected, setSelected] = useState("");
  const [doc, setDoc] = useState(null);
  const [dirty, setDirty] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [agents, setAgents] = useState([]);
  const [newName, setNewName] = useState("");
  const [newDescription, setNewDescription] = useState("");
  const [showNew, setShowNew] = useState(false);
  const [reuseSource, setReuseSource] = useState("");
  const [reuseStepIndex, setReuseStepIndex] = useState("");
  const [reuseDoc, setReuseDoc] = useState(null);
  const [shellForm, setShellForm] = useState(null);
  const [editIndex, setEditIndex] = useState(null);
  const [editForm, setEditForm] = useState(null);

  const loadList = useCallback(async () => {
    try {
      const payload = await api("/api/v1/pipelines");
      setPipelines(payload.pipelines || []);
      setDefaultName(payload.default || "");
      setError("");
    } catch (failure) {
      if (failure instanceof SignedOutError) { onSignedOut?.(); return; }
      setError(failure.message);
    }
  }, [onSignedOut]);

  useEffect(() => { loadList(); }, [loadList]);
  useEffect(() => {
    if (!canEdit) return;
    api("/api/v1/agents").then(payload => setAgents(payload.agents || [])).catch(() => {});
  }, [canEdit]);

  const openPipeline = useCallback(async (name) => {
    setError("");
    setBusy(true);
    try {
      const payload = await api(`/api/v1/pipelines/${encodeURIComponent(name)}/source`);
      setSelected(name);
      setDoc(payload.pipeline);
      setDirty(false);
      setEditIndex(null);
      setEditForm(null);
    } catch (failure) {
      if (failure instanceof SignedOutError) { onSignedOut?.(); return; }
      setError(failure.message);
    } finally {
      setBusy(false);
    }
  }, [onSignedOut]);

  useEffect(() => {
    if (pipelines && !selected) {
      const first = pipelines[0];
      if (first) openPipeline(first.name);
    }
  }, [pipelines, selected, openPipeline]);

  function updateSteps(steps) {
    setDoc(current => ({ ...current, steps }));
    // Reorder/remove/reuse shift the indexes the edit form points at.
    setEditIndex(null);
    setEditForm(null);
    setDirty(true);
  }

  function openStepEditor(index) {
    if (!doc) return;
    setEditIndex(index);
    setEditForm(stepEditorState(doc.steps[index]));
  }

  function applyStepEdit(event) {
    event.preventDefault();
    if (editIndex === null || !doc) return;
    const next = applyStepEdits(doc.steps[editIndex], editForm);
    if (JSON.stringify(next) !== JSON.stringify(doc.steps[editIndex])) {
      setDoc(current => ({ ...current, steps: updateStep(current.steps, editIndex, next) }));
      setDirty(true);
    }
    setEditIndex(null);
    setEditForm(null);
  }

  async function save() {
    setBusy(true);
    setError("");
    try {
      await api(`/api/v1/pipelines/${encodeURIComponent(selected)}`, { method: "PUT", body: { pipeline: doc } });
      setDirty(false);
      await loadList();
    } catch (failure) {
      if (failure instanceof SignedOutError) { onSignedOut?.(); return; }
      setError(failure.message);
    } finally {
      setBusy(false);
    }
  }

  async function createPipeline() {
    const name = newName.trim();
    if (!name) return;
    setBusy(true);
    setError("");
    try {
      await api("/api/v1/pipelines", {
        method: "POST",
        body: { name, pipeline: { description: newDescription.trim(), steps: [{ name: "work", run: "true" }] } },
      });
      setNewName("");
      setNewDescription("");
      setShowNew(false);
      await loadList();
      await openPipeline(name);
    } catch (failure) {
      if (failure instanceof SignedOutError) { onSignedOut?.(); return; }
      setError(failure.message);
    } finally {
      setBusy(false);
    }
  }

  async function deletePipeline() {
    if (!window.confirm(`Delete pipeline ${selected}? Jobs already running keep their steps.`)) return;
    setBusy(true);
    setError("");
    try {
      await api(`/api/v1/pipelines/${encodeURIComponent(selected)}`, { method: "DELETE" });
      setSelected("");
      setDoc(null);
      await loadList();
    } catch (failure) {
      if (failure instanceof SignedOutError) { onSignedOut?.(); return; }
      setError(failure.message);
    } finally {
      setBusy(false);
    }
  }

  async function loadReuseDoc(name) {
    setReuseSource(name);
    setReuseStepIndex("");
    setReuseDoc(null);
    if (!name) return;
    try {
      const payload = await api(`/api/v1/pipelines/${encodeURIComponent(name)}/source`);
      setReuseDoc(payload.pipeline);
    } catch (failure) {
      setError(failure.message);
    }
  }

  function reuseSelectedStep() {
    if (!doc || reuseStepIndex === "" || !reuseDoc) return;
    updateSteps(insertStep(doc.steps, Number(reuseStepIndex) || doc.steps.length, reuseDoc.steps[Number(reuseStepIndex)]));
  }

  const stepList = doc?.steps || [];

  return <div className="page pipelines-page">
    <header className="page-head">
      <div className="page-head-main">
        <h1>Pipelines</h1>
        <p className="page-sub">Edit the step list each job runs. Saving writes the pipeline file and reloads the control plane.</p>
      </div>
      {canEdit && <Button type="button" size="sm" onClick={() => setShowNew(value => !value)}>
        <Plus className="size-3.5" aria-hidden="true" />New pipeline
      </Button>}
    </header>

    <ErrorBanner message={error} onRetry={error ? loadList : undefined} />

    {showNew && canEdit && <div className="pipeline-create">
      <label htmlFor="pipeline-new-name">Name</label>
      <input id="pipeline-new-name" value={newName} onChange={event => setNewName(event.target.value)} placeholder="my-pipeline" />
      <label htmlFor="pipeline-new-description">Description</label>
      <input id="pipeline-new-description" value={newDescription} onChange={event => setNewDescription(event.target.value)} placeholder="what the job does" />
      <Button type="button" size="sm" disabled={busy || !newName.trim() || !newDescription.trim()} onClick={createPipeline}>Create</Button>
      <p className="page-note">A new pipeline starts with one shell step you can edit.</p>
    </div>}

    <div className="pipelines-layout">
      <nav className="pipeline-list list-card" aria-label="Pipelines">
        {(pipelines || []).map(pipeline => <button key={pipeline.name} type="button"
          className={`pipeline-list-item${pipeline.name === selected ? " pipeline-list-item-active" : ""}`}
          onClick={() => openPipeline(pipeline.name)} aria-current={pipeline.name === selected ? "true" : undefined}>
          <Workflow className="size-4" aria-hidden="true" />
          <span className="pipeline-list-name">{pipeline.name}</span>
          {pipeline.name === defaultName && <span className="pill">default</span>}
          <span className="pipeline-list-count">{pipeline.steps?.length || 0} steps</span>
        </button>)}
        {!pipelines && <p className="page-note" role="status">Loading pipelines…</p>}
      </nav>

      <section className="pipeline-editor" aria-label={selected ? `Pipeline ${selected}` : "Pipeline editor"}>
        {!doc && <p className="page-note">Select a pipeline to edit its steps.</p>}
        {doc && <>
          <div className="pipeline-editor-head">
            <h2>{selected}{selected === defaultName && <span className="pill">default</span>}</h2>
            {doc.description && <p className="page-sub">{doc.description}</p>}
          </div>
          <ol className="pipeline-step-editor" aria-label="Steps in order">
            {stepList.map((step, index) => <li key={`${step.name}-${index}`} className="pipeline-step-row">
              <span className="pipeline-step-index">{index + 1}</span>
              <span className={`pill pipeline-step-kind`} data-kind={stepKind(step)}>{stepKind(step)}</span>
              {canEdit ? <button type="button" className="pipeline-step-open" aria-label={`Edit ${step.name}`}
                onClick={() => openStepEditor(index)}>
                <span className="pipeline-step-name">{step.name}</span>
                <span className="pipeline-step-summary">{stepSummary(step)}</span>
              </button> : <>
                <span className="pipeline-step-name">{step.name}</span>
                <span className="pipeline-step-summary">{stepSummary(step)}</span>
              </>}
              {canEdit && <span className="pipeline-step-actions">
                <Button type="button" variant="outline" size="icon" aria-label={`Move ${step.name} up`}
                  disabled={index === 0} onClick={() => updateSteps(moveStep(stepList, index, index - 1))}>
                  <ArrowUp className="size-3.5" aria-hidden="true" />
                </Button>
                <Button type="button" variant="outline" size="icon" aria-label={`Move ${step.name} down`}
                  disabled={index === stepList.length - 1} onClick={() => updateSteps(moveStep(stepList, index, index + 1))}>
                  <ArrowDown className="size-3.5" aria-hidden="true" />
                </Button>
                <Button type="button" variant="destructive" size="icon" aria-label={`Remove ${step.name}`}
                  onClick={() => updateSteps(removeStepAt(stepList, index))}>
                  <Trash2 className="size-3.5" aria-hidden="true" />
                </Button>
              </span>}
            </li>)}
            {canEdit && editIndex !== null && editForm && stepList[editIndex] && <li className="pipeline-step-edit">
              <form onSubmit={applyStepEdit}>
                <label>Step name
                  <input aria-label="Edit step name" value={editForm.name}
                    onChange={event => setEditForm({ ...editForm, name: event.target.value })} />
                </label>
                <label>Shell command (run)
                  <input aria-label="Edit shell command" value={editForm.run}
                    onChange={event => setEditForm({ ...editForm, run: event.target.value })} />
                </label>
                <label>Agent
                  <input aria-label="Edit agent" value={editForm.agent}
                    onChange={event => setEditForm({ ...editForm, agent: event.target.value })} />
                </label>
                <label>Harness
                  <input aria-label="Edit harness" value={editForm.harness} list="pipeline-harness-options"
                    onChange={event => setEditForm({ ...editForm, harness: event.target.value })} />
                  <datalist id="pipeline-harness-options">
                    {KNOWN_HARNESSES.map(harness => <option key={harness} value={harness} />)}
                  </datalist>
                </label>
                <label>Model
                  <input aria-label="Edit model" value={editForm.model}
                    onChange={event => setEditForm({ ...editForm, model: event.target.value })} />
                </label>
                <label>Before
                  <input aria-label="Edit before" value={editForm.before}
                    onChange={event => setEditForm({ ...editForm, before: event.target.value })} />
                </label>
                <label>After
                  <input aria-label="Edit after" value={editForm.after}
                    onChange={event => setEditForm({ ...editForm, after: event.target.value })} />
                </label>
                <label>Timeout
                  <input aria-label="Edit timeout" value={editForm.timeout}
                    onChange={event => setEditForm({ ...editForm, timeout: event.target.value })} />
                </label>
                <label>Idle timeout
                  <input aria-label="Edit idle timeout" value={editForm.idle_timeout}
                    onChange={event => setEditForm({ ...editForm, idle_timeout: event.target.value })} />
                </label>
                {editForm.gate && <>
                  <label>Gate message
                    <input aria-label="Edit gate message" value={editForm.gate.message}
                      onChange={event => setEditForm({ ...editForm, gate: { ...editForm.gate, message: event.target.value } })} />
                  </label>
                  <label>Gate timeout
                    <input aria-label="Edit gate timeout" value={editForm.gate.timeout}
                      onChange={event => setEditForm({ ...editForm, gate: { ...editForm.gate, timeout: event.target.value } })} />
                  </label>
                  <label>Gate details
                    <input aria-label="Edit gate details" value={editForm.gate.details}
                      onChange={event => setEditForm({ ...editForm, gate: { ...editForm.gate, details: event.target.value } })} />
                  </label>
                </>}
                {editForm.trigger && <label>Trigger preset
                  <input aria-label="Edit trigger preset" value={editForm.trigger.preset}
                    onChange={event => setEditForm({ ...editForm, trigger: { ...editForm.trigger, preset: event.target.value } })} />
                </label>}
                <span className="pipeline-step-edit-actions">
                  <Button type="submit" size="sm" disabled={!editForm.name.trim()}>Apply</Button>
                  <Button type="button" variant="ghost" size="sm" onClick={() => { setEditIndex(null); setEditForm(null); }}>Cancel</Button>
                </span>
                <p className="page-note">Anything not shown here (trigger vars, and gate/trigger keys on steps that have none) is kept as it is. The factory validates on Save.</p>
              </form>
            </li>}
          </ol>

          {canEdit && <>
            <div className="pipeline-add-row">
              {shellForm ? <form className="pipeline-add-form" onSubmit={event => {
                event.preventDefault();
                const name = shellForm.name.trim();
                const run = shellForm.run.trim();
                if (!name || !run) return;
                updateSteps(insertStep(stepList, stepList.length, { name, run }));
                setShellForm(null);
              }}>
                <input aria-label="Step name" placeholder="name" value={shellForm.name}
                  onChange={event => setShellForm({ ...shellForm, name: event.target.value })} />
                <input aria-label="Shell command" placeholder="shell command" value={shellForm.run}
                  onChange={event => setShellForm({ ...shellForm, run: event.target.value })} />
                <Button type="submit" size="sm" disabled={!shellForm.name.trim() || !shellForm.run.trim()}>Add step</Button>
                <Button type="button" variant="ghost" size="sm" onClick={() => setShellForm(null)}>Cancel</Button>
              </form> : <Button type="button" variant="outline" size="sm" onClick={() => setShellForm({ name: "", run: "" })}>
                <Plus className="size-3.5" aria-hidden="true" />Shell step
              </Button>}

              <label className="pipeline-add-label">Agent step
                <select aria-label="Agent" value="" disabled={!canEdit}
                  onChange={event => {
                    const agentName = event.target.value;
                    if (!agentName || !doc) return;
                    updateSteps(insertStep(stepList, stepList.length, { name: agentName, agent: agentName }));
                  }}>
                  <option value="">add…</option>
                  {agents.map(agent => <option key={agent.name} value={agent.name}>{agent.name}</option>)}
                </select>
              </label>

              <label className="pipeline-add-label">Reuse from
                <select aria-label="Reuse from pipeline" value={reuseSource} disabled={!canEdit}
                  onChange={event => loadReuseDoc(event.target.value)}>
                  <option value="">pick a pipeline…</option>
                  {(pipelines || []).filter(pipeline => pipeline.name !== selected).map(pipeline =>
                    <option key={pipeline.name} value={pipeline.name}>{pipeline.name}</option>)}
                </select>
              </label>
              {reuseDoc && <label className="pipeline-add-label">Step
                <select aria-label="Step to reuse" value={reuseStepIndex} onChange={event => setReuseStepIndex(event.target.value)}>
                  <option value="">pick a step…</option>
                  {reuseDoc.steps.map((step, index) => <option key={index} value={index}>{step.name} ({stepKind(step)})</option>)}
                </select>
              </label>}
              {reuseDoc && reuseStepIndex !== "" && <Button type="button" variant="outline" size="sm" onClick={reuseSelectedStep}>
                <Plus className="size-3.5" aria-hidden="true" />Insert step
              </Button>}
            </div>

            <div className="pipeline-save-row">
              <Button type="button" disabled={busy || !dirty} onClick={save}>{dirty ? "Save" : "Saved"}</Button>
              {dirty && <span className="page-note" role="status">Unsaved changes</span>}
              {selected !== defaultName && <Button type="button" variant="destructive" size="sm" disabled={busy} onClick={deletePipeline}>
                <Trash2 className="size-3.5" aria-hidden="true" />Delete pipeline
              </Button>}
            </div>
          </>}
        </>}
      </section>
    </div>
  </div>;
}