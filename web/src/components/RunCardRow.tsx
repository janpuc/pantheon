import { memo, useEffect, useState } from "react";
import { Check, ChevronRight, GitFork, X } from "lucide-react";
import type { ForgeChange, RunStep } from "../api";
import { ChevronPulse, shortModelName } from "../ui";
import { runCardDiff, runCardEnded, runCardEndLine, runCardNow, type RunCard } from "../runCards";
import { LivingPreviewCard } from "./LivingPreviewCard";

// runCardAccent gives each run state one semantic left accent bar.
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

const ACCENT_CLASS: Record<Accent, string> = {
  oculus: "border-l-[var(--oculus)]",
  emerald: "border-l-emerald-500",
  crimson: "border-l-[var(--crimson)]",
  amber: "border-l-[var(--amber)]",
  muted: "border-l-[var(--hairline-strong)]",
};

const ACCENT_TEXT: Record<Accent, string> = {
  oculus: "text-[var(--oculus)]",
  emerald: "text-emerald-800 dark:text-emerald-400",
  crimson: "text-[var(--crimson)]",
  amber: "text-[var(--amber)]",
  muted: "text-[var(--ink-secondary)]",
};

function clock(seconds: number): string {
  return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, "0")}`;
}

// withHash renders a Forge display id as #32 and leaves an empty id empty.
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
  const preview = ended && change && (change.preview_url || change.screenshot_artifact_id) ? change : undefined;
  return <article className={`min-h-[58px] rounded-lg border border-[var(--hairline)] border-l-2 bg-[var(--stone-1)] overflow-hidden ${ACCENT_CLASS[accent]}`} data-run-card={card.runId}>
    <button type="button" onClick={() => onOpen(card.runId)}
      className="flex min-h-[58px] w-full items-center gap-2 px-3 py-2 text-left cursor-pointer focus:bg-[var(--stone-2)] hover:bg-[var(--stone-2)] focus:outline-none focus-visible:ring-2 focus-visible:ring-[var(--oculus)]/40">
      <span className="shrink-0" aria-hidden="true">
        {change?.status === "failed" || card.state === "failed"
          ? <X size={16} className="text-[var(--crimson)]" />
          : ended
            ? <Check size={16} className={ACCENT_TEXT[accent]} />
            : <ChevronPulse tone="oculus" />}
      </span>
      <span className="min-w-0 flex-1">
        <span className="flex min-w-0 items-center gap-2">
          <span className="min-w-0 flex-1 truncate text-sm font-medium" title={title}>{title}</span>
          {displayId && <span className="shrink-0 rounded bg-[var(--stone-2)] px-1.5 py-0.5 font-mono text-[11px] text-[var(--ink-secondary)]">{withHash(displayId)}</span>}
          {ended
            ? diff && <span className="shrink-0 font-mono text-[11px] tabular-nums" data-run-card-diff>
              <span className="text-emerald-800 dark:text-emerald-400">{diff.split(" ")[0]}</span>{" "}
              <span className="text-[var(--crimson)]">{diff.split(" ")[1]}</span>
            </span>
            : <span className="shrink-0 font-mono text-[11px] tabular-nums text-[var(--ink-secondary)]" data-run-card-timer>{clock(elapsed)}</span>}
        </span>
        <span className="mt-0.5 flex min-w-0 items-center gap-1.5 text-xs text-[var(--ink-secondary)]">
          <span className="min-w-0 flex-1 truncate">{line}</span>
          {model && <span className="hidden shrink-0 truncate font-mono text-[11px] opacity-80 sm:inline">{model}</span>}
          {forks > 0 && <span className="shrink-0 inline-flex items-center gap-0.5 rounded-full border border-[var(--hairline)] px-1.5 py-0.5 font-mono text-[11px]" title={`${forks} helper ${forks === 1 ? "agent" : "agents"}`}>
            <GitFork size={10} aria-hidden="true" />{forks}
          </span>}
        </span>
      </span>
      <ChevronRight className="shrink-0 text-[var(--ink-secondary)]" size={15} aria-hidden="true" />
    </button>
    {preview && <LivingPreviewCard title={title} url={preview.preview_url} agentID={preview.id} artifactID={showPreview ? preview.screenshot_artifact_id : undefined} status={preview.status} compact />}
  </article>;
});
