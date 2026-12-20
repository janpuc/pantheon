import { useCallback, useEffect, useLayoutEffect, useRef, useState, type FormEvent, type SetStateAction } from "react";
import { Check, ChevronDown, GitBranch, Layers, Menu as MenuIcon } from "lucide-react";
import { answerBlockedV2, apiFetch, fetchSnapshotV2, formatApiError, guardOverride, listForgeChanges, onUnauthorized, setSavedToken, subscribeEventsV2, subscribeRealtime, type AgentV2, type AuthInfo, type BlockedItemV2, type ForgeChange, type PreviewV2, type Project, type StatusResponse, type StreamEventRecord, type V2Event } from "./api";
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
import { spaceStageLabel, type ChatMessage } from "./utils";

type Sheet = "Spaces" | "SpaceActions" | "Model" | "Quotas" | "Keys" | "Settings" | "Question";
const row = "w-full min-h-11 px-3 py-2 text-left rounded-lg hover:bg-[var(--stone-2)] focus:bg-[var(--stone-2)] cursor-pointer";
const FAILED_CHANGE_STATUSES = new Set(["failed", "abandoned", "declined"]);

// stageDot maps a Space stage label to a calm status dot color.
function stageDot(label: string): string {
  switch ((label || "").trim().toLowerCase()) {
    case "live":
    case "shipping":
    case "maintaining":
      return "bg-emerald-500";
    case "building":
      return "bg-[var(--oculus)]";
    case "parked":
    case "archived":
      return "bg-[var(--crimson)]";
    default:
      return "bg-[var(--ink-muted)]";
  }
}

// quotaHealth finds the lowest remaining quota across the configured pools.
function quotaHealth(status: StatusResponse | null): { pct?: number; tone: string } {
  const pcts: number[] = [];
  for (const quota of status?.quotas || []) {
    if (quota.status === "unconfigured") continue;
    const windows = quota.windows || [];
    const pct = quota.effective_remaining_pct ?? (windows.length ? Math.min(...windows.map((w) => w.remaining_pct)) : undefined);
    if (typeof pct === "number" && Number.isFinite(pct)) pcts.push(pct);
  }
  if (!pcts.length) return { pct: undefined, tone: "bg-[var(--ink-muted)]" };
  const pct = Math.min(...pcts);
  if (pct < 15) return { pct, tone: "bg-[var(--crimson)]" };
  if (pct < 40) return { pct, tone: "bg-[var(--amber)]" };
  return { pct, tone: "bg-emerald-500" };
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
  const composer = useRef<HTMLInputElement | HTMLTextAreaElement | null>(null);
  const spaceRef = useRef(space);
  const toastTimer = useRef(0);
  const dismissedReveal = useRef("");
  const threadRevision = useRef<Record<string, number>>({});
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
    await Promise.allSettled([
      apiFetch<StatusResponse>("/api/v1/status").then((next) => { setStatus(next); return saveLocalSnapshot({ status: next }); }),
      apiFetch<{ projects: Project[] }>("/api/v1/projects").then((next) => { setProjects(next.projects || []); return saveLocalSnapshot({ spaces: next.projects || [] }); }),
      listForgeChanges().then((next) => { setChanges(next); return saveLocalSnapshot({ forgeChanges: next }); }),
      refreshThread(),
    ]);
  }, [refreshThread]);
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
      if (pulse.kind === "stream_event") {
        if ((pulse.project_id || "") === spaceRef.current) void refreshThread();
      } else if (["project_updated", "forge_updated", "run_updated", "run_step"].includes(pulse.kind)) queueRefresh();
    }, (online) => { setConnected(online); if (online) queueRefresh(); });
    return () => { stopped = true; unsubscribe?.(); stopRealtime(); window.clearTimeout(timer); };
  }, [auth?.authenticated, applyThread, refresh, refreshThread]);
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
  const selectModel = async (model: string) => {
    try { await apiFetch("/api/v1/tanks/select", { method: "POST", json: { model } }); closeSheet(); await refresh(); }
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
  const models = Array.from(new Set([status?.foreground_model || "", ...(status?.tanks || []).filter((t) => t.enabled).map((t) => t.logical_model)])).filter(Boolean);
  const modelOptions = buildGroupedModelOptions(models, status?.tanks);
  const modelGroups = groupModelOptions(modelOptions);
  const health = quotaHealth(status);
  const messages = threads[space] || [];
  const diveLiveURL = agentSeed ? authoritativeLiveURL(projects.find((p) => p.id === agentSeed.space_id), undefined)
    : authoritativeLiveURL(projects.find((p) => p.id === space), undefined);
  const sheetTitle = creatingSpace && sheet === "Spaces" ? "New Space" : sheet === "Spaces" ? "Go into" : sheet === "Model" ? "Model" : sheet === "SpaceActions" ? (project?.name || project?.id || "Space") : sheet || "";

  return <div className="cr-app-shell flex flex-col bg-[var(--stone-0)] text-[var(--ink-primary)]">
    <header className="cr-safe-top shrink-0 border-b border-[var(--hairline)] bg-[var(--stone-1)] px-2.5 sm:px-4">
      <div className="min-h-11 flex items-center gap-1.5">
        <button
          type="button"
          aria-label="Go into a Space"
          onClick={() => { setCreatingSpace(false); setSheet("Spaces"); }}
          className="cr-press min-h-11 max-w-[56%] min-w-0 px-2.5 rounded-lg hover:bg-[var(--stone-2)] flex items-center gap-2 cursor-pointer active:scale-[0.99]"
        >
          <span aria-hidden="true" className="shrink-0 text-base leading-none text-[var(--oculus)]">Φ</span>
          <span className="min-w-0 flex-1 truncate text-sm font-semibold">{project?.name || project?.id || "Stream"}</span>
          {project && (
            <span className="hidden sm:inline-flex shrink-0 items-center gap-1 text-[11px] text-[var(--ink-secondary)]">
              <span aria-hidden="true" className={`h-1.5 w-1.5 rounded-full ${stageDot(spaceStageLabel(project))}`} />
              {spaceStageLabel(project)}
            </span>
          )}
          <ChevronDown size={14} className="shrink-0 text-[var(--ink-secondary)]" aria-hidden="true" />
        </button>

        <div className="ml-auto flex items-center gap-1 shrink-0">
          {!connected && (
            <span className="inline-flex min-h-8 items-center gap-1.5 rounded-full border border-[var(--amber)]/40 bg-[var(--amber)]/10 px-2 text-[11px] font-medium text-[var(--amber)]">
              <span aria-hidden="true" className="h-1.5 w-1.5 animate-pulse rounded-full bg-[var(--amber)]" />
              Offline
            </span>
          )}
          {project && (
            <button
              type="button"
              aria-label="Space actions"
              onClick={() => setSheet("SpaceActions")}
              className="cr-press inline-flex min-h-11 items-center gap-1.5 rounded-lg px-2.5 text-xs font-medium text-[var(--ink-primary)] hover:bg-[var(--stone-2)] cursor-pointer active:scale-[0.99]"
            >
              <GitBranch size={15} aria-hidden="true" />
              <Layers size={13} aria-hidden="true" className="hidden sm:inline" />
              <span className="hidden sm:inline">Space</span>
              <span aria-hidden="true" className={`h-1.5 w-1.5 rounded-full ${failedHere ? "bg-[var(--crimson)]" : activeHere > 0 ? "bg-[var(--oculus)]" : "bg-transparent"}`} />
            </button>
          )}
          <button
            type="button"
            aria-label="Switch model"
            onClick={() => setSheet("Model")}
            className="cr-press inline-flex min-h-11 items-center gap-1.5 rounded-lg bg-[var(--stone-2)]/70 px-2.5 text-xs font-medium text-[var(--ink-primary)] hover:bg-[var(--stone-2)] cursor-pointer active:scale-[0.99]"
          >
            <span className="max-w-24 sm:max-w-36 truncate">{shortModelName(status?.foreground_model) || "Model"}</span>
            <span aria-hidden="true" className={`h-1.5 w-1.5 shrink-0 rounded-full ${health.tone}`} title={health.pct === undefined ? "Quota unknown" : `${Math.round(health.pct)}% quota left`} />
          </button>
          <button
            type="button"
            aria-label="Open settings"
            onClick={() => setSheet("Settings")}
            className="cr-press min-h-11 min-w-11 grid place-items-center rounded-lg text-[var(--ink-primary)] hover:bg-[var(--stone-2)] cursor-pointer active:scale-[0.99]"
          >
            <MenuIcon size={19} aria-hidden="true" />
          </button>
        </div>
      </div>
    </header>

    {!agentID && liveAgents.length > 0 && (
      <div className="shrink-0 border-b border-[var(--hairline)] bg-[var(--stone-1)]/70 px-3 py-1.5 flex items-center gap-2 overflow-x-auto">
        {liveAgents.map(({ agent }) => (
          <button
            key={agent.id}
            type="button"
            onClick={() => openAgent(agent.id)}
            className="cr-press inline-flex min-h-9 shrink-0 items-center gap-2 rounded-full border border-[var(--hairline)] bg-[var(--stone-0)] px-3 text-xs text-[var(--ink-primary)] hover:border-[var(--oculus)]/40 cursor-pointer active:scale-[0.99]"
          >
            <span aria-hidden="true" className={`h-1.5 w-1.5 shrink-0 rounded-full bg-current ${agentStatusTone(agent.status)}`} />
            <span className="max-w-32 truncate font-medium">{agentDisplayName(agent)}</span>
            {!space && <span className="max-w-24 truncate font-mono text-[11px] text-[var(--ink-secondary)]">{agent.space_id || "Stream"}</span>}
            <span className="shrink-0 font-mono text-[11px] tabular-nums text-[var(--ink-muted)]">{formatAgentElapsed(agent.started_at, agent.finished_at)}</span>
          </button>
        ))}
      </div>
    )}

    <main className="flex-1 min-h-0 flex flex-col">
      <div className={agentID ? "hidden" : "flex flex-col flex-1 min-h-0"}>
        <StreamView messages={messages} setMessages={setMessages} mountedProject={space} project={project}
          projects={projects} foregroundModel={status?.foreground_model} autocompleteEnabled={ghost} composerInputRef={composer}
          onOpenSpaceActions={project ? () => { setCreatingSpace(false); setSheet("SpaceActions"); } : undefined}
          onOpenPeek={(q) => { setPeek(q || ""); setSheet("Question"); }} onRefresh={refresh} onTurnSettled={(id) => { void refreshThread(id); if (id !== spaceRef.current) void refreshThread(); }}
          forgeChanges={changes} activeSteps={status?.active_run_steps || {}} agents={agentsHere}
          question={question} firstQuestion={questions[0]} onQuestion={setQuestionID} onAnswer={submitAnswer}
          onOpenAgent={openAgent} onNavigate={(target) => { if (target.space_id) openSpace(target.space_id); else if (target.run_id) openAgent(target.run_id); }}
          onCommand={onCommand} showToast={showToast} />
      </div>
      {agentID && <AgentDiveView key={agentID} agentRef={agentID} agentSeed={agentSeed} agents={agents} previews={previews} events={events}
        spaceId={agentSeed?.space_id} liveURL={diveLiveURL} models={models}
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
        <button type="button" onClick={() => { setCreatingSpace(false); setSheet("Quotas"); }} className="cr-press inline-flex min-h-11 items-center rounded-lg px-2.5 text-sm font-medium text-[var(--oculus)] hover:bg-[var(--stone-2)] cursor-pointer active:scale-[0.99]">Quotas</button>
      ) : undefined}>
        {sheet === "Model" && (
          <div className="flex-1 min-h-0 cr-scroll p-3 space-y-4">
            {!modelGroups.length && <p className="p-3 text-sm text-[var(--ink-secondary)]">No models available</p>}
            {modelGroups.map((group) => (
              <section key={group.label} className="space-y-1">
                <h4 className="px-1 text-[11px] font-semibold uppercase tracking-wide text-[var(--ink-secondary)]">{group.label}</h4>
                {group.items.map((option) => {
                  const active = option.value === status?.foreground_model;
                  return (
                    <button
                      key={option.value}
                      type="button"
                      aria-pressed={active}
                      onClick={() => void selectModel(option.value)}
                      className={`${row} flex min-w-0 items-center gap-2 ${active ? "bg-[var(--stone-2)]" : ""}`}
                    >
                      <span className="min-w-0 flex-1">
                        <span className="block truncate text-sm text-[var(--ink-primary)]">{option.label}</span>
                        {option.sublabel && <span className="block truncate font-mono text-[11px] text-[var(--ink-muted)]">{option.sublabel}</span>}
                      </span>
                      {option.tier && <span className="shrink-0 rounded border border-[var(--hairline)] bg-[var(--stone-2)] px-1.5 py-0.5 text-[11px] text-[var(--ink-secondary)]">{option.tier}</span>}
                      {active && <Check size={16} className="shrink-0 text-[var(--oculus)]" aria-label="Active model" />}
                    </button>
                  );
                })}
              </section>
            ))}
          </div>
        )}
        {sheet === "Keys" && <dl className="flex-1 min-h-0 cr-scroll grid grid-cols-2 gap-3 p-5 text-sm"><dt>Go into</dt><dd>Cmd+K or Ctrl+K</dd><dt>Back</dt><dd>Esc</dd><dt>Next question or card</dt><dd>Tab</dd><dt>Send</dt><dd>Enter</dd><dt>Space actions</dt><dd>/space</dd><dt>New Space</dt><dd>/new</dd></dl>}
        {sheet === "Settings" && (
          <div className="flex-1 min-h-0 cr-scroll p-3 space-y-1" aria-label="Settings">
            <button className={row} type="button" onClick={() => { setCreatingSpace(false); setSheet("Quotas"); }}>Quotas</button>
            <button className={row} type="button" onClick={() => setSheet("Keys")}>Keys</button>
            <button className={row} type="button" onClick={() => setSheet("Model")}>Model</button>
            <button className={row} type="button" onClick={() => setDark(!dark)}>{dark ? "Light theme" : "Dark theme"}</button>
            <button className={row} type="button" onClick={() => { setGhost(!ghost); localStorage.setItem("pantheon_autocomplete", String(!ghost)); }}>Ghost text {ghost ? "on" : "off"}</button>
            {auth.mode !== "none" && <button className={row} type="button" onClick={() => void signOut()}>Sign out</button>}
            {status?.version && <p className="px-3 py-2 text-[11px] font-mono text-[var(--ink-muted)]">v{status.version}</p>}
          </div>
        )}
      </Dialog>
    )}

    {sheet === "Quotas" && <QuotasDrawer onClose={closeSheet} status={status} refreshing={refreshing} onRefresh={() => void refreshQuotas()} onSelectModel={selectModel} />}
    {sheet === "Question" && <PeekDialog open initialQuestion={peek} onInitialConsumed={() => setPeek("")} mountedProject={space} foregroundModel={status?.foreground_model} onClose={closeSheet} onPromoted={refresh} showToast={showToast} />}
    <Toast message={toast} />
  </div>;
}
