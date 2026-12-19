import { memo, useEffect, useState } from "react";
import { Check, ChevronRight, X } from "lucide-react";
import type { ForgeChange, RunStep } from "../api";
import { ChevronPulse } from "../ui";
import { runCardEnded, runCardEndLine, runCardNow, type RunCard } from "../runCards";
import { LivingPreviewCard } from "./LivingPreviewCard";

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
  const elapsed = Math.max(0, Math.floor((now - Date.parse(card.startedAt)) / 1000));
  const title = change?.title || (!ended && card.text) || `Work in ${card.spaceId || "this Space"}`;
  const displayId = card.displayId || change?.display_id || "";
  const line = ended ? runCardEndLine({ ...card, displayId }) : runCardNow(change, step);
  return <article className="border border-[var(--hairline)] border-l-2 border-l-[var(--oculus)] bg-[var(--stone-1)]" data-run-card={card.runId}>
    <button type="button" onClick={() => onOpen(card.runId)} className="w-full px-3 py-2 flex items-center gap-2 text-left cursor-pointer focus:bg-[var(--stone-2)] hover:bg-[var(--stone-2)]">
      <span className="shrink-0">{card.state === "failed" ? <X size={15} className="text-[var(--crimson)]" /> : ended ? <Check size={15} /> : <ChevronPulse tone="oculus" />}</span>
      <span className="flex-1 min-w-0">
        <span className="block truncate text-sm font-medium">{title}</span>
        <span className="block truncate text-xs text-[var(--ink-secondary)]">{line}</span>
      </span>
      <span className="shrink-0 text-xs text-[var(--ink-secondary)]">{ended ? displayId : [displayId, `${Math.floor(elapsed / 60)}:${String(elapsed % 60).padStart(2, "0")}`].filter(Boolean).join(" · ")}</span>
      <ChevronRight className="shrink-0" size={15} />
    </button>
    {ended && change && <LivingPreviewCard title={title} url={change.preview_url} agentID={change.id} artifactID={showPreview ? change.screenshot_artifact_id : undefined} status={change.status} compact />}
  </article>;
});
