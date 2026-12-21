import { useCallback, useEffect, useLayoutEffect, useRef, useState, type FormEvent, type SetStateAction } from "react";
import { Check, ChevronDown, ChevronRight, Gauge, Keyboard, LogOut, Moon, RefreshCw, SlidersHorizontal, Sparkles, Sun } from "lucide-react";
import { answerBlockedV2, apiFetch, fetchSnapshotV2, formatApiError, guardOverride, listForgeChanges, onUnauthorized, setSavedToken, subscribeEventsV2, subscribeRealtime, type AgentV2, type AuthInfo, type BlockedItemV2, type ForgeChange, type PreviewV2, type Project, type RealtimePulse, type StatusResponse, type StreamEventRecord, type V2Event } from "./api";
import { agentDisplayName, agentStatusTone, applyAgentEvent, applyBlockedEvent, applyPreviewEvent, applyProjectEvent, authoritativeLiveURL, formatAgentElapsed, isAgentActive, orderedLiveAgents } from "./agents";
import { clearActiveE2EEKey } from "./auth/passkey";
import AgentDiveView from "./components/AgentDiveView";
import PeekDialog from "./components/PeekDialog";
import QuotasDrawer from "./components/QuotasDrawer";
import { SignInScreen } from "./components/SignInScreen";
import SpaceActionsSheet from "./components/SpaceActionsSheet";
import SpaceSheet from "./components/SpaceSheet";
import StreamView from "./components/StreamView";
import { isTouchPrimary, useThemeColorSync, useVisualViewport } from "./hooks/useVisualViewport";
import { foldRunCards, orderRunCards } from "./runCards";
import { loadLocalSnapshot, saveLocalSnapshot } from "./sync/localStore";
import { buildGroupedModelOptions, Dialog, OculusBeam, shortModelName, Toast, type SelectOption } from "./ui";
import { type ChatMessage } from "./utils";

type Sheet = "Spaces" | "SpaceActions" | "Model" | "Quotas" | "Keys" | "Settings" | "Question";
const row = "w-full min-h-12 px-3.5 py-2.5 text-left rounded-xl hover:bg-[var(--stone-2)] focus:bg-[var(--stone-2)] cursor-pointer transition-colors";
const FAILED_CHANGE_STATUSES = new Set(["failed", "abandoned", "declined"]);

// quotaHealth finds the lowest remaining quota across the configured pools.
function quotaHealth(status: StatusResponse | null): { pct?: number; tone: string; textTone: string } {
  const pcts: number[] = [];
  for (const quota of status?.quotas || []) {
    if (quota.status === "unconfigured") continue;
    const windows = quota.windows || [];
    const pct = quota.effective_remaining_pct ?? (windows.length ? Math.min(...windows.map((w) => w.remaining_pct)) : undefined);
    if (typeof pct === "number" && Number.isFinite(pct)) pcts.push(pct);
  }
  if (!pcts.length) return { pct: undefined, tone: "bg-[var(--ink-muted)]", textTone: "text-[var(--ink-secondary)]" };
  const pct = Math.min(...pcts);
  if (pct < 15) return { pct, tone: "bg-[var(--crimson)]", textTone: "text-[var(--crimson)]" };
  if (pct < 40) return { pct, tone: "bg-[var(--amber)]", textTone: "text-[var(--amber)]" };
  return { pct, tone: "bg-emerald-500", textTone: "text-emerald-700 dark:text-emerald-400" };
}

// groupModelOptions keeps buildGroupedModelOptions order while exposing groups.
function groupModelOptions(options: SelectOption[]): Array<{ label: string; items: SelectOption[] }> {
  const groups: Array<{ label: string; items: SelectOption[] }> = [];
  const index = new Map<string, number>();
  for (const option of options) {
    const label = option.group || "Gateway API";
    const pos = index.get(label);
    if (pos === undefined) {
      index.set(label, groups.length);
      groups.push({ label, items: [option] });
    } else {
      groups[pos].items.push(option);
    }
  }
  return groups;
}

function mapStreamEvents(stored: StreamEventRecord[]): ChatMessage[] {
  const events = orderRunCards(stored);
  const cards = new Map(Array.from(foldRunCards(events).values()).map((entry) => [entry.firstEventId, entry.card]));
  return events.flatMap((e): ChatMessage[] => {
    const p = e.payload;
    if (e.kind === "run_card") {
      if (p.state === "live" && p.url) return [{ id: e.id, role: "run", text: p.text || "Live", liveURL: p.url }];
      const run = cards.get(e.id);
      return run ? [{ id: `run-${run.runId}`, role: "run", text: "", run }] : [];
    }
    if (e.kind !== "user_msg" && e.kind !== "assistant_msg") return [];
    return [{
      id: e.id, role: e.kind === "user_msg" ? "user" : "assistant", text: p.text || "", project_id: e.project_id,
      thinking: p.thinking, work_role: p.role, model: p.model, route_reason: p.route_reason, quota_warning: p.quota_warning,
      input_tokens: p.input_tokens, cached_tokens: p.cached_tokens, output_tokens: p.output_tokens, cost_usd: p.cost_usd,
      ttft_ms: p.ttft_ms, duration_ms: p.duration_ms, tokens_per_sec: p.tokens_per_sec, tool_traces: p.tool_traces, attachments: p.attachments,
    }];
  });
}

export default function App() {
  const [auth, setAuth] = useState<AuthInfo | null>(null);
  const [token, setToken] = useState("");
  const [authError, setAuthError] = useState("");
  const [dark, setDark] = useState(() => localStorage.getItem("pantheon_theme") !== "light");
  const [ghost, setGhost] = useState(() => localStorage.getItem("pantheon_autocomplete") !== "false");
  const [status, setStatus] = useState<StatusResponse | null>(null);
  const [projects, setProjects] = useState<Project[]>([]);
  const [agents, setAgents] = useState<AgentV2[]>([]);
  const [blocked, setBlocked] = useState<BlockedItemV2[]>([]);
  const [previews, setPreviews] = useState<PreviewV2[]>([]);
  const [events, setEvents] = useState<V2Event[]>([]);
  const [changes, setChanges] = useState<ForgeChange[]>([]);
  const [threads, setThreads] = useState<Record<string, ChatMessage[]>>({});
  const [space, setSpace] = useState("");
  const [previousSpace, setPreviousSpace] = useState("");
  const [agentStack, setAgentStack] = useState<string[]>([]);
  const agentID = agentStack.at(-1) || "";
  const [sheet, setSheet] = useState<Sheet | null>(null);
  const [creatingSpace, setCreatingSpace] = useState(false);
  const [peek, setPeek] = useState("");
  const [questionID, setQuestionID] = useState("");
  const [connected, setConnected] = useState(false);
  const [toast, setToast] = useState("");
  const [refreshing, setRefreshing] = useState(false);
  const [updateVersion, setUpdateVersion] = useState("");
  const [agentSyncTick, setAgentSyncTick] = useState(0);
  const composer = useRef<HTMLInputElement | HTMLTextAreaElement | null>(null);
  const spaceRef = useRef(space);
  const toastTimer = useRef(0);
  const initialVersionRef = useRef("");
  const threadRevision = useRef<Record<string, number>>({});
  const statusRevision = useRef(0);
  const activeTurnIdRef = useRef("");
  spaceRef.current = space;

  useVisualViewport();
  useThemeColorSync(dark);

  const showToast = useCallback((text: string) => {
    setToast(text);
    window.clearTimeout(toastTimer.current);
    toastTimer.current = window.setTimeout(() => setToast(""), 3000);
  }, []);
  useEffect(() => {
    document.documentElement.classList.toggle("dark", dark);
    localStorage.setItem("pantheon_theme", dark ? "dark" : "light");
  }, [dark]);

  const getAuth = useCallback(async () => {
    const next = await apiFetch<AuthInfo>("/api/v1/auth/me");
    setAuth(next);
    return next;
  }, []);
  useEffect(() => {
    void getAuth().catch(() => setAuth({ mode: "token", authenticated: Boolean(localStorage.getItem("pantheon_bearer_token")), login_url: "" }));
    return onUnauthorized(() => void getAuth().catch(() => {}));
  }, [getAuth]);
  async function signIn(e: FormEvent) {
    e.preventDefault();
    setSavedToken(token.trim());
    try {
      if ((await getAuth()).authenticated) { setAuthError(""); return; }
    } catch { /* show a token error below */ }
    setSavedToken("");
    setAuthError("Could not sign in with that token");
  }

  const applyThread = useCallback((id: string, value: SetStateAction<ChatMessage[]>) => {
    setThreads((prev) => ({ ...prev, [id]: typeof value === "function" ? value(prev[id] || []) : value }));
  }, []);
  const setMessages = useCallback((value: SetStateAction<ChatMessage[]>) => applyThread(space, value), [applyThread, space]);
  const refreshThread = useCallback(async (id = spaceRef.current) => {
    const revision = (threadRevision.current[id] || 0) + 1;
    threadRevision.current[id] = revision;
    try {
      const res = await apiFetch<{ events: StreamEventRecord[] }>(`/api/v1/stream/events?project_id=${encodeURIComponent(id)}`);
      if (threadRevision.current[id] !== revision) return;
      if (!id) void saveLocalSnapshot({ events: res.events || [], updatedAt: Date.now() });
      const next = mapStreamEvents(res.events || []);
      applyThread(id, (prev) => {
        if (!prev.some((m) => m.streaming)) return next;
        const byID = new Map(next.filter((m) => m.role === "run").map((m) => [m.id, m]));
        const merged = prev.map((m) => { const match = byID.get(m.id); byID.delete(m.id); return match || m; });
        return [...merged, ...byID.values()];
      });
    } catch { /* keep the last conversation while offline */ }
  }, [applyThread]);

  const refresh = useCallback(async () => {
    const rev = ++statusRevision.current;
    await Promise.allSettled([
      apiFetch<StatusResponse>("/api/v1/status").then((next) => {
        if (statusRevision.current !== rev) return;
        if (next.version) {
          if (!initialVersionRef.current) initialVersionRef.current = next.version;
          else if (initialVersionRef.current !== next.version) setUpdateVersion(next.version);
        }
        setStatus(next);
        return saveLocalSnapshot({ status: next });
      }),
      apiFetch<{ projects: Project[] }>("/api/v1/projects").then((next) => { setProjects(next.projects || []); return saveLocalSnapshot({ spaces: next.projects || [] }); }),
      listForgeChanges().then((next) => { setChanges(next); return saveLocalSnapshot({ forgeChanges: next }); }),
      refreshThread(),
    ]);
  }, [refreshThread]);

  const applyRemoteLivePulse = useCallback((pulse: RealtimePulse) => {
    if (!pulse.turn_id || (pulse.client_turn_id && pulse.client_turn_id === activeTurnIdRef.current)) return;
    const pid = pulse.project_id || "";
    const msgId = `live-${pulse.turn_id}`;
    const ev = pulse.event || "";
    const d = pulse.data || {};
    applyThread(pid, (prev) => {
      const idx = prev.findIndex((m) => m.id === msgId);
      const ensureMsg = (): ChatMessage[] => {
        if (idx >= 0) return prev;
        const userText = typeof d.message === "string" ? d.message : "";
        const added: ChatMessage[] = [];
        if (userText && !prev.some((m) => m.id === `live-u-${pulse.turn_id}`)) {
          added.push({ id: `live-u-${pulse.turn_id}`, role: "user", text: userText, project_id: pid });
        }
        added.push({
          id: msgId, role: "assistant", text: "", project_id: pid,
          model: typeof d.model === "string" ? d.model : undefined,
          work_role: typeof d.role === "string" ? d.role : undefined,
          streaming: true, started_at: Date.now(),
        });
        return [...prev, ...added];
      };
      const base = ensureMsg();
      const targetIdx = base.findIndex((m) => m.id === msgId);
      if (targetIdx < 0) return base;
      const cur = base[targetIdx];
      let next: ChatMessage = cur;
      switch (ev) {
        case "start":
          next = { ...cur, model: typeof d.model === "string" ? d.model : cur.model, work_role: typeof d.role === "string" ? d.role : cur.work_role, streaming: true };
          break;
        case "thought":
          next = { ...cur, thinking: (cur.thinking || "") + String(d.text || ""), streaming: true };
          break;
        case "delta":
          next = { ...cur, text: cur.text + String(d.text || ""), streaming: true };
          break;
        case "tool_start":
          next = { ...cur, tool_traces: [...(cur.tool_traces || []), { name: String(d.tool_name || ""), arguments: d.args, output: "" }], streaming: true };
          break;
        case "tool_result": {
          const tcName = String(d.tool_name || "");
          const traces = [...(cur.tool_traces || [])];
          for (let i = traces.length - 1; i >= 0; i--) {
            if (traces[i].name === tcName && !traces[i].output) {
              traces[i] = { ...traces[i], output: String(d.result || "done"), duration_ms: typeof d.duration_ms === "number" ? d.duration_ms : undefined, is_error: Boolean(d.is_error) };
              break;
            }
          }
          next = { ...cur, tool_traces: traces, streaming: true };
          break;
        }
        case "done":
          next = { ...cur, text: typeof d.text === "string" && d.text ? d.text : cur.text, streaming: false };
          break;
        case "error":
          next = { ...cur, text: String(d.error || "Model request failed"), is_error: true, streaming: false };
          break;
        default:
          return base;
      }
      const copy = [...base];
      copy[targetIdx] = next;
      return copy;
    });
    if (ev === "done" || ev === "error") {
      window.setTimeout(() => { void refreshThread(pid); }, 150);
    }
  }, [applyThread, refreshThread]);

  useEffect(() => {
    if (!auth?.authenticated) return;
    let stopped = false;
    let unsubscribe: (() => void) | undefined;
    let timer = 0;
    void (async () => {
      const saved = await loadLocalSnapshot();
      if (stopped) return;
      if (saved) {
        setProjects(saved.spaces); setChanges(saved.forgeChanges); setStatus(saved.status);
        applyThread("", mapStreamEvents(saved.events));
      }
      void refresh();
      const snap = await fetchSnapshotV2().catch(() => null);
      if (stopped) return;
      if (snap) {
        setProjects(snap.spaces || []); setAgents(snap.agents || []); setBlocked(snap.blocked || []); setPreviews(snap.previews || []);
      }
      unsubscribe = subscribeEventsV2(snap?.watermark_seq || 0, { onEvent: (ev) => {
        setEvents((prev) => [...prev.slice(-199), ev]);
        if (ev.kind.startsWith("agent.")) setAgents((prev) => applyAgentEvent(prev, ev));
        if (ev.kind.startsWith("blocked.")) setBlocked((prev) => applyBlockedEvent(prev, ev));
        if (ev.kind.startsWith("preview.")) setPreviews((prev) => applyPreviewEvent(prev, ev));
        if (ev.kind.startsWith("space.")) setProjects((prev) => applyProjectEvent(prev, ev));
      } });
    })();
    const queueRefresh = () => { if (!timer) timer = window.setTimeout(() => { timer = 0; void refresh(); }, 180); };
    const stopRealtime = subscribeRealtime((pulse) => {
      if (pulse.kind === "stream_live") {
        applyRemoteLivePulse(pulse);
      } else if (pulse.kind === "stream_event") {
        if ((pulse.project_id || "") === spaceRef.current) void refreshThread();
      } else if (["project_updated", "forge_updated", "run_updated", "run_step"].includes(pulse.kind)) {
        if (pulse.kind === "run_step" || pulse.kind === "run_updated") {
          setAgentSyncTick((n) => n + 1);
        }
        queueRefresh();
      }
    }, (online) => { setConnected(online); if (online) queueRefresh(); });
    const onVisible = () => {
      if (document.visibilityState === "visible") queueRefresh();
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      stopped = true;
      unsubscribe?.();
      stopRealtime();
      document.removeEventListener("visibilitychange", onVisible);
      window.clearTimeout(timer);
    };
  }, [auth?.authenticated, applyThread, applyRemoteLivePulse, refresh, refreshThread]);
  useEffect(() => { if (auth?.authenticated) void refreshThread(space); }, [auth?.authenticated, space, refreshThread]);

  const focusComposer = useCallback(() => {
    if (isTouchPrimary()) return;
    window.requestAnimationFrame(() => composer.current?.focus());
  }, []);

  const openSpace = useCallback((id: string) => {
    if (id !== spaceRef.current) {
      setPreviousSpace(spaceRef.current);
      spaceRef.current = id;
    }
    setSpace(id); setAgentStack([]); setQuestionID(""); setSheet(null);
    focusComposer();
  }, [focusComposer]);
  const openAgent = useCallback((id: string) => { setAgentStack([id]); setSheet(null); }, []);
  const openHelper = (id: string) => setAgentStack((stack) => [...stack, id]);
  const backFromAgent = useCallback(() => {
    setAgentStack((stack) => stack.slice(0, -1));
    focusComposer();
  }, [focusComposer]);
  const closeSheet = () => setSheet(null);
  const questions = blocked.filter((item) => !space || !item.space_id || item.space_id === space)
    .sort((a, b) => a.opened_at.localeCompare(b.opened_at));
  const question = questions.find((item) => item.id === questionID);
  useLayoutEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k" && sheet !== "Question") {
        e.preventDefault(); setCreatingSpace(false); setSheet("Spaces"); return;
      }
      if (e.defaultPrevented || e.key !== "Escape") return;
      if (sheet === "Question") return;
      if (sheet) setSheet(null);
      else if (agentID) backFromAgent();
      else if (questionID) setQuestionID("");
      else return;
      e.preventDefault();
      focusComposer();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [agentID, backFromAgent, focusComposer, questionID, sheet]);

  const submitAnswer = async (item: BlockedItemV2, value: string) => {
    if (item.kind === "irreversible") {
      await guardOverride({ space_id: item.space_id, agent_id: item.agent_id || "", blocked_id: item.id, command: item.command || "", rule: item.rule || "", reason: value });
    } else await answerBlockedV2(item.id, value);
    setBlocked((prev) => prev.filter((b) => b.id !== item.id));
    setQuestionID("");
  };
  const onCommand = (input: string) => {
    const [cmd, ...args] = input.trim().split(/\s+/);
    const name = args.join(" ").toLowerCase();
    if (cmd === "/in") {
      const p = projects.find((item) => item.id.toLowerCase() === name || item.name.toLowerCase() === name);
      if (p) openSpace(p.id);
      else { setCreatingSpace(false); setSheet("Spaces"); }
    } else if (cmd === "/out") openSpace("");
    else if (cmd === "/model") setSheet("Model");
    else if (cmd === "/keys") setSheet("Keys");
    else if (cmd === "/quotas") setSheet("Quotas");
    else if (cmd === "/space") setSheet(projects.some((item) => item.id === space) ? "SpaceActions" : "Spaces");
    else if (cmd === "/new") { setCreatingSpace(true); setSheet("Spaces"); }
    else return false;
    return true;
  };
  const selectModel = async (model: string, clearOverride = false) => {
    try {
      const targetSpace = spaceRef.current;
      await apiFetch("/api/v1/tanks/select", {
        method: "POST",
        json: clearOverride
          ? { project_id: targetSpace, clear: true }
          : { model, ...(targetSpace ? { project_id: targetSpace } : {}) },
      });
      closeSheet();
      showToast(clearOverride ? "Using Stream default model" : targetSpace ? `${targetSpace}: ${shortModelName(model)}` : `Model set to ${shortModelName(model)}`);
      await refresh();
    }
    catch (err) { showToast(formatApiError(err, "Could not switch model").message); }
  };
  const refreshQuotas = async () => {
    setRefreshing(true);
    try { await apiFetch("/api/v1/tanks/refresh", { method: "POST" }); await refresh(); }
    catch (err) { showToast(formatApiError(err, "Could not refresh quotas").message); }
    finally { setRefreshing(false); }
  };
  const signOut = async () => {
    clearActiveE2EEKey(); setSavedToken("");
    await fetch("/api/v1/auth/logout", { method: "POST", credentials: "same-origin" }).catch(() => null);
    window.location.reload();
  };

  if (!auth) return <div className="cr-app-shell grid place-items-center bg-[var(--stone-0)] text-[var(--ink-primary)]"><OculusBeam variant="shaft" tone="oculus" label="Connecting" /></div>;
  if (!auth.authenticated) return <SignInScreen auth={auth} tokenInput={token} authError={authError} onTokenChange={setToken} onSubmit={signIn} onPasskeySuccess={async () => { await getAuth(); }} />;
  const project = projects.find((p) => p.id === space);
  const agentsHere = agents.filter((a) => !space || a.space_id === space);
  const agentSeed = agents.find((a) => a.id === agentID);
  const liveAgents = orderedLiveAgents(agents);
  const activeHere = project ? agentsHere.filter((a) => isAgentActive(a.status)).length : 0;
  const failedHere = project ? changes.some((c) => c.space_id === project.id && FAILED_CHANGE_STATUSES.has((c.status || "").toLowerCase())) : false;
  const globalModel = status?.global_foreground_model || status?.foreground_model || "";
  const spaceModelOverride = space ? (status?.space_models?.[space] || "") : "";
  const effectiveModel = spaceModelOverride || globalModel;
  const models = Array.from(new Set([effectiveModel, globalModel, ...(status?.tanks || []).filter((t) => t.enabled).map((t) => t.logical_model)])).filter(Boolean);
  const modelOptions = buildGroupedModelOptions(models, status?.tanks);
  const modelGroups = groupModelOptions(modelOptions);
  const health = quotaHealth(status);
  const lowQuota = health.pct !== undefined && health.pct < 15;
  const activeModelShort = shortModelName(effectiveModel) || "Model";
  const messages = threads[space] || [];
  const diveLiveURL = agentSeed ? authoritativeLiveURL(projects.find((p) => p.id === agentSeed.space_id), undefined)
    : authoritativeLiveURL(projects.find((p) => p.id === space), undefined);
  const sheetTitle = creatingSpace && sheet === "Spaces" ? "New Space" : sheet === "Spaces" ? "Spaces" : sheet === "Model" ? "Model" : sheet === "SpaceActions" ? (project?.name || project?.id || "Space") : sheet === "Settings" ? "Controls" : sheet || "";

  return <div className="cr-app-shell flex flex-col bg-[var(--stone-0)] text-[var(--ink-primary)]">
    {!agentID && (
      <header className="cr-safe-top shrink-0 border-b border-[var(--hairline)] bg-[var(--stone-1)]/92 backdrop-blur-md px-3 sm:px-4">
        <div className="max-w-3xl mx-auto min-h-[52px] flex items-center gap-2">
          <button
            type="button"
            aria-label="Switch Space"
            onClick={() => { setCreatingSpace(false); setSheet("Spaces"); }}
            className="cr-press min-h-11 max-w-[65%] min-w-0 -ml-1.5 px-2 py-1 rounded-xl hover:bg-[var(--stone-2)] flex items-center gap-2.5 text-left cursor-pointer active:scale-[0.99]"
          >
            <span aria-hidden="true" className="grid h-8 w-8 shrink-0 place-items-center rounded-xl bg-[var(--oculus-dim)] text-base font-semibold leading-none text-[var(--oculus)]">Φ</span>
            <span className="min-w-0 flex-1">
              <span className="flex items-center gap-1 min-w-0">
                <span className="truncate text-[15px] font-semibold tracking-tight text-[var(--ink-primary)]">{project?.name || project?.id || "Stream"}</span>
                <ChevronDown size={14} className="shrink-0 text-[var(--ink-muted)]" aria-hidden="true" />
              </span>
              <span className="flex items-center gap-1.5 min-w-0 text-[11px] text-[var(--ink-secondary)]">
                {!connected ? (
                  <>
                    <span aria-hidden="true" className="h-1.5 w-1.5 shrink-0 animate-pulse rounded-full bg-[var(--amber)]" />
                    <span className="truncate font-medium text-[var(--amber)]">Offline</span>
                  </>
                ) : (
                  <span className="inline-flex sm:hidden items-center gap-1.5 min-w-0">
                    <span aria-hidden="true" className={`h-1.5 w-1.5 shrink-0 rounded-full ${health.tone}`} />
                    <span className="truncate font-mono">{activeModelShort}</span>
                  </span>
                )}
              </span>
            </span>
          </button>

          <div className="ml-auto flex items-center gap-1.5 shrink-0">
            {project && (
              <button
                type="button"
                aria-label="Space actions"
                onClick={() => setSheet("SpaceActions")}
                className="cr-press inline-flex min-h-9 items-center gap-1.5 rounded-full border border-[var(--hairline-strong)] bg-[var(--stone-0)] px-3 text-xs font-medium text-[var(--ink-primary)] hover:bg-[var(--stone-2)] cursor-pointer active:scale-[0.98]"
              >
                <span>Space</span>
                {activeHere > 0 ? (
                  <span className="inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-[var(--oculus)] px-1 text-[10px] font-semibold tabular-nums text-[var(--oculus-ink)]">{activeHere}</span>
                ) : failedHere ? (
                  <span aria-hidden="true" className="h-2 w-2 rounded-full bg-[var(--crimson)]" />
                ) : null}
              </button>
            )}
            <button
              type="button"
              aria-label="Switch model"
              onClick={() => setSheet("Model")}
              className="hidden sm:inline-flex cr-press min-h-9 items-center gap-1.5 rounded-full border border-[var(--hairline)] bg-[var(--stone-2)]/70 px-3 text-xs font-medium text-[var(--ink-primary)] hover:bg-[var(--stone-2)] cursor-pointer active:scale-[0.98]"
            >
              <span className="max-w-36 truncate">{activeModelShort}</span>
              <span aria-hidden="true" className={`h-1.5 w-1.5 shrink-0 rounded-full ${health.tone}`} />
            </button>
            <button
              type="button"
              aria-label="Open controls"
              onClick={() => setSheet("Settings")}
              className="relative cr-press min-h-10 min-w-10 grid place-items-center rounded-full text-[var(--ink-primary)] hover:bg-[var(--stone-2)] cursor-pointer active:scale-[0.97]"
            >
              <SlidersHorizontal size={18} aria-hidden="true" />
              {lowQuota && <span aria-hidden="true" className="absolute top-2 right-2 h-2 w-2 rounded-full bg-[var(--crimson)] ring-2 ring-[var(--stone-1)]" />}
            </button>
          </div>
        </div>
      </header>
    )}

    {updateVersion && (
      <div className="shrink-0 border-b border-[var(--oculus)]/30 bg-[var(--oculus-dim)] px-3 py-2">
        <div className="max-w-3xl mx-auto flex items-center justify-between gap-2 text-xs">
          <span className="min-w-0 truncate font-medium text-[var(--ink-primary)]">Pantheon v{updateVersion.replace(/^v/i, "")} is live</span>
          <button
            type="button"
            onClick={() => window.location.reload()}
            className="cr-press inline-flex min-h-8 shrink-0 items-center gap-1.5 rounded-full bg-[var(--oculus)] px-3 font-semibold text-[var(--oculus-ink)] cursor-pointer active:scale-[0.98]"
          >
            <RefreshCw size={12} aria-hidden="true" />
            <span>Update</span>
          </button>
        </div>
      </div>
    )}

    {!agentID && liveAgents.length > 0 && (
      <div className="shrink-0 border-b border-[var(--hairline)] bg-[var(--stone-1)]/60 px-3 py-1.5">
        <div className="max-w-3xl mx-auto flex items-center gap-2 overflow-x-auto">
          {liveAgents.map(({ agent }) => (
            <button
              key={agent.id}
              type="button"
              onClick={() => openAgent(agent.id)}
              className="cr-press inline-flex min-h-9 shrink-0 items-center gap-2 rounded-full border border-[var(--oculus)]/30 bg-[var(--oculus-dim)] px-3 text-xs text-[var(--ink-primary)] hover:border-[var(--oculus)]/60 cursor-pointer active:scale-[0.98]"
            >
              <span aria-hidden="true" className={`h-2 w-2 shrink-0 animate-pulse rounded-full bg-current ${agentStatusTone(agent.status)}`} />
              <span className="max-w-36 truncate font-medium">{agentDisplayName(agent)}</span>
              {!space && <span className="max-w-20 truncate font-mono text-[11px] text-[var(--ink-secondary)]">{agent.space_id || "Stream"}</span>}
              <span className="shrink-0 font-mono text-[11px] tabular-nums text-[var(--ink-secondary)]">{formatAgentElapsed(agent.started_at, agent.finished_at)}</span>
            </button>
          ))}
        </div>
      </div>
    )}

    <main className="flex-1 min-h-0 flex flex-col">
      <div className={agentID ? "hidden" : "flex flex-col flex-1 min-h-0"}>
        <StreamView messages={messages} setMessages={setMessages} mountedProject={space} project={project}
          projects={projects} foregroundModel={effectiveModel} autocompleteEnabled={ghost} composerInputRef={composer}
          onOpenSpaceActions={project ? () => { setCreatingSpace(false); setSheet("SpaceActions"); } : undefined}
          onOpenSpaces={() => { setCreatingSpace(false); setSheet("Spaces"); }}
          onNewSpace={() => { setCreatingSpace(true); setSheet("Spaces"); }}
          onOpenModelPicker={() => setSheet("Model")}
          onOpenQuotas={() => setSheet("Quotas")}
          onOpenPeek={(q) => { setPeek(q || ""); setSheet("Question"); }} onRefresh={refresh} onTurnSettled={(id) => { void refreshThread(id); if (id !== spaceRef.current) void refreshThread(); }}
          forgeChanges={changes} activeSteps={status?.active_run_steps || {}} agents={agentsHere}
          question={question} firstQuestion={questions[0]} onQuestion={setQuestionID} onAnswer={submitAnswer}
          onOpenAgent={openAgent} onNavigate={(target) => { if (target.space_id) openSpace(target.space_id); else if (target.run_id) openAgent(target.run_id); }}
          onCommand={onCommand} onActiveTurnIdChange={(tid) => { activeTurnIdRef.current = tid; }} showToast={showToast} />
      </div>
      {agentID && <AgentDiveView key={agentID} agentRef={agentID} agentSeed={agentSeed} agents={agents} previews={previews} events={events}
        spaceId={agentSeed?.space_id} liveURL={diveLiveURL} models={models} syncTick={agentSyncTick}
        change={changes.find((c) => c.run_id === agentID)} onBack={backFromAgent}
        onOpenAgent={openHelper} onRefresh={refresh} showToast={showToast} />}
    </main>

    {sheet === "Spaces" && <SpaceSheet
      projects={projects} agents={agents} changes={changes} current={space} previous={previousSpace}
      creating={creatingSpace}
      onClose={() => { setCreatingSpace(false); closeSheet(); }}
      onSpace={(id) => { setCreatingSpace(false); openSpace(id); }}
      onAgent={openAgent}
      onCreated={(id) => { setCreatingSpace(false); openSpace(id); void refresh(); }}
    />}

    {sheet === "SpaceActions" && project && <SpaceActionsSheet
      project={project} changes={changes}
      onClose={closeSheet} onRefresh={refresh} showToast={showToast} onOpenAgent={openAgent}
    />}

    {sheet && sheet !== "Question" && sheet !== "Quotas" && sheet !== "Spaces" && sheet !== "SpaceActions" && (
      <Dialog open onClose={closeSheet} closeOnEscape={false} title={sheetTitle} headerRight={sheet === "Model" ? (
        <button type="button" onClick={() => { setCreatingSpace(false); setSheet("Quotas"); }} className="cr-press inline-flex min-h-10 items-center rounded-full px-3 text-xs font-semibold text-[var(--oculus)] hover:bg-[var(--stone-2)] cursor-pointer active:scale-[0.98]">Quotas</button>
      ) : undefined}>
        {sheet === "Model" && (
          <div className="flex-1 min-h-0 cr-scroll p-4 space-y-4">
            {space && (
              <div className="rounded-2xl border border-[var(--hairline)] bg-[var(--stone-0)] px-3.5 py-2.5 flex items-center justify-between gap-2 text-xs">
                <span className="min-w-0 text-[var(--ink-secondary)]">
                  Saved for <span className="font-semibold text-[var(--ink-primary)]">{project?.name || space}</span>
                </span>
                {spaceModelOverride ? (
                  <button
                    type="button"
                    onClick={() => void selectModel("", true)}
                    className="cr-press shrink-0 rounded-full border border-[var(--hairline-strong)] bg-[var(--stone-1)] px-2.5 py-1 text-[11px] font-medium text-[var(--oculus)] hover:bg-[var(--stone-2)] cursor-pointer"
                  >
                    Use Stream default ({shortModelName(globalModel)})
                  </button>
                ) : (
                  <span className="shrink-0 font-mono text-[11px] text-[var(--ink-muted)]">Using Stream default</span>
                )}
              </div>
            )}
            {!modelGroups.length && <p className="p-3 text-sm text-[var(--ink-secondary)]">No models available</p>}
            {modelGroups.map((group) => (
              <section key={group.label} className="space-y-1.5">
                <h4 className="px-1 text-[11px] font-semibold uppercase tracking-wide text-[var(--ink-secondary)]">{group.label}</h4>
                <div className="overflow-hidden rounded-2xl border border-[var(--hairline)] bg-[var(--stone-0)] divide-y divide-[var(--hairline)]">
                  {group.items.map((option) => {
                    const active = option.value === effectiveModel;
                    return (
                      <button
                        key={option.value}
                        type="button"
                        aria-pressed={active}
                        onClick={() => void selectModel(option.value)}
                        className={`cr-press flex min-h-13 w-full min-w-0 items-center gap-2.5 px-3.5 py-2.5 text-left hover:bg-[var(--stone-2)] cursor-pointer ${active ? "bg-[var(--oculus-dim)]/60" : ""}`}
                      >
                        <span className="min-w-0 flex-1">
                          <span className="block truncate text-sm font-medium text-[var(--ink-primary)]">{option.label}</span>
                          {option.sublabel && <span className="block truncate font-mono text-[11px] text-[var(--ink-muted)]">{option.sublabel}</span>}
                        </span>
                        {option.tier && <span className="shrink-0 rounded-full border border-[var(--hairline)] bg-[var(--stone-2)] px-2 py-0.5 text-[11px] text-[var(--ink-secondary)]">{option.tier}</span>}
                        {active && <Check size={16} className="shrink-0 text-[var(--oculus)]" aria-label="Active model" />}
                      </button>
                    );
                  })}
                </div>
              </section>
            ))}
          </div>
        )}
        {sheet === "Keys" && <dl className="flex-1 min-h-0 cr-scroll grid grid-cols-2 gap-3 p-5 text-sm"><dt className="text-[var(--ink-secondary)]">Go into</dt><dd className="font-mono text-xs">Cmd+K or Ctrl+K</dd><dt className="text-[var(--ink-secondary)]">Back</dt><dd className="font-mono text-xs">Esc</dd><dt className="text-[var(--ink-secondary)]">Next card</dt><dd className="font-mono text-xs">Tab</dd><dt className="text-[var(--ink-secondary)]">Send</dt><dd className="font-mono text-xs">Enter</dd><dt className="text-[var(--ink-secondary)]">Space actions</dt><dd className="font-mono text-xs">/space</dd><dt className="text-[var(--ink-secondary)]">New Space</dt><dd className="font-mono text-xs">/new</dd></dl>}
        {sheet === "Settings" && (
          <div className="flex-1 min-h-0 cr-scroll p-4 space-y-4" aria-label="Controls">
            <section className="space-y-1.5">
              <h4 className="px-1 text-[11px] font-semibold uppercase tracking-wide text-[var(--ink-secondary)]">Model and Quotas</h4>
              <div className="overflow-hidden rounded-2xl border border-[var(--hairline)] bg-[var(--stone-0)] divide-y divide-[var(--hairline)]">
                <button type="button" onClick={() => setSheet("Model")} className="cr-press flex min-h-13 w-full items-center gap-3 px-3.5 py-2.5 text-left hover:bg-[var(--stone-2)] cursor-pointer">
                  <Sparkles size={16} className="shrink-0 text-[var(--oculus)]" aria-hidden="true" />
                  <span className="min-w-0 flex-1">
                    <span className="block text-sm font-medium text-[var(--ink-primary)]">Model</span>
                    <span className="block truncate font-mono text-xs text-[var(--ink-secondary)]">{activeModelShort}</span>
                  </span>
                  <ChevronRight size={16} className="shrink-0 text-[var(--ink-muted)]" aria-hidden="true" />
                </button>
                <button type="button" onClick={() => { setCreatingSpace(false); setSheet("Quotas"); }} className="cr-press flex min-h-13 w-full items-center gap-3 px-3.5 py-2.5 text-left hover:bg-[var(--stone-2)] cursor-pointer">
                  <Gauge size={16} className="shrink-0 text-[var(--ink-secondary)]" aria-hidden="true" />
                  <span className="min-w-0 flex-1 text-sm font-medium text-[var(--ink-primary)]">Quotas</span>
                  {health.pct !== undefined && (
                    <span className={`shrink-0 rounded-full border border-[var(--hairline)] bg-[var(--stone-1)] px-2 py-0.5 text-xs font-semibold tabular-nums ${health.textTone}`}>
                      {Math.round(health.pct)}%
                    </span>
                  )}
                  <ChevronRight size={16} className="shrink-0 text-[var(--ink-muted)]" aria-hidden="true" />
                </button>
              </div>
            </section>

            <section className="space-y-1.5">
              <h4 className="px-1 text-[11px] font-semibold uppercase tracking-wide text-[var(--ink-secondary)]">Appearance</h4>
              <div className="grid grid-cols-2 gap-1.5 rounded-2xl border border-[var(--hairline)] bg-[var(--stone-0)] p-1.5" role="group" aria-label="Theme">
                <button
                  type="button"
                  aria-pressed={!dark}
                  onClick={() => setDark(false)}
                  className={`cr-press flex min-h-10 items-center justify-center gap-2 rounded-xl text-sm font-medium cursor-pointer ${!dark ? "bg-[var(--stone-1)] text-[var(--ink-primary)] shadow-xs border border-[var(--hairline)]" : "text-[var(--ink-secondary)]"}`}
                >
                  <Sun size={15} aria-hidden="true" />
                  <span>Light</span>
                </button>
                <button
                  type="button"
                  aria-pressed={dark}
                  onClick={() => setDark(true)}
                  className={`cr-press flex min-h-10 items-center justify-center gap-2 rounded-xl text-sm font-medium cursor-pointer ${dark ? "bg-[var(--stone-2)] text-[var(--ink-primary)] shadow-xs border border-[var(--hairline)]" : "text-[var(--ink-secondary)]"}`}
                >
                  <Moon size={15} aria-hidden="true" />
                  <span>Dark</span>
                </button>
              </div>
            </section>

            <section className="space-y-1.5">
              <h4 className="px-1 text-[11px] font-semibold uppercase tracking-wide text-[var(--ink-secondary)]">Preferences</h4>
              <div className="overflow-hidden rounded-2xl border border-[var(--hairline)] bg-[var(--stone-0)] divide-y divide-[var(--hairline)]">
                <button type="button" onClick={() => { setGhost(!ghost); localStorage.setItem("pantheon_autocomplete", String(!ghost)); }} className="cr-press flex min-h-12 w-full items-center justify-between gap-3 px-3.5 text-left hover:bg-[var(--stone-2)] cursor-pointer">
                  <span className="text-sm font-medium text-[var(--ink-primary)]">Ghost autocomplete</span>
                  <span className={`rounded-full px-2.5 py-0.5 text-xs font-semibold ${ghost ? "bg-[var(--oculus-dim)] text-[var(--oculus)]" : "bg-[var(--stone-2)] text-[var(--ink-secondary)]"}`}>{ghost ? "On" : "Off"}</span>
                </button>
                <button type="button" onClick={() => setSheet("Keys")} className="cr-press flex min-h-12 w-full items-center gap-3 px-3.5 text-left hover:bg-[var(--stone-2)] cursor-pointer">
                  <Keyboard size={15} className="shrink-0 text-[var(--ink-secondary)]" aria-hidden="true" />
                  <span className="min-w-0 flex-1 text-sm font-medium text-[var(--ink-primary)]">Keyboard shortcuts</span>
                  <ChevronRight size={16} className="shrink-0 text-[var(--ink-muted)]" aria-hidden="true" />
                </button>
              </div>
            </section>

            {auth.mode !== "none" && (
              <button type="button" onClick={() => void signOut()} className={`${row} flex items-center justify-center gap-2 rounded-2xl border border-[var(--crimson)]/25 bg-[var(--crimson)]/[0.06] text-sm font-semibold text-[var(--crimson)]`}>
                <LogOut size={15} aria-hidden="true" />
                <span>Sign out</span>
              </button>
            )}
            {status?.version && <p className="text-center text-[11px] font-mono text-[var(--ink-muted)]">Pantheon v{status.version.replace(/^v/i, "")}</p>}
          </div>
        )}
      </Dialog>
    )}

    {sheet === "Quotas" && <QuotasDrawer onClose={closeSheet} status={status} refreshing={refreshing} onRefresh={() => void refreshQuotas()} onSelectModel={selectModel} />}
    {sheet === "Question" && <PeekDialog open initialQuestion={peek} onInitialConsumed={() => setPeek("")} mountedProject={space} foregroundModel={effectiveModel} onClose={closeSheet} onPromoted={refresh} showToast={showToast} />}
    <Toast message={toast} />
  </div>;
}
