import { useEffect, useMemo, useState, type FormEvent } from "react";
import { ArrowLeft, CheckCircle2, ChevronRight, Circle, Send, Square, Terminal, XCircle } from "lucide-react";
import {
  formatApiError,
  getAgentV2,
  steerAgentV2,
  stopAgentV2,
  type AgentDetailV2,
  type AgentV2,
  type PreviewV2,
  type V2Event,
} from "../api";
import {
  agentDisplayName,
  agentOutcome,
  agentStatusTone,
  eventAgentID,
  eventNarration,
  formatAgentElapsed,
  isAgentActive,
  normalizeOrderedEvent,
  previewsForAgent,
} from "../agents";
import { ChevronPulse, shortModelName } from "../ui";
import { formatElapsed, formatRelativeTime } from "../utils";
import { LivingPreviewCard } from "./LivingPreviewCard";

interface AgentDiveViewProps {
  agentRef: string;
  agentSeed?: AgentV2 | null;
  agents: AgentV2[];
  previews: PreviewV2[];
  events: V2Event[];
  spaceId?: string;
  onBack: () => void;
  onRefresh?: () => void;
  showToast: (msg: string) => void;
}

function StepGlyph({ status }: { status?: string }) {
  const value = (status || "").toLowerCase();
  if (value === "failed" || value === "error") return <XCircle className="w-3.5 h-3.5 text-[var(--crimson)] shrink-0" />;
  if (value === "running") return <ChevronPulse tone="oculus" />;
  if (value === "done" || value === "succeeded") return <CheckCircle2 className="w-3.5 h-3.5 text-[var(--oculus)] shrink-0" />;
  return <Circle className="w-3 h-3 text-[var(--ink-muted)] shrink-0" />;
}

export default function AgentDiveView({
  agentRef,
  agentSeed,
  agents,
  previews,
  events,
  spaceId,
  onBack,
  onRefresh,
  showToast,
}: AgentDiveViewProps) {
  const [detail, setDetail] = useState<AgentDetailV2 | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState("");
  const [reloadTick, setReloadTick] = useState(0);
  const [traceOpen, setTraceOpen] = useState(false);
  const [steerText, setSteerText] = useState("");
  const [steering, setSteering] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [now, setNow] = useState(() => Date.now());

  const liveAgent = useMemo(
    () =>
      agents.find(
        (agent) =>
          (agent.id && (agent.id === agentRef || (agentSeed?.id && agent.id === agentSeed.id))) ||
          agentDisplayName(agent).toLowerCase() === agentRef.toLowerCase()
      ) || null,
    [agents, agentRef, agentSeed?.id]
  );

  const agent = useMemo<AgentV2 | null>(() => {
    const base = detail?.agent || agentSeed || null;
    if (base && liveAgent) {
      const merged: AgentV2 = { ...base, ...liveAgent };
      merged.name = !liveAgent.name || liveAgent.name === "Agent" ? agentDisplayName(base) : agentDisplayName(merged);
      merged.intent = liveAgent.intent || base.intent;
      merged.purpose = liveAgent.purpose || base.purpose;
      merged.model = liveAgent.model || base.model;
      merged.status = liveAgent.status || base.status;
      merged.latest_step_summary = liveAgent.latest_step_summary || base.latest_step_summary;
      return merged;
    }
    const only = base || liveAgent;
    if (!only) return null;
    return { ...only, name: agentDisplayName(only) };
  }, [detail?.agent, agentSeed, liveAgent]);

  const displayID = agent?.id || detail?.agent.id || agentRef;
  const displayName = agentDisplayName(agent);
  const modelLabel = shortModelName(agent?.model);
  const active = isAgentActive(agent?.status);

  const matchingLiveEvents = useMemo(
    () =>
      events.filter((event) => {
        const id = eventAgentID(event);
        if (!id) return false;
        const lower = id.toLowerCase();
        return (
          id === displayID ||
          id === agentRef ||
          lower === displayName.toLowerCase() ||
          (agent?.name ? lower === agent.name.toLowerCase() : false)
        );
      }),
    [events, displayID, agentRef, displayName, agent?.name]
  );

  const lastLiveSeq = matchingLiveEvents.reduce((max, event) => Math.max(max, event.seq || 0), 0);

  useEffect(() => {
    let cancelled = false;
    if (!detail) setLoading(true);
    const timer = window.setTimeout(() => {
      void getAgentV2(agentRef, spaceId || undefined)
        .then((res) => {
          if (cancelled) return;
          setDetail(res);
          setLoadError("");
        })
        .catch((err) => {
          if (cancelled) return;
          setLoadError(formatApiError(err, "Could not load this Agent").message);
        })
        .finally(() => {
          if (!cancelled) setLoading(false);
        });
    }, lastLiveSeq > 0 ? 150 : 0);
    return () => {
      cancelled = true;
      window.clearTimeout(timer);
    };
  }, [agentRef, spaceId, lastLiveSeq, reloadTick]);

  useEffect(() => {
    if (!active) return;
    const id = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(id);
  }, [active]);

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.metaKey || event.ctrlKey || event.altKey) return;
      const target = event.target as HTMLElement | null;
      if (["INPUT", "TEXTAREA", "SELECT"].includes(target?.tagName || "") || target?.isContentEditable) return;
      if (event.key.toLowerCase() === "x") {
        event.preventDefault();
        setTraceOpen((open) => !open);
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, []);

  const agentPreviews = useMemo(
    () => previewsForAgent(previews, agent, detail?.previews || []),
    [previews, agent, detail?.previews]
  );

  const steps = useMemo(() => {
    const list = (detail?.steps || []).slice();
    return list.sort((a, b) => a.seq - b.seq);
  }, [detail?.steps]);

  const allEvents = useMemo(() => {
    const map = new Map<string, V2Event>();
    for (const ordered of detail?.events || []) {
      const normalized = normalizeOrderedEvent(ordered);
      const key = normalized.seq > 0 ? `seq:${normalized.seq}` : `id:${normalized.id || `${normalized.kind}:${normalized.created_at || ""}`}`;
      map.set(key, normalized);
    }
    for (const event of matchingLiveEvents) {
      const key = event.seq > 0 ? `seq:${event.seq}` : `live:${event.id || `${event.kind}:${event.created_at || ""}`}`;
      map.set(key, event);
    }
    return Array.from(map.values()).sort((a, b) => a.seq - b.seq || (a.created_at || "").localeCompare(b.created_at || ""));
  }, [detail?.events, matchingLiveEvents]);

  const elapsed = formatAgentElapsed(agent?.started_at, agent?.finished_at, now);

  async function handleStop() {
    if (!agent || stopping || !isAgentActive(agent.status)) return;
    setStopping(true);
    try {
      await stopAgentV2(agent.id || agentRef, "Stopped from Stream");
      showToast(`Stopped ${displayName}`);
      setReloadTick((tick) => tick + 1);
      onRefresh?.();
    } catch (err) {
      showToast(`Stop failed: ${formatApiError(err, "Could not stop this Agent").message}`);
    } finally {
      setStopping(false);
    }
  }

  async function handleSteerSubmit(event: FormEvent) {
    event.preventDefault();
    const text = steerText.trim();
    if (!text || steering) return;
    if (text === "/out") {
      setSteerText("");
      onBack();
      return;
    }
    if (text.startsWith("/")) {
      showToast("Use /out to return to the Stream");
      return;
    }
    if (!active) {
      showToast(`${displayName} has finished`);
      return;
    }
    setSteering(true);
    try {
      await steerAgentV2(agent?.id || agentRef, text);
      setSteerText("");
      showToast(`Steered ${displayName}`);
      setReloadTick((tick) => tick + 1);
      onRefresh?.();
    } catch (err) {
      showToast(`Steer failed: ${formatApiError(err, "Could not steer this Agent").message}`);
    } finally {
      setSteering(false);
    }
  }

  return (
    <div className="flex-1 min-h-0 w-full max-w-3xl mx-auto flex flex-col min-w-0" data-agent-dive={displayID || agentRef}>
      <div className="shrink-0 flex items-center justify-between gap-2 px-3 sm:px-6 py-2 border-b border-[var(--hairline)] bg-[var(--stone-1)] min-w-0">
        <button
          type="button"
          onClick={onBack}
          title="Step out (Esc)"
          className="cr-press min-h-[40px] inline-flex items-center gap-1.5 px-2 text-xs font-medium text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] cursor-pointer shrink-0"
        >
          <ArrowLeft className="w-4 h-4" />
          <span>Stream</span>
        </button>
        <div className="flex items-center gap-2 min-w-0 flex-1 justify-end">
          <span className="font-mono text-xs font-medium truncate">{displayName}</span>
          {modelLabel && <span className="hidden sm:inline font-mono text-[10px] text-[var(--ink-muted)] truncate max-w-28">{modelLabel}</span>}
          <span className={`shrink-0 font-mono text-[10px] ${agentStatusTone(agent?.status)}`}>{agentOutcome(agent?.status)}</span>
          <button
            type="button"
            onClick={() => setTraceOpen((open) => !open)}
            aria-pressed={traceOpen}
            title="Toggle raw trace (x)"
            className={`cr-press min-h-[40px] px-2 inline-flex items-center gap-1 text-[11px] font-mono border cursor-pointer ${
              traceOpen
                ? "border-[var(--amber)]/50 text-[var(--amber)] bg-[var(--amber)]/10"
                : "border-[var(--hairline-strong)] text-[var(--ink-secondary)] hover:text-[var(--ink-primary)]"
            }`}
          >
            <Terminal className="w-3.5 h-3.5" />
            <span>{traceOpen ? "Trace on" : "Trace"}</span>
          </button>
          {active && (
            <button
              type="button"
              onClick={() => void handleStop()}
              disabled={stopping}
              className="cr-press min-h-[40px] px-2.5 inline-flex items-center gap-1 text-[11px] font-medium border border-[var(--crimson)]/40 text-[var(--crimson)] hover:bg-[var(--crimson)]/10 disabled:opacity-50 cursor-pointer shrink-0"
            >
              <Square className="w-3 h-3" />
              <span>{stopping ? "Stopping" : "Stop"}</span>
            </button>
          )}
        </div>
      </div>

      <div className="flex-1 min-h-0 overflow-y-auto px-3 sm:px-6 py-3 space-y-4">
        {loadError && (
          <div className="border border-[var(--crimson)]/40 bg-[var(--crimson)]/10 px-3 py-2 text-xs text-[var(--crimson)] flex items-center justify-between gap-2">
            <span className="min-w-0 truncate">{loadError}</span>
            <button type="button" onClick={() => setReloadTick((tick) => tick + 1)} className="shrink-0 min-h-[40px] px-2 border border-[var(--crimson)]/40 cursor-pointer">
              Retry
            </button>
          </div>
        )}
        {!agent && loading && (
          <div className="py-10 flex items-center justify-center gap-2 text-xs font-mono text-[var(--ink-secondary)]">
            <ChevronPulse tone="oculus" />
            <span>Loading Agent</span>
          </div>
        )}
        {agent && (
          <>
            <section className="space-y-1 min-w-0">
              <div className="flex items-center gap-2 flex-wrap text-[11px] font-mono text-[var(--ink-secondary)]">
                <span className="uppercase tracking-wider text-[10px] text-[var(--oculus)]">Agent</span>
                <span>{displayName}</span>
                {modelLabel && <span>{modelLabel}</span>}
                {elapsed && <span className="tabular-nums">{elapsed}</span>}
              </div>
              {(agent.intent || agent.purpose) && (
                <p className="text-sm text-[var(--ink-primary)] break-words">{agent.intent || agent.purpose}</p>
              )}
              {agent.latest_step_summary && active && (
                <p className="text-xs font-mono text-[var(--ink-secondary)] break-words">{agent.latest_step_summary}</p>
              )}
            </section>

            {agentPreviews.length > 0 && (
              <section className="space-y-2" aria-label="Living previews">
                {agentPreviews.map((preview) => (
                  <LivingPreviewCard
                    key={preview.id || preview.agent_id || preview.url}
                    title={displayName}
                    url={preview.url}
                    agentID={preview.agent_id || agent.id}
                    artifactID={preview.artifact_id}
                    status={preview.status}
                    model={agent.model}
                  />
                ))}
              </section>
            )}

            {traceOpen ? (
              <section className="space-y-2" data-agent-trace>
                <h4 className="text-[11px] font-mono uppercase tracking-wider text-[var(--ink-secondary)]">Raw trace</h4>
                {allEvents.length === 0 ? (
                  <p className="text-xs text-[var(--ink-muted)]">No trace events yet.</p>
                ) : (
                  <ol className="space-y-1">
                    {allEvents.map((event, index) => (
                      <li
                        key={event.seq > 0 ? `trace-${event.seq}` : `trace-${index}`}
                        className="border border-[var(--hairline)] bg-[var(--stone-1)] px-2.5 py-1.5 font-mono text-[10px] break-all"
                      >
                        <span className="text-[var(--oculus)]">
                          {event.seq > 0 ? `#${event.seq} ` : ""}
                          {event.kind}
                        </span>
                        <span className="text-[var(--ink-secondary)]"> {JSON.stringify(event.data)}</span>
                      </li>
                    ))}
                  </ol>
                )}
              </section>
            ) : (
              <>
                {steps.length > 0 && (
                  <section className="space-y-1.5">
                    <h4 className="text-[11px] font-mono uppercase tracking-wider text-[var(--ink-secondary)]">Steps</h4>
                    <ol className="space-y-1.5">
                      {steps.map((step, index) => (
                        <li
                          key={step.id || `${step.seq}-${index}`}
                          className="border border-[var(--hairline)] bg-[var(--stone-1)] px-3 py-2 text-xs min-w-0"
                        >
                          <div className="flex items-center justify-between gap-2">
                            <span className="flex items-center gap-1.5 min-w-0">
                              <StepGlyph status={step.status} />
                              <span className="font-mono text-[11px] font-medium truncate">{step.step_name || step.phase || "Step"}</span>
                            </span>
                            <span className="shrink-0 font-mono text-[10px] text-[var(--ink-secondary)] tabular-nums">
                              {formatElapsed(step.elapsed_ms, step.started_at)}
                            </span>
                          </div>
                          {(step.summary || step.detail) && (
                            <p className="mt-1 text-[var(--ink-secondary)] break-words">{step.summary || step.detail}</p>
                          )}
                        </li>
                      ))}
                    </ol>
                  </section>
                )}

                <section className="space-y-1.5">
                  <h4 className="text-[11px] font-mono uppercase tracking-wider text-[var(--ink-secondary)]">Narration</h4>
                  {allEvents.length === 0 ? (
                    <p className="text-xs text-[var(--ink-muted)]">
                      {active ? "Waiting for the Agent to report steps." : "No events recorded."}
                    </p>
                  ) : (
                    <ol className="space-y-1">
                      {allEvents.map((event, index) => (
                        <li
                          key={event.seq > 0 ? `event-${event.seq}` : `event-${index}`}
                          className="border-l-2 border-[var(--oculus)]/30 pl-2.5 py-0.5 text-xs text-[var(--ink-secondary)] break-words"
                        >
                          {eventNarration(event)}
                        </li>
                      ))}
                    </ol>
                  )}
                </section>
              </>
            )}

            {detail?.result && (
              <section className="border border-[var(--hairline)] border-l-2 border-l-[var(--oculus)] bg-[var(--stone-1)] px-3 py-2 text-xs space-y-1">
                <div className="flex items-center gap-2 font-mono text-[11px]">
                  <span className="uppercase tracking-wider text-[10px] text-[var(--oculus)]">Result</span>
                  <span className={agentStatusTone(detail.result.status)}>{agentOutcome(detail.result.status)}</span>
                </div>
                {detail.result.verdict?.summary && (
                  <p className="text-[var(--ink-primary)] break-words">{detail.result.verdict.summary}</p>
                )}
              </section>
            )}
          </>
        )}
      </div>

      <form
        onSubmit={(event) => void handleSteerSubmit(event)}
        className="shrink-0 border-t border-[var(--hairline)] bg-[var(--stone-1)] px-3 sm:px-6 py-2 flex items-center gap-1.5 min-w-0"
      >
        <input
          value={steerText}
          onChange={(event) => setSteerText(event.target.value)}
          placeholder={active ? `Steer ${displayName}` : `Steer ${displayName} (finished)`}
          aria-label={`Steer ${displayName}`}
          className="flex-1 min-w-0 min-h-[40px] bg-transparent text-[16px] sm:text-sm px-2 py-2 focus:outline-none"
        />
        <button
          type="submit"
          disabled={!steerText.trim() || steering}
          title="Send steer"
          aria-label="Send steer"
          className="cr-press shrink-0 min-w-[40px] min-h-[40px] inline-flex items-center justify-center border border-[var(--oculus)]/50 bg-[var(--oculus-dim)] text-[var(--oculus)] disabled:opacity-40 cursor-pointer"
        >
          <Send className="w-4 h-4" />
        </button>
      </form>
    </div>
  );
}

interface AgentHistoryViewProps {
  agents: AgentV2[];
  previews: PreviewV2[];
  onDive: (agent: AgentV2) => void;
  onBack: () => void;
}

export function AgentHistoryView({ agents, previews, onDive, onBack }: AgentHistoryViewProps) {
  const list = useMemo(
    () => agents.slice().sort((a, b) => (b.started_at || "").localeCompare(a.started_at || "")),
    [agents]
  );
  return (
    <div className="flex-1 min-h-0 w-full max-w-3xl mx-auto flex flex-col min-w-0" data-agent-history>
      <div className="shrink-0 flex items-center justify-between gap-2 px-3 sm:px-6 py-2 border-b border-[var(--hairline)] bg-[var(--stone-1)] min-w-0">
        <button
          type="button"
          onClick={onBack}
          title="Back to Stream (Esc)"
          className="cr-press min-h-[40px] inline-flex items-center gap-1.5 px-2 text-xs font-medium text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] cursor-pointer shrink-0"
        >
          <ArrowLeft className="w-4 h-4" />
          <span>Stream</span>
        </button>
        <h3 className="font-display text-sm font-semibold">History</h3>
        <span className="shrink-0 font-mono text-[11px] text-[var(--ink-muted)]">
          {list.length} {list.length === 1 ? "Agent" : "Agents"}
        </span>
      </div>
      <div className="flex-1 min-h-0 overflow-y-auto px-3 sm:px-6 py-3 space-y-1.5">
        {list.length === 0 ? (
          <p className="text-xs text-[var(--ink-secondary)] py-8 text-center">
            No Agents yet. Start work in the Stream and it will appear here.
          </p>
        ) : (
          list.map((agent) => {
            const name = agentDisplayName(agent);
            const hasPreview = previewsForAgent(previews, agent).length > 0;
            const outcome = agentOutcome(agent.status);
            const model = shortModelName(agent.model);
            const summary = (agent.latest_step_summary || agent.intent || agent.purpose || "").replace(/\s+/g, " ").trim();
            return (
              <button
                key={agent.id || agent.name}
                type="button"
                onClick={() => onDive(agent)}
                className="cr-press w-full min-h-[48px] text-left border border-[var(--hairline)] bg-[var(--stone-1)] hover:border-[var(--oculus)]/50 px-3 py-2 flex items-center gap-2 cursor-pointer min-w-0"
                data-agent-history-row={agent.id || agent.name}
              >
                <span className="block flex-1 min-w-0">
                  <span className="flex items-center gap-2 min-w-0">
                    <span className="font-mono text-xs font-medium truncate">{name}</span>
                    {model && <span className="shrink-0 font-mono text-[10px] text-[var(--ink-muted)] truncate max-w-24">{model}</span>}
                    <span className={`shrink-0 font-mono text-[10px] ${agentStatusTone(agent.status)}`}>{outcome}</span>
                  </span>
                  {summary && <span className="block text-xs text-[var(--ink-secondary)] truncate">{summary}</span>}
                  <span className="block font-mono text-[10px] text-[var(--ink-muted)]">{formatRelativeTime(agent.started_at)}</span>
                </span>
                {hasPreview && (
                  <span className="shrink-0 inline-flex items-center gap-1 font-mono text-[10px] text-emerald-600 dark:text-emerald-400">
                    <span className="w-1.5 h-1.5 rounded-full bg-emerald-500" />
                    <span>Preview</span>
                  </span>
                )}
                <ChevronRight className="w-4 h-4 shrink-0 text-[var(--ink-secondary)]" />
              </button>
            );
          })
        )}
      </div>
    </div>
  );
}
