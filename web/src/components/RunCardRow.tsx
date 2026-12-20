import { memo, useEffect, useState } from "react";
import { Check, ChevronRight, ExternalLink, GitFork, X } from "lucide-react";
import { artifactDownloadUrl, authenticatedPreviewUrl, type ForgeChange, type RunStep } from "../api";
import { ChevronPulse, shortModelName } from "../ui";
import { runCardDiff, runCardEnded, runCardEndLine, runCardNow, type RunCard } from "../runCards";

type Accent = "oculus" | "emerald" | "crimson" | "amber" | "muted";

function runCardAccent(state: string): Accent {
  switch ((state || "").trim().toLowerCase()) {
    case "started":
    case "started_turn":
    case "running":
    case "active":
      return "oculus";
    case "ready":
    case "delivered":
    case "landed":
      return "emerald";
    case "failed":
      return "crimson";
    case "gate":
    case "conflict":
    case "frozen":
      return "amber";
    case "undone":
    case "reverted":
      return "muted";
    default:
      return "oculus";
  }
}

const BADGE_CLASS: Record<Accent, string> = {
  oculus: "bg-[var(--oculus-dim)] text-[var(--oculus)]",
  emerald: "bg-emerald-500/12 text-emerald-700 dark:text-emerald-400",
  crimson: "bg-[var(--crimson)]/12 text-[var(--crimson)]",
  amber: "bg-[var(--amber)]/12 text-[var(--amber)]",
  muted: "bg-[var(--stone-2)] text-[var(--ink-secondary)]",
};

function clock(seconds: number): string {
  return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, "0")}`;
}

function withHash(displayId?: string): string {
  const value = (displayId || "").trim();
  if (!value) return "";
  return value.startsWith("#") ? value : `#${value}`;
}

export const RunCardRow = memo(function RunCardRow({ card, change, step, showPreview, onOpen }: {
  card: RunCard; change?: ForgeChange; step?: RunStep; showPreview: boolean; onOpen: (id: string) => void;
}) {
  const ended = runCardEnded(card.state);
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (ended) return;
    const id = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(id);
  }, [ended]);

  const startedMs = Date.parse(card.startedAt);
  const elapsed = Number.isFinite(startedMs) ? Math.max(0, Math.floor((now - startedMs) / 1000)) : 0;
  const title = change?.title || (!ended && card.text) || `Work in ${card.spaceId || "this Space"}`;
  const displayId = card.displayId || change?.display_id || "";
  const line = ended ? runCardEndLine({ ...card, displayId }) : runCardNow(change, step);
  const accent = runCardAccent(change?.status || card.state);
  const diff = ended ? runCardDiff(card.diffStat) : "";
  const model = shortModelName(card.model || change?.model);
  const forks = card.forks.length;

  const previewHref = ended && change?.preview_url ? authenticatedPreviewUrl(change.preview_url, change.id) : "";
  const shotURL = ended && showPreview && change?.screenshot_artifact_id ? artifactDownloadUrl(change.screenshot_artifact_id, true) : "";

  return (
    <article className="rounded-2xl border border-[var(--hairline)] bg-[var(--stone-1)] overflow-hidden" data-run-card={card.runId}>
      <button
        type="button"
        onClick={() => onOpen(card.runId)}
        className="cr-press flex min-h-16 w-full items-start gap-3 px-3.5 py-3 text-left cursor-pointer hover:bg-[var(--stone-2)]/70 focus:bg-[var(--stone-2)]/70 focus:outline-none focus-visible:ring-2 focus-visible:ring-[var(--oculus)]/40"
      >
        <span className={`mt-0.5 grid h-7 w-7 shrink-0 place-items-center rounded-full ${BADGE_CLASS[accent]}`} aria-hidden="true">
          {change?.status === "failed" || card.state === "failed"
            ? <X size={14} />
            : ended
              ? <Check size={14} />
              : <ChevronPulse tone="oculus" />}
        </span>

        <span className="min-w-0 flex-1 space-y-1">
          <span className="block text-[14px] font-medium leading-snug text-[var(--ink-primary)] line-clamp-2">{title}</span>
          <span className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-[var(--ink-secondary)]">
            {displayId && <span className="rounded-md bg-[var(--stone-2)] px-1.5 py-0.5 font-mono text-[11px] font-medium text-[var(--ink-secondary)]">{withHash(displayId)}</span>}
            {ended ? (
              diff && (
                <span className="font-mono text-[11px] tabular-nums" data-run-card-diff>
                  <span className="text-emerald-700 dark:text-emerald-400">{diff.split(" ")[0]}</span>{" "}
                  <span className="text-[var(--crimson)]">{diff.split(" ")[1]}</span>
                </span>
              )
            ) : (
              <span className="font-mono text-[11px] tabular-nums text-[var(--oculus)]" data-run-card-timer>{clock(elapsed)}</span>
            )}
            <span className="min-w-0 truncate">{line}</span>
            {model && <span className="hidden sm:inline truncate font-mono text-[11px] text-[var(--ink-muted)]">{model}</span>}
            {forks > 0 && (
              <span className="inline-flex items-center gap-0.5 rounded-full border border-[var(--hairline)] px-1.5 py-0.5 font-mono text-[11px]" title={`${forks} helper ${forks === 1 ? "agent" : "agents"}`}>
                <GitFork size={10} aria-hidden="true" />{forks}
              </span>
            )}
          </span>
        </span>

        <ChevronRight className="mt-1.5 shrink-0 text-[var(--ink-muted)]" size={16} aria-hidden="true" />
      </button>

      {shotURL && (
        <a href={previewHref || shotURL} target="_blank" rel="noreferrer" className="block border-t border-[var(--hairline)] bg-[var(--stone-0)]">
          <img src={shotURL} alt={`Preview for ${title}`} loading="lazy" className="w-full max-h-44 object-cover object-top" />
        </a>
      )}

      {!shotURL && previewHref && (
        <a
          href={previewHref}
          target="_blank"
          rel="noreferrer"
          className="cr-press flex min-h-10 items-center justify-between gap-2 border-t border-[var(--hairline)] bg-[var(--stone-0)]/60 px-3.5 text-xs font-medium text-[var(--oculus)] hover:bg-[var(--oculus-dim)]"
        >
          <span>Open preview</span>
          <ExternalLink size={13} aria-hidden="true" />
        </a>
      )}
    </article>
  );
});
