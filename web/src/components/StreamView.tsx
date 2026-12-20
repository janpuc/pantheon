import { memo, useCallback, useEffect, useMemo, useRef, useState, type ClipboardEvent, type FormEvent, type RefObject } from "react";
import { ArrowUp, Check, Copy, Download, FileText, Paperclip, X } from "lucide-react";
import { apiFetch, artifactDownloadUrl, authHeaders, formatApiError, isTransientStatus, readSSEStream, sleepAbortable, uploadArtifact, type ArtifactMeta, type AgentV2, type BlockedItemV2, type DispatchRef, type ForgeChange, type Project, type RunStep, type ToolTrace } from "../api";
import { agentDisplayName } from "../agents";
import { RunCardRow } from "./RunCardRow";
import { QuestionDock } from "./QuestionDock";
import { useGhostAutocomplete } from "../hooks/useGhostAutocomplete";
import { Markdown } from "../Markdown";
import { ChevronPulse, OculusBeam, OculusBeamText } from "../ui";
import { computeOutputTokensPerSec, extractArtifactRefs, formatFileSize, formatRouteBadge, type ChatMessage } from "../utils";
import { runCardEnded } from "../runCards";

const STICK_THRESHOLD_PX = 72;
const JUMP_THRESHOLD_PX = 140;
const COMPOSER_MAX_HEIGHT_PX = 128;

const SLASH_CHIPS: { label: string; fill?: string }[] = [
  { label: "/in", fill: "/in " },
  { label: "/out" },
  { label: "/model" },
  { label: "/quotas" },
  { label: "/space" },
  { label: "/keys" },
];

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
    <div className="inline-flex max-w-full items-center gap-2 rounded-lg border border-[var(--hairline)] bg-[var(--stone-1)] px-2.5 py-1 text-xs tabular-nums">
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
    <div className="cr-card-enter flex flex-col items-stretch min-w-0 max-w-full">
      {m.is_error ? (
        <div className="min-w-0 rounded-xl px-4 py-3 text-sm leading-relaxed border border-[#ef4444]/30 bg-[#ef4444]/[0.06] text-[var(--ink-primary)] break-words [overflow-wrap:anywhere]">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="min-w-0 font-medium text-[#b91c1c] dark:text-[#f87171] break-words [overflow-wrap:anywhere]">{m.text || "Model request failed"}</span>
            {m.error_retryable !== false && !sending && isLast && (
              <button type="button" onClick={() => onUndo(true)} title="Retry failed turn" className="cr-press inline-flex min-h-11 min-w-11 items-center justify-center rounded-lg border border-[#ef4444]/35 bg-[var(--stone-1)] px-3 text-xs font-semibold text-[#b91c1c] dark:text-[#f87171] cursor-pointer active:scale-[0.99]">Retry</button>
            )}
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
        <div className={`min-w-0 max-w-full rounded-xl px-4 py-3 text-sm leading-relaxed break-words [overflow-wrap:anywhere] ${m.role === "user" ? "border border-[var(--hairline)] bg-[#f0f0ed]/70 text-[#111319] dark:bg-[#111319] dark:text-[#f4f4f6]" : "border border-[var(--hairline)] bg-white text-[#111319] dark:bg-[#111319]/60 dark:text-[#e4e6eb]"}`}>
          {m.fork && <div className="text-xs tabular-nums text-[var(--amber)] mb-1">? quick question</div>}
          {m.attachments && m.attachments.length > 0 && (
            <div className="mb-2 flex flex-wrap gap-2">
              {m.attachments.map((art) => (
                <div key={art.id} className="flex min-w-0 max-w-full items-center gap-2 rounded-lg border border-[var(--hairline)] bg-[var(--stone-0)] p-2 text-xs">
                  {(art.content_type || art.mime_type || "").startsWith("image/") ? <img src={artifactDownloadUrl(art.download_url || art.id, true)} alt={art.filename} className="w-10 h-10 shrink-0 rounded object-cover border border-[var(--hairline)]" /> : <FileText className="w-4 h-4 shrink-0 opacity-75" />}
                  <div className="min-w-0 flex-1">
                    <div className="font-mono text-xs truncate">{art.filename}</div>
                    <div className="font-mono text-xs text-[var(--ink-secondary)]">{formatFileSize(art.size_bytes)}</div>
                  </div>
                  <a href={artifactDownloadUrl(art.download_url || art.id)} download={art.filename} className="cr-press inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg hover:bg-[var(--stone-2)]" title="Download file"><Download className="w-4 h-4" /></a>
                </div>
              ))}
            </div>
          )}
          {m.thinking && <details className="mb-2 text-xs text-[var(--ink-secondary)] min-w-0"><summary className="cursor-pointer min-h-6">Thought</summary><p className="mt-1 whitespace-pre-wrap break-words [overflow-wrap:anywhere]">{m.thinking}</p></details>}
          {m.role === "assistant" ? <Markdown content={m.text} streaming={m.streaming} /> : <div className="whitespace-pre-wrap break-words [overflow-wrap:anywhere]">{m.text}</div>}
          {refs.length > 0 && (
            <div className="mt-2.5 pt-2 border-t border-[var(--hairline)] flex flex-wrap gap-2">
              {refs.map((refId) => (
                <a key={refId} href={artifactDownloadUrl(refId)} download className="cr-press inline-flex min-h-11 items-center gap-1.5 rounded-lg text-xs font-mono px-3 border border-[var(--oculus)]/40 bg-[var(--oculus-dim)] text-[var(--oculus)] active:scale-[0.99]">
                  <Download className="w-3.5 h-3.5" /><span>Download artifact</span>
                </a>
              ))}
            </div>
          )}
          {m.tool_traces?.length ? <details className="mt-2 text-xs text-[var(--ink-secondary)]"><summary className="cursor-pointer">Tools</summary><ul className="mt-1 space-y-1">{m.tool_traces.map((tool, i) => <li key={i}>{tool.name === "execute_code" ? "Running script" : tool.name === "discover_apis" ? "Finding tools" : tool.name}</li>)}</ul></details> : null}
        </div>
      )}

      {m.role === "assistant" && !m.streaming && !m.is_error && (
        <div className="mt-1 flex min-w-0 flex-wrap items-center gap-x-1 gap-y-1 px-0.5 text-xs tabular-nums text-[var(--ink-secondary)]">
          {showRoute && (m.work_role || m.model) && <button type="button" onClick={() => hasMeta && setMetaOpen((v) => !v)} className={`${metaBtnCls} inline-flex min-h-10 items-center rounded px-1`} title={hasMeta ? "Tap to inspect token and latency details" : undefined}>{formatRouteBadge(wRole, m.model, m.route_reason)}</button>}
          {m.quota_warning && <span className="text-[var(--amber)] break-words [overflow-wrap:anywhere]">{m.quota_warning}</span>}
          {stats && <button type="button" onClick={() => hasMeta && setMetaOpen((v) => !v)} className={`${metaBtnCls} inline-flex min-h-10 items-center rounded px-1`} title={hasMeta ? "Tap to inspect token and latency details" : undefined}>{stats}</button>}
          {m.text.trim() && (
            <button type="button" onClick={() => { void navigator.clipboard?.writeText(m.text); setCopied(true); window.setTimeout(() => setCopied(false), 1500); }} className="cr-press inline-flex min-h-11 min-w-11 items-center justify-center gap-1 rounded-lg border border-[var(--hairline)] px-2 hover:text-[var(--ink-primary)] cursor-pointer active:scale-[0.99]" title="Copy response">
              {copied ? <Check className="w-3.5 h-3.5 text-[#059669] dark:text-[#34d399]" /> : <Copy className="w-3.5 h-3.5" />}<span>{copied ? "Copied" : "Copy"}</span>
            </button>
          )}
          {metaOpen && (
            <span className="inline-flex min-w-0 flex-wrap items-center gap-2 text-[var(--ink-secondary)]">
              {m.ttft_ms && m.ttft_ms > 0 ? <span>{(m.ttft_ms / 1000).toFixed(2)}s TTFT</span> : null}
              {(m.input_tokens || m.output_tokens) ? <span>{(m.input_tokens || 0) + (m.output_tokens || 0)} tok{m.cached_tokens ? ` (${m.cached_tokens} cached)` : ""}</span> : null}
              {m.cost_usd !== undefined && m.cost_usd > 0 && <span>${m.cost_usd.toFixed(4)}</span>}
            </span>
          )}
          {!sending && isLast && (
            <span className="ml-auto inline-flex items-center gap-1">
              <button onClick={() => onUndo(false)} title="Undo last turn" className="cr-press inline-flex min-h-11 min-w-11 items-center justify-center rounded-lg border border-[var(--hairline)] px-2 text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] cursor-pointer active:scale-[0.99]">Undo</button>
              <button onClick={() => onUndo(true)} title="Retry last turn" className="cr-press inline-flex min-h-11 min-w-11 items-center justify-center rounded-lg border border-[var(--oculus)]/35 px-2 text-[var(--oculus)] hover:underline cursor-pointer active:scale-[0.99]">Retry</button>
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
  project?: Project;
  projects: Project[];
  foregroundModel?: string;
  autocompleteEnabled: boolean;
  composerInputRef: RefObject<HTMLInputElement | HTMLTextAreaElement | null>;
  onOpenSpaceActions?: () => void;
  onOpenPeek: (question?: string) => void;
  onRefresh: () => Promise<void>;
  onTurnSettled: (projectId: string) => void;
  forgeChanges: ForgeChange[];
  activeSteps: Record<string, RunStep>;
  agents: AgentV2[];
  question?: BlockedItemV2;
  firstQuestion?: BlockedItemV2;
  onQuestion: (id: string) => void;
  onAnswer: (item: BlockedItemV2, value: string) => Promise<void>;
  onOpenAgent: (id: string) => void;
  onNavigate: (target: { space_id?: string; run_id?: string }) => void;
  onCommand: (text: string) => boolean;
  showToast: (msg: string) => void;
}

export default function StreamView({
  messages, setMessages, mountedProject, project, projects, foregroundModel, autocompleteEnabled,
  composerInputRef, onOpenSpaceActions, onOpenPeek, onRefresh, onTurnSettled, forgeChanges, activeSteps, agents, question, firstQuestion, onQuestion, onAnswer, onOpenAgent, onNavigate, onCommand, showToast,
}: StreamViewProps) {
  const [composer, setComposer] = useState("");
  const [forkMode, setForkMode] = useState(false);
  const [sending, setSending] = useState(false);
  const [streamStatusMsg, setStreamStatusMsg] = useState("");
  const [pendingAttachments, setPendingAttachments] = useState<ArtifactMeta[]>([]);
  const [uploadingFiles, setUploadingFiles] = useState(false);
  const [uploadingNames, setUploadingNames] = useState<string[]>([]);
  const [dragOver, setDragOver] = useState(false);
  const [showJumpToLatest, setShowJumpToLatest] = useState(false);
  const streamAbortRef = useRef<AbortController | null>(null);
  const transcript = useRef<HTMLDivElement | null>(null);
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const stickToBottomRef = useRef(true);
  const cardStops = () => Array.from(transcript.current?.querySelectorAll<HTMLElement>("[data-run-card] > button, [data-live-card]") || []).reverse();
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  const composerHistory = useMemo(() => messages.filter((m) => m.role === "user" && m.text.trim()).map((m) => m.text), [messages]);
  const projectIds = useMemo(() => [...projects.map((p) => p.id), ...agents.map((a) => agentDisplayName(a)).filter(Boolean)], [projects, agents]);

  const { ghostSuffix, dismissGhost, handleChange, handleKeyDown, acceptFull, syncPrev } = useGhostAutocomplete({
    enabled: autocompleteEnabled, sending, mountedProject, forkMode, setForkMode, composer, setComposer, composerInputRef, composerHistory, projectIds,
  });

  useEffect(() => { if (!autocompleteEnabled) dismissGhost(); }, [autocompleteEnabled, dismissGhost]);

  const scrollToBottom = useCallback(() => {
    const el = transcript.current;
    if (!el) return;
    el.scrollTop = el.scrollHeight;
  }, []);

  const handleTranscriptScroll = useCallback(() => {
    const el = transcript.current;
    if (!el) return;
    const distance = el.scrollHeight - el.scrollTop - el.clientHeight;
    stickToBottomRef.current = distance < STICK_THRESHOLD_PX;
    setShowJumpToLatest(distance > JUMP_THRESHOLD_PX);
  }, []);

  const jumpToLatest = useCallback(() => {
    stickToBottomRef.current = true;
    setShowJumpToLatest(false);
    scrollToBottom();
    window.requestAnimationFrame(scrollToBottom);
  }, [scrollToBottom]);

  const lastMessage = messages[messages.length - 1];
  const lastTextLen = lastMessage ? lastMessage.text.length + (lastMessage.thinking?.length || 0) : 0;

  useEffect(() => {
    if (!stickToBottomRef.current) return;
    scrollToBottom();
    const raf = window.requestAnimationFrame(scrollToBottom);
    return () => window.cancelAnimationFrame(raf);
  }, [messages.length, lastTextLen, scrollToBottom]);

  useEffect(() => {
    stickToBottomRef.current = true;
    setShowJumpToLatest(false);
    scrollToBottom();
  }, [mountedProject, scrollToBottom]);

  useEffect(() => {
    const el = textareaRef.current;
    if (!el) return;
    el.style.height = "auto";
    el.style.height = `${Math.min(el.scrollHeight, COMPOSER_MAX_HEIGHT_PX)}px`;
  }, [composer]);

  const setComposerRef = useCallback((node: HTMLTextAreaElement | null) => {
    textareaRef.current = node;
    const target = composerInputRef as { current: HTMLElement | null };
    if (node) target.current = node;
    else if (target.current instanceof HTMLElement && target.current.tagName === "TEXTAREA") target.current = null;
  }, [composerInputRef]);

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
            if (["thought", "delta", "tool_start", "tool_result", "dispatch", "navigate", "done"].includes(ev)) { received = true; if (ev !== "tool_result") setStreamStatusMsg(""); }
            if (ev === "done" || ev === "error") { sawTerminal = true; setStreamStatusMsg(""); }
            if (ev === "navigate") {
              onNavigate({ space_id: typeof p.space_id === "string" ? p.space_id : undefined, run_id: typeof p.run_id === "string" ? p.run_id : undefined });
              return;
            }
            if (ev === "dispatch") {
              const d = p as unknown as DispatchRef;
              if (d.run_id) setMessages((prev) => prev.some((m) => m.run?.runId === d.run_id) ? prev : [...prev, {
                id: `run-${d.run_id}`, role: "run", text: "", run: {
                  runId: d.run_id, spaceId: d.space_id || mountedProject, state: "started", text: d.title || "",
                  startedAt: new Date().toISOString(), forks: [], changeId: d.change_id, displayId: d.display_id,
                },
              }]);
              return;
            }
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
      // Navigation can switch the visible chat before the sending chat settles.
      window.setTimeout(() => onTurnSettled(mountedProject), 0);
    }
  }, [composer, pendingAttachments, sending, syncPrev, dismissGhost, forkMode, onOpenPeek, setMessages, mountedProject, foregroundModel, onTurnSettled, onCommand, onNavigate]);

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

  const activePhase = useMemo(() => {
    if (!sending) return "";
    const last = [...messages].reverse().find((m) => m.role === "assistant");
    if (!last) return "Thinking";
    return last.text.trim() ? "Writing" : last.tool_traces?.length ? "Running tools" : last.thinking?.trim() ? "Thinking" : "Recalling";
  }, [sending, messages]);

  const changeFor = useCallback((changeId?: string, runId?: string) => forgeChanges.find((c) => (changeId && c.id === changeId) || (runId && c.run_id === runId)), [forgeChanges]);
  const lastTurnIdx = messages.reduce((last, m, i) => (m.role === "run" ? last : i), -1);
  const newestFinished = [...messages].reverse().find((m) => m.run && runCardEnded(m.run.state))?.id;

  const prevAsstMeta = useMemo(() => {
    let model: string | undefined;
    let role: string | undefined;
    return messages.map((m) => { const prev = { model, role }; if (m.role === "assistant") { model = m.model; role = m.work_role || "chat"; } return prev; });
  }, [messages]);

  return (
    <div
      className="relative max-w-3xl mx-auto h-full w-full flex flex-col px-3 sm:px-6 pt-3 min-h-0 min-w-0"
      onDragOver={(e) => { e.preventDefault(); setDragOver(true); }}
      onDragLeave={(e) => { if (e.currentTarget === e.target) setDragOver(false); }}
      onDrop={(e) => { e.preventDefault(); setDragOver(false); if (e.dataTransfer?.files?.length) void handleUploadFiles(e.dataTransfer.files); }}
    >
      {dragOver && (
        <div className="fixed inset-0 z-50 bg-[var(--oculus-dim)] border-2 border-dashed border-[var(--oculus)] flex items-center justify-center pointer-events-none">
          <div className="basalt-rim bg-[var(--stone-1)] px-6 py-4 shadow-2xl border border-[var(--oculus)]/50 text-center space-y-1 min-w-0 max-w-[90vw]">
            <Paperclip className="w-6 h-6 mx-auto text-[var(--oculus)]" />
            <p className="text-sm font-semibold">Drop files to upload to Pantheon</p>
            <p className="text-xs text-zinc-500">Attached immediately as downloadable artifacts (up to 50 MiB)</p>
          </div>
        </div>
      )}

      {(project?.live_url || onOpenSpaceActions) && (
        <div className="mb-2 flex min-w-0 items-center gap-2">
          {project?.live_url && <a className="min-w-0 flex-1 truncate py-2 text-xs text-[var(--oculus)]" href={project.live_url} target="_blank" rel="noreferrer">
            <span className="mr-1.5 inline-block h-1.5 w-1.5 align-middle rounded-full bg-[var(--oculus)]" />{project.live_url}
          </a>}
          {onOpenSpaceActions && <button type="button" onClick={onOpenSpaceActions} aria-label="Space actions" className="cr-press ml-auto inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg border border-[var(--hairline)] text-xs text-[var(--ink-secondary)] cursor-pointer active:scale-[0.99]">Φ</button>}
        </div>
      )}
      <div ref={transcript} onScroll={handleTranscriptScroll} className="flex-1 min-h-0 cr-scroll space-y-3.5 pb-4 min-w-0" onKeyDown={(e) => {
        if (e.key !== "Tab" && e.key !== "Escape") return;
        const stops = cardStops();
        const current = stops.indexOf(e.target as HTMLElement);
        if (current < 0) return;
        e.preventDefault();
        (e.key === "Escape" ? textareaRef.current : stops[current + (e.shiftKey ? -1 : 1)] || textareaRef.current)?.focus();
      }}>
        {messages.length === 0 && !mountedProject && (
          <div className="grid min-h-full place-content-center text-[var(--oculus)]">
            <OculusBeam variant="shaft" tone="oculus" label="Pantheon" />
          </div>
        )}
        {messages.map((m, idx) => m.liveURL ? (
          <a key={m.id} href={m.liveURL} target="_blank" rel="noreferrer" className="block min-w-0 truncate rounded-lg px-4 py-2 text-sm text-[var(--oculus)]" data-live-card>● {m.text}</a>
        ) : m.run ? (
          <RunCardRow key={m.id} card={m.run} change={changeFor(m.run.changeId, m.run.runId)} step={activeSteps[m.run.runId]} showPreview={newestFinished === m.id} onOpen={onOpenAgent} />
        ) : (
          <StreamMessageRow key={m.id} message={m} prevAsstModel={prevAsstMeta[idx].model} prevAsstRole={prevAsstMeta[idx].role} isLast={idx === lastTurnIdx} sending={sending} onUndo={handleUndo} />
        ))}
      </div>

      <div className="relative shrink-0">
        {showJumpToLatest && (
          <button type="button" onClick={jumpToLatest} aria-label="Jump to latest message" className="cr-press absolute -top-14 right-1 z-20 inline-flex min-h-11 items-center gap-1.5 rounded-full border border-[var(--hairline-strong)] bg-[var(--stone-1)] px-3.5 text-xs font-medium text-[var(--ink-secondary)] shadow-lg cursor-pointer active:scale-[0.98]">
            <ArrowUp className="h-3.5 w-3.5" /><span>Jump to latest</span>
          </button>
        )}
      </div>

      <div className="cr-safe-bottom-kb shrink-0 border-t border-[var(--hairline)] bg-[var(--stone-0)]/95 pt-2 space-y-2 min-w-0">
        {firstQuestion && <QuestionDock key={question?.id || firstQuestion.id} item={question || firstQuestion} open={Boolean(question)}
          onOpen={() => onQuestion(firstQuestion.id)} onClose={() => { onQuestion(""); window.requestAnimationFrame(() => textareaRef.current?.focus()); }}
          onAnswer={onAnswer} />}
        {(pendingAttachments.length > 0 || uploadingFiles) && (
          <div className="flex flex-wrap items-center gap-2 px-1 min-w-0">
            {uploadingFiles && (uploadingNames.length ? uploadingNames : ["file"]).map((fname, idx) => (
              <span key={`up-${idx}-${fname}`} className="inline-flex min-w-0 items-center gap-1.5 rounded-lg border border-[var(--oculus)]/30 bg-[var(--oculus-dim)] px-2 py-1 text-xs tabular-nums text-[var(--oculus)]">
                <span>{`[#${pendingAttachments.length + idx + 1}`}</span><ChevronPulse tone="oculus" /><span className="max-w-40 truncate">{`${fname}]`}</span>
              </span>
            ))}
            {pendingAttachments.map((art) => (
              <div key={art.id} className="inline-flex min-w-0 items-center gap-2 rounded-lg border border-[var(--hairline-strong)] bg-[var(--stone-1)] px-2.5 py-1 text-xs tabular-nums">
                {(art.content_type || art.mime_type || "").startsWith("image/") ? <img src={artifactDownloadUrl(art.download_url || art.id, true)} alt={art.filename} className="h-5 w-5 shrink-0 rounded object-cover" /> : <FileText className="h-3.5 w-3.5 shrink-0 text-[var(--oculus)]" />}
                <span className="max-w-36 truncate">{art.filename}</span>
                <span className="text-xs text-[var(--ink-muted)]">{formatFileSize(art.size_bytes)}</span>
                <button type="button" onClick={() => setPendingAttachments((p) => p.filter((x) => x.id !== art.id))} className="inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg text-[var(--ink-secondary)] hover:text-[var(--crimson)] cursor-pointer" title="Remove attachment"><X className="h-3.5 w-3.5" /></button>
              </div>
            ))}
          </div>
        )}

        {composer.startsWith("/") && !question && (
          <div className="flex min-w-0 gap-1.5 overflow-x-auto overscroll-x-contain px-0.5 pb-0.5">
            {SLASH_CHIPS.filter((chip) => chip.label.startsWith(composer.trim())).map((chip) => (
              <button key={chip.label} type="button" onClick={() => {
                if (chip.fill) { syncPrev(chip.fill); setComposer(chip.fill); textareaRef.current?.focus(); return; }
                const command = `${chip.label} `;
                syncPrev(command);
                setComposer("");
                if (!onCommand(chip.label)) { syncPrev(command); setComposer(command); textareaRef.current?.focus(); }
              }}
                className="cr-press inline-flex min-h-11 shrink-0 items-center justify-center rounded-full border border-[var(--hairline-strong)] bg-[var(--stone-1)] px-3.5 font-mono text-xs text-[var(--ink-secondary)] cursor-pointer hover:text-[var(--oculus)] active:scale-[0.99]">
                {chip.label}
              </button>
            ))}
          </div>
        )}

        {(sending || uploadingFiles) && (
          <div className="flex min-w-0 items-center gap-2 px-1">
            <StreamStatusPill sending={sending || uploadingFiles} statusMsg={uploadingFiles ? `Uploading ${uploadingNames[0] || "file"}` : streamStatusMsg} phase={activePhase} />
          </div>
        )}

        <form onSubmit={(e: FormEvent) => { e.preventDefault(); void sendPrompt(); }} className={`${question ? "hidden" : "flex"} relative min-w-0 items-end gap-1.5 overflow-hidden rounded-xl border bg-[var(--stone-1)] p-1.5 transition-colors duration-150 ${(sending && streamStatusMsg) || forkMode ? "border-amber-500/55" : sending ? "border-[var(--oculus)]/55" : "border-[var(--hairline)]"}`}>
          {(sending || uploadingFiles) && <OculusBeam variant="hairline" tone={sending && streamStatusMsg ? "amber" : "oculus"} thickness={2} className="absolute inset-x-0 top-0 z-20" />}
          <input ref={fileInputRef} type="file" multiple className="hidden" onChange={(e) => { if (e.target.files?.length) { void handleUploadFiles(e.target.files); e.target.value = ""; } }} />
          <button type="button" onClick={() => fileInputRef.current?.click()} title="Attach files or camera photo (or drag and drop, or paste)" aria-label="Attach files" className="cr-press inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg text-[var(--ink-secondary)] hover:bg-[var(--stone-2)] hover:text-[var(--ink-primary)] cursor-pointer"><Paperclip className="h-4 w-4" /></button>
          <button type="button" onClick={() => setForkMode((f) => { if (!f) textareaRef.current?.focus(); return !f; })} title="Side question" aria-label="Ask a side question" className={`cr-press inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg text-sm font-semibold tabular-nums cursor-pointer ${forkMode ? "border border-amber-500/35 bg-amber-500/15 text-[var(--amber)]" : "text-[var(--ink-secondary)] hover:bg-[var(--stone-2)]"}`}>?</button>
          <div className="relative flex min-w-0 flex-1 items-end">
            {ghostSuffix && !composer.includes("\n") && (
              <div aria-hidden="true" className="pointer-events-none absolute inset-0 flex items-start overflow-hidden whitespace-pre px-2 py-2.5 text-[16px] leading-relaxed select-none sm:text-sm">
                <span className="invisible">{composer}</span><span className="truncate text-[var(--ink-secondary)] opacity-55">{ghostSuffix}</span>
              </div>
            )}
            <textarea ref={setComposerRef} rows={1} value={composer} onChange={(e) => handleChange(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) { e.preventDefault(); void sendPrompt(); return; }
                if (e.key === "Tab" && !e.shiftKey && firstQuestion) { e.preventDefault(); onQuestion(firstQuestion.id); return; }
                if (e.key === "Tab" && !e.shiftKey && (composer.trim() === "" || !ghostSuffix)) {
                  const card = cardStops()[0];
                  if (card) { e.preventDefault(); card.focus(); return; }
                }
                handleKeyDown(e);
              }}
              onPaste={(e: ClipboardEvent) => { if (e.clipboardData?.files?.length) { e.preventDefault(); void handleUploadFiles(e.clipboardData.files); } }}
              placeholder={forkMode ? "Quick question" : mountedProject ? `Message ${project?.name || mountedProject}` : "Message Pantheon"}
              aria-label="Message Pantheon"
              className="relative z-10 max-h-32 w-full min-w-0 resize-none break-words bg-transparent px-2 py-2.5 text-[16px] leading-relaxed focus:outline-none sm:text-sm" />
          </div>
          {ghostSuffix && !sending && !composer.includes("\n") && <button type="button" onMouseDown={(e) => e.preventDefault()} onClick={acceptFull} title="Accept suggestion" aria-label="Accept suggestion" className="cr-press inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg border border-[var(--hairline-strong)] bg-[var(--stone-2)] px-2 text-xs tabular-nums text-[var(--ink-secondary)] hover:text-[var(--oculus)] cursor-pointer">→</button>}
          {sending ? (
            <button type="button" onClick={() => { streamAbortRef.current?.abort(); showToast("Stopped stream"); }} title="Stop streaming" aria-label="Stop streaming" className="cr-press inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg border border-[var(--crimson)]/40 bg-[var(--crimson)]/10 text-[var(--crimson)] cursor-pointer active:scale-[0.99]"><X className="h-4 w-4" /></button>
          ) : (
            <button type="submit" disabled={!composer.trim() && !pendingAttachments.length} title="Send" aria-label="Send" className="cr-press inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg bg-[var(--oculus)] font-semibold text-[var(--oculus-ink)] cursor-pointer active:scale-[0.99] disabled:cursor-not-allowed disabled:opacity-45"><ArrowUp className="h-4 w-4" /></button>
          )}
        </form>
      </div>
    </div>
  );
}
