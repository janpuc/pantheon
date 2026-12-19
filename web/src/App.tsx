import { useCallback, useEffect, useLayoutEffect, useRef, useState, type FormEvent, type SetStateAction } from "react";
import { MoreHorizontal } from "lucide-react";
import { answerBlockedV2, apiFetch, fetchSnapshotV2, formatApiError, guardOverride, listForgeChanges, onUnauthorized, setSavedToken, subscribeEventsV2, subscribeRealtime, type AgentV2, type AuthInfo, type BlockedItemV2, type ForgeChange, type MorningReveal, type PreviewV2, type Project, type StatusResponse, type StreamEventRecord, type V2Event } from "./api";
import { agentDisplayName, applyAgentEvent, applyBlockedEvent, applyPreviewEvent, applyProjectEvent, isAgentActive } from "./agents";
import { clearActiveE2EEKey } from "./auth/passkey";
import AgentDiveView from "./components/AgentDiveView";
import PeekDialog from "./components/PeekDialog";
import QuotasDrawer from "./components/QuotasDrawer";
import { SignInScreen } from "./components/SignInScreen";
import StreamView from "./components/StreamView";
import { foldRunCards, orderRunCards } from "./runCards";
import { loadLocalSnapshot, saveLocalSnapshot } from "./sync/localStore";
import { Dialog, OculusBeam, shortModelName, Toast } from "./ui";
import { spaceStageLabel, type ChatMessage } from "./utils";

type Sheet = "Menu" | "Spaces" | "Model" | "Quotas" | "Keys" | "Settings" | "Question";
const menu = ["Spaces", "Model", "Quotas", "Keys", "Settings"] as const;
const row = "w-full min-h-10 px-3 py-2 text-left hover:bg-[var(--stone-2)] focus:bg-[var(--stone-2)] cursor-pointer";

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

function SpacePicker({ projects, agents, current, previous, onSpace, onAgent }: {
  projects: Project[]; agents: AgentV2[]; current: string; previous: string; onSpace: (id: string) => void; onAgent: (id: string) => void;
}) {
  const [query, setQuery] = useState("");
  const [selected, setSelected] = useState(0);
  const destinations = [
    ...(current ? [{ id: "", name: "Stream", action: onSpace }] : []),
    ...projects.filter((p) => p.id !== current).map((p) => ({ id: p.id, name: p.name, action: onSpace })),
  ];
  destinations.sort((a, b) => Number(b.id === previous) - Number(a.id === previous));
  const search = query.trim().toLowerCase();
  const work = agents.filter((a) => search || isAgentActive(a.status));
  const options = [...destinations, ...work.map((a) => ({ id: a.id, name: agentDisplayName(a), action: onAgent }))]
    .filter((item) => `${item.name} ${item.id}`.toLowerCase().includes(search));
  const index = Math.min(selected, Math.max(0, options.length - 1));
  return <form onSubmit={(e) => { e.preventDefault(); const item = options[index]; if (item) item.action(item.id); }} className="min-h-0 flex flex-col">
    <input autoFocus aria-label="Find a Space or Agent" value={query} onChange={(e) => { setQuery(e.target.value); setSelected(0); }}
      onKeyDown={(e) => {
        if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
        e.preventDefault();
        const next = Math.max(0, Math.min(options.length - 1, index + (e.key === "ArrowDown" ? 1 : -1)));
        setSelected(next);
        document.getElementById(`destination-${next}`)?.scrollIntoView({ block: "nearest" });
      }} className="m-3 px-3 py-2 border border-[var(--hairline)] bg-[var(--stone-0)]" />
    <div className="overflow-y-auto px-3 pb-3">
      {options.map((item, i) => <button key={item.id} id={`destination-${i}`} type="button" className={`${row} ${index === i ? "bg-[var(--stone-2)]" : ""}`} onClick={() => item.action(item.id)}>{item.name}</button>)}
      {!options.length && <p className="p-3 text-sm text-[var(--ink-secondary)]">Nothing found</p>}
    </div>
  </form>;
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
  const [reveal, setReveal] = useState<MorningReveal | null>(null);
  const [changes, setChanges] = useState<ForgeChange[]>([]);
  const [threads, setThreads] = useState<Record<string, ChatMessage[]>>({});
  const [space, setSpace] = useState("");
  const [previousSpace, setPreviousSpace] = useState("");
  const [agentStack, setAgentStack] = useState<string[]>([]);
  const agentID = agentStack.at(-1) || "";
  const [sheet, setSheet] = useState<Sheet | null>(null);
  const [peek, setPeek] = useState("");
  const [questionID, setQuestionID] = useState("");
  const [connected, setConnected] = useState(false);
  const [toast, setToast] = useState("");
  const [refreshing, setRefreshing] = useState(false);
  const composer = useRef<HTMLInputElement | null>(null);
  const spaceRef = useRef(space);
  const toastTimer = useRef(0);
  const dismissedReveal = useRef("");
  const threadRevision = useRef<Record<string, number>>({});
  spaceRef.current = space;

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
        if (snap.latest_reveal?.generated_at !== dismissedReveal.current) setReveal(snap.latest_reveal || null);
      }
      unsubscribe = subscribeEventsV2(snap?.watermark_seq || 0, { onEvent: (ev) => {
        setEvents((prev) => [...prev.slice(-199), ev]);
        if (ev.kind.startsWith("agent.")) setAgents((prev) => applyAgentEvent(prev, ev));
        if (ev.kind.startsWith("blocked.")) setBlocked((prev) => applyBlockedEvent(prev, ev));
        if (ev.kind.startsWith("preview.")) setPreviews((prev) => applyPreviewEvent(prev, ev));
        if (ev.kind.startsWith("space.")) setProjects((prev) => applyProjectEvent(prev, ev));
        if (ev.kind === "msg.reveal") setReveal(ev.data as unknown as MorningReveal);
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

  const openSpace = (id: string) => {
    if (id !== spaceRef.current) {
      setPreviousSpace(spaceRef.current);
      spaceRef.current = id;
    }
    setSpace(id); setAgentStack([]); setQuestionID(""); setSheet(null);
    window.requestAnimationFrame(() => composer.current?.focus());
  };
  const openAgent = (id: string) => { setAgentStack([id]); setSheet(null); };
  const openHelper = (id: string) => setAgentStack((stack) => [...stack, id]);
  const backFromAgent = useCallback(() => {
    setAgentStack((stack) => stack.slice(0, -1));
    window.requestAnimationFrame(() => composer.current?.focus());
  }, []);
  const closeSheet = () => setSheet(null);
  const questions = blocked.filter((item) => !space || !item.space_id || item.space_id === space)
    .sort((a, b) => a.opened_at.localeCompare(b.opened_at));
  const question = questions.find((item) => item.id === questionID);
  useLayoutEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k" && sheet !== "Question") {
        e.preventDefault(); setSheet("Spaces"); return;
      }
      if (e.defaultPrevented || e.key !== "Escape") return;
      if (sheet === "Question") return;
      if (sheet) setSheet(null);
      else if (agentID) backFromAgent();
      else if (questionID) setQuestionID("");
      else return;
      e.preventDefault();
      window.requestAnimationFrame(() => composer.current?.focus());
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [agentID, backFromAgent, questionID, sheet]);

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
      else setSheet("Spaces");
    } else if (cmd === "/out") openSpace("");
    else if (cmd === "/model") setSheet("Model");
    else if (cmd === "/keys") setSheet("Keys");
    else if (cmd === "/quotas") setSheet("Quotas");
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

  if (!auth) return <div className="min-h-dvh grid place-items-center"><OculusBeam variant="shaft" tone="oculus" label="Connecting" /></div>;
  if (!auth.authenticated) return <SignInScreen auth={auth} tokenInput={token} authError={authError} onTokenChange={setToken} onSubmit={signIn} onPasskeySuccess={async () => { await getAuth(); }} />;
  const project = projects.find((p) => p.id === space);
  const agentsHere = agents.filter((a) => !space || a.space_id === space);
  const agentSeed = agents.find((a) => a.id === agentID);
  const models = Array.from(new Set([status?.foreground_model || "", ...(status?.tanks || []).filter((t) => t.enabled).map((t) => t.logical_model)])).filter(Boolean);
  const messages = threads[space] || [];

  return <div className="h-[100dvh] flex flex-col overflow-hidden bg-[var(--stone-0)] text-[var(--ink-primary)]">
    <header className="cr-safe-top shrink-0 border-b border-[var(--hairline)] bg-[var(--stone-1)] px-3 sm:px-5">
      <div className="min-h-11 flex items-center gap-3">
        <button type="button" aria-label="Go into" onClick={() => setSheet("Spaces")} className="min-h-10 min-w-8 text-lg text-[var(--oculus)] cursor-pointer">Φ</button>
        <h1 className="min-w-0 flex-1 truncate text-sm font-semibold">{project?.name || space || "Stream"}</h1>
        {project && <span className="text-xs text-[var(--ink-secondary)]">{spaceStageLabel(project)}</span>}
        {!connected && <span className="text-xs text-[var(--amber)]">Reconnecting</span>}
        <button type="button" aria-label="Open menu" onClick={() => setSheet("Menu")} className="min-h-10 min-w-10 grid place-items-center cursor-pointer"><MoreHorizontal size={20} /></button>
      </div>
    </header>
    <main className="flex-1 min-h-0 flex flex-col">
      <div className={agentID ? "hidden" : "flex flex-col flex-1 min-h-0"}>
        <StreamView messages={messages} setMessages={setMessages} mountedProject={space} project={project}
          projects={projects} foregroundModel={status?.foreground_model} autocompleteEnabled={ghost} composerInputRef={composer}
          onOpenPeek={(q) => { setPeek(q || ""); setSheet("Question"); }} onRefresh={refresh} onTurnSettled={(id) => { void refreshThread(id); if (id !== spaceRef.current) void refreshThread(); }}
          forgeChanges={changes} activeSteps={status?.active_run_steps || {}} agents={agentsHere}
          reveal={reveal} onDismissReveal={() => { dismissedReveal.current = reveal?.generated_at || ""; setReveal(null); }}
          question={question} firstQuestion={questions[0]} onQuestion={setQuestionID} onAnswer={submitAnswer}
          onOpenAgent={openAgent} onNavigate={(target) => { if (target.space_id) openSpace(target.space_id); else if (target.run_id) openAgent(target.run_id); }}
          onCommand={onCommand} showToast={showToast} />
      </div>
      {agentID && <AgentDiveView key={agentID} agentRef={agentID} agentSeed={agentSeed} agents={agents} previews={previews} events={events}
        spaceId={agentSeed?.space_id} liveURL={projects.find((p) => p.id === agentSeed?.space_id)?.live_url}
        change={changes.find((c) => c.run_id === agentID)} onBack={backFromAgent}
        onOpenAgent={openHelper} onRefresh={refresh} showToast={showToast} />}
    </main>
    {sheet && sheet !== "Question" && sheet !== "Quotas" && <Dialog open onClose={closeSheet} closeOnEscape={false} title={sheet === "Spaces" ? "Go into" : sheet}>
      {sheet === "Menu" && <div className="p-3" aria-label="Menu">{menu.map((item) => <button key={item} type="button" className={row} onClick={() => setSheet(item)}>{item}</button>)}</div>}
      {sheet === "Spaces" && <SpacePicker projects={projects} agents={agents} current={space} previous={previousSpace} onSpace={openSpace} onAgent={openAgent} />}
      {sheet === "Model" && <div className="overflow-y-auto p-3">{models.map((model) => <button key={model} type="button" className={row} aria-pressed={model === status?.foreground_model} onClick={() => void selectModel(model)}>{shortModelName(model)}{model === status?.foreground_model ? " ✓" : ""}</button>)}</div>}
      {sheet === "Keys" && <dl className="grid grid-cols-2 gap-3 p-5 text-sm"><dt>Go into</dt><dd>Cmd+K or Ctrl+K</dd><dt>Back</dt><dd>Esc</dd><dt>Next question or card</dt><dd>Tab</dd><dt>Send</dt><dd>Enter</dd></dl>}
      {sheet === "Settings" && <div className="p-3"><button className={row} type="button" onClick={() => setDark(!dark)}>{dark ? "Light theme" : "Dark theme"}</button><button className={row} type="button" onClick={() => { setGhost(!ghost); localStorage.setItem("pantheon_autocomplete", String(!ghost)); }}>Ghost text {ghost ? "on" : "off"}</button>{auth.mode !== "none" && <button className={row} type="button" onClick={() => void signOut()}>Sign out</button>}</div>}
    </Dialog>}
    {sheet === "Quotas" && <QuotasDrawer onClose={closeSheet} status={status} refreshing={refreshing} onRefresh={() => void refreshQuotas()} />}
    {sheet === "Question" && <PeekDialog open initialQuestion={peek} onInitialConsumed={() => setPeek("")} mountedProject={space} foregroundModel={status?.foreground_model} onClose={closeSheet} onPromoted={refresh} showToast={showToast} />}
    <Toast message={toast} />
  </div>;
}
