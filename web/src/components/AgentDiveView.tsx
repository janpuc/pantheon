import { useEffect, useMemo, useRef, useState } from "react";
import { ArrowLeft, ChevronRight, ExternalLink } from "lucide-react";
import {
  formatApiError, getAgentV2, landForgeChange, rescueForgeChange, retryForgeChange, steerAgentV2, stopAgentV2, undoForgeChange,
  type AgentDetailV2, type AgentV2, type ForgeChange, type PreviewV2, type RunStep, type V2Event,
} from "../api";
import {
  agentDisplayName, agentOutcome, eventAgentID, formatAgentElapsed, formatCacheHitPct, formatTokenCount, isAgentActive, previewsForAgent,
} from "../agents";
import {
  agentStepCarriesSummary, agentStepWord, agentTool, runStepWords, stepDetailText, stepDiagnosticLines, stepFailed,
} from "../runCards";
import { shortModelName } from "../ui";
import { LivingPreviewCard } from "./LivingPreviewCard";

type Tone = "oculus" | "amber" | "emerald" | "crimson" | "muted";

const PILL_CLASS: Record<Tone, string> = {
  oculus: "border-[var(--oculus)]/40 bg-[var(--oculus-dim)] text-[var(--oculus)]",
  amber: "border-[var(--amber)]/40 bg-[var(--amber)]/10 text-[var(--amber)]",
  emerald: "border-emerald-500/40 bg-emerald-500/10 text-emerald-800 dark:text-emerald-400",
  crimson: "border-[var(--crimson)]/40 bg-[var(--crimson)]/10 text-[var(--crimson)]",
  muted: "border-[var(--hairline)] bg-[var(--stone-2)] text-[var(--ink-secondary)]",
};

const DOT_CLASS: Record<Tone, string> = {
  oculus: "text-[var(--oculus)]",
  amber: "text-[var(--amber)]",
  emerald: "text-emerald-500",
  crimson: "text-[var(--crimson)]",
  muted: "text-[var(--ink-secondary)]",
};

// withHash renders a Forge display id as #32 and leaves an empty id empty.
function withHash(displayId?: string): string {
  const value = (displayId || "").trim();
  if (!value) return "";
  return value.startsWith("#") ? value : `#${value}`;
}

// statusTone maps an agent or change status onto one semantic color.
function statusTone(status?: string): Tone {
  switch ((status || "").trim().toLowerCase()) {
    case "running":
    case "queued":
    case "pending":
    case "claimed":
    case "active":
    case "forging":
      return "oculus";
    case "waiting":
    case "gate":
    case "conflict":
    case "frozen":
      return "amber";
    case "succeeded":
    case "done":
    case "completed":
    case "ready":
    case "landed":
      return "emerald";
    case "failed":
    case "error":
    case "timed_out":
    case "stalled":
    case "abandoned":
    case "declined":
      return "crimson";
    default:
      return "muted";
  }
}

// stepDuration renders the time a step took, live for a running step.
function stepDuration(step: RunStep, now: number): string {
  const status = (step.status || "").trim().toLowerCase();
  if (status === "running" || status === "pending" || status === "") {
    const live = formatAgentElapsed(step.started_at, undefined, now);
    if (live) return live;
  }
  const ms = step.elapsed_ms || 0;
  if (ms > 0) return ms >= 1000 ? `${(ms / 1000).toFixed(1)}s` : `${Math.round(ms)}ms`;
  return "";
}

// diffLineClass colors one line of a unified diff.
function diffLineClass(line: string): string {
  if (/^(diff --git|index |new file mode|deleted file mode|similarity index)/.test(line)) {
    return "font-semibold text-[var(--ink-secondary)]";
  }
  if (line.startsWith("+++") || line.startsWith("---")) return "font-semibold text-[var(--ink-primary)]";
  if (line.startsWith("@@")) return "text-[var(--oculus)]";
  if (line.startsWith("+")) return "bg-emerald-500/5 text-emerald-800 dark:text-emerald-400";
  if (line.startsWith("-")) return "bg-[var(--crimson)]/5 text-[var(--crimson)]";
  return "text-[var(--ink-secondary)]";
}

export default function AgentDiveView({ agentRef, agentSeed, agents, previews, events, spaceId, liveURL, change, onBack, onOpenAgent, onRefresh, showToast, models }: {
  agentRef: string; agentSeed?: AgentV2; agents: AgentV2[]; previews: PreviewV2[]; events: V2Event[];
  spaceId?: string; liveURL?: string; change?: ForgeChange; onBack: () => void; onOpenAgent: (id: string) => void;
  onRefresh: () => Promise<void>; showToast: (message: string) => void; models?: string[];
}) {
  const [detail, setDetail] = useState<AgentDetailV2 | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [now, setNow] = useState(() => Date.now());
  const [tab, setTab] = useState<"activity" | "changes">("activity");
  const [openSteps, setOpenSteps] = useState<Record<string, boolean>>({});
  const [expandAll, setExpandAll] = useState(false);
  const [atBottom, setAtBottom] = useState(true);
  const [steerText, setSteerText] = useState("");
  const [steerNow, setSteerNow] = useState(false);
  const [rescueOpen, setRescueOpen] = useState(false);
  const [rescueNote, setRescueNote] = useState("");
  const [modelPick, setModelPick] = useState("");
  const [undoArmed, setUndoArmed] = useState(false);
  const bodyRef = useRef<HTMLDivElement | null>(null);
  const stickRef = useRef(true);
  const lastChange = events.reduce((max, ev) => eventAgentID(ev) === agentRef ? Math.max(max, ev.seq) : max, 0);

  useEffect(() => {
    let cancelled = false;
    const timer = window.setTimeout(() => {
      void getAgentV2(agentRef, spaceId)
        .then((result) => { if (!cancelled) { setDetail(result); setError(""); } })
        .catch((err) => { if (!cancelled) setError(formatApiError(err, "Could not load Agent").message); });
    }, lastChange ? 160 : 0);
    return () => { cancelled = true; window.clearTimeout(timer); };
  }, [agentRef, spaceId, lastChange]);

  const agent = agentSeed || detail?.agent;
  const steps = useMemo(() => detail?.steps || [], [detail]);
  const title = agentDisplayName(agent);
  const helpers = agents.filter((item) => item.parent_id === agentRef);
  const agentPreviews = previewsForAgent(previews, agent, detail?.previews || []);
  const active = isAgentActive(agent?.status) || change?.status === "forging";
  const liveState = active || steps.some((step) => {
    const status = (step.status || "").trim().toLowerCase();
    return status === "running" || status === "pending";
  });
  const failed = ["failed", "abandoned", "declined"].includes((change?.status || "").toLowerCase());
  const fileKeys = Object.keys(change?.files || {});
  const fileCount = change?.file_count || fileKeys.length;
  const hasChanges = Boolean(change?.diff_text) || fileKeys.length > 0 || (change?.deleted_files?.length || 0) > 0;
  const activeTab = hasChanges ? tab : "activity";

  useEffect(() => {
    if (!liveState) return;
    const id = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(id);
  }, [liveState]);

  const displayId = change?.display_id ? withHash(change.display_id) : "";
  const statusText = change?.status === "forging" ? "Working" : agentOutcome(agent?.status || change?.status);
  const tone = statusTone(agent?.status || change?.status);
  const elapsed = formatAgentElapsed(agent?.started_at || change?.created_at, agent?.finished_at, now);
  const model = shortModelName(agent?.model || change?.model);
  const resultInput = detail?.result?.input_tokens || 0;
  const resultOutput = detail?.result?.output_tokens || 0;
  const stepTokens = steps.reduce((sum, step) => sum + (step.output_tokens || 0), 0);
  const tokenCount = resultInput + resultOutput > 0 ? resultInput + resultOutput : (change?.tokens || 0) > 0 ? change?.tokens || 0 : stepTokens;
  const tokenLabel = formatTokenCount(tokenCount);
  const cacheLabel = formatCacheHitPct(detail?.result?.input_tokens, detail?.result?.cached_tokens);
  const verdict = detail?.result?.verdict?.summary || change?.summary || change?.status_reason || "";

  // Keep the newest step in view while the agent works, unless the reader scrolled up.
  const stepKey = steps.length > 0 ? steps[steps.length - 1]?.id : "";
  useEffect(() => {
    const el = bodyRef.current;
    if (!el || !active || !stickRef.current) return;
    el.scrollTo({ top: el.scrollHeight, behavior: "smooth" });
  }, [active, stepKey, steps.length, lastChange, activeTab]);

  useEffect(() => {
    const el = bodyRef.current;
    if (!el) return;
    stickRef.current = true;
    setAtBottom(true);
    el.scrollTop = el.scrollHeight;
  }, [agentRef]);

  // Keep the dock always reachable: a failed, landed or reviewable change shows its actions
  // even when the agent is no longer running.
  const showDock = active || Boolean(change && (failed || change.status === "landed" || change.status === "ready"));

  const onScroll = () => {
    const el = bodyRef.current;
    if (!el) return;
    const near = el.scrollHeight - el.scrollTop - el.clientHeight <= 64;
    stickRef.current = near;
    setAtBottom(near);
  };

  const jumpToLatest = () => {
    const el = bodyRef.current;
    if (!el) return;
    stickRef.current = true;
    setAtBottom(true);
    el.scrollTo({ top: el.scrollHeight, behavior: "smooth" });
  };

  const runAction = async (action: () => Promise<void>, fallback: string) => {
    if (busy) return;
    setBusy(true);
    try { await action(); } catch (err) { showToast(formatApiError(err, fallback).message); } finally { setBusy(false); }
  };

  const land = () => void runAction(async () => {
    if (!change) return;
    await landForgeChange(change.id);
    showToast(`Landed ${displayId || "the change"}`);
    await onRefresh();
  }, "Could not land");

  const confirmUndo = () => void runAction(async () => {
    if (!change) return;
    await undoForgeChange(change.id);
    setUndoArmed(false);
    showToast(`Undid ${displayId || "the change"}`);
    await onRefresh();
  }, "Could not undo");

  const retry = () => void runAction(async () => {
    if (!change) return;
    await retryForgeChange(change.id, modelPick || undefined);
    showToast("Retry started");
    await onRefresh();
  }, "Could not retry");

  const startRescue = () => void runAction(async () => {
    if (!change) return;
    const note = rescueNote.trim();
    const res = await rescueForgeChange(change.id, {
      ...(note ? { note } : {}),
      ...(modelPick ? { model: modelPick } : {}),
    });
    setRescueOpen(false);
    setRescueNote("");
    showToast("Rescue started");
    await onRefresh();
    const runID = res.run?.id || "";
    if (runID) onOpenAgent(runID);
  }, "Could not rescue");

  const steer = () => {
    const message = steerText.trim();
    if (!message) return;
    void runAction(async () => {
      await steerAgentV2(agentRef, message, steerNow);
      setSteerText("");
      showToast(steerNow ? "Steering the agent now" : "Steer queued");
    }, "Could not steer");
  };

  const stop = () => void runAction(async () => {
    await stopAgentV2(agentRef);
    showToast("Stop requested");
    await onRefresh();
  }, "Could not stop");

  const toggleStep = (id: string) => setOpenSteps((prev) => ({ ...prev, [id]: !prev[id] }));

  return <section className="flex-1 min-h-0 w-full flex flex-col bg-[var(--stone-0)]" aria-label="Agent view" data-agent-view>
    <header className="shrink-0 border-b border-[var(--hairline)] bg-[var(--stone-1)]">
      <div className="max-w-3xl mx-auto px-3 sm:px-5 py-2.5 flex items-center gap-2">
        <button type="button" aria-label="Back to chat" onClick={onBack}
          className="shrink-0 min-w-11 min-h-11 -ml-1 grid place-items-center rounded-lg cursor-pointer cr-press hover:bg-[var(--stone-2)]">
          <ArrowLeft size={18} />
        </button>
        <div className="min-w-0 flex-1 flex items-center gap-2">
          {displayId && <span className="shrink-0 rounded bg-[var(--stone-2)] px-1.5 py-0.5 font-mono text-xs text-[var(--ink-secondary)]">{displayId}</span>}
          <h2 className="min-w-0 truncate text-sm font-semibold">{change?.title || title}</h2>
        </div>
        <span className={`shrink-0 inline-flex items-center gap-1.5 rounded-full border px-2 py-1 text-xs font-medium ${PILL_CLASS[tone]}`}
          data-agent-status={agent?.status || change?.status || ""}>
          <span aria-hidden="true" className={`h-1.5 w-1.5 rounded-full bg-current ${active ? "animate-pulse" : ""}`} />
          <span className="truncate">{statusText}</span>
          {elapsed && <span className="font-mono tabular-nums opacity-80">{elapsed}</span>}
        </span>
      </div>
      <div className="max-w-3xl mx-auto px-3 sm:px-5 pb-2 flex items-center gap-2 min-w-0 text-xs text-[var(--ink-secondary)]">
        <div className="flex min-w-0 flex-1 items-center gap-2 overflow-x-auto cr-scroll">
          {model && <span className="min-w-0 truncate font-mono" title={model} data-agent-model>{model}</span>}
          {tokenLabel && <span className="shrink-0 tabular-nums" data-agent-tokens>{tokenLabel}</span>}
          {cacheLabel && <span className="shrink-0 tabular-nums">{cacheLabel}</span>}
          {change && (change.additions > 0 || change.deletions > 0) && (
            <span className="shrink-0 rounded border border-[var(--hairline)] px-1.5 py-0.5 font-mono tabular-nums" data-agent-diff>
              <span className="text-emerald-800 dark:text-emerald-400">+{change.additions}</span>{" "}
              <span className="text-[var(--crimson)]">-{change.deletions}</span>
            </span>
          )}
        </div>
        {steps.length > 0 && activeTab === "activity" && (
          <button type="button" onClick={() => setExpandAll((prev) => !prev)} aria-pressed={expandAll}
            className="shrink-0 inline-flex min-h-11 items-center rounded-full border border-[var(--hairline)] px-3 text-xs cursor-pointer cr-press hover:bg-[var(--stone-2)]">
            {expandAll ? "Compact" : "Details"}
          </button>
        )}
      </div>
      {hasChanges && (
        <div className="max-w-3xl mx-auto px-3 sm:px-5 pb-2 flex items-center gap-1" aria-label="Agent sections">
          <button type="button" aria-pressed={activeTab === "activity"} onClick={() => setTab("activity")}
            className={`min-h-11 rounded-full px-3 text-xs font-medium cursor-pointer cr-press ${activeTab === "activity" ? "bg-[var(--stone-2)] text-[var(--ink-primary)]" : "text-[var(--ink-secondary)] hover:bg-[var(--stone-2)]"}`}>
            Activity
          </button>
          <button type="button" aria-pressed={activeTab === "changes"} onClick={() => setTab("changes")}
            className={`min-h-11 rounded-full px-3 text-xs font-medium cursor-pointer cr-press ${activeTab === "changes" ? "bg-[var(--stone-2)] text-[var(--ink-primary)]" : "text-[var(--ink-secondary)] hover:bg-[var(--stone-2)]"}`}>
            Changes ({fileCount})
          </button>
        </div>
      )}
    </header>

    <div className="relative flex-1 min-h-0 flex flex-col">
      <div ref={bodyRef} onScroll={onScroll} className="flex-1 min-h-0 cr-scroll" data-agent-scroll>
        <div className="max-w-3xl mx-auto px-3 sm:px-5 py-4 space-y-4">
          {error && <p role="alert" className="rounded-lg border border-[var(--crimson)]/40 bg-[var(--crimson)]/10 px-3 py-2 text-sm text-[var(--crimson)]">{error}</p>}

          {verdict && (
            <div data-agent-verdict className={`rounded-lg border bg-[var(--stone-1)] px-3 py-2.5 ${failed ? "border-l-2 border-[var(--crimson)]/60" : "border-[var(--hairline)]"}`}>
              <p className="text-sm whitespace-pre-wrap break-words">{verdict}</p>
            </div>
          )}

          {liveURL && <a href={liveURL} target="_blank" rel="noreferrer" data-live-card
            className="flex min-h-11 min-w-0 items-center gap-2 rounded-lg border border-[var(--hairline)] bg-[var(--stone-1)] px-3 py-2.5">
            <span aria-hidden="true" className="h-1.5 w-1.5 shrink-0 rounded-full bg-[var(--oculus)]" />
            <span className="min-w-0 flex-1 truncate text-xs text-[var(--oculus)]">{liveURL}</span>
            <ExternalLink size={14} className="shrink-0 text-[var(--ink-secondary)]" />
          </a>}

          {agentPreviews.map((preview) => (
            <LivingPreviewCard key={preview.id} title={title} url={preview.url} agentID={preview.agent_id} artifactID={preview.artifact_id} status={preview.status} />
          ))}

          {activeTab === "activity" ? <>
            {steps.length > 0 ? (
              <ol aria-label="Steps" className="space-y-1" data-agent-steps>
                {steps.map((step) => {
                  const stepIsFailed = stepFailed(step);
                  const status = (step.status || "").trim().toLowerCase();
                  const running = status === "running" || status === "pending" || status === "";
                  const word = agentStepWord(step);
                  const { rest } = agentTool(step);
                  const label = agentStepCarriesSummary(step.phase)
                    ? (step.summary || runStepWords(step))
                    : (rest || step.files_touched?.[0] || runStepWords(step));
                  const detailText = stepDetailText(step);
                  const diagnostics = stepIsFailed ? stepDiagnosticLines(step, 3) : [];
                  const open = expandAll || Boolean(openSteps[step.id]);
                  const duration = stepDuration(step, now);
                  const glyphTone = stepIsFailed ? "text-[var(--crimson)]" : running ? "text-[var(--oculus)] animate-pulse" : status === "cancelled" ? "text-[var(--ink-secondary)]" : "text-emerald-800 dark:text-emerald-400";
                  const row = <>
                    <span className="flex w-full min-w-0 items-start gap-2">
                      <span aria-hidden="true" className={`shrink-0 font-mono text-sm leading-6 ${glyphTone}`}>{stepIsFailed ? "×" : running ? "○" : "✓"}</span>
                      <span className="shrink-0 rounded bg-[var(--stone-2)] px-1.5 py-0.5 font-mono text-xs leading-5 text-[var(--ink-secondary)]">{word}</span>
                      <span className="min-w-0 flex-1 truncate text-sm leading-6" title={label}>{label}</span>
                      {duration && <span className="shrink-0 font-mono text-xs leading-6 tabular-nums text-[var(--ink-secondary)]">{duration}</span>}
                    </span>
                    {diagnostics.length > 0 && (
                      <span className="mt-1 block pl-6 font-mono text-xs leading-5 text-[var(--crimson)]">
                        {diagnostics.map((line, idx) => <span key={idx} className="block truncate">{line}</span>)}
                      </span>
                    )}
                  </>;
                  return <li key={step.id} data-agent-step={step.id}>
                    {detailText ? (
                      <button type="button" onClick={() => toggleStep(step.id)} aria-expanded={open}
                        className="flex w-full min-h-11 flex-col justify-center rounded-lg px-2 py-1.5 text-left cursor-pointer cr-press hover:bg-[var(--stone-1)]">
                        {row}
                      </button>
                    ) : (
                      <div className="flex flex-col justify-center px-2 py-1.5">{row}</div>
                    )}
                    {detailText && open && (
                      <pre className="mt-2 p-2.5 text-xs font-mono bg-[var(--stone-0)] border border-[var(--hairline)] overflow-x-auto max-h-72 cr-scroll whitespace-pre-wrap break-words">{detailText}</pre>
                    )}
                  </li>;
                })}
              </ol>
            ) : (
              <p className="rounded-lg border border-[var(--hairline)] bg-[var(--stone-1)] px-3 py-3 text-sm text-[var(--ink-secondary)]">
                {active ? `${title} is getting started. Steps appear as it works.` : "No steps were recorded for this agent."}
              </p>
            )}

            {helpers.length > 0 && (
              <div className="space-y-1" aria-label="Helper agents">
                <p className="px-1 text-xs font-semibold uppercase tracking-wide text-[var(--ink-secondary)]">Helpers</p>
                {helpers.map((helper) => (
                  <button key={helper.id} type="button" onClick={() => onOpenAgent(helper.id)}
                    className="flex w-full min-h-11 items-center gap-2 rounded-lg border border-[var(--hairline)] bg-[var(--stone-1)] px-3 text-left cursor-pointer cr-press hover:bg-[var(--stone-2)]">
                    <span aria-hidden="true" className={`h-1.5 w-1.5 shrink-0 rounded-full bg-current ${DOT_CLASS[statusTone(helper.status)]}`} />
                    <span className="min-w-0 flex-1 truncate text-sm">{agentDisplayName(helper)}</span>
                    <span className="shrink-0 text-xs text-[var(--ink-secondary)]">{agentOutcome(helper.status)}</span>
                    <span className="hidden shrink-0 font-mono text-xs text-[var(--ink-secondary)] sm:inline">{shortModelName(helper.model)}</span>
                    <span className="shrink-0 font-mono text-xs tabular-nums text-[var(--ink-secondary)]">{formatAgentElapsed(helper.started_at, helper.finished_at, now)}</span>
                    <ChevronRight size={15} className="shrink-0 text-[var(--ink-secondary)]" />
                  </button>
                ))}
              </div>
            )}
          </> : (
            <div className="space-y-3" data-agent-changes>
              {change?.diff_text ? (
                <div className="max-w-full overflow-x-auto rounded-lg border border-[var(--hairline)] bg-[var(--stone-1)]">
                  <div className="w-max min-w-full py-1 font-mono text-xs leading-relaxed">
                    {change.diff_text.split("\n").map((line, idx) => (
                      <div key={idx} className={`whitespace-pre px-2 ${diffLineClass(line)}`}>{line || " "}</div>
                    ))}
                  </div>
                </div>
              ) : (
                <div className="space-y-2 rounded-lg border border-[var(--hairline)] bg-[var(--stone-1)] px-3 py-2.5">
                  <p className="text-xs font-semibold uppercase tracking-wide text-[var(--ink-secondary)]">Touched files</p>
                  {fileKeys.length === 0 && (change?.deleted_files?.length || 0) === 0
                    ? <p className="text-sm text-[var(--ink-secondary)]">No files were touched.</p>
                    : <ul className="space-y-1">
                      {fileKeys.map((path) => <li key={path} className="truncate font-mono text-xs">{path}</li>)}
                      {(change?.deleted_files || []).map((path) => <li key={`deleted-${path}`} className="truncate font-mono text-xs text-[var(--crimson)] line-through">{path}</li>)}
                    </ul>}
                </div>
              )}
            </div>
          )}
        </div>
      </div>

      {active && !atBottom && (
        <button type="button" onClick={jumpToLatest}
          className="absolute bottom-3 left-1/2 z-10 -translate-x-1/2 rounded-full border border-[var(--hairline)] bg-[var(--stone-1)] px-3 py-1.5 text-xs font-medium shadow-lg cursor-pointer cr-press">
          Jump to latest <span aria-hidden="true">↓</span>
        </button>
      )}
    </div>

    {showDock && <footer className="shrink-0 border-t border-[var(--hairline)] bg-[var(--stone-1)] cr-safe-bottom-kb">
      <div className="max-w-3xl mx-auto px-3 sm:px-5 py-2.5 space-y-2">
        {active && <form onSubmit={(e) => { e.preventDefault(); steer(); }} className="flex min-w-0 items-center gap-1.5">
          <input value={steerText} onChange={(e) => setSteerText(e.target.value)} placeholder="Steer this agent..." aria-label="Steer message"
            className="min-w-0 flex-1 min-h-11 rounded-lg border border-[var(--hairline)] bg-[var(--stone-0)] px-3 text-[16px] sm:text-sm outline-none focus:border-[var(--oculus)]" />
          <button type="button" aria-pressed={steerNow} onClick={() => setSteerNow((prev) => !prev)} title="Apply at the next turn"
            className={`shrink-0 min-h-11 rounded-lg border px-2.5 text-xs cursor-pointer cr-press ${steerNow ? "border-[var(--oculus)]/50 bg-[var(--oculus-dim)] text-[var(--oculus)]" : "border-[var(--hairline)] text-[var(--ink-secondary)]"}`}>
            Now
          </button>
          <button type="submit" disabled={!steerText.trim() || busy}
            className="shrink-0 min-h-11 rounded-lg bg-[var(--oculus)] px-3 text-xs font-semibold text-[var(--oculus-ink)] cursor-pointer cr-press disabled:opacity-40">
            Send
          </button>
          <button type="button" onClick={stop} disabled={busy}
            className="shrink-0 min-h-11 rounded-lg border border-[var(--crimson)]/40 px-3 text-xs font-semibold text-[var(--crimson)] cursor-pointer cr-press disabled:opacity-40">
            Stop
          </button>
        </form>}

        {failed && change && <div className="space-y-2">
          <div className="flex min-w-0 items-center gap-1.5">
            <button type="button" onClick={() => setRescueOpen((prev) => !prev)} aria-expanded={rescueOpen} disabled={busy}
              className="shrink-0 min-h-11 rounded-lg bg-[var(--oculus)] px-3 text-xs font-semibold text-[var(--oculus-ink)] cursor-pointer cr-press disabled:opacity-40">
              Rescue
            </button>
            <button type="button" onClick={retry} disabled={busy}
              className="shrink-0 min-h-11 rounded-lg border border-[var(--hairline)] px-3 text-xs font-semibold cursor-pointer cr-press hover:bg-[var(--stone-2)] disabled:opacity-40">
              Retry
            </button>
            {models && models.length > 0 && (
              <select value={modelPick} onChange={(e) => setModelPick(e.target.value)} aria-label="Model for rescue and retry"
                className="min-w-0 flex-1 min-h-11 rounded-lg border border-[var(--hairline)] bg-[var(--stone-0)] px-2 text-[16px] sm:text-sm">
                <option value="">Default model</option>
                {models.map((item) => <option key={item} value={item}>{shortModelName(item)}</option>)}
              </select>
            )}
          </div>
          {rescueOpen && <div className="flex min-w-0 items-center gap-1.5">
            <input value={rescueNote} onChange={(e) => setRescueNote(e.target.value)} placeholder="Optional note for rescue..." aria-label="Rescue note"
              className="min-w-0 flex-1 min-h-11 rounded-lg border border-[var(--hairline)] bg-[var(--stone-0)] px-3 text-[16px] sm:text-sm outline-none focus:border-[var(--oculus)]" />
            <button type="button" onClick={startRescue} disabled={busy}
              className="shrink-0 min-h-11 rounded-lg border border-[var(--oculus)]/50 bg-[var(--oculus-dim)] px-3 text-xs font-semibold text-[var(--oculus)] cursor-pointer cr-press disabled:opacity-40">
              Start Rescue
            </button>
          </div>}
        </div>}

        {change?.status === "landed" && <div className="flex items-center gap-1.5">
          {undoArmed ? <>
            <button type="button" onClick={confirmUndo} disabled={busy}
              className="min-h-11 rounded-lg bg-[var(--crimson)] px-3 text-xs font-semibold text-[var(--crimson-ink)] cursor-pointer cr-press disabled:opacity-40">
              Confirm undo?
            </button>
            <button type="button" onClick={() => setUndoArmed(false)}
              className="min-h-11 rounded-lg border border-[var(--hairline)] px-3 text-xs cursor-pointer cr-press">
              Cancel
            </button>
          </> : <button type="button" onClick={() => setUndoArmed(true)} disabled={busy}
            className="min-h-11 rounded-lg border border-[var(--hairline)] px-3 text-xs font-semibold cursor-pointer cr-press hover:bg-[var(--stone-2)] disabled:opacity-40">
            Undo
          </button>}
        </div>}

        {change?.status === "ready" && <button type="button" onClick={land} disabled={busy}
          className="min-h-11 rounded-lg border border-emerald-500/50 bg-emerald-500/10 px-3 text-xs font-semibold text-emerald-800 dark:text-emerald-400 cursor-pointer cr-press disabled:opacity-40">
          Land
        </button>}
      </div>
    </footer>}
  </section>;
}
