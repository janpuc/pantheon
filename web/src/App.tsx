import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from "react";
import { Activity, Brain, Command, FolderKanban, GitBranch, History, Keyboard, MessageSquare, MoreHorizontal, Scale, Settings, SlidersHorizontal, Sparkles, X } from "lucide-react";
import { answerBlockedV2, ApiError, apiFetch, ArtifactBundle, AuthInfo, createRule, createSketch, createWatcher, fetchSnapshotV2, ForgeChange, formatApiError, getLatestReveal, getRunSteps, getSavedToken, guardOverride, listAgentsV2, listForgeChanges, listRules, listSketches, makeSpaceLive, onConnectivityChange, onUnauthorized, pickArena, Project, ProjectDetail, promoteSketch, remixArena, resumeSpace, RunItem, RunSteer, RunStep, setConnectivityReconnecting, setRuleEnabled, setSavedToken, startArena, startCook, StatusResponse, steerRun, StreamEventRecord, subscribeEventsV2, subscribeRealtime, undoForgeChange, type AgentV2, type Arena, type BlockedItemV2, type MorningReveal, type PreviewV2, type PromoteSketchInput, type Sketch, type V2Event, type V2Snapshot, type WhereWeAreCard } from "./api";
import { agentDisplayName, applyAgentEvent, applyBlockedEvent, applyPreviewEvent, applyProjectEvent, previewFromEvent } from "./agents";
import { foldRunCards, orderRunCards } from "./runCards";
import { clearActiveE2EEKey } from "./auth/passkey";
import { loadLocalSnapshot, saveLocalSnapshot, syncSnapshotFromServer } from "./sync/localStore";
import { SignInScreen } from "./components/SignInScreen";
import type { ArtifactModalState } from "./components/ArtifactDrawer";
import AgentDiveView, { AgentHistoryView } from "./components/AgentDiveView";
import { BlockedBanner } from "./components/BlockedBanner";
import { buildGroupedModelOptions, Dialog, Kbd, OculusBeam, shortModelName, Toast } from "./ui";
import { ChatMessage, computeOutputTokensPerSec, runWithToast } from "./utils";

const StreamView = lazy(() => import("./components/StreamView"));
const ForgeView = lazy(() => import("./components/ForgeView"));
const ProjectsView = lazy(() => import("./components/ProjectsView"));
const PolicyDrawer = lazy(() => import("./PolicyDrawer"));
const SettingsDrawer = lazy(() => import("./SettingsDrawer"));
const StepRailModal = lazy(() => import("./StepRail"));
const CompareDrawer = lazy(() => import("./components/CompareDrawer"));
const BrainDrawer = lazy(() => import("./components/BrainDrawer"));
const ProjectDrawer = lazy(() => import("./components/ProjectDrawer"));
const QuotasDrawer = lazy(() => import("./components/QuotasDrawer"));
const ArtifactDrawer = lazy(() => import("./components/ArtifactDrawer"));
const PeekDialog = lazy(() => import("./components/PeekDialog"));
const SparkDialog = lazy(() => import("./components/AppDialogs").then((m) => ({ default: m.SparkDialog })));
const CommandPalette = lazy(() => import("./components/AppDialogs").then((m) => ({ default: m.CommandPalette })));
const ShortcutsDialog = lazy(() => import("./components/AppDialogs").then((m) => ({ default: m.ShortcutsDialog })));
const MobileMenuDialog = lazy(() => import("./components/AppDialogs").then((m) => ({ default: m.MobileMenuDialog })));

type PanelId = "runs" | "policy" | "settings" | "brain" | "compare" | "cmd" | "peek" | "shortcuts" | "mobileMenu" | "spark" | "spaces";

// mapStreamEvents turns the stored events into the conversation. The milestones of a run
// fold into one run card below the reply of the turn that started the run.
function mapStreamEvents(stored: StreamEventRecord[]): ChatMessage[] {
  const events = orderRunCards(stored);
  const cards = foldRunCards(events);
  const cardAt = new Map(Array.from(cards.values()).map((c) => [c.firstEventId, c.card]));
  const out: ChatMessage[] = [];
  for (const e of events) {
    if (e.kind === "run_card") {
      const card = cardAt.get(e.id);
      if (card) out.push({ id: `run-${card.runId}`, role: "run", text: "", run: card, project_id: e.project_id });
      continue;
    }
    if (e.kind !== "user_msg" && e.kind !== "assistant_msg") continue;
    out.push({
      id: e.id,
      role: e.kind === "user_msg" ? "user" : "assistant",
      text: e.payload?.text || "",
      thinking: e.payload?.thinking,
      work_role: e.payload?.role,
      model: e.payload?.model,
      route_reason: e.payload?.route_reason,
      quota_warning: e.payload?.quota_warning,
      project_id: e.project_id,
      input_tokens: e.payload?.input_tokens,
      cached_tokens: e.payload?.cached_tokens,
      output_tokens: e.payload?.output_tokens,
      cost_usd: e.payload?.cost_usd,
      ttft_ms: e.payload?.ttft_ms,
      duration_ms: e.payload?.duration_ms,
      tokens_per_sec: computeOutputTokensPerSec({
        outputTokens: e.payload?.output_tokens,
        durationMs: e.payload?.duration_ms,
        ttftMs: e.payload?.ttft_ms,
        reportedTokPerSec: e.payload?.tokens_per_sec,
      }),
      tool_traces: e.payload?.tool_traces,
      attachments: e.payload?.attachments,
      dispatches: e.payload?.dispatches,
    });
  }
  return out;
}

function slugSpaceName(raw: string): string {
  return raw.trim().toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 48).replace(/-+$/g, "");
}

function morningRevealKey(reveal: MorningReveal): string {
  return `${reveal.space_id || ""}|${reveal.generated_at || ""}|${reveal.summary || ""}`;
}

function parseMorningReveal(raw: unknown): MorningReveal | null {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  const record = raw as Record<string, unknown>;
  const strings = (value: unknown): string[] => (Array.isArray(value) ? value.filter((item): item is string => typeof item === "string") : []);
  const quotaRaw = record.quota_spent && typeof record.quota_spent === "object" && !Array.isArray(record.quota_spent) ? (record.quota_spent as Record<string, unknown>) : {};
  const poolsRaw = quotaRaw.pool_used_pct && typeof quotaRaw.pool_used_pct === "object" && !Array.isArray(quotaRaw.pool_used_pct) ? (quotaRaw.pool_used_pct as Record<string, unknown>) : null;
  const pools = poolsRaw ? Object.fromEntries(Object.entries(poolsRaw).filter(([, value]) => typeof value === "number")) as Record<string, number> : undefined;
  const summary = typeof record.summary === "string" ? record.summary : "";
  const goal = typeof record.goal === "string" ? record.goal : undefined;
  const shipped = strings(record.shipped);
  const previews = strings(record.previews);
  if (!summary && !goal && shipped.length === 0 && previews.length === 0) return null;
  return {
    space_id: typeof record.space_id === "string" ? record.space_id : undefined,
    goal,
    shipped,
    previews,
    rolled_back: strings(record.rolled_back),
    parked_notes: strings(record.parked_notes),
    quota_spent: {
      input_tokens: typeof quotaRaw.input_tokens === "number" ? quotaRaw.input_tokens : 0,
      output_tokens: typeof quotaRaw.output_tokens === "number" ? quotaRaw.output_tokens : 0,
      tokens: typeof quotaRaw.tokens === "number" ? quotaRaw.tokens : 0,
      cost_usd: typeof quotaRaw.cost_usd === "number" ? quotaRaw.cost_usd : 0,
      ...(pools ? { pool_used_pct: pools } : {}),
    },
    myth_discovery: typeof record.myth_discovery === "string" ? record.myth_discovery : undefined,
    summary,
    generated_at: typeof record.generated_at === "string" ? record.generated_at : undefined,
  };
}

function parseCookArgs(rest: string): { goal: string; until_at?: string; max_pool_used_pct: number } | null {
  const fields = rest.trim().split(/\s+/).filter(Boolean);
  const goalParts: string[] = [];
  let untilAt: string | undefined;
  let capPct = 40;
  for (let i = 0; i < fields.length; i++) {
    const field = fields[i];
    if (field === "--until" || field.startsWith("--until=")) {
      let value = field.startsWith("--until=") ? field.slice(8) : "";
      if (field === "--until") {
        if (i + 1 >= fields.length) return null;
        value = fields[++i];
      }
      const match = /^(\d{1,2}):(\d{2})$/.exec(value.trim());
      if (!match) return null;
      const hh = Number(match[1]);
      const mm = Number(match[2]);
      if (hh < 0 || hh > 23 || mm < 0 || mm > 59) return null;
      const base = new Date();
      const target = new Date(base.getFullYear(), base.getMonth(), base.getDate(), hh, mm, 0, 0);
      if (target.getTime() <= base.getTime()) target.setDate(target.getDate() + 1);
      untilAt = target.toISOString();
    } else if (field === "--cap" || field.startsWith("--cap=")) {
      let value = field.startsWith("--cap=") ? field.slice(6) : "";
      if (field === "--cap") {
        if (i + 1 >= fields.length) return null;
        value = fields[++i];
      }
      const parsed = Number(value);
      if (!Number.isFinite(parsed) || parsed <= 0 || parsed > 100) return null;
      capPct = parsed;
    } else if (field.startsWith("--")) {
      return null;
    } else {
      goalParts.push(field);
    }
  }
  const goal = goalParts.join(" ").trim();
  if (!goal) return null;
  return { goal, ...(untilAt ? { until_at: untilAt } : {}), max_pool_used_pct: capPct };
}

function watchDefaultConfigKey(kind: string): string {
  if (kind === "live") return "url";
  if (kind === "schedule") return "prompt";
  return "target";
}

function parseWatchArgs(rest: string): { kind: string; config: Record<string, unknown> } | null {
  const fields = rest.trim().split(/\s+/).filter(Boolean);
  if (fields.length === 0) return null;
  const kind = fields[0].toLowerCase();
  if (!["ci", "live", "schedule", "deps", "logs", "upstream"].includes(kind)) return null;
  const cfgText = fields.slice(1).join(" ").trim();
  const config: Record<string, unknown> = {};
  if (cfgText) {
    if (cfgText.startsWith("{")) {
      try {
        const parsed = JSON.parse(cfgText) as unknown;
        if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return null;
        Object.assign(config, parsed);
      } catch {
        return null;
      }
    } else if (cfgText.includes("=")) {
      for (const token of fields.slice(1)) {
        const eq = token.indexOf("=");
        if (eq <= 0) {
          config[watchDefaultConfigKey(kind)] = cfgText;
          break;
        }
        config[token.slice(0, eq).trim()] = token.slice(eq + 1).trim();
      }
    } else {
      config[watchDefaultConfigKey(kind)] = cfgText;
    }
  }
  return { kind, config };
}

export default function App() {
  const [dark, setDark] = useState(() => { const s = localStorage.getItem("pantheon_theme"); return s ? s === "dark" : true; });
  // The Stream is the only surface. History and advanced tools open over or inside it.
  const [changesOpen, setChangesOpen] = useState<{ open: boolean; focusId?: string }>({ open: false });
  const [agentHistoryOpen, setAgentHistoryOpen] = useState(false);
  const [focusedAgent, setFocusedAgent] = useState<AgentV2 | null>(null);
  const [agents, setAgents] = useState<AgentV2[]>([]);
  const [blocked, setBlocked] = useState<BlockedItemV2[]>([]);
  const [previews, setPreviews] = useState<PreviewV2[]>([]);
  const [arena, setArena] = useState<Arena | null>(null);
  const [v2Events, setV2Events] = useState<V2Event[]>([]);
  const [v2Connected, setV2Connected] = useState(false);
  const [v2Usage, setV2Usage] = useState<V2Snapshot["usage"] | null>(null);
  const [auth, setAuth] = useState<AuthInfo | null>(null);
  const [tokenInput, setTokenInput] = useState("");
  const [authError, setAuthError] = useState("");
  const [status, setStatus] = useState<StatusResponse | null>(null);
  const [forgeChanges, setForgeChanges] = useState<ForgeChange[]>([]);
  const [projects, setProjects] = useState<Project[]>([]);
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [mountedProject, setMountedProject] = useState("");
  const [latestReveal, setLatestReveal] = useState<MorningReveal | null>(null);
  const [whereWeAre, setWhereWeAre] = useState<WhereWeAreCard | null>(null);
  const [autocompleteEnabled, setAutocompleteEnabled] = useState(() => localStorage.getItem("pantheon_autocomplete") !== "false");

  const [sseConnected, setSseConnected] = useState(false);
  const [realtimeConnected, setRealtimeConnected] = useState(false);
  const [apiReconnecting, setApiReconnecting] = useState(false);
  const [replicaSyncing, setReplicaSyncing] = useState(false);
  const [browserOffline, setBrowserOffline] = useState(() => (typeof navigator !== "undefined" ? !navigator.onLine : false));

  const [panel, setPanel] = useState<PanelId | null>(null);
  const [peekInitialQ, setPeekInitialQ] = useState("");
  const [inspectedRun, setInspectedRun] = useState<RunItem | null>(null);
  const [inspectedSteps, setInspectedSteps] = useState<RunStep[]>([]);
  const [inspectedSteers, setInspectedSteers] = useState<RunSteer[]>([]);
  const [inspectedLoadErr, setInspectedLoadErr] = useState<{ message: string; detail?: string } | null>(null);
  const [liveActiveSteps, setLiveActiveSteps] = useState<Record<string, RunStep>>({});
  const [selectedProject, setSelectedProject] = useState<ProjectDetail | null>(null);
  const [artifactModal, setArtifactModal] = useState<ArtifactModalState | null>(null);
  const [openCardMenuId, setOpenCardMenuId] = useState("");
  const [refreshingQuotas, setRefreshingQuotas] = useState(false);
  const [toast, setToast] = useState("");

  const composerInputRef = useRef<HTMLInputElement | null>(null);
  const gPressedRef = useRef(0);
  const undoRetryRef = useRef<(retryAfter?: boolean) => Promise<void>>(async () => {});
  const mountedProjectRef = useRef(mountedProject);
  const activeSketchRef = useRef("");
  const v2WatermarkRef = useRef(0);
  const undoForgeRef = useRef<(changeId: string, label: string) => Promise<void>>(async () => {});
  const inspectedRunRef = useRef<RunItem | null>(inspectedRun);
  const selectedProjectRef = useRef<ProjectDetail | null>(selectedProject);
  const isStreamingRef = useRef(false);
  const realtimeConnectedRef = useRef(realtimeConnected);
  const prevRealtimeConnectedRef = useRef(false);
  const projectsRef = useRef<Project[]>(projects);
  const forgeChangesRef = useRef<ForgeChange[]>(forgeChanges);
  const statusRef = useRef<StatusResponse | null>(status);
  const rawEventsRef = useRef<StreamEventRecord[]>([]);
  const persistTimerRef = useRef<number | null>(null);

  mountedProjectRef.current = mountedProject;
  inspectedRunRef.current = inspectedRun;
  selectedProjectRef.current = selectedProject;
  isStreamingRef.current = messages.some((m) => m.streaming);
  realtimeConnectedRef.current = realtimeConnected;
  projectsRef.current = projects;
  forgeChangesRef.current = forgeChanges;
  statusRef.current = status;

  const schedulePersistReplica = useCallback(() => {
    if (persistTimerRef.current !== null) {
      window.clearTimeout(persistTimerRef.current);
    }
    persistTimerRef.current = window.setTimeout(() => {
      persistTimerRef.current = null;
      void saveLocalSnapshot({
        spaces: projectsRef.current,
        forgeChanges: forgeChangesRef.current,
        events: rawEventsRef.current,
        status: statusRef.current,
        updatedAt: Date.now(),
      });
    }, 120);
  }, []);

  useEffect(() => {
    return () => {
      if (persistTimerRef.current !== null) {
        window.clearTimeout(persistTimerRef.current);
      }
    };
  }, []);

  const showToast = useCallback((msg: string) => {
    setToast(msg);
    window.setTimeout(() => setToast((cur) => (cur === msg ? "" : cur)), 2400);
  }, []);

  useEffect(() => {
    document.documentElement.classList.toggle("dark", dark);
    localStorage.setItem("pantheon_theme", dark ? "dark" : "light");
  }, [dark]);

  const refreshStatus = useCallback(async () => {
    try {
      const st = await apiFetch<StatusResponse>("/api/v1/status");
      statusRef.current = st;
      setStatus(st);
      if (st.active_run_steps) setLiveActiveSteps((prev) => ({ ...prev, ...st.active_run_steps }));
      const curRun = inspectedRunRef.current;
      if (curRun && st.recent_runs) {
        const updated = st.recent_runs.find((r) => r.id === curRun.id);
        if (updated) setInspectedRun(updated);
      }
      schedulePersistReplica();
    } catch (err) { console.error("refresh status error:", err); }
  }, [schedulePersistReplica]);

  const refreshForge = useCallback(async () => {
    try {
      const changes = await listForgeChanges();
      forgeChangesRef.current = changes;
      setForgeChanges(changes);
      schedulePersistReplica();
    } catch (err) { console.error("refresh forge error:", err); }
  }, [schedulePersistReplica]);

  const refreshProjects = useCallback(async () => {
    try {
      const projs = await apiFetch<{ projects: Project[] }>("/api/v1/projects");
      const list = projs.projects || [];
      projectsRef.current = list;
      setProjects(list);
      schedulePersistReplica();
    } catch (err) { console.error("refresh projects error:", err); }
  }, [schedulePersistReplica]);

  const refreshEvents = useCallback(async (projectId?: string) => {
    if (isStreamingRef.current) return;
    const pid = projectId !== undefined ? projectId : mountedProjectRef.current;
    try {
      const evs = await apiFetch<{ events: StreamEventRecord[] }>(`/api/v1/stream/events${pid ? `?project_id=${encodeURIComponent(pid)}` : ""}`);
      const list = evs.events || [];
      if (!pid) {
        rawEventsRef.current = list;
        schedulePersistReplica();
      }
      if (!isStreamingRef.current) {
        setMessages(mapStreamEvents(list));
      }
    } catch (err) { console.error("refresh events error:", err); }
  }, [schedulePersistReplica]);

  const syncReplicaSnapshot = useCallback(async () => {
    setReplicaSyncing(true);
    try {
      const res = await syncSnapshotFromServer("", getSavedToken());
      if (res.status === "updated" && res.snapshot) {
        const snap = res.snapshot;
        projectsRef.current = snap.spaces;
        forgeChangesRef.current = snap.forgeChanges;
        rawEventsRef.current = snap.events;
        setProjects(snap.spaces);
        setForgeChanges(snap.forgeChanges);
        if (snap.status) {
          statusRef.current = snap.status;
          setStatus(snap.status);
          if (snap.status.active_run_steps) {
            setLiveActiveSteps((prev) => ({ ...prev, ...snap.status!.active_run_steps }));
          }
        }
        if (!isStreamingRef.current) {
          const pid = mountedProjectRef.current;
          const visibleEvents = pid ? snap.events.filter((ev) => ev.project_id === pid) : snap.events;
          setMessages(mapStreamEvents(visibleEvents));
        }
      }
    } finally {
      setReplicaSyncing(false);
    }
  }, []);

  const refreshInspectedSteps = useCallback(async (runId: string) => {
    try {
      const res = await getRunSteps(runId);
      if (inspectedRunRef.current?.id === runId) {
        setInspectedSteps(res.steps);
        setInspectedSteers(res.steers);
      }
    } catch { /* keep last known steps */ }
  }, []);

  const refreshSelectedProject = useCallback(async (projectId: string) => {
    try {
      const detail = await apiFetch<ProjectDetail>(`/api/v1/projects/${encodeURIComponent(projectId)}`);
      if (selectedProjectRef.current?.project.id === projectId) {
        setSelectedProject(detail);
      }
    } catch { /* ignore if project was deleted */ }
  }, []);

  const acceptReveal = useCallback((reveal: MorningReveal | null, force = false) => {
    if (!reveal) return;
    const key = morningRevealKey(reveal);
    try {
      if (!force && key && localStorage.getItem("pantheon_reveal_seen") === key) return;
    } catch { /* ignore storage errors */ }
    setLatestReveal(reveal);
  }, []);

  const dismissReveal = useCallback(() => {
    setLatestReveal((prev) => {
      if (prev) {
        try { localStorage.setItem("pantheon_reveal_seen", morningRevealKey(prev)); } catch { /* ignore storage errors */ }
      }
      return null;
    });
  }, []);

  const applyV2Snapshot = useCallback((snap: V2Snapshot) => {
    const watermark = Number.isFinite(snap.watermark_seq) ? snap.watermark_seq : 0;
    if (watermark > v2WatermarkRef.current) v2WatermarkRef.current = watermark;
    setAgents(snap.agents || []);
    setBlocked(snap.blocked || []);
    setPreviews(snap.previews || []);
    setV2Usage(snap.usage || null);
    acceptReveal(parseMorningReveal(snap.latest_reveal));
    if (snap.spaces) {
      projectsRef.current = snap.spaces;
      setProjects(snap.spaces);
      schedulePersistReplica();
    }
  }, [schedulePersistReplica, acceptReveal]);

  const applyV2Event = useCallback((event: V2Event) => {
    setV2Events((prev) => [...prev.slice(-299), event]);
    if (event.kind === "msg.reveal") acceptReveal(parseMorningReveal(event.data));
    if (event.kind.startsWith("agent.")) setAgents((prev) => applyAgentEvent(prev, event));
    if (event.kind.startsWith("preview.")) {
      setPreviews((prev) => applyPreviewEvent(prev, event));
      const preview = previewFromEvent(event);
      if (preview) {
        setAgents((prev) => prev.map((agent) => {
          if (agent.id !== preview.agent_id && agent.name !== preview.agent_id) return agent;
          if (event.kind === "preview.expired" || preview.status.toLowerCase() === "expired") {
            return { ...agent, preview_url: undefined, screenshot_artifact_id: undefined };
          }
          return { ...agent, preview_url: preview.url, screenshot_artifact_id: preview.artifact_id };
        }));
      }
    }
    if (event.kind === "blocked.opened" || event.kind === "blocked.closed") {
      setBlocked((prev) => applyBlockedEvent(prev, event));
    }
    if (event.kind.startsWith("space.")) {
      setProjects((prev) => {
        const next = applyProjectEvent(prev, event);
        projectsRef.current = next;
        return next;
      });
    }
  }, [acceptReveal]);

  const refreshV2Snapshot = useCallback(async () => {
    try {
      const snap = await fetchSnapshotV2();
      applyV2Snapshot(snap);
    } catch (err) {
      console.error("refresh v2 snapshot error:", err);
    }
  }, [applyV2Snapshot]);

  const refreshAgentsV2 = useCallback(async () => {
    try {
      const list = await listAgentsV2("", 200);
      setAgents(list);
    } catch (err) {
      console.error("refresh agents error:", err);
    }
  }, []);

  const diveAgent = useCallback((agent: AgentV2) => {
    setFocusedAgent(agent);
    setAgentHistoryOpen(false);
    setChangesOpen({ open: false });
    setPanel(null);
  }, []);

  const stepOutAgent = useCallback(() => {
    setFocusedAgent(null);
    setAgentHistoryOpen(false);
  }, []);

  const openAgentHistory = useCallback(() => {
    setFocusedAgent(null);
    setChangesOpen({ open: false });
    setPanel(null);
    setAgentHistoryOpen(true);
    void refreshAgentsV2();
  }, [refreshAgentsV2]);

  const openChanges = useCallback((focusId?: string) => {
    setChangesOpen({ open: true, focusId });
  }, []);

  const handleAnswerBlocked = useCallback(async (id: string, answer: string) => {
    const removed = blocked.find((item) => item.id === id);
    setBlocked((prev) => prev.filter((item) => item.id !== id));
    try {
      await answerBlockedV2(id, answer);
    } catch (err) {
      if (removed) {
        setBlocked((prev) => {
          if (prev.some((item) => item.id === removed.id)) return prev;
          return [...prev, removed].sort((a, b) => (a.opened_at || "").localeCompare(b.opened_at || "") || a.id.localeCompare(b.id));
        });
      }
      showToast(`Answer failed: ${formatApiError(err, "Could not answer the blocked item").message}`);
    }
  }, [blocked, showToast]);

  const surfaceSketch = useCallback((sk: Sketch) => {
    if (!sk) return;
    if (sk.id) activeSketchRef.current = sk.id;
    if (sk.agent_id) {
      const status = sk.status === "promoted" ? "succeeded" : sk.status === "discarded" ? "abandoned" : "waiting";
      const agent: AgentV2 = {
        id: sk.agent_id,
        space_id: sk.space_id || "",
        name: sk.name || "sketch",
        purpose: "sketch",
        intent: sk.prompt || "",
        status,
        model: sk.model || "",
        started_at: sk.created_at || new Date().toISOString(),
        preview_url: sk.preview_url,
        screenshot_artifact_id: sk.screenshot_artifact_id,
        latest_step_summary: sk.summary || sk.status || "ready",
      };
      setAgents((prev) => {
        const idx = prev.findIndex((item) => item.id === agent.id);
        if (idx < 0) return [...prev, agent];
        const next = [...prev];
        next[idx] = { ...next[idx], ...agent };
        return next;
      });
    }
    if (sk.preview_url) {
      const now = new Date().toISOString();
      const preview: PreviewV2 = {
        id: sk.preview_id || `sketch:${sk.id}`,
        agent_id: sk.agent_id,
        space_id: sk.space_id,
        kind: sk.kind || "static",
        url: sk.preview_url,
        artifact_id: sk.screenshot_artifact_id,
        status: "ready",
        created_at: sk.created_at || now,
        updated_at: sk.updated_at || now,
      };
      setPreviews((prev) => {
        const keyOf = (item: PreviewV2) => item.id || `${item.agent_id}:${item.url || ""}`;
        const idx = prev.findIndex((item) => keyOf(item) === keyOf(preview) || (item.agent_id === preview.agent_id && item.url === preview.url));
        if (idx < 0) return [...prev, preview];
        const next = [...prev];
        next[idx] = { ...next[idx], ...preview, id: next[idx].id || preview.id };
        return next;
      });
    }
  }, []);

  const handleOverrideBlocked = useCallback(async (item: BlockedItemV2, reason: string) => {
    const removed = blocked.find((entry) => entry.id === item.id);
    setBlocked((prev) => prev.filter((entry) => entry.id !== item.id));
    try {
      await guardOverride({
        space_id: item.space_id,
        agent_id: item.agent_id || "",
        blocked_id: item.id,
        command: item.command || "",
        rule: item.rule || "",
        reason,
      });
      showToast("Approved once");
      void refreshV2Snapshot();
    } catch (err) {
      if (removed) {
        setBlocked((prev) => {
          if (prev.some((entry) => entry.id === removed.id)) return prev;
          return [...prev, removed].sort((a, b) => (a.opened_at || "").localeCompare(b.opened_at || "") || a.id.localeCompare(b.id));
        });
      }
      showToast(`Approve failed: ${formatApiError(err, "Could not approve the override").message}`);
    }
  }, [blocked, showToast, refreshV2Snapshot]);

  const handlePickArena = useCallback(async (agentID: string) => {
    const current = arena;
    if (!current) return;
    try {
      const updated = await pickArena(current.id, { winner_agent_id: agentID });
      setArena(updated);
      const winner = [...(updated.variants || []), ...(updated.remixes || [])].find((variant) => variant.agent_id === agentID || variant.agent_id === updated.winner_agent_id);
      showToast(`Picked ${winner?.name || agentID}`);
      void refreshV2Snapshot();
    } catch (err) {
      showToast(`Pick failed: ${formatApiError(err).message}`);
      throw err;
    }
  }, [arena, showToast, refreshV2Snapshot]);

  const handleRemixArena = useCallback(async (instruction: string) => {
    const current = arena;
    if (!current) return;
    try {
      const updated = await remixArena(current.id, instruction);
      setArena(updated);
      showToast("Arena remix ready");
      void refreshV2Snapshot();
    } catch (err) {
      showToast(`Remix failed: ${formatApiError(err).message}`);
      throw err;
    }
  }, [arena, showToast, refreshV2Snapshot]);

  const handleSlashCommand = useCallback((raw: string): boolean => {
    const trimmed = raw.trim();
    if (!trimmed.startsWith("/")) return false;
    const [commandRaw, ...restParts] = trimmed.split(/\s+/);
    const command = commandRaw.toLowerCase();
    const rest = restParts.join(" ").trim();
    switch (command) {
      case "/history":
        openAgentHistory();
        return true;
      case "/changes":
        openChanges();
        return true;
      case "/in": {
        if (!rest) {
          setPanel("spaces");
          return true;
        }
        const lower = rest.toLowerCase();
        const agent = agents.find((item) => (item.id || "").toLowerCase() === lower || agentDisplayName(item).toLowerCase() === lower);
        if (agent) {
          diveAgent(agent);
          return true;
        }
        const space = projects.find((item) => (item.id || "").toLowerCase() === lower || (item.name || "").toLowerCase() === lower);
        if (space) {
          setMountedProject(space.id);
          setFocusedAgent(null);
          setAgentHistoryOpen(false);
          setChangesOpen({ open: false });
          setPanel(null);
          return true;
        }
        showToast(`No Agent or Space named ${rest}`);
        return true;
      }
      case "/out":
        if (focusedAgent) setFocusedAgent(null);
        else if (agentHistoryOpen) setAgentHistoryOpen(false);
        else if (changesOpen.open) setChangesOpen({ open: false });
        else if (mountedProject) setMountedProject("");
        return true;
      case "/answer": {
        if (!rest) {
          showToast("Type /answer followed by your answer");
          return true;
        }
        const first = blocked[0];
        if (!first) {
          showToast("Nothing is blocked right now");
          return true;
        }
        if (first.kind === "irreversible") {
          void handleOverrideBlocked(first, rest);
          return true;
        }
        void handleAnswerBlocked(first.id, rest);
        return true;
      }
      case "/sketch": {
        if (!rest) {
          showToast("Type /sketch followed by an idea");
          return true;
        }
        void (async () => {
          try {
            const sketch = await createSketch({ prompt: rest });
            surfaceSketch(sketch);
            showToast(`Sketch ${sketch.name || sketch.id} ready`);
            void refreshV2Snapshot();
          } catch (err) {
            showToast(`Sketch failed: ${formatApiError(err).message}`);
          }
        })();
        return true;
      }
      case "/promote": {
        void (async () => {
          try {
            let id = activeSketchRef.current;
            if (!id) {
              const sketches = await listSketches();
              const active = sketches.find((sketch) => (sketch.status || "").toLowerCase() === "active") || sketches[0];
              id = active?.id || "";
            }
            if (!id) {
              showToast("No Sketch to promote. Start one with /sketch <idea>.");
              return;
            }
            const input: PromoteSketchInput = {};
            if (rest) {
              input.name = rest;
              input.space_id = slugSpaceName(rest) || undefined;
            }
            const promoted = await promoteSketch(id, input);
            const spaceID = promoted.promoted_space_id || input.space_id || "";
            activeSketchRef.current = "";
            if (spaceID) {
              surfaceSketch(promoted);
              setMountedProject(spaceID);
              setFocusedAgent(null);
              setAgentHistoryOpen(false);
              setChangesOpen({ open: false });
              setPanel(null);
              void refreshProjects();
            }
            showToast(`Promoted Sketch to ${spaceID || "Space"}`);
            void refreshV2Snapshot();
          } catch (err) {
            showToast(`Promote failed: ${formatApiError(err).message}`);
          }
        })();
        return true;
      }
      case "/arena": {
        if (!rest) {
          showToast("Type /arena followed by an idea");
          return true;
        }
        void (async () => {
          try {
            let spaceID = mountedProjectRef.current;
            if (!spaceID) {
              spaceID = "play";
              try {
                await apiFetch("/api/v1/projects", { method: "POST", json: { id: spaceID, name: "Play", stage: "building" } });
              } catch {
                // The Arena request reports any setup failure.
              }
            }
            const created = await startArena({ space_id: spaceID, prompt: rest });
            setArena(created);
            showToast(`Arena started with ${created.variants?.length || 0} variants`);
            void refreshV2Snapshot();
          } catch (err) {
            showToast(`Arena failed: ${formatApiError(err).message}`);
          }
        })();
        return true;
      }
      case "/pick": {
        if (!rest) {
          showToast("Type /pick followed by an agent name");
          return true;
        }
        if (!arena) {
          showToast("Start an Arena with /arena <idea> first.");
          return true;
        }
        const lower = rest.toLowerCase();
        const match = [...(arena.variants || []), ...(arena.remixes || [])].find((variant) =>
          [variant.agent_id, variant.name, variant.label].some((value) => (value || "").toLowerCase() === lower)
        );
        void handlePickArena(match?.agent_id || rest).catch(() => {});
        return true;
      }
      case "/remix": {
        if (!rest) {
          showToast("Type /remix followed by an instruction");
          return true;
        }
        if (!arena) {
          showToast("Start an Arena with /arena <idea> first.");
          return true;
        }
        void handleRemixArena(rest).catch(() => {});
        return true;
      }
      case "/cook": {
        const space = mountedProjectRef.current;
        if (!space) {
          showToast("Mount a Space first with /in <space>.");
          return true;
        }
        const parsed = parseCookArgs(rest);
        if (!parsed) {
          showToast("Usage: /cook <goal> [--until HH:MM] [--cap 40]");
          return true;
        }
        void (async () => {
          try {
            const reveal = await startCook({ space_id: space, ...parsed });
            acceptReveal(reveal, true);
            showToast("Morning Reveal ready");
            void refreshV2Snapshot();
          } catch (err) {
            showToast(`Cook failed: ${formatApiError(err).message}`);
          }
        })();
        return true;
      }
      case "/live": {
        const space = mountedProjectRef.current;
        if (!space) {
          showToast("Mount a Space first with /in <space>.");
          return true;
        }
        const slug = rest.trim();
        void (async () => {
          try {
            const result = await makeSpaceLive(space, slug ? { slug } : {});
            showToast(result.warning ? `Live at ${result.url}. ${result.warning}` : `Live at ${result.url}`);
            void refreshV2Snapshot();
            void refreshProjects();
          } catch (err) {
            showToast(`Make live failed: ${formatApiError(err).message}`);
          }
        })();
        return true;
      }
      case "/rule": {
        const [titleRaw, ...patternParts] = rest.split("|");
        const title = (titleRaw || "").trim();
        const pattern = patternParts.join("|").trim();
        if (!title || !pattern) {
          showToast("Usage: /rule <title> | <regex>");
          return true;
        }
        void (async () => {
          try {
            const rule = await createRule({ space_id: mountedProjectRef.current || "", title, kind: "regex_forbid", spec: { pattern } });
            showToast(`Rule added: ${rule.title}`);
          } catch (err) {
            showToast(`Rule failed: ${formatApiError(err).message}`);
          }
        })();
        return true;
      }
      case "/rules": {
        const args = rest.trim().split(/\s+/).filter(Boolean);
        const space = mountedProjectRef.current || undefined;
        void (async () => {
          try {
            if (args.length === 0) {
              const rules = await listRules(space);
              showToast(rules.length ? `Rules: ${rules.map((rule, index) => `${index + 1}. ${rule.title} (${rule.enabled ? "enabled" : "disabled"})`).join(", ")}` : "No rules yet.");
              return;
            }
            const action = args[args.length - 1].toLowerCase();
            if ((action !== "on" && action !== "off") || args.length < 2) {
              showToast("Usage: /rules [number|id] [on|off]");
              return;
            }
            const target = args.slice(0, -1).join(" ");
            const rules = await listRules(space);
            const rule = /^\d+$/.test(target) ? rules[Number(target) - 1] : rules.find((item) => item.id === target || item.title.toLowerCase() === target.toLowerCase());
            if (!rule) {
              showToast(`Rule not found: ${target}`);
              return;
            }
            const updated = await setRuleEnabled(rule.id, action === "on");
            showToast(action === "on" ? `Rule enabled: ${updated.title}` : `Rule disabled: ${updated.title}`);
          } catch (err) {
            showToast(`Rules failed: ${formatApiError(err).message}`);
          }
        })();
        return true;
      }
      case "/watch": {
        const space = mountedProjectRef.current;
        if (!space) {
          showToast("Mount a Space first with /in <space>.");
          return true;
        }
        const parsed = parseWatchArgs(rest);
        if (!parsed) {
          showToast("Usage: /watch <ci|live|schedule> [config]");
          return true;
        }
        void (async () => {
          try {
            const watcher = await createWatcher({ space_id: space, kind: parsed.kind, config: parsed.config });
            showToast(`Watcher added: ${watcher.kind}`);
          } catch (err) {
            showToast(`Watcher failed: ${formatApiError(err).message}`);
          }
        })();
        return true;
      }
      case "/reveal": {
        void (async () => {
          try {
            const reveal = await getLatestReveal(mountedProjectRef.current || undefined);
            acceptReveal(reveal, true);
            showToast("Latest Morning Reveal");
          } catch (err) {
            showToast(`Reveal failed: ${formatApiError(err).message}`);
          }
        })();
        return true;
      }
      case "/dismiss": {
        dismissReveal();
        showToast("Dismissed Morning Reveal");
        return true;
      }
      default:
        return false;
    }
  }, [agents, projects, focusedAgent, agentHistoryOpen, changesOpen.open, mountedProject, blocked, arena, showToast, openAgentHistory, openChanges, diveAgent, handleAnswerBlocked, handleOverrideBlocked, handlePickArena, handleRemixArena, surfaceSketch, refreshV2Snapshot, refreshProjects, acceptReveal, dismissReveal]);

  const refreshForgeAndStatus = useCallback(async () => {
    await Promise.all([refreshForge(), refreshStatus()]);
  }, [refreshForge, refreshStatus]);

  const refreshAll = useCallback(async () => {
    await Promise.all([refreshStatus(), refreshForge(), refreshProjects(), refreshEvents(mountedProject)]);
  }, [mountedProject, refreshEvents, refreshForge, refreshProjects, refreshStatus]);

  useEffect(() => {
    let cancelled = false;
    const snapshotPromise = loadLocalSnapshot().then((snap) => {
      if (cancelled || !snap) return null;
      if (snap.spaces.length > 0 && projectsRef.current.length === 0) {
        projectsRef.current = snap.spaces;
        setProjects(snap.spaces);
      }
      if (snap.forgeChanges.length > 0 && forgeChangesRef.current.length === 0) {
        forgeChangesRef.current = snap.forgeChanges;
        setForgeChanges(snap.forgeChanges);
      }
      if (snap.events.length > 0 && rawEventsRef.current.length === 0) {
        rawEventsRef.current = snap.events;
        if (!isStreamingRef.current) {
          setMessages((prev) => (prev.length === 0 ? mapStreamEvents(snap.events) : prev));
        }
      }
      if (snap.status && !statusRef.current) {
        statusRef.current = snap.status;
        setStatus(snap.status);
        if (snap.status.active_run_steps) {
          setLiveActiveSteps((prev) => ({ ...snap.status!.active_run_steps, ...prev }));
        }
      }
      return snap;
    });

    void apiFetch<AuthInfo>("/api/v1/auth/me")
      .then((info) => {
        if (!cancelled) setAuth(info);
      })
      .catch(async (err: unknown) => {
        if (cancelled) return;
        const isNetworkFailure = err instanceof ApiError && err.code === "network_error";
        const cached = await snapshotPromise;
        if (!cancelled && isNetworkFailure && cached) {
          setAuth({ mode: "token", authenticated: true, login_url: "/api/v1/auth/oidc/login" });
          return;
        }
        if (!cancelled) {
          setAuth({ mode: "token", authenticated: false, login_url: "/api/v1/auth/oidc/login" });
        }
      });

    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => {
    const offUnauth = onUnauthorized(() => {
      setAuth((prev) => (prev && !prev.authenticated ? prev : { mode: prev?.mode || "token", authenticated: false, login_url: prev?.login_url || "/api/v1/auth/oidc/login" }));
      setAuthError("Session expired. Sign in again.");
    });
    const offConn = onConnectivityChange(setApiReconnecting);
    const onOffline = () => setBrowserOffline(true);
    const onOnline = () => {
      setBrowserOffline(false);
      setConnectivityReconnecting(false);
      void syncReplicaSnapshot();
    };
    window.addEventListener("offline", onOffline);
    window.addEventListener("online", onOnline);
    return () => { offUnauth(); offConn(); window.removeEventListener("offline", onOffline); window.removeEventListener("online", onOnline); };
  }, [syncReplicaSnapshot]);

  useEffect(() => {
    if (!auth?.authenticated) return;
    void syncReplicaSnapshot();
    void refreshAll();
  }, [auth?.authenticated, refreshAll, syncReplicaSnapshot]);

  useEffect(() => {
    let cancelled = false;
    setWhereWeAre(null);
    if (!mountedProject || !auth?.authenticated) return () => { cancelled = true; };
    void resumeSpace(mountedProject)
      .then((card) => { if (!cancelled) setWhereWeAre(card); })
      .catch(() => {});
    return () => { cancelled = true; };
  }, [mountedProject, auth?.authenticated]);

  useEffect(() => {
    if (!auth?.authenticated) {
      setV2Connected(false);
      return;
    }
    let cancelled = false;
    let unsubscribe: (() => void) | null = null;
    const start = async () => {
      let snap: V2Snapshot | null = null;
      try {
        snap = await fetchSnapshotV2();
      } catch (err) {
        console.error("load v2 snapshot error:", err);
      }
      if (cancelled) return;
      if (snap) applyV2Snapshot(snap);
      const after = snap?.watermark_seq ?? v2WatermarkRef.current;
      unsubscribe = subscribeEventsV2(after, {
        onEvent: (event) => {
          if (!cancelled) applyV2Event(event);
        },
        onConnectedChange: (connected) => {
          if (!cancelled) setV2Connected(connected);
        },
        onError: (err) => {
          console.error("v2 events error:", err);
        },
      });
    };
    void start();
    return () => {
      cancelled = true;
      unsubscribe?.();
      setV2Connected(false);
    };
  }, [auth?.authenticated, applyV2Snapshot, applyV2Event]);

  useEffect(() => {
    const wasConnected = prevRealtimeConnectedRef.current;
    prevRealtimeConnectedRef.current = realtimeConnected;
    if (!wasConnected && realtimeConnected && auth?.authenticated) {
      void syncReplicaSnapshot();
    }
  }, [realtimeConnected, auth?.authenticated, syncReplicaSnapshot]);

  useEffect(() => {
    if (!auth?.authenticated) return;
    return subscribeRealtime((pulse) => {
      switch (pulse.kind) {
        case "forge_updated":
          void refreshForge();
          break;
        case "run_updated":
          void Promise.all([refreshStatus(), refreshForge()]);
          if (inspectedRunRef.current && (!pulse.id || pulse.id === inspectedRunRef.current.id)) {
            void refreshInspectedSteps(inspectedRunRef.current.id);
          }
          if (selectedProjectRef.current && (!pulse.project_id || pulse.project_id === selectedProjectRef.current.project.id)) {
            void refreshSelectedProject(selectedProjectRef.current.project.id);
          }
          break;
        case "run_step":
          void Promise.all([refreshStatus(), refreshForge()]);
          if (inspectedRunRef.current && (!pulse.id || pulse.id === inspectedRunRef.current.id)) {
            void refreshInspectedSteps(inspectedRunRef.current.id);
          }
          break;
        case "inbox_updated":
          void refreshStatus();
          break;
        case "project_updated":
          void refreshProjects();
          if (selectedProjectRef.current && (!pulse.project_id || pulse.project_id === selectedProjectRef.current.project.id)) {
            void refreshSelectedProject(selectedProjectRef.current.project.id);
          }
          break;
        case "stream_event":
          if (!isStreamingRef.current && (!mountedProjectRef.current || !pulse.project_id || pulse.project_id === mountedProjectRef.current)) {
            void refreshEvents(mountedProjectRef.current);
          }
          break;
      }
    }, setRealtimeConnected);
  }, [auth?.authenticated, refreshEvents, refreshForge, refreshInspectedSteps, refreshProjects, refreshSelectedProject, refreshStatus]);

  useEffect(() => {
    if (!auth?.authenticated) return;
    const intervalMs = realtimeConnected ? 60_000 : 10_000;
    const id = window.setInterval(() => {
      if (document.visibilityState === "hidden") return;
      void refreshStatus();
      if (!realtimeConnected) {
        void refreshForge();
      }
    }, intervalMs);
    return () => window.clearInterval(id);
  }, [auth?.authenticated, realtimeConnected, refreshForge, refreshStatus]);

  useEffect(() => {
    if (!auth?.authenticated) return;
    const tok = getSavedToken();
    const es = new EventSource(tok ? `/api/v1/agui/stream?token=${encodeURIComponent(tok)}` : "/api/v1/agui/stream");
    es.onopen = () => setSseConnected(true);
    es.onerror = () => setSseConnected(false);
    const onRefresh = () => { if (!realtimeConnectedRef.current) void refreshAll(); };
    const onStep = (ev: MessageEvent) => {
      try {
        const st = (JSON.parse(ev.data) as { data?: RunStep })?.data;
        if (!st?.run_id) return;
        setLiveActiveSteps((prev) => ({ ...prev, [st.run_id]: st }));
        setInspectedSteps((prev) => {
          const cur = inspectedRunRef.current;
          if (cur && cur.id !== st.run_id) return prev;
          const idx = prev.findIndex((x) => x.id === st.id);
          if (idx >= 0) { const next = [...prev]; next[idx] = st; return next; }
          return [...prev, st].sort((a, b) => a.seq - b.seq);
        });
      } catch { /* ignore */ }
    };
    ["INBOX_UPDATED", "RUN_FINISHED", "RUN_STARTED", "STATE_DELTA", "RUN_STEER_QUEUED"].forEach((ev) => es.addEventListener(ev, onRefresh));
    ["RUN_STEP_STARTED", "RUN_STEP_PROGRESS", "RUN_STEP_DONE"].forEach((ev) => es.addEventListener(ev, onStep));
    return () => { es.close(); setSseConnected(false); };
  }, [auth?.authenticated, refreshAll]);

  useEffect(() => {
    const prefix = focusedAgent ? `${agentDisplayName(focusedAgent)} ` : agentHistoryOpen ? "History " : changesOpen.open ? "Changes " : mountedProject ? `/in ${mountedProject} ` : "";
    document.title = `${prefix}Stream - Pantheon`;
  }, [focusedAgent, agentHistoryOpen, changesOpen.open, mountedProject]);

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") { e.preventDefault(); setPanel((p) => (p === "cmd" ? null : "cmd")); return; }
      if ((e.metaKey || e.ctrlKey) && e.key === "/") { e.preventDefault(); setPanel((p) => (p === "shortcuts" ? null : "shortcuts")); return; }
      if (e.altKey && !e.metaKey && !e.ctrlKey) {
        const k = e.key.toLowerCase();
        if (e.code === "KeyF" || k === "f" || e.key === "ƒ") { e.preventDefault(); setPanel((p) => (p === "peek" ? null : "peek")); return; }
        if (e.code === "KeyZ" || k === "z" || e.key === "Ω") { e.preventDefault(); void undoRetryRef.current(false); return; }
        if (e.code === "KeyR" || k === "r" || e.key === "®") { e.preventDefault(); void undoRetryRef.current(true); return; }
      }
      if (e.key === "Escape" && !e.defaultPrevented) {
        const closeOrder: Array<[boolean, () => void]> = [
          [panel === "cmd" || panel === "peek" || panel === "shortcuts" || panel === "spark" || panel === "mobileMenu", () => setPanel(null)],
          [Boolean(artifactModal), () => setArtifactModal(null)],
          [Boolean(inspectedRun), () => setInspectedRun(null)],
          [changesOpen.open, () => setChangesOpen({ open: false })],
          [Boolean(focusedAgent), () => setFocusedAgent(null)],
          [agentHistoryOpen, () => setAgentHistoryOpen(false)],
          [panel !== null, () => setPanel(null)],
          [Boolean(selectedProject), () => setSelectedProject(null)],
          [Boolean(openCardMenuId), () => setOpenCardMenuId("")],
        ];
        const hit = closeOrder.find(([active]) => active);
        if (hit) { e.preventDefault(); hit[1](); }
        return;
      }
      const target = e.target as HTMLElement | null;
      if (["INPUT", "TEXTAREA", "SELECT"].includes(target?.tagName || "") || target?.isContentEditable || e.metaKey || e.ctrlKey || e.altKey) return;
      if (e.key === "h") { e.preventDefault(); openAgentHistory(); return; }
      if (e.key === "u") {
        e.preventDefault();
        const landed = [...forgeChangesRef.current].reverse().find((change) => change.status === "landed");
        if (landed) void undoForgeRef.current(landed.id, landed.display_id || landed.title || "the change");
        else void undoRetryRef.current(false);
        return;
      }
      if (e.key === "?") { e.preventDefault(); setPanel((p) => (p === "peek" ? null : "peek")); return; }
      if (e.key === "n") { e.preventDefault(); setPanel("spark"); return; }
      if (e.key === "/") {
        e.preventDefault();
        setPanel(null);
        setChangesOpen({ open: false });
        setFocusedAgent(null);
        setAgentHistoryOpen(false);
        window.setTimeout(() => composerInputRef.current?.focus(), 30);
        return;
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [changesOpen.open, focusedAgent, agentHistoryOpen, panel, artifactModal, inspectedRun, selectedProject, openCardMenuId, openAgentHistory]);

  const handleTokenSignIn = async (e: FormEvent) => {
    e.preventDefault();
    setAuthError("");
    setSavedToken(tokenInput.trim());
    try {
      const info = await apiFetch<AuthInfo>("/api/v1/auth/me");
      if (info.authenticated) setAuth(info);
      else { setSavedToken(""); setAuthError("Token rejected by server."); }
    } catch { setSavedToken(""); setAuthError("Unable to validate token."); }
  };

  const handlePasskeySignInSuccess = useCallback(async () => {
    setAuthError("");
    try {
      const info = await apiFetch<AuthInfo>("/api/v1/auth/me");
      if (info.authenticated) {
        setAuth(info);
        return;
      }
      setAuth({ mode: auth?.mode || "token", authenticated: true, login_url: auth?.login_url || "/api/v1/auth/oidc/login" });
    } catch {
      setAuth({ mode: auth?.mode || "token", authenticated: true, login_url: auth?.login_url || "/api/v1/auth/oidc/login" });
    }
  }, [auth?.login_url, auth?.mode]);

  const openArtifactInspector = async (artifactId: string, preferredTab?: string) => {
    try {
      const bundle = await apiFetch<ArtifactBundle>(`/api/v1/artifacts/${encodeURIComponent(artifactId.replace(/^artifact:\/\//, ""))}`);
      const files = Object.keys(bundle.files || {}).sort();
      const activeTab = preferredTab && bundle.files && Object.prototype.hasOwnProperty.call(bundle.files, preferredTab) ? preferredTab : bundle.diff_patch ? "__diff__" : files[0] || "__sensors__";
      setArtifactModal({ id: artifactId, bundle, activeTab });
    } catch (err) { console.error("load artifact error:", err); }
  };

  const openStepRail = async (run: RunItem) => {
    setInspectedRun(run);
    setInspectedSteps([]);
    setInspectedSteers([]);
    setInspectedLoadErr(null);
    try {
      const res = await apiFetch<{ steps: RunStep[]; steers: RunSteer[] }>(`/api/v1/runs/${encodeURIComponent(run.id)}/steps`);
      setInspectedSteps(res.steps || []);
      setInspectedSteers(res.steers || []);
    } catch (err) {
      const parsed = formatApiError(err, "Failed to load run steps");
      setInspectedLoadErr({ message: parsed.message, detail: parsed.detail });
    }
  };

  const handleSteerRun = async (runId: string, message: string, immediate = false) => {
    await runWithToast(async () => {
      await steerRun(runId, message, immediate);
      if (inspectedRun?.id === runId) {
        const res = await getRunSteps(runId);
        setInspectedSteps(res.steps);
        setInspectedSteers(res.steers);
      }
      await refreshAll();
    }, "Steer failed", showToast);
  };

  const handleCancelRun = async (runId: string) => {
    await runWithToast(async () => {
      await apiFetch(`/api/v1/runs/${encodeURIComponent(runId)}/cancel`, { method: "POST", json: { reason: "cancelled from PWA" } });
      if (inspectedRun?.id === runId) setInspectedRun({ ...inspectedRun, status: "cancelled" });
      await refreshAll();
    }, "Cancel failed", showToast);
  };

  const handleSelectModel = (model: string) =>
    void runWithToast(async () => { await apiFetch("/api/v1/tanks/select", { method: "POST", json: { model } }); await refreshAll(); }, "Model switch failed", showToast);

  const handleRefreshQuotas = async () => {
    if (refreshingQuotas) return;
    setRefreshingQuotas(true);
    await runWithToast(async () => { await apiFetch("/api/v1/tanks/refresh", { method: "POST" }); await refreshAll(); }, "Quota refresh failed", showToast);
    setRefreshingQuotas(false);
  };

  const openProjectDetail = async (id: string) => {
    await runWithToast(async () => { setSelectedProject(await apiFetch<ProjectDetail>(`/api/v1/projects/${encodeURIComponent(id)}`)); }, "Failed to load project", showToast);
  };

  const toggleAutocomplete = useCallback(() => {
    setAutocompleteEnabled((prev) => {
      const next = !prev;
      localStorage.setItem("pantheon_autocomplete", next ? "true" : "false");
      showToast(next ? "Autocomplete on" : "Autocomplete off");
      return next;
    });
  }, [showToast]);

  const distinctModels = useMemo(() => {
    const set = new Set<string>();
    if (status?.foreground_model) set.add(status.foreground_model);
    for (const t of status?.tanks || []) if (t.enabled) set.add(t.logical_model);
    return Array.from(set);
  }, [status]);

  const groupedModelOptions = useMemo(() => buildGroupedModelOptions(distinctModels, status?.tanks), [distinctModels, status?.tanks]);

  const ambientQuota = useMemo(() => {
    const model = (status?.foreground_model || "").toLowerCase();
    const activePool = (() => {
      if (model.startsWith("sub/google-ai-ultra/")) return "google-ai-ultra";
      if (model.startsWith("sub/agy/claude-") || model.startsWith("sub/agy/gpt-")) return "google-claude-gpt";
      if (model.startsWith("sub/agy/")) return "google-gemini";
      if (model.startsWith("sub/claude/")) return "claude";
      if (model.startsWith("sub/codex/")) return "chatgpt";
      if (model.startsWith("opencode-go/")) return "opencode-go";
      if (model.startsWith("minimax/")) return "minimax";
      if (model.startsWith("alibaba/")) return "alibaba";
      return "";
    })();
    const poolPct = (q: { effective_remaining_pct?: number; windows?: { remaining_pct: number }[] }): number | null => {
      if (typeof q.effective_remaining_pct === "number" && Number.isFinite(q.effective_remaining_pct)) return q.effective_remaining_pct;
      const w = (q.windows || []).map((x) => x.remaining_pct).filter((n) => typeof n === "number" && Number.isFinite(n));
      return w.length > 0 ? Math.min(...w) : null;
    };
    const quotas = status?.quotas || [];
    if (activePool) {
      const match = quotas.find((q) => q.pool === activePool);
      const pct = match ? poolPct(match) : null;
      if (pct !== null) return `${Math.round(pct)}% left`;
    }
    const tankMatch = (status?.tanks || []).find((t) => t.enabled && t.logical_model === status?.foreground_model && typeof t.remaining_pct === "number");
    if (tankMatch) return `${Math.round(tankMatch.remaining_pct)}% left`;
    const healthyPcts = quotas.map(poolPct).filter((n): n is number => n !== null && n > 0);
    if (healthyPcts.length > 0) return `${Math.round(Math.min(...healthyPcts))}% left`;
    return "";
  }, [status?.foreground_model, status?.quotas, status?.tanks, v2Usage]);

  const commandActions = useMemo(() => [
    { label: "Agent history", group: "Navigation", run: () => openAgentHistory() },
    { label: "Change history", group: "Navigation", run: () => openChanges() },
    { label: "Spaces", group: "Navigation", run: () => setPanel("spaces") },
    { label: "Keyboard Shortcuts", group: "Help", run: () => setPanel("shortcuts") },
    { label: "New Spark", group: "Actions", run: () => setPanel("spark") },
    { label: "Compare Two Models Side by Side", group: "Actions", run: () => setPanel("compare") },
    { label: "Open Brain", group: "Actions", run: () => setPanel("brain") },
    { label: "Open Policy & Scoreboard", group: "Actions", run: () => setPanel("policy") },
    { label: "Open Quotas", group: "Actions", run: () => setPanel("runs") },
    { label: "Open Settings", group: "Actions", run: () => setPanel("settings") },
    { label: "Refresh Subscription and Flat-Rate Quotas", group: "Actions", run: () => void handleRefreshQuotas() },
    { label: "Switch light or dark theme", group: "Actions", run: () => setDark((d) => !d) },
    { label: `Toggle Autocomplete (${autocompleteEnabled ? "on" : "off"})`, group: "Actions", run: toggleAutocomplete },
    { label: "Refresh project memory", group: "Brain", run: () => void apiFetch("/api/v1/brain/reflect", { method: "POST", json: { project_id: mountedProject } }) },
    ...distinctModels.map((m) => ({ label: `Switch Foreground Model -> ${m}`, group: "Models", run: () => handleSelectModel(m) })),
  ], [autocompleteEnabled, distinctModels, mountedProject, toggleAutocomplete, openAgentHistory, openChanges]);

  if (auth === null) return <div className="min-h-dvh flex items-center justify-center bg-[var(--stone-0)] text-[var(--ink-primary)] p-6"><OculusBeam variant="shaft" tone="oculus" label="Connecting to Pantheon" /></div>;
  if (!auth.authenticated) return <SignInScreen auth={auth} tokenInput={tokenInput} authError={authError} onTokenChange={setTokenInput} onSubmit={handleTokenSignIn} onPasskeySuccess={handlePasskeySignInSuccess} />;

  // Views that open over the Stream from Settings. Cmd+K lists them too.
  const settingsViews: Array<{ id: PanelId; label: string; icon: ReactNode; badge?: number }> = [
    { id: "brain", label: "Brain", icon: <Brain className="w-3.5 h-3.5" /> },
    { id: "compare", label: "Compare", icon: <Scale className="w-3.5 h-3.5" /> },
    { id: "policy", label: "Policy", icon: <SlidersHorizontal className="w-3.5 h-3.5" /> },
    { id: "runs", label: "Quotas", icon: <Activity className="w-3.5 h-3.5" />, badge: status?.active_runs || 0 },
  ];

  const liveConnected = realtimeConnected || sseConnected || v2Connected;
  const closePanel = () => setPanel(null);
  const viewFallback = <OculusBeam variant="shaft" tone="oculus" label="Loading view" />;
  const handleUndoChange = async (changeId: string, label: string) => {
    await runWithToast(async () => {
      const res = await undoForgeChange(changeId);
      showToast(res.status === "ready" ? `Undid ${label}` : `Could not undo ${label}`);
      await refreshForgeAndStatus();
    }, "Undo failed", showToast);
  };
  undoForgeRef.current = handleUndoChange;

  return (
    <div className="h-[100dvh] w-full overflow-hidden flex flex-col bg-[#f7f7f5] dark:bg-[#0a0b0e] text-[var(--ink-primary)]">
      <header className="cr-safe-top shrink-0 border-b border-[var(--hairline)] bg-[var(--stone-1)] px-2.5 sm:px-4">
        <div className="h-11 flex items-center justify-between gap-2 min-w-0">
          <nav aria-label="Stream navigation" className="flex items-center gap-1 min-w-0">
            <button
              type="button"
              onClick={() => { setFocusedAgent(null); setAgentHistoryOpen(false); setChangesOpen({ open: false }); setMountedProject(""); setPanel(null); }}
              title="Stream"
              aria-label="Stream"
              className="cr-press min-w-[40px] min-h-[40px] inline-flex items-center justify-center text-[var(--oculus)] hover:bg-[var(--stone-2)] cursor-pointer shrink-0"
            >
              <MessageSquare className="w-4 h-4" />
            </button>
            <h2 className="font-display text-sm font-semibold truncate">Stream</h2>
          </nav>
          <div className="flex items-center gap-2 shrink-0">
            {!liveConnected && <span className="text-xs tabular-nums text-[var(--amber)]">Reconnecting</span>}
            <button
              type="button"
              onClick={() => setPanel("mobileMenu")}
              aria-label="Open menu"
              title="Menu"
              className="cr-press min-w-[40px] min-h-[40px] inline-flex items-center justify-center text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] cursor-pointer"
            >
              <MoreHorizontal className="w-5 h-5" />
            </button>
          </div>
        </div>
      </header>

      {(browserOffline || apiReconnecting || replicaSyncing) && (
        <div className="shrink-0 bg-[var(--stone-1)] border-b border-[var(--hairline)] min-w-0">
          <OculusBeam variant="hairline" tone={browserOffline ? "amber" : "oculus"} thickness={1} />
          {(browserOffline || apiReconnecting) && (
            <div className="px-3 sm:px-4 py-1 flex items-center justify-between gap-2 text-xs tabular-nums text-[var(--amber)] min-w-0">
              <span className="truncate">{browserOffline ? "Offline replica active" : "Reconnecting live sync"}</span>
              <button type="button" onClick={() => { void syncReplicaSnapshot(); void refreshAll(); }} className="shrink-0 min-h-[32px] text-xs underline underline-offset-2 hover:opacity-80 cursor-pointer">Retry now</button>
            </div>
          )}
        </div>
      )}

      <main className="flex-1 min-h-0 overflow-hidden flex flex-col">
        {blocked.length > 0 && <BlockedBanner items={blocked} onAnswer={handleAnswerBlocked} onOverride={handleOverrideBlocked} />}
        {focusedAgent ? (
          <AgentDiveView
            key={focusedAgent.id || focusedAgent.name}
            agentRef={focusedAgent.id || focusedAgent.name}
            agentSeed={focusedAgent}
            agents={agents}
            previews={previews}
            events={v2Events}
            spaceId={focusedAgent.space_id || mountedProject}
            onBack={stepOutAgent}
            onRefresh={() => { void refreshAgentsV2(); }}
            showToast={showToast}
          />
        ) : agentHistoryOpen ? (
          <AgentHistoryView
            agents={agents}
            previews={previews}
            onDive={diveAgent}
            onBack={() => setAgentHistoryOpen(false)}
          />
        ) : (
          <Suspense fallback={viewFallback}>
            <StreamView
              messages={messages}
              setMessages={setMessages}
              mountedProject={mountedProject}
              projects={projects}
              foregroundModel={status?.foreground_model}
              autocompleteEnabled={autocompleteEnabled}
              peekOpen={panel === "peek"}
              composerInputRef={composerInputRef}
              undoRetryRef={undoRetryRef}
              onOpenPeek={(q) => { if (q) setPeekInitialQ(q); setPanel("peek"); }}
              onRefresh={refreshAll}
              onTurnSettled={() => void Promise.all([refreshEvents(mountedProjectRef.current), refreshForge(), refreshV2Snapshot()])}
              forgeChanges={forgeChanges}
              activeSteps={liveActiveSteps}
              agents={agents}
              previews={previews}
              events={v2Events}
              arena={arena}
              reveal={latestReveal}
              onDismissReveal={dismissReveal}
              whereWeAre={whereWeAre}
              onDismissWhereWeAre={() => setWhereWeAre(null)}
              onPickArena={handlePickArena}
              onRemixArena={handleRemixArena}
              onDiveAgent={diveAgent}
              onCommand={handleSlashCommand}
              onOpenHistory={openChanges}
              onUndoChange={handleUndoChange}
              showToast={showToast}
            />
          </Suspense>
        )}
      </main>

      <footer className="shrink-0 border-t border-[var(--hairline)] bg-[var(--stone-1)] px-3 py-1.5 cr-safe-bottom flex items-center justify-between gap-2 text-xs text-[var(--ink-secondary)] min-w-0">
        <span className="truncate min-w-0" title={mountedProject || ""}>
          {mountedProject ? `/in ${projects.find((p) => p.id === mountedProject)?.name || mountedProject}` : ""}
        </span>
        <span className="flex items-center gap-2 shrink-0 min-w-0">
          <span className="font-mono truncate max-w-[42vw] sm:max-w-64" title={status?.foreground_model || ""}>
            {status?.display_name || shortModelName(status?.foreground_model) || "No model set"}
          </span>
          {ambientQuota && (status?.display_name || status?.foreground_model) && <span className="tabular-nums text-[var(--ink-muted)] shrink-0" title="Quota left in the active model pool">{ambientQuota}</span>}
        </span>
      </footer>

      <Toast message={toast} onDismiss={() => setToast("")} />

      <Suspense fallback={null}>
        {panel === "peek" && <PeekDialog open initialQuestion={peekInitialQ} onInitialConsumed={() => setPeekInitialQ("")} mountedProject={mountedProject} foregroundModel={status?.foreground_model} onClose={closePanel} onPromoted={refreshAll} showToast={showToast} />}
        {panel === "mobileMenu" && (
          <MobileMenuDialog
            open
            onClose={closePanel}
            items={[
              { label: "Spaces", group: "Work", icon: <FolderKanban className="w-4 h-4 text-[var(--ink-secondary)]" />, run: () => setPanel("spaces") },
              { label: "New idea", group: "Work", icon: <Sparkles className="w-4 h-4 text-[var(--ink-secondary)]" />, run: () => setPanel("spark") },
              { label: "Changes", group: "Work", icon: <GitBranch className="w-4 h-4 text-[var(--ink-secondary)]" />, run: () => openChanges() },
              { label: "Agent history", group: "Work", icon: <History className="w-4 h-4 text-[var(--ink-secondary)]" />, run: () => openAgentHistory() },
              { label: "Brain", group: "Setup", icon: <Brain className="w-4 h-4 text-[var(--ink-secondary)]" />, run: () => setPanel("brain") },
              { label: "Models", group: "Setup", icon: <SlidersHorizontal className="w-4 h-4 text-[var(--ink-secondary)]" />, run: () => setPanel("policy") },
              { label: "Quotas", group: "Setup", icon: <Activity className="w-4 h-4 text-[var(--ink-secondary)]" />, run: () => setPanel("runs") },
              { label: "Compare models", group: "Setup", icon: <Scale className="w-4 h-4 text-[var(--ink-secondary)]" />, run: () => setPanel("compare") },
              { label: "Settings", group: "Setup", icon: <Settings className="w-4 h-4 text-[var(--ink-secondary)]" />, run: () => setPanel("settings") },
              { label: "Commands", group: "Help", icon: <Command className="w-4 h-4 text-[var(--ink-secondary)]" />, hint: "Ctrl K", run: () => setPanel("cmd") },
              { label: "Keyboard shortcuts", group: "Help", icon: <Keyboard className="w-4 h-4 text-[var(--ink-secondary)]" />, hint: "Ctrl /", run: () => setPanel("shortcuts") },
            ]}
          />
        )}
        {panel === "cmd" && <CommandPalette open onClose={closePanel} actions={commandActions} />}
        {panel === "shortcuts" && <ShortcutsDialog open onClose={closePanel} />}
        {panel === "spark" && <SparkDialog open onClose={closePanel} onCreated={refreshAll} showToast={showToast} />}
        {changesOpen.open && (
          <div role="dialog" aria-modal="true" aria-label="Change history" className="fixed inset-0 z-40 flex flex-col bg-[#f7f7f5] dark:bg-[#0a0b0e] cr-safe-top">
            <div className="h-12 shrink-0 px-3 sm:px-4 border-b border-[var(--hairline)] bg-[var(--stone-1)] flex items-center justify-between gap-2">
              <h3 className="font-display text-sm font-semibold flex items-center gap-2"><History className="w-4 h-4 text-[var(--oculus)]" />Changes</h3>
              <button type="button" onClick={() => setChangesOpen({ open: false })} className="cr-press min-w-[44px] min-h-[44px] inline-flex items-center justify-center gap-1.5 text-xs text-[var(--ink-secondary)] hover:text-[var(--ink-primary)] cursor-pointer" aria-label="Close the history"><span className="hidden sm:inline-flex"><Kbd>Esc</Kbd></span><X className="w-4 h-4" /></button>
            </div>
            <div className="flex-1 min-h-0 overflow-hidden">
              <ForgeView
                changes={forgeChanges}
                projects={projects}
                mountedProject={mountedProject}
                runs={status?.recent_runs || []}
                activeSteps={liveActiveSteps}
                availableModels={distinctModels}
                tanks={status?.tanks}
                initialSelectedId={changesOpen.focusId}
                onRefresh={refreshForgeAndStatus}
                onOpenStepRail={(r) => void openStepRail(r)}
                onSteerRun={handleSteerRun}
                onCancelRun={handleCancelRun}
                onGoToStream={(spaceId) => {
                  if (spaceId !== undefined) setMountedProject(spaceId);
                  setChangesOpen({ open: false });
                }}
                showToast={showToast}
              />
            </div>
          </div>
        )}
        {panel === "spaces" && (
          <Dialog open onClose={closePanel} closeOnEscape={false} maxWidthClass="md:max-w-4xl" title={<><FolderKanban className="w-4 h-4 text-[var(--oculus)]" /><span>Spaces</span></>}>
            <div className="overflow-y-auto">
              <ProjectsView projects={projects} changes={forgeChanges} onOpenSpark={() => setPanel("spark")} onOpenProject={(id) => void openProjectDetail(id)} />
            </div>
          </Dialog>
        )}
        {panel === "compare" && <CompareDrawer open onClose={closePanel} distinctModels={distinctModels} groupedModelOptions={groupedModelOptions} projects={projects} mountedProject={mountedProject} onRefresh={refreshAll} showToast={showToast} />}
        {panel === "brain" && <BrainDrawer open onClose={closePanel} projects={projects} mountedProject={mountedProject} showToast={showToast} />}
        {selectedProject && <ProjectDrawer project={selectedProject} onClose={() => setSelectedProject(null)} onOpenInStream={(id) => { setMountedProject(id); setSelectedProject(null); setPanel(null); setChangesOpen({ open: false }); setFocusedAgent(null); setAgentHistoryOpen(false); }} onReloadProject={openProjectDetail} onRefresh={refreshAll} onDeletedProject={(pid) => { if (mountedProject === pid) setMountedProject(""); setSelectedProject(null); }} onOpenArtifact={(id) => void openArtifactInspector(id)} onOpenStepRail={(r) => void openStepRail(r)} showToast={showToast} />}
        {panel === "runs" && <QuotasDrawer open onClose={closePanel} status={status} refreshingQuotas={refreshingQuotas} onRefreshQuotas={() => void handleRefreshQuotas()} onOpenStepRail={(r) => void openStepRail(r)} onOpenArtifact={(id) => void openArtifactInspector(id)} />}
        {panel === "policy" && <PolicyDrawer open onClose={closePanel} closeOnEscape={false} projects={projects} availableModels={distinctModels} tanks={status?.tanks} initialProject={mountedProject} onChanged={() => void refreshAll()} />}
        {panel === "settings" && (
          <SettingsDrawer
            open
            onClose={closePanel}
            closeOnEscape={false}
            views={settingsViews.map((v) => ({ label: v.label, icon: v.icon, badge: v.badge, run: () => setPanel(v.id) }))}
            dark={dark}
            onSetDark={setDark}
            autocompleteEnabled={autocompleteEnabled}
            onSetAutocomplete={(enabled) => { setAutocompleteEnabled(enabled); localStorage.setItem("pantheon_autocomplete", enabled ? "true" : "false"); }}
            sseConnected={liveConnected}
            status={status}
            auth={auth}
            onTokenSaved={() => void refreshAll()}
            onSignOut={() => { clearActiveE2EEKey(); setSavedToken(""); closePanel(); void fetch("/api/v1/auth/logout", { method: "POST", credentials: "same-origin" }).catch(() => null).finally(() => window.location.reload()); }}
          />
        )}
        {inspectedRun && <StepRailModal run={inspectedRun} steps={inspectedSteps} steers={inspectedSteers} loadError={inspectedLoadErr} onRetryLoad={() => void openStepRail(inspectedRun)} zIndexClass="z-[55]" closeOnEscape={false} onClose={() => { setInspectedRun(null); setInspectedLoadErr(null); }} onSteer={handleSteerRun} onCancel={handleCancelRun} />}
        {artifactModal && <ArtifactDrawer modal={artifactModal} onChangeTab={(activeTab) => setArtifactModal((m) => (m ? { ...m, activeTab } : null))} onClose={() => setArtifactModal(null)} />}
      </Suspense>
    </div>
  );
}
