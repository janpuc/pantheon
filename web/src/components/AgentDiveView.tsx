import { useEffect, useMemo, useRef, useState } from "react";
import { ArrowDown, ChevronLeft, ChevronRight, ExternalLink } from "lucide-react";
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
  emerald: "border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400",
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

function withHash(displayId?: string): string {
  const value = (displayId || "").trim();
  if (!value) return "";
  return value.startsWith("#") ? value : `#${value}`;
}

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

function diffLineClass(line: string): string {
  if (/^(diff --git|index |new file mode|deleted file mode|similarity index)/.test(line)) {
    return "font-semibold text-[var(--ink-secondary)]";
  }
  if (line.startsWith("+++") || line.startsWith("---")) return "font-semibold text-[var(--ink-primary)]";
  if (line.startsWith("@@")) return "text-[var(--oculus)]";
  if (line.startsWith("+")) return "bg-emerald-500/8 text-emerald-700 dark:text-emerald-400";
  if (line.startsWith("-")) return "bg-[var(--crimson)]/8 text-[var(--crimson)]";
  return "text-[var(--ink-secondary)]";
}

// isInternalTurnStep identifies noisy internal LLM turn bookkeeping rows so the timeline
// highlights actual tool calls, checks, and failures cleanly by default.
function isInternalTurnStep(step: RunStep): boolean {
  if (stepFailed(step)) return false;
  const name = (step.step_name || "").trim().toLowerCase();
  if (!name.startsWith("agent_turn")) return false;
  const summary = (step.summary || "").trim();
  return !summary || /^agent turn complete\b/i.test(summary);
}

export default function AgentDiveView({ agentRef, agentSeed, agents, previews, events, spaceId, liveURL, change, onBack, onOpenAgent, onRefresh, showToast, models, syncTick }: {
  agentRef: string; agentSeed?: AgentV2; agents: AgentV2[]; previews: PreviewV2[]; events: V2Event[];
  spaceId?: string; liveURL?: string; change?: ForgeChange; onBack: () => void; onOpenAgent: (id: string) => void;
  onRefresh: () => Promise<void>; showToast: (message: string) => void; models?: string[]; syncTick?: number;
}) {
  const [detail, setDetail] = useState<AgentDetailV2 | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [now, setNow] = useState(() => Date.now());
  const [tab, setTab] = useState<"activity" | "changes">("activity");
  const [openSteps, setOpenSteps] = useState<Record<string, boolean>>({});
  const [expandAll, setExpandAll] = useState(false);
  const [showInternal, setShowInternal] = useState(false);
  const [verdictExpanded, setVerdictExpanded] = useState(false);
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
    }, lastChange || syncTick ? 160 : 0);
    return () => { cancelled = true; window.clearTimeout(timer); };
  }, [agentRef, spaceId, lastChange, syncTick]);

  const agent = agentSeed || detail?.agent;
  const steps = useMemo(() => detail?.steps || [], [detail]);
  const internalCount = useMemo(() => steps.filter(isInternalTurnStep).length, [steps]);
  const visibleSteps = useMemo(() => {
    if (showInternal || expandAll) return steps;
    const filtered = steps.filter((s) => !isInternalTurnStep(s));
    return filtered.length > 0 ? filtered : steps;
  }, [steps, showInternal, expandAll]);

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
  const longVerdict = verdict.length > 220 || verdict.split("\n").length > 3;

  const stepKey = steps.length > 0 ? steps[steps.length - 1]?.id : "";
  useEffect(() => {
    const el = bodyRef.current;
    if (!el || !active || !stickRef.current) return;
    el.scrollTo({ top: el.scrollHeight, behavior: "smooth" });
  }, [active, stepKey, steps.length, lastChange, activeTab]);

  useEffect(() => {
    const el = bodyRef.current;
    if (!el) return;
    stickRef.current = active;
    setAtBottom(true);
    el.scrollTop = active ? el.scrollHeight : 0;
  }, [agentRef, active]);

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

  return (
    <section className="flex-1 min-h-0 w-full flex flex-col bg-[var(--stone-0)]" aria-label="Agent view" data-agent-view>
      <header className="cr-safe-top shrink-0 border-b border-[var(--hairline)] bg-[var(--stone-1)]/92 backdrop-blur-md">
        <div className="max-w-3xl mx-auto px-3 sm:px-5 pt-1.5 pb-2 space-y-2">
          <div className="min-h-10 flex items-center gap-2">
            <button
              type="button"
              aria-label="Back to chat"
              onClick={onBack}
              className="cr-press shrink-0 -ml-1.5 inline-flex min-h-10 items-center gap-0.5 rounded-full px-2 pr-2.5 text-sm font-medium text-[var(--oculus)] hover:bg-[var(--stone-2)] cursor-pointer active:scale-[0.97]"
            >
              <ChevronLeft size={20} aria-hidden="true" />
              <span>Back</span>
            </button>

            <div className="min-w-0 flex-1 flex items-center gap-1.5">
              {displayId && <span className="shrink-0 rounded-md bg-[var(--stone-2)] px-1.5 py-0.5 font-mono text-[11px] font-medium text-[var(--ink-secondary)]">{displayId}</span>}
              <h2 className="min-w-0 truncate text-[14px] font-semibold text-[var(--ink-primary)]">{change?.title || title}</h2>
            </div>

            <span
              className={`shrink-0 inline-flex items-center gap-1.5 rounded-full border px-2.5 py-1 text-[11px] font-semibold ${PILL_CLASS[tone]}`}
              data-agent-status={agent?.status || change?.status || ""}
            >
              <span aria-hidden="true" className={`h-1.5 w-1.5 rounded-full bg-current ${active ? "animate-pulse" : ""}`} />
              <span>{statusText}</span>
              {elapsed && <span className="font-mono tabular-nums opacity-80">{elapsed}</span>}
            </span>
          </div>

          <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1 text-[11px] text-[var(--ink-secondary)]">
            {model && <span className="truncate font-mono" title={model} data-agent-model>{model}</span>}
            {tokenLabel && <span className="shrink-0 tabular-nums" data-agent-tokens>{tokenLabel}</span>}
            {cacheLabel && <span className="shrink-0 tabular-nums">{cacheLabel}</span>}
            {change && (change.additions > 0 || change.deletions > 0) && (
              <span className="shrink-0 rounded-md bg-[var(--stone-2)] px-1.5 py-0.5 font-mono tabular-nums" data-agent-diff>
                <span className="text-emerald-700 dark:text-emerald-400">+{change.additions}</span>{" "}
                <span className="text-[var(--crimson)]">-{change.deletions}</span>
              </span>
            )}
          </div>

          {hasChanges && (
            <div className="grid grid-cols-2 gap-1 rounded-xl bg-[var(--stone-2)] p-1" role="tablist" aria-label="Agent sections">
              <button
                type="button"
                role="tab"
                aria-selected={activeTab === "activity"}
                onClick={() => setTab("activity")}
                className={`cr-press min-h-9 rounded-lg text-xs font-semibold cursor-pointer transition-colors ${activeTab === "activity" ? "bg-[var(--stone-1)] text-[var(--ink-primary)] shadow-xs" : "text-[var(--ink-secondary)]"}`}
              >
                Activity
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={activeTab === "changes"}
                onClick={() => setTab("changes")}
                className={`cr-press min-h-9 rounded-lg text-xs font-semibold cursor-pointer transition-colors ${activeTab === "changes" ? "bg-[var(--stone-1)] text-[var(--ink-primary)] shadow-xs" : "text-[var(--ink-secondary)]"}`}
              >
                Changes ({fileCount})
              </button>
            </div>
          )}
        </div>
      </header>

      <div className="relative flex-1 min-h-0 flex flex-col">
        <div ref={bodyRef} onScroll={onScroll} className="flex-1 min-h-0 cr-scroll" data-agent-scroll>
          <div className="max-w-3xl mx-auto px-3 sm:px-5 py-3.5 space-y-3.5">
            {error && <p role="alert" className="rounded-xl border border-[var(--crimson)]/40 bg-[var(--crimson)]/10 px-3.5 py-2.5 text-sm text-[var(--crimson)]">{error}</p>}

            {verdict && (
              <div data-agent-verdict className={`rounded-2xl border bg-[var(--stone-1)] px-3.5 py-3 ${failed ? "border-[var(--crimson)]/40 bg-[var(--crimson)]/[0.04]" : "border-[var(--hairline)]"}`}>
                <p className={`text-[14px] leading-relaxed whitespace-pre-wrap break-words text-[var(--ink-primary)] ${longVerdict && !verdictExpanded ? "line-clamp-4" : ""}`}>
                  {verdict}
                </p>
                {longVerdict && (
                  <button
                    type="button"
                    onClick={() => setVerdictExpanded((v) => !v)}
                    className="mt-1.5 text-xs font-semibold text-[var(--oculus)] hover:underline cursor-pointer"
                  >
                    {verdictExpanded ? "Show less" : "Show more"}
                  </button>
                )}
              </div>
            )}

            {liveURL && (
              <a
                href={liveURL}
                target="_blank"
                rel="noreferrer"
                data-live-card
                className="flex min-h-11 min-w-0 items-center gap-2 rounded-2xl border border-[var(--hairline)] bg-[var(--stone-1)] px-3.5 py-2"
              >
                <span aria-hidden="true" className="h-2 w-2 shrink-0 rounded-full bg-emerald-500" />
                <span className="min-w-0 flex-1 truncate text-xs font-medium text-[var(--oculus)]">{liveURL}</span>
                <ExternalLink size={14} className="shrink-0 text-[var(--ink-muted)]" />
              </a>
            )}

            {agentPreviews.map((preview) => (
              <LivingPreviewCard key={preview.id} title={title} url={preview.url} agentID={preview.agent_id} artifactID={preview.artifact_id} status={preview.status} />
            ))}

            {activeTab === "activity" ? (
              <>
                {visibleSteps.length > 0 ? (
                  <div className="space-y-2">
                    <div className="flex items-center justify-between px-1">
                      <span className="text-[11px] font-semibold uppercase tracking-wide text-[var(--ink-secondary)]">
                        Steps ({visibleSteps.length})
                      </span>
                      <button
                        type="button"
                        onClick={() => setExpandAll((prev) => !prev)}
                        aria-pressed={expandAll}
                        className="cr-press inline-flex min-h-8 items-center rounded-full px-2.5 text-[11px] font-medium text-[var(--oculus)] hover:bg-[var(--stone-2)] cursor-pointer"
                      >
                        {expandAll ? "Collapse all" : "Expand all"}
                      </button>
                    </div>
                    <ol aria-label="Steps" className="overflow-hidden rounded-2xl border border-[var(--hairline)] bg-[var(--stone-1)] divide-y divide-[var(--hairline)]" data-agent-steps>
                      {visibleSteps.map((step) => {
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
                        const glyphTone = stepIsFailed ? "text-[var(--crimson)]" : running ? "text-[var(--oculus)] animate-pulse" : status === "cancelled" ? "text-[var(--ink-secondary)]" : "text-emerald-700 dark:text-emerald-400";
                        const row = (
                          <>
                            <span className="flex w-full min-w-0 items-center gap-2">
                              <span aria-hidden="true" className={`shrink-0 font-mono text-sm leading-none ${glyphTone}`}>{stepIsFailed ? "×" : running ? "○" : "✓"}</span>
                              <span className="shrink-0 rounded-md bg-[var(--stone-2)] px-1.5 py-0.5 font-mono text-[11px] font-medium text-[var(--ink-secondary)]">{word}</span>
                              <span className="min-w-0 flex-1 truncate text-[13px] text-[var(--ink-primary)]" title={label}>{label}</span>
                              {duration && <span className="shrink-0 font-mono text-[11px] tabular-nums text-[var(--ink-muted)]">{duration}</span>}
                            </span>
                            {diagnostics.length > 0 && (
                              <span className="mt-1.5 block pl-5 font-mono text-xs leading-5 text-[var(--crimson)]">
                                {diagnostics.map((line, idx) => <span key={idx} className="block truncate">{line}</span>)}
                              </span>
                            )}
                          </>
                        );
                        return (
                          <li key={step.id} data-agent-step={step.id}>
                            {detailText ? (
                              <button
                                type="button"
                                onClick={() => toggleStep(step.id)}
                                aria-expanded={open}
                                className="flex w-full min-h-11 flex-col justify-center px-3 py-2 text-left cursor-pointer hover:bg-[var(--stone-2)]/60"
                              >
                                {row}
                              </button>
                            ) : (
                              <div className="flex min-h-11 flex-col justify-center px-3 py-2">{row}</div>
                            )}
                            {detailText && open && (
                              <pre className="mx-3 mb-3 rounded-xl p-2.5 text-xs font-mono bg-[var(--stone-0)] border border-[var(--hairline)] overflow-x-auto max-h-72 cr-scroll whitespace-pre-wrap break-words">{detailText}</pre>
                            )}
                          </li>
                        );
                      })}
                    </ol>
                    {internalCount > 0 && !expandAll && (
                      <button
                        type="button"
                        onClick={() => setShowInternal((v) => !v)}
                        className="mx-auto block rounded-full px-3 py-1.5 text-xs text-[var(--ink-muted)] hover:text-[var(--ink-primary)] cursor-pointer"
                      >
                        {showInternal ? "Hide internal turns" : `Show ${internalCount} internal turns`}
                      </button>
                    )}
                  </div>
                ) : (
                  <p className="rounded-2xl border border-[var(--hairline)] bg-[var(--stone-1)] px-4 py-4 text-sm text-[var(--ink-secondary)]">
                    {active ? `${title} is getting started. Steps appear as it works.` : "No steps were recorded for this agent."}
                  </p>
                )}

                {helpers.length > 0 && (
                  <div className="space-y-1.5" aria-label="Helper agents">
                    <p className="px-1 text-[11px] font-semibold uppercase tracking-wide text-[var(--ink-secondary)]">Helpers</p>
                    <div className="overflow-hidden rounded-2xl border border-[var(--hairline)] bg-[var(--stone-1)] divide-y divide-[var(--hairline)]">
                      {helpers.map((helper) => (
                        <button
                          key={helper.id}
                          type="button"
                          onClick={() => onOpenAgent(helper.id)}
                          className="flex w-full min-h-12 items-center gap-2.5 px-3.5 text-left cursor-pointer hover:bg-[var(--stone-2)]"
                        >
                          <span aria-hidden="true" className={`h-2 w-2 shrink-0 rounded-full bg-current ${DOT_CLASS[statusTone(helper.status)]}`} />
                          <span className="min-w-0 flex-1 truncate text-sm font-medium">{agentDisplayName(helper)}</span>
                          <span className="shrink-0 text-xs text-[var(--ink-secondary)]">{agentOutcome(helper.status)}</span>
                          <span className="shrink-0 font-mono text-xs tabular-nums text-[var(--ink-muted)]">{formatAgentElapsed(helper.started_at, helper.finished_at, now)}</span>
                          <ChevronRight size={15} className="shrink-0 text-[var(--ink-muted)]" />
                        </button>
                      ))}
                    </div>
                  </div>
                )}
              </>
            ) : (
              <div className="space-y-3" data-agent-changes>
                {change?.repo_ops && Object.keys(change.repo_ops).length > 0 && (
                  <div className="flex flex-wrap items-center gap-1.5" data-agent-repos>
                    {Object.entries(change.repo_ops).map(([alias, op]) => (
                      <span key={alias} className="inline-flex items-center gap-1.5 rounded-full border border-[var(--hairline)] bg-[var(--stone-1)] px-2.5 py-1 font-mono text-[11px] text-[var(--ink-primary)]">
                        <span className="font-semibold text-[var(--oculus)]">{alias}</span>
                        {op.commit_id && <span className="text-[var(--ink-muted)]">{op.commit_id.slice(0, 7)}</span>}
                      </span>
                    ))}
                  </div>
                )}
                {change?.diff_text ? (
                  <div className="max-w-full overflow-x-auto rounded-2xl border border-[var(--hairline)] bg-[var(--stone-1)]">
                    <div className="w-max min-w-full py-2 font-mono text-xs leading-relaxed">
                      {change.diff_text.split("\n").map((line, idx) => (
                        <div key={idx} className={`whitespace-pre px-3 ${diffLineClass(line)}`}>{line || " "}</div>
                      ))}
                    </div>
                  </div>
                ) : (
                  <div className="space-y-2 rounded-2xl border border-[var(--hairline)] bg-[var(--stone-1)] px-3.5 py-3">
                    <p className="text-xs font-semibold uppercase tracking-wide text-[var(--ink-secondary)]">Touched files</p>
                    {fileKeys.length === 0 && (change?.deleted_files?.length || 0) === 0
                      ? <p className="text-sm text-[var(--ink-secondary)]">No files were touched.</p>
                      : <ul className="space-y-1.5">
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
          <button
            type="button"
            onClick={jumpToLatest}
            className="absolute bottom-3 left-1/2 z-10 -translate-x-1/2 inline-flex min-h-9 items-center gap-1.5 rounded-full border border-[var(--hairline-strong)] bg-[var(--stone-1)] px-3.5 text-xs font-medium shadow-lg cursor-pointer cr-press"
          >
            <span>Jump to latest</span>
            <ArrowDown size={13} aria-hidden="true" />
          </button>
        )}
      </div>

      {showDock && (
        <footer className="shrink-0 border-t border-[var(--hairline)] bg-[var(--stone-1)] cr-safe-bottom-kb">
          <div className="max-w-3xl mx-auto px-3 sm:px-5 py-2.5 space-y-2">
            {active && (
              <form onSubmit={(e) => { e.preventDefault(); steer(); }} className="flex min-w-0 items-center gap-1.5">
                <input
                  value={steerText}
                  onChange={(e) => setSteerText(e.target.value)}
                  placeholder="Steer this agent"
                  aria-label="Steer message"
                  className="min-w-0 flex-1 min-h-11 rounded-full border border-[var(--hairline)] bg-[var(--stone-0)] px-3.5 text-[16px] sm:text-sm outline-none focus:border-[var(--oculus)]"
                />
                <button
                  type="button"
                  aria-pressed={steerNow}
                  onClick={() => setSteerNow((prev) => !prev)}
                  title="Apply at the next turn"
                  className={`shrink-0 min-h-11 rounded-full border px-3 text-xs font-medium cursor-pointer cr-press ${steerNow ? "border-[var(--oculus)]/50 bg-[var(--oculus-dim)] text-[var(--oculus)]" : "border-[var(--hairline)] text-[var(--ink-secondary)]"}`}
                >
                  Now
                </button>
                <button
                  type="submit"
                  disabled={!steerText.trim() || busy}
                  className="shrink-0 min-h-11 rounded-full bg-[var(--oculus)] px-4 text-xs font-semibold text-[var(--oculus-ink)] cursor-pointer cr-press disabled:opacity-40"
                >
                  Send
                </button>
                <button
                  type="button"
                  onClick={stop}
                  disabled={busy}
                  className="shrink-0 min-h-11 rounded-full border border-[var(--crimson)]/40 bg-[var(--crimson)]/10 px-3.5 text-xs font-semibold text-[var(--crimson)] cursor-pointer cr-press disabled:opacity-40"
                >
                  Stop
                </button>
              </form>
            )}

            {failed && change && (
              <div className="space-y-2">
                <div className="flex min-w-0 items-center gap-2">
                  <button
                    type="button"
                    onClick={() => setRescueOpen((prev) => !prev)}
                    aria-expanded={rescueOpen}
                    disabled={busy}
                    className="shrink-0 min-h-11 rounded-full bg-[var(--oculus)] px-4 text-xs font-semibold text-[var(--oculus-ink)] cursor-pointer cr-press disabled:opacity-40"
                  >
                    Rescue
                  </button>
                  <button
                    type="button"
                    onClick={retry}
                    disabled={busy}
                    className="shrink-0 min-h-11 rounded-full border border-[var(--hairline)] bg-[var(--stone-0)] px-4 text-xs font-semibold cursor-pointer cr-press hover:bg-[var(--stone-2)] disabled:opacity-40"
                  >
                    Retry
                  </button>
                  {models && models.length > 0 && (
                    <select
                      value={modelPick}
                      onChange={(e) => setModelPick(e.target.value)}
                      aria-label="Model for rescue and retry"
                      className="min-w-0 flex-1 min-h-11 rounded-full border border-[var(--hairline)] bg-[var(--stone-0)] px-3 text-[16px] sm:text-sm"
                    >
                      <option value="">Default model</option>
                      {models.map((item) => <option key={item} value={item}>{shortModelName(item)}</option>)}
                    </select>
                  )}
                </div>
                {rescueOpen && (
                  <div className="flex min-w-0 items-center gap-1.5">
                    <input
                      value={rescueNote}
                      onChange={(e) => setRescueNote(e.target.value)}
                      placeholder="Optional note for rescue"
                      aria-label="Rescue note"
                      className="min-w-0 flex-1 min-h-11 rounded-full border border-[var(--hairline)] bg-[var(--stone-0)] px-3.5 text-[16px] sm:text-sm outline-none focus:border-[var(--oculus)]"
                    />
                    <button
                      type="button"
                      onClick={startRescue}
                      disabled={busy}
                      className="shrink-0 min-h-11 rounded-full bg-[var(--oculus)] px-4 text-xs font-semibold text-[var(--oculus-ink)] cursor-pointer cr-press disabled:opacity-40"
                    >
                      Start Rescue
                    </button>
                  </div>
                )}
              </div>
            )}

            {change?.status === "landed" && (
              <div className="flex items-center gap-2">
                {undoArmed ? (
                  <>
                    <button
                      type="button"
                      onClick={confirmUndo}
                      disabled={busy}
                      className="min-h-11 rounded-full bg-[var(--crimson)] px-4 text-xs font-semibold text-[var(--crimson-ink)] cursor-pointer cr-press disabled:opacity-40"
                    >
                      Confirm undo
                    </button>
                    <button
                      type="button"
                      onClick={() => setUndoArmed(false)}
                      className="min-h-11 rounded-full border border-[var(--hairline)] px-4 text-xs font-medium cursor-pointer cr-press"
                    >
                      Cancel
                    </button>
                  </>
                ) : (
                  <button
                    type="button"
                    onClick={() => setUndoArmed(true)}
                    disabled={busy}
                    className="min-h-11 rounded-full border border-[var(--hairline)] bg-[var(--stone-0)] px-4 text-xs font-semibold cursor-pointer cr-press hover:bg-[var(--stone-2)] disabled:opacity-40"
                  >
                    Undo change
                  </button>
                )}
              </div>
            )}

            {change?.status === "ready" && (
              <button
                type="button"
                onClick={land}
                disabled={busy}
                className="min-h-11 w-full rounded-full bg-emerald-600 px-4 text-xs font-semibold text-white cursor-pointer cr-press disabled:opacity-40"
              >
                Land change
              </button>
            )}
          </div>
        </footer>
      )}
    </section>
  );
}
