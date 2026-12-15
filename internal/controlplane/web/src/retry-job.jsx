import React, { useEffect, useState } from "react";
import { RotateCw } from "lucide-react";
import { Button } from "@/components/ui/button";
import { api } from "./api.js";
import { failureReason } from "./jobs.js";
import { retryHref, unfixableFailure } from "./retry.js";
import { settingsCacheGeneration } from "./settings.js";

// Failure reasons only change when the job does, so each is fetched once per
// job update and shared by every card that asks. Clearing the session cache
// on sign-out advances settingsCacheGeneration() and drops cached entries.
const reasons = new Map();
let reasonsGeneration = -1;

export function forgetFailureReasons() {
  reasons.clear();
}

function loadReason(ticket) {
  const generation = settingsCacheGeneration();
  if (generation !== reasonsGeneration) {
    reasons.clear();
    reasonsGeneration = generation;
  }
  const key = `${ticket.id}:${ticket.updated_at}`;
  if (!reasons.has(key)) {
    const request = api(`/api/v1/tickets/${encodeURIComponent(ticket.id)}`)
      .then(detail => failureReason(detail?.entries || []))
      .catch(() => {
        if (reasonsGeneration === generation) reasons.delete(key);
        return "";
      });
    reasons.set(key, request);
  }
  return reasons.get(key);
}

// useFailureReason is why a failed job stopped, or "" until it is known.
export function useFailureReason(ticket, enabled) {
  const [found, setFound] = useState({ key: "", reason: "" });
  const key = `${ticket.id}:${ticket.updated_at}`;
  useEffect(() => {
    if (!enabled) return undefined;
    let current = true;
    loadReason(ticket).then(reason => { if (current) setFound({ key, reason }); });
    return () => { current = false; };
  }, [enabled, key]);
  return found.key === key ? found.reason : "";
}

// RetryAsNewJob opens the New job form filled in from a failed job, so its
// pipeline, harness, model and prompt can change. It is disabled, with the
// reason, when a new job would fail the same way.
export function RetryAsNewJob({ ticketID, reason = "", size = "sm", variant = "outline" }) {
  const blocked = unfixableFailure(reason);
  if (blocked) {
    return <span className="retry-as-new" title={blocked}>
      <Button variant={variant} size={size} disabled aria-disabled="true" aria-label={`Retry as new job unavailable. ${blocked}`} title={blocked}>
        <RotateCw className="size-3.5" aria-hidden="true" />
        Retry as new job
      </Button>
    </span>;
  }
  return <Button asChild variant={variant} size={size}>
    <a className="retry-as-new" href={retryHref(ticketID)} title="Open the New job form filled in from this job">
      <RotateCw className="size-3.5" aria-hidden="true" />
      Retry as new job
    </a>
  </Button>;
}

// RetryAction is the card's button: it learns the failure reason itself.
export function RetryAction({ ticket }) {
  const reason = useFailureReason(ticket, true);
  return <RetryAsNewJob ticketID={ticket.id} reason={reason} />;
}
