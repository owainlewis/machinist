import React, { useEffect, useState } from "react";
import { ArrowLeft, Pause, Play, Plus, Trash2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { api, SignedOutError } from "./api.js";
import { AutomationEditorDialog, RunAutomationDialog } from "./automations-view.jsx";
import { onlineHarnessSet } from "./automations.js";
import { jobHref } from "./routes.js";
import { jobState, runningTickets, ticketsPath } from "./jobs.js";
import { State, relativeTime } from "./display.jsx";

const endpoint = "/api/v1/workstreams";

function useLibrary(onSignedOut, version = null) {
  const [library, setLibrary] = useState({});
  useEffect(() => {
    const controller = new AbortController();
    api("/api/v1/automations", { signal: controller.signal }).then(result => {
      if (!controller.signal.aborted) setLibrary({ items: result.automations || [] });
    }).catch(error => {
      if (controller.signal.aborted) return;
      if (error instanceof SignedOutError) onSignedOut();
      else setLibrary({ error: error.message });
    });
    return () => controller.abort();
  }, [onSignedOut, version]);
  return library;
}

export function StreamEditor({ stream, onClose, onSignedOut }) {
  const [title, setTitle] = useState(stream.title || "");
  const [objective, setObjective] = useState(stream.objective || "");
  const [selected, setSelected] = useState(stream.automations || []);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const library = useLibrary(onSignedOut);
  const choices = library.items?.filter(a => a.editable && (!a.workstream_id || a.workstream_id === stream.name));
  // A file with the same name can hide a previously linked saved automation.
  // Keep its membership visible so an admin can still remove the link.
  const unavailable = library.items ? (stream.automations || []).filter(name => !choices.some(a => a.name === name)) : [];
  const detached = stream.automations?.filter(name => !selected.includes(name)) || [];

  async function submit(event) {
    event.preventDefault();
    if (saving || !library.items) return;
    setSaving(true);
    setError("");
    try {
      const result = await api(stream.name ? endpoint + "/" + stream.name : endpoint, {
        method: stream.name ? "PUT" : "POST",
        body: { title: title.trim(), objective: objective.trim(), automations: selected, sequence: stream.sequence },
      });
      if (result?.name) window.location.hash = "#/workstreams/" + result.name;
      onClose();
    } catch (err) {
      if (err instanceof SignedOutError) onSignedOut();
      else setError(err.message);
      setSaving(false);
    }
  }

  return <div className="page streams">
    <form className="stream-editor" onSubmit={submit}>
      <h1>{stream.name ? "Edit workstream" : "New workstream"}</h1>
      <label>Name<input autoFocus required maxLength={120} placeholder="Project Maintainer" value={title} onChange={e => setTitle(e.target.value)} /></label>
      <label>Goal<textarea required rows={3} maxLength={4096} placeholder="Keep issues triaged and pull requests moving." value={objective} onChange={e => setObjective(e.target.value)} /></label>
      <fieldset>
        <legend>Link automations <span>Optional</span></legend>
        <p className="page-note">Each automation keeps its own instructions and schedule. You can create more inside the workstream.</p>
        {library.error && <p role="alert">{library.error}</p>}
        {choices?.length > 0 && <div className="stream-choices">{choices.map(a => <label key={a.name}>
          <input type="checkbox" checked={selected.includes(a.name)} onChange={e => setSelected(e.target.checked ? [...selected, a.name] : selected.filter(name => name !== a.name))} />
          <span>{a.name}<small>{a.repo}</small></span><small>{a.schedule || "Manual"}</small>
        </label>)}</div>}
        {unavailable.map(name => <label className="unavailable-member" key={name}>
          <input type="checkbox" checked={selected.includes(name)} onChange={e => setSelected(e.target.checked ? [...selected, name] : selected.filter(item => item !== name))} />
          {name} · Unavailable. Uncheck to unlink.
        </label>)}
        {choices?.length === 0 && !unavailable.length && <p className="page-note">No unlinked automations saved in the app.</p>}
      </fieldset>
      {detached.length > 0 && <p className="stream-warning" role="status">Saving will switch these unlinked automations to manual only: {detached.join(", ")}.</p>}
      {(!stream.name || stream.paused) && <p className="page-note">Linked automations stay paused until you resume the workstream.</p>}
      {error && <p role="alert">{error}</p>}
      <div className="page-actions">
        <Button type="submit" disabled={!title.trim() || !objective.trim() || !library.items || saving || unavailable.some(name => selected.includes(name))}>{saving ? "Saving…" : stream.name ? "Save changes" : "Create workstream"}</Button>
        <Button type="button" variant="ghost" disabled={saving} onClick={onClose}>Cancel</Button>
      </div>
    </form>
  </div>;
}

export function ManagedDetail({ stream, admin, role, edit, busy, act, refresh, runners, health, onSignedOut }) {
  const [remove, setRemove] = useState(null);
  const [dialog, setDialog] = useState(null);
  const [history, setHistory] = useState({});
  const library = useLibrary(onSignedOut, stream);
  const running = runningTickets(runners);
  const online = onlineHarnessSet(runners);
  useEffect(() => {
    const controller = new AbortController();
    api(ticketsPath({ view: "list", workstream: stream.name, pageSize: 8 }), { signal: controller.signal }).then(result => {
      if (!controller.signal.aborted) setHistory({ jobs: result.tickets || [] });
    }).catch(err => {
      if (controller.signal.aborted) return;
      if (err instanceof SignedOutError) onSignedOut();
      else setHistory({ error: err.message });
    });
    return () => controller.abort();
  }, [onSignedOut, stream]);

  return <>
    <a className="stream-back" href="#/workstreams"><ArrowLeft size={14} /> Workstreams</a>
    <header className="page-head">
      <div className="page-head-title"><h1>{stream.title}</h1>{health}</div>
      {admin && <div className="page-actions">
        <Button variant="outline" disabled={busy} onClick={edit}>Edit workstream</Button>
        <Button variant={stream.paused ? "default" : "outline"} disabled={busy || !stream.automations.length && stream.paused} onClick={() => act(stream.paused ? "resume" : "pause")}>
          {stream.paused ? <><Play size={14} />Resume</> : <><Pause size={14} />Pause</>}
        </Button>
      </div>}
    </header>
    <p className="managed-goal">{stream.objective}</p>
    <section className="managed-list">
      <div className="stream-heading">
        <h2>Automations <span>{stream.automations.length}</span></h2>
        {admin && <Button variant="outline" size="sm" disabled={busy} onClick={() => setDialog({ type: "new", stream })}><Plus size={14} />New automation</Button>}
      </div>
      {stream.paused && stream.automations.length > 0 && <p className="page-note">New runs are paused. Jobs already on the board can finish.</p>}
      {!stream.automations.length && <p className="page-note">{admin ? "Create an automation or use Edit workstream to link one you already have." : "No automations linked."}</p>}
      {library.error && <p role="alert">{library.error}</p>}
      {stream.automations.map(name => {
        const a = library.items?.find(item => item.name === name && item.workstream_id === stream.name);
        return <div key={name} className="managed-row">
          <div><strong>{name}</strong>{a && <small>{a.repo} · {a.schedule ? a.schedule + " " + a.timezone : "Manual"}</small>}</div>
          {a && role !== "viewer" && <div className="page-actions">
            <Button variant="ghost" size="sm" onClick={() => setDialog({ type: "edit", automation: a })}>Edit</Button>
            <Button variant="outline" size="sm" disabled={busy || stream.paused} onClick={() => setDialog({ type: "run", automation: a })}>Run</Button>
          </div>}
          {library.items && !a && <span className="page-note">Unavailable</span>}
        </div>;
      })}
    </section>
    <section className="managed-list">
      <div className="stream-heading"><h2>Recent jobs</h2><a className="link-button" href={"#/jobs?workstream=" + stream.name}>Open board</a></div>
      {stream.jobs > 0 && <p className="page-note">{stream.jobs} total · {stream.succeeded} succeeded · {stream.failed} failed</p>}
      {history.error && <p role="alert">{history.error}</p>}
      {history.jobs?.length === 0 && <p className="page-note">Jobs will appear here when an automation runs.</p>}
      {history.jobs?.map(t => <a className="managed-row" key={t.id} href={jobHref(t.id)}>
        <div><strong>{t.title || t.id}</strong><small>{t.repo} · {relativeTime(t.created_at)}</small></div>
        <State value={jobState(t, running.has(t.id))} />
      </a>)}
    </section>
    {admin && (remove ? <section className="stream-delete">
      <strong>Delete {remove.title}?</strong>
      <p>This removes the workstream and switches its automations to manual only. Existing jobs and their history stay on the board.</p>
      <div className="page-actions">
        <Button variant="destructive" disabled={busy} onClick={() => { setRemove(null); act("delete", remove); }}>Confirm deletion</Button>
        <Button variant="ghost" disabled={busy} onClick={() => setRemove(null)}>Cancel</Button>
      </div>
    </section> : <button type="button" className="stream-back" disabled={busy} onClick={() => setRemove(stream)}><Trash2 size={14} />Delete workstream</button>)}
    {dialog && dialog.type !== "run" && <AutomationEditorDialog automation={dialog.automation} workstream={dialog.stream} onlineHarnesses={online} onSaved={refresh} onClose={() => setDialog(null)} onSignedOut={onSignedOut} />}
    {dialog?.type === "run" && <RunAutomationDialog automation={dialog.automation} running={running} onlineHarnesses={online} onSignedOut={onSignedOut} onClose={() => { setDialog(null); refresh(); }} />}
  </>;
}
