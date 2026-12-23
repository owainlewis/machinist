import React, { useEffect, useRef, useState } from "react";
import { Search, X } from "lucide-react";
import { api, SignedOutError } from "./api.js";
import { hasOpenDialog } from "./shortcuts.js";
import { jobHref } from "./routes.js";

export function JobSearch({ onSignedOut }) {
  const dialog = useRef(null);
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [results, setResults] = useState(null);
  const [error, setError] = useState("");

  useEffect(() => {
    function shortcut(event) {
      if (event.defaultPrevented || event.shiftKey || event.isComposing || event.repeat) return;
      if (!(event.metaKey || event.ctrlKey) || event.key.toLowerCase() !== "k" || event.altKey) return;
      if (!dialog.current.open && hasOpenDialog()) return;
      event.preventDefault();
      dialog.current.open ? dialog.current.close() : dialog.current.showModal();
      setOpen(dialog.current.open);
    }
    window.addEventListener("keydown", shortcut);
    return () => window.removeEventListener("keydown", shortcut);
  }, []);

  useEffect(() => {
    if (!open) return;
    const controller = new AbortController();
    const { signal } = controller;
    const timer = setTimeout(async () => {
      const params = new URLSearchParams({ q: query.trim(), limit: "12", sort: "updated" });
      try {
        const data = await api("/api/v1/tickets?" + params, { signal });
        if (!signal.aborted) setResults(data.tickets || []);
      } catch (err) {
        if (signal.aborted) return;
        if (err instanceof SignedOutError) onSignedOut();
        else setError(err.message);
      }
    }, 180);
    return () => { clearTimeout(timer); controller.abort(); };
  }, [open, query, onSignedOut]);

  function change(value) {
    setQuery(value);
    setResults(null);
    setError("");
  }

  return <>
    <button type="button" className="nav-item job-search" aria-label="Search jobs" aria-keyshortcuts="Meta+k Control+k" onClick={() => {
      dialog.current.showModal();
      setOpen(true);
    }}>
      <Search aria-hidden="true" /><span>Search jobs</span><kbd>{/Mac|iPhone|iPad/.test(window.navigator.platform) ? "⌘K" : "Ctrl K"}</kbd>
    </button>
    <dialog className="job-finder" ref={dialog} aria-label="Search jobs" onClose={() => { setOpen(false); change(""); }}>
      <div className="finder-input">
        <Search size={16} aria-hidden="true" />
        <input type="search" aria-label="Title, repository or job ID" placeholder="Title, repository or job ID" value={query} maxLength={128}
          onChange={event => change(event.target.value)}
          onKeyDown={event => {
            if (event.key === "Enter" && !event.nativeEvent.isComposing) dialog.current.querySelector("a")?.click();
            if (event.key === "ArrowDown") { event.preventDefault(); dialog.current.querySelector("a")?.focus(); }
          }} />
        <button type="button" aria-label="Close search" onClick={() => dialog.current.close()}><X size={16} /></button>
      </div>
      <p role="status">{error || (!results ? "Searching…" : !results.length ? "No matching jobs" : query.trim() ? "Matching jobs" : "Recently updated")}</p>
      {results?.map(job => <a key={job.id} href={jobHref(job.id)} onClick={() => dialog.current.close()}
        onKeyDown={event => {
          const item = event.currentTarget;
          if (event.key === "ArrowDown" || event.key === "ArrowUp") {
            event.preventDefault();
            if (event.key === "ArrowDown") item.nextElementSibling?.focus();
            else if (item.previousElementSibling?.matches("a")) item.previousElementSibling.focus();
            else dialog.current.querySelector("input").focus();
          }
        }}>
        <span>{job.title || job.id}</span><small>{job.repo} · {job.id}</small>
      </a>)}
    </dialog>
  </>;
}
