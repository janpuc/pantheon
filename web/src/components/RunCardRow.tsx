import { memo, useEffect, useState } from "react";
import { Check, ChevronDown, ChevronRight, CornerDownRight, RotateCcw, Undo2, X } from "lucide-react";
import { apiFetch, formatApiError, getForgeChange, getRunSteps, type ForgeChange, type RunStep } from "../api";
import { ChevronPulse, shortModelName } from "../ui";
import { deliveryEventWords, runCardEnded, runCardEndLine, runCardNow, type RunCard } from "../runCards";
import { DiffLines } from "./DiffLines";
import { LivingPreviewCard } from "./LivingPreviewCard";

interface DeliveryEvent { change_id: string; kind: string; detail?: string; created_at: string }

function useTicker(active: boolean): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!active) return;
    const id = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(id);
  }, [active]);
  return now;
}

function formatTimer(ms: number): string {
  const secs = Math.max(0, Math.floor(ms / 1000));
  return `${Math.floor(secs / 60)}:${String(secs % 60).padStart(2, "0")}`;
}

const DIFF_LINE_LIMIT = 400;

export interface RunCardRowProps {
  card: RunCard;
  change?: ForgeChange;
  step?: RunStep;
  mountedProject: string;
  onUndo: (change: string, label: string) => Promise<void>;
  onOpenHistory: (changeId?: string) => void;
}

// RunCardRow is a run started from the conversation, in place in the Stream. It is folded
// by default and shows the title, what happens now or how it ended, and the agents that
// joined. A click unfolds the checks, the diff and the steps.
export const RunCardRow = memo(function RunCardRow({ card, change, step, mountedProject, onUndo, onOpenHistory }: RunCardRowProps) {
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [detail, setDetail] = useState<ForgeChange | null>(null);
  const [ci, setCi] = useState<DeliveryEvent[] | null>(null);
  const [steps, setSteps] = useState<RunStep[] | null>(null);
  const [loadErr, setLoadErr] = useState("");
  const ended = runCardEnded(card.state);
  const now = useTicker(!ended);
  const changeId = card.changeId || change?.id;
  const displayId = card.displayId || change?.display_id || "";

  useEffect(() => {
    if (!open) return;
    let cancelled = false;
    setLoadErr("");
    const loads: Promise<unknown>[] = [
      getRunSteps(card.runId).then((r) => { if (!cancelled) setSteps(r.steps); }),
    ];
    if (changeId) {
      loads.push(getForgeChange(changeId).then((c) => { if (!cancelled) setDetail(c); }));
      loads.push(apiFetch<{ events: DeliveryEvent[] }>(`/api/v1/forge/changes/${encodeURIComponent(changeId)}/delivery-events`).then((r) => { if (!cancelled) setCi(r.events || []); }));
    }
    Promise.all(loads).catch((err) => { if (!cancelled) setLoadErr(formatApiError(err, "Could not load the details").message); });
    return () => { cancelled = true; };
  }, [open, changeId, card.runId, card.state, change?.status]);

  const title = change?.title || `Work in ${card.spaceId || "this Space"}`;
  const label = card.spaceId && card.spaceId !== mountedProject ? `${card.spaceId} ${displayId}`.trim() : displayId;
  const canUndo = card.state === "delivered" && Boolean(changeId) && (!change || change.status === "landed");
  const preview = detail || change;
  const previewURL = preview?.preview_url;
  const screenshotID = preview?.screenshot_artifact_id;
  const status = ended ? runCardEndLine({ ...card, displayId }) : `${runCardNow(change, step)}   ${formatTimer(now - new Date(card.startedAt).getTime())}`;
  const tone = card.state === "failed" ? "text-[var(--crimson)]" : card.state === "delivered" || card.state === "ready" ? "text-emerald-600 dark:text-emerald-400" : ended ? "text-[var(--ink-secondary)]" : "text-[var(--ink-primary)]";

  const act = async (fn: typeof onUndo) => {
    if (!changeId || busy) return;
    setBusy(true);
    try { await fn(changeId, displayId || "the change"); } finally { setBusy(false); }
  };

  const glyph = card.state === "delivered" ? <Check className="w-4 h-4 text-emerald-500" />
    : card.state === "ready" ? <Check className="w-4 h-4 text-[var(--ink-secondary)]" />
    : card.state === "failed" ? <X className="w-4 h-4 text-[var(--crimson)]" />
    : ended ? <RotateCcw className="w-4 h-4 text-[var(--ink-secondary)]" />
    : <ChevronPulse tone="oculus" className="text-sm" />;

  const diffText = detail?.diff_text || "";
  const diffLines = diffText.split("\n");
  const checks = [
    ...(ci || []).map((e) => deliveryEventWords(e.kind, e.detail)),
  ];

  return (
    <div className="border border-[var(--hairline)] border-l-2 border-l-[var(--oculus)] bg-white dark:bg-[#111319]/60" data-run-card={card.runId}>
      <button type="button" onClick={() => setOpen((o) => !o)} aria-expanded={open} className="w-full text-left px-4 py-3 flex items-start gap-3 cursor-pointer hover:bg-[var(--stone-2)]/40">
        <span className="mt-0.5 shrink-0 w-4 inline-flex justify-center">{glyph}</span>
        <span className="flex-1 min-w-0">
          <span className="flex items-baseline justify-between gap-3">
            <span className="text-sm font-medium truncate">{title}</span>
            <span className="shrink-0 flex items-center gap-1 text-xs tabular-nums text-[var(--ink-muted)]">{label}{open ? <ChevronDown className="w-3.5 h-3.5" /> : <ChevronRight className="w-3.5 h-3.5" />}</span>
          </span>
          <span className={`block text-sm mt-0.5 ${tone}`}>{status}</span>
        </span>
      </button>

      {(previewURL || screenshotID) && (
        <div className="px-4 pb-3 pl-11">
          <LivingPreviewCard
            title={title}
            url={previewURL}
            agentID={preview?.id || changeId || card.runId}
            artifactID={screenshotID}
            status={preview?.status || card.state}
            model={card.model}
            compact
          />
        </div>
      )}

      {(card.forks.length > 0 || canUndo) && (
        <div className="px-4 pb-3 pl-11 space-y-1">
          {card.forks.map((f) => {
            const state = f.state || (ended ? (card.state === "delivered" || card.state === "ready" ? "done" : "stopped") : "");
            return (
              <div key={f.id} className="flex items-center gap-2 text-xs">
                <CornerDownRight className="w-3 h-3 shrink-0 text-[var(--ink-muted)]" />
                {f.model && <span className="font-mono text-[var(--ink-secondary)] shrink-0">{shortModelName(f.model)}</span>}
                <span className="flex-1 min-w-0 truncate">{(f.text || "Another agent joined.").replace(/\.$/, "")}</span>
                <span className={`shrink-0 tabular-nums ${state === "failed" ? "text-[var(--crimson)]" : state === "" ? "text-[var(--oculus)]" : state === "stopped" ? "text-[var(--ink-muted)]" : "text-emerald-600 dark:text-emerald-400"}`}>
                  {state === "" ? "working" : state === "failed" ? "failed" : state === "stopped" ? "stopped" : "done"}
                </span>
              </div>
            );
          })}
          {canUndo && (
            <div className="pt-1 flex gap-2">
              <button type="button" disabled={busy} onClick={() => void act(onUndo)} className="cr-press inline-flex items-center gap-1.5 min-h-[40px] px-3 text-xs font-medium border border-[var(--hairline-strong)] hover:border-[var(--oculus)] hover:text-[var(--oculus)] disabled:opacity-50 cursor-pointer"><Undo2 className="w-3.5 h-3.5" />{busy ? "Undoing" : "Undo"}</button>
            </div>
          )}
        </div>
      )}

      {open && (
        <div className="border-t border-[var(--hairline)] px-4 py-3 space-y-4 text-xs">
          {loadErr && <p className="text-[var(--crimson)]">{loadErr}</p>}
          <section className="space-y-1">
            <h4 className="font-semibold text-[var(--ink-secondary)]">Checks</h4>
            {ci === null && changeId ? <p className="text-[var(--ink-muted)]">Loading the checks</p>
              : checks.length === 0 ? <p className="text-[var(--ink-muted)]">{card.state === "delivered" || card.state === "ready" ? "Verified before delivery. No CI reported." : "No checks reported yet"}</p>
              : checks.map((c, i) => <p key={i}>{c}</p>)}
          </section>
          <section className="space-y-1">
            <h4 className="font-semibold text-[var(--ink-secondary)]">Diff</h4>
            {!changeId ? <p className="text-[var(--ink-muted)]">The diff appears once the change is recorded.</p>
              : detail === null ? <p className="text-[var(--ink-muted)]">Loading the diff</p>
              : !diffText ? <p className="text-[var(--ink-muted)]">No diff recorded</p>
              : <>
                  <div className="max-h-96 overflow-y-auto"><DiffLines content={diffLines.slice(0, DIFF_LINE_LIMIT).join("\n")} /></div>
                  {diffLines.length > DIFF_LINE_LIMIT && <p className="text-[var(--ink-muted)]">{diffLines.length - DIFF_LINE_LIMIT} more lines in the history</p>}
                </>}
          </section>
          <section className="space-y-1">
            <h4 className="font-semibold text-[var(--ink-secondary)]">Steps</h4>
            {steps === null ? <p className="text-[var(--ink-muted)]">Loading the steps</p>
              : steps.length === 0 ? <p className="text-[var(--ink-muted)]">No steps recorded</p>
              : <ol className="space-y-0.5 tabular-nums">
                  {steps.map((s) => (
                    <li key={s.id} className="flex gap-2">
                      <span className={s.status === "failed" ? "text-[var(--crimson)]" : s.status === "running" ? "text-[var(--oculus)]" : "text-[var(--ink-muted)]"}>{s.status === "failed" ? "x" : s.status === "running" ? ">" : "+"}</span>
                      <span className="shrink-0">{s.step_name}</span>
                      {s.summary && <span className="text-[var(--ink-secondary)] truncate">{s.summary}</span>}
                    </li>
                  ))}
                </ol>}
          </section>
          <button type="button" onClick={() => onOpenHistory(changeId)} className="text-[var(--oculus)] hover:underline cursor-pointer">Open in the history</button>
        </div>
      )}
    </div>
  );
});
