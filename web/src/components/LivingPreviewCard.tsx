import { ExternalLink } from "lucide-react";
import { artifactDownloadUrl, authenticatedPreviewUrl, previewDisplayUrl } from "../api";

export interface LivingPreviewCardProps {
  title: string;
  url?: string;
  agentID?: string;
  artifactID?: string;
  status?: string;
  model?: string;
  compact?: boolean;
}

function previewStatusTone(status: string): string {
  const value = status.trim().toLowerCase();
  if (value === "expired" || value === "deleted" || value === "abandoned") return "text-[var(--amber)]";
  if (value === "failed" || value === "error") return "text-[var(--crimson)]";
  return "text-emerald-600 dark:text-emerald-400";
}

export function LivingPreviewCard({ title, url, agentID, artifactID, status, model, compact = false }: LivingPreviewCardProps) {
  const href = authenticatedPreviewUrl(url, agentID || title);
  const shotURL = artifactID ? artifactDownloadUrl(artifactID, true) : "";
  if (!href && !shotURL) return null;
  const statusLabel = (status || "ready").trim().toLowerCase() || "ready";
  const displayURL = previewDisplayUrl(href);
  return (
    <div className="border border-[var(--hairline)] bg-[var(--stone-1)] overflow-hidden min-w-0" data-living-preview>
      <div className="flex items-center justify-between gap-2 px-3 py-2 text-[11px] min-w-0">
        <div className="flex items-center gap-2 min-w-0">
          <span className="shrink-0 font-mono uppercase tracking-wider text-[10px] text-[var(--oculus)]">Preview</span>
          <span className="font-medium truncate">{title}</span>
          {model && <span className="hidden sm:inline font-mono text-[10px] text-[var(--ink-secondary)] truncate">{model}</span>}
        </div>
        <div className="flex items-center gap-2 shrink-0">
          <span className={`font-mono text-[10px] ${previewStatusTone(statusLabel)}`}>{statusLabel}</span>
          {href && (
            <a
              href={href}
              target="_blank"
              rel="noreferrer"
              className="cr-press min-h-[40px] inline-flex items-center gap-1 px-2.5 border border-[var(--oculus)]/35 text-[var(--oculus)] hover:bg-[var(--oculus-dim)]"
              title={displayURL || "Open living preview"}
            >
              <ExternalLink className="w-3.5 h-3.5" />
              <span>Open</span>
            </a>
          )}
        </div>
      </div>
      {shotURL && (
        <a href={href || shotURL} target="_blank" rel="noreferrer" className="block border-t border-[var(--hairline)] bg-[var(--stone-0)]" title={displayURL || "Open living preview"}>
          <img
            src={shotURL}
            alt={`Preview screenshot for ${title}`}
            loading="lazy"
            className={compact ? "w-full max-h-40 object-cover object-top bg-[var(--stone-0)]" : "w-full max-h-72 object-contain bg-[var(--stone-0)]"}
          />
        </a>
      )}
      {!shotURL && href && (
        <a href={href} target="_blank" rel="noreferrer" className="block border-t border-[var(--hairline)] px-3 py-2 text-xs font-mono text-[var(--oculus)] hover:underline truncate">
          {displayURL || "Open preview"}
        </a>
      )}
    </div>
  );
}
