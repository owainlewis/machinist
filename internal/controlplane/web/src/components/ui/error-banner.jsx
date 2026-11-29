import React from "react";
import { CircleAlert, LoaderCircle, RotateCw } from "lucide-react";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

// ErrorBanner displays a page- or section-level error in a framed danger
// banner matching .page-warning, with an optional Retry button for failed loads.
export function ErrorBanner({ message, onRetry, retrying = false, className, children }) {
  const body = message ?? children;
  if (!body) return null;
  return <div className={cn("page-error", className)} role="alert">
    <div className="page-error-body">
      <CircleAlert className="size-4" aria-hidden="true" />
      <p>{body}</p>
    </div>
    {onRetry && <Button
      type="button"
      variant="outline"
      size="sm"
      className="page-error-retry"
      onClick={onRetry}
      disabled={retrying}
      aria-busy={retrying || undefined}
    >
      {retrying
        ? <LoaderCircle className="size-3.5 state-working" aria-hidden="true" />
        : <RotateCw className="size-3.5" aria-hidden="true" />}
      {retrying ? "Retrying" : "Retry"}
    </Button>}
  </div>;
}
