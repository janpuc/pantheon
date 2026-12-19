import { memo, useCallback, useEffect, useMemo, useRef, useState, type ClipboardEvent, type FormEvent, type MutableRefObject, type RefObject } from "react";
import { ArrowUp, ArrowUpRight, Check, Copy, Download, FileText, Paperclip, X } from "lucide-react";
import { spaceStageLabel } from "../utils";
import { apiFetch, artifactDownloadUrl, ArtifactMeta, authHeaders, DispatchRef, ForgeChange, formatApiError, isTransientStatus, Project, readSSEStream, RunStep, sleepAbortable, ToolTrace, uploadArtifact, type AgentV2, type Arena, type MorningReveal, type PreviewV2, type V2Event, type WhereWeAreCard } from "../api";
import { agentDisplayName, eventAgentID, eventNarration, fieldString, formatAgentElapsed, isAgentActive, orderedLiveAgents, previewsForAgent, streamPreviewList } from "../agents";
import { ArenaCard } from "./ArenaCard";
import { MorningRevealCard } from "./MorningRevealCard";
import { RunCardRow } from "./RunCardRow";
import { LivingPreviewCard } from "./LivingPreviewCard";
import { LiveActionRail, ThinkingDisclosure } from "../ActionRail";
import { useGhostAutocomplete } from "../hooks/useGhostAutocomplete";
import { Markdown } from "../Markdown";
import { Button, ChevronPulse, OculusBeam, OculusBeamText, shortModelName } from "../ui";
import { ChatMessage, computeOutputTokensPerSec, extractArtifactRefs, formatFileSize, formatRouteBadge } from "../utils";

function StreamStatusPill({ sending, statusMsg, phase }: { sending: boolean; statusMsg: string; phase: string }) {
  const [elapsedSec, setElapsedSec] = useState(0);
  useEffect(() => {
    if (!sending) { setElapsedSec(0); return; }
    const started = Date.now();
    const id = window.setInterval(() => setElapsedSec((Date.now() - started) / 1000), 100);
    return () => window.clearInterval(id);
  }, [sending]);
  if (!sending) return null;
  const label = statusMsg || (phase === "Recalling" && elapsedSec >= 0.7 ? "Thinking" : phase) || "Thinking";
  return (
    <div className="shrink-0 hidden sm:inline-flex items-center gap-2 px-2 text-xs tabular-nums">
      <OculusBeamText tone={statusMsg ? "amber" : "oculus"}>{label}</OculusBeamText>
      <span className="text-[var(--ink-muted)]">{elapsedSec < 10 ? `${elapsedSec.toFixed(1)}s` : `${Math.floor(elapsedSec)}s`}</span>
    </div>
  );
}

const StreamMessageRow = memo(function StreamMessageRow({
  message: m, prevAsstModel, prevAsstRole, isLast, sending, onUndo,
}: {
  message: ChatMessage; prevAsstModel?: string; prevAsstRole?: string; isLast: boolean; sending: boolean; onUndo: (retry: boolean) => void;
}) {
  const [metaOpen, setMetaOpen] = useState(false);
  const [errOpen, setErrOpen] = useState(false);
  const [copied, setCopied] = useState(false);

  const hasMeta = Boolean(m.input_tokens || m.output_tokens || m.ttft_ms || (m.cost_usd !== undefined && m.cost_usd > 0));
  const wRole = m.work_role || "chat";
  const isFailover = Boolean(m.route_reason && !m.route_reason.startsWith("pinned") && m.route_reason !== "explicit" && m.route_reason !== "project pinned");
  const showRoute = wRole !== "chat" || isFailover || Boolean(prevAsstModel && m.model && m.model !== prevAsstModel) || Boolean(prevAsstRole && prevAsstRole !== wRole);
  const refs = m.role === "assistant" ? extractArtifactRefs(m.text) : [];
  const safeTokPerSec = computeOutputTokensPerSec({
    outputTokens: m.output_tokens,
    durationMs: m.duration_ms,
    ttftMs: m.ttft_ms,
    reportedTokPerSec: m.tokens_per_sec,
  });
  const stats = [safeTokPerSec ? `${Math.round(safeTokPerSec)} tok/s` : "", m.duration_ms && m.duration_ms > 0 ? `${(m.duration_ms / 1000).toFixed(1)}s` : ""].filter(Boolean).join("  ");
  const metaBtnCls = `text-left ${hasMeta ? "hover:text-[var(--ink-primary)] cursor-pointer" : ""}`;

  return (
    <div className="cr-card-enter flex flex-col items-stretch">
      {m.is_error ? (
        <div className="px-4 py-3 text-sm leading-relaxed border-l-2 border-l-[var(--crimson)] bg-[#ef4444]/[0.06] border-y border-r border-[#ef4444]/25 text-[var(--ink-primary)]">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="font-medium text-[#b91c1c] dark:text-[#f87171]">{m.text || "Model request failed"}</span>
            {m.error_retryable !== false && !sending && isLast && <Button variant="secondary" size="sm" onClick={() => onUndo(true)} title="Retry failed turn (Alt+R)">Retry</Button>}
          </div>
          {m.error_detail && m.error_detail.trim() !== m.text.trim() && (
            <div className="mt-2">
              <button type="button" onClick={() => setErrOpen((v) => !v)} className="text-xs tabular-nums text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] cursor-pointer">
                {errOpen ? "▾ Technical details" : "▸ Technical details"}
              </button>
              {errOpen && <pre className="mt-1.5 p-2 text-xs font-mono text-[var(--ink-secondary)] bg-[var(--stone-1)] border border-[var(--hairline)] overflow-x-auto whitespace-pre-wrap break-all">{m.error_detail}</pre>}
            </div>
          )}
        </div>
      ) : (
        <div className={`px-4 py-3 text-sm leading-relaxed border-l-2 ${m.role === "user" ? "border-l-[#111319]/30 dark:border-l-[#f4f4f6]/30 bg-[#f0f0ed]/60 dark:bg-[#111319] text-[#111319] dark:text-[#f4f4f6]" : "border-l-[var(--oculus)] bg-white dark:bg-[#111319]/60 border-y border-r border-[var(--hairline)] text-[#111319] dark:text-[#e4e6eb]"}`}>
          {m.fork && <div className="text-xs tabular-nums text-[var(--amber)] mb-1">? quick question</div>}
          {m.attachments && m.attachments.length > 0 && (
            <div className="mb-2 flex flex-wrap gap-2">
              {m.attachments.map((art) => (
                <div key={art.id} className="border border-[var(--hairline)] bg-[var(--stone-0)] p-2 flex items-center gap-2 text-xs">
                  {(art.content_type || art.mime_type || "").startsWith("image/") ? <img src={artifactDownloadUrl(art.download_url || art.id, true)} alt={art.filename} className="w-10 h-10 object-cover border border-[var(--hairline)]" /> : <FileText className="w-4 h-4 shrink-0 opacity-75" />}
                  <div className="min-w-0">
                    <div className="font-mono text-xs truncate max-w-44">{art.filename}</div>
                    <div className="font-mono text-xs text-[var(--ink-secondary)]">{formatFileSize(art.size_bytes)}</div>
                  </div>
                  <a href={artifactDownloadUrl(art.download_url || art.id)} download={art.filename} className="cr-press p-2 hover:bg-[var(--stone-2)]" title="Download file"><Download className="w-3.5 h-3.5" /></a>
                </div>
              ))}
            </div>
          )}
          {m.role === "assistant" && <ThinkingDisclosure thinking={m.thinking} streaming={Boolean(m.streaming && !m.text && !m.tool_traces?.length)} startedAt={m.started_at} thinkDurationMs={m.think_duration_ms} />}
          {m.role === "assistant" ? <Markdown content={m.text} streaming={m.streaming} /> : <div className="whitespace-pre-wrap">{m.text}</div>}
          {refs.length > 0 && (
            <div className="mt-2.5 pt-2 border-t border-[var(--hairline)] flex flex-wrap gap-2">
              {refs.map((refId) => (
                <a key={refId} href={artifactDownloadUrl(refId)} download className="cr-press inline-flex items-center gap-1.5 text-xs font-mono px-3 py-1.5 border border-[var(--oculus)]/40 bg-[var(--oculus-dim)] text-[var(--oculus)]">
                  <Download className="w-3.5 h-3.5" /><span>Download artifact</span>
                </a>
              ))}
            </div>
          )}
          {m.role === "assistant" && <LiveActionRail traces={m.tool_traces || []} streaming={m.streaming} startedAt={m.started_at} tokensPerSec={safeTokPerSec} durationMs={m.duration_ms} hideThinkingPlaceholder />}
        </div>
      )}

      {m.role === "assistant" && !m.streaming && !m.is_error && (
        <div className="flex flex-wrap items-center gap-2 mt-1 px-1 text-xs tabular-nums text-[var(--ink-secondary)]">
          {showRoute && (m.work_role || m.model) && <button type="button" onClick={() => hasMeta && setMetaOpen((v) => !v)} className={metaBtnCls} title={hasMeta ? "Tap to inspect token and latency details" : undefined}>{formatRouteBadge(wRole, m.model, m.route_reason)}</button>}
          {m.quota_warning && <span className="text-[var(--amber)]">{m.quota_warning}</span>}
          {stats && <button type="button" onClick={() => hasMeta && setMetaOpen((v) => !v)} className={metaBtnCls} title={hasMeta ? "Tap to inspect token and latency details" : undefined}>{stats}</button>}
          {m.text.trim() && (
            <button type="button" onClick={() => { void navigator.clipboard?.writeText(m.text); setCopied(true); window.setTimeout(() => setCopied(false), 1500); }} className="inline-flex items-center gap-1 hover:text-[var(--ink-primary)] cursor-pointer" title="Copy response">
              {copied ? <Check className="w-3 h-3 text-[#059669] dark:text-[#34d399]" /> : <Copy className="w-3 h-3" />}<span>{copied ? "Copied" : "Copy"}</span>
            </button>
          )}
          {metaOpen && (
            <span className="inline-flex items-center gap-2 text-[var(--ink-secondary)]">
              {m.ttft_ms && m.ttft_ms > 0 ? <span>{(m.ttft_ms / 1000).toFixed(2)}s TTFT</span> : null}
              {(m.input_tokens || m.output_tokens) ? <span>{(m.input_tokens || 0) + (m.output_tokens || 0)} tok{m.cached_tokens ? ` (${m.cached_tokens} cached)` : ""}</span> : null}
              {m.cost_usd !== undefined && m.cost_usd > 0 && <span>${m.cost_usd.toFixed(4)}</span>}
            </span>
          )}
          {!sending && isLast && (
            <span className="ml-auto inline-flex items-center gap-3">
              <button onClick={() => onUndo(false)} title="Undo last turn (Alt+Z)" className="cr-press py-1 text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] cursor-pointer">Undo</button>
              <button onClick={() => onUndo(true)} title="Retry last turn (Alt+R)" className="cr-press py-1 text-[var(--oculus)] hover:underline cursor-pointer">Retry</button>
            </span>
          )}
        </div>
      )}
    </div>
  );
});

const RETRY_BACKOFFS = [1000, 2500, 4000];
const isTransientErr = (err: unknown, aborted: boolean) => !aborted && (err instanceof TypeError || /failed to fetch|network|connection refused|unexpected eof|load failed|502|503|504/i.test(err instanceof Error ? err.message : String(err)));

function applyStreamEvent(m: ChatMessage, ev: string, p: Record<string, unknown>): ChatMessage {
  const thinkDur = m.thinking && !m.think_duration_ms && m.started_at ? Math.max(1, Date.now() - m.started_at) : m.think_duration_ms;
  switch (ev) {
    case "start":
      return { ...m, work_role: String(p.role || m.work_role || ""), model: String(p.model || m.model || ""), route_reason: String(p.route_reason || m.route_reason || ""), quota_warning: String(p.quota_warning || m.quota_warning || "") };
    case "status":
      return p.model ? { ...m, model: String(p.model) } : m;
    case "dispatch": {
      const d = p as unknown as DispatchRef;
      if (!d.run_id || m.dispatches?.some((x) => x.run_id === d.run_id)) return m;
      return { ...m, dispatches: [...(m.dispatches || []), d] };
    }
    case "thought":
      return p.text ? { ...m, thinking: (m.thinking || "") + String(p.text) } : m;
    case "delta": {
      const deltaTokPerSec = computeOutputTokensPerSec({ reportedTokPerSec: p.tok_per_sec as number | undefined });
      return { ...m, text: m.text + String(p.text || ""), think_duration_ms: thinkDur, ttft_ms: (p.ttft_ms as number) || m.ttft_ms, tokens_per_sec: deltaTokPerSec ?? m.tokens_per_sec };
    }
    case "tool_start":
      return { ...m, think_duration_ms: thinkDur, tool_traces: [...(m.tool_traces || []), { name: String(p.tool_name || ""), arguments: p.args, output: "" }] };
    case "tool_result": {
      const tcName = String(p.tool_name || "");
      const traces = [...(m.tool_traces || [])];
      for (let i = traces.length - 1; i >= 0; i--) if (traces[i].name === tcName && !traces[i].output) { traces[i] = { ...traces[i], output: String(p.result || "done") }; break; }
      return { ...m, tool_traces: traces };
    }
    case "done": {
      const thinking = typeof p.thinking === "string" && p.thinking ? p.thinking : m.thinking;
      return {
        ...m, text: String(p.text || m.text), thinking, streaming: false,
        think_duration_ms: m.think_duration_ms || (thinking ? ((p.ttft_ms as number | undefined) || (p.duration_ms as number | undefined)) : undefined),
        work_role: String(p.role || m.work_role || ""), model: String(p.model || m.model || ""),
        route_reason: String(p.route_reason || m.route_reason || ""), quota_warning: String(p.quota_warning || m.quota_warning || ""),
        input_tokens: p.input_tokens as number | undefined, cached_tokens: p.cached_tokens as number | undefined,
        output_tokens: p.output_tokens as number | undefined, cost_usd: p.cost_usd as number | undefined,
        ttft_ms: p.ttft_ms as number | undefined, duration_ms: p.duration_ms as number | undefined,
        tokens_per_sec: computeOutputTokensPerSec({
          outputTokens: p.output_tokens as number | undefined,
          durationMs: p.duration_ms as number | undefined,
          ttftMs: p.ttft_ms as number | undefined,
          reportedTokPerSec: p.tokens_per_sec as number | undefined,
        }),
        tool_traces: p.tool_traces as ToolTrace[] | undefined,
        dispatches: (p.dispatches as DispatchRef[] | undefined)?.length ? (p.dispatches as DispatchRef[]) : m.dispatches,
      };
    }
    case "error":
      return { ...m, text: String(p.error || "Model request failed"), is_error: true, error_code: typeof p.code === "string" ? p.code : "", error_detail: typeof p.detail === "string" ? p.detail : "", error_retryable: typeof p.retryable === "boolean" ? p.retryable : true, streaming: false };
    default:
      return m;
  }
}

interface StreamViewProps {
  messages: ChatMessage[];
  setMessages: React.Dispatch<React.SetStateAction<ChatMessage[]>>;
  mountedProject: string;
  projects: Project[];
  foregroundModel?: string;
  autocompleteEnabled: boolean;
  peekOpen: boolean;
  composerInputRef: RefObject<HTMLInputElement | null>;
  undoRetryRef: MutableRefObject<(retryAfter?: boolean) => Promise<void>>;
  onOpenPeek: (question?: string) => void;
  onRefresh: () => Promise<void>;
  // onTurnSettled reloads the conversation after a turn that started work, so its run card shows.
  onTurnSettled: () => void;
  forgeChanges: ForgeChange[];
  activeSteps: Record<string, RunStep>;
  agents: AgentV2[];
  previews: PreviewV2[];
  events: V2Event[];
  arena?: Arena | null;
  reveal?: MorningReveal | null;
  onDismissReveal: () => void;
  whereWeAre?: WhereWeAreCard | null;
  onDismissWhereWeAre: () => void;
  onPickArena: (agentID: string) => Promise<void>;
  onRemixArena: (instruction: string) => Promise<void>;
  onDiveAgent: (agent: AgentV2) => void;
  onCommand: (text: string) => boolean;
  onOpenHistory: (changeId?: string) => void;
  onUndoChange: (changeId: string, label: string) => Promise<void>;
  showToast: (msg: string) => void;
}

// DispatchRow shows work the Mouth just started until its run card arrives.
function DispatchRow({ d }: { d: DispatchRef }) {
  return (
    <div className="flex items-center gap-2 px-4 py-2 text-xs border border-dashed border-[var(--hairline-strong)] text-[var(--ink-secondary)]">
      <ArrowUpRight className="w-3.5 h-3.5 text-[var(--oculus)]" />
      <span className="font-medium text-[var(--ink-primary)]">Started</span>
      <span className="truncate">{[d.display_id, d.title].filter(Boolean).join("  ") || "work"}</span>
    </div>
  );
}

// LiveAgentRows shows active Agents above the composer. Tapping one dives into its stream.
function LiveAgentRows({ agents, previews, onDive }: { agents: AgentV2[]; previews: PreviewV2[]; onDive: (agent: AgentV2) => void }) {
  const [now, setNow] = useState(() => Date.now());
  const rows = useMemo(() => orderedLiveAgents(agents), [agents]);
  useEffect(() => {
    if (rows.length === 0) return;
    const id = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(id);
  }, [rows.length]);
  if (rows.length === 0) return null;
  return (
    <div className="border border-[var(--hairline)] bg-[var(--stone-1)]/95 max-h-44 overflow-y-auto min-w-0" data-agent-rows>
      {rows.map(({ agent, depth }) => {
        const name = agentDisplayName(agent);
        const model = shortModelName(agent.model);
        const previewReady = previewsForAgent(previews, agent).length > 0;
        const waitingForYou = agent.status === "waiting";
        const action = agent.latest_step_summary || (waitingForYou ? (previewReady ? "Preview ready" : "Waiting for you") : isAgentActive(agent.status) ? "Working" : agent.status) || "Working";
        const elapsed = waitingForYou ? "" : formatAgentElapsed(agent.started_at, agent.finished_at, now);
        return (
          <button
            key={agent.id || agent.name}
            type="button"
            onClick={() => onDive(agent)}
            className="cr-press w-full min-h-[40px] flex items-center gap-2 pr-2.5 py-1.5 text-left border-b last:border-b-0 border-[var(--hairline)] hover:bg-[var(--stone-2)]/60 cursor-pointer min-w-0"
            style={{ paddingLeft: `${12 + Math.min(depth, 3) * 14}px` }}
            title={`Dive into ${name}`}
            data-agent-row={agent.id || agent.name}
          >
            <span className={`shrink-0 w-1.5 h-1.5 rounded-full ${isAgentActive(agent.status) ? "bg-[var(--oculus)]" : "bg-[var(--ink-muted)]"}`} />
            <span className="shrink-0 tabular-nums text-xs font-medium max-w-[28%] truncate">{name}</span>
            {model && <span className="shrink-0 font-mono text-xs text-[var(--ink-muted)] max-w-[72px] truncate">{model}</span>}
            <span className="flex-1 min-w-0 truncate text-xs text-[var(--ink-secondary)]">{action}</span>
            {previewReady && (
              <span className="shrink-0 inline-flex items-center gap-1 tabular-nums text-xs text-emerald-600 dark:text-emerald-400">
                <span className="w-1.5 h-1.5 rounded-full bg-emerald-500" />
                <span className="hidden sm:inline">Preview</span>
              </span>
            )}
            <span className="shrink-0 tabular-nums text-xs text-[var(--ink-secondary)]">{elapsed}</span>
          </button>
        );
      })}
    </div>
  );
}

function ResultEventRow({ event, agents }: { event: V2Event; agents: AgentV2[] }) {
  const id = eventAgentID(event);
  const agent = agents.find((item) => item.id === id || item.name.toLowerCase() === id.toLowerCase());
  const title = agent ? agentDisplayName(agent) : "Agent";
  const summary = fieldString(event.data, "summary", "text") || eventNarration(event).replace(/^Result\s+/, "");
  return (
    <div className="border border-[var(--hairline)] border-l-2 border-l-[var(--oculus)] bg-white dark:bg-[#111319]/60 px-3 py-2 text-xs flex items-center gap-2 min-w-0">
      <span className="shrink-0 tabular-nums text-xs font-semibold text-[var(--oculus)]">Result</span>
      <span className="shrink-0 font-medium max-w-[40%] truncate">{title}</span>
      <span className="flex-1 min-w-0 truncate text-[var(--ink-secondary)]">{summary}</span>
    </div>
  );
}

function WhereWeAreStrip({ card, onDismiss }: { card: WhereWeAreCard; onDismiss: () => void }) {
  const stage = (card.stage || "idea").trim();
  const lastLanded = (card.last_landed || "").trim() || "none yet";
  const activeAgents = (card.active_agents || []).filter(Boolean);
  const active = activeAgents.length ? activeAgents.join(", ") : "none";
  let next = "Type to continue";
  if ((card.open_blocked || 0) > 0) next = `Answer ${card.open_blocked} Blocked`;
  else if (activeAgents.length > 0) next = "Watch active Agents";
  else if ((card.latest_preview || "").trim()) next = "Open latest Preview";
  return (
    <section data-where-we-are aria-label="Where we are" className="border border-[var(--hairline)] bg-[var(--stone-1)]/80 px-3 py-2 text-xs flex items-start justify-between gap-2 min-w-0">
      <div className="min-w-0 space-y-0.5">
        <div className="flex items-center gap-2 min-w-0">
          <span className="shrink-0 tabular-nums text-xs text-[var(--oculus)]">Where we are</span>
          <span className="shrink-0 font-medium">{stage}</span>
          <span className="truncate text-[var(--ink-secondary)]">Last landed  {lastLanded}</span>
        </div>
        <div className="flex items-center gap-2 min-w-0 text-xs text-[var(--ink-secondary)]">
          <span className="truncate">Active  {active}</span>
          <span className="shrink-0 text-[var(--oculus)]">Next  {next}</span>
        </div>
      </div>
      <button
        type="button"
        onClick={onDismiss}
        aria-label="Dismiss Where-We-Are"
        title="Dismiss Where-We-Are"
        className="cr-press shrink-0 min-w-[40px] min-h-[40px] -my-2 -mr-2 inline-flex items-center justify-center text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] cursor-pointer"
      >
        <X className="w-4 h-4" />
      </button>
    </section>
  );
}

// StreamHome opens an empty Stream on work in progress: what runs, what waits for you and the
// Spaces touched last. A first visit with nothing yet gets one line on how to start.
function StreamHome({ mountedProject, projects, agents, forgeChanges, onOpen }: {
  mountedProject: string;
  projects: Project[];
  agents: AgentV2[];
  forgeChanges: ForgeChange[];
  onOpen: (text: string) => boolean;
}) {
  const running = agents.filter((a) => isAgentActive(a.status) && (!mountedProject || a.space_id === mountedProject));
  const waiting = forgeChanges.filter((c) => (c.status === "ready" || c.status === "gate") && (!mountedProject || c.space_id === mountedProject));
  const touched = (p: Project) => p.last_touched_at || p.updated_at || p.created_at || "";
  const recent = projects.slice().sort((a, b) => touched(b).localeCompare(touched(a))).slice(0, 6);
  const mounted = projects.find((p) => p.id === mountedProject);
  if (!running.length && !waiting.length && (mountedProject || !recent.length)) {
    return (
      <div className="pt-10 max-w-xl text-sm text-[var(--ink-secondary)]">
        <p className="text-[var(--ink-primary)] font-medium">{mounted ? `Working in ${mounted.name || mounted.id}` : "Nothing here yet"}</p>
        <p className="mt-1">{mounted ? "Messages here go to this Space. Describe a change and Pantheon builds it." : "Describe an app below and Pantheon builds it, or ask a question."} Press ? for a side question that stays out of the Stream.</p>
      </div>
    );
  }
  const row = "cr-press w-full flex items-baseline justify-between gap-4 py-2 text-left border-b border-[var(--hairline)] hover:bg-[var(--stone-1)] cursor-pointer";
  return (
    <div className="pt-6 max-w-2xl space-y-6 text-sm">
      {mounted && <p className="text-[var(--ink-secondary)]">Working in <span className="text-[var(--ink-primary)] font-medium">{mounted.name || mounted.id}</span>. Messages here go to this Space.</p>}
      {running.length > 0 && (
        <section aria-label="Running">
          <h2 className="text-xs text-[var(--ink-muted)] mb-1">Running</h2>
          {running.slice(0, 5).map((a) => (
            <button key={a.id} type="button" className={row} onClick={() => onOpen(`/in ${a.id}`)}>
              <span className="truncate">{agentDisplayName(a)}</span>
              <span className="shrink-0 text-xs text-[var(--ink-muted)] tabular-nums">{formatAgentElapsed(a.started_at, a.finished_at)}</span>
            </button>
          ))}
        </section>
      )}
      {waiting.length > 0 && (
        <section aria-label="Waiting for you">
          <h2 className="text-xs text-[var(--ink-muted)] mb-1">Waiting for you</h2>
          {waiting.slice(0, 5).map((c) => (
            <button key={c.id} type="button" className={row} onClick={() => onOpen("/changes")}>
              <span className="truncate">{c.title || c.summary || c.display_id}</span>
              <span className="shrink-0 text-xs text-[var(--amber)]">{c.status === "gate" ? "Needs a decision" : "Ready to land"}</span>
            </button>
          ))}
        </section>
      )}
      {!mountedProject && recent.length > 0 && (
        <section aria-label="Spaces">
          <h2 className="text-xs text-[var(--ink-muted)] mb-1">Spaces</h2>
          {recent.map((p) => (
            <button key={p.id} type="button" className={row} onClick={() => onOpen(`/in ${p.id}`)}>
              <span className="truncate">{p.name || p.id}</span>
              <span className="shrink-0 text-xs text-[var(--ink-muted)]">{spaceStageLabel(p)}</span>
            </button>
          ))}
        </section>
      )}
    </div>
  );
}

export default function StreamView({
  messages, setMessages, mountedProject, projects, foregroundModel, autocompleteEnabled, peekOpen, composerInputRef, undoRetryRef, onOpenPeek, onRefresh, onTurnSettled,
  forgeChanges, activeSteps, agents, previews, events, arena, reveal, onDismissReveal, whereWeAre, onDismissWhereWeAre, onPickArena, onRemixArena, onDiveAgent, onCommand, onOpenHistory, onUndoChange, showToast,
}: StreamViewProps) {
  const [composer, setComposer] = useState("");
  const [forkMode, setForkMode] = useState(false);
  const [sending, setSending] = useState(false);
  const [streamStatusMsg, setStreamStatusMsg] = useState("");
  const [pendingAttachments, setPendingAttachments] = useState<ArtifactMeta[]>([]);
  const [uploadingFiles, setUploadingFiles] = useState(false);
  const [uploadingNames, setUploadingNames] = useState<string[]>([]);
  const [dragOver, setDragOver] = useState(false);
  const [whereHidden, setWhereHidden] = useState(false);

  useEffect(() => {
    setWhereHidden(false);
  }, [mountedProject, whereWeAre?.space_id]);
  const showWhereWeAre = Boolean(whereWeAre) && !whereHidden && composer.trim() === "";

  const streamAbortRef = useRef<AbortController | null>(null);
  const streamEndRef = useRef<HTMLDivElement | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  const composerHistory = useMemo(() => messages.filter((m) => m.role === "user" && m.text.trim()).map((m) => m.text), [messages]);
  const projectIds = useMemo(() => [...projects.map((p) => p.id), ...agents.map((a) => agentDisplayName(a)).filter(Boolean)], [projects, agents]);

  const { ghostSuffix, dismissGhost, handleChange, handleKeyDown, acceptFull, syncPrev } = useGhostAutocomplete({
    enabled: autocompleteEnabled, sending, mountedProject, forkMode, setForkMode, composer, setComposer, composerInputRef, composerHistory, projectIds,
  });

  useEffect(() => { if (!autocompleteEnabled) dismissGhost(); }, [autocompleteEnabled, dismissGhost]);
  useEffect(() => { streamEndRef.current?.scrollIntoView({ behavior: "smooth" }); }, [messages.length]);

  const handleUploadFiles = async (files: FileList | File[]) => {
    const list = Array.from(files);
    if (!list.length) return;
    setUploadingFiles(true);
    setUploadingNames(list.map((f) => f.name));
    try {
      const uploaded: ArtifactMeta[] = [];
      for (const file of list) {
        uploaded.push(await uploadArtifact(file, mountedProject || undefined));
        setUploadingNames((prev) => { const idx = prev.indexOf(file.name); return idx < 0 ? prev : [...prev.slice(0, idx), ...prev.slice(idx + 1)]; });
      }
      setPendingAttachments((prev) => [...prev, ...uploaded]);
    } catch (err) { showToast(`Upload failed: ${formatApiError(err).message}`); }
    finally { setUploadingFiles(false); setUploadingNames([]); }
  };

  const sendPrompt = useCallback(async (promptOverride?: string, reuseExistingUser = false) => {
    const text = (promptOverride !== undefined ? promptOverride : composer).trim();
    const attachmentsToSend = promptOverride !== undefined ? [] : [...pendingAttachments];
    if ((!text && !attachmentsToSend.length) || sending) return;
    if (promptOverride === undefined) { syncPrev(""); setComposer(""); setPendingAttachments([]); }
    dismissGhost();
    if (!attachmentsToSend.length && text.startsWith("/") && onCommand(text)) return;
    const effectiveText = text || "Please inspect the attached file(s).";
    if (!attachmentsToSend.length && (forkMode || effectiveText.startsWith("? ") || effectiveText === "?")) {
      setForkMode(false);
      onOpenPeek(effectiveText.replace(/^\?\s*/, "").trim());
      return;
    }

    const replyId = `rep-${Date.now()}`;
    setMessages((prev) => {
      const lastTurn = [...prev].reverse().find((m) => m.role !== "run");
      const base = reuseExistingUser ? prev.filter((m) => !(m === lastTurn && m.is_error)) : [...prev, { id: `tmp-${Date.now()}`, role: "user" as const, text: effectiveText, project_id: mountedProject, attachments: attachmentsToSend.length ? attachmentsToSend : undefined }];
      return [...base, { id: replyId, role: "assistant" as const, text: "", model: foregroundModel, project_id: mountedProject, streaming: true, started_at: Date.now() }];
    });

    setSending(true);
    setStreamStatusMsg("");
    const ac = new AbortController();
    streamAbortRef.current = ac;
    const patchReply = (fn: (m: ChatMessage) => ChatMessage) => setMessages((prev) => prev.map((m) => (m.id === replyId ? fn(m) : m)));
    const setReplyErr = (msg: string, code: string, detail: string, retryable: boolean) =>
      patchReply((m) => ({ ...m, text: msg, is_error: true, error_code: code, error_detail: detail, error_retryable: retryable, streaming: false }));

    const maxAttempts = 1 + RETRY_BACKOFFS.length;
    try {
      for (let attempt = 0; attempt < maxAttempts; attempt++) {
        let received = false;
        let sawTerminal = false;
        try {
          const resp = await fetch("/api/v1/stream/chat", {
            method: "POST",
            signal: ac.signal,
            headers: authHeaders({ "Content-Type": "application/json", Accept: "text/event-stream" }),
            credentials: "same-origin",
            body: JSON.stringify({ project_id: mountedProject, message: effectiveText, fork: false, stream: true, attachments: attachmentsToSend.map((a) => a.id) }),
          });
          if (!resp.ok || !resp.body) {
            const rawText = await resp.text().catch(() => "");
            let parsed: { error?: string; code?: string; detail?: string; retryable?: boolean } = {};
            try { parsed = JSON.parse(rawText); } catch { /* plain text */ }
            if (!ac.signal.aborted && isTransientStatus(resp.status) && attempt < maxAttempts - 1) {
              setStreamStatusMsg(`Reconnecting to Pantheon (${attempt + 2}/${maxAttempts})`);
              await sleepAbortable(RETRY_BACKOFFS[attempt], ac.signal);
              continue;
            }
            setReplyErr(parsed.error || (isTransientStatus(resp.status) ? "Pantheon server temporarily unreachable" : `Request failed (HTTP ${resp.status})`), parsed.code || (isTransientStatus(resp.status) ? "upstream_unavailable" : "provider_error"), parsed.detail || rawText || `HTTP ${resp.status}`, parsed.retryable ?? isTransientStatus(resp.status));
            sawTerminal = true;
            break;
          }

          await readSSEStream(resp.body, (ev, p) => {
            if (ev === "status" && p.message) setStreamStatusMsg(String(p.message));
            if (["thought", "delta", "tool_start", "tool_result", "done"].includes(ev)) { received = true; if (ev !== "tool_result") setStreamStatusMsg(""); }
            if (ev === "done" || ev === "error") { sawTerminal = true; setStreamStatusMsg(""); }
            patchReply((m) => applyStreamEvent(m, ev, p));
          });

          if (sawTerminal || received) break;
          if (!ac.signal.aborted && attempt < maxAttempts - 1) { setStreamStatusMsg(`Reconnecting to Pantheon (${attempt + 2}/${maxAttempts})`); await sleepAbortable(RETRY_BACKOFFS[attempt], ac.signal); continue; }
          setReplyErr("Pantheon server temporarily unreachable", "upstream_unavailable", "Stream closed before receiving a response", true);
          break;
        } catch (err) {
          if (ac.signal.aborted) { patchReply((m) => ({ ...m, streaming: false })); break; }
          if (!received && isTransientErr(err, false) && attempt < maxAttempts - 1) { setStreamStatusMsg(`Reconnecting to Pantheon (${attempt + 2}/${maxAttempts})`); await sleepAbortable(RETRY_BACKOFFS[attempt], ac.signal); continue; }
          const rawMsg = err instanceof Error ? err.message : String(err);
          const transient = isTransientErr(err, false);
          setReplyErr(transient ? "Pantheon server temporarily unreachable" : rawMsg || "Model request failed", transient ? "upstream_unavailable" : "provider_error", rawMsg, transient);
          break;
        }
      }
    } catch { patchReply((m) => ({ ...m, streaming: false })); }
    finally {
      streamAbortRef.current = null; setStreamStatusMsg(""); setSending(false);
      // Run cards written during the turn were not loaded while it streamed.
      window.setTimeout(onTurnSettled, 0);
    }
  }, [composer, pendingAttachments, sending, syncPrev, dismissGhost, forkMode, onOpenPeek, setMessages, mountedProject, foregroundModel, onTurnSettled, onCommand]);

  const handleUndo = useCallback(async (retryAfter = false) => {
    if (sending) return;
    const lastUser = [...messages].reverse().find((m) => m.role === "user")?.text || "";
    if (!lastUser && !messages.length) return;
    const trailingErr = Boolean([...messages].reverse().find((m) => m.role !== "run")?.is_error);
    try { await apiFetch("/api/v1/stream/undo", { method: "POST", json: { session_id: "default", project_id: mountedProject } }); }
    catch (err) { if (!(retryAfter && trailingErr)) { console.error("undo last turn error:", err); return; } }
    if (retryAfter && trailingErr && lastUser) { dismissGhost(); showToast("Retrying last turn"); await sendPrompt(lastUser, true); return; }
    await onRefresh();
    dismissGhost();
    if (retryAfter && lastUser) { showToast("Retrying last turn"); await sendPrompt(lastUser); }
    else if (lastUser) {
      syncPrev(lastUser);
      setComposer(lastUser);
      showToast("Undid last turn");
      window.setTimeout(() => { const el = composerInputRef.current; if (el) { el.focus(); el.setSelectionRange(lastUser.length, lastUser.length); } }, 30);
    } else showToast("Undid last turn");
  }, [sending, messages, mountedProject, dismissGhost, showToast, sendPrompt, onRefresh, syncPrev, composerInputRef]);

  undoRetryRef.current = handleUndo;

  const activePhase = useMemo(() => {
    if (!sending) return "";
    const last = [...messages].reverse().find((m) => m.role === "assistant");
    if (!last) return "Thinking";
    return last.text.trim() ? "Writing" : last.tool_traces?.length ? "Running tools" : last.thinking?.trim() ? "Thinking" : "Recalling";
  }, [sending, messages]);

  const cardRuns = useMemo(() => {
    const ids = new Set<string>();
    for (const m of messages) if (m.run) { ids.add(m.run.runId); m.run.forks.forEach((f) => ids.add(f.id)); }
    return ids;
  }, [messages]);

  const changeFor = useCallback((changeId?: string, runId?: string) => forgeChanges.find((c) => (changeId && c.id === changeId) || (runId && c.run_id === runId)), [forgeChanges]);

  // Run cards sit below their reply, so Undo and Retry follow the last message that is not a card.
  const lastTurnIdx = messages.reduce((last, m, i) => (m.role === "run" ? last : i), -1);

  const prevAsstMeta = useMemo(() => {
    let model: string | undefined;
    let role: string | undefined;
    return messages.map((m) => { const prev = { model, role }; if (m.role === "assistant") { model = m.model; role = m.work_role || "chat"; } return prev; });
  }, [messages]);

  const arenaPreviewIDs = useMemo(() => {
    const status = (arena?.status || "").trim().toLowerCase();
    if (!arena || status === "picked" || status === "discarded") return new Set<string>();
    const ids = new Set<string>();
    for (const variant of [...(arena.variants || []), ...(arena.remixes || [])]) {
      if (variant.agent_id) ids.add(variant.agent_id);
    }
    return ids;
  }, [arena]);
  const previewCards = useMemo(
    () => streamPreviewList(previews, agents).filter((entry) => !entry.preview.agent_id || !arenaPreviewIDs.has(entry.preview.agent_id)),
    [previews, agents, arenaPreviewIDs]
  );
  const resultCards = useMemo(() => events.filter((event) => event.kind.startsWith("result.")).slice(-5), [events]);

  return (
    <div
      className="relative max-w-3xl mx-auto h-full w-full flex flex-col px-3 sm:px-6 pt-3 min-h-0 min-w-0"
      onDragOver={(e) => { e.preventDefault(); setDragOver(true); }}
      onDragLeave={(e) => { if (e.currentTarget === e.target) setDragOver(false); }}
      onDrop={(e) => { e.preventDefault(); setDragOver(false); if (e.dataTransfer?.files?.length) void handleUploadFiles(e.dataTransfer.files); }}
    >
      {dragOver && (
        <div className="fixed inset-0 z-50 bg-[var(--oculus-dim)] border-2 border-dashed border-[var(--oculus)] flex items-center justify-center pointer-events-none">
          <div className="basalt-rim bg-[var(--stone-1)] px-6 py-4 shadow-2xl border border-[var(--oculus)]/50 text-center space-y-1">
            <Paperclip className="w-6 h-6 mx-auto text-[var(--oculus)]" />
            <p className="text-sm font-semibold">Drop files to upload to Pantheon</p>
            <p className="text-xs text-zinc-500">Attached immediately as downloadable artifacts (up to 50 MiB)</p>
          </div>
        </div>
      )}

      <div className="flex-1 min-h-0 overflow-y-auto space-y-4 pb-4 min-w-0">
        {reveal ? <MorningRevealCard reveal={reveal} onDismiss={onDismissReveal} /> : null}
        {showWhereWeAre && whereWeAre ? (
          <WhereWeAreStrip
            card={whereWeAre}
            onDismiss={() => { setWhereHidden(true); onDismissWhereWeAre(); }}
          />
        ) : null}
        {messages.length === 0 && (
          <StreamHome
            mountedProject={mountedProject}
            projects={projects}
            agents={agents}
            forgeChanges={forgeChanges}
            onOpen={(text) => onCommand(text)}
          />
        )}
        {messages.map((m, idx) => m.role === "run" && m.run ? (
          <RunCardRow key={m.id} card={m.run} change={changeFor(m.run.changeId, m.run.runId)} step={activeSteps[m.run.runId]} mountedProject={mountedProject} onUndo={onUndoChange} onOpenHistory={onOpenHistory} />
        ) : (
          <div key={m.id} className="space-y-2">
            <StreamMessageRow message={m} prevAsstModel={prevAsstMeta[idx].model} prevAsstRole={prevAsstMeta[idx].role} isLast={idx === lastTurnIdx} sending={sending} onUndo={handleUndo} />
            {(m.dispatches || []).filter((d) => !cardRuns.has(d.run_id)).map((d) => <DispatchRow key={d.run_id} d={d} />)}
          </div>
        ))}
        {arena && <ArenaCard arena={arena} onPick={onPickArena} onRemix={onRemixArena} />}
        {resultCards.length > 0 && (
          <section className="space-y-1.5" aria-label="Results">
            {resultCards.map((event, index) => (
              <ResultEventRow key={event.seq > 0 ? `result-${event.seq}` : `result-${index}`} event={event} agents={agents} />
            ))}
          </section>
        )}
        {previewCards.length > 0 && (
          <section className="space-y-2" aria-label="Living previews" data-stream-previews>
            {previewCards.map(({ preview, title, model }) => (
              <LivingPreviewCard
                key={preview.id || preview.agent_id || preview.url}
                title={title}
                url={preview.url}
                agentID={preview.agent_id}
                artifactID={preview.artifact_id}
                status={preview.status}
                model={model}
              />
            ))}
          </section>
        )}
        <div ref={streamEndRef} />
      </div>

      <div className="shrink-0 border-t border-[var(--hairline)] bg-[var(--stone-0)]/95 pt-2 pb-1 space-y-2 min-w-0">
        <LiveAgentRows agents={agents} previews={previews} onDive={onDiveAgent} />
        {(pendingAttachments.length > 0 || uploadingFiles) && (
          <div className="flex flex-wrap items-center gap-2 px-1 min-w-0">
            {uploadingFiles && (uploadingNames.length ? uploadingNames : ["file"]).map((fname, idx) => (
              <span key={`up-${idx}-${fname}`} className="inline-flex items-center gap-1.5 text-xs tabular-nums px-2 py-1 bg-[var(--oculus-dim)] border border-[var(--oculus)]/30 text-[var(--oculus)] min-w-0">
                <span>{`[#${pendingAttachments.length + idx + 1}`}</span><ChevronPulse tone="oculus" /><span className="truncate max-w-44">{`${fname}]`}</span>
              </span>
            ))}
            {pendingAttachments.map((art) => (
              <div key={art.id} className="inline-flex items-center gap-2 text-xs tabular-nums px-2.5 py-1 bg-[var(--stone-1)] border border-[var(--hairline-strong)] min-w-0">
                {(art.content_type || art.mime_type || "").startsWith("image/") ? <img src={artifactDownloadUrl(art.download_url || art.id, true)} alt={art.filename} className="w-5 h-5 object-cover" /> : <FileText className="w-3.5 h-3.5 text-[var(--oculus)]" />}
                <span className="truncate max-w-40">{art.filename}</span>
                <span className="text-xs text-zinc-400">{formatFileSize(art.size_bytes)}</span>
                <button type="button" onClick={() => setPendingAttachments((p) => p.filter((x) => x.id !== art.id))} className="min-w-[40px] min-h-[40px] inline-flex items-center justify-center text-zinc-400 hover:text-red-500 cursor-pointer" title="Remove attachment"><X className="w-3 h-3" /></button>
              </div>
            ))}
          </div>
        )}

        <form onSubmit={(e: FormEvent) => { e.preventDefault(); void sendPrompt(); }} className={`relative overflow-hidden bg-[var(--stone-1)] border p-1.5 flex items-center gap-1.5 transition-colors duration-150 min-w-0 ${(sending && streamStatusMsg) || forkMode ? "border-amber-500/55" : sending ? "border-[var(--oculus)]/55" : "border-[var(--hairline)]"}`}>
          {(sending || uploadingFiles) && <OculusBeam variant="hairline" tone={sending && streamStatusMsg ? "amber" : "oculus"} thickness={2} className="absolute inset-x-0 top-0 z-20" />}
          <input ref={fileInputRef} type="file" multiple className="hidden" onChange={(e) => { if (e.target.files?.length) { void handleUploadFiles(e.target.files); e.target.value = ""; } }} />
          <button type="button" onClick={() => fileInputRef.current?.click()} title="Attach files or camera photo (or drag and drop, or paste)" aria-label="Attach files" className="cr-press shrink-0 min-w-[40px] min-h-[40px] inline-flex items-center justify-center text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] hover:bg-[var(--stone-2)] cursor-pointer"><Paperclip className="w-4 h-4" /></button>
          <button type="button" onClick={() => setForkMode((f) => { if (!f) composerInputRef.current?.focus(); return !f; })} title="Toggle Question Mode (? on empty input or Alt+F)" aria-label="Side-Peek question mode" className={`cr-press shrink-0 min-w-[40px] min-h-[40px] inline-flex items-center justify-center text-xs tabular-nums font-semibold cursor-pointer ${forkMode || peekOpen ? "bg-amber-500/15 text-[var(--amber)] border border-amber-500/35" : "text-[var(--ink-secondary)] hover:bg-[var(--stone-2)]"}`}>?</button>
          <div className="relative flex-1 min-w-0 flex items-center">
            {ghostSuffix && (
              <div aria-hidden="true" className="pointer-events-none absolute inset-0 flex items-center px-1.5 py-2 text-[16px] sm:text-sm whitespace-pre overflow-hidden select-none">
                <span className="invisible">{composer}</span><span className="text-[var(--ink-secondary)] opacity-55 truncate">{ghostSuffix}</span>
              </div>
            )}
            <input ref={composerInputRef} value={composer} onChange={(e) => { const next = e.target.value; if (next.trim() && whereWeAre && !whereHidden) setWhereHidden(true); handleChange(next); }} onKeyDown={handleKeyDown} onPaste={(e: ClipboardEvent) => { if (e.clipboardData?.files?.length) { e.preventDefault(); void handleUploadFiles(e.clipboardData.files); } }} placeholder={forkMode ? "Quick question" : mountedProject ? `Message /in ${mountedProject}` : "Message Pantheon"} className="relative z-10 w-full min-w-0 bg-transparent text-[16px] sm:text-sm px-1.5 py-2 focus:outline-none" />
          </div>
          {ghostSuffix && !sending && <button type="button" onMouseDown={(e) => e.preventDefault()} onClick={acceptFull} title="Accept suggestion (Right Arrow or Shift+Tab, Tab for next word)" aria-label="Accept suggestion" className="cr-press shrink-0 min-w-[40px] min-h-[40px] px-2 inline-flex items-center justify-center border border-[var(--hairline-strong)] bg-[var(--stone-2)] text-xs tabular-nums text-[var(--ink-secondary)] hover:text-[var(--oculus)] cursor-pointer">→</button>}
          <StreamStatusPill sending={sending} statusMsg={streamStatusMsg} phase={activePhase} />
          {sending ? (
            <Button variant="danger" onClick={() => { streamAbortRef.current?.abort(); showToast("Stopped stream"); }} title="Stop streaming" className="shrink-0 min-w-[40px] min-h-[40px] px-0"><X className="w-4 h-4" /></Button>
          ) : (
            <Button type="submit" variant="primary" disabled={!composer.trim() && !pendingAttachments.length} className="shrink-0 min-w-[40px] min-h-[40px] px-0"><ArrowUp className="w-4 h-4" /></Button>
          )}
        </form>
        {ghostSuffix && !sending && <div className="hidden sm:flex items-center justify-end px-2 text-xs tabular-nums text-[var(--ink-secondary)] whitespace-pre">Tab word   → accept   Esc dismiss</div>}
      </div>
    </div>
  );
}
